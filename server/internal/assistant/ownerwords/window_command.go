package ownerwords

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"text/tabwriter"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// The commands that write through the running manager (docs/assistant/owner-utterances.md "Sorting a past window"):
//
//   - `assistant owner-utterances triage --since T --until T [--max-new N] [--rows] [--manager ID]` (without
//     --dry-run) asks the running manager to sort a past window (the task-workspace module's window route, which
//     starts a window run of the triage) and follows it to its end, then prints what it did, the tasks it opened, its
//     model calls and tokens, and with --rows one JSON line per line it wrote (the owner's words, masked and cut short:
//     for the caller to keep privately).
//   - `assistant owner-utterances correct --line ID (--task TASK | --not-task) [--manager ID]` records the owner's own
//     sorting of a line through the queue's port; a later triage never overwrites it.
//
// Neither opens the database: to-dos live in the manager's memory and tasks are created by its create path, so both
// call the hub on this machine (Hub), which relays them to the manager.

// Hub calls the running hub on this machine with its own credentials, as the hub's own commands do: method, path
// (with its query) and a JSON body (nil for none). It answers the status and the body, or an error when the hub did
// not answer.
type Hub func(ctx context.Context, method, path string, body []byte) (status int, answer []byte, err error)

// The window run's and the corrections' routes on the task-workspace module.
const (
	windowRoute      = modapi.TaskWorkspacePath + "/triage/window"
	correctionsRoute = modapi.TaskWorkspacePath + "/triage/corrections"
)

// windowPoll is how often the command asks how the run goes; windowBusyWait how long it waits for a round that holds
// the triage's lease, asking again every windowBusyPoll; windowPollMisses how many failed asks in a row it rides out.
var (
	windowPoll     = 5 * time.Second
	windowBusyWait = 10 * time.Minute
	windowBusyPoll = 15 * time.Second
)

const windowPollMisses = 5

// windowAnswer is a window run as the module's route answers it.
type windowAnswer struct {
	Since       time.Time                        `json:"since"`
	Until       time.Time                        `json:"until"`
	MaxNew      int                              `json:"max_new"`
	State       modapi.OwnerUtteranceWindowState `json:"state"`
	Detail      string                           `json:"detail"`
	Started     time.Time                        `json:"started"`
	Batches     int                              `json:"batches"`
	Attached    int                              `json:"attached"`
	Opened      int                              `json:"opened"`
	NotTask     int                              `json:"not_task"`
	Unsure      int                              `json:"unsure"`
	Invalid     int                              `json:"invalid"`
	Left        int                              `json:"left"`
	OpenedTasks []struct {
		Task  assistantwire.TaskID `json:"task"`
		Title string               `json:"title"`
	} `json:"opened_tasks"`
	Calls           int               `json:"calls"`
	InputTokens     int               `json:"input_tokens"`
	CacheReadTokens int               `json:"cache_read_tokens"`
	OutputTokens    int               `json:"output_tokens"`
	Rows            []windowRowAnswer `json:"rows"`
}

// windowRowAnswer is what a window run made of one line, as the route answers it and the command prints it.
type windowRowAnswer struct {
	Line    modapi.OwnerUtteranceID      `json:"line"`
	At      time.Time                    `json:"at"`
	Channel modapi.OwnerUtteranceChannel `json:"channel"`
	Rule    modapi.OwnerUtteranceRule    `json:"rule"`
	Text    string                       `json:"text"`
	Verdict modapi.OwnerUtteranceVerdict `json:"verdict"`
	Task    assistantwire.TaskID         `json:"task,omitempty"`
	Title   string                       `json:"title,omitempty"`
	Project string                       `json:"project,omitempty"`
	Reason  string                       `json:"reason"`
}

// managerPath is path naming the manager it is for.
func managerPath(path, manager string) string {
	return path + "?" + url.Values{assistantwire.ManagerQuery: {manager}}.Encode()
}

// hubFailure says what the hub answered with status and body, for a refusal the command does not handle itself.
func hubFailure(what string, status int, body []byte) error {
	why := apierr.Describe(body)
	if why == "" {
		why = http.StatusText(status)
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		why += " (is the task-workspace module on, and the hub and manager as new as this command?)"
	}
	return fmt.Errorf("%s: HTTP %d: %s", what, status, why)
}

