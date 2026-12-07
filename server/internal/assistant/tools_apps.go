package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// The tools on the knowledge base, which is the assistant's own (kb_*, kb.go), and on what the hub keeps: its
// interaction queue (interaction_answer) and its inbox (inbox_draft), apps that take and return data (app.call
// interactions / inbox). The arguments, the rules and what the model reads are here.

// ---- kb_* (prompts/mcp/kb) ----

func (s *Service) toolKB(ctx context.Context, name string, args json.RawMessage) (string, error) {
	e, err := s.knowledge.Get(ctx)
	if err != nil {
		return "", err
	}
	switch name {
	case "kb_search":
		a := struct {
			Query    string `json:"query"`
			Kind     string `json:"kind"`
			Messages *bool  `json:"messages"`
			Limit    int    `json:"limit"`
		}{}
		_ = json.Unmarshal(args, &a)
		if a.Limit <= 0 {
			a.Limit = 40
		}
		messages, limit := a.Messages == nil || *a.Messages, min(a.Limit, 200)
		var skipPath func(rel string) bool
		if isOutwardReader(ctx) {
			skipPath = knowledge.DocSkipPath(e, knowledge.DocSensitive)
		}
		var out string
		switch {
		case a.Kind == "":
			out = e.SearchTieredText(a.Query, messages, limit, skipPath, profileSkip(ctx)...)
		case knowledge.RPCKind(a.Kind):
			hits := e.SearchKindFiltered(a.Query, a.Kind, messages, limit, skipPath, profileSkip(ctx)...)
			out = kb.FormatSearchHits(hits)
		default:
			return "", fmt.Errorf("kind %q: one of projects, chats, people, docs, meetings, events, recordings, topics", a.Kind)
		}
		if out == "" {
			// A neutral, localized line: it can be relayed to the owner, so it never names the store's disk path.
			l := s.lang(ctx)
			if strings.TrimSpace(a.Query) == "" {
				return i18n.T(l, "assistant-kb_tools.search_empty_no_query"), nil
			}
			return i18n.T(l, "assistant-kb_tools.search_empty", i18n.Args{"query": a.Query}), nil
		}
		return out, nil
	case "kb_list":
		var a struct {
			Kind, Tag string
			Limit     int
		}
		_ = json.Unmarshal(args, &a)
		if a.Limit <= 0 {
			a.Limit = 30
		}
		items := e.List(a.Kind, a.Tag)
		if a.Kind == kb.KindDoc && isOutwardReader(ctx) {
			filtered := items[:0]
			for _, it := range items {
				if !knowledge.DocSensitive(it.Sensitive, it.Category) {
					filtered = append(filtered, it)
				}
			}
			items = filtered
		}
		if a.Kind == kb.KindRecording {
			items = s.recordingLines(ctx, e, items, a.Limit)
		}
		if len(items) > a.Limit {
			items = items[:a.Limit]
		}
		if a.Kind == kb.KindMeeting || a.Kind == kb.KindEvent { // when it is (or was), so "last week's" can be told
			loc := s.location(ctx)
			for i, x := range items {
				if !x.Updated.IsZero() {
					items[i].Extra = strings.TrimSpace(x.Updated.In(loc).Format("2006-01-02 15:04") + " " + x.Extra)
				}
			}
		}
		if len(items) == 0 {
			return i18n.T(s.lang(ctx), "assistant-kb_tools.list_empty"), nil
		}
		var b strings.Builder
		lang := s.lang(ctx)
		for _, x := range items {
			fmt.Fprintf(&b, "- %s · %s [%s 相关%d] %s %s%s", x.ID, x.Name, orDash(x.Importance), x.Relevance,
				strings.Join(x.Tags, ","), x.Extra, prefix(" — ", x.OneLine))
			writeProjectReview(&b, lang, x.ProjectMode, x.Freshness, x.Sources, true)
			b.WriteByte('\n')
		}
		return b.String(), nil
	case "kb_get":
		var a struct{ Kind, ID string }
		_ = json.Unmarshal(args, &a)
		id := a.ID
		if a.Kind == kb.KindProject { // a project by its name too
			if p := e.FindProject(id); p != nil {
				id = p.Slug
			}
		}
		if a.Kind == kb.KindDoc && isOutwardReader(ctx) {
			if it, ok := e.Store.Item(kb.KindDoc, id); ok && knowledge.DocSensitive(it.Sensitive, it.Category) {
				return "", fmt.Errorf("%s/%s: %w", a.Kind, a.ID, kb.ErrNotFound)
			}
		}
		d, err := e.Get(a.Kind, id, 12000)
		if err != nil {
			return "", fmt.Errorf("%s/%s: %w", a.Kind, a.ID, err)
		}
		// The public metadata, with a project's people folded to the first few (kb_get_fit.go).
		meta, folded := []byte(d.Meta), ""
		if a.Kind == kb.KindProject {
			meta, folded = knowledge.FoldPeople(meta, d.Links, filepath.Join(d.Path, "meta.json"))
		}
		var indented bytes.Buffer
		if json.Valid(meta) && json.Indent(&indented, bytes.TrimSpace(meta), "", "  ") == nil {
			meta = append(indented.Bytes(), '\n')
		}
		var b strings.Builder
		var review strings.Builder
		writeProjectReview(&review, s.lang(ctx), d.ProjectMode, d.Freshness, d.Sources, false)
		if review.Len() > 0 && knowledge.EstTokens(d.Summary)+knowledge.EstTokens(string(meta))+knowledge.EstTokens(review.String()) > knowledge.GetMaxTokens/2 {
			b.WriteString(review.String())
			b.WriteString("\n\n")
			review.Reset()
		}
		fmt.Fprintf(&b, "Path: %s\n\nmeta.json:\n%s%s\n", d.Path, meta, folded)
		if a.Kind == kb.KindProject {
			if t, ok := e.ProjectTreeOf(d.ID); ok {
				b.WriteString(knowledge.ProjectTreeText(t))
			}
		}
		if d.Summary != "" {
			fmt.Fprintf(&b, "\nsummary.md:\n%s\n", d.Summary)
		}
		if review.Len() > 0 {
			fmt.Fprintf(&b, "\n%s\n", review.String())
		}
		if len(d.Log) > 0 {
			fmt.Fprintf(&b, "\nlog.md (latest):\n%s\n", strings.Join(d.Log, "\n"))
		}
		if len(d.Moments) > 0 {
			loc := s.location(ctx)
			b.WriteString("\n公司圈 posts about it (full text: moments/posts/<id>.md):\n")
			for _, m := range d.Moments {
				fmt.Fprintf(&b, "- %s %s · %d comments · %s — %s\n", m.ID, m.At.In(loc).Format("2006-01-02"), m.Comments, m.Note, m.Text)
			}
		}
		if len(d.Minutes) > 0 { // a meeting's minutes, before the transcript the 12k cut may end early
			var m kb.Minutes
			if json.Unmarshal(d.Minutes, &m) == nil && m.Markdown != "" {
				fmt.Fprintf(&b, "\nminutes.md:\n%s\n", m.Markdown)
				b.WriteString(s.minutesActionLines(ctx, d.ID, &m))
			}
		}
		if len(d.Recap) > 0 { // an all-day recording's recap (kb_day.go): a whole day's transcript is far past the cut
			var rc kb.DayRecap
			if json.Unmarshal(d.Recap, &rc) == nil && rc.Markdown != "" {
				fmt.Fprintf(&b, "\nrecap.md:\n%s\n", rc.Markdown)
				b.WriteString(s.recapActionLines(ctx, d.ID, &rc))
			}
		}
		// A meeting's photos (photos.md) and shared artifacts (artifacts.md): after the minutes' action items, before the transcript.
		if a.Kind == kb.KindRecording {
			if photos := e.PhotosMarkdown(d.ID); photos != "" {
				fmt.Fprintf(&b, "\nphotos.md:\n%s", photos)
			}
			if artifacts := e.ArtifactsMarkdown(d.ID); artifacts != "" {
				fmt.Fprintf(&b, "\nartifacts.md:\n%s", artifacts)
			}
		}
		if a.Kind == kb.KindMeeting || a.Kind == kb.KindEvent {
			b.WriteString(s.recordingsAt(ctx, e, a.Kind, d.ID))
		}
		var trimmed struct {
			At   *time.Time                  `json:"trimmed_at"`
			Kind recordingwire.RecordingKind `json:"kind"`
		}
		switch {
		case a.Kind != kb.KindRecording || json.Unmarshal(d.Meta, &trimmed) != nil || trimmed.At == nil:
		case trimmed.Kind == kb.RecordingDay:
			fmt.Fprintf(&b, "\ntranscript.md: expired %s (assistant.recording_text_days); only the recap above is kept, until "+
				"assistant.minutes_days after the day (0 means forever, the default), and it can't be written again.\n", trimmed.At.In(s.location(ctx)).Format("2006-01-02"))
		default:
			fmt.Fprintf(&b, "\ntranscript.md: expired %s (assistant.recording_text_days); only the minutes above are kept, until "+
				"assistant.minutes_days after the meeting (0 means forever, the default), and they can't be made again.\n", trimmed.At.In(s.location(ctx)).Format("2006-01-02"))
		}
		switch {
		case d.Recent != "" && a.Kind == kb.KindRecording:
			fmt.Fprintf(&b, "\ntranscript.md:\n%s\n", d.Recent)
		case d.Recent != "":
			fmt.Fprintf(&b, "\nMessages, last 7 days:\n%s\n", d.Recent)
		}
		return knowledge.FitKBGet(b.String(), d.Path), nil
	case "kb_update":
		if e.Store.ReadOnly() {
			return "", kb.ErrReadOnly
		}
		var a struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			kb.UserUpdate
		}
		if err := knowledge.DecodeParams(name, args, &a); err != nil {
			return "", err
		}
		if a.LockLists == nil { // a removal keeps out just that link; locking a whole list is the user's choice in the app
			a.LockLists = new(false)
		}
		if check := kbWriteCheckOf(ctx); check != nil {
			if text := kbUpdateText(args); text != "" {
				if err := check(text); err != nil {
					return "", err
				}
			}
		}
		ignored := kb.UserUnsupported(a.Kind, a.UserUpdate)
		var undo *kb.UserUpdate
		if a.Kind == kb.KindProject {
			undo = e.TreeUndo(a.ID, a.UserUpdate)
		}
		id, err := e.ApplyUser(a.Kind, a.ID, a.UserUpdate)
		if err != nil {
			return "", err
		}
		if a.Unmerge {
			return "Unmerged " + a.Kind + "/" + id + ".", nil
		}
		out := "Saved " + a.Kind + "/" + id + "."
		for _, f := range ignored { // said, so the model does not take a dropped field for written
			out += "\nNot saved: " + f.Field + " (" + f.Reason + ")."
		}
		if a.Kind == kb.KindProject && (a.Parent != nil || a.Milestones != nil || a.Milestone != nil) {
			out += knowledge.ProjectTreeSaved(e, id, undo)
		}
		return out, nil
	}
	return "", fmt.Errorf("unknown tool %s", name)
}

