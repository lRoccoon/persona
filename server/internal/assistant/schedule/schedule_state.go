package schedule

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const TaskStateMaxBytes = 4096

var errTaskStateChanged = i18n.Err("assistant-schedule.task_state_changed")
var errTaskStateRunIDKey = errors.New("schedule_state_set run_key must be the 32-hex key from the current scheduled prompt, not schedule_run_id (run_...). Pass only the run_key value printed after \"call schedule_state_set with run_key\"")

// TaskStateNote holds the task's durable cursor. A revision also covers an explicit
// clear so a run based on an older revision cannot restore the deleted state.
type TaskStateNote struct {
	Text      string    `json:"text"`
	Revision  uint64    `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Rev is n's revision, 0 when there is no note.
func (n *TaskStateNote) Rev() uint64 {
	if n == nil {
		return 0
	}
	return n.Revision
}

func NextTaskState(old *TaskStateNote, text string, now time.Time) *TaskStateNote {
	return &TaskStateNote{Text: text, Revision: old.Rev() + 1, UpdatedAt: now.UTC()}
}

func validateTaskState(text string) error {
	if len(text) > TaskStateMaxBytes {
		return fmt.Errorf("task state must be at most %d bytes", TaskStateMaxBytes)
	}
	return nil
}

// Task also describes API responses and stored rows. A client may echo a task,
// but its note, revision and timestamp can only be set by the Hub.
func ignoreTaskStateNote(raw map[string]json.RawMessage) {
	for key := range raw {
		if strings.EqualFold(key, "state_note") {
			delete(raw, key)
		}
	}
}

func editTaskState(task *Task, input Task, raw map[string]json.RawMessage, now time.Time) error {
	if _, present := raw["fresh_each_run"]; present {
		task.FreshEachRun = input.FreshEachRun
	}
	if err := readTopicPolicy(raw, task); err != nil {
		return err
	}
	value, present := raw["state_text"]
	if !present {
		return nil
	}
	var text *string
	if err := json.Unmarshal(value, &text); err != nil {
		return err
	}
	if text == nil {
		return fmt.Errorf("state_text must be a string (use an empty string to clear it)")
	}
	if err := validateTaskState(*text); err != nil {
		return err
	}
	if value, present := raw["state_revision"]; present {
		var revision *uint64
		if err := json.Unmarshal(value, &revision); err != nil || revision == nil {
			return errors.New("state_revision must be a non-negative integer")
		}
		if *revision != task.StateNote.Rev() {
			return errTaskStateChanged
		}
	}
	task.StateNote = NextTaskState(task.StateNote, *text, now)
	return nil
}

func writeTaskStateError(w http.ResponseWriter, err error) {
	if errors.Is(err, errTaskStateChanged) {
		apierr.WriteCode(w, http.StatusConflict, "task_state_changed", err)
		return
	}
	apierr.Write(w, http.StatusBadRequest, err)
}

func TaskStatePrompt(task Task) string {
	if task.Repeat == RepeatOnce {
		return ""
	}
	var text string
	if task.StateNote != nil && task.StateNote.Text != "" {
		encoded, _ := json.Marshal(task.StateNote.Text)
		text = "\n（" + prompts.RenderTaskSavedState(string(encoded), task.StateRunKey != "") + "）" // i18n-ignore: scheduled prompt delimiters
	}
	if task.StateRunKey != "" {
		text += "\n" + taskStateRunHead + task.StateRunKey + taskStateRunTail
	}
	return text
}

// A recurring task's prompt hands the run its key on a line of its own (taskStatePrompt): taskStateRunHead, the key,
// taskStateRunTail. That line of a prompt the hub sent for a run is the only place a key is taken from
// (latestRunPrompt).
const taskStateRunHead = "（At the end of this run, if the task state changed, call schedule_state_set with run_key " // i18n-ignore: English prompt delimiters, not Chinese copy

const taskStateRunTail = " and text set to the updated state (the parameter is named text, not state; up to 4096 bytes). Keep cursors and what was already reported.）" // i18n-ignore: English prompt delimiters, not Chinese copy

// taskStateRunTailLegacy is the previous wording ("the updated state text"), which models misread as a state
// parameter. It stays parseable so a hub upgrade still reads the key from a prompt an older hub sent for a run in
// flight (#33593, rolling upgrade).
const taskStateRunTailLegacy = " and the updated state text (up to 4096 bytes). Keep cursors and what was already reported.）" // i18n-ignore: English prompt delimiters, not Chinese copy

// TaskStateDraft is what a run staged while a watcher owns it: the watcher saves it once it has confirmed the run, and
// closes it whatever the outcome (closeTaskStateDraft), so a draft lives no longer than its watch. deadline is that
// watch's cap. It never refuses a run on its own: a draft found past it has no watcher left to save it, so it is
// dropped and the write is judged by the run's identity instead (saveLateTaskState).
type TaskStateDraft struct {
	TaskID   string `json:"-"`
	RunID    string `json:"-"`
	Machine  string `json:"-"`
	Session  string `json:"-"`
	Text     string `json:"-"`
	deadline time.Time
	// A placeholder restored after restart cannot prove that no write was staged.
	original bool
}

// runStateClaim is the saved state a recurring run may still replace, kept on its run record so the run is recognized
// after its watch ended or the hub restarted (#42882). Bound is false on a one-off run and on a record written before
// the claim existed: neither writes late. Base is the task's state revision the run's prompt was built from. Saved is
// the revision this run wrote itself, 0 while it has written none.
type runStateClaim struct {
	Bound       bool   `json:"bound,omitempty"`
	Base        uint64 `json:"base,omitempty"`
	Saved       uint64 `json:"saved,omitempty"`
	ClosedEmpty bool   `json:"closed_empty,omitempty"`
}

// allows reports whether the task's state at rev is still this run's to replace: nothing was saved since the run
// started, or the latest save is the run's own.
func (c runStateClaim) allows(rev uint64) bool {
	return c.Bound && (rev == c.Base || c.Saved != 0 && rev == c.Saved)
}

// bindRunStateClaim gives a stored run record its claim when it has none. The next run save stores it.
func (c *Component) bindRunStateClaim(runID string, claim runStateClaim) {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	i := slices.IndexFunc(c.sched.Runs, func(run ScheduleRun) bool { return runID != "" && run.ID == runID })
	if i >= 0 && !c.sched.Runs[i].StateClaim.Bound {
		c.sched.Runs[i].StateClaim = claim
	}
}

// taskStateLateKeep bounds how long after its dispatch a run may still save state once no watcher owns it: the window
// in which an unconfirmed run's receipt is still reconciled (recentReceipt).
const taskStateLateKeep = doneKeep

// taskStateDraftLeak is how far past its watch's cap a draft is taken for one no watcher will close.
const taskStateDraftLeak = RunWatchTimeout

func (c *Component) OpenTaskStateDraft() string {
	return c.OpenTaskStateDraftFor("", "")
}

// OpenTaskStateDraftFor opens a run's state draft bound to taskID and runID.
func (c *Component) OpenTaskStateDraftFor(taskID, runID string) string {
	key := randomHex(16)
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	if c.sched.StateDrafts == nil {
		c.sched.StateDrafts = make(map[string]TaskStateDraft)
	}
	now := c.scheduleNow()
	// Every watcher closes its own draft, so this finds nothing unless one was lost. It keeps the map bounded by the
	// runs under watch whatever happens.
	for k, draft := range c.sched.StateDrafts {
		if !draft.deadline.IsZero() && now.Sub(draft.deadline) >= taskStateDraftLeak {
			delete(c.sched.StateDrafts, k)
		}
	}
	c.sched.StateDrafts[key] = TaskStateDraft{
		TaskID:   taskID,
		RunID:    runID,
		original: true,
		deadline: c.runWatchCapAt(time.Time{}, now),
	}
	return key
}

// holdTaskStateDraft moves the draft's bound to its watch's cap, which counts from when the run started. The draft
// was opened before the run was sent, and the time until it started (a slot, a new conversation) is not the run's.
func (c *Component) holdTaskStateDraft(key string, capAt time.Time) {
	if key == "" {
		return
	}
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	if draft, ok := c.sched.StateDrafts[key]; ok && capAt.After(draft.deadline) {
		draft.deadline = capAt
		c.sched.StateDrafts[key] = draft
	}
}

// closeTaskStateDraft ends the watcher's hold on its run's draft. With save, the watch ended without a verdict on the
// run, so what the run staged is saved now through the late path's checks: no later step is certain to save it, and
// the tool already answered that it was staged. Taking the draft and saving it share one critical section with the
// tool's staging, so a write is either in the draft that is saved here or finds no draft and saves itself afterwards.
func (c *Component) closeTaskStateDraft(key string, run ScheduleRun, save bool) {
	if key == "" {
		return
	}
	if !save {
		c.takeTaskStateDraft(key)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		c.takeTaskStateDraft(key)
		return
	}
	draft, ok := sc.StateDrafts[key]
	delete(sc.StateDrafts, key)
	if !ok || draft.Session == "" {
		if ok && run.WaitingAtExit && draft.original && draft.RunID == run.ID && draft.TaskID == run.RefID &&
			c.scheduleNow().Before(draft.deadline) {
			c.recordEmptyDraftLocked(ctx, sc, run)
		}
		sc.Mu.Unlock()
		return
	}
	reason, err := c.saveLateTaskStateLocked(sc, run.ID, draft.Machine, draft.Session, draft.Text, c.scheduleNow())
	sc.Mu.Unlock()
	if err != nil || reason != "" {
		c.host.Logf("scheduled run %s: staged state not saved when its watch ended reason=%s err=%v", run.ID, reason, err)
		return
	}
	c.BroadcastSchedule()
}

// An unchanged close satisfies the state obligation without inventing a saved
// revision. Recheck the run and card on CAS replay, allowing the answer ID to
// arrive concurrently. Failure to store this evidence leaves the run pending.
func (c *Component) recordEmptyDraftLocked(ctx context.Context, sc *Schedule, run ScheduleRun) {
	i := slices.IndexFunc(sc.Runs, func(r ScheduleRun) bool { return r.ID == run.ID })
	if i < 0 || sc.writerEpoch != writerEpoch(c.store()) {
		return
	}
	card := sc.Runs[i].OwnerAnswer
	if card.Card == "" || card.Ambiguous {
		return
	}
	match := func(r ScheduleRun) bool {
		return r.ID == run.ID && r.RefID == run.RefID && r.At.Equal(run.At) &&
			r.MachineID == run.MachineID && r.SessionID == run.SessionID && recentReceipt(r, c.scheduleNow()) &&
			r.OwnerAnswer.Card == card.Card && r.OwnerAnswer.Asked.Equal(card.Asked) && !r.OwnerAnswer.Ambiguous &&
			r.WaitingAtExit && r.StateClaim.Bound && r.StateClaim.Saved == 0 && !r.StateClaim.ClosedEmpty
	}
	if !match(sc.Runs[i]) {
		return
	}
	if err := c.saveSingleRunPatchLocked(ctx, sc, match, func(r *ScheduleRun) { r.StateClaim.ClosedEmpty = true }); err != nil {
		c.host.Logf("save unchanged scheduled draft close: %v", err)
	}
}

// restoreTaskStateDraft reopens a run's state draft up to the recovered watch's cap.
func (c *Component) restoreTaskStateDraft(key, taskID, runID string, capAt time.Time) {
	if key == "" {
		return
	}
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	if c.sched.StateDrafts == nil {
		c.sched.StateDrafts = make(map[string]TaskStateDraft)
	}
	if _, exists := c.sched.StateDrafts[key]; !exists {
		c.sched.StateDrafts[key] = TaskStateDraft{TaskID: taskID, RunID: runID, deadline: capAt}
	}
}

func (c *Component) takeTaskStateDraft(key string) TaskStateDraft {
	if key == "" {
		return TaskStateDraft{}
	}
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	draft := c.sched.StateDrafts[key]
	delete(c.sched.StateDrafts, key)
	return draft
}

func (c *Component) currentTaskStateDraft(key string) (TaskStateDraft, bool) {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	draft, ok := c.sched.StateDrafts[key]
	return draft, ok
}

func (c *Component) ToolScheduleStateSet(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	var input struct {
		RunKey string  `json:"run_key"`
		Text   *string `json:"text"`
		// State is a tolerated alias for Text: the old prompt wording ("the updated state text") led models to send
		// state instead of text (#33593). It is intentionally absent from the tool schema. RawMessage keeps a
		// non-string state (a model may send an object) from failing the whole decode.
		State json.RawMessage `json:"state"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		c.logTaskStateRejection("invalid_arguments", "", taskStateHistory{})
		return "", err
	}
	if scheduleStateRunIDPrefix(input.RunKey) {
		c.logTaskStateRejection("run_id_instead_of_run_key", input.RunKey, taskStateHistory{})
		return "", errTaskStateRunIDKey
	}
	text, err := resolveScheduleStateText(input.Text, input.State)
	if err != nil {
		c.logTaskStateRejection("invalid_state_text", input.RunKey, taskStateHistory{})
		return "", err
	}
	if input.RunKey == "" || text == nil || machine == "" || session == "" {
		reason := "missing_caller"
		switch {
		case input.RunKey == "":
			reason = "missing_run_key"
		case text == nil:
			reason = "missing_text"
		}
		c.logTaskStateRejection(reason, input.RunKey, taskStateHistory{})
		return "", fmt.Errorf("schedule_state_set requires the current run key and text")
	}
	if err := validateTaskState(*text); err != nil {
		c.logTaskStateRejection("state_too_large", input.RunKey, taskStateHistory{})
		return "", err
	}
	// All history, RPC, and DB reads happen before taking c.sched.Mu. Never call LiveRound or LockedSchedule
	// while holding c.sched.Mu (self-deadlock).
	history := c.readTaskStateHistory(ctx, machine, session)
	if !history.read {
		c.logTaskStateRejection("history_unreadable", input.RunKey, history)
		return "", fmt.Errorf("could not read the current scheduled turn. Retry when the conversation is available")
	}
	idx, current := latestRunPrompt(history.items)
	if idx >= 0 && current != input.RunKey {
		// Per #9043, when the history page contains a different latest scheduled prompt — including when the page
		// covers the newest item and proves this run was superseded by a newer prompt — reject immediately even if
		// LiveRound still matches the draft. Never include either key or any fragment of it in the error (#9043, #40662).
		c.logTaskStateRejection("run_key_mismatch", input.RunKey, history)
		return "", fmt.Errorf("the run key must come from the current scheduled turn: an active scheduled prompt exists in this conversation, but the supplied run_key does not match the run_key in its latest scheduled prompt; check for typos and copy the exact run_key verbatim from the latest scheduled prompt. A supervision wake can continue an open run only while its prompt is still the latest scheduled prompt in recent history. Otherwise stage state on the next scheduled run with its new key")
	}
	promptCurrent := idx >= 0 && current == input.RunKey
	var persisted persistedRunsSnapshot
	var latestScheduleRunID string
	if !promptCurrent {
		// Run binding only rescues a missing prompt on an incomplete page (or an older node whose has_more coverage
		// is unknown). When the node explicitly proved the page is complete with no scheduled prompt, #9043 rejects.
		if history.complete() {
			c.logTaskStateRejection("run_key_not_current", input.RunKey, history)
			return "", fmt.Errorf("the run key must come from the current scheduled turn. A supervision wake can continue an open run only while its prompt is still the latest scheduled prompt in recent history. Otherwise stage state on the next scheduled run with its new key")
		}
		latestScheduleRunID = latestRunPromptScheduleID(history.items)
		persisted = c.readPersistedRunsForBinding(ctx)
	}
	// Re-verify live-round / persisted-run binding, draft existence, expiry, and state staging in a single
	// c.sched.Mu critical section to prevent TOCTOU races with concurrent settlement or round teardown.
	c.sched.Mu.Lock()
	draft, ok := c.sched.StateDrafts[input.RunKey]
	now := c.scheduleNow()
	if !promptCurrent {
		if !ok {
			c.sched.Mu.Unlock()
			c.logTaskStateRejection("run_key_not_current", input.RunKey, history)
			return "", fmt.Errorf("the run key must come from the current scheduled turn. A supervision wake can continue an open run only while its prompt is still the latest scheduled prompt in recent history. Otherwise stage state on the next scheduled run with its new key")
		}
		if latestScheduleRunID != "" && draft.RunID != "" && latestScheduleRunID != draft.RunID {
			c.sched.Mu.Unlock()
			c.logTaskStateRejection("run_key_mismatch", input.RunKey, history)
			return "", fmt.Errorf("the run key must come from the current scheduled turn: an active scheduled prompt exists in this conversation, but the supplied run_key does not match the run_key in its latest scheduled prompt; check for typos and copy the exact run_key verbatim from the latest scheduled prompt. A supervision wake can continue an open run only while its prompt is still the latest scheduled prompt in recent history. Otherwise stage state on the next scheduled run with its new key")
		}
		if !c.taskStateRunBoundLocked(machine, session, draft, now, persisted) {
			c.sched.Mu.Unlock()
			c.logTaskStateRejection("run_key_not_current", input.RunKey, history)
			return "", fmt.Errorf("the run key must come from the current scheduled turn. A supervision wake can continue an open run only while its prompt is still the latest scheduled prompt in recent history. Otherwise stage state on the next scheduled run with its new key")
		}
	}
	if ok && !draft.deadline.IsZero() && !now.Before(draft.deadline) {
		// Past its watch's cap no watcher is left to save this draft, so staging into it would lose the state.
		delete(c.sched.StateDrafts, input.RunKey)
		ok = false
	}
	if ok {
		draft.Machine, draft.Session, draft.Text = machine, session, *text
		c.sched.StateDrafts[input.RunKey] = draft
		c.sched.Mu.Unlock()
		return "State staged, but not yet saved. The hub attempts to save it after confirming that this run succeeded.", nil
	}
	c.sched.Mu.Unlock()
	if !promptCurrent {
		c.logTaskStateRejection("draft_expired", input.RunKey, history)
		return "", errTaskStateRunClosed
	}
	// No watcher owns this run any more (its watch timed out, the run waited for the owner, or the hub restarted),
	// yet its prompt is still the conversation's latest scheduled one. The run is judged by its identity, and what it
	// hands over is saved before the tool answers: nothing is left that would save a staged draft later.
	return c.saveLateTaskState(ctx, machine, session, input.RunKey, *text, history, idx)
}

