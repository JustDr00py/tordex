-- DMM hashlist pages already imported, and a cache of Cinemeta title
-- searches (unhinted matching searches once per distinct title, not per
-- torrent).

-- +goose Up
CREATE TABLE dmm_lists (
    name        text PRIMARY KEY,   -- "<uuid>.html" in the hashlists repo
    sha         text NOT NULL,      -- git blob sha when imported
    torrents    int NOT NULL,       -- entries read; -1 = could not be decoded
    imported_at timestamptz NOT NULL
);

CREATE TABLE title_searches (
    kind       text NOT NULL,
    query      text NOT NULL,       -- lowercased, spaces collapsed
    hits       jsonb NOT NULL,
    fetched_at timestamptz NOT NULL,
    PRIMARY KEY (kind, query)
);

-- +goose Down
DROP TABLE title_searches;
DROP TABLE dmm_lists;
