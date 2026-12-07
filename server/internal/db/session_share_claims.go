package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/devicewire"
)

const (
	// Actor kinds recorded in session_attribution_audit.actor_kind.
	AttributionActorAdmin           = "admin"
	AttributionActorCandidateDevice = "candidate_device"
	AttributionActorOwnerSelfClaim  = "owner_self_claim"

	// Standard audit reasons for owner-confirmed session attribution.
	AttributionReasonCandidateConfirmed = "candidate_confirmed"
	AttributionReasonOwnerSelfClaimed   = "owner_self_claimed"
)

// SessionAttributionAudit is one append-only session ownership attribution or
// claim audit entry. Raw administrator session hashes are deliberately omitted
// from JSON serialization.
type SessionAttributionAudit struct {
	AuditID         string    `json:"audit_id"`
	Machine         string    `json:"machine_id"`
	SessionID       string    `json:"session_id"`
	Issuer          string    `json:"-"`
	Subject         string    `json:"owner_subject"`
	ActorKind       string    `json:"actor_kind"`
	CredentialID    string    `json:"credential_id,omitempty"`
	BindingRevision int64     `json:"binding_revision,omitempty"`
	Reason          string    `json:"reason"`
	CreatedAt       time.Time `json:"created_at"`
}

var (
	ErrClaimNotFound = errors.New("claim candidate not found")
	ErrClaimChanged  = errors.New("claim candidate changed")
)

// SessionShareClaimCandidate is a pending-claim sharing candidate recorded for
// a newly created delegated Agent session. It never grants sharing rights until
// confirmed by the candidate's own enrolled device via ConfirmSessionClaim.
type SessionShareClaimCandidate struct {
	Machine          string
	SessionID        string
	Issuer           string
	CandidateSubject string
	Incarnation      string
	Generation       string
	CreationID       string
	RecordedAt       time.Time
}

// ShareDelegationTurn is a hub-stored short-lived turn token minted when an
// enrolled owner device sends a direct human message into an assistant chat.
type ShareDelegationTurn struct {
	ManagerID           string
	ConversationMachine string
	ConversationSession string
	ClientMsgID         string
	Issuer              string
	CredentialID        string
	OwnerSubject        string
	BindingRevision     int64
	AdmissionID         string
	MaxClaims           int
	ExpiresAt           time.Time
}

// ShareDelegationTurnIdentity is the live-verified owner identity returned by
// VerifyShareDelegationTurn.
type ShareDelegationTurnIdentity struct {
	Issuer          string
	CredentialID    string
	OwnerSubject    string
	BindingRevision int64
	AdmissionID     string
}

// TaskPlanShareOrigin records the verified owner who originated a task plan so
// another owner clicking Start on that plan card cannot claim its sessions.
type TaskPlanShareOrigin struct {
	PlanID       string
	Issuer       string
	OwnerSubject string
	CreatedAt    time.Time
}

func shareDelegationHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// BeginSessionCreationCandidate records a pending-claim creation intent in
// session_share_claim_intents (physically isolated from session_creation_intents).
func (d *DB) BeginSessionCreationCandidate(ctx context.Context, machine string, caller devicewire.Caller, authority devicewire.ShareAuthority) (SessionCreationIntent, error) {
	var intent SessionCreationIntent
	if caller.Kind != devicewire.CallerKindDevice || caller.OwnerSubject == "" || caller.Issuer == "" ||
		caller.Issuer != authority.Issuer || machine != authority.Machine || authority.Generation == "" {
		return intent, ErrOwnerAdmission
	}
	intent.CreationID, intent.Incarnation = rand.Text(), rand.Text()
	_, err := d.pool.Exec(ctx,
		`INSERT INTO session_share_claim_intents(creation_id,machine_id,issuer,candidate_subject,assignment_generation,incarnation)
		 VALUES($1,$2,$3,$4,$5,$6)`,
		intent.CreationID, machine, caller.Issuer, caller.OwnerSubject, authority.Generation, intent.Incarnation)
	return intent, err
}

