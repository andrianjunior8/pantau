# Contributing to pantau

Thanks for helping! Bug reports, docs fixes and new checkers or notifiers are all welcome.

## Development

You need Go 1.23 or newer. No C compiler is required.

```sh
git clone https://github.com/andrianjunior8/pantau && cd pantau
go test ./...
cp pantau.example.yaml pantau.yaml   # edit it
go run ./cmd/pantau serve -log-level debug
```

Before opening a pull request:

```sh
gofmt -l .        # must print nothing
go vet ./...
go test -race ./...   # needs a C compiler (CGO); CI runs it on Linux if you cannot
```

## Project layout

| Path | What lives there |
| --- | --- |
| `cmd/pantau` | CLI entry point: `serve`, `check`, `version` |
| `internal/config` | YAML loading, defaults, validation |
| `internal/checker` | One check against one target (HTTP, keyword, TCP, SSL, DNS, ping) |
| `internal/metrics` | Prometheus metrics registry and text exposition |
| `internal/scheduler` | Heap-based scheduler and worker pool |
| `internal/incident` | Debounces results into up/degraded/down transitions |
| `internal/kuma` | `pantau import kuma`: reads an Uptime Kuma database and converts it |
| `internal/maintenance` | Maintenance windows: parsing, "is it active?", upcoming list |
| `internal/monitor` | Wires results to storage, alerts and live updates |
| `internal/notify` | Telegram, Discord, Slack, email and webhook senders |
| `internal/store` | SQLite storage and migrations |
| `internal/api` | HTTP API, SSE, badges, auth |
| `web/static` | Status page (plain HTML/CSS/JS, embedded in the binary) |

## Adding a notifier

1. Add a type constant and its validation in `internal/config/config.go`.
2. Implement `notify.Notifier` in `internal/notify` and register it in `notify.New`.
3. Add a test that uses `httptest.Server` (see `notify_test.go`).
4. Document it in `README.md` and `pantau.example.yaml`.

## Adding a checker

Implement `checker.Checker`. Respect `ctx` cancellation, and put only a short, address-free reason in `Result.Message` (it is shown publicly). Put the raw error in `Result.Detail`, then register the checker in `checker.New`.

## Database changes

Append a new entry to `migrations` in `internal/store/store.go`. Never edit a migration that has been released.

## Commit messages

Use a short imperative summary (`Add SMTP notifier`). Prefixes such as `docs:`, `test:` or `chore:` keep those commits out of release notes.
