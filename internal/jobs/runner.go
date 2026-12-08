package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"
)

// Handler does the work for one job. Returning nil completes the job; an
// error schedules a retry (or a permanent failure, see Permanent). The context
// is cancelled on shutdown or if the job's lease is lost.
type Handler func(ctx context.Context, j Job) error

// Runner is a worker pool that claims jobs from a Queue and runs handlers.
type Runner struct {
	Queue       *Queue
	Handlers    map[string]Handler // by job kind
	Concurrency int                // max jobs at once; default 4
	// Lease is how long a claim lasts before another worker may take the job.
	// It is renewed every Lease/3 while the handler runs. Default 1m.
	Lease time.Duration
	// PollInterval is how long to sleep when no job is ready. Default 1s.
	PollInterval time.Duration
	Log          *slog.Logger

	wake chan struct{}
	once sync.Once
}

func (r *Runner) init() {
	r.once.Do(func() {
		r.wake = make(chan struct{}, 1)
		if r.Concurrency <= 0 {
			r.Concurrency = 4
		}
		if r.Lease <= 0 {
			r.Lease = time.Minute
		}
		if r.PollInterval <= 0 {
			r.PollInterval = time.Second
		}
		if r.Log == nil {
			r.Log = slog.Default()
		}
	})
}

// Wake makes the runner poll now instead of waiting for PollInterval; call it
// after enqueueing work in the same process.
func (r *Runner) Wake() {
	r.init()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run processes jobs until ctx is cancelled, then waits for running handlers
// to return. Interrupted jobs are released without using up an attempt.
func (r *Runner) Run(ctx context.Context) error {
	r.init()
	if len(r.Handlers) == 0 {
		return errors.New("jobs runner: no handlers")
	}
	kinds := slices.Sorted(maps.Keys(r.Handlers))

	slots := make(chan struct{}, r.Concurrency)
	for range r.Concurrency {
		slots <- struct{}{}
	}
	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		// Wait for at least one free slot, then take any others that are free.
		select {
		case <-ctx.Done():
			return nil
		case <-slots:
		}
		free := 1
	drain:
		for free < r.Concurrency {
			select {
			case <-slots:
				free++
			default:
				break drain
			}
		}

		claimed, err := r.Queue.Claim(ctx, kinds, free, r.Lease)
		if err != nil && ctx.Err() == nil {
			r.Log.Error("claim jobs failed", "err", err)
		}
		for range free - len(claimed) {
			slots <- struct{}{}
		}
		for _, j := range claimed {
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { slots <- struct{}{} }()
				r.runOne(ctx, j)
			}()
		}
		if len(claimed) < free {
			select {
			case <-ctx.Done():
				return nil
			case <-r.wake:
			case <-time.After(r.PollInterval):
			}
		}
	}
}

// runOne runs a handler with a lease heartbeat and records the outcome.
func (r *Runner) runOne(parent context.Context, j Job) {
	log := r.Log.With("job_id", j.ID, "kind", j.Kind, "attempt", j.Attempts)
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)

	errLeaseLost := errors.New("job lease lost")
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		t := time.NewTicker(r.Lease / 3)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				ok, err := r.Queue.Extend(ctx, j, r.Lease)
				if err != nil {
					log.Warn("extend lease failed", "err", err)
					continue
				}
				if !ok {
					cancel(errLeaseLost)
					return
				}
			}
		}
	}()

	start := time.Now()
	err := r.call(ctx, j)
	cancel(nil)
	<-hbDone

	// Record the outcome even though parent may be cancelled.
	bg, bgCancel := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
	defer bgCancel()
	switch {
	case errors.Is(context.Cause(ctx), errLeaseLost):
		log.Warn("job lease lost; another worker may run it", "err", err)
	case err == nil:
		if cerr := r.Queue.Complete(bg, j); cerr != nil {
			log.Error("complete job failed", "err", cerr)
		}
		log.Debug("job done", "took", time.Since(start).String())
	case parent.Err() != nil:
		if rerr := r.Queue.Release(bg, j); rerr != nil {
			log.Error("release job failed", "err", rerr)
		}
		log.Info("job interrupted by shutdown; released")
	default:
		if ferr := r.Queue.Fail(bg, j, err); ferr != nil {
			log.Error("record job failure failed", "err", ferr)
		}
		final := IsPermanent(err) || j.Attempts >= j.MaxAttempts
		log.Warn("job failed", "err", err, "final", final, "took", time.Since(start).String())
	}
}

// call runs the handler, turning a panic into a permanent failure.
func (r *Runner) call(ctx context.Context, j Job) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = Permanent(fmt.Errorf("handler panic: %v", p))
		}
	}()
	return r.Handlers[j.Kind](ctx, j)
}
