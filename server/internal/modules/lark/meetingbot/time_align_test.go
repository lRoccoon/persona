package meetingbot

import (
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestCaptionClockEpochAndRelativeTimestamps(t *testing.T) {
	joined := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	clk := newCaptionClock(joined)

	// Epoch ms (> 1e12) anchored on join time before first audio frame arrives.
	s, e := clk.CaptionSpan(joined.Add(5*time.Second).UnixMilli(), joined.Add(8500*time.Millisecond).UnixMilli(), joined.Add(9*time.Second))
	if s != 5.0 || e != 8.5 {
		t.Fatalf("epoch span = [%v, %v], want [5, 8.5]", s, e)
	}

	// Relative ms (<= 1e12).
	s, e = clk.CaptionSpan(1500, 4250, joined.Add(5*time.Second))
	if s != 1.5 || e != 4.25 {
		t.Fatalf("relative span = [%v, %v], want [1.5, 4.25]", s, e)
	}

	// Missing end_time_ms falls back to start.
	s, e = clk.CaptionSpan(2000, 0, joined.Add(3*time.Second))
	if s != 2.0 || e != 2.0 {
		t.Fatalf("missing end span = [%v, %v], want [2, 2]", s, e)
	}

	// Anchor on the first audio frame arriving 10 seconds after join; earlier captions clamp to 0.
	firstAudio := joined.Add(10 * time.Second)
	if !clk.SetAudioAnchor(firstAudio) {
		t.Fatal("first SetAudioAnchor should return true")
	}
	if clk.SetAudioAnchor(joined.Add(30 * time.Second)) {
		t.Fatal("second SetAudioAnchor should be ignored")
	}

	// Epoch timestamp 4 seconds before first audio frame clamps to 0.
	s, e = clk.CaptionSpan(joined.Add(6*time.Second).UnixMilli(), joined.Add(12*time.Second).UnixMilli(), joined.Add(13*time.Second))
	if s != 0 || e != 2.0 {
		t.Fatalf("pre-anchor epoch span = [%v, %v], want [0, 2]", s, e)
	}

	// Relative timestamp 3 seconds after join (7s before first audio) clamps to 0.
	s, e = clk.CaptionSpan(3000, 14000, joined.Add(15*time.Second))
	if s != 0 || e != 4.0 {
		t.Fatalf("pre-anchor relative span = [%v, %v], want [0, 4]", s, e)
	}

	// Missing both timestamps falls back to arrival time relative to anchor.
	s, e = clk.CaptionSpan(0, 0, firstAudio.Add(7500*time.Millisecond))
	if s != 7.5 || e != 7.5 {
		t.Fatalf("fallback arrival span = [%v, %v], want [7.5, 7.5]", s, e)
	}
}

func TestCaptionClockMedianOffsetCalibration(t *testing.T) {
	joined := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	clk := newCaptionClock(joined)
	clk.SetAudioAnchor(joined)

	// Captions are systematically 2.5 seconds earlier than Persona's hub lines.
	captions := []captionEntry{
		{sentenceID: "s1", text: "Let us review the deployment timeline today.", startTimeMs: joined.Add(10 * time.Second).UnixMilli(), endTimeMs: joined.Add(13 * time.Second).UnixMilli()},
		{sentenceID: "s2", text: "Alice will verify the staging rollout tomorrow.", startTimeMs: joined.Add(25 * time.Second).UnixMilli(), endTimeMs: joined.Add(29 * time.Second).UnixMilli()},
		{sentenceID: "s3", text: "We should keep the default feature flag off.", startTimeMs: joined.Add(40 * time.Second).UnixMilli(), endTimeMs: joined.Add(44 * time.Second).UnixMilli()},
		{sentenceID: "s4", text: "Unmatched side remark.", startTimeMs: joined.Add(55 * time.Second).UnixMilli(), endTimeMs: joined.Add(57 * time.Second).UnixMilli()},
	}
	clk.ObserveHubLine(recordingwire.CaptureLine{N: 1, Start: 12.4, End: 15.4, Text: "Let us review the deployment timeline today"})
	clk.ObserveHubLine(recordingwire.CaptureLine{N: 2, Start: 27.5, End: 31.5, Text: "Alice will verify the staging rollout tomorrow."})
	clk.ObserveHubLine(recordingwire.CaptureLine{N: 3, Start: 42.6, End: 46.6, Text: "We should keep the default feature flag off!"})

	// Before calibrateFirstAfter (5m), MaybeCalibrate does not run yet.
	if clk.MaybeCalibrate(joined.Add(2*time.Minute), captions) {
		t.Fatal("MaybeCalibrate ran before calibrateFirstAfter")
	}
	// At 5 minutes, median of [2.4, 2.5, 2.6] = 2.5s applies.
	if !clk.MaybeCalibrate(joined.Add(5*time.Minute), captions) {
		t.Fatal("expected MaybeCalibrate to apply offset at 5 minutes")
	}
	if math.Abs(clk.offsetSec-2.5) > 0.01 {
		t.Fatalf("offsetSec = %v, want ~2.5", clk.offsetSec)
	}
	s, e := clk.CaptionSpan(captions[0].startTimeMs, captions[0].endTimeMs, joined.Add(15*time.Second))
	if s != 12.5 || e != 15.5 {
		t.Fatalf("calibrated span = [%v, %v], want [12.5, 15.5]", s, e)
	}
}