// SessionShareClaimCandidate reads the pending-claim candidate for (machine, session), or nil if none exists.
func (d *DB) SessionShareClaimCandidate(ctx context.Context, machine, session string) (*SessionShareClaimCandidate, error) {
	var c SessionShareClaimCandidate
	err := d.pool.QueryRow(ctx,
		`SELECT machine_id,session_id,issuer,candidate_subject::text,incarnation,assignment_generation,creation_id,recorded_at
		 FROM session_share_claim_candidates WHERE machine_id=$1 AND session_id=$2`,
		machine, session).Scan(&c.Machine, &c.SessionID, &c.Issuer, &c.CandidateSubject, &c.Incarnation, &c.Generation, &c.CreationID, &c.RecordedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// AdminSessionClaimCandidates returns bounded pending-claim candidate rows for
// one authority (optionally narrowed to a single machine) in a single query,
// excluding sessions that already have immutable ownership.
func (d *DB) AdminSessionClaimCandidates(ctx context.Context, issuer, machine string) ([]SessionShareClaimCandidate, error) {
	if issuer == "" {
		return []SessionShareClaimCandidate{}, nil
	}
	var (
		rows pgx.Rows
		err  error
	)
	if machine != "" {
		rows, err = d.pool.Query(ctx,
			`SELECT c.machine_id,c.session_id,c.issuer,c.candidate_subject::text,c.incarnation,c.assignment_generation,c.creation_id,c.recorded_at
			 FROM session_share_claim_candidates c
			 WHERE c.issuer=$1 AND c.machine_id=$2
			   AND NOT EXISTS (SELECT 1 FROM session_share_ownership o WHERE o.machine_id=c.machine_id AND o.session_id=c.session_id)
			 ORDER BY c.recorded_at DESC, c.session_id
			 LIMIT 5000`, issuer, machine)
	} else {
		rows, err = d.pool.Query(ctx,
			`SELECT c.machine_id,c.session_id,c.issuer,c.candidate_subject::text,c.incarnation,c.assignment_generation,c.creation_id,c.recorded_at
			 FROM session_share_claim_candidates c
			 WHERE c.issuer=$1
			   AND NOT EXISTS (SELECT 1 FROM session_share_ownership o WHERE o.machine_id=c.machine_id AND o.session_id=c.session_id)
			 ORDER BY c.recorded_at DESC, c.machine_id, c.session_id
			 LIMIT 5000`, issuer)
	}
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SessionShareClaimCandidate, error) {
		var c SessionShareClaimCandidate
		err := r.Scan(&c.Machine, &c.SessionID, &c.Issuer, &c.CandidateSubject, &c.Incarnation, &c.Generation, &c.CreationID, &c.RecordedAt)
		return c, err
	})
}

