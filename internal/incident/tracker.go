// Package incident turns a stream of check results into state changes,
// so a single flaky check does not page anyone.
package incident

import "github.com/andrianjunior8/pantau/internal/checker"

// State is the confirmed state of a monitor.
type State string

const (
	StateUnknown  State = "unknown"
	StateUp       State = "up"
	StateDegraded State = "degraded"
	StateDown     State = "down"
	// StateMaintenance is display-only: shown while a maintenance window is
	// active. The tracker itself never enters it.
	StateMaintenance State = "maintenance"
)

// Severity orders states from healthy to broken, for "worst so far" logic.
func (s State) Severity() int {
	switch s {
	case StateDown:
		return 2
	case StateDegraded:
		return 1
	default:
		return 0
	}
}

// Transition is reported when the confirmed state changes.
type Transition struct {
	From State
	To   State
}

// Tracker debounces results for one monitor. It is not safe for concurrent
// use; the scheduler never runs two checks of the same monitor at once.
//
// Rules, with N = threshold:
//   - one up result confirms up (recoveries are reported immediately);
//   - N consecutive down results confirm down;
//   - N consecutive non-up results (degraded or down) confirm degraded;
//   - a degraded result while down confirms degraded at once: the target
//     answers again, so that is a partial recovery.
type Tracker struct {
	threshold int
	state     State
	failures  int // consecutive down results
	bad       int // consecutive non-up results
}

// NewTracker returns a tracker that confirms a problem after threshold
// consecutive bad checks.
func NewTracker(threshold int) *Tracker {
	if threshold < 1 {
		threshold = 1
	}
	return &Tracker{threshold: threshold, state: StateUnknown}
}

// Restore sets the confirmed state, e.g. for a monitor that still had an
// open incident when pantau was restarted.
func (t *Tracker) Restore(s State) { t.state = s }

// State returns the current confirmed state.
func (t *Tracker) State() State { return t.state }

// Observe feeds one result and returns the transition it caused, if any.
func (t *Tracker) Observe(s checker.Status) (Transition, bool) {
	prev := t.state
	switch s {
	case checker.StatusUp:
		t.failures, t.bad = 0, 0
		t.state = StateUp
	case checker.StatusDegraded:
		t.failures = 0
		t.bad++
		if t.state == StateDown || t.bad >= t.threshold {
			t.state = StateDegraded
		}
	default: // down
		t.failures++
		t.bad++
		switch {
		case t.failures >= t.threshold:
			t.state = StateDown
		case t.bad >= t.threshold && t.state != StateDown:
			t.state = StateDegraded
		}
	}
	if t.state == prev {
		return Transition{}, false
	}
	return Transition{From: prev, To: t.state}, true
}
