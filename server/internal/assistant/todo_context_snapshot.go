package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/todohandoff"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	todoHandoffTranscriptLimit   = 200
	todoHandoffTranscriptTimeout = 10 * time.Second
	todoHandoffDiffTimeout       = 15 * time.Second
)

type todoHandoffBuildInput struct {
	todo           Todo
	source         todoPredecessorInfo
	brief          *briefs.TaskBrief
	targetMachine  string
	targetLauncher string
	targetAgent    string
	targetModel    string
	targetTier     string
	targetCwd      string
	prompt         string
	context        string
	continuesWhy   string
	operationID    string
	supersedesID   assistantwire.TodoHandoffID
	rerun          bool
	refresh        bool
}

// buildTodoContextHandoff reads a point-in-time snapshot. Transcript and workspace reads
// enrich the brief and decisions when available, and record gaps otherwise.
func (s *Service) buildTodoContextHandoff(ctx context.Context, in todoHandoffBuildInput) TodoContextHandoff {
	now := time.Now().UTC()
	compact := s.collaborationRolesEnabled(ctx)
	h := TodoContextHandoff{
		ID:             assistantwire.TodoHandoffID("handoff_" + randomHex(8)),
		OperationID:    assistantwire.TodoHandoffOperationID(in.operationID),
		TodoID:         wireids.TodoID(in.todo.ID),
		SourceMachine:  wireids.MachineID(in.source.agent.MachineID),
		SourceSession:  wireids.SessionID(in.source.agent.SessionID),
		SourceLauncher: in.source.launcher(),
		SourceAgent:    in.source.agentKind(),
		TargetMachine:  wireids.MachineID(in.targetMachine),
		TargetLauncher: in.targetLauncher,
		TargetAgent:    in.targetAgent,
		BriefRevision:  in.brief.HandoffRevision(),
		Strategy:       handoffStrategyFreshFull,
		Generator:      handoffGeneratorDeterministicV1,
		SupersedesID:   in.supersedesID,
		DeliveryStatus: handoffDeliveryPending,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if compact {
		h.Generator = handoffGeneratorDeterministicV2
		h.TodoHandoffMetadata = assistantwire.TodoHandoffMetadata{SourceModel: in.source.model(), SourceTier: in.source.tier, TargetModel: in.targetModel, TargetTier: in.targetTier}
	}
	if in.rerun {
		h.Strategy, h.Summary = handoffStrategyOriginalRerun, in.prompt
		h.SourceRanges, h.MissingSources = []HandoffSourceRange{}, []HandoffGap{}
		return h
	}
	if in.refresh {
		h.Strategy = handoffStrategySameProfileRefresh
	}
	data := todohandoff.NewPrompt(h, in.todo.Title, in.source.session.TurnError)
	data.ContinuationReason = clip(oneLine(in.continuesWhy), 300)
	goal := in.todo.Title
	if brief := in.brief; brief != nil {
		goal = brief.Goal
		data.OutOfBounds, data.BoundaryConstraints = brief.OutOfBounds, brief.BoundaryConstraints.SummaryLines()
		if !in.refresh {
			// A same-profile refresh keeps the same to-do and brief, and the target task prompt already carries
			// the current criteria, so repeating them here would duplicate the contract. Bounds are not in that
			// prompt, so they stay in the handoff.
			data.Criteria = brief.Criteria
		}
		if brief.Request != nil {
			data.Request = strings.TrimSpace(brief.Request.Text)
		}
	} else {
		h.MissingSources = append(h.MissingSources, HandoffGap{Source: "brief", Reason: "no task brief is recorded for this to-do"})
	}
	data.Goal = clip(oneLine(goal), 300)
	data.Decisions = s.readHandoffDecisions(ctx, &h)
	transcriptTruncated, seqs := s.enrichHandoffTranscript(ctx, &h, &data)
	turns := data.RecentTurns
	initialPrompt, initialSource, remainingTurns, preserveOpening := todohandoff.ResolveInitialPrompt(
		in.todo.Notes, h.TodoID.String(), h.SourceMachine.String(), h.SourceSession.String(), turns, transcriptTruncated,
	)
	initialSeq := 0
	if len(turns) > len(remainingTurns) {
		initialSeq = turns[0].Seq
	}
	if compact && initialPrompt == "" && transcriptTruncated && len(h.SourceRanges) > 0 {
		initialPrompt, initialSeq = s.handoffOpeningPrompt(ctx, h.SourceRanges[0])
		if initialPrompt != "" {
			initialSource = todohandoff.TranscriptSourceHint(h.SourceMachine.String(), h.SourceSession.String())
		}
	}
	data.InitialPrompt = initialPrompt
	data.RecentTurns = remainingTurns
	s.enrichHandoffWorkspace(ctx, &h, &data, cmp.Or(in.targetMachine, h.SourceMachine.String()), cmp.Or(in.targetCwd, in.source.cwd()))
	options := todohandoff.LegacySnapshotOptions()
	if compact {
		options = todohandoff.NewSnapshotOptions(s.handoffTargetTokenCap(ctx, cmp.Or(in.targetMachine, h.SourceMachine.String()), in.targetLauncher, in.targetModel), in.prompt, in.context, seqs, initialSeq)
	}
	return todohandoff.RenderRecord(h, data, initialSource, preserveOpening, options)
}

func (s *Service) handoffTargetTokenCap(ctx context.Context, machine, launcher, model string) int {
	managed, _ := s.models().ManagedOn(ctx, machine, launcher)
	model = cmp.Or(model, managed.Model)
	row, _ := models.CatalogModel(model)
	return gates.EffectiveModelWindow(row.ContextWindow, managed.MaxContext, managed.CompactWindow, len(managed.Models),
		func(i int) (string, int) { return managed.Models[i].ID, managed.Models[i].ContextWindow }, model)
}

func (s *Service) readHandoffDecisions(ctx context.Context, h *TodoContextHandoff) []prompts.TodoContextDecision {
	st := s.todoDB()
	if st == nil {
		return nil
	}
	var rows []db.TodoDecisionRow
	for _, id := range s.tbriefs.ContinuationTodos(h.TodoID.String()) {
		part, err := st.ListTodoDecisions(ctx, id, false)
		if err != nil {
			h.MissingSources = append(h.MissingSources, HandoffGap{
				Source: "decisions", Reason: fmt.Sprintf("could not read decisions for %s: %s", id, clip(oneLine(err.Error()), 120)),
			})
			continue
		}
		rows = append(rows, part...)
	}
	return todohandoff.DecisionSummary(rows)
}

func (s *Service) enrichHandoffTranscript(ctx context.Context, h *TodoContextHandoff, data *prompts.TodoContextHandoff) (bool, []int) {
	if h.SourceMachine == "" || h.SourceSession == "" {
		h.MissingSources = append(h.MissingSources, HandoffGap{Source: "transcript", Reason: "no predecessor session was linked to this to-do"})
		return true, nil
	}
	read, cancel := context.WithTimeout(ctx, todoHandoffTranscriptTimeout)
	defer cancel()
	var page struct {
		Items   []proto.Item `json:"items"`
		HasMore bool         `json:"has_more"`
		History string       `json:"history"`
	}
	err := s.call(read, h.SourceMachine.String(), DeviceSessionItems, map[string]any{
		"session_id": h.SourceSession.String(), "limit": todoHandoffTranscriptLimit, "lazy_images": true,
	}, &page)
	return todohandoff.AddTranscript(h, data, page.Items, page.HasMore, page.History, err)
}

// Read the opening turn separately when the recent page starts late and no task notes survived.
func (s *Service) handoffOpeningPrompt(ctx context.Context, source HandoffSourceRange) (string, int) {
	if source.FromSeq < 2 {
		return "", 0
	}
	read, cancel := context.WithTimeout(ctx, todoHandoffTranscriptTimeout)
	defer cancel()
	var first struct {
		Items   []proto.Item `json:"items"`
		History string       `json:"history"`
	}
	if err := s.call(read, source.MachineID.String(), DeviceSessionItems, map[string]any{
		"session_id": source.SessionID.String(), "from_seq": 1, "through_seq": min(source.FromSeq-1, 40), "lazy_images": true,
	}, &first); err != nil || source.History != "" && first.History != source.History {
		return "", 0
	}
	return todohandoff.OpeningPrompt(first.Items, source.FromSeq)
}

func (s *Service) enrichHandoffWorkspace(ctx context.Context, h *TodoContextHandoff, data *prompts.TodoContextHandoff, machine, cwd string) {
	if machine == "" || cwd == "" {
		h.MissingSources = append(h.MissingSources, HandoffGap{Source: "git_diff", Reason: "no workspace directory is recorded for this to-do"})
		return
	}
	read, cancel := context.WithTimeout(ctx, todoHandoffDiffTimeout)
	defer cancel()
	var rev proto.GitReview
	if err := s.call(read, machine, "git.review", proto.GitReviewRequest{Cwd: cwd, Scope: proto.ReviewUncommitted}, &rev); err != nil {
		h.MissingSources = append(h.MissingSources, HandoffGap{
			Source: "git_diff", Reason: fmt.Sprintf("could not read workspace diff at %s on %s: %s", cwd, machine, clip(oneLine(err.Error()), 120)),
		})
		return
	}
	todohandoff.AddWorkspace(h, data, rev)
}

func (s *Service) todoRerunPrompt(ctx context.Context, todo Todo) (string, error) {
	if todo.PlanID != "" {
		plan, err := s.loadPlan(ctx, todo.PlanID)
		if err != nil && !errors.Is(err, errPlanNotFound) {
			return "", err
		}
		if plan != nil && plan.State == planStarted {
			if original := gates.UniqueOriginalPlanPrompt(len(plan.Tasks), func(i int) (string, string, string, string, string) {
				t := plan.Tasks[i]
				return t.Continues, t.ReuseTodo, t.TodoID, t.ReservedTodoID, t.Prompt
			}, todo.ID); original != "" {
				return original, nil
			}
		}
	}
	return s.archivedTodoRerunPrompt(ctx, todo), nil
}

// A linked session can predate its to-do or have been reused. Its first input qualifies only when
// task-scoped words independently match the exact, complete opening. Never substitute a later turn.
func (s *Service) archivedTodoRerunPrompt(ctx context.Context, todo Todo) string {
	idx, ok := gates.PickUniqueFirstAgent(len(todo.Agents), func(i int) (string, string, string, time.Time) {
		a := todo.Agents[i]
		return a.MachineID, a.SessionID, a.StartError, a.LinkedAt
	})
	if !ok {
		return ""
	}
	first := todo.Agents[idx]
	read, cancel := context.WithTimeout(ctx, todoHandoffTranscriptTimeout)
	defer cancel()
	var opening historyPage
	if err := s.PhysicalHistoryCall(read, first.MachineID, DeviceSessionItems, map[string]any{
		"session_id": first.SessionID, "from_seq": 1, "through_seq": 2, "lazy_images": true,
	}, &opening); err != nil {
		return ""
	}
	original := todohandoff.CompleteOriginalInput(opening.Items, intValue(opening.ClearFloorSeq))
	if brief, ok := s.tbriefs.OfTodo(s, todo.ID); ok && brief.StartedBy == briefs.ByOwner && brief.Request != nil {
		r := brief.Request
		return gates.MatchArchivedRerunPrompt(original, todo.Notes, true, r.Truncated, r.Part, r.MessageID, r.Conversation, r.Text)
	}
	return gates.MatchArchivedRerunPrompt(original, todo.Notes, false, false, false, "", "", "")
}
