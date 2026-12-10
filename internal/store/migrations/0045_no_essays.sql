-- The essays leave the platform, and with them every row of their own: a submission of an essay,
-- a stored work of an essay and a problem report on the feedback of an essay, each with its data.
-- What else the module of essays left in a profile — its attempts, their keys and choices, its
-- connection — goes by the job after a rollout, as the rows of any module the image's index no
-- longer names. The columns of a submission's end, its marks and its source of words, and the
-- letter's count of essays, stay while the release before this one, which reads them on its
-- every path, still serves; the count takes 0 when a letter names none, as this release writes it.
-- contract: the release before this one keeps a work of an essay and takes a report on the
-- feedback of an essay; while it still serves during the rollout, each of those fails. Nothing
-- else it does is refused.

-- +goose Up

DELETE FROM submissions WHERE essay_end IS NOT NULL;

DELETE FROM works WHERE kind = 'essay';

ALTER TABLE works
    DROP CONSTRAINT works_kind_check,
    ADD CONSTRAINT works_kind_check CHECK (kind IN ('handwriting', 'drawing'));

DELETE FROM problem_reports WHERE reply = 'essay_feedback';

ALTER TABLE problem_reports
    DROP CONSTRAINT problem_reports_reply_check,
    ADD CONSTRAINT problem_reports_reply_check
        CHECK (reply IN ('rung', 'explained_differently', 'correct_answer', 'opening', 'answer', 'portrait_letter'));

ALTER TABLE portrait_letters
    ALTER COLUMN essay_count SET DEFAULT 0;
