package trakt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// RefreshMargin is how long before expiry a token is refreshed. Trakt access
// tokens live 7 days; refreshing 48h early means a couple of missed scheduled
// runs never break the chain.
const RefreshMargin = 48 * time.Hour

// recentRotation is the window within which a token freshly written by another
// process is trusted instead of being force-refreshed again (the 401 that
// triggered the force was for the pre-rotation token).
const recentRotation = time.Minute

// TokenState is the persisted OAuth state. The file is self-contained: it
// carries the client credentials too, so the plakar source config needs no
// secret, only the file path.
type TokenState struct {
	Version      int       `json:"version"`
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret"`
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type"`
	RefreshToken string    `json:"refresh_token"`
	Scope        string    `json:"scope"`
	CreatedAt    int64     `json:"created_at"`  // unix seconds, from the Trakt response
	ExpiresIn    int64     `json:"expires_in"`  // seconds, from the Trakt response
	ObtainedAt   time.Time `json:"obtained_at"` // local wall clock at write time
}

func (t *TokenState) ExpiresAt() time.Time {
	return time.Unix(t.CreatedAt+t.ExpiresIn, 0)
}

func (t *TokenState) NeedsRefresh(margin time.Duration) bool {
	return time.Now().After(t.ExpiresAt().Add(-margin))
}

// tokenResponse is the body of a successful /oauth/token or
// /oauth/device/token response.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	CreatedAt    int64  `json:"created_at"`
}

func (r *tokenResponse) toState(clientID, clientSecret string) *TokenState {
	return &TokenState{
		Version:      1,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		AccessToken:  r.AccessToken,
		TokenType:    r.TokenType,
		RefreshToken: r.RefreshToken,
		Scope:        r.Scope,
		CreatedAt:    r.CreatedAt,
		ExpiresIn:    r.ExpiresIn,
		ObtainedAt:   time.Now(),
	}
}

// TokenStore reads, refreshes and atomically rewrites the token state file.
// Trakt refresh tokens are single-use: every refresh returns a new
// access+refresh pair and invalidates the old refresh token immediately, so
// all mutation goes through an exclusive flock with a re-read, and writes are
// atomic (tmp + rename).
type TokenStore struct {
	Path string
	Base string       // API base URL
	HC   *http.Client // nil = http.DefaultClient
}

func (s *TokenStore) hc() *http.Client {
	if s.HC != nil {
		return s.HC
	}
	return http.DefaultClient
}

func (s *TokenStore) Load() (*TokenState, error) {
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return nil, fmt.Errorf("read token file: %w", err)
	}
	var t TokenState
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("parse token file %s: %w", s.Path, err)
	}
	if t.AccessToken == "" || t.RefreshToken == "" || t.ClientID == "" || t.ClientSecret == "" {
		return nil, fmt.Errorf("token file %s is incomplete (re-run trakt-auth login)", s.Path)
	}
	return &t, nil
}

// LoadClient returns the client credentials stored in the token file without
// requiring live tokens: an expired or consumed file still identifies the
// application, so a new login can reuse it. A missing file yields an error
// matching fs.ErrNotExist.
func (s *TokenStore) LoadClient() (id, secret string, err error) {
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return "", "", err
	}
	var t TokenState
	if err := json.Unmarshal(data, &t); err != nil {
		return "", "", fmt.Errorf("parse token file %s: %w", s.Path, err)
	}
	return t.ClientID, t.ClientSecret, nil
}

// Save writes the state atomically with 0600 permissions: tmp file in the same
// directory, fsync, rename over the target, fsync the directory.
func (s *TokenStore) Save(t *TokenState) error {
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(s.Path)
	tmp, err := os.OpenFile(s.Path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("write token file: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write token file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync token file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close token file: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.Path); err != nil {
		return fmt.Errorf("rename token file: %w", err)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// WithLock runs fn under an exclusive flock on Path+".lock", serializing token
// rotation across concurrent processes.
func (s *TokenStore) WithLock(fn func() error) error {
	lock, err := os.OpenFile(s.Path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open token lock: %w", err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return fmt.Errorf("lock token file: %w", err)
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	return fn()
}

// EnsureFresh returns a token valid for at least RefreshMargin, refreshing and
// persisting it if needed. With force set (after a 401), the token is rotated
// even if it does not look expired — unless another process rotated it within
// the last minute, in which case the fresh on-disk state is trusted.
//
// The single-use refresh token makes the re-read under lock essential: a
// concurrent process may have already rotated the pair while we waited.
func (s *TokenStore) EnsureFresh(ctx context.Context, force bool) (*TokenState, error) {
	tok, err := s.Load()
	if err != nil {
		return nil, err
	}
	if !force && !tok.NeedsRefresh(RefreshMargin) {
		return tok, nil
	}

	var out *TokenState
	err = s.WithLock(func() error {
		tok, err := s.Load()
		if err != nil {
			return err
		}
		if !force && !tok.NeedsRefresh(RefreshMargin) {
			out = tok
			return nil
		}
		if force && time.Since(tok.ObtainedAt) < recentRotation {
			out = tok
			return nil
		}
		fresh, err := s.refresh(ctx, tok)
		if err != nil {
			return err
		}
		if err := s.Save(fresh); err != nil {
			return err
		}
		out = fresh
		return nil
	})
	return out, err
}

func (s *TokenStore) refresh(ctx context.Context, tok *TokenState) (*TokenState, error) {
	body, _ := json.Marshal(map[string]string{
		"refresh_token": tok.RefreshToken,
		"client_id":     tok.ClientID,
		"client_secret": tok.ClientSecret,
		"redirect_uri":  "urn:ietf:wg:oauth:2.0:oob",
		"grant_type":    "refresh_token",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Base+"/oauth/token", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.hc().Do(req)
	if err != nil {
		return nil, fmt.Errorf("refresh token: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	switch {
	case resp.StatusCode == http.StatusOK:
		var tr tokenResponse
		if err := json.Unmarshal(data, &tr); err != nil {
			return nil, fmt.Errorf("refresh token: parse response: %w", err)
		}
		return tr.toState(tok.ClientID, tok.ClientSecret), nil
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized:
		return nil, fmt.Errorf("refresh token rejected (%d %s): the refresh chain is broken, re-run trakt-auth login", resp.StatusCode, bytes.TrimSpace(data))
	default:
		return nil, fmt.Errorf("refresh token: unexpected status %d: %s", resp.StatusCode, bytes.TrimSpace(data))
	}
}
