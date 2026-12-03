package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseAppliesDefaults(t *testing.T) {
	cfg, err := Parse([]byte(`
monitors:
  - name: My API (prod)
    type: http
    target: https://example.com
`))
	if err != nil {
		t.Fatal(err)
	}
	m := cfg.Monitors[0]
	if m.ID != "my-api-prod" {
		t.Errorf("ID = %q, want my-api-prod", m.ID)
	}
	if m.Interval != DefaultInterval || m.Timeout != DefaultTimeout || m.Method != "GET" {
		t.Errorf("defaults not applied: %+v", m)
	}
	if cfg.Server.Addr != DefaultAddr || cfg.Storage.Path != DefaultDBPath {
		t.Errorf("server/storage defaults not applied: %+v %+v", cfg.Server, cfg.Storage)
	}
}

func TestParseExpandsEnv(t *testing.T) {
	t.Setenv("TG_TOKEN", "secret-token")
	cfg, err := Parse([]byte(`
notifiers:
  - name: tg
    type: telegram
    bot_token: ${TG_TOKEN}
    chat_id: "123"
monitors:
  - name: site
    type: tcp
    target: example.com:443
    interval: 30s
    notify: [tg]
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Notifiers[0].BotToken; got != "secret-token" {
		t.Errorf("BotToken = %q", got)
	}
	if cfg.Monitors[0].Interval != 30*time.Second {
		t.Errorf("Interval = %s", cfg.Monitors[0].Interval)
	}
}

func TestValidateReportsAllErrors(t *testing.T) {
	_, err := Parse([]byte(`
notifiers:
  - name: hook
    type: webhook
    url: ftp://nope
monitors:
  - name: a
    type: http
    target: example.com
    interval: 1s
  - name: a
    type: keyword
    target: https://example.com
    notify: [missing]
  - name: c
    type: tcp
    target: no-port
  - name: d
    type: smtp
    target: x
maintenance:
  - name: Deploy
    notify: [pager]
`))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{
		`maintenance[0] (Deploy): notify references unknown notifier "pager"`,
		"url must start with http",
		"target must start with http",
		"interval must be at least",
		"duplicate id",
		"keyword monitor needs keyword",
		`unknown notifier "missing"`,
		"tcp target must be host:port",
		`unknown type "smtp"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q:\n%v", want, err)
		}
	}
}

func TestSSLDefaultsAndValidation(t *testing.T) {
	cfg, err := Parse([]byte(`
metrics:
  enabled: true
monitors:
  - name: cert
    type: ssl
    target: example.com
`))
	if err != nil {
		t.Fatal(err)
	}
	m := cfg.Monitors[0]
	if m.Interval != DefaultSSLInterval || m.WarnBefore != DefaultSSLWarnBefore || !cfg.Metrics.Enabled {
		t.Errorf("ssl defaults not applied: %+v metrics %+v", m, cfg.Metrics)
	}

	_, err = Parse([]byte(`
metrics:
  token: abc
monitors:
  - name: a
    type: ssl
    target: http://example.com
  - name: b
    type: http
    target: https://example.com
    warn_before: 24h
`))
	for _, want := range []string{"metrics.enabled is false", "ssl target must be", "warn_before only applies"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q: %v", want, err)
		}
	}
}

const httpMonitorYAML = `
monitors:
  - name: site
    type: http
    target: https://example.com
`

func TestEmailAndSlackNotifiers(t *testing.T) {
	cfg, err := Parse([]byte(`
notifiers:
  - name: slack
    type: slack
    url: https://hooks.slack.com/services/T/B/X
  - name: mail
    type: email
    smtp_host: smtp.example.com
    username: bot
    password: secret
    from: pantau <alerts@example.com>
    to: [ops@example.com]
  - name: mail-465
    type: email
    smtp_host: smtp.example.com
    smtp_port: 465
    from: alerts@example.com
    to: [ops@example.com]
` + httpMonitorYAML))
	if err != nil {
		t.Fatal(err)
	}
	if n := cfg.Notifiers[1]; n.SMTPPort != DefaultSMTPPort || n.Security != SMTPStartTLS {
		t.Errorf("email defaults: port %d, security %q", n.SMTPPort, n.Security)
	}
	if n := cfg.Notifiers[2]; n.Security != SMTPTLS {
		t.Errorf("port 465 security = %q, want tls", n.Security)
	}

	_, err = Parse([]byte(`
notifiers:
  - name: slack
    type: slack
    url: hooks.slack.com
  - name: a
    type: email
    from: not-an-address
    to: [ops@example.com, nope]
  - name: b
    type: email
    smtp_host: localhost
    security: none
    username: bot
    password: secret
    from: a@example.com
  - name: c
    type: email
    smtp_host: localhost
    security: ssl
    password: secret
    from: a@example.com
    to: [ops@example.com]
` + httpMonitorYAML))
	for _, want := range []string{
		"url must start with http",
		"email needs smtp_host",
		"from must be an email address",
		`to: "nope" is not an email address`,
		"refusing to send a password without TLS",
		"email needs at least one address in to",
		`unknown security "ssl"`,
		"set both username and password",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q: %v", want, err)
		}
	}
}

