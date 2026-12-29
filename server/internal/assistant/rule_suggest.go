package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// A rule after the same answer three times (#4929, docs/assistant/unified-entry.md "A rule after the same answer
// three times"). When the owner gave the same answer to the same kind of card for the same scope ruleSuggestAfter
// times within ruleSuggestWindow, the next card of that kind and scope carries a proto.RuleSuggestion: Always makes
// the rule, Not now silences the line for ruleQuietFor. Three kinds:
//
//   - plan_start: Start on plan cards for tasks that change files in one directory of one computer. Always adds the
//     tasks.trust entry "Start these directly" adds.
//   - standing_authorization: the go-ahead for merge, push or deploy-test in one directory of one computer (a decision's
//     option, or Yes to a plain confirmation). Always grants a standing authorization for it, with the owner's answer
//     as the quote, through the checks and the store every grant goes through.
//   - delegate: a question a supervisor passed up, answered with what it recommended. Always stores no rule: the
//     suggestion names the agents.delegate setting.
//
// Nothing is counted in a table of its own: the plans the owner started (task_plans, PlanTask.OwnerStarted), the
// decisions kept on to-dos (todo_decisions) and the ask_escalated and owner_decided work events are read when a card
// is made. The tap
// on Always is the owner's own approval, as Start is: only the two routes below make a rule, they take a full
// device's request only, and no tool of a model or an agent reaches them.
const (
	// ruleSuggestAfter is how many identical answers in a row earn the suggestion.
	ruleSuggestAfter = 3
	// ruleSuggestWindow is how far back the answers are counted.
	ruleSuggestWindow = 14 * 24 * time.Hour
	// ruleQuietFor is how long a kind and scope is not suggested again after Not now, or after Always (so that
	// removing the rule does not bring the line straight back).
	ruleQuietFor = 30 * 24 * time.Hour
	// ruleCacheFor is how long the count read for one card serves the next ones.
	ruleCacheFor = 30 * time.Second

	ruleSuggestKey = "assistant.rule_suggestions"

	ruleKindPlanStart = "plan_start"
	ruleKindStanding  = "standing_authorization"
	ruleKindDelegate  = "delegate"

	ruleDelegateSetting = "agents.delegate"

	// ruleDecidedEvent is the work event written when the owner chose an option of a task's decision (chooseOption,
	// takeRecommendation): {todo, decision, why_owner}. The decision's row does not keep why the owner was asked, and
	// only a decision with this event, asked for a reason a rule may cover, is counted.
	ruleDecidedEvent = "owner_decided"
	// ruleMessageSendEvent is the work event written when the owner explicitly approves or declines a verified
	// larkcli bot message_send card for an exact oc_ group: {channel, target, scenario, identity, approved, interaction}.
	// Personal/user sends (identity=="user" / send-as-user), wildcards, and non-larkcli channels are never recorded or counted.
	ruleMessageSendEvent = "owner_message_send"
)

var errRuleSuggestionGone = errors.New("no such rule suggestion")

// ruleSuggestBook is the setting assistant.rule_suggestions: when each suggestion (by id) was last answered.
type ruleSuggestBook struct {
	NotNow map[string]time.Time `json:"not_now"`
}

// ruleSuggestState serializes the book's read-modify-writes and keeps the last count for ruleCacheFor.
type ruleSuggestState struct {
	mu    sync.Mutex
	at    time.Time
	cands map[string]*ruleCandidate
	// evidence: what is counted, when it is not the database (tests).
	evidence ruleEvidenceStore
}

func (r *ruleSuggestState) forget() {
	r.mu.Lock()
	r.at, r.cands = time.Time{}, nil
	r.mu.Unlock()
}

// ruleCandidate is a rule the owner's answers earned: what Always would make.
type ruleCandidate struct {
	id, kind string
	count    int
	quiet    bool // answered Not now (or Always) within ruleQuietFor
	// plan_start: the kind tasks.trust would remember (trustKey of task).
	task PlanTask
	// standing_authorization: the grant's scope, and the owner's latest answer as its quote (ruleQuote).
	machineID, directory, action, quote string
	// standing_authorization (message): verified larkcli bot exact group scope (never identity=="user").
	messages *MessageAuthorization
}

func ruleSuggestionID(kind, scope string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + scope))
	return "rs_" + hex.EncodeToString(sum[:8])
}

func ruleStandingScope(machineID, directory, action string) string {
	return machineID + "\x00" + directory + "\x00" + action
}

// Learn only from confirmed assistant sends to the authorized group route.
func ruleMessageSendEligible(channel, target, scenario, identity string) bool {
	return scenario == "assistant_message" && outboundvoice.AuthorizedBotGroup(channel, target, identity)
}

func ruleMessageStandingScope(channel, target, scenario, identity string) string {
	return "messages\x00" + channel + "\x00" + target + "\x00" + scenario + "\x00" + identity
}

// ---- reading an answer ----

var ruleAction = cardpolicy.RuleAction

// ---- counting ----

