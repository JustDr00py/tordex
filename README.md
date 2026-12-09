# Tordex

Self-hosted Stremio torrent indexer and stream addon, built to be fast (it answers every request from its own database) and reliable (its sources are DHT, DMM hashlists and Torznab, which don't depend on any one website staying up). Works directly in Stremio or as a custom addon in AIOStreams.

> Status: early development. See `Plans/TASKS.md`.

## Quick start

Needs only Docker **or** Podman (with compose). No Go install required.

```sh
cp .env.example .env      # set POSTGRES_PASSWORD at least
make up                   # builds the image, starts postgres + tordex
curl http://127.0.0.1:7000/healthz
curl http://127.0.0.1:7000/readyz
```

## Releases

`scripts/release.sh patch|minor|major|vX.Y.Z` runs lint and tests, builds a multi-arch image (amd64 and arm64), pushes it to `ghcr.io/justdr00py/tordex` as `:<version>` and `:latest`, then tags the commit and pushes the tag. `--dry-run` only tests and builds. Log in to the registry first with a token that has `write:packages` (`podman login ghcr.io`).

To run a release on a server, set this in `.env`:

```sh
TORDEX_IMAGE=ghcr.io/justdr00py/tordex
TORDEX_VERSION=v0.1.0
```

then `docker compose pull tordex && docker compose up -d`. GitHub creates a new package as private, even for a public repo: after the first release, make it public under the package's settings (Package settings → Change visibility), or log the server in with `docker login ghcr.io` and a `read:packages` token.

## HTTPS

Stremio only installs addons over HTTPS (except on localhost). There are two options.

**Bundled Caddy** (automatic Let's Encrypt certificates). Point a domain at this host, open ports 80 and 443, then:

```sh
# .env
TORDEX_DOMAIN=tordex.example.com
TORDEX_PUBLIC_URL=https://tordex.example.com
COMPOSE_PROFILES=proxy
```

and `make up`. Caddy keeps no access log and answers `/metrics` with 404, because addon URLs contain users' configs and debrid keys.

Rootless Podman can't bind ports below 1024. Either allow it (`sudo sysctl net.ipv4.ip_unprivileged_port_start=80`, made permanent in `/etc/sysctl.d/`), or set `CADDY_HTTP_PORT=8080` and `CADDY_HTTPS_PORT=8443` and forward 80/443 to those ports on your router.

**Cloudflare Tunnel** (no open ports and no certificate to manage):
1. In the Cloudflare dashboard (Zero Trust → Networks → Tunnels), create a tunnel and add a public hostname that points to `http://tordex:7000`.
2. Put the tunnel's token in `.env`:
   ```sh
   CLOUDFLARE_TUNNEL_TOKEN=<token>
   TORDEX_PUBLIC_URL=https://tordex.example.com
   COMPOSE_PROFILES=tunnel
   ```
3. Run `make up`.

Tordex answers `/metrics` with 404 for requests that came through the tunnel or any proxy, so metrics stay internal. Cloudflare terminates TLS, so it can see request paths, which contain users' configs and debrid keys. Use Caddy if that matters to you.

If the addon is reachable from the internet, leave `TORDEX_DEBRID_ALLOW_KEY_LINKS` off unless only a server-side client such as Blockbustr uses it, and consider `TORDEX_ADDON_PASSWORD`.

## Using it with AIOStreams

Tordex works as a custom addon in AIOStreams. Pick debrid **none** on Tordex's `/configure` page so AIOStreams does the debrid lookups itself, then paste the manifest URL into AIOStreams (Sources → Addons → Custom addon).

To run AIOStreams next to Tordex on the same network, set `AIOSTREAMS_SECRET_KEY` (from `openssl rand -hex 32`) in `.env`, then:

```sh
docker compose -f docker-compose.yml -f deploy/aiostreams.compose.yml up -d
```

and use the internal address `http://tordex:7000/<config>/manifest.json` in AIOStreams. See `deploy/aiostreams.compose.yml` for details.

## Torznab and Cloudflare

Prowlarr (`--profile torznab`) adds fresh releases from public indexers. Private trackers don't help: their results have no infohash, and private torrents can't be streamed over public P2P.

Many public indexers sit behind Cloudflare. The same profile starts FlareSolverr. To use it, go to Prowlarr → Settings → Indexers → **+** → FlareSolverr, set the host to `http://flaresolverr:8191` and give it a tag (for example `flaresolverr`). Then add that tag to the indexers that fail with Cloudflare errors, and press **Test**. FlareSolverr doesn't get past Cloudflare on every site.

## Monitoring

`/metrics` serves Prometheus metrics (`tordex_*`). `deploy/prometheus.yml` is an example scrape config, and `deploy/grafana/tordex-dashboard.json` is a dashboard you can import. The DHT crawler (`make up-dht`) serves its metrics on `127.0.0.1:7001`.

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
