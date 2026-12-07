package taskapp

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// ErrExternalVerdict indicates that external Inbox triage returned a decision outside eligible candidates.
var ErrExternalVerdict = errors.New("external Inbox triage returned a decision outside the eligible candidates")

// ExternalCandidate holds one eligible external-routing recipient and its resolved policy.
type ExternalCandidate struct {
	target   w.ExternalInboxTarget
	title    string
	scope    string
	status   string
	policy   w.ExternalPolicy
	owner    bool
	delivery bool
	at       time.Time
}

// NewExternalCandidate constructs an ExternalCandidate.
func NewExternalCandidate(target w.ExternalInboxTarget, title, scope, status string, policy w.ExternalPolicy, owner, delivery bool, at time.Time) ExternalCandidate {
	return ExternalCandidate{target: target, title: title, scope: scope, status: status, policy: policy, owner: owner, delivery: delivery, at: at}
}

func (c ExternalCandidate) Target() w.ExternalInboxTarget { return c.target }
func (c ExternalCandidate) Title() string                 { return c.title }
func (c ExternalCandidate) Scope() string                 { return c.scope }
func (c ExternalCandidate) Status() string                { return c.status }
func (c ExternalCandidate) Owner() bool                   { return c.owner }
func (c ExternalCandidate) Recipient() w.ExternalInboxDelivery {
	return w.ExternalInboxDelivery{Target: c.target, Scope: c.target}
}

// ExternalSelection holds the resolved routing scope, eligible candidates, and matched watches.
type ExternalSelection struct {
	scope      w.ExternalRef
	candidates []ExternalCandidate
	watches    []w.ExternalWatch
	readyAt    time.Time
	unmatched  bool
}

// NewExternalSelection constructs an ExternalSelection.
func NewExternalSelection(scope w.ExternalRef, candidates []ExternalCandidate, watches []w.ExternalWatch, readyAt time.Time, unmatched bool) ExternalSelection {
	return ExternalSelection{scope: scope, candidates: candidates, watches: watches, readyAt: readyAt, unmatched: unmatched}
}

func (s ExternalSelection) Scope() w.ExternalRef            { return s.scope }
func (s ExternalSelection) Candidates() []ExternalCandidate { return s.candidates }
func (s ExternalSelection) Watches() []w.ExternalWatch      { return s.watches }
func (s ExternalSelection) ReadyAt() time.Time              { return s.readyAt }
func (s ExternalSelection) Unmatched() bool                 { return s.unmatched }

// DeliveryTime returns when delivery d is ready under the resolved candidate policy.
func (s ExternalSelection) DeliveryTime(d w.ExternalInboxDelivery, owner bool) (time.Time, bool) {
	for _, c := range s.candidates {
		if c.target != d.Scope || owner && !c.owner {
			continue
		}
		if d.AutoTodo && *c.policy.NewItemPolicy != "auto_todo" {
			break
		}
		return c.at, true
	}
	return time.Time{}, false
}

// DeliveryRoute returns the resolved delivery route for d.
func (s ExternalSelection) DeliveryRoute(d w.ExternalInboxDelivery) w.ExternalDeliveryRoute {
	for _, c := range s.candidates {
		if c.target == d.Scope && c.policy.DeliveryRoute != nil {
			return *c.policy.DeliveryRoute
		}
	}
	return w.ExternalDeliveryAuto
}

