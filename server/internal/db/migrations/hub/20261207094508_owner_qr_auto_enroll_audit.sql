-- Record automatic single-owner enrollment of QR-approved browser credentials,
-- including the approving enrolled device credential ID.
ALTER TABLE owner_enrollment_audit
    DROP CONSTRAINT IF EXISTS owner_enrollment_audit_action_check,
    ADD CONSTRAINT owner_enrollment_audit_action_check
        CHECK (action IN ('subject_created', 'subject_renamed', 'enrolled', 'auto_enrolled', 'enrollment_confirmed', 'credential_revoked')) NOT VALID;

ALTER TABLE owner_enrollment_audit
    ADD COLUMN IF NOT EXISTS approving_credential_id text NOT NULL DEFAULT '';