// errTaskStateRunClosed refuses a run that may no longer write state. Nothing was saved.
var errTaskStateRunClosed = errors.New("this scheduled run is no longer accepting state, so the state was not saved. A supervision wake cannot reopen it. Stage state on the next scheduled run")

// errTaskStateMoved refuses a late write over state that someone else saved after the run started.
var errTaskStateMoved = errors.New("this scheduled run is no longer accepting state: the task's saved state changed after the run started, so the state was not saved. Stage state on the next scheduled run, which starts from the saved state")

// saveLateTaskState saves state for a run no watcher owns, or refuses it and says so. The run is the one named by the
// latest scheduled prompt in the caller's conversation (items[prompt], whose key the caller supplied), found again in
// the stored run records: neither the in-memory draft nor the wall clock decides.
func (c *Component) saveLateTaskState(ctx context.Context, machine, session, key, text string, history taskStateHistory, prompt int) (string, error) {
	runID := ""
	if source := prompts.ItemSource(history.items[prompt]); source != nil {
		runID = source.ScheduleRunID
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		c.logTaskStateRejection("late_schedule_unavailable", key, history)
		return "", fmt.Errorf("the state was not saved: the schedule could not be read. Retry shortly")
	}
	reason, err := c.saveLateTaskStateLocked(sc, runID, machine, session, text, c.scheduleNow())
	sc.Mu.Unlock()
	switch {
	case err != nil:
		c.logTaskStateRejection("late_save_failed", key, history)
		return "", fmt.Errorf("the state was not saved: the hub could not write it. Retry shortly")
	case reason == "late_state_changed":
		c.logTaskStateRejection(reason, key, history)
		return "", errTaskStateMoved
	case reason != "":
		c.logTaskStateRejection(reason, key, history)
		return "", errTaskStateRunClosed
	}
	c.BroadcastSchedule()
	return "State saved.", nil
}

