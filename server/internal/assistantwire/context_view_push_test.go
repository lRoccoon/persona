package assistantwire

import (
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

func reminderIn(locale string) (string, string) { return "asks", "private card in " + locale }

func TestContextViewInputPushFallsBackOnlyOnOlderHubs(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	card := proto.Interaction{ID: "ix_question", Kind: proto.IxQuestion, Private: true,
		CreatedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Minute),
		ContextView: wire.ContextViewJSON(`{"fallback":"The region has one canary host."}`)}
	n := Notification{ID: "notice", Kind: NotifyInput, DeviceID: "computer", SessionID: "chat", Level: LevelP0,
		GateClass: PushGateDecision, Interaction: &card, LinkCovered: true}
	legacy, send := n.ForQuestionPreviewHub(Hello{Locale: "en"}, now, func(id string) (proto.Interaction, bool) { return card, id == card.ID }, reminderIn)
	if !send || legacy.Kind != NotifyReply || legacy.Interaction != nil || legacy.LinkCovered ||
		legacy.DeviceID != n.DeviceID || legacy.SessionID != n.SessionID || legacy.ID != n.ID || legacy.Level != n.Level ||
		legacy.GateClass != n.GateClass || legacy.RelatedKey != "ix:"+card.ID || legacy.Title != "asks" || legacy.Body != "private card in en" {
		t.Fatalf("legacy notice = %+v", legacy)
	}
	if modern, send := n.ForQuestionPreviewHub(Hello{ContextViewPush: true}, now, nil, reminderIn); !send || modern != n {
		t.Fatalf("capable hub must receive the original input notice: %+v", modern)
	}
	card.ContextView = nil
	if ordinary, send := n.ForQuestionPreviewHub(Hello{}, now, nil, reminderIn); !send || ordinary != n {
		t.Fatalf("ordinary question must keep its input notice: %+v", ordinary)
	}
}

func TestLegacyContextViewReminderRequiresLiveOccurrence(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	card := proto.Interaction{ID: "ix_question", CreatedAt: now.Add(-time.Hour), ContextView: wire.ContextViewJSON(`{"fallback":"One region"}`)}
	n := Notification{Kind: NotifyInput, Interaction: &card}
	expired, replaced := card, card
	expired.ExpiresAt = now
	replaced.CreatedAt = now.Add(-time.Minute)
	for _, tc := range []struct {
		name    string
		current proto.Interaction
		found   bool
	}{
		{"resolved", proto.Interaction{}, false},
		{"expired", expired, true},
		{"replaced", replaced, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, send := n.ForQuestionPreviewHub(Hello{}, now, func(string) (proto.Interaction, bool) { return tc.current, tc.found }, reminderIn); send {
				t.Fatal("the old hub would receive a reminder for an inactive question")
			}
		})
	}
}
