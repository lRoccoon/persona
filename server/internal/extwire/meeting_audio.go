package extwire

import "github.com/nwverse/persona/sdk/go/wire"

// The meeting_audio point's stream wire lives in the Go SDK (sdk/go/wire/meeting_audio.go) so a program outside
// personad speaks it too; these names stay for the hub's own code.

// MeetingAudioProtocol is the meeting_audio point's stream wire: GET /meeting-audio/{cid}/ws on the extension's own
// HTTP socket, dialed only by the manager.
const MeetingAudioProtocol = wire.MeetingAudioProtocol

// Typed wire aliases from sdk/go/wire.
type (
	MeetingAudioFrameType   = wire.MeetingAudioFrameType
	MeetingAudioKind        = wire.MeetingAudioKind
	MeetingAudioMeetingID   = wire.MeetingAudioMeetingID
	MeetingAudioRecordingID = wire.MeetingAudioRecordingID
	MeetingAudioRequestID   = wire.MeetingAudioRequestID
	MeetingAudioCode        = wire.MeetingAudioCode
	MeetingAudioFrame       = wire.MeetingAudioFrame
)

// Text frame types on GET /meeting-audio/{cid}/ws (wire.MAFStart …).
const (
	MAFStart       = wire.MAFStart
	MAFEndpoint    = wire.MAFEndpoint
	MAFStop        = wire.MAFStop
	MAFReady       = wire.MAFReady
	MAFGetEndpoint = wire.MAFGetEndpoint
	MAFSeek        = wire.MAFSeek
	MAFWarning     = wire.MAFWarning
	MAFError       = wire.MAFError
	MAFDone        = wire.MAFDone
)

// Machine-readable failure/warning codes (wire.MACode…).
const (
	MACodeEndpointUnavailable = wire.MACodeEndpointUnavailable
	MACodeBadFrame            = wire.MACodeBadFrame
	MACodeStreamFailed        = wire.MACodeStreamFailed
)
