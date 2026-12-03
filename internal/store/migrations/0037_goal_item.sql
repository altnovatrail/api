-- The item of the goal for the tutor a choice toward the goal leads to, the reason code 11: the
-- item as the goal held it when the choice was made — an area, by its code, or a skill, by its full
-- ID, exactly one —, beside the code 11 alone, and neither beside every other code or none. And
-- the count of the choices across the modules a choice across them with a goal gave the engine,
-- which a replay reads as it was: a count made again by time may take a choice written later
-- with an earlier time.
-- contract: the check of the reason code only widens. The release before this one writes no code
-- 11, no item and no count; its engine refuses a summary whose skill's last attempt began by a
-- choice of the code 11, so a release below this one cannot choose for a profile that had such a
-- choice.

-- +goose Up

ALTER TABLE engine_choices
    DROP CONSTRAINT engine_choices_reason_code_check,
    ADD CONSTRAINT engine_choices_reason_code_check CHECK (reason_code BETWEEN 0 AND 11),
    ADD COLUMN goal_area text CHECK (char_length(goal_area) BETWEEN 1 AND 64),
    ADD COLUMN goal_skill text CHECK (char_length(goal_skill) BETWEEN 1 AND 512),
    ADD CONSTRAINT engine_choices_goal_item
        CHECK (num_nonnulls(goal_area, goal_skill) = CASE WHEN reason_code = 11 THEN 1 ELSE 0 END),
    ADD COLUMN across_choices bigint CHECK (across_choices >= 0);
