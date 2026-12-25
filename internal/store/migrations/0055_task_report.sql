-- A problem report of a task of a module itself: of its attempt, with the module, its version and the
-- task by its local ID, a template by its own, copied from the attempt, so that the report still names
-- its task once the attempt has gone with its profile. It holds no words, '' and not NULL, which the
-- release before this one reads as any other's; and one kind is of a task alone, a verdict that was
-- wrong.
-- contract: the checks only widen, and hold every row there is and every row the release before this
-- one adds, which names no task and leaves the new columns NULL.

-- +goose Up

ALTER TABLE problem_reports
    ADD COLUMN module_id text CHECK (char_length(module_id) BETWEEN 1 AND 128),
    ADD COLUMN module_version text CHECK (char_length(module_version) BETWEEN 1 AND 64),
    ADD COLUMN task_id text CHECK (char_length(task_id) BETWEEN 1 AND 128),
    DROP CONSTRAINT problem_reports_reply_check,
    ADD CONSTRAINT problem_reports_reply_check
        CHECK (reply IN ('rung', 'explained_differently', 'correct_answer', 'opening', 'answer', 'check',
            'portrait_letter', 'task')),
    DROP CONSTRAINT problem_reports_words_check,
    ADD CONSTRAINT problem_reports_words_check
        CHECK (CASE reply WHEN 'task' THEN words = ''
            WHEN 'portrait_letter' THEN char_length(words) BETWEEN 1 AND 8000
            ELSE char_length(words) BETWEEN 1 AND 4000 END),
    DROP CONSTRAINT problem_reports_kind_check,
    ADD CONSTRAINT problem_reports_kind_check
        CHECK (kind IN ('wrong', 'unclear', 'not_for_age', 'harmful', 'personal', 'other')
            OR kind = 'wrong_verdict' AND reply = 'task'),
    ADD CONSTRAINT problem_reports_task
        CHECK (num_nonnulls(module_id, module_version, task_id) = CASE reply WHEN 'task' THEN 3 ELSE 0 END);
