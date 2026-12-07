package meetingbot

import (
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

const (
	// Caption timestamps strictly above 1e12 are Unix epoch milliseconds; smaller positive values
	// are relative milliseconds from meeting start.
	epochMsThreshold int64 = 1_000_000_000_000

	// Offset calibration against Persona's own hub transcription lines: wait until the meeting has
	// accumulated enough aligned speech, then re-check periodically.
	calibrateFirstAfter    = 5 * time.Minute
	calibrateEvery         = 10 * time.Minute
	minCalibrationMatches  = 3
	maxOffsetCorrectionSec = 60.0
	maxHubLineSamples      = 200
)

type hubLineSample struct {
	start float64
	end   float64
	norm  string
}

// captionClock converts Feishu caption timestamps (either Unix epoch ms or relative ms) into
// recording seconds anchored on the local time of the first audio frame (falling back to join time
// before audio starts), with optional median offset refinement against Persona's own hub lines.
type captionClock struct {
	joinedAt       time.Time
	audioAnchor    time.Time
	hasAudioAnchor bool
	offsetSec      float64
	hubLines       []hubLineSample
	lastCalibrated time.Time
}

func newCaptionClock(joinedAt time.Time) *captionClock {
	return &captionClock{joinedAt: joinedAt.UTC()}
}

func (c *captionClock) anchor() time.Time {
	if c.hasAudioAnchor && !c.audioAnchor.IsZero() {
		return c.audioAnchor
	}
	return c.joinedAt
}

// SetAudioAnchor anchors recording second 0 on the local arrival time of the first audio frame.
// Only the first call takes effect so reconnects do not shift the recording timeline.
func (c *captionClock) SetAudioAnchor(at time.Time) bool {
	if c.hasAudioAnchor || at.IsZero() {
		return false
	}
	c.audioAnchor = at.UTC()
	c.hasAudioAnchor = true
	return true
}

// RawSeconds converts a Feishu caption timestamp (epoch ms if > 1e12, else relative ms) into
// raw recording seconds before offset correction or clamping.
func (c *captionClock) RawSeconds(ms int64) (float64, bool) {
	if ms <= 0 {
		return 0, false
	}
	if ms > epochMsThreshold {
		anchor := c.anchor()
		if anchor.IsZero() {
			return 0, false
		}
		return float64(ms-anchor.UnixMilli()) / 1000.0, true
	}
	raw := float64(ms) / 1000.0
	if c.hasAudioAnchor && !c.joinedAt.IsZero() {
		if lead := c.audioAnchor.Sub(c.joinedAt).Seconds(); lead > 0 {
			raw -= lead
		}
	}
	return raw, true
}

// CaptionSpan returns clamped recording seconds [start, end] for one caption entry.
// Negative values (captions produced before the anchor) are clamped to 0.
func (c *captionClock) CaptionSpan(startMs, endMs int64, seenAt time.Time) (start, end float64) {
	rawStart, okStart := c.RawSeconds(startMs)
	if !okStart {
		if anchor := c.anchor(); !anchor.IsZero() && !seenAt.IsZero() {
			rawStart = seenAt.Sub(anchor).Seconds()
		}
	}
	start = rawStart + c.offsetSec
	if start < 0 {
		start = 0
	}
	if rawEnd, okEnd := c.RawSeconds(endMs); okEnd {
		end = rawEnd + c.offsetSec
	} else {
		end = start
	}
	if end < start {
		end = start
	}
	return roundMillis(start), roundMillis(end)
}

// ObserveHubLine records one hub-transcribed line for optional caption clock offset alignment.
func (c *captionClock) ObserveHubLine(line recordingwire.CaptureLine) {
	norm := normalizeAlignmentText(line.Text)
	if norm == "" {
		return
	}
	if len(c.hubLines) >= maxHubLineSamples {
		copy(c.hubLines, c.hubLines[1:])
		c.hubLines = c.hubLines[:maxHubLineSamples-1]
	}
	c.hubLines = append(c.hubLines, hubLineSample{
		start: line.Start,
		end:   line.End,
		norm:  norm,
	})
}

// MaybeCalibrate updates the median offset when enough meeting time has elapsed and at least
// minCalibrationMatches hub lines match Feishu captions. Returns true when offsetSec changed.
func (c *captionClock) MaybeCalibrate(now time.Time, captions []captionEntry) bool {
	if len(c.hubLines) < minCalibrationMatches || len(captions) < minCalibrationMatches {
		return false
	}
	anchor := c.anchor()
	if anchor.IsZero() {
		return false
	}
	if c.lastCalibrated.IsZero() {
		if now.Sub(anchor) < calibrateFirstAfter {
			return false
		}
	} else if now.Sub(c.lastCalibrated) < calibrateEvery {
		return false
	}
	c.lastCalibrated = now
	return c.calibrateNow(captions)
}

func (c *captionClock) calibrateNow(captions []captionEntry) bool {
	if len(c.hubLines) < minCalibrationMatches || len(captions) < minCalibrationMatches {
		return false
	}
	type cand struct {
		rawStart float64
		norm     string
		used     bool
	}
	cands := make([]cand, 0, len(captions))
	for _, cap := range captions {
		norm := normalizeAlignmentText(cap.text)
		if norm == "" {
			continue
		}
		raw, ok := c.RawSeconds(cap.startTimeMs)
		if !ok {
			continue
		}
		cands = append(cands, cand{rawStart: raw, norm: norm})
	}
	if len(cands) < minCalibrationMatches {
		return false
	}
	var deltas []float64
	for _, hl := range c.hubLines {
		bestIdx := -1
		bestScore := 0.0
		bestDelta := 0.0
		for i := range cands {
			if cands[i].used {
				continue
			}
			delta := hl.start - cands[i].rawStart
			if math.Abs(delta) > maxOffsetCorrectionSec {
				continue
			}
			score := alignmentSimilarity(hl.norm, cands[i].norm)
			if score >= 0.6 && score > bestScore {
				bestScore = score
				bestIdx = i
				bestDelta = delta
			}
		}
		if bestIdx >= 0 {
			cands[bestIdx].used = true
			deltas = append(deltas, bestDelta)
		}
	}
	if len(deltas) < minCalibrationMatches {
		return false
	}
	slices.Sort(deltas)
	mid := len(deltas) / 2
	var med float64
	if len(deltas)%2 == 1 {
		med = deltas[mid]
	} else {
		med = (deltas[mid-1] + deltas[mid]) / 2.0
	}
	med = math.Max(-maxOffsetCorrectionSec, math.Min(maxOffsetCorrectionSec, roundMillis(med)))
	if math.Abs(med-c.offsetSec) < 0.05 {
		return false
	}
	c.offsetSec = med
	return true
}

func normalizeAlignmentText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func alignmentSimilarity(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1
	}
	ra, rb := []rune(a), []rune(b)
	shorter, longer := ra, rb
	if len(shorter) > len(longer) {
		shorter, longer = longer, shorter
	}
	if len(shorter) >= 6 && strings.Contains(string(longer), string(shorter)) {
		return float64(len(shorter)) / float64(len(longer))
	}
	if len(ra) < 2 || len(rb) < 2 {
		return 0
	}
	gramsA := make(map[string]struct{}, len(ra)-1)
	for i := 0; i < len(ra)-1; i++ {
		gramsA[string(ra[i:i+2])] = struct{}{}
	}
	gramsB := make(map[string]struct{}, len(rb)-1)
	for i := 0; i < len(rb)-1; i++ {
		gramsB[string(rb[i:i+2])] = struct{}{}
	}
	inter := 0
	for g := range gramsA {
		if _, ok := gramsB[g]; ok {
			inter++
		}
	}
	union := len(gramsA) + len(gramsB) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func roundMillis(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*1000) / 1000
}
