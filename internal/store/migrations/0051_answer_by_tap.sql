-- The profile's setting "answer by a tap", which an adult turns on: tasks with answer options are
-- answered by a tap alone. Off on every profile that is there, as on a new one. The setting holds
-- no reason for itself.

-- +goose Up

ALTER TABLE profiles
    ADD COLUMN answer_by_tap boolean NOT NULL DEFAULT false;
