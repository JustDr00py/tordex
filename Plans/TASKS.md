# TASKS.md: Tordex progress tracker

How to use: work top to bottom within the current phase. `[ ]` todo · `[~]` in progress · `[x]` done · `[!]` blocked (say why). At the end of every session, update the checkboxes **and** add an entry to the Session log at the bottom (see `AGENTS.md`).

**Current phase:** 7 (hardening and ops). Everything except the AIOStreams compatibility test is done. That test needs a running AIOStreams configured through its web UI. Next: coverage (see the 2026-12-09 comparison).

---

## Phase 0: Scaffolding and containers
- [x] `go.mod` (module `github.com/tordex/tordex`, Go 1.27), `cmd/tordex/main.go` with subcommands `serve`, `migrate` (stub until Phase 1), `healthcheck`, `version`
- [x] `Dockerfile`: multi-stage, `CGO_ENABLED=0`, distroless nonroot final image (15.4 MB)
- [x] `docker-compose.yml`: `postgres`, `tordex`, `dev` (profile), `prowlarr` (profile `torznab`; not started yet)
- [x] `.env.example`, `.dockerignore`, `.gitignore`
- [x] `Makefile`: `build`, `up`, `down`, `logs`, `ps`, `tidy`, `fmt`, `lint`, `test`, `test-integration`, `ci` (all run through containers)
- [x] `internal/config`: read env vars and check them, with unit tests (secrets redacted from logs)
- [x] `internal/obs`: slog JSON logger, `/healthz`, `/readyz` (DB ping), `/metrics` (+ `tordex_build_info`)
- [~] Check build/up/test on Docker **and** Podman. Podman is fully checked; Docker isn't installed on the dev host and still needs checking (CI in Phase 7 can cover it).
- [x] Short `README.md` with quick start; `git init` + first commit on `main` (472394d)

## Phase 1: Storage and core domain
- [x] `internal/store`: pgx pool, embedded goose migrations (schema from TDD §5); `serve` migrates at startup, `/readyz` checks migrations, `tordex migrate` works
- [x] Job queue on Postgres (`SKIP LOCKED`), worker pool, retry/backoff, integration tests (`internal/jobs`; not started by `serve` yet because no job kinds exist; wire it in with the first handler, Phase 2/3)
- [x] `internal/parse`: release-name parser (title/year/S-E/packs/resolution/quality/codec/HDR/audio/lang/group/anime, plus daily-show air dates); ~39 µs/name
- [~] Parser test corpus `internal/parse/testdata/names.jsonl` (≥ 500 real release names). Harness done; 134 hand-written cases in common real-world naming styles. Still needs real names from a DMM hashlist or Prowlarr dump (Phase 3), then fix what they expose
- [x] `internal/meta`: Cinemeta client + DB cache; optional TMDB; Kitsu mapping (via the anime-kitsu addon; new `kitsu_titles` table, migration 00002)
- [x] `internal/match`: torrent/file → imdb/season/episode with confidence score; tests for season packs and multi-episode files
- [x] `tordex reparse` command (rerun the parser and matcher when their versions change); flags `-all`, `-batch`, `-concurrency`

## Phase 2: Stremio addon (serving)
- [x] `/manifest.json`, `/{cfg}/manifest.json`, CORS (incl. OPTIONS preflight)
- [x] Config encode/decode (base64url JSON, short keys, strict decoding), plus a minimal config page that produces the install URL (`/configure`, `/{cfg}/configure` prefilled; built client-side, no external assets, strict CSP)
- [x] `/{cfg}/stream/{movie|series}/{id}.json` reading from the DB only, with an in-process cache (10 min, empty answers 1 min; `kitsu:` ids mapped from cached `kitsu_titles` only)
- [x] `internal/rank`: sorting, filtering, duplicate removal (stream titles are built in `addon.BuildStreams`)
- [x] Enqueue a search job on a miss or stale results; optional `TORDEX_WAIT_FOR_MISS_MS`. A `searches` table records each search; a title is searched again after 24 h, or 6 h if the last search matched nothing. On a title's first-ever request the handler can wait up to `WAIT_FOR_MISS` for the job (polls `jobs.Pending`). Enabled when `TORDEX_PROWLARR_URL` is set
- [x] Stream object format per TDD §3.3 (Torrentio-style `name`/`description`, `behaviorHints.filename`, `videoSize`, `bingeGroup`, tracker `sources`) + golden-file tests (`internal/addon/testdata/streams.golden.json`, `go test ./internal/addon -update`)
- [x] Manifest: `idPrefixes` `tt`/`kitsu`, `configurable: true` (`configurationRequired` when a password is set)
- [x] Config option `debrid: none` → plain infoHash streams (default when used behind AIOStreams). Other providers are accepted in the config but return P2P streams until the Phase 6 play endpoint
- [x] Redact the config part of URLs from access logs (`addon.Middleware`, `RedactPath`)
- [x] Benchmark: p95 < 50 ms with 100k fixture torrents. Measured p95 5.2 ms sequential and 7.3 ms at concurrency 8, response cache off (`TORDEX_BENCH=1 make test-integration`, `internal/addon/bench_integration_test.go`)

## Phase 3: Ingest v1 (Torznab + DMM)
- [x] `internal/ingest/torznab`: Prowlarr search by imdbid + season (one search per season also finds packs and episodes), parse results, upsert, match with the IMDb id as hint
- [x] Circuit breaker, timeout and rate limit per indexer; record health in `source_state`
- [x] Background job that refreshes popular titles: requests are counted per title (cache hits included) in memory and flushed every minute to `title_requests`. Every hour the 200 titles most requested in 7 days get a re-search if theirs is older than 12 h, staggered across the hour
- [x] `internal/ingest/dmm`: hashlist importer (every 6 h + `tordex import dmm`), progress per page in `dmm_lists`, health in `source_state`; matching via the `match-pending` backlog job, with a Cinemeta search cache
- [x] Fetch the file list for torrents without one (BEP 9 via anacrolix/torrent), shared with the DHT phase. `internal/metafetch` is metadata only; the `fetch-files` job runs every 15 min over season packs (requested seasons first), retrying failures with backoff (6 h × 2ⁿ, 5 tries)

