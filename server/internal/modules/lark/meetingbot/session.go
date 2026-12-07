package meetingbot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type captionEntry struct {
	sentenceID    string
	speaker       string
	speakerOpenID string
	text          string
	startTimeMs   int64
	endTimeMs     int64
	seenAt        time.Time
}

// session owns one active Feishu meeting's lifecycle, event polling, caption uploads, and wrap-up.
type session struct {
	svc     *Service
	client  meetingClient
	capture recordingwire.Capture

	mu            sync.Mutex
	recordingID   string
	meetingID     string
	meetingNo     string
	botOpenID     string
	topic         string
	startedAt     time.Time
	joinedAt      time.Time
	revision      int64
	transcription string
	attendance    string
	pageToken     string
	attendees     []string
	attendeeSet   map[string]struct{}

	seedSegments     []kbwire.RecordingSegment
	captions         []captionEntry
	seenSentences    map[string]struct{}
	chats            []larkmeetingwire.ChatItem
	seenChats        map[string]struct{}
	shares           []larkmeetingwire.ShareItem
	seenShares       map[string]struct{}
	fetchedArtifacts map[string]struct{}

	clock *captionClock
	feed  recordingwire.CaptureFeed
	dirty bool

	audioCancel context.CancelFunc
	audioWG     sync.WaitGroup

	endCh   chan string
	endOnce sync.Once
}

func newSession(svc *Service, client meetingClient, capPort recordingwire.Capture, meetingNo, meetingID, topic string) *session {
	return &session{
		svc:              svc,
		client:           client,
		capture:          capPort,
		recordingID:      RecordingID(meetingID),
		meetingID:        meetingID,
		meetingNo:        meetingNo,
		topic:            topic,
		attendeeSet:      map[string]struct{}{},
		seenSentences:    map[string]struct{}{},
		seenChats:        map[string]struct{}{},
		seenShares:       map[string]struct{}{},
		fetchedArtifacts: map[string]struct{}{},
		endCh:            make(chan string, 1),
	}
}

func (sess *session) seedFromActiveLocked(ac recordingwire.ActiveCapture, botOpenID, defaultTranscription, defaultAttendance string) {
	if ac.ID != "" {
		sess.recordingID = string(ac.ID)
	}
	sess.revision = ac.Revision
	if !ac.StartedAt.IsZero() {
		sess.startedAt = ac.StartedAt.UTC()
	} else {
		sess.startedAt = sess.svc.clock().UTC()
	}
	if !ac.Capture.JoinedAt.IsZero() {
		sess.joinedAt = ac.Capture.JoinedAt.UTC()
	} else {
		sess.joinedAt = sess.startedAt
	}
	sess.clock = newCaptionClock(sess.startedAt)
	if ac.Capture.PageToken != "" {
		sess.pageToken = ac.Capture.PageToken
	}
	if ac.Transcription != "" {
		sess.transcription = ac.Transcription
	} else {
		sess.transcription = defaultTranscription
	}
	if ac.Attendance != "" {
		sess.attendance = ac.Attendance
	} else {
		sess.attendance = defaultAttendance
	}
	if sess.topic == "" {
		sess.topic = strings.TrimSpace(ac.Title)
	}
	if ac.Calendar != nil {
		if sess.topic == "" {
			sess.topic = strings.TrimSpace(ac.Calendar.Title)
		}
		for _, name := range ac.Calendar.Attendees {
			sess.addAttendeeLocked(name)
		}
	}
	if botOpenID != "" {
		sess.botOpenID = botOpenID
	} else if ac.Capture.BotOpenID != "" {
		sess.botOpenID = string(ac.Capture.BotOpenID)
	}
	if len(ac.Segments) > 0 {
		sess.seedSegments = slices.Clone(ac.Segments)
	}
}

func (sess *session) setTopicIfEmpty(topic string) {
	t := strings.TrimSpace(topic)
	if t == "" {
		return
	}
	sess.mu.Lock()
	if sess.topic == "" {
		sess.topic = t
		sess.dirty = true
	}
	sess.mu.Unlock()
}

func (sess *session) addAttendeeLocked(name string) {
	clean := strings.Join(strings.Fields(name), " ")
	if clean == "" {
		return
	}
	if _, exists := sess.attendeeSet[clean]; exists {
		return
	}
	sess.attendeeSet[clean] = struct{}{}
	sess.attendees = append(sess.attendees, clean)
	sess.dirty = true
}

func (sess *session) applyMeetingInfo(info larkmeetingwire.MeetingInfo) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.topic == "" && strings.TrimSpace(info.Topic) != "" {
		sess.topic = strings.TrimSpace(info.Topic)
		sess.dirty = true
	}
	for _, p := range info.Participants {
		if sess.botOpenID != "" && string(p.OpenID) == sess.botOpenID {
			continue
		}
		sess.addAttendeeLocked(p.UserName)
	}
}

