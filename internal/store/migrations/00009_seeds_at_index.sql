-- Find torrents whose seeder counts are oldest (tracker scrape).

-- +goose Up
CREATE INDEX torrents_seeds_at ON torrents (seeds_at NULLS FIRST);

-- +goose Down
DROP INDEX torrents_seeds_at;
