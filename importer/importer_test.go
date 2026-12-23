package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	integration "github.com/PlakarKorp/integration-sdk"

	"github.com/wobugs/plakar-trakt/trakt"
)

// mockTrakt serves a small but shape-accurate profile. Unlisted array
// endpoints return []. reversePages flips the page order of /sync/history to
// prove the layout is deterministic regardless of API ordering.
func mockTrakt(t *testing.T, reversePages bool, overrides map[string]http.HandlerFunc) *httptest.Server {
	t.Helper()

	historyPages := []string{
		`[{"id":300,"watched_at":"2026-02-01T20:00:00.000Z","action":"watch","type":"movie","movie":{"title":"C","ids":{"trakt":3}}}]`,
		`[{"id":200,"watched_at":"2019-06-05T21:00:00.000Z","action":"watch","type":"movie","movie":{"title":"B","ids":{"trakt":2}}},
		  {"id":100,"watched_at":"2019-01-01T10:00:00.000Z","action":"watch","type":"episode","episode":{"title":"A","ids":{"trakt":1}}}]`,
	}

	fixed := map[string]string{
		"/users/settings":       `{"user":{"username":"alice","ids":{"slug":"alice"}}}`,
		"/users/me/stats":       `{"movies":{"plays":12},"episodes":{"plays":3}}`,
		"/sync/last_activities": `{"all":"2026-08-01T10:00:00.000Z","movies":{"watched_at":"2026-07-30T10:00:00.000Z","rated_at":"2026-05-01T00:00:00.000Z"},"episodes":{"watched_at":"2026-07-20T10:00:00.000Z"},"lists":{"updated_at":"2026-06-01T00:00:00.000Z"}}`,
		"/sync/ratings":         `[{"rated_at":"2026-05-01T00:00:00.000Z","rating":8,"type":"movie","movie":{"title":"C","ids":{"trakt":3}}}]`,
		"/sync/watchlist": `[{"rank":10,"id":11,"listed_at":"2026-03-01T00:00:00.000Z","type":"movie","movie":{"title":"W10","ids":{"trakt":10}}},
			{"rank":2,"id":12,"listed_at":"2026-03-02T00:00:00.000Z","type":"movie","movie":{"title":"W2","ids":{"trakt":11}}},
			{"rank":1,"id":13,"listed_at":"2026-03-03T00:00:00.000Z","type":"movie","movie":{"title":"W1","ids":{"trakt":12}}}]`,
		"/users/me/lists":          `[{"name":"Best","description":"d","privacy":"private","ids":{"trakt":42,"slug":"best"}}]`,
		"/users/me/lists/42/items": `[{"rank":1,"id":9,"listed_at":"2026-01-01T00:00:00.000Z","type":"movie","movie":{"title":"C","ids":{"trakt":3}}}]`,
	}

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h, ok := overrides[r.URL.Path]; ok {
			h(w, r)
			return
		}
		if r.URL.Path == "/sync/history" {
			page := r.URL.Query().Get("page")
			w.Header().Set("X-Pagination-Page-Count", "2")
			idx := map[string]int{"1": 0, "2": 1}[page]
			if reversePages {
				idx = 1 - idx
			}
			fmt.Fprint(w, historyPages[idx])
			return
		}
		if body, ok := fixed[r.URL.Path]; ok {
			fmt.Fprint(w, body)
			return
		}
		fmt.Fprint(w, `[]`) // every other section is empty
	}))
}

type snapshot struct {
	files map[string]string
	dirs  map[string]bool
	errs  map[string]string
	order []string
}

