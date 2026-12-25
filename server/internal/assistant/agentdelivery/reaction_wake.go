package agentdelivery

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func reactionMode() string {
	switch v := os.Getenv("PERSONA_REACTION_WAKE_MODE"); v {
	case "", "auto":
		return "auto"
	case "negative_only", "context_only":
		return v
	default:
		return "context_only"
	}
}

func (a reactionService) Promote(ctx context.Context, m, s string) {
	if st := a.store(); st != nil {
		if err := st.PromoteReaction(ctx, m, s); err != nil {
			a.Log("reaction promotion: %v", err)
		}
	}
}

func (a reactionService) Settle(ctx context.Context, r assistantwire.ConversationSent) {
	if st := a.store(); st != nil && r.ClientMsgID != "" {
		if r.Outcome == assistantwire.ConversationUnknown {
			return
		}
		if r.Outcome == assistantwire.ConversationFailed {
			if err := st.ReactionNotSent(ctx, r.MachineID, r.SessionID, "", r.ClientMsgID); err != nil {
				a.Log("reaction carry refusal: %v", err)
			}
			return
		}
		if err := st.ConfirmReaction(ctx, r.MachineID, r.SessionID, "", r.ClientMsgID); err != nil {
			a.Log("reaction receipt: %v", err)
		}
	}
}

func reactionIdentity(l db.ReactionLease) string {
	return relayfold.MessageIDText(l.Session, l.Machine, "message_react", l.History, time.Unix(l.Revision, 0), l.Token)
}

func reactionContext(l db.ReactionLease) string {
	data, _ := json.Marshal(map[string]any{"history": l.History, "item_id": l.Item, "source_fingerprint": l.Fingerprint, "expected_item_revision": l.AssistantRevision})
	return fmt.Sprintf("Owner reacted %s. Target data for message_react: %s", l.Key, data)
}

type noNewReactionCarryKey struct{}

// WithNoNewReactionCarry marks a retry of an already-in-doubt owner send so
// Carry still promotes silent turns and reuses an existing carry for the same
// client_msg_id, without claiming a new pending reaction.
func WithNoNewReactionCarry(ctx context.Context) context.Context {
	return context.WithValue(ctx, noNewReactionCarryKey{}, true)
}

// Promote any unmarked real owner input before deciding whether this send may
// also carry pending reaction context. Reuse the original context on a retry
// of the same authenticated app message.
func (a reactionService) Carry(ctx context.Context, p assistantwire.SendParams, owner, own, marked, hasContent bool, params map[string]any) {
	st := a.store()
	if st == nil || !owner || !(p.Human || p.ReplyInput || p.ChannelOwner) || marked {
		return
	}
	m, s := p.MachineID, p.SessionID
	a.Promote(ctx, m, s)
	if !hasContent || !p.Human || !own || p.ReplyInput || p.ChannelOwner || p.VerbatimText {
		return
	}
	text, _ := params["text"].(string)
	if params["public"] == true || strings.HasPrefix(strings.TrimSpace(text), "/") {
		return
	}
	id, _ := params["client_msg_id"].(string)
	if id == "" || reactionMode() == "auto" || !a.writable(ctx, m, s, false) {
		return
	}
	body, err := st.ReactionCarry(ctx, m, s, id)
	if err != nil {
		return
	}
	if body == "" {
		if ctx.Value(noNewReactionCarryKey{}) != nil {
			return
		}
		mode := reactionMode()

		l, err := st.ClaimReaction(ctx, mode, m, s, true)
		if err != nil || l.Token == "" {
			return
		}
		body = "<persona-context kind=\"reaction\">" + reactionContext(l) + "</persona-context>"
		if err = st.StartReaction(ctx, l, reactionIdentity(l), body, id); err != nil {
			return
		}
	}
	if text != "" {
		params["text"] = body + "\n" + text
	} else {
		params["text"] = body
	}
}

func (a reactionService) live(ctx context.Context, m, s string) ([]proto.Item, error) {
	var page struct {
		Items []proto.Item `json:"items"`
	}
	err := a.Call(histguard.WithLiveRead(ctx), m, assistantwire.DeviceSessionItems, RelayTranscriptPageParams(s, 0), &page)
	return page.Items, err
}

func (a reactionService) wake(ctx context.Context, st reactionStore) error {
	mode := reactionMode()
	if mode == "context_only" {
		return nil
	}
	l, err := st.ClaimReaction(ctx, mode, "", "", false)
	if err != nil || l.Token == "" {
		return err
	}
	if !a.writable(ctx, l.Machine, l.Session, true) {
		return nil
	}
	id := reactionIdentity(l)
	body := "[Reaction " + id + "]\n" + reactionContext(l) + "\nAddress negative feedback briefly. Otherwise use message_react with silent=true, reaction_id=" + id + " and a fresh op_id to acknowledge quietly. To react back include target fields and key. After a silent receipt finish with one short closing line."
	src := &proto.MessageSource{Kind: proto.SourceReaction, ReactionID: proto.ReactionID(id)}
	params := map[string]any{"session_id": l.Session, "once_id": id, "resume_only": true, "message_source": src, "text": prompts.RelayMessageText(body, src, id)}
	if err = a.Prepare(ctx, l.Machine, l.Session, params); err != nil {
		return err
	}
	if err = st.StartReaction(ctx, l, id, body, ""); err != nil {
		return err
	}
	var reply struct {
		Queued bool `json:"queued"`
	}
	if err = a.Call(safetyrefusal.Automatic(ctx), l.Machine, assistantwire.DeviceAssistantSend, params, &reply); err != nil || reply.Queued {
		if err != nil && a.NotSent != nil && a.NotSent(err) {
			if retryErr := st.ReactionNotSent(ctx, l.Machine, l.Session, id, ""); retryErr != nil {
				return retryErr
			}
		}
		return err
	}
	return st.ConfirmReaction(ctx, l.Machine, l.Session, id, "")
}

// A missing transcript row is not negative proof. A lost RPC answer must
// never turn into a fresh wake, even after the node's once cache expires.
func (a reactionService) reconcile(ctx context.Context, st reactionStore) error {
	turns, err := st.UnconfirmedReactions(ctx)
	if err != nil {
		return err
	}
	for _, turn := range turns {
		items, err := a.live(ctx, turn.Machine, turn.Session)
		if err != nil {
			continue
		}
		for _, it := range items {
			if transcript.ReactionWakeID(it) == turn.OnceID || turn.OwnerInput != "" && it.ClientMsgID == turn.OwnerInput {
				if err = st.ConfirmReaction(ctx, turn.Machine, turn.Session, turn.OnceID, ""); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

func (a reactionService) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	nextCheck := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			st := a.store()
			if st == nil {
				continue
			}
			attempt, cancel := context.WithTimeout(ctx, 20*time.Second)
			if changes, err := st.ReactionInvalidations(attempt); err != nil {
				a.Log("reaction invalidation: %v", err)
			} else {
				for _, v := range changes {
					a.Broadcast(attempt, v.Machine, v.Session, v.History, v.Revision)
				}
			}
			if err := a.wake(attempt, st); err != nil {
				a.Log("reaction delivery: %v", err)
			}
			if now.After(nextCheck) {
				nextCheck = now.Add(time.Minute)
				if err := st.ExpireReactionReceipts(attempt); err != nil {
					a.Log("reaction expiry: %v", err)
				}
				if err := a.reconcile(attempt, st); err != nil {
					a.Log("reaction recovery: %v", err)
				}
			}
			cancel()
		}
	}
}
