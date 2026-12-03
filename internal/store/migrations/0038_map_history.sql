-- The cache of the history of the cognitive map: of each profile, the learner model's state at
-- the end of each past week of its last history, as learner-model replays the journal of evidence
-- up to it, under the mark it was computed on — the version of learner-model, the release of
-- modules and the window of the format's versions, which give the modules' current versions —,
-- the number of the last evidence of the journal, and the moments the weeks end at, in order, of
-- which the states are, one each. The moments are no time zone's name: none is kept. It is a
-- cache, rebuilt from the journal whenever its mark, its last evidence or its moments are not the
-- request's, goes with the profile and goes into no export. And the goal sets of a profile's
-- journal, which the history reads apart from the rest of it.

-- +goose Up

CREATE TABLE map_history (
    profile_id uuid PRIMARY KEY REFERENCES profiles (id) ON DELETE CASCADE,
    learner_model_version text NOT NULL,
    modules_release text NOT NULL,
    format_window text NOT NULL,
    last_seq bigint NOT NULL CHECK (last_seq >= 0),
    week_ends timestamptz[] NOT NULL,
    states bytea[] NOT NULL,
    CHECK (cardinality(week_ends) >= 1 AND cardinality(states) = cardinality(week_ends))
);

CREATE INDEX evidence_goal_sets ON evidence (profile_id, seq) WHERE goal_set_id IS NOT NULL;