// writeProjectReview gives tools the same review state as the wire. The list
// shows the timeline positions and counts, while detail includes each input revision.
func writeProjectReview(b *strings.Builder, lang i18n.Lang, mode string, freshness *kbwire.ProjectFreshness, sources []kbwire.ProjectSource, compact bool) {
	if mode == "" && freshness == nil && len(sources) == 0 {
		return
	}
	if compact {
		summary := &kbwire.ProjectFreshness{}
		if freshness != nil {
			summary.NeedsReview, summary.TimelineEnd = freshness.NeedsReview, freshness.TimelineEnd
			summary.Fields = make(map[string]kbwire.ProjectFieldFreshness, len(freshness.Fields))
			for name, field := range freshness.Fields {
				if field.Cutoff != nil {
					cutoff := *field.Cutoff
					cutoff.Sources = nil
					field.Cutoff = &cutoff
				}
				summary.Fields[name] = field
			}
			freshness = summary
		}
		var linked []kbwire.ProjectSource
		for _, source := range sources {
			if source.URL != "" || source.DeliveryState != "" {
				source.Refs = nil
				linked = append(linked, source)
			}
		}
		sources = linked
		if mode == "" && freshness == nil && len(sources) == 0 {
			return
		}
		b.WriteString(" · ")
	}
	if freshness != nil && freshness.NeedsReview {
		b.WriteString(i18n.T(lang, "assistant-kb_tools.needs_review"))
		b.WriteByte(' ')
	}
	raw, _ := json.Marshal(struct {
		Mode      string                   `json:"project_mode,omitempty"`
		Freshness *kbwire.ProjectFreshness `json:"freshness,omitempty"`
		Sources   []kbwire.ProjectSource   `json:"sources,omitempty"`
	}{mode, freshness, sources})
	b.Write(raw)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func prefix(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

// ---- interaction_answer (prompts/mcp/agents) ----

// toolInteractionAnswer answers another agent's question for the user (docs/assistant/assistant.md). A permission or
// a plan is answered here only by the supervisor it was handed to (ask_route.go): it is the supervisor's call, kept
// as the assistant's (AnsweredBy), never the user's. For a permission or plan, denial executes nothing; only an
// affirmative answer that is the user's alone (userApproval) is refused for ask_escalate. A terminal dialog handed to
// it is answered by answerScreenCard. Any other permission, plan
// or terminal dialog is the user's to decide, and an assistant conversation (this one among them) is never answered by
// the assistant.
//
// Admission follows the durable route as well as the live routing classification,
// for permission cards only. A scheduled routine runs in its own Assistant
// conversation and its permission card is handed to the main conversation by a
// durable route (the non-owner route or the task ladder); the live activeInternalCard
// predicate can flip after routing when the latest turn gains owner input or its
// provenance changes. For such a route-backed unattended-routine permission card the
// call still enters the routed checks below, which re-apply the current unattended
// proof before an Allow and the owner-only refusal in answerApprovalCard; a denial
// always executes nothing. Screen and question cards are deliberately outside this
// disjunct: their answer branches apply no current unattended-input proof, so after
// an owner-current turn they stay on the activeInternalCard boundary and reach the
// assistant-conversation refusal below. Ordinary task agents without an
// unattended-routine binding keep the generic app path below, whose ladder authority
// is answerApprovalCard's routedTo check.
//
// A supervising conversation's own permission uses a separate route-backed disjunct.
// A schedule can be bound to one of them, so they stay out of the unattended-routine
// disjunct above: admitting them there would skip the unattended proof and let the
// reviewer Allow an owner's card (#18719). Their own durable route still names the
// reviewer after activeInternalCard flips false (the latest turn re-reads as
// owner-started). That call enters the routed checks. An Allow of an owner-started
// supervisor card is refused as the owner's; a denial executes nothing.
func (s *Service) toolInteractionAnswer(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		Machine       string          `json:"machine"`
		SessionID     string          `json:"session_id"`
		InteractionID string          `json:"interaction_id"`
		Answers       json.RawMessage `json:"answers"`
		AnswerItems   json.RawMessage `json:"answer_items"`
		Allow         *bool           `json:"allow"`
		Reason        string          `json:"reason"`
	}
	_ = json.Unmarshal(args, &a)
	if err := validateInteractionAnswerForms(a.Answers, a.AnswerItems); err != nil {
		return "", err
	}
	if ix, ok := s.pendingIx(strings.TrimSpace(a.InteractionID)); ok {
		if in, watch := parkWatchReviewInput(ix); watch {
			return s.answerParkWatchCard(ctx, self, ix, in, a.Machine, a.SessionID, a.Allow, a.Reason)
		}
		todo, routed := s.routedTo(ix.ID, self, s.isMain(ctx, self))
		cfg := s.settings(ctx)
		// The durable route is the reviewer's authority. activeInternalCard is the
		// routing-time classification and can be false at answer time for a scheduled
		// routine's own Assistant conversation even though the route still names this
		// conversation (a later owner turn, or a task-ladder route that did not run the
		// unattended predicate). Admit that route-backed routine *permission* card into
		// the same routed checks; the proof gate and answerApprovalCard re-apply every
		// current decision rule. This disjunct is permission-only on purpose (#19274):
		// the current-unattended-input re-proof below exists only on the permission
		// branch, so a routed terminal screen or ordinary question whose turn the owner
		// has since joined must not enter here — those cards keep the activeInternalCard
		// boundary and fall through to the assistant-conversation refusal. Cards of
		// ordinary task agents stay on the generic path below.
		// Supervisor sources stay out of the routine disjunct: their schedule bindings
		// can match the same conversation predicate, and #18719 keeps an owner-started
		// Allow with the owner. A permission the durable route still names is admitted
		// on its own, so a denial is not reported as an assistant conversation the
		// reviewer cannot answer.
		routeBackedRoutine := routed && ix.Kind == proto.IxPermission && s.internalCard(ix) &&
			!cfg.supervisorConversation(ix.SessionID) &&
			s.unattendedAssistantConversation(ctx, ix.MachineID, ix.SessionID)
		// The reviewer was handed this supervisor permission and the route still names
		// them. activeInternalCard is false once the latest turn re-reads as
		// owner-started, the same contradiction #19274 fixed for unattended routines.
		// An Allow of that owner-started card is refused inside the permission branch.
		routeBackedSupervisor := routed && ix.Kind == proto.IxPermission && s.internalCard(ix) &&
			cfg.supervisorConversation(ix.SessionID)
		if s.activeInternalCard(ix) || routeBackedRoutine || routeBackedSupervisor {
			if !routed || self == ix.SessionID {
				return "", errors.New("this internal interaction was not handed to you")
			}
			if ix.MachineID != a.Machine || ix.SessionID != a.SessionID || !time.Now().Before(ix.ExpiresAt) {
				return "", errors.New("internal interaction source changed or expired")
			}
			if ix.Kind == proto.IxPermission {
				// Routing also admits an unavailable unattended turn so it can close
				// unanswered. An affirmative decision needs current proof again: the
				// source may have accepted owner input or become unreadable since routing.
				// A designated reviewer's denial still executes nothing. A supervisor
				// source is not re-proved here: an owner-started Allow is refused just below.
				if a.Allow != nil && *a.Allow && s.inputCardSource(ix, false) == cardAgentPermission && !cfg.supervisorConversation(ix.SessionID) {
					if unattended, err := s.unattendedAssistantPermission(ctx, ix); err != nil || !unattended {
						return "", errors.New("cannot approve this interaction without its current unattended input")
					}
				}
				// The turn was not owner-started when this card was handed over. If it
				// re-reads as the owner's now, Allow stays theirs (#18719). Denial
				// executes nothing and still closes the card the route named.
				if a.Allow != nil && *a.Allow && cfg.supervisorConversation(ix.SessionID) && s.ownerStartedSupervisorPermission(ctx, ix) {
					return "", errors.New("that interaction belongs to an assistant conversation; only the user answers it")
				}
				return s.answerApprovalCard(ctx, self, ix, a.Allow, a.Reason)
			}
			rawAnswers, err := interactionAnswerRaw(ix, a.Answers, a.AnswerItems)
			if err != nil {
				return "", err
			}
			if ix.Kind == proto.IxScreen {
				return s.answerScreenCard(ctx, self, ix, rawAnswers, a.Allow, a.Reason)
			}
			answers, err := interactionAnswers(ix, rawAnswers)
			if err != nil {
				return "", err
			}
			if err := s.resolveRemembered(ix.ID, proto.Resolution{Answers: answers, AnsweredBy: proto.AnsweredByAssistant, Reason: a.Reason}, false); err != nil {
				return "", err
			}
			s.askAnswered(ctx, todo, self, ix, answers, a.Reason)
			s.workEvent(ix.MachineID, ix.SessionID, "ask_supervisor_answered", map[string]any{"by": self, "card": ix.ID, "kind": ix.Kind})
			return "Answered as the designated supervisor.", nil
		}
		// The owner is in this turn (#18627, #17771). The main conversation does not answer it for them.
		if s.inputCardSource(ix, false) == cardOwnerTurnQuestion {
			return "", errors.New("the owner is in this turn; only they answer this question")
		}
	}
	am, c, err := s.findAgent(ctx, a.Machine, a.SessionID)
	if err != nil {
		return "", err
	}
	if c.Assistant || c.SessionID == self {
		// The card may already be gone because the user resolved it. Say so, with the
		// result, instead of telling the reviewer that only the user can answer it.
		if err := s.reviewerClosedCard(strings.TrimSpace(a.InteractionID)); err != nil {
			return "", err
		}
		return "", errors.New("that interaction belongs to an assistant conversation; only the user answers it")
	}
	id := strings.TrimSpace(a.InteractionID)
	var got struct {
		Interaction proto.Interaction `json:"interaction"`
		OK          bool              `json:"ok"`
		Status      string            `json:"status"`
	}
	if err := s.appCall(ctx, AppInteractions, assistantwire.InteractionsGet, map[string]any{"interaction_id": id}, &got); err != nil {
		return "", err
	}
	if !got.OK {
		return "", interactionEnded(id, got.Status)
	}
	ix := got.Interaction
	approval := ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan
	if ix.Kind != proto.IxQuestion && ix.Kind != proto.IxScreen && !approval {
		return "", fmt.Errorf("interaction %s is a %s, only the user can answer it in the app", ix.ID, ix.Kind)
	}
	if ix.MachineID != am.ID || ix.SessionID != c.SessionID {
		return "", fmt.Errorf("interaction %s belongs to another agent: machine=%s session_id=%s", ix.ID, ix.MachineID, ix.SessionID)
	}
	if time.Now().After(ix.ExpiresAt) {
		return "", fmt.Errorf("interaction %s expired", ix.ID)
	}
	if !approval && a.Allow != nil && !*a.Allow && s.chainDeclines(ctx, ix, self) { // M1: withdrawn by a rung, never answered
		if err := s.resolveRemembered(ix.ID, proto.Resolution{Cancel: true, AnsweredBy: proto.AnsweredByAssistant, Reason: clip(oneLine(a.Reason), 120)}, false); err != nil {
			return "", err
		}
		s.workEvent(ix.MachineID, ix.SessionID, "ask_owner_card_withdrawn", map[string]any{"by": self, "card": ix.ID, "kind": ix.Kind})
		return "Withdrawn: the agent's question is closed unanswered, recorded as yours, not the user's.", nil
	}
	if approval {
		out, err := s.answerApprovalCard(ctx, self, ix, a.Allow, a.Reason)
		if err == nil && self != "" {
			s.noteAgentSendInteractionAnswered(self, am.ID, c.SessionID, c, time.Now())
		}
		return out, err
	}
	rawAnswers, err := interactionAnswerRaw(ix, a.Answers, a.AnswerItems)
	if err != nil {
		return "", err
	}
	if ix.Kind == proto.IxScreen {
		out, err := s.answerScreenCard(ctx, self, ix, rawAnswers, a.Allow, a.Reason)
		if err == nil && self != "" {
			s.noteAgentSendInteractionAnswered(self, am.ID, c.SessionID, c, time.Now())
		}
		return out, err
	}
	answers, err := interactionAnswers(ix, rawAnswers)
	if err != nil {
		return "", err
	}
	// A card handed to this conversation before the user (ask_route.go): its answer is the task's decision.
	todo, routed := s.routedTo(ix.ID, self, s.isMain(ctx, self))
	var res struct {
		OK     bool   `json:"ok"`
		Status string `json:"status"`
	}
	if err := s.appCall(ctx, AppInteractions, assistantwire.InteractionsAnswer, map[string]any{"machine_id": ix.MachineID,
		"session_id": ix.SessionID, "interaction_id": ix.ID, "answers": answers, "reason": clip(oneLine(a.Reason), 120)}, &res); err != nil {
		return "", err
	}
	if !res.OK {
		return "", interactionEnded(ix.ID, res.Status)
	}
	if self != "" {
		s.noteAgentSendInteractionAnswered(self, am.ID, c.SessionID, c, time.Now())
	}
	if res.Status == proto.AnswerQueued {
		return "The answer is queued and will be delivered when the Agent can receive it.", nil
	}
	if routed {
		s.askAnswered(ctx, todo, self, ix, answers, a.Reason)
	}
	var b strings.Builder
	b.WriteString("Answered for the user:\n")
	for _, q := range ix.Questions {
		fmt.Fprintf(&b, "- %s → %s\n", q.Question, answers[q.Question])
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// interactionAnswerValuePresent distinguishes an omitted/null field from an explicitly supplied answer value.
func interactionAnswerValuePresent(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && !bytes.Equal(raw, []byte("null"))
}

func validateInteractionAnswerForms(legacy, structured json.RawMessage) error {
	if interactionAnswerValuePresent(legacy) && interactionAnswerValuePresent(structured) {
		return errors.New("only one of answers and answer_items may be provided")
	}
	return nil
}

// interactionAnswerRaw normalizes answer_items into the legacy question-keyed form, so both ordinary and internal
// question and screen cards share the existing option validation and resolution paths. Duplicate questions, unknown
// fields, and empty options are errors rather than values that can be discarded.
func interactionAnswerRaw(ix proto.Interaction, legacy, structured json.RawMessage) (json.RawMessage, error) {
	if !interactionAnswerValuePresent(structured) {
		return legacy, nil
	}
	var items []struct {
		Question *string  `json:"question"`
		Options  []string `json:"options"`
	}
	decoder := json.NewDecoder(bytes.NewReader(structured))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&items); err != nil {
		return nil, errors.New("answer_items must be an array of objects with a string question and string options")
	}
	if len(items) == 0 {
		return nil, errors.New("answer_items must not be empty")
	}
	raw := make(map[string]json.RawMessage, len(items))
	for i, item := range items {
		if item.Question == nil {
			return nil, fmt.Errorf("answer_items[%d].question is required", i)
		}
		if _, duplicate := raw[*item.Question]; duplicate {
			return nil, fmt.Errorf("answer_items has duplicate question %q", *item.Question)
		}
		if len(item.Options) == 0 {
			return nil, fmt.Errorf("answer_items[%d].options must contain at least one string", i)
		}
		if ix.Kind != proto.IxScreen {
			for _, q := range ix.Questions {
				if q.Question != *item.Question || len(q.Options) == 0 {
					continue
				}
				for j, option := range item.Options {
					label := optionLabel(q, option)
					valid := false
					for _, offered := range q.Options {
						if label == offered.Label {
							valid = true
							break
						}
					}
					if !valid {
						return nil, fmt.Errorf("%q is not one of %q's options: %s", label, q.Question, optionLabels(q))
					}
					item.Options[j] = label
				}
			}
		}
		var encoded json.RawMessage
		var err error
		if ix.Kind == proto.IxScreen {
			if len(item.Options) != 1 {
				return nil, fmt.Errorf("answer_items[%d] takes exactly one option for a terminal dialog", i)
			}
			encoded, err = json.Marshal(item.Options[0])
		} else {
			encoded, err = json.Marshal(item.Options)
		}
		if err != nil {
			return nil, err
		}
		raw[*item.Question] = encoded
	}
	return json.Marshal(raw)
}

// answerApprovalCard is interaction_answer on permission or plan card ix: only the conversation supervising its task
// that it was handed to (or the main conversation) may allow or deny it. Denial executes nothing; only allowing one
// that is the user's alone (userApproval) is refused for ask_escalate.
func (s *Service) answerApprovalCard(ctx context.Context, self string, ix proto.Interaction, allow *bool, reason string) (string, error) {
	todo, routed := s.routedTo(ix.ID, self, s.isMain(ctx, self))
	if !routed && allow != nil && !*allow && s.chainDeclines(ctx, ix, self) {
		routed = true // M1: any rung of its chain may deny the owner's own card; only the owner allows it
	}
	if !routed {
		return "", fmt.Errorf("interaction %s is a %s (approval) that was not handed to you as its task's supervisor: only the user can answer it in the app", ix.ID, ix.Kind)
	}
	if allow == nil {
		return "", errors.New("allow is required for a permission or plan card: true allows the tool (approves the plan), false denies it")
	}
	if *allow {
		// A watch command is checked by what it runs: the task's own words on its card (a reply it waits for) are not an
		// action the command takes.
		checked := ix
		if _, ok := parkWatchReviewInput(ix); ok {
			checked.Summary = ""
		}
		why := devicecontrol.OwnerRefusalRequired(checked, userApproval(checked))
		if why == "" && s.ownersOwnCard(ctx, checked) {
			why = "is the owner's own decision"
		}
		// An owner proposal is never allowed by a conversation, an outbound confirmation included (M1).
		if why != "" && !(s.internalCard(ix) && s.inputCardSource(ix, false) == cardConfirmOutbound && !ix.OwnerProposal) {
			if todo == "" {
				return "", fmt.Errorf("interaction %s %s: only the user decides it; hand it to them with ask_escalate (interaction_id %s), with your recommendation", ix.ID, why, ix.ID)
			}
			return "", fmt.Errorf("interaction %s %s: only the user decides it; hand it to them with ask_escalate (todo_id %s), with your recommendation", ix.ID, why, todo)
		}
	}
	reason = clip(oneLine(reason), 120)
	if err := s.answeredApproval(ctx, todo, self, ix, *allow, reason); err != nil {
		if errors.Is(err, errNotPending) {
			return "", interactionEnded(ix.ID, s.endedStatus(ctx, ix.ID, err))
		}
		return "", err
	}
	verb := "Allowed"
	switch {
	case ix.Kind == proto.IxPlan && *allow:
		verb = "Approved the plan"
	case ix.Kind == proto.IxPlan:
		verb = "Rejected the plan"
	case !*allow:
		verb = "Denied"
	}
	if todo == "" {
		return fmt.Sprintf("%s for the agent. The agent sees that the assistant answered.", verb), nil
	}
	return fmt.Sprintf("%s for the agent, as its supervisor: kept as task %s's decision (yours, not the user's), and the agent sees it was not the user's answer.", verb, todo), nil
}

// answerScreenCard is interaction_answer on terminal dialog ix (a screen card): only the conversation supervising its
// task that it was handed to (or the main conversation) may pick its option, as it allows a permission
// (answerApprovalCard), and not one that is the user's (userScreen). The option is named as a question's is (answers:
// the dialog's question → an option's label, or its number), or with allow for a yes/no dialog (its first option
// starting "Yes", or "No").
func (s *Service) answerScreenCard(ctx context.Context, self string, ix proto.Interaction, answers json.RawMessage, allow *bool, reason string) (string, error) {
	if held, ok := s.pendingIx(ix.ID); ok && held.Dialog != nil {
		ix.Dialog = held.Dialog // the dialog as the card read it, its revision the node checks before any key
	}
	todo, routed := s.routedTo(ix.ID, self, s.isMain(ctx, self))
	if !routed || !supervisedScreen(ix) {
		return "", fmt.Errorf("interaction %s is a screen (a terminal dialog) that was not handed to you as its task's supervisor: only the user can answer it in the app", ix.ID)
	}
	if why := userScreen(ix); why != "" {
		return "", fmt.Errorf("interaction %s %s: only the user decides it; hand it to them with ask_escalate (todo_id %s), with your recommendation", ix.ID, why, todo)
	}
	picked, err := screenPick(ix, answers, allow)
	if err != nil {
		return "", err
	}
	reason = clip(oneLine(reason), 120)
	if err := s.answeredScreen(ctx, todo, self, ix, picked, reason); err != nil {
		if errors.Is(err, errNotPending) {
			return "", interactionEnded(ix.ID, s.endedStatus(ctx, ix.ID, err))
		}
		return "", err
	}
	return fmt.Sprintf("Picked %q in the agent's terminal, as its supervisor: kept as task %s's decision (yours, not the user's).", picked.Label, todo), nil
}

// screenPick is the option of terminal dialog ix that answers (the dialog's question → a label or a number) or allow
// name: only an option to pick (not a free-text row, not "Chat about this"), one only.
func screenPick(ix proto.Interaction, answers json.RawMessage, allow *bool) (screen.Option, error) {
	d := ix.Dialog
	var choices []string
	for _, o := range d.Options {
		if o.Kind == "" && o.Label != "" {
			choices = append(choices, o.Key+". "+o.Label)
		}
	}
	list := strings.Join(choices, " / ")
	if d.Multi {
		return screen.Option{}, fmt.Errorf("interaction %s is a multi-select terminal question: hand it to the user with ask_escalate, or tell the agent with agent_send", ix.ID)
	}
	var want string
	switch {
	case len(answers) > 0 && string(answers) != "null":
		var raw map[string]json.RawMessage
		if json.Unmarshal(answers, &raw) != nil || len(raw) != 1 {
			return screen.Option{}, fmt.Errorf("answers takes one entry for a terminal dialog: %q → one of its options (%s)", d.Question, list)
		}
		for k, v := range raw {
			if d.Question != "" && k != d.Question {
				return screen.Option{}, fmt.Errorf("%q is not the terminal dialog's question; it asks %q", k, d.Question)
			}
			if json.Unmarshal(v, &want) != nil {
				return screen.Option{}, fmt.Errorf("%q takes one option label or number: %s", d.Question, list)
			}
		}
	case allow != nil:
		prefix := "no"
		if *allow {
			prefix = "yes"
		}
		for _, o := range d.Options {
			if l := strings.ToLower(strings.TrimSpace(o.Label)); o.Kind == "" && (l == prefix || strings.HasPrefix(l, prefix+",") || strings.HasPrefix(l, prefix+" ")) {
				return o, nil
			}
		}
		return screen.Option{}, fmt.Errorf("interaction %s has no yes/no option for allow: name one in answers (%q → %s)", ix.ID, d.Question, list)
	default:
		return screen.Option{}, fmt.Errorf("answers is required for a terminal dialog: %q → one of its options (%s)", d.Question, list)
	}
	want = strings.TrimSpace(unquoted(want))
	for _, o := range d.Options {
		if o.Kind != "" || o.Label == "" {
			continue
		}
		if want == o.Label || want == o.Key || want == o.Key+". "+o.Label || strings.EqualFold(want, o.Label) {
			return o, nil
		}
	}
	return screen.Option{}, fmt.Errorf("%q is not one of %q's options: %s", want, d.Question, list)
}

// reviewerClosedCard tells a reviewer how a card ended when it is no longer pending.
// A user resolution names the user and the result. Any other recorded ending uses
// interactionEnded. nil when the history has no ending, so a still-pending card keeps
// the assistant-conversation refusal.
func (s *Service) reviewerClosedCard(id string) error {
	status, res, ended := s.outcome(id)
	if !ended {
		return nil
	}
	if status == "resolved" && res.AnsweredBy == "" && !res.Dismiss && !res.Cancel {
		return fmt.Errorf("interaction %s was already handled by the user: %s", id, userHandledResult(res))
	}
	return interactionEnded(id, status)
}

// userHandledResult is the owner's decision on a resolved permission or plan card.
func userHandledResult(res proto.Resolution) string {
	switch {
	case res.Allow != nil && *res.Allow:
		return "allowed"
	case res.Allow != nil:
		return "denied"
	case res.Approve != nil && *res.Approve:
		return "approved"
	case res.Approve != nil:
		return "rejected"
	default:
		return "answered"
	}
}

// interactionEnded says how an interaction that is no longer pending ended (status, from the hub's history), or that
// there is none.
func interactionEnded(id, status string) error {
	switch status {
	case "resolved":
		return fmt.Errorf("interaction %s was already answered", id)
	case "dismissed":
		return fmt.Errorf("interaction %s was dismissed", id)
	case "expired":
		return fmt.Errorf("interaction %s expired", id)
	case "cancelled":
		return fmt.Errorf("interaction %s was cancelled", id)
	}
	return fmt.Errorf("no pending interaction %s (use agents_list)", id)
}

// interactionAnswers checks a question's answers against the questions themselves: every question answered, by the
// wording it was asked, with options it offers (an option written out with its description counts as its label,
// optionLabel). A multi-select takes several labels and becomes the app's own form, "A, B". A question without
// offered options takes exactly one nonempty text answer, preserved as written.
func interactionAnswers(ix proto.Interaction, args json.RawMessage) (map[string]string, error) {
	var raw map[string]json.RawMessage
	if len(args) == 0 || json.Unmarshal(args, &raw) != nil {
		return nil, fmt.Errorf("answers is required: an object of question → option label")
	}
	asked := map[string]bool{}
	for _, q := range ix.Questions {
		asked[q.Question] = true
	}
	for k := range raw {
		if !asked[k] {
			return nil, fmt.Errorf("%q is not a question this interaction asks; it asks: %s", k, askedQuestions(ix))
		}
	}
	answers := make(map[string]string, len(ix.Questions))
	for _, q := range ix.Questions {
		v, ok := raw[q.Question]
		if !ok {
			return nil, fmt.Errorf("every question needs an answer, %q has none (options: %s)", q.Question, optionLabels(q))
		}
		if len(q.Options) == 0 {
			var text string
			if json.Unmarshal(v, &text) != nil {
				var texts []string
				if json.Unmarshal(v, &texts) != nil || len(texts) != 1 {
					return nil, fmt.Errorf("%q takes exactly one text answer", q.Question)
				}
				text = texts[0]
			}
			if strings.TrimSpace(text) == "" {
				return nil, fmt.Errorf("%q needs a nonempty text answer", q.Question)
			}
			answers[q.Question] = text
			continue
		}
		var one string
		var many []string
		if json.Unmarshal(v, &many) != nil {
			if json.Unmarshal(v, &one) != nil {
				return nil, fmt.Errorf("%q takes an option label or an array of them (options: %s)", q.Question, optionLabels(q))
			}
			if !q.MultiSelect {
				answers[q.Question] = optionLabel(q, one)
			} else {
				many = []string{one}
			}
		}
		if many != nil {
			if !q.MultiSelect && len(many) > 1 {
				return nil, fmt.Errorf("%q takes one option; pick one of: %s", q.Question, optionLabels(q))
			}
			for i, a := range many {
				many[i] = optionLabel(q, a)
			}
			answers[q.Question] = strings.Join(many, ", ")
		}
		if err := checkOptions(q, answers[q.Question]); err != nil {
			return nil, err
		}
	}
	return answers, nil
}

// checkOptions refuses an answer whose labels are not the question's options, listing them.
func checkOptions(q proto.Question, answer string) error {
	offered := map[string]bool{}
	for _, o := range q.Options {
		offered[o.Label] = true
	}
	picked := 0
	for _, label := range strings.Split(answer, ", ") {
		if !offered[label] {
			return fmt.Errorf("%q is not one of %q's options: %s", label, q.Question, optionLabels(q))
		}
		picked++
	}
	if picked == 0 {
		return fmt.Errorf("%q needs an option: %s", q.Question, optionLabels(q))
	}
	if !q.MultiSelect && picked > 1 {
		return fmt.Errorf("%q takes one option; pick one of: %s", q.Question, optionLabels(q))
	}
	return nil
}

// optionLabel is the label of the option answer names: answer itself when it is a label. The delegation input lists
// an option as "label：description" (prompts/agents/delegate_input.md), and a model sometimes copies the whole line
// (#3929), so an answer that writes out exactly one option, its label and then its own description, is that option's
// label too: with "：", ":" or a dash between them, or the description in brackets, and spaces or quotes around the
// label or the whole answer. Anything else, the model's own words after a label or text that reads as two options,
// comes back as it is, for checkOptions to refuse.
func optionLabel(q proto.Question, answer string) string {
	for _, o := range q.Options {
		if o.Label == answer {
			return answer
		}
	}
	label := ""
	for _, o := range q.Options {
		if !writesOut(answer, o) {
			continue
		}
		if label != "" && label != o.Label {
			return answer
		}
		label = o.Label
	}
	if label == "" {
		return answer
	}
	return label
}

// labelSeparators may come between an option's label and its description; a longer one before its prefix.
var labelSeparators = []string{"——", "--", "：", ":", "—", "–", "－", "-"} // i18n-ignore: punctuation matched in a model's answer

// descBrackets may hold the description after an option's label.
var descBrackets = [][2]string{{"（", "）"}, {"(", ")"}} // i18n-ignore: punctuation matched in a model's answer

// labelQuotes may wrap an option's label, or a whole answer.
var labelQuotes = [][2]string{{`"`, `"`}, {"'", "'"}, {"`", "`"}, {"“", "”"}, {"‘", "’"}, {"「", "」"}, {"『", "』"}} // i18n-ignore: punctuation matched in a model's answer

// writesOut: answer is option o written out, its label alone or followed by its own description.
func writesOut(answer string, o proto.QuestionOption) bool {
	label := strings.TrimSpace(o.Label)
	if label == "" {
		return false
	}
	s := unquoted(answer)
	if s == label {
		return true
	}
	desc := plainDescription(o.Description)
	if desc == "" {
		return false
	}
	rest, ok := cutLabel(s, label)
	if !ok {
		return false
	}
	rest = strings.TrimSpace(rest)
	for _, sep := range labelSeparators {
		if d, ok := strings.CutPrefix(rest, sep); ok {
			return plainDescription(d) == desc
		}
	}
	for _, b := range descBrackets {
		if d, ok := strings.CutPrefix(rest, b[0]); ok {
			d, ok = strings.CutSuffix(d, b[1])
			return ok && plainDescription(d) == desc
		}
	}
	return false
}

// unquoted is s without the spaces and quotes around it.
func unquoted(s string) string {
	s = strings.TrimSpace(s)
	for again := true; again; {
		again = false
		for _, p := range labelQuotes {
			if len(s) > len(p[0])+len(p[1]) && strings.HasPrefix(s, p[0]) && strings.HasSuffix(s, p[1]) {
				s, again = strings.TrimSpace(s[len(p[0]):len(s)-len(p[1])]), true
				break
			}
		}
	}
	return s
}

// cutLabel is what follows label at the start of s, the label bare or in quotes.
func cutLabel(s, label string) (string, bool) {
	if rest, ok := strings.CutPrefix(s, label); ok {
		return rest, true
	}
	for _, p := range labelQuotes {
		if rest, ok := strings.CutPrefix(s, p[0]+label+p[1]); ok {
			return rest, true
		}
	}
	return "", false
}

// plainDescription is an option's description as compared: its words one space apart, no full stop at the end.
func plainDescription(s string) string {
	return strings.TrimRight(strings.Join(strings.Fields(s), " "), "。.") // i18n-ignore: punctuation matched in a model's answer
}

func optionLabels(q proto.Question) string {
	labels := make([]string, len(q.Options))
	for i, o := range q.Options {
		labels[i] = o.Label
	}
	return strings.Join(labels, ", ")
}

func askedQuestions(ix proto.Interaction) string {
	qs := make([]string, len(ix.Questions))
	for i, q := range ix.Questions {
		qs[i] = q.Question
	}
	return strings.Join(qs, "; ")
}

// ---- inbox_draft (prompts/mcp/inbox) ----

// placeholderRE: a blank a draft leaves for the user to fill in — text in full-width lenticular brackets, {{…}}.
var placeholderRE = lazyre.New(`【[^】\n]*】|\{\{[^}\n]*\}\}`)

// draftPlaceholder is the first blank in a draft left to fill in; empty when it has none.
func draftPlaceholder(text string) string {
	return placeholderRE.FindString(text)
}

// toolInboxDraft gives the inbox the draft of the AI twin working in conversation self (docs/assistant/inbox.md, inboxDraft):
// it waits on the item for the user to send.
func (s *Service) toolInboxDraft(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		Text, Note     string
		Changes        []DocChange
		ProcessingTurn string `json:"processing_turn"`
	}
	if err := json.Unmarshal(args, &a); err != nil || strings.TrimSpace(a.Text) == "" {
		return "", errors.New("text is required")
	}
	// The user sends it with one tap: a blank left to fill in (a bracketed "by what time") would go out as it is.
	if p := draftPlaceholder(a.Text); p != "" {
		return "", fmt.Errorf("the draft leaves %s to fill in, and it goes out as it is: leave out what you could not find (say so in note) and submit again", p)
	}
	itemID, refused, err := s.inboxDraft(ctx, self, strings.TrimSpace(a.Text), clip(strings.TrimSpace(a.Note), 600), a.Changes, a.ProcessingTurn)
	if err != nil { // not kept: the event is back where the turn found it, so the draft can be handed in again
		return "", err
	}
	if itemID == "" {
		return "", errors.New("this conversation was not started for an inbox item")
	}
	// Only moves the item offers (a row it lists, one of the column's values).
	if refused != nil {
		return "", fmt.Errorf("change %+v is not one the item lists (ref, field and one of its values)", *refused)
	}
	return "The draft is in the user's inbox; they will send it. You're done.", nil
}

// recordingsAt is what kb_get adds to calendar item kind/id (meetings or events, id as stored): the recordings matched
// to it by time (modules/recording/writers/minutes.go matchRecordings), as their calendar item or their imported meeting (#8872), which hold
// its minutes; "" when there are none.
func (s *Service) recordingsAt(ctx context.Context, e *kb.Engine, kind, id string) string {
	var at []kb.Entry
	for _, r := range e.Store.Recordings() {
		if matchedAt(r.Meeting, kind, id) || matchedAt(r.ImportedMeeting, kind, id) {
			at = append(at, kb.Entry{Kind: kb.KindRecording, ID: string(r.ID), Name: r.Name, Updated: r.StartedAt})
		}
	}
	if len(at) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nRecorded at it (kb_get kind=recordings for the minutes and the transcript):\n")
	for _, x := range s.recordingLines(ctx, e, at, 10) {
		fmt.Fprintf(&b, "- %s · %s %s\n", x.ID, x.Name, x.Extra)
	}
	return b.String()
}

// matchedAt says whether ref names calendar item kind/id (id as stored).
func matchedAt(ref *recordingwire.MeetingRef, kind, id string) bool {
	return ref != nil && ref.Kind == recordingwire.MeetingRefKind(kind) && kb.SafeID(string(ref.ID)) == id
}

// recordingLines is kb_list's first limit recordings newest first (what "the meeting just now" asks for), each saying
// when it started, for how long, and whether it has minutes.
func (s *Service) recordingLines(ctx context.Context, e *kb.Engine, items []kb.Entry, limit int) []kb.Entry {
	loc := s.location(ctx)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Updated.After(items[j].Updated) })
	items = items[:min(limit, len(items))]
	for i, x := range items {
		r, ok := e.Store.Recording(x.ID)
		if !ok {
			continue
		}
		extra := r.StartedAt.In(loc).Format("2006-01-02 15:04") + " " + strconv.Itoa(int(r.Duration/60)) + "min " + r.Device
		switch r.MinutesState {
		case kb.MinutesReady:
			extra += " minutes"
		case kb.MinutesPending:
			extra += " minutes-pending"
		case kb.MinutesFailed:
			extra += " minutes-failed"
		}
		if r.Kind == kb.RecordingDay { // an all-day recording (kb_day.go): its recap, not minutes
			extra += " all-day"
			if r.RecapState != "" {
				extra += " recap-" + string(r.RecapState)
			}
		}
		if r.Trimmed() {
			extra += " transcript-expired"
		}
		items[i].Extra = extra
	}
	return items
}
