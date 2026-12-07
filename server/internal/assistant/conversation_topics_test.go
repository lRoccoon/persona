//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"errors"
	"fmt"
	"html"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

var conversationTopicTestAt = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func conversationTopicRow(id, title, status string) db.AssistantConversationTopicRow {
	return db.AssistantConversationTopicRow{LogicalConversationID: "conversation-a", ID: id, Title: title, Status: status,
		SourceItemID: "item-1", UpdatedAt: conversationTopicTestAt}
}

func TestConversationTopicsFirstAutomaticOrganization(t *testing.T) {
	got, err := reconcileConversationTopics(nil, []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-a", "Choose a launch date", "needs_action"),
	}, map[string]string{"topic-a": "none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "topic-a" || got[0].Status != "needs_action" {
		t.Fatalf("first organization = %+v", got)
	}
}

func TestConversationTopicsIncrementalOrganizationAddsAMissedTopic(t *testing.T) {
	current := []db.AssistantConversationTopicRow{conversationTopicRow("topic-a", "Choose a launch date", "resolved")}
	got, err := reconcileConversationTopics(current, []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-b", "Confirm the release owner", "needs_action"),
	}, map[string]string{"topic-b": "none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "topic-a" || got[1].ID != "topic-b" {
		t.Fatalf("incremental organization = %+v", got)
	}
	if got[0].Status != "resolved" {
		t.Fatal("an unrelated resolved topic was rewritten")
	}
}

func TestConversationTopicsLateModelWritePreservesOwnerCorrectionAndTombstone(t *testing.T) {
	deletedAt := conversationTopicTestAt.Add(time.Minute)
	resolved := conversationTopicRow("topic-a", "Owner wording", "resolved")
	resolved.Resolution = "The owner decided not to proceed."
	resolved.UserOverride = true
	deleted := conversationTopicRow("topic-b", "Deleted topic", "needs_action")
	deleted.DeletedAt = &deletedAt
	current := []db.AssistantConversationTopicRow{resolved, deleted}
	got, err := reconcileConversationTopics(current, []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-a", "Model replacement", "needs_action"),
		conversationTopicRow("topic-b", "Resurrected topic", "needs_action"),
	}, map[string]string{"topic-a": "none", "topic-b": "none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Title != "Owner wording" || got[0].Status != "resolved" || got[0].Resolution != resolved.Resolution {
		t.Fatalf("late model write replaced the owner correction: %+v", got)
	}
	if got[1].DeletedAt == nil || !got[1].DeletedAt.Equal(deletedAt) || got[1].Title != "Deleted topic" {
		t.Fatalf("late model write resurrected a tombstone: %+v", got[1])
	}
}

func TestConversationTopicsPreviouslyVerifiedHandoffSurvivesLinkChanges(t *testing.T) {
	old := conversationTopicRow("topic-a", "Hand off the release", "handed_off")
	old.TodoID = "todo-missing-now"
	old.SourceItemID = "item-old"
	current := &db.AssistantConversationTopicSnapshot{Topics: []db.AssistantConversationTopicRow{old}}
	proof := (withKnowledge(&Service{})).conversationTopicProofFromItems(t.Context(), conversationTopicResolved{}, current, old, nil)
	if proof != "todo" {
		t.Fatalf("an already verified to-do handoff was rejudged by its later deletion: %q", proof)
	}
	old.TodoID = ""
	old.TargetConversationID = "conversation-b"
	current.Topics[0] = old
	proof = (withKnowledge(&Service{})).conversationTopicProofFromItems(t.Context(), conversationTopicResolved{}, current, old, nil)
	if proof != "delivered" {
		t.Fatalf("an already verified conversation handoff left the incremental page: %q", proof)
	}
}

func TestConversationTopicsQueuedConversationSendStaysNeedsAction(t *testing.T) {
	queued := conversationTopicRow("topic-a", "Ask another conversation", "handed_off")
	queued.TargetConversationID = "conversation-b"
	got, err := reconcileConversationTopics(nil, []db.AssistantConversationTopicRow{queued}, map[string]string{"topic-a": "queued"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Status != "needs_action" {
		t.Fatalf("queued handoff = %+v", got)
	}
	queued.ID = "topic-b"
	got, err = reconcileConversationTopics(nil, []db.AssistantConversationTopicRow{queued}, map[string]string{"topic-b": "delivered"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Status != "handed_off" {
		t.Fatalf("confirmed delivery = %+v", got)
	}
}

func TestConversationTopicsNewMessageMarksBoardStale(t *testing.T) {
	got, err := conversationtopicsadapt.Stale("fresh")
	if err != nil {
		t.Fatal(err)
	}
	if got.Freshness != "stale" {
		t.Fatalf("freshness = %q", got.Freshness)
	}
	if conversationtopics.FreshnessAfterMessage(conversationtopics.FreshnessFresh()) != conversationtopics.FreshnessStale() {
		t.Fatal("new content did not invalidate the coverage watermark")
	}
}

func TestConversationTopicsReducerKeepsTheThirtyTopicLimit(t *testing.T) {
	proposed := make([]db.AssistantConversationTopicRow, 31)
	evidence := map[string]string{}
	for i := range proposed {
		id := string(rune('a'+i/26)) + string(rune('a'+i%26))
		proposed[i] = conversationTopicRow(id, "Topic", "needs_action")
		evidence[id] = "none"
	}
	if _, err := reconcileConversationTopics(nil, proposed, evidence); err == nil {
		t.Fatal("31 topics exceeded the per-conversation limit")
	}
}

func TestConversationTopicsReconcileAtLimitEvictsOldestAutomaticResolvedAndPreservesOverrides(t *testing.T) {
	deletedAt := conversationTopicTestAt.Add(10 * time.Minute)
	current := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+3)

	// 2 owner-overridden resolved topics (oldest timestamps — must NEVER be evicted).
	for i := range 2 {
		row := conversationTopicRow(fmt.Sprintf("owner-resolved-%d", i), "Owner resolved", "resolved")
		row.Resolution = "Owner decided."
		row.UserOverride = true
		row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(i) * time.Second)
		current = append(current, row)
	}
	// 10 automatic resolved topics with ascending UpdatedAt.
	for i := range 10 {
		row := conversationTopicRow(fmt.Sprintf("auto-resolved-%02d", i), "Auto resolved", "resolved")
		row.Resolution = "Done."
		row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(10+i) * time.Second)
		current = append(current, row)
	}
	// 18 automatic active topics (total 30 live).
	for i := range 18 {
		row := conversationTopicRow(fmt.Sprintf("auto-active-%02d", i), "Active work", "needs_action")
		row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(30+i) * time.Second)
		current = append(current, row)
	}
	// 3 deletion tombstones (must stay persisted and must not consume live slots).
	for i := range 3 {
		row := conversationTopicRow(fmt.Sprintf("tombstone-%d", i), "Deleted", "needs_action")
		row.DeletedAt = &deletedAt
		row.UserOverride = true
		current = append(current, row)
	}

	proposed := []db.AssistantConversationTopicRow{
		conversationTopicRow("new-topic-1", "New decision 1", "needs_action"),
		conversationTopicRow("new-topic-2", "New decision 2", "needs_action"),
	}
	res, err := reconcileConversationTopicsWithRemovals(current, proposed, nil, map[string]string{
		"new-topic-1": "none",
		"new-topic-2": "none",
	})
	if err != nil {
		t.Fatalf("reconcile at limit failed: %v", err)
	}
	if len(res.pruned) != 2 || res.pruned[0] != "auto-resolved-00" || res.pruned[1] != "auto-resolved-01" {
		t.Fatalf("pruned = %v, want [auto-resolved-00 auto-resolved-01]", res.pruned)
	}
	liveCount, tombstones := 0, 0
	byID := map[string]db.AssistantConversationTopicRow{}
	for _, row := range res.topics {
		byID[row.ID] = row
		if row.DeletedAt != nil {
			tombstones++
		} else {
			liveCount++
		}
	}
	if liveCount != db.AssistantConversationTopicsMost || tombstones != 3 {
		t.Fatalf("live=%d tombstones=%d, want 30 and 3", liveCount, tombstones)
	}
	for _, want := range []string{"owner-resolved-0", "owner-resolved-1", "auto-resolved-02", "auto-active-00", "new-topic-1", "new-topic-2"} {
		if _, ok := byID[want]; !ok {
			t.Fatalf("expected topic %q to be preserved", want)
		}
	}
	for _, gone := range []string{"auto-resolved-00", "auto-resolved-01"} {
		if _, ok := byID[gone]; ok {
			t.Fatalf("expected evicted topic %q to be removed", gone)
		}
	}
}

func TestConversationTopicsReconcileModelMergeShrinksAndProtectsOverrides(t *testing.T) {
	deletedAt := conversationTopicTestAt.Add(time.Minute)
	owner := conversationTopicRow("topic-owner", "Owner topic", "needs_action")
	owner.UserOverride = true
	tombstone := conversationTopicRow("topic-tombstone", "Deleted topic", "needs_action")
	tombstone.DeletedAt = &deletedAt
	current := []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-a", "Release checklist part 1", "needs_action"),
		conversationTopicRow("topic-b", "Release checklist part 2", "needs_action"),
		conversationTopicRow("topic-c", "Unrelated topic", "needs_action"),
		owner,
		tombstone,
	}
	proposed := []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-a", "Consolidated release checklist", "needs_action"),
	}
	// Model requests removing duplicate topic-b, plus erroneously lists topic-a (kept), topic-owner, and tombstone.
	removed := []string{"topic-b", "topic-a", "topic-owner", "topic-tombstone", "nonexistent-id"}
	res, err := reconcileConversationTopicsWithRemovals(current, proposed, removed, map[string]string{"topic-a": "none"})
	if err != nil {
		t.Fatalf("merge shrink failed: %v", err)
	}
	if len(res.pruned) != 1 || res.pruned[0] != "topic-b" {
		t.Fatalf("pruned = %v, want [topic-b]", res.pruned)
	}
	byID := map[string]db.AssistantConversationTopicRow{}
	for _, row := range res.topics {
		byID[row.ID] = row
	}
	if _, exists := byID["topic-b"]; exists {
		t.Fatal("merged duplicate topic-b should have been removed")
	}
	if byID["topic-a"].Title != "Consolidated release checklist" {
		t.Fatalf("topic-a not updated: %+v", byID["topic-a"])
	}
	if _, exists := byID["topic-c"]; !exists {
		t.Fatal("untouched topic-c was unexpectedly dropped")
	}
	if !byID["topic-owner"].UserOverride || byID["topic-tombstone"].DeletedAt == nil {
		t.Fatalf("protected rows altered: owner=%+v tombstone=%+v", byID["topic-owner"], byID["topic-tombstone"])
	}
}

