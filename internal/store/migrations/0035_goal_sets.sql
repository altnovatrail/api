-- The goal for the tutor set, in the journal of evidence: a row of no attempt and no correction,
-- whose evidence is learner-model's fact of the goal — its items in order, none when it was
-- removed, and when —, under an ID of its own, which the export names it by. Its items may be of
-- several modules, and it is of no version of one, so it names no module and no package; every
-- other row names both, as before. A row is of exactly one of an attempt, a correction and a goal
-- set, and it is only added to, as every row of the journal.
-- contract: the checks hold every row there is and every row the release before this one adds,
-- each of an attempt or a correction, with its module and its package; that release reads the
-- module and the package of each row as text, so a journal with a goal set fails it, and no
-- release before this one writes one.

-- +goose Up

ALTER TABLE evidence
    ALTER COLUMN package_digest DROP NOT NULL,
    ALTER COLUMN module_id DROP NOT NULL,
    ADD COLUMN goal_set_id uuid UNIQUE,
    DROP CONSTRAINT evidence_check,
    ADD CONSTRAINT evidence_of_one CHECK (num_nonnulls(attempt_id, correction_id, goal_set_id) = 1),
    ADD CONSTRAINT evidence_goal_set_of_no_module
        CHECK (num_nulls(package_digest, module_id) = CASE WHEN goal_set_id IS NULL THEN 0 ELSE 2 END);
