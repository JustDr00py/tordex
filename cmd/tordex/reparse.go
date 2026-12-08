package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/tordex/tordex/internal/match"
	"github.com/tordex/tordex/internal/meta"
	"github.com/tordex/tordex/internal/obs"
	"github.com/tordex/tordex/internal/parse"
	"github.com/tordex/tordex/internal/store"
)

// reparseCmd re-runs the parser and matcher over stored torrents. Like
// migrate, it needs only the database URL (plus the optional TMDB key).
func reparseCmd(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("reparse", flag.ContinueOnError)
	fs.SetOutput(stderr)
	all := fs.Bool("all", false, "redo every torrent, not only those parsed or matched by an older version")
	batch := fs.Int("batch", 500, "torrents per database batch")
	conc := fs.Int("concurrency", 4, "torrents processed in parallel")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dsn := getenv("TORDEX_DATABASE_URL")
	if dsn == "" {
		fmt.Fprintln(stderr, "reparse: TORDEX_DATABASE_URL is required")
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log := obs.NewLogger(stderr, logLevel(getenv))
	db, err := store.Open(ctx, dsn)
	if err != nil {
		fmt.Fprintf(stderr, "reparse: %v\n", err)
		return 1
	}
	defer db.Close()
	if _, err := migrateWithRetry(ctx, db, log); err != nil {
		fmt.Fprintf(stderr, "reparse: %v\n", err)
		return 1
	}

	svc := &match.Service{Store: db, Titles: meta.New(db, getenv("TORDEX_TMDB_API_KEY"), version, log), Log: log}
	fmt.Fprintf(stdout, "reparse: parser v%d, matcher v%d, all=%v\n", parse.Version, match.Version, *all)
	st, err := svc.Reparse(ctx, match.ReparseOptions{
		All: *all, BatchSize: *batch, Concurrency: *conc,
		Progress: func(s match.ReparseStats) {
			fmt.Fprintf(stdout, "  %d done (%d matched, %d unmatched, %d failed) in %s\n",
				s.Processed, s.Matched, s.Unmatched, s.Failed, s.Elapsed.Round(1e8))
		},
	})
	fmt.Fprintf(stdout, "reparse: %d torrents, %d matched, %d unmatched, %d failed, %s\n",
		st.Processed, st.Matched, st.Unmatched, st.Failed, st.Elapsed.Round(1e8))
	if err != nil {
		fmt.Fprintf(stderr, "reparse: %v\n", err)
		return 1
	}
	if ctx.Err() != nil {
		fmt.Fprintln(stdout, "reparse: interrupted; run again to continue")
		return 130
	}
	if st.Failed > 0 {
		return 1
	}
	return 0
}
