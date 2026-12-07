package ownerwordstest

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/triage"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
)

// What the Task Workspace's side of the triage keeps, in memory, as db/task_workspace_words.go keeps it: the links of
// lines to tasks, the tasks the triage opened, the owner's open tasks (Tasks, which a test fills and CreateTask adds
// to), the chat search turns around a line (Turns, by its item id), and the background lease (Busy: another holder
// has it).
type taskWords struct {
	links  map[int64]db.TaskWordsLink
	opened map[string]db.TaskWordsOpened
	seen   map[string]time.Time
	held   string
}

var _ triage.Store = (*Store)(nil)

func (s *Store) words() *taskWords {
	if s.tw == nil {
		s.tw = &taskWords{links: map[int64]db.TaskWordsLink{}, opened: map[string]db.TaskWordsOpened{}, seen: map[string]time.Time{}}
	}
	return s.tw
}

// SortOwnerUtteranceInto records a triage's result with its link and opened task, unless the owner corrected the line.
func (s *Store) SortOwnerUtteranceInto(_ context.Context, x db.OwnerUtteranceSorting) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.FailSorts > 0 {
		s.FailSorts--
		return errors.New("ownerwordstest: the database failed")
	}
	i := slices.IndexFunc(s.rows, func(r db.OwnerUtteranceRow) bool { return r.ID == x.Triage.ID })
	switch {
	case i < 0:
		return db.ErrUtteranceMissing
	case s.rows[i].Corrected != "":
		return db.ErrUtteranceCorrected
	}
	t := x.Triage
	s.rows[i].TriageState, s.rows[i].Triage, s.rows[i].TriageReason, s.rows[i].TriageModel = t.State, t.Triage, t.Reason, t.Model
	s.rows[i].TriagePromptVersion, s.rows[i].TriagedAt = t.PromptVersion, t.At
	w := s.words()
	old, linked := w.links[t.ID]
	if x.Link == nil {
		if linked && old.By != db.TaskWordsByOwner {
			delete(w.links, t.ID)
		}
		return nil
	}
	if !linked || old.By != db.TaskWordsByOwner {
		w.links[t.ID] = *x.Link
	}
	if x.Opened != nil {
		if _, ok := w.opened[x.Opened.TaskID]; !ok {
			w.opened[x.Opened.TaskID] = *x.Opened
		}
	}
	return nil
}

// CorrectOwnerUtterance records the owner's correction and moves the line's link to the task it names.
func (s *Store) CorrectOwnerUtterance(_ context.Context, c db.OwnerUtteranceCorrection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.rows, func(r db.OwnerUtteranceRow) bool { return r.ID == c.ID })
	if i < 0 {
		return db.ErrUtteranceMissing
	}
	s.rows[i].Corrected, s.rows[i].CorrectedAt = c.Corrected, c.At
	w := s.words()
	if c.TaskID == "" {
		delete(w.links, c.ID)
		return nil
	}
	w.links[c.ID] = db.TaskWordsLink{UtteranceID: c.ID, TaskID: c.TaskID, By: db.TaskWordsByOwner, At: c.At}
	return nil
}

// TaskOwnerUtterances are the lines linked to task, oldest first.
func (s *Store) TaskOwnerUtterances(_ context.Context, task string) ([]db.OwnerUtteranceRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.OwnerUtteranceRow
	for _, r := range s.rows {
		if l, ok := s.words().links[r.ID]; ok && l.TaskID == task {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.OwnerUtteranceRow) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	return out, nil
}

// SeeTaskWordsTask records that the owner has seen a task the triage opened.
func (s *Store) SeeTaskWordsTask(_ context.Context, task string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.words()
	if _, ok := w.opened[task]; ok {
		if _, seen := w.seen[task]; !seen {
			w.seen[task] = at
		}
	}
	return nil
}

// PendingOwnerUtterances are the pending lines the owner did not sort, at or after since, newest first.
func (s *Store) PendingOwnerUtterances(_ context.Context, since time.Time, limit int) ([]db.OwnerUtteranceRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.pending(since)
	return out[:min(len(out), limit)], nil
}

// PendingOwnerUtteranceCount is how many lines PendingOwnerUtterances would read without a limit.
func (s *Store) PendingOwnerUtteranceCount(_ context.Context, since time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts++
	return len(s.pending(since)), nil
}

// Counts is how often the pending lines were counted (the triage's loop counts them before each round it may start).
func (s *Store) Counts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts
}

func (s *Store) pending(since time.Time) []db.OwnerUtteranceRow {
	var out []db.OwnerUtteranceRow
	for _, r := range s.rows {
		if r.TriageState == db.UtteranceStatePending && r.Corrected == "" && !r.At.Before(since) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.OwnerUtteranceRow) int { return cmp.Or(b.At.Compare(a.At), cmp.Compare(b.ID, a.ID)) })
	return out
}

