package meetingbot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const (
	defaultPollInterval   = 3 * time.Second
	defaultUploadInterval = 30 * time.Second
	defaultEventsPageSize = 50
	meetingCallTimeout    = 15 * time.Second
	wrapUpTimeout         = 15 * time.Second
	maxPagesPerPoll       = 20
)

// meetingClient matches botport.MeetingClient structurally so this module never imports botport.
type meetingClient = interface {
	AppID() string
	Domain() string
	BotInfo(ctx context.Context) (botcard.BotInfo, error)
	BotJoin(ctx context.Context, meetingNo, callID string) (string, error)
	BotLeave(ctx context.Context, meetingID string) error
	BotEvents(ctx context.Context, meetingID, pageToken string, pageSize int) (larkmeetingwire.EventsPage, error)
	MeetingGet(ctx context.Context, meetingID string) (larkmeetingwire.MeetingInfo, error)
	RealtimeEndpoint(ctx context.Context, meetingID string) (larkmeetingwire.RealtimeEndpoint, error)
	ReadSharedDoc(ctx context.Context, rawURL string, objType larkmeetingwire.DocObjType, token larkmeetingwire.DocToken) (larkmeetingwire.SharedDoc, error)
	Resource(ctx context.Context, messageID, key, kind string, limit int64) ([]byte, string, error)
	Send(ctx context.Context, idType, id, msgType, content, uuid string) (string, error)
	SendUser(ctx context.Context, openID, msgType, content, uuid string) (messageID, chatID string, err error)
	UpdateCard(ctx context.Context, messageID, card string) error
	UserName(ctx context.Context, openID string) (string, error)
}

// meetingAudioConn matches botport.MeetingAudioConn structurally so this module never imports botport.
type meetingAudioConn = interface {
	Read(ctx context.Context) (isBinary bool, data []byte, err error)
	WriteText(ctx context.Context, data []byte) error
	Close() error
}

// Host is what the Lark meeting service asks of the extension manager (matching botport.MeetingHost).
type Host interface {
	BotClient() (client meetingClient, ownerOpenID, ownerChatID, botOpenID string, ok bool)
	MeetingsEnabled() bool
	Capture() recordingwire.Capture
	HasMeetingAudio(kind string) bool
	DialMeetingAudio(ctx context.Context, kind string) (meetingAudioConn, error)
	MeetingPreferences(ctx context.Context) (transcription, attendance string)
	RunContext() context.Context
	Logf(format string, args ...any)
	UserLang() i18n.Lang
	Audit(ctx context.Context, action string, detail map[string]any)
	IsMember() bool
}

// Service manages concurrent Feishu / Lark meeting sessions behind botport.MeetingService.
type Service struct {
	host Host

	mu             sync.Mutex
	runCtx         context.Context
	byMeetingNo    map[string]*session
	byMeetingID    map[string]*session
	cachedBotID    string
	pollInterval   time.Duration
	uploadInterval time.Duration
	eventsPageSize int
	audioRetry     time.Duration
	now            func() time.Time

	startOnce sync.Once
	wg        sync.WaitGroup
}

// NewService constructs a meeting session service bound to host. A nil host is safe and behaves as a no-op.
func NewService(host Host) *Service {
	return &Service{
		host:           host,
		byMeetingNo:    map[string]*session{},
		byMeetingID:    map[string]*session{},
		pollInterval:   defaultPollInterval,
		uploadInterval: defaultUploadInterval,
		eventsPageSize: defaultEventsPageSize,
		audioRetry:     audioRetryBaseDelay,
		now:            time.Now,
	}
}

// SetIntervals overrides the event poll and device-text upload intervals (primarily for tests).
// Zero or negative values keep the current interval.
func (s *Service) SetIntervals(poll, upload time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if poll > 0 {
		s.pollInterval = poll
	}
	if upload > 0 {
		s.uploadInterval = upload
	}
}

// SetClock overrides the service clock (primarily for tests). Nil restores time.Now.
func (s *Service) SetClock(now func() time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if now == nil {
		s.now = time.Now
		return
	}
	s.now = now
}

