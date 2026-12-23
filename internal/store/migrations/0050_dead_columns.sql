-- What no code reads or writes any more goes: the solving mode and "ask before showing" of a
-- profile, the time of the techniques given at a solving step, the end of an essay with its marks
-- and the source of its words, a letter's count of essays, and the code, the form and the scans of
-- a parent's consent, with the trigger that kept a scan's term. The checks and the index on a
-- column go with it.
-- contract: the release before this one, which still serves while this runs, names none of these
-- columns and not the table of the scans in any statement, and reads every row by the names of its
-- columns; it writes none of them, so each takes its default or nothing.

-- +goose Up

-- Every table first, in the order a learning request takes them: taken one by one as they are
-- altered, they could meet a request of the release still serving in a deadlock.
LOCK TABLE profiles, consents, consent_forms, attempts, submissions, portrait_letters IN ACCESS EXCLUSIVE MODE;

-- The table of the scans is the one record of whose each scan is and when its term ends, so it goes
-- only empty: while it names a scan, the operator erases the scan and its row first.
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM consent_forms) THEN
        RAISE EXCEPTION 'consent_forms still names scans of parents'' forms: erase them in their bucket and delete their rows, then migrate again'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;
-- +goose StatementEnd

-- What a release that still knew essays wrote while the one without them rolled out: without the
-- column of its end, such a submission would read as one of a verdict.
DELETE FROM submissions WHERE essay_end IS NOT NULL;

ALTER TABLE submissions
    DROP COLUMN essay_end,
    DROP COLUMN marks,
    DROP COLUMN words_source;

ALTER TABLE portrait_letters DROP COLUMN essay_count;

ALTER TABLE profiles
    DROP COLUMN default_mode,
    DROP COLUMN ask_before_showing;

ALTER TABLE attempts DROP COLUMN step_techniques_at;

DROP TRIGGER consents_form_kept ON consents;

DROP FUNCTION consent_form_kept();

DROP TABLE consent_forms;

ALTER TABLE consents
    DROP COLUMN request_code,
    DROP COLUMN form_state;
