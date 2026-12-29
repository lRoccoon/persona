package assistant

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// briefDirections reads the same task, review, queue, session and interaction ledgers as supervision. It does not ask
// a model to infer why work stopped. A task with no dispatch attempt is counted only; a queue is an attempt even before
// its first agent exists. Tasks whose supervisor is not a current direction (notably the background supervisor) belong
// to main, so leader-dispatched and main-dispatched work are both covered.
func (s *Service) briefDirections(ctx context.Context, now time.Time, l i18n.Lang, web string) ([]prompts.BriefDirection, []prompts.BriefDisabledRoutine) {
	cfg := s.settings(ctx)
	waits, ok := s.briefingWaits(ctx, cfg)
	if !ok { // the briefing module is off: no wait rows to work out
		return nil, nil
	}
	baseIDs := s.supervisors(ctx).ActiveIDs(ctx)
	extraIDs := s.activeConversationLineIDs(ctx, cfg, baseIDs, s.privateSeats(ctx, cfg.Main), convpins.SnapshotActiveConversationCap)
	ids, byID := briefingadapt.DirectionIDs(cfg.Main, baseIDs, extraIDs...)
	if len(ids) == 0 {
		return nil, s.briefDisabledRoutines(ctx, now, l, nil)
	}
	names := s.leaderNames(ctx, ids)
	if cfg.Main != "" {
		names[cfg.Main] = i18n.T(l, "assistant-feishu_cards.main_chat")
	}
	loc := s.location(ctx)
	dirs := make([]prompts.BriefDirection, len(ids))
	for i, id := range ids {
		dirs[i] = prompts.BriefDirection{ID: id, Name: names[id], Owner: id == cfg.Main, Link: sessionLink(web, s.directionMachine(ctx, cfg, id), id, true)}
		if seat, _ := s.activeSupervisor(ctx, id); seat.IsSpace() {
			dirs[i].Scope, dirs[i].SpaceSlug = "space", seat.Space
		}
	}

	queued := map[string]*TaskQueue{}
	for _, p := range s.queueCandidatePlans(ctx) {
		if p.State != planStarted {
			continue
		}
		for _, pt := range p.Tasks {
			if pt.Queue != nil && pt.TodoID != "" {
				q := *pt.Queue
				queued[pt.TodoID] = &q
			}
		}
	}

	// Cards are mapped only through a real open task/session link. A card in a leader or main chat without such a link
	// stays at direction level; nothing guesses a task from its title. Private cards never contribute title or reason.
	// pendingInteractions is oldest first. Keep just the first eligible card per task.
	cards := map[string]*proto.Interaction{}
	var loose []proto.Interaction
	pending := s.pendingInteractions()
	for i := range pending {
		ix := &pending[i]
		if s.interactionEnded(ix.ID) || now.Sub(ix.CreatedAt) < waits.CardAfter() {
			continue
		}
		if t, ok := s.todoOfSession(ctx, ix.MachineID, ix.SessionID); ok {
			if cards[t.ID] == nil {
				cards[t.ID] = ix
			}
		} else if _, ok := byID[ix.SessionID]; ok {
			loose = append(loose, *ix)
		}
	}

	// Use one inventory for tasks and stale waits, including rows without an origin.
	var todos []Todo
	if s.ensureTodosLoaded(ctx) == nil {
		todos = s.staleOpenTodos()
	}
	ownerAsks := s.todoAsks(ctx)
	staleAfter := staleTodoThresholdsOf(cfg).Brief
	scheduled, err := s.staleScheduledTodoIDs(ctx, now)
	if err != nil {
		s.logf("stale todo: briefing scheduled follow-ups unavailable: %v", err)
	}
	showStale := staleTodoEnabled(cfg) && err == nil
	lists := machineSessions{}
	reachable := s.machineReachability(ctx)
	orphanCache := taskapp.NewOrphanSessionCache()
	for _, t := range todos {
		if isAskTodo(t.ID) { // Questions have their own rows, including legacy ones with an origin.
			continue
		}
		id := cmp.Or(supervisorOf(t), t.Origin)
		i, ok := byID[id]
		if !ok {
			i, ok = byID[cfg.Main]
			if !ok {
				continue
			}
		}
		d := &dirs[i]
		queue, card := queued[t.ID], cards[t.ID]
		// Originless rows can contribute a stale wait, but never change task counts.
		undispatched := len(t.Agents) == 0 && queue == nil && !parkDueExhausted(todoParking(t), now)
		if t.Origin != "" {
			d.Open++
			if undispatched {
				d.Undispatched++
			}
		}
		if t.Origin == "" || undispatched {
			_, waitingOwner := ownerAsks[t.ID]
			if showStale && !scheduled[t.ID] && queue == nil && card == nil && !waitingOwner && staleTodoOlderThan(t, now, staleAfter) {
				d.Waits = append(d.Waits, staleBriefWait(l, t, web, now, loc))
			}
			continue
		}
		agents := s.taskAgentsIn(ctx, t, lists)
		w, stopped := s.briefTaskWait(ctx, t, agents, card, queue, now, waits, reachable, orphanCache)
		if !stopped {
			d.Active++
			continue
		}
		if w.Kind == "private" {
			// Only the conversation link is safe on a private card.
			w.Link = sessionLink(web, card.MachineID, card.SessionID, s.sessionAssistantLocal(card.MachineID, card.SessionID))
		} else {
			w.Link = todoLink(web, t.ID)
		}
		w.Line = briefWaitLine(l, w, now, loc)
		d.Waits = append(d.Waits, w)
	}
	for _, ix := range loose {
		i := byID[ix.SessionID]
		w := briefCardWait(ix, l)
		w.Link = sessionLink(web, ix.MachineID, ix.SessionID, s.sessionAssistantLocal(ix.MachineID, ix.SessionID))
		w.Line = briefWaitLine(l, w, now, loc)
		dirs[i].Waits = append(dirs[i].Waits, w)
	}
	kept := dirs[:0]
	for i := range dirs {
		if s.privateSupervisor(ctx, dirs[i].SpaceSlug) {
			dirs[i].More = len(dirs[i].Waits)
			dirs[i].Waits = nil
			dirs[i].Link = ""
			kept = append(kept, dirs[i])
			continue
		}
		waits.FoldDirection(&dirs[i])
		if briefingadapt.KeepBriefDirection(dirs[i], slices.Contains(baseIDs, dirs[i].ID)) {
			kept = append(kept, dirs[i])
		}
	}
	return kept, s.briefDisabledRoutines(ctx, now, l, names)
}

