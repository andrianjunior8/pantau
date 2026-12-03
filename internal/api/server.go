// Package api serves the status page, the JSON API, live updates and badges.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/andrianjunior8/pantau/internal/config"
	"github.com/andrianjunior8/pantau/internal/events"
	"github.com/andrianjunior8/pantau/internal/maintenance"
	"github.com/andrianjunior8/pantau/internal/monitor"
	"github.com/andrianjunior8/pantau/internal/store"
)

// Server holds the HTTP handlers' dependencies.
type Server struct {
	cfg     *config.Config
	svc     *monitor.Service
	store   *store.Store
	hub     *events.Hub
	static  fs.FS
	log     *slog.Logger
	now     func() time.Time
	version string
}

// New creates the API server. static holds the embedded web UI.
func New(cfg *config.Config, svc *monitor.Service, st *store.Store, hub *events.Hub, static fs.FS, log *slog.Logger, version string) *Server {
	return &Server{cfg: cfg, svc: svc, store: st, hub: hub, static: static, log: log, now: time.Now, version: version}
}

// Handler returns the root handler with all routes and middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { s.write(w, []byte("ok")) })
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("GET /api/monitors/{id}/checks", s.handleChecks)
	mux.HandleFunc("GET /api/incidents", s.handleIncidents)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("GET /badge/{file}", s.handleBadge)
	if s.cfg.Metrics.Enabled {
		var metricsHandler http.Handler = http.HandlerFunc(s.handleMetrics)
		if s.cfg.Metrics.Token != "" {
			metricsHandler = bearerAuth(metricsHandler, s.cfg.Metrics.Token)
		}
		mux.Handle("GET /metrics", metricsHandler)
	}
	mux.Handle("GET /", http.FileServerFS(s.static))

	var h http.Handler = mux
	if s.cfg.Server.Auth.Enabled() {
		public := []string{"/healthz"}
		if s.cfg.Metrics.Token != "" {
			// /metrics has its own token; Prometheus sends one credential.
			public = append(public, "/metrics")
		}
		h = basicAuth(h, s.cfg.Server.Auth, public...)
	}
	return securityHeaders(h)
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	fmt.Fprintf(w, "# HELP pantau_build_info Build information.\n# TYPE pantau_build_info gauge\npantau_build_info{version=%q} 1\n", s.version)
	if err := s.svc.Metrics().WriteText(w); err != nil {
		s.log.Warn("write metrics", "err", err)
	}
}

type uptimeWindows struct {
	Day   *float64 `json:"24h"`
	Week  *float64 `json:"7d"`
	Month *float64 `json:"30d"`
}

type monitorView struct {
	monitor.Status
	Uptime uptimeWindows `json:"uptime"`
	Days   []store.Day   `json:"days"`
}

type statusResponse struct {
	Title       string        `json:"title"`
	Version     string        `json:"version"`
	GeneratedAt time.Time     `json:"generated_at"`
	Monitors    []monitorView `json:"monitors"`
	// Maintenance lists windows running now or starting within a week.
	Maintenance []maintenance.Occurrence `json:"maintenance"`
}

const (
	historyDays          = 90
	maintenanceLookahead = 7 * 24 * time.Hour
)

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := s.now()
	resp := statusResponse{
		Title:       s.cfg.Server.Title,
		Version:     s.version,
		GeneratedAt: now.UTC(),
		Maintenance: s.svc.Maintenance().Upcoming(now, maintenanceLookahead),
	}
	for _, st := range s.svc.Statuses() {
		v := monitorView{Status: st}
		var err error
		if v.Uptime.Day, err = s.uptime(ctx, st.ID, now.Add(-24*time.Hour)); err == nil {
			if v.Uptime.Week, err = s.uptime(ctx, st.ID, now.AddDate(0, 0, -7)); err == nil {
				if v.Uptime.Month, err = s.uptime(ctx, st.ID, now.AddDate(0, 0, -30)); err == nil {
					v.Days, err = s.store.DailyUptime(ctx, st.ID, now, historyDays)
				}
			}
		}
		if err != nil {
			s.serverError(w, err)
			return
		}
		resp.Monitors = append(resp.Monitors, v)
	}
	s.writeJSON(w, resp)
}

func (s *Server) uptime(ctx context.Context, id string, since time.Time) (*float64, error) {
	ratio, ok, err := s.store.Uptime(ctx, id, since)
	if err != nil || !ok {
		return nil, err
	}
	return &ratio, nil
}

