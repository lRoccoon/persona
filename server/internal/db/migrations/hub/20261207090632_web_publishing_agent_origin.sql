-- Web publishing Agent session origin tracking (#25197):
-- records origin kind, computer, session, title snapshot, and linked task (to-do)
-- on both drafts and published artifacts, and binds auto-update strictly by source_kind.
-- Expand-only ordinary migration: adds columns with defaults and updates enum CHECKs NOT VALID.

ALTER TABLE published_artifact_drafts
    ADD COLUMN IF NOT EXISTS source_machine_name  TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_session_title TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_todo_id       TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_todo_title    TEXT NOT NULL DEFAULT '';

-- published_artifact_drafts.source_kind (assistantwire.ArtifactSourceKind):
-- 'owner_upload', 'assistant_tool', 'agent_session'.
ALTER TABLE published_artifact_drafts
    DROP CONSTRAINT IF EXISTS published_artifact_drafts_source_kind_check,
    ADD CONSTRAINT published_artifact_drafts_source_kind_check
        CHECK (source_kind IN ('owner_upload', 'assistant_tool', 'agent_session')) NOT VALID;

ALTER TABLE published_artifacts
    ADD COLUMN IF NOT EXISTS source_kind            TEXT NOT NULL DEFAULT 'owner_upload',
    ADD COLUMN IF NOT EXISTS source_manager         TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_machine         TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_machine_name    TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_session         TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_session_title   TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_todo_id         TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_todo_title      TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS auto_update_source_kind TEXT NOT NULL DEFAULT '';

-- published_artifacts.source_kind (assistantwire.ArtifactSourceKind):
-- 'owner_upload', 'assistant_tool', 'agent_session'.
ALTER TABLE published_artifacts
    DROP CONSTRAINT IF EXISTS published_artifacts_source_kind_check,
    ADD CONSTRAINT published_artifacts_source_kind_check
        CHECK (source_kind IN ('owner_upload', 'assistant_tool', 'agent_session')) NOT VALID;

-- published_artifacts.auto_update_source_kind: '' (unbound or legacy pre-migration assistant row),
-- 'assistant_tool' (assistantwire.ArtifactSourceAssistantTool), or 'agent_session' (assistantwire.ArtifactSourceAgentSession).
ALTER TABLE published_artifacts
    DROP CONSTRAINT IF EXISTS published_artifacts_auto_update_source_kind_check,
    ADD CONSTRAINT published_artifacts_auto_update_source_kind_check
        CHECK (auto_update_source_kind IN ('', 'assistant_tool', 'agent_session')) NOT VALID;

-- published_artifact_versions.by_kind (server/internal/db/artifacts.go):
-- 'owner', 'assistant_confirmed', 'assistant_auto', 'agent_confirmed', 'agent_auto', 'restore'.
ALTER TABLE published_artifact_versions
    DROP CONSTRAINT IF EXISTS published_artifact_versions_by_kind_check,
    ADD CONSTRAINT published_artifact_versions_by_kind_check
        CHECK (by_kind IN ('owner', 'assistant_confirmed', 'assistant_auto', 'agent_confirmed', 'agent_auto', 'restore')) NOT VALID;