// ruleEvidenceStore is what the count reads besides the settings; the database has all three.
type ruleEvidenceStore interface {
	TodoDecisionsSince(ctx context.Context, since time.Time) ([]db.TodoDecisionRow, error)
	TaskPlansMadeSince(ctx context.Context, since time.Time) ([]db.TaskPlanRow, error)
	WorkEventsBetween(ctx context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error)
}

var _ ruleEvidenceStore = (*db.DB)(nil)

// ruleEvidence is where the answers are read from; nil without a database: nothing is counted or suggested then.
func (s *Service) ruleEvidence() ruleEvidenceStore {
	if s.rules.evidence != nil {
		return s.rules.evidence
	}
	st, _ := s.store().(ruleEvidenceStore)
	return st
}

// ruleStartable identifies file-changing work that can contribute to a reusable start rule.
func ruleStartable(t PlanTask) bool {
	return !t.Readonly && !t.Skipped && t.Parent == "" && t.Machine != "" && t.Cwd != "" && t.OwnerStep != ownerStepIrreversible
}

// rulePlanRuns counts, per kind (trustKey), the plans (oldest first) the owner started in a row up to the latest; a
// dismissed plan starts its kinds' count again, and a plan the hub started without asking counts neither way. task is
// what tasks.trust would remember for the kind.
func rulePlanRuns(plans []*TaskPlan) (runs map[string]int, task map[string]PlanTask) {
	runs, task = map[string]int{}, map[string]PlanTask{}
	for _, p := range plans {
		seen := map[string]bool{} // a plan counts once for a kind, however many of its tasks are of it
		for _, t := range p.Tasks {
			k := trustKey(t)
			if !ruleStartable(t) || seen[k] {
				continue
			}
			seen[k] = true
			switch {
			case p.State == planDismissed:
				runs[k] = 0
			case p.State == planStarted && t.OwnerStarted:
				runs[k]++
				// The repository's folder when it is the kind (#8259): what the suggestion names and tasks.trust keeps.
				task[k] = PlanTask{Machine: t.Machine, Cwd: firstNonEmpty(t.Repo, t.Cwd), Repo: t.Repo}
			}
		}
	}
	return runs, task
}

// ruleEscalation is a card a supervisor passed up to the owner, as its ask_escalated work event keeps it.
type ruleEscalation struct {
	question  bool   // a question card: an approval's or a plan's answer is never counted
	recommend string // what the supervisor recommended; "": nothing
}

// ruleEscalations reads the ask_escalated events by card; an event from before the card was kept names none.
func ruleEscalations(events []db.WorkEvent) map[string]ruleEscalation {
	out := map[string]ruleEscalation{}
	for _, e := range events {
		card, _ := e.Detail["card"].(string)
		if e.Kind != "ask_escalated" || card == "" {
			continue
		}
		kind, _ := e.Detail["kind"].(string)
		recommend, _ := e.Detail["recommend"].(string)
		out[card] = ruleEscalation{question: kind == proto.IxQuestion, recommend: recommend}
	}
	return out
}

// ruleOwnerDecisions reads the owner_decided events: why the owner was asked each decision they chose an option of, by
// the decision's id.
func ruleOwnerDecisions(events []db.WorkEvent) map[string]string {
	out := map[string]string{}
	for _, e := range events {
		if id, _ := e.Detail["decision"].(string); e.Kind == ruleDecidedEvent && id != "" {
			out[id], _ = e.Detail["why_owner"].(string)
		}
	}
	return out
}

// ownerDecided keeps that the owner chose an option of task todo's decision, kept as decision, and why they were the
// one asked (ruleDecidedEvent).
func (s *Service) ownerDecided(todo, decision, whyOwner string) {
	s.workEvent("", "", ruleDecidedEvent, map[string]any{"todo": todo, "decision": decision, "why_owner": whyOwner})
}

// ownerMessageSendDecided records an explicit owner approval or decline for a verified larkcli bot
// group message_send card so 3 consecutive approvals can suggest a standing authorization.
func (s *Service) ownerMessageSendDecided(ctx context.Context, machine, session, channel, target, scenario, identity string, approved bool, interactionID string) {
	if !ruleMessageSendEligible(channel, target, scenario, identity) {
		return
	}
	s.workEventNow(context.WithoutCancel(ctx), machine, session, ruleMessageSendEvent, map[string]any{
		"channel":     channel,
		"target":      target,
		"scenario":    scenario,
		"identity":    identity,
		"approved":    approved,
		"interaction": interactionID,
	})
	s.rules.forget()
}

type ruleMessageSendRun struct {
	n        int
	messages MessageAuthorization
}

