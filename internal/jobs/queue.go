// Package jobs is a small durable work queue on Postgres.
//
// Jobs are rows in the jobs table. Workers claim them with
// SELECT … FOR UPDATE SKIP LOCKED and hold a lease (locked_until); a worker that
// dies simply lets its lease run out and the job becomes claimable again.
// Finished jobs are deleted. Failed jobs are retried with exponential backoff
// until max_attempts, then kept with failed_at set for inspection.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultMaxAttempts is used when NewJob.MaxAttempts is 0.
const DefaultMaxAttempts = 5

// Job is a claimed unit of work.
type Job struct {
	ID          int64
	Kind        string
	Payload     json.RawMessage
	Attempts    int // including the current one
	MaxAttempts int
	CreatedAt   time.Time
}

// NewJob describes a job to enqueue.
type NewJob struct {
	Kind    string
	Payload any // marshalled to JSON; nil = {}
	// DedupeKey, if set, makes Enqueue a no-op while another unfinished job
	// with the same Kind and key exists (e.g. "search:tt0111161").
	DedupeKey   string
	RunAt       time.Time // zero = now
	MaxAttempts int       // 0 = DefaultMaxAttempts
}

// Queue reads and writes the jobs table.
type Queue struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// NewQueue returns a Queue on pool.
func NewQueue(pool *pgxpool.Pool) *Queue {
	return &Queue{pool: pool, now: time.Now}
}

// Enqueue adds a job. It returns the job id and whether a row was inserted;
// inserted is false when a job with the same DedupeKey is already pending.
func (q *Queue) Enqueue(ctx context.Context, j NewJob) (id int64, inserted bool, err error) {
	if j.Kind == "" {
		return 0, false, errors.New("enqueue: empty kind")
	}
	payload := []byte("{}")
	if j.Payload != nil {
		if payload, err = json.Marshal(j.Payload); err != nil {
			return 0, false, fmt.Errorf("enqueue %s: payload: %w", j.Kind, err)
		}
	}
	runAt := j.RunAt
	if runAt.IsZero() {
		runAt = q.now()
	}
	maxAttempts := j.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxAttempts
	}
	var key *string
	if j.DedupeKey != "" {
		key = &j.DedupeKey
	}
	err = q.pool.QueryRow(ctx, `
		INSERT INTO jobs (kind, payload, dedupe_key, run_at, max_attempts)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (kind, dedupe_key) WHERE dedupe_key IS NOT NULL AND failed_at IS NULL DO NOTHING
		RETURNING id`, j.Kind, payload, key, runAt, maxAttempts).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// Deduplicated: report the existing job. If it hasn't run yet and is
		// scheduled later than this request, pull it forward (a user's search
		// must not wait behind a staggered background refresh). Jobs in retry
		// backoff (attempts > 0) keep their delay.
		err = q.pool.QueryRow(ctx, `
			UPDATE jobs SET run_at = CASE WHEN attempts = 0 THEN least(run_at, $3) ELSE run_at END
			WHERE kind = $1 AND dedupe_key = $2 AND failed_at IS NULL
			RETURNING id`, j.Kind, key, runAt).Scan(&id)
		if err != nil {
			return 0, false, fmt.Errorf("enqueue %s: find duplicate: %w", j.Kind, err)
		}
		return id, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("enqueue %s: %w", j.Kind, err)
	}
	return id, true, nil
}

// Claim leases up to limit runnable jobs of the given kinds for lease, oldest
// run_at first. Each claim counts as an attempt.
func (q *Queue) Claim(ctx context.Context, kinds []string, limit int, lease time.Duration) ([]Job, error) {
	if limit <= 0 || len(kinds) == 0 {
		return nil, nil
	}
	now := q.now()
	rows, err := q.pool.Query(ctx, `
		UPDATE jobs SET attempts = attempts + 1, locked_until = $4
		WHERE id IN (
			SELECT id FROM jobs
			WHERE failed_at IS NULL AND run_at <= $3 AND kind = ANY($1)
			  AND (locked_until IS NULL OR locked_until < $3)
			ORDER BY run_at, id
			LIMIT $2
			FOR UPDATE SKIP LOCKED)
		RETURNING id, kind, payload, attempts, max_attempts, created_at`,
		kinds, limit, now, now.Add(lease))
	if err != nil {
		return nil, fmt.Errorf("claim jobs: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Job, error) {
		var j Job
		err := r.Scan(&j.ID, &j.Kind, &j.Payload, &j.Attempts, &j.MaxAttempts, &j.CreatedAt)
		return j, err
	})
	if err != nil {
		return nil, fmt.Errorf("claim jobs: %w", err)
	}
	return out, nil
}

