-- Local title matching: torrents are parsed without network calls, then
-- found by their normalized title when a title is requested (trigram
-- similarity), instead of one Cinemeta search per torrent.

-- +goose Up
CREATE EXTENSION IF NOT EXISTS pg_trgm;
ALTER TABLE parsed ADD COLUMN title_norm text;
CREATE INDEX parsed_title_trgm ON parsed USING gin (title_norm gin_trgm_ops);
CREATE INDEX parsed_title_norm ON parsed (title_norm);

-- +goose Down
DROP INDEX parsed_title_norm;
DROP INDEX parsed_title_trgm;
ALTER TABLE parsed DROP COLUMN title_norm;
