package assistantwire

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTaskLinkLifecycleEnumValidation(t *testing.T) {
	for _, valid := range []TaskLinkState{TaskLinkStateSuggested, TaskLinkStateConfirmed} {
		if !valid.Valid() {
			t.Fatalf("TaskLinkState(%q).Valid() = false, want true", valid)
		}
	}
	for _, invalid := range []TaskLinkState{"", "rejected", "CONFIRMED", "unknown"} {
		if invalid.Valid() {
			t.Fatalf("TaskLinkState(%q).Valid() = true, want false", invalid)
		}
	}

	for _, valid := range []TaskLinkSourceKind{
		TaskLinkSourceManual, TaskLinkSourceURL, TaskLinkSourceJudge,
		TaskLinkSourceForward, TaskLinkSourceHandoff, TaskLinkSourcePlan, TaskLinkSourceBinding,
	} {
		if !valid.Valid() {
			t.Fatalf("TaskLinkSourceKind(%q).Valid() = false, want true", valid)
		}
	}
	for _, invalid := range []TaskLinkSourceKind{"", "MANUAL", "backlink", "agent"} {
		if invalid.Valid() {
			t.Fatalf("TaskLinkSourceKind(%q).Valid() = true, want false", invalid)
		}
	}

	for _, valid := range []TaskLinkConfidence{TaskLinkConfidenceHigh, TaskLinkConfidenceMedium, TaskLinkConfidenceLow} {
		if !valid.Valid() {
			t.Fatalf("TaskLinkConfidence(%q).Valid() = false, want true", valid)
		}
	}
	for _, invalid := range []TaskLinkConfidence{"", "HIGH", "certain", "none"} {
		if invalid.Valid() {
			t.Fatalf("TaskLinkConfidence(%q).Valid() = true, want false", invalid)
		}
	}

	for _, valid := range []TwinTaskLinkAction{TwinTaskLinkConfirm, TwinTaskLinkReject, TwinTaskLinkRebind} {
		if !valid.Valid() {
			t.Fatalf("TwinTaskLinkAction(%q).Valid() = false, want true", valid)
		}
	}
	for _, invalid := range []TwinTaskLinkAction{"", "unlink", "delete", "CONFIRM"} {
		if invalid.Valid() {
			t.Fatalf("TwinTaskLinkAction(%q).Valid() = true, want false", invalid)
		}
	}

	for _, valid := range []InboxFollowTargetKind{FollowTargetCounterparty, FollowTargetTask, FollowTargetExternalEntity} {
		if !valid.Valid() {
			t.Fatalf("InboxFollowTargetKind(%q).Valid() = false, want true", valid)
		}
	}
	for _, invalid := range []InboxFollowTargetKind{"", "TASK", "person", "external"} {
		if invalid.Valid() {
			t.Fatalf("InboxFollowTargetKind(%q).Valid() = true, want false", invalid)
		}
	}

	for _, valid := range []InboxFollowExternalRef{"github:org/repo#42", "linear:ENG-123", "pr:99"} {
		if !valid.Valid() {
			t.Fatalf("InboxFollowExternalRef(%q).Valid() = false, want true", valid)
		}
	}
	for _, invalid := range []InboxFollowExternalRef{"", " ", " lead", "trail ", "bad\nline", "bad\x00null", "bad\u2028sep", InboxFollowExternalRef(strings.Repeat("a", 257))} {
		if invalid.Valid() {
			t.Fatalf("InboxFollowExternalRef(%q).Valid() = true, want false", invalid)
		}
	}

	for _, valid := range []TaskProgressState{
		TaskProgressWorking, TaskProgressWaitingOnYou, TaskProgressDoneForReview, TaskProgressStuck,
	} {
		if !valid.Valid() {
			t.Fatalf("TaskProgressState(%q).Valid() = false, want true", valid)
		}
	}
	for _, invalid := range []TaskProgressState{"", "done", "WORKING", "blocked", "unknown"} {
		if invalid.Valid() {
			t.Fatalf("TaskProgressState(%q).Valid() = true, want false", invalid)
		}
	}

	for _, valid := range []ExternalEntityState{
		ExternalEntityOpen, ExternalEntityMerged, ExternalEntityClosed,
		ExternalEntityResolved, ExternalEntityApproved, ExternalEntityCompleted,
	} {
		if !valid.Valid() {
			t.Fatalf("ExternalEntityState(%q).Valid() = false, want true", valid)
		}
		wantTerminal := valid != ExternalEntityOpen
		if valid.IsTerminal() != wantTerminal {
			t.Fatalf("ExternalEntityState(%q).IsTerminal() = %v, want %v", valid, valid.IsTerminal(), wantTerminal)
		}
	}
	for _, invalid := range []ExternalEntityState{"", "MERGED", "draft", "cancelled", "unknown"} {
		if invalid.Valid() {
			t.Fatalf("ExternalEntityState(%q).Valid() = true, want false", invalid)
		}
		if invalid.IsTerminal() {
			t.Fatalf("ExternalEntityState(%q).IsTerminal() = true, want false", invalid)
		}
	}
}

