package strength

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
)

const maxLoggedSets = 40

var earliestLoggedSetAt = time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)

// LogSetInput is one directly logged set. The caller supplies ID so a retried
// batch can be recognized durably. At nil means the service's current time;
// WorkoutID empty selects the latest eligible workout using the legacy window.
type LogSetInput struct {
	ID         SetID
	ExerciseID ExerciseID
	WeightKg   float64
	Reps       int
	Warmup     bool
	At         *time.Time
	WorkoutID  WorkoutID
}

// SetWriter is the optional direct-logging extension implemented by
// RecordStore. Stores that only support drafts do not need to implement it.
type SetWriter interface {
	AddSets(ctx context.Context, sets []Set) ([]Set, error)
	UndoSet(ctx context.Context, id SetID, at time.Time) (*Set, bool, error)
}

// LogSets records one batch of 1 to 40 sets. Existing IDs return their original
// rows, including rows later undone or orphaned by exercise deletion, instead
// of being inserted again. AddSets resolves those IDs before checking exercise
// activity, so only genuinely new sets require an active exercise.
func (s *Strength) LogSets(ctx context.Context, inputs []LogSetInput) ([]Set, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	writer, ok := s.store.(SetWriter)
	if !ok {
		return nil, ErrUnavailable
	}
	if len(inputs) < 1 || len(inputs) > maxLoggedSets {
		return nil, ErrInvalidSet
	}
	now := s.clock.Now().UTC()
	latest := now.Add(24 * time.Hour)

	sets := make([]Set, len(inputs))
	for i, input := range inputs {
		if !validRecordID(string(input.ID), 128) ||
			!validRecordID(string(input.ExerciseID), 128) ||
			input.WorkoutID != "" && !validRecordID(string(input.WorkoutID), 128) ||
			!validLogWeight(input.WeightKg) || input.Reps < 1 || input.Reps > 1000 {
			return nil, ErrInvalidSet
		}
		at := now
		if input.At != nil {
			at = *input.At
			if at.IsZero() || at.Before(earliestLoggedSetAt) || at.After(latest) {
				return nil, ErrInvalidSet
			}
		}
		sets[i] = Set{
			ID: input.ID, ExerciseID: input.ExerciseID, WeightKg: input.WeightKg,
			Reps: input.Reps, Warmup: input.Warmup, At: at.UTC(),
			WorkoutID: input.WorkoutID, CreatedAt: now,
		}
	}
	return writer.AddSets(ctx, sets)
}

// UndoSet tombstones an active set. Missing IDs and already-undone sets return
// changed=false; the returned row is nil only when the ID does not exist.
func (s *Strength) UndoSet(ctx context.Context, id SetID) (*Set, bool, error) {
	if s.store == nil {
		return nil, false, ErrUnavailable
	}
	writer, ok := s.store.(SetWriter)
	if !ok {
		return nil, false, ErrUnavailable
	}
	if !validRecordID(string(id), 128) {
		return nil, false, ErrInvalidSet
	}
	return writer.UndoSet(ctx, id, s.clock.Now().UTC())
}

// UndoToolSet returns the legacy tool result and whether it tombstoned a set.
func (s *Strength) UndoToolSet(ctx context.Context, id string) (ToolOutcome, bool, error) {
	if s.store == nil {
		return ToolOutcome{}, false, ErrUnavailable
	}
	if !validRecordID(id, 128) {
		return ToolOutcome{}, false, ErrToolInvalidID
	}
	set, changed, err := s.UndoSet(ctx, SetID(strings.ToLower(id)))
	if err != nil || set == nil {
		return ToolOutcome{}, false, err
	}
	return ToolOutcome{Data: toolSetDTOFrom(*set)}, changed, nil
}

func validLogWeight(weight float64) bool {
	return !math.IsNaN(weight) && !math.IsInf(weight, 0) && weight >= 0 && weight <= 1000 &&
		math.Abs(weight*100-math.Round(weight*100)) <= 1e-8
}

var _ SetWriter = (*RecordStore)(nil)

