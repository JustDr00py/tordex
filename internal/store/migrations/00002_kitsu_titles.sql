-- Kitsu (anime) titles and their episode mapping to IMDb season/episode.

-- +goose Up
CREATE TABLE kitsu_titles (
    kitsu_id   int PRIMARY KEY,
    imdb_id    text,            -- NULL when Kitsu has no IMDb mapping
    title      text NOT NULL,
    aliases    text[] NOT NULL DEFAULT '{}',
    year       int,
    episodes   jsonb,           -- [{"ep":1,"season":1,"episode":1}], absolute → IMDb
    fetched_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX kitsu_titles_imdb ON kitsu_titles (imdb_id);

-- +goose Down
DROP TABLE kitsu_titles;
