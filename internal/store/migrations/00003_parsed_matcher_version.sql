-- Record which matcher version last looked at a torrent, including torrents
-- that matched nothing (they have no matches rows to carry a version).

-- +goose Up
ALTER TABLE parsed ADD COLUMN matcher_version int NOT NULL DEFAULT 0;
CREATE INDEX parsed_versions ON parsed (parser_version, matcher_version);
DROP INDEX parsed_parser_version;

-- +goose Down
CREATE INDEX parsed_parser_version ON parsed (parser_version);
DROP INDEX parsed_versions;
ALTER TABLE parsed DROP COLUMN matcher_version;
