package channelpace_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type mirrorDelivery struct {
	id, ref, text string
}

// mirrorPort models the Send contract: a successful ref replays its result
// and a failed ref remains eligible. It also records every call to the seam.
type mirrorPort struct {
	channelpace.NotifyPort
	items      []proto.Item
	channels   []string
	failOnce   string
	mu         sync.Mutex
	attempts   []mirrorDelivery
	deliveries []mirrorDelivery
	sent       map[string]bool
}

func (p *mirrorPort) TextChannels(context.Context) []channel.View {
	var views []channel.View
	for _, id := range p.channels {
		views = append(views, channel.View{
			ID: id, Name: id, Capabilities: channel.Capabilities{Push: true},
			Features: []channel.Feature{{ID: channel.FeatureSync, On: true}},
		})
	}
	return views
}

func (*mirrorPort) IsMainOn(context.Context, string, string) bool             { return true }
func (*mirrorPort) TaskOfConversation(context.Context, string, string) string { return "" }
func (*mirrorPort) QuietTaskTurn(context.Context, string, string) bool        { return false }
func (*mirrorPort) Session(context.Context, string, string) (proto.Session, bool) {
	return proto.Session{}, true
}
func (*mirrorPort) MirrorRedact(context.Context, proto.Session) bool       { return false }
func (*mirrorPort) TransientRetryTurn(context.Context, proto.Session) bool { return false }
func (*mirrorPort) BotLang(context.Context) i18n.Lang                      { return i18n.En }
func (*mirrorPort) Logf(string, ...any)                                    {}

func (p *mirrorPort) Items(context.Context, string, string) ([]proto.Item, error) {
	return p.items, nil
}
func (*mirrorPort) WatchedMirror(context.Context, []proto.Item, string, string) bool {
	return false
}
func (p *mirrorPort) LastTurn(ctx context.Context, machine, session string) (string, string, string, bool) {
	return channelpace.LastTurnOf(ctx, p, machine, session)
}

func (p *mirrorPort) Tell(ctx context.Context, id, replyTo, text, kind string) error {
	return p.Send(ctx, id, "", text, kind, replyTo)
}
func (p *mirrorPort) Send(_ context.Context, id, ref, text, kind, replyTo string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	msg := mirrorDelivery{id: id, ref: ref, text: text}
	p.attempts = append(p.attempts, msg)
	if id == p.failOnce {
		p.failOnce = ""
		return errors.New("channel unavailable")
	}
	if ref != "" {
		if p.sent[ref] {
			return nil
		}
		if p.sent == nil {
			p.sent = make(map[string]bool)
		}
		p.sent[ref] = true
	}
	p.deliveries = append(p.deliveries, msg)
	return nil
}

func answerItem(id, text string) proto.Item {
	return proto.Item{ID: id, Role: "assistant", Kind: proto.KindText, Text: text}
}

func TestMirrorCheckedIgnoresCompactionAndSendsTheNextAnswer(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
		answerItem("a1", "The checks passed."),
		answerItem("a2", "The update is ready."),
	}}
	mirror := func() { channelpace.MirrorChecked(t.Context(), p, "machine", "session", false) }
	mirror()
	p.items = append(p.items,
		proto.Item{ID: "n1", Role: "system", Kind: proto.KindNotice, Text: "Context compacted"},
		proto.Item{ID: "n2", Role: "system", Kind: proto.KindNotice, Text: "Resumed from compacted context"})
	mirror()
	if len(p.deliveries) != 1 || len(p.attempts) != 2 || p.attempts[0] != p.attempts[1] ||
		!strings.HasSuffix(p.deliveries[0].text, "The checks passed.\n\nThe update is ready.") {
		t.Fatalf("compaction changed the mirror: attempts=%+v, deliveries=%+v", p.attempts, p.deliveries)
	}
	p.items = append(p.items, answerItem("a3", "The rollout finished."))
	mirror()
	if len(p.deliveries) != 2 || !strings.HasSuffix(p.deliveries[1].text, "The rollout finished.") {
		t.Fatalf("the next answer was not delivered: %+v", p.deliveries)
	}
}

func TestMirrorCheckedDistinguishesTurnsWithTheSameWords(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}}
	turns := []struct{ machine, session, id string }{
		{"machine", "session", "a1"},
		{"machine", "session", "a2"},
		{"other-machine", "session", "a1"},
		{"machine", "other-session", "a1"},
	}
	for _, turn := range turns {
		p.items = []proto.Item{answerItem(turn.id, "No changes.")}
		for range 2 { // the second trigger sees an unchanged transcript
			channelpace.MirrorChecked(t.Context(), p, turn.machine, turn.session, false)
		}
	}
	if len(p.deliveries) != len(turns) {
		t.Fatalf("want one delivery per turn with the same text: %+v", p.deliveries)
	}
}