## Phase 4: Seed refresh
- [x] `internal/trackerscrape`: BEP 15 connect/scrape packets, batches of 70, unit tests on packet encoding; fake UDP tracker tests (lost packet, stray packet, partial answers, error action); max seeders across trackers
- [x] Scheduler that refreshes seeds for recently requested torrents first: `scrape-seeds` every 30 min, up to 20k torrents. Torrents of titles requested in 7 days refresh after 6 h, other matched torrents after 7 days, never-scraped first. Tracker health goes to `source_state`

## Phase 5: DHT crawler
- [x] `internal/ingest/dht`: anacrolix/dht node (shared with metafetch), BEP 51 sampler that respects `interval`, frontier of 20k nodes, rate limit `TORDEX_DHT_QUERY_RATE`
- [x] Metadata fetch queue (concurrency + timeout limits): 10k queue (overflow counted), `TORDEX_DHT_METADATA_CONCURRENCY` workers, 15 s timeout
- [x] Junk filter (video size, file types, file count, name parses); also rejects tag-only names ("1080p", "S01E02")
- [x] Run the DHT crawler in its own container using `TORDEX_ROLES=dht` (`make up-dht`); check the published UDP port works with Podman. **It doesn't** with rootless Podman, so DHT ports are no longer published (see TDD decision log)
- [x] DHT metrics (samples/s, metadata success %, kept %): `tordex_dht_*` on the crawler's `/metrics` (127.0.0.1:7001)

- [x] Cache title searches (normalized title + year + kind → hits) before running unhinted matching at DHT volume: a live check took ~1.7 s per unhinted torrent. Done via `title_searches` and local title matching

## Phase 6: Debrid
- [x] `internal/debrid` interface; Real-Debrid, TorBox, AllDebrid implementations
- [x] Background batched cache checks → `debrid_cache` with TTLs. These are started by stream requests in the API process, because keys exist only in users' URLs. Only TorBox has a cache probe.
- [x] `/{cfg}/play/{hash}/{idx}` resolve + 302 redirect; per-key short cache (15 min, concurrent requests share one resolve)
- [x] Mark cached streams in results and sort them first (`[TB⚡] Tordex`, considering the top 3×Max)

## Phase 7: Hardening and ops
- [x] Prometheus metrics finished (TDD §10); example Grafana dashboard JSON (`deploy/grafana/tordex-dashboard.json`, `deploy/prometheus.yml`)
- [x] Read-only root filesystem, resource limits, restart policies in compose (plus `cap_drop: ALL`, `pids_limit` and Postgres `shm_size`; limits can be set in `.env`)
- [x] Optional `caddy` service (compose profile `proxy`) with automatic HTTPS; document a Cloudflare Tunnel alternative. Tested on 8443 with an internal cert: proxies, `/metrics` returns 404, no access log
- [x] Example compose snippet putting a self-hosted AIOStreams on the same network as Tordex (`deploy/aiostreams.compose.yml`; env vars checked against the AIOStreams docs)
- [ ] AIOStreams compatibility test: add Tordex as a custom addon and check resolution, size and seeders are parsed and results return within its timeout
- [x] Multi-arch image build (amd64/arm64) via buildx: `make image-multiarch` (buildx, or `podman build --manifest`). The build stage cross-compiles, so no QEMU is needed. Checked locally: the manifest has both arches, and the arm64 image holds a static aarch64 binary
- [x] Comparison script: Tordex vs Torrentio on 50 IMDb IDs (latency, stream count): `scripts/compare.py`, which also reports infohash overlap
- [x] GitHub Actions CI running `make ci` in the dev container (`.github/workflows/ci.yml`: ci, integration and multiarch jobs). Not run yet: the repo has no GitHub remote

---

## Session log
Newest first. Format: `### YYYY-MM-DD: short title`, then Done / In progress / Next / Blockers.

