-- Initial schema (Plans/TDD.md §5).

-- +goose Up
CREATE TABLE torrents (
    infohash    bytea PRIMARY KEY CHECK (octet_length(infohash) = 20),
    name        text NOT NULL,
    size        bigint,
    files_known boolean NOT NULL DEFAULT false,
    seeders     int,
    leechers    int,
    seeds_at    timestamptz,
    first_seen  timestamptz NOT NULL DEFAULT now(),
    sources     text[] NOT NULL DEFAULT '{}'
);

CREATE TABLE files (
    infohash bytea NOT NULL REFERENCES torrents ON DELETE CASCADE,
    idx      int NOT NULL,
    path     text NOT NULL,
    size     bigint NOT NULL,
    PRIMARY KEY (infohash, idx)
);

-- Result of parse.Parse(torrents.name); rebuilt by `tordex reparse`.
CREATE TABLE parsed (
    infohash       bytea PRIMARY KEY REFERENCES torrents ON DELETE CASCADE,
    title          text,
    year           int,
    seasons        int[] NOT NULL DEFAULT '{}',
    episodes       int[] NOT NULL DEFAULT '{}',
    resolution     text,
    quality        text,
    codec          text,
    hdr            text[] NOT NULL DEFAULT '{}',
    audio          text[] NOT NULL DEFAULT '{}',
    languages      text[] NOT NULL DEFAULT '{}',
    grp            text,
    parser_version int NOT NULL
);
CREATE INDEX parsed_parser_version ON parsed (parser_version);

-- season/episode are NULL for movies. A primary key cannot hold NULLs, so
-- uniqueness uses NULLS NOT DISTINCT (Postgres 15+) instead.
CREATE TABLE matches (
    infohash        bytea NOT NULL REFERENCES torrents ON DELETE CASCADE,
    file_idx        int NOT NULL,   -- -1 = whole torrent
    imdb_id         text NOT NULL,
    season          int,
    episode         int,
    confidence      real NOT NULL,
    matcher_version int NOT NULL,
    CONSTRAINT matches_key UNIQUE NULLS NOT DISTINCT (infohash, file_idx, imdb_id, season, episode)
);
CREATE INDEX matches_lookup ON matches (imdb_id, season, episode) INCLUDE (infohash, file_idx, confidence);
CREATE INDEX matches_matcher_version ON matches (matcher_version);

CREATE TABLE meta_titles (
    imdb_id    text PRIMARY KEY,
    kind       text NOT NULL,       -- movie | series
    title      text NOT NULL,
    aliases    text[] NOT NULL DEFAULT '{}',
    year       int,
    kitsu_id   int,
    tmdb_id    int,
    episodes   jsonb,
    fetched_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE debrid_cache (
    provider   text NOT NULL,
    infohash   bytea NOT NULL,
    cached     boolean NOT NULL,
    checked_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (provider, infohash)
);

-- Work queue, read with FOR UPDATE SKIP LOCKED (internal/jobs).
CREATE TABLE jobs (
    id           bigserial PRIMARY KEY,
    kind         text NOT NULL,
    payload      jsonb NOT NULL DEFAULT '{}',
    dedupe_key   text,
    run_at       timestamptz NOT NULL DEFAULT now(),
    attempts     int NOT NULL DEFAULT 0,
    max_attempts int NOT NULL DEFAULT 5,
    locked_until timestamptz,
    last_error   text,
    failed_at    timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);
-- Only one live job per (kind, dedupe_key); failed jobs don't block new ones.
CREATE UNIQUE INDEX jobs_dedupe ON jobs (kind, dedupe_key) WHERE dedupe_key IS NOT NULL AND failed_at IS NULL;
CREATE INDEX jobs_ready ON jobs (run_at) WHERE failed_at IS NULL;

CREATE TABLE source_state (
    source     text PRIMARY KEY,
    cursor     text,
    healthy    boolean NOT NULL DEFAULT true,
    last_ok    timestamptz,
    fail_count int NOT NULL DEFAULT 0
);

-- +goose Down
DROP TABLE source_state;
DROP TABLE jobs;
DROP TABLE debrid_cache;
DROP TABLE meta_titles;
DROP TABLE matches;
DROP TABLE parsed;
DROP TABLE files;
DROP TABLE torrents;