func TestMirrorCheckedDeliversAnAnswerThatGrows(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{answerItem("a1", "The check started.")}}
	mirror := func() { channelpace.MirrorChecked(t.Context(), p, "machine", "session", false) }
	mirror()
	p.items[0].Text = "The check started and passed."
	mirror()
	mirror()
	if len(p.deliveries) != 2 || !strings.HasSuffix(p.deliveries[1].text, p.items[0].Text) {
		t.Fatalf("the complete answer was not delivered once: %+v", p.deliveries)
	}
}

func TestMirrorCheckedRetriesOnlyTheFailedChannel(t *testing.T) {
	p := &mirrorPort{
		channels: []string{"unavailable", "available"},
		failOnce: "unavailable",
		items:    []proto.Item{answerItem("a1", "The checks passed.")},
	}
	mirror := func() { channelpace.MirrorChecked(t.Context(), p, "machine", "session", false) }
	mirror()
	if len(p.deliveries) != 1 || p.deliveries[0].id != "available" {
		t.Fatalf("want the available channel to receive the first send: %+v", p.deliveries)
	}
	mirror()
	if len(p.deliveries) != 2 || p.deliveries[1].id != "unavailable" ||
		p.deliveries[0].ref == p.deliveries[1].ref {
		t.Fatalf("want only the failed channel to receive the retry: %+v", p.deliveries)
	}
	refs := make(map[string]string)
	for _, msg := range p.attempts {
		if ref := refs[msg.id]; msg.ref == "" || ref != "" && msg.ref != ref {
			t.Fatalf("want a stable ref for each channel: %+v", p.attempts)
		}
		refs[msg.id] = msg.ref
	}
}

func TestMirrorCheckedWithNoAnswerItemID(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{answerItem("", "No changes.")}}
	p.items[0].TS = time.Unix(100, 123)
	mirror := func() { channelpace.MirrorChecked(t.Context(), p, "machine", "session", false) }
	mirror()
	p.items = append(p.items,
		proto.Item{ID: "d1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 5}},
		proto.Item{ID: "n1", Role: "system", Kind: proto.KindNotice, Task: &proto.TaskNote{}, Text: "Background task finished"},
	)
	mirror()
	if _, _, turn, ok := p.LastTurn(t.Context(), "machine", "session"); !ok || turn != "1970-01-01T00:01:40.000000123Z" {
		t.Fatalf("want the answer timestamp as identity, got %q", turn)
	}
	p.items[0].TS = p.items[0].TS.Add(time.Second)
	mirror()
	if len(p.deliveries) != 2 {
		t.Fatalf("distinct timestamped answers should each arrive once: %+v", p.deliveries)
	}
}

func TestMirrorCheckedWithNoAnswerIdentity(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}}
	for _, answer := range []string{"The checks passed.", "The rollout finished."} {
		p.items = []proto.Item{answerItem("", answer)}
		channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	}
	if len(p.deliveries) != 2 || p.deliveries[0].ref != "" || p.deliveries[1].ref != "" {
		t.Fatalf("unidentified answers should go out independently: %+v", p.deliveries)
	}
}

func TestLastTurnUsesRetainedAnswerItem(t *testing.T) {
	const report = "## Report\n\nThe checks passed."
	p := &mirrorPort{items: []proto.Item{
		answerItem("report", report),
		{ID: "tool", Role: "assistant", Kind: proto.KindToolUse},
		{ID: "placeholder", Role: "assistant", Kind: proto.KindThinking, Text: "No response requested."},
		{ID: "notice", Role: "system", Kind: proto.KindNotice},
	}}
	_, answer, turn, ok := p.LastTurn(t.Context(), "machine", "session")
	if !ok || answer != report || turn != "report" {
		t.Fatalf("want the retained report and its item ID, got answer=%q turn=%q ok=%v", answer, turn, ok)
	}
}

func TestMirrorCheckedReusesRefAcrossHistoryRotation(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}}
	at := time.Unix(100, 0)
	input := proto.Item{Role: "user", Kind: proto.KindText, Text: "Check the status.", ClientMsgID: "request"}
	answer := answerItem("live-answer", "The check passed.")
	input.ID, input.Seq, input.TS = "live-input", 10, at
	answer.Seq, answer.TS = 12, at.Add(time.Second)
	p.items = []proto.Item{input, answer}
	_, _, liveTurn, _ := p.LastTurn(t.Context(), "machine", "session")
	channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)

	input.ID, input.Seq, input.TS = "exported-input", 9, at.Add(2*time.Second)
	answer.ID, answer.Seq, answer.TS = "exported-answer", 10, at.Add(3*time.Second)
	p.items = []proto.Item{input, answer}
	_, _, exportedTurn, _ := p.LastTurn(t.Context(), "machine", "session")
	for range 2 {
		channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	}
	if liveTurn == "" || liveTurn != exportedTurn || len(p.deliveries) != 1 {
		t.Fatalf("history rotation changed the mirror: turns %q and %q, attempts %+v", liveTurn, exportedTurn, p.attempts)
	}
}

