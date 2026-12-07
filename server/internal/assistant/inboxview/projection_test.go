package inboxview_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestProjectItemLifecycleMetadataAndDeduplication(t *testing.T) {
	ref := w.ExternalRef{
		Provider:  "lark",
		Channel:   "1",
		Container: w.ExternalRefNode{Kind: "chat", ID: "oc_proj"},
		Item:      w.ExternalRefNode{Kind: "thread", ID: "omt_proj"},
	}
	path, err := externalbindingadapt.Path(ref)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	hints := inboxview.Hints{
		"item-1": inboxview.NewItem(path, "task-forward-only", "task-agent-only"),
		"item-2": inboxview.NewItem(nil, "task-multisource", "task-multisource"),
	}
	rows := []db.InboxTodoLink{
		// item-1: suggested judge link, confirmed url link, unsuppressed backlink, and tombstoned backlink.
		{InboxItem: "item-1", Todo: "task-suggested", LinkID: "link_sugg", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceMedium},
		{InboxItem: "item-1", Todo: "task-url", LinkID: "link_url", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceURL},
		{InboxItem: "item-1", Todo: "task-backlink", Backlink: true, State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourcePlan},
		{InboxItem: "item-1", Todo: "task-ghost", Backlink: true, State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourcePlan},
		{InboxItem: "item-1", Todo: "task-ghost", LinkID: "link_ghost_rej", State: db.TaskLinkStateRejected, SourceKind: db.TaskLinkSourceManual, RejectedAt: &now},
		// item-2: multi-source coexistence for same (task_id, inbox_item_id): suggested + confirmed + backlink + forward + agent.
		// Regardless of row order, confirmed task_links row wins with its governed metadata and is emitted once.
		{InboxItem: "item-2", Todo: "task-multisource", LinkID: "link_ms_sugg", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceLow},
		{InboxItem: "item-2", Todo: "task-multisource", LinkID: "link_ms_conf", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceHandoff},
		{InboxItem: "item-2", Todo: "task-multisource", Backlink: true, State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourcePlan},
		// item-2: duplicate suggested rows pick higher confidence deterministically.
		{InboxItem: "item-2", Todo: "task-dup-sugg", LinkID: "link_low", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceLow},
		{InboxItem: "item-2", Todo: "task-dup-sugg", LinkID: "link_high", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceHigh},
		// item-2: confirmed + rejected row for same pair fails closed and suppresses everything item-level.
		{InboxItem: "item-2", Todo: "task-conflict-rej", LinkID: "link_cr_conf", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual},
		{InboxItem: "item-2", Todo: "task-conflict-rej", LinkID: "link_cr_rej", State: db.TaskLinkStateRejected, SourceKind: db.TaskLinkSourceManual, RejectedAt: &now},
		{InboxItem: "item-2", Todo: "task-conflict-rej", Backlink: true, State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourcePlan},
	}
	summaries := map[string]w.TaskSummary{
		"task-entity":       {ID: "task-entity", Title: "Entity task", Phase: w.CoreTaskPhaseWorking},
		"task-suggested":    {ID: "task-suggested", Title: "Suggested task", Phase: w.CoreTaskPhaseIdle},
		"task-url":          {ID: "task-url", Title: "URL task", Phase: w.CoreTaskPhaseIdle},
		"task-backlink":     {ID: "task-backlink", Title: "Backlink task", Phase: w.CoreTaskPhaseIdle},
		"task-ghost":        {ID: "task-ghost", Title: "Ghost task", Phase: w.CoreTaskPhaseIdle},
		"task-forward-only": {ID: "task-forward-only", Title: "Forward task", Phase: w.CoreTaskPhaseIdle},
		"task-agent-only":   {ID: "task-agent-only", Title: "Agent task", Phase: w.CoreTaskPhaseIdle},
		"task-multisource":  {ID: "task-multisource", Title: "Multi-source task", Phase: w.CoreTaskPhaseIdle},
		"task-dup-sugg":     {ID: "task-dup-sugg", Title: "Dup suggested task", Phase: w.CoreTaskPhaseIdle},
		"task-conflict-rej": {ID: "task-conflict-rej", Title: "Conflict rejected", Phase: w.CoreTaskPhaseIdle},
	}

	got, err := inboxview.Project(
		t.Context(), i18n.En, []string{"item-1", "item-2"}, hints,
		func(context.Context, []string) ([]db.InboxTodoLink, error) { return rows, nil },
		func(context.Context, []w.ExternalRef) ([]w.ExternalBindingMatch, error) {
			return []w.ExternalBindingMatch{{BindingID: "bind_live", ExternalRef: ref, TargetKind: w.ExternalTargetTodo, TargetID: "task-entity"}}, nil
		},
		func(context.Context, map[string]bool, map[string]bool) (inboxview.TaskBatch, error) {
			return inboxview.NewTaskBatch(summaries, nil), nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	wantItem1 := []w.InboxLinkedTask{
		{ID: "task-agent-only", Title: "Agent task", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaAgent, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceManual, StatusLine: "Idle"},
		{ID: "task-backlink", Title: "Backlink task", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaLink, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourcePlan, StatusLine: "Idle"},
		{ID: "task-entity", Title: "Entity task", Phase: w.CoreTaskPhaseWorking, Via: w.InboxTaskViaEntity, BindingID: "bind_live", Following: true, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceBinding, StatusLine: "Working"},
		{ID: "task-forward-only", Title: "Forward task", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaForward, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceForward, StatusLine: "Idle"},
		{ID: "task-suggested", Title: "Suggested task", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaLink, LinkID: "link_sugg", LinkState: w.TaskLinkStateSuggested, SourceKind: w.TaskLinkSourceJudge, Confidence: w.TaskLinkConfidenceMedium, StatusLine: "Idle"},
		{ID: "task-url", Title: "URL task", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaLink, LinkID: "link_url", LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceURL, StatusLine: "Idle"},
	}
	if !reflect.DeepEqual(got["item-1"].LinkedTasks, wantItem1) {
		t.Fatalf("item-1 linked_tasks:\ngot  %+v\nwant %+v", got["item-1"].LinkedTasks, wantItem1)
	}

	wantItem2 := []w.InboxLinkedTask{
		{ID: "task-dup-sugg", Title: "Dup suggested task", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaLink, LinkID: "link_high", LinkState: w.TaskLinkStateSuggested, SourceKind: w.TaskLinkSourceJudge, Confidence: w.TaskLinkConfidenceHigh, StatusLine: "Idle"},
		{ID: "task-multisource", Title: "Multi-source task", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaLink, LinkID: "link_ms_conf", LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceHandoff, StatusLine: "Idle"},
	}
	if !reflect.DeepEqual(got["item-2"].LinkedTasks, wantItem2) {
		t.Fatalf("item-2 linked_tasks:\ngot  %+v\nwant %+v", got["item-2"].LinkedTasks, wantItem2)
	}
}

func TestProjectItemStrictConfirmedPrecedenceAndUnknownStateFilter(t *testing.T) {
	ref := w.ExternalRef{
		Provider:  "lark",
		Channel:   "1",
		Container: w.ExternalRefNode{Kind: "chat", ID: "oc_prec"},
		Item:      w.ExternalRefNode{Kind: "thread", ID: "omt_prec"},
	}
	path, err := externalbindingadapt.Path(ref)
	if err != nil {
		t.Fatal(err)
	}
	hints := inboxview.Hints{
		"item-prec": inboxview.NewItem(path, "task-fwd-and-sugg", "task-agent-and-sugg"),
	}
	rows := []db.InboxTodoLink{
		// Suggested rows coexisting with confirmed backlink / forward / agent must NEVER downgrade them to suggested.
		{InboxItem: "item-prec", Todo: "task-backlink-and-sugg", LinkID: "link_bl_sugg", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceHigh},
		{InboxItem: "item-prec", Todo: "task-backlink-and-sugg", Backlink: true, State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourcePlan},
		{InboxItem: "item-prec", Todo: "task-fwd-and-sugg", LinkID: "link_fwd_sugg", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceHigh},
		{InboxItem: "item-prec", Todo: "task-agent-and-sugg", LinkID: "link_ag_sugg", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceHigh},
		// Live entity binding coexisting with both suggested and confirmed task_links deduplicates to the entity binding.
		{InboxItem: "item-prec", Todo: "task-entity-sugg", LinkID: "link_ent_sugg", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceHigh},
		{InboxItem: "item-prec", Todo: "task-entity-conf", LinkID: "link_ent_conf", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual},
		// Unknown / corrupted state rows are filtered out completely and never projected;
		// empty legacy state rows default to confirmed for backward compatibility.
		{InboxItem: "item-prec", Todo: "task-unknown-state", LinkID: "link_bad", State: "bogus_state", SourceKind: db.TaskLinkSourceJudge},
		{InboxItem: "item-prec", Todo: "task-archived-state", LinkID: "link_arch", State: "archived", SourceKind: db.TaskLinkSourceJudge},
		{InboxItem: "item-prec", Todo: "task-legacy-empty", LinkID: "link_legacy_empty", State: "", SourceKind: ""},
		// Pure suggested link without any confirmed source remains projected as suggested.
		{InboxItem: "item-prec", Todo: "task-pure-sugg", LinkID: "link_pure", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceLow},
	}
	summaries := map[string]w.TaskSummary{
		"task-backlink-and-sugg": {ID: "task-backlink-and-sugg", Title: "Backlink beats suggested", Phase: w.CoreTaskPhaseIdle},
		"task-fwd-and-sugg":      {ID: "task-fwd-and-sugg", Title: "Forward beats suggested", Phase: w.CoreTaskPhaseIdle},
		"task-agent-and-sugg":    {ID: "task-agent-and-sugg", Title: "Agent beats suggested", Phase: w.CoreTaskPhaseIdle},
		"task-entity-sugg":       {ID: "task-entity-sugg", Title: "Entity beats suggested", Phase: w.CoreTaskPhaseWorking},
		"task-entity-conf":       {ID: "task-entity-conf", Title: "Entity beats confirmed", Phase: w.CoreTaskPhaseWorking},
		"task-unknown-state":     {ID: "task-unknown-state", Title: "Unknown state", Phase: w.CoreTaskPhaseIdle},
		"task-archived-state":    {ID: "task-archived-state", Title: "Archived state", Phase: w.CoreTaskPhaseIdle},
		"task-legacy-empty":      {ID: "task-legacy-empty", Title: "Legacy empty state", Phase: w.CoreTaskPhaseIdle},
		"task-pure-sugg":         {ID: "task-pure-sugg", Title: "Pure suggested", Phase: w.CoreTaskPhaseIdle},
	}
	var requestedIDs map[string]bool
	got, err := inboxview.Project(
		t.Context(), i18n.En, []string{"item-prec"}, hints,
		func(context.Context, []string) ([]db.InboxTodoLink, error) { return rows, nil },
		func(context.Context, []w.ExternalRef) ([]w.ExternalBindingMatch, error) {
			return []w.ExternalBindingMatch{
				{BindingID: "bind_sugg", ExternalRef: ref, TargetKind: w.ExternalTargetTodo, TargetID: "task-entity-sugg"},
				{BindingID: "bind_conf", ExternalRef: ref, TargetKind: w.ExternalTargetTodo, TargetID: "task-entity-conf"},
			}, nil
		},
		func(_ context.Context, ids, _ map[string]bool) (inboxview.TaskBatch, error) {
			requestedIDs = ids
			return inboxview.NewTaskBatch(summaries, nil), nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if requestedIDs["task-unknown-state"] || requestedIDs["task-archived-state"] {
		t.Fatalf("unknown-state task links should not trigger summary lookup: %+v", requestedIDs)
	}
	want := []w.InboxLinkedTask{
		{ID: "task-agent-and-sugg", Title: "Agent beats suggested", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaAgent, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceManual, StatusLine: "Idle"},
		{ID: "task-backlink-and-sugg", Title: "Backlink beats suggested", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaLink, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourcePlan, StatusLine: "Idle"},
		{ID: "task-entity-conf", Title: "Entity beats confirmed", Phase: w.CoreTaskPhaseWorking, Via: w.InboxTaskViaEntity, BindingID: "bind_conf", Following: true, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceBinding, StatusLine: "Working"},
		{ID: "task-entity-sugg", Title: "Entity beats suggested", Phase: w.CoreTaskPhaseWorking, Via: w.InboxTaskViaEntity, BindingID: "bind_sugg", Following: true, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceBinding, StatusLine: "Working"},
		{ID: "task-fwd-and-sugg", Title: "Forward beats suggested", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaForward, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceForward, StatusLine: "Idle"},
		{ID: "task-legacy-empty", Title: "Legacy empty state", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaLink, LinkID: "link_legacy_empty", LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceManual, StatusLine: "Idle"},
		{ID: "task-pure-sugg", Title: "Pure suggested", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaLink, LinkID: "link_pure", LinkState: w.TaskLinkStateSuggested, SourceKind: w.TaskLinkSourceJudge, Confidence: w.TaskLinkConfidenceLow, StatusLine: "Idle"},
	}
	if !reflect.DeepEqual(got["item-prec"].LinkedTasks, want) {
		t.Fatalf("strict precedence projection mismatch:\ngot  %+v\nwant %+v", got["item-prec"].LinkedTasks, want)
	}
}
