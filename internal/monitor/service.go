// Package monitor ties checkers, incident tracking, storage, notifications
// and live updates together.
package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/andrianjunior8/pantau/internal/checker"
	"github.com/andrianjunior8/pantau/internal/config"
	"github.com/andrianjunior8/pantau/internal/events"
	"github.com/andrianjunior8/pantau/internal/incident"
	"github.com/andrianjunior8/pantau/internal/maintenance"
	"github.com/andrianjunior8/pantau/internal/metrics"
	"github.com/andrianjunior8/pantau/internal/notify"
	"github.com/andrianjunior8/pantau/internal/scheduler"
	"github.com/andrianjunior8/pantau/internal/store"
)

// Store is the subset of *store.Store the service needs.
type Store interface {
	SaveCheck(ctx context.Context, monitor string, r checker.Result, maintenance bool) error
	MarkIncident(ctx context.Context, monitor, cause, state string, at time.Time) error
	ResolveIncident(ctx context.Context, monitor string, at time.Time) error
	OpenIncidentStates(ctx context.Context) (map[string]string, error)
}

var _ Store = (*store.Store)(nil)

type monitorState struct {
	cfg     config.MonitorConfig
	checker checker.Checker
	tracker *incident.Tracker
	last    *checker.Result
}

// Status is the live view of one monitor.
type Status struct {
	ID     string          `json:"id"`
	Name   string          `json:"name"`
	Type   string          `json:"type"`
	State  incident.State  `json:"state"`
	Last   *checker.Result `json:"last,omitempty"`
	Target string          `json:"-"`
	// Maintenance names the active maintenance window, if any.
	Maintenance string `json:"maintenance,omitempty"`
}

// outboxSize bounds queued alerts per notifier while a chat API is unreachable.
const outboxSize = 256

// outbox delivers events to one notifier in order. A single goroutine per
// notifier guarantees a "back up" alert never overtakes the "down" alert
// that is still being retried.
type outbox struct {
	n  notify.Notifier
	ch chan notify.Alert
}

// Service handles check results.
type Service struct {
	store   Store
	outbox  map[string]*outbox
	hub     *events.Hub
	metrics *metrics.Registry
	maint   *maintenance.Schedule
	now     func() time.Time
	log     *slog.Logger
	closing sync.Once

	mu       sync.RWMutex
	monitors []*monitorState
	byID     map[string]*monitorState

	sending sync.WaitGroup
	// retryDelay is the base backoff between notification attempts.
	retryDelay time.Duration
}

// NewService builds checkers and notifiers from cfg and restores the state of
// monitors that were down when pantau last stopped.
func NewService(ctx context.Context, cfg *config.Config, st Store, hub *events.Hub, log *slog.Logger) (*Service, error) {
	sched, err := maintenance.New(cfg)
	if err != nil {
		return nil, err
	}
	s := &Service{
		store:      st,
		outbox:     map[string]*outbox{},
		hub:        hub,
		metrics:    metrics.New(),
		maint:      sched,
		now:        time.Now,
		log:        log,
		byID:       map[string]*monitorState{},
		retryDelay: 2 * time.Second,
	}
	for _, nc := range cfg.Notifiers {
		n, err := notify.New(nc)
		if err != nil {
			return nil, err
		}
		s.outbox[nc.Name] = &outbox{n: n, ch: make(chan notify.Alert, outboxSize)}
	}
	openIncidents, err := st.OpenIncidentStates(ctx)
	if err != nil {
		return nil, fmt.Errorf("load open incidents: %w", err)
	}
	for _, mc := range cfg.Monitors {
		c, err := checker.New(mc)
		if err != nil {
			return nil, fmt.Errorf("monitor %s: %w", mc.ID, err)
		}
		ms := &monitorState{cfg: mc, checker: c, tracker: incident.NewTracker(mc.FailureThreshold)}
		s.metrics.AddMonitor(mc.ID, mc.Name, mc.Type)
		if st := incident.State(openIncidents[mc.ID]); st == incident.StateDown || st == incident.StateDegraded {
			ms.tracker.Restore(st)
			s.metrics.SetState(mc.ID, string(st))
		}
		s.monitors = append(s.monitors, ms)
		s.byID[mc.ID] = ms
	}
	for _, ob := range s.outbox {
		s.sending.Add(1)
		go s.deliver(ob)
	}
	return s, nil
}

// Jobs returns one scheduler job per monitor.
func (s *Service) Jobs() []scheduler.Job {
	jobs := make([]scheduler.Job, 0, len(s.monitors))
	for _, m := range s.monitors {
		jobs = append(jobs, scheduler.Job{ID: m.cfg.ID, Interval: m.cfg.Interval, Timeout: m.cfg.Timeout, Checker: m.checker})
	}
	return jobs
}

