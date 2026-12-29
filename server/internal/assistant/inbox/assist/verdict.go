package assist

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Why the model gave no tier (GET /api/v1/inbox triage.state).
const (
	Unconfigured = inboxcontext.TriageUnconfigured // the model's outcomes are TriageOutcome's (one definition)
	Paused       = inboxcontext.TriagePaused
	Failed       = inboxcontext.TriageFailed
	Timeout      = inboxcontext.TriageTimeout
	Behind       = "behind"   // not asked: the round had more new items than it sorts
	Excluded     = "excluded" // not asked: the source-privacy boundary leaves the item for the owner
)

// states are the reasons the apps are told, the most telling first.
var states = []string{Unconfigured, Paused, Failed, Timeout, Behind}

// MoreTelling reports whether state a says more than b, "" being none.
func MoreTelling(a, b string) bool {
	return b == "" || slices.Index(states, a) < slices.Index(states, b)
}

// Verdict is the model's answer about one item, or (State) why there is none.
type Verdict struct {
	tier, summary, reason string
	response              assistantwire.InboxResponseTier
	urgent                bool   // someone waits, a deadline is near, harm to the owner's own is under way or close (action only)
	state                 string // "" when answered
	why                   string // the state for people: "model out of quota"
	err                   error
	asked                 bool // the model was called; seen is what it was shown of the item
	off                   bool // the user switched the sorting off
	seen                  triagepace.Seen
}

func NoVerdict(state, why string, err error) Verdict {
	return Verdict{state: state, why: why, err: err}
}

func NewVerdict(tier, summary, reason string, urgent bool, response assistantwire.InboxResponseTier) Verdict {
	return Verdict{tier: tier, summary: summary, reason: reason, urgent: urgent, response: response}
}

// Called marks that a model was called, or would have been but for the user's setting (off).
func (v Verdict) Called(off bool) Verdict { v.asked, v.off = true, off; return v }

// Shown is v with what the model was shown of the item.
func (v Verdict) Shown(seen triagepace.Seen) Verdict { v.seen = seen; return v }

func (v Verdict) State() string   { return v.state }
func (v Verdict) Why() string     { return v.why }
func (v Verdict) Err() error      { return v.err }
func (v Verdict) Tier() string    { return v.tier }
func (v Verdict) Summary() string { return v.summary }
func (v Verdict) Reason() string  { return v.reason }
func (v Verdict) Urgent() bool    { return v.urgent }
