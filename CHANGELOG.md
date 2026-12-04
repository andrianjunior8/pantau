# Changelog

All notable changes to pantau are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.5.0] - 2026-12-04

### Added

- `pantau import kuma <kuma.db>` converts an Uptime Kuma 1.x or 2.x SQLite database into `pantau.yaml`: HTTP, keyword, TCP, ping and DNS monitors, and their Telegram, Discord, Slack, webhook and SMTP notifications. Secrets go to a separate `pantau.env`. Anything pantau cannot check the same way is skipped and reported.
- `expected_status` accepts ranges: `[200-299, 401]`.

## [0.4.0] - 2026-12-04

### Added

- Ping checks (`type: ping`) over ICMPv4 and ICMPv6. Some packets lost is degraded, all lost is down. pantau uses unprivileged ICMP sockets where the system allows them, falls back to raw sockets, and refuses to start when neither is permitted.

## [0.3.0] - 2026-12-04

### Added

- Maintenance announcements: a window with `notify` tells those notifiers when it starts and when it ends. A restart during a window does not announce its start again.
- Webhook payloads carry `kind`: `state_change`, `maintenance_started` or `maintenance_ended`.

## [0.2.0] - 2026-12-04

### Added

- DNS checks (`type: dns`) for A, AAAA, CNAME, MX, NS and TXT records, with optional `expected_records` and a custom `resolver`.
- Slack notifier (`type: slack`) for incoming webhooks.
- Email notifier (`type: email`) over SMTP with STARTTLS, implicit TLS or a plain local relay. With STARTTLS, nothing is sent if the server does not offer it.

## [0.1.0] - 2026-12-03

First public release.

### Checks

- HTTP, keyword (HTTP plus a required word in the body), TCP and SSL certificate checks.
- Custom methods, headers and expected status codes for HTTP checks.
- SSL checks verify the chain like a browser and warn before the earliest certificate in it expires.
- `degraded_latency`: slow but successful checks are reported as degraded.

### States, incidents and alerts

- Three states: up, degraded (still counts as available) and down.
- `failure_threshold` debounces every change, so one flaky check alerts nobody. Recoveries are reported at once.
- One incident per episode, recorded at its worst severity. Open incidents survive restarts without duplicate alerts.
- Telegram, Discord and generic JSON webhook notifiers, delivered in order per channel and retried with backoff.

### Maintenance windows

- One-off and recurring windows, with IANA time zones. Windows may cross midnight.
- During a window, checks run and are stored, but they open no incidents, send no alerts and don't count toward uptime.

### Status page and API

- Public status page with live updates (Server-Sent Events), 24h/7d/30d uptime, 90-day history and light and dark themes.
- The page never exposes target URLs or raw errors that could reveal internal hosts.
- JSON API, SVG uptime badges and optional basic auth.
- Prometheus metrics at `/metrics`, with an optional bearer token.

### Operations

- Single static binary with embedded SQLite (pure Go, no CGO) and versioned schema migrations.
- `pantau check` runs every monitor once, for CI smoke tests.
- Builds for Linux, macOS and Windows on amd64 and arm64, plus multi-arch Docker images.

[Unreleased]: https://github.com/andrianjunior8/pantau/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/andrianjunior8/pantau/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/andrianjunior8/pantau/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/andrianjunior8/pantau/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/andrianjunior8/pantau/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/andrianjunior8/pantau/releases/tag/v0.1.0