func (sess *session) requestEnd(reason string) {
	sess.endOnce.Do(func() {
		sess.endCh <- reason
	})
}

func (sess *session) openFeed(ctx context.Context, recordingID, attendance string) error {
	cb := recordingwire.CaptureCallbacks{
		OnStop: func() {
			sess.requestEnd("owner_stop")
		},
		OnLine: func(line recordingwire.CaptureLine) {
			sess.mu.Lock()
			if sess.clock != nil {
				sess.clock.ObserveHubLine(line)
			}
			sess.mu.Unlock()
		},
		OnError: func(code string, fatal bool) {
			if fatal && code == "recording_stopped" {
				sess.requestEnd("recording_stopped")
			}
		},
	}
	feed, err := sess.capture.OpenFeed(ctx, recordingID, cb)
	if err != nil {
		return err
	}
	tl := &recordingwire.Timeline{
		Roles: []recordingwire.TimelineRole{{At: 0, Attendance: attendance}},
	}
	if err := feed.Start(tl); err != nil {
		_ = feed.Close()
		return err
	}
	sess.mu.Lock()
	sess.feed = feed
	audioCtx, audioCancel := context.WithCancel(ctx)
	sess.audioCancel = audioCancel
	sess.mu.Unlock()

	sess.audioWG.Add(1)
	go func() {
		defer sess.audioWG.Done()
		sess.runAudioStream(audioCtx, feed)
	}()
	return nil
}

func (sess *session) stopAudioStream() {
	sess.mu.Lock()
	cancel := sess.audioCancel
	sess.audioCancel = nil
	sess.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	sess.audioWG.Wait()
}

func (sess *session) run(ctx context.Context) {
	pollInterval, uploadInterval, _ := sess.svc.intervals()
	pollTicker := time.NewTicker(pollInterval)
	defer pollTicker.Stop()
	uploadTicker := time.NewTicker(uploadInterval)
	defer uploadTicker.Stop()

	// Kick an immediate initial poll so captions and participants arrive right away.
	sess.pollOnce(ctx)

	for {
		select {
		case reason := <-sess.endCh:
			sess.wrapUp(ctx, reason)
			return
		case <-ctx.Done():
			sess.detachOnShutdown()
			return
		case <-pollTicker.C:
			sess.pollOnce(ctx)
		case <-uploadTicker.C:
			if put, err := sess.uploadState(ctx, false); err != nil {
				sess.svc.logf("meetingbot: periodic upload failed recording=%s: %v", sess.recordingID, err)
			} else if put.Stopped || put.Status == recordingwire.RecordingExpired {
				sess.requestEnd("hub_stopped")
			}
		}
	}
}

func (sess *session) pollOnce(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	_, _, pageSize := sess.svc.intervals()
	sess.mu.Lock()
	meetingID := sess.meetingID
	recordingID := sess.recordingID
	token := sess.pageToken
	hasFeed := sess.feed != nil
	sess.mu.Unlock()

	gotAny := false
	ended := false
	for pageNum := 0; pageNum < maxPagesPerPoll; pageNum++ {
		pollCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
		page, err := sess.client.BotEvents(pollCtx, meetingID, token, pageSize)
		cancel()
		if err != nil {
			if errors.Is(err, larkmeetingwire.ErrMeetingEnded) {
				sess.requestEnd("events_20001")
				return
			}
			sess.svc.logf("meetingbot: poll events failed meeting_id=%s: %v", meetingID, err)
			return
		}

		if nextTok := strings.TrimSpace(page.PageToken); nextTok != "" && nextTok != token {
			token = nextTok
			sess.mu.Lock()
			sess.pageToken = token
			sess.mu.Unlock()
			tokCtx, cancelTok := context.WithTimeout(ctx, meetingCallTimeout)
			if err := sess.capture.UpdateCapturePageToken(tokCtx, recordingID, token); err != nil && !errors.Is(err, recordingwire.ErrNoCapture) {
				sess.svc.logf("meetingbot: update page_token failed recording=%s: %v", recordingID, err)
			}
			cancelTok()
		}

		added, pending := sess.ingestPage(page)
		if added {
			gotAny = true
		}
		if len(pending) > 0 {
			sess.persistMaterials(ctx, pending)
		}
		if page.Ended {
			ended = true
			break
		}
		if !page.HasMore || page.PageToken == "" {
			break
		}
	}

	if ended {
		sess.requestEnd("events_ended")
		return
	}

	if !gotAny {
		// Authoritative end check when polls come back empty: MeetingGet status 3 means ended.
		checkCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
		info, err := sess.client.MeetingGet(checkCtx, meetingID)
		cancel()
		if err == nil {
			sess.applyMeetingInfo(info)
			if info.Status.IsEnded() {
				sess.requestEnd("meeting_status_ended")
				return
			}
		}
		// In device mode (no open CaptureFeed), detect owner stop promptly without waiting for the 30s upload tick.
		if !hasFeed {
			actCtx, cancelAct := context.WithTimeout(ctx, meetingCallTimeout)
			actives, err := sess.capture.ActiveCaptures(actCtx, recordingwire.CaptureKindLark)
			cancelAct()
			if err == nil {
				stillActive := false
				for _, ac := range actives {
					if string(ac.ID) == recordingID {
						stillActive = true
						break
					}
				}
				if !stillActive {
					sess.requestEnd("owner_stop")
					return
				}
			}
		}
	}
}

