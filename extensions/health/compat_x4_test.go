package main

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthtest"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

const x4Installation = "install-x4"

type x4Env struct {
	svc      *service
	store    *compatFakeIntakeStore
	mem      *strength.MemoryStore
	devices  *devices.Devices
	devStore *devices.MemoryStore
	delivery *fakeTellDelivery
}

type fakeTellDelivery struct {
	mu    sync.Mutex
	calls int
}

func (f *fakeTellDelivery) DeliverTell(_ context.Context, cmd devices.TellDeliveryCommand) (devices.TellDeliveryResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return devices.TellDeliveryResult{Accepted: true, DeliveryID: "delivery-" + cmd.TellID}, nil
}

func (f *fakeTellDelivery) TellDeliveryReceipt(context.Context, string) (devices.TellDeliveryReceipt, bool, error) {
	return devices.TellDeliveryReceipt{}, false, nil
}

func (f *fakeTellDelivery) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func newX4Env(t *testing.T) *x4Env {
	t.Helper()
	clock := healthtest.NewClock(fixedNow)
	store := newCompatFakeStore()
	in, err := intake.New(intake.Options{Store: store, Clock: clock, Location: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	// Enable every known item, including strength, for the tool tests.
	if _, err := in.SaveItems(t.Context(), 0, []intake.ItemID{
		intake.ItemWater, intake.ItemProtein, intake.ItemActivity, intake.ItemTrends, intake.ItemStrength,
	}); err != nil {
		t.Fatal(err)
	}

	mem := strength.NewMemoryStore()
	catalog := strength.NewStaticCatalog()
	st, err := strength.New(strength.Options{
		Store: mem, Catalog: catalog, Media: strength.NewDiagramMedia(catalog, nil, nil),
		Clock: clock, Location: time.UTC, Locale: "en",
	})
	if err != nil {
		t.Fatal(err)
	}

	devStore := devices.NewMemoryStore()
	delivery := &fakeTellDelivery{}
	d, err := devices.New(devices.Options{
		Store: devStore, Delivery: delivery, Clock: clock, InstallationID: x4Installation,
	})
	if err != nil {
		t.Fatal(err)
	}

	registry := healthapi.NewRegistry()
	registry.Replace(in.Feature())
	svc := newService(Options{
		Registry: registry, Clock: clock, Intake: in, Strength: st, Devices: d,
	})
	svc.setHostInstallation(x4Installation)
	return &x4Env{svc: svc, store: store, mem: mem, devices: d, devStore: devStore, delivery: delivery}
}

func x4Post(t *testing.T, svc *service, path, body string) (int, map[string]any, string) {
	t.Helper()
	rec := compatTestRequest(t, svc.compatHTTP(), http.MethodPost, path, body, nil)
	var decoded map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &decoded)
	return rec.Code, decoded, rec.Body.String()
}

func x4ToolBody(action string, args any, conversation string) string {
	b, _ := json.Marshal(map[string]any{
		"action":          action,
		"args":            args,
		"conversation_id": conversation,
		"locale":          "en",
	})
	return string(b)
}

func x4ResultString(t *testing.T, body map[string]any) string {
	t.Helper()
	result, ok := body["result"].(string)
	if !ok {
		t.Fatalf("missing string result: %#v", body)
	}
	return result
}

func x4ResultJSON(t *testing.T, body map[string]any, dst any) {
	t.Helper()
	if err := json.Unmarshal([]byte(x4ResultString(t, body)), dst); err != nil {
		t.Fatalf("result is not JSON: %v: %s", err, x4ResultString(t, body))
	}
}

func x4CreateExercise(t *testing.T, env *x4Env) string {
	t.Helper()
	code, body, raw := x4Post(t, env.svc, compatToolsStrengthPath, x4ToolBody("create", map[string]any{
		"name":        "Bench Press",
		"equipment":   "barbell",
		"weight_rule": "with_bar",
		"primary":     []string{"chest"},
	}, "conv-1"))
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("create exercise code=%d body=%s", code, raw)
	}
	var created map[string]any
	x4ResultJSON(t, body, &created)
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("created exercise id missing: %s", raw)
	}
	return id
}

