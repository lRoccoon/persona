package writers

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A room meeting keeps its role in meeting.json, never in meta.json: after an upload, a role change and the trim,
// meta.json carries no attendance and no attending_session, so an older manager after a rollback feeds nothing.
// The top-level attendance fields are ignored beside room; an upload without room turns the role off and the meeting
// stays a room meeting.
func TestRoomMeetingNeverInMeta(t *testing.T) {
	now := time.Date(2026, 11, 10, 14, 0, 0, 0, goldenZone)
	e := goldenEngine(t, nil)
	var changed [][]string
	e.MeetingChanged = func(id string, parts []string) { changed = append(changed, parts) }
	start := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	body := func(rev int, extra string) string {
		return `{"revision":` + string(rune('0'+rev)) + `,"started_at":"` + start + `","device":"phone","kind":"meeting","segments":[]` + extra + `}`
	}
	noMeta := func(step string) {
		t.Helper()
		keys := metaKeys(t, e, recID)
		if _, ok := keys["attendance"]; ok {
			t.Errorf("%s: meta.json carries attendance: %s", step, keys["attendance"])
		}
		if _, ok := keys["attending_session"]; ok {
			t.Errorf("%s: meta.json carries attending_session", step)
		}
	}

	put, err := e.PutRecording(recID, roomUploadJSON(t, body(1, `,"room":{"attendance":"participant"},"attendance":"listener","attending_session":{"machine_id":"m","session_id":"s"},"private":false`)), now)
	if err != nil || put.Status != RecordingStored || put.Attendance != AttendanceParticipant || !put.Room || put.AttendanceProblem != "" {
		t.Fatalf("put %+v %v", put, err)
	}
	noMeta("upload")
	r := recordingNow(t, e, recID)
	if !r.RoomMeeting() || r.AttendanceRole() != AttendanceParticipant || r.AttendingSession != nil || !r.MarkedNotPrivate() {
		t.Fatalf("stored %+v %+v", r, r.Conv)
	}
	if v := r.Conv.RoomView(); v == nil || v.State != RoomNone || v.SessionID != "" {
		t.Fatalf("room %+v", v)
	}
	if len(changed) != 1 || !slices.Equal(changed[0], []string{PartRoom, PartPrivate}) || r.Conv.Revs[PartRoom] != 1 || r.Conv.Revs[PartPrivate] != 1 {
		t.Fatalf("changed %v revs %v", changed, r.Conv.Revs)
	}

	// A role change; private is taken only while there is none.
	put, _ = e.PutRecording(recID, roomUploadJSON(t, body(2, `,"room":{"attendance":"listener"},"private":true`)), now)
	r = recordingNow(t, e, recID)
	if put.Attendance != AttendanceListener || r.AttendanceRole() != AttendanceListener || !r.MarkedNotPrivate() {
		t.Fatalf("role change %+v %+v", put, r.Conv)
	}
	noMeta("role change")

	// Without room: off, still a room meeting, its top-level attendance ignored.
	put, _ = e.PutRecording(recID, roomUploadJSON(t, body(3, `,"attendance":"participant"`)), now)
	r = recordingNow(t, e, recID)
	if put.Attendance != AttendanceOff || !put.Room || !r.RoomMeeting() || r.Attending() || r.Attendance != "" {
		t.Fatalf("without room %+v %+v", put, r)
	}
	noMeta("without room")
	if _, _, err := e.LiveAppend(recID, 0, []LiveSegment{{Text: "x"}}); !errors.Is(err, ErrNotAttending) {
		t.Errorf("off: %v", err)
	}

	// The trim keeps meeting.json (the mark, the room to delete); still nothing in meta.json, and attended no more.
	e.PutRecording(recID, roomUploadJSON(t, body(4, `,"room":{"attendance":"participant"}`)), now)
	r = recordingNow(t, e, recID)
	putMeetingMinutes(t, e, recID, Minutes{Version: 1, Title: "Design review", When: "w"})
	trimRecording(t, e, string(r.ID), now)
	noMeta("trim")
	r = recordingNow(t, e, recID)
	if !r.RoomMeeting() || r.Attending() || !r.MarkedNotPrivate() {
		t.Fatalf("trimmed %+v %+v", r, r.Conv)
	}
	if _, err := os.Stat(ws(e.Store).path(KindRecording, recID, meetingFile)); err != nil {
		t.Fatalf("the trim removed meeting.json: %v", err)
	}
	// That meeting.json is not searched is the knowledge base's own rule and test (internal/kb,
	// TestRecordingBookkeepingIsNotSearched).
}