func TestMirrorCheckedDeliversChangedAnswerToSameInput(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
		{Role: "user", Kind: proto.KindText, ClientMsgID: "request"},
		answerItem("answer", "The check started."),
	}}
	_, _, firstTurn, _ := p.LastTurn(t.Context(), "machine", "session")
	channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)

	p.items[1].Text = "The check started and passed."
	_, _, finishedTurn, _ := p.LastTurn(t.Context(), "machine", "session")
	channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	if firstTurn == finishedTurn || len(p.deliveries) != 2 ||
		!strings.HasSuffix(p.deliveries[1].text, p.items[1].Text) {
		t.Fatalf("the completed answer needs a new turn identity and delivery: %+v", p.deliveries)
	}
}

func TestMirrorCheckedDistinguishesInputsWithIdenticalAnswers(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}}
	for _, inputID := range []string{"request-1", "request-2"} {
		p.items = []proto.Item{
			{ID: "input", Role: "user", Kind: proto.KindText, Text: "Any changes?", ClientMsgID: inputID},
			answerItem("answer", "No changes."),
		}
		channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	}
	if len(p.deliveries) != 2 {
		t.Fatalf("each input needed its own delivery: %+v", p.attempts)
	}
}

func TestMirrorCheckedDoesNotBorrowAnOlderInput(t *testing.T) {
	boundaries := []struct {
		name string
		item proto.Item
	}{
		{"wake", proto.Item{Role: "system", Kind: proto.KindNotice, Wake: true}},
		{"routine", proto.Item{Role: "user", Kind: proto.KindText, Text: "Run the scheduled check.",
			Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "daily"}}},
		{"local input", proto.Item{Role: "user", Kind: proto.KindText, Text: "Check again."}},
		{"hidden resume after a turn end", proto.Item{Role: "system", Kind: "turn_duration"}},
	}
	for _, b := range boundaries {
		t.Run(b.name, func(t *testing.T) {
			p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
				{Role: "user", Kind: proto.KindText, ClientMsgID: "owner-request", Text: "Any changes?"},
				answerItem("owner-answer", "No changes."),
			}}
			channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
			// A turn page may still include the last explicit owner question.
			p.items = append(p.items, b.item, answerItem("new-answer", "No changes."))
			_, _, turn, _ := p.LastTurn(t.Context(), "machine", "session")
			channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
			channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
			if turn != "new-answer" || len(p.deliveries) != 2 {
				t.Fatalf("want the new answer's own fallback identity, got %q with deliveries %+v", turn, p.deliveries)
			}
		})
	}
}

func TestMirrorCheckedUsesLatestAnsweredSteer(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "opening", Text: "Check the first job."},
		answerItem("a1", "No changes."),
	}}
	mirror := func() { channelpace.MirrorChecked(t.Context(), p, "machine", "session", false) }
	mirror()
	p.items = append(p.items, proto.Item{
		ID: "u2", Role: "user", Kind: proto.KindText, ClientMsgID: "steer", Text: "Also check the second job.", Queued: true,
	})
	mirror()
	if len(p.deliveries) != 1 {
		t.Fatalf("an unanswered steer must not rebind the previous answer: %+v", p.deliveries)
	}
	p.items = append(p.items, answerItem("a2-live", "No changes."))
	mirror()
	p.items[2].ID = "u2-exported"
	p.items[3].ID = "a2-exported"
	mirror()
	if len(p.deliveries) != 2 {
		t.Fatalf("want one delivery for each answered input across handoff: %+v", p.attempts)
	}
}

func TestMirrorCheckedSkipsOriginChannelAfterSteer(t *testing.T) {
	const question = "Check the first job."
	const final = "Both jobs passed."
	opening := prompts.RenderChannelMessage(prompts.ChannelMessage{Persona: true, Name: "origin", Text: question})
	p := &mirrorPort{channels: []string{"origin", "other"}, items: []proto.Item{
		{Role: "user", Kind: proto.KindText, ClientMsgID: "origin-message", Text: opening},
		answerItem("partial", "The first job passed."),
		{Role: "user", Kind: proto.KindText, ClientMsgID: "steer", Text: "Also check the second job.", Queued: true},
		answerItem("final", final),
	}}
	channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	if len(p.attempts) != 1 || p.attempts[0].id != "other" ||
		!strings.Contains(p.attempts[0].text, question) || !strings.HasSuffix(p.attempts[0].text, "\n\n"+final) ||
		strings.Contains(p.attempts[0].text, "The first job passed.") {
		t.Fatalf("want the opening question and final answer mirrored only to the other channel: %+v", p.attempts)
	}
}