func TestConversationTopicsReconcileAllUserOverridesAndActiveFallback(t *testing.T) {
	t.Run("30 user_override topics cannot be evicted automatically", func(t *testing.T) {
		current := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost)
		for i := range current {
			row := conversationTopicRow(fmt.Sprintf("owner-%02d", i), "Owner pinned", "resolved")
			row.Resolution = "Owner decision."
			row.UserOverride = true
			current[i] = row
		}
		_, err := reconcileConversationTopicsWithRemovals(current, []db.AssistantConversationTopicRow{
			conversationTopicRow("auto-overflow", "New auto topic", "needs_action"),
		}, nil, map[string]string{"auto-overflow": "none"})
		if !errors.Is(err, db.ErrAssistantConversationTopicLimit) {
			t.Fatalf("overflow against 30 user_override rows = %v, want ErrAssistantConversationTopicLimit", err)
		}
	})

	t.Run("30 automatic active topics evict oldest omitted active so long conversations still advance", func(t *testing.T) {
		current := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost)
		for i := range current {
			row := conversationTopicRow(fmt.Sprintf("active-%02d", i), "Active", "needs_action")
			row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(i) * time.Second)
			current[i] = row
		}
		res, err := reconcileConversationTopicsWithRemovals(current, []db.AssistantConversationTopicRow{
			conversationTopicRow("new-active", "Recent active topic", "needs_action"),
		}, nil, map[string]string{"new-active": "none"})
		if err != nil {
			t.Fatalf("active eviction failed: %v", err)
		}
		if len(res.pruned) != 1 || res.pruned[0] != "active-00" || len(res.topics) != db.AssistantConversationTopicsMost {
			t.Fatalf("pruned=%v len=%d", res.pruned, len(res.topics))
		}
	})

	t.Run("full-board proposal over 30 echoes existing topics and evicts oldest automatic rows", func(t *testing.T) {
		deletedAt := conversationTopicTestAt.Add(10 * time.Minute)
		later := conversationTopicTestAt.Add(30 * time.Minute)
		current := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+2)

		// 2 owner-overridden resolved topics (oldest timestamps — must NEVER be evicted).
		for i := range 2 {
			row := conversationTopicRow(fmt.Sprintf("owner-resolved-%d", i), "Owner resolved", "resolved")
			row.Resolution = "Owner decided."
			row.UserOverride = true
			row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(i) * time.Second)
			current = append(current, row)
		}
		// 6 automatic resolved topics with ascending UpdatedAt.
		for i := range 6 {
			row := conversationTopicRow(fmt.Sprintf("auto-resolved-%02d", i), "Auto resolved", "resolved")
			row.Resolution = "Done."
			row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(10+i) * time.Second)
			current = append(current, row)
		}
		// 22 automatic active topics (total 30 live).
		for i := range 22 {
			row := conversationTopicRow(fmt.Sprintf("auto-active-%02d", i), "Active work", "needs_action")
			row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(30+i) * time.Second)
			current = append(current, row)
		}
		// 2 deletion tombstones (must stay persisted and must not consume live capacity).
		for i := range 2 {
			row := conversationTopicRow(fmt.Sprintf("tombstone-%d", i), "Deleted", "needs_action")
			row.DeletedAt = &deletedAt
			row.UserOverride = true
			current = append(current, row)
		}

		// Model echoes all 30 live topics (updating one active topic and newly resolving another) plus 5 brand-new topics (35 total).
		proposed := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+5)
		evidence := map[string]string{}
		for _, row := range current {
			if row.DeletedAt != nil {
				continue
			}
			echo := row
			echo.UpdatedAt = later
			if echo.ID == "auto-active-00" {
				echo.Title = "Updated active work"
			}
			if echo.ID == "auto-active-01" {
				echo.Status = "resolved"
				echo.Resolution = "Resolved during this pass."
			}
			proposed = append(proposed, echo)
			evidence[echo.ID] = "none"
		}
		for i := range 5 {
			id := fmt.Sprintf("new-topic-%d", i+1)
			row := conversationTopicRow(id, fmt.Sprintf("New topic %d", i+1), "needs_action")
			row.UpdatedAt = later
			proposed = append(proposed, row)
			evidence[id] = "none"
		}
		if len(proposed) != 35 {
			t.Fatalf("precondition failed: len(proposed) = %d, want 35", len(proposed))
		}

		res, err := reconcileConversationTopicsWithRemovals(current, proposed, nil, evidence)
		if err != nil {
			t.Fatalf("full-board over-cap proposal failed: %v", err)
		}
		wantPruned := []string{"auto-resolved-00", "auto-resolved-01", "auto-resolved-02", "auto-resolved-03", "auto-resolved-04"}
		if len(res.pruned) != len(wantPruned) {
			t.Fatalf("pruned = %v, want %v", res.pruned, wantPruned)
		}
		for i, want := range wantPruned {
			if res.pruned[i] != want {
				t.Fatalf("pruned[%d] = %q, want %q (all=%v)", i, res.pruned[i], want, res.pruned)
			}
		}
		liveCount, tombstones := 0, 0
		byID := map[string]db.AssistantConversationTopicRow{}
		for _, row := range res.topics {
			byID[row.ID] = row
			if row.DeletedAt != nil {
				tombstones++
			} else {
				liveCount++
			}
		}
		if liveCount != db.AssistantConversationTopicsMost || tombstones != 2 {
			t.Fatalf("live=%d tombstones=%d, want 30 and 2", liveCount, tombstones)
		}
		if byID["auto-active-00"].Title != "Updated active work" {
			t.Fatalf("updated topic lost edit: %+v", byID["auto-active-00"])
		}
		if byID["auto-active-01"].Status != "resolved" || byID["auto-active-01"].Resolution != "Resolved during this pass." {
			t.Fatalf("newly resolved topic lost resolution: %+v", byID["auto-active-01"])
		}
		for _, want := range []string{"owner-resolved-0", "owner-resolved-1", "auto-resolved-05", "tombstone-0", "tombstone-1", "new-topic-1", "new-topic-5"} {
			if _, ok := byID[want]; !ok {
				t.Fatalf("expected topic %q to be preserved", want)
			}
		}
	})

	t.Run("full-board proposal over 30 with all active topics evicts by original UpdatedAt", func(t *testing.T) {
		later := conversationTopicTestAt.Add(time.Hour)
		current := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost)
		proposed := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+3)
		evidence := map[string]string{}
		for i := range current {
			row := conversationTopicRow(fmt.Sprintf("active-%02d", i), "Active", "needs_action")
			row.UpdatedAt = conversationTopicTestAt.Add(time.Duration(i) * time.Second)
			current[i] = row
			echo := row
			echo.UpdatedAt = later
			proposed = append(proposed, echo)
			evidence[echo.ID] = "none"
		}
		for i := range 3 {
			id := fmt.Sprintf("fresh-%d", i)
			row := conversationTopicRow(id, "Fresh active", "needs_action")
			row.UpdatedAt = later
			proposed = append(proposed, row)
			evidence[id] = "none"
		}
		res, err := reconcileConversationTopicsWithRemovals(current, proposed, nil, evidence)
		if err != nil {
			t.Fatalf("echoed active eviction failed: %v", err)
		}
		if len(res.pruned) != 3 || res.pruned[0] != "active-00" || res.pruned[1] != "active-01" || res.pruned[2] != "active-02" || len(res.topics) != db.AssistantConversationTopicsMost {
			t.Fatalf("pruned=%v len=%d", res.pruned, len(res.topics))
		}
	})

	t.Run("full-board proposal echoing 30 user_override rows plus 1 new topic still returns limit error", func(t *testing.T) {
		current := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost)
		proposed := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+1)
		evidence := map[string]string{}
		for i := range current {
			row := conversationTopicRow(fmt.Sprintf("owner-%02d", i), "Owner pinned", "resolved")
			row.Resolution = "Owner decision."
			row.UserOverride = true
			current[i] = row
			proposed = append(proposed, row)
			evidence[row.ID] = "none"
		}
		overflow := conversationTopicRow("auto-overflow", "New auto topic", "needs_action")
		proposed = append(proposed, overflow)
		evidence[overflow.ID] = "none"
		_, err := reconcileConversationTopicsWithRemovals(current, proposed, nil, evidence)
		if !errors.Is(err, db.ErrAssistantConversationTopicLimit) {
			t.Fatalf("echoed overflow against 30 user_override rows = %v, want ErrAssistantConversationTopicLimit", err)
		}
	})

	t.Run("more than 30 brand-new topics in a single proposal still returns limit error", func(t *testing.T) {
		current := []db.AssistantConversationTopicRow{conversationTopicRow("existing-00", "Existing", "resolved")}
		current[0].Resolution = "Done."
		proposed := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost+1)
		evidence := map[string]string{}
		for i := range proposed {
			id := fmt.Sprintf("brand-new-%02d", i)
			proposed[i] = conversationTopicRow(id, "Brand new", "needs_action")
			evidence[id] = "none"
		}
		_, err := reconcileConversationTopicsWithRemovals(current, proposed, nil, evidence)
		if !errors.Is(err, db.ErrAssistantConversationTopicLimit) {
			t.Fatalf("31 brand-new topics against existing board = %v, want ErrAssistantConversationTopicLimit", err)
		}
	})
}

