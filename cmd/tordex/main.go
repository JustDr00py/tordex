// Command tordex is a self-hosted Stremio torrent indexer and stream addon.
package main

import (
	"fmt"
	"io"
	"log/slog"
	"os"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		return serve(getenv, stderr)
	case "migrate":
		return migrateCmd(getenv, stdout, stderr)
	case "reparse":
		return reparseCmd(args[1:], getenv, stdout, stderr)
	case "import":
		return importCmd(args[1:], getenv, stdout, stderr)
	case "healthcheck":
		return healthcheck(getenv, stderr)
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, version)
		return 0
	case "help", "--help", "-h":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", cmd)
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage: tordex <command>

Commands:
  serve        run the addon API and background workers (default)
  migrate      apply database migrations
  reparse      re-run the parser and matcher on torrents from older versions
  import dmm   import new DMM hashlists now (also runs every 6 h in serve)
               (flags: -all, -batch N, -concurrency N)
  healthcheck  exit 0 if the local server answers /healthz (for container healthchecks)
  version      print the version

Configuration is read from TORDEX_* environment variables; see .env.example.
`)
}

// logLevel reads TORDEX_LOG_LEVEL for commands that don't load the full
// configuration; invalid values fall back to info.
func logLevel(getenv func(string) string) slog.Level {
	var l slog.Level
	if err := l.UnmarshalText([]byte(getenv("TORDEX_LOG_LEVEL"))); err != nil {
		return slog.LevelInfo
	}
	return l
}