// saveLateTaskStateLocked is the late path's whole decision and its write, under sc.Mu. It saves text when run runID
// is still the one that may write the task's state: it went to this machine and session, its record is unresolved
// (not confirmed succeeded, failed or skipped), no later run of the task was dispatched, the task still repeats, and
// the saved state is the revision the run started from or the one it wrote itself. reason names the first check that
// failed and is empty when the state was saved.
func (c *Component) saveLateTaskStateLocked(sc *Schedule, runID, machine, session, text string, now time.Time) (reason string, err error) {
	// A prompt without a run id (an older node), a record no longer kept and a record without a claim leave nothing
	// to recognize the run by: the refusal keeps the reason it had when only the draft could (#40572).
	r := slices.IndexFunc(sc.Runs, func(run ScheduleRun) bool { return runID != "" && run.ID == runID })
	if r < 0 || !sc.Runs[r].StateClaim.Bound {
		return "draft_missing", nil
	}
	run := sc.Runs[r]
	switch {
	case machine == "" || session == "" || run.MachineID != machine || run.SessionID != session:
		return "late_run_other_session", nil
	case !run.Phase.Unresolved():
		return "late_run_ended", nil
	case run.At.IsZero() || now.Sub(run.At) > taskStateLateKeep:
		return "late_run_too_old", nil
	}
	i := sc.IndexLocked(run.RefID)
	if i < 0 || sc.Tasks[i].Repeat == RepeatOnce {
		return "late_task_gone", nil
	}
	if sc.Tasks[i].LastSessionID != session || runSuperseded(sc.Runs, r) {
		return "late_run_superseded", nil
	}
	if !run.StateClaim.allows(sc.Tasks[i].StateNote.Rev()) {
		return "late_state_changed", nil
	}
	if err := c.commitTaskStateLocked(sc, i, runID, text); err != nil {
		c.host.Logf("task %s: could not save state for run %s: %v", sc.Tasks[i].ID, runID, err)
		return "", err
	}
	// No outcome write is certain to follow a late save, so the run's note of it is stored now. A failure leaves the
	// state saved and the note in memory, where the next run save stores it.
	if err := c.saveRunStateLocked(sc); err != nil {
		c.host.Logf("save scheduled run %s state claim: %v", runID, err)
	}
	return "", nil
}