func (sess *session) ingestPage(page larkmeetingwire.EventsPage) (bool, []pendingMaterial) {
	now := sess.svc.clock().UTC()
	sess.mu.Lock()
	defer sess.mu.Unlock()

	gotAny := false
	var pending []pendingMaterial
	for _, item := range page.Transcripts {
		gotAny = true
		text := strings.TrimSpace(item.Text)
		if text == "" {
			continue
		}
		// Drop lines spoken by the bot's own open_id (self-echo filter).
		if sess.botOpenID != "" && string(item.SpeakerOpenID) == sess.botOpenID {
			continue
		}
		var key string
		if sid := strings.TrimSpace(string(item.SentenceID)); sid != "" {
			key = "s:" + sid
		} else {
			key = fmt.Sprintf("t:%s|%s|%d", strings.TrimSpace(item.Speaker), text, item.StartTimeMs)
		}
		if _, seen := sess.seenSentences[key]; seen {
			continue
		}
		sess.seenSentences[key] = struct{}{}
		sess.addAttendeeLocked(item.Speaker)
		sess.captions = append(sess.captions, captionEntry{
			sentenceID:    strings.TrimSpace(string(item.SentenceID)),
			speaker:       strings.TrimSpace(item.Speaker),
			speakerOpenID: strings.TrimSpace(string(item.SpeakerOpenID)),
			text:          text,
			startTimeMs:   item.StartTimeMs,
			endTimeMs:     item.EndTimeMs,
			seenAt:        now,
		})
		sess.dirty = true
	}

	for _, chat := range page.Chats {
		gotAny = true
		isBot := sess.botOpenID != "" && string(chat.SenderOpenID) == sess.botOpenID
		if !isBot {
			sess.addAttendeeLocked(chat.Sender)
		}
		var key string
		if mid := strings.TrimSpace(string(chat.MessageID)); mid != "" {
			key = "m:" + mid
		} else {
			key = fmt.Sprintf("c:%s|%s|%s|%s|%d", strings.TrimSpace(chat.Sender), strings.TrimSpace(chat.Text), string(chat.ImageKey), string(chat.FileKey), chat.TimeMs)
		}
		if _, seen := sess.seenChats[key]; seen {
			continue
		}
		sess.seenChats[key] = struct{}{}
		sess.chats = append(sess.chats, chat)
		if !isBot && chatHasMaterial(chat) {
			pending = append(pending, pendingMaterial{isChat: true, chat: chat, seenAt: now})
		}
	}

	for _, sh := range page.Shares {
		gotAny = true
		if sess.botOpenID == "" || string(sh.SharedByOpenID) != sess.botOpenID {
			sess.addAttendeeLocked(sh.SharedBy)
		}
		key := fmt.Sprintf("%s|%s|%s", sh.Action, strings.TrimSpace(string(sh.ShareID)), strings.TrimSpace(sh.URL))
		if _, seen := sess.seenShares[key]; seen {
			continue
		}
		sess.seenShares[key] = struct{}{}
		sess.shares = append(sess.shares, sh)
		pending = append(pending, pendingMaterial{share: sh, seenAt: now})
	}

	for _, p := range page.Participants {
		gotAny = true
		if sess.botOpenID != "" && string(p.OpenID) == sess.botOpenID {
			continue
		}
		sess.addAttendeeLocked(p.UserName)
	}

	return gotAny, pending
}

