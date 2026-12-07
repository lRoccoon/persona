package ownerwordstest

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// What the progress conversation keeps, in memory, as db/owner_words_progress.go keeps it: each line's response and
// each task's progress.
type progressWords struct {
	responses map[int64]db.UtteranceResponseRow
	progress  map[string]db.TaskProgressRow
}

func (s *Store) progressWords() *progressWords {
	if s.pw == nil {
		s.pw = &progressWords{responses: map[int64]db.UtteranceResponseRow{}, progress: map[string]db.TaskProgressRow{}}
	}
	return s.pw
}

// ProgressTasks are Tasks (the owner's open tasks), the most recently updated first, at most limit, with what the
// Task Workspace keeps of each and its newest attached line.
func (s *Store) ProgressTasks(_ context.Context, limit int) ([]db.ProgressTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, pw := s.words(), s.progressWords()
	tasks := slices.Clone(s.Tasks)
	slices.SortStableFunc(tasks, func(a, b db.TriageTask) int { return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.ID, b.ID)) })
	var out []db.ProgressTask
	for _, t := range tasks[:min(len(tasks), limit)] {
		pt := db.ProgressTask{ID: t.ID, Title: t.Title, Notes: t.Notes, Project: t.Project, UpdatedAt: t.UpdatedAt,
			Sessions: slices.Clone(t.Sessions)}
		_, pt.Opened = w.opened[t.ID]
		_, pt.Seen = w.seen[t.ID]
		pt.Quiet = s.Quiet[t.ID]
		if p, ok := pw.progress[t.ID]; ok {
			pt.ProgressSummary, pt.ProgressState, pt.ProgressOn, pt.ProgressAt = p.Summary, p.State, p.On, p.At
		}
		for _, r := range s.rows {
			if l, ok := w.links[r.ID]; ok && l.TaskID == t.ID && (r.At.After(pt.LastAt) || r.At.Equal(pt.LastAt) && r.ID > pt.LastID) {
				pt.LastAt, pt.LastID = r.At, r.ID
			}
		}
		out = append(out, pt)
	}
	return out, nil
}

// ProgressLines are, for each of tasks, its attached lines since since, at most perTask of the newest, oldest first
// within a task, in the tasks' order, each with its response.
func (s *Store) ProgressLines(_ context.Context, tasks []string, since time.Time, perTask int) ([]db.ProgressLine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, pw := s.words(), s.progressWords()
	var out []db.ProgressLine
	for _, task := range tasks {
		var lines []db.ProgressLine
		for _, r := range s.rows {
			if l, ok := w.links[r.ID]; ok && l.TaskID == task && !r.At.Before(since) {
				lines = append(lines, db.ProgressLine{OwnerUtteranceRow: r, TaskID: task, Response: pw.responses[r.ID]})
			}
		}
		slices.SortFunc(lines, func(a, b db.ProgressLine) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
		out = append(out, lines[max(0, len(lines)-perTask):]...)
	}
	return out, nil
}

// UnsureOwnerUtterances are the lines left unsure and not corrected, since since, newest first, at most limit.
func (s *Store) UnsureOwnerUtterances(_ context.Context, since time.Time, limit int) ([]db.OwnerUtteranceRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.OwnerUtteranceRow
	for _, r := range s.rows {
		if r.Triage == "unsure" && r.Corrected == "" && !r.At.Before(since) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.OwnerUtteranceRow) int { return cmp.Or(b.At.Compare(a.At), cmp.Compare(b.ID, a.ID)) })
	return out[:min(len(out), limit)], nil
}

// SuggestedOwnerUtterances are the unsettled suggestions (suggest:… and joins:…) from since on, oldest first.
func (s *Store) SuggestedOwnerUtterances(_ context.Context, since time.Time, limit int) ([]db.OwnerUtteranceRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.OwnerUtteranceRow
	for _, r := range s.rows {
		if (strings.HasPrefix(r.Triage, "suggest:") || strings.HasPrefix(r.Triage, "joins:")) && r.Corrected == "" && !r.At.Before(since) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.OwnerUtteranceRow) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	return out[:min(len(out), limit)], nil
}

// WriteProgress records a run's write as one transaction: db.ErrUtteranceMissing for a line not in the queue, and then
// nothing.
func (s *Store) WriteProgress(_ context.Context, x db.ProgressWrite) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range x.Responses {
		if !slices.ContainsFunc(s.rows, func(row db.OwnerUtteranceRow) bool { return row.ID == r.UtteranceID }) {
			return db.ErrUtteranceMissing
		}
	}
	pw := s.progressWords()
	for _, r := range x.Responses {
		pw.responses[r.UtteranceID] = r
	}
	if x.Progress != nil {
		pw.progress[x.TaskID] = *x.Progress
	}
	return nil
}

// Responses are the responses written, by line.
func (s *Store) Responses() map[int64]db.UtteranceResponseRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[int64]db.UtteranceResponseRow{}
	for k, v := range s.progressWords().responses {
		out[k] = v
	}
	return out
}

// Progress is task's progress as written, false for none.
func (s *Store) Progress(task string) (db.TaskProgressRow, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.progressWords().progress[task]
	return p, ok
}

// SetTriage gives line id the triage's verdict (a test's way to leave a line unsure).
func (s *Store) SetTriage(id int64, verdict string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.rows {
		if s.rows[i].ID == id {
			s.rows[i].Triage, s.rows[i].TriageState = verdict, db.UtteranceStateSorted
		}
	}
}

// Link attaches line id to task, as the triage does (opened: the line opened the task, which is then new).
func (s *Store) Link(id int64, task string, opened bool, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.words()
	w.links[id] = db.TaskWordsLink{UtteranceID: id, TaskID: task, By: db.TaskWordsByTriage, Opened: opened, At: at}
	if opened {
		w.opened[task] = db.TaskWordsOpened{TaskID: task, At: at}
	}
}

// CloseTask takes task off the open tasks, as closing it through the Task Kernel does.
func (s *Store) CloseTask(task string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Tasks = slices.DeleteFunc(s.Tasks, func(t db.TriageTask) bool { return t.ID == task })
}
