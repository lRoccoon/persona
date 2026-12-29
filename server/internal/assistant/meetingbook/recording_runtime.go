package meetingbook

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type WriterMode = extwire.RecordingWriterMode
type WriterSetting = extwire.RecordingWriterSetting
type DrainReceipt = extwire.RecordingDrainReceipt

const (
	WriterLegacy    = extwire.RecordingWriterLegacy
	WriterCandidate = extwire.RecordingWriterCandidate

	// defaultWriterMode is the writer used when the Manager has no explicit selection. Wave C5e makes the bundled
	// candidate the default; an explicit legacy setting remains the same-directory rollback path.
	defaultWriterMode = WriterCandidate

	// WriterSettingKey is the Manager-scoped Postgres setting. Its JSON value is WriterSetting.
	WriterSettingKey = "assistant.recording_writer"
)

var (
	ErrRecordingWriterUnavailable = errors.New("the selected recording writer is unavailable")
	ErrRecordingWriterFrozen      = errors.New("recording writes are frozen for an explicit writer trial")
	ErrRecordingSelectionInvalid  = errors.New("recording writer selection is invalid")
)

// WriterControl supplies process-specific health and drain facts. recordinghost supplies the candidate's, for one
// run at a time; the Assistant supplies the legacy layer adapter. Neither state machine is duplicated here.
type WriterControl interface {
	DrainWriter(context.Context) (DrainReceipt, error)
	StopWriter(context.Context, DrainReceipt) error
	RevokeWriter(context.Context) error
	ActiveCount(context.Context) (int, error)
}

type WriterSettingReader interface {
	Setting(context.Context, string, any) (bool, error)
}

// LoadWriterMode defaults an absent or empty setting to defaultWriterMode. Corrupt values and database errors fail
// closed with an error; the caller must not construct a legacy writer after either.
func LoadWriterMode(ctx context.Context, store WriterSettingReader) (WriterMode, error) {
	setting, err := LoadWriterSetting(ctx, store)
	if err != nil {
		return "", err
	}
	return setting.Mode, nil
}

// LoadWriterSetting reads and validates the complete durable selection, including its directory identity.
func LoadWriterSetting(ctx context.Context, store WriterSettingReader) (WriterSetting, error) {
	setting := WriterSetting{Mode: defaultWriterMode}
	if store == nil {
		return setting, nil
	}
	found, err := store.Setting(ctx, WriterSettingKey, &setting)
	if err != nil {
		return WriterSetting{}, fmt.Errorf("%w: read: %v", ErrRecordingSelectionInvalid, err)
	}
	if !found {
		return WriterSetting{Mode: defaultWriterMode}, nil
	}
	switch setting.Mode {
	case "":
		// An empty value means "no explicit choice", including a partially written or older empty object.
		setting.Mode = defaultWriterMode
		return setting, nil
	case WriterLegacy, WriterCandidate:
		return setting, nil
	default:
		return WriterSetting{}, fmt.Errorf("%w: %q", ErrRecordingSelectionInvalid, setting.Mode)
	}
}

// NewConfiguredRecordingRuntime reads the Manager selection and verifies any persisted directory identity before the
// caller constructs a legacy Layer or starts a candidate. With the module off it never reads the selection. compiled is
// RecordingCompiled in production.
func NewConfiguredRecordingRuntime(ctx context.Context, on, compiled bool, store WriterSettingReader, ports *Ports) (*RecordingRuntime, error) {
	if !on {
		runtime := NewRecordingRuntime(false, WriterLegacy, ports)
		runtime.compiled = compiled
		return runtime, nil
	}
	setting, err := LoadWriterSetting(ctx, store)
	runtime := NewRecordingRuntime(true, setting.Mode, ports)
	runtime.compiled = compiled
	if err != nil {
		runtime.FailSelection(err)
		return runtime, err
	}
	if setting.DirectoryID != "" {
		if err := runtime.VerifyExpectedDirectory(ctx, string(setting.DirectoryID)); err != nil {
			return runtime, err
		}
	}
	return runtime, nil
}