### 2026-12-09: Uncached streams marked "download" (17 torrents queued in TorBox)
- **What happened:** one play in Blockbustr queued 17 torrents in the user's TorBox account.
  - **Cause:** Blockbustr counts any stream with a URL as cached unless it is tagged `[TB download]` (Torrentio's convention). It tests every stream it thinks is cached, and Tordex tagged uncached streams `[TB]`. So each test opened a play link and added an uncached torrent, which TorBox queued, since the account's active slots were full. Several were added twice.
- **Done:**
  - **Tags:** for providers with a cache check (TorBox, Offcloud), streams not known to be cached (a miss, or a check still running) are tagged `[TB download]`. Providers without a check keep `[RD]`.
  - **Account full:** after a queued reply, `addon.Debrid` refuses that account's adds of torrents not known to be cached for 10 minutes (`debridFullPause`) without calling the provider. Known-cached ones still go through.
  - **File choice:** `selectFile` with file index -1 picks the largest video file, or the only video file when sizes are unknown. This fixes "file index required for 2 files".
  - **Blockbustr:** its cached Tordex stream lists were cleared again.
- **Tests:** stream tags; the pause (one provider call for three plays; other accounts unaffected); largest-video choice, including the no-sizes cases.

### 2026-12-09: Release script
- **Done:** `scripts/release.sh`.
  - **Checks:** must be on main, clean, and in step with origin.
  - **Steps:** works out the next version from the last `vX.Y.Z` tag; runs `make lint test`; builds a multi-arch image (buildx or a podman manifest); pushes `ghcr.io/justdr00py/tordex:<version>` and `:latest`; then makes an annotated tag with the commit list and pushes it. The image goes first, so a tag never points at a missing image.
  - **Options:** `--dry-run` (build only) and `--skip-tests`.
- **Compose:** the image name is now `${TORDEX_IMAGE:-localhost/tordex}`, so a server can pull a release instead of building.

### 2026-12-09: Cloudflare Tunnel profile
- **Done:** a `cloudflared` service under compose profile `tunnel`. It takes its token from `CLOUDFLARE_TUNNEL_TOKEN` and runs read-only with all capabilities dropped. The README's HTTPS section now gives steps; `.env.example` has the token (commented out).
- **Metrics:** `/metrics` now answers 404 to requests that came through a proxy (`Cf-Connecting-IP`, `X-Forwarded-For`, `X-Real-IP`, `Forwarded`), so a tunnel straight to `tordex:7000` doesn't make metrics public. Caddy already blocked them. Checked live: 200 when called directly, 404 with a proxy header.
- **Compose:** the token uses `:-`, not `:?`. podman-compose checks `:?` even when the profile is off, which broke every other command.

### 2026-12-09: TorBox playback fixes (Blockbustr report)
- **What failed:** play links failed with TorBox, in four ways.
  - **Already in the account:** TorBox answered "Download already queued" (400 `DIFF_ISSUE`) for torrents added by earlier attempts.
  - **Queued:** a `queued_id` reply was read as "missing torrent id".
  - **Key in the link:** TorBox links contain the API key, so Tordex refused them.
  - **Rate limit:** 429s from TorBox's limit of 60 uncached adds per hour, hit because Blockbustr tests several versions per play and each test added a torrent.
- **Done:**
  - Read TorBox's error envelope from 4xx bodies too. On `DIFF_ISSUE` "already", find the torrent in `mylist` by hash and continue. A `queued_id` reply, or a torrent that isn't listed, gives `debrid.ErrQueued` (play answers 503).
  - **Backoff:** after a 429, `addon.Debrid` stops sending that account's resolves until `Retry-After` (default 1 min, max 1 h) has passed, and play answers 503 with `Retry-After`. A wait of 10 s or less is waited out and retried once. Accounts are keyed by a hash of provider and key.
  - **New setting:** `TORDEX_DEBRID_ALLOW_KEY_LINKS` (default false; the user set true, since Blockbustr never passes links on). It is passed as `debrid.Options.AllowKeyInLink`.
- **Tests:** TorBox reuse of an existing torrent, both queued forms, key links refused by default and allowed with the option; addon backoff (long wait blocks the account, not other accounts; short wait is retried once).

### 2026-12-09: Offcloud debrid support
- **Done:** `internal/debrid` Offcloud client.
  - **Cache check:** `POST /cache`, so streams get `[OC⚡]` and background checks like TorBox.
  - **Resolve:** add the magnet, poll its status, list the files. A single-file request falls back to its own `url`.
  - **Auth:** the key is sent as `?key=` through a new `apiClient.keyParam`, and the in-body error forms are handled.
  - **Matcher change:** `selectFile` no longer rejects a provider file of unknown size (0); Offcloud gives links only.
  - **Addon:** `offcloud` added to the config, the configure page, the `OC` tag and `probesCache`.
- **Tests:** offline `httptest`: cache batches and duplicates, errors staying unknown, key redaction, multi- and single-file resolve, error status, and a key-bearing link refused. Coverage 81.1%.
- **Live (fake key):** Offcloud answered the cache check with HTTP 401 NOAUTH, which confirms the endpoint and the `?key=` auth. No real account has been used yet.
- **Docs:** the public Offcloud docs are behind a login now. The endpoints follow Blockbustr's live-checked client (see `Plans/debrid-api-notes.md`).

### 2026-12-09: First request for a title returns streams (Blockbustr report)
- **Problem:** in Blockbustr, searches showed no results. A title's first request found nothing stored, queued a search and answered empty. `TORDEX_WAIT_FOR_MISS_MS` was 0, and even its 2 s cap was shorter than a search: candidate query 3.6 s, then about 2,700 round trips. Searches also queued behind long background jobs, because all 4 runner slots were shared.
- **Fixes:**
  - **Candidate query:** `TitleCandidates` sets `pg_trgm.similarity_threshold` to `minSim` (`SET LOCAL`), so the index returns far fewer rows to recheck. "The shining": 3.6 s → 1.1 s, same 589 rows.
  - **Candidate loading:** `MatchTitle` loads candidates with `GetTorrents`, two queries instead of two per candidate.
  - **Postgres memory:** `shared_buffers` 512MB, `effective_cache_size` 1GB, `work_mem` 16MB (configurable).
  - **Runners:** split in two. Interactive (`search`, `kitsu`) has 4 slots, background has 3, so batch jobs can't block a user's search.
  - **Wait:** returns as soon as the local matches are stored (at least 5 streams and no longer growing), without waiting for Torznab. It also applies when a title's first request finds fewer than 5 streams. The cap is now 5 s (AIOStreams' default timeout is 7 s). The user's `.env` is set to 5000, and `.env.example` to 3000.
  - **Logs:** "search done" now includes `local_ms` and `total_ms`.
- **Live:** three titles never requested before, at the same time: 50 streams each in 1.0–1.2 s. Local matching took 0.8–1.0 s; the full search took 2.8–7.4 s.

### 2026-12-09: Torznab text-search fallback; private indexer finding
- **Done:** an indexer that can't search by IMDb id but supports `q` is now searched by text: the title plus `season` for series, "Title Year" for films. Titles come from cached metadata. Results are still matched against the IMDb id, so other titles are rejected. Test: `TestTextSearchFallback`.
- **Finding:** the user's only Prowlarr indexer is TorrentLeech, which is private. It can search films by IMDb id, but TV only by text, which is why series searches said "no usable indexers". More importantly, its results carry no infohash or magnet, only a `.torrent` link, so Tordex skips them. Even with the hash, private torrents can't be streamed over public P2P or found cached on debrid. **Private trackers are no use as a Tordex source.**
- **Public indexers** fail in Prowlarr with Cloudflare errors (1337x). The usual fix is FlareSolverr as a Prowlarr indexer proxy. I didn't add it: the permission check blocked setting it up and testing it against 1337x. That's the user's decision.
- **Then:** at the user's request, added an optional `flaresolverr` service (profile `torznab`) and a README section on Torznab and Cloudflare. It starts and Prowlarr reaches it at `http://flaresolverr:8191`. The proxy is configured in Prowlarr by the user.
- **Then:**
  - **The breaker cause:** the user removed TorrentLeech from Prowlarr while Tordex still had it in its cached indexer list (1 h). Prowlarr answered 404 "does not exist" until the breaker opened, and the searches retried for nothing.
  - **Fixes:** a 404 from an indexer's `/api` now clears the cached list, so the next search reloads it (`ErrIndexerGone`). "Every indexer failed" (`ErrAllFailed`) is now a warning like `ErrNoIndexers`: local results stand and the job isn't retried, since each indexer has its own breaker.
  - **New indexers:** the user added Knaben, Nyaa.si, The Pirate Bay and YTS (public, no Cloudflare). All 4 are usable. Live results: Inception 113 results, 109 matched, 57 new; Game of Thrones S1 156 results, 150 matched, 75 new.
- **Next:** the AIOStreams compatibility test; coverage.

