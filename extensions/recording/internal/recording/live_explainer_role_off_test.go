package recordingext

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
)

// explaining is app with the live explainer on and quick, over a model that explains one term.
func explaining(t *testing.T, host *captureHost) *runtimeApp {
	t.Helper()
	host.answers = func(slot string) string {
		if slot != sessionport.ModelSlotExplainer {
			return "{}"
		}
		return `{"items":[{"term":"position bias","at":0,"explanation":"Models favour what comes first."}]}`
	}
	app := host.start(t)
	app.explainerInterval = time.Millisecond
	app.policySnapshot = func(context.Context, string) (sessionport.PolicySnapshot, error) {
		return sessionport.PolicySnapshot{LiveExplainerSupported: true, LiveExplainerEnabled: true}, nil
	}
	return app
}

func (h *captureHost) explained(t *testing.T) (live docwriter.Live, asked string) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if raw := h.recs[botMeeting].files["live.json"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &live); err != nil {
			t.Fatal(err)
		}
	}
	return live, strings.Join(h.asked, "\n")
}

func waitExplained(t *testing.T, h *captureHost, what string, ok func(live docwriter.Live, asked string) bool) {
	t.Helper()
	waitUntilCond(t, func() bool { return ok(h.explained(t)) }, 10*time.Second, what+": the explainer did not run as expected")
}

const (
	longLine = "Position bias means that a model prefers the answer it was shown first, whatever its content."
	nextLine = "Length generalization asks whether it still works on inputs longer than those it was trained on."
)

// The web records with the assistant's role off: its lines stay out of the live log, and still wake the explainer,
// each time more was said.
func TestTheExplainerWakesForLinesSaidWithTheRoleOff(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := explaining(t, host)
	phoneUploads(t, app, 1, nil)
	p := recordOnAPhone(t, app, `{"type":"start","timeline":{"roles":[{"at":0,"attendance":"off"}]}}`)
	p.audio(1)
	job := speech.job(t)
	job.say(0, 1, longLine)
	waitExplained(t, host, "after the first line", func(live docwriter.Live, asked string) bool {
		return len(live.Explanations) == 1 && strings.Contains(asked, longLine)
	})
	p.audio(1)
	job.say(1, 2, nextLine)
	waitExplained(t, host, "after the next line", func(_ docwriter.Live, asked string) bool {
		return strings.Contains(asked, nextLine)
	})
	if live, _ := host.explained(t); len(live.Segments) != 0 {
		t.Errorf("live log = %v, want nothing said with the role off", live.Segments)
	}
}

// Once a meeting has a live log the explainer reads only that: what is said after the role went off is not given to it.
func TestTheExplainerIsNotGivenWhatWasSaidAfterTheRoleWentOff(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := explaining(t, host)
	phoneUploads(t, app, 1, nil)
	p := recordOnAPhone(t, app, `{"type":"start","timeline":{"roles":[{"at":0,"attendance":"listener"}]}}`)
	p.audio(1)
	job := speech.job(t)
	job.say(0, 1, longLine)
	p.line(longLine)
	waitExplained(t, host, "with the role on", func(live docwriter.Live, _ string) bool { return len(live.Explanations) == 1 })
	p.socket.writeText(`{"type":"role","at":1.5,"attendance":"off"}`)
	p.audio(1) // its ack says that the role was taken
	job.say(1, 2, nextLine)
	waitText(t, host, "hub_segments.json", 2)
	p.socket.writeText(`{"type":"role","at":2,"attendance":"listener"}`)
	p.audio(1)
	const back = "Ablation studies remove one part of a system at a time to see how much that part contributed."
	job.say(2, 3, back)
	waitExplained(t, host, "with the role on again", func(_ docwriter.Live, asked string) bool { return strings.Contains(asked, back) })
	if _, asked := host.explained(t); strings.Contains(asked, nextLine) {
		t.Errorf("the model was given what was said with the role off: %q", asked)
	}
}
