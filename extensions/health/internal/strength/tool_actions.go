package strength

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// ToolRequest is the legacy health_strength tool argument object. The HTTP
// adapter validates which fields are allowed per action before calling here.
type ToolRequest struct {
	Action     string    `json:"action"`
	Q          string    `json:"q"`
	ID         string    `json:"id"`
	Name       *string   `json:"name"`
	Aliases    []string  `json:"aliases"`
	Primary    []string  `json:"primary"`
	Secondary  []string  `json:"secondary"`
	Equipment  *string   `json:"equipment"`
	WeightRule *string   `json:"weight_rule"`
	Setting    *string   `json:"setting"`
	Sets       []ToolSet `json:"sets"`
	Plan       bool      `json:"plan"`
	Days       int       `json:"days"`
}

// ToolSet is one requested set. Plan drafts use Exercise and Reps and accept
// zero as the placeholder for the host tool's required weight.
type ToolSet struct {
	Exercise string     `json:"exercise"`
	Weight   *float64   `json:"weight"`
	Reps     int        `json:"reps"`
	Warmup   bool       `json:"warmup,omitempty"`
	At       *time.Time `json:"at,omitempty"`
}

// ToolDraftView carries the card the Manager must show after draft/show.
type ToolDraftView struct {
	DraftID        string     `json:"draft_id"`
	CardID         string     `json:"card_id"`
	Version        int64      `json:"version"`
	ConversationID string     `json:"conversation_id"`
	View           *wire.View `json:"view"`
}

// ToolOutcome is the model-facing result plus optional card projection.
type ToolOutcome struct {
	Data  any
	Draft *ToolDraftView
}

var (
	// ErrToolConversation marks a card/draft addressed to another Health
	// conversation. The host must deny rather than move the card.
	ErrToolConversation = errors.New("strength: draft belongs to another conversation")
	ErrToolInvalidID    = errors.New("strength: a valid id is required")
)

// ToolAction implements the eight legacy health_strength actions over the
// plugin stores. It returns structured data the HTTP adapter marshals with the
// same JSON keys the legacy module produced.
func (s *Strength) ToolAction(ctx context.Context, req ToolRequest, conversationID, lang string) (ToolOutcome, error) {
	if s.store == nil {
		return ToolOutcome{}, ErrUnavailable
	}
	switch req.Action {
	case "find":
		return s.toolFind(ctx, req.Q)
	case "create", "update":
		return s.toolSaveExercise(ctx, req)
	case "log":
		return s.toolLogSets(ctx, req)
	case "draft":
		return s.toolDraft(ctx, req, conversationID, lang)
	case "undo":
		return s.toolUndo(ctx, req.ID)
	case "history":
		return s.toolHistory(ctx, req)
	case "show":
		return s.toolShow(ctx, req.ID, conversationID, lang)
	default:
		return ToolOutcome{}, errors.New("unknown strength action")
	}
}

type toolExerciseDTO struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Aliases    []string `json:"aliases"`
	Primary    []string `json:"primary"`
	Secondary  []string `json:"secondary"`
	Equipment  string   `json:"equipment"`
	WeightRule string   `json:"weight_rule"`
	Setting    string   `json:"setting"`
}

type toolSetDTO struct {
	ID         string    `json:"id"`
	ExerciseID string    `json:"exercise"`
	Weight     float64   `json:"weight"`
	Reps       int       `json:"reps"`
	Warmup     bool      `json:"warmup"`
	At         time.Time `json:"at"`
	WorkoutID  string    `json:"workout_id,omitempty"`
	DraftID    string    `json:"draft_id,omitempty"`
	Seq        int64     `json:"seq"`
	CreatedAt  time.Time `json:"created_at"`
}

func toolSetDTOFrom(set Set) toolSetDTO {
	return toolSetDTO{
		ID: string(set.ID), ExerciseID: string(set.ExerciseID), Weight: set.WeightKg,
		Reps: set.Reps, Warmup: set.Warmup, At: set.At,
		WorkoutID: string(set.WorkoutID), DraftID: string(set.DraftID),
		Seq: set.Seq, CreatedAt: set.CreatedAt,
	}
}

