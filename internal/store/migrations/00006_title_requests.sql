-- Stream requests per title per day, for refreshing popular titles.

-- +goose Up
CREATE TABLE title_requests (
    key   text NOT NULL,   -- search key: "tt0111161" or "tt0903747:5"
    day   date NOT NULL,
    count int NOT NULL,
    PRIMARY KEY (key, day)
);

-- +goose Down
DROP TABLE title_requests;
