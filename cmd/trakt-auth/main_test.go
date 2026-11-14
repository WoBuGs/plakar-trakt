package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wobugs/plakar-trakt/trakt"
)

// storeWith returns a token store whose file holds only client credentials,
// like a file whose tokens have expired or been consumed. id == "" means no
// file at all.
func storeWith(t *testing.T, id, secret string) *trakt.TokenStore {
	t.Helper()
	store := &trakt.TokenStore{Path: filepath.Join(t.TempDir(), "token.json")}
	if id != "" {
		if err := store.Save(&trakt.TokenState{Version: 1, ClientID: id, ClientSecret: secret}); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

// scripted answers prompts from a map keyed by prompt, recording each call.
type scripted struct {
	answers map[string]string
	asked   []string
	hidden  map[string]bool
}

func (s *scripted) ask(prompt string, hidden bool) (string, error) {
	s.asked = append(s.asked, prompt)
	if s.hidden == nil {
		s.hidden = map[string]bool{}
	}
	s.hidden[prompt] = hidden
	return s.answers[prompt] + "\n", nil
}

func noPrompt(t *testing.T) askFunc {
	return func(prompt string, hidden bool) (string, error) {
		t.Fatalf("unexpected prompt %q", prompt)
		return "", nil
	}
}

func TestResolveClientFlagsWin(t *testing.T) {
	store := storeWith(t, "cid", "csecret")
	var out bytes.Buffer
	id, secret, err := resolveClient("fid", "fsecret", store, noPrompt(t), &out)
	if err != nil {
		t.Fatal(err)
	}
	if id != "fid" || secret != "fsecret" {
		t.Errorf("got %q, %q; want the flags", id, secret)
	}
	if out.Len() != 0 {
		t.Errorf("unexpected output %q", out.String())
	}
}

func TestResolveClientReusesStoredCredentials(t *testing.T) {
	store := storeWith(t, "cid", "csecret")
	var out bytes.Buffer
	id, secret, err := resolveClient("", "", store, nil, &out)
	if err != nil {
		t.Fatal(err)
	}
	if id != "cid" || secret != "csecret" {
		t.Errorf("got %q, %q; want the stored credentials", id, secret)
	}
	if !strings.Contains(out.String(), store.Path) {
		t.Errorf("output %q does not name the token file", out.String())
	}
	if strings.Contains(out.String(), "csecret") {
		t.Errorf("output %q leaks the secret", out.String())
	}
}

func TestResolveClientOtherIDGetsNoStoredSecret(t *testing.T) {
	store := storeWith(t, "cid", "csecret")
	s := &scripted{answers: map[string]string{"Client secret: ": "other-secret"}}
	id, secret, err := resolveClient("other", "", store, s.ask, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if id != "other" || secret != "other-secret" {
		t.Errorf("got %q, %q; want other, other-secret", id, secret)
	}
	if len(s.asked) != 1 || !s.hidden["Client secret: "] {
		t.Errorf("prompts = %v (hidden %v), want one hidden secret prompt", s.asked, s.hidden)
	}
}

func TestResolveClientPromptsWithoutFile(t *testing.T) {
	store := storeWith(t, "", "")
	s := &scripted{answers: map[string]string{"Client ID: ": " cid ", "Client secret: ": "csecret"}}
	id, secret, err := resolveClient("", "", store, s.ask, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if id != "cid" || secret != "csecret" {
		t.Errorf("got %q, %q; want cid, csecret (trimmed)", id, secret)
	}
	if s.hidden["Client ID: "] || !s.hidden["Client secret: "] {
		t.Errorf("hidden = %v, want only the secret hidden", s.hidden)
	}
}

func TestResolveClientWithoutTerminal(t *testing.T) {
	store := storeWith(t, "", "")
	if _, _, err := resolveClient("", "", store, nil, &bytes.Buffer{}); err == nil ||
		!strings.Contains(err.Error(), "--client-id") {
		t.Errorf("err = %v, want a hint to pass the flags", err)
	}
}

func TestResolveClientRejectsEmptyAnswers(t *testing.T) {
	store := storeWith(t, "", "")
	s := &scripted{answers: map[string]string{"Client ID: ": "cid", "Client secret: ": "  "}}
	if _, _, err := resolveClient("", "", store, s.ask, &bytes.Buffer{}); err == nil {
		t.Error("an empty secret was accepted")
	}
}