func TestConversationTopicsInputBudgetDoesNotCoverTheUnreadTail(t *testing.T) {
	items := make([]proto.Item, 14)
	for i := range items {
		items[i] = proto.Item{ID: fmt.Sprintf("item-%d", i+1), Seq: i + 1, Role: "user", Kind: proto.KindText,
			Text: strings.Repeat("x", conversationTopicItemRunes)}
	}
	materials, truncated, cutoff := conversationTopicMaterials(items)
	if !truncated || cutoff == 0 || len(materials) == 0 {
		t.Fatalf("budget result: materials=%d truncated=%v cutoff=%d", len(materials), truncated, cutoff)
	}
	history := conversationTopicHistory{items: items, materials: materials, throughID: "item-14", throughSeq: 14}
	history.excludeFrom(cutoff, "previous", 7)
	if history.throughID != fmt.Sprintf("item-%d", cutoff-1) || history.throughSeq != cutoff-1 {
		t.Fatalf("coverage advanced over unread input: %+v", history)
	}
	for _, item := range history.items {
		if item.Seq >= cutoff {
			t.Fatalf("unread item %d remained in the model batch", item.Seq)
		}
	}
}

func TestConversationTopicsPagedHistoryBudgetRewindsCoverage(t *testing.T) {
	s, _, _, runtime, _ := conversationTopicIntegrationFixture(t)
	after := 0
	items := make([]proto.Item, logicalPageLimit(historyParams{After: &after})+1)
	for i := range items {
		items[i] = proto.Item{ID: fmt.Sprintf("item-%d", i+1), Seq: i + 1, Role: "user", Kind: proto.KindText,
			Text: strings.Repeat("x", conversationTopicItemRunes)}
	}
	runtime.items = items
	resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	history, err := s.readConversationTopicHistory(t.Context(), resolved, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, truncated, budgetCutoff := conversationTopicMaterials(items)
	if !truncated || budgetCutoff == 0 {
		t.Fatalf("test input did not exceed the rune budget: cutoff=%d", budgetCutoff)
	}
	if history.throughSeq >= budgetCutoff || history.throughSeq != budgetCutoff-1 {
		t.Fatalf("coverage = (%q, %d), budget cutoff = %d", history.throughID, history.throughSeq, budgetCutoff)
	}
	runtime.mu.Lock()
	reads := runtime.reads
	runtime.mu.Unlock()
	if reads < 2 {
		t.Fatalf("test input used %d page(s), want a paginated read", reads)
	}
}

func TestConversationTopicsOversizeGoalCommitsFailure(t *testing.T) {
	s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
	topic := conversationTopicModelTopic{ID: "topic-a", Title: "Choose the release date", Status: "needs_action", SourceItemID: "item-1"}
	model.results = []conversationTopicModelResult{
		{Goal: "Keep the existing goal", Topics: []conversationTopicModelTopic{topic}},
		{Goal: strings.Repeat("界", 501), Topics: []conversationTopicModelTopic{topic}},
	}
	resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.organizeConversationTopics(t.Context(), resolved); err != nil {
		t.Fatal(err)
	}
	runtime.items = append(runtime.items, proto.Item{ID: "item-2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "New work arrived"})
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 101})
	if err := s.organizeConversationTopics(t.Context(), resolved); err != nil {
		t.Fatal(err)
	}
	snapshot, err := d.AssistantConversationTopics(t.Context(), resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Board.Freshness != "error" || snapshot.Board.LastError != string(assistantwire.ConversationTopicBoardInvalid) || snapshot.Board.Goal != "Keep the existing goal" || snapshot.Board.Version != 2 {
		t.Fatalf("oversize goal did not commit a recoverable failure: %+v", snapshot.Board)
	}
}

func TestConversationTopicsFailureKeepsTheOldHistoryGeneration(t *testing.T) {
	s, _, d, _, _ := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID: resolved.key.MachineID, Space: resolved.key.Space, History: "old-history", Epoch: 4, ProjectionVersion: 9,
		CoveredThroughItemID: "old-item", CoveredThroughSeq: 12, Freshness: "stale", UpdatedAt: conversationTopicTestAt}
	snapshot, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, resolved.key, 0, board, nil)
	if err != nil {
		t.Fatal(err)
	}
	resolved.logical.History = "new-history"
	resolved.logical.Epoch = 5
	resolved.logical.ProjectionVersion = 10
	if err := s.commitConversationTopicFailure(ctx, resolved, snapshot, assistantwire.ConversationTopicModelError, errors.New("upstream timeout")); err != nil {
		t.Fatal(err)
	}
	got, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if got.Board.History != "old-history" || got.Board.Epoch != 4 || got.Board.ProjectionVersion != 9 || got.Board.CoveredThroughSeq != 12 {
		t.Fatalf("failure rebound an old cursor to a new generation: %+v", got.Board)
	}
	if got.Board.Freshness != "error" || got.Board.LastError != string(assistantwire.ConversationTopicModelError) {
		t.Fatalf("failure did not persist its stable diagnostic: %+v", got.Board)
	}
}

func TestConversationTopicsModelRequestOptionsAndFailureCauses(t *testing.T) {
	s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Truncation records model_truncated, preserves watermark 0, and sends DisableThinking + BoundOutput.
	model.errs = []error{fmt.Errorf("%w (max_tokens 8000)", ai.ErrTruncated)}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	req := model.LastRequest()
	if !req.DisableThinking || !req.BoundOutput || req.MaxTokens != conversationTopicMaxTokens {
		t.Fatalf("model request = %+v, want DisableThinking=true BoundOutput=true MaxTokens=%d", req, conversationTopicMaxTokens)
	}
	snap, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap == nil || snap.Board.Freshness != "error" || snap.Board.LastError != string(assistantwire.ConversationTopicModelTruncated) || snap.Board.CoveredThroughSeq != 0 {
		t.Fatalf("truncated failure board = %+v, %v", snap, err)
	}

	// 2. Non-truncation model error records model_error.
	s.conversationTopicsClearBackoff(resolved.key)
	model.errs = []error{nil, errors.New("upstream 502")}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.LastError != string(assistantwire.ConversationTopicModelError) {
		t.Fatalf("model_error board = %+v, %v", snap, err)
	}

	// 3. Invalid source_item_id records invalid_source.
	s.conversationTopicsClearBackoff(resolved.key)
	model.errs = nil
	model.results = []conversationTopicModelResult{
		{}, {},
		{Goal: "Plan", Topics: []conversationTopicModelTopic{{ID: "t1", Title: "Bad source", Status: "needs_action", SourceItemID: "missing-item"}}},
	}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.LastError != string(assistantwire.ConversationTopicInvalidSource) {
		t.Fatalf("invalid_source board = %+v, %v", snap, err)
	}

	// 4. Reconcile failure (duplicate topic IDs) records reconcile.
	s.conversationTopicsClearBackoff(resolved.key)
	model.results = append(model.results, conversationTopicModelResult{
		Goal: "Plan",
		Topics: []conversationTopicModelTopic{
			{ID: "dup", Title: "First", Status: "needs_action", SourceItemID: "item-1"},
			{ID: "dup", Title: "Second", Status: "needs_action", SourceItemID: "item-1"},
		},
	})
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.LastError != string(assistantwire.ConversationTopicReconcileFailed) {
		t.Fatalf("reconcile board = %+v, %v", snap, err)
	}

	// 5. History read failure records read_history.
	s.conversationTopicsClearBackoff(resolved.key)
	runtime.mu.Lock()
	runtime.offline = true
	runtime.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 101})
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.LastError != string(assistantwire.ConversationTopicReadHistoryFailed) {
		t.Fatalf("read_history board = %+v, %v", snap, err)
	}
}

func TestConversationTopicsErrorBackoffAndImmediateWake(t *testing.T) {
	s, _, d, _, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	now := conversationTopicTestAt
	s.conversationTopicWorkers.now = func() time.Time { return now }

	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}

	// First failure arms 30s backoff.
	model.errs = []error{fmt.Errorf("%w (max_tokens 8000)", ai.ErrTruncated)}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 1 {
		t.Fatalf("calls = %d, want 1", model.Calls())
	}

	// Repeated settled pass during backoff window does not call the model.
	now = now.Add(15 * time.Second)
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 1 {
		t.Fatalf("backoff did not skip retry: calls = %d", model.Calls())
	}

	// After 30s, second failure doubles backoff to 1m.
	now = now.Add(20 * time.Second)
	model.errs = []error{nil, fmt.Errorf("%w (max_tokens 8000)", ai.ErrTruncated)}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 2 {
		t.Fatalf("after first backoff elapsed: calls = %d, want 2", model.Calls())
	}
	now = now.Add(45 * time.Second)
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 2 {
		t.Fatalf("second doubled backoff did not hold at 45s: calls = %d", model.Calls())
	}

	// New message marks board stale and immediately wakes the next pass.
	s.conversationTopicsItems("server", []byte(`{"session_id":"side-chat"}`))
	model.errs = []error{nil, nil, fmt.Errorf("%w (max_tokens 8000)", ai.ErrTruncated)}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 3 {
		t.Fatalf("stale board did not wake immediately: calls = %d, want 3", model.Calls())
	}

	// Manual force refresh wakes immediately even inside active error backoff and clears backoff on success.
	model.errs = nil
	model.results = []conversationTopicModelResult{
		{}, {}, {},
		{Goal: "Recovered", Topics: []conversationTopicModelTopic{{ID: "t1", Title: "Ship release", Status: "needs_action", SourceItemID: "item-1"}}},
	}
	if _, err := s.organizeConversationTopicsWithOptions(ctx, resolved, true); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 4 {
		t.Fatalf("manual refresh did not wake immediately: calls = %d, want 4", model.Calls())
	}
	snap, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.Freshness != "fresh" || snap.Board.LastError != "" || len(snap.Topics) != 1 {
		t.Fatalf("recovered board = %+v, %v", snap, err)
	}
	if delay := conversationTopicBackoffDelay(10); delay != conversationTopicErrorBackoffMax {
		t.Fatalf("backoff cap = %s, want %s", delay, conversationTopicErrorBackoffMax)
	}
}

