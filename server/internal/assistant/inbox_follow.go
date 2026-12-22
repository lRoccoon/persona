package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxage"
	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Following a matter up (docs/assistant/inbox.md "Following up"): an item stays one matter for as long as it goes on.
// It says where it happens (InboxItem.Where), who wrote its title (TitleBy), what it waits on and when to look at it
// again (Follow), and, as listed, its state as a key (Now) that every app puts in words from the same table
// (spec/fixtures/inbox/now.json).

// Who wrote an item's title and summary (InboxItem.TitleBy).
const (
	TitleByModel     = "model"     // the grouping model
	TitleByRules     = "rules"     // the connector's fallback grouping
	TitleByAssistant = "assistant" // the processing conversation
	TitleByUser      = "user"      // the user
	TitleByMerged    = "merged"    // the model, for rows the user merged (inbox_merge_title.go): grouping leaves it alone
)

// InboxFollow is the wire shape kept in assistantwire.
type InboxFollow = assistantwire.InboxFollow

// State keys (InboxItem.Now). The apps put each in words; "" (an older hub) leaves them on their own state words.
const (
	NowConfirmReply   = "confirm_reply"   // a reply suggestion waits for the user
	NowConfirmAgent   = "confirm_agent"   // an Agent suggestion waits for the user to start it
	NowConfirmHandoff = "confirm_handoff" // a handoff suggestion waits for the user to hand off to an existing conversation (#13562)
	NowConfirmTodo    = "confirm_todo"    // a to-do suggestion waits for the user to add it (#6480)
	NowDecide         = "decide"          // a suggestion handed back: the user decides
	NowQueued         = "queued"          // queued for the AI
	NowLooking        = "looking"         // the AI is looking
	NowAgentWorking   = "agent_working"   // an Agent it started is working
	NowWaiting        = "waiting"         // waiting on the other side (Follow says on whom, when to look again, the next step)
	NowFollowUpAsk    = "follow_up_ask"   // looked at again three times with nothing new: back to the user
	NowCheckDue       = "check_due"       // the time to look again came while the AI twin was off: back to the user
	NowFailed         = "failed"          // the AI could not finish (Handling.Error says why)
	NowNeedsYou       = "needs_you"       // needs the user, nothing prepared
	NowFYI            = "fyi"             // worth knowing
	NowFolded         = "folded"          // folded
	NowDoneReplied    = "done_replied"    // done: the user replied
	NowDoneManager    = "done_manager"    // done: the AI looked, nothing to do
	NowDoneUser       = "done_user"       // done: the user marked it done
	NowDoneRead       = "done_read"       // done: read elsewhere
	NowDoneDismissed  = "done_dismissed"  // done: the user dismissed it
	NowDoneMuted      = "done_muted"      // done: muted (done_by read; the newest done entry has By "muted")
	NowDoneSuperseded = "done_superseded" // done: a newer item took its place
	NowDoneAgedOut    = "done_aged_out"   // done: folded noise aged out
)

// inboxFollowUpAskChecks is how many consecutive looks with nothing new send the matter back to the user.
const inboxFollowUpAskChecks = 3

// nowKey is the item's state key, from the item alone (no clock, no settings: the list memo holds,
// inbox_list_memo.go). An unknown done_by has no mapped key: leave Now empty so the apps keep their own done words.
func (it *InboxItem) nowKey() string {
	var st inboxfollowadapt.NowState
	if !it.open() {
		latestDoneBy := ""
		if it.DoneBy == "read" {
			for i := len(it.Chain) - 1; i >= 0; i-- {
				if it.Chain[i].Kind == ChainDone {
					latestDoneBy = it.Chain[i].By
					break
				}
			}
		}
		st.Done(it.DoneBy, latestDoneBy, inboxage.Reason)
		return st.Record().NowKey
	}
	st.Open(it.Tier)
	if g := currentSuggestion(it); g != nil {
		st.Suggestion(g.Kind, g.Handback)
	}
	if h := it.Handling; h != nil {
		agentState, sid := "", ""
		if it.Agent != nil {
			agentState, sid = it.Agent.State, it.Agent.SessionID
		}
		st.Handling(h.State, agentState, sid)
	}
	if f := it.Follow; f != nil {
		st.Follow(f.Checks, f.Due)
	}
	return st.Record().NowKey
}

