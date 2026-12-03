// Package scheduler runs checks on their intervals using a single timer and
// a bounded worker pool, so thousands of monitors cost a heap, not thousands
// of goroutines and tickers.
package scheduler

import (
	"container/heap"
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/andrianjunior8/pantau/internal/checker"
)

// maxStartJitter bounds the random delay before a job's first run.
const maxStartJitter = 15 * time.Second

// Job is one monitor to check periodically.
type Job struct {
	ID       string
	Interval time.Duration
	Timeout  time.Duration
	Checker  checker.Checker
}

// Handler receives every result. It runs on a worker goroutine; results for
// the same job are never delivered concurrently.
type Handler func(job Job, res checker.Result)

// Scheduler dispatches due jobs to workers.
type Scheduler struct {
	jobs      []Job
	workers   int
	handler   Handler
	now       func() time.Time
	jitter    bool
	maxJitter time.Duration
}

// Option configures a Scheduler.
type Option func(*Scheduler)

// WithoutJitter starts every job immediately instead of spreading the first
// runs over one interval. Useful in tests and for `pantau check`.
func WithoutJitter() Option { return func(s *Scheduler) { s.jitter = false } }

// New creates a scheduler. workers <= 0 means one worker per job, capped at 64.
func New(jobs []Job, workers int, h Handler, opts ...Option) *Scheduler {
	if workers <= 0 {
		workers = min(max(len(jobs), 1), 64)
	}
	s := &Scheduler{jobs: jobs, workers: workers, handler: h, now: time.Now, jitter: true, maxJitter: maxStartJitter}
	for _, o := range opts {
		o(s)
	}
	return s
}

type entry struct {
	job   Job
	next  time.Time
	index int
}

type queue []*entry

func (q queue) Len() int           { return len(q) }
func (q queue) Less(i, j int) bool { return q[i].next.Before(q[j].next) }
func (q queue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].index, q[j].index = i, j
}
func (q *queue) Push(x any) {
	e := x.(*entry)
	e.index = len(*q)
	*q = append(*q, e)
}
func (q *queue) Pop() any {
	old := *q
	e := old[len(old)-1]
	*q = old[:len(old)-1]
	return e
}

// Run blocks until ctx is cancelled and all in-flight checks have finished.
func (s *Scheduler) Run(ctx context.Context) {
	if len(s.jobs) == 0 {
		<-ctx.Done()
		return
	}

	now := s.now()
	q := make(queue, 0, len(s.jobs))
	for _, j := range s.jobs {
		next := now
		if s.jitter {
			// Spread first runs so a restart does not hit every target at
			// once, but cap the delay: an hourly monitor must not show
			// "unknown" for up to an hour after startup.
			next = now.Add(rand.N(min(j.Interval, s.maxJitter)))
		}
		heap.Push(&q, &entry{job: j, next: next})
	}

	work := make(chan *entry)
	done := make(chan *entry, len(s.jobs))
	var wg sync.WaitGroup
	for range s.workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := range work {
				s.run(ctx, e.job)
				done <- e
			}
		}()
	}
	defer func() {
		close(work)
		wg.Wait()
	}()

	// Since Go 1.23, Reset and Stop never leave a stale tick in timer.C,
	// so the timer can be re-armed freely without draining.
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	for {
		// Hand out every due job. A job that is in flight is not in the heap,
		// so the same monitor can never be checked twice at once.
		for q.Len() > 0 && !q[0].next.After(s.now()) {
			e := heap.Pop(&q).(*entry)
			select {
			case work <- e:
			case <-ctx.Done():
				return
			}
		}

		var wait <-chan time.Time
		if q.Len() > 0 {
			timer.Reset(max(q[0].next.Sub(s.now()), 0))
			wait = timer.C
		} else {
			timer.Stop()
		}

		select {
		case <-ctx.Done():
			return
		case e := <-done:
			// Schedule from the planned time to avoid drift, but never in the past:
			// if a check overran its interval, the next one starts right away.
			e.next = e.next.Add(e.job.Interval)
			if n := s.now(); e.next.Before(n) {
				e.next = n
			}
			heap.Push(&q, e)
		case <-wait:
		}
	}
}

func (s *Scheduler) run(ctx context.Context, j Job) {
	cctx, cancel := context.WithTimeout(ctx, j.Timeout)
	defer cancel()
	res := j.Checker.Check(cctx)
	if ctx.Err() != nil {
		// Shutting down: a cancelled check is not a real outage.
		return
	}
	s.handler(j, res)
}