func (s *Server) handleChecks(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.svc.Exists(id) {
		http.NotFound(w, r)
		return
	}
	checks, err := s.store.RecentChecks(r.Context(), id, queryLimit(r, 100, 1000))
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.writeJSON(w, checks)
}

func (s *Server) handleIncidents(w http.ResponseWriter, r *http.Request) {
	incidents, err := s.store.Incidents(r.Context(), queryLimit(r, 20, 200))
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.writeJSON(w, incidents)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no") // let nginx stream instead of buffering

	ch, unsubscribe := s.hub.Subscribe()
	defer unsubscribe()

	// A comment line every 25s keeps proxies from closing an idle stream.
	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()

	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-ch:
			fmt.Fprintf(w, "event: check\ndata: %s\n\n", msg)
			flusher.Flush()
		case <-keepalive.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// handleBadge serves /badge/{id}.svg with the 30-day uptime, for READMEs.
func (s *Server) handleBadge(w http.ResponseWriter, r *http.Request) {
	id, ok := strings.CutSuffix(r.PathValue("file"), ".svg")
	if !ok || !s.svc.Exists(id) {
		http.NotFound(w, r)
		return
	}
	ratio, has, err := s.store.Uptime(r.Context(), id, s.now().AddDate(0, 0, -30))
	if err != nil {
		s.serverError(w, err)
		return
	}
	value, color := "no data", "#9f9f9f"
	if has {
		value = formatPercent(ratio)
		switch {
		case ratio >= 0.99:
			color = "#2ea44f"
		case ratio >= 0.95:
			color = "#dfb317"
		default:
			color = "#e05d44"
		}
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "max-age=300")
	s.write(w, []byte(badgeSVG("uptime", value, color)))
}

func formatPercent(r float64) string {
	p := r * 100
	if p >= 99.995 || p == float64(int(p)) {
		return strconv.FormatFloat(p, 'f', 0, 64) + "%"
	}
	return strconv.FormatFloat(p, 'f', 2, 64) + "%"
}

// badgeSVG draws a flat badge. Widths are approximated at ~6.5px per character
// of 11px Verdana, which is close enough for short labels.
func badgeSVG(label, value, color string) string {
	lw := 10 + int(float64(len(label))*6.5)
	vw := 10 + int(float64(len(value))*6.5)
	total := lw + vw
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%[1]d" height="20" role="img" aria-label="%[4]s: %[5]s">`+
		`<rect width="%[2]d" height="20" fill="#555"/><rect x="%[2]d" width="%[3]d" height="20" fill="%[6]s"/>`+
		`<g fill="#fff" text-anchor="middle" font-family="Verdana,DejaVu Sans,sans-serif" font-size="11">`+
		`<text x="%[7]d" y="14">%[4]s</text><text x="%[8]d" y="14">%[5]s</text></g></svg>`,
		total, lw, vw, label, value, color, lw/2, lw+vw/2)
}

func queryLimit(r *http.Request, def, maxLimit int) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n <= 0 {
		return def
	}
	return min(n, maxLimit)
}

// writeJSON encodes v before writing anything, so an encoding bug still
// produces a clean 500 instead of a truncated 200.
func (s *Server) writeJSON(w http.ResponseWriter, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		s.serverError(w, fmt.Errorf("encode response: %w", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	s.write(w, append(b, '\n'))
}

// write sends a response body. It only fails when the client has gone away,
// which is routine, so the error is logged at debug level.
func (s *Server) write(w http.ResponseWriter, body []byte) {
	if _, err := w.Write(body); err != nil {
		s.log.Debug("write response", "err", err)
	}
}

func (s *Server) serverError(w http.ResponseWriter, err error) {
	s.log.Error("request failed", "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; img-src 'self' data:")
		next.ServeHTTP(w, r)
	})
}

func bearerAuth(next http.Handler, token string) http.Handler {
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="pantau-metrics"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func basicAuth(next http.Handler, a config.AuthConfig, publicPaths ...string) http.Handler {
	user, pass := []byte(a.Username), []byte(a.Password)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slices.Contains(publicPaths, r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		u, p, ok := r.BasicAuth()
		// Compare both fields every time so timing does not reveal which one was wrong.
		userOK := subtle.ConstantTimeCompare([]byte(u), user) == 1
		passOK := subtle.ConstantTimeCompare([]byte(p), pass) == 1
		if !ok || !userOK || !passOK {
			w.Header().Set("WWW-Authenticate", `Basic realm="pantau"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
