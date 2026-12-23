// Package exporter implements the plakar exporter that restores a snapshot
// back to a Trakt.tv profile.
//
// Records are parsed and queued as they arrive (each acked individually),
// then everything is flushed once the stream ends: sync batches first, then
// lists (create before items). Trakt's write endpoints are additive — nothing
// is ever deleted, and restoring history into a non-empty account duplicates
// plays, which is why restore_history can be turned off.
package exporter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"

	integration "github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"

	"github.com/wobugs/plakar-trakt/trakt"
)

// maxBatch bounds the number of items in one POST body. Trakt accepts large
// arrays; 1000 keeps bodies small while needing few requests (1/s limit).
const maxBatch = 1000

type pendingList struct {
	meta  json.RawMessage
	items []json.RawMessage
}

type Exporter struct {
	cfg    *trakt.Config
	client *trakt.Client

	sync  map[string]batch // POST endpoint → accumulated entries
	lists map[string]*pendingList

	skippedReadOnly int // read-only snapshot files (settings, stats, social…)
	skippedHistory  int // history files dropped because restore_history=false
}

func init() {
	integration.RegisterExporter("trakt", 0, NewExporter)
}

func NewExporter(ctx context.Context, opts *integration.Options, proto string, config map[string]string) (integration.Exporter, error) {
	cfg, err := trakt.ParseConfig(config)
	if err != nil {
		return nil, err
	}
	return &Exporter{
		cfg:    cfg,
		client: trakt.NewClient(cfg),
		sync:   map[string]batch{},
		lists:  map[string]*pendingList{},
	}, nil
}

func (e *Exporter) Root() string          { return "/" }
func (e *Exporter) Origin() string        { return "trakt.tv" }
func (e *Exporter) Type() string          { return "trakt" }
func (e *Exporter) Flags() location.Flags { return 0 }

func (e *Exporter) Ping(ctx context.Context) error {
	_, err := e.client.Ping(ctx)
	return err
}

func (e *Exporter) Close(ctx context.Context) error { return nil }

func (e *Exporter) Export(ctx context.Context, meta map[string]string, records <-chan *integration.Record, results chan<- *integration.Result) error {
	defer close(results)

	for record := range records {
		if record.Err != nil || record.IsXattr || record.Reader == nil || record.FileInfo.Lmode.IsDir() {
			results <- record.Ok()
			continue
		}
		if err := e.queue(record.Pathname, record.Reader); err != nil {
			results <- record.Error(err)
			continue
		}
		results <- record.Ok()
	}

	return e.flush(ctx)
}

// queue parses one snapshot file into the accumulators.
func (e *Exporter) queue(pathname string, r io.Reader) error {
	// Skips are counted, not logged one by one: the plugin's stderr interleaves
	// with plakar's progress display, so a single summary line beats a cascade.
	kind, arg := route(pathname)
	if kind == kindSkip {
		e.skippedReadOnly++
		return nil
	}
	if kind == kindHistory && !e.cfg.RestoreHistory {
		e.skippedHistory++
		return nil
	}

	data, err := io.ReadAll(io.LimitReader(r, 256<<20))
	if err != nil {
		return err
	}

	if kind == kindListMeta {
		e.list(arg).meta = json.RawMessage(data)
		return nil
	}

	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil {
		return fmt.Errorf("%s: parse: %w", pathname, err)
	}
	if kind == kindListItems {
		e.list(arg).items = append(e.list(arg).items, items...)
		return nil
	}

	endpoint, transform := "", historyEntry
	switch kind {
	case kindHistory:
		endpoint, transform = "/sync/history", historyEntry
	case kindRatings:
		endpoint, transform = "/sync/ratings", ratingEntry
	case kindWatchlist:
		endpoint, transform = "/sync/watchlist", listedEntry
	case kindFavorites:
		endpoint, transform = "/sync/favorites", listedEntry
	case kindCollection:
		endpoint = "/sync/collection"
		transform = func(item json.RawMessage) (string, entry, error) {
			return collectionEntry(item, arg)
		}
	}

	tsField := quotaTimestamp[kind]
	if kind == kindCollection {
		tsField = collectionTimestamp(arg)
	}

	b := e.sync[endpoint]
	if b == nil {
		b = batch{}
		e.sync[endpoint] = b
	}
	for _, item := range items {
		plural, en, err := transform(item)
		if err != nil {
			return fmt.Errorf("%s: %w", pathname, err)
		}
		var ts string
		if tsField != "" {
			ts = trakt.StrField(item, tsField)
		}
		b.add(plural, en, ts)
	}
	return nil
}

func (e *Exporter) list(slug string) *pendingList {
	l, ok := e.lists[slug]
	if !ok {
		l = &pendingList{}
		e.lists[slug] = l
	}
	return l
}

