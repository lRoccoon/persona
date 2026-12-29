package meetingbook

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// CandidateRoomToolTransport is installed only by the generation-bound Manager coordinator. The multi-value result
// keeps this application seam free of a new exported record type.
type CandidateRoomToolTransport interface {
	RoomToolCall(ctx context.Context, recording, name string, args json.RawMessage) (text string, failed bool, sources json.RawMessage, err error)
}

func (r *RecordingRuntime) SetRoomToolTransport(transport CandidateRoomToolTransport) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.roomTools = transport
	r.mu.Unlock()
}

// RoomToolCall admits one tool call for the whole host-side round trip and pins the current candidate generation.
// The recording id comes from the authoritative Guest/Room mapping, never from model-supplied tool arguments.
func (r *RecordingRuntime) RoomToolCall(ctx context.Context, recording, name string, args json.RawMessage) (proto.ToolResult, error) {
	if !candidateRoomToolAllowed(name) {
		return proto.ToolResult{}, errors.New("unknown meeting room tool")
	}
	if r == nil {
		return proto.ToolResult{}, ErrRecordingWriterUnavailable
	}
	_, _, release, err := r.Enter(ctx)
	if err != nil {
		return proto.ToolResult{}, err
	}
	defer release()
	r.mu.Lock()
	transport := r.roomTools
	r.mu.Unlock()
	if transport == nil {
		return proto.ToolResult{}, ErrRecordingWriterUnavailable
	}
	text, failed, sourcesJSON, err := transport.RoomToolCall(ctx, recording, name, args)
	if err != nil {
		return proto.ToolResult{}, err
	}
	if name == "meeting_earlier" && !failed && r.ports != nil && len(sourcesJSON) != 0 {
		var sources []recordingwire.AskSource
		if err := json.Unmarshal(sourcesJSON, &sources); err != nil {
			return proto.ToolResult{}, errors.New("candidate returned invalid meeting sources")
		}
		r.ports.NoteCurrentMeetingSources(recording, sources)
	}
	return proto.TextResult(text, failed), nil
}

// ReadCaptureDoc lets the host room-data port use the document readers registered on the selected candidate capture.
// The caller has already authorized this recording and decided whether owner-token fallback is allowed.
func (r *RecordingRuntime) ReadCaptureDoc(ctx context.Context, rec recordingwire.Recording, rawURL string,
	allowOwner bool) (recordingwire.CaptureDoc, bool, error) {
	if r == nil {
		return recordingwire.CaptureDoc{}, false, ErrRecordingWriterUnavailable
	}
	r.mu.Lock()
	capture := r.capture
	r.mu.Unlock()
	reader, ok := capture.(interface {
		ReadCaptureDoc(context.Context, recordingwire.CaptureKind, recordingwire.CaptureDocRead) (recordingwire.CaptureDoc, bool, error)
	})
	if !ok {
		return recordingwire.CaptureDoc{}, false, ErrRecordingWriterUnavailable
	}
	in := recordingwire.CaptureDocRead{URL: rawURL, RecordingID: rec.ID, AllowOwnerFallback: allowOwner}
	if rec.Conv != nil && rec.Conv.Capture != nil {
		in.Owner = rec.Conv.Capture.Owner
	}
	return reader.ReadCaptureDoc(ctx, captureKindOf(rec), in)
}

// MeetingRoomToolNames is the closed seven-tool allowlist registered for a candidate room.
func MeetingRoomToolNames() []string {
	return []string{"meeting_lines", "meeting_earlier", "meeting_photo_note", "meeting_topics_set",
		"meeting_highlights_set", "meeting_artifacts", "meeting_read_doc"}
}

// MeetingRoomTools returns the same prompt definitions the legacy Layer serves, without constructing that Layer.
func MeetingRoomTools() []proto.Tool {
	names := MeetingRoomToolNames()
	out := make([]proto.Tool, 0, len(names))
	for _, name := range names {
		t := prompts.Tool(name)
		out = append(out, proto.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	return out
}

func candidateRoomToolAllowed(name string) bool {
	switch name {
	case "meeting_lines", "meeting_earlier", "meeting_photo_note", "meeting_topics_set",
		"meeting_highlights_set", "meeting_artifacts", "meeting_read_doc":
		return true
	default:
		return false
	}
}