// runSuperseded reports whether a later run of the same task was sent after runs[i]. A skipped occurrence and a run
// that failed before it reached a conversation hand out no prompt and leave runs[i] the task's latest run.
func runSuperseded(runs []ScheduleRun, i int) bool {
	for j := range runs {
		if j == i || runs[j].RefID != runs[i].RefID || !runIsNewer(runs[j], runs[i], j, i) {
			continue
		}
		if runs[j].Status != RunSkipped && runs[j].Phase != assistantwire.ScheduleSkipped && (runs[j].SessionID != "" || runs[j].DeliveryUnknown) {
			return true
		}
	}
	return false
}

// commitTaskStateLocked saves text as task i's next state revision, sc.Mu held. The candidate list is published only
// once the store took it. The run's record then notes that revision as its own, so the run may replace it again and
// a later settlement knows the run's state is saved. The note is stored with the next run save: the watcher's outcome
// write follows at once, and the late path stores it itself.
func (c *Component) commitTaskStateLocked(sc *Schedule, i int, runID, text string) error {
	tasks := slices.Clone(sc.Tasks)
	tasks[i].StateNote = NextTaskState(sc.Tasks[i].StateNote, text, time.Now())
	if err := c.SaveLocked(sc, tasks); err != nil {
		return err
	}
	r := slices.IndexFunc(sc.Runs, func(run ScheduleRun) bool { return runID != "" && run.ID == runID })
	if r >= 0 && sc.Runs[r].StateClaim.Bound {
		sc.Runs[r].StateClaim.Saved = tasks[i].StateNote.Revision
	}
	return nil
}

type persistedRunsSnapshot struct {
	runs     []ScheduleRun
	hasStore bool
	found    bool
	readErr  bool
}

// readPersistedRunsForBinding loads persisted schedule runs outside c.sched.Mu for multi-round fallback checks.
func (c *Component) readPersistedRunsForBinding(ctx context.Context) persistedRunsSnapshot {
	st := c.host.Store()
	if st == nil {
		return persistedRunsSnapshot{}
	}
	var runs []ScheduleRun
	ok, err := st.Setting(ctx, RunsKey, &runs)
	if err != nil {
		return persistedRunsSnapshot{hasStore: true, readErr: true}
	}
	return persistedRunsSnapshot{runs: runs, hasStore: true, found: ok}
}

// taskStateRunBoundLocked verifies that the caller's (machine, session) owns draft's bound (TaskID, RunID).
// The caller must hold c.sched.Mu; this helper uses liveRoundLocked/liveRoundsLocked and never acquires locks or
// performs RPC/DB I/O.
func (c *Component) taskStateRunBoundLocked(machine, session string, draft TaskStateDraft, now time.Time, persisted persistedRunsSnapshot) bool {
	if draft.TaskID == "" || draft.RunID == "" {
		return false
	}
	if round, ok := c.sched.liveRoundLocked(machine, session, now); ok {
		return round.runID == draft.RunID && round.Task == draft.TaskID
	}
	// liveRoundLocked returns false when zero or multiple rounds are live in (machine, session).
	// Fall back to persisted run records only when multiple live rounds share the same session.
	live := c.sched.liveRoundsLocked(machine, session, now)
	if len(live) <= 1 {
		return false
	}
	inLive := false
	for _, r := range live {
		if r.Task == draft.TaskID && r.runID == draft.RunID {
			inLive = true
			break
		}
	}
	if !inLive || persisted.readErr {
		return false
	}
	memHasRuns := len(c.sched.Runs) > 0
	if persisted.hasStore {
		if !persisted.found || !isLatestOpenTaskRun(persisted.runs, machine, session, draft.TaskID, draft.RunID) {
			return false
		}
		if memHasRuns && !isLatestOpenTaskRun(c.sched.Runs, machine, session, draft.TaskID, draft.RunID) {
			return false
		}
		return true
	}
	if memHasRuns {
		return isLatestOpenTaskRun(c.sched.Runs, machine, session, draft.TaskID, draft.RunID)
	}
	return false
}

// isLatestOpenTaskRun reports whether runID is the latest run for taskID on the caller's exact machine and session
// and is still in-flight/open (accepted or running).
func isLatestOpenTaskRun(runs []ScheduleRun, machine, session, taskID, runID string) bool {
	if machine == "" || session == "" || taskID == "" || runID == "" {
		return false
	}
	latestIdx := -1
	for i := range runs {
		if runs[i].RefID != taskID {
			continue
		}
		if latestIdx < 0 || runIsNewer(runs[i], runs[latestIdx], i, latestIdx) {
			latestIdx = i
		}
	}
	if latestIdx < 0 {
		return false
	}
	latest := runs[latestIdx]
	return latest.ID == runID &&
		latest.MachineID == machine &&
		latest.SessionID == session &&
		isWatchedRun(latest)
}

func runIsNewer(a, b ScheduleRun, aIdx, bIdx int) bool {
	if !a.At.Equal(b.At) {
		return a.At.After(b.At)
	}
	return aIdx > bIdx
}

// resolveScheduleStateText picks the state payload from the documented text parameter and the state alias. A nil
// result with a nil error means neither was supplied; when both are supplied as strings they must agree. An empty
// string is a real value (it clears the note), so presence is tracked with pointers. A non-string state is ignored
// when text is valid, and reported clearly when state is the only payload.
func resolveScheduleStateText(text *string, state json.RawMessage) (*string, error) {
	stateValue, stateString, statePresent := scheduleStateAlias(state)
	if text != nil {
		if statePresent && stateString && *text != stateValue {
			return nil, fmt.Errorf("schedule_state_set received both text and state with different values; pass text only")
		}
		return text, nil
	}
	if !statePresent {
		return nil, nil
	}
	if !stateString {
		return nil, fmt.Errorf("schedule_state_set state must be a string; pass the updated state as the text parameter")
	}
	return &stateValue, nil
}

// scheduleStateAlias decodes the state alias. An absent or JSON-null field reports present=false; a non-string JSON
// value reports present=true with isString=false.
func scheduleStateAlias(raw json.RawMessage) (value string, isString, present bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false, false
	}
	if err := json.Unmarshal(raw, &value); err == nil {
		return value, true, true
	}
	return "", false, true
}

// latestRunPrompt is where in items the conversation's latest scheduled run's prompt is, and the run key it hands out:
// a message the hub sent for a recurring task's run (its source says so, prompts.ItemSource: written in front of the
// message, or read off an older one's exact template), with the key on the line taskStatePrompt gives it. Nothing else
// hands out a key, whatever it says (#9043): what the user wrote, typed, pasted or quoted (an app's message is the
// user's: its client_msg_id, the mark ProtectUserMessage puts on a template in it), another conversation's message
// (its own source comes first), a tool's result, the assistant's words; nor does the saved state a prompt carries (one
// line of JSON), or what comes after the key's line in it. i is -1 when items have none.
func latestRunPrompt(items []proto.Item) (i int, key string) {
	for i = len(items) - 1; i >= 0; i-- {
		if key = runKeyIn(items[i]); key != "" {
			return i, key
		}
	}
	return -1, ""
}

// runKeyIn is the run key it hands out when it is a scheduled run's prompt (latestRunPrompt), else "".
func runKeyIn(it proto.Item) string {
	if it.Role != "user" || it.Kind != proto.KindText {
		return ""
	}
	if source := prompts.ItemSource(it); source == nil || source.Kind != proto.SourcePatrol {
		return ""
	}
	for line := range strings.SplitSeq(it.Text, "\n") {
		if rest, ok := strings.CutPrefix(line, taskStateRunHead); ok {
			if key, ok := runKeyFromTail(rest); ok && key != "" {
				return key
			}
		}
	}
	return ""
}