func x4AssertHomeInvalidations(t *testing.T, host *exttest.Host, step string, want int) {
	t.Helper()
	// The ping reply follows any notifications already sent over the same pipe.
	if err := host.Call(wire.MethodPing, struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	got := 0
	for _, event := range host.Events() {
		if event.Name != "ui.invalidate" {
			continue
		}
		var params struct {
			Contribution string `json:"contribution"`
		}
		if err := json.Unmarshal(event.Params, &params); err != nil || params.Contribution != homeUI {
			t.Fatalf("%s: invalid home notification %s: %v", step, event.Params, err)
		}
		got++
	}
	if got != want {
		t.Errorf("%s: got %d home invalidations, want %d", step, got, want)
	}
}

func TestCompatIntakeTools(t *testing.T) {
	env := newX4Env(t)

	// add_item persists the strength item.
	code, body, raw := x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("add_item", map[string]any{"item": "strength"}, "conv-1"))
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("add_item code=%d body=%s", code, raw)
	}

	// Unknown action is strictly rejected.
	code, _, _ = x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("fly", map[string]any{}, "conv-1"))
	if code != http.StatusBadRequest {
		t.Fatalf("unknown action code = %d, want 400", code)
	}

	// Unknown argument field is rejected.
	code, body, raw = x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("log", map[string]any{"kind": "water", "amount": 250, "forged": true}, "conv-1"))
	if code != http.StatusBadRequest {
		t.Fatalf("forged field code=%d body=%s", code, raw)
	}

	// Unknown top-level identity field is rejected (never trusted from body).
	evil := `{"action":"log","conversation_id":"conv-1","space_id":"health","args":{"kind":"water","amount":250}}`
	rec := compatTestRequest(t, env.svc.compatHTTP(), http.MethodPost, compatToolsIntakePath, evil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("forged top-level field code = %d, want 400", rec.Code)
	}

	// Water defaults to the configured cup size.
	code, body, raw = x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("log", map[string]any{"kind": "water"}, "conv-1"))
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("log water code=%d body=%s", code, raw)
	}
	if result := x4ResultString(t, body); !contains(result, "Recorded water 250 ml") {
		t.Fatalf("log result = %q", result)
	}

	// list returns the legacy dashboard shape.
	code, body, raw = x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("list", map[string]any{"days": 7}, "conv-1"))
	if code != http.StatusOK {
		t.Fatalf("list code=%d body=%s", code, raw)
	}
	var list struct {
		Entries []map[string]any `json:"entries"`
		Days    []map[string]any `json:"days"`
		Today   struct {
			Water   float64 `json:"water"`
			Protein float64 `json:"protein"`
		} `json:"today"`
		Goals struct {
			Water float64 `json:"water"`
		} `json:"goals"`
		Zone string `json:"zone"`
	}
	x4ResultJSON(t, body, &list)
	if len(list.Entries) != 1 || list.Today.Water != 250 || list.Goals.Water != 2000 || list.Zone == "" {
		t.Fatalf("list shape unexpected: %+v", list)
	}

	// delete by the created entry id; a second delete is 404.
	in := env.svc.currentIntake()
	id := intake.EntryID(newCompatUUID())
	if _, _, err := in.Log(t.Context(), intake.AddEntry{
		ID: id, Kind: intake.KindWater, Amount: intake.AmountFromTenths(2500),
	}); err != nil {
		t.Fatal(err)
	}
	code, body, raw = x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("delete", map[string]any{"id": string(id)}, "conv-1"))
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("delete code=%d body=%s", code, raw)
	}
	// Repeating delete on the tombstone stays idempotent; an unknown id is 404.
	code, body, raw = x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("delete", map[string]any{"id": string(id)}, "conv-1"))
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("repeat delete code=%d body=%s", code, raw)
	}
	code, _, _ = x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("delete", map[string]any{"id": newCompatUUID()}, "conv-1"))
	if code != http.StatusNotFound {
		t.Fatalf("unknown id delete code = %d, want 404", code)
	}

	// Malformed ids are rejected before touching the store.
	code, _, _ = x4Post(t, env.svc, compatToolsIntakePath,
		x4ToolBody("delete", map[string]any{"id": "not-a-uuid"}, "conv-1"))
	if code != http.StatusBadRequest {
		t.Fatalf("bad id code = %d, want 400", code)
	}
}

