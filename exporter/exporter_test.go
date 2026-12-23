package exporter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	integration "github.com/PlakarKorp/integration-sdk"

	"github.com/wobugs/plakar-trakt/trakt"
)

type recordedPost struct {
	Path string
	Body string
}

// mockAPI captures POSTs and serves an account that already contains one
// personal list named "Existing" (slug existing).
func mockAPI(t *testing.T) (*httptest.Server, *[]recordedPost) {
	t.Helper()
	var mu sync.Mutex
	posts := &[]recordedPost{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			*posts = append(*posts, recordedPost{r.URL.Path, string(body)})
			mu.Unlock()
			if r.URL.Path == "/users/me/lists" {
				fmt.Fprint(w, `{"name":"Heists","ids":{"trakt":77,"slug":"heists"}}`)
				return
			}
			fmt.Fprint(w, `{"added":{}}`)
		case r.URL.Path == "/users/settings":
			fmt.Fprint(w, `{"user":{"username":"bob"}}`)
		case r.URL.Path == "/users/me/lists":
			fmt.Fprint(w, `[{"name":"Existing","ids":{"trakt":55,"slug":"existing"}}]`)
		default:
			fmt.Fprint(w, `[]`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, posts
}

// cappedServer accepts POSTs to /sync/collection until capacity items have
// been added, refusing with 420 any batch that would overflow — Trakt's
// observed free-tier behavior (atomic reject of the whole request).
func cappedServer(t *testing.T, capacity int) (*httptest.Server, *[]string, *int, *[]string) {
	t.Helper()
	var mu, mu2 sync.Mutex
	posts := &[]string{}
	added := new(int)
	accepted := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			mu.Lock()
			defer mu.Unlock()
			*posts = append(*posts, r.URL.Path)
			if r.URL.Path == "/sync/collection" {
				var body map[string][]map[string]json.RawMessage
				json.NewDecoder(r.Body).Decode(&body)
				n := 0
				for _, items := range body {
					n += len(items)
				}
				if *added+n > capacity {
					w.WriteHeader(420)
					return
				}
				*added += n
				for _, items := range body {
					for _, it := range items {
						var ts string
						json.Unmarshal(it["collected_at"], &ts)
						mu2.Lock()
						*accepted = append(*accepted, ts)
						mu2.Unlock()
					}
				}
			}
			fmt.Fprint(w, `{"added":{}}`)
		case r.URL.Path == "/users/settings":
			fmt.Fprint(w, `{"user":{"username":"bob"}}`)
		default:
			fmt.Fprint(w, `[]`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, posts, added, accepted
}

func collectionJSON(n int) string {
	var items []string
	for i := range n {
		items = append(items, fmt.Sprintf(`{"collected_at":"2026-01-%02dT00:00:00.000Z","movie":{"ids":{"trakt":%d}}}`, i%27+1, i+1))
	}
	return "[" + strings.Join(items, ",") + "]"
}

func newTestExporter(t *testing.T, base string, restoreHistory bool) *Exporter {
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
		"restore_history": fmt.Sprint(restoreHistory),
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.GetRPS, cfg.PostRPS = 10000, 10000
	return &Exporter{cfg: cfg, client: trakt.NewClient(cfg), sync: map[string]batch{}, lists: map[string]*pendingList{}}
}

func fileRecord(pathname, content string) *integration.Record {
	fi := integration.FileInfo{Lname: filepath.Base(pathname), Lsize: int64(len(content)), Lmode: 0o600, LmodTime: time.Unix(0, 0)}
	return integration.NewRecord(pathname, "", fi, nil, func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(content)), nil
	})
}

func dirRecord(pathname string) *integration.Record {
	fi := integration.FileInfo{Lname: filepath.Base(pathname), Lmode: os.ModeDir | 0o700, LmodTime: time.Unix(0, 0)}
	return integration.NewRecord(pathname, "", fi, nil, nil)
}

func TestExportSkipsDirectories(t *testing.T) {
	srv, posts := mockAPI(t)
	e := newTestExporter(t, srv.URL, true)
	results := runExport(t, e, []*integration.Record{dirRecord("/sync"), dirRecord("/lists")})
	for _, r := range results {
		if r.Err != nil {
			t.Errorf("directory record failed: %v", r.Err)
		}
	}
	if len(*posts) != 0 {
		t.Errorf("directories triggered POSTs: %+v", *posts)
	}
}

// runExport feeds the records (in the given order) through Export and returns
// the per-record results and the POSTs the mock received.
func runExport(t *testing.T, e *Exporter, records []*integration.Record) []*integration.Result {
	t.Helper()
	in := make(chan *integration.Record)
	out := make(chan *integration.Result)
	var results []*integration.Result
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for r := range out {
			results = append(results, r)
		}
	}()
	go func() {
		for _, r := range records {
			in <- r
		}
		close(in)
	}()
	if err := e.Export(context.Background(), nil, in, out); err != nil {
		t.Fatalf("Export: %v", err)
	}
	wg.Wait()
	return results
}

