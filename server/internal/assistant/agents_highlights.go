package assistant

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/agenthighlights/agenthighlightsadapt"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/clock"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/proto"
)

const highlightsUrgentDueWindow = 24 * time.Hour

func (s *Service) agentsHighlightsRoutes() {
	s.handle("GET /api/v1/agents/highlights", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, s.agentsHighlightsAt(r.Context(), time.Now().UTC(), clock.System{}.Now()))
	})
}

type highlightsTodoInfo struct {
	title       string
	urgent      bool
	directionID string
}

func (s *Service) agentsHighlightsAt(ctx context.Context, nowTime time.Time, now instant.Now) assistantwire.AgentsHighlights {
	display, err := s.agentPrefs().ReadDisplay(ctx)
	showBotmux := err != nil || display.ShowBotmux

	pins := s.agentPrefs().LoadPins()
	pinSessions := make(map[string]bool, len(pins.Sessions))
	for _, k := range pins.Sessions {
		pinSessions[k] = true
	}
	pinSpaces := make(map[string]bool, len(pins.Spaces))
	for _, k := range pins.Spaces {
		pinSpaces[k] = true
	}

	engagements := s.engagementSnapshot(ctx)
	cfg := s.settings(ctx)
	currentDir := func(id string) bool {
		return id != "" && id != cfg.Main && slices.Contains(cfg.Leaders, id)
	}
	titles, _ := s.titles.Snapshot()
	dirNames := s.directionNames(ctx, cfg, titles, false)
	sessionDirs := s.highlightsDirectionSessions(ctx, cfg, currentDir)
	todosByID, activeTodoBySession := s.highlightsTodoIndex(ctx, nowTime)
	supervisedRefs := map[[2]string]bool{} // todoReport's rule: a task the assistant handed out, open or done within quietKeep
	if rep := s.todoReport(ctx); rep != nil {
		for _, l := range slices.Concat(rep.Links, rep.Completed) {
			supervisedRefs[[2]string{l.MachineID, l.SessionID}] = l.Supervised
		}
	}

	cards, _ := s.visiblePendingCards()
	reviewers := s.reviewerSessions()
	reviewWorktrees := map[[2]string]bool{}
	for _, e := range mustSessionReviews(s) {
		if e.MachineID != "" && e.Worktree != "" {
			reviewWorktrees[[2]string{e.MachineID, e.Worktree}] = true
		}
	}

	var views fleetcountadapt.Views
	var records []agenthighlightsadapt.Record
	var originErr error // retry a failed origin-book load on the next request

	for _, m := range s.listFleetMachines(false) { // fleet machine IDs are already canonical
		mark := s.archiveMark()
		shown, _, _ := s.decoratedApart(m.ID, mark)
		roundForks := s.hiddenBackgroundRoundForks(ctx, m.ID, shown)

		visible := make([]proto.Session, 0, len(shown))
		for _, sess := range shown {
			if s.sessionHiddenByHubDeletion(m.ID, sess) {
				continue
			}
			if reviewers[[2]string{m.ID, sess.SessionID}] || roundForks[[2]string{m.ID, sess.SessionID}] {
				continue
			}
			if reviewWorktrees[[2]string{m.ID, cmp.Or(sess.WorkspaceCwd, sess.Cwd)}] {
				continue
			}
			if sess.MachineID == "" {
				sess.MachineID = m.ID
			}
			if sess.Manager == "" && s.id != "" {
				sess.Manager = s.id
			}
			visible = append(visible, sess)
		}

		views.Attach(visible, func(sess *proto.Session) bool {
			return s.mutedAs(m.ID, sess.SessionID, sess.SpaceName)
		}, cards)

		for _, sess := range visible {
			key := [2]string{m.ID, sess.SessionID}
			var external bool
			if originErr == nil {
				_, _, external, originErr = s.externalAgentOriginOf(ctx, m.ID, sess.SessionID)
			}
			eng := engagements[key]
			pinKey := m.ID + "/" + sess.SessionID

			var todoOpen, todoUrgent bool
			var todoTitle, dirID string
			if tid := todoIDForSession(&sess, activeTodoBySession[key]); tid != "" {
				if info, ok := todosByID[tid]; ok {
					todoOpen, todoUrgent, todoTitle = true, info.urgent, info.title
					if currentDir(info.directionID) {
						dirID = info.directionID
					}
				}
			}
			if filed := sessionDirs[key]; filed != "" {
				dirID = filed
			}
			records = append(records, agenthighlightsadapt.Record{
				Session:           sess,
				SeenAt:            eng.SeenAt,
				LastOpenedAt:      eng.LastOpenedAt,
				LastUserMsgAt:     eng.LastUserMsgAt,
				OpenEMA:           eng.OpenEMA,
				Muted:             s.mutedAs(m.ID, sess.SessionID, sess.SpaceName),
				PinSession:        pinSessions[pinKey],
				PinSpace:          sess.SpaceName != "" && pinSpaces[m.ID+"/"+sess.SpaceName],
				Folded:            sess.FoldedUnder() != "" || sess.IsSubagent || sess.IsCodexSubagent(),
				HiddenByDirectory: sess.HiddenByDirectory() || s.hiddenByDirectory(m.ID, sess),
				ShowBotmux:        showBotmux,
				TodoOpen:          todoOpen,
				TodoUrgent:        todoUrgent,
				TodoTitle:         todoTitle,
				DirectionMember:   dirID != "",
				DirectionTitle:    strings.TrimSpace(dirNames[dirID]),
				Supervised:        supervisedRefs[key],
				External:          external,
			})
		}
	}

	return agenthighlightsadapt.Project(records, now)
}