// AddSets commits all new rows in one record batch. Exercise checks and set
// inserts share that batch, so a concurrent exercise deletion cannot be
// bypassed. CAS conflicts are reconciled by reading the committed IDs again.
func (s *RecordStore) AddSets(ctx context.Context, incoming []Set) ([]Set, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	if len(incoming) == 0 {
		return []Set{}, nil
	}
	ids := make([]string, len(incoming))
	for i, set := range incoming {
		ids[i] = setRecordKey(set.ID)
	}

	for attempt := 0; attempt < recordCASAttempts; attempt++ {
		persisted, err := recordio.GetMany(ctx, s.hub, colSets, uniqueStrings(ids))
		if err != nil {
			return nil, err
		}
		ops := make([]wire.RecordOperation, 0, len(incoming)*2)
		checkedExercises := map[ExerciseID]bool{}
		staged := map[SetID]bool{}
		var workouts []Workout
		workoutsLoaded := false

		for _, set := range incoming {
			if _, ok := persisted[setRecordKey(set.ID)]; ok || staged[set.ID] {
				continue
			}
			exercise, record, found, err := s.exercise(ctx, set.ExerciseID)
			if err != nil {
				return nil, err
			}
			if !found || exercise.DeletedAt != nil {
				return nil, ErrInvalidSet
			}
			if !checkedExercises[set.ExerciseID] {
				ops = append(ops, recordio.Check(colExercises, exerciseRecordKey(exercise.ID), record.Seq))
				checkedExercises[set.ExerciseID] = true
			}
			if set.WorkoutID == "" {
				if !workoutsLoaded {
					workouts, err = s.workoutWindows(ctx)
					if err != nil {
						return nil, err
					}
					workoutsLoaded = true
				}
				set.WorkoutID = eligibleWorkoutID(workouts, set.At)
			}
			op, err := recordio.PutJSON(colSets, setRecordKey(set.ID), 0, []byte(setRecordKey(set.ID)), setToDTO(set))
			if err != nil {
				return nil, err
			}
			ops = append(ops, op)
			staged[set.ID] = true
		}

		if len(ops) > 0 {
			if err := recordio.Commit(ctx, s.hub, ops); err != nil {
				if recordio.IsConflict(err) {
					continue
				}
				return nil, err
			}
		}
		return s.setsInInputOrder(ctx, incoming)
	}
	return nil, ErrUnavailable
}

// UndoSet performs one conditional update and does not write or advance the
// record sequence when the row already has a deletion timestamp.
func (s *RecordStore) UndoSet(ctx context.Context, id SetID, at time.Time) (*Set, bool, error) {
	if err := s.ready(); err != nil {
		return nil, false, err
	}
	key := setRecordKey(id)
	for attempt := 0; attempt < recordCASAttempts; attempt++ {
		record, found, err := recordio.Get(ctx, s.hub, colSets, key)
		if err != nil || !found {
			return nil, false, err
		}
		dto, err := decodeJSON[setDTO](record)
		if err != nil {
			return nil, false, err
		}
		set := setFromDTO(dto, record.Seq)
		if set.DeletedAt != nil {
			return &set, false, nil
		}
		deleted := at
		if deleted.IsZero() {
			deleted = time.Now().UTC()
		}
		set.DeletedAt = &deleted
		op, err := recordio.PutJSON(colSets, key, record.Seq, []byte(key), setToDTO(set))
		if err != nil {
			return nil, false, err
		}
		if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{op}); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			return nil, false, err
		}
		updated, _, found, err := s.setRecord(ctx, id)
		if err != nil || !found {
			return nil, false, err
		}
		return &updated, true, nil
	}
	return nil, false, ErrUnavailable
}

func (s *RecordStore) setRecord(ctx context.Context, id SetID) (Set, recordio.Record, bool, error) {
	record, found, err := recordio.Get(ctx, s.hub, colSets, setRecordKey(id))
	if err != nil || !found {
		return Set{}, record, found, err
	}
	dto, err := decodeJSON[setDTO](record)
	if err != nil {
		return Set{}, record, false, err
	}
	return setFromDTO(dto, record.Seq), record, true, nil
}

func (s *RecordStore) setsInInputOrder(ctx context.Context, incoming []Set) ([]Set, error) {
	ids := make([]string, len(incoming))
	for i, set := range incoming {
		ids[i] = setRecordKey(set.ID)
	}
	records, err := recordio.GetMany(ctx, s.hub, colSets, uniqueStrings(ids))
	if err != nil {
		return nil, err
	}
	out := make([]Set, len(incoming))
	for i, id := range incoming {
		record, ok := records[setRecordKey(id.ID)]
		if !ok {
			return nil, fmt.Errorf("strength: committed set %s is missing", id.ID)
		}
		dto, err := decodeJSON[setDTO](record)
		if err != nil {
			return nil, err
		}
		out[i] = setFromDTO(dto, record.Seq)
	}
	return out, nil
}

func (s *RecordStore) workoutWindows(ctx context.Context) ([]Workout, error) {
	records, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{Collection: colWorkouts, Order: "sort_asc"})
	if err != nil {
		return nil, err
	}
	out := make([]Workout, 0, len(records))
	for _, record := range records {
		if len(record.Key) < len(workoutKeyPrefix) || record.Key[:len(workoutKeyPrefix)] != workoutKeyPrefix {
			continue
		}
		dto, err := decodeJSON[workoutDTO](record)
		if err != nil {
			return nil, err
		}
		out = append(out, Workout{ID: dto.ID, Start: dto.Start, End: dto.End})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Start.Equal(out[j].Start) {
			return out[i].ID < out[j].ID
		}
		return out[i].Start.After(out[j].Start)
	})
	return out, nil
}

func eligibleWorkoutID(workouts []Workout, at time.Time) WorkoutID {
	for _, workout := range workouts {
		if !at.Before(workout.Start.Add(-30*time.Minute)) && !at.After(workout.End.Add(3*time.Hour)) {
			return workout.ID
		}
	}
	return ""
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}
