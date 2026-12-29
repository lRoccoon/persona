package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

// Private Manager-only tool endpoints for the legacy native tool names
// health_intake and health_strength. The Manager has already authorized the
// Health conversation and space; these handlers never read identity fields out
// of the body.

type compatToolRequest struct {
	Action         string          `json:"action"`
	Args           json.RawMessage `json:"args"`
	ConversationID string          `json:"conversation_id"`
	Locale         string          `json:"locale"`
}

type compatToolResponse struct {
	OK     bool                    `json:"ok"`
	Result string                  `json:"result"`
	Draft  *strength.ToolDraftView `json:"draft,omitempty"`
}

type compatIntakeArgs struct {
	Action string     `json:"action"`
	Kind   string     `json:"kind"`
	Amount *float64   `json:"amount"`
	At     *time.Time `json:"at"`
	Note   *string    `json:"note"`
	Days   *int       `json:"days"`
	ID     string     `json:"id"`
	Item   string     `json:"item"`
}

var compatIntakeAllowedFields = map[string]string{
	"add_item": "item",
	"log":      "kind amount at note",
	"list":     "days",
	"delete":   "id",
}

func compatBodyLanguage(svc *service, locale string, r *http.Request) string {
	if lang := matchLocale(strings.TrimSpace(locale)); lang != "" {
		return lang
	}
	return svc.compatLanguage(r)
}

func newCompatUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x-%x-%x-%x-%x", time.Now().UnixNano(), 0, 0, 0, 0)
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// decodeCompatArgs decodes the legacy argument object strictly and rejects
// fields not declared for the action and explicit null values.
func decodeCompatArgs(r *http.Request, w http.ResponseWriter, lang, action string, allowed string, dst any) bool {
	rawBytes, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return false
	}
	var raw map[string]json.RawMessage
	if err := strictJSONDecode(rawBytes, &raw, strictJSONOptions{MaxBytes: 1 << 20}); err != nil {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return false
	}
	// allowed is a space-separated field list; membership must be exact so a
	// typo such as "amoun" is not accepted via substring matching.
	allowedKeys := make(map[string]struct{})
	for _, key := range strings.Fields(allowed) {
		allowedKeys[key] = struct{}{}
	}
	for key, value := range raw {
		if string(value) == "null" {
			compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
			return false
		}
		if key == "action" {
			continue
		}
		if _, ok := allowedKeys[key]; !ok {
			compatWriteError(w, http.StatusBadRequest, "invalid_params",
				fmt.Sprintf("%s is not valid for %s", key, action))
			return false
		}
	}
	if err := json.Unmarshal(mustMarshalCompat(raw), dst); err != nil {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return false
	}
	return true
}

func mustMarshalCompat(v map[string]json.RawMessage) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}

func (svc *service) compatToolsIntake(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	var req compatToolRequest
	if err := compatDecodeJSON(r, w, 1<<20, &req, true, true); err != nil {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return
	}
	lang = compatBodyLanguage(svc, req.Locale, r)
	action := strings.TrimSpace(req.Action)
	if action == "" && len(req.Args) > 0 {
		var probe struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(req.Args, &probe)
		action = strings.TrimSpace(probe.Action)
	}
	allowed, known := compatIntakeAllowedFields[action]
	if !known {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", "action must be log, list, delete or add_item")
		return
	}

	in := svc.currentIntake()
	if in == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}

	var args compatIntakeArgs
	// Args is the legacy argument object; decode it with its own strict reader.
	argsReq := r.Clone(r.Context())
	argsReq.Body = io.NopCloser(strings.NewReader(string(req.Args)))
	if len(strings.TrimSpace(string(req.Args))) == 0 {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return
	}
	if !decodeCompatArgs(argsReq, w, lang, action, allowed, &args) {
		return
	}

	ctx := r.Context()
	switch action {
	case "add_item":
		svc.compatIntakeAddItem(ctx, w, lang, in, args.Item)
	case "log":
		svc.compatIntakeLog(ctx, w, lang, in, args)
	case "list":
		svc.compatIntakeList(ctx, w, lang, in, args.Days)
	case "delete":
		svc.compatIntakeDelete(ctx, w, lang, in, args.ID)
	}
}

func (svc *service) compatIntakeAddItem(ctx context.Context, w http.ResponseWriter, lang string, in *intake.Intake, item string) {
	item = strings.TrimSpace(item)
	if !intake.KnownItem(intake.ItemID(item)) {
		compatWriteError(w, http.StatusBadRequest, "invalid_items", compatMessage(lang, "compat.error.items"))
		return
	}
	state, err := in.Items(ctx)
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	for _, existing := range state.Items {
		if string(existing) == item {
			writeCompatToolOK(w, "Already added to Health: "+item+".")
			return
		}
	}
	requested := make([]intake.ItemID, 0, len(state.Items)+1)
	for _, id := range state.Items {
		requested = append(requested, id)
	}
	requested = append(requested, intake.ItemID(item))
	updated, err := in.SaveItems(ctx, state.Revision, requested)
	if err != nil {
		compatWriteError(w, http.StatusConflict, "revision_conflict", compatMessage(lang, "compat.error.items"))
		return
	}
	svc.invalidateHome()
	b, _ := json.Marshal(struct {
		Items    []string `json:"items"`
		Revision int64    `json:"revision"`
	}{itemsToStrings(updated.Items), updated.Revision})
	writeCompatToolOK(w, string(b))
}

