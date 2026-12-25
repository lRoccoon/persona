package missingreply

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Recover looks at the latest settled exchange in an Assistant chat. Session.LastText can
// still hold an earlier answer when the current turn has only tools. Use the transcript and its
// input provenance instead. Missing or ambiguous evidence costs us a recovery, never a replay.
func (c *Component) Recover(ctx context.Context, machine string, sess proto.Session) {
	sid := sess.SessionID
	if sid == "" || Stopped(sess) ||
		len(sess.Queued) > 0 || todoruntime.BackgroundRunning(sess) || c.host.QueuedFor(sid) > 0 {
		return
	}
	switch sess.Status {
	case proto.StatusDone, proto.StatusIdle, proto.StatusOffline, proto.StatusInterrupted:
	default:
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cfg := c.emptyNudgeSettings(ctx)
	if !cfg.Enabled() {
		return // the owner switched automatic empty-turn nudges off: the web Retry row stays the recovery path
	}

	var page struct {
		Items   []proto.Item `json:"items"`
		HasMore *bool        `json:"has_more"`
	}
	if err := c.host.HistorySource(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{
		"session_id": sid, "turns": 1, "lazy_images": true,
	}, &page); err != nil {
		return
	}
	episode, ok := missingReplyEpisodeOf(page.Items)
	if !ok || (episode.owner.ClientMsgID == "" && (page.HasMore == nil || *page.HasMore)) || !missingFinalReply(episode.tail) {
		return
	}
	// A silent supervision finish legitimately ends the round quietly (#34570); never nudge it. The exchange
	// already rejects sourced/background inputs, but this explicit disposition covers a finish inside the page.
	if transcript.CompletedSilentRound(page.Items) {
		return
	}
	if c.host.HeldBy(ctx, machine, sid) != nil {
		return
	}

	lang := c.host.Lang(ctx)
	if sess.TurnError != "" {
		// An errored turn is never nudged, at any attempt. The first owner failure keeps its existing error card; once a
		// nudge is durable and that follow-up itself errored with no text, persist the manual-retry notice instead of
		// spending another model call up to the cap. Stopped turns are already excluded above.
		if episode.nudges > 0 {
			c.writeExhaustedNotice(ctx, machine, sid, episode.owner, lang)
		}
		return
	}
	// Every nudge is a distinct, deterministic attempt: the hub's send-once claim and the node tail guard make a
	// duplicated completion or manager failover deliver at most once per attempt, while a genuinely new empty nudge
	// turn advances the count. The count is the number of answer_again markers already durable in the transcript.
	if episode.nudges >= cfg.MaxAttempts() {
		c.writeExhaustedNotice(ctx, machine, sid, episode.owner, lang)
		return
	}
	attempt := episode.nudges + 1
	id := emptyNudgeID(machine, sid, episode.owner.ID, attempt)
	// A second completion event for the same attempt can arrive before the nudge reaches the transcript.
	if !c.claimMissingReplyAttempt(ctx, machine, sid, episode.owner, attempt) {
		return
	}
	params, err := c.host.SendParams(ctx, assistantwire.SendParams{MachineID: machine, SessionID: sid, Params: map[string]any{
		"session_id": sid,
		"text":       prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: lang.Name()}),
	}})
	if err == nil {
		if !c.replyInputCurrent(ctx, machine, sid, episode.owner) {
			return
		}
		params["client_msg_id"] = id
		params["answer_again_after"] = page.Items[len(page.Items)-1].ID
		err = c.host.Call(ctx, machine, assistantwire.DeviceAssistantAnswerAgain, params, nil)
	}
	if err == nil {
		c.host.Logf("assistant %s: asked for a missing reply again (%d/%d)", textfmt.Short(sid), attempt, cfg.MaxAttempts())
		return
	}
	var refused *rpc.Error
	if errors.As(err, &refused) && refused.Code == assistantwire.CodeAnswerAgainChanged {
		return // a newer message, Stop or work in progress won the race
	}
	c.host.Logf("assistant %s: could not ask for the missing reply again: %v", textfmt.Short(sid), err)
	// A delivery failure converges to the manual Retry notice rather than burning the remaining model nudges on an
	// unreachable runtime. The notice id stays stable per original owner turn so reloads do not duplicate it.
	c.writeExhaustedNotice(ctx, machine, sid, episode.owner, lang)
}