// ruleMessageSendRuns counts consecutive owner approvals per verified larkcli bot group target
// within the window (events oldest first). Replayed interaction IDs are deduplicated per scope,
// and any explicit decline resets that target's streak to 0.
func ruleMessageSendRuns(events []db.WorkEvent) map[string]*ruleMessageSendRun {
	runs := map[string]*ruleMessageSendRun{}
	seenInteractions := map[string]bool{}
	for _, e := range events {
		if e.Kind != ruleMessageSendEvent {
			continue
		}
		channel, _ := e.Detail["channel"].(string)
		target, _ := e.Detail["target"].(string)
		scenario, _ := e.Detail["scenario"].(string)
		identity, _ := e.Detail["identity"].(string)
		approved, hasApproved := e.Detail["approved"].(bool)
		if !hasApproved || !ruleMessageSendEligible(channel, target, scenario, identity) {
			continue
		}
		k := ruleMessageStandingScope(channel, target, scenario, identity)
		if ixID, _ := e.Detail["interaction"].(string); ixID != "" {
			seenKey := k + "\x00" + ixID
			if seenInteractions[seenKey] {
				continue
			}
			seenInteractions[seenKey] = true
		}
		if runs[k] == nil {
			runs[k] = &ruleMessageSendRun{
				messages: MessageAuthorization{
					Channel:  channel,
					Target:   target,
					Scenario: scenario,
					Identity: identity,
				},
			}
		}
		if !approved {
			runs[k].n = 0
			continue
		}
		runs[k].n++
	}
	return runs
}

// ruleQuote is what a suggested grant keeps as the owner's words: the option they chose, after the question only when
// that is a plain confirmation of the action ("Merge the PR now? → Yes"). Both are held to a fixed pattern
// (standingRequest, ruleActionLabel): the free text an agent or a supervisor wrote around a decision is never quoted,
// since a grant's quote is read to later agents as what the owner said.
func ruleQuote(question, choice string) string {
	question, choice = strings.TrimSpace(question), clip(oneLine(choice), 120)
	if len(cardpolicy.StandingRequestSubmatch(question)) > 0 {
		return clip(oneLine(question), 300) + " → " + choice
	}
	return choice
}

// ruleStandingRun is the go-aheads the owner gave in a row for one action in one directory of one computer.
type ruleStandingRun struct {
	n                            int
	machineID, directory, action string
	quote                        string // the latest answer, as ruleQuote words it
}

// ruleDecisionRuns counts the decisions kept on to-dos (rows, oldest first). Only the owner's own count: a card they
// answered, or a decision's option they chose (kept as manual, and named in decided with why they were asked); never
// the answer to an approval or a plan card, a decision typed in by hand, or one the owner was asked because it cannot
// be undone or others will see it.
// runs: the go-aheads for one action in one directory in a row, by ruleStandingScope (a No to the same confirmation
// starts the count again); scopeOf says where a to-do works (false: nowhere a rule may name). recommended: how many
// passed-up question cards in a row, up to the latest, were answered with what their supervisor recommended (a card
// answered another way starts the count again; one nobody answered, or passed up with no recommendation, counts
// neither way).
func ruleDecisionRuns(rows []db.TodoDecisionRow, passed map[string]ruleEscalation, decided map[string]string,
	scopeOf func(todo string) (machineID, directory string, ok bool)) (runs map[string]*ruleStandingRun, recommended int) {
	runs = map[string]*ruleStandingRun{}
	byCard := map[string][]db.TodoDecisionRow{}
	var cards []string // in the order they were answered
	for _, row := range rows {
		if !ruleOwnAnswer(row, passed, decided) {
			continue
		}
		if e, up := passed[row.SourceMessage]; up && row.Source == db.DecisionCard && e.recommend != "" {
			if len(byCard[row.SourceMessage]) == 0 {
				cards = append(cards, row.SourceMessage)
			}
			byCard[row.SourceMessage] = append(byCard[row.SourceMessage], row)
		}
		action, yes, ok := ruleAction(row.Question, row.Choice)
		if !ok {
			continue
		}
		machineID, directory, ok := scopeOf(row.TodoID)
		if !ok {
			continue
		}
		k := ruleStandingScope(machineID, directory, action)
		if runs[k] == nil {
			runs[k] = &ruleStandingRun{machineID: machineID, directory: directory, action: action}
		}
		if !yes {
			runs[k].n = 0
			continue
		}
		runs[k].n++
		runs[k].quote = ruleQuote(row.Question, row.Choice)
	}
	for _, card := range cards {
		if answers := byCard[card]; len(answers) == 1 && cardpolicy.RuleSameAnswer(answers[0].Choice, passed[card].recommend) {
			recommended++
		} else {
			recommended = 0
		}
	}
	return runs, recommended
}

// ruleOwnAnswer: decision row is an answer of the owner's own that a count may read: a card they answered (a card a
// supervisor passed up only when it is a question), or a decision's option they chose (kept as manual, named in
// decided) unless they were asked because it cannot be undone or others will see it.
func ruleOwnAnswer(row db.TodoDecisionRow, passed map[string]ruleEscalation, decided map[string]string) bool {
	switch row.Source {
	case db.DecisionCard:
		e, up := passed[row.SourceMessage]
		return !up || e.question
	case db.DecisionManual:
		why, chosen := decided[row.ID]
		return chosen && !acceptance.NeverDefault(why)
	}
	return false
}

