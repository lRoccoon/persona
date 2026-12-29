// Causal anchors: the server-side U7 chat timeline contract for assistant_feed
// (docs/review/ux-invariants.md, spec/fixtures/chat-timeline/README.md).
//
// The server assigns each new assistant_feed row an optional causal anchor: a turn identity
// (turn_id), an explicit transcript anchor item (after_item_id), a monotonically increasing
// causal sequence (causal_seq) and the causal epoch (causal_epoch) of the conversation
// generation that wrote it. Legacy rows keep zero anchors: nothing is fabricated from wall
// clock timestamps or body text. The clear fence is the persisted causal epoch and the
// highest pre-clear feed sequence, never the transcript clear_floor_seq coordinate.
package feedwindow

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// anchor is the optional causal anchor of one feed card.
type anchor struct {
	// TurnID identifies the conversation turn the card belongs to (for example the runtime's
	// turn key or the owner item id when no runtime key is known). Empty when unanchored.
	TurnID string
	// AfterItemID is the transcript item after which the card renders. Empty when unanchored.
	AfterItemID string
	// CausalSeq is the positive causal sequence assigned by the server; 0 when absent/legacy.
	CausalSeq int64
	// CausalEpoch is the positive causal generation; 0 when absent/legacy.
	CausalEpoch int64
}

// Normalize trims and bounds identifiers so one malformed caller cannot store an unbounded
// anchor. A zero or negative sequence or epoch stays absent rather than being fabricated.
func (a anchor) Normalize() anchor {
	a.TurnID = clipID(a.TurnID)
	a.AfterItemID = clipID(a.AfterItemID)
	if a.CausalSeq < 0 {
		a.CausalSeq = 0
	}
	if a.CausalEpoch < 0 {
		a.CausalEpoch = 0
	}
	return a
}

// NormalizeFeedItem normalizes the causal anchor fields of one wire feed item. Every direct
// writer and the central append path use it so identifiers are valid UTF-8 bounded to 512
// bytes on rune boundaries and negative values never become bogus anchors.
func NormalizeFeedItem(item assistantwire.FeedItem) assistantwire.FeedItem {
	a := anchor{TurnID: string(item.TurnID), AfterItemID: string(item.AfterItemID), CausalSeq: item.CausalSeq, CausalEpoch: item.CausalEpoch}.Normalize()
	item.TurnID = assistantwire.FeedTurnID(a.TurnID)
	item.AfterItemID = assistantwire.FeedAnchorItemID(a.AfterItemID)
	item.CausalSeq = a.CausalSeq
	item.CausalEpoch = a.CausalEpoch
	return item
}

func clipID(s string) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	if len(s) <= 512 {
		return s
	}
	n := 0
	for n < len(s) {
		_, size := utf8.DecodeRuneInString(s[n:])
		if n+size > 512 {
			break
		}
		n += size
	}
	return s[:n]
}

// Merge fills empty fields of a from b, keeping a's explicit anchor first.
func (a anchor) Merge(b anchor) anchor {
	if a.TurnID == "" {
		a.TurnID = b.TurnID
	}
	if a.AfterItemID == "" {
		a.AfterItemID = b.AfterItemID
	}
	return a.Normalize()
}

type anchorKey struct{}

// boundAnchor is the anchor a context carries for the cards of one conversation, the one the turn runs in. The zero
// boundAnchor anchors nothing.
type boundAnchor struct {
	conversation string
	find         func(context.Context) anchor
}

// anchorFromContext returns the anchor ctx carries for a card written to conversation. A card written to any other
// conversation than the turn's gets none: that conversation has no row of the turn, so a client would hold the card
// for a row that never arrives.
func anchorFromContext(ctx context.Context, conversation string) anchor {
	bound, _ := ctx.Value(anchorKey{}).(boundAnchor)
	if bound.find == nil || bound.conversation != conversation {
		return anchor{}
	}
	return bound.find(ctx)
}

// anchorFromBody recovers an explicit anchor a feed body already proves. A notice that names
// its owner item is anchored after that item and belongs to the same turn. Any other body
// contributes nothing; timestamps and arbitrary text are never turned into anchors.
func anchorFromBody(kind string, body json.RawMessage) anchor {
	if kind != assistantwire.FeedNotice || len(body) == 0 {
		return anchor{}
	}
	var b struct {
		OwnerItemID string `json:"owner_item_id"`
	}
	if json.Unmarshal(body, &b) != nil {
		return anchor{}
	}
	owner := clipID(b.OwnerItemID)
	if owner == "" {
		return anchor{}
	}
	return anchor{TurnID: owner, AfterItemID: owner}
}

// ClearFence returns the persisted clear fence for conversation: clearEpoch is the causal
// epoch of the latest committed clear and clearBeforeSeq is the highest pre-clear feed causal
// sequence. A store without causal state returns zero, which applies no fence.
func ClearFence(ctx context.Context, store any, conversation string) (clearEpoch, clearBeforeSeq int64, err error) {
	if reader, ok := store.(interface {
		FeedClearFence(context.Context, string) (int64, int64, error)
	}); ok {
		return reader.FeedClearFence(ctx, conversation)
	}
	return 0, 0, nil
}

