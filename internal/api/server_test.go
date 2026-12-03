package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/andrianjunior8/pantau/internal/checker"
	"github.com/andrianjunior8/pantau/internal/config"
	"github.com/andrianjunior8/pantau/internal/events"
	"github.com/andrianjunior8/pantau/internal/monitor"
	"github.com/andrianjunior8/pantau/internal/store"
)

func newTestServer(t *testing.T, extra string) (http.Handler, *monitor.Service) {
	t.Helper()
	cfg, err := config.Parse([]byte(`
server:
  title: Acme Status
` + extra + `
monitors:
  - name: Website
    type: http
    target: https://internal.example.com/secret-path
`))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	hub := events.NewHub()
	svc, err := monitor.NewService(ctx, cfg, st, hub, log)
	if err != nil {
		t.Fatal(err)
	}
	static := fstest.MapFS{"index.html": {Data: []byte("<h1>ok</h1>")}}
	return New(cfg, svc, st, hub, static, log, "test").Handler(), svc
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestStatusHidesTargets(t *testing.T) {
	h, svc := newTestServer(t, "")
	svc.Handle(svc.Jobs()[0], checker.Result{Status: checker.StatusUp, Message: "HTTP 200", CheckedAt: time.Now()})

	rec := get(t, h, "/api/status")
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret-path") {
		t.Fatal("public status leaks monitor target URL")
	}
	var resp statusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	m := resp.Monitors[0]
	if resp.Title != "Acme Status" || m.ID != "website" || m.State != "up" || len(m.Days) != historyDays {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if m.Uptime.Day == nil || *m.Uptime.Day != 1 {
		t.Errorf("24h uptime = %v", m.Uptime.Day)
	}
}

func TestBadge(t *testing.T) {
	h, svc := newTestServer(t, "")
	if rec := get(t, h, "/badge/website.svg"); !strings.Contains(rec.Body.String(), "no data") {
		t.Errorf("badge without data: %s", rec.Body.String())
	}
	svc.Handle(svc.Jobs()[0], checker.Result{Status: checker.StatusUp, CheckedAt: time.Now()})
	rec := get(t, h, "/badge/website.svg")
	if rec.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(rec.Body.String(), "100%") {
		t.Errorf("badge = %s %s", rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if rec := get(t, h, "/badge/nope.svg"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown badge code = %d", rec.Code)
	}
}

func TestBasicAuth(t *testing.T) {
	h, _ := newTestServer(t, "  auth: {username: admin, password: s3cret}")
	if rec := get(t, h, "/api/status"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no credentials: code = %d", rec.Code)
	}
	if rec := get(t, h, "/healthz"); rec.Code != http.StatusOK {
		t.Fatalf("healthz must stay public for load balancers: code = %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.SetBasicAuth("admin", "s3cret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid credentials: code = %d", rec.Code)
	}
}

func TestMetrics(t *testing.T) {
	t.Run("disabled by default", func(t *testing.T) {
		h, _ := newTestServer(t, "")
		if rec := get(t, h, "/metrics"); rec.Code != http.StatusNotFound {
			t.Fatalf("code = %d, want 404", rec.Code)
		}
	})

	t.Run("enabled", func(t *testing.T) {
		h, svc := newTestServer(t, "metrics: {enabled: true}")
		svc.Handle(svc.Jobs()[0], checker.Result{Status: checker.StatusUp, Latency: time.Millisecond, CheckedAt: time.Now()})
		rec := get(t, h, "/metrics")
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
			t.Fatalf("code = %d, content-type %q", rec.Code, rec.Header().Get("Content-Type"))
		}
		for _, want := range []string{
			`pantau_build_info{version="test"} 1`,
			`pantau_monitor_up{monitor="website",name="Website",type="http"} 1`,
			`pantau_checks_total{monitor="website",status="up"} 1`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q in:\n%s", want, body)
			}
		}
	})

	t.Run("token with basic auth on the rest", func(t *testing.T) {
		h, _ := newTestServer(t, "  auth: {username: admin, password: pw}\nmetrics: {enabled: true, token: t0k3n}")
		if rec := get(t, h, "/metrics"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("no token: code = %d", rec.Code)
		}
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "Bearer t0k3n")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("valid token: code = %d", rec.Code)
		}
		// The token must not unlock anything else.
		req = httptest.NewRequest(http.MethodGet, "/api/status", nil)
		req.Header.Set("Authorization", "Bearer t0k3n")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("token reused on /api/status: code = %d", rec.Code)
		}
	})
}

func TestStatusListsMaintenance(t *testing.T) {
	now := time.Now().UTC()
	h, _ := newTestServer(t, `maintenance:
  - name: Running now
    monitors: [website]
    start: "`+now.Add(-time.Hour).Format(time.RFC3339)+`"
    end: "`+now.Add(time.Hour).Format(time.RFC3339)+`"
  - name: Next month
    start: "`+now.AddDate(0, 1, 0).Format(time.RFC3339)+`"
    end: "`+now.AddDate(0, 1, 1).Format(time.RFC3339)+`"`)

	var resp statusResponse
	if err := json.Unmarshal(get(t, h, "/api/status").Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Maintenance) != 1 || resp.Maintenance[0].Name != "Running now" {
		t.Fatalf("maintenance = %+v, want only the running window (next month is beyond a week)", resp.Maintenance)
	}
	if m := resp.Monitors[0]; m.State != "maintenance" || m.Maintenance != "Running now" {
		t.Fatalf("monitor = %+v", m.Status)
	}
}

func TestFormatPercent(t *testing.T) {
	for in, want := range map[float64]string{1: "100%", 0.999: "99.90%", 0.5: "50%", 0.12345: "12.35%"} {
		if got := formatPercent(in); got != want {
			t.Errorf("formatPercent(%v) = %q, want %q", in, got, want)
		}
	}
}