// writeExhaustedNotice records the one manual-retry notice for an owner turn whose automatic nudges are spent or
// could not be delivered. Its id covers the whole episode (not one attempt) so a client reload shows one line.
func (c *Component) writeExhaustedNotice(ctx context.Context, machine, sid string, owner proto.Item, lang i18n.Lang) {
	id := fmt.Sprintf("assistant-reply-%x", sha256.Sum256([]byte(machine+"\x00"+sid+"\x00"+owner.ID)))
	text := i18n.T(lang, "injected.answer_again_failed")
	writeCtx, writeCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer writeCancel()
	if !c.replyInputCurrent(writeCtx, machine, sid, owner) {
		return
	}
	if _, err := c.host.AppendFeedOnce(writeCtx, id, sid, assistantwire.FeedNotice, owner.ID, assistantwire.FeedNoticeBody{
		Text:                text,
		EmptyNudgeExhausted: true,
		OwnerItemID:         assistantwire.ConversationItemID(owner.ID),
	}); err != nil {
		c.host.Logf("assistant %s: could not record the missing reply notice", textfmt.Short(sid))
	}
}

// emptyNudgeID is the deterministic send-once id for one attempt of one owner turn.
func emptyNudgeID(machine, sid, ownerID string, attempt int) string {
	sum := sha256.Sum256([]byte(machine + "\x00" + sid + "\x00" + ownerID + "\x00" + strconv.Itoa(attempt)))
	return fmt.Sprintf("assistant-reply-%x-n%d", sum[:12], attempt)
}

// missingReplyEpisode is one owner turn plus every Persona answer_again nudge already durable in its page.
type missingReplyEpisode struct {
	owner  proto.Item
	tail   []proto.Item // output after the last nudge (or after the owner when there is no nudge)
	nudges int          // number of answer_again markers in the exchange
}

// missingReplyExchange returns the owner input and the output after it (or after Persona's follow-up).
// The node pages from the last user prompt, including subsequent automated inputs and wake boundaries.
// It is the one-nudge view of missingReplyEpisode.
func missingReplyExchange(items []proto.Item) (owner proto.Item, reply []proto.Item, retried, ok bool) {
	ep, ok := missingReplyEpisodeOf(items)
	if !ok {
		return proto.Item{}, nil, false, false
	}
	return ep.owner, ep.tail, ep.nudges > 0, true
}

// missingReplyEpisodeOf parses the paged turn. Every Persona answer_again marker between the owner and the tail
// counts as one consumed nudge; any other ordinary user input, queue marker, wake boundary or sourced message makes
// the attribution ambiguous and rejects the episode.
func missingReplyEpisodeOf(items []proto.Item) (missingReplyEpisode, bool) {
	var ep missingReplyEpisode
	if len(items) == 0 || len(items) >= sharedelegation.HandoffTurnMost {
		return ep, false
	}
	ep.owner = items[0]
	owner := ep.owner
	if msg, user := conversationhistory.Message(owner); !user || msg.Role != "user" || owner.ID == "" || owner.Queued || owner.Wake {
		return ep, false
	}
	ep.tail = items[1:]
	lastNudgeAt := -1
	for idx := 1; idx < len(items); idx++ {
		it := items[idx]
		if it.Wake {
			return ep, false
		}
		if it.Role != "user" || it.ToolUseID != "" || (it.Kind != proto.KindText && it.Kind != proto.KindImage) || it.Seq == owner.Seq {
			continue
		}
		// A generated follow-up is the only automated user line allowed in the exchange. An ordinary second input,
		// even if queued in the same turn, makes its attribution ambiguous.
		if it.Queued || it.ClientMsgID != "" || it.From != "" || prompts.ItemSource(it) != nil {
			return ep, false
		}
		in := prompts.ParseInjected(it.Text)
		if in == nil || in.State != "answer_again" {
			return ep, false
		}
		ep.nudges++
		lastNudgeAt = idx
	}
	if lastNudgeAt >= 0 {
		ep.tail = items[lastNudgeAt+1:]
	}
	return ep, true
}

func missingFinalReply(items []proto.Item) bool {
	if channel.Stopped(items) != "" || transcript.HasUserVisibleAction(items) {
		return false
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "assistant" || it.Narration {
			continue
		}
		switch it.Kind {
		case proto.KindThinking:
			// The node projects a foreground/background whole-reply sentinel as folded thinking.
			// It still means the turn gave no written answer; ordinary thoughts do not count.
			if it.FullSize == 0 && channel.Placeholder(it.Text) {
				return true
			}
			continue
		case proto.KindText:
		default:
			continue
		}
		if it.FullSize > 0 {
			return false // a clipped answer cannot be recognized as a whole-reply placeholder
		}
		if strings.TrimSpace(it.Text) != "" {
			return channel.Placeholder(it.Text)
		}
	}
	return true
}
