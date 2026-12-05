-- The goal for the tutor of a profile is one area for a month at most: its area, when its month
-- began and when it ends, a row a profile, which lives with the profile and goes with it. Each goal
-- set, and each end, is a row of the journal of evidence too; this is the goal in force, which the
-- profile's answers give. And the ends of a profile's goal — the area, why and when —, each kept
-- 30 days, which api deletes when it writes or reads them, and the profile's with it.
--
-- Every goal saved before, of up to three items, each an area or a skill, is removed: a goal set of
-- none, as learner-model writes it, goes to the journal of each profile that had one, numbered
-- after its last evidence while its row of the cache is held, as a request numbers it; it has no
-- end, since no goal of one area with its month ended. The cache of the state takes it as the tail
-- of the journal, which moves no skill, and the cache of the history is rebuilt by its last
-- evidence. Its evidence is learner-model's fact of the goal of kind 4, with no item: the kind,
-- the time in whole seconds of Unix time as a varint of five bytes, valid from 1978 to 3058, and an
-- empty goal set; a test holds it to EncodeEvidence of the version api runs.
--
-- contract: the release before this one sets a goal of up to three items in goal_items, which this
-- one no longer reads. While it still serves during the rollout, a goal it sets is refused, so that
-- the journal holds no goal set of it that this release does not hold, and every other request of
-- it is served: it reads goal_items empty, as a profile with no goal, and a removal it is asked for
-- finds no goal and appends nothing. A rollback below this release refuses every goal it sets.

-- +goose Up

CREATE TABLE goals (
    profile_id uuid PRIMARY KEY REFERENCES profiles (id) ON DELETE CASCADE,
    area text NOT NULL CHECK (char_length(area) BETWEEN 1 AND 64),
    set_at timestamptz NOT NULL,
    until timestamptz NOT NULL,
    CHECK (until > set_at)
);

CREATE TABLE goal_ends (
    profile_id uuid NOT NULL REFERENCES profiles (id) ON DELETE CASCADE,
    area text NOT NULL CHECK (char_length(area) BETWEEN 1 AND 64),
    reason text NOT NULL CHECK (reason IN ('reached', 'month_over', 'removed')),
    ended_at timestamptz NOT NULL
);

CREATE INDEX goal_ends_of_profile ON goal_ends (profile_id, ended_at);

SELECT 1 FROM skill_states WHERE profile_id IN (SELECT profile_id FROM goal_items) ORDER BY profile_id FOR UPDATE;

INSERT INTO evidence (profile_id, seq, goal_set_id, recorded_at, evidence)
SELECT g.profile_id,
    coalesce((SELECT max(e.seq) FROM evidence e WHERE e.profile_id = g.profile_id), 0) + 1,
    gen_random_uuid(),
    m.at,
    '\x0804'::bytea || '\x68'::bytea
        || set_byte(set_byte(set_byte(set_byte(set_byte('\x0000000000'::bytea,
            0, ((m.t & 127) | 128)::int),
            1, (((m.t >> 7) & 127) | 128)::int),
            2, (((m.t >> 14) & 127) | 128)::int),
            3, (((m.t >> 21) & 127) | 128)::int),
            4, (m.t >> 28)::int)
        || '\xb20100'::bytea
FROM (SELECT DISTINCT profile_id FROM goal_items) g,
    (SELECT date_trunc('second', now()) AS at, extract(epoch FROM date_trunc('second', now()))::bigint AS t) m;

DELETE FROM goal_items WHERE true;

-- +goose StatementBegin
CREATE FUNCTION goal_items_take_none() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'a goal for the tutor holds one area with its month, in goals' USING ERRCODE = 'restrict_violation';
END
$$;
-- +goose StatementEnd

CREATE TRIGGER goal_items_take_none BEFORE INSERT ON goal_items FOR EACH ROW EXECUTE FUNCTION goal_items_take_none();