// RecordingRuntime is the only process-wide answer to "is recording present, which writer may run, and is it ready".
// Enter atomically checks readiness/freeze and registers work before any side effect.
type RecordingRuntime struct {
	mu      sync.Mutex
	trialMu sync.Mutex

	on                bool        // the module was on when the manager started
	compiled          bool        // this build has the built-in program
	packaged          atomic.Bool // the official package is installed and on (SetPackaged)
	selected          WriterMode
	selectErr         error
	ports             *Ports
	expectedDirectory string
	directoryID       string
	capture           recordingwire.Capture
	captureFacade     *candidateCaptureFacade
	control           WriterControl
	enhancement       CandidateEnhancementTransport
	roomTools         CandidateRoomToolTransport
	runID             string
	generation        uint64
	ready             bool
	verified          bool
	frozen            bool
	stopped           bool // the writer was told to stop for a switch: only a new manager opens recording again
	inFlight          int
	idle              chan struct{}
}

// NewRecordingRuntime is the runtime of a build with the built-in program.
func NewRecordingRuntime(enabled bool, selected WriterMode, ports *Ports) *RecordingRuntime {
	r := &RecordingRuntime{on: enabled, compiled: true, selected: selected, ports: ports}
	if !enabled {
		r.selected = WriterLegacy
		return r
	}
	if selected != WriterLegacy && selected != WriterCandidate {
		r.selectErr = fmt.Errorf("%w: %q", ErrRecordingSelectionInvalid, selected)
	}
	if selected == WriterCandidate {
		r.captureFacade = newCandidateCaptureFacade(r)
		r.capture = r.captureFacade
	}
	return r
}

// RecordingCompiled reports whether this build has the built-in recording program.
func RecordingCompiled() bool {
	_, compiled := builtinext.LookupProgram("recording")
	return compiled
}

// recordingSupplied is the one rule for whether recording is present: the module is on, and the built-in program or the
// official package supplies it.
func recordingSupplied(on, compiled, packaged bool) bool { return on && (compiled || packaged) }

// Enabled reports whether recording is present now. A build without the built-in program learns it from SetPackaged,
// after the assistant started: ask when it is needed and never keep the answer.
func (r *RecordingRuntime) Enabled() bool {
	return r != nil && recordingSupplied(r.on, r.compiled, r.packaged.Load())
}

// ModuleOn reports whether the module was on when the manager started, whoever supplies it.
func (r *RecordingRuntime) ModuleOn() bool { return r != nil && r.on }

// Compiled reports whether the built-in program could supply recording.
func (r *RecordingRuntime) Compiled() bool { return r != nil && r.compiled }

// SetPackaged tells whether the recording slot holds the complete official package, switched on. Only the extension
// manager, which owns the slot, calls it.
func (r *RecordingRuntime) SetPackaged(packaged bool) {
	if r != nil {
		r.packaged.Store(packaged)
	}
}

func (r *RecordingRuntime) Selected() WriterMode {
	if r == nil {
		return ""
	}
	return r.selected
}