func TestMirrorCheckedSkipsOriginChannelAfterQueuedImages(t *testing.T) {
	const question = "Check the first job."
	const final = "The screenshots confirm both jobs passed."
	opening := prompts.RenderChannelMessage(prompts.ChannelMessage{Persona: true, Name: "origin", Text: question})
	p := &mirrorPort{channels: []string{"origin", "other"}, items: []proto.Item{
		{Role: "user", Kind: proto.KindText, ClientMsgID: "origin-message", Text: opening},
		answerItem("partial", "Checking the first job."),
		{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "check"},
		{Role: "user", Kind: proto.KindImage, ID: "image-1", ClientMsgID: "steer", Queued: true},
		{Role: "user", Kind: proto.KindImage, ID: "image-2", ClientMsgID: "steer", Queued: true},
		answerItem("final", final),
	}}
	asked, answer, turn, ok := p.LastTurn(t.Context(), "machine", "session")
	channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	if !ok || asked != strings.TrimSpace(opening) || answer != final || len(p.deliveries) != 1 ||
		p.deliveries[0].id != "other" || !strings.Contains(p.deliveries[0].text, question) {
		t.Fatalf("want the original question and final answer sent only to the other channel, got asked=%q answer=%q deliveries=%+v", asked, answer, p.deliveries)
	}
	p.items = p.items[3:]
	if asked, _, imageTurn, ok := p.LastTurn(t.Context(), "machine", "session"); !ok || asked != "" || imageTurn != turn {
		t.Fatalf("want the image group's identity on both pages, got asked=%q turn=%q, want %q", asked, imageTurn, turn)
	}
}

func TestMirrorCheckedAssemblesReportAcrossQueuedInput(t *testing.T) {
	const opening = "Check the rollout."
	const report = "## Rollout\n\nBoth checks passed."
	const update = "The final check also passed."
	for _, tc := range []struct {
		name, kind, input, want string
		followup                []proto.Item
	}{
		{name: "image", kind: proto.KindImage, want: report},
		{name: "text", kind: proto.KindText, input: "Check the last job too.", want: update, followup: []proto.Item{answerItem("update", update)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: opening},
				answerItem("report", report),
				{Role: "user", Kind: tc.kind, Text: tc.input, Queued: true},
				{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "check"},
				{Role: "user", Kind: proto.KindToolResult, ToolUseID: "check"},
			}}
			p.items = append(p.items, tc.followup...)
			p.items = append(p.items, proto.Item{Role: "assistant", Kind: proto.KindThinking, Text: "No response requested."})
			asked, answer, _, ok := p.LastTurn(t.Context(), "machine", "session")
			channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
			if !ok || asked != opening || answer != tc.want || len(p.deliveries) != 1 || !strings.HasSuffix(p.deliveries[0].text, "\n\n"+tc.want) {
				t.Fatalf("want opening prompt and answer %q, got asked=%q answer=%q deliveries=%+v", tc.want, asked, answer, p.deliveries)
			}
		})
	}
}

func TestLastTurnKeepsRoutinePromptAcrossSteers(t *testing.T) {
	const opening = "⏰ Run the scheduled check."
	first := proto.Item{Role: "user", Kind: proto.KindText, Text: opening, Injected: &proto.Injected{
		Kind: proto.InjectedFollowup, State: "daily",
	}}
	middle := proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "steer-1", Text: "Check the second job.", Queued: true}
	last := proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "steer-2", Text: "Include the warnings.", Queued: true}
	reply := answerItem("final", "Both jobs passed with no warnings.")
	p := &mirrorPort{items: []proto.Item{last, reply}}
	partialAsked, _, steerTurn, ok := p.LastTurn(t.Context(), "machine", "session")
	if !ok || partialAsked != "" {
		t.Fatalf("a page starting at a steer has no opener, got asked=%q ok=%v", partialAsked, ok)
	}
	p.items = []proto.Item{first, answerItem("partial-1", "First job passed."), middle,
		answerItem("partial-2", "Second job passed."), last, reply}
	asked, answer, turn, ok := p.LastTurn(t.Context(), "machine", "session")
	if !ok || asked != opening || answer != reply.Text || turn != steerTurn || !strings.HasPrefix(turn, "input:") {
		t.Fatalf("want the routine prompt and the last steer's answer and identity, got asked=%q answer=%q turn=%q", asked, answer, turn)
	}
}

func TestLastTurnKeepsBriefingPromptAcrossRetries(t *testing.T) {
	const opening = "⏰ Prepare the daily briefing."
	const terminalText = "API Error: 401 authentication required"
	end := proto.Item{Role: "system", Kind: "turn_duration"}
	transient := proto.Item{ID: "transient", Role: "assistant", Kind: proto.KindText, Text: "API Error: 503 service unavailable", IsError: true}
	terminal := proto.Item{ID: "terminal", Role: "assistant", Kind: proto.KindText, Text: terminalText, IsError: true}
	var runner briefingadapt.Runner
	runner.SetSessionRun("session", &modapi.BriefRun{Facts: &modapi.BriefSnapshot{At: time.Now()}})
	for _, tc := range []struct {
		name       string
		earlierTry bool
	}{
		{name: "one retry"},
		{name: "repeated retries", earlierTry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &mirrorPort{items: []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: opening, Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "daily"}},
				transient, end,
			}}
			if tc.earlierTry {
				p.items = append(p.items, proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: channel.AutoResumeClientIDPrefix + "session", Text: "Continue.", Wake: true}, transient, end)
			}
			p.items = append(p.items,
				proto.Item{Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}}, terminal, end)
			asked, answer, turn, ok := channelpace.LastTurnMatching(t.Context(), p, "machine", "session", nil)
			if !ok || asked != opening || answer != terminalText || turn != terminal.ID ||
				!runner.IsFailure("session", asked, assistantwire.CutOff(answer)) {
				t.Fatalf("want the briefing prompt and latest failure for briefFailure, got asked=%q answer=%q turn=%q", asked, answer, turn)
			}
		})
	}
}