// room takes #2981's roles and rules: an unknown role or one on a recording that is not a meeting is off with the
// problem; a room that is not an object counts as absent; a private that is not a boolean is ignored, and a note's
// private is never taken.
func TestRoomUploadRoles(t *testing.T) {
	now := time.Date(2026, 11, 10, 14, 0, 0, 0, goldenZone)
	start := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	for _, c := range []struct {
		name, extra       string
		room, private     bool
		role, problem     string
		markedNotPrivate  bool
		markedAnyPrivates bool
	}{
		{"listener", `"kind":"meeting","room":{"attendance":"listener"}`, true, false, AttendanceListener, "", false, false},
		{"notes (#8851)", `"kind":"meeting","room":{"attendance":" Notes "}`, true, false, AttendanceNotes, "", false, false},
		{"notes on a note", `"kind":"note","room":{"attendance":"notes"}`, true, false, AttendanceOff, AttendanceNotMeeting, false, false},
		{"off", `"kind":"meeting","room":{"attendance":"off"},"private":false`, true, false, AttendanceOff, "", true, true},
		{"empty room", `"kind":"meeting","room":{}`, true, false, AttendanceOff, "", false, false},
		{"unknown", `"kind":"meeting","room":{"attendance":"speaker"}`, true, false, AttendanceOff, AttendanceUnknownRole, false, false},
		{"not a string", `"kind":"meeting","room":{"attendance":3}`, true, false, AttendanceOff, AttendanceUnknownRole, false, false},
		{"a note", `"kind":"note","room":{"attendance":"listener"},"private":false`, true, false, AttendanceOff, AttendanceNotMeeting, false, false},
		{"room not an object", `"kind":"meeting","room":"participant","attendance":"listener"`, false, false, AttendanceListener, "", false, false},
		{"private not a boolean", `"kind":"meeting","room":{"attendance":"listener"},"private":"no"`, true, false, AttendanceListener, "", false, false},
		{"private alone", `"kind":"meeting","private":true`, false, true, AttendanceOff, "", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := goldenEngine(t, nil)
			u := roomUploadJSON(t, `{"revision":1,"started_at":"`+start+`","device":"phone","segments":[],`+c.extra+`}`)
			put, err := e.PutRecording(recID, u, now)
			if err != nil || put.Room != c.room || put.Attendance != c.role || put.AttendanceProblem != c.problem {
				t.Fatalf("put %+v %v", put, err)
			}
			r := recordingNow(t, e, recID)
			if answering := c.role == AttendanceListener || c.role == AttendanceParticipant; r.Answering() != answering || r.Attending() != (c.role != AttendanceOff) {
				t.Fatalf("answering %v attending %v for %s", r.Answering(), r.Attending(), c.role)
			}
			if r.RoomMeeting() != c.room || r.MarkedNotPrivate() != c.markedNotPrivate || (r.Conv != nil && r.Conv.Private != nil) != c.markedAnyPrivates {
				t.Fatalf("stored %+v", r.Conv)
			}
		})
	}
}

