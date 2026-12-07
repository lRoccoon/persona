package db

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	wire "github.com/nwverse/persona/server/internal/nodegraphwire"
)

const graphSignalColumns = `id, kind, coalesce(src_node_id, ''), coalesce(dst_node_id, ''),
	deliver_at, idempotency_key, correlation_id, authority, epoch, coalesce(lease_edge_id, ''),
	state, payload, attempts, max_attempts, generation, lease_owner, lease_until, last_error,
	created_at, updated_at, delivered_at`

func scanGraphSignal(row pgx.CollectableRow) (wire.Signal, error) {
	var s wire.Signal
	var src, dst, lastError string
	var payload []byte
	var leaseUntil, deliveredAt *time.Time
	err := row.Scan(&s.ID, &s.Kind, &src, &dst, &s.DeliverAt, &s.IdempotencyKey, &s.CorrelationID,
		&s.Authority, &s.Epoch, &s.LeaseEdge, &s.State, &payload, &s.Attempts, &s.MaxAttempts,
		&s.Generation, &s.LeaseOwner, &leaseUntil, &lastError, &s.CreatedAt, &s.UpdatedAt, &deliveredAt)
	if err == nil && src != "" {
		s.Src, err = wire.ParseNodeID(src)
	}
	if err == nil && dst != "" {
		s.Dst, err = wire.ParseNodeID(dst)
	}
	if len(payload) > 0 {
		s.Payload = wire.OpaqueJSON(payload)
	}
	if leaseUntil != nil {
		s.LeaseUntil = leaseUntil.UTC()
	}
	if deliveredAt != nil {
		s.DeliveredAt = deliveredAt.UTC()
	}
	if lastError != "" {
		code := wire.SignalFailureRetry
		switch s.State {
		case wire.SignalDead, wire.SignalCancelled, wire.SignalFenced:
			code = wire.SignalFailureDiscard
		}
		s.LastError = wire.SignalFailure{Code: code, Message: lastError}
	}
	return s, err
}

func optionalGraphNodeID(id wire.NodeID) *string {
	if id.IsZero() {
		return nil
	}
	raw := id.String()
	return &raw
}

func enqueueGraphSignal(ctx context.Context, tx pgx.Tx, s wire.Signal, now time.Time) (wire.SignalID, error) {
	if err := wire.CheckSignal(s); err != nil {
		return "", err
	}
	if s.ID == "" {
		s.ID = wire.SignalID(rand.Text())
	}
	if s.DeliverAt.IsZero() {
		s.DeliverAt = now
	}
	var id wire.SignalID
	err := tx.QueryRow(ctx, `INSERT INTO nodegraph_signals
		(id, kind, src_node_id, dst_node_id, deliver_at, idempotency_key, correlation_id, authority,
		 epoch, lease_edge_id, payload, max_attempts, attempts, last_error, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,''),$11,$12,$13,$14,$15,$15)
		ON CONFLICT (idempotency_key) DO NOTHING RETURNING id`, s.ID, s.Kind,
		optionalGraphNodeID(s.Src), optionalGraphNodeID(s.Dst), s.DeliverAt, s.IdempotencyKey, s.CorrelationID,
		s.Authority, s.Epoch, s.LeaseEdge, []byte(s.Payload), s.MaxAttempts, s.Attempts, s.LastError.Message, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// A replay returns the original ID even after the signal has been delivered.
		err = tx.QueryRow(ctx, `SELECT id FROM nodegraph_signals WHERE idempotency_key = $1`, s.IdempotencyKey).Scan(&id)
	}
	return id, err
}