const (
	historyJSON = `[{"id":300,"watched_at":"2026-02-01T20:00:00.000Z","action":"watch","type":"movie","movie":{"title":"Heat","ids":{"trakt":3}}}]`
	ratingsJSON = `[{"rated_at":"2026-05-01T00:00:00.000Z","rating":9,"type":"movie","movie":{"ids":{"trakt":3}}}]`
	listMeta    = `{"name":"Heists","description":"d","privacy":"private","ids":{"trakt":42,"slug":"heists"}}`
	listItems   = `[{"rank":1,"listed_at":"2026-01-01T00:00:00.000Z","type":"movie","movie":{"ids":{"trakt":3}}}]`
)

func TestExportRestoresAndOrders(t *testing.T) {
	srv, posts := mockAPI(t)
	e := newTestExporter(t, srv.URL, true)

	// Adversarial order: items before their list, history first.
	results := runExport(t, e, []*integration.Record{
		fileRecord("/sync/history/2026.json", historyJSON),
		fileRecord("/lists/heists/items.json", listItems),
		fileRecord("/settings.json", `{"user":{}}`),
		fileRecord("/sync/ratings.json", ratingsJSON),
		fileRecord("/lists/heists/list.json", listMeta),
	})

	if len(results) != 5 {
		t.Fatalf("got %d results, want 5", len(results))
	}
	for _, r := range results {
		if r.Err != nil {
			t.Errorf("record failed: %+v", r)
		}
	}

	var paths []string
	for _, p := range *posts {
		paths = append(paths, p.Path)
	}
	want := []string{"/sync/ratings", "/sync/history", "/users/me/lists", "/users/me/lists/77/items"}
	if fmt.Sprint(paths) != fmt.Sprint(want) {
		t.Fatalf("POST order = %v, want %v", paths, want)
	}

	// History body shape.
	var histBody map[string][]map[string]json.RawMessage
	if err := json.Unmarshal([]byte((*posts)[1].Body), &histBody); err != nil {
		t.Fatal(err)
	}
	if len(histBody["movies"]) != 1 || string(histBody["movies"][0]["ids"]) != `{"trakt":3}` {
		t.Errorf("history POST body = %s", (*posts)[1].Body)
	}
	// List create body must not leak ids.
	if strings.Contains((*posts)[2].Body, `"trakt":42`) {
		t.Errorf("list create body leaks snapshot ids: %s", (*posts)[2].Body)
	}
}

func TestExportHistoryOptOut(t *testing.T) {
	srv, posts := mockAPI(t)
	e := newTestExporter(t, srv.URL, false)

	runExport(t, e, []*integration.Record{
		fileRecord("/sync/history/2026.json", historyJSON),
		fileRecord("/sync/ratings.json", ratingsJSON),
	})

	for _, p := range *posts {
		if p.Path == "/sync/history" {
			t.Errorf("history restored despite restore_history=false")
		}
	}
	if len(*posts) != 1 || (*posts)[0].Path != "/sync/ratings" {
		t.Errorf("posts = %+v, want only /sync/ratings", *posts)
	}
}

func TestExportReusesExistingList(t *testing.T) {
	srv, posts := mockAPI(t)
	e := newTestExporter(t, srv.URL, true)

	runExport(t, e, []*integration.Record{
		fileRecord("/lists/existing/list.json", `{"name":"Existing","ids":{"trakt":1,"slug":"existing"}}`),
		fileRecord("/lists/existing/items.json", listItems),
	})

	var paths []string
	for _, p := range *posts {
		paths = append(paths, p.Path)
	}
	// No create: items go straight to the resolved id 55.
	if fmt.Sprint(paths) != fmt.Sprint([]string{"/users/me/lists/55/items"}) {
		t.Errorf("POSTs = %v, want only items on existing list 55", paths)
	}
}

