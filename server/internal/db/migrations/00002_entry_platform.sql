-- +goose Up
-- Where the work was watched (OTT service, cinema, ...). Free text chosen in the UI.
ALTER TABLE entries ADD COLUMN platform TEXT CHECK (platform IS NULL OR length(platform) BETWEEN 1 AND 40);

-- +goose Down
-- Keep recorded data: refuse to drop the column.
SELECT raise(ABORT, 'Refusing to drop entries.platform');
