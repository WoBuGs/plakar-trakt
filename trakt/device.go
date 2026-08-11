package trakt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// DeviceCode is the response of POST /oauth/device/code.
type DeviceCode struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_url"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

func postJSON(ctx context.Context, hc *http.Client, url string, body any) (*http.Response, []byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp, out, nil
}

// RequestDeviceCode starts the OAuth device flow.
func RequestDeviceCode(ctx context.Context, hc *http.Client, base, clientID string) (*DeviceCode, error) {
	resp, data, err := postJSON(ctx, hc, base+"/oauth/device/code", map[string]string{"client_id": clientID})
	if err != nil {
		return nil, fmt.Errorf("request device code: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("request device code: status %d: %s", resp.StatusCode, bytes.TrimSpace(data))
	}
	var dc DeviceCode
	if err := json.Unmarshal(data, &dc); err != nil {
		return nil, fmt.Errorf("request device code: parse response: %w", err)
	}
	if dc.Interval < 1 {
		dc.Interval = 5
	}
	return &dc, nil
}

// Revoke invalidates the access token via POST /oauth/revoke.
func Revoke(ctx context.Context, hc *http.Client, base string, tok *TokenState) error {
	resp, data, err := postJSON(ctx, hc, base+"/oauth/revoke", map[string]string{
		"token":         tok.AccessToken,
		"client_id":     tok.ClientID,
		"client_secret": tok.ClientSecret,
	})
	if err != nil {
		return fmt.Errorf("revoke token: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("revoke token: status %d: %s", resp.StatusCode, bytes.TrimSpace(data))
	}
	return nil
}

// PollDeviceToken polls POST /oauth/device/token until the user approves the
// device code, it expires, or ctx is cancelled. On success the returned state
// carries the client credentials, ready to be saved by a TokenStore.
func PollDeviceToken(ctx context.Context, hc *http.Client, base, clientID, clientSecret string, dc *DeviceCode) (*TokenState, error) {
	interval := time.Duration(dc.Interval) * time.Second
	deadline := time.Now().Add(time.Duration(dc.ExpiresIn) * time.Second)

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("device code expired before authorization, run login again")
		}

		resp, data, err := postJSON(ctx, hc, base+"/oauth/device/token", map[string]string{
			"code":          dc.DeviceCode,
			"client_id":     clientID,
			"client_secret": clientSecret,
		})
		if err != nil {
			return nil, fmt.Errorf("poll device token: %w", err)
		}
		switch resp.StatusCode {
		case http.StatusOK:
			var tr tokenResponse
			if err := json.Unmarshal(data, &tr); err != nil {
				return nil, fmt.Errorf("poll device token: parse response: %w", err)
			}
			return tr.toState(clientID, clientSecret), nil
		case http.StatusBadRequest: // pending, keep polling
		case http.StatusTooManyRequests: // polling too fast
			interval += time.Second
		case http.StatusNotFound:
			return nil, fmt.Errorf("device code not found: wrong client_id?")
		case http.StatusConflict:
			return nil, fmt.Errorf("device code already approved")
		case http.StatusGone:
			return nil, fmt.Errorf("device code expired, run login again")
		case http.StatusTeapot:
			return nil, fmt.Errorf("authorization denied by user")
		default:
			return nil, fmt.Errorf("poll device token: unexpected status %d: %s", resp.StatusCode, bytes.TrimSpace(data))
		}
	}
}