### 2026-12-09: Phase 7 multi-arch, CI, comparison with Torrentio
- **Done:**
  - `make image-multiarch`: the build stage cross-compiles, so no QEMU is needed. I checked that the manifest has amd64 and arm64 and that the arm64 binary is aarch64.
  - `.github/workflows/ci.yml` with three jobs: `make ci`, integration tests and the multi-arch build. Not run yet, because the repo has no GitHub remote.
  - `scripts/compare.py` (standard library only).
- **Comparison, 50 titles (35 films, 15 episodes)**, after each title's first-request search had run:

  | | Tordex | Torrentio |
  |---|---|---|
  | Latency, median | 11 ms (3 ms repeat) | 129 ms |
  | Latency, p95 | 21 ms | 320 ms |
  | Streams per title, median | 134 | 425 |
  | Titles with no streams | 0 | 0 |

  Tordex also returned a median of 18% of Torrentio's torrents (by infohash). Before the searches had run, Tordex returned a median of 2 streams and 14 titles had none: the first request for a title only queues its local match.
- **Coverage gap:** this is now the main weakness. Sources so far are DMM (750k torrents), DHT (a few hundred per hour) and one Torznab indexer that isn't usable at the moment ("no usable Prowlarr indexers"). Ideas:
  - more Prowlarr public indexers;
  - pre-matching popular titles before anyone asks (the popular refresh only covers titles that were already requested);
  - checking match recall on titles with low overlap (Friends S1E1 2%, Se7en 2%, Game of Thrones S1E1 3%).
- **Not done:** the AIOStreams compatibility test, which needs AIOStreams' configuration UI (a browser).

### 2026-12-09: Phase 7 metrics
- **Done:**
  - `tordex_http_request_duration_seconds{route,code}`. The label is the route pattern, never the path, because paths carry configs.
  - `tordex_stream_cache_total{result}`.
  - `tordex_debrid_checks_total` and `tordex_debrid_resolves_total`.
  - Scrape-time gauges (`obs.FuncCollector`, 2 s timeout, read failures counted in `tordex_scrape_errors_total`): `tordex_jobs{kind,state}`, `tordex_source_healthy`, `tordex_source_failures`, `tordex_source_last_ok_timestamp_seconds`, `tordex_torrents_estimate` and `tordex_matches_estimate` (from `pg_class` instead of `count(*)`), and `tordex_torznab_breaker_open{indexer}` (a lock-free copy, since the indexer lock is held for a whole request).
  - A Grafana dashboard with 18 panels and an example Prometheus config.
- **Fixes found through the new metrics:**
  - Search jobs failed and retried when Prowlarr had no usable indexer, even though local matching had already succeeded. They now warn and finish.
  - One DMM list timing out stopped the whole import, so progress could stall at that list. A failed list is now skipped and retried next run; the run stops only after 5 failures in a row (`Stats.Failed`).
- **Noticed:** the running main container's `.env` includes the `dht` role, so it crawls as well as `tordex-dht`. Remove `dht` from `TORDEX_ROLES` in `.env` to run a single crawler.
- **Then:** compose hardening.
  - Memory/CPU limits: Tordex 1 GB / 2 CPUs, the DHT crawler likewise, Postgres 2 GB / 2 CPUs with 256 MB shm.
  - `pids_limit` 512 and `cap_drop: ALL` on both Tordex containers.
  - All of it is confirmed applied with `podman inspect`. Under crawl load, with a full queue, the DHT container used 34 MB.
- **Then:** Caddy and AIOStreams.
  - The `caddy` service (profile `proxy`) uses `deploy/Caddyfile`. It keeps no access log, returns 404 for `/metrics`, drops all capabilities except `NET_BIND_SERVICE`, and its ports can be set in `.env`.
  - The README now covers HTTPS (including rootless Podman ports and Cloudflare Tunnel), AIOStreams and monitoring.
  - `deploy/aiostreams.compose.yml` needs only `BASE_URL` and `SECRET_KEY`, per the AIOStreams docs.
- **Next:** the AIOStreams compatibility test.

### 2026-12-09: Phase 6 debrid cache checks and play route
- **Done:**
  - `store.DebridCacheStates`, `PutDebridCache` and `PruneDebridCache` use the existing `debrid_cache` table (24 h for hits, 6 h for misses), so no migration was needed. Unknown answers are never stored.
  - `addon.Debrid`:
    - **Cache checks:** when a stream request uses a debrid config, hashes without a fresh answer are checked in the background with that user's key. Each check covers up to 100 hashes; at most 4 run at once; a hash isn't re-checked for 10 min. The key is held in memory only, never in the database, job queue or logs. While a check runs, the response is cached for 30 s instead of 10 min. Real-Debrid and AllDebrid have no probe, so they are never checked.
    - **Play route:** `/{cfg}/play/{hash}/{idx}` resolves with the stored file path and size (for idx -1, the largest video file), caches the link for 15 min per key and file (keyed by a hash of key and file), and shares one resolve between concurrent requests. At most 16 resolves run at once. A resolve isn't cancelled when its request goes away. Each success marks the torrent as cached. Failures return 502.
    - **Streams:** with a debrid config, streams become play URLs with no infoHash or sources. Their names carry `[TB⚡]` when cached and `[TB]` otherwise (RD/AD likewise). Cached streams are sorted first among the top 3×Max, and the list is then cut to Max.
  - Role `debrid` turns on background checks and a daily prune in the API process.
- **Tests:** `TestDebridStreamsAndPlay` (integration, fake provider) covers:
  - marking, ordering and response TTLs;
  - a stored hit, a stored miss, and an unknown that is never stored;
  - TTL expiry;
  - RD making no checks;
  - the P2P config staying unchanged;
  - shared and cached resolves;
  - links kept per key;
  - the file path and size sent;
  - 502, 400 and 404 errors.

  A live check with a fake RD key returned play URLs and kept the key out of the logs.
- **Not verified:** real accounts. No provider keys were used.
- **Next:** Phase 7.