// AfterClearKeeps reports whether one feed item survives the persisted clear fence. Legacy
// pre-U7 rows (causal_epoch == 0 and causal_seq == 0) stay governed by the existing
// clear_floor_at time window and are never fabricated into U7 rows. Every other item belongs
// to the post-clear generation only when its epoch reached clearEpoch and its sequence is
// above clearBeforeSeq; this never compares a feed sequence with transcript clear_floor_seq.
func AfterClearKeeps(item assistantwire.FeedItem, clearEpoch, clearBeforeSeq int64) bool {
	if clearEpoch <= 0 {
		return true
	}
	if item.CausalEpoch == 0 && item.CausalSeq == 0 {
		return true
	}
	if item.CausalEpoch < clearEpoch {
		return false
	}
	return item.CausalSeq > clearBeforeSeq
}

// FilterAfterClearFence returns the items that survive the persisted clear fence.
func FilterAfterClearFence(items []assistantwire.FeedItem, clearEpoch, clearBeforeSeq int64) []assistantwire.FeedItem {
	if clearEpoch <= 0 || len(items) == 0 {
		return items
	}
	out := make([]assistantwire.FeedItem, 0, len(items))
	for _, it := range items {
		if AfterClearKeeps(it, clearEpoch, clearBeforeSeq) {
			out = append(out, it)
		}
	}
	return out
}

// Retracts reports whether a received feed item is attributed to a removed historical tail:
// anchored after a removed item or belonging to a removed turn. Identity and anchor matching
// do not depend on wall-clock skew.
func Retracts(item assistantwire.FeedItem, removedItems, removedTurns map[string]bool) bool {
	after := string(item.AfterItemID)
	if after != "" && removedItems[after] {
		return true
	}
	turn := string(item.TurnID)
	return turn != "" && (removedTurns[turn] || removedItems[turn])
}

// CausalAllocator is implemented by stores that allocate per-conversation causal anchors
// atomically (db.DB.NextFeedCausal).
type CausalAllocator interface {
	NextFeedCausal(context.Context, string) (int64, int64, error)
}

// WithTurnAnchor carries the identity of a turn of conversation, and the transcript item its cards render after, to the
// feed write path. Only cards written to conversation take them.
func WithTurnAnchor(ctx context.Context, conversation, turnID, afterItemID string) context.Context {
	known := anchor{TurnID: turnID, AfterItemID: afterItemID}.Normalize()
	return context.WithValue(ctx, anchorKey{}, boundAnchor{conversation: conversation, find: func(context.Context) anchor { return known }})
}

// WithTurnLookup is WithTurnAnchor for a request that seldom writes a card: find reads the turn when the first card
// needs it, and every later card of the request takes the same answer. Empty results leave the cards unanchored.
func WithTurnLookup(ctx context.Context, conversation string, find func(context.Context) (turnID, afterItemID string)) context.Context {
	var once sync.Once
	var found anchor
	return context.WithValue(ctx, anchorKey{}, boundAnchor{conversation: conversation, find: func(ctx context.Context) anchor {
		once.Do(func() {
			turnID, afterItemID := find(ctx)
			found = anchor{TurnID: turnID, AfterItemID: afterItemID}.Normalize()
		})
		return found
	}})
}

// WithoutTurnAnchor drops the turn anchor ctx carries, for a card that no turn of its conversation caused. An anchor the
// item or its body names still applies.
func WithoutTurnAnchor(ctx context.Context) context.Context {
	return context.WithValue(ctx, anchorKey{}, boundAnchor{})
}

// Anchored fills the turn and the transcript item of one feed write and allocates nothing. Explicit existing fields win,
// then the anchor ctx carries for the item's conversation; a notice body that names its owner item contributes the
// remaining fields. A writer whose insert allocates the sequence in its own transaction calls it instead of
// ResolveWrite, before the transaction and outside any lock: the anchor can need a transcript read.
func Anchored(ctx context.Context, item assistantwire.FeedItem) assistantwire.FeedItem {
	return anchored(ctx, item.Kind, item)
}

func anchored(ctx context.Context, kind string, item assistantwire.FeedItem) assistantwire.FeedItem {
	item = NormalizeFeedItem(item)
	existing := anchor{TurnID: string(item.TurnID), AfterItemID: string(item.AfterItemID)}
	resolved := existing.Merge(anchorFromContext(ctx, item.Conversation)).Merge(anchorFromBody(kind, item.Body))
	item.TurnID, item.AfterItemID = assistantwire.FeedTurnID(resolved.TurnID), assistantwire.FeedAnchorItemID(resolved.AfterItemID)
	return item
}

// ResolveWrite is Anchored with the sequence of the write. When store implements
// CausalAllocator the server-assigned causal sequence and epoch are allocated atomically
// before the insert and are therefore identical on the live broadcast, the stored row and
// every later read. Stores without causal allocation (older managers or test doubles) keep
// zero fields, the U7 legacy path.
func ResolveWrite(ctx context.Context, kind string, item assistantwire.FeedItem, store any) (assistantwire.FeedItem, error) {
	item = anchored(ctx, kind, item)
	if alloc, ok := store.(CausalAllocator); ok {
		seq, epoch, err := alloc.NextFeedCausal(ctx, item.Conversation)
		if err != nil {
			return item, err
		}
		item.CausalSeq, item.CausalEpoch = seq, epoch
	}
	return NormalizeFeedItem(item), nil
}
