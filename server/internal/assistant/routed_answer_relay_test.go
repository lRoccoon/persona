package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type routedFeedBody struct {
	Text      string `json:"text"`
	From      string `json:"from"`
	Relay     string `json:"relay"`
	Answer    string `json:"answer"`
	Delivery  string `json:"delivery"`
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
}

func latestRoutedForTodo(t *testing.T, s *Service, conversation, todoID string) (routedFeedBody, map[string]any) {
	t.Helper()
	items, _, err := s.feed(context.Background(), conversation, time.Time{})
	if err != nil {
		t.Fatalf("feed: %v", err)
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Kind != feedRouted || it.Ref != todoID {
			continue
		}
		var b routedFeedBody
		if err := json.Unmarshal(it.Body, &b); err != nil {
			t.Fatalf("unmarshal routed body %s: %v", it.Body, err)
		}
		var raw map[string]any
		if err := json.Unmarshal(it.Body, &raw); err != nil {
			t.Fatalf("unmarshal routed map %s: %v", it.Body, err)
		}
		return b, raw
	}
	t.Fatalf("no routed feed item found for todo %s", todoID)
	return routedFeedBody{}, nil
}

func TestRelayedDecisionOptionWritesStructuredAnswer(t *testing.T) {
	s, f, todo, _, _ := conclusionService(t, false)
	ctx := context.Background()
	waitsForReview(t, s, f, todo.ID, "两种走法")
	reviewTask(t, s, todo.ID, rolloutDecision())

	if rec := answerAsk(s, todo.ID, map[string]string{"option": "直接全量"}); rec.Code != http.StatusOK {
		t.Fatalf("choose non-recommended option: %d %s", rec.Code, rec.Body.String())
	}

	b, _ := latestRoutedForTodo(t, s, todo.Origin, todo.ID)
	if b.Relay != routedRelay || b.From != "" {
		t.Fatalf("expected relay=%q from=%q, got %+v", routedRelay, "", b)
	}
	if b.Answer != "直接全量" {
		t.Fatalf("expected concise answer %q, got %q (text=%q)", "直接全量", b.Answer, b.Text)
	}
	if !strings.Contains(b.Text, "直接全量") || !strings.Contains(b.Text, "整体回滚") {
		t.Fatalf("expected full relayed prompt text to retain option and leads_to, got %q", b.Text)
	}

	// decisionBackground must continue ignoring relayed answers even with the new structured answer field.
	if from, _ := s.decisionBackground(ctx, todoNow(s, todo.ID)); !from.ByAssistant || from.Message != "" {
		t.Fatalf("relayed answer with structured field was mistaken for owner's own message: %+v", from)
	}
}

func TestRelayedRecommendationWritesStructuredAnswer(t *testing.T) {
	for _, tc := range []struct {
		name      string
		byDefault bool
	}{
		{name: "manual recommendation", byDefault: false},
		{name: "deadline default", byDefault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, _, _ := conclusionService(t, false)
			ctx := context.Background()
			waitsForReview(t, s, f, todo.ID, "两种走法")
			reviewTask(t, s, todo.ID, rolloutDecision())

			if tc.byDefault {
				ask := *askOf(s, todo.ID)
				ask.ByDefault = true
				if res, err := s.takeRecommendation(ctx, todo.ID, ask); err != nil || !res.taken {
					t.Fatalf("takeRecommendation(default): %+v, %v", res, err)
				}
			} else {
				if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != http.StatusOK {
					t.Fatalf("take recommendation: %d %s", rec.Code, rec.Body.String())
				}
			}

			b, _ := latestRoutedForTodo(t, s, todo.Origin, todo.ID)
			if b.Relay != routedRelay || b.From != "" {
				t.Fatalf("expected relay=%q from=%q, got %+v", routedRelay, "", b)
			}
			if b.Answer != "先灰度 10%" {
				t.Fatalf("expected concise answer %q, got %q (text=%q)", "先灰度 10%", b.Answer, b.Text)
			}
			if !strings.Contains(b.Text, "先灰度 10%") || b.Text == b.Answer {
				t.Fatalf("expected full relayed prompt text, got %q", b.Text)
			}
		})
	}
}