func itemsToStrings(items []intake.ItemID) []string {
	out := make([]string, 0, len(items))
	for _, id := range items {
		out = append(out, string(id))
	}
	return out
}

func (svc *service) compatIntakeLog(ctx context.Context, w http.ResponseWriter, lang string, in *intake.Intake, args compatIntakeArgs) {
	kind := intake.Kind(strings.TrimSpace(args.Kind))
	if kind != intake.KindWater && kind != intake.KindProtein {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return
	}
	items, err := in.Items(ctx)
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	if !slices.Contains(items.Items, intake.ItemID(kind)) {
		writeCompatToolOK(w, disabledHealthItemGuidance(string(kind), intake.ItemID(kind)))
		return
	}
	settings, err := in.Settings(ctx)
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	amount := 0.0
	if args.Amount != nil {
		amount = *args.Amount
	} else if kind == intake.KindWater {
		amount = float64(settings.Water.Cup)
	} else {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return
	}
	tenths, ok := compatValidAmount(string(kind), amount)
	if !ok {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return
	}
	note := ""
	if args.Note != nil {
		note = *args.Note
	}
	if len(note) > 4096 || strings.ContainsRune(note, 0) {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return
	}
	at := svc.clock.Now().UTC()
	if args.At != nil {
		at = args.At.UTC()
	}
	entry, changed, err := in.Log(ctx, intake.AddEntry{
		ID: intake.EntryID(newCompatUUID()), Kind: kind,
		Amount: intake.AmountFromTenths(tenths), At: at, Note: note,
	})
	if err != nil {
		if errors.Is(err, intake.ErrInvalidEntry) || errors.Is(err, intake.ErrOperationConflict) {
			compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	unit := "ml"
	if kind == intake.KindProtein {
		unit = "g"
	}
	message := fmt.Sprintf("Recorded %s %g %s at %s (id %s).",
		kind, entry.Amount.Float64(), unit, entry.At.Format(time.RFC3339), entry.ID)
	if entry.Note != "" {
		message += " Note: " + entry.Note + "."
	}
	if changed {
		svc.invalidateHome()
	}
	writeCompatToolOK(w, message+svc.intakeTodaySuffix(ctx, in))
}

func (svc *service) intakeTodaySuffix(ctx context.Context, in *intake.Intake) string {
	dashboard, err := in.Dashboard(ctx, 1)
	if err != nil {
		return ""
	}
	return fmt.Sprintf(" Today: water %g/%d ml; protein %g/%d g (%s).",
		dashboard.Water.Today.Float64(), dashboard.Water.Goal,
		dashboard.Protein.Today.Float64(), dashboard.Protein.Goal, dashboard.Zone)
}

func (svc *service) compatIntakeList(ctx context.Context, w http.ResponseWriter, lang string, in *intake.Intake, daysPtr *int) {
	days := 7
	if daysPtr != nil {
		days = *daysPtr
	}
	if days < 1 || days > 366 {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.query"))
		return
	}
	now := svc.clock.Now().In(svc.currentLocation())
	loc := svc.currentLocation()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1-days)
	// The store window is half-open [start, end); use tomorrow's midnight so
	// sets logged at the current instant belong to today's row.
	end := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1)
	rows, err := in.ListEntries(ctx, start, end)
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	dashboard, err := in.Dashboard(ctx, days)
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	entryRows := make([]compatIntakeRow, 0, len(rows))
	for _, entry := range rows {
		entryRows = append(entryRows, compatRow(entry))
	}
	daysOut := make([]compatIntakeDay, 0, len(dashboard.Days))
	for _, day := range dashboard.Days {
		daysOut = append(daysOut, compatIntakeDay{
			Date: day.Date, Water: day.Water.Float64(), Protein: day.Protein.Float64(),
		})
	}
	payload := struct {
		Entries []compatIntakeRow `json:"entries"`
		Days    []compatIntakeDay `json:"days"`
		Today   struct {
			Water   float64 `json:"water"`
			Protein float64 `json:"protein"`
		} `json:"today"`
		Goals struct {
			Water   float64 `json:"water"`
			Protein float64 `json:"protein"`
		} `json:"goals"`
		Zone     string `json:"zone"`
		Guidance string `json:"guidance,omitempty"`
	}{Entries: entryRows, Days: daysOut, Zone: dashboard.Zone}
	payload.Today.Water = dashboard.Water.Today.Float64()
	payload.Today.Protein = dashboard.Protein.Today.Float64()
	payload.Goals.Water = float64(dashboard.Water.Goal)
	payload.Goals.Protein = float64(dashboard.Protein.Goal)
	payload.Guidance = intakeListGuidance(ctx, in)
	b, _ := json.Marshal(payload)
	writeCompatToolOK(w, string(b))
}