func TestCompatStrengthToolsAllActions(t *testing.T) {
	env := newX4Env(t)
	host := exttest.Start(t, manifest, exttest.Serve(t, env.svc.program()))
	exerciseID := x4CreateExercise(t, env)
	x4AssertHomeInvalidations(t, host, "create", 1)

	// find
	code, body, raw := x4Post(t, env.svc, compatToolsStrengthPath,
		x4ToolBody("find", map[string]any{"q": "bench"}, "conv-1"))
	if code != http.StatusOK {
		t.Fatalf("find code=%d body=%s", code, raw)
	}
	var found []map[string]any
	x4ResultJSON(t, body, &found)
	if len(found) != 1 || found[0]["id"] != exerciseID {
		t.Fatalf("find result = %#v", found)
	}
	x4AssertHomeInvalidations(t, host, "find", 1)

	// log direct sets
	code, body, raw = x4Post(t, env.svc, compatToolsStrengthPath, x4ToolBody("log", map[string]any{
		"sets": []map[string]any{{"exercise": exerciseID, "weight": 60.5, "reps": 5}},
	}, "conv-1"))
	if code != http.StatusOK {
		t.Fatalf("log code=%d body=%s", code, raw)
	}
	var logged []map[string]any
	x4ResultJSON(t, body, &logged)
	if len(logged) != 1 {
		t.Fatalf("logged sets = %#v", logged)
	}
	setID, _ := logged[0]["id"].(string)
	if setID == "" {
		t.Fatalf("missing set id: %#v", logged[0])
	}
	x4AssertHomeInvalidations(t, host, "log", 2)

	// history groups sets by local day
	code, body, raw = x4Post(t, env.svc, compatToolsStrengthPath,
		x4ToolBody("history", map[string]any{"days": 30}, "conv-1"))
	if code != http.StatusOK {
		t.Fatalf("history code=%d body=%s", code, raw)
	}
	var history map[string][]map[string]any
	x4ResultJSON(t, body, &history)
	if len(history) != 1 {
		t.Fatalf("history days = %#v", history)
	}
	for _, sets := range history {
		if len(sets) != 1 || sets[0]["id"] != setID {
			t.Fatalf("history sets = %#v", sets)
		}
	}
	x4AssertHomeInvalidations(t, host, "history", 2)

	// undo the direct set
	undo := x4ToolBody("undo", map[string]any{"id": setID}, "conv-1")
	code, body, raw = x4Post(t, env.svc, compatToolsStrengthPath, undo)
	if code != http.StatusOK {
		t.Fatalf("undo code=%d body=%s", code, raw)
	}
	var undone map[string]any
	x4ResultJSON(t, body, &undone)
	if undone["id"] != setID {
		t.Fatalf("undo result = %#v", undone)
	}
	active, err := env.mem.ListSets(t.Context(), strength.SetFilter{ActiveOnly: true})
	if err != nil || len(active) != 0 {
		t.Fatalf("active sets after undo = %d, err=%v", len(active), err)
	}
	x4AssertHomeInvalidations(t, host, "undo", 3)
	code, replay, raw := x4Post(t, env.svc, compatToolsStrengthPath, undo)
	if code != http.StatusOK || x4ResultString(t, replay) != x4ResultString(t, body) {
		t.Fatalf("undo replay code=%d body=%s", code, raw)
	}
	x4AssertHomeInvalidations(t, host, "undo replay", 3)
	code, body, raw = x4Post(t, env.svc, compatToolsStrengthPath,
		x4ToolBody("undo", map[string]any{"id": "set-missing"}, "conv-1"))
	if code != http.StatusOK || x4ResultString(t, body) != "null" {
		t.Fatalf("missing set undo code=%d body=%s", code, raw)
	}
	x4AssertHomeInvalidations(t, host, "missing set undo", 3)

	// draft returns the card projection
	code, body, raw = x4Post(t, env.svc, compatToolsStrengthPath, x4ToolBody("draft", map[string]any{
		"sets": []map[string]any{{"exercise": exerciseID, "weight": 60, "reps": 8}},
	}, "conv-1"))
	if code != http.StatusOK {
		t.Fatalf("draft code=%d body=%s", code, raw)
	}
	draftView, ok := body["draft"].(map[string]any)
	if !ok {
		t.Fatalf("missing draft view: %s", raw)
	}
	draftID, _ := draftView["draft_id"].(string)
	cardID, _ := draftView["card_id"].(string)
	if draftID == "" || cardID == "" || draftView["conversation_id"] != "conv-1" {
		t.Fatalf("draft view = %#v", draftView)
	}
	x4AssertHomeInvalidations(t, host, "draft", 4)

	// show re-reads the same card in its conversation
	code, body, raw = x4Post(t, env.svc, compatToolsStrengthPath,
		x4ToolBody("show", map[string]any{"id": draftID}, "conv-1"))
	if code != http.StatusOK {
		t.Fatalf("show code=%d body=%s", code, raw)
	}
	x4AssertHomeInvalidations(t, host, "show", 4)

	// show is denied for another conversation rather than moving the card.
	code, body, raw = x4Post(t, env.svc, compatToolsStrengthPath,
		x4ToolBody("show", map[string]any{"id": draftID}, "conv-other"))
	if code != http.StatusForbidden {
		t.Fatalf("cross-conversation show code=%d body=%s", code, raw)
	}
	x4AssertHomeInvalidations(t, host, "cross-conversation show", 4)

	// update the exercise
	code, body, raw = x4Post(t, env.svc, compatToolsStrengthPath, x4ToolBody("update", map[string]any{
		"id": exerciseID, "name": "Barbell Bench Press",
	}, "conv-1"))
	if code != http.StatusOK {
		t.Fatalf("update code=%d body=%s", code, raw)
	}
	x4AssertHomeInvalidations(t, host, "update", 5)

	// Unknown action and forged field are rejected.
	code, _, _ = x4Post(t, env.svc, compatToolsStrengthPath,
		x4ToolBody("delete", map[string]any{}, "conv-1"))
	if code != http.StatusBadRequest {
		t.Fatalf("unknown strength action code=%d, want 400", code)
	}
	code, _, _ = x4Post(t, env.svc, compatToolsStrengthPath, x4ToolBody("log", map[string]any{
		"sets": []map[string]any{{"exercise": exerciseID, "weight": 60, "reps": 5}},
		"plan": true,
	}, "conv-1"))
	if code != http.StatusBadRequest {
		t.Fatalf("forged strength field code=%d, want 400", code)
	}
	code, _, raw = x4Post(t, env.svc, compatToolsStrengthPath,
		x4ToolBody("log", map[string]any{"sets": []map[string]any{{"exercise": exerciseID, "weight": 60, "reps": 0}}}, "conv-1"))
	if code != http.StatusBadRequest {
		t.Fatalf("invalid strength log code=%d body=%s", code, raw)
	}
	x4AssertHomeInvalidations(t, host, "rejected writes", 5)
}

