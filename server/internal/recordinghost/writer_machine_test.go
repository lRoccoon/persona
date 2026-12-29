package recordinghost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// writerSettings is the manager's saved writer choice, with the ways a write of it can fail.
type writerSettings struct {
	mu       sync.Mutex
	row      []byte
	revision int64
	fails    error // the write itself fails
	taken    bool  // somebody else saved a choice first
}

func (s *writerSettings) Setting(_ context.Context, _ string, out any) (bool, error) {
	_, found, err := s.SettingWithRevision(context.Background(), "", out)
	return found, err
}

func (s *writerSettings) SettingWithRevision(_ context.Context, _ string, out any) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.row == nil {
		return 0, false, nil
	}
	return s.revision, true, json.Unmarshal(s.row, out)
}

func (s *writerSettings) CompareSettingRevision(_ context.Context, _ string, expected int64, value any) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fails != nil {
		return 0, false, s.fails
	}
	if s.taken || expected != s.revision {
		return s.revision, false, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return 0, false, err
	}
	s.row, s.revision = raw, s.revision+1
	return s.revision, true, nil
}

func (s *writerSettings) mode(t interface{ Fatal(...any) }) meetingbook.WriterMode {
	mode, err := meetingbook.LoadWriterMode(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	return mode
}

func switchRequest(target meetingbook.WriterMode) extwire.ExtensionDrainRequest {
	return extwire.ExtensionDrainRequest{RecordingWriter: string(target), ExtensionIDs: []wireids.ExtensionID{moduleID}}
}

const uploadRoute = "PUT /api/v1/recordings/11111111-1111-4111-8111-111111111111/title"

// heldRequest is a request that stays in its writer until it is let go.
type heldRequest struct {
	letGo chan struct{}
	done  chan int
}

// writerMachine drives the real Service and RecordingRuntime through what an owner, a crash and a supervisor can do, in
// any order. The program and the assistant's own writer are accounts only: who was let to write, and when.
type writerMachine struct {
	host     *fakeHost
	settings *writerSettings
	ports    *meetingbook.Ports
	packages map[string]*extension.Extension
	dir      string
	svc      *Service

	// what the owner chose, and what is installed
	moduleOn, enabled bool
	trusted           bool
	// this manager
	selected meetingbook.WriterMode
	stopped  bool // told to stop for a switch
	spec     host.Spec
	runID    string // the program's current run, "" when none
	token    string
	open     bool // that run was activated
	oldRuns  []string
	held     []heldRequest
}

func (m *writerMachine) start(t *rapid.T) {
	writer, err := meetingbook.NewConfiguredRecordingRuntime(context.Background(), m.moduleOn, true, m.settings, m.ports)
	if err != nil {
		t.Fatal(err)
	}
	m.svc = New(moduleID, m.dir, WithInstances(m.host), WithWriter(writer), WithSwitch("m1", m.settings, func() {}))
	m.host.program = &fakeProgram{socket: m.host.program.socket}
	m.host.stopped = m.svc.RevokeRun
	m.selected, m.stopped, m.oldRuns = m.settings.mode(t), false, nil
	m.apply(t)
}

// apply is what the manager does for the recording extension whenever its installation or switch changes.
func (m *writerMachine) apply(t *rapid.T) {
	m.host.program.down()
	m.svc.RevokeRun(moduleID, 0)
	m.svc.PackageChanged(moduleID)
	m.open, m.runID, m.token = false, "", ""
	withheld := m.svc.Withheld(moduleID) != nil
	if want := !m.moduleOn || m.selected != meetingbook.WriterCandidate || m.stopped; withheld != want {
		t.Fatalf("withheld %v, want %v", withheld, want)
	}
	if m.enabled && !withheld {
		m.spec = host.Spec{}
		m.svc.BindRun(moduleID, &m.spec)
		m.run()
	}
}

func (m *writerMachine) run() {
	env := m.spec.StartEnv()
	m.host.program.up()
	m.runID, m.token, m.open = tokenFromEnv(env, c5dRunEnv), tokenFromEnv(env, captureTokenEnv), false
	m.oldRuns = append(m.oldRuns, m.runID)
}

func (m *writerMachine) Restart(t *rapid.T) {
	for len(m.held) > 0 {
		m.LetGo(t)
	}
	m.host.program.down()
	m.svc.Close()
	m.moduleOn = rapid.IntRange(0, 4).Draw(t, "module") > 0
	m.start(t)
}

func (m *writerMachine) SwitchExtension(t *rapid.T) {
	m.enabled = !m.enabled
	m.setPackage(m.host.pkg.Record.Source)
	m.apply(t)
}

func (m *writerMachine) ReplacePackage(t *rapid.T) {
	source := rapid.SampledFrom([]string{extension.SourceBuiltin, extension.SourceInstalled, extension.SourceDev}).Draw(t, "source")
	m.host.signed = rapid.Bool().Draw(t, "signed")
	m.setPackage(source)
	m.apply(t)
}

func (m *writerMachine) setPackage(source string) {
	p := *m.packages[source]
	p.Record.Enabled = m.enabled
	m.host.mu.Lock()
	m.host.pkg = &p
	m.host.mu.Unlock()
	m.trusted = source == extension.SourceBuiltin || source == extension.SourceInstalled && m.host.signed
}

// Activate answers a run that came up. The answer to an earlier run may come late.
func (m *writerMachine) Activate(t *rapid.T) {
	if len(m.oldRuns) == 0 {
		t.Skip("nothing ran")
	}
	runID := rapid.OneOf(rapid.Just(m.oldRuns[len(m.oldRuns)-1]), rapid.SampledFrom(m.oldRuns)).Draw(t, "run")
	m.svc.activate(moduleID, runID)
	m.open = m.open || runID == m.runID && m.runID != "" && m.trusted && !m.stopped
}

func (m *writerMachine) Crash(t *rapid.T) {
	if m.runID == "" {
		t.Skip("nothing runs")
	}
	m.host.program.down()
	m.run() // its supervisor
}

func (m *writerMachine) Record(t *rapid.T) {
	active := rapid.IntRange(0, 1).Draw(t, "active") // not under the lock: a draw may end the run
	m.host.program.mu.Lock()
	m.host.program.active = active
	m.host.program.mu.Unlock()
}

// Hold sends a request that stays in the program.
func (m *writerMachine) Hold(t *rapid.T) {
	if !m.open {
		t.Skip("no writer takes it")
	}
	h, entered := heldRequest{letGo: make(chan struct{}), done: make(chan int, 1)}, make(chan struct{})
	svc := m.svc
	go func() {
		h.done <- request(svc, moduleID, uploadRoute, func(*http.Request) { close(entered); <-h.letGo }).Code
	}()
	select {
	case <-entered:
		m.held = append(m.held, h)
	case code := <-h.done:
		t.Fatalf("an open writer answered %d", code)
	}
}

func (m *writerMachine) LetGo(t *rapid.T) {
	if len(m.held) == 0 {
		t.Skip("nothing is held")
	}
	close(m.held[0].letGo)
	<-m.held[0].done
	m.held = m.held[1:]
}

func (m *writerMachine) Switch(t *rapid.T) {
	target := rapid.SampledFrom([]meetingbook.WriterMode{meetingbook.WriterLegacy, meetingbook.WriterCandidate}).Draw(t, "target")
	fault := rapid.SampledFrom([]string{"", "", "write", "taken", "drain", "crash"}).Draw(t, "fault")
	m.settings.mu.Lock()
	m.settings.fails, m.settings.taken = nil, fault == "taken"
	if fault == "write" {
		m.settings.fails = errors.New("the database is away")
	}
	m.settings.mu.Unlock()
	m.host.program.unsettled = fault == "drain"
	saved := m.settings.mode(t)
	m.host.program.mu.Lock()
	active := m.host.program.active
	m.host.program.mu.Unlock()

	// Nothing running, nothing recording: only then is the writer told to stop, and from there is no way back.
	stops := m.open && !m.stopped && target != m.selected && len(m.held) == 0 && active == 0 && fault != "drain"
	if fault == "crash" { // its supervisor starts it again before it can be stopped
		m.host.beforeStop = func() { m.host.program.down(); m.run() }
	}

	report, handled, err := m.svc.Drain(t.Context(), "m1", switchRequest(target))
	m.host.program.unsettled, m.host.beforeStop = false, nil
	if !handled || err != nil {
		t.Fatalf("handled %v, %v", handled, err)
	}
	if stops {
		m.stopped, m.open, m.runID, m.token = true, false, "", ""
	}
	want := stops && fault == ""
	if got := report.RecordingTrial != nil; got != want {
		t.Fatalf("switched %v, want %v: %+v", got, want, report)
	}
	if want {
		saved = target
	}
	if got := m.settings.mode(t); got != saved {
		t.Fatalf("saved %q, want %q", got, saved)
	}
}

// Check asks both ways in after every step.
func (m *writerMachine) Check(t *rapid.T) {
	writes := m.host.program.writes()
	if writes && (!m.moduleOn || !m.enabled || !m.trusted || m.selected != meetingbook.WriterCandidate || m.stopped) {
		t.Fatalf("the program writes: %+v", m)
	}
	if m.svc.deps.Writer.Ready() != m.open {
		t.Fatalf("ready %v, want %v", !m.open, m.open)
	}
	ask := func(id string) (reached bool, token string) {
		w := request(m.svc, id, uploadRoute, func(r *http.Request) {
			reached = true
			token, _ = host.ProxyCredential(r.Context())
		})
		if reached == (w.Code == http.StatusServiceUnavailable) {
			t.Fatalf("reached %v and answered %d", reached, w.Code)
		}
		return reached, token
	}
	if reached, token := ask(moduleID); reached != m.open || token != m.token && reached {
		t.Fatalf("the program was reached %v with token %q, want %v with %q", reached, token, m.open, m.token)
	}
	assistant, _ := ask("")
	if want := !m.moduleOn || m.selected != meetingbook.WriterCandidate; assistant != want {
		t.Fatalf("the assistant's own writer was reached %v, want %v", assistant, want)
	}
	if assistant && writes {
		t.Fatal("two writers")
	}
}

// At any moment at most one writer may write recordings, whatever happens to the program, the package, the owner's
// switches, a writer switch and the manager.
func TestAtMostOneRecordingWriter(t *testing.T) {
	packages := map[string]*extension.Extension{}
	for _, source := range []string{extension.SourceBuiltin, extension.SourceInstalled, extension.SourceDev} {
		packages[source] = recordingPackage(t, source)
	}
	socket, ports, dir := programSocket(t), recordingPorts(t), t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		m := &writerMachine{host: &fakeHost{program: &fakeProgram{socket: socket}}, settings: &writerSettings{}, ports: ports,
			packages: packages, dir: dir, moduleOn: true, enabled: true}
		m.setPackage(extension.SourceBuiltin)
		m.start(rt)
		defer func() {
			for _, h := range m.held {
				close(h.letGo)
				<-h.done
			}
			m.host.program.down()
			m.svc.Close()
		}()
		rt.Repeat(rapid.StateMachineActions(m))
	})
}