// ruleCandidates are the rules the owner's answers earned as of now, by id, with the quiet ones marked. They are read
// again after ruleCacheFor, and at once when fresh.
func (s *Service) ruleCandidates(ctx context.Context, fresh bool) (map[string]*ruleCandidate, error) {
	r := &s.rules
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if !fresh && r.cands != nil && now.Sub(r.at) < ruleCacheFor {
		return r.cands, nil
	}
	out, err := s.ruleCount(ctx, now)
	if err != nil {
		return nil, err
	}
	var book settingshape.Preserving[ruleSuggestBook]
	if st := s.store(); st != nil && len(out) > 0 {
		if _, err := st.Setting(ctx, ruleSuggestKey, &book); err != nil {
			return nil, err
		}
	}
	for id, c := range out {
		if at, ok := book.Value().NotNow[id]; ok && now.Sub(at) < ruleQuietFor {
			c.quiet = true
		}
	}
	r.at, r.cands = now, out
	return out, nil
}

// ruleCount reads the last ruleSuggestWindow of answers and returns what they earned that no rule covers yet.
func (s *Service) ruleCount(ctx context.Context, now time.Time) (map[string]*ruleCandidate, error) {
	out := map[string]*ruleCandidate{}
	ev := s.ruleEvidence()
	if ev == nil {
		return out, nil
	}
	since := now.Add(-ruleSuggestWindow)

	rows, err := ev.TaskPlansMadeSince(ctx, since)
	if err != nil {
		return nil, err
	}
	plans := make([]*TaskPlan, 0, len(rows))
	for _, row := range rows {
		plans = append(plans, planFromRow(row))
	}
	withdrawn, err := ev.WorkEventsBetween(ctx, since, now, []string{taskPlanWithdrawnEvent})
	if err != nil {
		return nil, err
	}
	starts, task := rulePlanRuns(withoutWithdrawn(plans, withdrawn)) // not the owner's answers (#6739)
	trusted, err := s.trustedKindsErr(ctx)
	if err != nil {
		return nil, err
	}
	homes := s.trustHomes(ctx)
	for k, n := range starts {
		if n >= ruleSuggestAfter && !trustCovers(trusted, homes, k) { // a kind a remembered directory holds starts already
			out[ruleSuggestionID(ruleKindPlanStart, k)] = &ruleCandidate{id: ruleSuggestionID(ruleKindPlanStart, k),
				kind: ruleKindPlanStart, count: n, task: task[k]}
		}
	}

	decisions, err := ev.TodoDecisionsSince(ctx, since)
	if err != nil {
		return nil, err
	}
	var grants StandingAuthorizations
	grantsLoaded := false
	loadGrants := func() (StandingAuthorizations, error) {
		if grantsLoaded {
			return grants, nil
		}
		g, gErr := s.standingAuthorizations(ctx)
		if gErr != nil {
			return StandingAuthorizations{}, gErr
		}
		grants, grantsLoaded = g, true
		return grants, nil
	}
	if len(decisions) > 0 {
		events, err := ev.WorkEventsBetween(ctx, since, now, []string{"ask_escalated", ruleDecidedEvent})
		if err != nil {
			return nil, err
		}
		// The scope of a decision is its to-do's: after a restart they may not have been read yet, and a count without
		// them would find no go-ahead anywhere (and be kept for ruleCacheFor).
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return nil, err
		}
		// Read the decisions' plans in one batch before the run, so this 30-second recompute makes no per-to-do plan
		// query. ruleTodoScope still loads on its own when a plan is missing or a caller did not pre-warm its map.
		seen := s.rulePlansForDecisions(ctx, decisions)
		runs, recommended := ruleDecisionRuns(decisions, ruleEscalations(events), ruleOwnerDecisions(events), func(todo string) (string, string, bool) {
			t, found := s.todoNow(todo)
			if !found {
				return "", "", false
			}
			return s.ruleTodoScope(ctx, t, seen)
		})
		if len(runs) > 0 {
			if _, err = loadGrants(); err != nil {
				return nil, err
			}
		}
		for k, r := range runs {
			if r.n < ruleSuggestAfter || ruleCovered(grants, r.machineID, r.directory, r.action) {
				continue
			}
			id := ruleSuggestionID(ruleKindStanding, k)
			out[id] = &ruleCandidate{id: id, kind: ruleKindStanding, count: r.n,
				machineID: r.machineID, directory: r.directory, action: r.action, quote: r.quote}
		}
		if recommended >= ruleSuggestAfter {
			id := ruleSuggestionID(ruleKindDelegate, "")
			out[id] = &ruleCandidate{id: id, kind: ruleKindDelegate, count: recommended}
		}
	}

	msgEvents, err := ev.WorkEventsBetween(ctx, since, now, []string{ruleMessageSendEvent})
	if err != nil {
		return nil, err
	}
	msgRuns := ruleMessageSendRuns(msgEvents)
	if len(msgRuns) > 0 {
		if _, err = loadGrants(); err != nil {
			return nil, err
		}
		for k, r := range msgRuns {
			if r.n < ruleSuggestAfter || ruleMessageCovered(grants, r.messages) {
				continue
			}
			msgCopy := r.messages
			id := ruleSuggestionID(ruleKindStanding, k)
			out[id] = &ruleCandidate{id: id, kind: ruleKindStanding, count: r.n, action: "send", messages: &msgCopy}
		}
	}
	return out, nil
}