func TestCompatStrengthToolDisabledDoesNotInvalidate(t *testing.T) {
	env := newX4Env(t)
	exerciseID := x4CreateExercise(t, env)
	rec := compatTestRequest(t, env.svc.compatHTTP(), http.MethodPut, compatItemsPath,
		`{"items":["water"],"revision":1}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable strength code=%d body=%s", rec.Code, rec.Body)
	}
	host := exttest.Start(t, manifest, exttest.Serve(t, env.svc.program()))
	code, body, raw := x4Post(t, env.svc, compatToolsStrengthPath, x4ToolBody("log", map[string]any{
		"sets": []map[string]any{{"exercise": exerciseID, "weight": 60, "reps": 8}},
	}, "conv-1"))
	if code != http.StatusOK || !strings.Contains(x4ResultString(t, body), "Strength training is not added") {
		t.Fatalf("disabled log code=%d body=%s", code, raw)
	}
	assertHealthGuidance(t, x4ResultString(t, body), []string{
		"ask once with ask_user. After consent, call health_intake add_item with item=strength",
	}, nil)
	x4AssertHomeInvalidations(t, host, "disabled log", 0)
	sets, err := env.mem.ListSets(t.Context(), strength.SetFilter{})
	if err != nil || len(sets) != 0 {
		t.Fatalf("sets after disabled log = %v, err=%v", sets, err)
	}
}

func x4CreateOpenDraft(t *testing.T, env *x4Env, exerciseID, conversation string) (draftID, cardID string) {
	t.Helper()
	code, body, raw := x4Post(t, env.svc, compatToolsStrengthPath, x4ToolBody("draft", map[string]any{
		"sets": []map[string]any{{"exercise": exerciseID, "weight": 60, "reps": 8}},
	}, conversation))
	if code != http.StatusOK {
		t.Fatalf("draft code=%d body=%s", code, raw)
	}
	view, _ := body["draft"].(map[string]any)
	return view["draft_id"].(string), view["card_id"].(string)
}

func x4CardAction(t *testing.T, svc *service, body map[string]any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	rec := compatTestRequest(t, svc.compatHTTP(), http.MethodPost, compatCardsActionPath, string(b), nil)
	var decoded map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &decoded)
	return rec.Code, decoded
}

func TestCompatCardActionSettlementAndReplay(t *testing.T) {
	env := newX4Env(t)
	exerciseID := x4CreateExercise(t, env)
	_, cardID := x4CreateOpenDraft(t, env, exerciseID, "conv-card")
	host := exttest.Start(t, manifest, exttest.Serve(t, env.svc.program()))

	before, err := env.mem.ListSets(t.Context(), strength.SetFilter{})
	if err != nil {
		t.Fatal(err)
	}
	cmdID := "client-msg-1"
	code, body := x4CardAction(t, env.svc, map[string]any{
		"card_id": cardID, "conversation_id": "conv-card",
		"action": "save", "version": 1, "client_msg_id": cmdID,
		"declared": true, "locale": "en",
	})
	if code != http.StatusOK || body["outcome"] != "done" {
		t.Fatalf("save code=%d body=%#v", code, body)
	}
	if body["command_id"] != cmdID || body["version"] != float64(1) {
		t.Fatalf("save response identity = %#v", body)
	}
	receipt, ok := body["receipt"].(map[string]any)
	if !ok || receipt["workout_id"] == "" {
		t.Fatalf("receipt missing workout: %#v", body["receipt"])
	}
	if setIDs, _ := receipt["set_ids"].([]any); len(setIDs) != 1 {
		t.Fatalf("receipt set_ids = %#v", receipt["set_ids"])
	}
	if view, _ := body["view"].(map[string]any); view == nil || view["title"] == nil {
		t.Fatalf("settlement view missing: %#v", body["view"])
	}
	x4AssertHomeInvalidations(t, host, "save", 1)

	// Replay the same client message: receipt-first answer, no duplicate sets.
	code, replay := x4CardAction(t, env.svc, map[string]any{
		"card_id": cardID, "conversation_id": "conv-card",
		"action": "save", "version": 1, "client_msg_id": cmdID,
		"declared": true,
	})
	if code != http.StatusOK || replay["outcome"] != "done" || replay["command_id"] != cmdID ||
		!reflect.DeepEqual(replay["receipt"], receipt) {
		t.Fatalf("replay = %d %#v", code, replay)
	}
	after, err := env.mem.ListSets(t.Context(), strength.SetFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before)+1 {
		t.Fatalf("replay duplicated sets: before=%d after=%d", len(before), len(after))
	}
	x4AssertHomeInvalidations(t, host, "save replay", 1)
	code, body = x4CardAction(t, env.svc, map[string]any{
		"card_id": cardID, "conversation_id": "conv-card",
		"action": "save", "version": 1, "client_msg_id": "cmd-later", "declared": true,
	})
	if code != http.StatusOK || body["outcome"] != "answered" || body["command_id"] != cmdID {
		t.Fatalf("already settled = %d %#v", code, body)
	}
	x4AssertHomeInvalidations(t, host, "already settled", 1)

	// A second open draft rejects a stale version as changed.
	_, staleCard := x4CreateOpenDraft(t, env, exerciseID, "conv-card")
	code, body = x4CardAction(t, env.svc, map[string]any{
		"card_id": staleCard, "conversation_id": "conv-card",
		"action": "save", "version": 99, "client_msg_id": "client-msg-stale",
		"declared": true,
	})
	if code != http.StatusOK || body["outcome"] != "changed" {
		t.Fatalf("stale version = %d %#v", code, body)
	}
	x4AssertHomeInvalidations(t, host, "stale version", 2)

	// Unknown card and invalid draft outcomes.
	code, body = x4CardAction(t, env.svc, map[string]any{
		"card_id": "health-strength-missing", "conversation_id": "conv-card",
		"action": "save", "version": 1, "client_msg_id": "cmd-missing", "declared": true,
	})
	if code != http.StatusOK || body["outcome"] != "not_found" {
		t.Fatalf("missing card = %d %#v", code, body)
	}
	x4AssertHomeInvalidations(t, host, "missing card", 2)
	_, invalidCard := x4CreateOpenDraft(t, env, exerciseID, "conv-card")
	code, body = x4CardAction(t, env.svc, map[string]any{
		"card_id": invalidCard, "conversation_id": "conv-card",
		"action": "save", "version": 1, "client_msg_id": "cmd-invalid", "declared": false,
	})
	if code != http.StatusOK || body["outcome"] != "invalid_draft" {
		t.Fatalf("undeclared action = %d %#v", code, body)
	}
	code, body = x4CardAction(t, env.svc, map[string]any{
		"card_id": invalidCard, "conversation_id": "conv-other",
		"action": "discard", "version": 1, "client_msg_id": "cmd-discard-other", "declared": true,
	})
	if code != http.StatusOK || body["outcome"] != "not_found" {
		t.Fatalf("cross-conversation discard = %d %#v", code, body)
	}
	x4AssertHomeInvalidations(t, host, "rejected card actions", 3)
	code, body = x4CardAction(t, env.svc, map[string]any{
		"card_id": invalidCard, "conversation_id": "conv-card",
		"action": "discard", "version": 1, "client_msg_id": "cmd-discard", "declared": true,
	})
	if code != http.StatusOK || body["outcome"] != "done" || body["action"] != "discard" {
		t.Fatalf("discard = %d %#v", code, body)
	}
	x4AssertHomeInvalidations(t, host, "discard", 4)
}

type failingCardSettlementStore struct{ *strength.MemoryStore }

func (failingCardSettlementStore) SettleDraft(context.Context, strength.SettlementCommand) (strength.SettlementResult, error) {
	return strength.SettlementResult{}, strength.ErrUnavailable
}

func TestCompatCardSettlementFailureDoesNotInvalidate(t *testing.T) {
	env := newX4Env(t)
	exerciseID := x4CreateExercise(t, env)
	_, cardID := x4CreateOpenDraft(t, env, exerciseID, "conv-card")
	host := exttest.Start(t, manifest, exttest.Serve(t, env.svc.program()))
	st, err := strength.New(strength.Options{
		Store: failingCardSettlementStore{env.mem}, Clock: env.svc.clock, Location: time.UTC,
	})
	if err != nil {
		t.Fatal(err)
	}
	env.svc.setStrength(st)
	code, body := x4CardAction(t, env.svc, map[string]any{
		"card_id": cardID, "conversation_id": "conv-card", "action": "save",
		"version": 1, "client_msg_id": "cmd-failed", "declared": true,
	})
	if code != http.StatusServiceUnavailable {
		t.Fatalf("failed settlement = %d %#v", code, body)
	}
	x4AssertHomeInvalidations(t, host, "failed settlement", 0)
}

func TestCompatWorkoutReport(t *testing.T) {
	env := newX4Env(t)
	exerciseID := x4CreateExercise(t, env)
	_, cardID := x4CreateOpenDraft(t, env, exerciseID, "conv-report")
	code, body := x4CardAction(t, env.svc, map[string]any{
		"card_id": cardID, "conversation_id": "conv-report",
		"action": "save", "version": 1, "client_msg_id": "cmd-report",
		"declared": true,
	})
	if code != http.StatusOK {
		t.Fatalf("settle code=%d %#v", code, body)
	}
	receipt := body["receipt"].(map[string]any)
	workoutID, _ := receipt["workout_id"].(string)
	if workoutID == "" {
		t.Fatalf("no workout id in receipt: %#v", receipt)
	}

	code, body, raw := x4Post(t, env.svc, compatWorkoutReportPath,
		`{"workout_id":"`+workoutID+`","locale":"en"}`)
	if code != http.StatusOK || body["found"] != true {
		t.Fatalf("report code=%d body=%s", code, raw)
	}
	prompt, _ := body["prompt"].(string)
	if !contains(prompt, workoutID) || body["start_day"] != "2026-12-23" {
		t.Fatalf("report fields prompt=%q start_day=%v", prompt, body["start_day"])
	}

	code, body, _ = x4Post(t, env.svc, compatWorkoutReportPath,
		`{"workout_id":"workout-does-not-exist"}`)
	if code != http.StatusOK || body["found"] != false {
		t.Fatalf("missing workout code=%d body=%#v", code, body)
	}
}

func TestCompatTellExecutedAndMCPPipeline(t *testing.T) {
	env := newX4Env(t)
	svc := env.svc
	ctx := t.Context()

	// mcp_tools call serves read tools through the trusted caller.
	callParams, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution:   devices.ToolTellList,
		ConversationID: "conv-mcp",
	})
	result, err := svc.mcpNamespace()(ctx, "call", callParams)
	if err != nil {
		t.Fatalf("mcp call: %v", err)
	}
	callResult, ok := result.(wire.MCPToolCallResult)
	if !ok || callResult.Text == "" {
		t.Fatalf("call result = %#v", result)
	}

	// A write tool cannot be invoked through plain call.
	writeParams, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution:   devices.ToolTellReceive,
		ConversationID: "conv-mcp",
		Args:           wire.MCPToolArguments(`{"client_id":"client-0001","text":"drink water"}`),
	})
	if _, err := svc.mcpNamespace()(ctx, "call", writeParams); err == nil {
		t.Fatal("write tool via call must be denied")
	}

	// describe returns the approval summary without side effects.
	desc, err := svc.mcpNamespace()(ctx, "describe", writeParams)
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	described, ok := desc.(wire.MCPToolDescribeResult)
	if !ok || described.Summary == "" {
		t.Fatalf("describe result = %#v", desc)
	}

	// do executes the approved write once per request id.
	doParams, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution:   devices.ToolTellReceive,
		ConversationID: "conv-mcp",
		RequestID:      "request-1",
		Args:           wire.MCPToolArguments(`{"client_id":"client-0001","text":"drink water"}`),
	})
	first, err := svc.mcpNamespace()(ctx, "do", doParams)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	firstResult := first.(wire.MCPToolCallResult)
	var receipt devices.TellReceipt
	if err := json.Unmarshal([]byte(firstResult.Text), &receipt); err != nil {
		t.Fatalf("decode receipt %q: %v", firstResult.Text, err)
	}
	if receipt.Tell.ID == "" || receipt.Tell.State != devices.TellReceived {
		t.Fatalf("receive receipt = %#v", receipt)
	}

	// Replaying the same request id returns the same result without a new tell.
	replay, err := svc.mcpNamespace()(ctx, "do", doParams)
	if err != nil {
		t.Fatalf("do replay: %v", err)
	}
	if replay.(wire.MCPToolCallResult).Text != firstResult.Text {
		t.Fatal("do replay changed the result")
	}

	// Empty request id fails the trusted approval binding.
	badDo, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: devices.ToolTellReceive, ConversationID: "conv-mcp",
		Args: wire.MCPToolArguments(`{"client_id":"client-0002","text":"again"}`),
	})
	if _, err := svc.mcpNamespace()(ctx, "do", badDo); err == nil {
		t.Fatal("do without request_id must be denied")
	}

	// Delivery through the host adapter moves the tell to delivered; the
	// executed compat route then records the execution fact with the same
	// installation/space binding.
	tellID := receipt.Tell.ID
	if _, err := env.devices.TellInbox().DeliverOne(ctx, tellID); err != nil {
		t.Fatalf("DeliverOne: %v", err)
	}
	if env.delivery.count() != 1 {
		t.Fatalf("host delivery calls = %d, want 1", env.delivery.count())
	}
	code, body, raw := x4Post(t, svc, compatTellExecutedPath,
		`{"tell_id":"`+tellID+`","execution_id":"exec-1","conversation_id":"conv-mcp"}`)
	if code != http.StatusOK || body["ok"] != true || body["state"] != string(devices.TellExecuted) {
		t.Fatalf("executed code=%d body=%s", code, raw)
	}

	// A repeated execution callback is idempotent.
	code, body, _ = x4Post(t, svc, compatTellExecutedPath,
		`{"tell_id":"`+tellID+`","execution_id":"exec-1"}`)
	if code != http.StatusOK || body["state"] != string(devices.TellExecuted) {
		t.Fatalf("repeat executed code=%d body=%#v", code, body)
	}

	// Missing fields and unknown tells are rejected with stable codes.
	code, _, _ = x4Post(t, svc, compatTellExecutedPath, `{"tell_id":"x"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("missing execution id code=%d, want 400", code)
	}
	code, _, _ = x4Post(t, svc, compatTellExecutedPath,
		`{"tell_id":"tell-missing","execution_id":"e"}`)
	if code != http.StatusNotFound {
		t.Fatalf("unknown tell code=%d, want 404", code)
	}
}

type fakeStatePort struct {
	mu    sync.RWMutex
	state hostHealthState
	err   error
}

func (f *fakeStatePort) State(context.Context) (hostHealthState, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.state, f.err
}

func (f *fakeStatePort) setState(state hostHealthState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = state
}

func TestHostGateRequiresClaimAndEnable(t *testing.T) {
	env := newX4Env(t)
	svc := env.svc

	cases := []struct {
		name     string
		state    hostHealthState
		reminder bool
		tell     bool
	}{
		{"claimed enabled", hostHealthState{Claimed: true, Enabled: true}, true, true},
		{"legacy authority not claimed", hostHealthState{Claimed: false, Enabled: true}, false, false},
		{"disabled", hostHealthState{Claimed: true, Enabled: false}, false, false},
		{"standby suppresses reminders only", hostHealthState{Claimed: true, Enabled: true, Standby: true}, false, true},
		{"quiet suppresses reminders only", hostHealthState{Claimed: true, Enabled: true, Quiet: true}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc.hostState = &fakeStatePort{state: tc.state}
			if got := svc.reminderSendAllowed(t.Context()); got != tc.reminder {
				t.Fatalf("reminder gate = %v, want %v", got, tc.reminder)
			}
			if got := svc.tellDeliveryAllowed(t.Context()); got != tc.tell {
				t.Fatalf("tell gate = %v, want %v", got, tc.tell)
			}
		})
	}

	// Lookup failure fails closed for both loops.
	svc.hostState = &fakeStatePort{err: context.DeadlineExceeded}
	if svc.reminderSendAllowed(t.Context()) || svc.tellDeliveryAllowed(t.Context()) {
		t.Fatal("state error must fail closed")
	}

	// No state client (uninitialized host) also fails closed.
	svc.hostState = nil
	if svc.reminderSendAllowed(t.Context()) || svc.tellDeliveryAllowed(t.Context()) {
		t.Fatal("nil gate must fail closed")
	}
}

