// Command trakt-auth bootstraps and inspects the OAuth token state file used
// by the plakar-trakt importer/exporter. The plugins themselves speak gRPC on
// stdin/stdout and cannot interact with a terminal, so the initial device-flow
// authorization lives in this separate CLI.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/wobugs/plakar-trakt/trakt"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "trakt-auth:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `usage:
  trakt-auth login   [--client-id ID] [--client-secret SECRET] [--token-file PATH] [--api-url URL]
  trakt-auth status  [--token-file PATH] [--api-url URL]
  trakt-auth refresh [--token-file PATH] [--api-url URL]
  trakt-auth logout  [--token-file PATH] [--api-url URL]

login    authorize this machine via the Trakt device flow and write the token file
status   show the authenticated user and token expiry
refresh  force one token rotation (mostly for testing the refresh chain)
logout   revoke the access token on Trakt's side and delete the token file

The token file defaults to ~/.config/plakar-trakt/token.json.

login reuses the client id and secret stored in an existing token file, and
prompts for whatever is still missing (the secret without echo), so neither
has to appear on the command line.

Create an application at https://trakt.tv/oauth/applications to obtain a
client id and secret (any redirect URI works, the device flow ignores it).
`)
}

func run() error {
	if len(os.Args) < 2 {
		usage()
		return fmt.Errorf("missing subcommand")
	}
	cmd, args := os.Args[1], os.Args[2:]

	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	fs.Usage = usage
	clientID := fs.String("client-id", "", "Trakt application client id")
	clientSecret := fs.String("client-secret", "", "Trakt application client secret")
	tokenFile := fs.String("token-file", "", "path of the token state file (default ~/.config/plakar-trakt/token.json)")
	apiURL := fs.String("api-url", trakt.DefaultBase, "Trakt API base URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *tokenFile == "" {
		def, err := trakt.DefaultTokenFile()
		if err != nil {
			return err
		}
		*tokenFile = def
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	hc := &http.Client{Timeout: 60 * time.Second}
	store := &trakt.TokenStore{Path: *tokenFile, Base: *apiURL, HC: hc}

	switch cmd {
	case "login":
		return login(ctx, hc, store, *apiURL, *clientID, *clientSecret)
	case "status":
		return status(ctx, store)
	case "refresh":
		if _, err := store.EnsureFresh(ctx, true); err != nil {
			return err
		}
		fmt.Println("token rotated")
		return status(ctx, store)
	case "logout":
		return logout(ctx, hc, store, *apiURL)
	default:
		usage()
		return fmt.Errorf("unknown subcommand %q", cmd)
	}
}

func login(ctx context.Context, hc *http.Client, store *trakt.TokenStore, apiURL, clientID, clientSecret string) error {
	clientID, clientSecret, err := resolveClient(clientID, clientSecret, store, terminalAsk(os.Stderr), os.Stdout)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(store.Path), 0o700); err != nil {
		return err
	}

	dc, err := trakt.RequestDeviceCode(ctx, hc, apiURL, clientID)
	if err != nil {
		return err
	}
	fmt.Printf("Go to %s and enter code: %s\n", dc.VerificationURL, dc.UserCode)
	fmt.Printf("Waiting for authorization... (expires in %s, polling every %ds)\n",
		(time.Duration(dc.ExpiresIn) * time.Second).Round(time.Minute), dc.Interval)

	tok, err := trakt.PollDeviceToken(ctx, hc, apiURL, clientID, clientSecret, dc)
	if err != nil {
		return err
	}
	if err := store.Save(tok); err != nil {
		return err
	}

	user, err := whoami(ctx, store)
	if err != nil {
		return fmt.Errorf("token written to %s but verification failed: %w", store.Path, err)
	}
	fmt.Printf("Authorized as %s. Token written to %s (mode 0600).\n", user, store.Path)
	return nil
}

// askFunc reads one value from the user; hidden values are not echoed.
type askFunc func(prompt string, hidden bool) (string, error)

// resolveClient picks the client credentials for login, field by field: the
// flag, else the existing token file (re-authorization), else a prompt. The
// stored secret is only reused alongside the stored id — another application
// needs its own secret. ask is nil when stdin is not a terminal.
func resolveClient(flagID, flagSecret string, store *trakt.TokenStore, ask askFunc, out io.Writer) (string, string, error) {
	id, secret := flagID, flagSecret
	if id == "" || secret == "" {
		storedID, storedSecret, err := store.LoadClient()
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", "", err
		}
		var reused []string
		if id == "" && storedID != "" {
			id = storedID
			reused = append(reused, "client id")
		}
		if secret == "" && storedSecret != "" && id == storedID {
			secret = storedSecret
			reused = append(reused, "client secret")
		}
		if len(reused) > 0 {
			fmt.Fprintf(out, "Reusing the %s stored in %s.\n", strings.Join(reused, " and "), store.Path)
		}
	}

	if (id == "" || secret == "") && ask == nil {
		return "", "", fmt.Errorf("client id or secret missing and stdin is not a terminal: pass --client-id and --client-secret")
	}
	if id == "" {
		v, err := ask("Client ID: ", false)
		if err != nil {
			return "", "", err
		}
		id = strings.TrimSpace(v)
	}
	if secret == "" {
		v, err := ask("Client secret: ", true)
		if err != nil {
			return "", "", err
		}
		secret = strings.TrimSpace(v)
	}
	if id == "" || secret == "" {
		return "", "", fmt.Errorf("client id and secret cannot be empty")
	}
	return id, secret, nil
}

// terminalAsk prompts on out and reads from the terminal on stdin, or returns
// nil when stdin is not a terminal (a script must pass the flags instead).
func terminalAsk(out io.Writer) askFunc {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return nil
	}
	lines := bufio.NewReader(os.Stdin)
	return func(prompt string, hidden bool) (string, error) {
		fmt.Fprint(out, prompt)
		if hidden {
			b, err := term.ReadPassword(fd)
			fmt.Fprintln(out)
			return string(b), err
		}
		line, err := lines.ReadString('\n')
		if err != nil && (!errors.Is(err, io.EOF) || line == "") {
			return "", err
		}
		return line, nil
	}
}

func logout(ctx context.Context, hc *http.Client, store *trakt.TokenStore, apiURL string) error {
	tok, err := store.Load()
	if err != nil {
		return err
	}
	if err := trakt.Revoke(ctx, hc, apiURL, tok); err != nil {
		// The file still holds a live refresh token: keep it so the user can
		// retry rather than leaving an unrevoked grant behind.
		return fmt.Errorf("%w\ntoken file kept at %s, retry logout", err, store.Path)
	}
	if err := os.Remove(store.Path); err != nil {
		return err
	}
	_ = os.Remove(store.Path + ".lock")
	fmt.Printf("Token revoked and %s deleted.\n", store.Path)
	return nil
}

func status(ctx context.Context, store *trakt.TokenStore) error {
	tok, err := store.Load()
	if err != nil {
		return err
	}
	c := trakt.NewClient(&trakt.Config{APIURL: store.Base, TokenFile: store.Path})
	st, err := c.Status(ctx)
	if err != nil {
		return err
	}
	tier := "free"
	if st.VIP {
		tier = "VIP"
	}
	fmt.Printf("user:       %s (%s)\n", st.Username, tier)
	fmt.Printf("expires:    %s (in %s)\n", tok.ExpiresAt().Format(time.RFC3339), time.Until(tok.ExpiresAt()).Round(time.Minute))
	fmt.Printf("refreshed:  after %s\n", tok.ExpiresAt().Add(-trakt.RefreshMargin).Format(time.RFC3339))

	if len(st.Limits) > 0 {
		fmt.Println("limits:")
		for _, section := range []string{"collection", "watchlist", "favorites", "list", "notes"} {
			l, ok := st.Limits[section]
			if !ok {
				continue
			}
			switch section {
			case "list":
				fmt.Printf("  lists:      %d lists, %d items each\n", l["count"], l["item_count"])
			default:
				fmt.Printf("  %-11s %d items\n", section+":", l["item_count"])
			}
		}
		if !st.VIP {
			fmt.Println("note: free-account caps apply to restores — a restore exceeding them is")
			fmt.Println("truncated at the quota (on_limit=fill, default) or fails (on_limit=fail).")
		}
	}
	return nil
}

func whoami(ctx context.Context, store *trakt.TokenStore) (string, error) {
	c := trakt.NewClient(&trakt.Config{APIURL: store.Base, TokenFile: store.Path})
	return c.Ping(ctx)
}