func (r *RecordingRuntime) SelectionError() error {
	if r == nil {
		return ErrRecordingWriterUnavailable
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.selectErr
}

// CandidateMayRun reports whether the candidate program may run in this process.
func (r *RecordingRuntime) CandidateMayRun() bool {
	if !r.Enabled() || r.selected != WriterCandidate {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.selectErr == nil && !r.stopped
}

// RoutesControlled reports that native legacy handlers must not serve recording business routes: either the
// candidate owns them, or startup selection/directory verification failed and every writer stays closed.
func (r *RecordingRuntime) RoutesControlled() bool {
	if !r.Enabled() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.selected == WriterCandidate || r.selectErr != nil
}

// FailSelection closes all writer admission after a startup identity or configuration verification failure.
func (r *RecordingRuntime) FailSelection(err error) {
	if r == nil || err == nil {
		return
	}
	r.mu.Lock()
	r.selectErr = err
	r.ready = false
	r.mu.Unlock()
}

func (r *RecordingRuntime) Ports() *Ports {
	if r == nil {
		return nil
	}
	return r.ports
}

func (r *RecordingRuntime) SetControl(control WriterControl) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.control = control
	r.mu.Unlock()
}

// SetCandidateReady is called only by the generation-bound Manager coordinator after verification. Changing run id
// always revokes readiness first; a stale callback cannot mark the replacement ready.
func (r *RecordingRuntime) SetCandidateReady(runID string, generation uint64, ready bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.selected != WriterCandidate || r.selectErr != nil {
		return
	}
	if runID != r.runID || generation != r.generation || runID == "" {
		// A stale callback cannot rebind the runtime to its own identity. The coordinator installs a new identity
		// separately through BindCandidateRun after observing the new process generation.
		return
	}
	r.verified = ready // a run that ended does not come back with Resume
	r.ready = ready && !r.frozen
}

// BindCandidateRun installs the current verified run identity without opening admission.
func (r *RecordingRuntime) BindCandidateRun(runID string, generation uint64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.runID, r.generation = runID, generation
	r.ready, r.verified = false, false
	r.mu.Unlock()
}

func (r *RecordingRuntime) RunIdentity() (runID string, generation uint64) {
	if r == nil {
		return "", 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runID, r.generation
}

// BindCandidateCapture attaches the bridge built for exactly the current run. A stale bridge is closed and rejected.
func (r *RecordingRuntime) BindCandidateCapture(runID string, generation uint64, bridge CaptureBridgePort) error {
	if r == nil || bridge == nil {
		return errors.New("candidate capture bridge is unavailable")
	}
	r.mu.Lock()
	match := r.selected == WriterCandidate && r.selectErr == nil && r.runID == runID && runID != "" && r.generation == generation
	facade := r.captureFacade
	r.mu.Unlock()
	if !match || facade == nil {
		closeCaptureBridge(bridge)
		return errors.New("candidate capture run identity does not match the current generation")
	}
	facade.swap(bridge)
	return nil
}

// ClearCandidateCapture detaches a matching exited run. A late old exit cannot clear the replacement's bridge.
func (r *RecordingRuntime) ClearCandidateCapture(runID string, generation uint64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	match := r.runID == runID && r.generation == generation
	facade := r.captureFacade
	r.mu.Unlock()
	if match && facade != nil {
		facade.clear()
	}
}

// CloseCandidateCapture closes current and retired bridges at Manager shutdown, including residual feeds.
func (r *RecordingRuntime) CloseCandidateCapture() {
	if r == nil {
		return
	}
	r.mu.Lock()
	facade := r.captureFacade
	r.mu.Unlock()
	if facade != nil {
		facade.closeAll()
	}
}

// RecordingConnectionIDs returns the selected writer's real open phone/Capture connection ids.
func (r *RecordingRuntime) RecordingConnectionIDs(ctx context.Context) (map[string]bool, error) {
	if r == nil {
		return nil, errors.New("recording runtime is unavailable")
	}
	r.mu.Lock()
	control := r.control
	r.mu.Unlock()
	connections, ok := control.(interface {
		ConnectionIDs(context.Context) (map[string]bool, error)
	})
	if !ok {
		return nil, errors.New("active recording connection state is unavailable")
	}
	return connections.ConnectionIDs(ctx)
}

func (r *RecordingRuntime) Ready() bool {
	if !r.Enabled() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.selectErr == nil && !r.frozen && r.ready
}

// Enter admits one production write/stream and names the run it is admitted to ("" and 0 for the legacy writer). Every
// check, the count and the run are one critical section with Freeze and BindCandidateRun: nothing is admitted after a
// freeze, and a caller that uses the returned run cannot reach the one after it. release is idempotent.
func (r *RecordingRuntime) Enter(ctx context.Context) (runID string, generation uint64, release func(), err error) {
	if !r.Enabled() {
		return "", 0, nil, ErrRecordingWriterUnavailable
	}
	if err := ctx.Err(); err != nil {
		return "", 0, nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.selectErr != nil:
		return "", 0, nil, ErrRecordingWriterUnavailable
	case r.frozen:
		return "", 0, nil, ErrRecordingWriterFrozen
	case !r.ready:
		return "", 0, nil, ErrRecordingWriterUnavailable
	}
	r.inFlight++
	if r.inFlight == 1 {
		r.idle = make(chan struct{})
	}
	return r.runID, r.generation, sync.OnceFunc(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.inFlight--
		if r.inFlight == 0 {
			close(r.idle)
			r.idle = nil
		}
	}), nil
}

func (r *RecordingRuntime) Freeze(ctx context.Context) error {
	if !r.Enabled() {
		return ErrRecordingWriterUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	r.frozen, r.ready = true, false
	r.mu.Unlock()
	return nil
}

// Resume reopens the same verified writer after a canceled drain. It never constructs a replacement writer, and does
// nothing once the writer was told to stop.
func (r *RecordingRuntime) Resume() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return
	}
	r.frozen = false
	r.ready = r.verified && (r.selected == WriterLegacy || r.selected == WriterCandidate && r.runID != "")
}