func (s *Service) briefTaskWait(ctx context.Context, t Todo, agents []proto.Session, card *proto.Interaction, queue *TaskQueue,
	now time.Time, waits briefingadapt.WaitRules, reachable map[string]bool, orphanCache *taskapp.OrphanSessionCache) (prompts.BriefWait, bool) {
	base := prompts.BriefWait{TodoID: t.ID, Title: clip(oneLine(t.Title), 80)}
	v := t.Supervision
	if v != nil {
		switch v.state(t) {
		case reviewNeedsUser:
			base.Kind, base.WaitingOn, base.Since = "needs_user", "owner", v.UpdatedAt
			if len(v.Reviews) > 0 {
				r := v.Reviews[len(v.Reviews)-1]
				base.Reason = clip(oneLine(r.Reason), 120)
				if base.Reason == "" {
					base.Reason = clip(oneLine(r.Note), 120)
				}
			}
			return base, true
		case reviewPending:
			base.Kind, base.WaitingOn, base.Since = "review", "supervisor", taskapp.ReviewSince(v.PendingSince, v.UpdatedAt)
			return base, true
		case reviewParked:
			if p := v.parking(); p != nil {
				base.Kind, base.WaitingOn, base.Since, base.Until, base.Reason = "parked", p.WaitingOn, p.At, p.Until, clip(oneLine(p.Reason), 120)
				if parkDueExhausted(p, now) {
					base.Kind, base.WaitingOn, base.Until = "park_follow_up", "supervisor", time.Time{}
					key := "assistant-briefing.park_reminder_unconfirmed"
					if !p.DueDeliveredAt.IsZero() {
						key = "assistant-briefing.park_reminder_delivered"
					}
					base.Reason = i18n.T(s.botLang(ctx), key) + " " + base.Reason
				}
				return base, true
			}
		}
	}
	if card != nil {
		w := briefCardWait(*card, s.botLang(ctx))
		if w.Kind != "private" {
			w.TodoID, w.Title = base.TodoID, base.Title
		}
		return w, true
	}
	if queue != nil {
		until := queue.NextAt
		if queue.Key == workspaceQueueKey {
			until = time.Time{}
		}
		base.Kind, base.WaitingOn, base.Since, base.Until, base.Reason = "capacity", "capacity", queue.QueuedAt, until, clip(oneLine(queue.Reason), 120)
		return base, true
	}
	var latest proto.Session
	var moved time.Time
	for _, c := range agents {
		at := c.UpdatedAt
		if c.ActivityAt != nil && c.ActivityAt.After(at) {
			at = *c.ActivityAt
		}
		if at.After(moved) {
			latest, moved = c, at
		}
	}
	if len(t.Agents) > 0 {
		oa, known := s.orphanAgents(ctx, t, now, reachable, orphanCache)
		if !known && len(agents) == 0 {
			base.Kind, base.WaitingOn, base.Since = "status_unknown", "technical", now
			return base, true
		}
		if known {
			if o, orphan := taskOrphan(t, oa, now); orphan {
				since := now
				if old, ok := s.orphans.Snapshot(t.ID); ok && !old.Since().IsZero() {
					since = old.Since()
				} else if at := s.orphans.SeenAt(t.ID); !at.IsZero() {
					since = at
				}
				// On first discovery a closed session already has a last activity time.
				if o.Reason() != orphanOffline && since.Equal(now) && !moved.IsZero() && moved.Before(since) {
					since = moved
				}
				if o.Reason() != orphanOffline || now.Sub(since) >= waits.OrphanAfter() {
					base.Kind, base.WaitingOn, base.Since, base.Reason = "orphaned", "technical", since, o.Reason()
					return base, true
				}
			}
		}
	}
	if brief, ok := s.tbriefs.OfTodo(s, t.ID); ok && s.briefTip(brief.ID) == t.ID && !brief.DueAt.IsZero() && !now.Before(brief.DueAt) {
		base.Kind, base.WaitingOn, base.Since = "overdue", "supervisor", brief.DueAt
		return base, true
	}
	expect := 0
	if v != nil {
		expect = v.ExpectMinutes
	}
	// The task is as live as its most recently active agent. An old stopped session must not make a task with another
	// active agent look stalled; the threshold (working vs. silent) comes from that latest session's state.
	if !moved.IsZero() {
		after := waits.SilentAfter(expect)
		if latest.State == proto.StateWorking {
			after = waits.StalledAfter(expect)
		}
		if now.Sub(moved) >= after {
			base.Kind, base.WaitingOn, base.Since = "stalled", "technical", moved
			base.Reason = clip(oneLine(latest.Activity), 120)
			return base, true
		}
	}
	// Every agent was released or dismissed: this was dispatched, but nobody reopened it. The ordinary orphan pass
	// sees no active agent, so keep the historical stop visible instead of counting it as active work.
	if len(agents) == 0 && len(t.Agents) > 0 {
		var stoppedAt time.Time
		for _, a := range t.Agents {
			at := a.LinkedAt
			if a.ReleasedAt != nil {
				at = *a.ReleasedAt
			} else if a.DismissedAt != nil {
				at = *a.DismissedAt
			}
			if at.After(stoppedAt) {
				stoppedAt = at
			}
		}
		if !stoppedAt.IsZero() && now.Sub(stoppedAt) >= waits.SilentAfter(expect) {
			base.Kind, base.WaitingOn, base.Since, base.Reason = "stalled", "technical", stoppedAt, orphanClosed
			return base, true
		}
	}
	return prompts.BriefWait{}, false
}

