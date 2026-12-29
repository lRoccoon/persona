package record

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// StartQueued reports whether the item waits for a conversation that is due to be started now. release is the key of the
// reason to take it off the queue instead; never says that the user's policy keeps conversations off it.
func (it *InboxItem) StartQueued(policy *assistantwire.InboxReplyPolicyConfig, never bool, now time.Time) (release string, due bool) {
	a := it.Agent
	if a == nil {
		return "", false
	}
	unstarted := inboxreconcile.IsUnstartedLooking(it.Open(), it.Handling != nil && it.Handling.State == HandlingLooking,
		a.SessionID, a.Of, it.Last, a.StartedAt != nil, a.Wake, a.HasReadyPending(), a.SavingRetry())
	queued := a.State == AgentQueued && a.SessionID == "" && it.Open() && !a.SavingRetry()
	if !queued && !unstarted {
		return "", false
	}
	compiled := CompileReplyPolicy(policy)
	pending := ReplyPolicyQueuePending(it, policy)
	ineligible := unstarted && !inboxreconcile.ReopenLookingEligible(it.Source, it.Kind, a.SessionID, it.Context, it.ExternallyRouted(), it.VisibilityExcluded, a.Of, it.Last)
	if key := inboxreconcile.QueuePolicyReleaseKey(never, ReplyPolicyQueueBlocked(it, policy), pending,
		unstarted && CompiledReplyPolicyPending(it, compiled), ReplyPolicyAllowsQueue(it, compiled), ineligible); key != "" {
		return key, false
	}
	return "", queued && !pending && a.StartDue(now)
}

// ChatKey names the chat the item is of, for what holds for a chat rather than one item; "" for none.
func (it *InboxItem) ChatKey() string {
	if it == nil {
		return ""
	}
	lark := cmp.Or(it.Lark, &assistantwire.InboxLark{})
	return inboxautoagent.ChatCooldownKey(it.Source, it.Kind, lark.AccountID, lark.FeedID,
		cmp.Or(it.Group, &assistantwire.InboxGroup{}).Thread, cmp.Or(it.Connector, &assistantwire.InboxConnector{}).Thread,
		it.Lark != nil, it.Lark != nil && it.Lark.IsGroup, it.Group != nil, it.Mail != nil, it.Doc != nil, it.Moment != nil)
}

// StartFailed settles a start that answered without a conversation: it is queued again for retryAt, or failed for reason.
func (a *InboxAgent) StartFailed(retryAt *time.Time, reason string) {
	a.MachineID, a.SessionID, a.StartedAt, a.RetryAfter = "", "", nil, retryAt
	a.State, a.Error = AgentQueued, ""
	if retryAt == nil {
		a.State, a.Error = AgentFailed, reason
	}
}

// ChainAgents are the Agents its history leads to.
func (it *InboxItem) ChainAgents() []inboxreconcile.ChainAgentTarget {
	return inboxreconcile.CollectChainAgents(it.Chain, func(e InboxChainEntry) (string, string, string, bool) {
		if e.Kind != ChainAgent || e.Link == nil || e.Link.Type != LinkSession {
			return "", "", "", false
		}
		return e.Link.MachineID, e.Link.SessionID, e.Text, true
	})
}
