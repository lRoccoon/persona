package extmgr

import (
	"context"
	"strings"
	"sync"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The extension manager's side of the Lark meeting service (internal/modules/lark/meetingbot):
// a thin Host adapter and lazy lookup behind botport. When the lark module is absent or switched off,
// larkMeeting returns botport.NopMeetingService().

var _ botport.MeetingHost = (*larkMeetingHost)(nil)

type larkMeetingHost struct{ h *Manager }

func (a larkMeetingHost) BotClient() (botport.MeetingClient, string, string, string, bool) {
	b := &a.h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		_ = a.h.loadBotsLocked(context.Background())
	}
	if b.api == nil || !b.set.Enabled || b.set.Owner == nil {
		return nil, "", "", "", false
	}
	return b.api, b.set.Owner.OpenID, b.set.Owner.ChatID, b.info.OpenID, true
}

func (a larkMeetingHost) MeetingsEnabled() bool {
	b := &a.h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		_ = a.h.loadBotsLocked(context.Background())
	}
	return b.set.Enabled && b.set.Owner != nil && b.set.Features.Meetings
}

func (a larkMeetingHost) Capture() recordingwire.Capture {
	return a.h.RecordingCapture()
}

func (a larkMeetingHost) HasMeetingAudio(kind string) bool {
	return a.h.HasMeetingAudio(kind)
}

func (a larkMeetingHost) DialMeetingAudio(ctx context.Context, kind string) (botport.MeetingAudioConn, error) {
	conn, done, err := a.h.MeetingAudioDial(ctx, kind)
	if err != nil {
		return nil, err
	}
	return &wsMeetingAudioConn{conn: conn, done: done}, nil
}

type wsMeetingAudioConn struct {
	conn *websocket.Conn
	done func()
	once sync.Once
}

func (w *wsMeetingAudioConn) Read(ctx context.Context) (bool, []byte, error) {
	typ, data, err := w.conn.Read(ctx)
	return typ == websocket.MessageBinary, data, err
}

func (w *wsMeetingAudioConn) WriteText(ctx context.Context, data []byte) error {
	return w.conn.Write(ctx, websocket.MessageText, data)
}

func (w *wsMeetingAudioConn) Close() error {
	var err error
	w.once.Do(func() {
		err = w.conn.CloseNow()
		if w.done != nil {
			w.done()
		}
	})
	return err
}

func (a larkMeetingHost) MeetingPreferences(ctx context.Context) (transcription, attendance string) {
	if a.h == nil || a.h.store == nil {
		return "", ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	readCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		readCtx, cancel = context.WithTimeout(ctx, botSettingsReadTimeout)
		defer cancel()
	}
	var stored struct {
		MeetingTranscriptionDefault *string `json:"meeting_transcription_default,omitempty"`
		MeetingAttendanceDefault    *string `json:"meeting_attendance_default,omitempty"`
	}
	if ok, err := a.h.store.Setting(readCtx, "assistant", &stored); err != nil || !ok {
		return "", ""
	}
	if stored.MeetingTranscriptionDefault != nil {
		transcription = strings.TrimSpace(*stored.MeetingTranscriptionDefault)
	}
	if stored.MeetingAttendanceDefault != nil {
		attendance = strings.TrimSpace(*stored.MeetingAttendanceDefault)
	}
	return transcription, attendance
}

func (a larkMeetingHost) RunContext() context.Context {
	b := &a.h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	return a.h.meetingRunContextLocked()
}

func (a larkMeetingHost) Logf(format string, args ...any) { a.h.logf(format, args...) }

func (a larkMeetingHost) UserLang() i18n.Lang { return a.h.userLang() }

func (a larkMeetingHost) Audit(ctx context.Context, action string, detail map[string]any) {
	a.h.auditBot(ctx, botRecord{action: action, detail: detail})
}

func (a larkMeetingHost) IsMember() bool { return a.h.isMember() }

func (h *Manager) meetingRunContextLocked() context.Context {
	if h.bots.base != nil {
		return h.bots.base
	}
	if h.ctx != nil {
		return h.ctx
	}
	return context.Background()
}

// larkMeeting returns this manager's Lark meeting service, falling back to botport.NopMeetingService()
// when the lark module is absent, switched off, or has no meeting implementation wired.
func (h *Manager) larkMeeting() botport.MeetingService {
	if !botport.Available(h.modules()) {
		return botport.NopMeetingService()
	}
	h.bots.meetingMu.Lock()
	defer h.bots.meetingMu.Unlock()
	if h.bots.meeting == nil {
		h.bots.meeting = botport.NewMeetingService(&larkMeetingHost{h})
	}
	return h.bots.meeting
}

func (h *Manager) larkMeetingStart(ctx context.Context) {
	h.larkMeeting().Start(ctx)
}