func (b *inboxBook) inboxWakeCandidates(cfg InboxAgentConfig, due []*InboxItem) []inboxreconcile.Wake[*InboxItem] {
	if !cfg.Enabled {
		return nil
	}
	return inboxreconcile.OrderWakes(b.items, due, func(it *InboxItem) *time.Time {
		if it != nil && it.open() && it.Agent != nil && it.Agent.SessionID != "" && it.Agent.DeferredAt != nil && slices.ContainsFunc(it.Agent.Pending, func(n inboxNote) bool { return n.Deferred }) {
			return it.Agent.DeferredAt
		}
		return nil
	}, func(it *InboxItem) *time.Time {
		if it.Agent != nil && it.Agent.SessionID != "" && it.Follow.Checks < inboxFollowUpAskChecks {
			return it.Follow.CheckAt
		}
		return nil
	}, func(it *InboxItem) string { return it.ID })
}

func (b *inboxBook) inboxRunning() int {
	running := 0
	for _, it := range b.items {
		if b.closing.Held(it) || inboxConversationRunning(it) {
			running++
		}
	}
	return running
}

// Escalation handles unseen content before a due check can consume it.
func (b *inboxBook) dueChecks(now time.Time) []*InboxItem {
	return inboxreconcile.OrderedDue(b.items, func(it *InboxItem) bool {
		return inboxFollowCheckDue(it, now) && (it.Agent != nil && it.Agent.Of == it.Last ||
			it.hasExternalReviewHistory() && (it.Agent == nil || it.Agent.SessionID == ""))
	}, func(it *InboxItem) (time.Time, string) { return *it.Follow.CheckAt, it.ID })
}

// admitFreshInboxWakes preserves the old immediate source path only while doing so cannot overtake an older queue
// entry. Anything else is left for checkInboxFollowUps, whose writes also cover items outside the current source round.
// fresh contains only items whose current source write already covers the admission mutation. Under b.mu.
func (b *inboxBook) admitFreshInboxWakes(cfg InboxAgentConfig, now time.Time, fresh map[*InboxItem]bool) {
	if !cfg.Enabled || len(fresh) == 0 {
		return
	}
	due := b.dueChecks(now)
	running := b.inboxRunning()
	for _, c := range b.inboxWakeCandidates(cfg, due) {
		item, source, check := c.Parts()
		if check || !source || !fresh[item] || running >= agentConcurrency(cfg) {
			return
		}
		b.admitInboxSourceWake(item, now)
		if inboxConversationRunning(item) {
			running++
		}
	}
}

// checkInboxFollowUps is the unified worker admission pass. Deferred source wakes use their first-deferred time and
// due checks use Follow.CheckAt; item id breaks ties. Already active conversations count before either kind, and every
// new admission consumes capacity immediately. Non-waking terminal due-check outcomes retain their old behavior.
func (s *Service) checkInboxFollowUps(ctx context.Context, cfg InboxAgentConfig, now time.Time) {
	b := &s.inbox
	now = now.UTC()
	b.mu.Lock()
	due := b.dueChecks(now)
	running := b.inboxRunning()
	var changed []*inboxWrite
	checked := map[*InboxItem]bool{}
	sourceAdmitted := map[*InboxItem]bool{}
	for _, c := range b.inboxWakeCandidates(cfg, due) {
		item, source, check := c.Parts()
		if running >= agentConcurrency(cfg) {
			break
		}
		w := beginWrite(item)
		if source {
			b.admitInboxSourceWake(item, now)
			sourceAdmitted[item] = true
		}
		if check {
			f := item.Follow
			f.Checks++
			f.Due, f.CheckAt = false, nil
			b.addInboxCheckChain(item, "check_started", now)
			clearTurnRetry(item.Agent, false)
			b.tell(item, inboxNote{Name: prompts.NoteCheck, Who: f.Who, Next: f.Next, Checks: f.Checks}, true, now)
			b.setHandling(item, HandlingLooking, "", now)
			checked[item] = true
		}
		b.settle(w)
		changed = append(changed, w)
		if inboxConversationRunning(item) {
			running++
		}
	}
	for _, it := range due {
		if checked[it] || sourceAdmitted[it] {
			continue // an admitted source wake owns this pass's slot, including after the third empty check
		}
		f := it.Follow
		hasConversation := it.Agent != nil && it.Agent.SessionID != ""
		if cfg.Enabled && hasConversation && f.Checks < inboxFollowUpAskChecks {
			continue // admitted above, or still due behind capacity and the older queue entries
		}
		w := beginWrite(it)
		switch {
		case !cfg.Enabled || !hasConversation:
			f.Due, f.CheckAt = true, nil
			it.Tier = TierAction
			b.setHandling(it, HandlingDone, "", now)
			b.addInboxCheckChain(it, "check_due", now)
		default:
			f.Due, f.CheckAt = false, nil
			it.Tier = TierAction
			b.setHandling(it, HandlingDone, "", now)
			b.chainAdd(it, InboxChainEntry{Kind: ChainCheck, At: now, Via: ViaAssistant,
				Text: i18n.T(b.userLang(), "assistant-inbox_chain.check_follow_up_ask")})
		}
		b.settle(w)
		changed = append(changed, w)
	}
	b.mu.Unlock()
	s.saveWrites(ctx, changed, "its due follow-up checks")
}

