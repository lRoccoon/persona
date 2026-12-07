package db

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

const (
	// OwnerEnrollmentActorAuto records automatic single-owner QR enrollment in
	// owner_enrollment_audit.administrator.
	OwnerEnrollmentActorAuto = "system:auto"

	// OwnerEnrollmentActionAutoEnrolled is the append-only audit action written
	// when a single-owner hub automatically enrolls a QR-approved web credential.
	OwnerEnrollmentActionAutoEnrolled = "auto_enrolled"
)

var ErrEnrollmentConflict = errors.New("enrollment conflict")
var ErrOwnerAdmission = errors.New("owner admission denied")

// OwnerEnrollmentAudit is one append-only audit entry from owner_enrollment_audit.
type OwnerEnrollmentAudit struct {
	AuditID               string    `json:"audit_id"`
	Issuer                string    `json:"-"`
	Subject               string    `json:"owner_subject"`
	CredentialID          string    `json:"credential_id,omitempty"`
	ApprovingCredentialID string    `json:"approving_credential_id,omitempty"`
	Revision              int64     `json:"revision"`
	Action                string    `json:"action"`
	Administrator         string    `json:"-"`
	Reason                string    `json:"reason"`
	CreatedAt             time.Time `json:"created_at"`
}

// OwnerAutoEnrollment records that CredentialID was automatically enrolled via
// QR browser sign-in approved by ApprovingCredentialID.
type OwnerAutoEnrollment struct {
	CredentialID          string
	ApprovingCredentialID string
	CreatedAt             time.Time
}

type OwnerSubject struct {
	Subject  string `json:"owner_subject"`
	Label    string `json:"label"`
	Revision int64  `json:"revision"`
}
type OwnerBinding struct {
	CredentialID string  `json:"credential_id"`
	Subject      *string `json:"owner_subject"`
	Revision     int64   `json:"binding_revision"`
	Revoked      bool    `json:"revoked"`
	Issuer       string  `json:"-"`
}

func (d *DB) OwnerSubjects(ctx context.Context, issuer string) ([]OwnerSubject, error) {
	rows, err := d.pool.Query(ctx, `SELECT subject::text, label, revision FROM owner_subjects WHERE issuer=$1 ORDER BY created_at, subject LIMIT 1000`, issuer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OwnerSubject, error) {
		var s OwnerSubject
		err := r.Scan(&s.Subject, &s.Label, &s.Revision)
		return s, err
	})
}
func (d *DB) CreateOwnerSubject(ctx context.Context, issuer, label, administrator, reason string) (OwnerSubject, error) {
	var s OwnerSubject
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if issuer == "" || administrator == "" || label == "" || len(label) > 120 || reason == "" || len(reason) > 1000 {
			return ErrEnrollmentConflict
		}
		if err := tx.QueryRow(ctx, `INSERT INTO owner_subjects(issuer,label) VALUES($1,$2) RETURNING subject::text,label,revision`, issuer, label).Scan(&s.Subject, &s.Label, &s.Revision); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO owner_enrollment_audit(issuer,subject,revision,action,administrator,reason) VALUES($1,$2,1,'subject_created',$3,$4)`, issuer, s.Subject, administrator, reason)
		return err
	})
	return s, err
}

// RenameOwnerSubject updates an owner subject's display label with optimistic
// revision checking and an append-only administrator audit record.
func (d *DB) RenameOwnerSubject(ctx context.Context, issuer, subject, label, administrator, reason string, expected int64) (OwnerSubject, error) {
	var s OwnerSubject
	label = strings.TrimSpace(label)
	reason = strings.TrimSpace(reason)
	if issuer == "" || subject == "" || administrator == "" || label == "" || len(label) > 120 || reason == "" || len(reason) > 1000 || expected < 1 {
		return s, ErrEnrollmentConflict
	}
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var current OwnerSubject
		if err := tx.QueryRow(ctx, `SELECT subject::text, label, revision FROM owner_subjects WHERE issuer=$1 AND subject::text=$2 FOR UPDATE`, issuer, subject).Scan(&current.Subject, &current.Label, &current.Revision); err != nil {
			return err
		}
		if current.Revision != expected {
			return ErrEnrollmentConflict
		}
		if err := tx.QueryRow(ctx, `UPDATE owner_subjects SET label=$3, revision=revision+1 WHERE issuer=$1 AND subject::text=$2 RETURNING subject::text, label, revision`, issuer, subject, label).Scan(&s.Subject, &s.Label, &s.Revision); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO owner_enrollment_audit(issuer,subject,revision,action,administrator,reason) VALUES($1,$2,$3,'subject_renamed',$4,$5)`, issuer, s.Subject, s.Revision, administrator, reason)
		return err
	})
	return s, err
}
func bindingIn(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, issuer, id string) (OwnerBinding, error) {
	var b OwnerBinding
	b.CredentialID = id
	err := q.QueryRow(ctx, `SELECT b.subject::text,COALESCE(b.revision,0),t.revoked_at IS NOT NULL OR b.retired_at IS NOT NULL,COALESCE(b.issuer,'')
 FROM device_tokens t LEFT JOIN owner_bindings b ON b.credential_id=t.id WHERE t.id=$1 AND (b.issuer IS NULL OR b.issuer=$2)`, id, issuer).Scan(&b.Subject, &b.Revision, &b.Revoked, &b.Issuer)
	return b, err
}
func (d *DB) OwnerBinding(ctx context.Context, issuer, id string) (OwnerBinding, error) {
	return bindingIn(ctx, d.pool, issuer, id)
}