func TestConversationTopicsMaterialsAttachConversationSendResult(t *testing.T) {
	items := []proto.Item{
		{ID: "u1", Seq: 1, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-sent", ToolName: "mcp__persona__conversation_send",
			ToolInput: []byte(`{"id":"conv-alpha-00000001","text":"Please take item 1"}`)},
		{ID: "r1", Seq: 2, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-sent",
			Text: "Sent to 「Alpha」 (conv-alpha-00000001)."},
		{ID: "u2", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-queued", ToolName: "mcp__persona__conversation_send",
			ToolInput: []byte(`{"id":"conv-alpha-00000001","text":"Please take item 2"}`)},
		{ID: "r2", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-queued",
			Text: `"Alpha" is running: the message is queued (1 waiting) and goes in when its current turn ends.`},
		{ID: "u3", Seq: 5, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-other", ToolName: "bash",
			ToolInput: []byte(`{"cmd":"echo hi"}`)},
		{ID: "r3", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-other",
			Text: "unrelated tool output"},
	}
	materials, truncated, cutoff := conversationTopicMaterials(items)
	if truncated || cutoff != 0 || len(materials) != 3 {
		t.Fatalf("materials = %d truncated=%v cutoff=%d", len(materials), truncated, cutoff)
	}
	if !strings.Contains(materials[0].Text, "result: Sent to 「Alpha」 (conv-alpha-00000001).") {
		t.Fatalf("sent tool_result missing from material: %q", materials[0].Text)
	}
	if !strings.Contains(materials[1].Text, "result: \"Alpha\" is running: the message is queued (1 waiting)") {
		t.Fatalf("queued tool_result missing from material: %q", materials[1].Text)
	}
	if strings.Contains(materials[2].Text, "unrelated tool output") {
		t.Fatalf("non-send tool_result leaked into material: %q", materials[2].Text)
	}
}

func TestConversationTopicsSourceIndexShortRefsAndCompatibility(t *testing.T) {
	const (
		segOneID   = "0123456789abcdef0123456789abcdef"
		segTwoID   = "fedcba9876543210fedcba9876543210"
		uuidItem   = "11111111-2222-4333-8444-555555555555#0"
		segItemRaw = "93@aaaaaaaaaaaaaaaaaaaa#1"
		segItem    = "segment:" + segOneID + ":" + segItemRaw
		sendItem   = "segment:" + segOneID + ":93@aaaaaaaaaaaaaaaaaaaa#2"
		currOldID  = "segment:" + segTwoID + ":138@bbbbbbbbbbbbbbbbbbbb#0"
		sharedRaw  = "dup-raw#0"
		dupSegOne  = "segment:" + segOneID + ":" + sharedRaw
		dupSegTwo  = "segment:" + segTwoID + ":" + sharedRaw
	)
	deletedAt := conversationTopicTestAt
	current := []db.AssistantConversationTopicRow{
		{ID: "topic-existing", Title: "Old topic", Status: "needs_action", SourceItemID: currOldID},
		{ID: "topic-owner", Title: "Owner manual topic", Status: "needs_action", SourceItemID: "", UserOverride: true},
		{ID: "topic-deleted", Title: "Deleted topic", Status: "needs_action", SourceItemID: "deleted-src", DeletedAt: &deletedAt},
		{ID: "topic-overlap", Title: "Overlaps new history", Status: "needs_action", SourceItemID: uuidItem},
	}
	history := conversationTopicHistory{
		items: []proto.Item{
			{ID: uuidItem, Seq: 91, Role: "user", Kind: proto.KindText, Text: "Choose release date"},
			{ID: segItem, Seq: 93, Role: "assistant", Kind: proto.KindText, Text: "Handing off now"},
			{ID: sendItem, Seq: 93, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__conversation_send"},
			{ID: dupSegOne, Seq: 95, Role: "user", Kind: proto.KindText, Text: "Seg one"},
			{ID: dupSegTwo, Seq: 96, Role: "user", Kind: proto.KindText, Text: "Seg two"},
		},
		materials: []conversationTopicMaterial{
			{ItemID: uuidItem, Seq: 91, Role: "user", Kind: proto.KindText, Text: "Choose release date"},
			{ItemID: segItem, Seq: 93, Role: "assistant", Kind: proto.KindText, Text: "Handing off now"},
			{ItemID: sendItem, Seq: 93, Role: "assistant", Kind: proto.KindToolUse, Text: "conversation_send"},
			{ItemID: dupSegOne, Seq: 95, Role: "user", Kind: proto.KindText, Text: "Seg one"},
			{ItemID: dupSegTwo, Seq: 96, Role: "user", Kind: proto.KindText, Text: "Seg two"},
		},
	}

	idx := newConversationTopicSourceIndex(current, history)

	// 1. Model-facing new_history and current_topics use short monotonic refs instead of long opaque IDs.
	if len(idx.modelNew) != 5 || idx.modelNew[0].ItemID != "m1" || idx.modelNew[1].ItemID != "m2" || idx.modelNew[2].ItemID != "m3" {
		t.Fatalf("modelNew refs = %+v", idx.modelNew)
	}
	if len(idx.modelCurrent) != 3 {
		t.Fatalf("modelCurrent count = %d, want 3 (deleted topic excluded)", len(idx.modelCurrent))
	}
	if idx.modelCurrent[0].SourceItemID != "c1" {
		t.Fatalf("existing topic ref = %q, want c1", idx.modelCurrent[0].SourceItemID)
	}
	if idx.modelCurrent[1].SourceItemID != "" {
		t.Fatalf("owner topic without source got ref %q", idx.modelCurrent[1].SourceItemID)
	}
	if idx.modelCurrent[2].SourceItemID != "m1" {
		t.Fatalf("overlapping topic ref = %q, want m1", idx.modelCurrent[2].SourceItemID)
	}

	// 2. Short refs, canonical IDs, unique unprefixed segment IDs, and bare seq numbers resolve cleanly.
	cases := []struct {
		name      string
		candidate conversationTopicModelTopic
		want      string
		ok        bool
	}{
		{"short ref new UUID", conversationTopicModelTopic{SourceItemID: "m1"}, uuidItem, true},
		{"short ref new segment", conversationTopicModelTopic{SourceItemID: "m2"}, segItem, true},
		{"short ref current", conversationTopicModelTopic{ID: "topic-existing", SourceItemID: "c1"}, currOldID, true},
		{"empty source inherits existing", conversationTopicModelTopic{ID: "topic-existing", SourceItemID: ""}, currOldID, true},
		{"canonical UUID compat", conversationTopicModelTopic{SourceItemID: uuidItem}, uuidItem, true},
		{"canonical segment compat", conversationTopicModelTopic{SourceItemID: segItem}, segItem, true},
		{"canonical current compat", conversationTopicModelTopic{ID: "topic-existing", SourceItemID: currOldID}, currOldID, true},
		{"unprefixed unique segment suffix", conversationTopicModelTopic{SourceItemID: segItemRaw}, segItem, true},
		{"ambiguous unprefixed segment suffix rejected", conversationTopicModelTopic{SourceItemID: sharedRaw}, "", false},
		{"bare seq unique", conversationTopicModelTopic{SourceItemID: "91"}, uuidItem, true},
		{"bare seq multi-item prefers conversation_send for handoff", conversationTopicModelTopic{Status: "handed_off", TargetConversationID: "conv-b", SourceItemID: "93"}, sendItem, true},
		{"bare seq multi-item default first material", conversationTopicModelTopic{Status: "needs_action", SourceItemID: "93"}, segItem, true},
		{"dropped hex char rejected", conversationTopicModelTopic{SourceItemID: "138@bbbbbbbbbbbbbbbbbbb#0"}, "", false},
		{"mistyped UUID rejected", conversationTopicModelTopic{SourceItemID: "11111111-2222-4333-8444-555555555556#0"}, "", false},
		{"placeholder rejected", conversationTopicModelTopic{SourceItemID: "1016-placeholder"}, "", false},
		{"unknown seq rejected", conversationTopicModelTopic{SourceItemID: "9999"}, "", false},
		{"deleted source rejected for new topic id", conversationTopicModelTopic{ID: "topic-new", SourceItemID: "deleted-src"}, "", false},
		{"deleted source matches tombstone when id empty", conversationTopicModelTopic{ID: "", SourceItemID: "deleted-src"}, "deleted-src", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := idx.Resolve(tc.candidate)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("resolve(%+v) = (%q, %v), want (%q, %v)", tc.candidate, got, ok, tc.want, tc.ok)
			}
		})
	}
	if !idx.NonWritableExisting("topic-owner") || !idx.NonWritableExisting("topic-deleted") || idx.NonWritableExisting("topic-existing") {
		t.Fatal("non-writable existing topic classification failed")
	}
}

func TestConversationTopicsHistoryNotReadyClassification(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		ctx := i18n.With(t.Context(), lang)
		if !isConversationTopicHistoryNotReady(ctx, logicalRefusal(ctx, "missing_generation")) {
			t.Fatalf("missing_generation (%s) not classified as transient history-not-ready", lang)
		}
		// Even a plain rpc.Error carrying the localized message or raw code is recognized.
		if !isConversationTopicHistoryNotReady(ctx, &rpc.Error{Code: CodeBadRequest, Message: i18n.T(lang, "assistant-conversation_segments.missing_generation")}) {
			t.Fatalf("localized rpc missing_generation (%s) not classified", lang)
		}
	}
	for _, err := range []error{
		errHistoryGenerationUnavailable,
		fmt.Errorf("wrapped: %w", errHistoryGenerationUnavailable),
		db.ErrConversationHistoryChanged,
		db.ErrConversationSwitchBusy,
		&rpc.Error{Code: "missing_generation", Message: "history not ready"},
	} {
		if !isConversationTopicHistoryNotReady(t.Context(), err) {
			t.Fatalf("expected transient history-not-ready for %v", err)
		}
	}
	for _, err := range []error{
		nil,
		errors.New("machine offline"),
		logicalRefusal(t.Context(), "unavailable"),
		db.ErrConversationDeleted,
		&rpc.Error{Code: codeSessionNotFound, Message: "session not found"},
	} {
		if isConversationTopicHistoryNotReady(t.Context(), err) {
			t.Fatalf("non-transient error %v misclassified as history-not-ready", err)
		}
	}
}

