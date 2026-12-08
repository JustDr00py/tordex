# Tordex

Self-hosted Stremio torrent indexer and stream addon, built to be fast (it answers every request from its own database) and reliable (its sources are DHT, DMM hashlists and Torznab, which don't depend on any one website staying up). Works directly in Stremio or as a custom addon in AIOStreams.

> Status: early development (Phase 0). See `Plans/TASKS.md`.

## Quick start

Needs only Docker **or** Podman (with compose). No Go install required.

```sh
cp .env.example .env      # set POSTGRES_PASSWORD at least
make up                   # builds the image, starts postgres + tordex
curl http://127.0.0.1:7000/healthz
curl http://127.0.0.1:7000/readyz
```

## Development

```sh
make test               # unit tests (in the golang dev container)
make lint               # gofmt + go vet
make test-integration   # tests tagged `integration`, against compose postgres
make ci                 # lint + test + image build
make help               # all targets
```

The Makefile picks `docker compose` if Docker is installed, otherwise `podman-compose`. Override it with `make COMPOSE="podman compose" ...`.

## Docs
- `Plans/AGENTS.md`: how to work on this repo
- `Plans/TDD.md`: technical design
- `Plans/TASKS.md`: progress and session log

Intended for personal, private use.
