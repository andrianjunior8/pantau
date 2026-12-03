# pantau

**A self-hosted uptime monitor and status page in a single 15 MB binary.**

*pantau* means "to monitor" in Indonesian. It checks your websites, APIs and servers, alerts you on Telegram, Discord, Slack or email when something breaks, and gives your users a public status page with 90 days of history. No database to install, no runtime to manage. It runs comfortably on a $5 VPS or a Raspberry Pi.

![CI](https://github.com/andrianjunior8/pantau/actions/workflows/ci.yml/badge.svg)
![Go Report Card](https://goreportcard.com/badge/github.com/andrianjunior8/pantau)
![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/screenshot-dark.png">
    <img src="docs/screenshot-light.png" width="640"
         alt="pantau status page: an 'All systems operational' banner, a scheduled maintenance notice, four monitors with 90-day uptime bars, and a list of resolved incidents">
  </picture>
</p>

## Features

- **HTTP, keyword and TCP checks**, with custom methods, headers and expected status codes
- **SSL certificate checks:** get an alert days before a certificate expires (the whole chain, not just the leaf), or as soon as it becomes invalid
- **DNS checks:** A, AAAA, CNAME, MX, NS and TXT records, optionally pinned to expected values and asked of a specific resolver, to catch a hijacked or misconfigured domain
- **Ping (ICMP) checks** for routers, servers and other hosts without an open port, with packet loss reported as degraded
- **Prometheus metrics** at `/metrics`: up/down state, latency histograms, certificate expiry and alert delivery, ready for Grafana
- **No false alarms:** a monitor is declared down only after N consecutive failures
- **Degraded state** between up and down: slow responses (`degraded_latency`) and soon-to-expire certificates are flagged in yellow and alerted, without counting as downtime
- **Maintenance windows**, one-off or recurring (e.g. every Sunday 02:00 Asia/Jakarta): no false alerts during deploys, no uptime penalty, and upcoming windows announced on the status page
- **Telegram, Discord, Slack, email (SMTP) and generic webhook alerts**, delivered in order and retried with backoff
- **Public status page** with live updates (Server-Sent Events), 24h/7d/30d uptime and a 90-day history bar
- **Uptime badges** for your README: `![uptime](https://status.example.com/badge/website.svg)`
- **Config as code:** one YAML file you can keep in Git. Secrets come from environment variables
- **Coming from Uptime Kuma?** `pantau import kuma kuma.db` converts your monitors and notifications
- **Safe to make public:** target URLs and raw errors (which can expose internal hostnames) never reach the status page
- **Single static binary** with an embedded SQLite database (pure Go, no CGO), for Linux, macOS and Windows on amd64 and arm64
- **Survives restarts:** ongoing incidents are restored, so you get no duplicate "down" alerts

## Quick start

### Docker

```sh
mkdir pantau && cd pantau
curl -fsSL -o pantau.yaml https://raw.githubusercontent.com/andrianjunior8/pantau/main/pantau.example.yaml
# edit pantau.yaml, then set storage.path to /data/pantau.db
docker run -d --name pantau -p 8080:8080 \
  -v "$PWD/pantau.yaml:/etc/pantau/pantau.yaml:ro" \
  -v pantau-data:/data \
  -e TELEGRAM_BOT_TOKEN -e TELEGRAM_CHAT_ID \
  ghcr.io/andrianjunior8/pantau:latest
```

Open <http://localhost:8080>.

### Binary

Download a release for your platform from the [releases page](https://github.com/andrianjunior8/pantau/releases), then:

```sh
cp pantau.example.yaml pantau.yaml   # edit it
./pantau check    # run every monitor once to test your config
./pantau serve
```

### From source

```sh
go install github.com/andrianjunior8/pantau/cmd/pantau@latest
```

## Configuration

```yaml
server:
  addr: ":8080"
  title: "Acme Status"
  auth:                        # optional: protect the whole page and API
    username: admin
    password: ${PANTAU_PASSWORD}

storage:
  path: pantau.db
  retention: 2160h             # keep 90 days of raw checks

notifiers:
  - name: telegram
    type: telegram
    bot_token: ${TELEGRAM_BOT_TOKEN}
    chat_id: ${TELEGRAM_CHAT_ID}

monitors:
  - name: Website
    type: http                 # http | keyword | tcp | ssl | dns | ping
    target: https://example.com
    interval: 60s              # default 60s, minimum 5s
    timeout: 10s               # default 10s, must be shorter than interval
    failure_threshold: 2       # default 2
    expected_status: [200-299, 401]  # codes or ranges; default: any 2xx or 3xx
    degraded_latency: 2s       # optional: slower successful checks are "degraded"
    notify: [telegram]

  - name: Website certificate
    type: ssl                  # host, host:port or https:// URL
    target: example.com
    warn_before: 336h          # alert 14 days before expiry (default); interval defaults to 1h
    notify: [telegram]

  - name: Website DNS
    type: dns                  # domain name only
    target: example.com
    record_type: A             # A | AAAA | CNAME | MX | NS | TXT (default A)
    expected_records: [203.0.113.10]  # optional: every value must be in the answer
    resolver: 1.1.1.1          # optional: host or host:port; default: the system resolver
    notify: [telegram]
```

See [pantau.example.yaml](pantau.example.yaml) for every option. Unknown keys are rejected, so a typo such as `intervall` fails loudly instead of being silently ignored. All validation errors are reported at once.

### Up, degraded, down

| State | Meaning | Counts toward uptime | Alert |
| --- | --- | --- | --- |
| 🟢 up | Check passed | yes | when recovering |
| 🟡 degraded | Works, but needs attention: slower than `degraded_latency`, or the certificate expires within `warn_before` | yes | 🟡 |
| 🔴 down | Check failed | no | 🔴 |

Every state change is debounced by `failure_threshold`: one slow or failed check is noise. Recoveries are reported at once, and so is a down monitor that answers again, even if slowly (down → degraded). A whole episode, such as up → degraded → down → degraded → up, is **one incident**. Its history entry keeps the worst severity reached and the cause of the escalation.

### Maintenance windows

```yaml
maintenance:
  - name: Release v2.0              # shown on the public status page
    monitors: [website, api-health] # monitor ids; omit for all monitors
    timezone: Asia/Jakarta          # IANA name; default: server local time
    start: "2026-12-10 22:00"       # or RFC 3339: 2026-12-10T22:00:00+07:00
    end: "2026-12-10 23:30"
    notify: [telegram]              # optional: announce the start and the end

  - name: Nightly backup
    monitors: [database]
    timezone: Asia/Jakarta
    repeat:
      days: [sun]                   # optional: mon..sun or monday..sunday; omit for every day
      at: "02:00"
      duration: 30m                 # may cross midnight; at most 7 days
```

During a window, checks of the covered monitors keep running and are stored, but they:

- **open no incidents and send no alerts**;
- **don't count toward uptime** (the history bar shows a blue day if the whole day was maintenance);
- show the monitor in blue as "Maintenance: Release v2.0".

When the window ends, pantau picks up from the state the monitor had before. A deploy that left the service broken is alerted after the usual `failure_threshold` checks.

The status page lists each window that is running, or else its next occurrence within 7 days. `pantau check` reports monitors in maintenance but does not fail because of them.

With `notify`, the listed notifiers get one message when the window starts and one when it ends, within 10 seconds of each:

```text
🔧 Maintenance started: Release v2.0
Affects: Website, API health
Until 2026-12-10 23:30 WIB. Alerts are paused for these monitors.
```

Windows without `notify` stay silent, so a nightly backup does not post twice a day. If pantau restarts while a window is running, the start is not announced again, but the end still is.

> **Time zones:** monitor IDs are slugs of their names (`My API` becomes `my-api`). The Docker image runs in UTC, so set `timezone` on each window (or pass `-e TZ=Asia/Jakarta`). The zone database is embedded in the binary, so names like `Asia/Jakarta` work everywhere, including Windows.

### SSL certificate monitoring

An `ssl` monitor opens a TLS connection, verifies the certificate the way a browser does, and finds the earliest expiry date across the chain the server sends.

- It reports **degraded** when the chain expires within `warn_before`. The status page shows `certificate expires in 9 days`, and you get one 🟡 alert.
- It reports **down** when the certificate is already expired, untrusted, or issued for a different host, because browsers refuse it.

Pair it with an `http` monitor for the same site. The status page then shows availability and certificate health separately.

### DNS monitoring

A `dns` monitor resolves one record type for a domain.

- It reports **down** when the lookup fails, the domain or record does not exist, or the answer is empty.
- With `expected_records`, every listed value must be in the answer. Extra records are fine, because round-robin and CDNs add records you do not control. Names (CNAME, MX, NS) ignore case and the trailing dot. TXT values must match exactly.
- CNAME follows the chain and compares the final canonical name.
- `resolver` asks one server directly, such as `1.1.1.1`, instead of the system resolver and its cache. Use it to see what the public internet sees.

The status page shows only the outcome, such as `2 A records` or `expected A record missing`. The records themselves go to the logs and are never published, so internal addresses stay private.

### Ping monitoring

```yaml
monitors:
  - name: Office router
    type: ping
    target: 192.168.1.1        # host name, IPv4 or IPv6 address
    packets: 3                 # echo requests per check; default 3, at most 20
```

A `ping` monitor sends the packets one after another within `timeout`. It is **up** when every packet is answered, **degraded** when some are lost (`packet loss 1/3`) and **down** when none is. Latency is the average round trip, so `degraded_latency` works too. A host name resolves to its IPv4 address when it has one.

Sending ICMP needs permission from the operating system. pantau checks at startup and refuses to start without it, instead of reporting every ping monitor down:

- **Docker** 20.10 and later allows it by default, so the image works as is. With `--network host`, the host's Linux settings below apply.
- **Linux:** most distributions with systemd allow unprivileged ping. Otherwise run `sysctl -w net.ipv4.ping_group_range="0 2147483647"`, or give the binary `CAP_NET_RAW` with `setcap cap_net_raw+ep pantau`.
- **Kubernetes:** add the `net.ipv4.ping_group_range` sysctl to the pod's `securityContext`, or grant `NET_RAW`.
- **macOS and Windows:** works without extra steps.

### Setting up Telegram alerts

1. Message [@BotFather](https://t.me/BotFather), send `/newbot`, and copy the token.
2. Send any message to your new bot (or add it to a group).
3. Open `https://api.telegram.org/bot<TOKEN>/getUpdates` and copy `chat.id`.
4. Export `TELEGRAM_BOT_TOKEN` and `TELEGRAM_CHAT_ID`, then run `pantau serve`.

### Slack alerts

Create an [incoming webhook](https://api.slack.com/messaging/webhooks) for a channel and use its URL:

```yaml
notifiers:
  - name: slack
    type: slack
    url: ${SLACK_WEBHOOK_URL}
```

### Email alerts

```yaml
notifiers:
  - name: email
    type: email
    smtp_host: smtp.gmail.com
    smtp_port: 587               # default 587
    security: starttls           # starttls | tls | none; default tls on port 465, else starttls
    username: ${SMTP_USERNAME}
    password: ${SMTP_PASSWORD}   # for Gmail, an app password
    from: pantau <alerts@example.com>
    to: [ops@example.com, oncall@example.com]
```

The subject is the alert line, such as `🔴 Website is DOWN`, and the body adds the target, the reason and the time. With `starttls`, pantau refuses to send anything if the server does not offer STARTTLS, so neither the password nor the alert ever travels in clear text. `security: none` is meant for a local relay without a password.

### Other channels

The `webhook` notifier POSTs the event as JSON, so you can connect pantau to WhatsApp gateways, n8n, Zapier or your own code. `kind` tells the events apart:

```json
{"kind":"state_change","monitor_id":"website","monitor_name":"Website","target":"https://example.com",
 "from":"up","to":"down","message":"timeout","at":"2026-12-03T12:00:00Z"}

{"kind":"maintenance_started","window":"Release v2.0","monitors":["Website","API health"],
 "start":"2026-12-10T22:00:00+07:00","end":"2026-12-10T23:30:00+07:00","at":"2026-12-10T22:00:04+07:00"}
```

The end of a window is sent as `maintenance_ended` with the same fields. `monitors` is empty when the window covers every monitor.

## CLI

```text
pantau serve   [-config pantau.yaml] [-log-level info] [-log-format text|json]
pantau check   [-config pantau.yaml]   run every monitor once; exits 1 if any is down
                                       (degraded or in maintenance does not count)
pantau import  kuma [-out pantau.yaml] <kuma.db>
                                       convert an Uptime Kuma database (see below)
pantau version
```

The config path can also be set with `PANTAU_CONFIG`. `pantau check` is handy in CI, for example as a smoke test after a deploy.

## Migrating from Uptime Kuma

`pantau import kuma` reads Uptime Kuma's SQLite database (`kuma.db`, in `/app/data` in its Docker image) and writes `pantau.yaml`. It works with Uptime Kuma 1.x and 2.x. Kuma 2 dropped the JSON backup, so the database is the source. Stop Uptime Kuma first, or copy `kuma.db` together with its `-wal` file, so the import sees every recent change.

```sh
docker cp uptime-kuma:/app/data/kuma.db .
pantau import kuma kuma.db           # writes pantau.yaml and pantau.env
docker run --env-file pantau.env ... # or EnvironmentFile= in systemd
```

- **Monitors:** `http`, `keyword`, `port` (as `tcp`), `ping` and `dns`, with their interval, timeout, retries (as `failure_threshold`), method, headers and accepted status codes. Basic and bearer authentication become an `Authorization` header. An HTTPS monitor with certificate expiry alerts also gets an `ssl` monitor.
- **Notifications** used by those monitors: Telegram, Discord, Slack, webhook and SMTP (as `email`).
- **Secrets** (tokens, passwords, webhook URLs) go to `pantau.env`, not to the YAML, which refers to them as `${NAME}`. Keep `pantau.env` out of Git.
- **Skipped, with the reason:** paused monitors, groups, push monitors and other types pantau lacks, upside-down mode, "must not contain" keywords, requests with a body, NTLM, mTLS and OAuth authentication, and other notification types. Nothing is converted into something that would check differently.

The import never overwrites a file. It validates the result with pantau's own config loader and prints what it skipped and what to check, such as headers copied as they are or a resolver list cut to its first entry. MariaDB-backed Kuma 2 installs are not supported.

## HTTP API

| Endpoint | Description |
| --- | --- |
| `GET /api/status` | All monitors with live state, uptime windows and 90-day history |
| `GET /api/monitors/{id}/checks?limit=100` | Recent raw checks for one monitor |
| `GET /api/incidents?limit=20` | Recent incidents |
| `GET /api/events` | Server-Sent Events stream with one event per check |
| `GET /badge/{id}.svg` | 30-day uptime badge |
| `GET /healthz` | Liveness probe (stays public even when auth is on) |
| `GET /metrics` | Prometheus metrics (when `metrics.enabled` is true) |

## Prometheus metrics

```yaml
metrics:
  enabled: true
  token: ${PANTAU_METRICS_TOKEN}   # optional; requires "Authorization: Bearer <token>"
```

With a token, `/metrics` accepts only that token, even when `server.auth` protects the rest of the site. Without a token, `/metrics` follows `server.auth` like every other page.

| Metric | Type | Labels |
| --- | --- | --- |
| `pantau_monitor_up` | gauge | `monitor`, `name`, `type` (1 when up or degraded) |
| `pantau_monitor_degraded` | gauge | `monitor` |
| `pantau_monitor_maintenance` | gauge | `monitor` |
| `pantau_checks_total` | counter | `monitor`, `status` |
| `pantau_check_duration_seconds` | histogram | `monitor` |
| `pantau_last_check_timestamp_seconds` | gauge | `monitor` |
| `pantau_cert_expiry_timestamp_seconds` | gauge | `monitor` (ssl monitors only) |
| `pantau_notifications_total` | counter | `notifier`, `result` (`sent`, `failed`, `dropped`) |
| `pantau_build_info` | gauge | `version` |

Scrape config and example alert rules:

```yaml
scrape_configs:
  - job_name: pantau
    authorization:
      credentials: <your token>
    static_configs:
      - targets: ["pantau:8080"]

# rules.yml
groups:
  - name: pantau
    rules:
      - alert: MonitorDown
        expr: pantau_monitor_up == 0 and pantau_monitor_maintenance == 0
        for: 5m
      - alert: MonitorDegraded
        expr: pantau_monitor_degraded == 1
        for: 30m
      - alert: CertificateExpiresSoon
        expr: pantau_cert_expiry_timestamp_seconds - time() < 7 * 86400
      - alert: PantauAlertsFailing
        expr: increase(pantau_notifications_total{result!="sent"}[1h]) > 0
```

The metrics are written by hand in the Prometheus text format instead of pulling in `client_golang`, which keeps the binary small. Counters reset when pantau restarts, which Prometheus's `rate()` and `increase()` handle.

## How it works

```text
                 ┌──────────────┐  due jobs  ┌──────────────┐  results  ┌────────────────────┐
 pantau.yaml ──▶ │  scheduler   │ ─────────▶ │ worker pool  │ ────────▶ │  monitor service   │
                 │ (min-heap,   │ ◀───────── │ (HTTP / TCP /│           │  debounce → state  │
                 │  one timer)  │  finished  │  SSL / DNS)  │           └──┬───────┬───────┬─┘
                 └──────────────┘            └──────────────┘              │       │       │
                                                                SQLite ◀───┘       │       └──▶ SSE hub ──▶ status page
                                                          (checks, incidents)      ▼
                                                                         per-notifier ordered
                                                                         outbox → chat / email / webhook
```

Design choices worth knowing:

- **One timer, not one goroutine per monitor.** Jobs live in a min-heap ordered by their next run time. A single dispatcher sleeps until the earliest one is due and hands it to a bounded worker pool. A job leaves the heap while it runs, so the same monitor is never checked twice at once, even when a check is slower than its interval. Dispatching 10,000 monitors takes about 12 ms (`go test -bench . ./internal/scheduler`).
- **Drift-free intervals.** The next run is planned from the previous *planned* time, not from when the check finished. First runs are spread over at most 15 seconds, so a restart does not hit every target at once, yet an hourly monitor is not left "unknown" for an hour.
- **Debounced state.** An incident tracker turns raw results into confirmed `up`/`degraded`/`down` transitions after `failure_threshold` consecutive bad checks. Only transitions open, escalate or resolve incidents and send alerts. The current state of an open incident is persisted, so a restart restores it without re-alerting.
- **Ordered, non-blocking alerts.** Each notifier has its own queue and sender goroutine, so a slow chat API never delays checks, and a "back up" alert can never overtake a "down" alert that is still being retried.
- **Pure-Go SQLite** (`modernc.org/sqlite`) in WAL mode with versioned migrations, so the binary is static and cross-compiles without a C toolchain.
- **Graceful shutdown.** On SIGINT/SIGTERM, pantau stops scheduling, lets in-flight checks finish (ignoring results cancelled by shutdown), flushes queued alerts and closes the database.

## Roadmap

- [x] SSL certificate expiry checks
- [x] Prometheus `/metrics`
- [x] Degraded state (slow responses, expiring certificates)
- [x] DNS record checks
- [x] Maintenance windows (one-off and recurring)
- [x] Notify subscribers when a maintenance window starts and ends
- [x] Ping (ICMP) checks
- [ ] Edit monitors from the web UI
- [x] Email (SMTP) and Slack notifiers
- [ ] Multi-region probes: lightweight agents that report to a central pantau
- [x] Import from Uptime Kuma

Ideas and votes are welcome in [issues](https://github.com/andrianjunior8/pantau/issues).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Issues labelled `good first issue` are a good place to start.

## License

[MIT](LICENSE)