func TestConversationTopicsDeterministicLimitBackoff(t *testing.T) {
	s := withKnowledge(&Service{})
	now := conversationTopicTestAt
	s.conversationTopicWorkers.now = func() time.Time { return now }
	key := db.AssistantConversationTopicKey{MachineID: "server", Space: "", LogicalConversationID: "conv-pinned"}

	// Build a 30-live all-user_override snapshot plus one tombstone.
	deletedAt := now
	pinnedTopics := make([]db.AssistantConversationTopicRow, 0, db.AssistantConversationTopicsMost+1)
	for i := range db.AssistantConversationTopicsMost {
		row := conversationTopicRow(fmt.Sprintf("owner-%02d", i), "Owner pinned", "resolved")
		row.Resolution = "Owner decision."
		row.UserOverride = true
		pinnedTopics = append(pinnedTopics, row)
	}
	tombstone := conversationTopicRow("owner-deleted", "Deleted", "needs_action")
	tombstone.DeletedAt = &deletedAt
	tombstone.UserOverride = true
	pinnedTopics = append(pinnedTopics, tombstone)

	if !conversationTopicsAllUserOverridesAtLimit(pinnedTopics) {
		t.Fatal("expected 30 live user_override rows to be classified as pinned at limit")
	}

	pinnedSnap := &db.AssistantConversationTopicSnapshot{
		Board:  db.AssistantConversationTopicBoardRow{Freshness: "error", LastError: string(assistantwire.ConversationTopicReconcileFailed)},
		Topics: pinnedTopics,
	}

	// Deterministic limit error jumps directly to max backoff (15m) on first failure.
	delay := s.conversationTopicsRecordError(key, "sig-1", conversationTopicErrorBackoffMax, true)
	if delay != conversationTopicErrorBackoffMax {
		t.Fatalf("limit failure delay = %s, want %s", delay, conversationTopicErrorBackoffMax)
	}

	// Backoff holds well past the normal 30s base and even across changed history signatures while all 30 live rows stay user_override.
	now = now.Add(5 * time.Minute)
	if !s.conversationTopicsBackoffActive(key, "sig-1", pinnedSnap, false) {
		t.Fatal("pinned-limit backoff did not hold at 5m")
	}
	if !s.conversationTopicsBackoffActive(key, "sig-2-new-turn", pinnedSnap, false) {
		t.Fatal("pinned-limit backoff did not hold across new history signature")
	}

	// Deleting one user_override row drops live overrides to 29 -> releases pinned-limit hold immediately.
	unpinnedTopics := append([]db.AssistantConversationTopicRow(nil), pinnedTopics...)
	unpinnedTopics[0].DeletedAt = &deletedAt
	if conversationTopicsAllUserOverridesAtLimit(unpinnedTopics) {
		t.Fatal("29 live user_override rows should not be classified as pinned at limit")
	}
	unpinnedSnap := &db.AssistantConversationTopicSnapshot{
		Board:  pinnedSnap.Board,
		Topics: unpinnedTopics,
	}
	if s.conversationTopicsBackoffActive(key, "sig-2-new-turn", unpinnedSnap, false) {
		t.Fatal("pinned-limit backoff did not release after an owner topic was deleted")
	}

	// Manual force refresh clears the backoff immediately even while still pinned.
	if s.conversationTopicsBackoffActive(key, "sig-1", pinnedSnap, true) {
		t.Fatal("force refresh did not bypass pinned-limit backoff")
	}
	if s.conversationTopicsBackoffActive(key, "sig-1", pinnedSnap, false) {
		t.Fatal("force refresh did not clear stored backoff entry")
	}

	// Non-pinned limit failure (e.g., >30 brand-new topics) still jumps to max backoff for the same signature,
	// but releases when a new signature arrives.
	delay = s.conversationTopicsRecordError(key, "sig-1", conversationTopicErrorBackoffMax, false)
	if delay != conversationTopicErrorBackoffMax {
		t.Fatalf("non-pinned limit failure delay = %s, want %s", delay, conversationTopicErrorBackoffMax)
	}
	if !s.conversationTopicsBackoffActive(key, "sig-1", unpinnedSnap, false) {
		t.Fatal("non-pinned limit backoff did not hold for identical signature")
	}
	if s.conversationTopicsBackoffActive(key, "sig-2-new-turn", unpinnedSnap, false) {
		t.Fatal("non-pinned limit backoff should release on a new signature")
	}

	// Non-limit error keeps the standard 30s -> 1m exponential schedule.
	s.conversationTopicsClearBackoff(key)
	if d1 := s.conversationTopicsRecordError(key, "sig-err", 0, false); d1 != conversationTopicErrorBackoffBase {
		t.Fatalf("first standard error delay = %s, want %s", d1, conversationTopicErrorBackoffBase)
	}
	if d2 := s.conversationTopicsRecordError(key, "sig-err", 0, false); d2 != 2*conversationTopicErrorBackoffBase {
		t.Fatalf("second standard error delay = %s, want %s", d2, 2*conversationTopicErrorBackoffBase)
	}
}

func TestConversationTopicsInvalidationIsConversationContent(t *testing.T) {
	if !conversationContentEvent(string(assistantwire.ConversationTopicsChanged)) {
		t.Fatal("a deleted conversation could replay its review invalidation")
	}
}

type fakeTopicContextStore struct {
	Store
	logicals   map[[2]string]*db.LogicalConversation
	boards     map[db.AssistantConversationTopicKey]*db.AssistantConversationTopicSnapshot
	logicalErr error
	topicsErr  error
}

func (f *fakeTopicContextStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	if f.logicalErr != nil {
		return nil, f.logicalErr
	}
	return f.logicals[[2]string{machine, session}], nil
}

func (f *fakeTopicContextStore) AssistantConversationTopics(_ context.Context, key db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error) {
	if f.topicsErr != nil {
		return nil, f.topicsErr
	}
	return f.boards[key], nil
}

func topicContextFixture(t *testing.T, locale string) (*Service, *fakeHub, *fakeTopicContextStore) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.hello.Locale = locale
	f.settings = &Settings{
		MachineID:                     "server",
		Main:                          "main-chat",
		Leaders:                       []string{"lead-chat"},
		BackgroundSupervisor:          "bg-chat",
		BackgroundSupervisorMachineID: "server",
		ConversationTopicsContext:     new(true), // these tests cover the opt-in behaviour (#24589)
	}
	f.setSessions("server",
		proto.Session{MachineID: "server", SessionID: "main-chat", Assistant: true, Cwd: "/home/u/.persona/assistant"},
		proto.Session{MachineID: "server", SessionID: "lead-chat", Assistant: true, Cwd: "/home/u/.persona/assistant"},
		proto.Session{MachineID: "server", SessionID: "side-chat", Assistant: true, Cwd: "/home/u/.persona/assistant"},
		proto.Session{MachineID: "server", SessionID: "bg-chat", Assistant: true, Cwd: "/home/u/.persona/assistant"},
		proto.Session{MachineID: "server", SessionID: "health-chat", Assistant: true, Space: SpaceHealth, Cwd: "/home/u/.persona/health"},
		proto.Session{MachineID: "server", SessionID: "quiet-chat", Assistant: true, Space: "quiet", Cwd: "/home/u/.persona/tracks/quiet"},
	)
	st := &fakeTopicContextStore{
		Store:    &memStore{},
		logicals: map[[2]string]*db.LogicalConversation{},
		boards:   map[db.AssistantConversationTopicKey]*db.AssistantConversationTopicSnapshot{},
	}
	s := newServiceOn(t, f, st)
	s.live.mu.Lock()
	s.live.snap = &prompts.Snapshot{Now: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC), Zone: "UTC"}
	s.live.at = time.Now()
	s.live.mu.Unlock()
	return s, f, st
}

func addLogicalTopicBoard(st *fakeTopicContextStore, machine, space, logicalID string, aliasSession string, topics []db.AssistantConversationTopicRow) {
	lc := &db.LogicalConversation{MachineID: machine, SessionID: logicalID}
	st.logicals[[2]string{machine, logicalID}] = lc
	if aliasSession != "" {
		st.logicals[[2]string{machine, aliasSession}] = lc
	}
	key := db.AssistantConversationTopicKey{MachineID: machine, Space: space, LogicalConversationID: logicalID}
	st.boards[key] = &db.AssistantConversationTopicSnapshot{
		Board: db.AssistantConversationTopicBoardRow{
			LogicalConversationID: logicalID,
			MachineID:             machine,
			Space:                 space,
			Version:               1,
			Freshness:             "fresh",
			UpdatedAt:             time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
		},
		Topics: topics,
	}
}

func TestConversationTopicsContextEmptyAndDeletedZeroCost(t *testing.T) {
	ctx := context.Background()

	// 1. Store without conversationTopicContextStore emits nothing.
	fPlain := newFakeHub().withMachine()
	fPlain.settings = &Settings{MachineID: "server", Main: "main-chat", ConversationTopicsContext: new(true)}
	sPlain := newServiceOn(t, fPlain, &memStore{})
	sPlain.live.mu.Lock()
	sPlain.live.snap, sPlain.live.at = &prompts.Snapshot{Now: time.Now(), Zone: "UTC"}, time.Now()
	sPlain.live.mu.Unlock()
	if sec := sPlain.conversationTopicsSection(ctx, "server", "main-chat", ""); sec != "" {
		t.Fatalf("incapable store must emit empty section, got %q", sec)
	}

	// 2. Capable store with no board emits nothing.
	s, _, st := topicContextFixture(t, "zh-Hans")
	baseline := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"}).Text
	if strings.Contains(baseline, "当前对话议题") {
		t.Fatalf("chat without board must emit 0 bytes of topics, got:\n%s", baseline)
	}

	// 3. Board with only tombstoned (deleted) topics emits nothing (0 bytes).
	delAt := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	addLogicalTopicBoard(st, "server", "", "main-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "main-chat", ID: "t1", Title: "Deleted pending", Status: "needs_action", DeletedAt: &delAt, UpdatedAt: delAt},
		{LogicalConversationID: "main-chat", ID: "t2", Title: "Deleted resolved", Status: "resolved", Resolution: "Done", DeletedAt: &delAt, UpdatedAt: delAt},
	})
	withDeleted := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"}).Text
	if strings.Contains(withDeleted, "当前对话议题") || strings.Contains(withDeleted, "Deleted pending") {
		t.Fatalf("all-deleted board must emit 0 bytes, got:\n%s", withDeleted)
	}
}

