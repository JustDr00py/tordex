-- BEP 9 metadata fetch attempts for torrents without a file list, and an
-- index for finding season packs (season known, episode not) to fetch.

-- +goose Up
CREATE TABLE file_fetches (
    infohash   bytea PRIMARY KEY REFERENCES torrents ON DELETE CASCADE,
    attempts   int NOT NULL,
    next_try   timestamptz NOT NULL,
    last_error text
);
CREATE INDEX matches_packs ON matches (infohash, confidence DESC) WHERE season IS NOT NULL AND episode IS NULL;

-- +goose Down
DROP INDEX matches_packs;
DROP TABLE file_fetches;
