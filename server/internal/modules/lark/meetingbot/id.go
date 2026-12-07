package meetingbot

import (
	"crypto/sha1"
	"fmt"
	"strings"
)

// RFC 4122 URL namespace UUID (6ba7b811-9dad-11d1-80b4-00c04fd430c8), fixed forever so re-invites
// and restarts always map the same Feishu meeting_id to the same recording UUID.
var recordingNamespace = [16]byte{
	0x6b, 0xa7, 0xb8, 0x11, 0x9d, 0xad, 0x11, 0xd1,
	0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8,
}

// RecordingID returns the deterministic UUIDv5 recording ID for a Feishu meeting_id
// (UUIDv5 over RFC 4122 NAMESPACE_URL for "lark-meeting:" + meetingID).
// Returns "" when meetingID is empty after trimming.
func RecordingID(meetingID string) string {
	id := strings.TrimSpace(meetingID)
	if id == "" {
		return ""
	}
	h := sha1.New() // RFC 4122 UUIDv5 identifier derivation, not a security hash.
	h.Write(recordingNamespace[:])
	h.Write([]byte("lark-meeting:" + id))
	b := h.Sum(nil)[:16]
	b[6] = (b[6] & 0x0f) | 0x50 // version 5
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