// windowCommand starts a window run on the running manager, or follows the one of the same window that runs already,
// and prints what it did.
func windowCommand(ctx context.Context, hub Hub, manager string, since, until time.Time, maxNew int, rows bool, stdout io.Writer) error {
	if hub == nil {
		return errors.New("this command cannot reach the hub on this machine")
	}
	body, err := json.Marshal(map[string]any{"since": since, "until": until, "max_new": maxNew})
	if err != nil {
		return err
	}
	path := managerPath(windowRoute, manager)
	waited := time.Duration(0)
	for {
		status, answer, err := hub(ctx, http.MethodPost, path, body)
		if err != nil {
			return fmt.Errorf("start the window triage: %w", err)
		}
		var refusal struct {
			Code string       `json:"code"`
			Run  windowAnswer `json:"run"`
		}
		_ = json.Unmarshal(answer, &refusal)
		switch {
		case status == http.StatusAccepted:
			fmt.Fprintf(stdout, "window triage started on manager %s: [%s, %s), at most %d new tasks\n", manager,
				since.Format(time.RFC3339), until.Format(time.RFC3339), maxNew)
		case status == http.StatusConflict && refusal.Code == "window_running":
			r := refusal.Run
			if !r.Since.Equal(since) || !r.Until.Equal(until) || r.MaxNew != maxNew {
				return fmt.Errorf("another window triage is running ([%s, %s), at most %d new tasks, started %s): wait for it to end",
					r.Since.UTC().Format(time.RFC3339), r.Until.UTC().Format(time.RFC3339), r.MaxNew, r.Started.UTC().Format(time.RFC3339))
			}
			fmt.Fprintf(stdout, "this window's triage is already running (started %s): following it\n", r.Started.UTC().Format(time.RFC3339))
		case status == http.StatusConflict && refusal.Code == "triage_busy" && waited < windowBusyWait:
			if waited == 0 {
				fmt.Fprintln(stdout, "a triage round holds the triage's lease: waiting for it to end")
			}
			if err := sleep(ctx, windowBusyPoll); err != nil {
				return err
			}
			waited += windowBusyPoll
			continue
		default:
			return hubFailure("start the window triage", status, answer)
		}
		break
	}
	run, err := followWindow(ctx, hub, manager, rows, stdout)
	if err != nil {
		return err
	}
	return printWindow(run, rows, stdout)
}

// followWindow asks how the latest window run goes until it ends, printing a line for each batch it sorts, and
// answers it as it ended (with its rows when rows is true). It rides out up to windowPollMisses failed asks in a row
// (the hub restarting, a relay timing out); the run goes on in the manager meanwhile.
func followWindow(ctx context.Context, hub Hub, manager string, rows bool, stdout io.Writer) (windowAnswer, error) {
	batches, misses := 0, 0
	for {
		if err := sleep(ctx, windowPoll); err != nil {
			fmt.Fprintln(stdout, "stopped following: the window triage goes on in the manager; run the same command again to follow it")
			return windowAnswer{}, err
		}
		run, err := latestWindowRun(ctx, hub, manager, false)
		if err != nil && misses < windowPollMisses && ctx.Err() == nil {
			misses++
			continue
		}
		misses = 0
		if err != nil {
			fmt.Fprintln(stdout, "stopped following: the window triage may go on in the manager; run the same command again to follow it")
			return run, err
		}
		if run.Batches != batches {
			batches = run.Batches
			fmt.Fprintf(stdout, "batch %d: attached %d, suggested %d, not a task %d, not sure %d\n", batches, run.Attached,
				run.Opened, run.NotTask, run.Unsure)
		}
		if run.State != modapi.OwnerUtteranceWindowRunning {
			if rows {
				return latestWindowRun(ctx, hub, manager, true)
			}
			return run, nil
		}
	}
}

// latestWindowRun is the latest window run the manager has.
func latestWindowRun(ctx context.Context, hub Hub, manager string, rows bool) (windowAnswer, error) {
	path := managerPath(windowRoute, manager)
	if rows {
		path += "&rows=1"
	}
	status, answer, err := hub(ctx, http.MethodGet, path, nil)
	if err != nil {
		return windowAnswer{}, fmt.Errorf("read the window triage: %w", err)
	}
	if status != http.StatusOK {
		return windowAnswer{}, hubFailure("read the window triage", status, answer)
	}
	var run windowAnswer
	if err := json.Unmarshal(answer, &run); err != nil {
		return windowAnswer{}, fmt.Errorf("read the window triage: %w", err)
	}
	return run, nil
}

