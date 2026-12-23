-- A consent asked anew when a new version of its text asks it: each consent that a later one replaced
-- while the profile lives, with its version and its time, and each refusal, beside the consent in
-- force in consents. And every version of a text the owner accepted, not the first alone.
-- contract: the release before this one writes no answer here, and one row of each text an account,
-- which the longer key takes; it reads every version accepted into its export, as this one does.

-- +goose Up

CREATE TABLE consent_answers (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    profile_id uuid NOT NULL REFERENCES profiles (id) ON DELETE CASCADE,
    giver text NOT NULL CHECK (giver IN ('parent', 'learner')),
    text_version integer CHECK (text_version >= 1),
    consented boolean NOT NULL,
    answered_at timestamptz NOT NULL
);

CREATE INDEX consent_answers_profile ON consent_answers (profile_id, answered_at);

ALTER TABLE account_texts
    DROP CONSTRAINT account_texts_pkey,
    ADD PRIMARY KEY (account_id, text_id, version);
