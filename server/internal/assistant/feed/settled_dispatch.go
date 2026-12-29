package feed

import (
	"bytes"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

// LiveTimelineEntries projects one feed item the manager is about to push live with the same settled-dispatch rules
// a feed read uses, so history pulls and realtime pushes always agree on class, eligibility and lock reason.
func LiveTimelineEntries[P any](item assistantwire.FeedItem, plans map[string]P, todoCards []assistantwire.TaskCard) []timelinewire.TimelineEntryMeta {
	return TimelineEntries([]assistantwire.FeedItem{item}, plans, todoCards)
}

// timelinePlanTaskBlocked adds every source fact that keeps one plan task out of a background group: a deferred
// permission, a start failure, a queue wait, a start remedy, an unfinished or failed placement, or an owner-facing
// dispatch (the owner asked for, started or is owed the result of this task, or it carries owner provenance).
func timelinePlanTaskBlocked(task timelinePlanTaskEvidence, facts *timelinewire.SafetyFacts) bool {
	if task.PermissionDeferred {
		facts.Pending = true
	}
	if task.Error != "" || task.ErrorCode != "" {
		facts.FailureOrAlert = true
	}
	if timelineRawPresent(task.Queue) || timelineRawPresent(task.Start) {
		facts.Pending = true
	}
	if p := task.Placement; p != nil {
		switch {
		case p.Status == "failed" || p.Error != "":
			facts.FailureOrAlert = true
		case p.Status == "chosen" || p.SessionID != "":
		default:
			facts.Pending = true
		}
	}
	if task.UserRequested || task.OwnerRequestedVerified || task.OwnerDelivery || task.OwnerStarted ||
		task.OwnerStep != "" || task.Audience == "human" || task.OwnerReferenced || timelineRawPresent(task.OwnerReference) {
		facts.OwnerContent = true
	}
	return facts.Blocked()
}

// timelineRawPresent reports whether an optional JSON member carries a value: absent, null and the empty string do not.
func timelineRawPresent(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte(`""`))
}
