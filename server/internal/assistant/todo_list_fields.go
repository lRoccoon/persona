package assistant

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const todoListPreviewRunes = 160

const (
	todoFieldsFull  = ""
	todoFieldsList  = "list"
	todoFieldsNotes = assistantwire.TodoFieldsNotes
)

func parseTodoListFields(query url.Values) (string, error) {
	selected := todoFieldsFull
	for _, field := range query["fields"] {
		switch field {
		case todoFieldsFull:
			continue
		case todoFieldsList, todoFieldsNotes:
			if selected == todoFieldsFull || selected == field {
				selected = field
				continue
			}
		}
		return todoFieldsFull, errors.New("fields must select either list or notes")
	}
	return selected, nil
}

// todoListRow is the opt-in wire row for fields=list (#22313). The explicit fields shadow the corresponding
// full fields at JSON encoding time. Every other field comes from the fully prepared listedTodo.
type todoListRow struct {
	*listedTodo
	Notes        struct{}             `json:"notes,omitzero"` // full notes are only needed on detail reads
	NotesPreview string               `json:"notes_preview,omitempty"`
	Brief        *todoListBrief       `json:"brief,omitempty"`
	Supervision  *todoListSupervision `json:"supervision,omitempty"`
	Lineage      []todoListWorker     `json:"lineage,omitempty"`
}

type projectedTodosList struct {
	todosList
	Todos []todoListRow `json:"todos"`
}

// todoNotesRow carries the complete notes for search. The hub stamps the manager on each row.
type todoNotesRow struct {
	ID    string `json:"id"`
	Notes string `json:"notes"`
}

type notesTodosList struct {
	todosList
	Todos []todoNotesRow `json:"todos"`
}

func (row *listedTodo) notesRow() todoNotesRow {
	return todoNotesRow{ID: row.ID, Notes: row.Notes}
}

// Keep brief presence for task classification and request time and words for grouping and quoting requests.
type todoListBrief struct {
	Request *todoListRequest `json:"request,omitempty"`
}

type todoListRequest struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

type todoListSupervision struct {
	Supervisor        string              `json:"supervisor"` // task ownership and the supervising conversation link
	State             string              `json:"state"`      // row status and review affordances
	Round             int                 `json:"round"`      // rework count
	UpdatedAt         time.Time           `json:"updated_at"` // recent activity ordering
	AutoReviewRunning bool                `json:"auto_review_running,omitempty"`
	DoneWhen          []string            `json:"done_when,omitempty"`
	Criteria          []todoListCriterion `json:"criteria,omitempty"`
	Progress          *todoListProgress   `json:"progress,omitempty"`
	Reviews           []todoListReview    `json:"reviews"`
	Parked            *todoListParked     `json:"parked,omitempty"`
}

// Checklist text is a lookup key. Keep it whole so distinct criteria still match their own states (#22450).
type todoListCriterion struct {
	Criterion string             `json:"criterion"`
	State     string             `json:"state"`
	Artifacts []todoListArtifact `json:"artifacts,omitempty"`
}

type todoListArtifact struct {
	Stale bool `json:"stale"`
}

// Keep the progress status, step counter, activity time and one display line. Text also serves consumers that
// read only progress.text, so it carries the paraphrase when one is available.
type todoListProgress struct {
	Kind  string    `json:"kind"`
	Step  int       `json:"step,omitempty"`
	Steps int       `json:"steps,omitempty"`
	At    time.Time `json:"at"`
	Text  string    `json:"text"`
}

// Keep the review time and verdict for row status and decision identity, summaries, and checklist results.
type todoListReview struct {
	At      time.Time       `json:"at"`
	Verdict string          `json:"verdict"`
	Reason  string          `json:"reason,omitempty"`
	Note    string          `json:"note,omitempty"`
	Checks  []todoListCheck `json:"checks,omitempty"`
}

type todoListCheck struct {
	Criterion string `json:"criterion"`
	Met       bool   `json:"met"`
}

// Keep the parked markers for labels, deadlines, handoff links and the fallback when there is no top-level wait.
type todoListParked struct {
	Reason       string                `json:"reason"`
	Until        time.Time             `json:"until"`
	WaitingOn    string                `json:"waiting_on"`
	Count        int                   `json:"count"`
	WatchStopped bool                  `json:"watch_stopped,omitempty"`
	Handoff      *taskHandoffTarget    `json:"handoff,omitempty"`
	Evidence     *todoListParkEvidence `json:"evidence,omitempty"`
}

// The fallback reads the source, wake condition and sent contact, and links a pending ask by interaction ID.
type todoListParkEvidence struct {
	Kind          string       `json:"kind"`
	Target        string       `json:"target"`
	URL           string       `json:"url,omitempty"`
	Wake          string       `json:"wake"`
	Ready         bool         `json:"ready,omitempty"`
	Contact       *ParkContact `json:"contact,omitempty"`
	InteractionID string       `json:"interaction_id,omitempty"`
}