// The mark: PUT …/private sets it any time (a trimmed recording too), only on a meeting as #2981 counts them; the
// upload's first private never undoes it; detail.meta shows it with the room.
func TestPrivateMarkAndDetail(t *testing.T) {
	now := time.Date(2026, 11, 10, 14, 0, 0, 0, goldenZone)
	e := goldenEngine(t, nil)
	if _, err := e.SetPrivate(recID, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("no upload: %v", err)
	}
	note := "11111111-1111-4111-8111-111111111111"
	putRecording(t, e, note, recUpload(1, now, true, "hello"), now)
	if _, err := e.SetPrivate(note, true); !errors.Is(err, ErrNotMeeting) {
		t.Errorf("a note: %v", err)
	}
	changeRecordingMeta(t, e, note, func(r *Recording) { r.MinutesAsked = true })
	if _, err := e.SetPrivate(note, false); err != nil {
		t.Errorf("minutes asked: %v", err)
	}

	u := meetingUpload(1, now, "We keep the cap")
	u.SetRoom(AttendanceParticipant)
	u.Private = new(false)
	putRecording(t, e, recID, u, now)
	m, err := e.SetPrivate(recID, true)
	if err != nil || m.Private == nil || !*m.Private || m.Revs[PartPrivate] != 2 {
		t.Fatalf("mark %+v %v", m, err)
	}
	u.Revision, u.Private = 2, new(false)
	putRecording(t, e, recID, u, now)
	if r := recordingNow(t, e, recID); r.MarkedNotPrivate() {
		t.Fatal("an upload undid the mark")
	}
	if _, err := e.MeetingUpdate(recID, func(m *Meeting, _ Recording) error {
		m.Room.State, m.Room.MachineID, m.Room.SessionID, m.Room.Started = RoomReady, "server", "room-1", true
		m.Followup = &MeetingFollowup{MachineID: "server", SessionID: "fu-1"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, err := e.Get(KindRecording, recID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Attendance       string          `json:"attendance"`
		AttendingSession json.RawMessage `json:"attending_session"`
		Private          *bool           `json:"private"`
		Room             *RoomView       `json:"room"`
		Followup         *ConvView       `json:"followup"`
	}
	if err := json.Unmarshal(d.Meta, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Attendance != AttendanceParticipant || meta.AttendingSession != nil || meta.Private == nil || !*meta.Private ||
		meta.Room == nil || *meta.Room != (RoomView{State: RoomReady, MachineID: "server", SessionID: "room-1"}) ||
		meta.Followup == nil || meta.Followup.SessionID != "fu-1" {
		t.Fatalf("detail.meta %s", d.Meta)
	}
	if strings.Contains(string(d.Meta), "revs") || strings.Contains(string(d.Meta), "op_id") {
		t.Fatalf("bookkeeping in detail.meta: %s", d.Meta)
	}

	// A trimmed recording takes the mark too.
	putMeetingMinutes(t, e, recID, Minutes{Version: 1, Title: "x", When: "y"})
	trimRecording(t, e, recID, now)
	if _, err := e.SetPrivate(recID, false); err != nil {
		t.Fatalf("trimmed: %v", err)
	}
	if _, err := e.DeleteRecording(recID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SetPrivate(recID, false); !errors.Is(err, ErrRecordingDeleted) {
		t.Errorf("deleted: %v", err)
	}
}

// The room's ids show only once it started, never with none or deleted; its problem only while unavailable.
func TestRoomView(t *testing.T) {
	for _, c := range []struct {
		room MeetingRoom
		want RoomView
	}{
		{MeetingRoom{}, RoomView{State: RoomNone}},
		{MeetingRoom{State: RoomStarting, MachineID: "m", SessionID: "s", Pending: true}, RoomView{State: RoomStarting}},
		{MeetingRoom{State: RoomReady, MachineID: "m", SessionID: "s", Started: true}, RoomView{State: RoomReady, MachineID: "m", SessionID: "s"}},
		{MeetingRoom{State: RoomUnavailable, Problem: RoomNodeTooOld}, RoomView{State: RoomUnavailable, Problem: RoomNodeTooOld}},
		{MeetingRoom{State: RoomUnavailable, Problem: RoomStartFailed, MachineID: "m", SessionID: "s"}, RoomView{State: RoomUnavailable, Problem: RoomStartFailed}},
		{MeetingRoom{State: RoomEnded, Problem: RoomStartFailed, MachineID: "m", SessionID: "s", Started: true}, RoomView{State: RoomEnded, MachineID: "m", SessionID: "s"}},
		{MeetingRoom{State: RoomDeleted, MachineID: "m", SessionID: "s", Started: true}, RoomView{State: RoomDeleted}},
	} {
		room := c.room
		if got := (Meeting{Room: &room}).RoomView(); *got != c.want {
			t.Errorf("%+v: %+v, want %+v", c.room, *got, c.want)
		}
	}
	if (Meeting{}).RoomView() != nil || (Meeting{Followup: &MeetingFollowup{SessionID: "f", Pending: true}}).FollowupView() != nil {
		t.Error("views of what is not there")
	}
}

// Asks changing raise their revision and tell MeetingChanged; other changes of the live log do not.
func TestAsksRevision(t *testing.T) {
	now := time.Date(2026, 11, 10, 14, 0, 0, 0, goldenZone)
	e := goldenEngine(t, nil)
	putRecording(t, e, recID, attendedUpload(1, now, AttendanceListener), now)
	var changed []string
	e.MeetingChanged = func(_ string, parts []string) { changed = append(changed, parts...) }
	l, err := e.LiveUpdate(recID, func(l *Live, _ Recording) error { l.Asks = append(l.Asks, LiveAsk{ID: "a"}); return nil })
	if err != nil || l.AsksRev != 1 || !slices.Equal(changed, []string{PartAsks}) {
		t.Fatalf("%+v %v %v", l, err, changed)
	}
	l, _ = e.LiveUpdate(recID, func(l *Live, _ Recording) error { l.Fed = 3; return nil })
	if l.AsksRev != 1 || len(changed) != 1 {
		t.Fatalf("a change that is not the asks: %+v %v", l, changed)
	}
}

// An upload that changes a meeting field never writes back what it read before taking meeting.json's lock: the
// private mark a PUT …/private set meanwhile stays, and its revision does not go back down.
func TestUploadKeepsAMeetingUpdateMadeMeanwhile(t *testing.T) {
	now := time.Date(2026, 11, 10, 14, 0, 0, 0, goldenZone)
	e := goldenEngine(t, nil)
	start := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	body := func(rev int, role string) string {
		return `{"revision":` + string(rune('0'+rev)) + `,"started_at":"` + start + `","device":"phone","kind":"meeting","segments":[],"room":{"attendance":"` + role + `"},"private":false}`
	}
	if _, err := e.PutRecording(recID, roomUploadJSON(t, body(1, AttendanceListener)), now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SetPrivate(recID, true); err != nil { // after the upload below read the recording, before its lock
		t.Fatal(err)
	}
	u := roomUploadJSON(t, body(2, AttendanceParticipant))
	u.Kind = RecordingMeeting
	m, parts, err := e.eng().putMeetingFields(recID, &u, now)
	if err != nil {
		t.Fatal(err)
	}
	if m.Private == nil || !*m.Private || m.Revs[PartPrivate] != 2 || !slices.Equal(parts, []string{PartRoom}) {
		t.Fatalf("the mark set meanwhile was written over: %+v %v %v", m.Private, m.Revs, parts)
	}
	if r := recordingNow(t, e, recID); r.MarkedNotPrivate() || r.Conv.Room.Attendance != AttendanceParticipant {
		t.Fatalf("stored %+v", r.Conv)
	}
}

// A lean room's record (#8253): its batching and bookkeeping go through meeting.json and back, and their changes raise
// no revision and tell MeetingChanged nothing (the apps see nothing new); a change the apps read still does. An older
// manager's meeting.json, without them, reads as an older room.
func TestMeetingRoomLeanRaisesNoRevision(t *testing.T) {
	now := time.Date(2026, 11, 10, 14, 0, 0, 0, goldenZone)
	e := goldenEngine(t, nil)
	start := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	body := `{"revision":1,"started_at":"` + start + `","device":"phone","kind":"meeting","segments":[],"room":{"attendance":"listener"}}`
	if _, err := e.PutRecording(recID, roomUploadJSON(t, body), now); err != nil {
		t.Fatal(err)
	}
	var changed [][]string
	e.MeetingChanged = func(_ string, parts []string) { changed = append(changed, parts) }
	m, err := e.MeetingUpdate(recID, func(m *Meeting, _ Recording) error {
		m.Room.State, m.Room.Batching = RoomStarting, RoomBatchingLean
		return nil
	})
	if err != nil || len(changed) != 1 || !slices.Equal(changed[0], []string{PartRoom}) {
		t.Fatalf("a change the apps read: %v %v", err, changed)
	}
	rev := m.Revs[PartRoom]
	m, err = e.MeetingUpdate(recID, func(m *Meeting, _ Recording) error {
		m.Room.Lean = MeetingRoomLean{ListsAt: now, SpanAt: 120, CompactStartedAt: now, CompactFed: 450, Attempts: 1}
		return nil
	})
	if err != nil || m.Revs[PartRoom] != rev || len(changed) != 1 {
		t.Fatalf("the bookkeeping raised a revision: %v %v %v", err, m.Revs, changed)
	}
	got, _, err := e.MeetingRead(recID)
	if err != nil || got.Room.Batching != RoomBatchingLean || got.Room.Lean.SpanAt != 120 || got.Room.Lean.CompactFed != 450 || !got.Room.Lean.CompactStartedAt.Equal(now) {
		t.Fatalf("read back %+v %v", got.Room, err)
	}
	raw, err := os.ReadFile(ws(e.Store).path(KindRecording, recID, meetingFile))
	if err != nil || !strings.Contains(string(raw), `"batching": 2`) || !strings.Contains(string(raw), `"compact_fed": 450`) {
		t.Fatalf("meeting.json %s %v", raw, err)
	}
	if m, err := e.MeetingUpdate(recID, func(m *Meeting, _ Recording) error { m.Room.Lean = MeetingRoomLean{}; return nil }); err != nil ||
		m.Revs[PartRoom] != rev || strings.Contains(mustJSON(t, m), `"lean"`) {
		t.Fatalf("cleared %v %v", m, err)
	}
	// An older manager's file: no batching, no bookkeeping.
	var older Meeting
	if err := json.Unmarshal([]byte(`{"room":{"attendance":"listener","state":"ready","session_id":"s","started":true}}`), &older); err != nil ||
		older.Room.Batching != 0 || older.Room.Lean != (MeetingRoomLean{}) {
		t.Fatalf("an older file %+v %v", older.Room, err)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCapturePersistenceAndActiveCaptures(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	e := goldenEngine(t, nil)
	e.TranscriptionReady = func() bool { return true }

	var changed [][]string
	e.MeetingChanged = func(_ string, parts []string) { changed = append(changed, parts) }

	activeID := "11111111-1111-4111-8111-111111111111"
	completeID := "22222222-2222-4222-8222-222222222222"
	stoppedID := "33333333-3333-4333-8333-333333333333"
	endedID := "44444444-4444-4444-8444-444444444444"
	plainID := "55555555-5555-4555-8555-555555555555"

	joined := now.Add(-2 * time.Minute)
	u := RecordingUpload{
		Revision:      1,
		StartedAt:     joined,
		Duration:      30,
		Language:      "en-US",
		Device:        recordingwire.DeviceLark,
		Title:         "Sprint planning",
		Kind:          RecordingMeeting,
		Calendar:      &RecordingCalendar{Title: "Sprint planning", Attendees: []string{"Alice", "Bo"}},
		Segments:      []RecordingSegment{{Start: 1, End: 4, Text: "Initial caption."}},
		Transcription: TranscriptionHub,
		Capture: &recordingwire.MeetingCapture{
			Kind:      recordingwire.CaptureKindLark,
			MeetingID: "7123456789",
			MeetingNo: "123456789",
			BotOpenID: "ou_bot_1",
			PageToken: "tok_1",
			JoinedAt:  joined,
		},
	}
	u.SetRoom(AttendanceListener)

	if put, err := e.PutRecording(activeID, u, now); err != nil || put.Status != RecordingStored || put.Transcription != TranscriptionHub {
		t.Fatalf("put active lark meeting: %+v %v", put, err)
	}
	raw, err := os.ReadFile(ws(e.Store).path(KindRecording, activeID, meetingFile))
	if err != nil {
		t.Fatalf("read meeting.json: %v", err)
	}
	for _, want := range []string{`"capture"`, `"kind": "lark"`, `"meeting_id": "7123456789"`, `"meeting_no": "123456789"`, `"bot_open_id": "ou_bot_1"`, `"page_token": "tok_1"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("meeting.json missing %s:\n%s", want, raw)
		}
	}

	// Updating page_token persists without bumping live-view revisions.
	changedBefore := len(changed)
	if err := e.UpdateCapturePageToken(activeID, "tok_2"); err != nil {
		t.Fatalf("UpdateCapturePageToken: %v", err)
	}
	if len(changed) != changedBefore {
		t.Fatalf("UpdateCapturePageToken unexpectedly notified apps: %v", changed[changedBefore:])
	}
	m, rec, err := e.MeetingRead(activeID)
	if err != nil || m.Capture == nil || m.Capture.PageToken != "tok_2" || rec.Device != recordingwire.DeviceLark {
		t.Fatalf("after page_token update: m=%+v rec.Device=%q err=%v", m.Capture, rec.Device, err)
	}

	// Subsequent upload without Capture preserves existing capture metadata and page_token.
	u2 := u
	u2.Revision = 2
	u2.Capture = nil
	u2.Segments = append(slices.Clone(u.Segments), RecordingSegment{Start: 5, End: 8, Text: "Second caption."})
	if put, err := e.PutRecording(activeID, u2, now); err != nil || put.Status != RecordingStored {
		t.Fatalf("second put: %+v %v", put, err)
	}
	m, _, err = e.MeetingRead(activeID)
	if err != nil || m.Capture == nil || m.Capture.PageToken != "tok_2" || m.Capture.MeetingID != "7123456789" {
		t.Fatalf("capture lost on subsequent upload: %+v %v", m.Capture, err)
	}

	// Invalid capture kind is refused.
	bad := u
	bad.Revision = 3
	bad.Capture = &recordingwire.MeetingCapture{Kind: "other"}
	if _, err := e.PutRecording(activeID, bad, now); !errors.Is(err, ErrBadRecording) {
		t.Fatalf("invalid capture kind: got %v, want ErrBadRecording", err)
	}

	// Seed completed, stopped, ended-at, and non-capture recordings to verify ActiveCaptures filters them out.
	uComp := u
	uComp.Complete = true
	if _, err := e.PutRecording(completeID, uComp, now); err != nil {
		t.Fatalf("put complete: %v", err)
	}
	if _, err := e.PutRecording(stoppedID, u, now); err != nil {
		t.Fatalf("put stopped: %v", err)
	}
	if _, _, err := e.StopRecording(stoppedID, now); err != nil {
		t.Fatalf("StopRecording: %v", err)
	}
	endAt := now.Add(-10 * time.Second)
	uEnded := u
	uEnded.EndedAt = &endAt
	if _, err := e.PutRecording(endedID, uEnded, now); err != nil {
		t.Fatalf("put ended: %v", err)
	}
	uPlain := u
	uPlain.Device = "computer"
	uPlain.Capture = nil
	if _, err := e.PutRecording(plainID, uPlain, now); err != nil {
		t.Fatalf("put plain: %v", err)
	}
	if err := e.UpdateCapturePageToken(plainID, "tok"); !errors.Is(err, recordingwire.ErrNoCapture) {
		t.Fatalf("UpdateCapturePageToken without capture: got %v, want ErrNoCapture", err)
	}

	active := e.ActiveCaptures(recordingwire.CaptureKindLark)
	if len(active) != 1 {
		t.Fatalf("ActiveCaptures returned %d entries, want 1: %+v", len(active), active)
	}
	got := active[0]
	if string(got.ID) != activeID || got.Revision != 2 || got.Device != recordingwire.DeviceLark ||
		got.Capture.Kind != recordingwire.CaptureKindLark || got.Capture.MeetingID != "7123456789" ||
		got.Capture.MeetingNo != "123456789" || got.Capture.BotOpenID != "ou_bot_1" ||
		got.Capture.PageToken != "tok_2" || got.Transcription != TranscriptionHub ||
		got.Attendance != AttendanceListener || len(got.Segments) != 2 ||
		got.Calendar == nil || !slices.Equal(got.Calendar.Attendees, []string{"Alice", "Bo"}) {
		t.Fatalf("unexpected ActiveCapture: %+v", got)
	}
}