type toolBestDTO struct {
	Weight float64 `json:"weight"`
	E1RM   float64 `json:"e1rm"`
}

type toolFindItem struct {
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	Aliases    []string    `json:"aliases"`
	Equipment  string      `json:"equipment"`
	WeightRule string      `json:"weight_rule"`
	Setting    string      `json:"setting"`
	Last       any         `json:"last"`
	Best       toolBestDTO `json:"best"`
}

func toolMatch(hay, query string) bool {
	return strings.Contains(strings.ToLower(strings.Join(strings.Fields(hay), " ")),
		strings.ToLower(strings.Join(strings.Fields(query), " ")))
}

func (s *Strength) toolFind(ctx context.Context, query string) (ToolOutcome, error) {
	exercises, err := s.store.ListExercises(ctx, false)
	if err != nil {
		return ToolOutcome{}, err
	}
	out := make([]toolFindItem, 0)
	for _, exercise := range exercises {
		hay := exercise.Name + " " + strings.Join(exercise.Aliases, " ") + " " + exercise.Equipment
		if !toolMatch(hay, query) {
			continue
		}
		sets, err := s.store.ListSets(ctx, SetFilter{ExerciseID: exercise.ID, ActiveOnly: true})
		if err != nil {
			return ToolOutcome{}, err
		}
		sort.Slice(sets, func(i, j int) bool { return sets[i].At.After(sets[j].At) })
		var last any
		if len(sets) > 0 {
			day := sets[0].At.In(s.location).Format("2006-01-02")
			daySets := make([]toolSetDTO, 0)
			for _, set := range sets {
				if set.At.In(s.location).Format("2006-01-02") == day {
					daySets = append(daySets, toolSetDTOFrom(set))
				}
			}
			last = map[string]any{"at": day, "sets": daySets}
		}
		best := toolBestDTO{}
		for _, set := range sets {
			if set.Warmup {
				continue
			}
			best.Weight = math.Max(best.Weight, set.WeightKg)
			e1rm := set.WeightKg * (1 + float64(set.Reps)/30)
			best.E1RM = math.Max(best.E1RM, e1rm)
		}
		out = append(out, toolFindItem{
			ID: string(exercise.ID), Name: exercise.Name, Aliases: exercise.Aliases,
			Equipment: exercise.Equipment, WeightRule: exercise.WeightRule, Setting: exercise.Setting,
			Last: last, Best: best,
		})
		if len(out) == 20 {
			break
		}
	}
	return ToolOutcome{Data: out}, nil
}

var allowedEquipment = map[string]bool{
	"": true, "machine": true, "dumbbell": true, "barbell": true,
	"cable": true, "bodyweight": true, "other": true,
}

var allowedWeightRules = map[string]bool{
	"": true, "stack": true, "per_hand": true, "with_bar": true, "added": true,
}

