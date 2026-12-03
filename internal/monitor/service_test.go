package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrianjunior8/pantau/internal/checker"
	"github.com/andrianjunior8/pantau/internal/config"
	"github.com/andrianjunior8/pantau/internal/events"
	"github.com/andrianjunior8/pantau/internal/notify"
	"github.com/andrianjunior8/pantau/internal/store"
)

type sink struct {
	mu     sync.Mutex
	events []notify.Event
	raw    []map[string]any // every payload, for fields Event lacks
	fails  int              // respond 500 to this many requests first
}

func (s *sink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fails > 0 {
		s.fails--
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var (
		e   notify.Event
		raw map[string]any
	)
	body, err := io.ReadAll(r.Body)
	if err == nil {
		err = errors.Join(json.Unmarshal(body, &e), json.Unmarshal(body, &raw))
	}
	if err != nil {
		// Reject it: the sender retries, and the test sees a missing event.
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.events = append(s.events, e)
	s.raw = append(s.raw, raw)
}

func (s *sink) payloads() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.raw...)
}

func (s *sink) got() []notify.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]notify.Event(nil), s.events...)
}

func setup(t *testing.T, dbPath string, hook string, extraYAML ...string) (*Service, *store.Store) {
	t.Helper()
	cfg, err := config.Parse([]byte(strings.Join(extraYAML, "\n") + `
notifiers:
  - name: hook
    type: webhook
    url: ` + hook + `
monitors:
  - name: API
    type: tcp
    target: localhost:1
    failure_threshold: 2
    notify: [hook]
`))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc, err := NewService(context.Background(), cfg, st, events.NewHub(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	svc.retryDelay = time.Millisecond
	return svc, st
}

func feed(svc *Service, statuses ...checker.Status) {
	feedAt(svc, time.Now(), statuses...)
}

func feedAt(svc *Service, at time.Time, statuses ...checker.Status) {
	job := svc.Jobs()[0]
	for _, s := range statuses {
		svc.Handle(job, checker.Result{Status: s, Message: "msg-" + string(s), CheckedAt: at})
	}
}

func TestMaintenanceSuppressesAlerts(t *testing.T) {
	sk := &sink{}
	hook := httptest.NewServer(sk)
	defer hook.Close()

	start := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	svc, st := setup(t, filepath.Join(t.TempDir(), "db"), hook.URL, `
maintenance:
  - name: Deploy
    monitors: [api]
    start: "`+start.Format(time.RFC3339)+`"
    end: "`+end.Format(time.RFC3339)+`"
`)

	feedAt(svc, start.Add(-time.Minute), checker.StatusUp) // healthy before

	// During the window the target restarts: down results, but no incident.
	svc.now = func() time.Time { return start.Add(10 * time.Minute) }
	feedAt(svc, start.Add(10*time.Minute), checker.StatusDown, checker.StatusDown, checker.StatusDown)
	s := svc.Statuses()[0]
	if s.State != "maintenance" || s.Maintenance != "Deploy" || s.Last == nil || s.Last.Status != "down" {
		t.Fatalf("status during maintenance = %+v", s)
	}

	// After the window it is still broken: the deploy failed, so alert.
	svc.now = func() time.Time { return end.Add(5 * time.Minute) }
	feedAt(svc, end.Add(time.Minute), checker.StatusDown, checker.StatusDown)
	if s := svc.Statuses()[0].State; s != "down" {
		t.Fatalf("state after window = %s, want down", s)
	}
	svc.Close()

	got := sk.got()
	if len(got) != 1 || got[0].From != "up" || got[0].To != "down" {
		t.Fatalf("notifications = %+v, want exactly one up->down after the window", got)
	}
	ctx := context.Background()
	if ratio, _, _ := st.Uptime(ctx, "api", start.Add(-time.Hour)); ratio != 1.0/3 {
		t.Errorf("uptime = %v, want 1/3 (maintenance checks excluded)", ratio)
	}
	list, _ := st.Incidents(ctx, 10)
	if len(list) != 1 || !list[0].StartedAt.Equal(end.Add(time.Minute)) {
		t.Errorf("incidents = %+v, want one starting after the window", list)
	}
}

func TestOutageNotifiesOnceAndRecovers(t *testing.T) {
	sk := &sink{fails: 1} // first delivery fails, retry must succeed
	hook := httptest.NewServer(sk)
	defer hook.Close()
	svc, st := setup(t, filepath.Join(t.TempDir(), "db"), hook.URL)

	feed(svc, checker.StatusUp, checker.StatusDown, checker.StatusDown, checker.StatusDown, checker.StatusUp)
	svc.Close()

	got := sk.got()
	if len(got) != 2 {
		t.Fatalf("got %d notifications, want 2 (down, up): %+v", len(got), got)
	}
	if got[0].To != "down" || got[0].Message != "msg-down" || got[1].To != "up" {
		t.Errorf("unexpected notifications %+v", got)
	}

	incidents, err := st.Incidents(context.Background(), 10)
	if err != nil || len(incidents) != 1 || incidents[0].ResolvedAt == nil {
		t.Fatalf("incidents = %+v err %v", incidents, err)
	}
	if s := svc.Statuses()[0]; s.State != "up" || s.Last == nil {
		t.Errorf("status = %+v", s)
	}
}

func TestRestartDuringOutageDoesNotRealert(t *testing.T) {
	sk := &sink{}
	hook := httptest.NewServer(sk)
	defer hook.Close()
	db := filepath.Join(t.TempDir(), "db")

	svc, st := setup(t, db, hook.URL)
	feed(svc, checker.StatusDown, checker.StatusDown)
	svc.Close()
	st.Close()

	// "Restart": a new service on the same database while the target is still down.
	svc2, st2 := setup(t, db, hook.URL)
	if s := svc2.Statuses()[0].State; s != "down" {
		t.Fatalf("state after restart = %s, want down", s)
	}
	feed(svc2, checker.StatusDown, checker.StatusDown, checker.StatusUp)
	svc2.Close()

	got := sk.got()
	if len(got) != 2 || got[0].To != "down" || got[1].To != "up" {
		t.Fatalf("notifications = %+v, want one down then one up", got)
	}
	if open, _ := st2.OpenIncidentStates(context.Background()); len(open) != 0 {
		t.Errorf("incident left open after recovery: %v", open)
	}
}

func TestDegradedJourney(t *testing.T) {
	sk := &sink{}
	hook := httptest.NewServer(sk)
	defer hook.Close()
	db := filepath.Join(t.TempDir(), "db")
	svc, st := setup(t, db, hook.URL)

	// threshold 2: up, slow x2 -> degraded, fail x2 -> down, slow -> degraded.
	feed(svc, checker.StatusUp, checker.StatusDegraded, checker.StatusDegraded,
		checker.StatusDown, checker.StatusDown, checker.StatusDegraded)
	if s := svc.Statuses()[0].State; s != "degraded" {
		t.Fatalf("state = %s, want degraded", s)
	}
	svc.Close()
	st.Close()

	// Restart while degraded: state is restored, no duplicate alert.
	svc2, st2 := setup(t, db, hook.URL)
	if s := svc2.Statuses()[0].State; s != "degraded" {
		t.Fatalf("state after restart = %s, want degraded", s)
	}
	feed(svc2, checker.StatusDegraded, checker.StatusUp)
	svc2.Close()

	var transitions []string
	for _, e := range sk.got() {
		transitions = append(transitions, e.From+">"+e.To)
	}
	want := "up>degraded degraded>down down>degraded degraded>up"
	if got := strings.Join(transitions, " "); got != want {
		t.Fatalf("notifications = %s, want %s", got, want)
	}

	// One incident for the whole episode, recorded at its worst severity.
	list, err := st2.Incidents(context.Background(), 10)
	if err != nil || len(list) != 1 || list[0].Severity != "down" || list[0].ResolvedAt == nil {
		t.Fatalf("incidents = %+v err %v", list, err)
	}
}
