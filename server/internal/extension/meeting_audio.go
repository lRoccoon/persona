package extension

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
)

// MeetingAudioItem is a contribution to meeting_audio: a manager-only HTTP/WebSocket stream provider that supplies
// decoded meeting audio for the listed capture kinds (docs/extensions/extensions.md "Meeting audio"). Only the manager
// dials /meeting-audio/<id>/ws on the extension's own socket; external app requests never reach it.
type MeetingAudioItem = wire.MeetingAudioItem

const (
	meetingAudioNameMost  = 80
	meetingAudioKindsMost = 8
)

func init() {
	Points["meeting_audio"] = Point{
		Name: "meeting_audio", Namespace: "meeting_audio", Version: 1, NeedsHTTP: true,
		Item: func(raw json.RawMessage) (string, error) {
			var item MeetingAudioItem
			if err := strict(raw, &item); err != nil {
				return "", err
			}
			id := item.ID.String()
			if !idPattern.MatchString(id) {
				return id, fmt.Errorf("meeting_audio id %q: a-z0-9_-", id)
			}
			if item.Name != "" && !shortText(item.Name, meetingAudioNameMost) {
				return id, fmt.Errorf("meeting_audio %s: name must have 1 to %d characters of plain text", id, meetingAudioNameMost)
			}
			if len(item.Kinds) == 0 || len(item.Kinds) > meetingAudioKindsMost {
				return id, fmt.Errorf("meeting_audio %s: 1 to %d kinds", id, meetingAudioKindsMost)
			}
			for i, k := range item.Kinds {
				if !idPattern.MatchString(k) {
					return id, fmt.Errorf("meeting_audio %s: kind %q: a-z0-9_-", id, k)
				}
				if slices.Contains(item.Kinds[:i], k) {
					return id, fmt.Errorf("meeting_audio %s: kind %q twice", id, k)
				}
			}
			return id, nil
		},
	}
	catalogItemTypes["meeting_audio"] = reflect.TypeFor[MeetingAudioItem]()
}

// MeetingAudio lists the meeting audio stream contributions declared by the manifest.
func (m *Manifest) MeetingAudio() []MeetingAudioItem {
	if m == nil {
		return nil
	}
	var out []MeetingAudioItem
	_ = json.Unmarshal(m.Contributes["meeting_audio"], &out)
	return out
}