func runImport(t *testing.T, base string) *snapshot {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	store := &trakt.TokenStore{Path: tokenFile}
	if err := store.Save(&trakt.TokenState{
		Version: 1, ClientID: "cid", ClientSecret: "cs",
		AccessToken: "at", TokenType: "bearer", RefreshToken: "rt", Scope: "public",
		CreatedAt: time.Now().Unix(), ExpiresIn: int64(7 * 24 * time.Hour / time.Second),
		ObtainedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	cfg, err := trakt.ParseConfig(map[string]string{
		"location": "trakt://me", "token_file": tokenFile, "api_url": base,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.GetRPS = 10000
	i := &Importer{cfg: cfg, client: trakt.NewClient(cfg)}

	records := make(chan *integration.Record)
	snap := &snapshot{files: map[string]string{}, dirs: map[string]bool{}, errs: map[string]string{}}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for r := range records {
			snap.order = append(snap.order, r.Pathname)
			switch {
			case r.Err != nil:
				snap.errs[r.Pathname] = r.Err.Error()
			case r.FileInfo.Lmode.IsDir():
				snap.dirs[r.Pathname] = true
			default:
				if r.Reader == nil {
					t.Errorf("%s: no reader", r.Pathname)
					continue
				}
				data, err := io.ReadAll(r.Reader)
				if err != nil {
					t.Errorf("%s: read: %v", r.Pathname, err)
					continue
				}
				r.Reader.Close()
				if int64(len(data)) != r.FileInfo.Lsize {
					t.Errorf("%s: Lsize=%d but content is %d bytes", r.Pathname, r.FileInfo.Lsize, len(data))
				}
				snap.files[r.Pathname] = string(data)
			}
		}
	}()
	if _, err := i.Import(context.Background(), records, nil); err != nil {
		t.Fatalf("Import: %v", err)
	}
	wg.Wait()
	return snap
}

func TestImportLayout(t *testing.T) {
	srv := mockTrakt(t, false, nil)
	defer srv.Close()
	snap := runImport(t, srv.URL)

	for _, want := range []string{
		"/settings.json", "/stats.json", "/last_activities.json",
		"/sync/history/2019.json", "/sync/history/2026.json",
		"/sync/watched/movies.json", "/sync/watched/shows.json",
		"/sync/collection/movies.json", "/sync/collection/shows.json",
		"/sync/ratings.json", "/sync/watchlist.json", "/sync/favorites.json", "/sync/playback.json",
		"/lists/best/list.json", "/lists/best/items.json",
		"/social/followers.json", "/social/following.json", "/social/friends.json",
		"/comments.json", "/notes.json", "/likes.json",
		"/hidden/calendar.json", "/hidden/progress_watched.json", "/hidden/progress_collected.json",
		"/hidden/recommendations.json", "/hidden/comments.json",
	} {
		if _, ok := snap.files[want]; !ok {
			t.Errorf("missing file %s", want)
		}
	}
	if len(snap.errs) != 0 {
		t.Errorf("unexpected error records: %v", snap.errs)
	}
	// Empty sections are explicit empty arrays, not absent files.
	if got := snap.files["/social/friends.json"]; got != "[]\n" {
		t.Errorf("empty section = %q, want []\\n", got)
	}
	// Directories exist and are emitted before their children.
	seen := map[string]bool{}
	for _, p := range snap.order {
		if snap.dirs[p] {
			seen[p] = true
			continue
		}
		if dir := filepath.Dir(p); !seen[dir] {
			t.Errorf("file %s emitted before its directory %s", p, dir)
		}
	}
}

func TestImportHistorySplitAndSort(t *testing.T) {
	srv := mockTrakt(t, false, nil)
	defer srv.Close()
	snap := runImport(t, srv.URL)

	y2019 := snap.files["/sync/history/2019.json"]
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(y2019), &items); err != nil {
		t.Fatalf("2019.json invalid: %v\n%s", err, y2019)
	}
	if len(items) != 2 {
		t.Fatalf("2019.json has %d items, want 2", len(items))
	}
	// Ascending watched_at: id 100 (January) before id 200 (June).
	if trakt.IDField(items[0], "id") != "100" || trakt.IDField(items[1], "id") != "200" {
		t.Errorf("2019 history not sorted by watched_at: %s", y2019)
	}
	if strings.Count(snap.files["/sync/history/2026.json"], `"id"`) < 1 {
		t.Errorf("2026.json missing item")
	}
}

func TestImportNumericRankSort(t *testing.T) {
	srv := mockTrakt(t, false, nil)
	defer srv.Close()
	snap := runImport(t, srv.URL)

	var items []json.RawMessage
	if err := json.Unmarshal([]byte(snap.files["/sync/watchlist.json"]), &items); err != nil {
		t.Fatal(err)
	}
	var ranks []string
	for _, it := range items {
		ranks = append(ranks, trakt.IDField(it, "rank"))
	}
	if fmt.Sprint(ranks) != "[1 2 10]" {
		t.Errorf("watchlist rank order = %v, want numeric [1 2 10]", ranks)
	}
}

func TestImportDeterministicAcrossPageOrder(t *testing.T) {
	srv1 := mockTrakt(t, false, nil)
	defer srv1.Close()
	srv2 := mockTrakt(t, true, nil)
	defer srv2.Close()

	a, b := runImport(t, srv1.URL), runImport(t, srv2.URL)
	if len(a.files) != len(b.files) {
		t.Fatalf("file count differs: %d vs %d", len(a.files), len(b.files))
	}
	for p, content := range a.files {
		if b.files[p] != content {
			t.Errorf("%s differs between page orders:\n--- a\n%s\n--- b\n%s", p, content, b.files[p])
		}
	}
}

func TestImportEndpointFailureIsIsolated(t *testing.T) {
	srv := mockTrakt(t, false, map[string]http.HandlerFunc{
		"/sync/ratings": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		},
	})
	defer srv.Close()
	snap := runImport(t, srv.URL)

	if _, ok := snap.errs["/sync/ratings.json"]; !ok {
		t.Errorf("expected an error record for /sync/ratings.json, got errs=%v", snap.errs)
	}
	if _, ok := snap.files["/sync/watchlist.json"]; !ok {
		t.Errorf("other sections should still be backed up after one endpoint fails")
	}
}

func TestMtimeFromLastActivities(t *testing.T) {
	times := trakt.FlattenTimes(json.RawMessage(`{"movies":{"watched_at":"2026-07-30T10:00:00.000Z"},"episodes":{"watched_at":"2026-07-20T10:00:00.000Z"}}`))
	got := trakt.MaxTime(times, []string{"movies.watched_at", "episodes.watched_at"}, time.Unix(0, 0))
	want, _ := time.Parse(time.RFC3339, "2026-07-30T10:00:00.000Z")
	if !got.Equal(want) {
		t.Errorf("MaxTime = %s, want %s", got, want)
	}
}