func TestLastTurnKeepsBriefingPromptAcrossHiddenResumes(t *testing.T) {
	const opening = "⏰ Prepare the daily briefing."
	const limit = "You've hit your session limit · resets "
	end := proto.Item{Role: "system", Kind: "turn_duration"}
	var runner briefingadapt.Runner
	runner.SetSessionRun("session", &modapi.BriefRun{Facts: &modapi.BriefSnapshot{At: time.Now()}})
	p := &mirrorPort{items: []proto.Item{
		{Role: "user", Kind: proto.KindText, Text: opening, Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "daily"}},
		{ID: "first-limit", Role: "assistant", Kind: proto.KindText, Text: limit + "4:20pm (UTC)", IsError: true},
	}}
	for _, tc := range []struct{ name, id, reset string }{
		{name: "one hidden resume", id: "second-limit", reset: "5:20pm (UTC)"},
		{name: "two hidden resumes", id: "third-limit", reset: "6:20pm (UTC)"},
	} {
		want := limit + tc.reset
		p.items = append(p.items, end, proto.Item{ID: tc.id, Role: "assistant", Kind: proto.KindText, Text: want, IsError: true})
		t.Run(tc.name, func(t *testing.T) {
			asked, answer, turn, ok := channelpace.LastTurnMatching(t.Context(), p, "machine", "session", nil)
			if !ok || asked != opening || answer != want || turn != tc.id ||
				!runner.IsFailure("session", asked, assistantwire.CutOff(answer)) {
				t.Fatalf("want the briefing prompt and latest limit error, got asked=%q answer=%q turn=%q", asked, answer, turn)
			}
		})
	}
}

func TestLastTurnDoesNotBorrowPromptAcrossImageOrWake(t *testing.T) {
	end := proto.Item{Role: "system", Kind: "turn_duration"}
	for _, tc := range []struct {
		name  string
		start []proto.Item
	}{
		{name: "hidden resume after image-only input", start: []proto.Item{
			{Role: "user", Kind: proto.KindImage, ClientMsgID: "image-input"}, answerItem("image-answer", "Earlier image answer."), end,
		}},
		{name: "ordinary wake after a closed turn", start: []proto.Item{{Role: "system", Kind: proto.KindNotice, Wake: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &mirrorPort{items: []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: "Private question.", ClientMsgID: "private-input"},
				answerItem("private", "Private answer."), end,
			}}
			reply := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "The latest check finished.", TS: time.Unix(100, 0)}
			p.items = append(p.items, tc.start...)
			p.items = append(p.items, reply)
			asked, answer, turn, ok := p.LastTurn(t.Context(), "machine", "session")
			if !ok || asked != "" || answer != reply.Text || turn != "1970-01-01T00:01:40Z" {
				t.Fatalf("want only the latest answer and its timestamp, got asked=%q answer=%q turn=%q", asked, answer, turn)
			}
		})
	}
}

func TestMirrorCheckedBoundsPromptAcrossContinuations(t *testing.T) {
	const opening = "Check the latest job."
	const final = "The latest job passed."
	end := proto.Item{Role: "system", Kind: "turn_duration"}
	for _, tc := range []struct {
		name, asked string
		input       proto.Item
	}{
		{name: "new question", asked: opening, input: proto.Item{Role: "user", Kind: proto.KindText, Text: opening, ClientMsgID: "ordinary-input"}},
		{name: "image-only turn", input: proto.Item{Role: "user", Kind: proto.KindImage}},
		{name: "ordinary wake", input: proto.Item{Role: "system", Kind: proto.KindNotice, Wake: true}},
		{name: "queued input after an earlier close", input: proto.Item{Role: "user", Kind: proto.KindText, Text: "Check again.", Queued: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: "Private question."},
				answerItem("private", "Private answer."),
				end, tc.input,
				answerItem("earlier", "Earlier attempt."), end,
				{Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}},
				answerItem("final", final), end,
			}}
			asked, answer, turn, ok := p.LastTurn(t.Context(), "machine", "session")
			channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
			if !ok || asked != tc.asked || answer != final || turn != "final" || len(p.deliveries) != 1 ||
				strings.Contains(p.deliveries[0].text, "Private") || !strings.HasSuffix(p.deliveries[0].text, "\n\n"+final) {
				t.Fatalf("want only the current exchange's prompt and answer, got asked=%q answer=%q turn=%q deliveries=%+v", asked, answer, turn, p.deliveries)
			}
		})
	}
}

