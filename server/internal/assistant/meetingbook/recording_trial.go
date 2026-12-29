package meetingbook

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
)

// WriterSettingStore is the revision-checked Manager settings port. *db.DB implements it without any schema change.
type WriterSettingStore interface {
	SettingWithRevision(ctx context.Context, key string, out any) (revision int64, found bool, err error)
	CompareSettingRevision(ctx context.Context, key string, expectedRevision int64, value any) (revision int64, swapped bool, err error)
}

type TrialResult = extwire.RecordingTrialResult

// SwitchWriter executes the explicit quiesce-and-restart boundary. It never constructs the target writer and never
// silently resumes after Stop or a CAS failure.
func (r *RecordingRuntime) SwitchWriter(ctx context.Context, target WriterMode, store WriterSettingStore) (TrialResult, error) {
	var out TrialResult
	if !r.Enabled() || r.SelectionError() != nil {
		return out, ErrRecordingWriterUnavailable
	}
	if target != WriterLegacy && target != WriterCandidate {
		return out, ErrRecordingSelectionInvalid
	}
	r.trialMu.Lock()
	defer r.trialMu.Unlock()
	current := r.Selected()
	if target == current {
		return out, fmt.Errorf("%w: already %s", ErrRecordingSelectionInvalid, target)
	}
	if store == nil {
		return out, errors.New("writer trial requires Manager settings")
	}
	var before WriterSetting
	before.Mode = defaultWriterMode
	revision, _, err := store.SettingWithRevision(ctx, WriterSettingKey, &before)
	if err != nil {
		return out, err
	}
	if before.Mode == "" {
		before.Mode = defaultWriterMode
	}
	if before.Mode != current {
		return out, fmt.Errorf("persisted writer %q does not match running writer %q", before.Mode, current)
	}
	r.mu.Lock()
	stopped, expected := r.stopped, r.expectedDirectory
	r.mu.Unlock()
	if stopped {
		return out, fmt.Errorf("%w: the writer was stopped; restart the manager", ErrRecordingWriterFrozen)
	}
	directory, err := r.currentDirectoryID(ctx)
	if err != nil {
		return out, err
	}
	if expected != "" && directory != expected {
		return out, errors.New("knowledge-base directory identity does not match the selected writer")
	}
	active, err := r.activeRecordingCount(ctx)
	if err != nil {
		return out, err
	}
	if active != 0 {
		return out, fmt.Errorf("%w: %d active recordings", ErrRecordingWriterFrozen, active)
	}
	if err := r.Freeze(ctx); err != nil {
		return out, err
	}
	active, err = r.activeRecordingCount(ctx)
	if err != nil || active != 0 {
		r.Resume()
		if err != nil {
			return out, err
		}
		return out, fmt.Errorf("%w: %d active recordings after freeze", ErrRecordingWriterFrozen, active)
	}
	receipt, err := r.Drain(ctx)
	if err != nil {
		r.Resume()
		return out, err
	}
	receipt.DirectoryID = extwire.RecordingDirectoryID(directory)
	if !receipt.ValidForCutover() || receipt.Mode != current || string(receipt.DirectoryID) != directory {
		r.Resume()
		return out, errors.New("writer drain receipt is unsupported, incomplete or bound to another instance")
	}
	if err := r.Stop(ctx, receipt); err != nil {
		return out, fmt.Errorf("stop old writer; keeping writes frozen: %w", err)
	}
	if err := r.Revoke(ctx); err != nil {
		return out, fmt.Errorf("revoke old writer; keeping writes frozen: %w", err)
	}
	r.mu.Lock()
	inFlight := r.inFlight
	r.mu.Unlock()
	if inFlight != 0 {
		return out, errors.New("host writer calls remain after revocation")
	}
	next := WriterSetting{
		Mode: target, Previous: current, DirectoryID: extwire.RecordingDirectoryID(directory),
		Receipt: &receipt, UpdatedAt: time.Now().UTC(),
	}
	savedRevision, swapped, err := store.CompareSettingRevision(ctx, WriterSettingKey, revision, next)
	if err != nil {
		return out, fmt.Errorf("save next writer; keeping writes frozen: %w", err)
	}
	if !swapped {
		return out, errors.New("writer selection changed during the trial; keeping writes frozen")
	}
	r.mu.Lock()
	r.directoryID = directory
	r.mu.Unlock()
	out = TrialResult{Mode: target, Previous: current, DirectoryID: extwire.RecordingDirectoryID(directory), Receipt: receipt,
		RestartRequired: true, SavedRevision: savedRevision}
	return out, nil
}

