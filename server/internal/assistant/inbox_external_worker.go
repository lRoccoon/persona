package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

type externalTarget = w.ExternalInboxTarget
type externalDelivery = w.ExternalInboxDelivery
type externalSelection = taskapp.ExternalSelection
type externalCandidateBrief = w.ExternalCandidateBrief
type externalTriageInput = w.ExternalTriageInput
type externalVerdict = w.ExternalVerdict

type externalInboxTriager func(context.Context, externalTriageInput) ([]externalVerdict, error)

func (s *Service) externalInboxLoop(ctx context.Context) {
	taskapp.RunExternalInbox(ctx, s.inbox.externalWake, s.sweepExternalInbox, s.pruneSystemEventPayloads, s.logf)
}

func (s *Service) sweepExternalInbox(ctx context.Context, now time.Time) error {
	ctx = db.Background(ctx)
	store := s.externalInboxDB()
	if store == nil {
		return nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	if err := s.expireExternalReviews(ctx, now); err != nil {
		return err
	}
	return taskapp.SweepExternalInbox(ctx, externalDispatch{s, store}, store, &s.inbox.pace, "external-inbox:"+randomHex(8), now)
}

type externalDispatch struct {
	*Service
	store externalInboxStore
}

func (h externalDispatch) Visibility(ctx context.Context) (*w.InboxVisibilityConfig, error) {
	cfg, err := h.inboxConfigFresh(ctx)
	return cfg.Visibility, err
}
func (h externalDispatch) LoadTodos(ctx context.Context) error { return h.ensureTodosLoaded(ctx) }

func (h externalDispatch) Watches(ctx context.Context, now time.Time, work w.ExternalInboxWork, watches []w.ExternalWatch) error {
	return h.deliverExternalWatches(ctx, h.store, now, work, watches)
}
func (h externalDispatch) Triage(ctx context.Context, input externalTriageInput) ([]externalVerdict, error) {
	if triage := h.inbox.externalTriage; triage != nil {
		return triage(ctx, input)
	}
	return h.askExternalInboxTriage(ctx, input)
}
func (h externalDispatch) TodoExists(id w.ExternalTargetID) bool {
	_, ok := h.todoNow(string(id))
	return ok
}
func (h externalDispatch) RecordFYI(ctx context.Context, work w.ExternalInboxWork, dest externalDelivery) error {
	return h.recordExternalDelivery(ctx, work, dest, false, false)
}

func (h externalDispatch) Select(ctx context.Context, work w.ExternalInboxWork) (externalSelection, error) {
	return taskapp.LoadExternalSelection(ctx, work, h.store, h.Service.store(), h.externalTargetBriefs)
}

func (s *Service) externalTargetBriefs(ctx context.Context, config w.ExternalRoutingConfiguration) (map[externalTarget]externalCandidateBrief, error) {
	out := map[externalTarget]externalCandidateBrief{}
	needDirections := slices.ContainsFunc(config.Lookup.Matches, func(m w.ExternalBindingMatch) bool {
		return m.TargetKind == w.ExternalTargetDirection
	})
	for _, m := range config.Lookup.Matches {
		if m.TargetKind != w.ExternalTargetTodo {
			continue
		}
		key := externalTarget{ID: m.TargetID, Kind: m.TargetKind}
		if t, ok := s.todoNow(string(m.TargetID)); ok && taskOpen(t) && !isAskTodo(t.ID) {
			out[key] = externalCandidateBrief{ExternalInboxTarget: key, Title: cleanExternalText(t.Title, 120),
				Scope: cleanExternalText(t.Notes, 180), Status: w.ExternalCandidateOpen}
		}
	}
	if !needDirections {
		return out, nil
	}
	records, loaded := s.directions().All(ctx)
	if !loaded {
		return nil, errors.New("could not read external routing directions")
	}
	for _, m := range config.Lookup.Matches {
		if m.TargetKind != w.ExternalTargetDirection {
			continue
		}
		key := externalTarget{ID: m.TargetID, Kind: m.TargetKind}
		if d, known := records[string(m.TargetID)]; known && d.EndedAt == nil {
			title := convpins.DirectionName(d.Name, "", d.Project)
			if title == "" && d.Told != nil {
				title = d.Told.Title
			}
			out[key] = externalCandidateBrief{ExternalInboxTarget: key, Title: cleanExternalText(title, 120),
				Scope: cleanExternalText(d.Notes, 180), Status: w.ExternalCandidateActive}
		}
	}
	return out, nil
}

func (h externalDispatch) Gate(ctx context.Context, work w.ExternalInboxWork, cfg *w.InboxVisibilityConfig) (string, error) {
	s, store := h.Service, h.store
	b := &s.inbox
	id := string(work.InboxID)
	s.inbox.SyncRuleVisibility(inboxcontext.WithBulkVisibility(ctx, cfg, s.inboxVisibilityProviders(cfg))) // cfg is fresh: no second read
	b.Hold()
	it := b.Held().Items()[id]
	if it == nil {
		b.Release()
		raw, err := store.LoadExternalInboxItem(ctx, work.InboxID)
		if err != nil || len(raw) == 0 {
			return TierNoise, err
		}
		var row InboxItem
		if err := json.Unmarshal(raw, &row); err != nil {
			return TierNoise, err
		}
		b.Hold()
		it = b.Held().Items()[id]
		if it == nil {
			b.Stored(&row)
			b.Publish(id, &row)
			it = &row
		}
	}
	defer b.Release()
	if it.VisibilityExcluded ||
		!s.inboxVisibilityProviderAllowed(cfg, it.Source) || b.VisibilityWithMembersExcludedLocked(it, cfg) {
		return TierNoise, nil
	}
	if work.ManualTask != "" { // The owner explicitly asked to forward the selected snapshot.
		return TierAction, nil
	}
	if !slices.Equal(it.ExternalPath, work.Path) || b.MutedByLocked(it) != nil {
		return TierNoise, nil
	}
	if !it.Open() {
		if work.EntityState.IsTerminal() {
			return taskapp.TerminalWatchOnly, nil
		}
		return TierNoise, nil
	}
	if work.Key != "" && it.ExternalAsked == work.Key && it.ExternalReview == nil && !work.WatchOnly && !taskapp.ResumeExternalPlan(work.Plan) {
		return TierNoise, nil
	}
	if work.WatchOnly { // Standalone watches apply the owner's own filter, with no task follow-up.
		return "", nil
	}
	if it.Last == work.Cursor && it.Urgent {
		return taskapp.ImmediateAction, nil
	}
	if it.Last == work.Cursor && it.OwnerOK() {
		return TierAction, nil
	}
	// A configured noise/FYI policy holds even before the worker's model pass.
	if p := b.PolicyOfLocked(it); p != nil && (p.Tier == TierNoise || p.Tier == TierFYI) {
		if p.Tier == TierNoise && work.EntityState.IsTerminal() {
			return taskapp.TerminalWatchOnly, nil
		}
		return p.Tier, nil
	}
	if it.Last == work.Cursor && it.TriagedAt == work.Cursor && it.Tier == TierNoise {
		if work.EntityState.IsTerminal() {
			return taskapp.TerminalWatchOnly, nil
		}
		return TierNoise, nil
	}
	// The legacy reservation stamped the cursor with no triage revision. Grouping fallbacks
	// also stamp it, but their structural tier does not authorize a human update.
	if it.Last == work.Cursor && it.TriagedAt == work.Cursor && it.TriageRev > 0 && (it.Group == nil || it.TriagedBy == "model") {
		if it.Tier == TierFYI && it.ExternalReview == nil || it.Tier == TierAction && !taskapp.HumanConversationRef(work.Ref, it.Kind) {
			return it.Tier, nil
		}
	}
	if work.Signal == w.ExternalInboxSignalAction {
		return TierAction, nil
	}
	return "", nil
}

func (s *Service) askExternalInboxTriage(ctx context.Context, input externalTriageInput) ([]externalVerdict, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Results []externalVerdict `json:"results"`
	}
	system := prompts.RenderExternalInboxTriage(answerLanguage(s.hello(ctx).Locale))
	err = s.inboxModelJSON(ctx, w.PurposeInboxTriageRoute, system, string(raw), 400+len(input.Summaries)*250, &answer)
	return answer.Results, err
}
