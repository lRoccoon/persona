package recordingwire

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// DeviceLark is RecordingUpload.Device for a meeting captured server-side by the Feishu / Lark bot.
const DeviceLark = "lark"

// CaptureEndAtCursor tells CaptureFeed.End to end the recording at the feed's current stream position
// (equivalent to omitting "at" in the WebSocket "end" frame).
const CaptureEndAtCursor float64 = -1

// CaptureKind identifies the server-internal capture source persisted in meeting.json's capture.kind.
// JSON decoding keeps unknown values for forward compatibility.
type CaptureKind string

const (
	CaptureKindLark CaptureKind = "lark"
)

// Valid reports whether k is one of the known capture kinds.
func (k CaptureKind) Valid() bool { return k == CaptureKindLark }

// CaptureMeetingID is the external platform's meeting identifier for a server-captured meeting.
type CaptureMeetingID string

// String returns the ID as stored on disk and on the wire.
func (v CaptureMeetingID) String() string { return string(v) }

// CaptureBotID is the bot identity (for Lark, its open_id) participating in a server-captured meeting.
type CaptureBotID string

// String returns the ID as stored on disk and on the wire.
func (v CaptureBotID) String() string { return string(v) }

// MeetingCapture is the server-internal capture state persisted in meeting.json under "capture", used to
// store pagination state and recover active captures across restarts. Apps do not read it, so its changes
// raise no live-view revision.
type MeetingCapture struct {
	Kind      CaptureKind      `json:"kind"`
	MeetingID CaptureMeetingID `json:"meeting_id,omitempty"`
	MeetingNo string           `json:"meeting_no,omitempty"`
	BotOpenID CaptureBotID     `json:"bot_open_id,omitempty"`
	PageToken string           `json:"page_token,omitempty"`
	JoinedAt  time.Time        `json:"joined_at,omitzero"`
}

// ActiveCapture is one in-progress server-captured meeting returned by Capture.ActiveCaptures for restart recovery.
type ActiveCapture struct {
	ID            ID                        `json:"id"`
	Revision      int64                     `json:"revision"`
	StartedAt     time.Time                 `json:"started_at"`
	Duration      float64                   `json:"duration"`
	Title         string                    `json:"title,omitempty"`
	Language      string                    `json:"language,omitempty"`
	Device        string                    `json:"device"`
	Calendar      *RecordingCalendar        `json:"calendar,omitempty"`
	Attendance    string                    `json:"attendance,omitempty"`
	Transcription string                    `json:"transcription,omitempty"`
	Capture       MeetingCapture            `json:"capture"`
	Segments      []kbwire.RecordingSegment `json:"segments,omitempty"`
}

// CaptureStopState is what Capture.Stop did (matching POST /api/v1/recordings/{id}/stop's "state").
type CaptureStopState string

const (
	// CaptureStopStopping means the active audio feed was told to stop and will finish on its own
	// (the hub ends the recording after stopGrace if it does not).
	CaptureStopStopping CaptureStopState = "stopping"
	// CaptureStopEnded means the recording is over (already ended, or ended immediately by the hub).
	CaptureStopEnded CaptureStopState = "ended"
)

// Valid reports whether s is one of the stop states above.
func (s CaptureStopState) Valid() bool {
	return s == CaptureStopStopping || s == CaptureStopEnded
}

// CaptureReady is the payload of the audio feed's "ready" event.
type CaptureReady struct {
	From float64
	Gaps [][2]float64
	Next int
}

// CaptureLine is the payload of the audio feed's "line" event.
type CaptureLine struct {
	N     int
	Start float64
	End   float64
	Text  string
}

// CaptureCallbacks receives the server-to-recorder events of an in-process audio feed (the same events
// sent over the phone audio WebSocket). Any nil callback is ignored. Callbacks run sequentially on a
// dedicated delivery goroutine in frame order, never under hubRun locks; callbacks must not block
// waiting on CaptureFeed.End or CaptureFeed.Done (Close is always safe).
type CaptureCallbacks struct {
	OnReady    func(CaptureReady)
	OnAck      func(at float64)
	OnLine     func(CaptureLine)
	OnInterim  func(start float64, text string)
	OnProblem  func(code string) // "" when the standing problem clears
	OnStop     func()
	OnReminder func(reason string, minutes int)
	OnError    func(code string, fatal bool)
}

// CaptureFeedError reports a structured audio feed refusal or termination with the audio socket's wire code.
type CaptureFeedError struct {
	Code string
	Err  error
}

// Error implements error.
func (e *CaptureFeedError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil && e.Code != "" {
		return e.Code + ": " + e.Err.Error()
	}
	if e.Code != "" {
		return e.Code
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "capture feed error"
}

// Unwrap returns the underlying sentinel error, if any.
func (e *CaptureFeedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

var (
	// ErrNoCapture: the recording has no capture block in meeting.json.
	ErrNoCapture = errors.New("recording has no capture state")
	// ErrFeedClosed: the in-process audio feed is already closed or ended.
	ErrFeedClosed = errors.New("capture feed is closed")
	// ErrFeedNotStarted: an audio or control frame was sent before Start.
	ErrFeedNotStarted = errors.New("capture feed has not started")
	// ErrFeedStarted: Start was called more than once on the same feed.
	ErrFeedStarted = errors.New("capture feed already started")
	// ErrRecordingStopped: the hub already ended the recording via stop.
	ErrRecordingStopped = errors.New("recording was stopped")
)

// CaptureFeed is the in-process equivalent of a meeting's audio WebSocket (GET /api/v1/recordings/{id}/audio).
// Call Start once (optionally with a timeline), then send 16 kHz mono signed 16-bit LE PCM frames via Audio,
// Seek, Role and Speaking, and finish with End (or Close to detach without ending the meeting).
type CaptureFeed interface {
	Start(timeline *Timeline) error
	Audio(pcm []byte) error
	Seek(at float64) error
	Role(at float64, attendance string) error
	Speaking(on bool, at float64, text string) error
	End(at float64) error
	Close() error
	Done() <-chan struct{}
}

// Capture is the server-internal meeting capture port implemented by the recording module.
type Capture interface {
	// Put stores a recording upload through the same writer and hub-mode path as PUT /api/v1/recordings/{id}.
	Put(ctx context.Context, id string, u RecordingUpload) (RecordingPut, error)
	// OpenFeed opens an in-process audio feed for hub-transcribed meeting id, equivalent to the audio WebSocket.
	OpenFeed(ctx context.Context, id string, cb CaptureCallbacks) (CaptureFeed, error)
	// Stop ends meeting id using the same stop logic as POST /api/v1/recordings/{id}/stop.
	Stop(ctx context.Context, id string) (CaptureStopState, error)
	// UpdateCapturePageToken updates capture.page_token in recording id's meeting.json.
	UpdateCapturePageToken(ctx context.Context, id, pageToken string) error
	// ActiveCaptures lists recordings whose capture.kind matches kind (or any capture kind when kind is "")
	// and that have not yet completed, ended, stopped, or been trimmed.
	ActiveCaptures(ctx context.Context, kind CaptureKind) ([]ActiveCapture, error)
	// UpsertArtifact persists or updates a shared meeting artifact (magic-share document or chat media/link)
	// on recording id, deduplicated across retries and restart recovery.
	UpsertArtifact(ctx context.Context, id string, in ArtifactUpsert) (Artifact, bool, error)
	// Artifacts returns the shared artifacts already stored on recording id (used on restart recovery).
	Artifacts(ctx context.Context, id string) ([]Artifact, error)
}
