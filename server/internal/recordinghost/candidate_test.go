package recordinghost

import (
	"context"
	"net/http"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
)

// Only a built-in or officially signed local package in its own slot may write recordings, and whether it took a
// built-in over changes nothing.
func TestTrustedSourceProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rec := extension.Record{ID: moduleID,
			Source: rapid.SampledFrom([]string{extension.SourceBuiltin, extension.SourceInstalled, extension.SourceDev,
				extension.SourceHubJSON, "", "other"}).Draw(rt, "source"),
			StorageID:          rapid.SampledFrom([]string{"", moduleID, "other"}).Draw(rt, "storage"),
			BuiltinPredecessor: rapid.Bool().Draw(rt, "tookOver"),
		}
		if rapid.Bool().Draw(rt, "remote") {
			rec.Remote = &extension.Remote{HTTPSocket: "/tmp/remote.sock"}
		}
		signed := rapid.Bool().Draw(rt, "signed")
		want := rec.Remote == nil && rec.StorageID != "other" &&
			(rec.Source == extension.SourceBuiltin || rec.Source == extension.SourceInstalled && signed)
		got := trustedSource(moduleID, rec, func() bool { return signed })
		if got != want {
			rt.Fatalf("%+v signed %v: trusted %v, want %v", rec, signed, got, want)
		}
		rec.BuiltinPredecessor = !rec.BuiltinPredecessor
		if trustedSource(moduleID, rec, func() bool { return signed }) != got {
			rt.Fatalf("taking a built-in over changed the answer for %+v", rec)
		}
	})
}

func candidateService(t *testing.T) (*Service, *fakeHost) {
	t.Helper()
	h := &fakeHost{program: &fakeProgram{socket: programSocket(t)}, pkg: recordingPackage(t, extension.SourceBuiltin)}
	svc := New(moduleID, t.TempDir(), WithInstances(h), WithLogf(t.Logf),
		WithWriter(meetingbook.NewRecordingRuntime(true, meetingbook.WriterCandidate, recordingPorts(t))))
	h.stopped = svc.RevokeRun
	return svc, h
}

// startRun starts the program as the manager does, up to the point where it asks to be activated.
func startRun(t *testing.T, svc *Service, h *fakeHost) (runID, token string) {
	t.Helper()
	h.spec = host.Spec{}
	svc.BindRun(moduleID, &h.spec)
	return h.comeUp(t)
}

// comeUp starts the program once more with what it was started with, as its supervisor does after a crash.
func (h *fakeHost) comeUp(t *testing.T) (runID, token string) {
	t.Helper()
	env := h.spec.StartEnv()
	h.program.up()
	if tokenFromEnv(env, c5dPausedEnv) != "1" {
		t.Fatal("the program was started without being told to wait")
	}
	return tokenFromEnv(env, c5dRunEnv), tokenFromEnv(env, captureTokenEnv)
}

func TestActivationOpensRecordingForItsRunOnly(t *testing.T) {
	svc, h := candidateService(t)
	writer := svc.deps.Writer
	runID, _ := startRun(t, svc, h)
	svc.activate(moduleID, runID)
	if gotRun, gotGeneration := writer.RunIdentity(); !writer.Ready() || gotRun != runID || gotGeneration != 1 || h.changed != 1 {
		t.Fatalf("ready %v for run %q generation %d, told %d times", writer.Ready(), gotRun, gotGeneration, h.changed)
	}
	h.program.down()
	if writer.Ready() || h.changed != 2 {
		t.Fatalf("ready %v after the run ended, told %d times", writer.Ready(), h.changed)
	}
	if writer.Resume(); writer.Ready() {
		t.Fatal("a canceled drain opened recording for a run that has ended")
	}
	next, _ := startRun(t, svc, h)
	if svc.activate(moduleID, runID); writer.Ready() || h.program.writes() {
		t.Fatal("the first run's late activation opened recording for the second")
	}
	if svc.activate(moduleID, next); !writer.Ready() {
		t.Fatal("the second run was not activated")
	}
}

func TestActivationRefusesAPackageThatMayNotWrite(t *testing.T) {
	for name, change := range map[string]func(*fakeHost){
		"no package":           func(h *fakeHost) { h.pkg = nil },
		"a broken one":         func(h *fakeHost) { h.pkg.Problem = "broken" },
		"switched off":         func(h *fakeHost) { h.pkg.Record.Enabled = false },
		"a pending upgrade":    func(h *fakeHost) { h.pkg.PendingBuiltin = h.pkg.Manifest },
		"installed unsigned":   func(h *fakeHost) { h.pkg.Record.Source = extension.SourceInstalled },
		"permissions ungiven":  func(h *fakeHost) { h.pkg.Record.Granted = extension.Permissions{} },
		"a route is missing":   func(h *fakeHost) { h.pkg.Manifest = h.pkg.Manifest.Without([]string{"api/recording"}) },
		"it does not resume":   func(h *fakeHost) { h.program.refuses = true },
		"it has already ended": func(h *fakeHost) { h.program.down() },
	} {
		t.Run(name, func(t *testing.T) {
			svc, h := candidateService(t)
			runID, _ := startRun(t, svc, h)
			change(h)
			if svc.activate(moduleID, runID); svc.deps.Writer.Ready() || h.program.writes() {
				t.Fatal("recording was opened")
			}
		})
	}
	t.Run("installed and signed", func(t *testing.T) {
		svc, h := candidateService(t)
		h.pkg.Record.Source, h.signed = extension.SourceInstalled, true
		runID, _ := startRun(t, svc, h)
		if svc.activate(moduleID, runID); !svc.deps.Writer.Ready() {
			t.Fatal("the official package was not activated")
		}
	})
}

