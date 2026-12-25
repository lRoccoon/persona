package db

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type ReactionLease struct {
	Machine, Session, History, Item, Key, Fingerprint, Token string
	Revision, AssistantRevision                              int64
}

type ReactionTurn struct {
	Machine, Session, OnceID, Body, OwnerInput string
	Started                                    time.Time
}

// One SQL predicate serves both consumers. A real owner input carries only
// context-only events; it cannot overtake an idle wake during debounce.
func (d *DB) ClaimReaction(ctx context.Context, mode, m, s string, owner bool) (lease ReactionLease, err error) {
	if owner && (m == "" || s == "") {
		return lease, ErrInvalidReaction
	}
	token := uuid.NewString()
	err = d.fencedWriteTx(ctx, "assistant_message_reaction_deliveries", func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `WITH candidate AS (
 SELECT p.machine_id,p.session_id,p.item_id,r.history,r.reaction_key,r.fingerprint,r.revision,coalesce(a.revision,0) assistant_revision
 FROM assistant_message_reaction_deliveries p JOIN assistant_message_reactions r USING(machine_id,session_id,item_id,actor,revision)
 LEFT JOIN logical_conversations c USING(machine_id,session_id)
 LEFT JOIN conversation_histories h USING(machine_id,session_id)
 LEFT JOIN assistant_message_reactions a ON a.machine_id=p.machine_id AND a.session_id=p.session_id AND a.item_id=p.item_id AND a.actor='assistant'
 WHERE p.not_before<=now() AND (p.claim_until IS NULL OR p.claim_until<=now()) AND coalesce(c.history,h.history)=r.history AND c.deleted_at IS NULL
 AND ($1='' OR p.machine_id=$1) AND ($2='' OR p.session_id=$2)
 AND CASE $3::text WHEN 'auto' THEN NOT $4::boolean WHEN 'context_only' THEN $4
 WHEN 'negative_only' THEN (r.reaction_key IN ('no','minus1','thumbs_down'))<>$4 ELSE false END
 ORDER BY p.not_before,p.revision LIMIT 1 FOR UPDATE OF p SKIP LOCKED)
 UPDATE assistant_message_reaction_deliveries p SET claim_token=$5,claim_until=now()+interval '60 seconds' FROM candidate c
 WHERE p.machine_id=c.machine_id AND p.session_id=c.session_id AND p.item_id=c.item_id
 RETURNING c.machine_id,c.session_id,c.item_id,c.history,c.reaction_key,c.fingerprint,c.revision,c.assistant_revision,p.claim_token`, m, s, mode, owner, token).Scan(&lease.Machine, &lease.Session, &lease.Item, &lease.History, &lease.Key, &lease.Fingerprint, &lease.Revision, &lease.AssistantRevision, &lease.Token)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return
}

// Move the exact leased version to a write-ahead send record. No timeout
// can make an in-flight send claimable again.
func (d *DB) StartReaction(ctx context.Context, l ReactionLease, once, body, owner string) error {
	return d.fencedWriteTx(ctx, "assistant_message_reaction_turns", func(ctx context.Context, tx pgx.Tx) error {
		if err := conversationAvailableTx(ctx, tx, l.Machine, l.Session); err != nil {
			return err
		}
		h, _, err := reactionHistory(ctx, tx, l.Machine, l.Session, true)
		if err != nil {
			return err
		}
		if h != l.History || once == "" || l.Token == "" {
			return ErrReactionConflict
		}
		tag, err := tx.Exec(ctx, `DELETE FROM assistant_message_reaction_deliveries WHERE machine_id=$1 AND session_id=$2 AND item_id=$3 AND claim_token=$4 AND revision=$5 AND claim_until>clock_timestamp()`, l.Machine, l.Session, l.Item, l.Token, l.Revision)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrReactionConflict
		}
		if err = promoteReactionTx(ctx, tx, l.Machine, l.Session); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO assistant_message_reaction_turns(machine_id,session_id,history,item_id,revision,once_id,body,owner_input,promoted)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$8<>'')`, l.Machine, l.Session, l.History, l.Item, l.Revision, once, body, owner)
		return err
	})
}

func promoteReactionTx(ctx context.Context, tx pgx.Tx, m, s string) error {
	_, err := tx.Exec(ctx, `UPDATE assistant_message_reaction_turns SET promoted=true WHERE machine_id=$1 AND session_id=$2 AND NOT promoted AND NOT silent_closed`, m, s)
	return err
}

func (d *DB) PromoteReaction(ctx context.Context, m, s string) error {
	return d.fencedWriteTx(ctx, "assistant_message_reaction_turns", func(ctx context.Context, tx pgx.Tx) error { return promoteReactionTx(ctx, tx, m, s) })
}

func (d *DB) ReactionCarry(ctx context.Context, m, s, id string) (string, error) {
	var body string
	err := d.pool.QueryRow(ctx, `SELECT body FROM assistant_message_reaction_turns WHERE machine_id=$1 AND session_id=$2 AND owner_input=$3 AND owner_input<>''`, m, s, id).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return body, err
}

func (d *DB) ConfirmReaction(ctx context.Context, m, s, once, owner string) error {
	return d.fencedWriteTx(ctx, "assistant_message_reaction_turns", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE assistant_message_reaction_turns SET confirmed=true WHERE machine_id=$1 AND session_id=$2 AND (once_id=$3 OR (owner_input=$4 AND $4<>''))`, m, s, once, owner)
		return err
	})
}

