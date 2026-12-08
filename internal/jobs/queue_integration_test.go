//go:build integration

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tordex/tordex/internal/store/storetest"
)

func newQueue(t *testing.T) *Queue {
	t.Helper()
	return NewQueue(storetest.New(t).Pool)
}

func TestEnqueueDedupe(t *testing.T) {
	q := newQueue(t)
	ctx := context.Background()

	id1, ins, err := q.Enqueue(ctx, NewJob{Kind: "search", DedupeKey: "tt1", Payload: map[string]string{"imdb": "tt1"}})
	if err != nil || !ins {
		t.Fatalf("first enqueue: %v %v", ins, err)
	}
	id2, ins, err := q.Enqueue(ctx, NewJob{Kind: "search", DedupeKey: "tt1"})
	if err != nil || ins || id2 != id1 {
		t.Fatalf("duplicate enqueue: id=%d ins=%v err=%v, want id %d not inserted", id2, ins, err, id1)
	}
	// Same key, different kind is a different job.
	if _, ins, _ := q.Enqueue(ctx, NewJob{Kind: "refresh", DedupeKey: "tt1"}); !ins {
		t.Error("different kind deduplicated")
	}
	// No key: never deduplicated.
	for range 2 {
		if _, ins, _ := q.Enqueue(ctx, NewJob{Kind: "search"}); !ins {
			t.Error("keyless job deduplicated")
		}
	}

	// Once the keyed job has failed for good, the key is free again.
	js, _ := q.Claim(ctx, []string{"search"}, 10, time.Minute)
	for _, j := range js {
		if j.ID == id1 {
			var p map[string]string
			if err := json.Unmarshal(j.Payload, &p); err != nil || p["imdb"] != "tt1" {
				t.Errorf("payload = %s", j.Payload)
			}
			if err := q.Fail(ctx, j, Permanent(errors.New("nope"))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, ins, _ := q.Enqueue(ctx, NewJob{Kind: "search", DedupeKey: "tt1"}); !ins {
		t.Error("key still blocked after permanent failure")
	}
}

func TestDuplicatePullsUnstartedJobForward(t *testing.T) {
	q := newQueue(t)
	ctx := context.Background()
	runAt := func(id int64) (at time.Time) {
		_ = q.pool.QueryRow(ctx, `SELECT run_at FROM jobs WHERE id = $1`, id).Scan(&at)
		return
	}
	later := time.Now().Add(time.Hour)

	// A refresh scheduled in an hour; a user's request now pulls it forward.
	id, _, _ := q.Enqueue(ctx, NewJob{Kind: "search", DedupeKey: "a", RunAt: later})
	if _, ins, _ := q.Enqueue(ctx, NewJob{Kind: "search", DedupeKey: "a"}); ins || time.Until(runAt(id)) > time.Second {
		t.Errorf("not pulled forward: run_at in %s", time.Until(runAt(id)))
	}
	// A later duplicate never pushes it back.
	if _, _, _ = q.Enqueue(ctx, NewJob{Kind: "search", DedupeKey: "a", RunAt: later}); time.Until(runAt(id)) > time.Second {
		t.Error("pushed back")
	}

	// A job waiting out retry backoff keeps its delay.
	id2, _, _ := q.Enqueue(ctx, NewJob{Kind: "search", DedupeKey: "b"})
	var j Job
	for _, c := range mustClaim(t, q, "search") {
		if c.ID == id2 {
			j = c
		}
	}
	if err := q.Fail(ctx, j, errors.New("indexer down")); err != nil {
		t.Fatal(err)
	}
	backoff := runAt(id2)
	_, _, _ = q.Enqueue(ctx, NewJob{Kind: "search", DedupeKey: "b"})
	if !runAt(id2).Equal(backoff) {
		t.Errorf("backoff shortened: %s → %s", backoff, runAt(id2))
	}
}

func mustClaim(t *testing.T, q *Queue, kind string) []Job {
	t.Helper()
	js, err := q.Claim(context.Background(), []string{kind}, 10, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return js
}

func TestClaimRespectsRunAtKindsAndLeases(t *testing.T) {
	q := newQueue(t)
	ctx := context.Background()
	now := time.Now()
	q.now = func() time.Time { return now }

	mustEnqueue(t, q, NewJob{Kind: "a"})
	mustEnqueue(t, q, NewJob{Kind: "a", RunAt: now.Add(time.Hour)})
	mustEnqueue(t, q, NewJob{Kind: "b"})

	js, err := q.Claim(ctx, []string{"a"}, 10, time.Minute)
	if err != nil || len(js) != 1 || js[0].Kind != "a" || js[0].Attempts != 1 {
		t.Fatalf("claim = %+v, %v", js, err)
	}
	if again, _ := q.Claim(ctx, []string{"a"}, 10, time.Minute); len(again) != 0 {
		t.Errorf("leased job claimed twice: %+v", again)
	}
	st, err := q.Stats(ctx)
	if err != nil || st != (Stats{Ready: 1, Scheduled: 1, Running: 1}) {
		t.Errorf("stats = %+v, %v", st, err)
	}

	// After the lease runs out the job is claimable again (worker crashed).
	now = now.Add(2 * time.Minute)
	again, _ := q.Claim(ctx, []string{"a"}, 10, time.Minute)
	if len(again) != 1 || again[0].ID != js[0].ID || again[0].Attempts != 2 {
		t.Fatalf("expired lease not reclaimed: %+v", again)
	}
	// The crashed worker's late Complete must not delete the new attempt.
	if err := q.Complete(ctx, js[0]); err != nil {
		t.Fatal(err)
	}
	if ok, _ := q.Extend(ctx, again[0], time.Minute); !ok {
		t.Error("stale Complete removed the job from its new owner")
	}
	if ok, _ := q.Extend(ctx, js[0], time.Minute); ok {
		t.Error("stale owner could extend the lease")
	}
}

func TestFailRetriesThenGivesUp(t *testing.T) {
	q := newQueue(t)
	ctx := context.Background()
	now := time.Now()
	q.now = func() time.Time { return now }
	mustEnqueue(t, q, NewJob{Kind: "x", MaxAttempts: 2})

	j := claimOne(t, q, "x")
	if err := q.Fail(ctx, j, errors.New("timeout")); err != nil {
		t.Fatal(err)
	}
	if js, _ := q.Claim(ctx, []string{"x"}, 1, time.Minute); len(js) != 0 {
		t.Fatal("retried before backoff")
	}
	now = now.Add(time.Hour)
	j = claimOne(t, q, "x")
	if j.Attempts != 2 {
		t.Fatalf("attempts = %d", j.Attempts)
	}
	if err := q.Fail(ctx, j, errors.New("timeout again")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	if js, _ := q.Claim(ctx, []string{"x"}, 1, time.Minute); len(js) != 0 {
		t.Fatal("job retried past max attempts")
	}
	var lastErr string
	if err := q.pool.QueryRow(ctx, `SELECT last_error FROM jobs WHERE id = $1 AND failed_at IS NOT NULL`, j.ID).Scan(&lastErr); err != nil || lastErr != "timeout again" {
		t.Errorf("failed row: %q %v", lastErr, err)
	}
	if n, err := q.PruneFailed(ctx, time.Hour); err != nil || n != 1 {
		t.Errorf("prune = %d, %v", n, err)
	}
}

func TestReleaseDoesNotCountAttempt(t *testing.T) {
	q := newQueue(t)
	ctx := context.Background()
	mustEnqueue(t, q, NewJob{Kind: "x"})
	j := claimOne(t, q, "x")
	if err := q.Release(ctx, j); err != nil {
		t.Fatal(err)
	}
	if j2 := claimOne(t, q, "x"); j2.Attempts != 1 {
		t.Errorf("attempts after release = %d, want 1", j2.Attempts)
	}
}

func TestConcurrentClaimsNeverOverlap(t *testing.T) {
	q := newQueue(t)
	ctx := context.Background()
	const n = 200
	for range n {
		mustEnqueue(t, q, NewJob{Kind: "x"})
	}
	var mu sync.Mutex
	seen := map[int64]bool{}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				js, err := q.Claim(ctx, []string{"x"}, 7, time.Minute)
				if err != nil {
					t.Error(err)
					return
				}
				if len(js) == 0 {
					return
				}
				mu.Lock()
				for _, j := range js {
					if seen[j.ID] {
						t.Errorf("job %d claimed twice", j.ID)
					}
					seen[j.ID] = true
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(seen) != n {
		t.Errorf("claimed %d jobs, want %d", len(seen), n)
	}
}

func TestRunner(t *testing.T) {
	q := newQueue(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var done, flaky atomic.Int32
	var running, peak atomic.Int32
	r := &Runner{
		Queue:        q,
		Concurrency:  3,
		Lease:        300 * time.Millisecond, // heartbeat every 100ms
		PollInterval: 20 * time.Millisecond,
		Log:          slog.New(slog.DiscardHandler),
		Handlers: map[string]Handler{
			"ok": func(ctx context.Context, j Job) error {
				c := running.Add(1)
				defer running.Add(-1)
				for {
					p := peak.Load()
					if c <= p || peak.CompareAndSwap(p, c) {
						break
					}
				}
				time.Sleep(50 * time.Millisecond)
				done.Add(1)
				return nil
			},
			"slow": func(ctx context.Context, j Job) error {
				// Outlives several leases; the heartbeat must keep it ours.
				select {
				case <-time.After(time.Second):
					done.Add(1)
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
			"panic": func(context.Context, Job) error { panic("boom") },
			"flaky": func(context.Context, Job) error {
				if flaky.Add(1) == 1 {
					return errors.New("first try fails")
				}
				return nil
			},
		},
	}
	for range 9 {
		mustEnqueue(t, q, NewJob{Kind: "ok"})
	}
	mustEnqueue(t, q, NewJob{Kind: "slow"})
	mustEnqueue(t, q, NewJob{Kind: "panic"})
	mustEnqueue(t, q, NewJob{Kind: "flaky"})

	runErr := make(chan error, 1)
	go func() { runErr <- r.Run(ctx) }()

	waitFor(t, 5*time.Second, func() bool { return done.Load() == 10 })
	if p := peak.Load(); p > 3 {
		t.Errorf("peak concurrency %d > 3", p)
	}
	// flaky failed once and is waiting out its backoff; make it due now.
	if _, err := q.pool.Exec(context.Background(), `UPDATE jobs SET run_at = now() WHERE kind = 'flaky'`); err != nil {
		t.Fatal(err)
	}
	r.Wake()
	waitFor(t, 5*time.Second, func() bool { return flaky.Load() == 2 })

	waitFor(t, 5*time.Second, func() bool {
		st, _ := q.Stats(context.Background())
		return st == Stats{Failed: 1} // only the panic job is left
	})

	// Shutdown releases an in-flight job without using an attempt.
	mustEnqueue(t, q, NewJob{Kind: "slow"})
	r.Wake()
	waitFor(t, 5*time.Second, func() bool {
		st, _ := q.Stats(context.Background())
		return st.Running == 1
	})
	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
	var attempts int
	var locked *time.Time
	if err := q.pool.QueryRow(context.Background(), `SELECT attempts, locked_until FROM jobs WHERE kind = 'slow'`).Scan(&attempts, &locked); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 || locked != nil {
		t.Errorf("interrupted job: attempts=%d locked_until=%v, want 0/nil", attempts, locked)
	}
}

func mustEnqueue(t *testing.T, q *Queue, j NewJob) int64 {
	t.Helper()
	id, _, err := q.Enqueue(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func claimOne(t *testing.T, q *Queue, kind string) Job {
	t.Helper()
	js, err := q.Claim(context.Background(), []string{kind}, 1, time.Minute)
	if err != nil || len(js) != 1 {
		t.Fatalf("claim %s: %+v %v", kind, js, err)
	}
	return js[0]
}

func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