// SelectExternalCandidates chooses the first scope with a live, eligible candidate.
func SelectExternalCandidates(
	work w.ExternalInboxWork,
	config w.ExternalRoutingConfiguration,
	brief func(w.ExternalInboxTarget) (title, scope, status string, ok bool),
) (ExternalSelection, error) {
	var result ExternalSelection
	if len(work.Path) == 0 {
		return result, errors.New("external Inbox event has no reference path")
	}
	result.watches = SelectExternalWatches(work.ExternalInboxEvent, config.Watches)
	if work.WatchOnly {
		return result, nil
	}
	explicit := map[w.ExternalBindingID]*w.ExternalBinding{}
	for i := range config.Bindings {
		b := &config.Bindings[i]
		explicit[b.ID] = b
	}
	links := map[w.ExternalInboxTarget]w.ExternalRepositoryRole{}
	for _, m := range config.Lookup.Matches {
		if m.Source == w.ExternalBindingRepositoryLink {
			target := w.ExternalInboxTarget{ID: m.TargetID, Kind: m.TargetKind}
			if links[target] != "reference" {
				links[target] = m.RepositoryRole
			}
		}
	}
	seen := map[w.ExternalInboxTarget]bool{}
	for _, scope := range work.Path {
		for _, m := range config.Lookup.Matches {
			if m.ExternalRef != scope || m.TargetKind == w.ExternalTargetWatch {
				continue
			}
			target := w.ExternalInboxTarget{ID: m.TargetID, Kind: m.TargetKind}
			if seen[target] {
				continue
			}
			title, sc, status, open := brief(target)
			if !open {
				continue
			}
			effective, err := externalbindingadapt.Resolve(work.Path[0], config.Policies, explicit[m.BindingID])
			if err != nil {
				return result, err
			}
			policy := effective.Policy
			at, enabled := ExternalPolicyTime(work.ReceivedAt, policy)
			if !enabled && effective.Provenance.Mode.Source == w.ExternalPolicyDefault {
				continue
			}
			seen[target] = true
			if !enabled || !ExternalFilterMatches(policy.PreFilter, work.ExternalInboxEvent) {
				continue
			}
			owner := *policy.ActionRole == "owner" && links[target] != "reference"
			result.candidates = append(result.candidates, ExternalCandidate{
				target: target, title: title, scope: sc, status: status,
				policy: policy, owner: owner, delivery: owner && links[target] == "delivery", at: at,
			})
			if result.readyAt.IsZero() || at.Before(result.readyAt) {
				result.readyAt = at
			}
		}
		if len(result.candidates) > 0 {
			result.scope = scope
			return result, nil
		}
	}
	if len(seen) != 0 {
		return result, nil
	}
	effective, err := externalbindingadapt.Resolve(work.Path[0], config.Policies, nil)
	if err != nil {
		return result, err
	}
	at, enabled := ExternalPolicyTime(work.ReceivedAt, effective.Policy)
	if enabled && ExternalFilterMatches(effective.Policy.PreFilter, work.ExternalInboxEvent) {
		result.readyAt, result.unmatched = at, true
	}
	return result, nil
}

// DeterministicExternalPlan builds a routing plan without calling the triage model when unambiguous.
func DeterministicExternalPlan(work w.ExternalInboxWork, sel ExternalSelection, tier, tierFYI string) (w.ExternalInboxPlan, bool) {
	var plan w.ExternalInboxPlan
	if tier == tierFYI {
		for _, c := range sel.candidates {
			plan.FYI = append(plan.FYI, c.Recipient())
		}
		return plan, true
	}
	if tier == "" && (len(sel.candidates) > 0 || sel.unmatched) {
		return plan, false
	}
	if sel.unmatched {
		plan.Ask = true
		return plan, true
	}
	switch len(sel.candidates) {
	case 0:
		return plan, true
	case 1:
		c := sel.candidates[0]
		if c.owner {
			plan.Owner = new(c.Recipient())
		} else {
			plan.FYI = append(plan.FYI, c.Recipient())
		}
		return plan, true
	}
	if !CodeDeliveryRef(work.Ref) {
		return plan, false
	}
	for _, preferDelivery := range []bool{true, false} {
		var found *w.ExternalInboxDelivery
		for _, c := range sel.candidates {
			if !c.owner || c.target.Kind != w.ExternalTargetTodo || (preferDelivery && !c.delivery) {
				continue
			}
			if found != nil {
				return plan, false
			}
			found = new(c.Recipient())
		}
		if found != nil {
			plan.Owner = found
			break
		}
	}
	if plan.Owner == nil && slices.ContainsFunc(sel.candidates, func(c ExternalCandidate) bool { return c.owner }) {
		return plan, false
	}
	for _, c := range sel.candidates {
		if !c.owner {
			plan.FYI = append(plan.FYI, c.Recipient())
		}
	}
	return plan, true
}

