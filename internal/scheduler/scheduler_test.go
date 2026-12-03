package scheduler

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andrianjunior8/pantau/internal/checker"
)

type fakeChecker struct {
	delay    time.Duration
	running  atomic.Int32
	overlaps atomic.Int32
}

func (f *fakeChecker) Check(ctx context.Context) checker.Result {
	if f.running.Add(1) > 1 {
		f.overlaps.Add(1)
	}
	defer f.running.Add(-1)
	select {
	case <-time.After(f.delay):
	case <-ctx.Done():
	}
	return checker.Result{Status: checker.StatusUp, CheckedAt: time.Now()}
}

func TestSchedulerRunsJobsOnInterval(t *testing.T) {
	var mu sync.Mutex
	counts := map[string]int{}
	jobs := []Job{
		{ID: "fast", Interval: 20 * time.Millisecond, Timeout: time.Second, Checker: &fakeChecker{}},
		{ID: "slow", Interval: 100 * time.Millisecond, Timeout: time.Second, Checker: &fakeChecker{}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 330*time.Millisecond)
	defer cancel()
	New(jobs, 2, func(j Job, _ checker.Result) {
		mu.Lock()
		counts[j.ID]++
		mu.Unlock()
	}, WithoutJitter()).Run(ctx)

	// Generous bounds: CI machines are slow and timers are coarse on Windows.
	if c := counts["fast"]; c < 8 || c > 18 {
		t.Errorf("fast ran %d times, want about 16", c)
	}
	if c := counts["slow"]; c < 2 || c > 5 {
		t.Errorf("slow ran %d times, want about 4", c)
	}
}

func TestSchedulerNeverOverlapsSameJob(t *testing.T) {
	fc := &fakeChecker{delay: 30 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	// Interval shorter than the check duration, many workers available.
	New([]Job{{ID: "x", Interval: 5 * time.Millisecond, Timeout: time.Second, Checker: fc}}, 8,
		func(Job, checker.Result) {}, WithoutJitter()).Run(ctx)
	if n := fc.overlaps.Load(); n != 0 {
		t.Fatalf("job ran concurrently with itself %d times", n)
	}
}

func TestSchedulerStopsPromptly(t *testing.T) {
	fc := &fakeChecker{delay: time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	called := atomic.Bool{}
	go func() {
		New([]Job{{ID: "x", Interval: time.Minute, Timeout: time.Hour, Checker: fc}}, 1,
			func(Job, checker.Result) { called.Store(true) }, WithoutJitter()).Run(ctx)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if called.Load() {
		t.Error("handler should not receive results of checks cancelled by shutdown")
	}
}

func TestStartJitterIsCapped(t *testing.T) {
	const capped = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first := make(chan time.Duration, 1)
	start := time.Now()
	s := New([]Job{{ID: "hourly", Interval: time.Hour, Timeout: time.Second, Checker: &fakeChecker{}}}, 1,
		func(Job, checker.Result) {
			select {
			case first <- time.Since(start):
			default:
			}
			cancel()
		})
	s.maxJitter = capped
	go s.Run(ctx)
	select {
	case d := <-first:
		if d > capped+time.Second {
			t.Fatalf("first run after %s", d)
		}
	case <-ctx.Done():
		t.Fatal("hourly job did not run within the jitter cap")
	}
}

// BenchmarkSchedulerDispatch measures scheduling overhead with many monitors.
func BenchmarkSchedulerDispatch(b *testing.B) {
	for _, n := range []int{100, 10_000} {
		b.Run(fmt.Sprintf("monitors=%d", n), func(b *testing.B) {
			jobs := make([]Job, n)
			for i := range jobs {
				jobs[i] = Job{ID: fmt.Sprint(i), Interval: time.Hour, Timeout: time.Second, Checker: &fakeChecker{}}
			}
			b.ResetTimer()
			for range b.N {
				var seen atomic.Int64
				ctx, cancel := context.WithCancel(context.Background())
				New(jobs, 64, func(Job, checker.Result) {
					if seen.Add(1) == int64(n) {
						cancel()
					}
				}, WithoutJitter()).Run(ctx)
				cancel()
			}
		})
	}
}
