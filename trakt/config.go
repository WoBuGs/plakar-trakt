package trakt

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
)

// Version is the connector version, reported in the User-Agent header.
const Version = "v0.1.0"

// DefaultBase is the production Trakt API endpoint.
const DefaultBase = "https://api.trakt.tv"

// DefaultPageLimit is the page size used for paginated endpoints. Trakt
// documents no hard maximum; 100 is safe everywhere.
const DefaultPageLimit = 100

// Config is the parsed connector configuration, built from the config map
// plakar hands to the importer/exporter constructor. The map contains the
// "location" URI plus any key=value pairs given to `plakar source add`.
type Config struct {
	// Location is the normalized location URI, always "trakt://me" in v1.
	Location string
	// TokenFile is the path of the OAuth token state file (required).
	TokenFile string
	// ClientID / ClientSecret override the values stored in the token file.
	ClientID     string
	ClientSecret string
	// APIURL overrides the API base URL (tests and mock end-to-end runs).
	APIURL string
	// Limit is the page size for paginated GET endpoints.
	Limit int
	// RestoreHistory gates the restore of /sync/history by the exporter.
	// Off by default: Trakt's history endpoint is append-only, so restoring
	// into an account that already has plays would duplicate them.
	RestoreHistory bool
	// OnLimit picks the exporter behavior when a write hits a free-tier cap
	// (HTTP 420): "fill" (default) retries with smaller batches to fill the
	// account up to its quota; "fail" gives up on the endpoint at once.
	OnLimit string
	// GetRPS / PostRPS override the request rates (tests only; 0 = defaults).
	GetRPS  float64
	PostRPS float64
}

// DefaultTokenFile returns the per-user default token path,
// $XDG_CONFIG_HOME/plakar-trakt/token.json (~/.config/plakar-trakt/token.json).
func DefaultTokenFile() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("cannot resolve the user config dir (set token_file explicitly): %w", err)
	}
	return filepath.Join(dir, "plakar-trakt", "token.json"), nil
}

// ParseConfig validates the connector config map. Only the "me" profile is
// supported as a location in v1: bare "trakt://" is normalized to "trakt://me".
func ParseConfig(config map[string]string) (*Config, error) {
	cfg := &Config{
		Location:       "trakt://me",
		TokenFile:      config["token_file"],
		ClientID:       config["client_id"],
		ClientSecret:   config["client_secret"],
		APIURL:         config["api_url"],
		Limit:          DefaultPageLimit,
		RestoreHistory: false,
		OnLimit:        "fill",
	}

	location := config["location"]
	if location != "" {
		u, err := url.Parse(location)
		if err != nil {
			return nil, fmt.Errorf("invalid location %q: %w", location, err)
		}
		if u.Scheme != "trakt" {
			return nil, fmt.Errorf("invalid location %q: scheme must be trakt://", location)
		}
		if (u.Host != "" && u.Host != "me") || (u.Path != "" && u.Path != "/") {
			return nil, fmt.Errorf("invalid location %q: only trakt://me is supported", location)
		}
	}

	if cfg.TokenFile == "" {
		def, err := DefaultTokenFile()
		if err != nil {
			return nil, err
		}
		cfg.TokenFile = def
	}
	if cfg.APIURL == "" {
		cfg.APIURL = DefaultBase
	}

	if v, ok := config["limit"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			return nil, fmt.Errorf("invalid limit %q: must be an integer between 1 and 1000", v)
		}
		cfg.Limit = n
	}
	if v, ok := config["restore_history"]; ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid restore_history %q: must be a boolean", v)
		}
		cfg.RestoreHistory = b
	}
	if v, ok := config["on_limit"]; ok {
		if v != "fill" && v != "fail" {
			return nil, fmt.Errorf("invalid on_limit %q: must be fill or fail", v)
		}
		cfg.OnLimit = v
	}

	return cfg, nil
}