// openCandidate is recording as an owner who never chose a writer has it, running.
func openCandidate(t *testing.T, settings *writerSettings, restart func()) (*Service, *fakeHost) {
	t.Helper()
	writer, err := meetingbook.NewConfiguredRecordingRuntime(t.Context(), true, true, settings, recordingPorts(t))
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeHost{program: &fakeProgram{socket: programSocket(t)}, pkg: recordingPackage(t, extension.SourceBuiltin)}
	svc := New(moduleID, t.TempDir(), WithInstances(h), WithWriter(writer), WithSwitch("m1", settings, restart))
	h.stopped = svc.RevokeRun
	runID, _ := startRun(t, svc, h)
	if svc.activate(moduleID, runID); !writer.Ready() {
		t.Fatal("recording did not open")
	}
	return svc, h
}

// Once the writer was told to stop, this manager opens recording no more, whatever fails after it.
func TestRecordingStaysClosedAfterTheWriterStopped(t *testing.T) {
	restarted := make(chan struct{}, 1)
	for name, tc := range map[string]struct {
		settings *writerSettings
		switched bool
	}{
		"the choice cannot be saved":     {settings: &writerSettings{fails: errors.New("the database is away")}},
		"another choice was saved first": {settings: &writerSettings{taken: true}},
		"the restart does not come":      {settings: &writerSettings{}, switched: true}, // the supervisor is asked and nothing happens
	} {
		t.Run(name, func(t *testing.T) {
			svc, h := openCandidate(t, tc.settings, func() { restarted <- struct{}{} })
			report, _, err := svc.Drain(t.Context(), "m1", switchRequest(meetingbook.WriterLegacy))
			if err != nil || (report.RecordingTrial != nil) != tc.switched {
				t.Fatalf("switched %v, %v: %+v", report.RecordingTrial != nil, err, report)
			}
			if tc.switched {
				<-restarted
			}
			tc.settings.fails, tc.settings.taken = nil, false
			for _, retry := range []func(){
				func() {},
				svc.deps.Writer.Resume,
				func() { _, _, _ = svc.Drain(t.Context(), "m1", switchRequest(meetingbook.WriterLegacy)) },
				func() { _, _, _ = svc.Drain(t.Context(), "m1", switchRequest(meetingbook.WriterCandidate)) },
			} {
				retry()
				w := request(svc, moduleID, uploadRoute, func(*http.Request) { t.Error("the stopped writer took a request") })
				if w.Code != http.StatusServiceUnavailable || svc.Withheld(moduleID) == nil || h.program.Generation() != 0 {
					t.Fatalf("answered %d, withheld %v, generation %d", w.Code, svc.Withheld(moduleID), h.program.Generation())
				}
			}
		})
	}
}

