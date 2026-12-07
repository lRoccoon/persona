package progress

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/triage"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// The two model uses a run makes: its conversation, under the main chat, and its reading sub-tasks, a mid-tier model
// under Information processing.
const (
	Purpose     = assistantwire.PurposeOwnerWordsProgress
	ReadPurpose = assistantwire.PurposeOwnerWordsProgressRead
)

// The budget of one run (approved on #22923): the tasks it reads, the transcript it reads a task and a run, the reads
// at once, and how long a run may stay quiet before its lease lapses and it ends.
const (
	tasksMost    = 12
	taskBytes    = 48 << 10
	runBytes     = 400 << 10
	readsAtOnce  = 4
	quietMost    = 30 * time.Minute
	leaseName    = "owner-words-progress"
	renewEvery   = 5 * time.Minute
	tick         = time.Minute
	storeTimeout = 30 * time.Second
	// linesSince is how far back a task's lines are listed; linesPerTask how many of its newest.
	linesSince   = 7 * 24 * time.Hour
	linesPerTask = 20
	// tasksRead is how many open tasks a listing reads; sessionsPerTask how many of a task's sessions a read reads.
	tasksRead       = 300
	sessionsPerTask = 4
	// firstFloor: with no cursor for a session, it counts as moved when it changed within this long.
	firstFloor = 24 * time.Hour
	// noteMost is the longest note a run leaves for the next, in characters.
	noteMost = 2000
	// startWait is the longest a tool call waits for its run's conversation to have started.
	startWait = 30 * time.Second
)

// Host is what the progress needs of the manager: the triage's host (platform.Base, the purpose models, the Task
// Kernel's create path and gate), and the few things only the assistant does: its main chat, starting and archiving a
// run's conversation, its live card there, closing a task, the tasks' to-do views, and the module's stored setting.
type Host interface {
	triage.Host
	// MainConversation is the main chat: its computer and id; "" for none.
	MainConversation(ctx context.Context) (machine, conversation string)
	// StartConversation starts a run's conversation, the assistant's own on its computer under Purpose, folded away like
	// a background one: text is its first message, marked with source as Persona's (never the owner's), and title its
	// name.
	StartConversation(ctx context.Context, text string, source *proto.MessageSource, title string) (machine, conversation string, err error)
	// ArchiveConversation archives a run's conversation when the run ends; it says whether that changed anything.
	ArchiveConversation(ctx context.Context, machine, conversation string) (bool, error)
	// ShowCard puts v into conversation's feed as the live card id, made on machine, pinned to the conversation's top:
	// it takes the pin from the conversation's card before it. DrawCard redraws card id of conversation as v.
	ShowCard(ctx context.Context, machine, conversation, id string, v wire.View) error
	DrawCard(ctx context.Context, conversation, id string, v wire.View) error
	// CloseTask closes a task through the Task Kernel's path (the owner says it is none).
	CloseTask(ctx context.Context, id string) error
	// TaskViews are the to-do views of the tasks ids as the To-dos list has them now, by id (none for a task that is
	// gone): the card places its task rows by them (#23246).
	TaskViews(ctx context.Context, ids map[string]bool) (map[string]assistantwire.TodoSummary, error)
	// AwaySetting is the module's stored setting the away threshold is read from, JSON; nil when never set.
	AwaySetting(ctx context.Context) []byte
}

// Store is what a run reads and writes of the manager's database (db/owner_words_progress.go, db/task_workspace_words.go,
// the background leases) besides its state note (platform.Store's settings).
type Store interface {
	ProgressTasks(ctx context.Context, limit int) ([]db.ProgressTask, error)
	ProgressLines(ctx context.Context, tasks []string, since time.Time, perTask int) ([]db.ProgressLine, error)
	UnsureOwnerUtterances(ctx context.Context, since time.Time, limit int) ([]db.OwnerUtteranceRow, error)
	SuggestedOwnerUtterances(ctx context.Context, since time.Time, limit int) ([]db.OwnerUtteranceRow, error)
	WriteProgress(ctx context.Context, w db.ProgressWrite) error
	CorrectOwnerUtterance(ctx context.Context, c db.OwnerUtteranceCorrection) error
	SeeTaskWordsTask(ctx context.Context, task string, at time.Time) error
	TaskOwnerUtterances(ctx context.Context, task string) ([]db.OwnerUtteranceRow, error)
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
	AcquireManagerBackgroundLease(ctx context.Context, name, holder string, ttl time.Duration) (*db.ManagerBackgroundLease, error)
	RenewManagerBackgroundLease(ctx context.Context, l *db.ManagerBackgroundLease, ttl time.Duration) error
	ReleaseManagerBackgroundLease(ctx context.Context, l *db.ManagerBackgroundLease) error
}

var _ Store = (*db.DB)(nil)

// errNoStore: this manager has no database.
var errNoStore = errors.New("no database on this hub")

