package wire

// The meeting_audio extension point's stream wire, for a program that streams decoded meeting audio into Persona's
// recording capture port (docs/extensions/extensions.md "Meeting audio"). Hand-written, not generated from
// schema/extension: the hub's own code (server/internal/extwire) refers to these names, and a program built outside
// personad uses them the same way.

// MeetingAudioProtocol is the meeting_audio point's stream wire: GET /meeting-audio/{cid}/ws on the extension's own
// HTTP socket, dialed only by the manager.
const MeetingAudioProtocol = 1

// MeetingAudioFrameType identifies a JSON text frame on GET /meeting-audio/{cid}/ws.
// Manager → extension: start, endpoint, stop.
// Extension → manager: ready, get_endpoint, seek, warning, error, done.
// Extension → manager binary frames carry raw 16 kHz mono PCM16LE audio pushed directly into the capture feed.
type MeetingAudioFrameType string

const (
	MAFStart       MeetingAudioFrameType = "start"
	MAFEndpoint    MeetingAudioFrameType = "endpoint"
	MAFStop        MeetingAudioFrameType = "stop"
	MAFReady       MeetingAudioFrameType = "ready"
	MAFGetEndpoint MeetingAudioFrameType = "get_endpoint"
	MAFSeek        MeetingAudioFrameType = "seek"
	MAFWarning     MeetingAudioFrameType = "warning"
	MAFError       MeetingAudioFrameType = "error"
	MAFDone        MeetingAudioFrameType = "done"
)

// MeetingAudioKind identifies a meeting capture source kind on the stream wire (for example "lark").
type MeetingAudioKind string

// Typed identifiers carried on MeetingAudioFrame.
type (
	MeetingAudioMeetingID   string
	MeetingAudioRecordingID string
	MeetingAudioRequestID   string
)

// MeetingAudioCode is a machine-readable failure or warning code on MeetingAudioFrame.
type MeetingAudioCode string

const (
	MACodeEndpointUnavailable MeetingAudioCode = "endpoint_unavailable"
	MACodeBadFrame            MeetingAudioCode = "bad_frame"
	MACodeStreamFailed        MeetingAudioCode = "stream_failed"
)

// MeetingAudioFrame is a JSON text frame exchanged on GET /meeting-audio/{cid}/ws.
// Endpoint URLs may carry live credentials and must never be logged by either side.
type MeetingAudioFrame struct {
	Type        MeetingAudioFrameType   `json:"type"`
	Protocol    int                     `json:"protocol,omitempty"`     // start, ready
	Kind        MeetingAudioKind        `json:"kind,omitempty"`         // start: capture source kind (for example "lark")
	MeetingID   MeetingAudioMeetingID   `json:"meeting_id,omitempty"`   // start: provider's meeting identifier
	RecordingID MeetingAudioRecordingID `json:"recording_id,omitempty"` // start: Persona recording identifier
	SampleRate  int                     `json:"sample_rate,omitempty"`  // start: expected output sample rate in Hz (16000)
	RequestID   MeetingAudioRequestID   `json:"request_id,omitempty"`   // get_endpoint, endpoint
	URL         string                  `json:"url,omitempty"`          // endpoint: pre-authenticated realtime endpoint (never log)
	At          *float64                `json:"at,omitempty"`           // seek: timeline position in recording seconds
	Code        MeetingAudioCode        `json:"code,omitempty"`         // endpoint failure, warning, error
	Message     string                  `json:"message,omitempty"`      // endpoint failure, warning, error (never credentials or URLs)
	Fatal       bool                    `json:"fatal,omitempty"`        // error
}
