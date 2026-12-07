package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ManagerWriterLeaseKey is the manager settings key holding the active single-writer lease and monotonic epoch.
const ManagerWriterLeaseKey = "assistant.writer_lease"

// ErrWriterLeaseLost reports that this manager's writer lease was superseded by a newer epoch, expired, or released.
var ErrWriterLeaseLost = errors.New("manager writer lease lost")

// Writer-lease error phases distinguish connection pool acquisition from SQL execution.
const (
	WriterLeasePhasePoolAcquire = "pool_acquire"
	WriterLeasePhaseSQLExec     = "sql_exec"
)

// WriterLeaseError reports the failing phase, selected pool and elapsed times while preserving the underlying error.
type WriterLeaseError struct {
	Op         string
	Phase      string
	PoolRole   PoolRole
	AcquireDur time.Duration
	ExecDur    time.Duration
	Err        error
}

func (e *WriterLeaseError) Error() string {
	pool := e.PoolRole.String()
	if pool == "" {
		pool = "primary"
	}
	return fmt.Sprintf("writer lease %s (%s, pool=%s, acquire=%s, sql_exec=%s): %v",
		e.Op, e.Phase, pool, e.AcquireDur.Round(time.Millisecond), e.ExecDur.Round(time.Millisecond), e.Err)
}

func (e *WriterLeaseError) Unwrap() error { return e.Err }

// WriterLeaseTiming records the selected pool and phase durations from one writer-lease DB call.
type WriterLeaseTiming struct {
	PoolRole   PoolRole
	AcquireDur time.Duration
	ExecDur    time.Duration
}

type writerLeaseTimingKey struct{}

// WithWriterLeaseTiming attaches a timing recorder. Callers provide a separate recorder for concurrent calls.
func WithWriterLeaseTiming(ctx context.Context, out *WriterLeaseTiming) context.Context {
	if out == nil {
		return ctx
	}
	return context.WithValue(ctx, writerLeaseTimingKey{}, out)
}

// WriterLeaseTimingFromContext returns the attached recorder, or nil.
func WriterLeaseTimingFromContext(ctx context.Context) *WriterLeaseTiming {
	if ctx == nil {
		return nil
	}
	out, _ := ctx.Value(writerLeaseTimingKey{}).(*WriterLeaseTiming)
	return out
}

// withWriterLeaseConn measures the guarded control pool acquisition separately from the statement and scan.
func (d *DB) withWriterLeaseConn(ctx context.Context, op string, run func(context.Context, *pgxpool.Conn) error) error {
	ctx = Control(ctx)
	start := time.Now()
	conn, role, err := d.pool.acquireWithRole(ctx)
	timing := WriterLeaseTiming{PoolRole: role, AcquireDur: time.Since(start)}
	phase := WriterLeasePhasePoolAcquire
	if err == nil {
		defer conn.Release()
		phase = WriterLeasePhaseSQLExec
		start = time.Now()
		err = run(ctx, conn)
		timing.ExecDur = time.Since(start)
	}
	if out := WriterLeaseTimingFromContext(ctx); out != nil {
		*out = timing
	}
	if err != nil {
		return &WriterLeaseError{Op: op, Phase: phase, PoolRole: role, AcquireDur: timing.AcquireDur, ExecDur: timing.ExecDur, Err: err}
	}
	return nil
}

// ManagerWriterLease identifies the active single-writer lease a manager holds over its database.
// Epoch increases strictly monotonically across acquisitions and takeovers (the row is kept on release).
type ManagerWriterLease struct {
	Holder    string
	Token     string
	Epoch     int64
	ExpiresAt time.Time
}

const (
	defaultWriterLeaseTTL = 15 * time.Second
	minWriterLeaseTTL     = 50 * time.Millisecond
	maxWriterLeaseTTL     = 10 * time.Minute
)

func clampWriterLeaseTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return defaultWriterLeaseTTL
	}
	if ttl < minWriterLeaseTTL {
		return minWriterLeaseTTL
	}
	if ttl > maxWriterLeaseTTL {
		return maxWriterLeaseTTL
	}
	return ttl
}