// OwnerUtteranceCorrections are the owner's latest corrections, newest first.
func (s *Store) OwnerUtteranceCorrections(_ context.Context, limit int) ([]db.OwnerUtteranceRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.OwnerUtteranceRow
	for _, r := range s.rows {
		if r.Corrected != "" {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.OwnerUtteranceRow) int {
		return cmp.Or(b.CorrectedAt.Compare(a.CorrectedAt), cmp.Compare(b.ID, a.ID))
	})
	return out[:min(len(out), limit)], nil
}

// TriageTasks are Tasks, the most recently updated first, whatever the span (the fake keeps no times of its tasks;
// db.TriageTasks holds to the span).
func (s *Store) TriageTasks(_ context.Context, _ db.TriageTaskSpan, limit int) ([]db.TriageTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.Tasks)
	slices.SortStableFunc(out, func(a, b db.TriageTask) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return out[:min(len(out), limit)], nil
}

// LatestTaskWords are each task's perTask latest linked lines, newest first.
func (s *Store) LatestTaskWords(_ context.Context, tasks []string, perTask int) ([]db.TaskWordsLine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskWordsLine
	for _, task := range tasks {
		var lines []db.TaskWordsLine
		for _, r := range s.rows {
			if l, ok := s.words().links[r.ID]; ok && l.TaskID == task {
				lines = append(lines, db.TaskWordsLine{TaskID: task, At: r.At, Text: r.Text})
			}
		}
		slices.SortFunc(lines, func(a, b db.TaskWordsLine) int { return b.At.Compare(a.At) })
		out = append(out, lines[:min(len(lines), perTask)]...)
	}
	return out, nil
}

// SessionTaskHints are, for each session with lines linked since since, the task of its latest one and how many of
// its lines since then are on that task.
func (s *Store) SessionTaskHints(_ context.Context, since time.Time) ([]db.SessionTaskWords, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	latest := map[[2]string]db.SessionTaskWords{}
	var order [][2]string
	for _, r := range s.rows {
		l, ok := s.words().links[r.ID]
		if !ok || r.At.Before(since) {
			continue
		}
		key := [2]string{r.MachineID, r.SessionID}
		h, seen := latest[key]
		if !seen {
			order = append(order, key)
		}
		if !seen || r.At.After(h.Last) {
			latest[key] = db.SessionTaskWords{MachineID: r.MachineID, SessionID: r.SessionID, TaskID: l.TaskID, Last: r.At}
		}
	}
	var out []db.SessionTaskWords
	for _, key := range order {
		h := latest[key]
		for _, r := range s.rows {
			if l, ok := s.words().links[r.ID]; ok && !r.At.Before(since) && r.MachineID == h.MachineID && r.SessionID == h.SessionID && l.TaskID == h.TaskID {
				h.Lines++
			}
		}
		out = append(out, h)
	}
	return out, nil
}

// TriageOpenedTaskIDs are the tasks the triage opened itself (Opened), in order.
func (s *Store) TriageOpenedTaskIDs(context.Context) ([]string, error) {
	return slices.Sorted(maps.Keys(s.Opened())), nil
}

// SearchTurnReply are Turns[item]: the turns before it, and its reply (the assistant's items, then the owner's next
// message) as the test gives it.
func (s *Store) SearchTurnReply(_ context.Context, _, _, item string, before, _ int) ([]db.SearchItemRow, []db.SearchItemRow, error) {
	t := s.Turns[item]
	return t[0][max(0, len(t[0])-before):], t[1], nil
}

// SearchLaterTurns are Later[item].
func (s *Store) SearchLaterTurns(_ context.Context, _, _, item string, _ int) ([]db.SearchItemRow, error) {
	return s.Later[item], nil
}

// PruneTaskWords deletes the links and opened rows of tasks not in Tasks.
func (s *Store) PruneTaskWords(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.words()
	for id, l := range w.links {
		if !s.hasTask(l.TaskID) {
			delete(w.links, id)
		}
	}
	for id := range w.opened {
		if !s.hasTask(id) {
			delete(w.opened, id)
		}
	}
	return nil
}

func (s *Store) hasTask(id string) bool {
	return slices.ContainsFunc(s.Tasks, func(t db.TriageTask) bool { return t.ID == id })
}

// GetTodo is the task of Tasks with id, or db.ErrTodoNotFound.
func (s *Store) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.Tasks {
		if t.ID == id {
			return &db.TodoRow{ID: t.ID, Title: t.Title, Notes: t.Notes, Project: t.Project, ItemType: db.ItemTypeTask}, nil
		}
	}
	return nil, db.ErrTodoNotFound
}

// SetBusy says whether another holder has the background lease, while a triage may run.
func (s *Store) SetBusy(busy bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Busy = busy
}

