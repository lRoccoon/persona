package meetingbot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const (
	audioSampleRateHz     = 16000
	audioRetryBaseDelay   = 2 * time.Second
	audioRetryMaxDelay    = 10 * time.Second
	audioStopGraceTimeout = 3 * time.Second
	audioWriteTimeout     = 5 * time.Second
)

// runAudioStream connects to the installed meeting_audio extension for kind "lark" and forwards decoded
// 16 kHz mono PCM16LE audio frames and seek markers directly into feed until ctx is canceled.
func (sess *session) runAudioStream(ctx context.Context, feed recordingwire.CaptureFeed) {
	if sess == nil || sess.svc == nil || sess.svc.host == nil || feed == nil {
		return
	}
	if !sess.svc.host.HasMeetingAudio(string(recordingwire.CaptureKindLark)) {
		return
	}

	sess.mu.Lock()
	meetingID := sess.meetingID
	recordingID := sess.recordingID
	sess.mu.Unlock()

	backoff := sess.svc.audioRetryDelay()
	if backoff <= 0 {
		backoff = audioRetryBaseDelay
	}
	delay := backoff
	var firstAudioAnchored atomic.Bool

	for ctx.Err() == nil {
		err := sess.runAudioAttempt(ctx, feed, meetingID, recordingID, &firstAudioAnchored)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			sess.svc.logf("meetingbot: meeting_audio stream ended recording=%s: %v", recordingID, err)
		}
		if !sess.svc.host.HasMeetingAudio(string(recordingwire.CaptureKindLark)) {
			sess.svc.logf("meetingbot: meeting_audio provider no longer available recording=%s; stopping audio stream", recordingID)
			return
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay *= 2
		if delay > audioRetryMaxDelay {
			delay = audioRetryMaxDelay
		}
	}
}

func (sess *session) runAudioAttempt(
	ctx context.Context,
	feed recordingwire.CaptureFeed,
	meetingID, recordingID string,
	firstAudioAnchored *atomic.Bool,
) error {
	dialCtx, cancelDial := context.WithTimeout(ctx, meetingCallTimeout)
	conn, err := sess.svc.host.DialMeetingAudio(dialCtx, string(recordingwire.CaptureKindLark))
	cancelDial()
	if err != nil {
		return err
	}
	defer conn.Close()

	var writeMu sync.Mutex
	writeFrame := func(wctx context.Context, f extwire.MeetingAudioFrame) error {
		raw, err := json.Marshal(f)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteText(wctx, raw)
	}

	startCtx, cancelStart := context.WithTimeout(ctx, audioWriteTimeout)
	err = writeFrame(startCtx, extwire.MeetingAudioFrame{
		Type:        extwire.MAFStart,
		Protocol:    extwire.MeetingAudioProtocol,
		Kind:        extwire.MeetingAudioKind(recordingwire.CaptureKindLark),
		MeetingID:   extwire.MeetingAudioMeetingID(meetingID),
		RecordingID: extwire.MeetingAudioRecordingID(recordingID),
		SampleRate:  audioSampleRateHz,
	})
	cancelStart()
	if err != nil {
		return err
	}

	readDone := make(chan struct{})
	closerDone := make(chan struct{})
	go func() {
		defer close(closerDone)
		select {
		case <-ctx.Done():
			stopCtx, cancelStop := context.WithTimeout(context.Background(), audioStopGraceTimeout)
			_ = writeFrame(stopCtx, extwire.MeetingAudioFrame{Type: extwire.MAFStop})
			cancelStop()
			timer := time.NewTimer(audioStopGraceTimeout)
			select {
			case <-readDone:
				timer.Stop()
			case <-timer.C:
				_ = conn.Close()
			}
		case <-readDone:
		}
	}()
	defer func() {
		close(readDone)
		_ = conn.Close()
		<-closerDone
	}()

	for {
		isBinary, data, err := conn.Read(context.Background())
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if isBinary {
			if len(data) == 0 {
				continue
			}
			if firstAudioAnchored.CompareAndSwap(false, true) {
				now := sess.svc.clock().UTC()
				sess.mu.Lock()
				if sess.clock != nil {
					sess.clock.SetAudioAnchor(now)
				}
				sess.mu.Unlock()
			}
			if err := feed.Audio(data); err != nil {
				if errors.Is(err, recordingwire.ErrRecordingStopped) || errors.Is(err, recordingwire.ErrFeedClosed) {
					return nil
				}
				return err
			}
			continue
		}

		var frame extwire.MeetingAudioFrame
		if err := json.Unmarshal(data, &frame); err != nil {
			sess.svc.logf("meetingbot: ignoring invalid meeting_audio frame recording=%s: %v", recordingID, err)
			continue
		}
		switch frame.Type {
		case extwire.MAFReady:
			// Stream initialized.
		case extwire.MAFGetEndpoint:
			resp := extwire.MeetingAudioFrame{
				Type:      extwire.MAFEndpoint,
				RequestID: frame.RequestID,
			}
			fetchCtx, cancelFetch := context.WithTimeout(ctx, meetingCallTimeout)
			ep, fetchErr := sess.client.RealtimeEndpoint(fetchCtx, meetingID)
			cancelFetch()
			if fetchErr != nil || strings.TrimSpace(ep.WebSocketURL()) == "" {
				// Never log raw URLs or credentials; report a scrubbed status.
				sess.svc.logf("meetingbot: fetch realtime endpoint failed meeting_id=%s recording=%s", meetingID, recordingID)
				resp.Code = extwire.MACodeEndpointUnavailable
			} else {
				resp.URL = ep.WebSocketURL()
			}
			wctx, cancelW := context.WithTimeout(context.Background(), audioWriteTimeout)
			werr := writeFrame(wctx, resp)
			cancelW()
			if werr != nil {
				return werr
			}
		case extwire.MAFSeek:
			if frame.At != nil {
				if err := feed.Seek(*frame.At); err != nil {
					if errors.Is(err, recordingwire.ErrRecordingStopped) || errors.Is(err, recordingwire.ErrFeedClosed) {
						return nil
					}
					return err
				}
			}
		case extwire.MAFWarning:
			sess.svc.logf("meetingbot: meeting_audio warning recording=%s code=%s: %s", recordingID, frame.Code, frame.Message)
		case extwire.MAFError:
			sess.svc.logf("meetingbot: meeting_audio error recording=%s code=%s fatal=%v: %s", recordingID, frame.Code, frame.Fatal, frame.Message)
			if frame.Fatal {
				return errors.New("meeting_audio fatal error: " + string(frame.Code))
			}
		case extwire.MAFDone:
			return nil
		}
	}
}
