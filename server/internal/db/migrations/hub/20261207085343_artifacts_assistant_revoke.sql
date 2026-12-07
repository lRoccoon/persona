-- Widen published_artifacts.revoked_by_kind CHECK (20261207044518_web_publishing_checks.sql)
-- to record assistant-initiated takedowns from the originating conversation (DB.RevokeArtifactByAssistant).
ALTER TABLE published_artifacts
    DROP CONSTRAINT IF EXISTS published_artifacts_revoked_by_kind_check,
    ADD CONSTRAINT published_artifacts_revoked_by_kind_check
        CHECK (revoked_by_kind IN ('', 'owner', 'admin', 'assistant')) NOT VALID;