// Inbox links use the current worker's address and label. Current without a session still supersedes older workers.
type todoListWorker struct {
	Current bool   `json:"current"`
	Machine string `json:"machine,omitempty"`
	Session string `json:"session_id,omitempty"`
	Agent   string `json:"agent,omitempty"`
}

func (row *listedTodo) listRow() todoListRow {
	out := todoListRow{listedTodo: row, Supervision: listSupervision(row.Supervision)}
	// The first nonempty line is enough for the list's note summary.
	for line := range strings.SplitSeq(row.Notes, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out.NotesPreview = textfmt.Cut(line, todoListPreviewRunes)
			break
		}
	}
	if row.Brief != nil {
		out.Brief = &todoListBrief{}
		if req := row.Brief.Request; req != nil {
			out.Brief.Request = &todoListRequest{At: req.At, Text: textfmt.Cut(req.Text, todoListPreviewRunes)}
		}
	}
	for _, step := range row.Lineage {
		if step.Current {
			out.Lineage = []todoListWorker{{Current: true, Machine: step.Machine, Session: step.Session, Agent: step.Agent}}
			break
		}
	}
	return out
}

func listSupervision(v *Supervision) *todoListSupervision {
	if v == nil {
		return nil
	}
	out := &todoListSupervision{Supervisor: v.Supervisor, State: v.State, Round: v.Round, UpdatedAt: v.UpdatedAt,
		AutoReviewRunning: v.AutoReview != nil && v.AutoReview.State == autoRunning,
		DoneWhen:          v.DoneWhen, Criteria: make([]todoListCriterion, len(v.Criteria))}
	for i, c := range v.Criteria {
		out.Criteria[i] = todoListCriterion{Criterion: c.Criterion, State: c.State}
		if slices.ContainsFunc(c.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale }) {
			out.Criteria[i].Artifacts = []todoListArtifact{{Stale: true}}
		}
	}
	if p := v.Progress; p != nil {
		out.Progress = &todoListProgress{Kind: p.Kind, Step: p.Step, Steps: p.Steps, At: p.At,
			Text: textfmt.Cut(textfmt.FirstNonEmpty(p.Line, p.Text), todoListPreviewRunes)}
	}
	out.Reviews = make([]todoListReview, 0, min(len(v.Reviews), 2))
	if last := len(v.Reviews) - 1; last >= 0 {
		// Notifications look back for the latest owner decision. Keep the final review last, in ledger order.
		ownerReview := -1
		if v.Reviews[last].Verdict != reviewNeedsUser {
			for i := last - 1; i >= 0; i-- {
				if v.Reviews[i].Verdict == reviewNeedsUser {
					ownerReview = i
					out.Reviews = append(out.Reviews, listReview(&v.Reviews[i]))
					break
				}
			}
		}
		out.Reviews = append(out.Reviews, listReview(&v.Reviews[last]))
		if len(v.DoneWhen) == 0 && len(v.Reviews) > len(out.Reviews) {
			final := &out.Reviews[len(out.Reviews)-1]
			final.Checks = append(final.Checks, listOmittedChecks(v.Reviews, ownerReview)...)
		}
	}
	if p := v.Parked; p != nil {
		out.Parked = &todoListParked{Reason: p.Reason, Until: p.Until, WaitingOn: p.WaitingOn, Count: p.Count,
			WatchStopped: p.WatchStopped, Handoff: p.Handoff}
		if e := p.Evidence; e != nil {
			out.Parked.Evidence = &todoListParkEvidence{Kind: e.Kind, Target: e.Target, URL: e.URL, Wake: e.Wake,
				Ready: e.Ready, Contact: e.Contact, InteractionID: e.InteractionID}
		}
	}
	return out
}

func listReview(r *TaskReview) todoListReview {
	out := todoListReview{At: r.At, Verdict: r.Verdict, Reason: textfmt.Cut(r.Reason, todoListPreviewRunes),
		Note: textfmt.Cut(r.Note, todoListPreviewRunes), Checks: make([]todoListCheck, len(r.Checks))}
	for i, c := range r.Checks {
		out.Checks[i] = todoListCheck{Criterion: c.Criterion, Met: c.Met}
	}
	return out
}

// Legacy checklists read the last check for each criterion across all reviews (#22450).
// Carry those results forward when their reviews were left out.
func listOmittedChecks(reviews []TaskReview, ownerReview int) []todoListCheck {
	last := len(reviews) - 1
	seen := make(map[string]bool)
	var carried []todoListCheck
	for i := last; i >= 0; i-- {
		checks := reviews[i].Checks
		for j := len(checks) - 1; j >= 0; j-- {
			c := checks[j]
			if seen[c.Criterion] {
				continue
			}
			seen[c.Criterion] = true
			if i != last && i != ownerReview {
				carried = append(carried, todoListCheck{Criterion: c.Criterion, Met: c.Met})
			}
		}
	}
	slices.Reverse(carried)
	return carried
}
