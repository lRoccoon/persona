package meetingbook

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/kb"
)

type runtimeFakeControl struct {
	receipt DrainReceipt
	active  int
	stops   int
}

func (c *runtimeFakeControl) DrainWriter(context.Context) (DrainReceipt, error) {
	return c.receipt, nil
}
func (c *runtimeFakeControl) StopWriter(context.Context, DrainReceipt) error {
	c.stops++
	return nil
}
func (c *runtimeFakeControl) RevokeWriter(context.Context) error { return nil }
func (c *runtimeFakeControl) ActiveCount(context.Context) (int, error) {
	return c.active, nil
}

type runtimeSettingStore struct {
	setting  WriterSetting
	revision int64
	found    bool
	compare  int
}

func (s *runtimeSettingStore) SettingWithRevision(_ context.Context, _ string, out any) (int64, bool, error) {
	raw, _ := json.Marshal(s.setting)
	_ = json.Unmarshal(raw, out)
	return s.revision, s.found, nil
}

func (s *runtimeSettingStore) CompareSettingRevision(_ context.Context, _ string, expected int64, value any) (int64, bool, error) {
	s.compare++
	if expected != s.revision {
		return s.revision, false, nil
	}
	s.setting = value.(WriterSetting)
	s.revision++
	return s.revision, true, nil
}

func TestRecordingC5dFreezeAdmissionRace(t *testing.T) {
	rt := NewRecordingRuntime(true, WriterLegacy, nil)
	rt.ready = true
	_, _, release, err := rt.Enter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Freeze(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := rt.Enter(context.Background()); !errors.Is(err, ErrRecordingWriterFrozen) {
		t.Fatalf("enter after freeze = %v", err)
	}
	release()
	rt.mu.Lock()
	inFlight := rt.inFlight
	rt.mu.Unlock()
	if inFlight != 0 {
		t.Fatalf("inFlight = %d after release", inFlight)
	}
}

func TestRecordingC5dStaleRunCannotWrite(t *testing.T) {
	rt := NewRecordingRuntime(true, WriterCandidate, nil)
	rt.BindCandidateRun("run-1", 1)
	rt.SetCandidateReady("run-1", 1, true)
	if !rt.Ready() {
		t.Fatal("current verified run is not ready")
	}
	rt.BindCandidateRun("run-1", 2)
	if rt.Ready() {
		t.Fatal("a generation-only replacement inherited readiness")
	}
	rt.SetCandidateReady("run-1", 1, true)
	if rt.Ready() {
		t.Fatal("old generation opened a replacement that kept the same opaque run id")
	}
	rt.BindCandidateRun("run-2", 3)
	if rt.Ready() {
		t.Fatal("new run identity inherited readiness")
	}
	rt.SetCandidateReady("run-1", 1, true)
	if rt.Ready() {
		t.Fatal("late old-generation callback opened the new run")
	}
	rt.SetCandidateReady("run-2", 3, true)
	if !rt.Ready() {
		t.Fatal("exact current run did not become ready")
	}
}

func TestRecordingC5dActiveCaptureRefusesSwitch(t *testing.T) {
	rt := NewRecordingRuntime(true, WriterLegacy, nil)
	rt.ready, rt.verified = true, true
	rt.directoryID = "dir-1"
	control := &runtimeFakeControl{active: 1}
	rt.control = control
	store := &runtimeSettingStore{setting: WriterSetting{Mode: WriterLegacy}, revision: 7, found: true}
	_, err := rt.SwitchWriter(context.Background(), WriterCandidate, store)
	if !errors.Is(err, ErrRecordingWriterFrozen) || control.stops != 0 || store.compare != 0 {
		t.Fatalf("active capture switch: err=%v stops=%d compare=%d", err, control.stops, store.compare)
	}
	if !rt.Ready() {
		t.Fatal("pre-freeze refusal should leave the original writer ready")
	}
}

func TestRecordingC5dMissingDrainReceipt(t *testing.T) {
	rt := NewRecordingRuntime(true, WriterLegacy, nil)
	rt.ready, rt.verified = true, true
	rt.directoryID = "dir-1"
	control := &runtimeFakeControl{}
	rt.control = control
	store := &runtimeSettingStore{setting: WriterSetting{Mode: WriterLegacy}, revision: 7, found: true}
	_, err := rt.SwitchWriter(context.Background(), WriterCandidate, store)
	if err == nil || store.compare != 0 || control.stops != 0 {
		t.Fatalf("unsupported receipt: err=%v compare=%d stops=%d", err, store.compare, control.stops)
	}
	if !rt.Ready() {
		t.Fatal("a failed drain should resume the same verified legacy writer")
	}
}

func TestRecordingC5dTrialPersistsOnlyAfterValidReceipt(t *testing.T) {
	rt := NewRecordingRuntime(true, WriterLegacy, nil)
	rt.ready = true
	rt.directoryID = "dir-1"
	control := &runtimeFakeControl{receipt: DrainReceipt{
		Mode: WriterLegacy, RunID: "legacy", Supported: true, Drained: true, SafeToCutover: true,
	}}
	rt.control = control
	store := &runtimeSettingStore{setting: WriterSetting{Mode: WriterLegacy}, revision: 7, found: true}
	out, err := rt.SwitchWriter(context.Background(), WriterCandidate, store)
	if err != nil {
		t.Fatal(err)
	}
	if !out.RestartRequired || out.Mode != WriterCandidate || out.DirectoryID != "dir-1" || store.compare != 1 || control.stops != 1 {
		t.Fatalf("trial = %+v compare=%d stops=%d", out, store.compare, control.stops)
	}
	if store.setting.Mode != WriterCandidate || store.setting.Receipt == nil || !store.setting.Receipt.ValidForCutover() {
		t.Fatalf("saved setting = %+v", store.setting)
	}
	if rt.Ready() {
		t.Fatal("old writer reopened after the committed selection")
	}
}

func TestRecordingC5dDirectoryMismatch(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "kb")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := directoryIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	rt := NewRecordingRuntime(true, WriterCandidate, nil)
	rt.ports = &Ports{knowledge: directoryKnowledgeStub{dir: dir}}
	if err := rt.VerifyExpectedDirectory(context.Background(), id); err != nil {
		t.Fatalf("same directory: %v", err)
	}

	// Replace the directory at the same resolved path. The persisted inode/volume identity must change even though
	// the path string is identical.
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	replacementID, err := directoryIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if replacementID == id {
		t.Fatal("same-path directory replacement retained the same identity")
	}
	if err := rt.VerifyExpectedDirectory(context.Background(), id); err == nil || rt.SelectionError() == nil {
		t.Fatal("a replaced directory at the same path was accepted")
	}

	other := NewRecordingRuntime(true, WriterCandidate, nil)
	other.ports = &Ports{knowledge: directoryKnowledgeStub{dir: dir}}
	if err := other.VerifyExpectedDirectory(context.Background(), "different"); err == nil {
		t.Fatal("different directory identity was accepted")
	}
}