func TestConversationTopicsContextIsolationAndCleanRound(t *testing.T) {
	ctx := context.Background()
	s, _, st := topicContextFixture(t, "English")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	// Main chat has its own topic; side chat has a different topic (and switched segment alias).
	addLogicalTopicBoard(st, "server", "", "main-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "main-chat", ID: "m1", Title: "Main secret pending", Status: "needs_action", UpdatedAt: now},
	})
	addLogicalTopicBoard(st, "server", "", "side-chat", "side-seg-2", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "side-chat", ID: "s1", Title: "Side own topic", Status: "needs_action", UpdatedAt: now},
	})
	// Health track chat has its own board in space "health", plus a decoy board in space "" for the same ID.
	addLogicalTopicBoard(st, "server", "health", "health-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "health-chat", ID: "h1", Title: "Health checkup follow-up", Status: "needs_action", UpdatedAt: now},
	})
	addLogicalTopicBoard(st, "server", "", "health-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "health-chat", ID: "h-main-decoy", Title: "Main space decoy", Status: "needs_action", UpdatedAt: now},
	})
	// Quiet track with Context="none" must stay empty even if a board exists.
	s.trackReg.mu.Lock()
	s.trackReg.list = append(s.builtinTracks(), trackEntry{
		Slug:   "quiet",
		Title:  "Quiet",
		Config: assistantwire.TrackKindConfig{Context: "none"},
	})
	s.trackReg.at = time.Now()
	s.trackReg.mu.Unlock()
	addLogicalTopicBoard(st, "server", "quiet", "quiet-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "quiet-chat", ID: "q1", Title: "Quiet board topic", Status: "needs_action", UpdatedAt: now},
	})
	// Background supervisor decoy board must never inject.
	addLogicalTopicBoard(st, "server", "", "bg-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "bg-chat", ID: "b1", Title: "Background decoy", Status: "needs_action", UpdatedAt: now},
	})

	// 1. Main chat sees only its own topic.
	mainCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"}).Text
	if !strings.Contains(mainCtx, "Main secret pending") {
		t.Fatalf("main chat missing own topic:\n%s", mainCtx)
	}
	for _, leak := range []string{"Side own topic", "Health checkup follow-up", "Quiet board topic"} {
		if strings.Contains(mainCtx, leak) {
			t.Fatalf("main chat leaked %q:\n%s", leak, mainCtx)
		}
	}

	// 2. Side chat (and its switched segment ID) sees only its own topic.
	sideCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "side-chat"}).Text
	if !strings.Contains(sideCtx, "Side own topic") || strings.Contains(sideCtx, "Main secret pending") {
		t.Fatalf("side chat isolation failed:\n%s", sideCtx)
	}
	if segSec := s.conversationTopicsSection(ctx, "server", "side-seg-2", ""); !strings.Contains(segSec, "Side own topic") {
		t.Fatalf("switched execution segment failed to resolve logical board: %q", segSec)
	}

	// 3. Health track conversation sees ONLY its own health-space board, never main-space decoy or main chat.
	healthCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "health-chat"}).Text
	if !strings.Contains(healthCtx, "Health checkup follow-up") {
		t.Fatalf("health track missing its own topic:\n%s", healthCtx)
	}
	for _, leak := range []string{"Main secret pending", "Main space decoy", "Side own topic"} {
		if strings.Contains(healthCtx, leak) {
			t.Fatalf("health track leaked %q:\n%s", leak, healthCtx)
		}
	}

	// 4. Track with context=none stays empty.
	quietCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "quiet-chat"}).Text
	if quietCtx != "" {
		t.Fatalf("track with context=none must stay empty, got:\n%s", quietCtx)
	}

	// 5. Unknown-space conversation (mainKnown == false) gets no topics.
	addLogicalTopicBoard(st, "server", "", "unknown-space-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "unknown-space-chat", ID: "u1", Title: "Unknown space decoy", Status: "needs_action", UpdatedAt: now},
	})
	unknownCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "unknown-space-chat"}).Text
	if strings.Contains(unknownCtx, "Unknown space decoy") {
		t.Fatalf("unknown-space session must not inject main-space topics:\n%s", unknownCtx)
	}

	// 6. Background supervisor gets no topics.
	bgCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "bg-chat"}).Text
	if strings.Contains(bgCtx, "Background decoy") {
		t.Fatalf("background supervisor must not inject topics:\n%s", bgCtx)
	}

	// 7. Granted cleanRound scheduled turn gets 0 topics even on a session that has a board.
	s.schedule().SchedState().Mu.Lock()
	if s.schedule().SchedState().Clean == nil {
		s.schedule().SchedState().Clean = map[string]string{}
	}
	s.schedule().SchedState().Clean["main-chat"] = "sched-task-1"
	s.schedule().SchedState().Mu.Unlock()
	cleanCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"}).Text
	if strings.Contains(cleanCtx, "Main secret pending") || strings.Contains(cleanCtx, "Conversation topics") {
		t.Fatalf("cleanRound must never inject conversation topics:\n%s", cleanCtx)
	}
	s.schedule().SchedState().Mu.Lock()
	delete(s.schedule().SchedState().Clean, "main-chat")
	s.schedule().SchedState().Mu.Unlock()

	// 8. Direction firstAfterClear turn gets no topics.
	clearCtx := context.WithValue(ctx, directionClearFirstTurnKey{}, true)
	afterClear := s.Context(clearCtx, ContextParams{MachineID: "server", SessionID: "main-chat"}).Text
	if strings.Contains(afterClear, "Main secret pending") {
		t.Fatalf("firstAfterClear must not inject conversation topics:\n%s", afterClear)
	}
}

func TestConversationTopicsContextFailOpenOnDBError(t *testing.T) {
	ctx := context.Background()
	s, _, st := topicContextFixture(t, "English")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	addLogicalTopicBoard(st, "server", "", "main-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "main-chat", ID: "m1", Title: "Pending work", Status: "needs_action", UpdatedAt: now},
	})

	// Error reading topic board: fail open, live snapshot still returned, no topics section, no fake empty state.
	st.topicsErr = errors.New("postgres temporarily unavailable")
	res := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"})
	if res.Text == "" {
		t.Fatal("DB error must not block live context snapshot")
	}
	if strings.Contains(res.Text, "Conversation topics") || strings.Contains(res.Text, "Pending work") {
		t.Fatalf("DB error must omit topics section without fabricating state:\n%s", res.Text)
	}

	// Error resolving logical conversation: same fail-open behavior.
	st.topicsErr = nil
	st.logicalErr = errors.New("logical lookup timeout")
	res = s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"})
	if res.Text == "" {
		t.Fatal("logical lookup error must not block live context snapshot")
	}
	if strings.Contains(res.Text, "Conversation topics") || strings.Contains(res.Text, "Pending work") {
		t.Fatalf("logical lookup error must omit topics section:\n%s", res.Text)
	}
}

func TestConversationTopicsContextCompactionRecoveryNoDuplication(t *testing.T) {
	ctx := context.Background()
	s, _, st := topicContextFixture(t, "English")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	addLogicalTopicBoard(st, "server", "", "main-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "main-chat", ID: "t1", Title: "Finalize travel itinerary", Status: "needs_action", UpdatedAt: now},
		{LogicalConversationID: "main-chat", ID: "t2", Title: "Book flight", Status: "resolved", Resolution: "Booked morning flight", UpdatedAt: now.Add(-time.Minute)},
	})

	// 1. Normal post-compaction turn (RecoveryOnly == false):
	//    Live snapshot carries the topics section; Recovery must NOT duplicate it.
	normal := s.Context(ctx, ContextParams{
		MachineID:  "server",
		SessionID:  "main-chat",
		RecoveryID: "chk-normal",
	})
	if !strings.Contains(normal.Text, "Finalize travel itinerary") || !strings.Contains(normal.Text, "Book flight — Booked morning flight") {
		t.Fatalf("live post-compaction snapshot missing topics:\n%s", normal.Text)
	}
	if normal.Recovery == "" {
		t.Fatal("expected compact recovery block on post-compaction turn")
	}
	if strings.Contains(normal.Recovery, "Finalize travel itinerary") || strings.Contains(normal.Recovery, "conversation/main-chat/topics") {
		t.Fatalf("normal post-compaction turn duplicated topics in compact recovery:\n%s", normal.Recovery)
	}

	// 2. Native mid-turn compaction hook (RecoveryOnly == true):
	//    No live snapshot is returned; Recovery carries bounded [state | conversation/main-chat/topics].
	hook := s.Context(ctx, ContextParams{
		MachineID:    "server",
		SessionID:    "main-chat",
		RecoveryID:   "chk-hook",
		RecoveryOnly: true,
	})
	if hook.Text != "" {
		t.Fatalf("RecoveryOnly must not return live snapshot text, got:\n%s", hook.Text)
	}
	unescaped := html.UnescapeString(hook.Recovery)
	if !strings.Contains(unescaped, "[state | conversation/main-chat/topics]") ||
		!strings.Contains(unescaped, "Finalize travel itinerary") ||
		!strings.Contains(unescaped, "Book flight — Booked morning flight") {
		t.Fatalf("RecoveryOnly hook missing bounded conversation topics state:\n%s", unescaped)
	}
	if len(hook.Recovery) > compactRecoveryBytes || !utf8.ValidString(hook.Recovery) {
		t.Fatalf("RecoveryOnly exceeded compact recovery budget: len=%d", len(hook.Recovery))
	}

	// 3. RecoveryOnly on DB failure still fails open and produces a valid recovery block without topics.
	st.topicsErr = errors.New("db down")
	hookErr := s.Context(ctx, ContextParams{
		MachineID:    "server",
		SessionID:    "main-chat",
		RecoveryID:   "chk-hook-err",
		RecoveryOnly: true,
	})
	if hookErr.Recovery == "" || strings.Contains(hookErr.Recovery, "conversation/main-chat/topics") {
		t.Fatalf("RecoveryOnly DB error must fail open cleanly:\n%s", hookErr.Recovery)
	}
}

