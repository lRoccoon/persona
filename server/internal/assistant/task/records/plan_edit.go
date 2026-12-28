package records

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/db"
)

// CheckStanding checks the setting under the standing authorization lock
// for stores without a transaction that compares both revisions.
type CheckStanding func(context.Context, int64, func() (bool, error)) (bool, error)

func (b *Plans) MoveAuthorized(ctx context.Context, store platform.Store, row *db.TaskPlanRow, from string, previous *time.Time, key string, rev int64, check CheckStanding) (bool, error) {
	if writer, ok := store.(interface {
		UpdateTaskPlanWithSettingRevision(context.Context, string, string, string, json.RawMessage, time.Time, *time.Time, string, int64) (bool, error)
	}); ok {
		row.UpdatedAt = time.Now().UTC()
		moved, err := writer.UpdateTaskPlanWithSettingRevision(ctx, row.ID, from, row.State, row.Tasks, row.UpdatedAt, previous, key, rev)
		if moved && err == nil {
			traytell.Invalidate()
		}
		return moved, err
	}
	return check(ctx, rev, func() (bool, error) { return b.Move(ctx, store, row, from, previous) })
}

// PlanTaskChange translates between the service's task and the stored form.
// Stores with a row editor return the whole saved plan. Other stores edit
// one task of a detached plan and compare its state before publishing.
type PlanTaskChange interface {
	EditStored(json.RawMessage) (json.RawMessage, error)
	EditSnapshot(db.TaskPlanRow, int) (json.RawMessage, bool, error)
	PublishSaved(context.Context, db.TaskPlanRow)
}

func (b *Plans) EditTask(ctx context.Context, store platform.Store, id string, index int, key string, revision *int64, check CheckStanding, change PlanTaskChange) (bool, error) {
	defer b.editing(id)()
	publish := func(row *db.TaskPlanRow, changed bool, err error) (bool, error) {
		if err == nil && changed {
			change.PublishSaved(ctx, *row)
		}
		return changed, err
	}
	edit := func() (bool, error) {
		if writer, ok := store.(interface {
			EditStartedPlanTask(context.Context, string, int, func(json.RawMessage) (json.RawMessage, error)) (*db.TaskPlanRow, bool, error)
		}); ok {
			return publish(writer.EditStartedPlanTask(ctx, id, index, change.EditStored))
		}
		row, err := b.Load(ctx, store, id)
		if err != nil || row.State != "started" {
			return false, err
		}
		tasks, ok, err := change.EditSnapshot(row, index)
		if err != nil || !ok {
			return false, err
		}
		row.Tasks = tasks
		moved, err := b.Move(ctx, store, &row, "started", nil)
		return publish(&row, moved, err)
	}
	if revision == nil {
		return edit()
	}
	if writer, ok := store.(interface {
		EditStartedPlanTaskWithSettingRevision(context.Context, string, int, string, int64, func(json.RawMessage) (json.RawMessage, error)) (*db.TaskPlanRow, bool, error)
	}); ok {
		return publish(writer.EditStartedPlanTaskWithSettingRevision(ctx, id, index, key, *revision, change.EditStored))
	}
	return check(ctx, *revision, edit)
}

// SaveAdmission preserves sibling progress on a permission resume. A rejected
// comparison re-reads the current version before merging the exclusions again.
func (b *Plans) SaveAdmission(ctx context.Context, store platform.Store, row *db.TaskPlanRow, merge func(db.TaskPlanRow) (json.RawMessage, error), closed error) (bool, error) {
	defer b.editing(row.ID)()
	saved, err := permconfirm.RetrySavePlan(3, func() (bool, error) {
		cur, err := b.Load(ctx, store, row.ID)
		if err != nil {
			return false, err
		}
		if cur.State != "started" {
			return false, closed
		}
		row.Tasks, err = merge(cur)
		if err != nil {
			return false, err
		}
		return b.Move(ctx, store, row, "started", &cur.UpdatedAt)
	})
	if err == nil && !saved {
		return false, closed
	}
	return saved, err
}

// Settle saves a decision about a plan still in from over the progress its other tasks keep saving, and publishes it
// before the next edit can save: clients replace the card with each broadcast, so a later save must also be the later
// broadcast. decide reports false once the plan no longer takes the decision, which returns closed.
func (b *Plans) Settle(ctx context.Context, store platform.Store, id, from string, decide func(db.TaskPlanRow) (db.TaskPlanRow, bool), publish func(db.TaskPlanRow), closed error) error {
	defer b.editing(id)()
	var next db.TaskPlanRow
	saved, err := permconfirm.RetrySavePlan(3, func() (bool, error) {
		cur, err := b.Load(ctx, store, id)
		if err != nil {
			return false, err
		}
		ok := cur.State == from
		if ok {
			next, ok = decide(cur)
		}
		if !ok {
			return false, closed
		}
		return b.MoveCovered(ctx, store, &next, from, cur.UpdatedAt)
	})
	if err != nil {
		return err
	}
	if !saved {
		return closed
	}
	publish(next)
	return nil
}

