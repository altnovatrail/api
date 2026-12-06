-- An end of a goal for the tutor may be that nothing of its area is left to do, `nothing_left`: no
-- skill of the area left for the engine while its level is not reached, which is no success of the
-- learner's, so no `reached`, and no act of an adult, so no `removed`.
-- contract: the check of the reason only widens, and holds every row there is and every row the
-- release before this one adds, which writes no `nothing_left`. A release below this one reads such
-- an end as a reason it does not know: its answers give the end with no reason, which app words as
-- the goal removed, and its export of the profile holds a reason its version of the export does not
-- list, until the end is 30 days old and goes.

-- +goose Up

ALTER TABLE goal_ends
    DROP CONSTRAINT goal_ends_reason_check,
    ADD CONSTRAINT goal_ends_reason_check CHECK (reason IN ('reached', 'nothing_left', 'month_over', 'removed'));
