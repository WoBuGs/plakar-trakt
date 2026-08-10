package trakt

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestParseConfigDefaultsTokenFileToUserConfigDir(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg, err := ParseConfig(map[string]string{"location": "trakt://me"})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join("plakar-trakt", "token.json")
	if !strings.HasSuffix(cfg.TokenFile, want) {
		t.Errorf("TokenFile = %q, want suffix %q", cfg.TokenFile, want)
	}
}

func TestParseConfigHistoryRestoreOffByDefault(t *testing.T) {
	cfg, err := ParseConfig(map[string]string{"location": "trakt://me", "token_file": "/tmp/t.json"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RestoreHistory {
		t.Error("RestoreHistory must default to false (append-only endpoint, duplicate plays)")
	}
}

func TestParseConfigRejectsForeignProfiles(t *testing.T) {
	for _, loc := range []string{"trakt://someoneelse", "http://api.trakt.tv", "trakt://me/extra"} {
		if _, err := ParseConfig(map[string]string{"location": loc, "token_file": "/tmp/t.json"}); err == nil {
			t.Errorf("ParseConfig(%q) accepted, want error", loc)
		}
	}
	for _, loc := range []string{"trakt://me", "trakt://", "trakt://me/", ""} {
		if _, err := ParseConfig(map[string]string{"location": loc, "token_file": "/tmp/t.json"}); err != nil {
			t.Errorf("ParseConfig(%q) rejected: %v", loc, err)
		}
	}
}
