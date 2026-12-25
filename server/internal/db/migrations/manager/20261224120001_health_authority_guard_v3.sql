-- Expand-only v3 Health authority write guard: adds 'health.offline_cache' to the protected settings set.
-- Previous v1 and v2 migrations stay frozen; the Manager startup installer switches named triggers to v3.

CREATE OR REPLACE FUNCTION health_authority_setting_protected_v3(candidate text) RETURNS boolean
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT candidate IN (
        'health.intake',
        'health.items',
        'health.intake.water_reminder',
        'health.intake.water_import',
        'health.archive',
        'health.offline_cache',
        'health.training_chat',
        'health.main_chat'
    ) OR left(candidate, length('health.workout.receipt.')) = 'health.workout.receipt.';
$$;

CREATE OR REPLACE FUNCTION health_authority_write_guard_v3() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    authority_state text;
    setting_key text;
    host_chat boolean := false;
BEGIN
    IF TG_TABLE_NAME = 'settings' THEN
        IF TG_OP = 'DELETE' THEN
            setting_key := OLD.key;
        ELSE
            setting_key := NEW.key;
        END IF;
        IF TG_OP = 'UPDATE' AND OLD.key IS DISTINCT FROM NEW.key THEN
            IF NOT (health_authority_setting_protected_v3(OLD.key) OR health_authority_setting_protected_v3(NEW.key)) THEN
                RETURN NEW;
            END IF;
        ELSIF NOT health_authority_setting_protected_v3(setting_key) THEN
            RETURN CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
        END IF;

        host_chat := current_setting('persona.health_host_chat_write', true) = 'on'
            AND TG_OP IN ('INSERT', 'UPDATE')
            AND NEW.key IN ('health.training_chat', 'health.main_chat')
            AND (TG_OP <> 'UPDATE' OR OLD.key IN ('health.training_chat', 'health.main_chat'));
    END IF;

    SELECT state INTO authority_state
    FROM health_authority
    WHERE singleton = 1
    FOR KEY SHARE;

    IF NOT FOUND THEN
        RAISE EXCEPTION 'health authority row is missing'
            USING ERRCODE = '55000', DETAIL = 'The Manager database has no health_authority singleton.';
    END IF;

    IF authority_state = 'LEGACY' THEN
        RETURN CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
    END IF;

    IF host_chat AND authority_state = 'CLAIMED' THEN
        RETURN CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
    END IF;

    RAISE EXCEPTION 'health legacy writes are closed while authority is %', authority_state
        USING ERRCODE = '42501', DETAIL = 'Freeze or CLAIMED authority rejects old Health business writes.';
END;
$$;