// rulePlansForDecisions reads in one batch the plans the decisions' to-dos name, so ruleDecisionRuns' scope callback
// finds each plan already in its map instead of loading one per to-do. Every named id is present, nil for a plan that
// does not exist; a read failure logs and answers the empty map, and ruleTodoScope then falls back as it always has,
// since rule suggestions must not fail on a plan read.
func (s *Service) rulePlansForDecisions(ctx context.Context, decisions []db.TodoDecisionRow) map[string]*TaskPlan {
	seen := map[string]*TaskPlan{}
	ids := make([]string, 0)
	known := map[string]bool{}
	for _, d := range decisions {
		t, found := s.todoNow(d.TodoID)
		if !found || t.PlanID == "" || known[t.PlanID] {
			continue
		}
		known[t.PlanID] = true
		ids = append(ids, t.PlanID)
	}
	if len(ids) == 0 {
		return seen
	}
	rows, err := s.tasks.planBook.ByID(ctx, s.store(), ids)
	if err != nil {
		s.logf("rule suggestions: read %d plans: %v", len(ids), err)
		return seen
	}
	for _, row := range rows {
		seen[row.ID] = planFromRow(row)
	}
	s.markMissingRulePlans(ids, seen)
	return seen
}

// markMissingRulePlans records an explicit nil for each id the read did not return, so ruleTodoScope treats the plan
// as absent instead of loading it again per to-do.
func (s *Service) markMissingRulePlans(ids []string, seen map[string]*TaskPlan) {
	for _, id := range ids {
		if _, ok := seen[id]; !ok {
			seen[id] = nil
		}
	}
}

// ruleTodoScope is where task t works, as a standing authorization names it: the computer and the directory its plan
// gave it (the repository, whatever checkout its agent got), else its agent's. None for a directory no grant may name,
// and for a space that confirms what leaves it. The plans map is pre-warmed in batches by the rule count's callers; an
// id it never held still loads here, so callers that pass a fresh map keep working.
func (s *Service) ruleTodoScope(ctx context.Context, t Todo, plans map[string]*TaskPlan) (machineID, directory string, ok bool) {
	if t.PlanID != "" {
		p, seen := plans[t.PlanID]
		if !seen {
			p, _ = s.loadPlan(ctx, t.PlanID)
			plans[t.PlanID] = p
		}
		if p != nil {
			if i := slices.IndexFunc(p.Tasks, func(pt PlanTask) bool { return pt.TodoID == t.ID }); i >= 0 {
				if m, found := s.machineByName(ctx, p.Tasks[i].Machine); found {
					machineID, directory = m.ID, p.Tasks[i].Cwd
				}
			}
		}
	}
	if machineID == "" {
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil && a.Cwd != "" {
				machineID, directory = a.MachineID, a.Cwd
				break
			}
		}
	}
	if machineID == "" || !validStandingDirectory(directory) || s.trackPolicy(ctx, identity.SpaceAt(directory)).ConfirmsOutbound() {
		return "", "", false
	}
	return machineID, directory, true
}

// ---- on the cards ----

// ruleSuggestion words candidate c in l.
func (s *Service) ruleSuggestion(ctx context.Context, c *ruleCandidate, l i18n.Lang) *proto.RuleSuggestion {
	out := &proto.RuleSuggestion{ID: c.id, Kind: c.kind, Count: c.count}
	switch c.kind {
	case ruleKindPlanStart:
		out.Creates = trustSetting
		out.Scope = proto.RuleScope{Machine: c.task.Machine, Directory: c.task.Cwd}
		if m, ok := s.machineByName(ctx, c.task.Machine); ok {
			out.Scope.MachineID, out.Scope.Machine = m.ID, m.Name
		}
		out.Text = i18n.T(l, "assistant-rule_suggest.plan_start", i18n.Args{"n": c.count, "directory": out.Scope.Directory, "machine": out.Scope.Machine})
	case ruleKindStanding:
		out.Creates = ruleKindStanding
		if c.messages != nil {
			quote := i18n.T(l, "assistant-rule_suggest.message_send_quote", i18n.Args{"channel": c.messages.Channel, "target": c.messages.Target})
			out.Scope = proto.RuleScope{
				Machine:    c.messages.Channel,
				Directory:  c.messages.Target,
				Action:     "send",
				Conditions: []string{},
				Quote:      quote,
			}
			out.Text = i18n.T(l, "assistant-rule_suggest.message_send_bot", i18n.Args{"n": c.count, "channel": c.messages.Channel, "target": c.messages.Target})
		} else {
			out.Scope = proto.RuleScope{MachineID: c.machineID, Machine: s.machineName(c.machineID), Directory: c.directory,
				Action: c.action, Conditions: cardpolicy.RuleStandingConditions(c.action), Quote: c.quote}
			out.Text = i18n.T(l, "assistant-rule_suggest."+strings.ReplaceAll(c.action, "-", "_"),
				i18n.Args{"n": c.count, "directory": c.directory, "machine": out.Scope.Machine})
		}
	case ruleKindDelegate:
		out.Setting = ruleDelegateSetting
		out.Text = i18n.T(l, "assistant-rule_suggest.delegate", i18n.Args{"n": c.count})
	}
	return out
}