func (r *RecordingRuntime) activeRecordingCount(ctx context.Context) (int, error) {
	r.mu.Lock()
	control, inFlight := r.control, r.inFlight
	r.mu.Unlock()
	if inFlight != 0 {
		return inFlight, nil
	}
	if control == nil {
		return 0, errors.New("active recording state is unavailable")
	}
	active, err := control.ActiveCount(ctx)
	if err != nil || active != 0 {
		return active, err
	}
	if r.ports != nil && r.ports.knowledge != nil {
		persistent, err := r.ports.PersistentActiveCaptures(ctx, "")
		if err != nil {
			return 0, err
		}
		return len(persistent), nil
	}
	return 0, nil
}

func (r *RecordingRuntime) currentDirectoryID(ctx context.Context) (string, error) {
	if r == nil {
		return "", errors.New("knowledge-base directory identity is unavailable")
	}
	if r.ports == nil {
		r.mu.Lock()
		known := r.directoryID
		r.mu.Unlock()
		if known != "" {
			return known, nil
		}
		return "", errors.New("knowledge-base directory identity is unavailable")
	}
	// Resolve the live path on every check: caching the first identity would miss a directory replaced at the same
	// path between startup, the pre-freeze read and the CAS/restart boundary.
	return r.ports.DirectoryID(ctx)
}

// VerifyExpectedDirectory compares the persisted opaque identity before either writer is constructed or activated.
func (r *RecordingRuntime) VerifyExpectedDirectory(ctx context.Context, expected string) error {
	actual, err := r.currentDirectoryID(ctx)
	if err != nil {
		r.FailSelection(err)
		return err
	}
	r.mu.Lock()
	r.expectedDirectory, r.directoryID = expected, actual
	r.mu.Unlock()
	if expected != "" && actual != expected {
		err := errors.New("knowledge-base directory identity changed since the writer trial")
		r.FailSelection(err)
		return err
	}
	return nil
}

// DirectoryID returns the opaque identity of the currently configured KB directory.
func (p *Ports) DirectoryID(ctx context.Context) (string, error) {
	if p == nil || p.knowledge == nil {
		return "", errors.New("knowledge base is unavailable")
	}
	dir := ""
	if named, ok := p.knowledge.(interface{ Dir() string }); ok {
		dir = named.Dir()
	}
	if dir == "" {
		if _, err := p.knowledge.Get(ctx); err != nil {
			return "", err
		}
		if named, ok := p.knowledge.(interface{ Dir() string }); ok {
			dir = named.Dir()
		}
	}
	if dir == "" {
		return "", errors.New("knowledge-base directory is not configured")
	}
	return directoryIdentity(dir)
}

// directoryIdentity includes the resolved path and the actual volume/file identity, so retargeting a symlink or
// replacing a directory at the same path changes the value. Only a hash is persisted in manager settings.
func directoryIdentity(dir string) (string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	parts := []string{resolved}
	value := reflect.Indirect(reflect.ValueOf(info.Sys()))
	if value.IsValid() && value.Kind() == reflect.Struct {
		for _, name := range []string{"Dev", "Ino", "VolumeSerialNumber", "FileIndexHigh", "FileIndexLow"} {
			field := value.FieldByName(name)
			if field.IsValid() && (field.CanInt() || field.CanUint()) {
				switch {
				case field.CanInt():
					parts = append(parts, fmt.Sprintf("%s=%d", name, field.Int()))
				default:
					parts = append(parts, fmt.Sprintf("%s=%d", name, field.Uint()))
				}
			}
		}
	}
	if len(parts) == 1 {
		return "", errors.New("platform directory file identity is unavailable")
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:]), nil
}