// AcquireManagerBackgroundLease grants the lease unless Busy says another holder has it.
func (s *Store) AcquireManagerBackgroundLease(_ context.Context, name, holder string, ttl time.Duration) (*db.ManagerBackgroundLease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leaseRequests++
	w := s.words()
	if s.Busy || w.held != "" && w.held != holder {
		return nil, nil
	}
	w.held = holder
	return &db.ManagerBackgroundLease{Name: name, Holder: holder, Token: holder, ExpiresAt: time.Now().Add(ttl)}, nil
}

// LeaseRequests counts attempts to acquire a background lease.
func (s *Store) LeaseRequests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leaseRequests
}

// RenewManagerBackgroundLease counts a renewal (Renewals) and answers what OnRenew says; without OnRenew it keeps the
// lease its holder has, and answers db.ErrConversationLeaseLost to any other.
func (s *Store) RenewManagerBackgroundLease(_ context.Context, l *db.ManagerBackgroundLease, ttl time.Duration) error {
	s.mu.Lock()
	s.renewals++
	on, held := s.OnRenew, l != nil && s.words().held == l.Holder
	s.mu.Unlock()
	if on != nil {
		return on()
	}
	if !held {
		return db.ErrConversationLeaseLost
	}
	l.ExpiresAt = time.Now().Add(ttl)
	return nil
}

// Renewals is how many times a lease was renewed.
func (s *Store) Renewals() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.renewals
}

// ReleaseManagerBackgroundLease lets the lease go.
func (s *Store) ReleaseManagerBackgroundLease(_ context.Context, l *db.ManagerBackgroundLease) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l != nil && s.words().held == l.Holder {
		s.words().held = ""
	}
	return nil
}

// Links are the Task Workspace's links of lines to tasks, by line.
func (s *Store) Links() map[int64]db.TaskWordsLink {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[int64]db.TaskWordsLink{}
	for id, l := range s.words().links {
		out[id] = l
	}
	return out
}

// Opened are the tasks the triage opened, by task, and whether the owner has seen each.
func (s *Store) Opened() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]bool{}
	for id := range s.words().opened {
		_, seen := s.words().seen[id]
		out[id] = seen
	}
	return out
}

// OpenedLane is the lane the triage opened task in (machine, session), "" for none.
func (s *Store) OpenedLane(task string) (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.words().opened[task]
	return o.LaneMachine, o.LaneSession
}

// Put stores r as a pending line and is its id; a test's way to fill the queue.
func (s *Store) Put(r db.OwnerUtteranceRow) int64 {
	if len(r.Evidence) == 0 {
		r.Evidence = []byte(`{}`)
	}
	if ok, err := s.PutOwnerUtterance(context.Background(), r); !ok || err != nil {
		panic("ownerwordstest: Put refused a line")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.next
}

// TriageHost is a triage's host (triage.Host): platformtest's base, Database as its database, Model as the triage's
// model, the Task Kernel experiment on unless SetKernelOff, and the tasks it creates added to Database's Tasks (or
// CreateErr when set).
type TriageHost struct {
	*platformtest.FakeBase
	Database      *Store
	Model         *ai.Client
	CreateErr     error
	kernelOff     atomic.Bool
	triageSetting atomic.Pointer[string]
	created       []db.TriageTask
}

// SetKernelOff switches the Task Kernel experiment off (or on again), while a triage may run.
func (h *TriageHost) SetKernelOff(off bool) { h.kernelOff.Store(off) }

func (h *TriageHost) SetTriageSetting(raw string) { h.triageSetting.Store(&raw) }

func (h *TriageHost) TriageSetting(context.Context) []byte {
	if raw := h.triageSetting.Load(); raw != nil && *raw != "" {
		return []byte(*raw)
	}
	return nil
}

var _ triage.Host = (*TriageHost)(nil)

// Store is Database beside settings in memory.
func (h *TriageHost) Store() platform.Store {
	return database{MemStore: &platformtest.MemStore{}, Store: h.Database}
}

// PurposeModel is Model.
func (h *TriageHost) PurposeModel(string) *ai.Client { return h.Model }

// TasksKernelOn is true unless SetKernelOff switched it off.
func (h *TriageHost) TasksKernelOn(context.Context) bool { return !h.kernelOff.Load() }

// CreateTask adds the task to Database's Tasks, or answers CreateErr.
func (h *TriageHost) CreateTask(_ context.Context, id, title, notes, project string) error {
	if h.CreateErr != nil {
		return h.CreateErr
	}
	t := db.TriageTask{ID: id, Title: title, Notes: notes, Project: project, UpdatedAt: time.Now().UTC()}
	h.Database.mu.Lock()
	h.Database.Tasks = append(h.Database.Tasks, t)
	h.Database.mu.Unlock()
	h.created = append(h.created, t)
	return nil
}

// Created are the tasks CreateTask created, in order.
func (h *TriageHost) Created() []db.TriageTask { return slices.Clone(h.created) }
