package progress

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// newTitleMost is the longest title of a task the owner opens from an unsure line: its first line, cut.
const newTitleMost = 80

// Apply serves the owner's submit of the card's confirm page: it applies their choices at once and without any model
// (a new task kept, or not a task: its lines corrected so and the task closed; an unsure line put on a task, made a new
// task, or not a task; a row left as it is stays), then draws the card again with the settled rows. Only the card the
// owner has now takes a submit, and only for rows it still offers (another submit may have settled them: the card
// changed), with values they offer. It also takes the action opened, which an app sends when the owner opens the card:
// what the card showed then no longer needs their look (needs_look, #23246) on any device.
func (p *Progress) Apply(conversation, key string, in wire.ViewActionInput) (http.HandlerFunc, bool) {
	if !strings.HasPrefix(key, CardPrefix) {
		return nil, false
	}
	return func(w http.ResponseWriter, r *http.Request) {
		err := p.apply(r.Context(), conversation, key, in)
		switch {
		case err == nil:
			now := time.Now().UTC()
			values := in.Values
			if values == nil {
				values = map[string]string{}
			}
			apierr.WriteJSON(w, map[string]any{"action": wire.ViewAction{Key: key, Action: in.Action, Page: in.Page, Values: values,
				ClientMsgID: in.ClientMsgID, Status: "sent", At: now, UpdatedAt: now}})
		case errors.Is(err, errChanged):
			apierr.WriteBody(w, http.StatusConflict, apierr.Body(http.StatusConflict, "view_changed", err))
		case errors.Is(err, errInvalid):
			apierr.Write(w, http.StatusBadRequest, err)
		default:
			apierr.Write(w, http.StatusServiceUnavailable, errors.New("the choices could not all be applied; try again"))
		}
	}, true
}

// Why a submit of the card's form was not applied: the card changed since the owner saw it, or it is not a choice the
// card offers. Any other error is a write that failed.
var (
	errChanged = errors.New("card changed; review it and confirm again")
	errInvalid = errors.New("only the choices this card offers can be applied")
)

// apply applies a submit; see Apply.
func (p *Progress) apply(ctx context.Context, conversation, key string, in wire.ViewActionInput) error {
	st := p.store()
	if st == nil {
		return errNoStore
	}
	p.drawing.Lock()
	defer p.drawing.Unlock()
	note := p.loadState(ctx)
	n := note.Card
	if n == nil || n.ID != key || n.Conversation != conversation {
		return errChanged
	}
	if in.Action == openedAction {
		n.Looked = slices.Clone(n.Rows) // the rows as last drawn: the card the app opened
		p.updateState(ctx, func(s *state) {
			if s.Card != nil && s.Card.ID == n.ID {
				s.Card.Looked = n.Looked
			}
		})
		p.redraw(ctx, p.runOf(n), n, false)
		return nil
	}
	if in.Action != applyAction || in.Page != confirmPage {
		return errInvalid
	}
	for name, value := range in.Values {
		o, ok := n.Offered[name]
		if !ok {
			return errChanged
		}
		if !slices.Contains(o.Values, value) {
			return errInvalid
		}
	}
	l := p.host.Lang(ctx)
	done := maps.Clone(n.Settled)
	if done == nil {
		done = map[string]settled{}
	}
	now := time.Now().UTC()
	var errs error
	for _, name := range slices.Sorted(maps.Keys(in.Values)) {
		key, err := p.applyOne(ctx, st, name, in.Values[name], now)
		if err != nil {
			p.host.Logf("assistant: owner words progress: apply a %s row: %v", strings.SplitN(name, ":", 2)[0], err)
			errs = errors.Join(errs, err)
			continue
		}
		if key != "" {
			o := n.Offered[name]
			done[name] = settled{Title: o.Title, Open: o.Open, Done: tr(l, key)}
		}
	}
	n.Settled = done
	p.updateState(ctx, func(s *state) {
		if s.Card != nil && s.Card.ID == n.ID {
			s.Card.Settled = done
		}
	})
	p.redraw(ctx, p.runOf(n), n, true)
	return errs
}

// runOf is the run under way that card n is of; nil when its run is over.
func (p *Progress) runOf(n *cardNote) *run {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := p.run; r != nil && cardID(r.id) == n.ID {
		return r
	}
	return nil
}

