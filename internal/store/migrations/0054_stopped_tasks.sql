-- The tasks of a module the operator stopped, between two releases of modules: a row for each
-- version, with the reason in the words of the module index's withdrawals; a template is stopped
-- whole, by its own ID. A stop holds no learner and no words. The list is only added to, and its
-- writer holds the table, so a row of a smaller number is never committed after one of a larger:
-- the largest number read names every stop there was. It joins the marks of the two caches of the
-- learner model, 0 before any stop, and the record of an engine's choice, NULL on a choice made
-- before this migration.
-- And an attempt may close for its task stopped, `task_stopped`, which gives no evidence and leaves
-- its lesson run open.
-- contract: the check of the reason only widens, and holds every row there is and every row the
-- release before this one adds, which writes no `task_stopped`. A release below this one reads no
-- stop: it gives a stopped task again, and folds its evidence into a cache whose number it leaves as
-- it was, which this one then takes for its own until the next recomputing.

-- +goose Up

CREATE TABLE stopped_tasks (
    number bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    module_id text NOT NULL CHECK (char_length(module_id) BETWEEN 1 AND 128),
    module_version text NOT NULL CHECK (char_length(module_version) BETWEEN 1 AND 64),
    task_id text NOT NULL CHECK (char_length(task_id) BETWEEN 1 AND 128),
    reason text NOT NULL CHECK (reason IN ('wrong_key', 'answer_leak', 'unsuitable_content')),
    stopped_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (module_id, module_version, task_id, reason)
);

-- A stop changed or taken back would leave a mark that names another list than the one it was
-- computed on.
-- +goose StatementBegin
CREATE FUNCTION stops_are_appended_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'the list of stopped tasks is only added to' USING ERRCODE = 'restrict_violation';
END
$$;
-- +goose StatementEnd

CREATE TRIGGER stopped_tasks_appended_only BEFORE UPDATE OR DELETE ON stopped_tasks
    FOR EACH ROW EXECUTE FUNCTION stops_are_appended_only();
CREATE TRIGGER stopped_tasks_not_truncated BEFORE TRUNCATE ON stopped_tasks
    FOR EACH STATEMENT EXECUTE FUNCTION stops_are_appended_only();

ALTER TABLE skill_states ADD COLUMN stops bigint NOT NULL DEFAULT 0 CHECK (stops >= 0);
ALTER TABLE map_history ADD COLUMN stops bigint NOT NULL DEFAULT 0 CHECK (stops >= 0);
ALTER TABLE engine_choices ADD COLUMN stops bigint CHECK (stops >= 0);

ALTER TABLE attempts
    DROP CONSTRAINT attempts_close_reason_check,
    ADD CONSTRAINT attempts_close_reason_check CHECK (close_reason IN ('correct', 'solution_shown', 'left', 'abandoned', 'unchecked', 'not_suitable', 'done', 'answers_used_up', 'task_stopped'));
