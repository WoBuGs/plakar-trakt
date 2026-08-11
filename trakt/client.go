package trakt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const maxAttempts = 4

// ErrAccountLimit marks an HTTP 420 response: the write would push the
// account past a free-tier cap. Detect it with errors.Is.
var ErrAccountLimit = errors.New("account limit exceeded (HTTP 420) — free accounts cap collection, watchlist and list sizes; Trakt VIP lifts these limits")

// Client is an authenticated, rate-limited Trakt API client shared by the
// importer, the exporter and trakt-auth. It transparently keeps the OAuth
// token fresh via the TokenStore.
type Client struct {
	base    string
	hc      *http.Client
	store   *TokenStore
	ua      string
	getLim  *rate.Limiter
	postLim *rate.Limiter

	mu  sync.Mutex
	tok *TokenState
}

func NewClient(cfg *Config) *Client {
	hc := &http.Client{Timeout: 60 * time.Second}
	// Authed GET budget is 1000/5min; 3/s keeps a full-profile backup fast
	// while staying well inside it. POST/PUT/DELETE are hard-limited to 1/s.
	getRPS, postRPS := 3.0, 1.0
	if cfg.GetRPS > 0 {
		getRPS = cfg.GetRPS
	}
	if cfg.PostRPS > 0 {
		postRPS = cfg.PostRPS
	}
	return &Client{
		base:    cfg.APIURL,
		hc:      hc,
		store:   &TokenStore{Path: cfg.TokenFile, Base: cfg.APIURL, HC: hc},
		ua:      "plakar-trakt/" + Version + " (+https://github.com/wobugs/plakar-trakt)",
		getLim:  rate.NewLimiter(rate.Limit(getRPS), 3),
		postLim: rate.NewLimiter(rate.Limit(postRPS), 1),
	}
}

// EnsureFresh loads (and refreshes if needed) the token. Called by Ping so
// every plakar run rotates the token well before its 7-day expiry.
func (c *Client) EnsureFresh(ctx context.Context) error {
	tok, err := c.store.EnsureFresh(ctx, false)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.tok = tok
	c.mu.Unlock()
	return nil
}

func (c *Client) token(ctx context.Context, force bool) (*TokenState, error) {
	c.mu.Lock()
	tok := c.tok
	c.mu.Unlock()
	if tok != nil && !force {
		return tok, nil
	}
	tok, err := c.store.EnsureFresh(ctx, force)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.tok = tok
	c.mu.Unlock()
	return tok, nil
}

// do performs one authenticated JSON request with rate limiting and retries:
// a single forced token refresh on 401, Retry-After on 429, and backoff on 5xx.
func (c *Client) do(ctx context.Context, method, pathq string, body any) ([]byte, http.Header, error) {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
	}
	lim := c.getLim
	if method != http.MethodGet {
		lim = c.postLim
	}

	refreshed := false
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		tok, err := c.token(ctx, false)
		if err != nil {
			return nil, nil, err
		}
		if err := lim.Wait(ctx); err != nil {
			return nil, nil, err
		}

		var reqBody io.Reader
		if payload != nil {
			reqBody = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.base+pathq, reqBody)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", c.ua)
		req.Header.Set("trakt-api-version", "2")
		req.Header.Set("trakt-api-key", tok.ClientID)
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)

		resp, err := c.hc.Do(req)
		if err != nil {
			if attempt >= maxAttempts {
				return nil, nil, fmt.Errorf("%s %s: %w", method, pathq, err)
			}
			time.Sleep(backoff)
			backoff *= 2
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()

		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			return data, resp.Header, nil
		case resp.StatusCode == http.StatusUnauthorized && !refreshed:
			refreshed = true
			if _, err := c.token(ctx, true); err != nil {
				return nil, nil, err
			}
			continue
		case resp.StatusCode == http.StatusTooManyRequests && attempt < maxAttempts:
			wait := backoff
			if s := resp.Header.Get("Retry-After"); s != "" {
				if n, err := strconv.Atoi(s); err == nil {
					wait = time.Duration(n) * time.Second
				}
			}
			if wait > time.Minute {
				wait = time.Minute
			}
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(wait):
			}
			continue
		case resp.StatusCode >= 500 && attempt < maxAttempts:
			time.Sleep(backoff)
			backoff *= 2
			continue
		case resp.StatusCode == 420:
			return nil, nil, fmt.Errorf("%s %s: %w", method, pathq, ErrAccountLimit)
		default:
			return nil, nil, fmt.Errorf("%s %s: status %d: %s", method, pathq, resp.StatusCode, bytes.TrimSpace(data))
		}
	}
}

// Get fetches path and decodes the JSON response into out (which may be a
// *json.RawMessage or any struct).
func (c *Client) Get(ctx context.Context, path string, out any) error {
	data, _, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// GetAll fetches every page of a paginated array endpoint. Endpoints that
// ignore pagination (no X-Pagination-Page-Count header) return after one
// request. A nil error with zero items means the account section is empty.
func (c *Client) GetAll(ctx context.Context, path string, limit int) ([]json.RawMessage, error) {
	sep := "?"
	if u, err := url.Parse(path); err == nil && u.RawQuery != "" {
		sep = "&"
	}

	var items []json.RawMessage
	for page := 1; ; page++ {
		pathq := fmt.Sprintf("%s%spage=%d&limit=%d", path, sep, page, limit)
		data, hdr, err := c.do(ctx, http.MethodGet, pathq, nil)
		if err != nil {
			return nil, err
		}
		var pageItems []json.RawMessage
		if err := json.Unmarshal(data, &pageItems); err != nil {
			return nil, fmt.Errorf("GET %s: parse response: %w", pathq, err)
		}
		items = append(items, pageItems...)

		pageCount, err := strconv.Atoi(hdr.Get("X-Pagination-Page-Count"))
		if err != nil || page >= pageCount {
			return items, nil
		}
	}
}

// Post sends body to path and, when out is non-nil, decodes the response.
func (c *Client) Post(ctx context.Context, path string, body, out any) error {
	data, _, err := c.do(ctx, http.MethodPost, path, body)
	if err != nil {
		return err
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// AccountStatus is the subset of /users/settings the CLI reports: identity,
// VIP flag and the account's write quotas (which gate restores into it).
type AccountStatus struct {
	Username string
	VIP      bool
	Limits   map[string]map[string]int64
}

// Status refreshes the token if needed and fetches the account status.
func (c *Client) Status(ctx context.Context) (*AccountStatus, error) {
	if err := c.EnsureFresh(ctx); err != nil {
		return nil, err
	}
	var settings struct {
		User struct {
			Username string `json:"username"`
			VIP      bool   `json:"vip"`
		} `json:"user"`
		Limits map[string]map[string]int64 `json:"limits"`
	}
	if err := c.Get(ctx, "/users/settings", &settings); err != nil {
		return nil, err
	}
	return &AccountStatus{Username: settings.User.Username, VIP: settings.User.VIP, Limits: settings.Limits}, nil
}

// Ping probes the API and returns the authenticated username.
func (c *Client) Ping(ctx context.Context) (string, error) {
	st, err := c.Status(ctx)
	if err != nil {
		return "", err
	}
	return st.Username, nil
}
