-- The task of a module solved on the sheet that an attempt of a task from paper is of: the
-- module's ID and the task's local ID, kept after the attempt closes, by which Home shows which of
-- the page's tasks the learner has solved. The constraint of the kinds forbids a module and a task
-- on an attempt from paper, as the engine begins none of its tasks, so these are columns of their
-- own; an attempt of a page from paper has neither.

-- +goose Up

ALTER TABLE attempts
    ADD COLUMN sheet_module text CHECK (sheet_module IS NULL OR kind = 'paper'),
    ADD COLUMN sheet_task text CHECK ((sheet_task IS NULL) = (sheet_module IS NULL));

CREATE INDEX attempts_sheet_solved ON attempts (profile_id, sheet_module)
    WHERE sheet_module IS NOT NULL AND close_reason = 'correct';