// OwnerBindings returns every recorded owner binding row so an administrator listing
// device credentials can display enrollment state in one query. Bindings created under
// another enrolling authority omit their subject UUID and revision while keeping Issuer.
func (d *DB) OwnerBindings(ctx context.Context, issuer string) ([]OwnerBinding, error) {
	rows, err := d.pool.Query(ctx, `SELECT credential_id,
		CASE WHEN issuer = $1 THEN subject::text ELSE NULL END,
		CASE WHEN issuer = $1 THEN revision ELSE 0 END,
		retired_at IS NOT NULL,
		issuer
		FROM owner_bindings`, issuer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OwnerBinding, error) {
		var b OwnerBinding
		err := r.Scan(&b.CredentialID, &b.Subject, &b.Revision, &b.Revoked, &b.Issuer)
		return b, err
	})
}

// OrdinaryOwnerCredential reports whether a live device credential's role and kind
// qualify for sharing owner enrollment.
func OrdinaryOwnerCredential(role, kind string) bool {
	if role != "full" {
		return false
	}
	switch kind {
	case "link", "peer", "extension", "pair", "master", "manager":
		return false
	}
	return true
}

func ordinaryOwnerCredential(role, kind string) bool {
	return OrdinaryOwnerCredential(role, kind)
}

func (d *DB) EnrollOwner(ctx context.Context, issuer, id, subject, administrator, reason string, expected int64) (OwnerBinding, error) {
	var b OwnerBinding
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var role, kind string
		var revoked *time.Time
		if err := tx.QueryRow(ctx, `SELECT role,kind,revoked_at FROM device_tokens WHERE id=$1 FOR UPDATE`, id).Scan(&role, &kind, &revoked); err != nil {
			return err
		}
		if !ordinaryOwnerCredential(role, kind) || revoked != nil || reason == "" || len(reason) > 1000 || administrator == "" {
			return ErrEnrollmentConflict
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM owner_subjects WHERE issuer=$1 AND subject::text=$2)`, issuer, subject).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrEnrollmentConflict
		}
		var err error
		b, err = bindingIn(ctx, tx, issuer, id)
		if err != nil {
			return err
		}
		if b.Revision != expected || b.Revoked || (b.Subject != nil && *b.Subject != subject) {
			return ErrEnrollmentConflict
		}
		action := "enrollment_confirmed"
		if b.Subject == nil {
			if _, err := tx.Exec(ctx, `INSERT INTO owner_bindings(credential_id,issuer,subject) VALUES($1,$2,$3)`, id, issuer, subject); err != nil {
				return err
			}
			b.Subject = &subject
			b.Issuer = issuer
			b.Revision = 1
			action = "enrolled"
		}
		_, err = tx.Exec(ctx, `INSERT INTO owner_enrollment_audit(issuer,subject,credential_id,revision,action,administrator,reason) VALUES($1,$2,$3,$4,$5,$6,$7)`, issuer, subject, id, b.Revision, action, administrator, reason)
		return err
	})
	return b, err
}
func (d *DB) WithdrawOwner(ctx context.Context, issuer, id, administrator, reason string, expected int64) (OwnerBinding, error) {
	var b OwnerBinding
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var locked string
		if err := tx.QueryRow(ctx, `SELECT id FROM device_tokens WHERE id=$1 FOR UPDATE`, id).Scan(&locked); err != nil {
			return err
		}
		var err error
		b, err = bindingIn(ctx, tx, issuer, id)
		if err != nil {
			return err
		}
		if b.Subject == nil || b.Revision != expected || b.Revoked || administrator == "" || reason == "" || len(reason) > 1000 {
			return ErrEnrollmentConflict
		}
		if _, err := tx.Exec(ctx, `UPDATE device_tokens SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL`, id); err != nil {
			return err
		}
		if err := dropDeviceRows(ctx, tx, id); err != nil {
			return err
		}
		// Replace the trigger's generic attribution with an additional append-only administrator event.
		b, err = bindingIn(ctx, tx, issuer, id)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO owner_enrollment_audit(issuer,subject,credential_id,revision,action,administrator,reason) VALUES($1,$2,$3,$4,'credential_revoked',$5,$6)`, issuer, *b.Subject, id, b.Revision, administrator, reason)
		return err
	})
	return b, err
}

