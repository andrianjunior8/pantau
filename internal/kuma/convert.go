package kuma

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/andrianjunior8/pantau/internal/config"
)

// Result is a converted configuration and what the user must know about it.
type Result struct {
	File File
	// Env holds secrets; File refers to them as ${NAME}.
	Env      map[string]string
	Skipped  []Skipped
	Warnings []string
}

// Skipped is something that could not be converted, and why.
type Skipped struct {
	Kind   string // "monitor" or "notification"
	Name   string
	Reason string
}

const (
	defaultInterval  = 60 * time.Second
	defaultThreshold = 2
)

var supportedRecordTypes = []string{"A", "AAAA", "CNAME", "MX", "NS", "TXT"}

// Convert turns a Kuma database into a pantau configuration. Paused monitors
// and features pantau lacks are skipped and reported, never approximated in
// a way that would change what a check means.
func Convert(src *Source) *Result {
	c := &converter{
		res:         &Result{Env: map[string]string{}},
		monitorIDs:  map[string]bool{},
		notifierIDs: map[string]bool{},
	}

	// Kuma monitor ID for each converted monitor, to wire notifications.
	var origin []int64
	for _, m := range src.Monitors {
		converted, reason := c.monitor(m)
		if reason != "" {
			c.skip("monitor", m.Name, reason)
			continue
		}
		for range converted {
			origin = append(origin, m.ID)
		}
		c.res.File.Monitors = append(c.res.File.Monitors, converted...)
	}

	names := c.notifications(src, origin)
	for i := range c.res.File.Monitors {
		for _, id := range src.Links[origin[i]] {
			if name, ok := names[id]; ok {
				c.res.File.Monitors[i].Notify = append(c.res.File.Monitors[i].Notify, name)
			}
		}
	}
	return c.res
}

type converter struct {
	res         *Result
	monitorIDs  map[string]bool
	notifierIDs map[string]bool
}

func (c *converter) skip(kind, name, reason string) {
	c.res.Skipped = append(c.res.Skipped, Skipped{Kind: kind, Name: name, Reason: reason})
}

func (c *converter) warn(kind, name, format string, args ...any) {
	c.res.Warnings = append(c.res.Warnings, fmt.Sprintf("%s %q: ", kind, name)+fmt.Sprintf(format, args...))
}

// secret stores value under an environment variable and returns the
// ${NAME} reference that goes into the YAML.
func (c *converter) secret(name, value string) string {
	c.res.Env[name] = value
	return "${" + name + "}"
}

// monitor converts one Kuma monitor. It returns the pantau monitors (an
// HTTPS monitor with certificate alerts adds an ssl one), or why it skipped.
func (c *converter) monitor(m Monitor) ([]PantauMonitor, string) {
	if !m.Active {
		return nil, "paused in Uptime Kuma"
	}
	if m.UpsideDown {
		return nil, "upside-down mode is not supported"
	}
	if m.Name == "" {
		m.Name = fmt.Sprintf("Monitor %d", m.ID)
	}

	id := c.claimMonitorID(m.Name, m.ID)
	var (
		pm     PantauMonitor
		reason string
	)
	switch m.Type {
	case "http", "keyword":
		pm, reason = c.httpMonitor(m, id)
	case "port":
		if m.Hostname == "" || m.Port <= 0 {
			reason = "no host or port"
			break
		}
		pm = PantauMonitor{Type: config.TypeTCP, Target: net.JoinHostPort(m.Hostname, strconv.Itoa(m.Port))}
	case "ping":
		pm, reason = c.pingMonitor(m)
	case "dns":
		pm, reason = c.dnsMonitor(m)
	case "group":
		reason = "groups are not supported; the monitors inside are imported on their own"
	default:
		reason = fmt.Sprintf("type %q is not supported", m.Type)
	}
	if reason != "" {
		delete(c.monitorIDs, id) // let a later monitor with the same name have it
		return nil, reason
	}
	c.applyTiming(&pm, m)
	pm.Name, pm.ID = m.Name, explicitID(id, m.Name)
	if strings.Contains(pm.Target+pm.Keyword, "$") {
		c.warn("monitor", m.Name, "contains \"$\", which pantau expands as an environment variable; check the result")
	}

	out := []PantauMonitor{pm}
	isHTTP := pm.Type == config.TypeHTTP || pm.Type == config.TypeKeyword
	if isHTTP && m.ExpiryNotification && strings.HasPrefix(m.URL, "https://") {
		name := m.Name + " certificate"
		certID := c.claimMonitorID(name, m.ID)
		out = append(out, PantauMonitor{ID: explicitID(certID, name), Name: name, Type: config.TypeSSL, Target: m.URL})
	}
	return out, ""
}

