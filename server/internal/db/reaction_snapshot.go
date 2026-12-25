package db

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

type ReactionPage struct {
	History  string     `json:"history"`
	Revision int64      `json:"revision"`
	CanWrite bool       `json:"can_write"`
	Items    []Reaction `json:"items"`
	Next     string     `json:"next_cursor,omitempty"`
}
type reactionCursor struct {
	Machine, Session, History, Item, Actor string
	Revision                               int64
}

const reactionPageSize = 100

func (d *DB) Reactions(ctx context.Context, m, s, cursor string, ids []string) (out ReactionPage, err error) {
	var after reactionCursor
	if len(ids) > 200 || len(cursor) > 4096 {
		return out, ErrInvalidReaction
	}
	if cursor != "" {
		data, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || ids != nil || json.Unmarshal(data, &after) != nil {
			return out, ErrInvalidReaction
		}
	}
	err = ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		h, _, err := reactionHistory(ctx, tx, m, s, false)
		if err != nil {
			return err
		}
		out.History = h
		err = tx.QueryRow(ctx, `SELECT revision FROM assistant_message_reaction_ops WHERE machine_id=$1 AND session_id=$2 AND op_id=''`, m, s).Scan(&out.Revision)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if cursor != "" && (after.Machine != m || after.Session != s || after.History != h || after.Revision != out.Revision) {
			return ErrStaleSnapshot
		}
		limit := reactionPageSize
		if ids != nil {
			limit = 2 * len(ids)
		}
		rows, err := tx.Query(ctx, `SELECT item_id,actor,reaction_key,fingerprint,revision FROM assistant_message_reactions WHERE machine_id=$1 AND session_id=$2 AND history=$3
 AND (item_id,actor)>($4,$5) AND ($6::text[] IS NULL OR item_id=ANY($6)) ORDER BY item_id,actor LIMIT $7`, m, s, h, after.Item, after.Actor, ids, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		out.Items = []Reaction{}
		for rows.Next() {
			if len(out.Items) == limit {
				last := out.Items[limit-1]
				data, _ := json.Marshal(reactionCursor{m, s, h, last.ItemID, last.Actor, out.Revision})
				out.Next = base64.RawURLEncoding.EncodeToString(data)
				break
			}
			var r Reaction
			if err = rows.Scan(&r.ItemID, &r.Actor, &r.Key, &r.Fingerprint, &r.Revision); err != nil {
				return err
			}
			out.Items = append(out.Items, r)
		}
		return rows.Err()
	})
	return
}

// The public watermark survives a generation change. Pending deliveries are
// removed by the owner slot's foreign key; sent turns are never reused.
func invalidateReactionsTx(ctx context.Context, tx pgx.Tx, m, s string, ids []string, drop bool) error {
	tag, err := tx.Exec(ctx, `UPDATE assistant_message_reaction_ops SET revision=revision+1,invalidate=true WHERE machine_id=$1 AND session_id=$2 AND op_id=''`, m, s)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM assistant_message_reactions WHERE machine_id=$1 AND session_id=$2 AND ($3::text[] IS NULL OR item_id=ANY($3))`, m, s, ids); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM assistant_message_reaction_ops WHERE machine_id=$1 AND session_id=$2 AND ($3::text[] IS NULL OR item_id=ANY($3)) AND ($4 OR op_id<>'')`, m, s, ids, drop); err != nil {
		return err
	}
	if drop {
		_, err = tx.Exec(ctx, `DELETE FROM assistant_message_reaction_turns WHERE machine_id=$1 AND session_id=$2`, m, s)
	} else {
		_, err = tx.Exec(ctx, `UPDATE assistant_message_reaction_turns SET promoted=true,confirmed=true WHERE machine_id=$1 AND session_id=$2 AND ($3::text[] IS NULL OR item_id=ANY($3)) AND NOT silent_closed`, m, s, ids)
	}
	return err
}

// Called under the physical history lock after all page edits. Check receipts
// too, since a DELETE has no remaining slot but can still be replayed.
func reconcileReactionsTx(ctx context.Context, tx pgx.Tx, p ConversationPage, reset bool, floor *int) error {
	rows, err := tx.Query(ctx, `WITH sources AS (
 SELECT machine_id,session_id,item_id,source_item,source_digest FROM assistant_message_reactions WHERE source_machine=$1 AND source_session=$2
 UNION SELECT machine_id,session_id,item_id,source_item,source_digest FROM assistant_message_reaction_ops WHERE source_machine=$1 AND source_session=$2)
 SELECT r.machine_id,r.session_id,array_agg(DISTINCT r.item_id) FROM sources r
 LEFT JOIN conversation_items i ON i.machine_id=$1 AND i.session_id=$2 AND i.item_id=r.source_item
 WHERE $3 OR i.payload IS NULL OR i.seq<=$4 OR md5(i.payload)<>r.source_digest
 GROUP BY r.machine_id,r.session_id ORDER BY r.machine_id,r.session_id`, p.MachineID, p.SessionID, reset, floor)
	if err != nil {
		return err
	}
	type affected struct {
		machine, session string
		items            []string
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (affected, error) {
		var a affected
		err := row.Scan(&a.machine, &a.session, &a.items)
		return a, err
	})
	if err != nil {
		return err
	}
	for _, a := range list {
		if reset {
			a.items = nil
		}
		if err = invalidateReactionsTx(ctx, tx, a.machine, a.session, a.items, false); err != nil {
			return err
		}
	}
	return nil
}