func (sess *session) buildUploadLocked(now time.Time, complete bool) recordingwire.RecordingUpload {
	if sess.clock != nil {
		sess.clock.MaybeCalibrate(now, sess.captions)
	}
	segs := make([]kbwire.RecordingSegment, 0, len(sess.seedSegments)+len(sess.captions))
	segs = append(segs, sess.seedSegments...)
	maxEnd := 0.0
	for _, seg := range segs {
		if seg.End > maxEnd {
			maxEnd = seg.End
		}
	}
	for _, c := range sess.captions {
		start, end := sess.clock.CaptionSpan(c.startTimeMs, c.endTimeMs, c.seenAt)
		if end > maxEnd {
			maxEnd = end
		}
		segs = append(segs, kbwire.RecordingSegment{
			Start: start,
			End:   end,
			Text:  c.text,
		})
	}
	duration := maxEnd
	if !sess.startedAt.IsZero() {
		if elapsed := now.Sub(sess.startedAt).Seconds(); elapsed > duration {
			duration = roundMillis(elapsed)
		}
	}
	if duration < 0 {
		duration = 0
	}

	var cal *recordingwire.RecordingCalendar
	if sess.topic != "" || len(sess.attendees) > 0 {
		cal = &recordingwire.RecordingCalendar{
			Title:     sess.topic,
			Attendees: slices.Clone(sess.attendees),
		}
	}

	sess.revision++
	u := recordingwire.RecordingUpload{
		Revision:      sess.revision,
		StartedAt:     sess.startedAt,
		Duration:      duration,
		Device:        recordingwire.DeviceLark,
		Title:         sess.topic,
		Segments:      segs,
		Complete:      complete,
		Kind:          recordingwire.RecordingMeeting,
		Calendar:      cal,
		Transcription: sess.transcription,
		Capture: &recordingwire.MeetingCapture{
			Kind:      recordingwire.CaptureKindLark,
			MeetingID: recordingwire.CaptureMeetingID(sess.meetingID),
			MeetingNo: sess.meetingNo,
			BotOpenID: recordingwire.CaptureBotID(sess.botOpenID),
			PageToken: sess.pageToken,
			JoinedAt:  sess.joinedAt,
		},
	}
	if complete {
		ended := now.UTC()
		u.EndedAt = &ended
	}
	u.SetRoom(sess.attendance)
	sess.dirty = false
	return u
}

func (sess *session) uploadState(ctx context.Context, complete bool) (recordingwire.RecordingPut, error) {
	now := sess.svc.clock().UTC()
	sess.mu.Lock()
	recID := sess.recordingID
	u := sess.buildUploadLocked(now, complete)
	sess.mu.Unlock()

	putCtx, cancel := context.WithTimeout(ctx, meetingCallTimeout)
	put, err := sess.capture.Put(putCtx, recID, u)
	cancel()
	if err != nil {
		return put, err
	}
	// If a newer revision already exists (for example, re-invite continuing the same recording),
	// advance past it and re-upload once.
	if put.Status == recordingwire.RecordingStale && put.Revision >= u.Revision {
		sess.mu.Lock()
		if put.Revision > sess.revision {
			sess.revision = put.Revision
		}
		u = sess.buildUploadLocked(sess.svc.clock().UTC(), complete)
		sess.mu.Unlock()

		retryCtx, cancelRetry := context.WithTimeout(ctx, meetingCallTimeout)
		put, err = sess.capture.Put(retryCtx, recID, u)
		cancelRetry()
	}
	return put, err
}

func (sess *session) wrapUp(ctx context.Context, reason string) {
	wrapCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wrapUpTimeout)
	defer cancel()

	sess.stopAudioStream()

	sess.mu.Lock()
	feed := sess.feed
	sess.feed = nil
	meetingID := sess.meetingID
	recordingID := sess.recordingID
	sess.mu.Unlock()

	sess.svc.logf("meetingbot: wrapping up meeting_id=%s recording=%s reason=%s", meetingID, recordingID, reason)

	if feed != nil {
		if err := feed.End(recordingwire.CaptureEndAtCursor); err != nil &&
			!errors.Is(err, recordingwire.ErrFeedClosed) &&
			!errors.Is(err, recordingwire.ErrRecordingStopped) {
			sess.svc.logf("meetingbot: feed end failed recording=%s: %v", recordingID, err)
		}
	}

	if _, err := sess.uploadState(wrapCtx, true); err != nil {
		sess.svc.logf("meetingbot: final upload failed recording=%s: %v", recordingID, err)
	}

	sess.svc.leaveBestEffort(wrapCtx, sess.client, meetingID)
}

// detachOnShutdown closes the capture feed without ending the recording or leaving the meeting,
// flushing any pending captions/page_token so restart recovery can seamlessly resume it.
func (sess *session) detachOnShutdown() {
	sess.stopAudioStream()

	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess.mu.Lock()
	feed := sess.feed
	sess.feed = nil
	dirty := sess.dirty
	sess.mu.Unlock()

	if feed != nil {
		_ = feed.Close()
	}
	if dirty {
		_, _ = sess.uploadState(flushCtx, false)
	}
}