// runKeyFromTail reads the key between the head and the line's tail. It accepts the current tail and
// taskStateRunTailLegacy so a hub upgrade still parses a prompt an older hub sent for a run in flight.
func runKeyFromTail(rest string) (string, bool) {
	for _, tail := range []string{taskStateRunTail, taskStateRunTailLegacy} {
		if key, ok := strings.CutSuffix(rest, tail); ok {
			return key, true
		}
	}
	return "", false
}

// TaskStateTurns is how many of a conversation's latest turns the run key is looked for in, as the node pages turns:
// from a prompt it counts as a user's. A scheduled prompt is not one (it is injected), nor a supervision message, so a
// page reaches back past them; the owner's or another conversation's message is, and a few of them may come while a run
// waits for its background work (finishTaskStateRun). A run's prompt further back is not found: its key is refused.
const TaskStateTurns = 4

// taskStateMaxBackwardPages bounds how many history pages the watcher walks backward via before_seq when searching
// for the current run's scheduled prompt.
const taskStateMaxBackwardPages = 8

// taskStateHistory is one page (or bounded backward-paged window) of the conversation's recent turns plus its coverage
// markers. When an older node omits has_more, hasMoreKnown is false so completeness is treated as unknown rather than
// complete.
type taskStateHistory struct {
	items         []proto.Item
	hasMore       bool
	hasMoreKnown  bool
	partial       bool
	fallback      bool
	history       string
	nextBeforeSeq int
	read          bool
}

// complete reports whether the node explicitly confirmed there are no earlier items and the read was neither partial
// nor fallback.
func (h taskStateHistory) complete() bool {
	return h.read && h.hasMoreKnown && !h.hasMore && !h.partial && !h.fallback
}

// incomplete reports whether the page or window is known to be missing earlier items or came from a partial/fallback
// read.
func (h taskStateHistory) incomplete() bool {
	return h.read && (h.hasMore || h.partial || h.fallback)
}

func (h taskStateHistory) nextBeforeCursor() int {
	if h.nextBeforeSeq > 0 {
		return h.nextBeforeSeq
	}
	if len(h.items) > 0 && h.items[0].Seq > 1 {
		return h.items[0].Seq
	}
	return 0
}

// readTaskStateHistory reads the latest TaskStateTurns turns as the node pages them. read is false when the node
// could not be asked.
func (c *Component) readTaskStateHistory(ctx context.Context, machine, sid string) taskStateHistory {
	return c.readTaskStateHistoryPage(ctx, machine, sid, 0)
}