// The program crashes between its drain receipt and the stop, and its supervisor brings it back: the new run is not told
// to write, and is stopped.
func TestAProgramThatComesBackDuringASwitchStaysPaused(t *testing.T) {
	settings := &writerSettings{}
	svc, h := openCandidate(t, settings, func() { t.Error("a restart was asked for") })
	h.beforeStop = func() {
		h.program.down()
		h.comeUp(t)
	}
	report, _, err := svc.Drain(t.Context(), "m1", switchRequest(meetingbook.WriterLegacy))
	if err != nil || report.RecordingTrial != nil || settings.mode(t) != meetingbook.WriterCandidate {
		t.Fatalf("%v: %+v, saved %q", err, report, settings.mode(t))
	}
	if h.program.Generation() != 0 {
		t.Error("the new run was left running")
	}
	next, _ := h.comeUp(t) // once more, too late for that stop
	if svc.activate(moduleID, next); h.program.writes() || svc.deps.Writer.Ready() {
		t.Fatalf("the new run writes %v, ready %v", h.program.writes(), svc.deps.Writer.Ready())
	}
}

// interruptedControl lets something happen once the writer gave its drain receipt.
type interruptedControl struct {
	*candidateRun
	then func()
}

func (c interruptedControl) DrainWriter(ctx context.Context) (meetingbook.DrainReceipt, error) {
	receipt, err := c.candidateRun.DrainWriter(ctx)
	c.then()
	return receipt, err
}