func TestRelayedAcceptReplyWritesStructuredAnswer(t *testing.T) {
	needsLarkLayer(t)

	t.Run("acceptance feedback collapses newlines", func(t *testing.T) {
		s, _, todo := acceptedForUserCheck(t)
		a := askOf(s, todo.ID)
		reply := "  Fix spacing on narrow screens\n  Also verify dark theme  "
		if !s.acceptReply(context.Background(), "om_feedback_1", reply, false, a.MessageID) {
			t.Fatal("expected acceptReply to handle user-check feedback")
		}
		b, _ := latestRoutedForTodo(t, s, todo.Origin, todo.ID)
		if b.Relay != routedRelay || b.From != "" {
			t.Fatalf("expected relay=%q from=%q, got %+v", routedRelay, "", b)
		}
		want := "Fix spacing on narrow screens Also verify dark theme"
		if b.Answer != want {
			t.Fatalf("expected answer %q, got %q (text=%q)", want, b.Answer, b.Text)
		}
		if !strings.Contains(b.Text, "Fix spacing on narrow screens") || b.Text == b.Answer {
			t.Fatalf("expected wrapped agent prompt in text, got %q", b.Text)
		}
	})

	t.Run("decision card text reply clips long answers", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "两种走法")
		reviewTask(t, s, todo.ID, rolloutDecision())
		a := askOf(s, todo.ID)
		longReply := strings.Repeat("甲乙丙丁", 40) // 160 runes > answeredLineMax (120)
		if !s.acceptReply(context.Background(), "om_dec_reply", longReply, false, a.MessageID) {
			t.Fatal("expected acceptReply to handle decision text reply")
		}
		b, _ := latestRoutedForTodo(t, s, todo.Origin, todo.ID)
		if b.Relay != routedRelay || b.From != "" {
			t.Fatalf("expected relay=%q from=%q, got %+v", routedRelay, "", b)
		}
		if want := clip(oneLine(longReply), answeredLineMax); b.Answer != want {
			t.Fatalf("expected clipped answer %q (%d runes), got %q (%d runes)", want, utf8.RuneCountInString(want), b.Answer, utf8.RuneCountInString(b.Answer))
		}
		if !strings.Contains(b.Text, longReply) {
			t.Fatalf("expected full reply in relayed prompt text, got %q", b.Text)
		}
	})

	t.Run("conclusion feedback writes concise answer", func(t *testing.T) {
		s, f, todo, _, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "总结完成")
		reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "outcome": "done", "reason": "Finished cleanly"})
		a := askOf(s, todo.ID)
		if !s.acceptReply(context.Background(), "om_conc_reply", "Please add a migration note", false, a.MessageID) {
			t.Fatal("expected acceptReply to handle conclusion feedback")
		}
		b, _ := latestRoutedForTodo(t, s, todo.Origin, todo.ID)
		if b.Relay != routedRelay || b.From != "" {
			t.Fatalf("expected relay=%q from=%q, got %+v", routedRelay, "", b)
		}
		if b.Answer != "Please add a migration note" {
			t.Fatalf("expected answer %q, got %q", "Please add a migration note", b.Answer)
		}
	})
}

func TestDirectRouteToTaskOmitsRelayAndAnswer(t *testing.T) {
	s, f := newQuietServiceOn(t, nil)
	secretary(f)
	ctx := context.Background()
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": "sec00001", "text": "Audit the logs",
		"task": map[string]any{"title": "Log audit"},
	}); err != nil {
		t.Fatal(err)
	}
	todo := onlyTodo(s)
	if _, err := s.routeToTask(ctx, "conv1", todo.ID, "Focus on timeout errors"); err != nil {
		t.Fatalf("routeToTask: %v", err)
	}
	b, raw := latestRoutedForTodo(t, s, "conv1", todo.ID)
	if b.Text != "Focus on timeout errors" || b.From != "" || b.Relay != "" || b.Answer != "" {
		t.Fatalf("unexpected direct routed body: %+v", b)
	}
	if _, hasRelay := raw["relay"]; hasRelay {
		t.Fatalf("direct routed message should omit relay key: %v", raw)
	}
	if _, hasAnswer := raw["answer"]; hasAnswer {
		t.Fatalf("direct routed message should omit answer key: %v", raw)
	}
}
