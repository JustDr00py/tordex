-- Order the lookup index like StreamCandidates' ORDER BY so popular titles
-- (thousands of matches) stop scanning at the LIMIT instead of sorting all.

-- +goose Up
CREATE INDEX matches_lookup_ordered ON matches (imdb_id, season, episode, confidence DESC, infohash, file_idx);
DROP INDEX matches_lookup;

-- +goose Down
CREATE INDEX matches_lookup ON matches (imdb_id, season, episode) INCLUDE (infohash, file_idx, confidence);
DROP INDEX matches_lookup_ordered;
