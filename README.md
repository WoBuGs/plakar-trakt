# plakar-trakt

A [Plakar](https://plakar.io) integration that backs up — and restores — a
[Trakt.tv](https://trakt.tv) user profile: watch history, ratings, watchlist,
favorites, collection, personal lists, comments, notes, likes, hidden items,
social graph, settings and stats.

Each backup is a Plakar snapshot of small, deterministic JSON files (one per
API endpoint, watch history split by year), so Plakar's deduplication keeps
even daily backups nearly free.

## Requirements

- Plakar ≥ v1.1.5 (`pkg add -allow-unsigned`)
- Go ≥ 1.26.10 (to build)
- A Trakt API application: create one at
  <https://trakt.tv/oauth/applications> (any redirect URI works — the device
  flow ignores it) and note the client id and secret. **Since July 2026,
  creating a new API application requires [Trakt VIP](https://trakt.tv/vip)**
  — only the app *creator* needs VIP, not the accounts that authorize it, and
  using the API itself stays free. Note that developers have reported
  pre-existing applications disappearing, and that free accounts are limited
  to one connected app at a time, which authorizing this connector may count
  toward.

## Install

```console
$ git clone https://github.com/WoBuGs/plakar-trakt
$ cd plakar-trakt
$ make install        # builds, packages (.ptar) and runs `plakar pkg add -allow-unsigned`
$ plakar pkg show
trakt@v0.3.0
```

A locally built package carries no signature, hence `-allow-unsigned`.

## Authorize

The plugins cannot interact with a terminal, so the initial OAuth device-flow
authorization is done by the separate `trakt-auth` CLI (built by `make build`):

```console
$ ./trakt-auth login
Client ID: <id>
Client secret:
Go to https://auth.trakt.tv/activate and enter code: 1A2B3C4D
Waiting for authorization... (expires in 10m, polling every 5s)
Authorized as <username>. Token written to /home/you/.config/plakar-trakt/token.json (mode 0600).
```

The secret is read without echo, so it never appears on the command line or in
the shell history. `--client-id` and `--client-secret` remain available for
scripts; without a terminal, both are required.

To re-authorize — after the token expired, or with a token file restored from
an older backup, whose refresh token was already used — run `trakt-auth login`
again with the same `--token-file`: it reuses the client credentials stored in
the file and only asks for a new device code.

The token lands in `~/.config/plakar-trakt/token.json` by default
(`$XDG_CONFIG_HOME` is honored); pass `--token-file` to put it elsewhere.
It is self-contained (it also stores the client credentials), so no secret
ever appears in the Plakar source configuration.

`trakt-auth status` shows the authenticated user, their VIP tier, the token
expiry and the account's write quotas (see *Free-account caps* below);
`trakt-auth logout` revokes the token on Trakt's side and deletes the file. To handle
several accounts (e.g. restoring into a test account), give each its own
`--token-file` and point the plakar source/destination at it with
`token_file=`.

**Token lifecycle.** Trakt access tokens live 7 days and refresh tokens are
single-use. The connector refreshes the token once it is within 48 h of
expiry, rewriting the file atomically under a lock — but only when it runs.
Schedule backups **at least every 48 hours, daily recommended**: with a weekly
schedule, the run that follows a rotation lands right at the new token's
expiry. Whether Trakt still honors a refresh token after its access token has
expired is not verified, so do not count on it. Make sure the schedule
actually fires while you are away: a user-level systemd timer, for instance,
stops with your session unless you `loginctl enable-linger $USER`. If backups
stop for longer than the token lifetime and the token expires, re-authorize
with `trakt-auth login` as above. `trakt-auth status` shows the current user,
the expiry and when the next refresh is due.

## Back up

```console
$ plakar source add myTrakt trakt://me
$ plakar at /var/backups backup @myTrakt
```

The source must run as the user owning the token file (add
`token_file=/path/to/token.json` if it lives elsewhere — the file must stay
**writable**, the connector rewrites it on every token rotation).

Snapshot layout:

```
/settings.json /stats.json /last_activities.json
/sync/history/<year>.json          # split by year of watched_at; past years
                                   # are byte-identical between snapshots
/sync/watched/{movies,shows}.json
/sync/collection/{movies,shows}.json
/sync/{ratings,watchlist,favorites,playback}.json
/lists/<slug>/{list.json,items.json}
/social/{followers,following,friends}.json
/comments.json /notes.json /likes.json
/hidden/{calendar,progress_watched,progress_collected,recommendations,comments}.json
```

A failing endpoint is reported as an error on that one file; the rest of the
profile is still backed up. Empty sections are stored as `[]`.

## Restore

```console
$ plakar destination add myTraktDst trakt://me
$ plakar at /var/backups restore -to @myTraktDst <snapshot>
```

What gets pushed back, batched and throttled to Trakt's 1 write/second limit:

| Snapshot file | Endpoint |
|---|---|
| `/sync/history/*.json` | `POST /sync/history` (only with `restore_history=true`) |
| `/sync/collection/{movies,shows}.json` | `POST /sync/collection` |
| `/sync/ratings.json` | `POST /sync/ratings` |
| `/sync/watchlist.json` | `POST /sync/watchlist` |
| `/sync/favorites.json` | `POST /sync/favorites` |
| `/lists/<slug>/list.json` | `POST /users/me/lists` (skipped if a list with the same slug or name exists — its id is reused) |
| `/lists/<slug>/items.json` | `POST /users/me/lists/<id>/items` |

Settings, stats, watched aggregates, playback, social graph, comments, notes,
likes and hidden items have no bulk-write API and are skipped (they remain
readable in the snapshot).

> **⚠️ Restore semantics.** Trakt's write endpoints are **additive**: a
> restore never deletes anything, and restoring history into an account that
> already has plays **duplicates them**. The history push is therefore **off
> by default** — enable it only when restoring into a fresh or wiped account:
>
> ```console
> $ plakar destination add myTraktDst trakt://me restore_history=true
> ```

**Free-account caps.** Trakt caps what a free account can hold (e.g. 1 000
collection items, 500 watchlist items, 5 lists of 250 items — `trakt-auth
status` shows the exact quotas; VIP raises them by 10–100×, and the
collection quota counts individual episodes). These caps apply to **writes**:
data accumulated before the caps existed is kept, but a restore replays
everything as new writes, so restoring an old well-filled profile into a
fresh free account can exceed them. When a write is refused (HTTP 420), the
exporter retries with smaller batches and fills the account up to its quota,
reporting e.g. `250/344 items restored`; set `on_limit=fail` on the
destination if you prefer an endpoint to restore fully or not at all. Under a
quota, **the most recent items win**: collection, ratings and history are
pushed newest first, while watchlist, favorites and lists keep your rank
order (top of your ranking first).

The two supported use cases are therefore:

1. **Recover deleted info** — restore into your live account with the default
   settings: ratings, watchlist, favorites, collection and lists are merged
   back, history is left alone.
2. **Rebuild a blank account** — restore into a fresh (or wiped) account with
   `restore_history=true` to get everything back, plays included.

### v2 idea: exact restore (`restore_mode=replace`)

Trakt also exposes removal endpoints (`POST /sync/*/remove`,
`POST /users/me/lists/{id}/items/remove`, `DELETE /users/me/lists/{id}`), and
snapshots store the id of every individual play. A future `restore_mode=replace`
could diff the live account against the snapshot and remove the surplus before
adding what is missing — an exact, idempotent restore that would make the
`restore_history` guard unnecessary. Deliberately out of scope for now: it is
a destructive operation, and at 1 write/second a full replace of a large
account would take several minutes.

## Configuration reference

| Key | Required | Default | Description |
|---|---|---|---|
| `token_file` | no | `~/.config/plakar-trakt/token.json` | Token state file written by `trakt-auth login` |
| `client_id` / `client_secret` | no | from token file | Override the stored client credentials |
| `limit` | no | `100` | Page size for paginated GET endpoints |
| `restore_history` | no | `false` | Exporter only: push watch history on restore (duplicates plays on a non-empty account) |
| `on_limit` | no | `fill` | Exporter only: on a free-tier cap (HTTP 420), `fill` restores up to the quota, `fail` gives up on the endpoint |
| `api_url` | no | `https://api.trakt.tv` | API base URL (testing) |

The only supported location is `trakt://me` (the authenticated profile).

## Development

```console
$ make test                # unit tests (mocked API, no network)
$ make e2e                 # in-process backup→restore round trip
$ go run ./e2e/mock        # standalone fake Trakt API for manual plugin tests
$ make validate            # manifest and schemas, with the official integrations' validator
$ make reinstall           # rebuild + repackage + reinstall into plakar
```

Rate limiting: authenticated GETs are capped at 3/s (Trakt allows 1000 per
5 minutes), writes at 1/s, with automatic handling of `429 Retry-After` and a
single token refresh + retry on `401`.

See [CONTRIBUTING.md](CONTRIBUTING.md) for the full checks and releases, and
[CHANGELOG.md](CHANGELOG.md) for what changed.

## License

ISC — see [LICENSE](LICENSE).
