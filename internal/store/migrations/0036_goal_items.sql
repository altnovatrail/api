-- The goal for the tutor of a profile, as an adult last set it: up to three items in order of
-- importance, the first at place 1, each an area — a code of the module format's closed list — or
-- a skill, by its full ID, and none twice. It lives with the profile and goes with it. Each goal
-- set is a row of the journal of evidence too; this is the goal in force, which the profile's
-- answers give.

-- +goose Up

CREATE TABLE goal_items (
    profile_id uuid NOT NULL REFERENCES profiles (id) ON DELETE CASCADE,
    place smallint NOT NULL CHECK (place BETWEEN 1 AND 3),
    area text CHECK (char_length(area) BETWEEN 1 AND 64),
    skill text CHECK (char_length(skill) BETWEEN 1 AND 512),
    PRIMARY KEY (profile_id, place),
    CHECK (num_nonnulls(area, skill) = 1),
    UNIQUE (profile_id, area),
    UNIQUE (profile_id, skill)
);