// httpMonitor converts http and keyword monitors. id names the secrets.
func (c *converter) httpMonitor(m Monitor, id string) (PantauMonitor, string) {
	if !strings.HasPrefix(m.URL, "http://") && !strings.HasPrefix(m.URL, "https://") {
		return PantauMonitor{}, "URL must start with http:// or https://"
	}
	if m.Body != "" {
		return PantauMonitor{}, "a request body is not supported"
	}
	pm := PantauMonitor{Type: config.TypeHTTP, Target: m.URL}
	if m.Type == "keyword" {
		if m.InvertKeyword {
			return PantauMonitor{}, "inverted keyword (\"must not contain\") is not supported"
		}
		if m.Keyword == "" {
			return PantauMonitor{}, "no keyword"
		}
		pm.Type, pm.Keyword = config.TypeKeyword, m.Keyword
	}
	if method := strings.ToUpper(m.Method); method != "" && method != "GET" {
		pm.Method = method
	}
	pm.Headers = c.headers(m)
	authorization, reason := c.authorization(m, envName(id, "authorization"))
	if reason != "" {
		return PantauMonitor{}, reason
	}
	if authorization != "" {
		if pm.Headers == nil {
			pm.Headers = map[string]string{}
		}
		pm.Headers["Authorization"] = authorization
	}
	pm.ExpectedStatus = c.expectedStatus(m)
	if m.IgnoreTLS {
		c.warn("monitor", m.Name, "ignores TLS errors in Uptime Kuma, but pantau verifies certificates; a self-signed certificate will report down")
	}
	return pm, ""
}

func (c *converter) headers(m Monitor) map[string]string {
	if strings.TrimSpace(m.Headers) == "" {
		return nil
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(m.Headers), &raw); err != nil {
		c.warn("monitor", m.Name, "headers are not a JSON object, so they were left out")
		return nil
	}
	headers := make(map[string]string, len(raw))
	for k, v := range raw {
		headers[k] = fmt.Sprint(v)
	}
	c.warn("monitor", m.Name, "headers were copied into the YAML as they are; move any secret into an environment variable")
	return headers
}

// authorization returns the Authorization header that replaces Kuma's basic
// or bearer authentication, as a reference to the secret stored under env.
// Like Kuma, it looks only at auth_method, not at leftover credentials.
func (c *converter) authorization(m Monitor, env string) (string, string) {
	switch method := strings.ToLower(m.AuthMethod); method {
	case "", "none":
		return "", ""
	case "basic":
		token := base64.StdEncoding.EncodeToString([]byte(m.BasicAuthUser + ":" + m.BasicAuthPass))
		return c.secret(env, "Basic "+token), ""
	case "bearer":
		if m.BearerToken == "" {
			return "", ""
		}
		return c.secret(env, "Bearer "+m.BearerToken), ""
	default:
		return "", fmt.Sprintf("%s authentication is not supported", method)
	}
}

// expectedStatus converts Kuma's accepted codes such as ["200-299", "401"]
// into entries for expected_status: codes as numbers, ranges as "200-299".
// Exactly 2xx, or 2xx and 3xx, is left to pantau's default, which accepts
// both: like Kuma, pantau follows redirects, so 3xx is rarely the answer.
func (c *converter) expectedStatus(m Monitor) []any {
	if m.AcceptedStatus == "" {
		return nil
	}
	var specs []string
	if err := json.Unmarshal([]byte(m.AcceptedStatus), &specs); err != nil {
		c.warn("monitor", m.Name, "accepted status codes are unreadable; using pantau's default (2xx and 3xx)")
		return nil
	}
	var (
		entries []any
		codes   []int
	)
	for _, spec := range specs {
		lo, hi, err := config.ParseStatusRange(spec)
		if err != nil {
			c.warn("monitor", m.Name, "accepted status %q is unreadable; using pantau's default (2xx and 3xx)", spec)
			return nil
		}
		if lo == hi {
			entries = append(entries, lo)
		} else {
			entries = append(entries, fmt.Sprintf("%d-%d", lo, hi))
		}
		for code := lo; code <= hi; code++ {
			if !slices.Contains(codes, code) {
				codes = append(codes, code)
			}
		}
	}
	slices.Sort(codes)
	if isRange(codes, 200, 299) || isRange(codes, 200, 399) {
		return nil
	}
	return entries
}

