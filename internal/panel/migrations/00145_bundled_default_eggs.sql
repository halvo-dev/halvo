-- TASK-0573: the eggs of other projects that Halvo ships.
--
-- eggs.bundled_eggs has a row for each of them that this install is done with:
-- the panel imported it, or left it out because the install had such an egg.
-- The row outlives the egg, so an egg that an admin deleted stays deleted.
--
--   key        the bundled egg, for example rust. It never changes.
--   seeded_at  when the panel was done with it.
--
-- Expand only: a new table without data. The panel fills it when it starts; an
-- older panel never names it.
-- +goose Up
CREATE TABLE eggs.bundled_eggs (
    key       text PRIMARY KEY CHECK (key ~ '^[a-z0-9][a-z0-9-]{0,63}$'),
    seeded_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE eggs.bundled_eggs;