// The run ends after it was checked and before it is watched: there is no run to bind, and recording closes again.
func TestRecordingClosesWhenTheRunEndedBeforeItWasWatched(t *testing.T) {
	svc, h := candidateService(t)
	writer := svc.deps.Writer
	writer.BindCandidateRun("run", 1)
	writer.SetCandidateReady("run", 1, true)
	(&candidateRun{s: svc, id: moduleID, program: new(host.Proc), runID: "run", generation: 1}).closeWithRun()
	if writer.Ready() || h.changed != 1 {
		t.Fatalf("recording open %v with no program behind it, told %d times", writer.Ready(), h.changed)
	}
}

// What the host asks through a run fails once another run took its place.
func TestARunIsNotAskedForTheNextOne(t *testing.T) {
	svc, h := candidateService(t)
	runID, token := startRun(t, svc, h)
	run := &candidateRun{s: svc, id: moduleID, program: h.program, runID: runID, generation: 1, token: token}
	receipt, err := run.DrainWriter(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	h.program.down()
	startRun(t, svc, h)
	if run.StopWriter(t.Context(), receipt) == nil || h.program.Generation() != 2 {
		t.Error("an old run's receipt stopped the next run")
	}
	if _, err := run.DrainWriter(t.Context()); err == nil {
		t.Error("the next run answered for the old one")
	}
	if _, _, _, err := run.RoomToolCall(t.Context(), "r1", "meeting_now", nil); err == nil {
		t.Error("a private call for the old run went on")
	}
}

// The next run already has its token while the writer still names the one before: a request gets neither.
func TestARequestIsNotHandedToTheNextRun(t *testing.T) {
	h := runningHost()
	svc := New(moduleID, t.TempDir(), WithInstances(h), WithWriter(meetingbook.NewRecordingRuntime(true, meetingbook.WriterCandidate, nil)))
	openWriter(svc, h.program)
	h.program.up()
	svc.storeCredential(moduleID, "next", "next-token")
	w := request(svc, moduleID, "GET /api/v1/recordings/r1/live", func(*http.Request) { t.Error("the next run was reached") })
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("answered %d, want 503", w.Code)
	}
}

// Which requests recording may refuse, and which it must leave alone.
func TestWhoMayServeARecordingRequest(t *testing.T) {
	off := meetingbook.NewRecordingRuntime(false, meetingbook.WriterCandidate, nil)
	legacy := meetingbook.NewRecordingRuntime(true, meetingbook.WriterLegacy, nil)
	byDefault := func() *meetingbook.RecordingRuntime { // nobody ever chose a writer
		runtime, err := meetingbook.NewConfiguredRecordingRuntime(context.Background(), true, true, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return runtime
	}
	const upload, title, other = "PUT /api/v1/recordings/r1", "PUT /api/v1/recordings/r1/title", "GET /api/v1/mail/inbox"
	for _, tc := range []struct {
		name    string
		writer  *meetingbook.RecordingRuntime
		open    bool
		id      string
		route   string
		refused bool
	}{
		{"the default writer, open", byDefault(), true, moduleID, title, false},
		{"the default writer, starting", byDefault(), false, moduleID, title, true},
		{"starting, no extension serves it", byDefault(), false, "", upload, true},
		{"starting, another extension claims it", byDefault(), false, "mail", upload, true},
		{"starting, another extension's own route", byDefault(), false, "mail", other, false},
		{"starting, a route nobody serves", byDefault(), false, "", other, false},
		{"rolled back, the recording extension", legacy, false, moduleID, title, true},
		{"rolled back, the assistant's own route", legacy, false, "", upload, false},
		{"rolled back, another extension", legacy, false, "mail", other, false},
		{"switched off, the recording extension", off, false, moduleID, title, true},
		{"switched off, the assistant's own route", off, false, "", upload, false},
		{"switched off, another extension", off, false, "mail", other, false},
		{"no recording at all, another extension", nil, false, "mail", other, false},
		{"no recording at all, the recording extension", nil, false, moduleID, title, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := runningHost()
			svc := New(moduleID, t.TempDir(), WithInstances(h), WithWriter(tc.writer))
			var token string
			if tc.open {
				token = openWriter(svc, h.program)
			}
			reached, sent := false, ""
			w := request(svc, tc.id, tc.route, func(r *http.Request) {
				reached = true
				sent, _ = host.ProxyCredential(r.Context())
			})
			if reached == tc.refused || tc.refused != (w.Code == http.StatusServiceUnavailable) || sent != token {
				t.Errorf("reached %v with token %q, answered %d; want refused %v and token %q", reached, sent, w.Code, tc.refused, token)
			}
		})
	}
}