// ReconcileCoverage rechecks that the plan is still open after admission.
// Only the winning revision can clear the overlap cache and publish the card.
func (b *Plans) ReconcileCoverage(ctx context.Context, store platform.Store, id string, cover func(db.TaskPlanRow) (db.TaskPlanRow, bool), publish func(db.TaskPlanRow)) {
	defer b.editing(id)()
	cur, err := b.Load(ctx, store, id)
	if err != nil || cur.State != "open" {
		return
	}
	next, changed := cover(cur)
	if !changed {
		return
	}
	if moved, err := b.MoveCovered(ctx, store, &next, "open", cur.UpdatedAt); err == nil && moved {
		publish(next)
	}
}

// QueueChange describes a single comparison of the exact queue and its task
// binding. A placement decision travels with the same write.
type QueueChange struct {
	todo                             string
	expected, replacement, placement json.RawMessage
	run                              *db.TodoRun
	gate                             *db.TodoDispatchGate
	attempt                          *string
	quota                            *time.Time
}

func CompareQueue(todo string, expected, replacement, placement json.RawMessage) QueueChange {
	return QueueChange{todo: todo, expected: expected, replacement: replacement, placement: placement}
}

func (c QueueChange) ForRun(run *db.TodoRun, gate *db.TodoDispatchGate) QueueChange {
	c.run, c.gate = run, gate
	return c
}

func (c QueueChange) Reconnecting(key string) QueueChange {
	c.attempt = &key
	return c
}

func (c QueueChange) ClaimQuota(since time.Time) QueueChange {
	c.quota = &since
	return c
}

type QuotaQueueStore interface {
	UnstartedQueuedTodo(context.Context, string, string, time.Time) (bool, error)
	ClaimUnstartedTaskQueue(context.Context, string, int, string, time.Time, json.RawMessage, json.RawMessage, json.RawMessage, time.Time, *db.TodoDispatchGate) (bool, error)
}

type PlanQueueEdit interface {
	PrepareQueue(context.Context, db.TaskPlanRow, int) (QueueChange, bool)
	QueueTasks(context.Context) (json.RawMessage, bool)
	PublishQueue(context.Context, time.Time)
}

func (b *Plans) ReplaceQueue(ctx context.Context, store platform.Store, id string, index int, change PlanQueueEdit) (bool, error) {
	defer b.editing(id)()
	row, err := b.Load(ctx, store, id)
	if err != nil || row.State != "started" {
		return false, nil
	}
	q, ok := change.PrepareQueue(ctx, row, index)
	if !ok {
		return false, nil
	}
	var moved bool
	if q.quota != nil && store != nil {
		writer, ok := store.(QuotaQueueStore)
		if !ok {
			return false, nil
		}
		row.UpdatedAt = time.Now().UTC()
		moved, err = writer.ClaimUnstartedTaskQueue(ctx, id, index, q.todo, *q.quota, q.expected, q.replacement, q.placement, row.UpdatedAt, q.gate)
	} else if writer, ok := store.(interface {
		CompareTaskQueue(context.Context, string, int, string, json.RawMessage, json.RawMessage, json.RawMessage, *db.TodoRun, time.Time, *db.TodoDispatchGate) (bool, error)
	}); ok {
		row.UpdatedAt = time.Now().UTC()
		if retry, ok := store.(interface {
			CompareTaskQueueAttempt(context.Context, string, int, string, json.RawMessage, json.RawMessage, json.RawMessage, *db.TodoRun, string, time.Time, *db.TodoDispatchGate) (bool, error)
		}); q.attempt != nil && ok {
			moved, err = retry.CompareTaskQueueAttempt(ctx, id, index, q.todo, q.expected, q.replacement, q.placement, q.run, *q.attempt, row.UpdatedAt, q.gate)
		} else {
			moved, err = writer.CompareTaskQueue(ctx, id, index, q.todo, q.expected, q.replacement, q.placement, q.run, row.UpdatedAt, q.gate)
		}
	} else {
		row.Tasks, ok = change.QueueTasks(ctx)
		if !ok {
			return false, nil
		}
		moved, err = b.Move(ctx, store, &row, "started", nil)
	}
	if err == nil && moved {
		change.PublishQueue(ctx, row.UpdatedAt)
	}
	return moved, err
}