func (s *Strength) toolSaveExercise(ctx context.Context, req ToolRequest) (ToolOutcome, error) {
	if req.Equipment != nil && (*req.Equipment == "" || !allowedEquipment[*req.Equipment]) {
		return ToolOutcome{}, errors.New("equipment must use a declared value")
	}
	if req.WeightRule != nil && (*req.WeightRule == "" || !allowedWeightRules[*req.WeightRule]) {
		return ToolOutcome{}, errors.New("weight_rule must use a declared value")
	}

	input := ExerciseInput{
		Name: "", Aliases: req.Aliases, PrimaryMuscles: req.Primary,
		SecondaryMuscles: req.Secondary,
	}
	if req.Name != nil {
		input.Name = *req.Name
	}
	if req.Equipment != nil {
		input.Equipment = *req.Equipment
	}
	if req.WeightRule != nil {
		input.WeightRule = *req.WeightRule
	}
	if req.Setting != nil {
		input.Setting = *req.Setting
	}

	var exercise Exercise
	var err error
	if req.Action == "update" {
		if !validRecordID(req.ID, 128) {
			return ToolOutcome{}, ErrToolInvalidID
		}
		id := ExerciseID(strings.ToLower(req.ID))
		// Only the fields explicitly supplied in this request are patched onto
		// the latest row inside the store's CAS loop. A missing pointer/slice
		// leaves the stored value untouched; an explicit empty string/list clears
		// it, matching the legacy tool contract. Re-merging on each retry keeps
		// concurrent partial updates from overwriting one another.
		patch := func(current Exercise) ExerciseInput {
			input := ExerciseInput{
				Name: current.Name, Aliases: current.Aliases,
				PrimaryMuscles: current.PrimaryMuscles, SecondaryMuscles: current.SecondaryMuscles,
				Equipment: current.Equipment, WeightRule: current.WeightRule, Setting: current.Setting,
			}
			if req.Name != nil {
				input.Name = *req.Name
			}
			if req.Aliases != nil {
				input.Aliases = req.Aliases
			}
			if req.Primary != nil {
				input.PrimaryMuscles = req.Primary
			}
			if req.Secondary != nil {
				input.SecondaryMuscles = req.Secondary
			}
			if req.Equipment != nil {
				input.Equipment = *req.Equipment
			}
			if req.WeightRule != nil {
				input.WeightRule = *req.WeightRule
			}
			if req.Setting != nil {
				input.Setting = *req.Setting
			}
			return input
		}
		exercise, err = s.UpdateExercise(ctx, id, patch)
		if err != nil {
			if errors.Is(err, ErrExerciseNameExists) {
				return ToolOutcome{}, fmt.Errorf("exercise already exists: %s", req.ID)
			}
			if errors.Is(err, ErrInvalidExercise) {
				return ToolOutcome{}, errors.New("invalid strength exercise")
			}
			return ToolOutcome{}, err
		}
	} else {
		exercise, err = s.CreateExercise(ctx, input)
		if err != nil {
			if errors.Is(err, ErrInvalidExercise) {
				return ToolOutcome{}, errors.New("invalid strength exercise")
			}
			if errors.Is(err, ErrExerciseNameExists) {
				return ToolOutcome{}, err
			}
			return ToolOutcome{}, err
		}
	}
	return ToolOutcome{Data: toolExerciseDTO{
		ID: string(exercise.ID), Name: exercise.Name, Aliases: exercise.Aliases,
		Primary: exercise.PrimaryMuscles, Secondary: exercise.SecondaryMuscles,
		Equipment: exercise.Equipment, WeightRule: exercise.WeightRule, Setting: exercise.Setting,
	}}, nil
}

func (s *Strength) validatedToolSets(req ToolRequest, exercises map[ExerciseID]Exercise, now time.Time) ([]DraftSet, error) {
	if len(req.Sets) < 1 || len(req.Sets) > maxDraftSets {
		return nil, errors.New("provide 1 to 40 sets")
	}
	rows := make([]DraftSet, 0, len(req.Sets))
	for _, raw := range req.Sets {
		if raw.Weight == nil || math.IsNaN(*raw.Weight) || math.IsInf(*raw.Weight, 0) ||
			*raw.Weight < 0 || *raw.Weight > 1000 ||
			math.Abs(*raw.Weight*100-math.Round(*raw.Weight*100)) > 1e-8 ||
			raw.Reps < 1 || raw.Reps > 1000 {
			return nil, errors.New("each set needs an exercise, weight in kg (two decimals), reps 1 to 1000 and a valid time")
		}
		id := ExerciseID(strings.ToLower(strings.TrimSpace(raw.Exercise)))
		if !validRecordID(string(id), 128) {
			return nil, errors.New("each set needs a valid exercise id")
		}
		exercise, ok := exercises[id]
		if !ok || exercise.DeletedAt != nil {
			return nil, errors.New("exercise not found")
		}
		if exercise.WeightRule == "" {
			return nil, errors.New("ask once how this exercise's weight counts, then update its weight_rule")
		}
		at := now
		if raw.At != nil {
			at = raw.At.UTC()
			if at.IsZero() || at.Before(time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)) || at.After(now.Add(24*time.Hour)) {
				return nil, errors.New("each set needs a valid time")
			}
		}
		rows = append(rows, DraftSet{ExerciseID: id, WeightKg: *raw.Weight, Reps: raw.Reps, Warmup: raw.Warmup, At: &at})
	}
	return rows, nil
}

