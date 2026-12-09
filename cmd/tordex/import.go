package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/tordex/tordex/internal/ingest/dmm"
	"github.com/tordex/tordex/internal/obs"
	"github.com/tordex/tordex/internal/store"
)

// importCmd runs a one-off import. Only "dmm" exists so far.
func importCmd(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "dmm" {
		fmt.Fprintln(stderr, "usage: tordex import dmm [-max N]")
		return 2
	}
	fs := flag.NewFlagSet("import dmm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	maxLists := fs.Int("max", 0, "import at most N lists (0 = all new lists)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	dsn := getenv("TORDEX_DATABASE_URL")
	if dsn == "" {
		fmt.Fprintln(stderr, "import: TORDEX_DATABASE_URL is required")
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := obs.NewLogger(stderr, logLevel(getenv))
	db, err := store.Open(ctx, dsn)
	if err != nil {
		fmt.Fprintf(stderr, "import: %v\n", err)
		return 1
	}
	defer db.Close()
	if _, err := migrateWithRetry(ctx, db, log); err != nil {
		fmt.Fprintf(stderr, "import: %v\n", err)
		return 1
	}
	st, err := dmm.New(db, version, log).Run(ctx, *maxLists)
	fmt.Fprintf(stdout, "import dmm: %d lists, %d torrents (%d new), %d unreadable, %d failed (retried next run), %d lists remaining\n",
		st.Lists, st.Torrents, st.New, st.Bad, st.Failed, st.Remaining)
	if st.New > 0 {
		fmt.Fprintln(stdout, "New torrents are matched by a running `tordex serve`, or now with `tordex reparse`.")
	}
	switch {
	case ctx.Err() != nil:
		return 130
	case err != nil:
		fmt.Fprintf(stderr, "import: %v\n", err)
		return 1
	}
	return 0
}
