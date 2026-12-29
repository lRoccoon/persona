package meetingbook

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// meetingRoomDir is where the rooms' directories are on the assistant's computer, relative to the home as the node
// expands it.
var meetingRoomDir = path.Join(compat.StateDir, "guest-meeting")

// roomDeleteWait bounds one request to a node to delete a room.
const roomDeleteWait = 30 * time.Second

// leftRoom is a meeting's room to delete.
type leftRoom struct {
	recording recordingwire.ID
	target    SessionRef
}

// SweepRooms deletes the rooms whose transcript is cut (docs/assistant/meeting-minutes.md "Deletion"), at every
// retention pass. A computer that is offline is asked again at the next one. Nothing is deleted while recording is off
// or not ready, on a read-only knowledge base, or while the origin records cannot be read.
func (r *RecordingRuntime) SweepRooms(ctx context.Context, e *kb.Engine) {
	if r == nil || r.ports == nil || e == nil || e.Store == nil || e.Store.ReadOnly() {
		return
	}
	assistant, ok := r.ports.c5c2.(*c5c2Assistant)
	if !ok || assistant.deps.RoomHost == nil {
		return
	}
	_, _, release, err := r.Enter(ctx)
	if err != nil {
		return
	}
	defer release()
	host := assistant.deps.RoomHost
	for _, room := range leftRooms(e, host) {
		if ctx.Err() != nil {
			return
		}
		deleteRoom(ctx, host, e.RecordingCore(), room)
	}
}

// leftRooms are the rooms to delete: a trimmed recording's, and those the origin records name that roomLeft finds.
func leftRooms(e *kb.Engine, host MeetingRoomHost) []leftRoom {
	origins, ok := host.ConversationOrigins()
	if !ok {
		return nil
	}
	var rooms []leftRoom
	seen := map[string]bool{}
	for _, rec := range e.Store.Recordings() {
		if !rec.Trimmed() || rec.Conv == nil || rec.Conv.Room == nil {
			continue
		}
		if rm := rec.Conv.Room; rm.SessionID != "" && rm.State != recordingwire.RoomDeleted {
			rooms = append(rooms, leftRoom{rec.ID, SessionRef{MachineID: rm.MachineID, SessionID: rm.SessionID}})
			seen[rm.SessionID] = true
		}
	}
	for _, session := range slices.Sorted(maps.Keys(origins)) {
		o := origins[session]
		if o.Origin != c5c2OriginMeeting || seen[session] {
			continue
		}
		room := SessionRef{MachineID: o.Machine, SessionID: session}
		if id, ok := recordingwire.ParseID(o.Ref); ok && roomLeft(e, host, id, room) {
			rooms = append(rooms, leftRoom{id, room})
		}
	}
	return rooms
}

// roomLeft: room, started for recording id, is no longer the recording's: the recording is deleted, gone or trimmed, or
// its meeting is over and its meeting.json names another room, on another computer. One on the same computer waits for
// the recording to go: a recording's rooms share its directory there, which goes with the first one deleted. So does the
// id derived for the recording: the room named may be that one, under the id its runtime gave it. A meeting.json that
// names none decides nothing: a room the host starts is known by its origin record only. A recording that cannot be
// read is not gone.
func roomLeft(e *kb.Engine, host MeetingRoomHost, id recordingwire.ID, room SessionRef) bool {
	m, rec, err := e.MeetingRead(string(id))
	switch {
	case errors.Is(err, recordingwire.ErrRecordingDeleted):
		return true
	case errors.Is(err, kbwire.ErrNotFound):
		_, serr := os.Stat(filepath.Dir(e.RecordingCore().Path(id, recordingwire.FileMeta)))
		return errors.Is(serr, fs.ErrNotExist)
	case err != nil:
		return false
	case rec.Trimmed():
		return true
	}
	over := rec.Complete || rec.EndedAt != nil
	return over && m.Room != nil && m.Room.SessionID != "" && m.Room.SessionID != room.SessionID &&
		room.SessionID != MeetingRoomSessionID(string(id)) && !host.SameMachine(m.Room.MachineID, room.MachineID)
}

// deleteRoom has the room's computer remove its process, transcript and files, then forgets it: meeting.json (while
// the recording keeps one) says deleted, and its guest and origin records go. When the computer could not be asked
// everything stays for the next pass, the room as ended: a copy is still there.
func deleteRoom(ctx context.Context, host MeetingRoomHost, core recordingwire.Core, room leftRoom) {
	machine, session := room.target.MachineID, room.target.SessionID
	callCtx, cancel := context.WithTimeout(ctx, roomDeleteWait)
	defer cancel()
	err := host.Call(callCtx, machine, assistantwire.DeviceAssistantGuestDelete,
		map[string]any{"dir": path.Join(meetingRoomDir, string(room.recording)), "session_id": session}, nil)
	if err != nil {
		host.Logf("meeting %s: delete its room: %v", room.recording, err)
		setRoom(host, core, room, func(rm *recordingwire.MeetingRoom) { rm.State = recordingwire.RoomEnded })
		return
	}
	keepsDerived := setRoom(host, core, room, func(rm *recordingwire.MeetingRoom) {
		rm.State, rm.Problem, rm.MachineID, rm.SessionID, rm.Pending = recordingwire.RoomDeleted, "", "", "", false
	})
	ids := []string{session}
	if !keepsDerived { // the id the room was asked for under, too: a runtime with ids of its own left it in the records
		ids = append(ids, MeetingRoomSessionID(string(room.recording)))
	}
	for _, id := range slices.Compact(ids) {
		if err := host.GuestDrop(ctx, id); err != nil {
			host.Logf("meeting %s: forget its room: %v", room.recording, err)
		}
		host.OriginDrop(ctx, id)
	}
	host.SessionsChanged(machine)
}

// setRoom changes the room in the recording's meeting.json with fn, when that is the room it names. keepsDerived: the
// records under the id derived for the recording are not this room's to take. The recording is there, untrimmed, and
// its meeting.json names another room, whose guest record may be linked to that id and go with it, or cannot be read.
func setRoom(host MeetingRoomHost, core recordingwire.Core, room leftRoom, fn func(*recordingwire.MeetingRoom)) (keepsDerived bool) {
	keepsDerived = true // until the recording says otherwise
	lock := core.Locks().Meeting
	lock.Lock()
	_, parts, err := core.UpdateMeetingLocked(room.recording, func(m *recordingwire.Meeting, rec recordingwire.Recording) error {
		named := ""
		if m.Room != nil {
			named = m.Room.SessionID
		}
		keepsDerived = !rec.Trimmed() && named != room.target.SessionID
		if m.Room != nil && m.Room.SessionID == room.target.SessionID {
			fn(m.Room)
		}
		return nil
	})
	lock.Unlock()
	switch {
	case errors.Is(err, recordingwire.ErrRecordingDeleted):
		return false
	case errors.Is(err, kbwire.ErrNotFound): // gone, or its meta.json cannot be read
		_, serr := os.Stat(filepath.Dir(core.Path(room.recording, recordingwire.FileMeta)))
		return !errors.Is(serr, fs.ErrNotExist)
	case err != nil:
		host.Logf("meeting %s: room: %v", room.recording, err)
		return keepsDerived
	}
	if len(parts) > 0 {
		core.MeetingChanged(room.recording, parts)
	}
	return keepsDerived
}