// ruleFor is the suggestion with id, when the answers earned it and it is not quiet. A count that cannot be read
// suggests nothing: the card goes out as it always did. Nor is there one while the owner keeps suggestions switched off
// (rule_suggestions_enabled): every suggestion on a card comes from here, and the rules already made are read elsewhere.
func (s *Service) ruleFor(ctx context.Context, id string, l i18n.Lang) *proto.RuleSuggestion {
	if v, _ := s.settingsLastGood(ctx); !quietOn(v.RuleSuggestionsEnabled) {
		return nil
	}
	cands, err := s.ruleCandidates(ctx, false)
	if err != nil {
		s.logf("rule suggestions: %v", err)
		return nil
	}
	if c := cands[id]; c != nil && !c.quiet {
		return s.ruleSuggestion(ctx, c, l)
	}
	return nil
}

// planWithSuggestion is plan p as the apps get it: with the suggestion to start its kind directly while it waits for
// Start and the owner started that kind ruleSuggestAfter times. p itself is not changed (the suggestion is never kept
// with the plan). A plan of a space that confirms what leaves it gets none: it waits for Start whatever is trusted.
func (s *Service) planWithSuggestion(ctx context.Context, p *TaskPlan, l i18n.Lang) *TaskPlan {
	if p == nil || p.State != planOpen || p.directWorkerPlan() {
		return p
	}
	for _, t := range p.Tasks {
		if !ruleStartable(t) {
			continue
		}
		if sg := s.ruleFor(ctx, ruleSuggestionID(ruleKindPlanStart, trustKey(t)), l); sg != nil {
			if s.selfPolicy(ctx, p.Conversation).ConfirmsOutbound() {
				return p
			}
			cp := *p
			cp.Suggestion = sg
			return &cp
		}
	}
	return p
}

// askSuggestion is the suggestion on task id's decision a: one of its options is the go-ahead the owner gave
// ruleSuggestAfter times for this directory. Never for a decision that cannot be undone or that others will see.
func (s *Service) askSuggestion(ctx context.Context, id string, a *acceptance.Ask, l i18n.Lang) *proto.RuleSuggestion {
	if !a.IsDecision() || acceptance.NeverDefault(a.WhyOwner) || a.Response != "" {
		return nil
	}
	for _, o := range a.Options {
		action, yes, ok := ruleAction(a.Reason, o.Label)
		if !ok || !yes {
			continue
		}
		t, found := s.todoNow(id)
		if !found {
			return nil
		}
		machineID, directory, ok := s.ruleTodoScope(ctx, t, map[string]*TaskPlan{})
		if !ok {
			return nil
		}
		return s.ruleFor(ctx, ruleSuggestionID(ruleKindStanding, ruleStandingScope(machineID, directory, action)), l)
	}
	return nil
}

// messageSendRuleSuggestion returns the earned standing-authorization suggestion for a verified
// larkcli bot internal group message_send card, or nil when ineligible, unearned, covered, or quiet.
func (s *Service) messageSendRuleSuggestion(ctx context.Context, channel, target, scenario, identity string, l i18n.Lang) *proto.RuleSuggestion {
	if !ruleMessageSendEligible(channel, target, scenario, identity) {
		return nil
	}
	return s.ruleFor(ctx, ruleSuggestionID(ruleKindStanding, ruleMessageStandingScope(channel, target, scenario, identity)), l)
}

// cardSuggestion is the suggestion on question card ix a supervisor passed up to the owner (ringAsks): the go-ahead
// they gave ruleSuggestAfter times for the task's directory when the card is a plain confirmation of it, else the
// agents.delegate setting once they took the supervisors' recommendations that often (and it is off). Verified larkcli
// bot group message_send cards also retain their standing-authorization suggestion until answered or quieted; other
// tool permissions, personal/user sends, privacy review cards and plans never get one.
func (s *Service) cardSuggestion(ctx context.Context, ix proto.Interaction, l i18n.Lang) *proto.RuleSuggestion {
	if ix.Kind == proto.IxPermission && ix.ToolName == "message_send" && !ix.Private && !ix.Secret && len(ix.Fields) == 0 {
		if sg := ix.Suggestion; sg != nil && sg.Kind == ruleKindStanding && sg.Scope.Action == "send" {
			return s.messageSendRuleSuggestion(ctx, sg.Scope.Machine, sg.Scope.Directory, "assistant_message", "bot", l)
		}
		return nil
	}
	if ix.Kind != proto.IxQuestion || len(ix.Questions) == 0 || len(ix.Fields) > 0 || ix.Secret || ix.ToolName == "ask_user" {
		return nil
	}
	if len(ix.Questions) == 1 && !ix.Questions[0].MultiSelect {
		for _, o := range ix.Questions[0].Options {
			action, yes, ok := ruleAction(ix.Questions[0].Question, o.Label)
			if !ok || !yes {
				continue
			}
			if t, found := s.taskOf(ctx, ix.MachineID, ix.SessionID); found {
				if machineID, directory, ok := s.ruleTodoScope(ctx, t, map[string]*TaskPlan{}); ok {
					if sg := s.ruleFor(ctx, ruleSuggestionID(ruleKindStanding, ruleStandingScope(machineID, directory, action)), l); sg != nil {
						return sg
					}
				}
			}
			break
		}
	}
	if s.hello(ctx).Agents.Delegate.On() {
		return nil
	}
	return s.ruleFor(ctx, ruleSuggestionID(ruleKindDelegate, ""), l)
}