func (svc *service) compatIntakeDelete(ctx context.Context, w http.ResponseWriter, lang string, in *intake.Intake, id string) {
	if !compatUUIDPattern.MatchString(id) {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return
	}
	saved, changed, err := in.Undo(ctx, intake.EntryID(strings.ToLower(id)))
	if err != nil {
		if errors.Is(err, intake.ErrInvalidEntry) {
			compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	if saved == nil {
		compatWriteError(w, http.StatusNotFound, "not_found", compatMessage(lang, "compat.error.not_found"))
		return
	}
	if changed {
		svc.invalidateHome()
	}
	message := fmt.Sprintf("Deleted %s (id %s).", saved.Kind, saved.ID)
	writeCompatToolOK(w, message+svc.intakeTodaySuffix(ctx, in))
}

var compatStrengthActions = map[string]struct {
	fields string
	writes bool
}{
	"find":    {fields: "q"},
	"create":  {fields: "name aliases primary secondary equipment weight_rule setting", writes: true},
	"update":  {fields: "id name aliases primary secondary equipment weight_rule setting", writes: true},
	"log":     {fields: "sets", writes: true},
	"draft":   {fields: "sets plan", writes: true},
	"undo":    {fields: "id", writes: true},
	"history": {fields: "id days"},
	"show":    {fields: "id"},
}

func (svc *service) compatToolsStrength(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	var req compatToolRequest
	if err := compatDecodeJSON(r, w, 1<<20, &req, true, true); err != nil {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return
	}
	lang = compatBodyLanguage(svc, req.Locale, r)
	action := strings.TrimSpace(req.Action)
	if action == "" && len(req.Args) > 0 {
		var probe struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(req.Args, &probe)
		action = strings.TrimSpace(probe.Action)
	}
	spec, known := compatStrengthActions[action]
	if !known {
		compatWriteError(w, http.StatusBadRequest, "unknown_action", "unknown strength action")
		return
	}
	if len(strings.TrimSpace(string(req.Args))) == 0 {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return
	}
	var args strength.ToolRequest
	argsReq := r.Clone(r.Context())
	argsReq.Body = io.NopCloser(strings.NewReader(string(req.Args)))
	if !decodeCompatArgs(argsReq, w, lang, action, spec.fields, &args) {
		return
	}
	args.Action = action

	st := svc.currentStrength()
	if st == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	// Legacy gate: only find/history work before the strength item is added.
	if action != "find" && action != "history" {
		if guidance := svc.strengthItemGuidance(r.Context()); guidance != "" {
			writeCompatToolOK(w, guidance)
			return
		}
	}

	var outcome strength.ToolOutcome
	var err error
	changed := spec.writes
	if action == "undo" {
		outcome, changed, err = st.UndoToolSet(r.Context(), args.ID)
	} else {
		outcome, err = st.ToolAction(r.Context(), args, req.ConversationID, lang)
	}
	if err != nil {
		svc.writeStrengthToolError(w, lang, err)
		return
	}
	if changed {
		svc.invalidateHome()
	}
	result, err := json.Marshal(outcome.Data)
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	compatWriteJSON(w, http.StatusOK, compatToolResponse{
		OK: true, Result: string(result), Draft: outcome.Draft,
	})
}

func (svc *service) writeStrengthToolError(w http.ResponseWriter, lang string, err error) {
	switch {
	case errors.Is(err, strength.ErrToolInvalidID), errors.Is(err, strength.ErrInvalidExercise),
		errors.Is(err, strength.ErrInvalidSet), errors.Is(err, strength.ErrInvalidDraft),
		errors.Is(err, strength.ErrInvalidPlan), errors.Is(err, strength.ErrExerciseNameExists):
		compatWriteError(w, http.StatusBadRequest, "invalid_params", err.Error())
	case errors.Is(err, strength.ErrDraftNotFound), errors.Is(err, strength.ErrNotFound):
		compatWriteError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, strength.ErrDraftSettled):
		compatWriteError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, strength.ErrToolConversation):
		compatWriteError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, strength.ErrUnavailable):
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
	default:
		compatWriteError(w, http.StatusBadRequest, "invalid_params", err.Error())
	}
}

func writeCompatToolOK(w http.ResponseWriter, result string) {
	compatWriteJSON(w, http.StatusOK, compatToolResponse{OK: true, Result: result})
}