func TestTellLoopWaitsForClaimAndEnable(t *testing.T) {
	env := newX4Env(t)
	svc := env.svc
	svc.tellPollInterval = 5 * time.Millisecond

	// Seed one received tell through the trusted manager path.
	receipt, err := env.devices.TellInbox().ReceiveCompatManager(t.Context(), devices.TellRequest{
		ClientID: "client-loop", Text: "loop me",
	})
	if err != nil {
		t.Fatal(err)
	}
	tellID := receipt.Tell.ID

	gate := &fakeStatePort{state: hostHealthState{Enabled: true, Claimed: false}}
	svc.hostState = gate
	gen := newLoopGeneration()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		svc.runTellLoop(ctx, gen, env.devices.TellInbox())
		close(done)
	}()

	time.Sleep(60 * time.Millisecond)
	if env.delivery.count() != 0 {
		t.Fatalf("loop sent %d deliveries before claim", env.delivery.count())
	}
	if tell, ok, err := env.devStore.GetTell(t.Context(), tellID); err != nil || !ok || tell.State != devices.TellReceived {
		t.Fatalf("tell state during disabled round = %+v ok=%v err=%v", tell, ok, err)
	}

	gate.setState(hostHealthState{Enabled: true, Claimed: true})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if env.delivery.count() == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if env.delivery.count() != 1 {
		t.Fatalf("after claim delivery calls = %d, want 1", env.delivery.count())
	}
	tell, _, err := env.devStore.GetTell(t.Context(), tellID)
	if err != nil || tell.State != devices.TellDelivered {
		t.Fatalf("tell after enable = %+v err=%v", tell, err)
	}

	close(gen.stop)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("tell loop did not stop")
	}
}