func (c *Component) readTaskStateHistoryPage(ctx context.Context, machine, sid string, beforeSeq int) taskStateHistory {
	var res struct {
		Items         []proto.Item `json:"items"`
		HasMore       *bool        `json:"has_more"`
		MoreBefore    bool         `json:"more_before"`
		More          bool         `json:"more"`
		Partial       bool         `json:"partial"`
		Fallback      bool         `json:"fallback"`
		History       string       `json:"history"`
		NextBeforeSeq int          `json:"next_before_seq"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	params := map[string]any{"session_id": sid, "turns": TaskStateTurns, "lazy_images": true}
	if beforeSeq > 0 {
		params["before_seq"] = beforeSeq
	}
	if err := c.host.Call(cctx, machine, assistantwire.DeviceSessionItems, params, &res); err != nil {
		return taskStateHistory{}
	}
	hasMoreKnown := res.HasMore != nil || res.MoreBefore || res.More
	hasMore := (res.HasMore != nil && *res.HasMore) || res.MoreBefore || res.More
	return taskStateHistory{
		items:         res.Items,
		hasMore:       hasMore,
		hasMoreKnown:  hasMoreKnown,
		partial:       res.Partial,
		fallback:      res.Fallback,
		history:       res.History,
		nextBeforeSeq: res.NextBeforeSeq,
		read:          true,
	}
}

// readTaskStateHistoryWindow reads the latest page and, if the run's scheduled prompt is not present and the page is
// not known-complete, walks backward with before_seq up to taskStateMaxBackwardPages pages until it finds this run's
// prompt (by run_key or Source.ScheduleRunID), a superseding scheduled prompt, or the start of history.
func (c *Component) readTaskStateHistoryWindow(ctx context.Context, machine, sid, key, runID string) taskStateHistory {
	return c.readHistoryWindow(ctx, machine, sid, func(items []proto.Item) bool {
		_, status := latestRunPromptFor(items, key, runID)
		return status != promptStatusMissing
	})
}

// readHistoryWindow is readTaskStateHistoryWindow's paging: it goes back until found accepts the items read so far.
func (c *Component) readHistoryWindow(ctx context.Context, machine, sid string, found func([]proto.Item) bool) taskStateHistory {
	page := c.readTaskStateHistoryPage(ctx, machine, sid, 0)
	if !page.read {
		return taskStateHistory{}
	}
	combined := page
	if found(combined.items) {
		return combined
	}
	before := page.nextBeforeCursor()
	if before <= 1 || (page.hasMoreKnown && !page.hasMore) {
		return combined
	}
	historyID := page.history
	for pages := 1; pages < taskStateMaxBackwardPages && ctx.Err() == nil; pages++ {
		earlier := c.readTaskStateHistoryPage(ctx, machine, sid, before)
		if !earlier.read {
			// Failed to read an earlier page: mark the combined window incomplete so the watcher does not burn
			// prompt_unknown_limit on a transient read error.
			combined.partial = true
			return combined
		}
		if len(earlier.items) == 0 {
			combined.hasMore = earlier.hasMore
			combined.hasMoreKnown = combined.hasMoreKnown && earlier.hasMoreKnown
			combined.partial = combined.partial || earlier.partial
			combined.fallback = combined.fallback || earlier.fallback
			return combined
		}
		if historyID != "" && earlier.history != "" && earlier.history != historyID {
			combined.partial = true
			return combined
		}
		if historyID == "" {
			historyID = earlier.history
		}
		lastSeq := earlier.items[len(earlier.items)-1].Seq
		if lastSeq > 0 && lastSeq >= before {
			// An older node ignored before_seq.
			return combined
		}
		if lastSeq == 0 && len(combined.items) > 0 && earlier.items[len(earlier.items)-1].ID != "" &&
			earlier.items[len(earlier.items)-1].ID == combined.items[len(combined.items)-1].ID {
			return combined
		}
		if lastSeq == 0 && earlier.nextBeforeSeq >= before {
			return combined
		}
		merged := make([]proto.Item, 0, len(earlier.items)+len(combined.items))
		merged = append(merged, earlier.items...)
		merged = append(merged, combined.items...)
		combined.items = merged
		combined.hasMore = earlier.hasMore
		combined.hasMoreKnown = combined.hasMoreKnown && earlier.hasMoreKnown
		combined.partial = combined.partial || earlier.partial
		combined.fallback = combined.fallback || earlier.fallback
		if found(combined.items) {
			return combined
		}
		if earlier.hasMoreKnown && !earlier.hasMore {
			return combined
		}
		next := earlier.nextBeforeCursor()
		if next <= 1 || next >= before {
			return combined
		}
		before = next
	}
	return combined
}

// taskStateItems are the conversation's latest taskStateTurns turns, as the node pages them; ok is false when the node
// could not be asked.
func (c *Component) taskStateItems(ctx context.Context, machine, sid string) (items []proto.Item, ok bool) {
	history := c.readTaskStateHistory(ctx, machine, sid)
	return history.items, history.read
}

// taskStateKeyShape is the non-secret classification of a supplied run key. The original key is never logged.
type taskStateKeyShape struct {
	runPrefix bool
	hex32     bool
	length    string
}

func classifyTaskStateKey(key string) taskStateKeyShape {
	return taskStateKeyShape{
		runPrefix: scheduleStateRunIDPrefix(key),
		hex32:     isTaskStateHex32(key),
		length:    taskStateKeyLengthBucket(len(key)),
	}
}

func scheduleStateRunIDPrefix(key string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(key)), "run_")
}

func isTaskStateHex32(key string) bool {
	if len(key) != 32 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func taskStateKeyLengthBucket(n int) string {
	switch {
	case n == 0:
		return "0"
	case n <= 16:
		return "1_16"
	case n <= 31:
		return "17_31"
	case n == 32:
		return "32"
	case n <= 64:
		return "33_64"
	default:
		return "65_plus"
	}
}

// logTaskStateRejection records why a state-set call was refused without the key, prompt or state text. The history
// fields separate a short or truncated window from a page that was readable but carried a different run's prompt.
func (c *Component) logTaskStateRejection(reason, key string, history taskStateHistory) {
	shape := classifyTaskStateKey(key)
	promptFound := false
	if history.read {
		i, _ := latestRunPrompt(history.items)
		promptFound = i >= 0
	}
	hasMore := "false"
	if history.read {
		if history.hasMoreKnown {
			hasMore = strconv.FormatBool(history.hasMore)
		} else {
			hasMore = "unknown"
		}
	}
	c.logf("schedule_state_set rejected reason=%s run_key_run_prefix=%t run_key_hex32=%t run_key_length=%s history_read=%t history_items=%d history_has_more=%s history_partial=%t history_fallback=%t prompt_found=%t",
		reason, shape.runPrefix, shape.hex32, shape.length, history.read, len(history.items),
		hasMore, history.partial, history.fallback, promptFound)
}

// currentTaskStateRun reports whether key belongs to the conversation's current scheduled run: the latest scheduled
// run's prompt in items (latestRunPrompt: one the hub sent, queued into a busy turn or not) hands it out. What came
// after that prompt goes on with the same run: a background task's notice that woke the agent, a supervision message,
// another conversation's message, input queued into the turn (#8913). The next run's prompt ends it, so an earlier
// run's key is refused once a later prompt hands out another, as is a key no run's prompt here hands out (another
// conversation's, a prefix, one only the user's or another conversation's words carry, #9043). A run that has finished
// has no draft any more, which toolScheduleStateSet refuses on its own.
//
// It is not the latest turn's prompt (#8874): in a conversation a task reuses, the node's page reaches back into the
// previous run, and a run whose turn ended while its background work ran is woken by that work's notices, or carried
// on by a message that came meanwhile, after its own prompt.
func currentTaskStateRun(items []proto.Item, key string) bool {
	i, current := latestRunPrompt(items)
	return i >= 0 && current == key
}

// taskStateUnknownLimit bounds consecutive readable history pages that cannot prove what happened to this run's
// prompt. Failed reads stay unknown until they recover or the watch context ends; active session/transcript work
// resets the streak, so a lagging page gets several chances without holding a run forever when pages are readable
// but persistently missing the prompt.
const taskStateUnknownLimit = 3

const (
	promptStatusNotRead    = "not_read"
	promptStatusCurrent    = "current"
	promptStatusSuperseded = "superseded"
	promptStatusMissing    = "missing"
	promptStatusUnreadable = "unreadable"
)

// watchSettlement is the non-private evidence behind one watcher decision. It carries item identifiers and kinds,
// never prompt or state text.
type watchSettlement struct {
	exitReason       string
	promptStatus     string
	promptFound      bool
	terminalEvidence bool
	items            int
	lastItemID       string
	lastItemKind     string
	staged           bool
}

func (d *watchSettlement) observe(items []proto.Item, key string) {
	d.observeFor(items, key, "")
}

func (d *watchSettlement) observeFor(items []proto.Item, key, runID string) {
	d.items = len(items)
	d.lastItemID, d.lastItemKind = "", ""
	if len(items) > 0 {
		last := items[len(items)-1]
		d.lastItemID, d.lastItemKind = last.ID, last.Kind
	}
	d.promptStatus = runPromptEvidenceFor(items, key, runID)
	d.promptFound = d.promptStatus == promptStatusCurrent || d.promptStatus == promptStatusSuperseded
}

// latestRunPromptScheduleID returns the latest scheduled patrol prompt's Source.ScheduleRunID in items, or "".
func latestRunPromptScheduleID(items []proto.Item) string {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" || it.Kind != proto.KindText {
			continue
		}
		if src := prompts.ItemSource(it); src != nil && src.Kind == proto.SourcePatrol && src.ScheduleRunID != "" {
			return src.ScheduleRunID
		}
	}
	return ""
}

// latestRunPromptFor locates the latest scheduled prompt in items and classifies it against this run's key and
// optional Source.ScheduleRunID.
func latestRunPromptFor(items []proto.Item, key, runID string) (idx int, status string) {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" || it.Kind != proto.KindText {
			continue
		}
		src := prompts.ItemSource(it)
		if src == nil || src.Kind != proto.SourcePatrol {
			continue
		}
		k := runKeyIn(it)
		if k != "" {
			if k == key && (runID == "" || src.ScheduleRunID == "" || src.ScheduleRunID == runID) {
				return i, promptStatusCurrent
			}
			return i, promptStatusSuperseded
		}
		if runID != "" && src.ScheduleRunID != "" {
			if src.ScheduleRunID == runID {
				return i, promptStatusCurrent
			}
			return i, promptStatusSuperseded
		}
	}
	return -1, promptStatusMissing
}

// runPromptEvidence separates a page that proves another scheduled prompt is latest from one that simply does not
// contain this run's prompt. The latter can be a stale, partial or lagging read and must not tear the run down by
// itself.
func runPromptEvidence(items []proto.Item, key string) string {
	return runPromptEvidenceFor(items, key, "")
}

func runPromptEvidenceFor(items []proto.Item, key, runID string) string {
	_, status := latestRunPromptFor(items, key, runID)
	return status
}

// pageHasItemID reports whether the page reaches an item the newest-item read already saw. A different run prompt on
// a page that does not cover that item is older/stale evidence, not proof that a newer prompt replaced this run.
func pageHasItemID(items []proto.Item, id string) bool {
	if id == "" {
		return false
	}
	for i := range items {
		if items[i].ID == id {
			return true
		}
	}
	return false
}

func (c *Component) newestItemInPage(ctx context.Context, machine, sid string, items []proto.Item) bool {
	id, ok := c.lastItemID(ctx, machine, sid)
	if !ok {
		return false
	}
	if id == "" {
		return len(items) == 0
	}
	return pageHasItemID(items, id)
}

func (c *Component) logWatchSettlement(run ScheduleRun, key string, d watchSettlement) {
	if d.exitReason == "" {
		d.exitReason = "unknown"
	}
	if d.promptStatus == "" {
		d.promptStatus = promptStatusNotRead
	}
	c.host.Logf("scheduled run watch decision run_id=%s session_id=%s exit_reason=%s prompt_status=%s prompt_found=%t last_item_id=%s last_item_kind=%s terminal=%t staged=%t items=%d",
		run.ID, run.SessionID, d.exitReason, d.promptStatus, d.promptFound, d.lastItemID, d.lastItemKind,
		d.terminalEvidence, d.staged || c.taskStateStaged(key), d.items)
}

// finishTaskStateRun waits for the current-run evidence needed to commit staged state once the run went well. A run's
// turn can end while work it sent to the background still runs (background subagents and commands, workflows): their
// notices wake the conversation and the run carries on there, staging its state only then (#8913). waitTurnEnd ends the
// run at its first stop (an assistant conversation does not read as working for its background work, backgroundState,
// and its row does not list its subagents), and the draft was gone by the time it was staged. So when nothing is staged
// yet and the run has background work that has not reported back, the draft stays open until it has and the
// conversation is idle, or the run's watch window ends. A run that staged its state already, or sent nothing to the
// background, settles at its first stop as before. sess is the conversation as its turn ended. The caller commits the
// draft only after independently proving this run's own terminal marker.
func (c *Component) finishTaskStateRun(baseCtx context.Context, window *scheduledWatchWindow, t Task, run ScheduleRun, machine string, sess proto.Session) (proto.Session, watchSettlement) {
	d := watchSettlement{promptStatus: promptStatusNotRead}
	if schedulewatch.SessionHardStopped(sess) {
		d.exitReason = "hard_stop"
		return sess, d
	}
	if sess.Starting {
		d.exitReason = "starting"
		return sess, d
	}
	if sess.State == proto.StateNeedsYou && schedulewatch.ConcreteUserWait(sess) {
		d.exitReason = "needs_you"
		return sess, d
	}
	promptRunID := cmp.Or(t.promptRunID, run.ID)
	ctx, cancelVerify := context.WithTimeout(baseCtx, runWatchVerifyTimeout)
	history := c.readTaskStateHistoryWindow(ctx, machine, run.SessionID, t.StateRunKey, promptRunID)
	items, read := history.items, history.read
	if read {
		d.observeFor(items, t.StateRunKey, promptRunID)
		if d.promptStatus == promptStatusSuperseded &&
			c.newestItemInPage(ctx, machine, run.SessionID, items) {
			cancelVerify()
			d.exitReason = "prompt_superseded"
			return sess, d
		}
	} else {
		d.promptStatus = promptStatusUnreadable
	}
	needWait := true
	if read && d.promptStatus == promptStatusCurrent {
		needWait = c.shouldWaitTaskStateRun(ctx, machine, run.SessionID, t.StateRunKey, promptRunID, items)
	}
	if sess.State == proto.StateNeedsYou {
		// Without a concrete interaction, blocked/needs_you is not enough to settle and delete the draft. Let
		// waitRunBackground apply the same active-work and stability confirmation as the turn watcher.
		needWait = true
	}
	for {
		if needWait || ctx.Err() != nil {
			var why string
			var ok bool
			cancelVerify()
			items, sess, ok, why = c.waitRunBackgroundFor(window, machine, run.SessionID, t.StateRunKey, promptRunID)
			d.exitReason = why
			if !ok {
				if items != nil {
					d.observeFor(items, t.StateRunKey, promptRunID)
				}
				return sess, d
			}
			ctx, cancelVerify = context.WithTimeout(baseCtx, runWatchVerifyTimeout)
			d.observeFor(items, t.StateRunKey, promptRunID)
		}
		status := runPromptEvidenceFor(items, t.StateRunKey, promptRunID)
		d.promptStatus, d.promptFound = status, status == promptStatusCurrent || status == promptStatusSuperseded
		if status == promptStatusSuperseded {
			if c.newestItemInPage(ctx, machine, run.SessionID, items) {
				cancelVerify()
				d.exitReason = "prompt_superseded"
				return sess, d
			}
			needWait = true // a stale older prompt is not a replacement: reread with a bounded unknown budget
			continue
		}
		if status != promptStatusCurrent {
			needWait = true
			continue
		}
		if c.stillEnded(ctx, machine, run.SessionID, items) {
			d.staged = c.taskStateStaged(t.StateRunKey)
			d.terminalEvidence = currentRunTerminalEvidenceFor(items, t.StateRunKey, promptRunID)
			if sess.TurnError != "" || c.LastTurnAPIError(ctx, machine, run.SessionID) != "" {
				d.exitReason = "turn_error"
			} else {
				d.exitReason = "turn_ended"
			}
			cancelVerify()
			return sess, d
		}
		needWait = true
	}
}

func (s *Component) shouldWaitTaskStateRun(ctx context.Context, machine, sid, key, runID string, items []proto.Item) bool {
	if _, status := latestRunPromptFor(items, key, runID); status == promptStatusSuperseded {
		return false
	}
	staged := s.taskStateStaged(key)
	if !staged && runBackgroundFor(items, key, runID) > 0 {
		return true
	}
	if _, status := latestRunPromptFor(items, key, runID); status == promptStatusCurrent &&
		(schedulewatch.TailShowsMidTurnWork(items, TurnDurationKind) || !runPromptAnsweredFor(items, key, runID)) {
		return true
	}
	if c, ok := s.ownSession(ctx, machine, sid); ok && schedulewatch.SessionInProgress(c) {
		return true
	}
	if len(items) > 0 {
		if id, ok := s.lastItemID(ctx, machine, sid); ok && id != items[len(items)-1].ID {
			return true
		}
	}
	return false
}

func runPromptAnswered(items []proto.Item, key string) bool {
	return runPromptAnsweredFor(items, key, "")
}

func runPromptAnsweredFor(items []proto.Item, key, runID string) bool {
	start, status := latestRunPromptFor(items, key, runID)
	if start < 0 || status != promptStatusCurrent {
		return false
	}
	return schedulewatch.RunPromptAnswered(items, start, TurnDurationKind)
}

// currentRunEvidenceSlice returns the exact current-run slice. Queued or automated continuations stay in the turn;
// a later ordinary user turn cuts it off. The boolean reports whether the slice reaches the latest item.
func currentRunEvidenceSlice(items []proto.Item, key string) ([]proto.Item, bool) {
	return currentRunEvidenceSliceFor(items, key, "")
}

func currentRunEvidenceSliceFor(items []proto.Item, key, runID string) ([]proto.Item, bool) {
	start, status := latestRunPromptFor(items, key, runID)
	if start < 0 || status != promptStatusCurrent {
		return nil, false
	}
	for i := start + 1; i < len(items); i++ {
		it := items[i]
		if it.Role == "user" && it.Kind == proto.KindImage && !schedulewatch.IsToolResultMedia(it) && !it.Queued {
			return items[start:i], false
		}
		if it.Role != "user" || it.Kind != proto.KindText || strings.TrimSpace(it.Text) == "" {
			continue
		}
		if it.Queued {
			continue
		}
		source := prompts.ItemSource(it)
		if source != nil && (source.Kind == proto.SourceConversation || source.Kind == proto.SourceSupervision) {
			continue
		}
		return items[start:i], false
	}
	return items[start:], true
}

// currentRunTerminalEvidence accepts merged automated continuations and normal replies without turn_duration, but
// never borrows a later ordinary user turn's answer or end marker. It is a terminal boundary, not success by itself.
func currentRunTerminalEvidence(items []proto.Item, key string) bool {
	return currentRunTerminalEvidenceFor(items, key, "")
}

func currentRunTerminalEvidenceFor(items []proto.Item, key, runID string) bool {
	turn, _ := currentRunEvidenceSliceFor(items, key, runID)
	return schedulewatch.RunHasTerminalOutput(turn, 0, TurnDurationKind)
}

// currentRunSuccessOutput adds upstream's strong output predicate to the exact current-run boundary. Placeholder,
// narration, refusal, and error text never become success merely because they ended a turn.
func currentRunSuccessOutput(items []proto.Item, key string) bool {
	return currentRunSuccessOutputFor(items, key, "")
}

func currentRunSuccessOutputFor(items []proto.Item, key, runID string) bool {
	turn, ok := currentRunEvidenceSliceFor(items, key, runID)
	return ok && schedulewatch.RunHasTerminalOutput(turn, 0, TurnDurationKind) && runOutput(turn)
}

// waitRunBackground waits for a settled, answered page of this run. A page that does not contain the run prompt is
// unknown unless it is fresh and carries a different latest scheduled prompt; incomplete pages do not count toward
// prompt_unknown_limit, and bounded backward paging searches earlier pages for the prompt. Active session or
// transcript work keeps the wait open past the unknown budget until the watch context ends.
func (s *Component) waitRunBackground(window *scheduledWatchWindow, machine, sid, key string) (items []proto.Item, sess proto.Session, ok bool, exitReason string) {
	return s.waitRunBackgroundFor(window, machine, sid, key, "")
}

func (s *Component) waitRunBackgroundFor(window *scheduledWatchWindow, machine, sid, key, runID string) (items []proto.Item, sess proto.Session, ok bool, exitReason string) {
	poll := TurnPollInterval
	if s.turnPoll > 0 {
		poll = s.turnPoll
	}
	quiet, unknown := 0, 0
	needsYou := schedulewatch.NeedsYouConfirmation{}
	looked := ""
	hasLooked, lookedStaged, lookedCurrent := false, false, false
	for {
		ctx := window.ctx
		select {
		case <-ctx.Done():
		case <-time.After(poll):
		}
		if ctx.Err() != nil {
			if window.extend == nil || window.extend(true) == nil {
				return nil, proto.Session{}, false, "watch_context"
			}
			quiet, unknown, hasLooked = 0, 0, false
			needsYou.Reset()
			continue
		}
		c, read := s.ownSession(ctx, machine, sid)
		if !read {
			// A failed session read is unknown, not evidence that the run ended. The watch context is the bound.
			quiet, unknown = 0, 0
			needsYou.Reset()
			continue
		}
		if window.observe != nil {
			window.observe(c)
		}
		if schedulewatch.SessionHardStopped(c) {
			return nil, proto.Session{}, false, "hard_stop"
		}
		if c.State == proto.StateNeedsYou {
			quiet = 0
			it, found := s.lastItem(ctx, machine, sid)
			if needsYou.Settled(c, it, found, time.Now()) {
				return nil, c, false, "needs_you"
			}
			continue
		}
		needsYou.Reset()
		if schedulewatch.SessionInProgress(c) {
			quiet, unknown = 0, 0
			continue
		}
		if quiet++; quiet < 2 {
			continue
		}
		last, read := s.lastItem(ctx, machine, sid)
		staged := s.taskStateStaged(key)
		if !read {
			unknown = 0
			lookedCurrent = false
			continue
		}
		if hasLooked && last.ID == looked && staged == lookedStaged && lookedCurrent {
			continue
		}
		history := s.readTaskStateHistoryWindow(ctx, machine, sid, key, runID)
		if !history.read {
			lookedCurrent = false
			unknown = 0
			continue
		}
		items = history.items
		looked, hasLooked, lookedStaged = last.ID, true, staged
		if c.TurnError != "" || s.LastTurnAPIError(ctx, machine, sid) != "" {
			return items, c, false, "turn_error"
		}
		status := runPromptEvidenceFor(items, key, runID)
		lookedCurrent = status == promptStatusCurrent
		if status == promptStatusSuperseded && pageHasItemID(items, last.ID) {
			return items, c, false, "prompt_superseded"
		}
		if status != promptStatusCurrent {
			// An incomplete history window (has_more, partial, or fallback) cannot prove that this run's prompt is
			// missing and must not burn prompt_unknown_limit. Active tool work also resets the streak; complete or
			// legacy-unknown reads stay bounded by taskStateUnknownLimit.
			if history.incomplete() || schedulewatch.TailShowsMidTurnWork(items, TurnDurationKind) || schedulewatch.ItemShowsMidTurnWork(last) {
				unknown = 0
			} else if unknown++; unknown >= taskStateUnknownLimit {
				return items, c, false, "prompt_unknown_limit"
			}
			continue
		}
		unknown = 0
		if !runPromptAnsweredFor(items, key, runID) {
			continue
		}
		if staged || runBackgroundFor(items, key, runID) == 0 {
			return items, c, true, "answered"
		}
	}
}

func (c *Component) taskStateStaged(key string) bool {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	return c.sched.StateDrafts[key].Session != ""
}

func runBackground(items []proto.Item, key string) int {
	return runBackgroundFor(items, key, "")
}

func runBackgroundFor(items []proto.Item, key, runID string) int {
	start, status := latestRunPromptFor(items, key, runID)
	if start < 0 || status != promptStatusCurrent {
		return 0
	}
	return schedulewatch.RunBackground(items, start)
}

// FinishTaskState saves the staged state of a run its watcher confirmed, and closes its draft. Reading the draft,
// saving it and deleting it are one critical section with the tool's staging: a write is either in the draft that is
// saved here, or it finds no draft and saves itself through the late path. An empty draft means this run had no state
// change to save.
func (c *Component) FinishTaskState(ctx context.Context, task Task, run ScheduleRun) error {
	if task.StateRunKey == "" {
		return nil
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return err
	}
	i := sc.IndexLocked(task.ID)
	draft, ok := sc.StateDrafts[task.StateRunKey]
	if !ok {
		// An externally advanced revision makes this run's old draft irrelevant, and a revision the run saved itself
		// after its watch ended is its state already. Both differ from a draft that vanished at the same revision:
		// that can be a lost staged write and must keep success closed.
		settled := i >= 0 && (sc.Tasks[i].StateNote.Rev() != task.StateNote.Rev() ||
			runSavedTaskState(sc.Runs, run.ID, sc.Tasks[i].StateNote.Rev()))
		sc.Mu.Unlock()
		if settled {
			return nil
		}
		return errors.New("scheduled run state draft is unavailable")
	}
	if draft.Session == "" {
		// No state was staged: only the placeholder this run opened is removed.
		delete(sc.StateDrafts, task.StateRunKey)
		sc.Mu.Unlock()
		return nil
	}
	if draft.Session != run.SessionID || draft.Machine != run.MachineID {
		sc.Mu.Unlock()
		return errors.New("scheduled run state draft belongs to a different session")
	}
	if (draft.TaskID != "" && draft.TaskID != task.ID) || (draft.RunID != "" && run.ID != "" && draft.RunID != run.ID) {
		sc.Mu.Unlock()
		return errors.New("scheduled run state draft belongs to a different run")
	}
	if i < 0 || sc.Tasks[i].Repeat == RepeatOnce || sc.Tasks[i].LastSessionID != run.SessionID ||
		sc.Tasks[i].StateNote.Rev() != task.StateNote.Rev() {
		sc.Mu.Unlock()
		return errors.New("scheduled run state is no longer current")
	}
	if err := c.commitTaskStateLocked(sc, i, run.ID, draft.Text); err != nil {
		sc.Mu.Unlock()
		c.host.Logf("task %s: could not save state for run %s: %v", task.ID, run.ID, err)
		return err
	}
	delete(sc.StateDrafts, task.StateRunKey)
	sc.Mu.Unlock()
	c.BroadcastSchedule()
	return nil
}

// runSavedTaskState reports whether the run saved the task's state at rev itself (commitTaskStateLocked).
func runSavedTaskState(runs []ScheduleRun, runID string, rev uint64) bool {
	i := slices.IndexFunc(runs, func(run ScheduleRun) bool { return runID != "" && run.ID == runID })
	return i >= 0 && runs[i].StateClaim.Saved != 0 && runs[i].StateClaim.Saved == rev
}
