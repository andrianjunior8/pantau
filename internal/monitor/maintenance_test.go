package monitor

import (
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/andrianjunior8/pantau/internal/notify"
)

func TestMaintenanceAnnouncements(t *testing.T) {
	sk := &sink{}
	hook := httptest.NewServer(sk)
	defer hook.Close()

	start := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	svc, _ := setup(t, filepath.Join(t.TempDir(), "db"), hook.URL, `
maintenance:
  - name: Deploy
    monitors: [api]
    start: "`+start.Format(time.RFC3339)+`"
    end: "`+end.Format(time.RFC3339)+`"
    notify: [hook]
  - name: Quiet backup
    start: "`+start.Format(time.RFC3339)+`"
    end: "`+end.Format(time.RFC3339)+`"
`)

	running := svc.maint.Running(start.Add(-time.Minute))
	running = svc.announceMaintenance(running, start.Add(time.Minute))   // both start
	running = svc.announceMaintenance(running, start.Add(2*time.Minute)) // nothing new
	svc.announceMaintenance(running, end.Add(time.Minute))               // both end
	svc.Close()

	got := sk.payloads()
	if len(got) != 2 {
		t.Fatalf("payloads = %v, want start and end of Deploy only", got)
	}
	for i, kind := range []string{notify.KindMaintenanceStarted, notify.KindMaintenanceEnded} {
		if got[i]["kind"] != kind || got[i]["window"] != "Deploy" {
			t.Errorf("payload %d = %v, want %s of Deploy", i, got[i], kind)
		}
	}
	// Monitors are listed by name, not by config ID.
	if monitors, _ := got[0]["monitors"].([]any); len(monitors) != 1 || monitors[0] != "API" {
		t.Errorf("monitors = %v, want [API]", got[0]["monitors"])
	}
}

// Restarting pantau during a window must not announce its start again, but
// its end is still news.
func TestMaintenanceRunningAtStartupIsNotReannounced(t *testing.T) {
	sk := &sink{}
	hook := httptest.NewServer(sk)
	defer hook.Close()

	start := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	svc, _ := setup(t, filepath.Join(t.TempDir(), "db"), hook.URL, `
maintenance:
  - name: Deploy
    start: "`+start.Format(time.RFC3339)+`"
    end: "`+end.Format(time.RFC3339)+`"
    notify: [hook]
`)

	// What WatchMaintenance does on startup: take the running windows as known.
	running := svc.maint.Running(start.Add(30 * time.Minute))
	running = svc.announceMaintenance(running, start.Add(31*time.Minute))
	svc.announceMaintenance(running, end.Add(time.Second))
	svc.Close()

	got := sk.payloads()
	if len(got) != 1 || got[0]["kind"] != notify.KindMaintenanceEnded {
		t.Fatalf("payloads = %v, want only the end", got)
	}
}
