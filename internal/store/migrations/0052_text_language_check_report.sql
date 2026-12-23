-- The language a submission's task was read in, a tag of its module's languages: the observation
-- keeps the options and the units as that language writes them. Absent on a submission of a task
-- from paper, and on one of before this migration, whose language nothing names.
-- And a problem report on the words of a Check of a task from paper.
-- contract: the release before this one writes no report on a Check's words.

-- +goose Up

ALTER TABLE submissions
    ADD COLUMN text_language text CHECK (char_length(text_language) BETWEEN 1 AND 200);

ALTER TABLE problem_reports
    DROP CONSTRAINT problem_reports_reply_check,
    ADD CONSTRAINT problem_reports_reply_check
        CHECK (reply IN ('rung', 'explained_differently', 'correct_answer', 'opening', 'answer', 'check',
            'portrait_letter'));
