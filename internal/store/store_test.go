package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/andrianjunior8/pantau/internal/checker"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func save(t *testing.T, s *Store, monitor string, status checker.Status, at time.Time) {
	t.Helper()
	saveWith(t, s, monitor, status, at, false)
}

func saveWith(t *testing.T, s *Store, monitor string, status checker.Status, at time.Time, maintenance bool) {
	t.Helper()
	err := s.SaveCheck(context.Background(), monitor, checker.Result{
		Status: status, Latency: 42 * time.Millisecond, Message: string(status), CheckedAt: at,
	}, maintenance)
	if err != nil {
		t.Fatal(err)
	}
}

func TestMaintenanceChecksAreExcludedFromUptime(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	save(t, s, "m", checker.StatusUp, now)
	saveWith(t, s, "m", checker.StatusDown, now.Add(-time.Minute), true) // deploy restart
	saveWith(t, s, "m", checker.StatusDown, now.Add(-2*time.Minute), true)

	ratio, ok, err := s.Uptime(ctx, "m", now.Add(-time.Hour))
	if err != nil || !ok || ratio != 1 {
		t.Fatalf("uptime = %v ok=%v err %v, want 1", ratio, ok, err)
	}
	days, err := s.DailyUptime(ctx, "m", now, 1)
	if err != nil || days[0] != (Day{Date: "2026-12-03", Uptime: 1, Checks: 1, Maintenance: 2}) {
		t.Fatalf("days = %+v err %v", days, err)
	}
	recent, err := s.RecentChecks(ctx, "m", 3)
	if err != nil || recent[0].Maintenance || !recent[1].Maintenance {
		t.Fatalf("recent = %+v err %v", recent, err)
	}

	// A window with only maintenance checks has no uptime figure at all.
	saveWith(t, s, "only-maint", checker.StatusDown, now, true)
	if _, ok, _ := s.Uptime(ctx, "only-maint", now.Add(-time.Hour)); ok {
		t.Error("maintenance-only window should report ok=false")
	}
}

func TestReopenKeepsDataAndSkipsMigrations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	ctx := context.Background()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	save(t, s, "m", checker.StatusUp, time.Now())
	s.Close()

	s, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	got, err := s.RecentChecks(ctx, "m", 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %d checks, err %v", len(got), err)
	}
}

func TestUptimeAndRecent(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	now := time.Now()
	for i := range 4 {
		status := checker.StatusUp
		if i == 0 {
			status = checker.StatusDown
		}
		save(t, s, "api", status, now.Add(time.Duration(-i)*time.Minute))
	}
	save(t, s, "other", checker.StatusDown, now)

	ratio, ok, err := s.Uptime(ctx, "api", now.Add(-time.Hour))
	if err != nil || !ok || ratio != 0.75 {
		t.Fatalf("uptime = %v ok=%v err=%v, want 0.75", ratio, ok, err)
	}
	if _, ok, _ := s.Uptime(ctx, "nobody", now.Add(-time.Hour)); ok {
		t.Error("monitor without checks should report ok=false")
	}

	recent, err := s.RecentChecks(ctx, "api", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 2 || recent[0].Status != checker.StatusDown || recent[0].LatencyMS != 42 {
		t.Fatalf("recent = %+v", recent)
	}
}

func TestDailyUptime(t *testing.T) {
	s := openTest(t)
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	save(t, s, "m", checker.StatusUp, now)
	save(t, s, "m", checker.StatusDown, now.Add(-time.Hour))
	save(t, s, "m", checker.StatusUp, now.AddDate(0, 0, -2))

	days, err := s.DailyUptime(context.Background(), "m", now, 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []Day{
		{Date: "2026-12-01", Uptime: 1, Checks: 1},
		{Date: "2026-12-02", Uptime: 0, Checks: 0},
		{Date: "2026-12-03", Uptime: 0.5, Checks: 2},
	}
	for i := range want {
		if days[i] != want[i] {
			t.Errorf("day %d = %+v, want %+v", i, days[i], want[i])
		}
	}
}

func TestIncidentLifecycle(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	t0 := time.Now().Truncate(time.Second)
	mark := func(cause, state string, at time.Time) {
		t.Helper()
		if err := s.MarkIncident(ctx, "api", cause, state, at); err != nil {
			t.Fatal(err)
		}
	}
	openState := func() string {
		t.Helper()
		open, err := s.OpenIncidentStates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return open["api"]
	}

	mark("slow response", "degraded", t0)
	if got := openState(); got != "degraded" {
		t.Fatalf("state = %q", got)
	}
	mark("timeout", "down", t0.Add(time.Minute)) // escalation: same incident
	if got := openState(); got != "down" {
		t.Fatalf("state = %q", got)
	}
	mark("slow response", "degraded", t0.Add(2*time.Minute)) // partial recovery
	if got := openState(); got != "degraded" {
		t.Fatalf("state after partial recovery = %q", got)
	}

	if err := s.ResolveIncident(ctx, "api", t0.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	list, err := s.Incidents(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("got %d incidents, want 1", len(list))
	}
	in := list[0]
	// History keeps the worst severity and the cause of the escalation.
	if in.Severity != "down" || in.Cause != "timeout" || !in.StartedAt.Equal(t0) ||
		in.ResolvedAt == nil || !in.ResolvedAt.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("incident = %+v", in)
	}
	if got := openState(); got != "" {
		t.Fatalf("still open: %q", got)
	}
}

func TestDegradedCountsAsAvailable(t *testing.T) {
	s := openTest(t)
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	save(t, s, "m", checker.StatusUp, now)
	save(t, s, "m", checker.StatusDegraded, now.Add(-time.Minute))
	save(t, s, "m", checker.StatusDown, now.Add(-2*time.Minute))
	save(t, s, "m", checker.StatusDegraded, now.Add(-3*time.Minute))

	ratio, _, err := s.Uptime(context.Background(), "m", now.Add(-time.Hour))
	if err != nil || ratio != 0.75 {
		t.Fatalf("uptime = %v err %v, want 0.75", ratio, err)
	}
	days, err := s.DailyUptime(context.Background(), "m", now, 1)
	if err != nil || days[0] != (Day{Date: "2026-12-03", Uptime: 0.75, Checks: 4, Degraded: 2}) {
		t.Fatalf("days = %+v err %v", days, err)
	}
}

// A database created by pantau v1 must upgrade in place and keep its data.
func TestMigrateFromV1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	ctx := context.Background()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		migrations[0],
		"PRAGMA user_version = 1",
		"INSERT INTO incidents (monitor, cause, started_at) VALUES ('api', 'timeout', 100)",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer s.Close()
	open, err := s.OpenIncidentStates(ctx)
	if err != nil || open["api"] != "down" {
		t.Fatalf("v1 open incident after upgrade = %v err %v, want down", open, err)
	}
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != len(migrations) {
		t.Fatalf("user_version = %d, want %d", version, len(migrations))
	}
}

func TestPrune(t *testing.T) {
	s := openTest(t)
	now := time.Now()
	save(t, s, "m", checker.StatusUp, now.AddDate(0, 0, -100))
	save(t, s, "m", checker.StatusUp, now)
	n, err := s.Prune(context.Background(), now.AddDate(0, 0, -90))
	if err != nil || n != 1 {
		t.Fatalf("pruned %d, err %v", n, err)
	}
}
