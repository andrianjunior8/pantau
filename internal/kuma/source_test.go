package kuma

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// createKumaDB builds a database with Kuma's table and column names. A 1.x
// database lacks the columns that 2.x migrations added, such as ping_count.
func createKumaDB(t *testing.T, modern bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kuma.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	extra := ""
	if modern {
		extra = ", ping_count INTEGER DEFAULT 1 NOT NULL, bearer_token TEXT"
	}
	for _, stmt := range []string{
		`CREATE TABLE monitor (id INTEGER PRIMARY KEY, name VARCHAR(150), active BOOLEAN DEFAULT 1 NOT NULL,
			interval INTEGER DEFAULT 20 NOT NULL, url TEXT, type VARCHAR(20), hostname VARCHAR(255), port INTEGER,
			keyword VARCHAR(255), maxretries INTEGER DEFAULT 0 NOT NULL, timeout DOUBLE DEFAULT 0 NOT NULL,
			accepted_statuscodes_json TEXT DEFAULT '["200-299"]' NOT NULL, method TEXT DEFAULT 'GET' NOT NULL,
			headers TEXT, body TEXT, auth_method VARCHAR(250), basic_auth_user TEXT, basic_auth_pass TEXT,
			ignore_tls BOOLEAN DEFAULT 0 NOT NULL, upside_down BOOLEAN DEFAULT 0 NOT NULL,
			expiry_notification BOOLEAN DEFAULT 1, invert_keyword BOOLEAN DEFAULT 0 NOT NULL,
			dns_resolve_type VARCHAR(5), dns_resolve_server VARCHAR(255)` + extra + `)`,
		`CREATE TABLE notification (id INTEGER PRIMARY KEY, name VARCHAR(255), active BOOLEAN DEFAULT 1 NOT NULL,
			user_id INTEGER NOT NULL, is_default BOOLEAN DEFAULT 0 NOT NULL, config TEXT)`,
		`CREATE TABLE monitor_notification (id INTEGER PRIMARY KEY, monitor_id INTEGER NOT NULL, notification_id INTEGER NOT NULL)`,
		`INSERT INTO monitor (id, name, interval, url, type, keyword, maxretries, timeout, headers)
			VALUES (1, 'API', 30, 'https://api.example.com', 'keyword', 'ok', 2, 24.5, '{"X-Env":"prod"}')`,
		`INSERT INTO monitor (id, name, active, type, hostname) VALUES (2, 'Router', 0, 'ping', '10.0.0.1')`,
		`INSERT INTO notification (id, name, user_id, config)
			VALUES (7, 'Ops', 1, '{"type":"telegram","telegramBotToken":"1:A","telegramChatID":"42"}')`,
		`INSERT INTO monitor_notification (monitor_id, notification_id) VALUES (1, 7)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	return path
}

func TestRead(t *testing.T) {
	for _, modern := range []bool{false, true} {
		src, err := Read(context.Background(), createKumaDB(t, modern))
		if err != nil {
			t.Fatalf("modern=%v: %v", modern, err)
		}
		if len(src.Monitors) != 2 {
			t.Fatalf("modern=%v: monitors = %+v", modern, src.Monitors)
		}
		api, router := src.Monitors[0], src.Monitors[1]
		if api.Name != "API" || !api.Active || api.Type != "keyword" || api.Interval != 30 || api.Timeout != 24.5 ||
			api.MaxRetries != 2 || api.Keyword != "ok" || api.AcceptedStatus != `["200-299"]` || !api.ExpiryNotification {
			t.Errorf("modern=%v: API = %+v", modern, api)
		}
		if router.Active || router.Hostname != "10.0.0.1" {
			t.Errorf("modern=%v: Router = %+v", modern, router)
		}
		if n := src.Notifications; len(n) != 1 || n[0].Type != "telegram" || n[0].Config["telegramChatID"] != "42" {
			t.Errorf("modern=%v: notifications = %+v", modern, n)
		}
		if links := src.Links[1]; len(links) != 1 || links[0] != 7 {
			t.Errorf("modern=%v: links = %v", modern, src.Links)
		}
	}
}

func TestReadRejectsOtherFiles(t *testing.T) {
	if _, err := Read(context.Background(), filepath.Join(t.TempDir(), "missing.db")); err == nil {
		t.Error("missing file: expected error")
	}
	empty := filepath.Join(t.TempDir(), "empty.db")
	db, _ := sql.Open("sqlite", empty)
	_, _ = db.Exec("CREATE TABLE other (x INTEGER)")
	db.Close()
	if _, err := Read(context.Background(), empty); err == nil {
		t.Error("non-Kuma database: expected error")
	}
}