func (r *RecordingRuntime) waitHost(ctx context.Context) error {
	r.mu.Lock()
	if r.inFlight == 0 {
		r.mu.Unlock()
		return nil
	}
	idle := r.idle
	r.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Drain waits for request-scoped host work and asks the selected writer for its authoritative process/task receipt.
func (r *RecordingRuntime) Drain(ctx context.Context) (DrainReceipt, error) {
	if r == nil {
		return DrainReceipt{}, ErrRecordingWriterUnavailable
	}
	r.mu.Lock()
	control, mode, runID, generation, directory := r.control, r.selected, r.runID, r.generation, ""
	r.mu.Unlock()
	if err := r.waitHost(ctx); err != nil {
		return DrainReceipt{}, err
	}
	if control == nil {
		return DrainReceipt{}, fmt.Errorf("%w: no drain control", ErrRecordingWriterUnavailable)
	}
	receipt, err := control.DrainWriter(ctx)
	if err != nil {
		return receipt, err
	}
	if receipt.Mode == "" {
		receipt.Mode = mode
	}
	if receipt.RunID == "" {
		receipt.RunID = extwire.RecordingRunID(runID)
	}
	if receipt.Generation == 0 {
		receipt.Generation = generation
	}
	if receipt.DirectoryID == "" {
		receipt.DirectoryID = extwire.RecordingDirectoryID(directory)
	}
	r.mu.Lock()
	receipt.InFlight = r.inFlight
	r.mu.Unlock()
	receipt.DrainedAt = time.Now().UTC()
	return receipt, nil
}

// Stop stops the drained writer. There is no way back in this process, whether or not it succeeds.
func (r *RecordingRuntime) Stop(ctx context.Context, receipt DrainReceipt) error {
	r.mu.Lock()
	control := r.control
	r.stopped, r.frozen, r.ready = true, true, false
	r.mu.Unlock()
	if control == nil {
		return fmt.Errorf("%w: no stop control", ErrRecordingWriterUnavailable)
	}
	return control.StopWriter(ctx, receipt)
}

func (r *RecordingRuntime) Revoke(ctx context.Context) error {
	r.mu.Lock()
	control := r.control
	r.mu.Unlock()
	if control == nil {
		return nil
	}
	return control.RevokeWriter(ctx)
}

func (r *RecordingRuntime) Capture() recordingwire.Capture {
	if !r.Enabled() {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.capture
}

func (r *RecordingRuntime) SetCapture(capture recordingwire.Capture) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.capture = capture
	r.mu.Unlock()
}
