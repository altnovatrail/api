-- A parent's consent is the owner's mark under parent-consent, confirmed at once with the method
-- "owner_statement": it has no code of a request and no form. The checks that a parent's consent
-- has both go, in the place of checks that a code and a form are a parent's alone, and the trigger
-- that gives a consent written with no giver its giver by its subject gives it no code and no form
-- either. The columns of the code and the form and the table of the scans stay while a release
-- that reads them may still serve.
-- contract: the release before this one names the giver, the code and the form of every consent it
-- writes, and writes none that the dropped checks would have refused; it reads a parent's consent
-- with no code or form as one with an empty code and no state of its form, as it gives them.

-- +goose Up

-- +goose StatementBegin
DO $$
DECLARE
    name text;
BEGIN
    FOR name IN
        SELECT conname FROM pg_constraint
        WHERE conrelid = 'consents'::regclass AND contype = 'c'
            AND (pg_get_constraintdef(oid) LIKE '%request_code IS NOT NULL%'
                OR pg_get_constraintdef(oid) LIKE '%form_state IS NOT NULL%')
    LOOP
        EXECUTE format('ALTER TABLE consents DROP CONSTRAINT %I', name);
    END LOOP;
END
$$;
-- +goose StatementEnd

ALTER TABLE consents
    ADD CONSTRAINT consents_code_of_parent CHECK (request_code IS NULL OR giver = 'parent'),
    ADD CONSTRAINT consents_form_of_parent CHECK (form_state IS NULL OR giver = 'parent');

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION consent_defaults() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.giver IS NULL THEN
        NEW.giver := CASE WHEN NEW.subject = 'adult' THEN 'owner' ELSE 'parent' END;
    END IF;
    IF NEW.subject = 'child' AND NEW.applied IS NULL THEN
        NEW.applied := 13;
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
