// Package kuma converts an Uptime Kuma database into a pantau configuration.
//
// It reads kuma.db directly: Uptime Kuma 2 removed the JSON backup, and the
// SQLite database is the same across 1.x and 2.x. Columns are read by name,
// so columns that an older version lacks simply read as zero.
package kuma

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"

	_ "modernc.org/sqlite" // pure-Go SQLite driver
)

// Monitor is the part of an Uptime Kuma monitor that pantau can use or must
// know about to refuse it.
type Monitor struct {
	ID                 int64
	Name               string
	Type               string
	Active             bool
	URL                string
	Method             string
	Hostname           string
	Port               int
	Keyword            string
	InvertKeyword      bool
	Interval           int     // seconds
	Timeout            float64 // seconds; 0 in old databases means interval * 0.8
	MaxRetries         int
	AcceptedStatus     string // JSON list such as ["200-299"]
	Headers            string // JSON object
	Body               string
	AuthMethod         string
	BasicAuthUser      string
	BasicAuthPass      string
	BearerToken        string
	IgnoreTLS          bool
	UpsideDown         bool
	ExpiryNotification bool
	DNSResolveType     string
	DNSResolveServer   string
	PingCount          int
}

// Notification is an Uptime Kuma notification channel. Config holds the
// provider's settings, such as telegramBotToken.
type Notification struct {
	ID     int64
	Name   string
	Active bool
	Type   string
	Config map[string]any
}

// Source is everything read from a Kuma database.
type Source struct {
	Monitors      []Monitor
	Notifications []Notification
	// Links maps a monitor ID to the IDs of its notifications.
	Links map[int64][]int64
}

// Read loads monitors and notifications from a kuma.db file, read-only.
func Read(ctx context.Context, path string) (*Source, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Opaque: path, RawQuery: "mode=ro"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	src := &Source{Links: map[int64][]int64{}}
	monitors, err := queryRows(ctx, db, "SELECT * FROM monitor ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("read monitors (is this an Uptime Kuma database?): %w", err)
	}
	for _, r := range monitors {
		src.Monitors = append(src.Monitors, monitorFromRow(r))
	}

	notifications, err := queryRows(ctx, db, "SELECT * FROM notification ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("read notifications: %w", err)
	}
	for _, r := range notifications {
		n, err := notificationFromRow(r)
		if err != nil {
			return nil, err
		}
		src.Notifications = append(src.Notifications, n)
	}

	links, err := queryRows(ctx, db, "SELECT monitor_id, notification_id FROM monitor_notification ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("read monitor notifications: %w", err)
	}
	for _, r := range links {
		m := r.int64("monitor_id")
		src.Links[m] = append(src.Links[m], r.int64("notification_id"))
	}
	return src, nil
}

func monitorFromRow(r row) Monitor {
	return Monitor{
		ID:                 r.int64("id"),
		Name:               r.str("name"),
		Type:               r.str("type"),
		Active:             r.bool("active"),
		URL:                r.str("url"),
		Method:             r.str("method"),
		Hostname:           r.str("hostname"),
		Port:               int(r.int64("port")),
		Keyword:            r.str("keyword"),
		InvertKeyword:      r.bool("invert_keyword"),
		Interval:           int(r.int64("interval")),
		Timeout:            r.float("timeout"),
		MaxRetries:         int(r.int64("maxretries")),
		AcceptedStatus:     r.str("accepted_statuscodes_json"),
		Headers:            r.str("headers"),
		Body:               r.str("body"),
		AuthMethod:         r.str("auth_method"),
		BasicAuthUser:      r.str("basic_auth_user"),
		BasicAuthPass:      r.str("basic_auth_pass"),
		BearerToken:        r.str("bearer_token"),
		IgnoreTLS:          r.bool("ignore_tls"),
		UpsideDown:         r.bool("upside_down"),
		ExpiryNotification: r.bool("expiry_notification"),
		DNSResolveType:     r.str("dns_resolve_type"),
		DNSResolveServer:   r.str("dns_resolve_server"),
		PingCount:          int(r.int64("ping_count")),
	}
}

func notificationFromRow(r row) (Notification, error) {
	n := Notification{ID: r.int64("id"), Name: r.str("name"), Active: r.bool("active"), Config: map[string]any{}}
	if raw := r.str("config"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &n.Config); err != nil {
			return n, fmt.Errorf("notification %q: config is not JSON: %w", n.Name, err)
		}
	}
	n.Type, _ = n.Config["type"].(string)
	return n, nil
}

// row is one result row keyed by column name. Missing columns read as zero.
type row map[string]any

func queryRows(ctx context.Context, db *sql.DB, query string) ([]row, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []row
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		r := make(row, len(cols))
		for i, c := range cols {
			r[c] = values[i]
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (r row) str(col string) string {
	switch v := r[col].(type) {
	case string:
		return v
	case []byte:
		return string(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return ""
	}
}

func (r row) int64(col string) int64 {
	switch v := r[col].(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	default:
		return 0
	}
}

func (r row) float(col string) float64 {
	switch v := r[col].(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case string:
		f, _ := strconv.ParseFloat(v, 64)
		return f
	default:
		return 0
	}
}

// bool accepts SQLite's 0/1 as well as true/false stored as text.
func (r row) bool(col string) bool {
	switch v := r[col].(type) {
	case bool:
		return v
	case int64:
		return v != 0
	case string:
		b, _ := strconv.ParseBool(v)
		return b
	default:
		return false
	}
}