// isRange reports whether sorted, distinct codes are exactly lo through hi.
func isRange(codes []int, lo, hi int) bool {
	return len(codes) == hi-lo+1 && codes[0] == lo && codes[len(codes)-1] == hi
}

func (c *converter) pingMonitor(m Monitor) (PantauMonitor, string) {
	if m.Hostname == "" {
		return PantauMonitor{}, "no host"
	}
	pm := PantauMonitor{Type: config.TypePing, Target: m.Hostname}
	switch {
	case m.PingCount > config.MaxPingPackets:
		pm.Packets = config.MaxPingPackets
		c.warn("monitor", m.Name, "sends %d pings per check; pantau sends at most %d", m.PingCount, config.MaxPingPackets)
	case m.PingCount > 0 && m.PingCount != config.DefaultPingPackets:
		pm.Packets = m.PingCount
	}
	return pm, ""
}

func (c *converter) dnsMonitor(m Monitor) (PantauMonitor, string) {
	if m.Hostname == "" || strings.ContainsAny(m.Hostname, ":/ ") {
		return PantauMonitor{}, "host must be a domain name"
	}
	recordType := strings.ToUpper(m.DNSResolveType)
	if recordType == "" {
		recordType = config.DefaultRecordType
	}
	if !slices.Contains(supportedRecordTypes, recordType) {
		return PantauMonitor{}, fmt.Sprintf("%s records are not supported", recordType)
	}
	pm := PantauMonitor{Type: config.TypeDNS, Target: m.Hostname}
	if recordType != config.DefaultRecordType {
		pm.RecordType = recordType
	}
	servers := strings.Split(m.DNSResolveServer, ",")
	if server := strings.TrimSpace(servers[0]); server != "" {
		pm.Resolver = server
		if m.Port > 0 && strconv.Itoa(m.Port) != config.DefaultDNSPort {
			pm.Resolver = net.JoinHostPort(server, strconv.Itoa(m.Port))
		}
	}
	if len(servers) > 1 {
		c.warn("monitor", m.Name, "asks several resolvers; pantau asks only the first, %s", pm.Resolver)
	}
	return pm, ""
}

// applyTiming sets interval, timeout and failure_threshold, leaving out
// whatever equals pantau's default.
func (c *converter) applyTiming(pm *PantauMonitor, m Monitor) {
	interval := time.Duration(max(m.Interval, int(config.MinInterval.Seconds()))) * time.Second
	if m.Interval <= 0 {
		interval = defaultInterval
	}
	// Kuma's default timeout is 80% of the interval; old databases store 0 for it.
	timeout := time.Duration(m.Timeout * float64(time.Second)).Round(time.Millisecond)
	if timeout <= 0 || timeout >= interval {
		timeout = interval * 8 / 10
	}
	if interval != defaultInterval {
		pm.Interval = formatDuration(interval)
	}
	if timeout != config.DefaultTimeout {
		pm.Timeout = formatDuration(timeout)
	}
	// Kuma retries maxretries times after the first failure before alerting.
	if threshold := m.MaxRetries + 1; threshold != defaultThreshold {
		pm.FailureThreshold = threshold
	}
}

// formatDuration writes d in its largest whole unit: 5m rather than 5m0s.
func formatDuration(d time.Duration) string {
	for _, u := range []struct {
		unit   time.Duration
		suffix string
	}{{time.Hour, "h"}, {time.Minute, "m"}, {time.Second, "s"}} {
		if d%u.unit == 0 {
			return fmt.Sprintf("%d%s", d/u.unit, u.suffix)
		}
	}
	return fmt.Sprintf("%dms", d.Milliseconds())
}

// claimMonitorID returns an ID for name that no other monitor uses.
func (c *converter) claimMonitorID(name string, kumaID int64) string {
	base := config.Slugify(name)
	if base == "" {
		base = fmt.Sprintf("monitor-%d", kumaID)
	}
	return uniqueName(base, c.monitorIDs)
}

// explicitID returns id for the YAML, or "" when pantau would derive the
// same ID from the name by itself.
func explicitID(id, name string) string {
	if id == config.Slugify(name) {
		return ""
	}
	return id
}

// uniqueName returns base, or base-2, base-3... if taken, and marks it taken.
func uniqueName(base string, taken map[string]bool) string {
	name := base
	for n := 2; taken[name]; n++ {
		name = fmt.Sprintf("%s-%d", base, n)
	}
	taken[name] = true
	return name
}