func TestExportEndpointFailureIsIsolated(t *testing.T) {
	var mu sync.Mutex
	var posts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			mu.Lock()
			posts = append(posts, r.URL.Path)
			mu.Unlock()
			if r.URL.Path == "/sync/collection" {
				w.WriteHeader(420) // free-tier account limit
				return
			}
			fmt.Fprint(w, `{"added":{}}`)
		case r.URL.Path == "/users/settings":
			fmt.Fprint(w, `{"user":{"username":"bob"}}`)
		default:
			fmt.Fprint(w, `[]`)
		}
	}))
	defer srv.Close()
	e := newTestExporter(t, srv.URL, true)

	in := make(chan *integration.Record)
	out := make(chan *integration.Result)
	go func() {
		in <- fileRecord("/sync/collection/movies.json", `[{"collected_at":"2026-01-01T00:00:00.000Z","movie":{"ids":{"trakt":3}}}]`)
		in <- fileRecord("/sync/ratings.json", ratingsJSON)
		in <- fileRecord("/sync/history/2026.json", historyJSON)
		close(in)
	}()
	go func() {
		for range out {
		}
	}()
	err := e.Export(context.Background(), nil, in, out)

	if err == nil || !strings.Contains(err.Error(), "account limit exceeded") {
		t.Errorf("Export error should surface the 420 hint, got: %v", err)
	}
	// Ratings and history must still have been pushed after the collection failure.
	got := map[string]bool{}
	for _, p := range posts {
		got[p] = true
	}
	if !got["/sync/ratings"] || !got["/sync/history"] {
		t.Errorf("endpoints after the failing one were not flushed: %v", posts)
	}
}

func TestExportFillsUpToQuota(t *testing.T) {
	srv, _, added, accepted := cappedServer(t, 3)
	e := newTestExporter(t, srv.URL, false)

	in := make(chan *integration.Record)
	out := make(chan *integration.Result)
	go func() {
		in <- fileRecord("/sync/collection/movies.json", collectionJSON(10))
		close(in)
	}()
	go func() {
		for range out {
		}
	}()
	err := e.Export(context.Background(), nil, in, out)

	if *added != 3 {
		t.Errorf("restored %d items, want exactly the quota (3)", *added)
	}
	if err == nil || !strings.Contains(err.Error(), "3/10 items restored") {
		t.Errorf("error should report the partial fill, got: %v", err)
	}
	// Newest first: days 10, 9, 8 of collectionJSON's 1..10 must survive.
	want := []string{"2026-01-10T00:00:00.000Z", "2026-01-09T00:00:00.000Z", "2026-01-08T00:00:00.000Z"}
	if fmt.Sprint(*accepted) != fmt.Sprint(want) {
		t.Errorf("quota kept %v, want the newest items %v", *accepted, want)
	}
}

func TestExportOnLimitFailIsAtomic(t *testing.T) {
	srv, posts, added, _ := cappedServer(t, 3)
	e := newTestExporter(t, srv.URL, false)
	e.cfg.OnLimit = "fail"

	in := make(chan *integration.Record)
	out := make(chan *integration.Result)
	go func() {
		in <- fileRecord("/sync/collection/movies.json", collectionJSON(10))
		close(in)
	}()
	go func() {
		for range out {
		}
	}()
	err := e.Export(context.Background(), nil, in, out)

	if *added != 0 {
		t.Errorf("on_limit=fail restored %d items, want 0", *added)
	}
	if len(*posts) != 1 {
		t.Errorf("on_limit=fail made %d POSTs, want 1 (no splitting)", len(*posts))
	}
	if err == nil || !strings.Contains(err.Error(), "account limit exceeded") {
		t.Errorf("error should surface the 420, got: %v", err)
	}
}

func TestExportBadFileIsIsolated(t *testing.T) {
	srv, posts := mockAPI(t)
	e := newTestExporter(t, srv.URL, true)

	results := runExport(t, e, []*integration.Record{
		fileRecord("/sync/ratings.json", `{not json`),
		fileRecord("/sync/watchlist.json", `[{"listed_at":"2026-03-03T00:00:00.000Z","type":"movie","movie":{"ids":{"trakt":12}}}]`),
	})

	var failed int
	for _, r := range results {
		if r.Err != nil {
			failed++
		}
	}
	if failed != 1 {
		t.Errorf("%d records failed, want exactly 1 (the corrupt one)", failed)
	}
	if len(*posts) != 1 || (*posts)[0].Path != "/sync/watchlist" {
		t.Errorf("posts = %+v, want only /sync/watchlist", *posts)
	}
}
