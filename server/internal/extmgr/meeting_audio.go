package extmgr

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/coder/websocket"
)

// Meeting audio capture streams (docs/extensions/extensions.md "Meeting audio"): the manager's access to installed
// meeting_audio contributions. Only the manager dials them over the extension's own socket under
// /meeting-audio/{cid}/ws; external app requests under /meeting-audio/ are refused (meetingAudioPath).

const (
	meetingAudioPoint    = "meeting_audio"
	meetingAudioSegment  = "meeting-audio"
	meetingAudioReadMost = 1 << 20
)

// ErrNoMeetingAudio reports that no enabled, permission-granted meeting_audio contribution handles the capture kind.
var ErrNoMeetingAudio = errors.New("no meeting audio contribution is running")

// HasMeetingAudio reports whether an enabled, problem-free, permission-granted extension contributes a meeting_audio
// provider for kind (such as "lark") with an active HTTP process host.
func (h *Manager) HasMeetingAudio(kind string) bool {
	if h == nil || h.extensions == nil {
		return false
	}
	hp, cid, _ := h.extensions.meetingAudioProvider(kind)
	return hp != nil && cid != ""
}

// MeetingAudioDial opens one stream socket (/meeting-audio/{cid}/ws) on the matching meeting_audio contribution for
// kind. done ends the extension's open HTTP request once the stream is over (calling it again does nothing). The
// returned socket is not tied to ctx past the handshake.
func (h *Manager) MeetingAudioDial(ctx context.Context, kind string) (conn *websocket.Conn, done func(), err error) {
	if h == nil || h.extensions == nil {
		return nil, nil, ErrNoMeetingAudio
	}
	hp, cid, extra := h.extensions.meetingAudioProvider(kind)
	if hp == nil || cid == "" {
		return nil, nil, ErrNoMeetingAudio
	}
	if extra > 0 {
		h.logf("meeting_audio: multiple enabled providers handle kind %q; using %s/%s", kind, hp.id, cid)
	}
	end, err := hp.proc.BeginHTTP(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("meeting_audio %s/%s: %w (%v)", hp.id, cid, ErrNoMeetingAudio, err)
	}
	if !hp.proc.Ready() {
		end()
		return nil, nil, fmt.Errorf("meeting_audio %s/%s: %w", hp.id, cid, ErrNoMeetingAudio)
	}
	conn, res, err := websocket.Dial(ctx, "ws://plugin/"+meetingAudioSegment+"/"+cid+"/ws", &websocket.DialOptions{HTTPClient: hp.client})
	if err != nil {
		end()
		if res != nil {
			return nil, nil, fmt.Errorf("meeting_audio %s/%s: stream refused with %s", hp.id, cid, res.Status)
		}
		return nil, nil, fmt.Errorf("meeting_audio %s/%s: %w", hp.id, cid, err)
	}
	conn.SetReadLimit(meetingAudioReadMost)
	var once sync.Once
	return conn, func() { once.Do(end) }, nil
}

// meetingAudioProvider returns the first enabled, problem-free, permission-granted extension (in sorted ID order)
// whose active manifest contributes a meeting_audio item listing kind, along with the count of additional matches.
func (ps *extensions) meetingAudioProvider(kind string) (hp *hubExtension, cid string, extra int) {
	kind = strings.TrimSpace(kind)
	if ps == nil || ps.reg == nil || kind == "" {
		return nil, "", 0
	}
	for _, p := range ps.reg.Snapshots() {
		if !p.Record.Enabled || p.Problem != "" || p.Manifest == nil || !p.Record.Granted.MeetingAudio {
			continue
		}
		for _, item := range p.Manifest.MeetingAudio() {
			if !slices.Contains(item.Kinds, kind) {
				continue
			}
			cand := ps.get(p.Record.ID)
			if cand == nil || cand.proc == nil || cand.client == nil {
				continue
			}
			if hp == nil {
				hp, cid = cand, item.ID.String()
			} else {
				extra++
			}
			break
		}
	}
	return hp, cid, extra
}

// meetingAudioPath says whether rest, a path on an extension's own HTTP side (the part after
// /api/v1/extensions/<id>), is under /meeting-audio/: the manager's only, never the apps' forward.
func meetingAudioPath(rest string) bool {
	first, _, _ := strings.Cut(strings.TrimPrefix(path.Clean("/"+rest), "/"), "/")
	return strings.EqualFold(first, meetingAudioSegment)
}
