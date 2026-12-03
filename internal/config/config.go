// Package config loads and validates pantau's YAML configuration.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Monitor types supported by the checker package.
const (
	TypeHTTP    = "http"
	TypeKeyword = "keyword"
	TypeTCP     = "tcp"
	TypeSSL     = "ssl"
	TypeDNS     = "dns"
	TypePing    = "ping"
)

// DNS record types a dns monitor can query.
const (
	RecordA     = "A"
	RecordAAAA  = "AAAA"
	RecordCNAME = "CNAME"
	RecordMX    = "MX"
	RecordNS    = "NS"
	RecordTXT   = "TXT"
)

var recordTypes = []string{RecordA, RecordAAAA, RecordCNAME, RecordMX, RecordNS, RecordTXT}

// Notifier types supported by the notify package.
const (
	NotifierTelegram = "telegram"
	NotifierDiscord  = "discord"
	NotifierWebhook  = "webhook"
	NotifierSlack    = "slack"
	NotifierEmail    = "email"
)

// Config is the root of pantau.yaml.
type Config struct {
	Server      ServerConfig        `yaml:"server"`
	Storage     StorageConfig       `yaml:"storage"`
	Metrics     MetricsConfig       `yaml:"metrics"`
	Notifiers   []NotifierConfig    `yaml:"notifiers"`
	Monitors    []MonitorConfig     `yaml:"monitors"`
	Maintenance []MaintenanceConfig `yaml:"maintenance"`
}

// MaintenanceConfig is a planned window during which checks of the listed
// monitors still run but do not count toward uptime, open incidents or
// send alerts. Set either start/end (one-off) or repeat (recurring).
// Parsing and validation live in the maintenance package.
type MaintenanceConfig struct {
	Name string `yaml:"name"`
	// Monitors lists monitor IDs; empty means every monitor.
	Monitors []string `yaml:"monitors"`
	// Timezone is an IANA name such as Asia/Jakarta. Default: the server's
	// local time zone (UTC in the Docker image unless TZ is set).
	Timezone string `yaml:"timezone"`
	// Start and End: RFC 3339 ("2026-12-10T22:00:00+07:00") or
	// "2026-12-10 22:00" in Timezone.
	Start  string        `yaml:"start"`
	End    string        `yaml:"end"`
	Repeat *RepeatConfig `yaml:"repeat"`
	// Notify lists notifiers told when the window starts and ends; empty
	// means the window is not announced.
	Notify []string `yaml:"notify"`
}

// RepeatConfig describes a recurring maintenance window.
type RepeatConfig struct {
	// Days such as [mon, fri] or [monday]; empty means every day.
	Days     []string      `yaml:"days"`
	At       string        `yaml:"at"` // "HH:MM" in the window's time zone
	Duration time.Duration `yaml:"duration"`
}

// MetricsConfig controls the Prometheus /metrics endpoint.
type MetricsConfig struct {
	Enabled bool `yaml:"enabled"`
	// Token, when set, requires "Authorization: Bearer <token>" on /metrics
	// (and exempts /metrics from server basic auth). Without it, /metrics
	// follows server.auth like every other page.
	Token string `yaml:"token"`
}

// ServerConfig controls the HTTP server and status page.
type ServerConfig struct {
	Addr  string     `yaml:"addr"`
	Title string     `yaml:"title"`
	Auth  AuthConfig `yaml:"auth"`
}