// Progress is the progress conversation of one manager. It holds the run under way in this process (none between
// runs) and the owner's presence as last told; what lasts is in the database and the state note.
type Progress struct {
	host    Host
	triage  *triage.Triage
	holder  string
	running atomic.Bool
	kicks   chan kick
	reads   chan struct{}

	mu        sync.Mutex
	away      func(stored json.RawMessage) time.Duration
	run       *run
	presence  presence
	writeNote sync.Mutex // one read-modify-write of the state note at a time
	drawing   sync.Mutex // one drawing of the card at a time
}

// kick asks the loop for a run: one the owner asked for, or their return after away. A kick with a barrier asks for no
// run: the loop closes it once every kick before it is handled.
type kick struct {
	asked   bool
	away    time.Duration
	barrier chan struct{}
}

// presence is what the progress knows of the owner's presence: whether an app is online, and when they were last
// present (zero: not known since this process started; the state note keeps it across restarts).
type presence struct {
	online bool
	seen   time.Time
	loaded bool
	saved  time.Time
}

// New is the progress of host's manager, which runs t's rounds before each run.
func New(host Host, t *triage.Triage) *Progress {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return &Progress{host: host, triage: t, holder: "owner-words-progress-" + hex.EncodeToString(b),
		kicks: make(chan kick, 1), reads: make(chan struct{}, readsAtOnce)}
}

var _ modapi.OwnerWordsProgressPort = (*Progress)(nil)

// store is the manager's database as the progress reads it; nil without one.
func (p *Progress) store() Store {
	st, _ := p.host.Store().(Store)
	return st
}

// Run is the progress's loop until ctx ends: it starts the runs the presence signal and Start ask for, one at a time,
// ends a run that stayed quiet longer than quietMost, and between runs keeps the card current (refresh).
func (p *Progress) Run(ctx context.Context, away func(stored json.RawMessage) time.Duration) error {
	if !p.running.CompareAndSwap(false, true) {
		return modapi.ErrOwnerWordsProgressRunning
	}
	defer p.running.Store(false)
	p.mu.Lock()
	p.away = away
	p.mu.Unlock()
	tk := time.NewTicker(tick)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			p.end(context.WithoutCancel(ctx), "stopped")
			return nil
		case k := <-p.kicks:
			if k.barrier != nil {
				close(k.barrier)
				continue
			}
			p.begin(ctx, k)
		case <-tk.C:
			p.lapse(ctx)
			p.refresh(ctx)
		}
	}
}

// Start asks for a run now. While one runs it answers that one; with no loop running, the progress is unavailable.
func (p *Progress) Start(ctx context.Context) (modapi.OwnerWordsProgressStart, error) {
	if !p.running.Load() {
		return modapi.OwnerWordsProgressStart{}, modapi.ErrOwnerWordsProgressUnavailable
	}
	if p.store() == nil {
		return modapi.OwnerWordsProgressStart{}, errNoStore
	}
	p.mu.Lock()
	r := p.run
	p.mu.Unlock()
	if r != nil {
		tasks, waiting := r.counts()
		return modapi.OwnerWordsProgressStart{Tasks: tasks, Waiting: waiting}, nil
	}
	select {
	case p.kicks <- kick{asked: true}:
	default: // one is asked for already
	}
	return modapi.OwnerWordsProgressStart{Started: true}, nil
}

// Presence takes the owner's presence: an app came online, they spoke, or the last app went offline. Coming back after
// longer away than the module's setting asks for a run.
func (p *Progress) Presence(at time.Time, kind modapi.OwnerPresence) {
	if !p.running.Load() {
		return
	}
	st := p.store()
	if st == nil {
		return
	}
	p.mu.Lock()
	if !p.presence.loaded {
		p.mu.Unlock()
		note := p.loadState(p.host.RunCtx())
		p.mu.Lock()
		if !p.presence.loaded {
			p.presence = presence{seen: note.Seen, loaded: true, saved: note.Seen}
		}
	}
	pr := &p.presence
	prev, wasOnline := pr.seen, pr.online
	switch kind {
	case modapi.OwnerPresenceOnline:
		pr.online = true
	case modapi.OwnerPresenceOffline:
		pr.online = false
	case modapi.OwnerPresenceSpoke:
	default:
		p.mu.Unlock()
		return
	}
	pr.seen = at
	save := kind == modapi.OwnerPresenceOffline || at.Sub(pr.saved) >= renewEvery
	if save {
		pr.saved = at
	}
	awayFor := p.away
	p.mu.Unlock()
	if save {
		p.updateState(p.host.RunCtx(), func(s *state) { s.Seen = at })
	}
	if kind == modapi.OwnerPresenceOffline || wasOnline || prev.IsZero() || awayFor == nil {
		return // present all along, or never seen: no return to tell
	}
	threshold := awayFor(json.RawMessage(p.host.AwaySetting(p.host.RunCtx())))
	if threshold <= 0 || at.Sub(prev) < threshold {
		return
	}
	select {
	case p.kicks <- kick{away: at.Sub(prev)}:
	default:
	}
}

// withTimeout runs one database step within storeTimeout.
func withTimeout[T any](ctx context.Context, step func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	return step(ctx)
}