// The program crashes after its drain receipt, and the run after it is activated before the writer is told to stop: that
// run is stopped too.
func TestARunActivatedDuringASwitchIsStopped(t *testing.T) {
	settings := &writerSettings{}
	svc, h := openCandidate(t, settings, func() { t.Error("a restart was asked for") })
	runID, generation := svc.deps.Writer.RunIdentity()
	svc.deps.Writer.SetControl(interruptedControl{&candidateRun{s: svc, id: moduleID, program: h.program, runID: runID, generation: generation}, func() {
		h.program.down()
		next, _ := h.comeUp(t)
		svc.activate(moduleID, next)
	}})
	report, _, err := svc.Drain(t.Context(), "m1", switchRequest(meetingbook.WriterLegacy))
	if err != nil || report.RecordingTrial != nil || settings.mode(t) != meetingbook.WriterCandidate {
		t.Fatalf("%v: %+v, saved %q", err, report, settings.mode(t))
	}
	if h.program.writes() || svc.deps.Writer.Ready() || svc.Withheld(moduleID) == nil {
		t.Fatalf("the program writes %v, ready %v, withheld %v", h.program.writes(), svc.deps.Writer.Ready(), svc.Withheld(moduleID))
	}
}

// A switch is refused while a request is in the writer, and nothing is stopped for it.
func TestASwitchIsRefusedWhileARequestIsInTheWriter(t *testing.T) {
	settings := &writerSettings{}
	svc, h := openCandidate(t, settings, func() { t.Error("a restart was asked for") })
	w := request(svc, moduleID, uploadRoute, func(*http.Request) {
		report, _, err := svc.Drain(t.Context(), "m1", switchRequest(meetingbook.WriterLegacy))
		if err != nil || report.RecordingTrial != nil || settings.revision != 0 || !h.program.writes() {
			t.Errorf("%v: %+v, %d choices saved, the program writes %v", err, report, settings.revision, h.program.writes())
		}
	})
	if w.Code != http.StatusOK || !svc.deps.Writer.Ready() {
		t.Errorf("answered %d, ready %v", w.Code, svc.deps.Writer.Ready())
	}
}