func TestExpectedStatusRanges(t *testing.T) {
	cfg, err := Parse([]byte(`
monitors:
  - name: site
    type: http
    target: https://example.com
    expected_status: [200-204, 401, "418"]
`))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Monitors[0].ExpectedStatus
	want := StatusCodes{200, 201, 202, 203, 204, 401, 418}
	if !slices.Equal(got, want) {
		t.Errorf("expected_status = %v, want %v", got, want)
	}

	for _, bad := range []string{"[299-200]", "[99]", "[abc]", "[200-]"} {
		_, err := Parse([]byte(`
monitors:
  - {name: site, type: http, target: "https://example.com", expected_status: ` + bad + `}
`))
		if err == nil || !strings.Contains(err.Error(), "expected_status") {
			t.Errorf("%s: err = %v, want expected_status error", bad, err)
		}
	}
}

func TestPingDefaultsAndValidation(t *testing.T) {
	cfg, err := Parse([]byte(`
monitors:
  - {name: router, type: ping, target: 192.168.1.1}
  - {name: v6, type: ping, target: "2001:db8::1", packets: 5}
  - {name: host, type: ping, target: example.com}
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Monitors[0].Packets; got != DefaultPingPackets {
		t.Errorf("default packets = %d, want %d", got, DefaultPingPackets)
	}

	_, err = Parse([]byte(`
monitors:
  - {name: a, type: ping, target: "example.com:80"}
  - {name: b, type: ping, target: "https://example.com"}
  - {name: c, type: ping, target: example.com, packets: 50}
  - {name: d, type: tcp, target: "example.com:80", packets: 3}
`))
	for _, want := range []string{
		"monitors[0] (a): ping target must be a host name or IP address",
		"monitors[1] (b): ping target must be a host name or IP address",
		"packets must be between 1 and 20",
		"packets only applies to ping monitors",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q: %v", want, err)
		}
	}
}

func TestDNSDefaultsAndValidation(t *testing.T) {
	cfg, err := Parse([]byte(`
monitors:
  - name: default
    type: dns
    target: example.com
  - name: custom
    type: dns
    target: example.com
    record_type: aaaa
    expected_records: ["2001:db8::1"]
    resolver: 1.1.1.1
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Monitors[0].RecordType; got != RecordA {
		t.Errorf("default record_type = %q, want A", got)
	}
	if m := cfg.Monitors[1]; m.RecordType != RecordAAAA || m.Resolver != "1.1.1.1:53" {
		t.Errorf("record_type/resolver not normalized: %q %q", m.RecordType, m.Resolver)
	}

	_, err = Parse([]byte(`
monitors:
  - name: a
    type: dns
    target: https://example.com
  - name: b
    type: dns
    target: example.com
    record_type: SRV
  - name: c
    type: dns
    target: example.com
    expected_records: ["2001:db8::1"]
  - name: d
    type: http
    target: https://example.com
    record_type: A
`))
	for _, want := range []string{
		"dns target must be a domain name",
		`unknown record_type "SRV"`,
		`"2001:db8::1" is not an IPv4 address`,
		"only apply to dns monitors",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q: %v", want, err)
		}
	}
}

// The example shipped in the repo must always be a valid config.
func TestExampleConfigIsValid(t *testing.T) {
	for _, k := range []string{"TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID", "API_TOKEN"} {
		t.Setenv(k, "x")
	}
	t.Setenv("DISCORD_WEBHOOK_URL", "https://discord.example/hook")
	cfg, err := Load("../../pantau.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Monitors) == 0 {
		t.Fatal("example has no monitors")
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	_, err := Parse([]byte(`
monitors:
  - name: a
    type: http
    target: https://example.com
    intervall: 30s
`))
	if err == nil || !strings.Contains(err.Error(), "intervall") {
		t.Fatalf("want error about typo field, got %v", err)
	}
}
