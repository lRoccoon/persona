package assistant

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func (s *Service) loadRecording() {
	runtime, err := meetingbook.NewConfiguredRecordingRuntime(context.Background(), s.moduleSwitch.On("recording"), meetingbook.RecordingCompiled(), s.currentStore(), s.recordingPorts())
	s.backgroundComponents.recordingRuntime = runtime
	if err != nil {
		if s.logf != nil {
			s.logf("recording: writer selection or same-directory verification failed; all business writes are closed: %v", err)
		}
		return
	}
}

func (s *Service) RecordingRuntime() *meetingbook.RecordingRuntime {
	if s == nil {
		return nil
	}
	return s.backgroundComponents.recordingRuntime
}
func (s *Service) recordingModuleOn() bool {
	if s == nil {
		return false
	}
	if s.backgroundComponents.recordingRuntime != nil {
		return s.backgroundComponents.recordingRuntime.Enabled()
	}
	return false
}

func (s *Service) enterRecordingWriter(w http.ResponseWriter, r *http.Request) (func(), bool) {
	runtime := s.RecordingRuntime()
	if runtime == nil {
		return func() {}, true
	}
	_, _, release, err := runtime.Enter(r.Context())
	if err != nil {
		http.Error(w, "recording writer is unavailable for cutover", http.StatusServiceUnavailable)
		return func() {}, false
	}
	return release, true
}

func withRecording(caps []string, svc *Service) []string {
	on := meetingbook.RecordingCompiled()
	if svc != nil {
		on = svc.recordingOn()
	}
	return spacework.FilterRecordingCapabilities(caps, on)
}

func (s *Service) recordingOn() bool {
	if s == nil {
		return false
	}
	if s.backgroundComponents.recordingRuntime != nil {
		return s.backgroundComponents.recordingRuntime.Ready()
	}
	return false
}

const (
	purposeMeetingAnswer  = recordingwire.PurposeMeetingAnswer
	purposeMeetingMinutes = recordingwire.PurposeMeetingMinutes
	purposeMeetingRoom    = recordingwire.PurposeMeetingRoom
)

const (
	OriginMeeting         = "meeting"
	OriginMeetingFollowup = "meeting_followup"
)

const justMeMsgPrefix = "just-me-"

const promptSourceUser = "user"

func justMeNotice(l i18n.Lang) string { return i18n.T(l, "assistant-meeting.just_me_notify") }

func meetingSource(p map[string]any) bool {
	src, _ := p["message_source"].(*proto.MessageSource)
	return src != nil && src.Kind == proto.SourceMeeting
}

func (s *Service) recordingAudioSocket(w http.ResponseWriter, r *http.Request) {
	if runtime := s.RecordingRuntime(); runtime != nil && runtime.RoutesControlled() {
		http.Error(w, "recording candidate unavailable", http.StatusServiceUnavailable)
		return
	}
	http.NotFound(w, r)
}

func (s *Service) RecordingCapture() recordingwire.Capture {
	if s == nil {
		return nil
	}
	var capture recordingwire.Capture
	if s.backgroundComponents.recordingRuntime != nil {
		capture = s.backgroundComponents.recordingRuntime.Capture()
	}
	return meetingbook.ProjectCaptureWithBridge(capture, s.meetingSession, s.knowledge, s.runCtx, s.defaultRoomTools, s.transcriptionTarget, func() meetingbook.Transcriptions { return s.trans }, s.writerLease.EnterAudioStream)
}

