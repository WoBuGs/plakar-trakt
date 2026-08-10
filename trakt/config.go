package trakt

import (
	"fmt"
	"net/url"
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
	// RestoreHistory gates the (append-only, duplicate-prone) restore of
	// /sync/history by the exporter.
	RestoreHistory bool
	// GetRPS / PostRPS override the request rates (tests only; 0 = defaults).
	GetRPS  float64
	PostRPS float64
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
		RestoreHistory: true,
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
		return nil, fmt.Errorf("missing required config key token_file (run trakt-auth login to create it)")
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

	return cfg, nil
}