func TestInboxLinkedTaskWireBackwardCompatAndOmitEmpty(t *testing.T) {
	// Zero governance fields are omitted so N-1 payloads stay compact.
	minimal := InboxLinkedTask{
		ID:    "todo_1",
		Title: "Ship release",
		Phase: CoreTaskPhaseIdle,
		Via:   InboxTaskViaLink,
	}
	rawMinimal, err := json.Marshal(minimal)
	if err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{
		`"binding_id"`, `"following"`, `"link_id"`, `"link_state"`, `"source_kind"`, `"confidence"`,
		`"progress_state"`, `"progress_summary"`, `"progress_on"`, `"progress_at"`,
		`"leader_name"`, `"leader_machine_id"`, `"leader_session_id"`, `"status_line"`,
	} {
		if strings.Contains(string(rawMinimal), omitted) {
			t.Fatalf("minimal InboxLinkedTask unexpectedly emitted %s: %s", omitted, rawMinimal)
		}
	}

	// Legacy N-1 JSON without the new fields decodes cleanly.
	legacyJSON := `{"id":"todo_1","title":"Ship release","phase":"idle","via":"entity","binding_id":"bind_1","following":true}`
	var fromLegacy InboxLinkedTask
	if err := json.Unmarshal([]byte(legacyJSON), &fromLegacy); err != nil {
		t.Fatal(err)
	}
	if fromLegacy.ID != "todo_1" || fromLegacy.Via != InboxTaskViaEntity || fromLegacy.BindingID != "bind_1" || !fromLegacy.Following ||
		fromLegacy.LinkID != "" || fromLegacy.LinkState != "" || fromLegacy.SourceKind != "" || fromLegacy.Confidence != "" ||
		fromLegacy.ProgressState != "" || fromLegacy.ProgressSummary != "" || fromLegacy.ProgressOn != "" || !fromLegacy.ProgressAt.IsZero() ||
		fromLegacy.LeaderName != "" || fromLegacy.LeaderMachineID != "" || fromLegacy.LeaderSessionID != "" || fromLegacy.StatusLine != "" {
		t.Fatalf("unexpected decode of legacy payload: %+v", fromLegacy)
	}

	// Full governed payload preserves all legacy fields and adds progress + leader + status_line fields.
	progressAt := time.Date(2026, 12, 7, 1, 15, 0, 0, time.UTC)
	full := InboxLinkedTask{
		ID:              "todo_2",
		Title:           "Investigate incident",
		Phase:           CoreTaskPhaseWorking,
		Via:             InboxTaskViaLink,
		LinkID:          "link_abc",
		LinkState:       TaskLinkStateSuggested,
		SourceKind:      TaskLinkSourceJudge,
		Confidence:      TaskLinkConfidenceHigh,
		ProgressState:   TaskProgressWaitingOnYou,
		ProgressSummary: "Patch ready; awaiting rollout window",
		ProgressOn:      "Confirm canary window",
		ProgressAt:      progressAt,
		LeaderName:      "Release",
		LeaderMachineID: "box-1",
		LeaderSessionID: "lead-rel",
		StatusLine:      "Release · Waiting on you: Patch ready; awaiting rollout window",
	}
	rawFull, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip InboxLinkedTask
	if err := json.Unmarshal(rawFull, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if roundTrip != full {
		t.Fatalf("round-trip mismatch: got %+v, want %+v", roundTrip, full)
	}
	// An N-1 client struct with only the 6 original fields decodes the new payload cleanly.
	var oldClient struct {
		ID        TaskID            `json:"id"`
		Title     TaskTitle         `json:"title"`
		Phase     CoreTaskPhase     `json:"phase"`
		Via       InboxTaskVia      `json:"via"`
		BindingID ExternalBindingID `json:"binding_id,omitempty"`
		Following bool              `json:"following,omitempty"`
	}
	if err := json.Unmarshal(rawFull, &oldClient); err != nil {
		t.Fatal(err)
	}
	if oldClient.ID != full.ID || oldClient.Title != full.Title || oldClient.Phase != full.Phase || oldClient.Via != full.Via {
		t.Fatalf("N-1 client decode mismatch: %+v", oldClient)
	}
}
