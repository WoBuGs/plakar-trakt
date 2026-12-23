# Changelog

Format: [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.3.0] - 2026-12-23

### Changed

- Built with `integration-sdk` v1.1.5, like the official integrations: `go-kloset-sdk` is no longer
  maintained. Snapshots, options and restores are unchanged, and the plugin drops two thirds of its
  indirect dependencies
- Go 1.26.10 or later is required to build

## [0.2.2] - 2026-12-23

### Security

- `klauspost/compress`, `google.golang.org/grpc` and `golang.org/x/net` bumped to versions without
  known vulnerabilities. The Go standard library ones are fixed by building with Go 1.26.12 or later

### Changed

- Built against kloset v1.1.15

## [0.2.1] - 2026-11-14

### Changed

- `trakt-auth login` no longer requires the client id and secret on the command line: they come from
  the flags, else from the existing token file, else from a prompt (the secret without echo).
  Re-authorizing is now `trakt-auth login --token-file PATH`
- Built against kloset v1.1.9; Go 1.26 or later is required to build

### Fixed

- `make install` passes `-allow-unsigned`, without which Plakar 1.1.5 and later refuse a locally
  built package
- The documented schedule: back up at least every 48 hours, daily recommended. A weekly schedule can
  let the token expire

## [0.2.0] - 2026-08-11

### Added

- `trakt-auth logout`: revokes the token on Trakt's side and deletes the token file
- `trakt-auth status` shows the account tier and its write quotas
- `on_limit` option: by default, a restore fills a free account up to its quota, newest items first;
  `on_limit=fail` keeps the all-or-nothing behaviour
- `token_file` is optional and defaults to `~/.config/plakar-trakt/token.json`

### Changed

- **Breaking:** `restore_history` defaults to `false`. Restoring the history into a non-empty account
  duplicates its plays

### Fixed

- A failing endpoint no longer aborts the whole restore: errors are reported together at the end

## [0.1.0] - 2026-08-10

First release.

### Added

- Importer: deterministic JSON snapshot of a Trakt.tv profile, watch history split by year
- Exporter: additive restore of a snapshot to a Trakt.tv account
- `trakt-auth`: authorization through the OAuth device flow

[Unreleased]: https://github.com/WoBuGs/plakar-trakt/compare/v0.3.0...HEAD
[0.3.0]: https://github.com/WoBuGs/plakar-trakt/compare/v0.2.2...v0.3.0
[0.2.2]: https://github.com/WoBuGs/plakar-trakt/compare/v0.2.1...v0.2.2
[0.2.1]: https://github.com/WoBuGs/plakar-trakt/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/WoBuGs/plakar-trakt/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/WoBuGs/plakar-trakt/releases/tag/v0.1.0
