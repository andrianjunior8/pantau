package kuma

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// active returns a running Kuma monitor with Kuma's defaults.
func active(m Monitor) Monitor {
	m.Active = true
	if m.Interval == 0 {
		m.Interval = 60
	}
	if m.Timeout == 0 {
		m.Timeout = 48
	}
	if m.AcceptedStatus == "" {
		m.AcceptedStatus = `["200-299"]`
	}
	return m
}

func convertOne(t *testing.T, m Monitor) (*Result, []PantauMonitor) {
	t.Helper()
	res := Convert(&Source{Monitors: []Monitor{active(m)}})
	return res, res.File.Monitors
}

func TestConvertMonitorTypes(t *testing.T) {
	tests := []struct {
		name string
		in   Monitor
		want PantauMonitor
	}{
		{"http", Monitor{Name: "Site", Type: "http", URL: "https://example.com", Method: "GET"},
			PantauMonitor{Name: "Site", Type: "http", Target: "https://example.com", Timeout: "48s"}},
		{"keyword with method", Monitor{Name: "API", Type: "keyword", URL: "https://api.example.com", Method: "post", Keyword: "ok"},
			PantauMonitor{Name: "API", Type: "keyword", Target: "https://api.example.com", Timeout: "48s", Method: "POST", Keyword: "ok"}},
		{"port", Monitor{Name: "DB", Type: "port", Hostname: "2001:db8::1", Port: 5432},
			PantauMonitor{Name: "DB", Type: "tcp", Target: "[2001:db8::1]:5432", Timeout: "48s"}},
		{"ping", Monitor{Name: "Router", Type: "ping", Hostname: "192.168.1.1", PingCount: 5},
			PantauMonitor{Name: "Router", Type: "ping", Target: "192.168.1.1", Timeout: "48s", Packets: 5}},
		{"dns with port", Monitor{Name: "MX", Type: "dns", Hostname: "example.com", DNSResolveType: "MX", DNSResolveServer: "9.9.9.9", Port: 5353},
			PantauMonitor{Name: "MX", Type: "dns", Target: "example.com", Timeout: "48s", RecordType: "MX", Resolver: "9.9.9.9:5353"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.in.MaxRetries = 1 // threshold 2, pantau's default
			_, got := convertOne(t, tt.in)
			if len(got) != 1 || !reflect.DeepEqual(got[0], tt.want) {
				t.Errorf("got  %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestConvertSkips(t *testing.T) {
	tests := []struct {
		in     Monitor
		reason string
	}{
		{Monitor{Type: "push"}, `type "push" is not supported`},
		{Monitor{Type: "group"}, "groups are not supported"},
		{Monitor{Type: "http", URL: "https://x", UpsideDown: true}, "upside-down"},
		{Monitor{Type: "keyword", URL: "https://x", Keyword: "down", InvertKeyword: true}, "inverted keyword"},
		{Monitor{Type: "http", URL: "https://x", Body: "{}"}, "request body"},
		{Monitor{Type: "http", URL: "https://x", AuthMethod: "ntlm"}, "ntlm authentication"},
		{Monitor{Type: "dns", Hostname: "example.com", DNSResolveType: "SRV"}, "SRV records"},
	}
	for _, tt := range tests {
		tt.in.Name = "M"
		res, got := convertOne(t, tt.in)
		if len(got) != 0 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Reason, tt.reason) {
			t.Errorf("%s: monitors %v, skipped %+v, want reason %q", tt.in.Type, got, res.Skipped, tt.reason)
		}
	}

	paused := Convert(&Source{Monitors: []Monitor{{Name: "Old", Type: "http", URL: "https://x"}}})
	if len(paused.Skipped) != 1 || paused.Skipped[0].Reason != "paused in Uptime Kuma" {
		t.Errorf("paused monitor: %+v", paused.Skipped)
	}
}

func TestConvertTiming(t *testing.T) {
	tests := []struct {
		interval   int
		timeout    float64
		maxRetries int
		want       PantauMonitor
	}{
		{60, 10, 1, PantauMonitor{}}, // all pantau defaults
		{300, 0, 0, PantauMonitor{Interval: "5m", Timeout: "4m", FailureThreshold: 1}},   // old DB: timeout 0 means 80%
		{20, 30, 3, PantauMonitor{Interval: "20s", Timeout: "16s", FailureThreshold: 4}}, // timeout >= interval
		{90, 2.5, 1, PantauMonitor{Interval: "90s", Timeout: "2500ms"}},
	}
	for _, tt := range tests {
		m := active(Monitor{Name: "M", Type: "port", Hostname: "h", Port: 1, Interval: tt.interval, Timeout: tt.timeout, MaxRetries: tt.maxRetries})
		if tt.timeout == 0 {
			m.Timeout = 0
		}
		got := Convert(&Source{Monitors: []Monitor{m}}).File.Monitors[0]
		if got.Interval != tt.want.Interval || got.Timeout != tt.want.Timeout || got.FailureThreshold != tt.want.FailureThreshold {
			t.Errorf("interval %d timeout %v retries %d: got %s/%s/%d, want %s/%s/%d", tt.interval, tt.timeout, tt.maxRetries,
				got.Interval, got.Timeout, got.FailureThreshold, tt.want.Interval, tt.want.Timeout, tt.want.FailureThreshold)
		}
	}
}

func TestConvertExpectedStatus(t *testing.T) {
	tests := []struct {
		accepted string
		want     []any
	}{
		{`["200-299"]`, nil},
		{`["200-299","300-399"]`, nil},
		{`["200-299","401"]`, []any{"200-299", 401}},
		{`["418"]`, []any{418}},
	}
	for _, tt := range tests {
		_, got := convertOne(t, Monitor{Name: "M", Type: "http", URL: "https://x", AcceptedStatus: tt.accepted})
		if !reflect.DeepEqual(got[0].ExpectedStatus, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.accepted, got[0].ExpectedStatus, tt.want)
		}
	}
}

func TestConvertAuthGoesToSecrets(t *testing.T) {
	res, got := convertOne(t, Monitor{Name: "Admin", Type: "http", URL: "https://x",
		AuthMethod: "basic", BasicAuthUser: "admin", BasicAuthPass: "hunter2", Headers: `{"X-Env":"prod"}`})
	if h := got[0].Headers; h["Authorization"] != "${ADMIN_AUTHORIZATION}" || h["X-Env"] != "prod" {
		t.Errorf("headers = %v", h)
	}
	if v := res.Env["ADMIN_AUTHORIZATION"]; v != "Basic YWRtaW46aHVudGVyMg==" {
		t.Errorf("env = %v", res.Env)
	}

	res, got = convertOne(t, Monitor{Name: "API", Type: "http", URL: "https://x", AuthMethod: "bearer", BearerToken: "tok"})
	if got[0].Headers["Authorization"] != "${API_AUTHORIZATION}" || res.Env["API_AUTHORIZATION"] != "Bearer tok" {
		t.Errorf("bearer: headers %v env %v", got[0].Headers, res.Env)
	}

	// Like Kuma, leftover credentials without auth_method are not sent.
	_, got = convertOne(t, Monitor{Name: "Plain", Type: "http", URL: "https://x", BasicAuthUser: "old"})
	if got[0].Headers != nil {
		t.Errorf("leftover credentials became headers: %v", got[0].Headers)
	}
}

func TestConvertCertificateMonitorAndUniqueIDs(t *testing.T) {
	src := &Source{Monitors: []Monitor{
		active(Monitor{ID: 1, Name: "Website", Type: "http", URL: "https://example.com", ExpiryNotification: true}),
		active(Monitor{ID: 2, Name: "Website", Type: "http", URL: "http://example.org", ExpiryNotification: true}),
	}}
	got := Convert(src).File.Monitors
	var summary []string
	for _, m := range got {
		summary = append(summary, m.ID+"|"+m.Name+"|"+m.Type)
	}
	want := []string{"|Website|http", "|Website certificate|ssl", "website-2|Website|http"}
	if !reflect.DeepEqual(summary, want) {
		t.Errorf("got %v, want %v (http:// gets no certificate monitor)", summary, want)
	}
}

func TestConvertNotifications(t *testing.T) {
	src := &Source{
		Monitors: []Monitor{
			active(Monitor{ID: 1, Name: "Site", Type: "http", URL: "https://x"}),
			active(Monitor{ID: 2, Name: "Paused", Type: "http", URL: "https://y"}),
		},
		Notifications: []Notification{
			{ID: 1, Name: "Ops Telegram", Active: true, Type: "telegram",
				Config: map[string]any{"telegramBotToken": "123:ABC", "telegramChatID": float64(-100123)}},
			{ID: 2, Name: "Mail", Active: true, Type: "smtp", Config: map[string]any{
				"smtpHost": "smtp.example.com", "smtpPort": float64(587), "smtpUsername": "bot", "smtpPassword": "pw",
				"smtpFrom": "kuma@example.com", "smtpTo": "a@example.com, b@example.com", "smtpCC": "c@example.com"}},
			{ID: 3, Name: "Pushover", Active: true, Type: "pushover"},
			{ID: 4, Name: "Unused Slack", Active: true, Type: "slack", Config: map[string]any{"slackwebhookURL": "https://hooks"}},
		},
		Links: map[int64][]int64{1: {1, 2, 3}, 2: {4}},
	}
	src.Monitors[1].Active = false
	res := Convert(src)

	if n := len(res.File.Notifiers); n != 2 {
		t.Fatalf("notifiers = %+v, want telegram and email only (slack is used by a paused monitor)", res.File.Notifiers)
	}
	tg, mail := res.File.Notifiers[0], res.File.Notifiers[1]
	if tg.Name != "ops-telegram" || tg.BotToken != "${OPS_TELEGRAM_BOT_TOKEN}" || tg.ChatID != "-100123" {
		t.Errorf("telegram = %+v", tg)
	}
	if mail.Type != "email" || mail.SMTPPort != 0 || mail.Password != "${MAIL_PASSWORD}" ||
		!reflect.DeepEqual(mail.To, []string{"a@example.com", "b@example.com", "c@example.com"}) {
		t.Errorf("email = %+v", mail)
	}
	if res.Env["OPS_TELEGRAM_BOT_TOKEN"] != "123:ABC" || res.Env["MAIL_PASSWORD"] != "pw" {
		t.Errorf("env = %v", res.Env)
	}
	if notify := res.File.Monitors[0].Notify; !reflect.DeepEqual(notify, []string{"ops-telegram", "mail"}) {
		t.Errorf("notify = %v", notify)
	}
	if len(res.Skipped) != 2 || res.Skipped[1].Name != "Pushover" {
		t.Errorf("skipped = %+v, want the paused monitor and Pushover", res.Skipped)
	}
}

func TestEmailSecurity(t *testing.T) {
	tests := []struct {
		config map[string]any
		want   string
	}{
		{map[string]any{"smtpPort": float64(465), "smtpSecure": true}, ""}, // pantau's default on 465
		{map[string]any{"smtpPort": float64(2465), "smtpSecure": true}, "tls"},
		{map[string]any{"smtpPort": float64(465)}, "starttls"}, // not secure on 465 means STARTTLS
		{map[string]any{"smtpPort": float64(25), "smtpIgnoreSTARTTLS": true, "smtpPassword": ""}, "none"},
	}
	for _, tt := range tests {
		tt.config["smtpHost"], tt.config["smtpFrom"], tt.config["smtpTo"] = "h", "a@example.com", "b@example.com"
		pn, reason := (&converter{res: &Result{Env: map[string]string{}}}).emailNotifier(
			Notification{Name: "Mail", Type: "smtp", Config: tt.config}, PantauNotifier{Name: "mail"})
		if reason != "" || pn.Security != tt.want {
			t.Errorf("%v: security %q (%s), want %q", tt.config, pn.Security, reason, tt.want)
		}
	}
}

// Whatever Convert produces must load in pantau.
func TestConvertedFileIsValid(t *testing.T) {
	src := &Source{
		Monitors: []Monitor{
			active(Monitor{ID: 1, Name: "Site", Type: "keyword", URL: "https://example.com", Keyword: "ok",
				ExpiryNotification: true, AuthMethod: "bearer", BearerToken: "t", AcceptedStatus: `["200-299","401"]`}),
			active(Monitor{ID: 2, Name: "DNS", Type: "dns", Hostname: "example.com", DNSResolveServer: "1.1.1.1", Port: 53}),
			active(Monitor{ID: 3, Name: "Ping", Type: "ping", Hostname: "10.0.0.1", PingCount: 50}),
		},
		Notifications: []Notification{{ID: 1, Name: "Hook", Active: true, Type: "webhook",
			Config: map[string]any{"webhookURL": "https://example.com/hook"}}},
		Links: map[int64][]int64{1: {1}},
	}
	res := Convert(src)
	text, err := res.File.YAML(time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(text, res.Env); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if strings.Contains(string(text), "Bearer") || strings.Contains(string(text), "example.com/hook") {
		t.Errorf("secret leaked into YAML:\n%s", text)
	}
	if !strings.Contains(string(EnvFile(res.Env)), "SITE_AUTHORIZATION=Bearer t\n") {
		t.Errorf("env file = %s", EnvFile(res.Env))
	}
}