// ConfirmSessionClaim atomically promotes a pending-claim candidate to immutable
// session_share_ownership with a candidate_device audit row, serialized against
// AttributeSession via the same session advisory lock.
func (d *DB) ConfirmSessionClaim(ctx context.Context, machine, session string, caller devicewire.Caller, authority devicewire.ShareAuthority, incarnation, checkpoint string) (SessionShareOwnership, error) {
	var o SessionShareOwnership
	if caller.Kind != devicewire.CallerKindDevice || caller.Issuer == "" || caller.OwnerSubject == "" ||
		caller.CredentialID == "" || caller.BindingRevision < 1 ||
		authority.Issuer != caller.Issuer || authority.Machine != machine || authority.Generation == "" ||
		incarnation == "" || checkpoint == "" {
		return o, ErrOwnerAdmission
	}
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, machine+"/"+session); err != nil {
			return err
		}
		var owned bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM session_share_ownership WHERE machine_id=$1 AND session_id=$2)`, machine, session).Scan(&owned); err != nil {
			return err
		}
		if owned {
			return ErrEnrollmentConflict
		}
		var cand SessionShareClaimCandidate
		err := tx.QueryRow(ctx,
			`SELECT machine_id,session_id,issuer,candidate_subject::text,incarnation,assignment_generation,creation_id
			 FROM session_share_claim_candidates WHERE machine_id=$1 AND session_id=$2 FOR UPDATE`,
			machine, session).Scan(&cand.Machine, &cand.SessionID, &cand.Issuer, &cand.CandidateSubject, &cand.Incarnation, &cand.Generation, &cand.CreationID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrClaimNotFound
		}
		if err != nil {
			return err
		}
		if cand.Issuer != caller.Issuer || cand.CandidateSubject != caller.OwnerSubject {
			return ErrClaimNotFound
		}
		if cand.Generation != authority.Generation || cand.Incarnation != incarnation {
			return ErrClaimChanged
		}
		var auditID string
		if err := tx.QueryRow(ctx,
			`INSERT INTO session_attribution_audit(machine,session_id,issuer,subject,administrator,reason,checkpoint_digest,actor_kind,credential_id,binding_revision)
			 VALUES($1,$2,$3,$4,'',$5,$6,$7,$8,$9) RETURNING id::text`,
			machine, session, cand.Issuer, cand.CandidateSubject, AttributionReasonCandidateConfirmed, checkpoint, AttributionActorCandidateDevice, string(caller.CredentialID), caller.BindingRevision).Scan(&auditID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO session_share_ownership(machine_id,session_id,issuer,owner_subject,incarnation,assignment_generation,creation_id,audit_id)
			 VALUES($1,$2,$3,$4,$5,$6,$7,$8)`,
			machine, session, cand.Issuer, cand.CandidateSubject, cand.Incarnation, cand.Generation, cand.CreationID, auditID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM session_share_claim_candidates WHERE machine_id=$1 AND session_id=$2`, machine, session); err != nil {
			return err
		}
		o = SessionShareOwnership{
			Machine:     machine,
			SessionID:   session,
			Issuer:      cand.Issuer,
			Subject:     cand.CandidateSubject,
			Incarnation: cand.Incarnation,
			Generation:  cand.Generation,
			Revision:    1,
			AuditID:     auditID,
		}
		return nil
	})
	return o, err
}

// ConfirmOwnerSelfClaim atomically binds an unattributed Agent session to the
// sole hub owner's subject after sanitized preview confirmation from an enrolled
// device, writing an owner_self_claim audit row. Serialized against
// AttributeSession and ConfirmSessionClaim via the same session advisory lock.
func (d *DB) ConfirmOwnerSelfClaim(ctx context.Context, machine, session string, caller devicewire.Caller, authority devicewire.ShareAuthority, incarnation, checkpoint string) (SessionShareOwnership, error) {
	var o SessionShareOwnership
	if caller.Kind != devicewire.CallerKindDevice || !caller.SingleOwnerSelfClaim ||
		caller.Issuer == "" || caller.OwnerSubject == "" ||
		caller.CredentialID == "" || caller.BindingRevision < 1 ||
		authority.Issuer != caller.Issuer || authority.Machine != machine || authority.Generation == "" ||
		incarnation == "" || checkpoint == "" {
		return o, ErrOwnerAdmission
	}
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, machine+"/"+session); err != nil {
			return err
		}
		var owned bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM session_share_ownership WHERE machine_id=$1 AND session_id=$2)`, machine, session).Scan(&owned); err != nil {
			return err
		}
		if owned {
			return ErrEnrollmentConflict
		}
		var hasCandidate bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM session_share_claim_candidates WHERE machine_id=$1 AND session_id=$2)`, machine, session).Scan(&hasCandidate); err != nil {
			return err
		}
		if hasCandidate {
			return ErrClaimChanged
		}
		var auditID string
		if err := tx.QueryRow(ctx,
			`INSERT INTO session_attribution_audit(machine,session_id,issuer,subject,administrator,reason,checkpoint_digest,actor_kind,credential_id,binding_revision)
			 VALUES($1,$2,$3,$4,'',$5,$6,$7,$8,$9) RETURNING id::text`,
			machine, session, caller.Issuer, caller.OwnerSubject, AttributionReasonOwnerSelfClaimed, checkpoint, AttributionActorOwnerSelfClaim, string(caller.CredentialID), caller.BindingRevision).Scan(&auditID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO session_share_ownership(machine_id,session_id,issuer,owner_subject,incarnation,assignment_generation,audit_id)
			 VALUES($1,$2,$3,$4,$5,$6,$7)`,
			machine, session, caller.Issuer, caller.OwnerSubject, incarnation, authority.Generation, auditID); err != nil {
			return err
		}
		o = SessionShareOwnership{
			Machine:     machine,
			SessionID:   session,
			Issuer:      caller.Issuer,
			Subject:     caller.OwnerSubject,
			Incarnation: incarnation,
			Generation:  authority.Generation,
			Revision:    1,
			AuditID:     auditID,
		}
		return nil
	})
	return o, err
}