// inboxFollowCheckDue is one open matter waiting for its scheduled look, with no suggestion already awaiting the user.
// The caller holds the inbox lock.
func inboxFollowCheckDue(it *InboxItem, now time.Time) bool {
	return it != nil && it.open() && it.Handling != nil && it.Handling.State == HandlingWaiting && it.Follow != nil &&
		it.Follow.CheckAt != nil && !it.Follow.CheckAt.After(now) && currentSuggestion(it) == nil
}

// addInboxCheckChain records a server-written due-check step, with the next step when there is one. Under b.mu.
func (b *inboxBook) addInboxCheckChain(it *InboxItem, key string, now time.Time) {
	var args i18n.Args
	if next := it.Follow.Next; next != "" {
		key += "_next"
		args = i18n.Args{"next": next}
	}
	b.chainAdd(it, InboxChainEntry{Kind: ChainCheck, At: now, Via: ViaAssistant, Detail: it.Follow.Next,
		Text: i18n.T(b.userLang(), "assistant-inbox_chain."+key, args)})
}

// resumeInboxWaiting ends a turn that came from waiting without a suggestion: a recap-only answer, a timeout or an
// idle conversation all wait again rather than fail. The number of the check already made stays; waiting always has a
// next time, so a check that cleared it gets the default 24 hours. Under b.mu.
func (b *inboxBook) resumeInboxWaiting(it *InboxItem, now time.Time) {
	ensureInboxFollowCheckAt(it, now)
	if it.Agent != nil {
		it.Agent.Wake, it.Agent.TurnRetries = false, 0
	}
	b.setHandling(it, HandlingWaiting, "", now)
}

const inboxFollowDefault = 24 * time.Hour

type suggestFollow = assistantwire.TwinFollowInput

func parseSuggestFollow(f *suggestFollow, now time.Time) (*InboxFollow, error) {
	rec, err := inboxfollowadapt.ParseFollowInput(*f, instant.At(now))
	if err != nil {
		return nil, errSuggestion{err.Error()}
	}
	at := rec.CheckAt
	return &InboxFollow{Who: rec.Who, Next: rec.Next, CheckAt: &at, TargetKind: rec.TargetKind, TaskID: rec.TaskID, ExternalRef: rec.ExternalRef}, nil
}

// defaultInboxFollow is the follow-up after a reply the user sent in Persona.
func defaultInboxFollow(now time.Time) *InboxFollow {
	at := inboxfollowadapt.DefaultFollow("", instant.At(now)).CheckAt
	return &InboxFollow{CheckAt: &at}
}

// ensureInboxFollowCheckAt keeps a waiting matter scheduled (72h safety window for task waits, 24h otherwise).
func ensureInboxFollowCheckAt(it *InboxItem, now time.Time) {
	if it.Follow == nil {
		it.Follow = defaultInboxFollow(now)
	} else if it.Follow.CheckAt == nil {
		at := inboxfollowadapt.DefaultFollow(it.Follow.TargetKind, instant.At(now)).CheckAt
		it.Follow.CheckAt = &at
	}
}

func resetInboxFollowChecks(it *InboxItem) {
	if it.Follow != nil {
		it.Follow.Checks, it.Follow.Due = 0, false
	}
}

// waitForOtherSide records what the item waits on and a server-written chain entry. Under b.mu.
func (b *inboxBook) waitForOtherSide(it *InboxItem, follow *InboxFollow, via string, now time.Time, loc *time.Location, clearTurn bool) {
	if it.Follow != nil {
		follow.Checks = it.Follow.Checks
	}
	follow.Due, it.Follow = false, follow
	if clearTurn && it.Agent != nil {
		it.Agent.Wake, it.Agent.Back = false, ""
	}
	b.setHandling(it, HandlingWaiting, "", now)
	key, args := "waiting_reply", i18n.Args{"at": follow.CheckAt.In(loc).Format("01-02 15:04")}
	if follow.Who != "" {
		key, args["who"] = "waiting_who", follow.Who
	}
	b.chainAdd(it, InboxChainEntry{Kind: ChainWaiting, At: now.UTC(), Text: i18n.T(b.userLang(), "assistant-inbox_chain."+key, args), Detail: follow.Next, Via: via})
}
