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

## AllDebrid
- Base URLs `https://api.alldebrid.com/v4` and `/v4.1`. Auth is Bearer; no `agent` param needed since 2025-01-15.
- Rate limit 12 requests/s and 600 requests/min. Responses are `{status, data | error{code, message}}`.
- `/magnet/instant` is not listed, so there is no cache check (but upload reports `ready`).
- upload: `POST /v4/magnet/upload` with `magnets[]` returns `data.magnets[]` (`{id, hash, ready, error}`). At most 30 magnets can be active.
- status: `POST /v4.1/magnet/status` with `id` returns `statusCode`; 4 means ready.
- files: `POST /v4/magnet/files` with `id[]` returns a tree of `files[]`: folders have `{n, e}`, files have `{n, s, l}`.
- unlock: `POST /v4/link/unlock` with `link` returns `data.link`. If `delayed` is set, poll `/v4/link/delayed`.