func briefCardWait(ix proto.Interaction, l i18n.Lang) prompts.BriefWait {
	w := prompts.BriefWait{InteractionID: ix.ID, Since: ix.CreatedAt, WaitingOn: "owner"}
	if ix.Private {
		w.Kind = "private"
		w.Title = i18n.T(l, "assistant-briefing.private_card")
		return w
	}
	w.Kind = "question"
	if ix.Kind == proto.IxPermission {
		w.Kind = "permission"
	}
	w.Title = clip(oneLine(ix.TaskTitle), 80)
	if w.Title == "" {
		w.Title = i18n.T(l, "assistant-feishu_cards.board_from_persona")
	}
	w.Reason = boardSummary(l, ix)
	return w
}

func briefWaitLine(l i18n.Lang, w prompts.BriefWait, now time.Time, loc *time.Location) string {
	return briefingadapt.WaitLine(l, w, boardWait(l, boardWaited(now, w.Since)), loc)
}

// briefDisabledRoutines includes disabled Facts/Report routines (the daily reports) and interval/cron patrols. Legacy
// disabled tasks have no DisabledAt: their line says so, never substituting LastRun. Ordinary one-off follow-ups and
// unrelated daily reminders stay out.
func (s *Service) briefDisabledRoutines(ctx context.Context, now time.Time, l i18n.Lang, names map[string]string) []prompts.BriefDisabledRoutine {
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return nil
	}
	defer sc.Mu.Unlock()
	cfg := s.settings(ctx)
	web := s.webBase(ctx)
	var out []prompts.BriefDisabledRoutine
	for _, t := range sc.Tasks {
		if t.Enabled || t.Repeat == schedule.RepeatOnce {
			continue
		}
		kind := ""
		switch {
		case t.Facts || t.Report:
			kind = "report"
		case t.Repeat == schedule.RepeatInterval || t.Repeat == schedule.RepeatCron:
			kind = "patrol"
		default:
			continue
		}
		direction := cmp.Or(t.SessionID, cfg.Main)
		name := cmp.Or(names[direction], direction)
		r := prompts.BriefDisabledRoutine{ID: t.ID, Title: t.LabelIn(l), Direction: name, Kind: kind,
			Link: sessionLink(web, t.RunMachineID, t.RunSessionID, true)}
		if !t.DisabledAt.IsZero() {
			at := t.DisabledAt
			r.DisabledAt = &at
		}
		out = append(out, r)
	}
	briefingadapt.FormatDisabledRoutines(l, out, func(at time.Time) string { return boardWait(l, boardWaited(now, at)) })
	return out
}
