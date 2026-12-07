-- Value and shape checks for the web publishing tables (20261206223000_web_publishing.sql), the ones
-- scripts/ci/migration_enum_check.py asks of every enum-like text column and JSON column
-- (docs/plans/plan-typed-core.md, step P9). Each CHECK allows exactly what the code writes; the code spells these
-- values as literals, so the functions that write them are named instead of constants.
-- NOT VALID enforces inserts and updates without scanning existing rows.
--
-- published_artifacts.revoked_by_kind (server/internal/db/artifacts.go): '' while live (the column default, and
-- DB.RepublishArtifactForOwner clears it), 'owner' (DB.RevokeArtifactForOwner), 'admin' (DB.AdminRevokeArtifact).
ALTER TABLE published_artifacts
    DROP CONSTRAINT IF EXISTS published_artifacts_revoked_by_kind_check,
    ADD CONSTRAINT published_artifacts_revoked_by_kind_check
        CHECK (revoked_by_kind IN ('', 'owner', 'admin')) NOT VALID;

-- manifest_json is the site's file list, a JSON array of assistantwire.ArtifactFileEntry: the hub marshals the
-- validated entries (server/internal/hub/artifacts_bundle.go, never empty) for a draft, and publishing, auto-update
-- and restore copy that array into published_artifacts and published_artifact_versions.
ALTER TABLE published_artifacts
    DROP CONSTRAINT IF EXISTS published_artifacts_manifest_json_shape,
    ADD CONSTRAINT published_artifacts_manifest_json_shape
        CHECK (jsonb_typeof(manifest_json) = 'array') NOT VALID;

-- published_artifact_versions.by_kind (server/internal/db/artifacts.go): 'owner' (the column default, and
-- DB.PublishArtifactDraft for an owner's draft), 'assistant_confirmed' (DB.PublishArtifactDraft for an
-- 'assistant_tool' draft), 'assistant_auto' (DB.AutoUpdateArtifact), 'restore' (DB.RestoreArtifactVersionForOwnerCred).
ALTER TABLE published_artifact_versions
    DROP CONSTRAINT IF EXISTS published_artifact_versions_by_kind_check,
    ADD CONSTRAINT published_artifact_versions_by_kind_check
        CHECK (by_kind IN ('owner', 'assistant_confirmed', 'assistant_auto', 'restore')) NOT VALID;

ALTER TABLE published_artifact_versions
    DROP CONSTRAINT IF EXISTS published_artifact_versions_manifest_json_shape,
    ADD CONSTRAINT published_artifact_versions_manifest_json_shape
        CHECK (jsonb_typeof(manifest_json) = 'array') NOT VALID;

-- published_artifact_drafts.source_kind (server/internal/hub): 'owner_upload' (Hub.createArtifactDraft, an upload in
-- the web app) and 'assistant_tool' (Hub.busArtifactsDraftSubmit, a draft the assistant submits).
ALTER TABLE published_artifact_drafts
    DROP CONSTRAINT IF EXISTS published_artifact_drafts_source_kind_check,
    ADD CONSTRAINT published_artifact_drafts_source_kind_check
        CHECK (source_kind IN ('owner_upload', 'assistant_tool')) NOT VALID;

ALTER TABLE published_artifact_drafts
    DROP CONSTRAINT IF EXISTS published_artifact_drafts_manifest_json_shape,
    ADD CONSTRAINT published_artifact_drafts_manifest_json_shape
        CHECK (jsonb_typeof(manifest_json) = 'array') NOT VALID;

-- warnings_json is a JSON array of assistantwire.ArtifactWarning, or JSON null: the hub marshals a nil slice when a
-- site has no warning, and DB.CreateArtifactDraft only replaces an empty value with [].
ALTER TABLE published_artifact_drafts
    DROP CONSTRAINT IF EXISTS published_artifact_drafts_warnings_json_shape,
    ADD CONSTRAINT published_artifact_drafts_warnings_json_shape
        CHECK (jsonb_typeof(warnings_json) IN ('array', 'null')) NOT VALID;

-- interaction_binding_json is a marshalled db.ArtifactInteractionBinding (DB.BindArtifactDraftInteraction), an
-- object; the column default is {}.
ALTER TABLE published_artifact_drafts
    DROP CONSTRAINT IF EXISTS published_artifact_drafts_interaction_binding_json_shape,
    ADD CONSTRAINT published_artifact_drafts_interaction_binding_json_shape
        CHECK (jsonb_typeof(interaction_binding_json) = 'object') NOT VALID;