// Requests and a switch at the same time: a request that was let in finishes in a writer that still runs.
func TestASwitchWaitsForRequestsLetIn(t *testing.T) {
	for range 20 {
		settings := &writerSettings{}
		svc, h := openCandidate(t, settings, func() {})
		var requests sync.WaitGroup
		begin := make(chan struct{})
		for range 8 {
			requests.Go(func() {
				<-begin
				for range 50 {
					request(svc, moduleID, uploadRoute, func(*http.Request) {
						if !h.program.writes() || !h.program.writes() {
							t.Error("a request was in a writer that had stopped")
						}
					})
				}
			})
		}
		close(begin)
		for svc.deps.Writer.CandidateMayRun() { // refused while requests are in it
			if _, _, err := svc.Drain(t.Context(), "m1", switchRequest(meetingbook.WriterLegacy)); err != nil {
				t.Fatal(err)
			}
		}
		requests.Wait()
		if h.program.writes() || svc.deps.Writer.Ready() || settings.mode(t) != meetingbook.WriterLegacy {
			t.Fatalf("writes %v, ready %v, saved %q", h.program.writes(), svc.deps.Writer.Ready(), settings.mode(t))
		}
	}
}

// Two switches at the same time: one stops the writer and saves its choice.
func TestTwoSwitchesAtOnceStopTheWriterOnce(t *testing.T) {
	for range 20 {
		settings := &writerSettings{}
		svc, _ := openCandidate(t, settings, func() {})
		var switches sync.WaitGroup
		switched := make([]bool, 4)
		for i := range switched {
			switches.Go(func() {
				report, _, _ := svc.Drain(t.Context(), "m1", switchRequest(meetingbook.WriterLegacy))
				switched[i] = report.RecordingTrial != nil
			})
		}
		switches.Wait()
		if n := len(slices.DeleteFunc(switched, func(ok bool) bool { return !ok })); n != 1 || settings.revision != 1 {
			t.Fatalf("%d switches succeeded, %d choices saved", n, settings.revision)
		}
	}
}

