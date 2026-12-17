-- The owner deactivates the account, with every profile in it, or one child's profile: when, kept
-- until the owner returns it, and the job deletes what is not returned 12 months after it. The
-- owner's profile is deactivated only with its account.
-- contract: no release before this one writes deactivated_at, which this migration adds, so every
-- row holds the check it adds; a release below this one lets a deactivated account or profile
-- learn until it is replaced, and the check refuses it nothing, since it writes no deactivation.

-- +goose Up

ALTER TABLE accounts ADD COLUMN deactivated_at timestamptz;

ALTER TABLE profiles
    ADD COLUMN deactivated_at timestamptz,
    ADD CONSTRAINT profiles_owner_not_deactivated CHECK (NOT owner OR deactivated_at IS NULL);