### 2026-12-08: Phase 6 Step 1 debrid clients
- **Done:** `internal/debrid.Client` with per-user Real-Debrid, TorBox and AllDebrid implementations. `CheckCached` is tri-state: RD/AD make no mutating probe and return unknown; TorBox deduplicates and batches 100 hashes, preserving unknown on failed or unrecognized answers. `Resolve` implements each provider's add/select/poll/unlock flow, maps stored path/size to remote file IDs, polls with cancellation and deadlines, validates HTTPS download URLs, rejects reflected keys, and redacts credentials while preserving error causes. API redirects and cookie jars are disabled. TDD §3.2 and its decision log now record these contracts.
- **Tests:** offline `httptest` servers exercise the real HTTP requests for all three complete resolve flows, cache batching and failures, nested AllDebrid files, delayed links, numeric/boolean RD selected flags, TorBox readiness, file ambiguity/padding safety, polling cancellation, error types and key redaction. RED: `go test ./internal/debrid` failed on the initially missing API; a second RED covered the review regressions. GREEN: `go test ./internal/debrid`; coverage 80.7%. `make ci` (gofmt, go vet, all unit tests, distroless image build) passes on Podman.
- **User journeys covered:** a caller can probe cache state without adding RD/AD torrents; a user can resolve the intended file in a movie or pack; one user's key is not shared, returned in a URL, or exposed in sanitized errors.
- **Not verified live:** no provider credentials were used. Provider payloads come from official API docs and sanitized observed examples; live account behavior remains to be checked when keys are available.
- **Next:** Phase 6 Step 2: migration 00011 for `debrid_cache`, store queries, and background TorBox batch checks with 24 h hit / 6 h miss TTLs. Unknown/failed probes must leave prior values unchanged.
- **Blockers:** none.

### 2026-12-08: Phase 5 DHT crawler
- **Done:**
  - `internal/ingest/dht`. The crawler samples with BEP 51 through `dht.Server.Query("sample_infohashes")` at a configurable rate, respecting each node's `interval` and growing a 20k-node frontier from the returned nodes. Hashes go through an in-memory seen set (two generations of 500k) and a check against the database, then into a bounded queue feeding metadata workers. `Keep` is the junk filter. Kept torrents are stored with source `dht`, and `parse-pending` is scheduled so that local title matching finds them.
  - `metafetch` returns name + files and exposes its IPv4 DHT server; the crawler shares the process's single torrent client and DHT node.
  - Metrics `tordex_dht_*`: queries by result, samples, known, queue dropped, metadata by result, rejected by reason, kept, frontier, routing table, queue length.
  - Compose service `tordex-dht` (profile `dht`, `make up-dht`), with metrics on 127.0.0.1:7001. Both containers declare `tmpfs: /tmp` because Docker doesn't add one for read-only containers the way Podman does.
- **Podman finding:** a published UDP port breaks the DHT under rootless Podman. I measured 0 routing-table nodes with the port published, against 114 nodes and 7,627 samples in 45 s without it, so DHT ports are no longer published. This also affected the main container's file-list fetcher, which until now only found peers through trackers.
- **Live, 5 min (default limits):** 49,895 samples from 2,524 BEP 51 answers. 2,747 hashes were already in the database. Metadata fetches succeeded about 5% of the time (60 of 1,253), and the filter kept 40 of those 60, about 480 torrents/h. The queue stayed full: 33,838 new hashes were dropped while metadata workers were the bottleneck.
- **Known gaps:** adult torrents pass the video filter (they rarely match a title, but they take up space), so a keyword filter could follow. Metadata success is low because many sampled swarms are dead or unreachable from behind NAT.
- **Next:** Phase 6, debrid.

### 2026-12-08: Local title matching (fix for slow DMM matching)
- **Decision (user):** match locally instead of one Cinemeta search per torrent.
- **Done:**
  - Migration 00010 adds `pg_trgm`, `parsed.title_norm` (`match.Normalize` of the parsed title), a GIN trigram index and a btree index.
  - The `parse-pending` job (hourly, and after imports that add torrents) parses unparsed torrents offline in batches of 2,000 with pipelined inserts.
  - `match.MatchTitle(imdbID)` loads the title (cached) and finds torrents whose `title_norm` equals, or trigram-resembles (≥ 0.45), any name or alias, with and without spaces. Only torrents not yet matched by the current matcher version are considered. Each is scored against that one title with the existing matcher. Matches are saved and marked; the rest stay in the background backlog.
  - The `search` job now always runs `MatchTitle`, then Torznab if configured. So miss handling, freshness, `WAIT_FOR_MISS` and the popular refresh work without Prowlarr (`SearchEnabled` is always true).
  - The background `match-pending` pass drops to concurrency 1.
- **Live (dev stack, real DMM data):** the offline parse handled 748,925 torrents in about 3 min. First requests gave local matches of 211/271 candidates for *Dune: Part Two*, 701/839 for *The Office* (US) and 104/152 for *The Shawshank Redemption*. Samples were correct, and *Dune* 1984 and 2021 and *Dune: Part One* were correctly rejected. After the empty-answer cache expired the streams came back in 3–18 ms, with 50 streams each for the films.
- **Known gaps:**
  - "The Office PL S02E01" matched the US *Office*. The rule that lets "Name + country" match the base name also accepts other countries' remakes.
  - Foreign-language titles ("Dune Parte Due") only match when an alias covers them (TMDB key).
  - "Part 2" against "Part Two" isn't similar enough.
  - Episodes in season packs appear once the file-list fetcher reaches them.
- **Next:** Phase 5, DHT crawler. Its torrents go through `parse-pending` and local matching too.

### 2026-12-08: Phase 4 tracker scrape
- **Done:**
  - `internal/trackerscrape`: a BEP 15 codec and a per-tracker client. It reuses the connection id for 50 s, retries lost packets, skips stray packets with the wrong transaction id, and continues when a tracker answers for fewer hashes than asked. Tracker error replies are surfaced. `ScrapeAll` queries every tracker in parallel and keeps the highest counts; a hash nobody answered for isn't updated.
  - `Refresher` runs as the `scrape-seeds` job, every 30 min in the `seeds` role. Each run covers up to 20k torrents: those of titles requested in the last 7 days once their counts are 6 h old, then other matched torrents after 7 days, never-scraped first. Counts are written in batches, and per-tracker health goes to `source_state`. Migration 00009 adds an index on `seeds_at`.
  - Role fix: the job runner now also starts for `seeds`, and a process without `ingest` runs only the seed job.
  - Removed `tracker.openbittorrent.com` from the default trackers: it's dead (timed out live) and would add a timeout to every batch.
