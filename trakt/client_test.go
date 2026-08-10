package trakt

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func newTestClient(t *testing.T, base string) *Client {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token.json")
	writeState(t, path, baseState(time.Now().Add(6*24*time.Hour)))
	cfg, err := ParseConfig(map[string]string{
		"location":   "trakt://me",
		"token_file": path,
		"api_url":    base,
	})
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(cfg)
	// Tests exercise ordering, not wall time.
	c.getLim.SetLimit(1000)
	c.postLim.SetLimit(1000)
	return c
}

func TestGetSendsRequiredHeaders(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	var out json.RawMessage
	if err := c.Get(context.Background(), "/users/settings", &out); err != nil {
		t.Fatal(err)
	}
	for header, want := range map[string]string{
		"Content-Type":      "application/json",
		"Trakt-Api-Version": "2",
		"Trakt-Api-Key":     "cid",
		"Authorization":     "Bearer access-0",
	} {
		if v := got.Get(header); v != want {
			t.Errorf("header %s = %q, want %q", header, v, want)
		}
	}
	if ua := got.Get("User-Agent"); ua == "" || ua == "Go-http-client/1.1" {
		t.Errorf("User-Agent not set: %q", ua)
	}
}

func TestGetAllPaginates(t *testing.T) {
	const pages = 3
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		if limit := r.URL.Query().Get("limit"); limit != "100" {
			t.Errorf("limit = %s, want 100", limit)
		}
		w.Header().Set("X-Pagination-Page-Count", fmt.Sprint(pages))
		fmt.Fprintf(w, `[{"page":%s}]`, page)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	items, err := c.GetAll(context.Background(), "/sync/history", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != pages {
		t.Fatalf("got %d items, want %d", len(items), pages)
	}
	if string(items[2]) != `{"page":3}` {
		t.Errorf("last item = %s", items[2])
	}
}

func TestGetAllSinglePageWithoutHeaders(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `[{"a":1},{"a":2}]`)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	items, err := c.GetAll(context.Background(), "/sync/watchlist", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || calls.Load() != 1 {
		t.Errorf("items=%d calls=%d, want 2 items in 1 call", len(items), calls.Load())
	}
}

func TestRetryAfterOn429(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	var out json.RawMessage
	if err := c.Get(context.Background(), "/sync/ratings", &out); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Errorf("calls = %d, want 2 (one 429, one retry)", calls.Load())
	}
}

func TestRefreshAndRetryOn401(t *testing.T) {
	var apiCalls atomic.Int64
	rotated := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			rotated = true
			json.NewEncoder(w).Encode(tokenResponse{
				AccessToken:  "access-1",
				TokenType:    "bearer",
				ExpiresIn:    int64(7 * 24 * time.Hour / time.Second),
				RefreshToken: "refresh-1",
				Scope:        "public",
				CreatedAt:    time.Now().Unix(),
			})
			return
		}
		apiCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer access-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	var out json.RawMessage
	if err := c.Get(context.Background(), "/users/settings", &out); err != nil {
		t.Fatal(err)
	}
	if !rotated || apiCalls.Load() != 2 {
		t.Errorf("rotated=%v apiCalls=%d, want a refresh and exactly one retry", rotated, apiCalls.Load())
	}
}
