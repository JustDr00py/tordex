# Tordex: Technical Design Document

Status: draft v1 · Last updated: 2026-12-08

## 1. Goals and non-goals

**Goals**
- A Stremio addon that returns streams for a movie or episode in **< 50 ms p95** (served from the local DB/cache).
- **Reliable:** no single upstream source failing can take Tordex down or make it slow.
- **Accurate:** match torrents to the right title, season and episode, including season packs and anime.
- Supports **P2P** (magnet / infohash streams) and **debrid** (Real-Debrid, TorBox, AllDebrid, Offcloud) playback.
- **Container-native:** builds, tests and runs fully in Docker or Podman.

**Non-goals (v1)**
- Public multi-tenant hosting (this is a personal, self-hosted instance).
- Custom HTML scrapers for individual torrent sites (Prowlarr/Jackett via Torznab cover those).
- A web UI beyond a minimal config page that produces the addon URL.

## 2. Prior art (summary)

| Project | Takeaway |
|---|---|
| Torrentio | Separating scraping from serving works. The weak points are its one shared public server and scrapers that break when sites change. |
| KnightCrawler | DMM hashlist ingest is valuable; RabbitMQ is too heavy for personal use. |
| Comet | On-demand search plus a cache is a good fallback, but must never block a request. |
| Zilean / StremThru | DMM hashlists give lots of torrents already matched to IMDb IDs, cheaply. |
| bitmagnet | A DHT crawler in Go (BEP 51 + BEP 9) works; needs aggressive junk filtering. |
| PTT / RTN | Release-name parsing rules to port to Go. |

## 3. Architecture

```
                ┌──────────────────────────── tordex (single Go binary) ─────────────────────────────┐
 Prowlarr ◀─────┤ ingest/torznab ─┐                                                                   │
 (container)    │ ingest/dmm ─────┼─▶ ingest queue ─▶ normalize ─▶ match ─▶ store (Postgres)          │
 DHT (UDP) ◀───▶┤ ingest/dht ─────┘   (Postgres      (parse name,  (meta     ▲        │               │
                │                      job table)     file list)   lookup)   │        ▼               │
 Trackers ◀────▶┤ trackerscrape (BEP 15 UDP, batches of 70) ─────────────────┘   in-process cache    │
 Debrid APIs ◀──┤ debrid (batched cache checks, TTL) ───────────────────────────────────┐   │          │
                │                                                                       ▼   ▼          │
 Stremio ──────▶┤ addon HTTP: /manifest.json  /{cfg}/stream/{type}/{id}.json  /{cfg}/play/{hash}/{idx} │
                └────────────────────────────────────────────────────────────────────────────────────┘
```

- **One binary, several roles.** `tordex serve` runs the HTTP addon and the background workers in one process (the default for personal use). Roles can be switched on and off with env flags (`TORDEX_ROLES=api,ingest,dht,seeds,debrid`), so the DHT crawler can run in its own container if needed.
- **Queue = Postgres.** A `jobs` table read with `SELECT … FOR UPDATE SKIP LOCKED`. No RabbitMQ or Redis needed.
- **Cache = in-process** (ristretto or a simple sharded LRU) for stream responses and metadata. Redis only gets added if we run more than one API replica (recorded in the decision log).

### 3.1 Request path (hot path: must never call upstream)
1. Decode user config from the URL path (base64url JSON: debrid provider and key, quality filters, sort order, max results).
2. Check the cache for key `(id, cfg-hash)` and return it if present.
3. Otherwise query `matches JOIN torrents` by `imdb_id` (and `season`, `episode`); returns ≤ 200 rows with an index-only plan.
4. Add each stream's debrid cache status from the `debrid_cache` table (filled in the background).
5. Rank and filter (§6), build the Stremio stream objects, store them in the cache (TTL 10 min), and return.
6. If there are fewer than N results, or the title was last searched more than X hours ago, **enqueue** a Torznab search job. Optional: `TORDEX_WAIT_FOR_MISS_MS` (default 0, max 2000) waits once for that job on a first-ever miss.

### 3.2 Play path (debrid)
`/{cfg}/play/{infohash}/{fileIdx}`: adds the magnet to the user's debrid service, selects the file, and returns a 302 redirect to the unrestricted link. Successful results are cached for each user key for a short TTL. For P2P, the stream object carries `infoHash` + `fileIdx` + tracker `sources` and Stremio streams it directly.

