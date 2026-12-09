package main

import (
	"context"
	"log/slog"
	"sync"

	"github.com/tordex/tordex/internal/addon"
	"github.com/tordex/tordex/internal/jobs"
)

// Job runner slots. Interactive jobs (a user's request waits for them, see
// TORDEX_WAIT_FOR_MISS_MS) get their own slots, so long background jobs
// (DMM import, batch matching, file fetches) can never hold them up.
const (
	interactiveSlots = 4
	backgroundSlots  = 3
)

var interactiveJobs = map[string]bool{addon.JobSearch: true, addon.JobKitsu: true}

// runners splits the handlers over an interactive and a background runner.
type runners struct {
	all []*jobs.Runner
}

func newRunners(q *jobs.Queue, handlers map[string]jobs.Handler, log *slog.Logger) *runners {
	inter, back := map[string]jobs.Handler{}, map[string]jobs.Handler{}
	for kind, h := range handlers {
		if interactiveJobs[kind] {
			inter[kind] = h
		} else {
			back[kind] = h
		}
	}
	r := &runners{}
	if len(inter) > 0 {
		r.all = append(r.all, &jobs.Runner{Queue: q, Handlers: inter, Concurrency: interactiveSlots, Log: log.With("runner", "interactive")})
	}
	if len(back) > 0 {
		r.all = append(r.all, &jobs.Runner{Queue: q, Handlers: back, Concurrency: backgroundSlots, Log: log.With("runner", "background")})
	}
	return r
}

// Start runs every runner until ctx ends.
func (r *runners) Start(ctx context.Context, wg *sync.WaitGroup) {
	for _, rn := range r.all {
		wg.Go(func() {
			if err := rn.Run(ctx); err != nil {
				rn.Log.Error("job runner stopped", "err", err)
			}
		})
	}
}

// Wake makes every runner poll now.
func (r *runners) Wake() {
	for _, rn := range r.all {
		rn.Wake()
	}
}