// Rotate the check cursor so a lost receipt cannot starve later deliveries.
func (d *DB) UnconfirmedReactions(ctx context.Context) (out []ReactionTurn, err error) {
	err = d.fencedWriteTx(ctx, "assistant_message_reaction_turns", func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `WITH due AS (SELECT once_id FROM assistant_message_reaction_turns WHERE NOT confirmed AND checked_at<now()-interval '15 seconds' ORDER BY checked_at LIMIT 32 FOR UPDATE SKIP LOCKED)
 UPDATE assistant_message_reaction_turns t SET checked_at=now() FROM due WHERE t.once_id=due.once_id RETURNING t.machine_id,t.session_id,t.once_id,t.body,t.owner_input,t.started_at`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ReactionTurn])
		return err
	})
	return
}

// Return only an attempt the transport proved never reached the model. A
// concurrent click, withdrawal or history change wins over the refusal.
func (d *DB) ReactionNotSent(ctx context.Context, m, s, once, owner string) error {
	return d.fencedWriteTx(ctx, "assistant_message_reaction_turns", func(ctx context.Context, tx pgx.Tx) error {
		if err := conversationAvailableTx(ctx, tx, m, s); err != nil {
			return err
		}
		var revision int64
		if err := tx.QueryRow(ctx, `SELECT revision FROM assistant_message_reaction_ops WHERE machine_id=$1 AND session_id=$2 AND op_id='' FOR UPDATE`, m, s).Scan(&revision); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		_, err := tx.Exec(ctx, `WITH refused AS (
 DELETE FROM assistant_message_reaction_turns WHERE machine_id=$1 AND session_id=$2 AND NOT confirmed
 AND (once_id=$3 OR (owner_input=$4 AND $4<>'')) RETURNING machine_id,session_id,item_id,revision,history)
 INSERT INTO assistant_message_reaction_deliveries(machine_id,session_id,item_id,revision,not_before)
 SELECT machine_id,session_id,item_id,revision,now()+interval '30 seconds' FROM refused JOIN assistant_message_reactions USING(machine_id,session_id,item_id,revision,history)
 WHERE actor='owner' ON CONFLICT DO NOTHING`, m, s, once, owner)
		return err
	})
}

type ReactionInvalidation struct {
	Machine, Session, History string
	Revision                  int64
}

// Physical corrections and logical switches do not pass through the reaction
// API. Drain their committed watermarks for the same WS invalidation path.
func (d *DB) ReactionInvalidations(ctx context.Context) (out []ReactionInvalidation, err error) {
	err = d.fencedWriteTx(ctx, "assistant_message_reaction_ops", func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `WITH dirty AS (
 SELECT o.machine_id,o.session_id,coalesce(c.history,h.history,'') AS history
 FROM assistant_message_reaction_ops o LEFT JOIN logical_conversations c USING(machine_id,session_id)
 LEFT JOIN conversation_histories h USING(machine_id,session_id)
 WHERE o.invalidate AND o.op_id='' LIMIT 64 FOR UPDATE OF o SKIP LOCKED)
 UPDATE assistant_message_reaction_ops o SET invalidate=false FROM dirty d WHERE o.machine_id=d.machine_id AND o.session_id=d.session_id AND o.op_id=''
 RETURNING o.machine_id,o.session_id,d.history,o.revision`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ReactionInvalidation])
		return err
	})
	return
}

func (d *DB) ExpireReactionReceipts(ctx context.Context) error {
	return d.fencedWriteTx(ctx, "assistant_message_reaction_ops", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM assistant_message_reaction_ops WHERE (machine_id,session_id,op_id) IN
 (SELECT machine_id,session_id,op_id FROM assistant_message_reaction_ops WHERE expires_at<=now() ORDER BY expires_at LIMIT 512 FOR UPDATE SKIP LOCKED)`)
		return err
	})
}