`internal/debrid.Client` exposes `CheckCached(ctx, hashes)` and `Resolve(ctx, request)`. Cache results are tri-state (`unknown`, `hit`, `miss`): Real-Debrid and AllDebrid report `unknown` without adding a torrent, while TorBox can report hits and misses. Unknown results are never persisted as misses. Resolve requests carry the stored file path and size as well as Stremio's metainfo ordinal, because provider file IDs are unrelated and padding files may make positions differ; positional fallback is allowed only for a single provider file. Clients are constructed per user key, use bounded HTTP requests and context-aware polling, redact keys from errors, do not follow API redirects, and return only validated HTTPS CDN links that do not reflect the account key (never TorBox's key-bearing permalink). TorBox's API requires its key in the `requestdl` query, so that provider-imposed URL must remain confined to the outbound request and redacted errors.

### 3.3 Integration with Stremio and AIOStreams
Tordex implements the standard Stremio addon protocol, so two ways of using it are supported:

1. **Directly in Stremio:** install `https://<host>/{cfg}/manifest.json`. Stremio only accepts addons served over **HTTPS**, except on `localhost`/`127.0.0.1`, so remote devices (TV, phone) need a reverse proxy with TLS. Compose ships an optional `caddy` service (profile `proxy`) with automatic certificates; a Cloudflare Tunnel is documented as an alternative.
2. **As a source inside AIOStreams:** add the same manifest URL as a *custom addon*. AIOStreams calls Tordex **from its own server**, so:
   - When AIOStreams is self-hosted, put it on the same compose network and use `http://tordex:7000/{cfg}/manifest.json` (no TLS needed inside the network).
   - When AIOStreams is a public instance, Tordex must be reachable over public HTTPS (proxy or tunnel), and `TORDEX_ADDON_PASSWORD` should be set.

**Stream object contract** (so AIOStreams' parser and Stremio's UI both understand our results):
```json
{
  "name": "Tordex\n2160p",                       // addon label + resolution (Torrentio-style)
  "description": "Movie.Name.2023.2160p.WEB-DL.DV.HDR.DDP5.1-GRP\n👤 412 💾 18.2 GB ⚙️ DMM\n🌐 EN",
  "infoHash": "<40-hex>", "fileIdx": 0,
  "sources": ["tracker:udp://...", "dht:<infohash>"],
  "behaviorHints": {
    "bingeGroup": "tordex|2160p|WEB-DL|DV",       // same group = Stremio auto-plays the next episode from a matching release
    "filename": "Movie.Name.2023.2160p...mkv",   // AIOStreams parses quality from this
    "videoSize": 19541303296                      // bytes; AIOStreams uses it for size sorting/filtering
  }
}
```
- Emoji markers (👤 seeders, 💾 size, ⚙️ source) match what AIOStreams' Torrentio-style parsing expects. A golden-file test keeps the format stable.
- **Debrid mode in the config:** `debrid: none | realdebrid | torbox | alldebrid | offcloud`.
  - `none` (**recommended behind AIOStreams**): return plain `infoHash` + `fileIdx` streams. AIOStreams (or StremThru) does the debrid lookup itself, so it isn't done twice.
  - A provider set: return `url: <public>/{cfg}/play/{hash}/{idx}` (debrid resolve, §3.2) and mark cached results with `⚡` in `name`.