// AdminSessionAttributionAudits returns bounded recent session attribution and
// self-claim audit rows for issuer (optionally filtered to one machine), ordered
// newest first.
func (d *DB) AdminSessionAttributionAudits(ctx context.Context, issuer, machine string) ([]SessionAttributionAudit, error) {
	if issuer == "" {
		return []SessionAttributionAudit{}, nil
	}
	var (
		rows pgx.Rows
		err  error
	)
	if machine != "" {
		rows, err = d.pool.Query(ctx,
			`SELECT id::text,machine,session_id,issuer,subject::text,actor_kind,credential_id,binding_revision,reason,created_at
			 FROM session_attribution_audit
			 WHERE issuer=$1 AND machine=$2
			 ORDER BY created_at DESC, id DESC
			 LIMIT 100`, issuer, machine)
	} else {
		rows, err = d.pool.Query(ctx,
			`SELECT id::text,machine,session_id,issuer,subject::text,actor_kind,credential_id,binding_revision,reason,created_at
			 FROM session_attribution_audit
			 WHERE issuer=$1
			 ORDER BY created_at DESC, id DESC
			 LIMIT 100`, issuer)
	}
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SessionAttributionAudit, error) {
		var a SessionAttributionAudit
		err := r.Scan(&a.AuditID, &a.Machine, &a.SessionID, &a.Issuer, &a.Subject, &a.ActorKind, &a.CredentialID, &a.BindingRevision, &a.Reason, &a.CreatedAt)
		return a, err
	})
}

// PutTaskPlanShareOrigin records the verified owner who originated a task plan.
func (d *DB) PutTaskPlanShareOrigin(ctx context.Context, planID, issuer, ownerSubject string) error {
	if planID == "" || issuer == "" || ownerSubject == "" {
		return nil
	}
	_, err := d.pool.Exec(ctx,
		`INSERT INTO task_plan_share_origins(plan_id,issuer,owner_subject)
		 VALUES($1,$2,$3) ON CONFLICT(plan_id) DO NOTHING`,
		planID, issuer, ownerSubject)
	return err
}