// Handle processes one result; it is the scheduler's Handler.
func (s *Service) Handle(job scheduler.Job, res checker.Result) {
	m := s.byID[job.ID]
	if m == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	window, inMaint := s.maint.Active(job.ID, res.CheckedAt)
	if err := s.store.SaveCheck(ctx, job.ID, res, inMaint); err != nil {
		s.log.Error("save check", "monitor", job.ID, "err", err)
	}
	s.metrics.SetMaintenance(job.ID, inMaint)

	if inMaint {
		// Record and show the result, but keep it away from the tracker: no
		// incident, no alert. After the window the tracker resumes from the
		// state it had before, so a deploy that broke things still alerts.
		s.mu.Lock()
		r := res
		m.last = &r
		s.mu.Unlock()
		s.metrics.ObserveCheck(job.ID, string(res.Status), res.Latency, res.CheckedAt, res.CertExpiresAt)
		s.log.Debug("check during maintenance", "monitor", job.ID, "window", window, "status", res.Status, "detail", res.Detail)
		s.publish(Status{ID: m.cfg.ID, Name: m.cfg.Name, Type: m.cfg.Type,
			State: incident.StateMaintenance, Last: &r, Maintenance: window})
		return
	}

	s.mu.Lock()
	tr, changed := m.tracker.Observe(res.Status)
	r := res
	m.last = &r
	state := m.tracker.State()
	s.mu.Unlock()

	s.metrics.ObserveCheck(job.ID, string(res.Status), res.Latency, res.CheckedAt, res.CertExpiresAt)
	if state != incident.StateUnknown {
		s.metrics.SetState(job.ID, string(state))
	}

	s.log.Debug("check", "monitor", job.ID, "status", res.Status, "latency", res.Latency, "msg", res.Message, "detail", res.Detail)

	if changed {
		s.onTransition(ctx, m, tr, res)
	}
	s.publish(Status{ID: m.cfg.ID, Name: m.cfg.Name, Type: m.cfg.Type, State: state, Last: &r})
}

func (s *Service) onTransition(ctx context.Context, m *monitorState, tr incident.Transition, res checker.Result) {
	switch tr.To {
	case incident.StateDown, incident.StateDegraded:
		s.log.Warn("monitor "+string(tr.To), "monitor", m.cfg.ID, "from", tr.From, "cause", res.Message, "detail", res.Detail)
		if err := s.store.MarkIncident(ctx, m.cfg.ID, res.Message, string(tr.To), res.CheckedAt); err != nil {
			s.log.Error("record incident", "monitor", m.cfg.ID, "err", err)
		}
	case incident.StateUp:
		if tr.From == incident.StateUnknown {
			return // unknown -> up on startup is not news
		}
		s.log.Info("monitor recovered", "monitor", m.cfg.ID, "from", tr.From)
		if err := s.store.ResolveIncident(ctx, m.cfg.ID, res.CheckedAt); err != nil {
			s.log.Error("resolve incident", "monitor", m.cfg.ID, "err", err)
		}
	default:
		return
	}
	s.notify(notify.Event{
		MonitorID:   m.cfg.ID,
		MonitorName: m.cfg.Name,
		Target:      m.cfg.Target,
		From:        string(tr.From),
		To:          string(tr.To),
		Message:     res.Message,
		At:          res.CheckedAt,
	}, m.cfg.Notify)
}

// notify queues the alert for each notifier so a slow chat API never delays checks.
func (s *Service) notify(a notify.Alert, names []string) {
	for _, name := range names {
		ob := s.outbox[name]
		if ob == nil {
			continue
		}
		select {
		case ob.ch <- a:
		default:
			s.metrics.IncNotification(name, metrics.NotifyDropped)
			s.log.Error("notification queue full, dropping alert", "notifier", name, "alert", notify.Summary(a))
		}
	}
}

func (s *Service) deliver(ob *outbox) {
	defer s.sending.Done()
	const attempts = 3
	for a := range ob.ch {
		result := metrics.NotifyFailed
		for i := range attempts {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err := ob.n.Send(ctx, a)
			cancel()
			if err == nil {
				result = metrics.NotifySent
				break
			}
			s.log.Warn("notify failed", "notifier", ob.n.Name(), "alert", notify.Summary(a), "attempt", i+1, "err", err)
			if i < attempts-1 {
				time.Sleep(s.retryDelay << i)
			}
		}
		s.metrics.IncNotification(ob.n.Name(), result)
	}
}

// Metrics returns the registry rendered at /metrics.
func (s *Service) Metrics() *metrics.Registry { return s.metrics }

// Close flushes queued notifications and stops the delivery goroutines.
// Call it only after the scheduler has stopped, so Handle is no longer called.
func (s *Service) Close() {
	s.closing.Do(func() {
		for _, ob := range s.outbox {
			close(ob.ch)
		}
	})
	s.sending.Wait()
}

func (s *Service) publish(st Status) {
	if s.hub == nil {
		return
	}
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	s.hub.Publish(b)
}

// Statuses returns the live status of every monitor in config order.
func (s *Service) Statuses() []Status {
	now := s.now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Status, 0, len(s.monitors))
	for _, m := range s.monitors {
		st := Status{ID: m.cfg.ID, Name: m.cfg.Name, Type: m.cfg.Type, State: m.tracker.State(), Target: m.cfg.Target}
		if window, ok := s.maint.Active(m.cfg.ID, now); ok {
			st.State, st.Maintenance = incident.StateMaintenance, window
		}
		if m.last != nil {
			r := *m.last
			st.Last = &r
		}
		out = append(out, st)
	}
	return out
}

// Maintenance returns the configured maintenance schedule.
func (s *Service) Maintenance() *maintenance.Schedule { return s.maint }

// Exists reports whether a monitor ID is configured.
func (s *Service) Exists(id string) bool {
	_, ok := s.byID[id]
	return ok
}