// SetWriterLease binds (or clears when nil) the active single-writer lease fenced on this pool's setting writes.
func (d *DB) SetWriterLease(l *ManagerWriterLease) {
	if l == nil {
		d.writerLease.Store(nil)
		return
	}
	cp := *l
	d.writerLease.Store(&cp)
}

// WriterLease returns a copy of the active single-writer lease bound to this pool, or nil.
func (d *DB) WriterLease() *ManagerWriterLease {
	l := d.writerLease.Load()
	if l == nil {
		return nil
	}
	cp := *l
	return &cp
}

// AcquireManagerWriterLease grants the single-writer lease to holder when no other live holder owns it
// (absent, released, expired, or already owned by holder), strictly incrementing epoch.
// Returns (nil, nil) when another live manager currently holds the lease.
func (d *DB) AcquireManagerWriterLease(ctx context.Context, holder string, ttl time.Duration) (*ManagerWriterLease, error) {
	return d.acquireManagerWriterLease(ctx, holder, ttl, false)
}

// TakeoverManagerWriterLease unconditionally acquires the single-writer lease for holder and advances epoch,
// immediately fencing any previous holder's subsequent writes and renewals.
func (d *DB) TakeoverManagerWriterLease(ctx context.Context, holder string, ttl time.Duration) (*ManagerWriterLease, error) {
	return d.acquireManagerWriterLease(ctx, holder, ttl, true)
}

