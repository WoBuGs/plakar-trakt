# Contributing

Best-effort project: issues and pull requests are welcome, without any promise. Contents and commits
in English, commits in the [conventional](https://www.conventionalcommits.org) format.

## Checks

```bash
make lint test e2e    # what the CI runs
make validate         # manifest and schemas, with the validator of the official integrations
```

None of them needs a Trakt account: `e2e` runs the importer and the exporter against a mock server.
It calls them directly, though, not through Plakar.

**A change of dependencies is only proven by the packaged plugin**, the one path that goes through
gRPC and the Plakar SDK. In bash, with a scratch `HOME` and a mock server:

```bash
go build -o /tmp/mocktrakt ./e2e/mock
/tmp/mocktrakt -addr 127.0.0.1:18099 -post-log /tmp/posts.jsonl &

make package VERSION=v0.0.1
export HOME=$(mktemp -d)
plakar pkg add -allow-unsigned ./trakt_v0.0.1_*.ptar

cat > "$HOME/token.json" <<JSON
{"version": 1, "client_id": "cid", "client_secret": "cs", "access_token": "e2e-access",
 "token_type": "bearer", "refresh_token": "e2e-refresh", "scope": "public",
 "created_at": $(date +%s), "expires_in": 604800, "obtained_at": "$(date -Iseconds)"}
JSON
chmod 600 "$HOME/token.json"
echo secret > "$HOME/key"
options="token_file=$HOME/token.json api_url=http://127.0.0.1:18099"

plakar store add bench location="fs://$HOME/store" passphrase_cmd="cat $HOME/key"
plakar at @bench create
plakar source add mock trakt://me $options
plakar destination add mock trakt://me $options restore_history=true
plakar at @bench backup -no-progress @mock
plakar at @bench check
plakar at @bench restore -to @mock "$(plakar at @bench ls -latest | awk '{print $2}')"
```

`/tmp/posts.jsonl` then holds what the restore sent. Stop the mock server afterwards.

## Dependencies

Dependabot opens weekly pull requests, a week after a release at the earliest. The `PlakarKorp`
modules only receive patch updates: minor versions follow the official integrations, by hand.

`govulncheck ./...` tells which vulnerabilities the code can reach. The standard library ones are
fixed by building with a newer Go.

## Releasing

1. Set the version in `Makefile` (`VERSION`), `trakt/config.go` (`Version`) and the `pkg show`
   example of the README; date the `Unreleased` section of `CHANGELOG.md`
2. `make lint test e2e validate package`, then merge and wait for a green CI on `main`
3. Tag and push: `git tag v0.2.2 && git push origin v0.2.2`

`release.yml` checks the tag against the sources, runs the tests, and creates the GitHub release from
the changelog section. No package is attached: users build their own.
