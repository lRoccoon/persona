package ownerwords

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/triage"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// The triage's measurement, `assistant owner-utterances triage --since T --until T --dry-run --model-file F`
// (docs/assistant/owner-utterances.md "Triage"): the lines the backfill would keep for the window, sorted as the triage
// sorts them (triage.DryRun), with nothing written. Without --dry-run the command writes nothing itself either: it
// asks the running manager to sort the window (window_command.go), because the triage writes only through it.
//
// The model: a command cannot resolve the manager's own (its keys are sealed for the running manager, and may come
// from a secret provider), so the file names one in PERSONA_LIVE_AI's shape plus its provider. It must be the one the
// triage runs on: the provider and model the triage's category (Sorting, inbox.triage) stores, its launcher's default
// model when it names none. The command prints both and refuses to run when they differ, or when nothing is stored
// (the category then follows the hub's default, which a command cannot read), unless --allow-other-model. The key is
// read from the file's api_key_file and never printed. --concurrency sorts that many batches at once, for a run that
// must finish in less time; each batch then sees only what the database holds (triage.DryRun). --without-opened leaves
// out the tasks the triage opened itself, so a window can be measured again after a real run as if that run had opened
// none (#24292). --without-corrections shows the model none of the owner's corrections, so lines corrected by hand can
// be measured against those corrections without their answers among its examples (#25154).

// The settings the binding check reads, as the manager stores them (assistant/models/models.go modelKeyPrefix and
// models_launchers.go launchersManagedKey): the triage's category's record and the managed launchers.
const (
	triageModelRecordKey = "model_config.inbox.triage"
	managedLaunchersKey  = "launchers.managed"
	launcherPrefix       = "launcher."
	// maxConcurrency is the most batches a dry run sorts at once.
	maxConcurrency = 8
)

// TriageStore is what the triage's dry run reads, read-only: the backfill's stores, the triage's, and the settings.
type TriageStore interface {
	BackfillStore
	triage.DryStore
	Setting(ctx context.Context, key string, out any) (bool, error)
	TriageOpenedTaskIDs(ctx context.Context) ([]string, error)
}

var _ TriageStore = (*db.DB)(nil)

// modelFile is the model a dry run calls: PERSONA_LIVE_AI's shape and the provider it is in the manager's settings.
type modelFile struct {
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	API        string `json:"api"`
	BaseURL    string `json:"base_url"`
	APIKeyFile string `json:"api_key_file"`
	Bearer     bool   `json:"bearer"`
}

func triageCommand(ctx context.Context, args []string, stdout, stderr io.Writer, open Open, hub Hub) error {
	flags := flag.NewFlagSet("assistant owner-utterances triage", flag.ContinueOnError)
	flags.SetOutput(stderr)
	sinceRaw := flags.String("since", "", "the window's start, RFC 3339 (inclusive)")
	untilRaw := flags.String("until", "", "the window's end, RFC 3339 (exclusive)")
	dryRun := flags.Bool("dry-run", false, "open the database read-only, sort with --model-file and write nothing; without it the running manager sorts the window")
	modelPath := flags.String("model-file", "", "the model to call: JSON with provider, model, api, base_url, api_key_file, bearer")
	allowOther := flags.Bool("allow-other-model", false, "run even when the file's provider and model are not the triage's stored ones")
	langRaw := flags.String("lang", string(i18n.ZhHans), "the owner's language, for the reasons and titles (en, zh-Hans, ja)")
	rows := flags.Bool("rows", false, "also print each line's outcome as a JSON line (holds the owner's words, masked)")
	leaveOutOpened := flags.Bool("without-opened", false, "leave out the tasks the triage opened itself, to measure a window again after a real run")
	noCorrections := flags.Bool("without-corrections", false, "show the model none of the owner's corrections, to measure lines corrected by hand")
	concurrency := flags.Int("concurrency", 1, "how many batches of 20 to sort at once (1 to 8); above 1 a batch does not see the tasks earlier batches would open")
	maxNew := flags.Int("max-new", modapi.OwnerUtteranceWindowDefaultNew, "without --dry-run: the most tasks the run opens; it stops before opening one more, leaving the rest pending")
	manager := flags.String("manager", assistantwire.AssistantID, "without --dry-run: the manager whose queue to sort")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("assistant owner-utterances triage takes no arguments")
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for _, name := range []string{"model-file", "allow-other-model", "lang", "concurrency", "without-opened", "without-corrections"} {
		if given[name] && !*dryRun {
			return fmt.Errorf("--%s is for --dry-run only: the running manager sorts with the triage's own model, in the owner's language, one batch after another", name)
		}
	}
	for _, name := range []string{"max-new", "manager"} {
		if given[name] && *dryRun {
			return fmt.Errorf("--%s is for the running manager's triage, not --dry-run", name)
		}
	}
	since, err := time.Parse(time.RFC3339, *sinceRaw)
	if err != nil {
		return fmt.Errorf("--since: %w", err)
	}
	until, err := time.Parse(time.RFC3339, *untilRaw)
	if err != nil {
		return fmt.Errorf("--until: %w", err)
	}
	if !since.Before(until) {
		return errors.New("--until must be after --since")
	}
	if !*dryRun {
		if *maxNew < 1 || *maxNew > modapi.OwnerUtteranceWindowMostNew {
			return fmt.Errorf("--max-new: %d is not 1 to %d", *maxNew, modapi.OwnerUtteranceWindowMostNew)
		}
		return windowCommand(ctx, hub, *manager, since.UTC(), until.UTC(), *maxNew, *rows, stdout)
	}
	if *concurrency < 1 || *concurrency > maxConcurrency {
		return fmt.Errorf("--concurrency: %d is not 1 to %d", *concurrency, maxConcurrency)
	}
	lang := i18n.Lang(*langRaw)
	if !i18n.Valid(lang) {
		return fmt.Errorf("--lang: %q is not en, zh-Hans or ja", *langRaw)
	}
	mf, err := readModelFile(*modelPath)
	if err != nil {
		return err
	}
	opened, closeStore, err := open(ctx, true)
	if err != nil {
		return err
	}
	defer closeStore()
	st, ok := opened.(TriageStore)
	if !ok {
		return errors.New("this database cannot be read for the triage")
	}
	if err := checkTriageModel(ctx, st, mf, *allowOther, stdout); err != nil {
		return err
	}
	key, err := os.ReadFile(mf.APIKeyFile)
	if err != nil {
		return fmt.Errorf("the model file's api_key_file: %w", err)
	}
	client := ai.New(ai.Config{API: mf.API, BaseURL: mf.BaseURL, Model: mf.Model, APIKey: strings.TrimSpace(string(key)), Bearer: mf.Bearer})
	w, err := readWindow(ctx, st, since.UTC(), until.UTC())
	if err != nil {
		return err
	}
	lines := make([]db.OwnerUtteranceRow, len(w.kept))
	for i, k := range w.kept {
		lines[i] = k.row
		lines[i].ID = int64(i + 1) // the window's own numbering: these rows are not stored
	}
	fmt.Fprintf(stdout, "window [%s, %s): %d lines the backfill would keep\n", since.UTC().Format(time.RFC3339),
		until.UTC().Format(time.RFC3339), len(lines))
	if w.truncated {
		fmt.Fprintln(stdout, "warning: the chat search index has more lines in this window than one run reads: narrow it")
	}
	var dry triage.DryStore = st
	if *leaveOutOpened {
		ids, err := st.TriageOpenedTaskIDs(ctx)
		if err != nil {
			return fmt.Errorf("read the tasks the triage opened: %w", err)
		}
		fmt.Fprintf(stdout, "left out: %d tasks the triage opened itself\n", len(ids))
		dry = withoutOpened{DryStore: st, opened: ids}
	}
	if *noCorrections {
		fmt.Fprintln(stdout, "left out: the owner's corrections")
		dry = withoutCorrections{DryStore: dry}
	}
	return triage.DryRun(ctx, dry, client, lang, lines, stdout, *rows, *concurrency)
}