// TaskPlanShareOrigin reads the recorded owner origin for planID, or nil if none was recorded.
func (d *DB) TaskPlanShareOrigin(ctx context.Context, planID string) (*TaskPlanShareOrigin, error) {
	if planID == "" {
		return nil, nil
	}
	var o TaskPlanShareOrigin
	err := d.pool.QueryRow(ctx,
		`SELECT plan_id,issuer,owner_subject::text,created_at FROM task_plan_share_origins WHERE plan_id=$1`,
		planID).Scan(&o.PlanID, &o.Issuer, &o.OwnerSubject, &o.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// PutShareDelegationTurn stores the SHA-256 hash of a center-hub-minted turn token.
func (d *DB) PutShareDelegationTurn(ctx context.Context, rawToken string, turn ShareDelegationTurn) error {
	if rawToken == "" || turn.ManagerID == "" || turn.ConversationMachine == "" || turn.ConversationSession == "" ||
		turn.ClientMsgID == "" || turn.Issuer == "" || turn.CredentialID == "" || turn.OwnerSubject == "" ||
		turn.BindingRevision < 1 || turn.AdmissionID == "" {
		return ErrOwnerAdmission
	}
	maxClaims := turn.MaxClaims
	if maxClaims <= 0 {
		maxClaims = 16
	}
	_, _ = d.pool.Exec(ctx, `DELETE FROM share_delegation_turns WHERE expires_at <= now() - interval '1 hour'`)
	_, err := d.pool.Exec(ctx,
		`INSERT INTO share_delegation_turns(token_hash,manager_id,conversation_machine_id,conversation_session_id,client_msg_id,issuer,credential_id,owner_subject,binding_revision,admission_id,max_claims,expires_at)
		 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		shareDelegationHash(rawToken), turn.ManagerID, turn.ConversationMachine, turn.ConversationSession,
		turn.ClientMsgID, turn.Issuer, turn.CredentialID, turn.OwnerSubject, turn.BindingRevision,
		turn.AdmissionID, maxClaims, turn.ExpiresAt)
	return err
}

// RevokeShareDelegationTurn invalidates a turn token when message delivery did not complete.
func (d *DB) RevokeShareDelegationTurn(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	_, err := d.pool.Exec(ctx,
		`UPDATE share_delegation_turns SET revoked_at=now() WHERE token_hash=$1 AND revoked_at IS NULL`,
		shareDelegationHash(rawToken))
	return err
}

// VerifyShareDelegationTurn atomically checks turn-token binding, expiry, revocation,
// max_claims replay limit, AND live device_tokens FOR SHARE + owner_bindings liveness.
func (d *DB) VerifyShareDelegationTurn(ctx context.Context, rawToken, managerID, convMachine, convSession, clientMsgID, issuer string) (ShareDelegationTurnIdentity, bool, error) {
	var out ShareDelegationTurnIdentity
	if rawToken == "" || managerID == "" || convMachine == "" || convSession == "" || clientMsgID == "" || issuer == "" {
		return out, false, nil
	}
	hash := shareDelegationHash(rawToken)
	verified := false
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var row struct {
			managerID, convMachine, convSession, clientMsgID string
			issuer, credID, ownerSubject, admissionID        string
			bindingRev                                       int64
			claimCount, maxClaims                            int
			active                                           bool
		}
		err := tx.QueryRow(ctx,
			`SELECT manager_id,conversation_machine_id,conversation_session_id,client_msg_id,
			        issuer,credential_id,owner_subject::text,binding_revision,admission_id,
			        claim_count,max_claims,(revoked_at IS NULL AND expires_at > now())
			 FROM share_delegation_turns WHERE token_hash=$1 FOR UPDATE`,
			hash).Scan(
			&row.managerID, &row.convMachine, &row.convSession, &row.clientMsgID,
			&row.issuer, &row.credID, &row.ownerSubject, &row.bindingRev, &row.admissionID,
			&row.claimCount, &row.maxClaims, &row.active)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !row.active || row.claimCount >= row.maxClaims ||
			row.managerID != managerID || row.convMachine != convMachine ||
			row.convSession != convSession || row.clientMsgID != clientMsgID ||
			row.issuer != issuer {
			return nil
		}
		var role, kind string
		err = tx.QueryRow(ctx,
			`SELECT role,kind FROM device_tokens WHERE id=$1 AND revoked_at IS NULL FOR SHARE`,
			row.credID).Scan(&role, &kind)
		if errors.Is(err, pgx.ErrNoRows) || !ordinaryOwnerCredential(role, kind) {
			return nil
		}
		if err != nil {
			return err
		}
		binding, err := bindingIn(ctx, tx, issuer, row.credID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if binding.Subject == nil || binding.Revoked || *binding.Subject != row.ownerSubject || binding.Revision != row.bindingRev {
			return nil
		}
		tag, err := tx.Exec(ctx,
			`UPDATE share_delegation_turns SET claim_count = claim_count + 1
			 WHERE token_hash=$1 AND claim_count < max_claims AND revoked_at IS NULL AND expires_at > now()`,
			hash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return nil
		}
		out = ShareDelegationTurnIdentity{
			Issuer:          row.issuer,
			CredentialID:    row.credID,
			OwnerSubject:    row.ownerSubject,
			BindingRevision: row.bindingRev,
			AdmissionID:     row.admissionID,
		}
		verified = true
		return nil
	})
	return out, verified, err
}

// SharePlanStartGrant is a one-time, short-lived center-hub grant minted when
// an enrolled owner device personally taps Start on a task plan card (Step 2).
type SharePlanStartGrant struct {
	RawToken        string
	ManagerID       string
	PlanID          string
	TaskIndex       int
	TodoID          string
	Issuer          string
	CredentialID    string
	OwnerSubject    string
	BindingRevision int64
	AdmissionID     string
	ExpiresAt       time.Time
}

// PutSharePlanStartGrants atomically persists the SHA-256 hashes of one-time
// plan-item grants issued for a single owner plan-card Start click.
func (d *DB) PutSharePlanStartGrants(ctx context.Context, grants []SharePlanStartGrant) error {
	if len(grants) == 0 {
		return nil
	}
	for _, g := range grants {
		if g.RawToken == "" || g.ManagerID == "" || g.PlanID == "" || g.TaskIndex < 0 || g.TodoID == "" ||
			g.Issuer == "" || g.CredentialID == "" || g.OwnerSubject == "" || g.BindingRevision < 1 || g.AdmissionID == "" {
			return ErrOwnerAdmission
		}
	}
	_, _ = d.pool.Exec(ctx, `DELETE FROM share_plan_start_grants WHERE expires_at <= now() - interval '1 hour'`)
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		for _, g := range grants {
			if _, err := tx.Exec(ctx,
				`INSERT INTO share_plan_start_grants(
				     token_hash,manager_id,plan_id,task_index,todo_id,
				     issuer,credential_id,owner_subject,binding_revision,admission_id,expires_at)
				 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
				shareDelegationHash(g.RawToken), g.ManagerID, g.PlanID, g.TaskIndex, g.TodoID,
				g.Issuer, g.CredentialID, g.OwnerSubject, g.BindingRevision, g.AdmissionID, g.ExpiresAt,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// ConsumeSharePlanStartGrant atomically validates and single-use consumes a
// Step 2 plan-item grant, performing live device revocation (device_tokens FOR
// SHARE) and owner_bindings liveness checks inside the same transaction.
func (d *DB) ConsumeSharePlanStartGrant(ctx context.Context, rawToken, managerID, planID string, taskIndex int, todoID, issuer, machineID string) (ShareDelegationTurnIdentity, bool, error) {
	var out ShareDelegationTurnIdentity
	if rawToken == "" || managerID == "" || planID == "" || taskIndex < 0 || todoID == "" || issuer == "" || machineID == "" {
		return out, false, nil
	}
	hash := shareDelegationHash(rawToken)
	verified := false
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var row struct {
			managerID, planID, todoID                 string
			taskIndex                                 int
			issuer, credID, ownerSubject, admissionID string
			bindingRev                                int64
			active                                    bool
		}
		err := tx.QueryRow(ctx,
			`SELECT manager_id,plan_id,task_index,todo_id,
			        issuer,credential_id,owner_subject::text,binding_revision,admission_id,
			        (consumed_at IS NULL AND expires_at > now())
			 FROM share_plan_start_grants WHERE token_hash=$1 FOR UPDATE`,
			hash).Scan(
			&row.managerID, &row.planID, &row.taskIndex, &row.todoID,
			&row.issuer, &row.credID, &row.ownerSubject, &row.bindingRev, &row.admissionID,
			&row.active)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !row.active || row.managerID != managerID || row.planID != planID ||
			row.taskIndex != taskIndex || row.todoID != todoID || row.issuer != issuer {
			return nil
		}
		var role, kind string
		err = tx.QueryRow(ctx,
			`SELECT role,kind FROM device_tokens WHERE id=$1 AND revoked_at IS NULL FOR SHARE`,
			row.credID).Scan(&role, &kind)
		if errors.Is(err, pgx.ErrNoRows) || !ordinaryOwnerCredential(role, kind) {
			return nil
		}
		if err != nil {
			return err
		}
		binding, err := bindingIn(ctx, tx, issuer, row.credID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if binding.Subject == nil || binding.Revoked || *binding.Subject != row.ownerSubject || binding.Revision != row.bindingRev {
			return nil
		}
		tag, err := tx.Exec(ctx,
			`UPDATE share_plan_start_grants
			 SET consumed_at=now(), consumed_machine_id=$2
			 WHERE token_hash=$1 AND consumed_at IS NULL AND expires_at > now()`,
			hash, machineID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return nil
		}
		out = ShareDelegationTurnIdentity{
			Issuer:          row.issuer,
			CredentialID:    row.credID,
			OwnerSubject:    row.ownerSubject,
			BindingRevision: row.bindingRev,
			AdmissionID:     row.admissionID,
		}
		verified = true
		return nil
	})
	return out, verified, err
}