// suggestOnCard puts cardSuggestion on pending card ix, so that the apps' lists carry it too; ix as it is now.
func (s *Service) suggestOnCard(ix proto.Interaction) proto.Interaction {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sg := s.cardSuggestion(ctx, ix, s.lang(ctx))
	if sg == nil {
		return ix
	}
	s.fleet.cards.Suggest(ix, sg)
	ix.Suggestion = sg
	return ix
}

// ruleCardsChanged takes a suggestion that no longer holds (answered with Always or Not now, or covered by a rule
// since) off the pending cards that carry it, and shows them again: a card keeps its copy from when it was rung, unlike
// a plan or a to-do's decision, which are worded each time they are read.
func (s *Service) ruleCardsChanged(ctx context.Context) {
	var cards []proto.Interaction
	for _, v := range s.fleet.cards.Views() {
		if ix := v.Ix(); ix.Suggestion != nil {
			cards = append(cards, ix)
		}
	}
	l := s.lang(ctx)
	for _, ix := range cards {
		sg := s.cardSuggestion(ctx, ix, l)
		if sg != nil && sg.ID == ix.Suggestion.ID {
			continue
		}
		shown, ok := s.fleet.cards.ChangeSuggestion(ix, sg)
		if !ok {
			continue // answered meanwhile
		}
		ix = shown
		s.show(ix)
	}
}

// ---- Always and Not now ----

// ruleQuiet keeps that suggestion id was answered now, and drops the answers older than ruleQuietFor.
func (s *Service) ruleQuiet(ctx context.Context, id string) error {
	st := s.store()
	if st == nil {
		return errors.New("no store")
	}
	s.rules.mu.Lock()
	defer s.rules.mu.Unlock()
	var book settingshape.Preserving[ruleSuggestBook]
	if _, err := st.Setting(ctx, ruleSuggestKey, &book); err != nil {
		return err
	}
	now := time.Now().UTC()
	kept := map[string]time.Time{id: now}
	for k, at := range book.Value().NotNow {
		if k != id && now.Sub(at) < ruleQuietFor {
			kept[k] = at
		}
	}
	// book.With keeps the members a newer build wrote beside not_now (settingshape.Preserving).
	if err := st.PutSetting(ctx, ruleSuggestKey, book.With(ruleSuggestBook{NotNow: kept})); err != nil {
		return err
	}
	s.rules.at, s.rules.cands = time.Time{}, nil
	return nil
}

// ruleAlways makes the rule suggestion id stands for, on the owner's tap: the tasks.trust entry, or the standing
// authorization (through prepareStandingChange and the revision-checked save every grant goes through); a delegate
// suggestion makes none. errRuleSuggestionGone: the answers do not earn it (any more), or it was answered already.
func (s *Service) ruleAlways(ctx context.Context, id string, l i18n.Lang) (map[string]any, error) {
	cands, err := s.ruleCandidates(ctx, true)
	if err != nil {
		return nil, err
	}
	c := cands[id]
	if c == nil || c.quiet {
		return nil, errRuleSuggestionGone
	}
	out := map[string]any{"ok": true, "kind": c.kind, "creates": ""}
	switch c.kind {
	case ruleKindPlanStart:
		key := trustKey(c.task)
		s.trustKinds(ctx, []PlanTask{c.task})
		if have, err := s.trustedKindsErr(ctx); err != nil || !have[key] {
			return nil, errors.Join(errors.New("the kind was not remembered"), err)
		}
		out["creates"], out["key"] = trustSetting, key
	case ruleKindStanding:
		after, err := s.ruleGrant(ctx, c, l)
		if err != nil {
			return nil, err
		}
		out["creates"], out["authorization"], out["revision"] = ruleKindStanding, after.Authorizations[len(after.Authorizations)-1], after.Revision
	case ruleKindDelegate:
		out["setting"] = ruleDelegateSetting
	}
	if err := s.ruleQuiet(ctx, id); err != nil {
		s.logf("rule suggestions: %s: %v", id, err) // the rule stands; at worst the line shows once more
		s.rules.forget()
	}
	s.ruleCardsChanged(ctx)
	s.askChanged(ctx) // the cards read again without the line
	return out, nil
}