// A run ends while it is being activated: recording is not left open for it.
func TestAnActivationLosesToTheEndOfItsRun(t *testing.T) {
	for range 50 {
		svc, h := candidateService(t)
		runID, _ := startRun(t, svc, h)
		var both sync.WaitGroup
		both.Go(func() { svc.activate(moduleID, runID) })
		both.Go(h.program.down)
		both.Wait()
		h.program.down() // whoever began to watch it has acted
		if svc.deps.Writer.Ready() {
			t.Fatal("recording is open for a run that has ended")
		}
	}
}

// What the runtime answers for an extension it does not serve, and for a drain that is only a drain.
func TestOtherExtensionsAreLeftToTheManager(t *testing.T) {
	svc := New(moduleID, t.TempDir(), WithInstances(&fakeHost{}), WithSwitch("m1", &writerSettings{}, func() {}))
	if err := svc.Withheld("mail"); err != nil {
		t.Errorf("another extension is withheld: %v", err)
	}
	svc.PackageChanged("mail")
	if _, handled, err := svc.Drain(t.Context(), "", extwire.ExtensionDrainRequest{}); handled || err != nil {
		t.Errorf("an ordinary drain was taken over: %v", err)
	}
	for name, change := range map[string]func(*extwire.ExtensionDrainRequest) string{
		"another manager": func(*extwire.ExtensionDrainRequest) string { return "m2" },
		"no manager":      func(*extwire.ExtensionDrainRequest) string { return "" },
		"another extension": func(r *extwire.ExtensionDrainRequest) string {
			r.ExtensionIDs = []wireids.ExtensionID{"mail"}
			return "m1"
		},
	} {
		req := switchRequest(meetingbook.WriterLegacy)
		manager := change(&req)
		if _, handled, err := svc.Drain(t.Context(), manager, req); !handled || err == nil {
			t.Errorf("%s: handled %v, %v", name, handled, err)
		}
	}
}

// Recording is present on a build without the built-in only while the complete official package supplies it.
func TestPackageChangedSuppliesRecording(t *testing.T) {
	writer, err := meetingbook.NewConfiguredRecordingRuntime(t.Context(), true, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeHost{}
	svc := New(moduleID, t.TempDir(), WithInstances(h), WithWriter(writer))
	whole := recordingPackage(t, extension.SourceInstalled)
	partial := *whole
	partial.Full = whole.Full.Without([]string{"api/recording"})
	for _, tc := range []struct {
		name     string
		pkg      *extension.Extension
		supplies bool
		want     bool
	}{
		{"nothing installed", nil, true, false},
		{"the package, not approved or switched off", whole, false, false},
		{"an incomplete one", &partial, true, false},
		{"the whole one", whole, true, true},
		{"removed again", nil, false, false},
	} {
		h.pkg, h.supplies = tc.pkg, tc.supplies
		svc.PackageChanged(moduleID)
		if writer.Enabled() != tc.want || (svc.Withheld(moduleID) == nil) != tc.want {
			t.Errorf("%s: recording is present %v, withheld %v", tc.name, writer.Enabled(), svc.Withheld(moduleID))
		}
		refused := request(svc, "", uploadRoute, func(*http.Request) {}).Code == http.StatusServiceUnavailable
		if refused != tc.want { // only for as long as its program starts
			t.Errorf("%s: a recording request was refused %v", tc.name, refused)
		}
	}
}

func TestWithheldSaysHowToTurnRecordingOn(t *testing.T) {
	why := func(on bool) error {
		writer := meetingbook.NewRecordingRuntime(on, meetingbook.WriterLegacy, nil)
		return New(moduleID, t.TempDir(), WithWriter(writer)).Withheld(moduleID)
	}
	if off := new(i18n.Message); !errors.As(why(false), &off) || off.Key != "extension-identity.recording_off" {
		t.Errorf("switched off: %v", why(false))
	}
	if !errors.Is(why(true), errNotTheWriter) {
		t.Errorf("not the selected writer: %v", why(true))
	}
}
