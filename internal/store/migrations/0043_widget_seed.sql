-- The seed of the widget an attempt's task stands on: its own, not the attempt's seed, which never
-- reaches the device. It is drawn when the attempt begins and given to the device with the attempt,
-- the same at every read; module-kit's uint64, kept as the bits of a bigint, as the seed is. An
-- attempt of a task on no widget, and every attempt before this, has none.
-- contract: the release before this one writes no widget seed and reads none: its attempts of a
-- task on a widget give the device none, as before.

-- +goose Up

ALTER TABLE attempts
    ADD COLUMN widget_seed bigint;