// ExternalPlanFromVerdict validates and translates a model triage verdict into a delivery plan.
func ExternalPlanFromVerdict(
	work w.ExternalInboxWork,
	sel ExternalSelection,
	disposition string,
	owner *w.ExternalInboxTarget,
	fyi []w.ExternalInboxTarget,
) (w.ExternalInboxPlan, error) {
	var plan w.ExternalInboxPlan
	switch disposition {
	case "ignore":
		if owner != nil || len(fyi) != 0 {
			return plan, ErrExternalVerdict
		}
		return plan, nil
	case "new":
		if owner != nil || len(fyi) != 0 {
			return plan, ErrExternalVerdict
		}
		var direction *ExternalCandidate
		for _, candidate := range sel.candidates {
			if candidate.owner && candidate.target.Kind == w.ExternalTargetDirection && *candidate.policy.NewItemPolicy == "auto_todo" {
				if direction != nil {
					plan.Ask = true
					return plan, nil
				}
				direction = new(candidate)
			}
		}
		if direction != nil {
			plan.Owner = new(direction.Recipient())
			plan.Owner.Target = w.ExternalInboxTarget{ID: w.ExternalTargetID("todo_" + work.Key), Kind: w.ExternalTargetTodo}
			plan.Owner.AutoTodo = true
		} else {
			plan.Ask = true
		}
	case "fyi", "assign":
		if disposition == "fyi" && owner != nil || owner == nil && len(fyi) == 0 {
			return plan, ErrExternalVerdict
		}
		find := func(target w.ExternalInboxTarget) (ExternalCandidate, bool) {
			for _, c := range sel.candidates {
				if c.target == target {
					return c, true
				}
			}
			return ExternalCandidate{}, false
		}
		if owner != nil {
			c, ok := find(*owner)
			if !ok || !c.owner {
				return plan, ErrExternalVerdict
			}
			plan.Owner = new(c.Recipient())
		}
		seen := map[w.ExternalInboxTarget]bool{}
		for _, target := range fyi {
			c, ok := find(target)
			if !ok || (owner != nil && target == *owner) {
				return w.ExternalInboxPlan{}, ErrExternalVerdict
			}
			if !seen[target] {
				plan.FYI = append(plan.FYI, c.Recipient())
				seen[target] = true
			}
		}
	default:
		return plan, ErrExternalVerdict
	}
	return plan, nil
}

// BuildExternalInboxEvents stamps canonical event keys and action signals onto captured external inbox events.
func BuildExternalInboxEvents(
	path []w.ExternalRef,
	isMail bool,
	kind string,
	event w.ExternalInboxEvent,
	ids []string,
	hash func(string) string,
) []w.ExternalInboxEvent {
	if len(path) == 0 {
		return nil
	}
	var events []w.ExternalInboxEvent
	event.SharedCursor = len(ids) > 1
	for _, id := range ids {
		if id == "" {
			continue
		}
		event.Ref, event.EventID = path[0], w.ExternalEventID(id)
		if isMail && strings.HasPrefix(id, "message:") {
			event.Ref.Container = w.ExternalRefNode{}
		}
		if len(id) > 512 || strings.ContainsRune(id, 0) {
			event.EventID = w.ExternalEventID("cursor:" + hash(id))
		}
		if CodeActionSignal(event.Ref, kind, event.EventID) {
			event.Signal = w.ExternalInboxSignalAction
		} else {
			event.Signal = ""
		}
		ref, _ := json.Marshal(event.Ref)
		event.Key = hash("external inbox\n" + string(ref) + "\n" + string(event.EventID))
		events = append(events, event)
	}
	return events
}
