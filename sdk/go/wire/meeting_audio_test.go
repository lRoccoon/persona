package wire

import (
	"encoding/json"
	"testing"
)

func TestMeetingAudioFrameRoundTrip(t *testing.T) {
	pos := 12.5
	in := MeetingAudioFrame{
		Type:        MAFSeek,
		Protocol:    MeetingAudioProtocol,
		Kind:        MeetingAudioKind("lark"),
		MeetingID:   MeetingAudioMeetingID("m-1"),
		RecordingID: MeetingAudioRecordingID("rec-1"),
		SampleRate:  16000,
		RequestID:   MeetingAudioRequestID("req-1"),
		Code:        MACodeEndpointUnavailable,
		At:          &pos,
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var out MeetingAudioFrame
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if out.Type != MAFSeek || out.Protocol != MeetingAudioProtocol || out.Kind != "lark" ||
		out.MeetingID != "m-1" || out.RecordingID != "rec-1" || out.SampleRate != 16000 ||
		out.RequestID != "req-1" || out.Code != MACodeEndpointUnavailable || out.At == nil || *out.At != 12.5 {
		t.Fatalf("round-trip mismatch: %+v", out)
	}
}
