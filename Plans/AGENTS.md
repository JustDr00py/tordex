# AGENTS.md: working on Tordex

Instructions for any coding agent (or human) working on this repo. Read this first, then `TDD.md` (the design), then `TASKS.md` (current progress).

## What this project is
Tordex is a self-hosted, Stremio-compatible torrent indexer and stream addon written in Go. It aims to be faster and more reliable than Torrentio by **always serving requests from its own database** and taking torrents from sources that don't depend on websites staying up (DHT, DMM hashlists, Torznab via Prowlarr/Jackett).

## Session workflow
1. **Start of session:** read `Plans/TASKS.md`. Take the first unchecked task in the current phase, unless the user says otherwise.
2. **Before writing code:** check that `Plans/TDD.md` covers what you're about to build. If the design has to change, update `TDD.md` first, adding an entry to its decision log, then write the code.
3. **While working:** write tests alongside the code. Keep each change to one task.
4. **End of session:** update `Plans/TASKS.md`: tick off finished tasks, add any newly discovered ones, and write a dated entry in the session log saying what was done, what's in progress, and any blockers. The next session starts from that log, so be specific (file names, failing tests, next step).

## Container-first rule
Everything must build, test and run **inside containers**. Don't assume Go, Postgres or any other tool is installed on the host.
- Build: `docker compose build` (multi-stage `Dockerfile`; the final image is static and distroless).
- Dev and test: `docker compose run --rm dev go test ./...` (the `dev` service is a `golang` image with the source mounted and the module cache in a named volume).
- Run: `docker compose up -d` brings up `tordex` and `postgres`.
- Podman must work too: avoid Docker-only compose features and use fully qualified image names (`docker.io/library/...`).
- Configuration comes **only from environment variables** (see `TDD.md` §Configuration). Never hardcode hosts, ports or API keys.
- A `Makefile` wraps these commands (`make test`, `make build`, `make up`, `make lint`, `make tidy`, `make ci`). Keep it working. It picks `docker compose` if Docker is installed, otherwise `podman-compose`.
- The main dev host runs **rootless Podman 5.8 + podman-compose 1.6 on Fedora (SELinux)**, with no Docker and no host Go. Bind mounts need `:z`. Files written by the dev container belong to the host user (rootless). `go.mod`/`go.sum` changes come from `make tidy`.

## Code conventions
- Go 1.27 (go.mod `go 1.27`; dev and build images `golang:1.27-alpine`), module `github.com/tordex/tordex` (change it if the user picks a different path).
- Layout: `cmd/tordex` (single binary with subcommands) and `internal/...` (see `TDD.md`). No `pkg/` unless something truly needs to be importable.
- Build with `CGO_ENABLED=0`, so only pure-Go dependencies (pgx, not lib/pq with cgo).
- Pass `context.Context` to every function that does I/O. No goroutine without a way to stop it.
- Logging: `log/slog` with JSON output; include `source`, `infohash` and `imdb` fields where they apply.
- Errors: wrap with `fmt.Errorf("...: %w", err)`. Never swallow errors silently.
- The DB schema only changes through numbered migrations in `internal/store/migrations` (goose, embedded).
- Requests must not wait on upstream sources: Stremio handlers read from the DB or cache only; anything else is queued. This is the main design rule, so don't break it.
- Tests: table-driven. Parser tests use the corpus in `internal/parse/testdata`. Integration tests are behind the `integration` build tag and run against the compose Postgres.

## Don'ts
- Don't add custom HTML scrapers for torrent sites (decided against; use Torznab).
- Don't commit secrets, debrid API keys or `.env` files. `.env.example` only.
- Don't add Redis or other infrastructure without recording the reason in the `TDD.md` decision log.
- Don't run the DHT crawler against anything but the public mainline DHT, and keep its rate limits configurable.