// Wait blocks until all active meeting session goroutines have finished or ctx is canceled.
func (s *Service) Wait(ctx context.Context) error {
	if s == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.wg.Wait()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) clock() time.Time {
	s.mu.Lock()
	fn := s.now
	s.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

// SetAudioRetryDelay overrides the reconnect backoff when the meeting_audio stream ends unexpectedly (for tests).
func (s *Service) SetAudioRetryDelay(d time.Duration) {
	if s == nil || d <= 0 {
		return
	}
	s.mu.Lock()
	s.audioRetry = d
	s.mu.Unlock()
}

func (s *Service) audioRetryDelay() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.audioRetry
}

func (s *Service) intervals() (poll, upload time.Duration, pageSize int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pollInterval, s.uploadInterval, s.eventsPageSize
}

func (s *Service) logf(format string, args ...any) {
	if s != nil && s.host != nil {
		s.host.Logf(format, args...)
	}
}

func (s *Service) baseContext(fallback context.Context) context.Context {
	s.mu.Lock()
	ctx := s.runCtx
	s.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	if s.host != nil {
		if hctx := s.host.RunContext(); hctx != nil {
			return hctx
		}
	}
	if fallback != nil {
		return fallback
	}
	return context.Background()
}

// Start records the lifecycle context and recovers any unfinished Lark captures from before a restart.
func (s *Service) Start(ctx context.Context) {
	if s == nil || s.host == nil {
		return
	}
	if ctx == nil {
		ctx = s.host.RunContext()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.startOnce.Do(func() {
		s.mu.Lock()
		s.runCtx = ctx
		s.mu.Unlock()
		s.recoverActive(ctx)
	})
}

// OnInvite joins an accepted owner meeting invitation and runs its capture session until the meeting ends.
func (s *Service) OnInvite(ctx context.Context, inv larkmeetingwire.Invite) {
	if s == nil || s.host == nil {
		return
	}
	if !s.host.MeetingsEnabled() || s.host.IsMember() {
		return
	}
	client, ownerOpenID, _, hostBotOpenID, ok := s.host.BotClient()
	if !ok || client == nil {
		s.logf("meetingbot: ignoring invite because Feishu bot client is unavailable")
		return
	}
	if ownerOpenID != "" && inv.InviterOpenID != "" && string(inv.InviterOpenID) != ownerOpenID {
		s.logf("meetingbot: ignoring invite from non-owner")
		return
	}
	meetingNo := strings.TrimSpace(inv.MeetingNo)
	if meetingNo == "" {
		s.logf("meetingbot: ignoring invite without meeting_no")
		return
	}
	capPort := s.host.Capture()
	if capPort == nil {
		s.logf("meetingbot: ignoring invite because recording capture port is unavailable")
		return
	}

	runCtx := s.baseContext(ctx)
	if runCtx.Err() != nil {
		return
	}

	// Reserve a slot by meeting_no (and invite meeting_id when present) before BotJoin so
	// duplicate concurrent invites collapse into one session.
	placeholder := newSession(s, client, capPort, meetingNo, strings.TrimSpace(string(inv.MeetingID)), strings.TrimSpace(inv.Topic))
	if !s.reserveSlot(placeholder) {
		s.logf("meetingbot: already active for meeting_no=%s", meetingNo)
		return
	}

	joinCtx, cancelJoin := context.WithTimeout(runCtx, meetingCallTimeout)
	liveMeetingID, err := client.BotJoin(joinCtx, meetingNo, string(inv.CallID))
	cancelJoin()
	if err != nil {
		s.releaseSlot(placeholder)
		s.logf("meetingbot: join failed meeting_no=%s: %v", meetingNo, err)
		return
	}
	liveMeetingID = strings.TrimSpace(liveMeetingID)
	if !s.bindMeetingID(placeholder, liveMeetingID) {
		s.releaseSlot(placeholder)
		s.logf("meetingbot: duplicate active session for meeting_id=%s", liveMeetingID)
		return
	}

	botOpenID := s.resolveBotOpenID(runCtx, client, hostBotOpenID, string(inv.BotOpenID))
	var existing *recordingwire.ActiveCapture
	if actives, err := capPort.ActiveCaptures(runCtx, recordingwire.CaptureKindLark); err == nil {
		recID := RecordingID(liveMeetingID)
		for i := range actives {
			if string(actives[i].ID) == recID {
				ac := actives[i]
				existing = &ac
				break
			}
		}
	}

	s.launchSession(runCtx, placeholder, inv, botOpenID, existing)
}

// OnEnded signals an active session that Feishu delivered vc.bot.meeting_ended_v1.
func (s *Service) OnEnded(_ context.Context, ended larkmeetingwire.Ended) {
	if s == nil {
		return
	}
	sess := s.findSession(strings.TrimSpace(string(ended.MeetingID)), strings.TrimSpace(ended.MeetingNo))
	if sess == nil {
		return
	}
	sess.requestEnd("meeting_ended_event")
}

func (s *Service) reserveSlot(sess *session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess.meetingNo != "" {
		if existing, ok := s.byMeetingNo[sess.meetingNo]; ok {
			existing.setTopicIfEmpty(sess.topic)
			return false
		}
	}
	if sess.meetingID != "" {
		if existing, ok := s.byMeetingID[sess.meetingID]; ok {
			existing.setTopicIfEmpty(sess.topic)
			return false
		}
	}
	if sess.meetingNo != "" {
		s.byMeetingNo[sess.meetingNo] = sess
	}
	if sess.meetingID != "" {
		s.byMeetingID[sess.meetingID] = sess
	}
	return true
}

func (s *Service) bindMeetingID(sess *session, liveMeetingID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if liveMeetingID == "" {
		return false
	}
	if existing, ok := s.byMeetingID[liveMeetingID]; ok && existing != sess {
		return false
	}
	if sess.meetingID != "" && sess.meetingID != liveMeetingID {
		if s.byMeetingID[sess.meetingID] == sess {
			delete(s.byMeetingID, sess.meetingID)
		}
	}
	sess.mu.Lock()
	sess.meetingID = liveMeetingID
	sess.recordingID = RecordingID(liveMeetingID)
	sess.mu.Unlock()
	s.byMeetingID[liveMeetingID] = sess
	return true
}

func (s *Service) releaseSlot(sess *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.mu.Lock()
	mno, mid := sess.meetingNo, sess.meetingID
	sess.mu.Unlock()
	if mno != "" && s.byMeetingNo[mno] == sess {
		delete(s.byMeetingNo, mno)
	}
	if mid != "" && s.byMeetingID[mid] == sess {
		delete(s.byMeetingID, mid)
	}
}

func (s *Service) findSession(meetingID, meetingNo string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	if meetingID != "" {
		if sess, ok := s.byMeetingID[meetingID]; ok {
			return sess
		}
	}
	if meetingNo != "" {
		if sess, ok := s.byMeetingNo[meetingNo]; ok {
			return sess
		}
	}
	return nil
}

func (s *Service) resolveBotOpenID(ctx context.Context, client meetingClient, candidates ...string) string {
	for _, c := range candidates {
		if id := strings.TrimSpace(c); id != "" {
			s.mu.Lock()
			s.cachedBotID = id
			s.mu.Unlock()
			return id
		}
	}
	s.mu.Lock()
	cached := s.cachedBotID
	s.mu.Unlock()
	if cached != "" {
		return cached
	}
	infoCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	defer cancel()
	info, err := client.BotInfo(infoCtx)
	if err != nil {
		s.logf("meetingbot: BotInfo failed (self-echo filter inactive until known): %v", err)
		return ""
	}
	id := strings.TrimSpace(info.OpenID)
	if id != "" {
		s.mu.Lock()
		s.cachedBotID = id
		s.mu.Unlock()
	}
	return id
}

func (s *Service) resolveMeetingPreferences(ctx context.Context) (transcription, attendance string) {
	prefTr, prefAtt := "", ""
	if s.host != nil {
		prefTr, prefAtt = s.host.MeetingPreferences(ctx)
	}
	switch strings.ToLower(strings.TrimSpace(prefTr)) {
	case recordingwire.TranscriptionDevice:
		transcription = recordingwire.TranscriptionDevice
	default:
		if s.host != nil && s.host.HasMeetingAudio(string(recordingwire.CaptureKindLark)) {
			transcription = recordingwire.TranscriptionHub
		} else {
			transcription = recordingwire.TranscriptionDevice
		}
	}
	switch strings.ToLower(strings.TrimSpace(prefAtt)) {
	case recordingwire.AttendanceOff, recordingwire.AttendanceNotes,
		recordingwire.AttendanceListener, recordingwire.AttendanceParticipant:
		attendance = strings.ToLower(strings.TrimSpace(prefAtt))
	default:
		attendance = recordingwire.AttendanceListener
	}
	return transcription, attendance
}

func (s *Service) launchSession(
	runCtx context.Context,
	sess *session,
	inv larkmeetingwire.Invite,
	botOpenID string,
	existing *recordingwire.ActiveCapture,
) {
	now := s.clock().UTC()
	transcription, attendance := s.resolveMeetingPreferences(runCtx)

	sess.mu.Lock()
	sess.botOpenID = botOpenID
	if existing != nil {
		sess.seedFromActiveLocked(*existing, botOpenID, transcription, attendance)
	} else {
		sess.startedAt = now
		sess.joinedAt = now
		sess.transcription = transcription
		sess.attendance = attendance
		sess.clock = newCaptionClock(now)
	}
	if inv.InviterName != "" && (botOpenID == "" || string(inv.InviterOpenID) != botOpenID) {
		sess.addAttendeeLocked(inv.InviterName)
	}
	meetingID := sess.meetingID
	sess.mu.Unlock()

	// Best-effort initial meeting metadata (topic + participants).
	metaCtx, cancelMeta := context.WithTimeout(runCtx, meetingCallTimeout)
	if info, err := sess.client.MeetingGet(metaCtx, meetingID); err == nil {
		sess.applyMeetingInfo(info)
	}
	cancelMeta()

	// Initial recording upload establishes transcription mode (falling back to device if hub is not ready),
	// room attendance, calendar metadata, device="lark", and capture metadata.
	put, err := sess.uploadState(runCtx, false)
	if err != nil {
		s.logf("meetingbot: initial recording upload failed meeting_id=%s: %v", meetingID, err)
		s.leaveBestEffort(runCtx, sess.client, meetingID)
		s.releaseSlot(sess)
		return
	}
	if put.Status == recordingwire.RecordingExpired || put.Stopped {
		s.logf("meetingbot: recording %s unavailable after initial upload (status=%s stopped=%v); leaving", sess.recordingID, put.Status, put.Stopped)
		s.leaveBestEffort(runCtx, sess.client, meetingID)
		s.releaseSlot(sess)
		return
	}

	sess.mu.Lock()
	if put.Transcription != "" {
		sess.transcription = put.Transcription
	}
	effectiveTranscription := sess.transcription
	effectiveAttendance := sess.attendance
	recID := sess.recordingID
	sess.mu.Unlock()

	// Seed already-persisted artifacts on restart recovery / re-invite so replayed events do not
	// duplicate or unnecessarily re-fetch shared documents.
	if existing != nil {
		artCtx, cancelArt := context.WithTimeout(runCtx, meetingCallTimeout)
		if arts, err := sess.capture.Artifacts(artCtx, recID); err == nil && len(arts) > 0 {
			sess.mu.Lock()
			sess.seedArtifactsLocked(arts)
			sess.mu.Unlock()
		}
		cancelArt()
	}

	if effectiveTranscription == recordingwire.TranscriptionHub {
		if err := sess.openFeed(runCtx, recID, effectiveAttendance); err != nil {
			if errors.Is(err, recordingwire.ErrRecordingStopped) {
				s.logf("meetingbot: recording %s stopped before feed opened; leaving", recID)
				s.leaveBestEffort(runCtx, sess.client, meetingID)
				s.releaseSlot(sess)
				return
			}
			if !errors.Is(err, recordingwire.ErrNotHub) {
				s.logf("meetingbot: open capture feed failed recording=%s: %v", recID, err)
			}
		}
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.releaseSlot(sess)
		sess.run(runCtx)
	}()
}

// recoverActive resumes or wraps up any unfinished Lark meeting captures persisted before a restart.
func (s *Service) recoverActive(ctx context.Context) {
	if !s.host.MeetingsEnabled() || s.host.IsMember() {
		return
	}
	capPort := s.host.Capture()
	if capPort == nil {
		return
	}
	client, _, _, hostBotOpenID, ok := s.host.BotClient()
	if !ok || client == nil {
		return
	}
	actives, err := capPort.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil {
		s.logf("meetingbot: list active captures for recovery failed: %v", err)
		return
	}
	for _, ac := range actives {
		if ctx.Err() != nil {
			return
		}
		s.recoverOne(ctx, client, capPort, hostBotOpenID, ac)
	}
}

func (s *Service) recoverOne(
	ctx context.Context,
	client meetingClient,
	capPort recordingwire.Capture,
	hostBotOpenID string,
	ac recordingwire.ActiveCapture,
) {
	meetingID := strings.TrimSpace(string(ac.Capture.MeetingID))
	meetingNo := strings.TrimSpace(ac.Capture.MeetingNo)
	if meetingID == "" {
		return
	}
	if s.findSession(meetingID, meetingNo) != nil {
		return
	}

	checkCtx, cancelCheck := context.WithTimeout(ctx, meetingCallTimeout)
	info, infoErr := client.MeetingGet(checkCtx, meetingID)
	cancelCheck()
	if infoErr == nil {
		if meetingNo == "" && info.MeetingNo != "" {
			meetingNo = strings.TrimSpace(info.MeetingNo)
		}
		if info.Status.IsEnded() {
			s.finalizeRecoveredEnded(ctx, client, capPort, ac, info)
			return
		}
	}

	if meetingNo == "" {
		s.logf("meetingbot: cannot recover meeting_id=%s without meeting_no", meetingID)
		return
	}

	topic := ac.Title
	if topic == "" && ac.Calendar != nil {
		topic = ac.Calendar.Title
	}
	if topic == "" && infoErr == nil {
		topic = info.Topic
	}

	sess := newSession(s, client, capPort, meetingNo, meetingID, topic)
	sess.recordingID = string(ac.ID)
	if !s.reserveSlot(sess) {
		return
	}

	joinCtx, cancelJoin := context.WithTimeout(ctx, meetingCallTimeout)
	liveMeetingID, err := client.BotJoin(joinCtx, meetingNo, "")
	cancelJoin()
	if err != nil {
		s.releaseSlot(sess)
		if isEndedJoinError(err) {
			s.finalizeRecoveredEnded(ctx, client, capPort, ac, info)
			return
		}
		s.logf("meetingbot: recovery join failed meeting_id=%s meeting_no=%s: %v", meetingID, meetingNo, err)
		return
	}
	if liveMeetingID = strings.TrimSpace(liveMeetingID); liveMeetingID != "" && liveMeetingID != meetingID {
		// Preserve the original recording ID when recovering an existing capture, while updating live meeting_id.
		s.mu.Lock()
		if s.byMeetingID[meetingID] == sess {
			delete(s.byMeetingID, meetingID)
		}
		sess.mu.Lock()
		sess.meetingID = liveMeetingID
		sess.mu.Unlock()
		s.byMeetingID[liveMeetingID] = sess
		s.mu.Unlock()
	}

	botOpenID := s.resolveBotOpenID(ctx, client, string(ac.Capture.BotOpenID), hostBotOpenID)
	acCopy := ac
	s.launchSession(ctx, sess, larkmeetingwire.Invite{MeetingNo: meetingNo, MeetingID: larkmeetingwire.MeetingID(meetingID), Topic: topic}, botOpenID, &acCopy)
}

func (s *Service) finalizeRecoveredEnded(
	ctx context.Context,
	client meetingClient,
	capPort recordingwire.Capture,
	ac recordingwire.ActiveCapture,
	info larkmeetingwire.MeetingInfo,
) {
	wrapCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wrapUpTimeout)
	defer cancel()

	endedAt := s.clock().UTC()
	duration := ac.Duration
	if !ac.StartedAt.IsZero() {
		if elapsed := endedAt.Sub(ac.StartedAt).Seconds(); elapsed > duration {
			duration = roundMillis(elapsed)
		}
	}
	for _, seg := range ac.Segments {
		if seg.End > duration {
			duration = seg.End
		}
	}

	cal := ac.Calendar
	if info.Topic != "" || len(info.Participants) > 0 {
		var cp recordingwire.RecordingCalendar
		if cal != nil {
			cp = *cal
			cp.Attendees = append([]string(nil), cal.Attendees...)
		}
		if cp.Title == "" {
			cp.Title = info.Topic
		}
		for _, p := range info.Participants {
			if p.UserName == "" || (ac.Capture.BotOpenID != "" && string(p.OpenID) == string(ac.Capture.BotOpenID)) {
				continue
			}
			if !containsString(cp.Attendees, p.UserName) {
				cp.Attendees = append(cp.Attendees, p.UserName)
			}
		}
		if cp.Title != "" || len(cp.Attendees) > 0 {
			cal = &cp
		}
	}

	segs := ac.Segments
	if segs == nil {
		segs = []kbwire.RecordingSegment{}
	}
	title := ac.Title
	if title == "" && cal != nil {
		title = cal.Title
	}
	attendance := ac.Attendance
	if attendance == "" {
		attendance = recordingwire.AttendanceListener
	}
	capCopy := ac.Capture
	u := recordingwire.RecordingUpload{
		Revision:      ac.Revision + 1,
		StartedAt:     ac.StartedAt,
		EndedAt:       &endedAt,
		Duration:      duration,
		Language:      ac.Language,
		Device:        recordingwire.DeviceLark,
		Title:         title,
		Segments:      segs,
		Complete:      true,
		Kind:          recordingwire.RecordingMeeting,
		Calendar:      cal,
		Transcription: ac.Transcription,
		Capture:       &capCopy,
	}
	u.SetRoom(attendance)
	if put, err := capPort.Put(wrapCtx, string(ac.ID), u); err != nil {
		s.logf("meetingbot: finalize recovered recording %s failed: %v", ac.ID, err)
	} else if put.Status == recordingwire.RecordingStale && put.Revision >= u.Revision {
		u.Revision = put.Revision + 1
		if _, err := capPort.Put(wrapCtx, string(ac.ID), u); err != nil {
			s.logf("meetingbot: finalize recovered recording %s retry failed: %v", ac.ID, err)
		}
	}
	s.leaveBestEffort(wrapCtx, client, string(ac.Capture.MeetingID))
}

func (s *Service) leaveBestEffort(ctx context.Context, client meetingClient, meetingID string) {
	if client == nil || strings.TrimSpace(meetingID) == "" {
		return
	}
	leaveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meetingCallTimeout)
	defer cancel()
	if err := client.BotLeave(leaveCtx, meetingID); err != nil {
		s.logf("meetingbot: leave failed meeting_id=%s: %v", meetingID, err)
	}
}

func isEndedJoinError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, larkmeetingwire.ErrMeetingEnded) {
		return true
	}
	switch botcard.ErrorCode(err) {
	case 121005, 131006, 20001:
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "meeting has ended") ||
		strings.Contains(msg, "meeting not exist") ||
		strings.Contains(msg, "meeting not found")
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