- **Live check:** Sintel scraped from the 5 live default trackers gave 307 seeders and 103 leechers. In the dev stack the first refresh had nothing due, because almost nothing is matched yet.
- **Open issue (needs a decision):** the match backlog runs at about **95 torrents/min**, while DMM has already stored 568k torrents (820 of about 16k lists). Each unhinted torrent needs a Cinemeta search plus up to 3 metadata fetches, all under the 10 req/s cap, and DMM titles are too diverse for the cache to help much early on. At this rate the backlog would take months. Options are in the session summary.
- **Blockers:** the matching throughput decision. Resolved: see the local title matching entry.

### 2026-12-08: Phase 3 BEP 9 file lists
- **Done:**
  - `internal/metafetch` wraps anacrolix/torrent v1.64 as a metadata-only client. Torrents are added with data download and upload disallowed and storage never opened, and the storage backend refuses every read and write. DHT announces, seeding, upload, UPnP, WebTorrent and webseeds are off. Each torrent is dropped once its info arrives or after 45 s.
  - `Files()` converts the info dictionary. Indexes count every file, padding included, as Stremio's `fileIdx` does; padding files themselves aren't stored. Multi-file paths start with the torrent name, and path parts can't contain `/` or be `..`.
  - The `fetch-files` job runs every 15 min and takes 100 torrents at 16 at a time. It handles only season packs, meaning matches with a season and no episode: those are invisible to episode requests until their files are known, while movies play without a file list. Seasons requested in the last 7 days go first, then by seeders. After a fetch the torrent is re-matched, so its episodes get rows. Failures go to `file_fetches` and retry after 6 h × 2ⁿ, giving up after 5 tries.
  - Config `TORDEX_FILE_FETCH` (default true). The client uses `TORDEX_DHT_PORT`, and compose now publishes it on TCP as well as UDP.
- **Tests:** an end-to-end BEP 9 test on loopback, with DHT off, where a local peer serves only the info and the test checks nothing was written. One gotcha: anacrolix ignores `AddTorrentOpts.InfoBytes`, so the test uses `SetInfoBytes`. Also `Files()` cases and the queue's priority, backoff and give-up logic.
- **Live check:** Sintel (open-licensed) fetched over the real DHT and trackers in 3.4 s with 11 files and an empty data directory. The static binary is 29 MB stripped with the new dependency. `make up` started with migrations 4–8, and the default DMM import began right away: 50 lists and 77k torrents in the first minute.
- **Next:** Phase 4, tracker scrape.
- **Blockers:** none.

### 2026-12-08: Phase 3 DMM hashlist import
- **Format, checked against real data and DMM's source** (`src/utils/hashlistSource.ts`, `src/pages/hashlist.tsx`, test fixtures). Pages are `<uuid>.html`, and the iframe fragment holds either lz-string text or `id=<uuid>`, in which case the data is in `lists/<uuid>.txt`. A list decodes to `{title, torrents:[{filename,hash,bytes}]}` or, in older lists, a bare array. There are no IMDb ids, which corrects an assumption in the TDD.
- **Done:**
  - Go port of lz-string `decompressFromEncodedURIComponent`. It's tested on two real lists, one in each form, and on every truncated prefix, where it must return an error, not panic.
  - `dmm.Importer`: one GitHub tree call, then raw downloads spaced 500 ms apart. It skips pages whose blob sha is already in `dmm_lists`. Torrents are upserted in batches of 5,000, adding source `dmm`. Undecodable pages are recorded as -1 and skipped until they change. Network errors stop the run without marking the page.
  - The `dmm-import` job runs every 6 h, and `tordex import dmm [-max N]` runs it by hand.
  - The `match-pending` job (hourly, and after any import that adds torrents) runs the reparse loop over unparsed torrents.
  - `meta.Search` results are cached for 7 days in `title_searches`. Metadata calls are spaced to at most 10/s.
- **Live check:** `import dmm -max 3` against real GitHub into a throwaway database read 3 lists, with 10,463 entries and 9,810 unique torrents; 16,136 lists remain.
- **Expect:** the first full import downloads about 1.6 GB over roughly 2–3 h, giving millions of torrents. Matching them is limited by the Cinemeta rate, one search per distinct title, so DMM streams show up over hours to a day. Not measured yet.
- **Next:** BEP 9 file lists (shared with the DHT phase).
- **Blockers:** none.

### 2026-12-08: Phase 3 popular-title refresh
- **Done:**
  - `addon.RequestCounter` counts stream requests per search key (`tt…` or `tt…:season`) in memory and flushes every minute with one upsert into `title_requests` (migration 00006). Cache hits are counted too: entries now carry their search key. At most 50k keys are held between flushes.
  - `addon.PopularRefresher` runs hourly in the ingest role when Prowlarr is configured. It re-queues searches for the 200 titles most requested in the last 7 days whose last search is over 12 h old, so popular titles never reach the 24 h stale point. Searches are spread across the hour through `run_at`. Request counts older than 8 days are pruned.
  - `jobs.Enqueue`: a duplicate enqueue now pulls a not-yet-started job's `run_at` forward, so a user's search never waits behind a staggered refresh. Jobs in retry backoff keep their delay.
  - Hardening: stream ids must be real IMDb ids (`tt` + 1–10 digits). Before this, `tt<anything>` was accepted and could be queued as a search.
- **Next:** DMM hashlist importer.
- **Blockers:** none.

### 2026-12-08: Phase 3 Torznab search
- **Done:** `internal/ingest/torznab`. It lists Prowlarr's enabled torrent indexers (cached 1 h) and reads each one's `t=caps`, then queries every indexer that supports IMDb search in parallel: `t=movie`, or `t=tvsearch&season=N`. Infohash comes from the `infohash` attr, else from a hex or base32 magnet link. Items that only have a `.torrent` link are skipped. Each indexer gets an 8 s timeout, at most one request per 2 s, and a breaker that opens for 10 min after 5 failures. Health goes to `source_state`; the API key is redacted from errors. `Ingest` upserts with source `torznab:prowlarr/<indexer>`, stores seeders and matches each result using the IMDb id as hint. The `search` job handler is wired into `serve` when `TORDEX_PROWLARR_URL` is set, which also turns on the addon's miss handling (stale refresh + `WAIT_FOR_MISS`, see Phase 2).
- **Checked against Prowlarr source:** both `/{id}/api` and `/api/v1/indexer/{id}/newznab` work; `imdbid` accepts the `tt` prefix; errors come back as a root `<error>` element. A test caught that the first version read those errors as "no results". The JSON format of the `protocol` enum isn't documented, so both `"torrent"` and `2` are accepted.
- **Not verified:** no live Prowlarr was available. Tests use a fake server built from Prowlarr's source.
- **Next:** popular-title refresh job, DMM hashlist importer, BEP 9 file lists.
- **Blockers:** none.

