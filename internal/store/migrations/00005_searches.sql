-- When each title (movie, or series season) was last searched upstream.

-- +goose Up
CREATE TABLE searches (
    key         text PRIMARY KEY,   -- "tt0111161" or "tt0903747:5"
    searched_at timestamptz NOT NULL,
    results     int NOT NULL
);

-- +goose Down
DROP TABLE searches;