- **Speed budget:** AIOStreams drops addons that exceed its per-addon timeout (often 5–15 s). Tordex's DB-only request path (§3.1) keeps responses far below that; `TORDEX_WAIT_FOR_MISS_MS` must stay ≤ 2000.
- **Manifest:** `types: ["movie","series"]`, `resources: ["stream"]`, `idPrefixes: ["tt","kitsu"]`, `behaviorHints.configurable: true` (Stremio's "Configure" button opens the Tordex config page).

## 4. Components

| Package | Responsibility |
|---|---|
| `cmd/tordex` | CLI: `serve`, `migrate`, `import dmm`, `crawl`, `reparse`, `healthcheck` |
| `internal/config` | Read env vars into a typed config; check it at startup |
| `internal/store` | pgx pool, embedded goose migrations, queries |
| `internal/parse` | Release-name parser: title, year, season/episode (ranges and packs), resolution, codec, HDR/DV, audio, source (WEB-DL/BluRay/REMUX/CAM), group, language, anime absolute episode numbers |
| `internal/meta` | Cinemeta (no key needed) + optional TMDB + Kitsu/anime ID mapping; title, aliases, year, episode list; cached in the DB for 7 days |
| `internal/match` | Torrent + file list → (imdb, season, episode, confidence); fuzzy title matching against aliases |
| `internal/ingest/torznab` | Search Prowlarr/Jackett with `t=movie&imdbid=` / `t=tvsearch&imdbid=&season=&ep=`; circuit breaker per indexer |
| `internal/ingest/dmm` | List the hashlists repo (one GitHub API call), download new or changed pages, lz-string decode, batch upsert torrents (matched later by the backlog job) |
| `internal/ingest/dht` | anacrolix/dht: BEP 51 `sample_infohashes` sampling, BEP 9 metadata fetch via anacrolix/torrent; junk filter |
| `internal/trackerscrape` | BEP 15 UDP scrape of open trackers, ≤ 70 hashes per request, refreshes seeders/leechers |
| `internal/debrid` | Shared interface `CheckCached(hashes) / Resolve(hash, idx)`; RD, TorBox, AllDebrid implementations |
| `internal/addon` | HTTP handlers, CORS, manifest, stream building, config page |
| `internal/rank` | Sorting/filtering of streams (quality, size, seeders, cached-first) |
| `internal/obs` | slog setup, Prometheus `/metrics`, `/healthz` and `/readyz` |

## 5. Data model (Postgres 17)

The authoritative schema is `internal/store/migrations/00001_init.sql`; this is a summary.
```sql
torrents (
  infohash     bytea PRIMARY KEY,            -- 20 bytes (v1), CHECK enforced; v2 later
  name         text NOT NULL,
  size         bigint,
  files_known  boolean NOT NULL DEFAULT false,
  seeders      int, leechers int, seeds_at timestamptz,
  first_seen   timestamptz NOT NULL DEFAULT now(),
  sources      text[] NOT NULL               -- {'dht','dmm','torznab:prowlarr/1337x'}
)
files (
  infohash bytea REFERENCES torrents ON DELETE CASCADE,
  idx int, path text, size bigint,
  PRIMARY KEY (infohash, idx)
)
parsed (                                    -- result of parse.Parse(name); re-runnable
  infohash bytea PRIMARY KEY REFERENCES torrents ON DELETE CASCADE,
  title text, year int, seasons int[], episodes int[], resolution text, quality text, codec text,
  hdr text[], audio text[], languages text[], grp text, parser_version int
)
matches (
  infohash bytea, file_idx int,              -- -1 = whole torrent (single-file movie)
  imdb_id text NOT NULL, season int, episode int,   -- NULL for movies
  confidence real NOT NULL, matcher_version int,
  UNIQUE NULLS NOT DISTINCT (infohash, file_idx, imdb_id, season, episode)
)
CREATE INDEX ON matches (imdb_id, season, episode) INCLUDE (infohash, file_idx, confidence);

meta_titles (imdb_id text PRIMARY KEY, kind text, title text, aliases text[], year int,
             kitsu_id int, tmdb_id int, episodes jsonb, fetched_at timestamptz)
debrid_cache (provider text, infohash bytea, cached boolean, checked_at timestamptz,
              PRIMARY KEY (provider, infohash))
jobs (id bigserial PK, kind text, payload jsonb, dedupe_key text, run_at timestamptz,
      attempts int, max_attempts int, locked_until timestamptz, last_error text,
      failed_at timestamptz, created_at timestamptz)
CREATE UNIQUE INDEX ON jobs (kind, dedupe_key) WHERE dedupe_key IS NOT NULL AND failed_at IS NULL;
source_state (source text PRIMARY KEY, cursor text, healthy boolean, last_ok timestamptz,
              fail_count int)
```
**Job queue semantics (`internal/jobs`).** Workers claim with `FOR UPDATE SKIP LOCKED` and take a lease (`locked_until`, default 1 min) that a heartbeat renews every lease/3. A crashed worker's jobs become claimable when the lease runs out. Every claim counts as an attempt; writes after a claim are fenced on `attempts`, so a worker that lost its lease can't complete or fail the job's new run. Success deletes the row. Failure retries with backoff (10 s doubling, capped at 1 h, ±20% jitter) until `max_attempts` (default 5), then sets `failed_at`; `jobs.Permanent(err)` skips the retries. Jobs interrupted by shutdown are released without using an attempt. `dedupe_key` keeps at most one live job per key (e.g. one pending search per title).

Parser and matcher versions are stored with each row, so improving the parser only needs `tordex reparse`, not a fresh scrape.

## 6. Ranking
Default sort: cached-on-debrid first (if a debrid service is configured), then resolution bucket (2160p > 1080p > 720p > SD), then a quality score (REMUX > BluRay > WEB-DL > WEBRip > HDTV; CAM/TS hidden by default), then seeders (log scale), then size. All of it can be overridden in the user config. Duplicates are removed by infohash and file index.

## 7. Source details

**Torznab.** Prowlarr runs as an optional compose service. Tordex only knows the Prowlarr URL and API key, not individual sites. Searches are triggered (a) on a cache miss or when a title's results are stale, and (b) by a background job that refreshes popular titles (the most requested in the last 7 days). Each indexer gets a timeout (8 s), a circuit breaker (open after 5 failures, half-open after 10 min) and a rate limit.

**DMM hashlists.** Periodic import (every 6 h, and `tordex import dmm`) of the public hashlists repo (github.com/debridmediamanager/hashlists): about 16k pages named `<uuid>.html`. Each page's iframe URL fragment holds the list as lz-string (`compressToEncodedURIComponent`) text, or `id=<uuid>` when the list is stored as `lists/<uuid>.txt`. A decoded list is `{"title", "torrents": [{"filename", "hash", "bytes"}]}`; older lists are just the array. **Entries carry no IMDb id** (the title is whatever the sharer typed), so DMM torrents are stored first and matched by name later by the match backlog job, like DHT torrents. Progress is kept per page (name + git blob sha) in `dmm_lists`, not as a cursor, because page names are random UUIDs. Health is recorded in `source_state`.

**DHT crawler.**
- One DHT node per process, shared with the BEP 9 metadata fetcher (one torrent client). Active BEP 51 sampling gets its coverage from walking the network, not from holding many node IDs. The DHT port is **not published**: all traffic is outbound, and with rootless Podman a published UDP port breaks the DHT (see the decision log). The crawler runs in its own container (`TORDEX_ROLES=dht`, `make up-dht`).
- BEP 51: walk the routing table and call `sample_infohashes` with a random target, at `TORDEX_DHT_QUERY_RATE` per second (default 20). Each node is asked again only after the `interval` it returns (clamped to 1 min–6 h); nodes without BEP 51 are retried after 6 h, and silent ones are dropped. The returned nodes grow a frontier of up to 20k nodes.
- New infohashes (not recently seen, not in the database) → bounded queue (10k; overflow is dropped and counted) → BEP 9 metadata fetch (concurrency limit, default 64; timeout 15 s). Kept torrents are stored with source `dht`, then parsed by `parse-pending` and matched locally when their title is searched.
- **Junk filter before saving:** keep torrents with a video file ≥ 100 MB (or ≥ 50 MB for episodes); skip torrents that are mostly .exe/.zip/.iso; skip names the parser can't extract a title from; reject torrents with more than 2,000 files.
- Rate limits are set via env; expect over 90% of what's found to be dropped.

**Tracker scrape.** Every 30 min, refresh seeders for torrents that matched in the last 30 days, prioritising recently requested ones. UDP scrape (BEP 15) against a configurable list of open trackers.

**Debrid cache checks.** Batched (up to 100 hashes per call where the API allows) and triggered when a title is requested with a debrid config. They run in the background in the API process, with that user's key, because keys exist only in addon URLs and are never stored. Only TorBox and Offcloud have a non-mutating probe. Real-Debrid and AllDebrid streams stay "unknown" until a play resolves them, and each successful resolve marks the torrent cached. Results stored in `debrid_cache` with a 24 h TTL (cached) or 6 h TTL (not cached). Provider APIs change (RD removed instant availability in late 2024), so each provider's check strategy sits behind the interface and can fall back to "unknown".

## 8. Containers and deployment

**Dockerfile (multi-stage)**
- Build stage: `docker.io/library/golang:1.27-alpine`, using BuildKit cache mounts for the module and build caches; `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$VERSION" ./cmd/tordex`.
- Final stage: `gcr.io/distroless/static-debian13:nonroot` (image is about 15 MB, runs as uid 65532). `EXPOSE 7000/tcp 6881/udp`, `ENTRYPOINT ["/tordex"]`, `CMD ["serve"]`.
- Healthcheck: distroless has no curl, so compose calls the `tordex healthcheck` subcommand, which hits `/healthz`.

**docker-compose.yml services**
- `postgres`: `docker.io/library/postgres:17-alpine`, named volume, healthcheck `pg_isready`.
- `tordex`: built from the Dockerfile; `depends_on: postgres (healthy)`; runs `migrate` automatically at startup; ports `7000/tcp`, `6881/udp`.
- `prowlarr` (profile `torznab`): `lscr.io/linuxserver/prowlarr`, optional.
- `caddy` (profile `proxy`): `docker.io/library/caddy:2-alpine`, reverse proxy with automatic HTTPS for `TORDEX_PUBLIC_URL`; needed for remote Stremio devices or a public AIOStreams instance (§3.3).
- `aiostreams` (example only, commented out): shows how to put a self-hosted AIOStreams on the same network.
- `dev` (profile `dev`): `golang:1.27-alpine` with `./` mounted at `/src:z` (the SELinux label is needed on Fedora), named volumes for `GOMODCACHE` and `GOCACHE`; used for `go test`, `go vet` and `gofmt`. Note: the alpine image has no gcc, so `-race` is not available (CGO_ENABLED=0).

Works with `podman compose` (no `network_mode: host` required; DHT works over the published UDP port). Multi-arch images (amd64/arm64) via `docker buildx`.

## 9. Configuration (env vars)

| Var | Default | Purpose |
|---|---|---|
| `TORDEX_HTTP_ADDR` | `:7000` | Addon listen address |
| `TORDEX_PUBLIC_URL` | (required) | Base URL Stremio uses (for manifest/play links) |
| `TORDEX_DATABASE_URL` | (required) | Postgres DSN |
| `TORDEX_ROLES` | `api,ingest,dht,seeds,debrid` | Which workers this process runs |
| `TORDEX_PROWLARR_URL` / `TORDEX_PROWLARR_API_KEY` | (empty = off) | Torznab source |
| `TORDEX_DMM_ENABLED` | `true` | DMM hashlist import |
| `TORDEX_DHT_PORT` | `6881` | DHT and peer port inside the container (not published) |
| `TORDEX_FILE_FETCH` | `true` | Fetch season-pack file lists from peers (BEP 9, metadata only) |
| `TORDEX_DHT_QUERY_RATE` / `TORDEX_DHT_METADATA_CONCURRENCY` | `20` / `64` | Crawler rate limits (sample queries/s, parallel metadata fetches) |
| `TORDEX_TRACKERS` | built-in list | Trackers for scraping and magnet sources |
| `TORDEX_TMDB_API_KEY` | (empty) | Optional metadata enrichment |
| `TORDEX_WAIT_FOR_MISS_MS` | `0` | Optional wait on first-ever miss |
| `TORDEX_ADDON_PASSWORD` | (empty) | Optional shared secret in the addon URL so a public endpoint isn't open to everyone |
| `TORDEX_LOG_LEVEL` | `info` | slog level |

Debrid API keys are **per user, inside the addon URL config**, not set on the server.

## 10. Observability
Prometheus `/metrics`: request latency histogram (by route), cache hit ratio, per-source ingest counts and errors, circuit-breaker state, DHT samples/s and metadata success rate, jobs queue depth. Database and breaker state are read when Prometheus scrapes, not kept as counters, so restarts don't reset them and several processes report the same values. Labels use route patterns, never paths, because paths can carry keys. The example dashboard is in `deploy/grafana/`. `/healthz` (process up) and `/readyz` (DB reachable, migrations applied).

## 11. Testing strategy
- **Unit:** parser (≥ 500-line corpus of real release names with expected output, golden-file style), matcher, ranker, config decoding, BEP 15 packet encoding.
- **Integration** (`-tags integration`, run in compose against the real Postgres): store queries, job queue, full ingest → match → stream response using fixture torrents.
- **Contract:** Stremio manifest/stream JSON validated against the addon protocol shape. Golden-file tests for the stream `name`/`description`/`behaviorHints` format (§3.3).
- **AIOStreams compatibility:** in compose, run a self-hosted AIOStreams next to Tordex, add Tordex as a custom addon, and check that resolution, size and seeders are parsed correctly and results come back inside its timeout.
- **Performance:** `k6` or a Go benchmark against `/stream` with 100k seeded torrents; goal is p95 < 50 ms.
- **Comparison:** script that queries the same 50 IMDb IDs on Tordex and Torrentio and reports latency and stream counts.
- CI: GitHub Actions runs `docker compose run dev make ci` so CI uses the same container as local dev.

## 12. Security and legal
- The addon URL can contain debrid keys, so never log full paths; redact `/{cfg}/` in access logs.
- Optional `TORDEX_ADDON_PASSWORD` stops strangers using your instance if it's reachable from the internet.
- Container runs as nonroot with a read-only root filesystem.
- Indexing infohashes is legally grey; intended for personal, private use only.

## 13. Decision log
| Date | Decision | Why |
|---|---|---|
| 2026-12-08 | Go, single binary | Concurrency, static binary that fits a tiny container image, anacrolix DHT libraries |
| 2026-12-08 | Sources v1: Torznab + DMM + DHT, no custom site scrapers | Scrapers break when sites change; Prowlarr already maintains site definitions |
| 2026-12-08 | Postgres as both store and job queue; no Redis/RabbitMQ in v1 | Personal scale; fewer containers to run |
| 2026-12-08 | Requests never wait on upstream sources | The main speed and reliability advantage over on-demand addons |
| 2026-12-08 | Container-first: build, test and run in Docker/Podman | User requirement; reproducible across machines |
| 2026-12-08 | Usable both as a direct Stremio addon and as an AIOStreams custom addon; Torrentio-style stream format; `debrid: none` mode | User wants to use Tordex inside AIOStreams; avoids doing debrid lookups twice and keeps quality/size/seeders parseable |
| 2026-12-08 | Optional Caddy reverse proxy (profile `proxy`) | Stremio needs HTTPS for addons that aren't on localhost |
| 2026-12-08 | Go 1.27, Postgres 17, distroless static-debian13 | Newest stable images at scaffold time. Postgres 17 rather than 18 because 18 changed the data volume path |
| 2026-12-08 | Lint = `gofmt -l` + `go vet` in the dev container; golangci-lint deferred | No extra image to pin; can be added in Phase 7 CI |
| 2026-12-08 | `matches` uses `UNIQUE NULLS NOT DISTINCT` instead of a primary key | Movies have NULL season/episode, which a primary key can't hold; sentinel values like 0 would clash with season 0 (specials) |
| 2026-12-08 | Job queue: leases + attempt fencing + `dedupe_key`; migrations run automatically at `serve` startup (retrying for 60 s while Postgres comes up) | Crash-safe without a separate broker; one search job per title on repeated misses; no separate migrate container needed |
| 2026-12-08 | Parser: own Go port of PTT ideas (no dependency); weak/strong tokens; corpus checks partial expectations | Title words like "Web", "Cam", "French" must not be read as tags; partial expectations let the corpus grow to 500+ without spelling out every field |
| 2026-12-08 | Kitsu mapping from the anime-kitsu Stremio addon, cached in a new `kitsu_titles` table; Cinemeta lookups with unknown kind try series before movie | The addon carries Kitsu → IMDb season/episode per episode (what Torrentio relies on). Cinemeta's movie endpoint returns wrong titles for series ids |
| 2026-12-08 | Matching: Levenshtein similarity on normalized names + aliases, year factor, IMDb hint raises the base; unhinted torrents use Cinemeta search (top 3 by name/year) | Simple, explainable scores; the hint from Torznab/DMM is trusted but not blindly (junk and remakes still fall below the threshold) |
| 2026-12-08 | Stream query picks top-N matches in a CTE before joining; season/episode conditions built per case (no `IS NOT DISTINCT FROM`) | Measured: joining first made popular titles 16–25 ms; now p95 5–7 ms with 100k torrents |
| 2026-12-08 | Torznab: query each Prowlarr indexer separately (not the aggregate endpoint), one search per movie or series season | Per-indexer timeout/breaker/rate limit isolates broken sites; a season search also returns packs, so episodes don't need their own searches |
| 2026-12-08 | `searches` table drives re-search: 24 h TTL, 6 h when the last search matched nothing | Keeps upstream load bounded while letting new releases and empty titles recover |
| 2026-12-08 | Popularity = request counts per title per day, counted in memory and flushed each minute; refresh keeps the top 200 under 12 h old, staggered via `run_at`; a duplicate enqueue pulls an unstarted job forward | No DB write on the hot path; no job priorities needed, since user searches run now and refreshes later |
| 2026-12-08 | DMM: no IMDb hints (checked against DMM source: entries are filename/hash/bytes only). Bulk sources only store torrents; an hourly `match-pending` job runs the reparse loop over unparsed torrents | Imports stay fast and resumable; one matching backlog serves DMM now and DHT later |
| 2026-12-08 | Cinemeta title searches cached in Postgres for 7 days (`title_searches`, empty results included); all metadata calls spaced to ≤ 10/s | Unhinted matching at bulk volume would otherwise search once per torrent and flood a free public service |
| 2026-12-08 | BEP 9 file lists fetched only for season packs (season without episode), requested seasons first; metadata-only client (no storage, no DHT announce, no upload) | Packs are the only matches unusable without files; fetching every DMM torrent would be millions of swarm lookups for no gain |
| 2026-12-08 | Local title matching: parse every torrent offline; on a title search, find its torrents by trigram similarity on `parsed.title_norm` and score them against that title only. Searches always run (local first, then Torznab if configured); per-torrent Cinemeta matching stays as a slow background pass | Measured about 95 torrents/min with per-torrent Cinemeta matching against 568k+ DMM torrents. Local matching handles a title's hundreds of torrents in one job with one cached metadata fetch (user decision) |
| 2026-12-08 | One DHT node per process (shared with the metadata fetcher) instead of K node IDs; `TORDEX_DHT_NODES` replaced by `TORDEX_DHT_QUERY_RATE` | BEP 51 sampling gets coverage by walking the network; K nodes would need K sockets and ports for no sampling benefit |
| 2026-12-08 | DHT/peer ports are not published in compose | Measured with rootless Podman (netavark + rootlessport): a published UDP port gives 0 routing-table nodes, because replies arrive with the proxy's source address. Unpublished (outbound through NAT): 114 nodes and 7.6k samples in 45 s. Inbound connections aren't needed for sampling or metadata fetching |
| 2026-12-08 | Debrid clients use tri-state cache answers and path/size-aware file selection; credentials are client-local and redacted | RD and AllDebrid have no non-mutating cache probe, so `unknown` must not become `not cached`. Provider file IDs and padding-aware Stremio indexes are not interchangeable. TorBox permalinks embed API keys, so Resolve must exchange them server-side |
| 2026-12-09 | Debrid cache checks run in the API process, triggered by stream requests, instead of in a scheduled job | API keys exist only in users' addon URLs. A scheduled job would have to store them in the database or job queue, which AGENTS.md rules out. Checks are asynchronous, so the stream handler still never waits on a provider |
| 2026-12-09 | Debrid streams are play URLs named `[XX⚡] Tordex` (cached) or `[XX] Tordex`. Cached streams are sorted first within the top 3×Max | Torrentio-style tags that AIOStreams parses. Looking 3×Max deep lets cached releases move up without changing the rank order otherwise |
| 2026-12-09 | Optional FlareSolverr container (profile `torznab`) as Prowlarr's indexer proxy | Public indexers fail in Prowlarr behind Cloudflare, and the user's only indexer is private, which is no use as a source (no infohash, private torrents). FlareSolverr is Prowlarr's supported mechanism, so Tordex itself still has no scrapers (user decision) |
| 2026-12-09 | A title's first request waits (up to `TORDEX_WAIT_FOR_MISS_MS`, max 5 s) only for its local matches, not for Torznab. Search and kitsu jobs get their own runner slots | Users saw empty results on first requests: searches took 4–14 s and queued behind batch jobs. Local matching is now about 1 s, so first requests return full results in about 1.2 s and Torznab results arrive on the next request |
| 2026-12-09 | `TORDEX_DEBRID_ALLOW_KEY_LINKS` (default false) lets play redirects carry the debrid key; 429s pause one account's resolves | TorBox's requestdl links always contain the API key (its docs say so), so with the default refusal no TorBox stream can play. The user's only client is Blockbustr, which fetches play links server-side and never passes them to players, so the user turned it on. Stremio apps would see the key, hence off by default. Blockbustr tested several versions per play and each added a torrent, which hit TorBox's 60 uncached adds per hour |
| 2026-12-09 | Streams not known to be cached are tagged `[XX download]` when the provider has a cache check | Clients such as Blockbustr treat untagged debrid links as cached and test-open them, which adds uncached torrents to the user's account (17 were queued from one play). `download` is Torrentio's convention, so clients already read it |
