// Package meetingbot implements botport.MeetingService for Feishu / Lark online meetings.
//
// Each active meeting runs as a dedicated session goroutine (modelled on the recording module's
// per-recording hubRun) that joins the meeting with the invite's call_id, creates or resumes a
// deterministic meeting recording through recordingwire.Capture, polls in-meeting events for captions,
// participants, chats, and magic-share activity, periodically uploads the deduplicated caption set
// as device text, responds to meeting-end signals and owner stop requests, and recovers interrupted
// captures on restart.
//
//persona:layer application
package meetingbot
