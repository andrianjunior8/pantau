// Package store persists check results and incidents in SQLite.
// It uses modernc.org/sqlite, a pure-Go driver, so pantau builds without CGO.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	"github.com/andrianjunior8/pantau/internal/checker"
)

// Store wraps the database.
type Store struct {
	db *sql.DB
}

// migrations are applied in order; PRAGMA user_version records progress.
// Never edit a released migration, only append new ones.
var migrations = []string{
	`CREATE TABLE checks (
		id         INTEGER PRIMARY KEY,
		monitor    TEXT    NOT NULL,
		status     TEXT    NOT NULL,
		latency_ms INTEGER NOT NULL,
		message    TEXT    NOT NULL,
		checked_at INTEGER NOT NULL
	);
	CREATE INDEX idx_checks_monitor_time ON checks(monitor, checked_at);
	CREATE TABLE incidents (
		id          INTEGER PRIMARY KEY,
		monitor     TEXT    NOT NULL,
		cause       TEXT    NOT NULL,
		started_at  INTEGER NOT NULL,
		resolved_at INTEGER
	);
	CREATE INDEX idx_incidents_monitor ON incidents(monitor, started_at);`,

	// v2: degraded state. severity is the worst state reached during the
	// incident (shown in history); state is the current one (restored on restart).
	`ALTER TABLE incidents ADD COLUMN severity TEXT NOT NULL DEFAULT 'down';
	ALTER TABLE incidents ADD COLUMN state TEXT NOT NULL DEFAULT 'down';`,

	// v3: checks taken during a maintenance window keep their real result
	// but are left out of uptime.
	`ALTER TABLE checks ADD COLUMN maintenance INTEGER NOT NULL DEFAULT 0;`,
}

// Open opens (or creates) the database at path and runs migrations.
func Open(ctx context.Context, path string) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite allows one writer at a time; a single connection avoids
	// "database is locked" errors and is plenty for this workload.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version > len(migrations) {
		return fmt.Errorf("database schema v%d is newer than this pantau (v%d); upgrade pantau", version, len(migrations))
	}
	for i := version; i < len(migrations); i++ {
		err := s.inTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1))
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
	}
	return nil
}

// inTx runs fn in a transaction, committing if it succeeds and rolling back
// otherwise.
func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			return errors.Join(err, fmt.Errorf("rollback: %w", rbErr))
		}
		return err
	}
	return tx.Commit()
}

// Check is one stored result.
type Check struct {
	Status      checker.Status `json:"status"`
	LatencyMS   int64          `json:"latency_ms"`
	Message     string         `json:"message"`
	Maintenance bool           `json:"maintenance"`
	CheckedAt   time.Time      `json:"checked_at"`
}

