// Package maintenance decides whether a monitor is inside a planned
// maintenance window, and lists upcoming windows for the status page.
package maintenance

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // embed the zone database: Windows and scratch images lack one

	"github.com/andrianjunior8/pantau/internal/config"
)

// MaxRepeatDuration caps recurring windows; longer "maintenance" is an outage.
const MaxRepeatDuration = 7 * 24 * time.Hour

// Occurrence is one concrete maintenance period.
type Occurrence struct {
	Name     string    `json:"name"`
	Monitors []string  `json:"monitors"` // empty means all monitors
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	// Notify lists the notifiers that announce this window.
	Notify []string `json:"-"`
	window int
}

// Key identifies an occurrence: its window and start time.
type Key struct {
	window int
	start  int64
}

// Key returns the occurrence's identity, usable as a map key.
func (o Occurrence) Key() Key { return Key{window: o.window, start: o.Start.UnixNano()} }

type window struct {
	index    int // position in the config, for Key
	name     string
	monitors []string
	notify   []string
	// one-off
	start, end time.Time
	// recurring
	recurring bool
	days      []time.Weekday // empty means every day
	hour, min int
	duration  time.Duration
	loc       *time.Location
}

// Schedule holds every configured window. It is immutable and safe for
// concurrent use.
type Schedule struct {
	windows []window
}

