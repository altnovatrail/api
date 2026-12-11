-- "More hint": how many rungs of the hint ladder the learner raised on an attempt with no new
-- wrong answer. The attempt's rung is its wrong answers and the rungs raised, up to the last, and
-- its evidence carries the count; the outcome stays by the wrong answers. An attempt before it
-- raised none.

-- +goose Up

ALTER TABLE attempts
    ADD COLUMN rungs_raised integer NOT NULL DEFAULT 0 CHECK (rungs_raised >= 0);
