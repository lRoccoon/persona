package recordinghost

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// restartDelay lets the answer of a switch reach the owner before the manager goes.
const restartDelay = 500 * time.Millisecond

var errNotTheWriter = errors.New("the recording extension is off: it is not the selected recording writer")

// Withheld says why the recording program may not run now: another writer is
// selected, none may open any more in this process, or recording is off.
func (s *Service) Withheld(id string) error {
	switch {
	case !s.serves(id) || s.deps.Writer.CandidateMayRun():
		return nil
	case s.deps.Writer != nil && !s.deps.Writer.ModuleOn():
		return i18n.Err("extension-identity.recording_off")
	}
	return errNotTheWriter
}

// PackageChanged tells the runtime whether the complete official package holds
// the recording slot, switched on.
func (s *Service) PackageChanged(id string) {
	instance := s.instance(id)
	if !s.serves(id) || instance == nil {
		return
	}
	p := instance.Package()
	s.deps.Writer.SetPackaged(p != nil && PackageContract(id).Complete(p.Full) && instance.SuppliesModule())
}

// Drain takes over a request to switch the recording writer.
func (s *Service) Drain(ctx context.Context, manager string, req extwire.ExtensionDrainRequest) (extwire.ExtensionDrainReport, bool, error) {
	if req.RecordingWriter == "" {
		return extwire.ExtensionDrainReport{}, false, nil
	}
	if err := req.CheckRecordingWriter(manager); err != nil {
		return extwire.ExtensionDrainReport{}, true, err
	}
	if manager != s.deps.ManagerID {
		return extwire.ExtensionDrainReport{}, true, errors.New("the recording writer switch names another manager")
	}
	report := extwire.ExtensionDrainReport{Extensions: []extwire.ExtensionDrainItem{}}
	result, err := s.switchWriter(ctx, meetingbook.WriterMode(req.RecordingWriter))
	if err != nil {
		report.Extensions = append(report.Extensions, extwire.ExtensionDrainItem{ID: wireids.ExtensionID(s.deps.ID), Error: err.Error()})
		return report, true, nil
	}
	report.AllSafe, report.Drained = true, true
	report.RecordingTrial = &extwire.RecordingWriterTrial{
		Mode: string(result.Mode), Previous: string(result.Previous), Directory: string(result.DirectoryID),
		Receipt: result.Receipt, RestartRequired: result.RestartRequired, SavedRevision: result.SavedRevision,
	}
	return report, true, nil
}

// switchWriter stops the current writer and saves the next one. Only the
// restarted manager opens it: this one writes no more, whatever comes of the
// restart.
func (s *Service) switchWriter(ctx context.Context, target meetingbook.WriterMode) (meetingbook.TrialResult, error) {
	if s.deps.Restart == nil {
		return meetingbook.TrialResult{}, errors.New("supervised Manager restart is unavailable; writer selection was not changed")
	}
	if s.deps.Settings == nil {
		return meetingbook.TrialResult{}, errors.New("revisioned Manager settings are unavailable")
	}
	result, err := s.deps.Writer.SwitchWriter(ctx, target, s.deps.Settings)
	if err == nil {
		time.AfterFunc(restartDelay, s.deps.Restart)
		return result, nil
	}
	if program := s.program(s.deps.ID); program != nil && !s.deps.Writer.CandidateMayRun() {
		// The writer was told to stop. A run that took the place of the drained one may have been activated just before.
		s.deps.Instances.StopInstance(s.deps.ID, program.Generation())
	}
	return result, err
}
