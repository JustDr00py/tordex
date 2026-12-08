// Command tordex is a self-hosted Stremio torrent indexer and stream addon.
package main

import (
	"fmt"
	"io"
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
		// Real migrations arrive with internal/store in Phase 1.
		fmt.Fprintln(stdout, "migrate: no migrations yet")
		return 0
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
  healthcheck  exit 0 if the local server answers /healthz (for container healthchecks)
  version      print the version

Configuration is read from TORDEX_* environment variables; see .env.example.
`)
}
