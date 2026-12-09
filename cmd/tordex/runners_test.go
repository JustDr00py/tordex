package main

import (
	"context"
	"log/slog"
	"testing"

	"github.com/tordex/tordex/internal/jobs"
)

func TestRunnersSplitInteractive(t *testing.T) {
	noop := func(context.Context, jobs.Job) error { return nil }
	r := newRunners(nil, map[string]jobs.Handler{"search": noop, "kitsu": noop, "dmm-import": noop, "match-pending": noop}, slog.New(slog.DiscardHandler))
	if len(r.all) != 2 {
		t.Fatalf("runners = %d", len(r.all))
	}
	in, bg := r.all[0], r.all[1]
	if len(in.Handlers) != 2 || in.Handlers["search"] == nil || in.Concurrency != interactiveSlots {
		t.Errorf("interactive = %v", in.Handlers)
	}
	if len(bg.Handlers) != 2 || bg.Handlers["dmm-import"] == nil || bg.Handlers["search"] != nil {
		t.Errorf("background = %v", bg.Handlers)
	}
	// Seeds-only process: one background runner.
	if r := newRunners(nil, map[string]jobs.Handler{"scrape-seeds": noop}, slog.New(slog.DiscardHandler)); len(r.all) != 1 {
		t.Errorf("seeds-only runners = %d", len(r.all))
	}
	r.Wake() // must not block or panic before Run
}