// withoutCorrections is a dry run's store that has none of the owner's corrections (--without-corrections).
type withoutCorrections struct{ triage.DryStore }

// OwnerUtteranceCorrections are none.
func (withoutCorrections) OwnerUtteranceCorrections(context.Context, int) ([]db.OwnerUtteranceRow, error) {
	return nil, nil
}

// withoutOpened is a dry run's store without the tasks the triage opened itself (--without-opened).
type withoutOpened struct {
	triage.DryStore
	opened []string
}

// TriageTasks are the span's tasks but those, still at most limit.
func (s withoutOpened) TriageTasks(ctx context.Context, span db.TriageTaskSpan, limit int) ([]db.TriageTask, error) {
	tasks, err := s.DryStore.TriageTasks(ctx, span, limit+len(s.opened))
	if err != nil {
		return nil, err
	}
	tasks = slices.DeleteFunc(tasks, func(t db.TriageTask) bool { return slices.Contains(s.opened, t.ID) })
	return tasks[:min(len(tasks), limit)], nil
}

// readModelFile reads the dry run's model file.
func readModelFile(path string) (modelFile, error) {
	var mf modelFile
	if path == "" {
		return mf, errors.New("--model-file is required")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return mf, fmt.Errorf("--model-file: %w", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&mf); err != nil {
		return mf, fmt.Errorf("--model-file: %w", err)
	}
	if mf.Provider == "" || mf.Model == "" || mf.BaseURL == "" || mf.APIKeyFile == "" {
		return mf, errors.New("--model-file needs provider, model, base_url and api_key_file")
	}
	return mf, nil
}

// checkTriageModel prints the triage's stored provider and model beside the file's, and refuses a run on another
// model unless allowOther.
func checkTriageModel(ctx context.Context, st TriageStore, mf modelFile, allowOther bool, out io.Writer) error {
	var record struct {
		Binding struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
		} `json:"binding"`
	}
	found, err := st.Setting(ctx, triageModelRecordKey, &record)
	if err != nil {
		return fmt.Errorf("read the triage's model setting: %w", err)
	}
	stored, model := record.Binding.Provider, record.Binding.Model
	if name, ok := strings.CutPrefix(stored, launcherPrefix); ok && model == "" {
		var launchers []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		}
		if _, err := st.Setting(ctx, managedLaunchersKey, &launchers); err != nil {
			return fmt.Errorf("read the providers: %w", err)
		}
		for _, l := range launchers {
			if l.Name == name {
				model = l.Model
			}
		}
	}
	switch {
	case !found || stored == "":
		fmt.Fprintln(out, "triage model: stored none (Sorting follows the hub's default, which a command cannot read)")
	default:
		fmt.Fprintf(out, "triage model: stored %s / %s\n", stored, model)
	}
	fmt.Fprintf(out, "triage model: file   %s / %s\n", mf.Provider, mf.Model)
	if found && stored == mf.Provider && model == mf.Model {
		return nil
	}
	if allowOther {
		fmt.Fprintln(out, "triage model: not the stored one; running anyway (--allow-other-model)")
		return nil
	}
	return errors.New("the model file is not the triage's stored provider and model: fix it, or pass --allow-other-model")
}
