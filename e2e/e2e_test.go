//go:build e2e

// Package e2e runs an in-process backup+restore round trip: the importer's
// record stream is fed straight into the exporter, both talking to the
// mocktrakt fake API. Run with:
//
//	go test -tags e2e -v ./e2e
package e2e

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	integration "github.com/PlakarKorp/integration-sdk"

	"github.com/wobugs/plakar-trakt/e2e/mocktrakt"
	"github.com/wobugs/plakar-trakt/exporter"
	"github.com/wobugs/plakar-trakt/importer"
	"github.com/wobugs/plakar-trakt/trakt"
)

func TestRoundTrip(t *testing.T) {
	var mu sync.Mutex
	var postPaths []string
	srv := httptest.NewServer(mocktrakt.Handler(func(path, body string) {
		mu.Lock()
		postPaths = append(postPaths, path)
		mu.Unlock()
	}))
	defer srv.Close()

	tokenFile := filepath.Join(t.TempDir(), "token.json")
	store := &trakt.TokenStore{Path: tokenFile}
	if err := store.Save(&trakt.TokenState{
		Version: 1, ClientID: "cid", ClientSecret: "cs",
		AccessToken: "e2e-access", TokenType: "bearer", RefreshToken: "e2e-refresh", Scope: "public",
		CreatedAt: time.Now().Unix(), ExpiresIn: 604800, ObtainedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	config := map[string]string{
		"location":        "trakt://me",
		"token_file":      tokenFile,
		"api_url":         srv.URL,
		"restore_history": "true", // the round trip asserts the history push
	}
	ctx := context.Background()

	imp, err := importer.NewImporter(ctx, nil, "trakt", config)
	if err != nil {
		t.Fatal(err)
	}
	defer imp.Close(ctx)
	if err := imp.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	exp, err := exporter.NewExporter(ctx, nil, "trakt", config)
	if err != nil {
		t.Fatal(err)
	}
	defer exp.Close(ctx)

	records := make(chan *integration.Record)
	results := make(chan *integration.Result)

	var wg sync.WaitGroup
	var importErr, exportErr error
	var failures []string

	wg.Add(3)
	go func() {
		defer wg.Done()
		_, importErr = imp.Import(ctx, records, nil)
	}()
	go func() {
		defer wg.Done()
		exportErr = exp.Export(ctx, nil, records, results)
	}()
	go func() {
		defer wg.Done()
		for r := range results {
			if r.Err != nil {
				failures = append(failures, r.Record.Pathname+": "+r.Err.Error())
			}
		}
	}()
	wg.Wait()

	if importErr != nil {
		t.Fatalf("Import: %v", importErr)
	}
	if exportErr != nil {
		t.Fatalf("Export: %v", exportErr)
	}
	if len(failures) != 0 {
		t.Fatalf("failed records:\n%s", strings.Join(failures, "\n"))
	}

	want := map[string]bool{
		"/sync/history":            false,
		"/sync/ratings":            false,
		"/sync/watchlist":          false,
		"/users/me/lists/42/items": false, // list resolved by slug, not recreated
	}
	for _, p := range postPaths {
		if p == "/users/me/lists" {
			t.Errorf("list was recreated instead of being resolved by slug")
		}
		if _, ok := want[p]; ok {
			want[p] = true
		}
	}
	for p, seen := range want {
		if !seen {
			t.Errorf("no POST to %s (posts: %v)", p, postPaths)
		}
	}
}