// flush pushes everything to Trakt: sync endpoints in a fixed order, then
// lists (created before their items). The 1 POST/s limit is enforced by the
// client's rate limiter. A failing endpoint (e.g. a free-tier cap, HTTP 420)
// does not stop the others: errors are aggregated and reported at the end.
func (e *Exporter) flush(ctx context.Context) error {
	if e.skippedReadOnly > 0 {
		fmt.Fprintf(os.Stderr, "trakt: %d read-only files skipped (settings, stats, watched, playback, social, comments, notes, likes, hidden)\n", e.skippedReadOnly)
	}
	if e.skippedHistory > 0 {
		fmt.Fprintf(os.Stderr, "trakt: history push disabled (restore_history=false), %d files skipped\n", e.skippedHistory)
	}

	if err := e.client.EnsureFresh(ctx); err != nil {
		return err
	}

	var errs []error
	for _, endpoint := range []string{"/sync/collection", "/sync/ratings", "/sync/watchlist", "/sync/favorites", "/sync/history"} {
		b := e.sync[endpoint]
		if b == nil || b.size() == 0 {
			continue
		}
		// Timestamped endpoints push newest first so that, under a free-tier
		// quota, the recent profile survives; watchlist and favorites keep
		// their rank order (the user's own priority).
		items := b.flat()
		if endpoint != "/sync/watchlist" && endpoint != "/sync/favorites" {
			items = newestFirst(items)
		}
		fmt.Fprintf(os.Stderr, "trakt: restoring %d items to %s\n", len(items), endpoint)
		restored, err := e.postFill(ctx, endpoint, items)
		if err != nil {
			if errors.Is(err, trakt.ErrAccountLimit) {
				err = fmt.Errorf("%s: %d/%d items restored: %w", endpoint, restored, len(items), err)
			}
			fmt.Fprintf(os.Stderr, "trakt: %v\n", err)
			errs = append(errs, err)
		}
	}

	if err := e.flushLists(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// postFill pushes items to endpoint, splitting adaptively: bodies are capped
// at maxBatch, and a batch rejected with HTTP 420 (free-tier cap) is halved
// and retried so the account fills up to its quota instead of getting nothing.
// It returns how many items were accepted; a quota error stops the endpoint
// (everything after the first refused item would be refused too).
func (e *Exporter) postFill(ctx context.Context, endpoint string, items []typedItem) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	if len(items) <= maxBatch {
		err := e.client.Post(ctx, endpoint, buildBody(items), nil)
		if err == nil {
			return len(items), nil
		}
		if !errors.Is(err, trakt.ErrAccountLimit) || len(items) == 1 || e.cfg.OnLimit == "fail" {
			return 0, err
		}
	}
	half := max(len(items)/2, 1)
	if len(items) > maxBatch {
		half = maxBatch
	}
	n, err := e.postFill(ctx, endpoint, items[:half])
	if err != nil {
		return n, err // quota already reached: the right half would be refused too
	}
	m, err := e.postFill(ctx, endpoint, items[half:])
	return n + m, err
}

func (e *Exporter) flushLists(ctx context.Context) error {
	if len(e.lists) == 0 {
		return nil
	}

	// Existing lists are resolved up front so the restore is merge-ish: a
	// list already present (matched by slug, then name) is reused instead of
	// being created twice.
	existing := map[string]string{} // slug and name → trakt id
	lists, err := e.client.GetAll(ctx, "/users/me/lists", e.cfg.Limit)
	if err != nil {
		return fmt.Errorf("GET /users/me/lists: %w", err)
	}
	for _, l := range lists {
		id := trakt.IDField(l, "ids.trakt")
		if slug := trakt.StrField(l, "ids.slug"); slug != "" {
			existing["slug:"+slug] = id
		}
		if name := trakt.StrField(l, "name"); name != "" {
			existing["name:"+name] = id
		}
	}

	slugs := make([]string, 0, len(e.lists))
	for slug := range e.lists {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)

	for _, slug := range slugs {
		l := e.lists[slug]
		id := existing["slug:"+slug]
		if id == "" && l.meta != nil {
			id = existing["name:"+trakt.StrField(l.meta, "name")]
		}

		if id == "" {
			if l.meta == nil {
				return fmt.Errorf("list %q: items.json without list.json, cannot create the list", slug)
			}
			body, err := listCreateBody(l.meta)
			if err != nil {
				return fmt.Errorf("list %q: %w", slug, err)
			}
			var created json.RawMessage
			if err := e.client.Post(ctx, "/users/me/lists", body, &created); err != nil {
				return fmt.Errorf("create list %q: %w", slug, err)
			}
			id = trakt.IDField(created, "ids.trakt")
			if id == "" {
				return fmt.Errorf("create list %q: response carries no ids.trakt", slug)
			}
			fmt.Fprintf(os.Stderr, "trakt: created list %q (id %s)\n", slug, id)
		} else {
			fmt.Fprintf(os.Stderr, "trakt: reusing existing list %q (id %s)\n", slug, id)
		}

		if len(l.items) == 0 {
			continue
		}
		b := batch{}
		for _, item := range l.items {
			plural, en, err := listedEntry(item)
			if err != nil {
				return fmt.Errorf("list %q items: %w", slug, err)
			}
			b.add(plural, en, "") // rank order, no quota re-prioritization
		}
		items := b.flat()
		restored, err := e.postFill(ctx, "/users/me/lists/"+id+"/items", items)
		if err != nil {
			if errors.Is(err, trakt.ErrAccountLimit) {
				err = fmt.Errorf("%d/%d items restored: %w", restored, len(items), err)
			}
			return fmt.Errorf("POST list %q items: %w", slug, err)
		}
	}
	return nil
}