// AdmitOwner bypasses the authentication cache and holds the live credential's shared
// row lock until release. Enrollment and every SQL revocation conflict with this lock.
// Callers must use a short deadline and always release, including failed relays.
func (d *DB) AdmitOwner(ctx context.Context, issuer, hash string) (OwnerBinding, func(), error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return OwnerBinding{}, nil, err
	}
	release := func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(c)
	}
	var id, role, kind string
	err = tx.QueryRow(ctx, `SELECT id,role,kind FROM device_tokens WHERE token_hash=$1 AND revoked_at IS NULL FOR SHARE`, hash).Scan(&id, &role, &kind)
	if err != nil || !ordinaryOwnerCredential(role, kind) {
		release()
		return OwnerBinding{}, nil, ErrOwnerAdmission
	}
	b, err := bindingIn(ctx, tx, issuer, id)
	if err != nil || b.Subject == nil || b.Revoked {
		release()
		return OwnerBinding{}, nil, ErrOwnerAdmission
	}
	return b, release, nil
}

// IsSoleOwnerSubject reports whether issuer currently has exactly one
// owner_subjects row and that row is subject.
func (d *DB) IsSoleOwnerSubject(ctx context.Context, issuer, subject string) (bool, error) {
	if issuer == "" || subject == "" {
		return false, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT subject::text FROM owner_subjects WHERE issuer=$1 LIMIT 2`, issuer)
	if err != nil {
		return false, err
	}
	owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	return len(owners) == 1 && owners[0] == subject, nil
}

// AdmitOwnerWithSingleOwnerFence bypasses the authentication cache like
// AdmitOwner and, when issuer currently has exactly one owner_subjects row,
// also holds a SHARE lock on owner_subjects for the lifetime of release.
// That serializes single-owner self-claims against concurrent CreateOwnerSubject
// (ROW EXCLUSIVE) while staying compatible with EnrollOwner/WithdrawOwner and
// concurrent readers. When issuer does not have a single owner subject, no
// table lock is held and soleOwner is false.
func (d *DB) AdmitOwnerWithSingleOwnerFence(ctx context.Context, issuer, hash string) (OwnerBinding, bool, func(), error) {
	if issuer == "" || hash == "" {
		return OwnerBinding{}, false, nil, ErrOwnerAdmission
	}
	// Fast lock-free pre-check: owner_subjects rows are never deleted, so a
	// multi-owner hub never returns to single-owner and never contends on locks.
	rows, err := d.pool.Query(ctx, `SELECT subject::text FROM owner_subjects WHERE issuer=$1 LIMIT 2`, issuer)
	if err != nil {
		return OwnerBinding{}, false, nil, err
	}
	preOwners, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return OwnerBinding{}, false, nil, err
	}
	if len(preOwners) != 1 {
		b, release, err := d.AdmitOwner(ctx, issuer, hash)
		return b, false, release, err
	}

	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return OwnerBinding{}, false, nil, err
	}
	release := func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(c)
	}
	// Lock order: owner_subjects (SHARE) -> device_tokens (FOR SHARE).
	if _, err := tx.Exec(ctx, `LOCK TABLE owner_subjects IN SHARE MODE`); err != nil {
		release()
		return OwnerBinding{}, false, nil, err
	}
	var id, role, kind string
	err = tx.QueryRow(ctx, `SELECT id,role,kind FROM device_tokens WHERE token_hash=$1 AND revoked_at IS NULL FOR SHARE`, hash).Scan(&id, &role, &kind)
	if err != nil || !ordinaryOwnerCredential(role, kind) {
		release()
		return OwnerBinding{}, false, nil, ErrOwnerAdmission
	}
	b, err := bindingIn(ctx, tx, issuer, id)
	if err != nil || b.Subject == nil || b.Revoked {
		release()
		return OwnerBinding{}, false, nil, ErrOwnerAdmission
	}
	ownerRows, err := tx.Query(ctx, `SELECT subject::text FROM owner_subjects WHERE issuer=$1 LIMIT 2`, issuer)
	if err != nil {
		release()
		return OwnerBinding{}, false, nil, err
	}
	owners, err := pgx.CollectRows(ownerRows, pgx.RowTo[string])
	if err != nil {
		release()
		return OwnerBinding{}, false, nil, err
	}
	if len(owners) != 1 || owners[0] != *b.Subject {
		// A second owner appeared between the pre-check and LOCK TABLE. Release
		// the table lock immediately and fall back to standard device admission
		// so existing candidate claims on multi-owner hubs keep working.
		release()
		b, rel, err := d.AdmitOwner(ctx, issuer, hash)
		return b, false, rel, err
	}
	return b, true, release, nil
}

func formatQRAutoEnrollReason(approverName, approverID string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(approverName))
	if runes := []rune(cleaned); len(runes) > 120 {
		cleaned = string(runes[:120])
	}
	if cleaned != "" {
		return "Automatically enrolled via QR sign-in approved by " + cleaned + " (" + approverID + ")"
	}
	return "Automatically enrolled via QR sign-in approved by " + approverID
}

// AutoEnrollSingleOwnerBrowserDevice automatically enrolls a newly issued web
// full-role credential under issuer's sole owner_subject when all of the
// following hold inside one locked transaction:
//   - issuer has exactly one owner_subjects row (under LOCK TABLE owner_subjects IN SHARE MODE);
//   - approverID is a live ordinary full device currently enrolled under that sole owner_subject;
//   - newDeviceID is a live web full-role device token not yet bound in owner_bindings;
//   - approverID != newDeviceID.
//
// Returns (nil, nil) without error when any precondition does not hold (zero or
// multiple owners, unenrolled or revoked approver, already bound device).
func (d *DB) AutoEnrollSingleOwnerBrowserDevice(ctx context.Context, issuer, newDeviceID, approverID string) (*OwnerBinding, error) {
	if issuer == "" || newDeviceID == "" || approverID == "" || newDeviceID == approverID {
		return nil, nil
	}
	// Fast lock-free pre-check so zero-owner and multi-owner hubs never contend on locks.
	preRows, err := d.pool.Query(ctx, `SELECT subject::text FROM owner_subjects WHERE issuer=$1 LIMIT 2`, issuer)
	if err != nil {
		return nil, err
	}
	preOwners, err := pgx.CollectRows(preRows, pgx.RowTo[string])
	if err != nil || len(preOwners) != 1 {
		return nil, err
	}

	var enrolled *OwnerBinding
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		// Lock order: owner_subjects (SHARE) -> device_tokens (lexicographical ID order) -> owner_bindings.
		if _, err := tx.Exec(ctx, `LOCK TABLE owner_subjects IN SHARE MODE`); err != nil {
			return err
		}
		ownerRows, err := tx.Query(ctx, `SELECT subject::text FROM owner_subjects WHERE issuer=$1 LIMIT 2`, issuer)
		if err != nil {
			return err
		}
		owners, err := pgx.CollectRows(ownerRows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(owners) != 1 {
			return nil
		}
		soleOwner := owners[0]

		var (
			approverName, approverRole, approverKind string
			approverRevoked                          *time.Time
			newRole, newKind                         string
			newRevoked                               *time.Time
		)
		lockApprover := func() (bool, error) {
			err := tx.QueryRow(ctx, `SELECT name,role,kind,revoked_at FROM device_tokens WHERE id=$1 FOR SHARE`, approverID).
				Scan(&approverName, &approverRole, &approverKind, &approverRevoked)
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil
			}
			return err == nil, err
		}
		lockNew := func() (bool, error) {
			err := tx.QueryRow(ctx, `SELECT role,kind,revoked_at FROM device_tokens WHERE id=$1 FOR UPDATE`, newDeviceID).
				Scan(&newRole, &newKind, &newRevoked)
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil
			}
			return err == nil, err
		}
		// Lock both device_tokens rows in deterministic ID order so concurrent
		// QR sign-ins can never deadlock with each other.
		if approverID < newDeviceID {
			if ok, err := lockApprover(); err != nil || !ok {
				return err
			}
			if ok, err := lockNew(); err != nil || !ok {
				return err
			}
		} else {
			if ok, err := lockNew(); err != nil || !ok {
				return err
			}
			if ok, err := lockApprover(); err != nil || !ok {
				return err
			}
		}

		if approverRevoked != nil || !ordinaryOwnerCredential(approverRole, approverKind) {
			return nil
		}
		if newRevoked != nil || newRole != "full" || newKind != "web" {
			return nil
		}

		approverBinding, err := bindingIn(ctx, tx, issuer, approverID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if approverBinding.Issuer != issuer || approverBinding.Subject == nil || approverBinding.Revoked || *approverBinding.Subject != soleOwner {
			return nil
		}

		newBinding, err := bindingIn(ctx, tx, issuer, newDeviceID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if newBinding.Subject != nil || newBinding.Revoked {
			return nil
		}

		var rev int64
		err = tx.QueryRow(ctx,
			`INSERT INTO owner_bindings(credential_id,issuer,subject)
			 VALUES($1,$2,$3::uuid)
			 ON CONFLICT (credential_id) DO NOTHING
			 RETURNING revision`,
			newDeviceID, issuer, soleOwner).Scan(&rev)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}

		reason := formatQRAutoEnrollReason(approverName, approverID)
		if _, err := tx.Exec(ctx,
			`INSERT INTO owner_enrollment_audit(issuer,subject,credential_id,revision,action,administrator,reason,approving_credential_id)
			 VALUES($1,$2::uuid,$3,$4,$5,$6,$7,$8)`,
			issuer, soleOwner, newDeviceID, rev, OwnerEnrollmentActionAutoEnrolled, OwnerEnrollmentActorAuto, reason, approverID); err != nil {
			return err
		}
		sub := soleOwner
		enrolled = &OwnerBinding{
			CredentialID: newDeviceID,
			Subject:      &sub,
			Revision:     rev,
			Revoked:      false,
			Issuer:       issuer,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return enrolled, nil
}

// OwnerEnrollmentAudits returns bounded recent owner enrollment audit entries
// for issuer ordered newest first.
func (d *DB) OwnerEnrollmentAudits(ctx context.Context, issuer string) ([]OwnerEnrollmentAudit, error) {
	if issuer == "" {
		return []OwnerEnrollmentAudit{}, nil
	}
	rows, err := d.pool.Query(ctx,
		`SELECT audit_id::text,issuer,subject::text,COALESCE(credential_id,''),COALESCE(approving_credential_id,''),revision,action,administrator,reason,created_at
		 FROM owner_enrollment_audit
		 WHERE issuer=$1
		 ORDER BY created_at DESC, audit_id DESC
		 LIMIT 100`, issuer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OwnerEnrollmentAudit, error) {
		var a OwnerEnrollmentAudit
		err := r.Scan(&a.AuditID, &a.Issuer, &a.Subject, &a.CredentialID, &a.ApprovingCredentialID, &a.Revision, &a.Action, &a.Administrator, &a.Reason, &a.CreatedAt)
		return a, err
	})
}

// OwnerAutoEnrollments returns the recorded automatic QR enrollment provenance
// for credentials enrolled under issuer.
func (d *DB) OwnerAutoEnrollments(ctx context.Context, issuer string) ([]OwnerAutoEnrollment, error) {
	if issuer == "" {
		return []OwnerAutoEnrollment{}, nil
	}
	rows, err := d.pool.Query(ctx,
		`SELECT DISTINCT ON (credential_id) credential_id, COALESCE(approving_credential_id,''), created_at
		 FROM owner_enrollment_audit
		 WHERE issuer=$1 AND action=$2 AND credential_id IS NOT NULL AND credential_id <> ''
		 ORDER BY credential_id, created_at DESC`, issuer, OwnerEnrollmentActionAutoEnrolled)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OwnerAutoEnrollment, error) {
		var e OwnerAutoEnrollment
		err := r.Scan(&e.CredentialID, &e.ApprovingCredentialID, &e.CreatedAt)
		return e, err
	})
}