func TestLastTurnDoesNotGuessAnEarlierOpener(t *testing.T) {
	for _, tc := range []struct {
		name     string
		boundary []proto.Item
		queued   bool
		want     string
	}{
		{name: "unmarked input", want: "Check again."},
		{name: "queued input after a close blocks the earlier opener", queued: true, boundary: []proto.Item{{Role: "system", Kind: "turn_duration"}}},
		{name: "wake", queued: true, boundary: []proto.Item{{Role: "system", Kind: proto.KindNotice, Wake: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &mirrorPort{items: []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: "Private question."},
				answerItem("private", "Private answer."),
			}}
			p.items = append(p.items, tc.boundary...)
			p.items = append(p.items,
				proto.Item{Role: "user", Kind: proto.KindText, Text: "Check again.", Queued: tc.queued},
				answerItem("final", "The check passed."))
			asked, answer, _, ok := p.LastTurn(t.Context(), "machine", "session")
			if !ok || asked != tc.want || answer != "The check passed." {
				t.Fatalf("want asked=%q and the current answer, got asked=%q answer=%q", tc.want, asked, answer)
			}
		})
	}
}

func TestMirrorCheckedKeepsPrivateExchangeOutOfImageReply(t *testing.T) {
	for _, trailingNotice := range []bool{false, true} {
		name := "without notice"
		if trailingNotice {
			name = "with error notice"
		}
		t.Run(name, func(t *testing.T) {
			const publicReply = "The image shows a landscape."
			p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
				{ID: "private-input", Role: "user", Kind: proto.KindText, Text: "Private question.", ClientMsgID: "private"},
				answerItem("private-answer", "Private answer."),
				{ID: "public-input", Role: "user", Kind: proto.KindImage, ClientMsgID: "public"},
				answerItem("public-answer", publicReply),
			}}
			if trailingNotice {
				p.items = append(p.items, proto.Item{Role: "system", Kind: proto.KindNotice, Text: "The model stopped."})
			}

			asked, answer, turn, ok := channelpace.LastTurnMatching(t.Context(), p, "machine", "session", func(items []proto.Item) bool {
				return len(items) == len(p.items) && items[0].ID == "private-input"
			})
			channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
			if !ok || asked != "" || answer != publicReply || len(p.deliveries) != 1 ||
				!strings.HasSuffix(p.deliveries[0].text, publicReply) || strings.Contains(p.deliveries[0].text, "Private") {
				t.Fatalf("want only the public answer, got asked=%q answer=%q deliveries=%+v", asked, answer, p.deliveries)
			}
			p.items = p.items[2:]
			if _, _, publicTurn, ok := p.LastTurn(t.Context(), "machine", "session"); !ok || turn != publicTurn {
				t.Fatalf("earlier exchange changed the public turn: %q versus %q", turn, publicTurn)
			}
		})
	}
}

func TestMirrorCheckedSkipsUnansweredImageTurn(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  []proto.Item
	}{
		{name: "without recorded end"},
		{name: "after recorded end", end: []proto.Item{{Role: "system", Kind: "turn_duration"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: "Private question.", ClientMsgID: "private"},
				answerItem("private-first", "Private first part."),
				answerItem("private-last", "Private last part."),
			}}
			p.items = append(p.items, tc.end...)
			p.items = append(p.items,
				proto.Item{Role: "user", Kind: proto.KindImage, ClientMsgID: "image"},
				proto.Item{Role: "system", Kind: proto.KindNotice, Text: "The image request failed."})
			asked, answer, turn, ok := p.LastTurn(t.Context(), "machine", "session")
			channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
			if ok || asked != "" || answer != "" || turn != "" || len(p.attempts) != 0 {
				t.Fatalf("want no answer for the failed image turn, got asked=%q answer=%q turn=%q attempts=%+v", asked, answer, turn, p.attempts)
			}
		})
	}
}

func TestMirrorCheckedKeepsPrivateExchangeOutOfSteeredImageReply(t *testing.T) {
	const final = "The landscape shows a lake."
	p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
		{Role: "user", Kind: proto.KindText, Text: "Private question.", ClientMsgID: "private"},
		answerItem("private", "Private answer."),
		{Role: "user", Kind: proto.KindImage, ClientMsgID: "image"},
		answerItem("image", "The image shows a landscape."),
		{Role: "user", Kind: proto.KindText, Text: "Describe it in more detail.", ClientMsgID: "steer", Queued: true},
		answerItem("final", final),
	}}
	asked, answer, _, ok := p.LastTurn(t.Context(), "machine", "session")
	channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	if !ok || asked != "" || answer != final || len(p.deliveries) != 1 ||
		p.deliveries[0].text != i18n.T(i18n.En, "assistant-channels_plugin.main_chat")+"\n\n"+final {
		t.Fatalf("want the image turn's final answer with no quoted question, got asked=%q answer=%q deliveries=%+v", asked, answer, p.deliveries)
	}
}

