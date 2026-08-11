package trakt

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRevoke(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/revoke" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	tok := baseState(time.Now().Add(6 * 24 * time.Hour))
	if err := Revoke(context.Background(), srv.Client(), srv.URL, tok); err != nil {
		t.Fatal(err)
	}
	if got["token"] != tok.AccessToken || got["client_id"] != "cid" || got["client_secret"] != "csecret" {
		t.Errorf("revoke body = %v", got)
	}
}

func TestRevokeFailureSurfaces(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	tok := baseState(time.Now().Add(6 * 24 * time.Hour))
	if err := Revoke(context.Background(), srv.Client(), srv.URL, tok); err == nil {
		t.Error("expected an error on non-200 revoke")
	}
}