### 2026-12-08: Phase 2 latency benchmark
- **Done:** opt-in benchmark seeding 100k torrents with SQL (5,000 titles of movies + series episodes, plus a "hot" title with 2,000 matches). It drives real HTTP requests with the response cache off and logs p50/p95/p99 per request kind. Final: movie p95 2.9 ms, episode p95 1.5 ms, hot p95 6.6 ms; overall p95 5.2 ms (c=1) and 7.3 ms (c=8).
- **Found and fixed by measuring:** the hot title took 16–25 ms. EXPLAIN showed the planner hash-joining *all* torrents (parallel seq scan) before sorting and applying LIMIT. `StreamCandidates` now picks the top N from `matches` in a CTE and joins only those. Also: `IS NOT DISTINCT FROM $n` can't use the index, so season/episode conditions are now built per case (`seasonEpisodeCond`, also used by `MatchesFor`). Migration 00004 orders the lookup index like the query (it didn't fix the hot title by itself, but keeps the CTE's top-N cheap).
- **Next:** Phase 3. The Torznab search handler turns on `SearchEnabled`; add stale-result refresh and `WAIT_FOR_MISS`.
- **Blockers:** none.

### 2026-12-08: Phase 2 stream endpoint
- **Done:**
  - `store.StreamCandidates`: one query over matches + torrents + files + parsed; whole-season rows are excluded.
  - `internal/rank`: hides confidence < 0.5, CAM unless enabled, and resolutions outside the filter. Sorts preferred languages first (multi next), then quality (resolution bucket → source → log2 seeders → size), seeders or size, with deterministic ties.
  - `addon.BuildStreams` produces the TDD §3.3 format; golden file `internal/addon/testdata/streams.golden.json`.
  - TTL cache: a hit reports the TTL the entry was stored with.
  - `kitsu:ID[:EP]` is mapped from the DB; a missing mapping queues a deduplicated `kitsu` job.
  - `serve` starts `jobs.Runner` (role `ingest`) with the `kitsu` handler (`cmd/tordex/workers.go`). The addon wakes the runner on enqueue. Shutdown cancels and drains the workers on every path.
  - Checked live in the container: a kitsu:1:26 miss queued a job, the worker fetched the real mapping in under 3 s, the stream was served once the 60 s empty-answer cache ran out, and SIGTERM exited 0.
- **Next:** benchmark (p95 < 50 ms with 100k fixture torrents), then Phase 3 (the Torznab handler turns on `SearchEnabled`; add stale-result refresh and `WAIT_FOR_MISS`).
- **Blockers:** none.

### 2026-12-08: Phase 2 manifest, config, config page
- **Done:** `internal/addon`. `Config` (short JSON keys: d, k, r, cam, s, n, l, p) with `Encode`/`DecodeConfig` (base64url, at most 2 KB, unknown fields rejected, validated) and defaults (debrid none, sort quality, 50 streams). Routes `/manifest.json`, `/{cfg}/manifest.json`, `/configure`, `/{cfg}/configure`, and `/` redirecting to `/configure`. `TORDEX_ADDON_PASSWORD` is checked in constant time on every `{cfg}` route; the bare manifest is still served with `configurationRequired: true`. `Middleware` handles CORS and the access log with `/{cfg}/…` redacted. The manifest version comes from the build version (`dev` → `0.0.0`). Wired into `serve` when the `api` role is enabled. Checked live in the container: the access log has no config, and a URL built by the page's JS (non-ASCII key) decodes in Go.
- **Next:** `/{cfg}/stream/{type}/{id}.json`: store query joining matches + torrents + files + parsed, `internal/rank`, the stream object format + golden tests, the in-process cache, then enqueueing a search job on a miss (wiring `internal/jobs` into `serve`).
- **Blockers:** none.

### 2026-12-08: Phase 1 `tordex reparse`
- **Done:** migration 00003 adds `parsed.matcher_version`, so torrents that matched nothing are also retried after a matcher bump. `MatchTorrent` records it via `store.MarkMatched`. `store.StaleTorrents` pages by infohash and returns each torrent's best current match as its hint. `match.Service.Reparse` runs a worker pool per batch, skips and logs failures (they stay outdated, so the next run retries them) and stops cleanly on cancel. The CLI `tordex reparse [-all] [-batch N] [-concurrency N]` needs only `TORDEX_DATABASE_URL` (and the optional TMDB key), migrates first, and exits 0 when done, 1 on failures, 130 when interrupted. Checked in the real container: a test torrent matched tt0903747 S5E14 at 0.95; a second run did nothing.
- **Fixed:** `make up` didn't replace the running tordex container after a rebuild on podman-compose. It now builds, starts postgres, then force-recreates only tordex.
- **Next:** Phase 2, starting with `/manifest.json` + CORS and the config encoding. The job runner (`internal/jobs`) gets wired into `serve` with the first job kind (search on a miss).
- **Blockers:** none.

### 2026-12-08: Phase 1 matcher (`internal/match`)
- **Done:** `match.Score(Input, *meta.Title) []store.Match` is pure scoring. It handles movies (files unknown, a single file, extras where the largest file wins, collections where the file named for the movie wins), episodes, multi-episode files, season packs with files (season from the file name, its folder, or the torrent name), packs without files (whole-season rows with episode NULL), "Complete" packs, anime absolute numbers (counted through regular seasons), and daily shows by air date. Confidence = title similarity (Levenshtein on normalized names and aliases, also compared without spaces; a country/year suffix scores 0.9) × year factor (wrong year 0.25, which drops remakes even when hinted). Episodes Cinemeta doesn't list yet get ×0.7. `match.Service.MatchTorrent(ctx, hash, hint)` parses, saves `parsed`, uses the hinted title or the top 3 Cinemeta search hits ranked by name and year (`meta.Service.Search`, new), then replaces the torrent's matches. 22 table cases + a DB integration test. One-off live check: 6/6 real names matched correctly.
- **Notes:** `match.ToStore` converts a parse result to its `store.Parsed` row. Hints aren't stored. `reparse` can reuse the IMDb id of a torrent's existing match as its hint.
- **Next:** `tordex reparse` (rows with an older `parse.Version`/`match.Version`; run as jobs or a batch loop), which closes Phase 1 apart from the real-name corpus.
- **Blockers:** none.

