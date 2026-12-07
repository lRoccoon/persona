-- Widen session_attribution_audit.actor_kind CHECK (20261206120000_delegated_share_claims.sql)
-- to record single-owner self-claims of unattributed Agent sessions from an enrolled owner device.
ALTER TABLE session_attribution_audit
    DROP CONSTRAINT IF EXISTS session_attribution_audit_actor_kind_check,
    ADD CONSTRAINT session_attribution_audit_actor_kind_check
        CHECK (actor_kind IN ('admin', 'candidate_device', 'owner_self_claim')) NOT VALID;