func (d *DB) acquireManagerWriterLease(ctx context.Context, holder string, ttl time.Duration, force bool) (*ManagerWriterLease, error) {
	if d.sets == HubSet {
		return nil, errors.New("writer lease requires a manager database")
	}
	if holder == "" {
		return nil, errors.New("writer lease holder is required")
	}
	ttl = clampWriterLeaseTTL(ttl)
	token := leaseRandom()
	op := "acquire"
	where := `WHERE COALESCE((s.value->>'released')::boolean, false) = true
		OR (s.value->>'expires_at')::timestamptz <= clock_timestamp()
		OR s.value->>'holder' = $2::text`
	if force {
		op = "takeover"
		where = ""
	}
	l := &ManagerWriterLease{Holder: holder, Token: token}
	err := d.withWriterLeaseConn(ctx, op, func(ctx context.Context, conn *pgxpool.Conn) error {
		err := conn.QueryRow(ctx, `INSERT INTO `+d.settingsTable()+` AS s (key, value, updated_at)
		VALUES ($1, jsonb_build_object(
			'epoch', 1,
			'holder', $2::text,
			'token', $3::text,
			'acquired_at', to_jsonb(clock_timestamp()),
			'expires_at', to_jsonb(clock_timestamp() + make_interval(secs => $4)),
			'released', false
		), now())
		ON CONFLICT (key) DO UPDATE SET
			value = jsonb_build_object(
				'epoch', COALESCE((s.value->>'epoch')::bigint, 0) + 1,
				'holder', $2::text,
				'token', $3::text,
				'acquired_at', to_jsonb(clock_timestamp()),
				'expires_at', to_jsonb(clock_timestamp() + make_interval(secs => $4)),
				'released', false
			),
			updated_at = now()
		`+where+`
		RETURNING (value->>'epoch')::bigint, (value->>'expires_at')::timestamptz`,
			ManagerWriterLeaseKey, holder, token, ttl.Seconds()).Scan(&l.Epoch, &l.ExpiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			l = nil
			return nil
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return l, nil
}

// RenewManagerWriterLease extends l's expiry while it is still the active, un-released epoch.
// Returns ErrWriterLeaseLost once another holder took over, or the lease expired or was released.
func (d *DB) RenewManagerWriterLease(ctx context.Context, l *ManagerWriterLease, ttl time.Duration) error {
	return d.extendManagerWriterLease(ctx, l, ttl, false)
}

// ReclaimManagerWriterLease extends l even after expiry if it still matches the unreleased lease row.
// The UPDATE serializes with acquisition on the lease row. Every acquisition changes the token and epoch,
// so a match proves no other writer acquired the lease during the gap.
func (d *DB) ReclaimManagerWriterLease(ctx context.Context, l *ManagerWriterLease, ttl time.Duration) error {
	return d.extendManagerWriterLease(ctx, l, ttl, true)
}

func (d *DB) extendManagerWriterLease(ctx context.Context, l *ManagerWriterLease, ttl time.Duration, allowExpired bool) error {
	if d.sets == HubSet {
		return errors.New("writer lease requires a manager database")
	}
	if l == nil {
		return ErrWriterLeaseLost
	}
	ttl = clampWriterLeaseTTL(ttl)
	op := "renew"
	if allowExpired {
		op = "reclaim"
	}
	var expiresAt time.Time
	// A write can report expiry after the renewal loop has already extended the lease.
	err := d.withWriterLeaseConn(ctx, op, func(ctx context.Context, conn *pgxpool.Conn) error {
		err := conn.QueryRow(ctx, `UPDATE `+d.settingsTable()+`
		SET value = jsonb_set(value, '{expires_at}', to_jsonb(GREATEST(
			clock_timestamp() + make_interval(secs => $5),
			CASE WHEN $6::boolean THEN (value->>'expires_at')::timestamptz END
		))),
		    updated_at = now()
		WHERE key = $1
		  AND value->>'holder' = $2
		  AND value->>'token' = $3
		  AND (value->>'epoch')::bigint = $4
		  AND COALESCE((value->>'released')::boolean, false) = false
		  AND ($6::boolean OR (value->>'expires_at')::timestamptz > clock_timestamp())
		RETURNING (value->>'expires_at')::timestamptz`,
			ManagerWriterLeaseKey, l.Holder, l.Token, l.Epoch, ttl.Seconds(), allowExpired).Scan(&expiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWriterLeaseLost
		}
		return err
	})
	if err != nil {
		return err
	}
	l.ExpiresAt = expiresAt
	if cur := d.writerLease.Load(); cur != nil && cur.Epoch == l.Epoch && cur.Token == l.Token && cur.Holder == l.Holder {
		cp := *l
		// A concurrent reclaim must not overwrite a binding changed or cleared by SetWriterLease.
		d.writerLease.CompareAndSwap(cur, &cp)
	}
	return nil
}

// ReleaseManagerWriterLease marks l as released while keeping the row so epoch remains monotonic for the next holder.
// A lease already superseded by a newer epoch is left untouched.
func (d *DB) ReleaseManagerWriterLease(ctx context.Context, l *ManagerWriterLease) error {
	if d.sets == HubSet || l == nil {
		return nil
	}
	return d.withWriterLeaseConn(ctx, "release", func(ctx context.Context, conn *pgxpool.Conn) error {
		_, err := conn.Exec(ctx, `UPDATE `+d.settingsTable()+`
		SET value = jsonb_set(value, '{released}', 'true'::jsonb),
		    updated_at = now()
		WHERE key = $1
		  AND value->>'holder' = $2
		  AND value->>'token' = $3
		  AND (value->>'epoch')::bigint = $4`,
			ManagerWriterLeaseKey, l.Holder, l.Token, l.Epoch)
		return err
	})
}

// checkWriterLeaseTx atomically verifies inside tx that l is still the live, active writer epoch.
// Locking the lease row FOR SHARE allows concurrent writes from the same holder while serializing against
// a takeover or release (which updates the lease row), closing any window between lease check and commit.
func (d *DB) checkWriterLeaseTx(ctx context.Context, tx pgx.Tx, l *ManagerWriterLease) error {
	if l == nil || d.sets == HubSet {
		return nil
	}
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM `+d.settingsTable()+`
		WHERE key = $1
		  AND value->>'holder' = $2
		  AND value->>'token' = $3
		  AND (value->>'epoch')::bigint = $4
		  AND COALESCE((value->>'released')::boolean, false) = false
		  AND (value->>'expires_at')::timestamptz > clock_timestamp()
		FOR SHARE`,
		ManagerWriterLeaseKey, l.Holder, l.Token, l.Epoch).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWriterLeaseLost
	}
	return err
}