func TestConversationTopicsSanitizeRecoverableFieldsAndReconcile(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	now := conversationTopicTestAt
	resolved := conversationTopicResolved{
		key: db.AssistantConversationTopicKey{
			MachineID:             "server",
			Space:                 "",
			LogicalConversationID: "conversation-a",
		},
	}
	existing := []db.AssistantConversationTopicRow{
		conversationTopicRow("existing-1", "Original title", "needs_action"),
	}
	history := conversationTopicHistory{
		items: []proto.Item{
			{ID: "item-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Topic one"},
			{ID: "item-2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "Topic two"},
			{ID: "item-3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Topic three"},
		},
		materials: []conversationTopicMaterial{
			{ItemID: "item-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Topic one"},
			{ItemID: "item-2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "Topic two"},
			{ItemID: "item-3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Topic three"},
		},
	}
	sourceIdx := newConversationTopicSourceIndex(existing, history)

	exact160 := strings.Repeat("a", conversationTopicTitleMaxRunes)
	overTitle := "  Verify\n" + strings.Repeat("议题描述", 50) + "  "
	overID := "topic_" + strings.Repeat("long_hallucinated_slug_", 5) // > 64 runes
	overResolution := strings.Repeat("详情", 600)                       // > 1000 runes
	overRef := strings.Repeat("r", conversationTopicRefMaxRunes+20)

	rawTopics := []conversationTopicModelTopic{
		{
			ID:           assistantwire.ConversationTopicID(overID),
			Title:        overTitle,
			Status:       "resolved",
			Resolution:   overResolution,
			SourceItemID: "m1",
		},
		{
			ID:                   "topic\nwith-newline",
			Title:                exact160,
			Status:               "handed_off",
			TodoID:               wireids.TodoID(overRef),
			TargetConversationID: wireids.ConversationID(overRef),
			SourceItemID:         "m2",
		},
		{
			ID:           "existing-1",
			Title:        strings.Repeat("x", conversationTopicTitleMaxRunes+40),
			Status:       "needs_action",
			SourceItemID: "m3",
		},
	}

	proposed, failCode, err := s.sanitizeConversationTopicProposals(ctx, resolved, sourceIdx, history, rawTopics, now)
	if err != nil || failCode != "" {
		t.Fatalf("sanitizeConversationTopicProposals failed: code=%q err=%v", failCode, err)
	}
	if len(proposed) != 3 {
		t.Fatalf("len(proposed) = %d, want 3", len(proposed))
	}

	// Over-long and control-char brand-new IDs are replaced with valid deterministic topic_<hash> IDs.
	for i := range 2 {
		if !strings.HasPrefix(proposed[i].ID, "topic_") || utf8.RuneCountInString(proposed[i].ID) > conversationTopicIDMaxRunes {
			t.Fatalf("proposed[%d].ID = %q, want valid deterministic topic id <= 64 runes", i, proposed[i].ID)
		}
	}
	// Existing stored topic keeps its original ID.
	if proposed[2].ID != "existing-1" {
		t.Fatalf("existing topic ID changed to %q", proposed[2].ID)
	}

	// Over-long multibyte title is collapsed to one line and clipped to <= 160 runes with ellipsis.
	if r := utf8.RuneCountInString(proposed[0].Title); r != conversationTopicTitleMaxRunes || !strings.HasSuffix(proposed[0].Title, "…") || strings.ContainsAny(proposed[0].Title, "\r\n") || !utf8.ValidString(proposed[0].Title) {
		t.Fatalf("sanitized over-long title invalid: runes=%d title=%q", r, proposed[0].Title)
	}
	// Exact 160-rune title stays intact without truncation.
	if proposed[1].Title != exact160 {
		t.Fatalf("exact 160-rune title was altered: len=%d", utf8.RuneCountInString(proposed[1].Title))
	}
	// Over-long resolution is clipped to <= 1000 runes with ellipsis.
	if r := utf8.RuneCountInString(proposed[0].Resolution); r != conversationTopicResolutionMaxRunes || !strings.HasSuffix(proposed[0].Resolution, "…") || !utf8.ValidString(proposed[0].Resolution) {
		t.Fatalf("sanitized over-long resolution invalid: runes=%d", r)
	}
	// Over-512-rune refs are cleared.
	if proposed[1].TodoID != "" || proposed[1].TargetConversationID != "" {
		t.Fatalf("oversized refs were not cleared: todo=%q target=%q", proposed[1].TodoID, proposed[1].TargetConversationID)
	}

	// Reconcile succeeds end-to-end without invalid topic id or title length errors.
	evidence := map[string]string{}
	for _, row := range proposed {
		evidence[row.ID] = "none"
	}
	reconciled, err := reconcileConversationTopicsWithRemovals(existing, proposed, nil, evidence)
	if err != nil {
		t.Fatalf("reconcileConversationTopicsWithRemovals failed after sanitize: %v", err)
	}
	if len(reconciled.topics) != 3 {
		t.Fatalf("reconciled topic count = %d, want 3", len(reconciled.topics))
	}
	// Unverified handed_off with cleared oversized refs demotes cleanly to needs_action.
	byID := map[string]db.AssistantConversationTopicRow{}
	for _, row := range reconciled.topics {
		byID[row.ID] = row
	}
	if byID[proposed[1].ID].Status != "needs_action" {
		t.Fatalf("unverified handed_off status = %q, want needs_action", byID[proposed[1].ID].Status)
	}
}

func TestConversationTopicsSanitizePartialInvalidItemsVsFailClosed(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	now := conversationTopicTestAt
	resolved := conversationTopicResolved{
		key: db.AssistantConversationTopicKey{
			MachineID:             "server",
			Space:                 "",
			LogicalConversationID: "conversation-a",
		},
	}
	ownerRow := conversationTopicRow("owner-1", "Owner pinned", "needs_action")
	ownerRow.UserOverride = true
	current := []db.AssistantConversationTopicRow{ownerRow}
	history := conversationTopicHistory{
		items: []proto.Item{
			{ID: "item-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "First task"},
			{ID: "item-2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "Second task"},
		},
		materials: []conversationTopicMaterial{
			{ItemID: "item-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "First task"},
			{ItemID: "item-2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "Second task"},
		},
	}
	sourceIdx := newConversationTopicSourceIndex(current, history)

	t.Run("partial unknown source_item_id skips bad item and keeps valid topics", func(t *testing.T) {
		raw := []conversationTopicModelTopic{
			{ID: "t1", Title: "Valid first", Status: "needs_action", SourceItemID: "m1"},
			{ID: "t2", Title: "Valid second", Status: "needs_action", SourceItemID: "m2"},
			{ID: "t-bad", Title: "Hallucinated source", Status: "needs_action", SourceItemID: "m52"},
		}
		proposed, failCode, err := s.sanitizeConversationTopicProposals(ctx, resolved, sourceIdx, history, raw, now)
		if err != nil || failCode != "" {
			t.Fatalf("partial invalid_source failed batch: code=%q err=%v", failCode, err)
		}
		if len(proposed) != 2 || proposed[0].ID != "t1" || proposed[1].ID != "t2" {
			t.Fatalf("proposed = %+v, want [t1 t2]", proposed)
		}
		if proposed[0].SourceItemID != "item-1" || proposed[1].SourceItemID != "item-2" {
			t.Fatalf("canonical sources = %q, %q", proposed[0].SourceItemID, proposed[1].SourceItemID)
		}
	})

	t.Run("one valid topic plus one bad source_item_id keeps the valid topic", func(t *testing.T) {
		raw := []conversationTopicModelTopic{
			{ID: "t1", Title: "Valid only", Status: "needs_action", SourceItemID: "m1"},
			{ID: "t-bad", Title: "Hallucinated source", Status: "needs_action", SourceItemID: "m52"},
		}
		proposed, failCode, err := s.sanitizeConversationTopicProposals(ctx, resolved, sourceIdx, history, raw, now)
		if err != nil || failCode != "" || len(proposed) != 1 || proposed[0].ID != "t1" {
			t.Fatalf("50/50 valid+invalid_source: proposed=%+v code=%q err=%v", proposed, failCode, err)
		}
	})

	t.Run("partial malformed items (empty title, invalid status, resolution-less resolved) skip bad items", func(t *testing.T) {
		raw := []conversationTopicModelTopic{
			{ID: "t1", Title: "Valid one", Status: "needs_action", SourceItemID: "m1"},
			{ID: "t2", Title: "Valid two", Status: "needs_action", SourceItemID: "m2"},
			{ID: "t-empty", Title: "   \n  ", Status: "needs_action", SourceItemID: "m1"},
			{ID: "t-status", Title: "Bad status", Status: "in_progress", SourceItemID: "m2"},
		}
		proposed, failCode, err := s.sanitizeConversationTopicProposals(ctx, resolved, sourceIdx, history, raw, now)
		if err != nil || failCode != "" {
			t.Fatalf("partial malformed items failed batch: code=%q err=%v", failCode, err)
		}
		if len(proposed) != 2 || proposed[0].ID != "t1" || proposed[1].ID != "t2" {
			t.Fatalf("proposed = %+v, want [t1 t2]", proposed)
		}

		// Resolution-less resolved topic is skipped when accompanied by a valid topic.
		rawResolved := []conversationTopicModelTopic{
			{ID: "t1", Title: "Valid one", Status: "needs_action", SourceItemID: "m1"},
			{ID: "t-no-res", Title: "Resolved without note", Status: "resolved", Resolution: "   ", SourceItemID: "m2"},
		}
		proposed2, failCode2, err2 := s.sanitizeConversationTopicProposals(ctx, resolved, sourceIdx, history, rawResolved, now)
		if err2 != nil || failCode2 != "" || len(proposed2) != 1 || proposed2[0].ID != "t1" {
			t.Fatalf("partial resolution-less resolved: proposed=%+v code=%q err=%v", proposed2, failCode2, err2)
		}
	})

	t.Run("all-invalid source_item_id fails closed even with owner-override echo", func(t *testing.T) {
		raw := []conversationTopicModelTopic{
			{ID: "owner-1", Title: "Owner echo", Status: "needs_action", SourceItemID: "m99"},
			{ID: "t-bad", Title: "Hallucinated source", Status: "needs_action", SourceItemID: "m52"},
		}
		_, failCode, err := s.sanitizeConversationTopicProposals(ctx, resolved, sourceIdx, history, raw, now)
		if err == nil || failCode != assistantwire.ConversationTopicInvalidSource {
			t.Fatalf("all-invalid batch = (code=%q, err=%v), want invalid_source error", failCode, err)
		}
	})

	t.Run("majority-corrupted batch fails closed instead of advancing watermark", func(t *testing.T) {
		raw := []conversationTopicModelTopic{
			{ID: "t1", Title: "One valid", Status: "needs_action", SourceItemID: "m1"},
			{ID: "t-bad-1", Title: "Bad source 1", Status: "needs_action", SourceItemID: "m52"},
			{ID: "t-bad-2", Title: "Bad source 2", Status: "needs_action", SourceItemID: "m53"},
		}
		_, failCode, err := s.sanitizeConversationTopicProposals(ctx, resolved, sourceIdx, history, raw, now)
		if err == nil || failCode != assistantwire.ConversationTopicInvalidSource {
			t.Fatalf("majority invalid_source batch = (code=%q, err=%v), want invalid_source error", failCode, err)
		}

		rawMalformed := []conversationTopicModelTopic{
			{ID: "t1", Title: "One valid", Status: "needs_action", SourceItemID: "m1"},
			{ID: "t-empty-1", Title: "", Status: "needs_action", SourceItemID: "m1"},
			{ID: "t-empty-2", Title: "   ", Status: "needs_action", SourceItemID: "m2"},
		}
		_, failCode2, err2 := s.sanitizeConversationTopicProposals(ctx, resolved, sourceIdx, history, rawMalformed, now)
		if err2 == nil || failCode2 != assistantwire.ConversationTopicReconcileFailed {
			t.Fatalf("majority malformed batch = (code=%q, err=%v), want reconcile error", failCode2, err2)
		}
	})

	t.Run("duplicate valid topic IDs still fail reconcile", func(t *testing.T) {
		raw := []conversationTopicModelTopic{
			{ID: "dup", Title: "First", Status: "needs_action", SourceItemID: "m1"},
			{ID: "dup", Title: "Second", Status: "needs_action", SourceItemID: "m2"},
		}
		proposed, failCode, err := s.sanitizeConversationTopicProposals(ctx, resolved, sourceIdx, history, raw, now)
		if err != nil || failCode != "" || len(proposed) != 2 {
			t.Fatalf("sanitize duplicate IDs = (%+v, %q, %v)", proposed, failCode, err)
		}
		if _, err := reconcileConversationTopicsWithRemovals(current, proposed, nil, map[string]string{"dup": "none"}); err == nil {
			t.Fatal("duplicate valid topic IDs must still fail reconcile")
		}
	})
}

func TestConversationTopicsRecoveryOnlyNonMainSpaceAndIsolation(t *testing.T) {
	ctx := context.Background()
	s, _, st := topicContextFixture(t, "English")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	// Main-space board for backward compatibility check.
	addLogicalTopicBoard(st, "server", "", "main-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "main-chat", ID: "m1", Title: "Main pending item", Status: "needs_action", UpdatedAt: now},
	})
	// Non-main space ("health") conversation with a switched segment alias AND a main-space decoy board.
	addLogicalTopicBoard(st, "server", SpaceHealth, "health-chat", "health-seg-2", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "health-chat", ID: "h1", Title: "Review lab results", Status: "needs_action", UpdatedAt: now},
	})
	addLogicalTopicBoard(st, "server", "", "health-chat", "health-seg-2", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "health-chat", ID: "h-decoy", Title: "Main space decoy for health", Status: "needs_action", UpdatedAt: now},
	})
	s.noteConversationSpaces(ctx, []db.ConversationSpace{
		{MachineID: "server", SessionID: "health-chat", Space: SpaceHealth},
	})

	// Non-main space ("health") todo worker session with compaction recovery budget AND a main-space decoy board.
	addLogicalTopicBoard(st, "server", SpaceHealth, "health-worker", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "health-worker", ID: "hw1", Title: "Track workout plan", Status: "needs_action", UpdatedAt: now},
	})
	addLogicalTopicBoard(st, "server", "", "health-worker", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "health-worker", ID: "hw-decoy", Title: "Main space decoy for worker", Status: "needs_action", UpdatedAt: now},
	})
	s.noteConversationSpaces(ctx, []db.ConversationSpace{
		{MachineID: "server", SessionID: "health-worker", Space: SpaceHealth},
	})
	s.todos.mu.Lock()
	s.todos.loaded = true
	s.todos.todos["todo-health"] = &Todo{
		ID:        "todo-health",
		Title:     "Health routine",
		Stage:     "develop",
		UpdatedAt: now,
		Agents:    []TodoAgent{{MachineID: "server", SessionID: "health-worker"}},
	}
	s.todos.activeBySession[[2]string{"server", "health-worker"}] = "todo-health"
	s.todos.mu.Unlock()

	// Track with context=none must omit topics even on RecoveryOnly hooks.
	s.trackReg.mu.Lock()
	s.trackReg.list = append(s.builtinTracks(), trackEntry{
		Slug:   "quiet",
		Title:  "Quiet",
		Config: assistantwire.TrackKindConfig{Context: "none"},
	})
	s.trackReg.at = time.Now()
	s.trackReg.mu.Unlock()
	addLogicalTopicBoard(st, "server", "quiet", "quiet-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "quiet-chat", ID: "q1", Title: "Quiet topic", Status: "needs_action", UpdatedAt: now},
	})
	// Unknown-space and background supervisor sessions must fail closed.
	addLogicalTopicBoard(st, "server", "", "unknown-space-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "unknown-space-chat", ID: "u1", Title: "Unknown space decoy", Status: "needs_action", UpdatedAt: now},
	})
	addLogicalTopicBoard(st, "server", "", "bg-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "bg-chat", ID: "b1", Title: "Background decoy", Status: "needs_action", UpdatedAt: now},
	})

	// 1. End-to-end RecoveryOnly Context() for a non-main space todo worker injects its health-space board, never the "" decoy.
	workerHook := s.Context(ctx, ContextParams{
		MachineID:    "server",
		SessionID:    "health-worker",
		RecoveryID:   "chk-health-worker",
		RecoveryOnly: true,
	})
	if workerHook.Text != "" {
		t.Fatalf("RecoveryOnly must not return live snapshot text, got:\n%s", workerHook.Text)
	}
	unescaped := html.UnescapeString(workerHook.Recovery)
	if !strings.Contains(unescaped, "[state | conversation/health-worker/topics]") ||
		!strings.Contains(unescaped, "Track workout plan") {
		t.Fatalf("non-main space RecoveryOnly hook missing health-space topics:\n%s", unescaped)
	}
	if strings.Contains(unescaped, "Main space decoy for worker") || strings.Contains(unescaped, "Main pending item") {
		t.Fatalf("non-main space RecoveryOnly hook leaked main-space board:\n%s", unescaped)
	}

	// 2. Direct conversationTopicsRecoveryEntry hits non-main space via noted/listed session, Cwd, and switched segment alias.
	for _, tc := range []struct {
		name string
		p    ContextParams
	}{
		{"noted/listed session", ContextParams{MachineID: "server", SessionID: "health-chat"}},
		{"cwd fallback", ContextParams{MachineID: "server", SessionID: "health-seg-2", Cwd: "/home/u/.persona/health"}},
		{"switched segment via logicalConversationSpace", ContextParams{MachineID: "server", SessionID: "health-seg-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry, ok := s.conversationTopicsRecoveryEntry(ctx, tc.p)
			if !ok {
				t.Fatalf("expected health-space recovery entry for %+v", tc.p)
			}
			if entry.Source != "conversation/health-chat/topics" || !strings.Contains(entry.Text, "Review lab results") {
				t.Fatalf("unexpected recovery entry: %+v", entry)
			}
			if strings.Contains(entry.Text, "Main space decoy for health") {
				t.Fatalf("recovery entry leaked main-space decoy: %+v", entry)
			}
		})
	}

	// 3. Main space stays backward compatible.
	mainEntry, ok := s.conversationTopicsRecoveryEntry(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"})
	if !ok || mainEntry.Source != "conversation/main-chat/topics" || !strings.Contains(mainEntry.Text, "Main pending item") {
		t.Fatalf("main-space recovery entry = (%+v, %v)", mainEntry, ok)
	}

	// 4. context=none track, unknown space, and background supervisor fail closed.
	for _, tc := range []struct {
		name    string
		session string
	}{
		{"context=none track", "quiet-chat"},
		{"unknown space", "unknown-space-chat"},
		{"background supervisor", "bg-chat"},
	} {
		if entry, ok := s.conversationTopicsRecoveryEntry(ctx, ContextParams{MachineID: "server", SessionID: tc.session}); ok {
			t.Fatalf("%s must not inject recovery topics, got %+v", tc.name, entry)
		}
	}
}