// Extend pushes a claimed job's lease forward. It returns false if the job is
// gone or no longer leased (e.g. the lease expired and another worker took it).
func (q *Queue) Extend(ctx context.Context, j Job, lease time.Duration) (bool, error) {
	tag, err := q.pool.Exec(ctx, `UPDATE jobs SET locked_until = $3 WHERE id = $1 AND attempts = $2 AND locked_until IS NOT NULL`,
		j.ID, j.Attempts, q.now().Add(lease))
	if err != nil {
		return false, fmt.Errorf("extend job %d: %w", j.ID, err)
	}
	return tag.RowsAffected() == 1, nil
}

// Complete deletes a finished job.
func (q *Queue) Complete(ctx context.Context, j Job) error {
	if _, err := q.pool.Exec(ctx, `DELETE FROM jobs WHERE id = $1 AND attempts = $2`, j.ID, j.Attempts); err != nil {
		return fmt.Errorf("complete job %d: %w", j.ID, err)
	}
	return nil
}

// Fail records a failed attempt. The job is retried after backoff, unless it
// has used all attempts or cause is Permanent, in which case it is marked
// failed for good.
func (q *Queue) Fail(ctx context.Context, j Job, cause error) error {
	msg := "unknown error"
	if cause != nil {
		msg = cause.Error()
	}
	// The attempts check makes this a no-op if the lease expired and another
	// worker has since claimed the job.
	var err error
	if IsPermanent(cause) || j.Attempts >= j.MaxAttempts {
		_, err = q.pool.Exec(ctx, `
			UPDATE jobs SET failed_at = $3, locked_until = NULL, last_error = $4
			WHERE id = $1 AND attempts = $2`, j.ID, j.Attempts, q.now(), msg)
	} else {
		_, err = q.pool.Exec(ctx, `
			UPDATE jobs SET run_at = $3, locked_until = NULL, last_error = $4
			WHERE id = $1 AND attempts = $2`, j.ID, j.Attempts, q.now().Add(Backoff(j.Attempts)), msg)
	}
	if err != nil {
		return fmt.Errorf("fail job %d: %w", j.ID, err)
	}
	return nil
}

// Release gives a claimed job back without counting the attempt, e.g. when
// the worker is shutting down.
func (q *Queue) Release(ctx context.Context, j Job) error {
	_, err := q.pool.Exec(ctx, `
		UPDATE jobs SET attempts = attempts - 1, locked_until = NULL
		WHERE id = $1 AND attempts = $2`, j.ID, j.Attempts)
	if err != nil {
		return fmt.Errorf("release job %d: %w", j.ID, err)
	}
	return nil
}

// Pending reports whether job id still waits or runs (not done, not failed).
func (q *Queue) Pending(ctx context.Context, id int64) (bool, error) {
	var ok bool
	if err := q.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE id = $1 AND failed_at IS NULL)`, id).Scan(&ok); err != nil {
		return false, fmt.Errorf("job %d pending: %w", id, err)
	}
	return ok, nil
}

// Stats is a snapshot of the queue for metrics.
type Stats struct {
	Ready, Scheduled, Running, Failed int64
}

// Stats counts jobs by state.
func (q *Queue) Stats(ctx context.Context) (Stats, error) {
	var s Stats
	err := q.pool.QueryRow(ctx, `
		SELECT
			count(*) FILTER (WHERE failed_at IS NULL AND run_at <= $1 AND (locked_until IS NULL OR locked_until < $1)),
			count(*) FILTER (WHERE failed_at IS NULL AND run_at > $1 AND locked_until IS NULL),
			count(*) FILTER (WHERE failed_at IS NULL AND locked_until >= $1),
			count(*) FILTER (WHERE failed_at IS NOT NULL)
		FROM jobs`, q.now()).Scan(&s.Ready, &s.Scheduled, &s.Running, &s.Failed)
	if err != nil {
		return s, fmt.Errorf("job stats: %w", err)
	}
	return s, nil
}

// PruneFailed deletes permanently failed jobs older than age.
func (q *Queue) PruneFailed(ctx context.Context, age time.Duration) (int64, error) {
	tag, err := q.pool.Exec(ctx, `DELETE FROM jobs WHERE failed_at < $1`, q.now().Add(-age))
	if err != nil {
		return 0, fmt.Errorf("prune failed jobs: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Backoff returns the delay before retry number attempt+1: 10s doubling per
// attempt, capped at 1h, with ±20% jitter so retries don't line up.
func Backoff(attempt int) time.Duration {
	const base, maxDelay = 10 * time.Second, time.Hour
	d := maxDelay
	if attempt < 20 {
		d = min(base<<max(attempt-1, 0), maxDelay)
	}
	jitter := 0.8 + 0.4*rand.Float64()
	return time.Duration(float64(d) * jitter)
}

type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent wraps err so the job fails immediately without retries (e.g. a
// malformed payload).
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// IsPermanent reports whether err was wrapped by Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}
