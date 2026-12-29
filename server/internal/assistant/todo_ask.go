package assistant

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/cardreport"
	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/orphans"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/todo/boardview"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The ask a to-do waits on, on the to-do itself (#2056, docs/assistant/todos.md "Waiting for the owner"): the apps list
// the to-dos, not the briefing, and a to-do whose conclusion needs the owner's decision is where they show the
// recommendation and take it with one tap (POST /api/v1/todos/{id}/accept, todo_accept_route.go). It is the briefing's
// `accept[]` row (briefingadapt/feed.go), read from the same book (awaitingAcceptance): a "Please verify" ask, or a supervised
// task's conclusion (conclusion.go). A decision that recommends an option is also pushed with that option, and the
// push's OK takes it the same way (pushDecision).

// todoAsk is a to-do's open ask, as GET /api/v1/todos carries it: the verdict line in the words of its Lark card; outcome a
// conclusion's verdict (done, cannot or decide; none for a deployed task's "Please verify"); recommend a decision's
// recommended option, which OK takes; asked_at the round, which the accept route takes; risk how risky answering it is
// (askRisk), which the view's decision reads; link the direct evidence/PR/MR URL when present and not merely the
// to-do's own /todos/<id> page.
//
// A decision also carries what makes it answerable where it is listed (#3804, decision.go): question, what is to be
// decided, in one text for older clients, and the same apart: headline (one sentence), detail (the rest) and
// follow_up_preview (what an option sends, #23229); why_owner, why only the owner can decide; options, the recommended
// first, each with what it leads to; cost_of_waiting; from and stands, where the task came from and where it stands, as
// the hub knows them, and background, both in one line in the request's language; deadline, and default: "taken" when
// the recommendation is taken at the deadline, "never" when it never is; responses, the fixed answers the accept route
// takes besides an option. A decision from before #3804 has none of them.
type todoAsk struct {
	assistantwire.TodoDecisionAsk
	SourceCheck assistantwire.DecisionCheck `json:"-"`
	// Questions retains an expired ask_user card's original form, including multiple questions/selections.
	Questions []proto.Question `json:"questions,omitempty"`
	// AskConversation is the session whose ask_user card expired into this todo (#1617): the ask record's
	// SessionID. It homes the question in that conversation's Needs-you tray. It never sets origin, so the
	// to-do stays a personal question rather than a task the conversation handed out (#1852, #1909).
	AskConversation string `json:"ask_conversation,omitempty"`
	// VisualEvidence carries sanitized, client-ready visual acceptance evidence (metrics, links, and
	// screenshot preview metadata without local filesystem paths) for Web/App renderers.
	VisualEvidence *todoVisualEvidence `json:"visual_evidence,omitempty"`
}

// How a decision's default reads on its to-do (todoAsk.Default). The wire values and the rule that picks them
// live with the ask record in askround (ExpiredQuestionDeadline).
const (
	defaultTaken = askround.DefaultTaken
	defaultNever = askround.DefaultNever
)

// listedTodo is a to-do as GET /api/v1/todos lists it: with its ask while one waits (none: no `ask`, which a client that
// does not know it never reads), and, while it is open and nobody works on it, why (`orphaned`, tasks_orphan.go); on
// the routes, its view (todo_view_routes.go).
type listedTodo struct {
	Todo
	stateSection           string
	taskSummary            *assistantwire.TaskSummary
	hasChildren            bool
	blockerReadFailed      bool
	cachedPlan             *TaskPlan
	cachedPlanKnown        bool
	PrimaryWait            *assistantwire.TodoPrimaryWait `json:"primary_wait,omitempty"`
	readinessWaits         []assistantwire.TodoWait
	startWait              *assistantwire.TodoWait
	StartWaiting           bool                                 `json:"start_waiting,omitempty"`
	PrerequisiteBlockers   []string                             `json:"prerequisite_blockers,omitzero"`
	Prerequisites          []assistantwire.PlanTaskPrerequisite `json:"prerequisites,omitempty"`
	ActiveBlockers         []assistantwire.TodoActiveBlocker    `json:"active_blockers,omitempty"`
	Ask                    *todoAsk                             `json:"ask,omitempty"`
	DecisionReview         *projection.DecisionReview           `json:"decision_review,omitempty"`
	DecisionLater          *assistantwire.TodoDecisionLater     `json:"decision_later,omitempty"`
	Orphaned               *orphans.Observation                 `json:"orphaned,omitempty"`
	View                   *assistantwire.TodoSummary           `json:"view,omitempty"`
	Wait                   *assistantwire.TodoWait              `json:"wait,omitempty"`
	RepoGate               *assistantwire.RepoGate              `json:"repo_gate,omitempty"`
	ItemType               string                               `json:"item_type,omitempty"`
	ChildSummary           *assistantwire.TodoChildSummary      `json:"child_summary,omitempty"`
	ParentTitle            string                               `json:"parent_title,omitempty"`
	CoveredByTitle         string                               `json:"covered_by_title,omitempty"`
	EffectiveDirectionID   string                               `json:"effective_direction_id,omitempty"`
	EffectiveDirectionName string                               `json:"effective_direction_name,omitempty"`
}

// askEvidenceLink returns raw when it is a valid http(s) URL and not merely the to-do's own /todos/<id> page.
func askEvidenceLink(raw, web, todoID string) string {
	return cardreport.AskEvidenceLink(raw, web, todoID)
}

// verificationDetails takes the owner's summary and deliverable from the current verification round.
func (w awaitingAccept) verificationDetails(web, verdict string) (summary, link string) {
	if w.ask.Conclusion {
		return "", ""
	}
	summaries, links := []string{w.ask.Reason}, []string{w.ask.Link}
	if r := w.review; r != nil {
		summaries, links = append(summaries, r.Reason, r.Note), []string{r.Link, w.ask.Link}
	}
	return cardreport.VerificationDetails(summaries, links, verdict, web, w.todo, w.machine, w.session)
}

// todoAsks are the open asks by to-do id, in the request's language: the ones the briefing lists (not passed, not ended,
// not from before the to-do's latest reopen).
func (s *Service) todoAsks(ctx context.Context) map[string]todoAsk {
	return s.todoAsksInZone(ctx, s.location(ctx), nil)
}

func (s *Service) todoAsksInZone(ctx context.Context, loc *time.Location, ids map[string]bool) map[string]todoAsk {
	out := map[string]todoAsk{}
	rounds := s.acceptanceRoundsOf(ctx, false, ids, true)
	for _, w := range rounds {
		out[w.todo] = s.projectTodoAsk(ctx, loc, w)
	}
	s.addExpiredQuestionAsks(ctx, ids, out)
	return out
}

// projectTodoAsk is the single owner-facing projection used by both persisted Journey reads and
// a just-prepared Feishu decision. Keeping the round conversion here prevents their story revisions
// from diverging on responses, defaults, risk, evidence detail, or unclipped option/cost text.
func (s *Service) projectTodoAsk(ctx context.Context, loc *time.Location, w awaitingAccept) todoAsk {
	l, web := s.botLang(ctx), s.webBase(ctx)
	a := todoAsk{TodoDecisionAsk: assistantwire.TodoDecisionAsk{
		Outcome: w.ask.Outcome,
		Verdict: clip(oneLine(verdictText(l, &w.ask, w.delivery)), decisionSummaryMaxRunes),
		AskedAt: w.ask.AskedAt,
	}}
	if w.ask.Blocked() { // recorded, refused before anything was typed: open until answered again (#25490)
		a.Delivery, a.Chosen = "blocked", w.ask.Chosen
	}
	var agents []TodoAgent
	if !w.ask.Conclusion {
		a.Summary, a.Link = w.verificationDetails(web, a.Verdict)
		a.Links = cardreport.AskEvidenceLinks(w.ask.Links, web, w.todo)
		if w.review != nil {
			a.Links = cardreport.AskEvidenceLinks(w.review.Links, web, w.todo)
		}
	} else {
		a.Link = askEvidenceLink(w.ask.Link, web, w.todo)
		a.Links = cardreport.AskEvidenceLinks(w.ask.Links, web, w.todo)
	}
	if w.ask.IsDecision() {
		a.Recommend = w.ask.Recommend
		if w.ask.OutsideID == "" {
			if task, ok := s.todoNow(w.todo); ok {
				agents = task.Agents
				for _, option := range w.ask.Options {
					if target := decisionTerminal(task, option.Label, w.ask.AskedAt); target != nil {
						a.ResumeTerminal, a.TerminalOption = boardview.DecisionTerminal(target.MachineID, target.SessionID), option.Label
						break
					}
				}
				if ref := w.ask.ResumeTerminal; a.ResumeTerminal == nil && ref != nil {
					if ag, bound := findActiveLinkedAgent(task, ref.MachineID, ref.SessionID); bound && !ag.LinkedAt.After(w.ask.AskedAt) {
						a.ResumeTerminal = boardview.DecisionTerminal(ref.MachineID, ref.SessionID)
					}
				}
			}
		}
		a.Question, a.Responses, a.Response = decisionFullQuestion(&w.ask), ownerResponses, w.ask.Response
		a.Headline, a.Detail = decisionHeadlineAndDetail(&w.ask)
		// question goes on with the follow-up preview and the visual evidence, which the parts leave to their own fields.
		a.FollowUpPreview = formatCompositeFollowUpsSection(l, &w.ask, nil, false)
		if a.FollowUpPreview != "" {
			a.Question = strings.TrimPrefix(a.Question+"\n\n"+a.FollowUpPreview, "\n\n")
		}
		if w.ask.VisualEvidence.HasAny() {
			a.VisualEvidence = visualEvidenceView(w.ask.VisualEvidence)
			if task, ok := s.todoNow(w.todo); a.VisualEvidence != nil && ok && !s.askPolicyBlocked(ctx, task, &w.ask) {
				for i := range a.VisualEvidence.Screenshots {
					shot := &a.VisualEvidence.Screenshots[i]
					if shot.FileIndex > 0 {
						shot.ImageURL = "/api/v1/tasks/" + url.PathEscape(w.todo) + "/images/decision-" +
							w.ask.AskedAt.UTC().Format(time.RFC3339Nano) + "-" + strconv.Itoa(shot.FileIndex-1)
					}
				}
			}
			if plain := formatVisualEvidencePlain(l, w.ask.VisualEvidence); plain != "" {
				a.Question = strings.TrimPrefix(a.Question+"\n\n"+plain, "\n\n")
			}
		}
		a.ForBriefing = w.ask.ForBriefing
		a.WhyOwner, a.Options, a.CostOfWaiting = w.ask.WhyOwner, fullDecisionOptions(&w.ask), fullCostOfWaiting(&w.ask)
		if hasFindingDropOption(a.Options) {
			a.Options, a.Question = decisionformat.NoteFindingDrops(l, a.Options, a.Question)
		}
		if w.ask.Answer == nil {
			a.Options = permconfirm.RefreshAskOptionOffers(ctx, w.todo, a.Options, func() *assistantwire.TodoExecutionPermission {
				task, _ := s.todoNow(w.todo)
				return s.executionOffer(ctx, task)
			})
		}
		a.From, a.Stands, a.Background = w.ask.From, w.ask.Stands, backgroundText(l, loc, &w.ask)
		if w.ask.OutsideID != "" { // raised outside a supervisor: who raised it, and its caller's background as where it stands (#23241)
			a.From, a.Stands, a.Outside = nil, w.ask.OutsideBackground, &assistantwire.TodoDecisionOutside{Kind: outsideKind(&w.ask), Name: w.ask.OutsideSource}
		}
		if suggestion := s.askSuggestion(ctx, w.todo, &w.ask, l); suggestion != nil {
			a.Suggestion = boardview.DecisionSuggestion(*suggestion)
		}
		takes := !w.ask.IsFindingDrop() && !grantsByPress(w.ask.Options, w.ask.Recommend) && w.ask.Reversible && a.Recommend != "" && !manualTerminalRecommendation(&w.ask, agents)
		a.Deadline, a.Default = askround.DecisionDeadline(w.ask.Deadline, w.ask.DueAt, takes, w.ask.WhyOwner != "", w.ask.Blocked())
	}
	a.Risk = askRisk(&w.ask, agents)
	return a
}

// askRisk is open when answering requires the owner's terminal, cannot be undone, is visible to others,
// triggers a composite follow-up send, or attaches visual evidence requiring visual inspection.
// CannotUndo uses the raw deadline, including after the list stops showing it. The list's ask carries it and the view's decision reads it from there (todo/projection), so whatever answers a
// decision, a row or a push about it, can keep this one rule.
func askRisk(a *acceptance.Ask, agents []TodoAgent) string {
	if a.IsFindingDrop() || manualTerminalRecommendation(a, agents) || a.OutsideID != "" && !a.Reversible || directionwake.CannotUndo(a.Deadline, a.Reversible, acceptance.NeverDefault(a.WhyOwner)) || hasOptionFollowUps(a) || a.VisualEvidence.HasAny() {
		return assistantwire.OwnerAskRiskOpen
	}
	return assistantwire.OwnerAskRiskSafe
}

// briefingHolds is each decision held for a briefing at the current Can wait SLA and when the hold ends (zero when
// aging is disabled), read once from the book: call it before taking s.todos.mu, never under it (#39237).
func (s *Service) briefingHolds() func(string) (bool, time.Time) {
	cfg, _ := s.cachedSettingsRead()
	return projection.BriefingHolds(s.accept.HeldSince(), cfg.todosV2CanWaitSLAHours(), time.Now)
}

// askChanged: a to-do's ask came up, was taken or ended: the apps read the to-dos again ({"type":"todos"}) and the board
// follows.
func (s *Service) askChanged(ctx context.Context) {
	s.todos.workCache.Invalidate()
	s.revision.Changed()
	s.todosPushSoon() // with the rest of the write that changed it
	s.boardChanged()
	s.directionTreeSoon()
	if s.todosLoaded() && s.originWorkChanged() {
		s.publish(context.WithoutCancel(ctx))
	}
}

// pushDecisionErr pushes task id's decision that waits for the owner and recommends an option (a "decide" push): what is to
// be decided and the option, in the words of its card, what the notification's OK needs to take it (the to-do, the
// round), and how its push may answer it (the view's ask and lock-screen rule). True when the hub took it. None for a
// decision without a recommendation (nothing for OK to take), for a task from a conversation of a space that redacts
// (the lock screen says nothing of those) or a muted one: those are not due (false, nil), and a push the hub did not
// take is the error (it may take it later).
func (s *Service) pushDecisionErr(ctx context.Context, id string) (bool, error) {
	return s.pushDecisionAbout(ctx, id, time.Time{})
}

// pushDecisionAbout sends the current decision, or an overdue reminder for the exact round asked at overdueRound.
// A direct to-do edit can end the decision after the sweep claimed its deadline.
func (s *Service) pushDecisionAbout(ctx context.Context, id string, overdueRound time.Time) (bool, error) {
	a, ok := s.accept.Ask(id)
	t, found := s.todoNow(id)
	if !ok || !found || t.DoneAt != nil || !a.IsDecision() || a.Recommend == "" || !a.AcceptedAt.IsZero() ||
		a.OutsideID == "" && t.Origin == "" || !a.RecheckAt.IsZero() || ownerDecisionReturned(t.Supervision) {
		return false, nil
	}
	reason := assistantwire.TodoPushDecide
	if !overdueRound.IsZero() {
		if !a.AskedAt.Equal(overdueRound) || a.DueAt.IsZero() || a.AgentReply != nil || a.Ended(taskFacts(t), "") || a.Stale(taskFacts(t)) {
			return false, nil
		}
		reason = assistantwire.TodoPushDecideOverdue
	}
	here := s.settings(ctx).MachineID
	sessionID := t.Origin
	if a.OutsideID != "" && sessionID == "" {
		sessionID = s.settings(ctx).Main // a standalone decision opens the main chat's Needs you
	}
	if s.muted(here, sessionID) || s.selfPolicy(ctx, sessionID).Redacts() {
		return false, nil
	}
	l := s.lang(ctx)
	n := Notification{ID: "ntf_" + randomHex(8), Kind: assistantwire.NotifyDecide, Subtitle: "Persona", DeviceID: here, SessionID: sessionID,
		Title: i18n.T(l, "assistant-reports.decision_title", i18n.Args{"task": clipWordSafe(oneLine(t.Title), 30)}),
		Body:  clip(oneLine(verdictText(l, &a, nil)), decisionSummaryMaxRunes) + "\n" + recommendText(l, &a),
		// The level goes by why it is the owner's (decisionPushLevel): one that cannot wait interrupts even with the
		// hub's push tiering on, every time it is pushed (its reminders too); the hub keys it by to-do and round.
		Level: decisionPushLevel(a.WhyOwner),
		// The ask and how its push may answer it: the view's (projection), so a notification never offers what the
		// to-do's row would not answer in place.
		Todo: &assistantwire.NotifyTodo{ID: id, AskedAt: a.AskedAt, Recommend: a.Recommend, Responses: ownerResponses,
			Ask: projection.DecisionAskID(a.AskedAt), Lockscreen: projection.Lockscreen(askRisk(&a, t.Agents))},
		// One push a to-do and reason while it waits, not one a round (todoPushOver lets the next one ring). The hub
		// names its card (TodoAskCardID) as the push's card_id, never interaction_id: the iOS app clears a delivered
		// push whose interaction_id is not in its card list as stale, and a decision is never in that list.
		RelatedKey: assistantwire.TodoPushKey(id, reason)}
	for _, o := range a.Options {
		n.Todo.Options = append(n.Todo.Options, o.Label)
	}
	if pushLinks := cardreport.DecisionPushLinks(a.Link, a.Links, s.webBase(ctx), id, a.MachineID, a.SessionID); len(pushLinks) > 0 {
		n.Todo.Link = pushLinks[0].URL
		for _, lk := range pushLinks {
			n.Body += "\n" + cardreport.FormatDecisionPushLink(l, lk)
		}
	}
	if d := askDeadlineText(&a, l, s.location(ctx), time.Now(), t.Agents); d != "" && a.AgentReply == nil {
		n.Body += "\n" + d
	}
	// Self-contained (#3804): where it came from and stands, what each option leads to, what waiting costs.
	if lines := decisionLines(l, s.location(ctx), &a); len(lines) > 0 {
		n.Body += "\n" + strings.Join(lines, "\n")
	}
	// A decision whose words say something sensitive is still pushed (it is due), but the lock screen hears only that
	// there is news, and a tap opens it, with no answer to give from there (exitPolicy; a track that redacts is not
	// pushed, above). The recommended label stays in the payload for the app, which the lock screen does not show.
	space, _ := s.selfSpace(ctx, sessionID)
	if s.exitPolicy(ctx, n.Title+"\n"+n.Body+"\n"+strings.Join(n.Todo.Options, "\n"), sessionID, space).Redacts() {
		n.Title, n.Body = s.redactedNotice(ctx, l, space)
		n.Todo.Options, n.Todo.Lockscreen, n.Todo.Link = nil, assistantwire.OwnerAskLockscreenOpenOnly, ""
	}
	cardSource := decisionCardSource(a.WhyOwner)
	notifyCtx := withCardLedger(ctx, cardSource, n.SessionID)
	res, err := s.hub.NotifyRequest(notifyCtx, NotifyRequest{Notification: n})
	if err != nil {
		if s.accept.PushFailed(id, err) { // the sweep tries again every minute
			s.logf("task %s: decision push: %v", id, err)
		}
		return false, err
	}
	s.noteCardResult(notifyCtx, cardSource, n, res)
	return true, nil
}

// todoPushOver: to-do id no longer waits on the owner (its decision answered, superseded or withdrawn by its
// supervisor, its owner wait over, the to-do closed). Its card is over (resolveCard): the hub lets the next push about it
// ring (assistantwire.TodoPushKey) and takes the decision or needs-user push (which carries card_id and todo_id, never
// interaction_id) off the devices it went to (#13916, #14388). Nothing is pushed.
func (s *Service) todoPushOver(id string) {
	if id != "" {
		s.resolveCard(assistantwire.TodoAskCardID(id))
	}
}