### 2026-12-08: Phase 1 metadata (`internal/meta`)
- **Done:** `meta.Service` with `Get(ctx, imdbID, kind)` and `Kitsu(ctx, kitsuID)`. Results are cached in Postgres for 7 days (`meta_titles`, new `kitsu_titles`). If an expired entry can't be refreshed, the stale copy is returned with `Stale` set. TMDB alternative titles become aliases when `TORDEX_TMDB_API_KEY` is set; a failed TMDB call only loses the aliases. Helpers: `Names`, `Seasons`, `EpisodeOn` (for daily shows), `KitsuTitle.ToIMDb`. Store queries `Get/PutMetaTitle`, `Get/PutKitsuTitle`. Integration tests use a fake upstream; a one-off live check against Cinemeta and anime-kitsu passed (not committed: tests must not depend on the network).
- **Upstream quirks found live (handled and covered by the fake):** Cinemeta's *movie* endpoint answers for series ids with wrong data (tt0903747 → "Mirror", 1975), so an unknown kind tries series first. The series endpoint returns null for movies. anime-kitsu returns 403 for Go's default User-Agent, so requests send `tordex/<version>`.
- **Not verified live:** TMDB (no API key on the dev host).
- **Next:** `internal/match` (torrent/file → imdb/season/episode + confidence), using `parse` and `meta`. Then `tordex reparse`.
- **Blockers:** none.

### 2026-12-08: Phase 1 release-name parser
- **Done:** `internal/parse` (`Parse(name) Result`, `Version = 1`, `IsCamQuality`). PTT-style detectors claim spans; the title ends at the earliest token. "Weak" words that also appear in titles (web, cam, ts, dv, hdr, language names, service tags) only count after a strong token (year/episode/resolution), or when written in capitals in a mixed-case name. Corpus harness `TestCorpus` reads `testdata/names.jsonl` and checks only the fields each line lists. Performance: patterns match an ASCII-lowercased copy (no `(?i)`), are anchored at word starts, and skip by a first-byte set computed from the regexp syntax tree (`pattern.go`): 334 → 39 µs/name.
- **Known gaps:** names that carry no year, episode or resolution keep trailing tags in the title; group is missing for names without a `-GROUP` suffix (e.g. "... x264 YIFY"); daily shows give `date` but the matcher still has to use it. `store.Parsed` doesn't yet hold date/channels/bit depth/flags; decide in the matcher/reparse task.
- **Next:** `internal/meta` (Cinemeta client + `meta_titles` cache), then `internal/match`.
- **Blockers:** none.

### 2026-12-08: Phase 1 store + job queue
- **Done:**
  - `internal/store`: `Open`/`Migrate`/`SchemaVersion`/`Ping` (reachable + migrated), `InfoHash` type, queries `UpsertTorrent` (merges sources, stores the first file list), `GetTorrent`, `UpdateSeeds`, `SaveParsed`/`GetParsed`, `ReplaceMatches`, `MatchesFor`. Migration `00001_init.sql`. goose v3.30.2 added.
  - `internal/store/storetest`: creates a throwaway, migrated database per test (needs `TORDEX_TEST_DATABASE_URL`, set in the dev service).
  - `internal/jobs`: `Queue` (Enqueue with dedupe, Claim, Extend, Complete, Fail, Release, Stats, PruneFailed) and `Runner` worker pool (lease heartbeat, panic → permanent failure, release on shutdown, `Wake`).
  - `cmd/tordex`: `migrate` is real (only needs `TORDEX_DATABASE_URL`); `serve` migrates at startup with retry.
  - `make lint`, `make test`, `make test-integration` pass (verified integration tests run, not skipped). `make up` applies the migration and `/readyz` is 200.
- **In progress:** nothing.
- **Next:** `internal/parse` (release-name parser) and its corpus. Store queries for `meta_titles` belong with the `internal/meta` task.
- **Blockers:** none. Open question for the corpus: where the ≥ 500 real release names come from (e.g. a DMM hashlist sample once Phase 3 import exists, or a Prowlarr search dump).

### 2026-12-08: Phase 0 scaffolding
- **Done:** Go skeleton (`cmd/tordex`: serve/migrate/healthcheck/version; `internal/config`; `internal/obs`), Dockerfile, compose, Makefile, `.env.example`, README. Checked on rootless Podman 5.8 + podman-compose 1.6:
  - `make tidy`, `make lint` and `make test` pass (3 packages).
  - `make up` brings postgres and tordex up healthy.
  - `/healthz` 200, `/readyz` 200, and 503 when postgres is stopped. `/metrics` works.
  - SIGTERM gives a graceful shutdown with exit 0.
  - Version refs in TDD and AGENTS updated (Go 1.27, PG 17, distroless debian13).
- **In progress:** Docker check (Docker not installed). Initial commit 472394d is on `main`.
- **Next:** Phase 1, `internal/store` with pgx + embedded goose migrations (TDD §5), then the Postgres job queue. Have `serve` run migrations at startup and make `/readyz` also check that migrations are applied.
- **Blockers:** none.
- **Notes:** `podman-compose run` prints a harmless "input device is not a TTY" warning. The dev image is alpine without gcc, so there's no `go test -race`. If race tests are needed, switch the dev service to `golang:1.27` (Debian) with CGO.

### 2026-12-08: Research and planning
- **Done:** researched Torrentio, KnightCrawler, Comet, MediaFusion, Zilean/StremThru, bitmagnet, AIOStreams. Decided: personal self-hosted, Go, sources Torznab + DMM + DHT, debrid + P2P, container-first. Wrote `Plans/AGENTS.md`, `Plans/TDD.md`, `Plans/TASKS.md`.
- **Also:** added the AIOStreams/Stremio integration design (TDD §3.3) and matching tasks in Phase 2 and Phase 7.
- **In progress:** nothing.
- **Next:** Phase 0, first task (go.mod + CLI skeleton), then Dockerfile and compose.
- **Blockers:** none. Go on the host hasn't been checked and isn't needed (container-first).
