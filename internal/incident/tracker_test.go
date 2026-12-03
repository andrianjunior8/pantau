package incident

import (
	"testing"

	"github.com/andrianjunior8/pantau/internal/checker"
)

const (
	up   = checker.StatusUp
	deg  = checker.StatusDegraded
	down = checker.StatusDown
)

type step struct {
	in      checker.Status
	changed bool
	state   State
}

func run(t *testing.T, tr *Tracker, steps []step) {
	t.Helper()
	for i, s := range steps {
		_, changed := tr.Observe(s.in)
		if changed != s.changed || tr.State() != s.state {
			t.Fatalf("step %d (%s): changed=%v state=%s, want changed=%v state=%s",
				i, s.in, changed, tr.State(), s.changed, s.state)
		}
	}
}

func TestTrackerDebounces(t *testing.T) {
	run(t, NewTracker(3), []step{
		{up, true, StateUp},      // unknown -> up
		{down, false, StateUp},   // 1 failure
		{down, false, StateUp},   // 2 failures
		{up, false, StateUp},     // reset
		{down, false, StateUp},   // 1
		{down, false, StateUp},   // 2
		{down, true, StateDown},  // 3 -> down
		{down, false, StateDown}, // still down, no repeat alert
		{up, true, StateUp},      // recovered
	})
}

func TestTrackerDegraded(t *testing.T) {
	run(t, NewTracker(2), []step{
		{up, true, StateUp},
		{deg, false, StateUp},        // 1 slow check is noise
		{up, false, StateUp},         // reset
		{deg, false, StateUp},        // 1
		{deg, true, StateDegraded},   // 2 -> degraded
		{deg, false, StateDegraded},  // no repeat
		{down, false, StateDegraded}, // 1 failure: not down yet
		{down, true, StateDown},      // 2 failures -> down
		{deg, true, StateDegraded},   // answers again: partial recovery at once
		{up, true, StateUp},          // full recovery
		{deg, false, StateUp},        // mixed bad results...
		{down, true, StateDegraded},  // ...reach the threshold as degraded
		{down, true, StateDown},      // then 2 real failures -> down
	})
}

func TestTrackerDownFromUnknown(t *testing.T) {
	tr := NewTracker(2)
	if _, changed := tr.Observe(down); changed {
		t.Fatal("first failure should not change state")
	}
	got, changed := tr.Observe(down)
	if !changed || got.From != StateUnknown || got.To != StateDown {
		t.Fatalf("got %+v changed=%v", got, changed)
	}
}

func TestTrackerRestore(t *testing.T) {
	tr := NewTracker(2)
	tr.Restore(StateDown)
	got, changed := tr.Observe(up)
	if !changed || got.From != StateDown || got.To != StateUp {
		t.Fatalf("restored down monitor should report recovery, got %+v changed=%v", got, changed)
	}
}

func TestSeverity(t *testing.T) {
	if StateDown.Severity() <= StateDegraded.Severity() {
		t.Error("down must be more severe than degraded")
	}
	if StateDegraded.Severity() <= StateUp.Severity() {
		t.Error("degraded must be more severe than up")
	}
}
