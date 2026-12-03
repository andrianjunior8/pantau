// Package metrics keeps pantau's Prometheus metrics and renders them in the
// text exposition format. It is hand-written instead of using client_golang
// to keep the binary small; the format is simple and stable.
package metrics

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Buckets are the upper bounds, in seconds, of the check duration histogram.
var Buckets = []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// Notification results counted by IncNotification.
const (
	NotifySent    = "sent"
	NotifyFailed  = "failed"
	NotifyDropped = "dropped"
)

type monitorMetrics struct {
	name, typ   string
	state       string // "" until known, then "up" or "down"
	checks      map[string]uint64
	buckets     []uint64 // non-cumulative counts per bucket, plus +Inf at the end
	sum         float64
	count       uint64
	lastCheck   time.Time
	certExpiry  *time.Time
	maintenance bool
}

// Registry holds every metric. All methods are safe for concurrent use.
type Registry struct {
	mu            sync.Mutex
	monitors      map[string]*monitorMetrics
	notifications map[[2]string]uint64 // {notifier, result}
}

// New returns an empty registry.
func New() *Registry {
	return &Registry{monitors: map[string]*monitorMetrics{}, notifications: map[[2]string]uint64{}}
}

// AddMonitor registers a monitor so its series exist from startup.
func (r *Registry) AddMonitor(id, name, typ string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.monitors[id] = &monitorMetrics{
		name: name, typ: typ,
		checks:  map[string]uint64{},
		buckets: make([]uint64, len(Buckets)+1),
	}
}

// ObserveCheck records one check result.
func (r *Registry) ObserveCheck(id, status string, latency time.Duration, at time.Time, certExpiry *time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.monitors[id]
	if m == nil {
		return
	}
	m.checks[status]++
	sec := latency.Seconds()
	i, _ := slices.BinarySearch(Buckets, sec) // first bucket with bound >= sec
	m.buckets[i]++
	m.sum += sec
	m.count++
	m.lastCheck = at
	if certExpiry != nil {
		t := *certExpiry
		m.certExpiry = &t
	}
}

// SetState records the confirmed state ("up" or "down").
func (r *Registry) SetState(id, state string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m := r.monitors[id]; m != nil {
		m.state = state
	}
}

// SetMaintenance records whether the monitor is in a maintenance window.
func (r *Registry) SetMaintenance(id string, active bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m := r.monitors[id]; m != nil {
		m.maintenance = active
	}
}

// IncNotification counts one notification outcome.
func (r *Registry) IncNotification(notifier, result string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notifications[[2]string{notifier, result}]++
}

// WriteText renders all metrics in the Prometheus text format (version 0.0.4).
func (r *Registry) WriteText(w io.Writer) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	bw := bufio.NewWriter(w)
	ids := make([]string, 0, len(r.monitors))
	for id := range r.monitors {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	header(bw, "pantau_monitor_up", "gauge", "Whether the monitor is available (1, including degraded) or down (0). Absent until the first check settles the state.")
	for _, id := range ids {
		m := r.monitors[id]
		if m.state == "" {
			continue
		}
		v := 1.0
		if m.state == "down" {
			v = 0
		}
		sample(bw, "pantau_monitor_up", labels("monitor", id, "name", m.name, "type", m.typ), v)
	}

	header(bw, "pantau_monitor_degraded", "gauge", "Whether the monitor is degraded (1): slow, or its certificate expires soon.")
	for _, id := range ids {
		m := r.monitors[id]
		if m.state == "" {
			continue
		}
		v := 0.0
		if m.state == "degraded" {
			v = 1
		}
		sample(bw, "pantau_monitor_degraded", labels("monitor", id), v)
	}

	header(bw, "pantau_monitor_maintenance", "gauge", "Whether the monitor's last check ran inside a maintenance window (1).")
	for _, id := range ids {
		v := 0.0
		if r.monitors[id].maintenance {
			v = 1
		}
		sample(bw, "pantau_monitor_maintenance", labels("monitor", id), v)
	}

	header(bw, "pantau_checks_total", "counter", "Checks run since pantau started, by result.")
	for _, id := range ids {
		m := r.monitors[id]
		statuses := make([]string, 0, len(m.checks))
		for s := range m.checks {
			statuses = append(statuses, s)
		}
		slices.Sort(statuses)
		for _, s := range statuses {
			sample(bw, "pantau_checks_total", labels("monitor", id, "status", s), float64(m.checks[s]))
		}
	}

	header(bw, "pantau_check_duration_seconds", "histogram", "Duration of checks.")
	for _, id := range ids {
		m := r.monitors[id]
		var cum uint64
		for i, bound := range Buckets {
			cum += m.buckets[i]
			sample(bw, "pantau_check_duration_seconds_bucket", labels("monitor", id, "le", formatFloat(bound)), float64(cum))
		}
		sample(bw, "pantau_check_duration_seconds_bucket", labels("monitor", id, "le", "+Inf"), float64(m.count))
		sample(bw, "pantau_check_duration_seconds_sum", labels("monitor", id), m.sum)
		sample(bw, "pantau_check_duration_seconds_count", labels("monitor", id), float64(m.count))
	}

	header(bw, "pantau_last_check_timestamp_seconds", "gauge", "Unix time of the most recent check.")
	for _, id := range ids {
		if m := r.monitors[id]; !m.lastCheck.IsZero() {
			sample(bw, "pantau_last_check_timestamp_seconds", labels("monitor", id), float64(m.lastCheck.Unix()))
		}
	}

	header(bw, "pantau_cert_expiry_timestamp_seconds", "gauge", "Unix time when the earliest certificate in the chain expires (ssl monitors).")
	for _, id := range ids {
		if m := r.monitors[id]; m.certExpiry != nil {
			sample(bw, "pantau_cert_expiry_timestamp_seconds", labels("monitor", id), float64(m.certExpiry.Unix()))
		}
	}

	header(bw, "pantau_notifications_total", "counter", "Alert deliveries by notifier and result (sent, failed after retries, dropped when the queue was full).")
	keys := make([][2]string, 0, len(r.notifications))
	for k := range r.notifications {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b [2]string) int { return strings.Compare(a[0]+"\x00"+a[1], b[0]+"\x00"+b[1]) })
	for _, k := range keys {
		sample(bw, "pantau_notifications_total", labels("notifier", k[0], "result", k[1]), float64(r.notifications[k]))
	}

	return bw.Flush()
}

func header(w *bufio.Writer, name, typ, help string) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
}

func sample(w *bufio.Writer, name, lbls string, v float64) {
	fmt.Fprintf(w, "%s%s %s\n", name, lbls, formatFloat(v))
}

// labels renders {k1="v1",k2="v2"} from alternating keys and values.
func labels(kv ...string) string {
	var b strings.Builder
	b.WriteByte('{')
	for i := 0; i < len(kv); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(kv[i])
		b.WriteString(`="`)
		b.WriteString(escape(kv[i+1]))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func escape(s string) string { return labelEscaper.Replace(s) }

func formatFloat(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
