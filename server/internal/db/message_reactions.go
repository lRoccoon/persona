package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	ErrReactionConflict = errors.New("reaction_conflict")
	ErrStaleSnapshot    = errors.New("stale_snapshot")
	ErrInvalidReaction  = errors.New("invalid_reaction")
)

type ReactionChange struct {
	History     string `json:"history"`
	ItemID      string `json:"item_id"`
	OpID        string `json:"op_id"`
	Key         string `json:"key"`
	Fingerprint string `json:"source_fingerprint"`
	Expected    *int64 `json:"expected_item_revision"`
}

type ReactionWrite struct {
	ReactionChange
	Assistant    bool
	Remove       bool
	Silent       bool
	ReactionID   string
	VerifiedTurn bool `json:"-"`
}

type Reaction struct {
	ItemID      string `json:"item_id"`
	Actor       string `json:"actor"`
	Key         string `json:"key"`
	Fingerprint string `json:"source_fingerprint"`
	Revision    int64  `json:"revision"`
}

type ReactionResult struct {
	History     string    `json:"history"`
	Changed     bool      `json:"changed"`
	Replayed    bool      `json:"replayed"`
	Base        int64     `json:"base_revision"`
	Revision    int64     `json:"revision"`
	Item        *Reaction `json:"item,omitempty"`
	Disposition string    `json:"disposition,omitempty"`
	ReactionID  string    `json:"reaction_id,omitempty"`
}

func (w ReactionWrite) valid() bool {
	if strings.TrimSpace(w.OpID) == "" || len(w.OpID) > 128 || len(w.ItemID) > 768 || len(w.History) > 512 || len(w.Fingerprint) > 256 {
		return false
	}
	if w.ItemID == "" {
		return w.Assistant && w.Silent && !w.Remove && w.Key == ""
	}
	if w.History == "" || w.Expected == nil || *w.Expected < 0 {
		return false
	}
	switch w.Key {
	case "thumbs_up", "ok", "get", "done", "plus1", "no", "kiss", "minus1", "thumbs_down", "heart", "joy", "clap", "thanks", "yes", "finger_heart":
		return true
	}
	return false
}

type reactionSource struct{ machine, session, item, digest string }

func reactionHistory(ctx context.Context, tx pgx.Tx, m, s string, lock bool) (string, *LogicalConversation, error) {
	var history string
	q := `SELECT history FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 AND deleted_at IS NULL`
	if lock {
		q += " FOR SHARE"
	}
	err := tx.QueryRow(ctx, q, m, s).Scan(&history)
	if err == nil {
		if !lock {
			return history, nil, nil
		}
		c, err := readLogicalConversation(ctx, tx, m, s)
		return history, c, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", nil, err
	}
	q = `SELECT history FROM conversation_histories WHERE machine_id=$1 AND session_id=$2
 AND NOT EXISTS(SELECT FROM conversation_segments WHERE machine_id=$1 AND session_id=$2)`
	if lock {
		q += " FOR UPDATE"
	}
	err = tx.QueryRow(ctx, q, m, s).Scan(&history)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrReactionConflict
	}
	return history, nil, err
}

func resolveReactionSource(ctx context.Context, tx pgx.Tx, m, s string, c *LogicalConversation, w ReactionWrite) (reactionSource, error) {
	seg := logwire.Segment{MachineID: m, SessionID: s, Ordinal: 1}
	if c != nil {
		seg = logwire.Segment{}
		for _, candidate := range c.Segments {
			if candidate.Ordinal < c.ClearFloorOrdinal || (candidate.State != "active" && candidate.State != "retired") {
				continue
			}
			if _, ok := candidate.SourceItemID(w.ItemID); ok {
				seg = candidate
				break
			}
		}
		if seg.ID == "" {
			return reactionSource{}, ErrReactionConflict
		}
	}
	id, ok := seg.SourceItemID(w.ItemID)
	if !ok {
		return reactionSource{}, ErrReactionConflict
	}
	src := reactionSource{machine: seg.MachineID, session: seg.SessionID, item: id}
	var history string
	err := tx.QueryRow(ctx, `SELECT history FROM conversation_histories WHERE machine_id=$1 AND session_id=$2 FOR UPDATE`, src.machine, src.session).Scan(&history)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && seg.SourceHistory != "" && !EquivalentSourceHistory(seg.SourceHistory, history)) {
		return src, ErrReactionConflict
	}
	if err != nil {
		return src, err
	}
	return src, nil
}