// hostToolsBuild is the UTC build number of the first hub release line that
// carries the extmgr HostTools offer seam (introduced by the claimed Health
// authority work). A package that leaves the five device tools undeclared
// still needs that hub, because the host offer is what serves them.
const hostToolsBuild = 202612250045

// The five health_ device tools are host-owned contracts served through the
// manager's HostTools offer and approval pipeline. The manifest must not
// declare them: a declaration is a reserved-name conflict on hubs that predate
// the owner exemption, and it exposes per-tool switches that the host offer
// does not own. The engines floor excludes hubs without HostTools.
func TestManifestOmitsHostManagedDeviceToolsAndRequiresHostToolsHub(t *testing.T) {
	var source map[string]any
	if err := json.Unmarshal(authorManifest, &source); err != nil {
		t.Fatal(err)
	}
	contributes, _ := source["contributes"].(map[string]any)
	if declared, ok := contributes["mcp_tools"].([]any); ok && len(declared) != 0 {
		t.Fatalf("manifest mcp_tools = %v, want no host-managed declarations", declared)
	}
	declaredNames := map[string]bool{}
	if declared, ok := contributes["mcp_tools"].([]any); ok {
		for _, item := range declared {
			if entry, ok := item.(map[string]any); ok {
				name, _ := entry["id"].(string)
				declaredNames[name] = true
			}
		}
	}
	for _, descriptor := range devices.ToolCatalog() {
		if declaredNames[descriptor.Name] {
			t.Fatalf("%s must not be declared in mcp_tools; it is host-managed", descriptor.Name)
		}
	}

	engines, _ := source["engines"].(map[string]any)
	requirement, _ := engines["persona"].(string)
	floor := 0
	for _, bound := range strings.Fields(requirement) {
		if strings.HasPrefix(bound, ">=") {
			n, err := strconv.Atoi(strings.TrimPrefix(bound, ">="))
			if err != nil {
				t.Fatalf("engines.persona %q: %v", requirement, err)
			}
			if n > floor {
				floor = n
			}
		}
	}
	if floor < hostToolsBuild {
		t.Fatalf("engines.persona floor %d must be at least %d (HostTools): %q", floor, hostToolsBuild, requirement)
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestCompatLegacyReminderRefreshHTTP(t *testing.T) {
	env := newX4Env(t)

	// An unknown legacy button id can never be proven against a durable
	// occurrence: the host must refresh rather than mint a ticket.
	rec := compatTestRequest(t, env.svc.compatHTTP(), http.MethodPost, compatReminderPath,
		`{"reminder":"water-unknown-1","action":"drink"}`, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("unknown reminder code = %d, want 409", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "occurrence_refresh" || body["refresh"] != true {
		t.Fatalf("refresh body = %#v", body)
	}

	// Malformed requests stay 400 and never reach the occurrence engine.
	rec = compatTestRequest(t, env.svc.compatHTTP(), http.MethodPost, compatReminderPath,
		`{"reminder":"","action":"drink"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty reminder code = %d, want 400", rec.Code)
	}
}
