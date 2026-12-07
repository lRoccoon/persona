package recording

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Stopping a meeting from anywhere (#22551, docs/assistant/meeting-minutes.md "Stopping a meeting from anywhere"): the
// owner's Stop on any device, not only on the one that records. A recording's state lived only where it was recorded,
// so a browser tab that no longer showed its meeting (the recording module turned off under it, or the owner looking
// from another tab) left the microphone on and hub transcription billing for hours.
//
// POST /api/v1/recordings/{id}/stop, full credentials only (meetingCaller). A recorder whose audio socket is up gets
// the frame {"type": "stop"}: it ends as after its own Stop (its last audio, end, the complete upload), answered
// {"state": "stopping"}. One with no socket, or that has not ended stopGrace later (an older client that ignores the
// frame), is ended by the hub (hubEnd): complete with what the hub holds (writers.StopRecording), its live run stopped
// with recording_stopped (the job closed: nothing more is billed), the minutes and the final pass woken, answered
// {"state": "ended"}. A meeting already over answers ended too, so asking twice is harmless.

// codeRecordingStopped: the hub ended this meeting (POST …/stop). The audio socket's fatal error, and the refusal of
// a new socket and of audio past the end.
const codeRecordingStopped = "recording_stopped"

// What POST …/stop answers, its 200's "state".
const (
	stopStopping = string(recordingwire.CaptureStopStopping) // the recorder was told and ends itself (the hub ends it after stopGrace)
	stopEnded    = string(recordingwire.CaptureStopEnded)    // the meeting is over: it was, or the hub ended it now
)

// stopAnswer is POST …/stop's 200 saying state.
func stopAnswer(w http.ResponseWriter, state string) {
	apierr.WriteJSON(w, map[string]any{"state": state})
}

// stopRoute is POST /api/v1/recordings/{id}/stop. Refusals, as the other meeting routes: 403 forbidden, 503, 410
// recording_deleted, 404 recording_not_found, 403 kb_read_only, 409 not_meeting.
func (s *Recordings) stopRoute(w http.ResponseWriter, r *http.Request) {
	if !meetingCaller(w, r) {
		return
	}
	e := s.meetingEngine(w, r)
	if e == nil {
		return
	}
	state, err := s.stopMeeting(r.Context(), e, r.PathValue("id"))
	if err != nil {
		writeMeetingError(w, err)
		return
	}
	stopAnswer(w, string(state))
}

// stopMeeting ends meeting id (shared by POST /api/v1/recordings/{id}/stop and Capture.Stop).
// Refusal order: ErrRecordingDeleted, ErrNotFound, ErrReadOnly, ErrNotMeeting, ErrTranscriptExpired.
func (s *Recordings) stopMeeting(ctx context.Context, e *kb.Engine, id string) (recordingwire.CaptureStopState, error) {
	_, rec, err := writersOf(e).MeetingRead(id)
	if err != nil {
		return "", err
	}
	if !s.meetingWritable(ctx, e) {
		return "", kbwire.ErrReadOnly
	}
	if !rec.IsMeeting() {
		return "", recordingwire.ErrNotMeeting
	}
	if rec.Complete || rec.EndedAt != nil || rec.Stopped() {
		return recordingwire.CaptureStopEnded, nil
	}
	if run := s.hubRunOf(string(rec.ID)); run != nil && run.askStop() {
		s.stopAfterGrace(e, run, string(rec.ID))
		return recordingwire.CaptureStopStopping, nil
	}
	if err := s.hubEnd(e, string(rec.ID)); err != nil {
		return "", err
	}
	return recordingwire.CaptureStopEnded, nil
}

// askStop sends the recorder's socket the stop frame, when one is up, answered ready and has not sent end: whether it
// went.
func (r *hubRun) askStop() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped || r.phone == nil || !r.phoneReady || r.ended {
		return false
	}
	r.phone.send(map[string]any{"type": "stop"})
	return true
}

// stopAfterGrace ends recording id stopGrace from now when its recorder, told to stop, has not ended it by then; not
// once its run is over (deleted, trimmed, the service stopping, or ended by the hub meanwhile).
func (s *Recordings) stopAfterGrace(e *kb.Engine, run *hubRun, id string) {
	s.hubTr.wg.Add(1)
	go func() {
		defer s.hubTr.wg.Done()
		t := time.NewTimer(s.tm().stopGrace)
		defer t.Stop()
		select {
		case <-run.quit:
			return
		case <-t.C:
		}
		if err := s.hubEnd(e, id); err != nil {
			s.logf("recording %s: stop: %v", id, err)
		}
	}()
}

// hubEnd ends meeting id as the hub has it, unless it is over already (writers.StopRecording): its live run is stopped
// with recording_stopped (its socket told and closed, its job closed), and the minutes and the final pass are woken.
func (s *Recordings) hubEnd(e *kb.Engine, id string) error {
	_, over, err := writersOf(e).StopRecording(id, time.Now())
	if err != nil || over {
		return err
	}
	s.logf("recording %s: ended by the hub (stop asked)", id)
	s.hubStop(id, codeRecordingStopped)
	s.kbWake()
	s.kickFinal()
	return nil
}
