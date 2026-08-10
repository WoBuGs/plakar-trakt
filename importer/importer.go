// Package importer implements the plakar importer for a Trakt.tv profile.
//
// The whole profile is fetched eagerly during Import: payloads are small (a
// few MB, tens of MB for a huge watch history) and buffering them means no
// HTTP client, token or rate limiter has to outlive Import for the lazily
// consumed content readers.
package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"time"

	"github.com/PlakarKorp/kloset/connectors"
	imp "github.com/PlakarKorp/kloset/connectors/importer"
	"github.com/PlakarKorp/kloset/location"
	"github.com/PlakarKorp/kloset/objects"

	"github.com/wobugs/plakar-trakt/trakt"
)

type Importer struct {
	cfg    *trakt.Config
	client *trakt.Client
}

func init() {
	imp.Register("trakt", 0, NewImporter)
}

func NewImporter(ctx context.Context, opts *connectors.Options, proto string, config map[string]string) (imp.Importer, error) {
	cfg, err := trakt.ParseConfig(config)
	if err != nil {
		return nil, err
	}
	return &Importer{cfg: cfg, client: trakt.NewClient(cfg)}, nil
}

func (i *Importer) Root() string          { return "/" }
func (i *Importer) Origin() string        { return "trakt.tv" }
func (i *Importer) Type() string          { return "trakt" }
func (i *Importer) Flags() location.Flags { return 0 }

func (i *Importer) Ping(ctx context.Context) error {
	_, err := i.client.Ping(ctx)
	return err
}

func (i *Importer) Close(ctx context.Context) error { return nil }

// emitter sends file records, materializing ancestor directories on demand.
type emitter struct {
	records chan<- *connectors.Record
	dirs    map[string]bool
	start   time.Time
}

func (e *emitter) dir(p string) {
	if e.dirs[p] {
		return
	}
	if parent := path.Dir(p); parent != p {
		e.dir(parent)
	}
	e.dirs[p] = true
	name := path.Base(p)
	if p == "/" {
		name = "/"
	}
	fi := objects.FileInfo{
		Lname:    name,
		Lmode:    os.ModeDir | 0o700,
		LmodTime: e.start,
	}
	e.records <- connectors.NewRecord(p, "", fi, nil, nil)
}

func (e *emitter) file(p string, data []byte, mtime time.Time) {
	e.dir(path.Dir(p))
	fi := objects.FileInfo{
		Lname:    path.Base(p),
		Lsize:    int64(len(data)),
		Lmode:    0o600,
		LmodTime: mtime,
	}
	e.records <- connectors.NewRecord(p, "", fi, nil,
		func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		})
}

func (e *emitter) fail(p string, err error) {
	fmt.Fprintf(os.Stderr, "trakt: %s: %v\n", p, err)
	e.records <- connectors.NewError(p, err)
}

func (i *Importer) Import(ctx context.Context, records chan<- *connectors.Record, results <-chan *connectors.Result) error {
	defer close(records)

	if err := i.client.EnsureFresh(ctx); err != nil {
		return err
	}
	start := time.Now()
	e := &emitter{records: records, dirs: make(map[string]bool), start: start}

	// last_activities drives file mtimes and doubles as the reachability
	// probe: if it fails, the whole backup is hopeless.
	var laRaw json.RawMessage
	if err := i.client.Get(ctx, "/sync/last_activities", &laRaw); err != nil {
		return fmt.Errorf("GET /sync/last_activities: %w", err)
	}
	activities := trakt.FlattenTimes(laRaw)
	mtime := func(paths []string) time.Time { return trakt.MaxTime(activities, paths, start) }

	e.dir("/")
	if data, err := trakt.CanonicalObject(laRaw); err != nil {
		e.fail("/last_activities.json", err)
	} else {
		e.file("/last_activities.json", data, mtime([]string{"all"}))
	}

	for _, s := range trakt.Sections {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := i.fetchSection(ctx, s)
		if err != nil {
			e.fail(s.File, err)
			continue
		}
		e.file(s.File, data, mtime(s.MTime))
	}

	i.importHistory(ctx, e, mtime([]string{"movies.watched_at", "episodes.watched_at"}))
	i.importLists(ctx, e, mtime([]string{"lists.updated_at"}))
	return ctx.Err()
}

func (i *Importer) fetchSection(ctx context.Context, s trakt.Section) ([]byte, error) {
	if s.Object {
		var raw json.RawMessage
		if err := i.client.Get(ctx, s.API, &raw); err != nil {
			return nil, err
		}
		return trakt.CanonicalObject(raw)
	}
	items, err := i.client.GetAll(ctx, s.API, i.cfg.Limit)
	if err != nil {
		return nil, err
	}
	return trakt.CanonicalArray(items, s.Keys...)
}

func (i *Importer) importHistory(ctx context.Context, e *emitter, mtime time.Time) {
	items, err := i.client.GetAll(ctx, "/sync/history", i.cfg.Limit)
	if err != nil {
		e.fail("/sync/history", err)
		return
	}
	e.dir("/sync/history")
	for year, yearItems := range trakt.SplitHistoryByYear(items) {
		data, err := trakt.CanonicalArray(yearItems, "watched_at", "id")
		if err != nil {
			e.fail(trakt.HistoryFile(year), err)
			continue
		}
		e.file(trakt.HistoryFile(year), data, mtime)
	}
}

func (i *Importer) importLists(ctx context.Context, e *emitter, mtime time.Time) {
	lists, err := i.client.GetAll(ctx, "/users/me/lists", i.cfg.Limit)
	if err != nil {
		e.fail("/lists", err)
		return
	}
	e.dir("/lists")
	for _, list := range lists {
		slug := trakt.StrField(list, "ids.slug")
		id := trakt.IDField(list, "ids.trakt")
		if slug == "" || id == "" {
			e.fail("/lists", fmt.Errorf("list without ids.slug/ids.trakt: %.100s", list))
			continue
		}

		if data, err := trakt.CanonicalObject(list); err != nil {
			e.fail(trakt.ListFile(slug), err)
		} else {
			e.file(trakt.ListFile(slug), data, mtime)
		}

		items, err := i.client.GetAll(ctx, "/users/me/lists/"+id+"/items", i.cfg.Limit)
		if err != nil {
			e.fail(trakt.ListItemsFile(slug), err)
			continue
		}
		data, err := trakt.CanonicalArray(items, "rank", "listed_at")
		if err != nil {
			e.fail(trakt.ListItemsFile(slug), err)
			continue
		}
		e.file(trakt.ListItemsFile(slug), data, mtime)
	}
}
