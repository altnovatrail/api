-- The journal of evidence gives up the rows of a module the image's index no longer names: a module
-- that left modules leaves every learner's data, its evidence too. A transaction names that module in
-- the setting api.gone_module, and its own delete of the module's rows passes; any other change of the
-- journal is refused as before, and the cascade of a profile's deletion passes as before.
-- contract: the release before this one sets no such setting and deletes no evidence of its own.

-- +goose Up
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION evidence_is_appended_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND pg_trigger_depth() > 1 THEN
        RETURN OLD;
    END IF;
    IF TG_OP = 'DELETE' AND OLD.module_id IS NOT NULL
        AND OLD.module_id = current_setting('api.gone_module', true) THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'the journal of evidence is only added to' USING ERRCODE = 'restrict_violation';
END
$$;
-- +goose StatementEnd
