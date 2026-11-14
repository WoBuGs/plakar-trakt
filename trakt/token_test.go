package trakt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func writeState(t *testing.T, path string, tok *TokenState) {
	t.Helper()
	store := &TokenStore{Path: path}
	if err := store.Save(tok); err != nil {
		t.Fatal(err)
	}
}

func baseState(expiresAt time.Time) *TokenState {
	return &TokenState{
		Version:      1,
		ClientID:     "cid",
		ClientSecret: "csecret",
		AccessToken:  "access-0",
		TokenType:    "bearer",
		RefreshToken: "refresh-0",
		Scope:        "public",
		CreatedAt:    expiresAt.Add(-7 * 24 * time.Hour).Unix(),
		ExpiresIn:    int64(7 * 24 * time.Hour / time.Second),
		ObtainedAt:   time.Now().Add(-time.Hour),
	}
}

// refreshServer simulates Trakt's single-use refresh tokens: only the current
// token is accepted, each grant rotates the pair.
type refreshServer struct {
	mu      sync.Mutex
	current string
	serial  int
	calls   atomic.Int64
	*httptest.Server
}

func newRefreshServer(t *testing.T) *refreshServer {
	rs := &refreshServer{current: "refresh-0"}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			http.NotFound(w, r)
			return
		}
		rs.calls.Add(1)
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)

		rs.mu.Lock()
		defer rs.mu.Unlock()
		if body["refresh_token"] != rs.current || body["client_id"] != "cid" || body["client_secret"] != "csecret" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"invalid_grant","error_description":"session not found"}`)
			return
		}
		rs.serial++
		rs.current = fmt.Sprintf("refresh-%d", rs.serial)
		json.NewEncoder(w).Encode(tokenResponse{
			AccessToken:  fmt.Sprintf("access-%d", rs.serial),
			TokenType:    "bearer",
			ExpiresIn:    int64(7 * 24 * time.Hour / time.Second),
			RefreshToken: rs.current,
			Scope:        "public",
			CreatedAt:    time.Now().Unix(),
		})
	}))
	t.Cleanup(rs.Close)
	return rs
}

func TestSaveLoadRoundtripAndPerms(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token.json")
	tok := baseState(time.Now().Add(6 * 24 * time.Hour))
	writeState(t, path, tok)

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("token file permissions = %o, want 600", perm)
	}

	got, err := (&TokenStore{Path: path}).Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != tok.AccessToken || got.RefreshToken != tok.RefreshToken || got.ClientID != tok.ClientID {
		t.Errorf("roundtrip mismatch: got %+v want %+v", got, tok)
	}
}

func TestLoadClientIgnoresTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token.json")
	tok := baseState(time.Now().Add(-time.Hour)) // expired
	tok.AccessToken, tok.RefreshToken = "", ""   // and consumed
	writeState(t, path, tok)

	store := &TokenStore{Path: path}
	if _, err := store.Load(); err == nil {
		t.Fatal("Load accepted a token file without tokens")
	}
	id, secret, err := store.LoadClient()
	if err != nil {
		t.Fatal(err)
	}
	if id != "cid" || secret != "csecret" {
		t.Errorf("LoadClient = %q, %q; want cid, csecret", id, secret)
	}
}

func TestLoadClientMissingFile(t *testing.T) {
	store := &TokenStore{Path: filepath.Join(t.TempDir(), "absent.json")}
	if _, _, err := store.LoadClient(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("LoadClient on a missing file: err = %v, want fs.ErrNotExist", err)
	}
}

func TestEnsureFreshNoopWhenValid(t *testing.T) {
	rs := newRefreshServer(t)
	path := filepath.Join(t.TempDir(), "token.json")
	writeState(t, path, baseState(time.Now().Add(6*24*time.Hour)))

	store := &TokenStore{Path: path, Base: rs.URL}
	tok, err := store.EnsureFresh(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "access-0" {
		t.Errorf("token rotated unexpectedly: %s", tok.AccessToken)
	}
	if n := rs.calls.Load(); n != 0 {
		t.Errorf("refresh endpoint called %d times, want 0", n)
	}
}

func TestEnsureFreshRotatesNearExpiry(t *testing.T) {
	rs := newRefreshServer(t)
	path := filepath.Join(t.TempDir(), "token.json")
	// Expires within the margin.
	writeState(t, path, baseState(time.Now().Add(time.Hour)))

	store := &TokenStore{Path: path, Base: rs.URL}
	tok, err := store.EnsureFresh(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "access-1" || tok.RefreshToken != "refresh-1" {
		t.Errorf("got pair (%s, %s), want rotated pair 1", tok.AccessToken, tok.RefreshToken)
	}
	// Rotation must be persisted, with client creds carried forward.
	onDisk, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.RefreshToken != "refresh-1" || onDisk.ClientSecret != "csecret" {
		t.Errorf("persisted state not rotated: %+v", onDisk)
	}
}

func TestEnsureFreshConcurrentSingleRotation(t *testing.T) {
	rs := newRefreshServer(t)
	path := filepath.Join(t.TempDir(), "token.json")
	writeState(t, path, baseState(time.Now().Add(time.Hour)))

	store := &TokenStore{Path: path, Base: rs.URL}
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	toks := make([]*TokenState, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Separate stores = separate lock fds, like separate processes.
			s := &TokenStore{Path: path, Base: rs.URL}
			toks[i], errs[i] = s.EnsureFresh(context.Background(), false)
		}()
	}
	wg.Wait()

	for i := range n {
		if errs[i] != nil {
			t.Fatalf("goroutine %d: %v", i, errs[i])
		}
		if toks[i].RefreshToken != "refresh-1" {
			t.Errorf("goroutine %d got %s, want refresh-1", i, toks[i].RefreshToken)
		}
	}
	if calls := rs.calls.Load(); calls != 1 {
		t.Errorf("refresh endpoint called %d times, want exactly 1 (single-use refresh token)", calls)
	}
	_ = store
}

func TestEnsureFreshForceTrustsRecentRotation(t *testing.T) {
	rs := newRefreshServer(t)
	path := filepath.Join(t.TempDir(), "token.json")
	tok := baseState(time.Now().Add(6 * 24 * time.Hour))
	tok.ObtainedAt = time.Now() // just rotated by "another process"
	writeState(t, path, tok)

	store := &TokenStore{Path: path, Base: rs.URL}
	got, err := store.EnsureFresh(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "access-0" || rs.calls.Load() != 0 {
		t.Errorf("force-refresh did not trust the fresh on-disk token (calls=%d)", rs.calls.Load())
	}
}

func TestEnsureFreshInvalidGrant(t *testing.T) {
	rs := newRefreshServer(t)
	path := filepath.Join(t.TempDir(), "token.json")
	st := baseState(time.Now().Add(time.Hour))
	st.RefreshToken = "already-spent"
	writeState(t, path, st)

	store := &TokenStore{Path: path, Base: rs.URL}
	_, err := store.EnsureFresh(context.Background(), false)
	if err == nil || !strings.Contains(err.Error(), "trakt-auth login") {
		t.Errorf("want an error advising to re-run trakt-auth login, got: %v", err)
	}
}
