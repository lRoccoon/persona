package logicalhistory

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func hasExplicitModel(row proto.Session) bool {
	if row.RequestedModel != nil && strings.TrimSpace(*row.RequestedModel) != "" {
		return true
	}
	return row.ModelPick != nil && strings.TrimSpace(row.ModelPick.Model) != ""
}

// HandoffExecution is the launcher and model a logical conversation's previous segment ran, for the next segment's
// handoff. It skips temporary supervision turns so handoff metadata never inherits a supervision override model.
func HandoffExecution(row proto.Session, c *db.LogicalConversation, items []proto.Item) (string, string) {
	prev := models.ExecutionNow(c.MachineID, row, c)
	fromSegment := c != nil && (c.Epoch > 1 || row.LogicalPlaceholder || row.Launcher == "" && row.Agent == "")
	if segmentrotate.LastTurnWasSupervision(items) {
		last := segmentrotate.LastAssistantModel(items)
		if !fromSegment && !hasExplicitModel(row) {
			return strings.TrimSpace(prev.Launcher), last
		}
		return strings.TrimSpace(prev.Launcher), cmp.Or(strings.TrimSpace(prev.Model), last)
	}
	return strings.TrimSpace(prev.Launcher), cmp.Or(strings.TrimSpace(prev.Model), segmentrotate.LastAssistantModel(items), strings.TrimSpace(row.Model))
}

// EarlyHandoffTailLimit returns the tail item count logicalSwitchHandoff must read before an early return.
// Unpinned epoch-1 sessions (including default-following sessions with RequestedModel == &"") that report
// a non-empty row.Model read ProbeItemsLimit items so HandoffExecution can skip a trailing supervision turn
// even on persisted/runtime summary or reference-carry fast paths.
func EarlyHandoffTailLimit(row proto.Session, c *db.LogicalConversation) int {
	fromSegment := c != nil && (c.Epoch > 1 || row.LogicalPlaceholder || row.Launcher == "" && row.Agent == "")
	if !fromSegment && !hasExplicitModel(row) && strings.TrimSpace(row.Model) != "" {
		return segmentrotate.ProbeItemsLimit
	}
	if segmentrotate.NeedsTrailingToolHandoff(row) {
		return 40
	}
	return 0
}

// HandoffReference uses the physical session as a fallback on older or unreachable nodes.
func HandoffReference(seg logwire.Segment, target, native, path string) prompts.EngineHandoffTranscript {
	engine := proto.AssistantEngineKind(seg.Engine)
	native = cmp.Or(native, seg.SessionID)
	if engine == "agy" {
		native = strings.TrimPrefix(native, "agy-")
	}
	if seg.MachineID == "" || seg.MachineID != target {
		path = ""
	}
	return segmentrotate.BoundReference(prompts.EngineHandoffTranscript{Engine: engine, Session: native, Path: path})
}

// OlderReferences complements the active source's reference, newest first. All optional
// lookups share a short deadline. A cross-machine switch carries identifiers only.
func (s *Component) OlderReferences(ctx context.Context, c *db.LogicalConversation, active logwire.Segment, target string) []prompts.EngineHandoffTranscript {
	segs := HistorySegments(c, false)
	var refs []prompts.EngineHandoffTranscript
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	for i := len(segs) - 1; i >= 0 && len(refs) < prompts.SegmentHistoryLimit-1; i-- {
		seg := segs[i]
		if seg.Ordinal >= active.Ordinal {
			continue
		}
		var source prompts.EngineHandoffTranscript
		if active.MachineID == target && ctx.Err() == nil {
			if err := s.ReadHandoffSource(ctx, seg, target, true, &source); err != nil {
				source = prompts.EngineHandoffTranscript{}
			}
		}
		refs = append(refs, HandoffReference(seg, target, source.Session, source.Path))
	}
	return refs
}