type directoryKnowledgeStub struct{ dir string }

func (s directoryKnowledgeStub) Get(context.Context) (*kb.Engine, error) { return nil, nil }
func (s directoryKnowledgeStub) Dir() string                             { return s.dir }

func TestRecordingC5dNoLegacyConstruction(t *testing.T) {
	runtime := NewRecordingRuntime(true, WriterCandidate, nil)
	if _, ok := runtime.Capture().(*candidateCaptureFacade); !ok {
		t.Fatalf("candidate Capture = %T, want the stable candidate facade", runtime.Capture())
	}
	if runtime.Selected() != WriterCandidate {
		t.Fatalf("selected = %q", runtime.Selected())
	}
}

func TestRecordingC5eSelectionDefaultsCandidateAndRejectsCorruption(t *testing.T) {
	mode, err := LoadWriterMode(context.Background(), nil)
	if err != nil || mode != WriterCandidate {
		t.Fatalf("default = %q, %v", mode, err)
	}
	store := &runtimeSettingReaderStub{found: true, value: `{"mode":""}`}
	setting, err := LoadWriterSetting(context.Background(), store)
	if err != nil || setting.Mode != WriterCandidate {
		t.Fatalf("empty mode = %+v, %v; want candidate", setting, err)
	}
	store = &runtimeSettingReaderStub{found: true, value: `{"mode":"unknown"}`}
	if _, err := LoadWriterSetting(context.Background(), store); err == nil {
		t.Fatal("unknown mode was accepted")
	}
}

func TestRecordingC5eImplicitCandidateCanRollBackToLegacy(t *testing.T) {
	rt := NewRecordingRuntime(true, WriterCandidate, nil)
	rt.ready = true
	rt.directoryID = "dir-1"
	control := &runtimeFakeControl{receipt: DrainReceipt{
		Mode: WriterCandidate, RunID: "candidate", Supported: true, Drained: true, SafeToCutover: true,
	}}
	rt.control = control
	// No assistant.recording_writer row: the running candidate is the implicit default. The rollback CAS must still
	// accept revision 0 and persist an explicit legacy selection.
	store := &runtimeSettingStore{revision: 0, found: false}
	out, err := rt.SwitchWriter(context.Background(), WriterLegacy, store)
	if err != nil {
		t.Fatal(err)
	}
	if !out.RestartRequired || out.Mode != WriterLegacy || out.Previous != WriterCandidate || store.compare != 1 {
		t.Fatalf("rollback = %+v compare=%d", out, store.compare)
	}
	if store.setting.Mode != WriterLegacy || store.setting.Previous != WriterCandidate {
		t.Fatalf("saved rollback = %+v", store.setting)
	}
}

type runtimeSettingReaderStub struct {
	found bool
	value string
}

func (s *runtimeSettingReaderStub) Setting(_ context.Context, _ string, out any) (bool, error) {
	if !s.found {
		return false, nil
	}
	return true, json.Unmarshal([]byte(s.value), out)
}