func (src *reactionSource) verify(ctx context.Context, tx pgx.Tx, w ReactionWrite) error {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT i.payload, md5(i.payload) FROM conversation_items i JOIN conversation_histories h USING(machine_id,session_id)
 LEFT JOIN conversation_segments g USING(machine_id,session_id)
 WHERE i.machine_id=$1 AND i.session_id=$2 AND i.item_id=$3 AND i.seq>coalesce(h.nav_clear_floor,0)
 AND (g.frozen_end IS NULL OR i.seq<=g.frozen_end)`, src.machine, src.session, src.item).Scan(&raw, &src.digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrReactionConflict
	}
	if err != nil {
		return err
	}
	var it proto.Item
	if json.Unmarshal(raw, &it) != nil || it.Kind != proto.KindText || (it.Role != "user" && it.Role != "assistant") {
		return ErrReactionConflict
	}
	fp := it.SourceFingerprint
	if proto.PositionalItemID(src.item) {
		if _, err := hex.DecodeString(fp); err != nil || len(fp) != 32 {
			return ErrReactionConflict
		}
	}
	if segment, _, ok := proto.ParseSegmentItemID(w.ItemID); ok && fp != "" {
		fp = proto.SegmentItemID(segment, fp)
	}
	if fp != w.Fingerprint {
		return ErrReactionConflict
	}
	return nil
}

func (d *DB) WriteReaction(ctx context.Context, m, s string, w ReactionWrite) (out ReactionResult, err error) {
	if !w.valid() {
		return out, ErrInvalidReaction
	}
	raw, _ := json.Marshal(w)
	hash := sha256.Sum256(raw)
	err = d.fencedWriteTx(ctx, "assistant_message_reactions", func(ctx context.Context, tx pgx.Tx) error {
		if err := conversationAvailableTx(ctx, tx, m, s); err != nil {
			return err
		}
		h, c, err := reactionHistory(ctx, tx, m, s, true)
		if err != nil {
			return err
		}
		if w.History != h && (w.ItemID != "" || w.History != "") {
			return ErrReactionConflict
		}
		var src reactionSource
		if w.ItemID != "" {
			src, err = resolveReactionSource(ctx, tx, m, s, c, w)
			if err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO assistant_message_reaction_ops(machine_id,session_id,op_id) VALUES($1,$2,'') ON CONFLICT DO NOTHING`, m, s); err != nil {
			return err
		}
		out.History = h
		if err = tx.QueryRow(ctx, `SELECT revision FROM assistant_message_reaction_ops WHERE machine_id=$1 AND session_id=$2 AND op_id='' FOR UPDATE`, m, s).Scan(&out.Base); err != nil {
			return err
		}
		if w.ItemID != "" {
			if err = src.verify(ctx, tx, w); err != nil {
				return err
			}
		}
		out.Revision = out.Base
		var cached, oldHash []byte
		err = tx.QueryRow(ctx, `SELECT request_hash,response FROM assistant_message_reaction_ops WHERE machine_id=$1 AND session_id=$2 AND op_id=$3 AND expires_at>now()`, m, s, w.OpID).Scan(&oldHash, &cached)
		if err == nil {
			if !bytes.Equal(hash[:], oldHash) {
				return ErrReactionConflict
			}
			if err = json.Unmarshal(cached, &out); err != nil {
				return err
			}
			out.Replayed = true
			if !w.VerifiedTurn {
				out.Disposition = ""
				out.ReactionID = ""
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if w.ItemID != "" {
			if err = out.apply(ctx, tx, m, s, w, src); err != nil {
				return err
			}
		}
		if w.Assistant && w.Silent && w.VerifiedTurn && w.ReactionID != "" {
			tag, err := tx.Exec(ctx, `UPDATE assistant_message_reaction_turns SET silent_closed=true,confirmed=true WHERE machine_id=$1 AND session_id=$2 AND history=$3 AND once_id=$4 AND owner_input='' AND NOT promoted AND NOT silent_closed`, m, s, h, w.ReactionID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				out.Disposition = "silent"
				out.ReactionID = w.ReactionID
			}
		}
		response, err := json.Marshal(out)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO assistant_message_reaction_ops(machine_id,session_id,op_id,request_hash,response,expires_at,item_id,source_machine,source_session,source_item,source_digest)
 VALUES($1,$2,$3,$4,$5,now()+interval '24 hours',$6,$7,$8,$9,$10)
 ON CONFLICT(machine_id,session_id,op_id) DO UPDATE SET request_hash=$4,response=$5,expires_at=excluded.expires_at,item_id=$6,source_machine=$7,source_session=$8,source_item=$9,source_digest=$10`, m, s, w.OpID, hash[:], response, w.ItemID, src.machine, src.session, src.item, src.digest)
		return err
	})
	return
}

func (out *ReactionResult) apply(ctx context.Context, tx pgx.Tx, m, s string, w ReactionWrite, src reactionSource) error {
	actor := "owner"
	if w.Assistant {
		actor = "assistant"
	}
	item := Reaction{Actor: actor, ItemID: w.ItemID}
	var digest string
	err := tx.QueryRow(ctx, `SELECT reaction_key,revision,fingerprint,source_digest FROM assistant_message_reactions WHERE machine_id=$1 AND session_id=$2 AND item_id=$3 AND actor=$4`, m, s, w.ItemID, actor).Scan(&item.Key, &item.Revision, &item.Fingerprint, &digest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if item.Revision != *w.Expected || (err == nil && (item.Fingerprint != w.Fingerprint || digest != src.digest)) || (w.Remove && item.Key != w.Key) {
		return ErrReactionConflict
	}
	if !w.Remove && item.Key == w.Key {
		out.Item = &item
		return nil
	}
	out.Changed = true
	out.Revision++
	if _, err = tx.Exec(ctx, `UPDATE assistant_message_reaction_ops SET revision=$3 WHERE machine_id=$1 AND session_id=$2 AND op_id=''`, m, s, out.Revision); err != nil {
		return err
	}
	if w.Remove {
		_, err = tx.Exec(ctx, `DELETE FROM assistant_message_reactions WHERE machine_id=$1 AND session_id=$2 AND item_id=$3 AND actor=$4`, m, s, w.ItemID, actor)
		return err
	}
	item.Key, item.Fingerprint, item.Revision = w.Key, w.Fingerprint, out.Revision
	out.Item = &item
	_, err = tx.Exec(ctx, `INSERT INTO assistant_message_reactions(machine_id,session_id,history,item_id,actor,reaction_key,fingerprint,revision,source_machine,source_session,source_item,source_digest)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT(machine_id,session_id,item_id,actor) DO UPDATE SET reaction_key=$6,revision=$8`, m, s, w.History, w.ItemID, actor, w.Key, w.Fingerprint, out.Revision, src.machine, src.session, src.item, src.digest)
	if err != nil || w.Assistant {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO assistant_message_reaction_deliveries(machine_id,session_id,item_id,revision,not_before) VALUES($1,$2,$3,$4,clock_timestamp()+interval '4 seconds')
 ON CONFLICT(machine_id,session_id,item_id) DO UPDATE SET revision=$4,not_before=excluded.not_before,claim_token='',claim_until=NULL`, m, s, w.ItemID, out.Revision)
	return err
}
