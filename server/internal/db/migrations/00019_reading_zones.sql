-- +goose Up
-- The device's UTC offset in minutes when the reading happened, so reading
-- days follow the reader's clock when travelling. NULL: not reported.
ALTER TABLE page_events ADD COLUMN utc_offset INTEGER;
ALTER TABLE reading_sessions ADD COLUMN utc_offset INTEGER;

-- +goose Down
ALTER TABLE reading_sessions DROP COLUMN utc_offset;
ALTER TABLE page_events DROP COLUMN utc_offset;