func TestLastTurnKeepsTextAndImagesInOneInput(t *testing.T) {
	question := proto.Item{
		ID: "input#1", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Compare these images.", ClientMsgID: "compare",
	}
	first := answerItem("first", "Both show a landscape.")
	second := answerItem("second", "The second image is brighter.")
	p := &mirrorPort{items: []proto.Item{question, first, second}}
	_, _, textOnlyTurn, _ := p.LastTurn(t.Context(), "machine", "session")
	p.items = []proto.Item{
		{ID: "input#0", Seq: 3, Role: "user", Kind: proto.KindImage},
		question,
		{ID: "input#2", Seq: 3, Role: "user", Kind: proto.KindImage},
		first,
		{ID: "tool-image", Role: "user", Kind: proto.KindImage, ToolUseID: "tool"},
		second,
	}
	asked, answer, turn, ok := p.LastTurn(t.Context(), "machine", "session")
	if !ok || asked != question.Text || answer != first.Text+"\n\n"+second.Text || turn != textOnlyTurn {
		t.Fatalf("the images changed the text input or answer: asked=%q answer=%q turn=%q, want turn %q", asked, answer, turn, textOnlyTurn)
	}
}

func TestLastTurnKeepsFallbackBeforeUnansweredInput(t *testing.T) {
	question := proto.Item{Role: "user", Kind: proto.KindText, Text: "What changed?", ClientMsgID: "answered"}
	last := answerItem("last", "The update is ready.")
	p := &mirrorPort{items: []proto.Item{question, last}}
	_, _, fallbackTurn, _ := p.LastTurn(t.Context(), "machine", "session")
	for _, tc := range []struct {
		name                string
		queued              bool
		asked, answer, turn string
	}{
		{name: "queued", queued: true, asked: question.Text, answer: last.Text, turn: fallbackTurn},
		{name: "unqueued"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &mirrorPort{items: []proto.Item{
				question,
				answerItem("first", "The checks passed."),
				last,
				{Role: "user", Kind: proto.KindText, Text: "What comes next?", ClientMsgID: "unanswered", Queued: tc.queued},
			}}
			asked, answer, turn, ok := p.LastTurn(t.Context(), "machine", "session")
			if ok != tc.queued || asked != tc.asked || answer != tc.answer || turn != tc.turn {
				t.Fatalf("got asked=%q answer=%q turn=%q ok=%v, want asked=%q answer=%q turn=%q ok=%v",
					asked, answer, turn, ok, tc.asked, tc.answer, tc.turn, tc.queued)
			}
		})
	}
}

func TestMirrorCheckedKeepsAnswerAfterPassiveTail(t *testing.T) {
	const opening = "What changed?"
	const first = "The checks passed."
	const last = "The update is ready."
	const complete = first + "\n\n" + last
	p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
		{Role: "user", Kind: proto.KindText, Text: opening, ClientMsgID: "input"},
		answerItem("first", first), answerItem("last", last),
	}}
	_, _, originalTurn, _ := p.LastTurn(t.Context(), "machine", "session")
	channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	p.items = append(p.items,
		proto.Item{Role: "system", Kind: proto.KindNotice, Text: "The model stopped."},
		proto.Item{Role: "system", Kind: "turn_duration"},
		proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool"},
		proto.Item{Role: "system", Kind: proto.KindRecap, Text: "Summary while away."},
		proto.Item{Role: "system", Kind: proto.KindNotice, Text: "Context compacted."},
		proto.Item{Role: "system", Kind: "model_change"})
	asked, answer, turn, ok := p.LastTurn(t.Context(), "machine", "session")
	channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	if !ok || asked != opening || answer != complete || turn != originalTurn || len(p.deliveries) != 1 ||
		len(p.attempts) != 2 || p.attempts[0] != p.attempts[1] || !strings.HasSuffix(p.deliveries[0].text, complete) {
		t.Fatalf("passive rows changed the mirror: asked=%q answer=%q turn=%q attempts=%+v deliveries=%+v", asked, answer, turn, p.attempts, p.deliveries)
	}
}

