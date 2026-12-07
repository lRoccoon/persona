// Package ownerwordstest is a fake host and database for the queue of the owner's words (ownerwords), for tests: Store
// answers as the SQL of db/owner_utterances.go does, in memory.
//
//persona:layer testkit
package ownerwordstest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
)

// Store is owner_utterances in memory, and what the backfill reads (Lines: the chat search index's user lines; Events:
// session_work_events; NoTable: a database from before the queue), and the triage's tables (triage_store.go). Its
// zero value is an empty database.
type Store struct {
	mu      sync.Mutex
	rows    []db.OwnerUtteranceRow
	next    int64
	Lines   []db.SearchHitRow
	Events  []db.WorkEvent
	NoTable bool
	// Origins are the conversations' origins by session id (settings assistant.origins).
	Origins map[string]db.ConversationOrigin
	// The triage's side (triage_store.go): the owner's open tasks, the turns around a line by its item id (before,
	// after), whether another holder has the background lease, how many triage writes are to fail, and the Task
	// Workspace's links. Quiet are the tasks that are quiet (todos.quiet), by id.
	Tasks     []db.TriageTask
	Quiet     map[string]bool
	Turns     map[string][2][]db.SearchItemRow
	Later     map[string][]db.SearchItemRow // how a line's conversation went on after its reply, by item (SearchLaterTurns)
	Busy      bool
	FailSorts int // the next FailSorts triage writes fail
	// OnRenew answers a renewal of the background lease (nil: renewed); a test makes it say the lease was lost.
	OnRenew       func() error
	tw            *taskWords
	pw            *progressWords
	counts        int
	leaseRequests int
	renewals      int
}

var (
	_ ownerwords.Store         = (*Store)(nil)
	_ ownerwords.BackfillStore = (*Store)(nil)
)

// PutOwnerUtterance stores r as pending unless a line at its place is there.
func (s *Store) PutOwnerUtterance(_ context.Context, r db.OwnerUtteranceRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.rows {
		if x.MachineID == r.MachineID && x.SessionID == r.SessionID && x.ItemID == r.ItemID {
			return false, nil
		}
	}
	if r.Source != db.UtteranceSourceOwnerApp && r.Source != db.UtteranceSourceOwnerTyped || len(r.Evidence) == 0 || r.Evidence[0] != '{' {
		return false, fmt.Errorf("a row the table's checks refuse: %+v", r)
	}
	s.next++
	r.ID, r.TriageState = s.next, db.UtteranceStatePending
	s.rows = append(s.rows, r)
	return true, nil
}

// OwnerUtterances is the page q asks for, in (at, id) order.
func (s *Store) OwnerUtterances(_ context.Context, q db.OwnerUtteranceQuery) ([]db.OwnerUtteranceRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.OwnerUtteranceRow
	for _, r := range s.rows {
		after := q.AfterID == 0 || r.At.After(q.AfterAt) || r.At.Equal(q.AfterAt) && r.ID > q.AfterID
		if !r.At.Before(q.Since) && r.At.Before(q.Until) && after &&
			(len(q.Sources) == 0 || slices.Contains(q.Sources, r.Source)) && (len(q.States) == 0 || slices.Contains(q.States, r.TriageState)) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.OwnerUtteranceRow) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	return out[:min(len(out), q.Limit)], nil
}

// SortOwnerUtterance records t over any triage before it, unless the owner corrected the line.
func (s *Store) SortOwnerUtterance(_ context.Context, t db.OwnerUtteranceTriage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range s.rows {
		if r.ID != t.ID {
			continue
		}
		if r.Corrected != "" {
			return db.ErrUtteranceCorrected
		}
		s.rows[i].TriageState, s.rows[i].Triage, s.rows[i].TriageReason, s.rows[i].TriageModel = t.State, t.Triage, t.Reason, t.Model
		s.rows[i].TriagePromptVersion, s.rows[i].TriagedAt = t.PromptVersion, t.At
		return nil
	}
	return db.ErrUtteranceMissing
}

// DropOwnerUtterances deletes a session's lines.
func (s *Store) DropOwnerUtterances(_ context.Context, machine, session string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = slices.DeleteFunc(s.rows, func(r db.OwnerUtteranceRow) bool { return r.MachineID == machine && r.SessionID == session })
	return nil
}

// PruneOwnerUtterances deletes the lines that arrived before before.
func (s *Store) PruneOwnerUtterances(_ context.Context, before time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = slices.DeleteFunc(s.rows, func(r db.OwnerUtteranceRow) bool { return r.At.Before(before) })
	return nil
}

// SearchUserItemsBetween is the search index's user lines in [from, to), at most limit.
func (s *Store) SearchUserItemsBetween(_ context.Context, from, to time.Time, limit int) ([]db.SearchHitRow, error) {
	var out []db.SearchHitRow
	for _, l := range s.Lines {
		if !l.TS.Before(from) && l.TS.Before(to) && len(out) < limit {
			out = append(out, l)
		}
	}
	return out, nil
}

// ConversationOrigins are Origins.
func (s *Store) ConversationOrigins(context.Context) (map[string]db.ConversationOrigin, error) {
	return s.Origins, nil
}

// OwnerInputEventsBetween is the work events of kind in [from, to).
func (s *Store) OwnerInputEventsBetween(_ context.Context, kind string, from, to time.Time) ([]db.WorkEvent, error) {
	var out []db.WorkEvent
	for _, e := range s.Events {
		if e.Kind == kind && !e.At.Before(from) && e.At.Before(to) {
			out = append(out, e)
		}
	}
	return out, nil
}

// Rows is every stored line, in the order stored.
func (s *Store) Rows() []db.OwnerUtteranceRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rows)
}

// Correct records the owner's correction of the line id, in the triage's form.
func (s *Store) Correct(id int64, corrected string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.rows {
		if s.rows[i].ID == id {
			s.rows[i].Corrected, s.rows[i].CorrectedAt = corrected, s.rows[i].At
		}
	}
}

// Tables names the queue's table unless NoTable says this database was made before it.
func (s *Store) Tables(context.Context) ([]string, error) {
	if s.NoTable {
		return nil, nil
	}
	return []string{"owner_utterances"}, nil
}

// Host is a queue's host over Database (none: a manager without a database), logging to Log when it is set.
type Host struct {
	Database *Store
	Log      func(format string, args ...any)
}

// database is the manager's database as a host hands it over: Database beside settings in memory.
type database struct {
	*platformtest.MemStore
	*Store
}

// Store is Database, or none.
func (h Host) Store() platform.Store {
	if h.Database == nil {
		return nil
	}
	return database{MemStore: &platformtest.MemStore{}, Store: h.Database}
}

// Logf logs to Log.
func (h Host) Logf(format string, args ...any) {
	if h.Log != nil {
		h.Log(format, args...)
	}
}