func (s *Service) recordingPorts() *meetingbook.Ports {
	if s == nil {
		return nil
	}
	if s.backgroundComponents.recordingRuntime != nil && s.backgroundComponents.recordingRuntime.Ports() != nil {
		return s.backgroundComponents.recordingRuntime.Ports()
	}
	ports := meetingbook.NewRecordingBridgeProvider(s.meetingSession, s.knowledge, s.runCtx, s.defaultRoomTools, s.transcriptionTarget, func() meetingbook.Transcriptions { return s.trans }, s.writerLease.EnterAudioStream)
	host := recordingHost{s: s, Port: meetingbook.NewPort(s.meetingSession, s.defaultRoomTools), Ports: ports}
	mark := func(machine, session string) (func(), error) { return s.meetingSession().JustMeMarkE(machine, session) }
	ports = ports.WithSpaceOwnership(func(ctx context.Context, rawID string) (bool, error) {
		id, ok := kb.RecordingID(rawID)
		if !ok {
			return false, kb.ErrBadRecording
		}
		st, ok := s.spaceRecordingStore()
		if !ok {
			return false, nil
		}
		_, found, err := st.SpaceRecording(ctx, id)
		return found, err
	})
	return ports.WithC5c2Assistant(meetingbook.NewC5c2AssistantWithUploads(host, meetingbook.C5c2Deps{
		Models: s.models, JustMeMarkE: mark,
		EnsureTodo: lifecycle.RecordingSourceTodoEnsurer(func() lifecycle.SettingsReader { return s.store() }), PublishTodo: s.publishSourceTodo,
		ReadTurn: func(ctx context.Context, r *channel.Run) (channel.Reading, error) {
			return channel.ReadTurn(ctx, s.transcript(r), r)
		}, RoomOf: host.RoomOf, GuestOf: host.GuestOf, RoomHost: host,
	}, ports)).WithRoomHost(s.lang, s.actionTodo, s.RecordingRuntime)
}

func (s *Service) RecordingBridge() any        { return s.recordingPorts() }
func (s *Service) finalPasses(context.Context) {}

func (s *Service) meetingSession() *meetingsessionapp.Service {
	return meetingbook.LazyService(&s.backgroundComponents.meetingSession, meetingbook.NewDeps(
		recordingHost{s: s}, meetingbook.NowFunc(s.recOpts),
		meetingbook.CanonicalMachine(s.devs), s.sameMachine,
		meetingbook.SaveError(s.logf)))
}
func (s *Service) meetingHooks() meetingbook.Hooks {
	return meetingbook.NewHooks(s.recordingModuleOn, s.meetingSession)
}
func (s *Service) meetingRefuses(ctx context.Context, machine, session, name string, assistant bool) (proto.ToolResult, bool) {
	if !s.recordingModuleOn() {
		return proto.ToolResult{}, false
	}
	var running bool
	var err error
	if session == "" && !assistant {
		running, err = s.meetingHooks().TurnAgentRunning(ctx, machine)
	} else {
		running, err = s.meetingHooks().TurnRunning(ctx, machine, session)
	}
	return meetingbook.MeetingTurnToolRefusal(running, err, name, s.lang(ctx))
}
func (s *Service) roomRefusesSend(ctx context.Context, machine, session, lang string) error {
	if !s.recordingModuleOn() {
		return nil
	}
	listed := func() (proto.Session, bool) { return s.nodeSession(machine, session) } // asked only when the guest book cannot be read
	return meetingbook.CandidateRoomSendError(ctx, meetingbook.NewPort(s.meetingSession, s.defaultRoomTools), s.recordingOn(), machine, session, s.appLang(ctx, lang), listed, s.knowledge)
}
func (s *Service) roomToolCall(ctx context.Context, recording, name string, args json.RawMessage) proto.ToolResult {
	if !s.recordingModuleOn() {
		return proto.TextResult("this meeting is not available now", true)
	}
	result, err := s.RecordingRuntime().RoomToolCall(ctx, recording, name, args)
	if err != nil {
		return proto.TextResult("the meeting's material is not available now", true)
	}
	return result
}

func (s *Service) meetingRoomTools() []proto.Tool {
	if !s.recordingModuleOn() {
		return nil
	}
	return meetingbook.MeetingRoomTools()
}

func (s *Service) meetingRoomToolNames() []string {
	if !s.recordingModuleOn() {
		return nil
	}
	return meetingbook.MeetingRoomToolNames()
}