// ClaimDueSignals leases due pending signals and reclaims expired deliveries in due order.
// Locked deliveries are skipped so another worker can make progress independently.
func (s *NodeGraphStore) ClaimDueSignals(ctx context.Context, kinds []wire.SignalKind, owner wire.LeaseOwner, limit int, leaseTTL time.Duration, now time.Time) ([]wire.Delivery, error) {
	if owner == "" || leaseTTL <= 0 {
		return nil, fmt.Errorf("nodegraph: a lease requires an owner and a positive duration")
	}
	if limit <= 0 {
		return nil, nil
	}
	var deliveries []wire.Delivery
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for len(deliveries) < limit {
			remaining := limit - len(deliveries)
			rows, err := tx.Query(ctx, `WITH due AS (
				SELECT s.id, CASE
					WHEN s.lease_edge_id IS NOT NULL AND
						(e.id IS NULL OR e.epoch <> s.epoch OR e.expires_at <= $1) THEN 'fenced'
					WHEN s.max_attempts > 0 AND s.attempts >= s.max_attempts THEN 'dead'
					ELSE 'leased' END AS next_state
				FROM nodegraph_signals s LEFT JOIN connections e ON e.id = s.lease_edge_id
				WHERE ((s.state = 'pending' AND s.deliver_at <= $1) OR (s.state = 'leased' AND s.lease_until <= $1))
					AND (coalesce(cardinality($2::text[]), 0) = 0 OR s.kind = ANY($2))
				ORDER BY s.deliver_at, s.id LIMIT $3 FOR UPDATE OF s SKIP LOCKED
			), changed AS (
				UPDATE nodegraph_signals s SET state = due.next_state,
					lease_owner = CASE WHEN due.next_state = 'leased' THEN $4 ELSE '' END,
					lease_until = CASE WHEN due.next_state = 'leased' THEN $5::timestamptz END,
					generation = s.generation + (due.next_state = 'leased')::int,
					attempts = s.attempts + (due.next_state = 'leased')::int,
					updated_at = $1
				FROM due WHERE s.id = due.id RETURNING s.*
			) SELECT `+graphSignalColumns+` FROM changed ORDER BY deliver_at, id`, now, kinds, remaining, owner, now.Add(leaseTTL))
			if err != nil {
				return err
			}
			changed, err := pgx.CollectRows(rows, scanGraphSignal)
			if err != nil {
				return err
			}
			for _, signal := range changed {
				if signal.State == wire.SignalLeased {
					deliveries = append(deliveries, wire.Delivery{Signal: signal, LeaseUntil: signal.LeaseUntil,
						Claim: wire.Claim{SignalID: signal.ID, Generation: signal.Generation}})
				}
			}
			if len(changed) < remaining {
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return deliveries, nil
}

const liveGraphClaim = `id = $1 AND generation = $2 AND state = 'leased' AND lease_until > $3`

func ackGraphSignal(ctx context.Context, tx pgx.Tx, claim wire.Claim, now time.Time) error {
	var leaseEdge *string
	var expected wire.Epoch
	err := tx.QueryRow(ctx, `SELECT lease_edge_id, epoch FROM nodegraph_signals WHERE `+liveGraphClaim+` FOR UPDATE`,
		claim.SignalID, claim.Generation, now).Scan(&leaseEdge, &expected)
	if errors.Is(err, pgx.ErrNoRows) {
		return wire.ErrInvalidClaim
	}
	if err != nil {
		return err
	}
	if leaseEdge != nil {
		// A successful claim may have been revoked before the worker commits effects.
		// Hold the grant until commit so that revocation and acknowledgment are ordered.
		var epoch wire.Epoch
		var expiry *time.Time
		err := tx.QueryRow(ctx, `SELECT epoch, expires_at FROM connections WHERE id = $1 FOR SHARE`, *leaseEdge).Scan(&epoch, &expiry)
		if errors.Is(err, pgx.ErrNoRows) {
			return wire.ErrFenced
		}
		if err != nil {
			return err
		}
		if epoch != expected {
			return wire.ErrFenced
		}
		if expiry != nil && !expiry.After(now) {
			return wire.ErrExpired
		}
	}
	_, err = tx.Exec(ctx, `UPDATE nodegraph_signals SET state = 'delivered', lease_owner = '', lease_until = NULL,
		delivered_at = $2, updated_at = $2 WHERE id = $1`, claim.SignalID, now)
	return err
}

// RetrySignalAfter releases the current delivery and schedules its next attempt.
func (s *NodeGraphStore) RetrySignalAfter(ctx context.Context, claim wire.Claim, delay time.Duration, reason string, now time.Time) error {
	if delay < 0 {
		return fmt.Errorf("nodegraph: negative retry delay")
	}
	tag, err := s.pool.Exec(ctx, `UPDATE nodegraph_signals SET
		state = CASE WHEN max_attempts > 0 AND attempts >= max_attempts THEN 'dead' ELSE 'pending' END,
		deliver_at = $4, last_error = $5, updated_at = $3, lease_owner = '', lease_until = NULL
		WHERE `+liveGraphClaim, claim.SignalID, claim.Generation, now, now.Add(delay), reason)
	if err == nil && tag.RowsAffected() == 0 {
		return wire.ErrInvalidClaim
	}
	return err
}

// DiscardSignal ends a live delivery with a terminal failure or cancellation.
func (s *NodeGraphStore) DiscardSignal(ctx context.Context, claim wire.Claim, state wire.SignalState, reason string, now time.Time) error {
	switch state {
	case wire.SignalDead, wire.SignalCancelled, wire.SignalFenced:
	default:
		return fmt.Errorf("nodegraph: invalid discard state %q", state)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE nodegraph_signals SET state = $4, last_error = $5,
		updated_at = $3, lease_owner = '', lease_until = NULL WHERE `+liveGraphClaim, claim.SignalID, claim.Generation, now, state, reason)
	if err == nil && tag.RowsAffected() == 0 {
		return wire.ErrInvalidClaim
	}
	return err
}

// ListGraphSignals lists matching outbox entries in delivery order.
func (s *NodeGraphStore) ListGraphSignals(ctx context.Context, f wire.SignalFilter) ([]wire.Signal, error) {
	var dst *string
	if f.Dst != nil {
		dst = optionalGraphNodeID(*f.Dst)
	}
	rows, err := s.pool.Query(ctx, `SELECT `+graphSignalColumns+` FROM nodegraph_signals
		WHERE ($1::text IS NULL OR dst_node_id = $1) AND ($2 = '' OR kind = $2)
			AND ($3 = '' OR state = $3) AND ($4 = '' OR idempotency_key = $4)
			AND ($5::timestamptz IS NULL OR deliver_at <= $5)
		ORDER BY deliver_at, id LIMIT NULLIF($6::int, 0)`, dst, f.Kind, f.State, f.IdempotencyKey, optionalGraphTime(f.DueBefore), max(f.Limit, 0))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanGraphSignal)
}
