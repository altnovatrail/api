-- An attempt of a task with answer options may close with its answers used up, `answers_used_up`:
-- its last answer, which the first wrong option tapped gave, was wrong too, or that first wrong
-- option would have left a single one. The program closed it, with no key, and it gives evidence
-- and ends its segment of a lesson as a correct answer does.
-- contract: the check of the reason only widens, and holds every row there is and every row the
-- release before this one adds, which writes no `answers_used_up`. A release below this one reads
-- such an attempt as closed for a reason it does not know: its refusal "closed" names no reason, it
-- owes no evidence, its segment stays open, and its export holds a reason its version of the export
-- does not list.

-- +goose Up

ALTER TABLE attempts
    DROP CONSTRAINT attempts_close_reason_check,
    ADD CONSTRAINT attempts_close_reason_check CHECK (close_reason IN ('correct', 'solution_shown', 'left', 'abandoned', 'unchecked', 'not_suitable', 'done', 'answers_used_up'));