// applyOne applies one field's value and says what became of its row (the key of its words; "" when nothing did).
func (p *Progress) applyOne(ctx context.Context, st Store, name, value string, now time.Time) (string, error) {
	if task, ok := strings.CutPrefix(name, fieldTask); ok {
		switch value {
		case valueKeep:
			return "progress_settled_kept", see(ctx, st, task, now)
		case valueNotTask:
			lines, err := withTimeout(ctx, func(ctx context.Context) ([]db.OwnerUtteranceRow, error) { return st.TaskOwnerUtterances(ctx, task) })
			if err != nil {
				return "", err
			}
			for _, line := range lines {
				if err := correct(ctx, st, line.ID, modapi.OwnerUtteranceVerdictNotTask, "", now); err != nil {
					return "", err
				}
			}
			if err := see(ctx, st, task, now); err != nil {
				return "", err
			}
			return "progress_settled_not_task", p.host.CloseTask(ctx, task)
		}
		return "", nil
	}
	if raw, ok := strings.CutPrefix(name, fieldSuggest); ok {
		return p.applySuggestion(ctx, st, raw, value, now)
	}
	raw, ok := strings.CutPrefix(name, fieldLine)
	id, err := strconv.ParseInt(raw, 10, 64)
	if !ok || err != nil {
		return "", nil
	}
	switch {
	case value == valueNotTask:
		return "progress_settled_not_task", correct(ctx, st, id, modapi.OwnerUtteranceVerdictNotTask, "", now)
	case strings.HasPrefix(value, valueTask):
		return "progress_settled_moved", correct(ctx, st, id, modapi.OwnerUtteranceVerdictTask, strings.TrimPrefix(value, valueTask), now)
	case value == valueNew:
		lines, err := withTimeout(ctx, func(ctx context.Context) ([]db.OwnerUtteranceRow, error) {
			return st.UnsureOwnerUtterances(ctx, now.Add(-unsureSince), 500)
		})
		if err != nil {
			return "", err
		}
		i := slices.IndexFunc(lines, func(l db.OwnerUtteranceRow) bool { return l.ID == id })
		if i < 0 {
			return "", nil // sorted since: nothing to open
		}
		task := newTaskID(id)
		words := lines[i].Text
		head, _, _ := strings.Cut(strings.TrimSpace(words), "\n")
		if err := p.host.CreateTask(ctx, task, textfmt.Cut(head, newTitleMost), words, ""); err != nil {
			return "", err
		}
		return "progress_settled_opened", correct(ctx, st, id, modapi.OwnerUtteranceVerdictNewTask, task, now)
	}
	return "", nil
}

// applySuggestion settles the suggested task its line (raw, an id) makes: added, it is created and every line about it
// is corrected onto it; not a task, those lines are corrected so; left, nothing changes.
func (p *Progress) applySuggestion(ctx context.Context, st Store, raw, value string, now time.Time) (string, error) {
	if value != valueAdd && value != valueNotTask {
		return "", nil
	}
	rows, err := withTimeout(ctx, func(ctx context.Context) ([]db.OwnerUtteranceRow, error) {
		return st.SuggestedOwnerUtterances(ctx, now.Add(-unsureSince), 500)
	})
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(suggestionsOf(rows, len(rows)), func(x suggestion) bool { return strconv.FormatInt(x.line.ID, 10) == raw })
	if i < 0 {
		return "", nil // settled since: nothing to do
	}
	x := suggestionsOf(rows, len(rows))[i]
	if value == valueNotTask {
		for _, l := range x.lines {
			if err := correct(ctx, st, l.ID, modapi.OwnerUtteranceVerdictNotTask, "", now); err != nil {
				return "", err
			}
		}
		return "progress_settled_not_task", nil
	}
	task := newTaskID(x.line.ID)
	if err := p.host.CreateTask(ctx, task, textfmt.Cut(x.title, newTitleMost), x.line.Text, ""); err != nil {
		return "", err
	}
	for _, l := range x.lines {
		verdict := modapi.OwnerUtteranceVerdictTask
		if l.ID == x.line.ID {
			verdict = modapi.OwnerUtteranceVerdictNewTask
		}
		if err := correct(ctx, st, l.ID, verdict, task, now); err != nil {
			return "", err
		}
	}
	return "progress_settled_opened", nil
}

// newTaskID is the id of the task the owner opens from line: taken from the line, so a second submit finds the task
// instead of making another.
func newTaskID(line int64) string {
	sum := sha256.Sum256([]byte("owner-words-progress-new:" + strconv.FormatInt(line, 10)))
	return "todo_" + hex.EncodeToString(sum[:8])
}

// see records that the owner has seen task, which the triage opened.
func see(ctx context.Context, st Store, task string, now time.Time) error {
	_, err := withTimeout(ctx, func(ctx context.Context) (struct{}, error) { return struct{}{}, st.SeeTaskWordsTask(ctx, task, now) })
	return err
}

// correct records the owner's sorting of line, as the port's CorrectOwnerUtterance does (utteranceadapt checks it).
func correct(ctx context.Context, st Store, line int64, verdict modapi.OwnerUtteranceVerdict, task string, now time.Time) error {
	r, err := utteranceadapt.Correction(modapi.OwnerUtteranceCorrection{ID: modapi.OwnerUtteranceID(strconv.FormatInt(line, 10)),
		Verdict: verdict, Task: assistantwire.TaskID(task)})
	if err != nil {
		return err
	}
	_, err = withTimeout(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, st.CorrectOwnerUtterance(ctx, db.OwnerUtteranceCorrection{ID: r.ID, Corrected: r.Corrected, TaskID: task, At: now})
	})
	return err
}