func (s *Service) highlightsTodoIndex(ctx context.Context, now time.Time) (map[string]highlightsTodoInfo, map[[2]string]string) {
	_, _ = s.loadTodoInventory(ctx)
	t := &s.todos
	t.mu.RLock()
	defer t.mu.RUnlock()
	byID := make(map[string]highlightsTodoInfo, len(t.todos))
	for id, td := range t.todos {
		if td == nil || td.DoneAt != nil || td.Quiet {
			continue
		}
		byID[id] = highlightsTodoInfo{
			title:       strings.TrimSpace(td.Title),
			urgent:      todoIsUrgent(td, now),
			directionID: strings.TrimSpace(td.DirectionID),
		}
	}
	bySession := make(map[[2]string]string, len(t.activeBySession))
	for k, id := range t.activeBySession {
		if _, ok := byID[id]; ok {
			bySession[k] = id
		}
	}
	return byID, bySession
}

func todoIDForSession(sess *proto.Session, activeID string) string {
	if sess.Todo != nil && sess.Todo.ID != "" {
		return sess.Todo.ID
	}
	return activeID
}

func todoIsUrgent(td *Todo, now time.Time) bool {
	if strings.EqualFold(td.Priority, "high") || strings.EqualFold(td.Priority, "urgent") {
		return true
	}
	if td.DueAt != nil && !td.DueAt.IsZero() && !td.DueAt.After(now.Add(highlightsUrgentDueWindow)) {
		return true
	}
	if td.DueDate != "" {
		if day, err := time.Parse("2006-01-02", td.DueDate); err == nil {
			endOfDay := day.Add(24*time.Hour - time.Second)
			if !endOfDay.After(now.Add(highlightsUrgentDueWindow)) {
				return true
			}
		}
	}
	return false
}

func (s *Service) highlightsDirectionSessions(ctx context.Context, cfg Settings, currentDir func(string) bool) map[[2]string]string {
	out := map[[2]string]string{}
	if !slices.ContainsFunc(cfg.Leaders, currentDir) {
		return out
	}
	if records, err := s.directionSessionRecords(ctx); err == nil {
		for k, e := range s.directionEntries(records) {
			if e.live() && currentDir(e.Direction) {
				out[k] = e.Direction
			}
		}
	}
	records, _ := s.directions().All(ctx)
	for id, d := range records {
		if d.EndedAt == nil && d.Outside != nil && currentDir(id) && d.Outside.MachineID != "" && d.Outside.SessionID != "" {
			out[[2]string{d.Outside.MachineID, d.Outside.SessionID}] = id
		}
	}
	return out
}
