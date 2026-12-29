package extwire

import (
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// RecordingWriterMode is the persisted next-start writer choice for one Manager.
type RecordingWriterMode string

// RecordingRunID identifies one actual extension process generation. It is not an authorization token.
type RecordingRunID string

// RecordingDirectoryID is the opaque hash of the KB directory's resolved path and volume/file identity.
type RecordingDirectoryID string

const (
	RecordingWriterLegacy    RecordingWriterMode = "legacy"
	RecordingWriterCandidate RecordingWriterMode = "candidate"
)

// RecordingWriterSetting is assistant.recording_writer's Manager-scoped JSON value.
type RecordingWriterSetting struct {
	Mode        RecordingWriterMode    `json:"mode"`
	Previous    RecordingWriterMode    `json:"previous,omitempty"`
	DirectoryID RecordingDirectoryID   `json:"directory_id,omitempty"`
	Receipt     *RecordingDrainReceipt `json:"receipt,omitempty"`
	UpdatedAt   time.Time              `json:"updated_at,omitempty"`
}

// RecordingDrainReceipt is short-lived proof that one writer instance has no admitted work left.
type RecordingDrainReceipt struct {
	Mode           RecordingWriterMode  `json:"mode"`
	RunID          RecordingRunID       `json:"run"`
	Generation     uint64               `json:"generation"`
	DirectoryID    RecordingDirectoryID `json:"directory_id"`
	Supported      bool                 `json:"supported"`
	Drained        bool                 `json:"drained"`
	SafeToCutover  bool                 `json:"safe_to_cutover"`
	Committing     bool                 `json:"committing"`
	ActiveCaptures int                  `json:"active_captures"`
	OpenFeeds      int                  `json:"open_feeds"`
	InFlight       int                  `json:"in_flight"`
	Deliveries     int                  `json:"deliveries"`
	DrainedAt      time.Time            `json:"drained_at"`
}

// ValidForCutover rejects unsupported, committing and non-quiescent receipts.
func (r RecordingDrainReceipt) ValidForCutover() bool {
	return r.Supported && r.Drained && r.SafeToCutover && !r.Committing &&
		r.ActiveCaptures == 0 && r.OpenFeeds == 0 && r.InFlight == 0 && r.Deliveries == 0
}

// RecordingTrialResult reports a committed next-start selection. The current process remains frozen until restart.
type RecordingTrialResult struct {
	Mode            RecordingWriterMode   `json:"mode"`
	Previous        RecordingWriterMode   `json:"previous"`
	DirectoryID     RecordingDirectoryID  `json:"directory_id"`
	Receipt         RecordingDrainReceipt `json:"receipt"`
	RestartRequired bool                  `json:"restart_required"`
	SavedRevision   int64                 `json:"saved_revision"`
}

// Owner lifecycle controls use the same action and result as the extension process protocol.
type ExtensionDrainRequest struct {
	Action       wire.DrainAction      `json:"action,omitempty"`
	TimeoutMS    int                   `json:"timeout_ms,omitempty"`
	ExtensionIDs []wireids.ExtensionID `json:"extension_ids,omitempty"`
	Reason       string                `json:"reason,omitempty"`
	// RecordingWriter is the explicit next-start trial target. It is accepted only for the recording extension and
	// is mutually exclusive with ordinary resume/status actions.
	RecordingWriter string `json:"recording_writer,omitempty"`
}

// recordingWriterExtension is the one extension RecordingWriter is accepted for.
const recordingWriterExtension wireids.ExtensionID = "recording"

// CheckRecordingWriter says why r may not switch the recording writer of the named manager. It is the only copy of the
// rule: the command line asks it before it sends r, and the server as it gets it.
func (r ExtensionDrainRequest) CheckRecordingWriter(manager string) error {
	switch {
	case r.RecordingWriter != string(RecordingWriterLegacy) && r.RecordingWriter != string(RecordingWriterCandidate):
		return errors.New("the recording writer must be legacy or candidate")
	case r.Action == wire.DrainActionResume || r.Action == wire.DrainActionStatus:
		return errors.New("a recording writer switch does not go together with resume or status")
	case len(r.ExtensionIDs) != 1 || r.ExtensionIDs[0] != recordingWriterExtension:
		return errors.New("a recording writer switch requires --id recording")
	case strings.TrimSpace(manager) == "":
		return errors.New("a recording writer switch requires an explicit --manager")
	}
	return nil
}

type ExtensionDrainItem struct {
	ID        wireids.ExtensionID `json:"id"`
	Supported bool                `json:"supported"`
	Result    wire.DrainResult    `json:"result"`
	Error     string              `json:"error,omitempty"`
	TimedOut  bool                `json:"timed_out,omitempty"`
}

type ExtensionDrainReport struct {
	AllSafe    bool                 `json:"all_safe"`
	Drained    bool                 `json:"drained"`
	TimedOut   bool                 `json:"timed_out"`
	Extensions []ExtensionDrainItem `json:"extensions"`
	// RecordingTrial is present only when this exact server completed the new explicit selection protocol. An older
	// server performing an ordinary drain leaves it nil, so a new CLI cannot mistake that for a successful trial.
	RecordingTrial *RecordingWriterTrial `json:"recording_trial,omitempty"`
}

type RecordingWriterTrial struct {
	Mode            string `json:"mode"`
	Previous        string `json:"previous"`
	Directory       string `json:"directory_id"`
	Receipt         any    `json:"receipt"`
	RestartRequired bool   `json:"restart_required"`
	SavedRevision   int64  `json:"saved_revision"`
}
