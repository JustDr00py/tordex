# Debrid API notes (from official docs, 2026-12-08), for Phase 6

## Real-Debrid
- Base URL `https://api.real-debrid.com/rest/1.0/`, auth `Authorization: Bearer <token>`.
- Rate limit 250 requests/min (HTTP 429). Errors are `{"error", "error_code"}`.
- `/torrents/instantAvailability` is not in the docs, so there is no cache check: report "unknown".
- addMagnet: `POST /torrents/addMagnet` with form `magnet` returns 201 `{id, uri}`.
- selectFiles: `POST /torrents/selectFiles/{id}` with form `files` (comma-separated ids or `all`) returns 204.
- info: `GET /torrents/info/{id}` returns `status` (`downloaded` when ready), `files[]` (`{id, path, bytes, selected}`) and `links[]`. `links[]` covers the selected files, in order. Read the file ids from `files[]`, because their base is not documented.
- unrestrict: `POST /unrestrict/link` with form `link` returns `download`.
- delete: `DELETE /torrents/delete/{id}`.

## TorBox
- Base URL `https://api.torbox.app/v1/api`, auth Bearer. Responses come in an envelope: `{success, error, detail, data}`.
- checkcached: `GET /torrents/checkcached?hash=a,b,...&format=object`, about 100 hashes per call. The `data` shape is unverified.
- createtorrent: `POST /torrents/createtorrent`, multipart `magnet`, returns `data.torrent_id`.
- mylist: `GET /torrents/mylist?id=` returns one torrent. Its file fields are unverified.
- requestdl: `GET /torrents/requestdl?token=<key>&torrent_id=&file_id=`, with optional `redirect=true` for a permalink. The response field is unverified (probably `data`).
- **requestdl links contain the key** (seen live, and the authentication guide warns "A URL with `token=` contains your key"). Tordex refuses them unless `TORDEX_DEBRID_ALLOW_KEY_LINKS=true`.
- **Rate limits** (api-docs.torbox.app/docs/rate-limits, per API token): 300/min in general; createtorrent is 300/min and **60 uncached torrents per hour**. Over the limit: 429 `RATE_LIMIT_EXCEEDED` with `Retry-After`.
- **Errors with a 4xx status still carry the envelope.** A torrent already in the account gives 400 `DIFF_ISSUE` "Download already queued." (seen live, undocumented); Tordex then finds it in `mylist` (no `id` returns the whole list) by hash.
- **Queued replies:** createtorrent can answer with `queued_id` and no `torrent_id` when the account is at its active-download limit or in a cooldown (seen live; Blockbustr's client handles the same). Tordex reports it as queued (HTTP 503).

## AllDebrid
- Base URLs `https://api.alldebrid.com/v4` and `/v4.1`. Auth is Bearer; no `agent` param needed since 2025-01-15.
- Rate limit 12 requests/s and 600 requests/min. Responses are `{status, data | error{code, message}}`.
- `/magnet/instant` is not listed, so there is no cache check (but upload reports `ready`).
- upload: `POST /v4/magnet/upload` with `magnets[]` returns `data.magnets[]` (`{id, hash, ready, error}`). At most 30 magnets can be active.
- status: `POST /v4.1/magnet/status` with `id` returns `statusCode`; 4 means ready.
- files: `POST /v4/magnet/files` with `id[]` returns a tree of `files[]`: folders have `{n, e}`, files have `{n, s, l}`.
- unlock: `POST /v4/link/unlock` with `link` returns `data.link`. If `delayed` is set, poll `/v4/link/delayed`.

## Offcloud (added 2026-12-09)
- **Docs:** offcloud.com/api is a login page since the "rebuilt from scratch" relaunch, so no public docs could be read. The endpoints follow the user's Blockbustr client (`internal/provider/offcloud`), which was checked against the live API for the cache check, add, status and explore, and references github.com/Offcloud/offcloud-api.
- **Auth:** `?key=` only (no header). Errors arrive as `{"error"}` or `{"not_available"}`, sometimes with HTTP 200. A wrong key gives HTTP 401 `{"error":"NOAUTH","code":"unauthorized"}` (seen live).
- **Cache check:** `POST /api/cache` with `hashes[]=…` returns `{"cachedItems":[hash…]}` (100 per call). No mutation, so cached streams get `[OC⚡]`.
- **Add:** `POST /api/cloud` with `url=<magnet>` returns `{requestId, status, url}`.
- **Status:** `POST /api/cloud/status` with `requestId` returns `{"status":{…}}`; `downloaded` means ready, and `error` or `canceled` means failed.
- **Explore:** `GET /api/cloud/explore/{requestId}` returns an array of file links, with no sizes or ids. A single-file request answers with an error instead, and the request's own `url` is then the file.