// SaveCheck stores one result. maintenance marks checks taken during a
// maintenance window, which are excluded from uptime.
func (s *Store) SaveCheck(ctx context.Context, monitor string, r checker.Result, maintenance bool) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO checks (monitor, status, latency_ms, message, maintenance, checked_at) VALUES (?, ?, ?, ?, ?, ?)`,
		monitor, string(r.Status), r.Latency.Milliseconds(), r.Message, maintenance, r.CheckedAt.Unix())
	return err
}

// RecentChecks returns up to limit results, newest first.
func (s *Store) RecentChecks(ctx context.Context, monitor string, limit int) ([]Check, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT status, latency_ms, message, maintenance, checked_at FROM checks
		 WHERE monitor = ? ORDER BY checked_at DESC, id DESC LIMIT ?`, monitor, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Check{}
	for rows.Next() {
		var c Check
		var status string
		var ts int64
		if err := rows.Scan(&status, &c.LatencyMS, &c.Message, &c.Maintenance, &ts); err != nil {
			return nil, err
		}
		c.Status = checker.Status(status)
		c.CheckedAt = time.Unix(ts, 0).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

// Uptime returns the share of successful checks since the given time,
// in [0,1], and ok=false when there are no checks in that window.
func (s *Store) Uptime(ctx context.Context, monitor string, since time.Time) (ratio float64, ok bool, err error) {
	var up, total int64
	// Degraded checks count as available: the service answered.
	// Checks during maintenance count neither way.
	err = s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(status != 'down'), 0), COUNT(*) FROM checks
		 WHERE monitor = ? AND checked_at >= ? AND maintenance = 0`,
		monitor, since.Unix()).Scan(&up, &total)
	if err != nil || total == 0 {
		return 0, false, err
	}
	return float64(up) / float64(total), true, nil
}

// Day is the uptime for one UTC day.
type Day struct {
	Date     string  `json:"date"`
	Uptime   float64 `json:"uptime"`
	Checks   int64   `json:"checks"` // excluding maintenance
	Degraded int64   `json:"degraded"`
	// Maintenance counts checks taken during maintenance windows.
	Maintenance int64 `json:"maintenance"`
}

// DailyUptime returns one entry per UTC day for the last n days, oldest
// first. Days without checks have Checks == 0.
func (s *Store) DailyUptime(ctx context.Context, monitor string, now time.Time, days int) ([]Day, error) {
	today := now.UTC().Truncate(24 * time.Hour)
	start := today.AddDate(0, 0, -(days - 1))
	rows, err := s.db.QueryContext(ctx,
		`SELECT checked_at / 86400 AS day,
		        SUM(maintenance = 0 AND status != 'down'),
		        SUM(maintenance = 0 AND status = 'degraded'),
		        SUM(maintenance = 0),
		        SUM(maintenance = 1)
		 FROM checks WHERE monitor = ? AND checked_at >= ? GROUP BY day`, monitor, start.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byDay := map[int64][4]int64{}
	for rows.Next() {
		var day int64
		var v [4]int64 // up, degraded, total, maintenance
		if err := rows.Scan(&day, &v[0], &v[1], &v[2], &v[3]); err != nil {
			return nil, err
		}
		byDay[day] = v
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Day, days)
	for i := range days {
		d := start.AddDate(0, 0, i)
		v := byDay[d.Unix()/86400]
		out[i] = Day{Date: d.Format(time.DateOnly), Checks: v[2], Degraded: v[1], Maintenance: v[3]}
		if v[2] > 0 {
			out[i].Uptime = float64(v[0]) / float64(v[2])
		}
	}
	return out, nil
}

// Incident is one period during which a monitor was not fully up.
type Incident struct {
	ID      int64  `json:"id"`
	Monitor string `json:"monitor"`
	Cause   string `json:"cause"`
	// Severity is the worst state reached: "degraded" or "down".
	Severity   string     `json:"severity"`
	StartedAt  time.Time  `json:"started_at"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
}

// MarkIncident records that a monitor entered state ("degraded" or "down").
// It opens an incident if none is open. Otherwise it updates the current
// state, and on escalation raises the severity and replaces the cause, so
// history shows why things got worse.
func (s *Store) MarkIncident(ctx context.Context, monitor, cause, state string, at time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var id int64
		var severity string
		err := tx.QueryRowContext(ctx,
			`SELECT id, severity FROM incidents WHERE monitor = ? AND resolved_at IS NULL LIMIT 1`, monitor).Scan(&id, &severity)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.ExecContext(ctx,
				`INSERT INTO incidents (monitor, cause, severity, state, started_at) VALUES (?, ?, ?, ?, ?)`,
				monitor, cause, state, state, at.Unix())
		case err != nil:
			return err
		case rank(state) > rank(severity):
			_, err = tx.ExecContext(ctx,
				`UPDATE incidents SET state = ?, severity = ?, cause = ? WHERE id = ?`, state, state, cause, id)
		default:
			_, err = tx.ExecContext(ctx, `UPDATE incidents SET state = ? WHERE id = ?`, state, id)
		}
		return err
	})
}

func rank(state string) int {
	switch state {
	case "down":
		return 2
	case "degraded":
		return 1
	}
	return 0
}

// ResolveIncident closes the open outage of a monitor, if any.
func (s *Store) ResolveIncident(ctx context.Context, monitor string, at time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE incidents SET resolved_at = ? WHERE monitor = ? AND resolved_at IS NULL`, at.Unix(), monitor)
	return err
}

// OpenIncidentStates maps each monitor with an unresolved incident to its
// current state ("degraded" or "down").
func (s *Store) OpenIncidentStates(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT monitor, state FROM incidents WHERE resolved_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return nil, err
		}
		out[id] = state
	}
	return out, rows.Err()
}

// Incidents returns the most recent incidents across all monitors.
func (s *Store) Incidents(ctx context.Context, limit int) ([]Incident, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, monitor, cause, severity, started_at, resolved_at FROM incidents ORDER BY started_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Incident{}
	for rows.Next() {
		var in Incident
		var started int64
		var resolved sql.NullInt64
		if err := rows.Scan(&in.ID, &in.Monitor, &in.Cause, &in.Severity, &started, &resolved); err != nil {
			return nil, err
		}
		in.StartedAt = time.Unix(started, 0).UTC()
		if resolved.Valid {
			t := time.Unix(resolved.Int64, 0).UTC()
			in.ResolvedAt = &t
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// Prune deletes checks older than the cutoff and returns how many were removed.
func (s *Store) Prune(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM checks WHERE checked_at < ?`, before.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