// AuthConfig enables HTTP basic auth on the whole UI and API when both fields are set.
type AuthConfig struct {
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// Enabled reports whether basic auth is configured.
func (a AuthConfig) Enabled() bool { return a.Username != "" && a.Password != "" }

// StorageConfig controls the SQLite database.
type StorageConfig struct {
	Path      string        `yaml:"path"`
	Retention time.Duration `yaml:"retention"`
}

// NotifierConfig describes one notification channel.
type NotifierConfig struct {
	Name string `yaml:"name"`
	Type string `yaml:"type"`

	// Telegram.
	BotToken string `yaml:"bot_token"`
	ChatID   string `yaml:"chat_id"`

	// Discord, Slack or generic webhook URL.
	URL string `yaml:"url"`

	// Email (SMTP).
	SMTPHost string `yaml:"smtp_host"`
	SMTPPort int    `yaml:"smtp_port"`
	// Security: starttls, tls (implicit, usually port 465) or none.
	Security string   `yaml:"security"`
	Username string   `yaml:"username"`
	Password string   `yaml:"password"`
	From     string   `yaml:"from"`
	To       []string `yaml:"to"`
}

// SMTP connection security modes.
const (
	SMTPStartTLS = "starttls"
	SMTPTLS      = "tls"
	SMTPNone     = "none"
)

// MonitorConfig describes one monitored target.
type MonitorConfig struct {
	ID               string            `yaml:"id"`
	Name             string            `yaml:"name"`
	Type             string            `yaml:"type"`
	Target           string            `yaml:"target"`
	Interval         time.Duration     `yaml:"interval"`
	Timeout          time.Duration     `yaml:"timeout"`
	Method           string            `yaml:"method"`
	Headers          map[string]string `yaml:"headers"`
	ExpectedStatus   StatusCodes       `yaml:"expected_status"`
	Keyword          string            `yaml:"keyword"`
	FailureThreshold int               `yaml:"failure_threshold"`
	Notify           []string          `yaml:"notify"`
	// WarnBefore (ssl only): report the monitor degraded when the certificate
	// chain expires within this duration.
	WarnBefore time.Duration `yaml:"warn_before"`
	// DegradedLatency: report a successful check slower than this as degraded.
	DegradedLatency time.Duration `yaml:"degraded_latency"`

	// RecordType (dns only): A, AAAA, CNAME, MX, NS or TXT. Default A.
	RecordType string `yaml:"record_type"`
	// ExpectedRecords (dns only): values that must all be in the answer.
	ExpectedRecords []string `yaml:"expected_records"`
	// Resolver (dns only): DNS server as host or host:port. Default: the
	// system resolver.
	Resolver string `yaml:"resolver"`

	// Packets (ping only): echo requests sent per check. Default 3.
	Packets int `yaml:"packets"`
}

// Defaults applied when a field is left empty.
const (
	DefaultAddr             = ":8080"
	DefaultTitle            = "Status"
	DefaultDBPath           = "pantau.db"
	DefaultRetention        = 90 * 24 * time.Hour
	DefaultInterval         = 60 * time.Second
	DefaultTimeout          = 10 * time.Second
	DefaultFailureThreshold = 2
	MinInterval             = 5 * time.Second
	// Certificates change rarely, so ssl monitors default to an hourly check.
	DefaultSSLInterval   = time.Hour
	DefaultSSLWarnBefore = 14 * 24 * time.Hour
	DefaultRecordType    = RecordA
	DefaultDNSPort       = "53"
	DefaultSMTPPort      = 587
	DefaultPingPackets   = 3
	MaxPingPackets       = 20
	smtpImplicitTLSPort  = 465
)

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Slugify turns a display name into a stable URL-safe ID.
func Slugify(s string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// Load reads a YAML file, expands ${ENV_VARS}, applies defaults and validates it.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return Parse(raw)
}

// Parse is Load without the file read; useful for tests.
func Parse(raw []byte) (*Config, error) {
	expanded := os.ExpandEnv(string(raw))
	var cfg Config
	dec := yaml.NewDecoder(strings.NewReader(expanded))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Server.Addr == "" {
		c.Server.Addr = DefaultAddr
	}
	if c.Server.Title == "" {
		c.Server.Title = DefaultTitle
	}
	if c.Storage.Path == "" {
		c.Storage.Path = DefaultDBPath
	}
	if c.Storage.Retention == 0 {
		c.Storage.Retention = DefaultRetention
	}
	for i := range c.Notifiers {
		if n := &c.Notifiers[i]; n.Type == NotifierEmail {
			n.applyEmailDefaults()
		}
	}
	for i := range c.Monitors {
		m := &c.Monitors[i]
		if m.ID == "" {
			m.ID = Slugify(m.Name)
		}
		if m.Interval == 0 {
			m.Interval = DefaultInterval
			if m.Type == TypeSSL {
				m.Interval = DefaultSSLInterval
			}
		}
		if m.Type == TypeSSL && m.WarnBefore == 0 {
			m.WarnBefore = DefaultSSLWarnBefore
		}
		if m.Timeout == 0 {
			m.Timeout = DefaultTimeout
		}
		if m.FailureThreshold == 0 {
			m.FailureThreshold = DefaultFailureThreshold
		}
		if m.Method == "" && (m.Type == TypeHTTP || m.Type == TypeKeyword) {
			m.Method = "GET"
		}
		if m.Type == TypeDNS {
			m.applyDNSDefaults()
		}
		if m.Type == TypePing && m.Packets == 0 {
			m.Packets = DefaultPingPackets
		}
	}
}

func (n *NotifierConfig) applyEmailDefaults() {
	if n.SMTPPort == 0 {
		n.SMTPPort = DefaultSMTPPort
	}
	n.Security = strings.ToLower(n.Security)
	if n.Security == "" {
		n.Security = SMTPStartTLS
		if n.SMTPPort == smtpImplicitTLSPort {
			n.Security = SMTPTLS
		}
	}
}

func (m *MonitorConfig) applyDNSDefaults() {
	m.RecordType = strings.ToUpper(m.RecordType)
	if m.RecordType == "" {
		m.RecordType = DefaultRecordType
	}
	if m.Resolver != "" {
		if _, _, err := net.SplitHostPort(m.Resolver); err != nil {
			m.Resolver = net.JoinHostPort(strings.Trim(m.Resolver, "[]"), DefaultDNSPort)
		}
	}
}

// Validate returns every problem found, joined, so users can fix them in one pass.
func (c *Config) Validate() error {
	var errs []error
	notifiers := make(map[string]bool, len(c.Notifiers))
	for i, n := range c.Notifiers {
		where := fmt.Sprintf("notifiers[%d] (%s)", i, n.Name)
		if n.Name == "" {
			errs = append(errs, fmt.Errorf("%s: name is required", where))
		}
		if notifiers[n.Name] {
			errs = append(errs, fmt.Errorf("%s: duplicate name", where))
		}
		notifiers[n.Name] = true
		switch n.Type {
		case NotifierTelegram:
			if n.BotToken == "" || n.ChatID == "" {
				errs = append(errs, fmt.Errorf("%s: telegram needs bot_token and chat_id", where))
			}
		case NotifierEmail:
			errs = append(errs, n.validateEmail(where)...)
		case NotifierDiscord, NotifierSlack, NotifierWebhook:
			if !strings.HasPrefix(n.URL, "http://") && !strings.HasPrefix(n.URL, "https://") {
				errs = append(errs, fmt.Errorf("%s: url must start with http:// or https://", where))
			}
		default:
			errs = append(errs, fmt.Errorf("%s: unknown type %q", where, n.Type))
		}
	}

	for i, mw := range c.Maintenance {
		for _, n := range mw.Notify {
			if !notifiers[n] {
				errs = append(errs, fmt.Errorf("maintenance[%d] (%s): notify references unknown notifier %q", i, mw.Name, n))
			}
		}
	}

	if c.Metrics.Token != "" && !c.Metrics.Enabled {
		errs = append(errs, errors.New("metrics.token is set but metrics.enabled is false"))
	}
	if len(c.Monitors) == 0 {
		errs = append(errs, errors.New("at least one monitor is required"))
	}
	ids := make(map[string]bool, len(c.Monitors))
	for i, m := range c.Monitors {
		where := fmt.Sprintf("monitors[%d] (%s)", i, m.Name)
		if m.Name == "" {
			errs = append(errs, fmt.Errorf("%s: name is required", where))
		}
		if m.ID == "" {
			errs = append(errs, fmt.Errorf("%s: id is empty; set id or use a name with letters or digits", where))
		} else if ids[m.ID] {
			errs = append(errs, fmt.Errorf("%s: duplicate id %q", where, m.ID))
		}
		ids[m.ID] = true
		if m.Target == "" {
			errs = append(errs, fmt.Errorf("%s: target is required", where))
		}
		switch m.Type {
		case TypeHTTP:
		case TypeKeyword:
			if m.Keyword == "" {
				errs = append(errs, fmt.Errorf("%s: keyword monitor needs keyword", where))
			}
		case TypeTCP:
			if !strings.Contains(m.Target, ":") {
				errs = append(errs, fmt.Errorf("%s: tcp target must be host:port", where))
			}
		case TypeSSL:
			if strings.Contains(m.Target, "://") && !strings.HasPrefix(m.Target, "https://") {
				errs = append(errs, fmt.Errorf("%s: ssl target must be host, host:port or an https:// URL", where))
			}
			if m.WarnBefore < 0 {
				errs = append(errs, fmt.Errorf("%s: warn_before must not be negative", where))
			}
		case TypeDNS:
			errs = append(errs, m.validateDNS(where)...)
		case TypePing:
			errs = append(errs, m.validatePing(where)...)
		default:
			errs = append(errs, fmt.Errorf("%s: unknown type %q (want http, keyword, tcp, ssl, dns or ping)", where, m.Type))
		}
		if m.Type != TypeDNS && (m.RecordType != "" || len(m.ExpectedRecords) > 0 || m.Resolver != "") {
			errs = append(errs, fmt.Errorf("%s: record_type, expected_records and resolver only apply to dns monitors", where))
		}
		if m.Type != TypePing && m.Packets != 0 {
			errs = append(errs, fmt.Errorf("%s: packets only applies to ping monitors", where))
		}
		if m.DegradedLatency < 0 {
			errs = append(errs, fmt.Errorf("%s: degraded_latency must not be negative", where))
		} else if m.DegradedLatency > 0 && m.DegradedLatency >= m.Timeout {
			errs = append(errs, fmt.Errorf("%s: degraded_latency must be shorter than timeout", where))
		}
		if m.WarnBefore != 0 && m.Type != TypeSSL {
			errs = append(errs, fmt.Errorf("%s: warn_before only applies to ssl monitors", where))
		}
		if (m.Type == TypeHTTP || m.Type == TypeKeyword) &&
			!strings.HasPrefix(m.Target, "http://") && !strings.HasPrefix(m.Target, "https://") {
			errs = append(errs, fmt.Errorf("%s: target must start with http:// or https://", where))
		}
		if m.Interval < MinInterval {
			errs = append(errs, fmt.Errorf("%s: interval must be at least %s", where, MinInterval))
		}
		if m.Timeout >= m.Interval {
			errs = append(errs, fmt.Errorf("%s: timeout must be shorter than interval", where))
		}
		if m.FailureThreshold < 1 {
			errs = append(errs, fmt.Errorf("%s: failure_threshold must be at least 1", where))
		}
		for _, n := range m.Notify {
			if !notifiers[n] {
				errs = append(errs, fmt.Errorf("%s: notify references unknown notifier %q", where, n))
			}
		}
	}
	return errors.Join(errs...)
}

func (n NotifierConfig) validateEmail(where string) []error {
	var errs []error
	if n.SMTPHost == "" {
		errs = append(errs, fmt.Errorf("%s: email needs smtp_host", where))
	}
	if n.SMTPPort < 1 || n.SMTPPort > 65535 {
		errs = append(errs, fmt.Errorf("%s: smtp_port must be between 1 and 65535", where))
	}
	switch n.Security {
	case SMTPStartTLS, SMTPTLS:
	case SMTPNone:
		if n.Password != "" {
			errs = append(errs, fmt.Errorf("%s: refusing to send a password without TLS; use security starttls or tls", where))
		}
	default:
		errs = append(errs, fmt.Errorf("%s: unknown security %q (want starttls, tls or none)", where, n.Security))
	}
	if (n.Username == "") != (n.Password == "") {
		errs = append(errs, fmt.Errorf("%s: set both username and password, or neither", where))
	}
	if _, err := mail.ParseAddress(n.From); err != nil {
		errs = append(errs, fmt.Errorf("%s: from must be an email address", where))
	}
	if len(n.To) == 0 {
		errs = append(errs, fmt.Errorf("%s: email needs at least one address in to", where))
	}
	for _, to := range n.To {
		if _, err := mail.ParseAddress(to); err != nil {
			errs = append(errs, fmt.Errorf("%s: to: %q is not an email address", where, to))
		}
	}
	return errs
}

func (m MonitorConfig) validatePing(where string) []error {
	var errs []error
	// An IPv6 literal contains colons; anything else with one is host:port.
	if _, err := netip.ParseAddr(m.Target); err != nil && strings.ContainsAny(m.Target, ":/ ") {
		errs = append(errs, fmt.Errorf("%s: ping target must be a host name or IP address, without port or scheme", where))
	}
	if m.Packets < 1 || m.Packets > MaxPingPackets {
		errs = append(errs, fmt.Errorf("%s: packets must be between 1 and %d", where, MaxPingPackets))
	}
	return errs
}

func (m MonitorConfig) validateDNS(where string) []error {
	var errs []error
	if strings.ContainsAny(m.Target, ":/ ") {
		errs = append(errs, fmt.Errorf("%s: dns target must be a domain name such as example.com", where))
	}
	if !slices.Contains(recordTypes, m.RecordType) {
		errs = append(errs, fmt.Errorf("%s: unknown record_type %q (want %s)", where, m.RecordType, strings.Join(recordTypes, ", ")))
	}
	if m.RecordType == RecordA || m.RecordType == RecordAAAA {
		wantIPv4 := m.RecordType == RecordA
		family := "IPv6"
		if wantIPv4 {
			family = "IPv4"
		}
		for _, r := range m.ExpectedRecords {
			addr, err := netip.ParseAddr(r)
			if err != nil || addr.Is4() != wantIPv4 {
				errs = append(errs, fmt.Errorf("%s: expected_records: %q is not an %s address", where, r, family))
			}
		}
	}
	if m.Resolver != "" {
		if host, _, err := net.SplitHostPort(m.Resolver); err != nil || host == "" {
			errs = append(errs, fmt.Errorf("%s: resolver must be host or host:port", where))
		}
	}
	return errs
}