func TestLastTurnRowClasses(t *testing.T) {
	const (
		opening     = "What changed?"
		nextPrompt  = "What comes next?"
		first       = "## Checks\n\nThe checks passed."
		last        = "## Update\n\nThe update is ready."
		final       = "The rollout finished."
		added       = "The review passed."
		placeholder = "No response requested."
		complete    = first + "\n\n" + last
		continued   = complete + "\n\n" + final
	)
	end := proto.Item{Role: "system", Kind: "turn_duration"}
	for _, tc := range []struct {
		name                     string
		row                      proto.Item
		beforeAsked, beforeReply string
		afterAsked, afterReply   string
	}{
		{"queued text", proto.Item{Role: "user", Kind: proto.KindText, Text: nextPrompt, Queued: true}, opening, final, opening, last},
		{"unqueued text", proto.Item{Role: "user", Kind: proto.KindText, Text: nextPrompt}, nextPrompt, final, "", ""},
		{"queued image", proto.Item{Role: "user", Kind: proto.KindImage, Queued: true}, opening, continued, opening, complete},
		{"unqueued image", proto.Item{Role: "user", Kind: proto.KindImage}, "", final, "", ""},
		{"wake notice", proto.Item{Role: "system", Kind: proto.KindNotice, Wake: true}, "", final, "", ""},
		{"wake result", proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool", Wake: true}, "", final, "", ""},
		{"turn end", end, opening, final, opening, complete},
		{"turn end field", proto.Item{Role: "system", TurnDuration: &proto.TurnDuration{}}, opening, final, opening, complete},
		{"notice", proto.Item{Role: "system", Kind: proto.KindNotice}, opening, final, opening, complete},
		{"tool use", proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool"}, opening, continued, "", ""},
		{"tool result", proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool"}, opening, continued, opening, complete},
		{"tool result image", proto.Item{Role: "user", Kind: proto.KindImage, ToolUseID: "tool"}, opening, continued, opening, complete},
		{"thinking", proto.Item{Role: "assistant", Kind: proto.KindThinking, Text: "Reviewing the checks."}, opening, continued, "", ""},
		{"folded reply", proto.Item{Role: "assistant", Kind: proto.KindThinking, Text: placeholder}, opening, continued, opening, placeholder},
		{"assistant text", answerItem("added", added), opening, complete + "\n\n" + added + "\n\n" + final, opening, added},
		{"blank assistant text", answerItem("blank", " \n"), opening, continued, opening, complete},
		{"away summary", proto.Item{Role: "system", Kind: proto.KindRecap}, opening, continued, opening, complete},
		{"visualization", proto.Item{Role: "assistant", Kind: proto.KindVisualization}, opening, continued, opening, complete},
		{"fold", proto.Item{Role: "assistant", Kind: proto.KindFold}, opening, continued, opening, complete},
		{"other metadata", proto.Item{Role: "system", Kind: "model_change"}, opening, continued, opening, complete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: opening, ClientMsgID: "opening"},
				answerItem("first", first), answerItem("last", last),
			}
			p := &mirrorPort{}
			check := func(position string, wantAsked, wantAnswer string) {
				t.Helper()
				asked, answer, _, ok := p.LastTurn(t.Context(), "machine", "session")
				if asked != wantAsked || answer != wantAnswer || ok != (wantAnswer != "") {
					t.Errorf("%s: got asked=%q answer=%q ok=%v, want asked=%q answer=%q", position, asked, answer, ok, wantAsked, wantAnswer)
				}
			}
			p.items = append(items, tc.row, answerItem("final", final))
			check("before a reply", tc.beforeAsked, tc.beforeReply)
			p.items = append(items, end, tc.row)
			check("after a closed reply", tc.afterAsked, tc.afterReply)
			if tc.afterReply == "" {
				p.items = append(p.items, proto.Item{Role: "user", Kind: proto.KindText, Text: nextPrompt, Queued: true})
				check("after a closed reply with a further queued input", "", "")
			}
		})
	}
}

func TestMirrorCheckedSkipsToolOnlyWake(t *testing.T) {
	p := &mirrorPort{channels: []string{"chat"}, items: []proto.Item{
		{ID: "input", Role: "user", Kind: proto.KindText, Text: "What changed?", ClientMsgID: "question"},
		answerItem("a1", "The checks passed."),
		answerItem("a2", "The update is ready."),
	}}
	channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	p.items = append(p.items,
		proto.Item{ID: "wake", Role: "system", Kind: proto.KindNotice, Wake: true},
		proto.Item{ID: "call", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool"},
		proto.Item{ID: "result", Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool"},
		proto.Item{ID: "ended", Role: "system", Kind: "turn_duration"},
	)
	asked, answer, turn, ok := p.LastTurn(t.Context(), "machine", "session")
	channelpace.MirrorChecked(t.Context(), p, "machine", "session", false)
	if ok || asked != "" || answer != "" || turn != "" || len(p.attempts) != 1 {
		t.Fatalf("wordless wake replayed the preceding answer: asked=%q answer=%q turn=%q attempts=%+v", asked, answer, turn, p.attempts)
	}
}

func TestChannelPushMarksAreIsolatedAndExpire(t *testing.T) {
	notified := channelpace.EnsureNotified(nil)
	now := time.Unix(100, 0)
	key := [3]string{"examplechat", "server", "s1"}
	channelpace.MarkPushed(notified, key, now)
	for _, other := range [][3]string{{"otherchat", "server", "s1"}, {"examplechat", "other", "s1"}, {"examplechat", "server", "s2"}} {
		if channelpace.PushedLately(notified, other, now) {
			t.Fatalf("another channel or conversation inherited the push: %v", other)
		}
	}
	if !channelpace.PushedLately(notified, key, now) {
		t.Fatal("the delivered push was not recorded")
	}
	now = now.Add(3 * time.Minute)
	if channelpace.PushedLately(notified, key, now) {
		t.Fatal("the delivered push outlived the three-minute window")
	}
	now = now.Add(time.Hour)
	channelpace.MarkPushed(notified, [3]string{"otherchat", "server", "s2"}, now)
	if len(notified) != 1 {
		t.Fatalf("old channel marks were not swept: %v", notified)
	}
}
