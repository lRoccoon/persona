package strength

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestToolPlanDraftCanBeConfirmedAndReplayed(t *testing.T) {
	ctx := t.Context()
	store, _, sdkHub := newStrengthRecordStore(t)
	bench := recordTestExercise(t, store, "Bench press")
	squat := recordTestExercise(t, store, "Back squat")
	projector := &recordingProjector{}
	options := Options{
		Store: store, Clock: newTestClock(recordNow), Location: time.FixedZone("UTC-12", -12*60*60), Cards: projector,
	}
	st, err := New(options)
	if err != nil {
		t.Fatal(err)
	}

	zero := 0.0 // The host tool schema requires weight, even for plans.
	outcome, err := st.ToolAction(ctx, ToolRequest{Action: "draft", Plan: true, Sets: []ToolSet{
		{Exercise: string(bench.ID), Weight: &zero, Reps: 8},
		{Exercise: string(bench.ID), Weight: &zero, Reps: 8},
		{Exercise: string(squat.ID), Weight: &zero, Reps: 10},
		{Exercise: string(bench.ID), Weight: &zero, Reps: 8},
		{Exercise: string(bench.ID), Weight: &zero, Reps: 5},
	}}, "conv-1", "en")
	if err != nil {
		t.Fatal(err)
	}
	page := renderToolDraftPage(t, st, outcome.Draft)
	wantRows := []string{"Bench press 2 × 8 reps", "Back squat 1 × 10 reps", "Bench press 1 × 8 reps", "Bench press 1 × 5 reps"}
	if got := toolDraftRows(page, "draft-plan"); !slices.Equal(got, wantRows) {
		t.Errorf("confirmation rows = %q, want %q", got, wantRows)
	}
	assertToolDraftSetCount(t, outcome, 5)
	shown, err := st.ToolAction(ctx, ToolRequest{Action: "show", ID: outcome.Draft.DraftID}, "conv-1", "en")
	if err != nil {
		t.Fatal(err)
	}
	assertToolDraftSetCount(t, shown, 5)

	first := actionOK(t, ctx, st, "en", page.State, "draft.settle", nil, writeAccess())

	// A lost response is retried with the original confirmation state.
	options.Store = NewRecordStore(sdkHub)
	restarted, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	retry := actionOK(t, ctx, restarted, "en", page.State, "draft.settle", nil, writeAccess())
	if retry.Toast == "" || retry.Toast != first.Toast {
		t.Fatalf("retry feedback = %q, original = %q", retry.Toast, first.Toast)
	}
	if count := projector.count(); count != 2 {
		t.Fatalf("got %d card projections, want one per confirmation response", count)
	}
	receipt := projector.calls[0].Receipt
	if receipt == nil || receipt.PlanID == "" || receipt.WorkoutID != "" || len(receipt.SetIDs) != 0 {
		t.Fatalf("plan confirmation receipt = %+v", receipt)
	}
	if replayed := projector.calls[1].Receipt; !reflect.DeepEqual(replayed, receipt) {
		t.Fatalf("retry receipt = %+v, original = %+v", replayed, receipt)
	}
	entries := []PlanEntry{
		{ExerciseID: bench.ID, Sets: 2, Reps: 8}, {ExerciseID: squat.ID, Sets: 1, Reps: 10},
		{ExerciseID: bench.ID, Sets: 1, Reps: 8}, {ExerciseID: bench.ID, Sets: 1, Reps: 5},
	}
	plans, err := restarted.Plans(ctx)
	wantDay := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	if err != nil || len(plans) != 1 || plans[0].ID != receipt.PlanID || plans[0].Revision != 1 ||
		!plans[0].Day.Equal(wantDay) || !slices.Equal(plans[0].Entries, entries) {
		t.Fatalf("Plans after retry = %+v, err = %v", plans, err)
	}
}

func TestToolPlanDraftInputValidation(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	weight := 45.0
	cases := []struct {
		name string
		set  ToolSet
		hint string
	}{
		{"target weight", ToolSet{Exercise: "ex-bench", Reps: 8, Weight: &weight}, "Use weight 0"},
		{"warmup", ToolSet{Exercise: "ex-bench", Reps: 8, Warmup: true}, "leave warmup and at unset"},
		{"timestamp", ToolSet{Exercise: "ex-bench", Reps: 8, At: &testNow}, "leave warmup and at unset"},
		{"invalid reps", ToolSet{Exercise: "ex-bench", Reps: 0}, "invalid plan"},
		{"unknown exercise", ToolSet{Exercise: "ex-missing", Reps: 8}, "invalid plan"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := env.strength.ToolAction(ctx, ToolRequest{Action: "draft", Plan: true, Sets: []ToolSet{tc.set}}, "conv-1", "en")
			if !errors.Is(err, ErrInvalidPlan) || !strings.Contains(err.Error(), tc.hint) {
				t.Fatalf("error = %v, want invalid plan with hint %q", err, tc.hint)
			}
		})
	}
	if drafts, err := env.strength.OpenDrafts(ctx); err != nil || len(drafts) != 0 {
		t.Fatalf("invalid inputs left open drafts: %+v, err = %v", drafts, err)
	}

	// Plan entries need neither a weight value nor an exercise weight rule.
	out, err := env.strength.ToolAction(ctx, ToolRequest{Action: "draft", Plan: true, Sets: []ToolSet{
		{Exercise: " EX-BENCH ", Reps: 8},
	}}, "conv-1", "en")
	if err != nil {
		t.Fatal(err)
	}
	page := renderToolDraftPage(t, env.strength, out.Draft)
	if got := toolDraftRows(page, "draft-plan"); !slices.Equal(got, []string{"Bench press 1 × 8 reps"}) {
		t.Fatalf("weightless confirmation rows = %q", got)
	}
}