func validatedToolPlanEntries(sets []ToolSet, exercises map[ExerciseID]Exercise) ([]PlanEntry, error) {
	if len(sets) < 1 || len(sets) > maxDraftSets {
		return nil, errors.New("provide 1 to 40 sets")
	}
	entries := make([]PlanEntry, 0, len(sets))
	for _, raw := range sets {
		if raw.Weight != nil && *raw.Weight != 0 {
			return nil, fmt.Errorf("%w: target weight is unsupported in plan drafts. Use weight 0", ErrInvalidPlan)
		}
		if raw.Warmup || raw.At != nil {
			return nil, fmt.Errorf("%w: leave warmup and at unset for plan drafts", ErrInvalidPlan)
		}
		entry := PlanEntry{
			ExerciseID: ExerciseID(strings.ToLower(strings.TrimSpace(raw.Exercise))),
			Sets:       1,
			Reps:       raw.Reps,
		}
		// Fold only adjacent identical sets to preserve the prescribed order.
		if n := len(entries); n > 0 && entries[n-1].ExerciseID == entry.ExerciseID && entries[n-1].Reps == entry.Reps {
			entries[n-1].Sets++
			continue
		}
		entries = append(entries, entry)
	}
	for _, entry := range entries {
		if err := validatePlanEntry(entry, exercises); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func (s *Strength) toolLogSets(ctx context.Context, req ToolRequest) (ToolOutcome, error) {
	exercises, err := s.exerciseMap(ctx)
	if err != nil {
		return ToolOutcome{}, err
	}
	rows, err := s.validatedToolSets(req, exercises, s.clock.Now().UTC())
	if err != nil {
		return ToolOutcome{}, err
	}
	inputs := make([]LogSetInput, 0, len(rows))
	for i, row := range rows {
		_ = i
		inputs = append(inputs, LogSetInput{
			ID: SetID(newOpaqueID("set")), ExerciseID: row.ExerciseID,
			WeightKg: row.WeightKg, Reps: row.Reps, Warmup: row.Warmup, At: row.At,
		})
	}
	saved, err := s.LogSets(ctx, inputs)
	if err != nil {
		return ToolOutcome{}, err
	}
	out := make([]toolSetDTO, 0, len(saved))
	for _, set := range saved {
		out = append(out, toolSetDTOFrom(set))
	}
	return ToolOutcome{Data: out}, nil
}

func (s *Strength) toolDraft(ctx context.Context, req ToolRequest, conversationID, lang string) (ToolOutcome, error) {
	if conversationID == "" {
		return ToolOutcome{}, errors.New("draft needs its calling Health conversation")
	}
	exercises, err := s.exerciseMap(ctx)
	if err != nil {
		return ToolOutcome{}, err
	}
	now := s.clock.Now()
	kind := DraftWorkout
	var body DraftBody
	var planDay *time.Time
	if req.Plan {
		kind = DraftPlan
		body.PlanEntries, err = validatedToolPlanEntries(req.Sets, exercises)
		day := now.In(s.location)
		y, m, d := day.Date()
		midnight := time.Date(y, m, d, 0, 0, 0, 0, s.location)
		planDay = &midnight
	} else {
		body.Sets, err = s.validatedToolSets(req, exercises, now.UTC())
	}
	if err != nil {
		return ToolOutcome{}, err
	}
	draftID := DraftID(newOpaqueID("draft"))
	cardID := CardID("health-strength-" + string(draftID))
	draft := Draft{
		ID: draftID, Kind: kind, Status: DraftOpen, Revision: 1,
		Body: body, PlanDay: planDay,
		Card: CardReference{
			ID: cardID, ConversationID: conversationID, Version: 1, Revision: 1,
		},
		CreatedAt: now, UpdatedAt: now,
	}
	if _, err := s.store.CreateDraft(ctx, draft); err != nil {
		return ToolOutcome{}, err
	}
	view, err := s.cardView(draft, nil, lang)
	if err != nil {
		return ToolOutcome{}, err
	}
	return ToolOutcome{
		Data: map[string]any{
			"draft": string(draftID), "card": string(cardID), "sets": len(req.Sets),
			"message": "The card is in the conversation. Wait for the owner to tap; do not ask again.",
		},
		Draft: &ToolDraftView{
			DraftID: string(draftID), CardID: string(cardID), Version: 1,
			ConversationID: conversationID, View: view,
		},
	}, nil
}

func (s *Strength) toolUndo(ctx context.Context, id string) (ToolOutcome, error) {
	if !validRecordID(id, 128) {
		return ToolOutcome{}, ErrToolInvalidID
	}
	set, changed, err := s.UndoSet(ctx, SetID(strings.ToLower(id)))
	if err != nil {
		return ToolOutcome{}, err
	}
	if set == nil {
		return ToolOutcome{Data: nil}, nil
	}
	_ = changed
	return ToolOutcome{Data: toolSetDTOFrom(*set)}, nil
}

func (s *Strength) toolHistory(ctx context.Context, req ToolRequest) (ToolOutcome, error) {
	days := req.Days
	if days == 0 {
		days = 30
	}
	if days < 1 || days > 366 {
		return ToolOutcome{}, errors.New("days must be 1 to 366")
	}
	if req.ID != "" && !validRecordID(req.ID, 128) {
		return ToolOutcome{}, ErrToolInvalidID
	}
	now := s.clock.Now().In(s.location)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.location).
		AddDate(0, 0, 1-days)
	// Half-open store window: tomorrow's midnight includes sets logged at
	// the current instant in today's group.
	end := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.location).
		AddDate(0, 0, 1)
	filter := SetFilter{
		ExerciseID: ExerciseID(strings.ToLower(req.ID)),
		From:       start, Until: end, ActiveOnly: true,
	}
	if req.ID == "" {
		filter.Limit = 500
	}
	rows, err := s.store.ListSets(ctx, filter)
	if err != nil {
		return ToolOutcome{}, err
	}
	daysOut := map[string][]toolSetDTO{}
	for _, set := range rows {
		day := set.At.In(s.location).Format("2006-01-02")
		daysOut[day] = append(daysOut[day], toolSetDTOFrom(set))
	}
	return ToolOutcome{Data: daysOut}, nil
}

