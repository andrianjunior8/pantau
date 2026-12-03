package maintenance

import (
	"strings"
	"testing"
	"time"

	"github.com/andrianjunior8/pantau/internal/config"
)

func schedule(t *testing.T, yaml string) *Schedule {
	t.Helper()
	cfg, err := config.Parse([]byte(`
monitors:
  - {name: Web, type: http, target: "https://example.com"}
  - {name: DB, type: tcp, target: "db:5432"}
maintenance:
` + yaml))
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func jkt(t *testing.T, s string) time.Time {
	t.Helper()
	loc, _ := time.LoadLocation("Asia/Jakarta")
	v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestOneOff(t *testing.T) {
	s := schedule(t, `
  - name: DB upgrade
    monitors: [db]
    timezone: Asia/Jakarta
    start: "2026-12-10 22:00"
    end: "2026-12-10 23:30"
`)
	for at, want := range map[string]bool{
		"2026-12-10 21:59": false,
		"2026-12-10 22:00": true, // start is inclusive
		"2026-12-10 23:29": true,
		"2026-12-10 23:30": false, // end is exclusive
	} {
		if _, got := s.Active("db", jkt(t, at)); got != want {
			t.Errorf("Active(db, %s) = %v, want %v", at, got, want)
		}
	}
	if _, got := s.Active("web", jkt(t, "2026-12-10 22:30")); got {
		t.Error("window must only cover the listed monitors")
	}
}

func TestRFC3339AndAllMonitors(t *testing.T) {
	s := schedule(t, `
  - name: Everything
    start: "2026-12-10T15:00:00Z"
    end: "2026-12-10T16:00:00Z"
`)
	name, ok := s.Active("web", jkt(t, "2026-12-10 22:30")) // 15:30 UTC
	if !ok || name != "Everything" {
		t.Fatalf("got %q %v", name, ok)
	}
}

func TestRecurringAcrossMidnight(t *testing.T) {
	s := schedule(t, `
  - name: Weekend deploy
    monitors: [web]
    timezone: Asia/Jakarta
    repeat: {days: [sat, Sunday], at: "23:00", duration: 2h}
`)
	// 2026-12-05 is a Saturday.
	for at, want := range map[string]bool{
		"2026-12-04 23:30": false, // Friday
		"2026-12-05 23:00": true,  // Saturday start
		"2026-12-06 00:30": true,  // Saturday's window, after midnight
		"2026-12-06 01:00": false,
		"2026-12-06 23:59": true,  // Sunday
		"2026-12-07 00:59": true,  // Sunday's window on Monday morning
		"2026-12-07 23:30": false, // Monday
	} {
		if _, got := s.Active("web", jkt(t, at)); got != want {
			t.Errorf("Active(web, %s) = %v, want %v", at, got, want)
		}
	}
}

func TestUpcoming(t *testing.T) {
	s := schedule(t, `
  - name: Nightly backup
    monitors: [db]
    timezone: Asia/Jakarta
    repeat: {at: "02:00", duration: 30m}
  - name: Big migration
    timezone: Asia/Jakarta
    start: "2026-12-04 10:00"
    end: "2026-12-04 12:00"
`)
	got := s.Upcoming(jkt(t, "2026-12-03 02:10"), 48*time.Hour)
	var names []string
	for _, o := range got {
		names = append(names, o.Name+"@"+o.Start.In(o.Start.Location()).Format("01-02 15:04"))
	}
	// One entry per window: the running backup, not the following days' too.
	want := "Nightly backup@12-03 02:00 Big migration@12-04 10:00"
	if strings.Join(names, " ") != want {
		t.Fatalf("upcoming = %v\nwant       %s", names, want)
	}

	// Once tonight's backup is over, the next one is listed.
	got = s.Upcoming(jkt(t, "2026-12-03 03:00"), 48*time.Hour)
	if len(got) != 2 || !got[0].Start.Equal(jkt(t, "2026-12-04 02:00")) {
		t.Fatalf("after the window: %+v", got)
	}
	if got[1].Monitors == nil {
		t.Error("all-monitor window should have an empty, non-nil Monitors list")
	}
}

func TestDSTGap(t *testing.T) {
	// 2027-03-28 02:00 does not exist in Amsterdam (clocks jump to 03:00).
	s := schedule(t, `
  - name: Nightly
    timezone: Europe/Amsterdam
    repeat: {at: "02:30", duration: 1h}
`)
	loc, _ := time.LoadLocation("Europe/Amsterdam")
	if _, ok := s.Active("web", time.Date(2027, 3, 28, 3, 45, 0, 0, loc)); !ok {
		t.Error("window on a DST-gap day should still run (shifted by time.Date)")
	}
}

func TestValidation(t *testing.T) {
	cfg, err := config.Parse([]byte(`
monitors:
  - {name: Web, type: http, target: "https://example.com"}
maintenance:
  - name: ""
    start: "2026-12-10 22:00"
  - name: both
    start: "2026-12-10 22:00"
    end: "2026-12-10 21:00"
    repeat: {at: "02:00", duration: 1h}
  - name: backwards
    start: "2026-12-10 22:00"
    end: "2026-12-10 21:00"
  - name: bad repeat
    monitors: [nope]
    repeat: {days: [funday], at: "25:00", duration: 0s}
  - name: bad tz
    timezone: Mars/Olympus
    repeat: {at: "02:00", duration: 1h}
  - name: nothing
`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(cfg)
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{
		"name is required",
		"end: is required",
		"not both",
		"end must be after start",
		`unknown monitor id "nope"`,
		`unknown day "funday"`,
		"repeat.at must be HH:MM",
		"repeat.duration must be between",
		"timezone:",
		"set start and end, or repeat",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

// The maintenance section of the shipped example must reference real monitor ids.
func TestExampleConfigWindows(t *testing.T) {
	for _, k := range []string{"TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID", "API_TOKEN"} {
		t.Setenv(k, "x")
	}
	t.Setenv("DISCORD_WEBHOOK_URL", "https://discord.example/hook")
	cfg, err := config.Load("../../pantau.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Maintenance) == 0 {
		t.Fatal("example should demonstrate maintenance windows")
	}
}

func TestNilSchedule(t *testing.T) {
	var s *Schedule
	if _, ok := s.Active("x", time.Now()); ok {
		t.Error("nil schedule is never active")
	}
	if got := s.Upcoming(time.Now(), time.Hour); len(got) != 0 {
		t.Error("nil schedule has nothing upcoming")
	}
}

func TestRunning(t *testing.T) {
	s := schedule(t, `
  - name: Deploy
    monitors: [web]
    timezone: Asia/Jakarta
    start: "2026-12-10 22:00"
    end: "2026-12-10 23:00"
    notify: [ops]
  - name: Nightly
    timezone: Asia/Jakarta
    repeat: {at: "22:30", duration: 1h}
notifiers:
  - {name: ops, type: webhook, url: "https://example.com/hook"}
`)
	if got := s.Running(jkt(t, "2026-12-10 21:59")); len(got) != 0 {
		t.Fatalf("before = %+v, want nothing", got)
	}

	got := s.Running(jkt(t, "2026-12-10 22:45"))
	if len(got) != 2 || got[0].Name != "Deploy" || got[1].Name != "Nightly" {
		t.Fatalf("overlap = %+v, want Deploy then Nightly", got)
	}
	if strings.Join(got[0].Notify, ",") != "ops" || len(got[1].Notify) != 0 {
		t.Errorf("notify = %v / %v", got[0].Notify, got[1].Notify)
	}

	// The same period keeps its key; the next day's period gets a new one.
	later := s.Running(jkt(t, "2026-12-10 23:15"))
	if len(later) != 1 || later[0].Key() != got[1].Key() {
		t.Errorf("Nightly key changed within one period: %+v", later)
	}
	nextDay := s.Running(jkt(t, "2026-12-11 22:45"))
	if len(nextDay) != 1 || nextDay[0].Key() == got[1].Key() {
		t.Errorf("next day's period should have a new key: %+v", nextDay)
	}
}