func TestToolShowsStoredEmptyPlanDraft(t *testing.T) {
	ctx := t.Context()
	store, _, _ := newStrengthRecordStore(t)
	bench := recordTestExercise(t, store, "Bench press")
	st, err := New(Options{Store: store, Clock: newTestClock(recordNow), Location: time.UTC})
	if err != nil {
		t.Fatal(err)
	}

	// Seed the payload that the tool used to persist for a plan draft.
	card := CardReference{ID: "card-empty-plan", ConversationID: "conv-1", Version: 1, Revision: 1}
	old := recordTestDraft("draft-empty-plan", DraftPlan, card, DraftBody{
		Sets: []DraftSet{{ExerciseID: bench.ID, WeightKg: 45, Reps: 8}},
	})
	old.PlanDay = &recordNow
	if _, err := store.CreateDraft(ctx, old); err != nil {
		t.Fatal(err)
	}
	shown, err := st.ToolAction(ctx, ToolRequest{Action: "show", ID: string(old.ID)}, card.ConversationID, "en")
	if err != nil {
		t.Fatal(err)
	}
	assertToolDraftSetCount(t, shown, 0)
	page := renderToolDraftPage(t, st, shown.Draft)
	if items := toolDraftSection(page, "draft-plan"); len(items) != 1 || items[0].Text != "No planned exercises." {
		t.Fatalf("empty plan section = %+v", items)
	}
	req := pageRequest("en", page.State, writeAccess())
	req.Action = "draft.settle"
	_, err = st.Action(ctx, req)
	var invalid *ext.Error
	if !errors.As(err, &invalid) || invalid.Code != "invalid_params" {
		t.Fatalf("empty plan confirmation error = %v", err)
	}
	if plans, err := st.Plans(ctx); err != nil || len(plans) != 0 {
		t.Fatalf("empty draft saved a plan: %+v, err = %v", plans, err)
	}
	actionOK(t, ctx, st, "en", page.State, "draft.discard", nil, writeAccess())
}

func TestToolWorkoutDraftStillSavesSets(t *testing.T) {
	ctx := t.Context()
	store, _, _ := newStrengthRecordStore(t)
	bench := recordTestExercise(t, store, "Bench press")
	projector := &recordingProjector{}
	st, err := New(Options{Store: store, Clock: newTestClock(recordNow), Location: time.UTC, Cards: projector})
	if err != nil {
		t.Fatal(err)
	}

	weight, at := 42.5, recordNow.Add(-time.Hour)
	out, err := st.ToolAction(ctx, ToolRequest{Action: "draft", Sets: []ToolSet{
		{Exercise: string(bench.ID), Weight: &weight, Reps: 5, Warmup: true, At: &at},
	}}, "conv-1", "en")
	if err != nil {
		t.Fatal(err)
	}
	page := renderToolDraftPage(t, st, out.Draft)
	if got := toolDraftRows(page, "draft-sets"); !slices.Equal(got, []string{"Bench press 42.5 kg × 5"}) {
		t.Fatalf("workout confirmation rows = %q", got)
	}
	actionOK(t, ctx, st, "en", page.State, "draft.settle", nil, writeAccess())
	if count := projector.count(); count != 1 {
		t.Fatalf("got %d card projections, want one", count)
	}
	receipt := projector.calls[0].Receipt
	if receipt == nil || receipt.PlanID != "" || receipt.WorkoutID == "" || len(receipt.SetIDs) != 1 {
		t.Fatalf("workout confirmation receipt = %+v", receipt)
	}
	workout, sets, err := st.Workout(ctx, receipt.WorkoutID)
	if err != nil || workout == nil || len(sets) != 1 || sets[0].ID != receipt.SetIDs[0] ||
		sets[0].ExerciseID != bench.ID || sets[0].WeightKg != weight || sets[0].Reps != 5 || !sets[0].Warmup || !sets[0].At.Equal(at) {
		t.Fatalf("workout = %+v, sets = %+v, err = %v", workout, sets, err)
	}
}

func renderToolDraftPage(t *testing.T, st *Strength, draft *ToolDraftView) *wire.View {
	t.Helper()
	if draft == nil || draft.View == nil {
		t.Fatal("tool returned no draft card")
	}
	actions := wire.Actions(draft.View)
	if len(actions) != 1 || actions[0].ID != "draft.open" || actions[0].Push == nil {
		t.Fatal("draft card must open the confirmation page")
	}
	page := renderOK(t, t.Context(), st, "en", actions[0].Push.State, writeAccess())
	if !slices.Contains(allActionIDs(page), "draft.settle") {
		t.Fatal("draft page has no confirmation action")
	}
	return page
}

func toolDraftRows(view *wire.View, sectionKey string) []string {
	var rows []string
	for _, item := range toolDraftSection(view, sectionKey) {
		if item.Type == "row" {
			rows = append(rows, item.Title+" "+item.Value)
		}
	}
	return rows
}

func toolDraftSection(view *wire.View, key string) []wire.Component {
	for _, section := range view.Sections {
		if section.Key == key {
			return section.Items
		}
	}
	return nil
}

func assertToolDraftSetCount(t *testing.T, outcome ToolOutcome, want int) {
	t.Helper()
	data, ok := outcome.Data.(map[string]any)
	if !ok || data["sets"] != want {
		t.Fatalf("tool result = %+v, want %d sets", outcome.Data, want)
	}
}