// New parses and validates the maintenance section of a config.
func New(cfg *config.Config) (*Schedule, error) {
	ids := make(map[string]bool, len(cfg.Monitors))
	for _, m := range cfg.Monitors {
		ids[m.ID] = true
	}
	s := &Schedule{}
	var errs []error
	for i, mc := range cfg.Maintenance {
		w, err := parse(mc, ids)
		if err != nil {
			errs = append(errs, fmt.Errorf("maintenance[%d] (%s): %w", i, mc.Name, err))
			continue
		}
		w.index = i
		s.windows = append(s.windows, w)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return s, nil
}

func parse(mc config.MaintenanceConfig, ids map[string]bool) (window, error) {
	// A non-nil slice keeps "all monitors" as [] rather than null in JSON.
	w := window{name: mc.Name, monitors: append([]string{}, mc.Monitors...), notify: mc.Notify, loc: time.Local}
	var errs []error
	if mc.Name == "" {
		errs = append(errs, errors.New("name is required"))
	}
	for _, id := range mc.Monitors {
		if !ids[id] {
			errs = append(errs, fmt.Errorf("unknown monitor id %q (use the id, e.g. %q for a monitor named \"My API\")",
				id, config.Slugify("My API")))
		}
	}
	if mc.Timezone != "" {
		loc, err := time.LoadLocation(mc.Timezone)
		if err != nil {
			return w, errors.Join(append(errs, fmt.Errorf("timezone: %w", err))...)
		}
		w.loc = loc
	}

	oneOff := mc.Start != "" || mc.End != ""
	switch {
	case oneOff && mc.Repeat != nil:
		errs = append(errs, errors.New("set either start/end or repeat, not both"))
	case oneOff:
		var err error
		if w.start, err = parseTime(mc.Start, w.loc); err != nil {
			errs = append(errs, fmt.Errorf("start: %w", err))
		}
		if w.end, err = parseTime(mc.End, w.loc); err != nil {
			errs = append(errs, fmt.Errorf("end: %w", err))
		}
		if !w.start.IsZero() && !w.end.IsZero() && !w.end.After(w.start) {
			errs = append(errs, errors.New("end must be after start"))
		}
	case mc.Repeat != nil:
		w.recurring = true
		r := mc.Repeat
		at, err := time.Parse("15:04", r.At)
		if err != nil {
			errs = append(errs, fmt.Errorf("repeat.at must be HH:MM, got %q", r.At))
		}
		w.hour, w.min = at.Hour(), at.Minute()
		w.duration = r.Duration
		if r.Duration <= 0 || r.Duration > MaxRepeatDuration {
			errs = append(errs, fmt.Errorf("repeat.duration must be between 1s and %s", MaxRepeatDuration))
		}
		for _, d := range r.Days {
			wd, ok := parseDay(d)
			if !ok {
				errs = append(errs, fmt.Errorf("repeat.days: unknown day %q", d))
				continue
			}
			w.days = append(w.days, wd)
		}
	default:
		errs = append(errs, errors.New("set start and end, or repeat"))
	}
	return w, errors.Join(errs...)
}

func parseTime(s string, loc *time.Location) (time.Time, error) {
	if s == "" {
		return time.Time{}, errors.New("is required")
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04", s, loc); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("want RFC 3339 or \"2006-01-02 15:04\", got %q", s)
}

func parseDay(s string) (time.Weekday, bool) {
	s = strings.ToLower(s)
	for d := time.Sunday; d <= time.Saturday; d++ {
		name := strings.ToLower(d.String())
		if s == name || s == name[:3] {
			return d, true
		}
	}
	return 0, false
}

func (w window) covers(monitor string) bool {
	return len(w.monitors) == 0 || slices.Contains(w.monitors, monitor)
}

// occurrences returns the window's periods that overlap [from, to).
func (w window) occurrences(from, to time.Time) []Occurrence {
	occ := func(start, end time.Time) Occurrence {
		return Occurrence{Name: w.name, Monitors: w.monitors, Start: start, End: end, Notify: w.notify, window: w.index}
	}
	if !w.recurring {
		if w.end.After(from) && w.start.Before(to) {
			return []Occurrence{occ(w.start, w.end)}
		}
		return nil
	}
	var out []Occurrence
	// A period that started up to `duration` before `from` can still be
	// running, so start scanning that many days earlier (plus one for slack).
	f := from.In(w.loc)
	day := time.Date(f.Year(), f.Month(), f.Day(), 0, 0, 0, 0, w.loc).
		AddDate(0, 0, -int(w.duration/(24*time.Hour))-1)
	for ; day.Before(to); day = day.AddDate(0, 0, 1) {
		if len(w.days) > 0 && !slices.Contains(w.days, day.Weekday()) {
			continue
		}
		// time.Date normalizes wall times that a DST jump skips.
		start := time.Date(day.Year(), day.Month(), day.Day(), w.hour, w.min, 0, 0, w.loc)
		end := start.Add(w.duration)
		if end.After(from) && start.Before(to) {
			out = append(out, occ(start, end))
		}
	}
	return out
}

// Active reports whether monitor is in maintenance at t, and the window's name.
func (s *Schedule) Active(monitor string, t time.Time) (string, bool) {
	if s == nil {
		return "", false
	}
	for _, w := range s.windows {
		if !w.covers(monitor) {
			continue
		}
		if running := w.runningAt(t); len(running) > 0 {
			return running[0].Name, true
		}
	}
	return "", false
}

// Running lists every period running at t, in config order.
func (s *Schedule) Running(t time.Time) []Occurrence {
	if s == nil {
		return nil
	}
	var out []Occurrence
	for _, w := range s.windows {
		out = append(out, w.runningAt(t)...)
	}
	return out
}

// runningAt returns the window's periods with Start <= t < End.
func (w window) runningAt(t time.Time) []Occurrence {
	return w.occurrences(t, t.Add(time.Nanosecond))
}

// Upcoming lists, for each window, the period running at `from` or else the
// next one starting within `horizon`, earliest first. One entry per window
// keeps a daily backup from flooding the status page.
func (s *Schedule) Upcoming(from time.Time, horizon time.Duration) []Occurrence {
	out := []Occurrence{}
	if s == nil {
		return out
	}
	for _, w := range s.windows {
		// occurrences are in start order, so the first one is either the
		// running period or the next to start.
		if occ := w.occurrences(from, from.Add(horizon)); len(occ) > 0 {
			out = append(out, occ[0])
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}