// TestConversationTopicsContextSettingGatesInjection: the topics section and the RecoveryOnly topics entry reach the
// model only while assistant.conversation_topics_context is on (#24589). Unset is off.
func TestConversationTopicsContextSettingGatesInjection(t *testing.T) {
	ctx := t.Context()
	s, _, st := topicContextFixture(t, "English")
	const title = "Finalize travel itinerary"
	addLogicalTopicBoard(st, "server", "", "main-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "main-chat", ID: "t1", Title: title, Status: "needs_action", UpdatedAt: conversationTopicTestAt},
	})
	for _, tc := range []struct {
		name  string
		value *bool
	}{{"unset", nil}, {"false", new(false)}, {"true", new(true)}} {
		t.Run(tc.name, func(t *testing.T) {
			setSettings(t, s, func(v *Settings) { v.ConversationTopicsContext = tc.value })
			want := tc.value != nil && *tc.value
			p := ContextParams{MachineID: "server", SessionID: "main-chat"}
			text := s.Context(ctx, p).Text
			heading := strings.Contains(text, "Conversation topics") || strings.Contains(text, "当前对话议题")
			if heading != want || strings.Contains(text, title) != want {
				t.Fatalf("want topics in live context = %t, got:\n%s", want, text)
			}
			if _, ok := s.conversationTopicsRecoveryEntry(ctx, p); ok != want {
				t.Fatalf("topics recovery entry present = %t, want %t", ok, want)
			}
			p.RecoveryID, p.RecoveryOnly = "chk-"+tc.name, true
			recovery := html.UnescapeString(s.Context(ctx, p).Recovery)
			if recovery == "" || strings.Contains(recovery, "conversation/main-chat/topics") != want ||
				(want && !strings.Contains(recovery, "[state | conversation/main-chat/topics]")) {
				t.Fatalf("want topics in RecoveryOnly block = %t, got:\n%s", want, recovery)
			}
		})
	}
}