// ruleGrant stores the standing authorization candidate c stands for and returns the registry after it. The check
// that no grant covers it yet is made again here, under the lock every change of the registry takes: two taps on
// Always at once make one grant, and the second is errRuleSuggestionGone.
func (s *Service) ruleGrant(ctx context.Context, c *ruleCandidate, l i18n.Lang) (StandingAuthorizations, error) {
	var grant StandingAuthorization
	if c.messages != nil {
		if !ruleMessageSendEligible(c.messages.Channel, c.messages.Target, c.messages.Scenario, c.messages.Identity) {
			return StandingAuthorizations{}, errRuleSuggestionGone
		}
		msg := *c.messages
		grant = StandingAuthorization{
			Actions:    []string{"send"},
			Conditions: []string{},
			Quote:      i18n.T(l, "assistant-rule_suggest.message_send_quote", i18n.Args{"channel": msg.Channel, "target": msg.Target}),
			Source:     i18n.T(l, "assistant-rule_suggest.source", i18n.Args{"n": c.count}),
			Reversible: true,
			Messages:   &msg,
		}
	} else {
		grant = StandingAuthorization{MachineID: c.machineID, Directory: c.directory, Actions: []string{c.action},
			Conditions: cardpolicy.RuleStandingConditions(c.action), Quote: c.quote,
			Source: i18n.T(l, "assistant-rule_suggest.source", i18n.Args{"n": c.count}), Reversible: true}
	}
	var readIdentity func(machine, dir string) (proto.RepositoryIdentity, bool)
	if c.messages == nil {
		id, ok := readStandingIdentity(ctx, s, c.machineID, c.directory)
		readIdentity = func(machine, dir string) (proto.RepositoryIdentity, bool) {
			if machine == c.machineID && dir == c.directory {
				return id, ok
			}
			return readStandingIdentity(ctx, s, machine, dir)
		}
	}
	s.standingMu.Lock()
	defer s.standingMu.Unlock()
	before, err := s.standingAuthorizations(ctx)
	if err != nil {
		return StandingAuthorizations{}, err
	}
	if c.messages != nil {
		if ruleMessageCovered(before, *c.messages) {
			return StandingAuthorizations{}, errRuleSuggestionGone
		}
	} else if ruleCovered(before, c.machineID, c.directory, c.action) {
		return StandingAuthorizations{}, errRuleSuggestionGone
	}
	in := StandingAuthorizations{Revision: before.Revision, Authorizations: append(slices.Clone(before.Authorizations), grant)}
	after, _, err := prepareStandingChangeWith(before, in, time.Now(), false, nil, readIdentity)
	if err != nil {
		return StandingAuthorizations{}, err
	}
	return after, s.saveStandingAuthorizations(ctx, before.Revision, after)
}

// ruleCovered: a standing authorization in grants already allows action in directory on the machine.
func ruleCovered(grants StandingAuthorizations, machineID, directory, action string) bool {
	return slices.ContainsFunc(grants.Authorizations, func(g StandingAuthorization) bool {
		return g.MachineID == machineID && slices.Contains(g.Actions, action) && standingDirectoryContains(g.Directory, directory)
	})
}

// ruleMessageCovered: a standing authorization in grants already covers message scope m.
func ruleMessageCovered(grants StandingAuthorizations, m MessageAuthorization) bool {
	return slices.ContainsFunc(grants.Authorizations, func(g StandingAuthorization) bool {
		return g.Messages != nil && g.Messages.Delegation == nil && g.ID != "" && !g.GrantedAt.IsZero() && checkStandingGrant(g) == nil &&
			g.Messages.Channel == m.Channel && g.Messages.Scenario == m.Scenario &&
			g.Messages.Identity == m.Identity && (g.Messages.Target == "" || g.Messages.Target == m.Target)
	})
}

// ruleNotNow silences suggestion id for ruleQuietFor. errRuleSuggestionGone: the answers never earned it.
func (s *Service) ruleNotNow(ctx context.Context, id string) error {
	cands, err := s.ruleCandidates(ctx, true)
	if err != nil {
		return err
	}
	if cands[id] == nil {
		return errRuleSuggestionGone
	}
	if cands[id].quiet {
		return nil // already answered: the same again changes nothing
	}
	if err := s.ruleQuiet(ctx, id); err != nil {
		return err
	}
	s.ruleCardsChanged(ctx)
	s.askChanged(ctx)
	return nil
}

func (s *Service) ruleSuggestionRoutes() {
	fail := func(w http.ResponseWriter, err error) {
		switch {
		case errors.Is(err, errRuleSuggestionGone):
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-rule_suggest.gone"))
		case errors.Is(err, errStandingConflict):
			apierr.Write(w, http.StatusConflict, i18n.Err("assistant-standing_authorizations.conflict"))
		default:
			s.logf("rule suggestions: %v", err)
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		}
	}
	// The owner's own tap, from a device that may do everything: the only way a suggested rule is made.
	s.handle("POST /api/v1/assistant/rule-suggestions/{id}/always", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-rule_suggest.full_access"))
			return
		}
		out, err := s.ruleAlways(r.Context(), r.PathValue("id"), s.requestLang(r))
		if err != nil {
			fail(w, err)
			return
		}
		apierr.WriteJSON(w, out)
	})
	s.handle("POST /api/v1/assistant/rule-suggestions/{id}/not-now", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-rule_suggest.full_access"))
			return
		}
		if err := s.ruleNotNow(r.Context(), r.PathValue("id")); err != nil {
			fail(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true})
	})
}

type ownerStartKey struct{}

// ownerStart marks ctx as the owner's own Start of a plan (its route); ownerStarts reads the mark in startPlan.
func ownerStart(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerStartKey{}, true)
}

func ownerStarts(ctx context.Context) bool {
	on, _ := ctx.Value(ownerStartKey{}).(bool)
	return on
}