func (s *Strength) toolShow(ctx context.Context, id, conversationID, lang string) (ToolOutcome, error) {
	if !validRecordID(id, 128) {
		return ToolOutcome{}, ErrToolInvalidID
	}
	draft, err := s.store.Draft(ctx, DraftID(strings.ToLower(id)))
	if err != nil {
		return ToolOutcome{}, err
	}
	if draft == nil {
		return ToolOutcome{}, ErrDraftNotFound
	}
	if draft.Status.Settled() {
		return ToolOutcome{}, ErrDraftSettled
	}
	if conversationID != "" && draft.Card.ConversationID != "" && draft.Card.ConversationID != conversationID {
		return ToolOutcome{}, ErrToolConversation
	}
	view, err := s.cardView(*draft, nil, lang)
	if err != nil {
		return ToolOutcome{}, err
	}
	sets := len(draft.Body.Sets)
	if draft.Kind == DraftPlan && !draft.IsLegacyOpenDraft() {
		sets = 0
		for _, entry := range draft.Body.PlanEntries {
			sets += entry.Sets
		}
	}
	return ToolOutcome{
		Data: map[string]any{
			"draft": string(draft.ID), "card": string(draft.Card.ID), "sets": sets,
			"message": "The card is in the conversation. Wait for the owner to tap; do not ask again.",
		},
		Draft: &ToolDraftView{
			DraftID: string(draft.ID), CardID: string(draft.Card.ID), Version: draft.Card.Version,
			ConversationID: draft.Card.ConversationID, View: view,
		},
	}, nil
}

// CardSettlementView re-reads the current card view after HandleCardAction.
func (s *Strength) CardSettlementView(ctx context.Context, cardID CardID, lang string) (*Draft, *wire.View, error) {
	draft, err := s.store.DraftByCard(ctx, cardID)
	if err != nil {
		return nil, nil, err
	}
	if draft == nil {
		return nil, nil, nil
	}
	view, err := s.CardView(ctx, draft.ID, lang)
	if err != nil {
		return draft, nil, err
	}
	return draft, view, nil
}

// Location exposes the owner calendar zone used for report day attribution.
func (s *Strength) Location() *time.Location {
	if s.location == nil {
		return time.UTC
	}
	return s.location
}