// printWindow prints what a window run did, the tasks it opened, its model calls and their tokens, how it ended, and
// with rows its rows; a run that did not finish its window for another reason than its limit is an error.
func printWindow(run windowAnswer, rows bool, out io.Writer) error {
	fmt.Fprintf(out, "window triage of [%s, %s): %s\n", run.Since.UTC().Format(time.RFC3339), run.Until.UTC().Format(time.RFC3339), run.State)
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "attached\tsuggested new\tnot a task\tnot sure\tof those, answer did not hold\tleft pending")
	fmt.Fprintf(w, "%d\t%d\t%d\t%d\t%d\t%d\n", run.Attached, run.Opened, run.NotTask, run.Unsure, run.Invalid, run.Left)
	if err := w.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(out, "new tasks suggested: %d (at most %d; each waits for the owner on the progress card)\n", len(run.OpenedTasks), run.MaxNew)
	for _, t := range run.OpenedTasks {
		fmt.Fprintf(out, "  %s  %s\n", cmp.Or(t.Task, "(suggested)"), t.Title)
	}
	fmt.Fprintf(out, "model calls: %d, input tokens %d (cache read %d), output tokens %d\n", run.Calls, run.InputTokens,
		run.CacheReadTokens, run.OutputTokens)
	var err error
	switch run.State {
	case modapi.OwnerUtteranceWindowMaxNew:
		fmt.Fprintf(out, "stopped before suggesting task %d: the rest of the window is left pending; look at the suggestions above, then run the same command again to go on\n", run.MaxNew+1)
	case modapi.OwnerUtteranceWindowFailed:
		err = fmt.Errorf("the window triage failed (%s): the rest is left pending; run the same command again", run.Detail)
	case modapi.OwnerUtteranceWindowLeaseLost:
		err = errors.New("the window triage lost the triage's lease to another holder: the rest is left pending; run the same command again")
	case modapi.OwnerUtteranceWindowStopped:
		err = errors.New("the manager stopped, or the task-workspace module was switched off, during the window triage: run the same command again")
	}
	if rows {
		fmt.Fprintf(out, "\nrows: one per line written, oldest first (words masked, cut to 300 characters)\n")
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		for _, r := range run.Rows {
			if eerr := enc.Encode(r); eerr != nil {
				return eerr
			}
		}
	}
	return err
}

// correctCommand is `assistant owner-utterances correct --line ID (--task TASK | --not-task) [--manager ID]`.
func correctCommand(ctx context.Context, args []string, stdout, stderr io.Writer, hub Hub) error {
	flags := flag.NewFlagSet("assistant owner-utterances correct", flag.ContinueOnError)
	flags.SetOutput(stderr)
	line := flags.String("line", "", "the line's id (owner_utterances.id, the \"line\" of a row)")
	task := flags.String("task", "", "the task the line belongs to")
	notTask := flags.Bool("not-task", false, "the line asks for no work")
	manager := flags.String("manager", assistantwire.AssistantID, "the manager whose queue holds the line")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("assistant owner-utterances correct takes no arguments")
	}
	if *line == "" || (*task == "") == !*notTask {
		return errors.New("usage: assistant owner-utterances correct --line ID (--task TASK | --not-task) [--manager ID]")
	}
	if hub == nil {
		return errors.New("this command cannot reach the hub on this machine")
	}
	verdict := modapi.OwnerUtteranceVerdictTask
	if *notTask {
		verdict = modapi.OwnerUtteranceVerdictNotTask
	}
	body, err := json.Marshal(map[string]string{"line": *line, "verdict": string(verdict), "task": *task})
	if err != nil {
		return err
	}
	status, answer, err := hub(ctx, http.MethodPost, managerPath(correctionsRoute, *manager), body)
	if err != nil {
		return fmt.Errorf("correct the line: %w", err)
	}
	if status != http.StatusOK {
		return hubFailure("correct the line", status, answer)
	}
	var done struct {
		Task  assistantwire.TaskID `json:"task"`
		Title string               `json:"title"`
	}
	if err := json.Unmarshal(answer, &done); err != nil {
		return fmt.Errorf("correct the line: %w", err)
	}
	if *notTask {
		fmt.Fprintf(stdout, "line %s: corrected to not a task; a later triage never sorts it again\n", *line)
		return nil
	}
	fmt.Fprintf(stdout, "line %s: corrected to task %s (%s); a later triage never sorts it again\n", *line, done.Task, done.Title)
	return nil
}

// sleep waits d, or until ctx ends (its error).
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
