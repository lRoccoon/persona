//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Every push entry point with the lark module absent or switched off (#13404, open question 2): nil, and notify_user's
// copy report says skipped for the Feishu copy.
func TestFeishuPushesAreSkippedWithoutTheLarkModule(t *testing.T) {
	s := serviceWithLarkOff(t)
	ctx := context.Background()

	report := pushgrade.NewCopyReport(1)
	if err := s.feishuPushTold(ctx, "m1", "s1", "title", "body", "", report); err != nil {
		t.Fatalf("pushTold: %v", err)
	}
	copies := report.Answer()
	if len(copies) != 1 || copies[0].Channel != channel.Feishu || copies[0].State != pushgrade.CopySkipped {
		t.Fatalf("copies %+v, want one skipped Feishu copy", copies)
	}
	if err := (recordingHost{s: s}).FeishuPushKeyed(ctx, "m1", "s1", "title", "body", "key"); err != nil {
		t.Fatalf("recording push would retry: %v", err)
	}
	s.feishuPush("m1", "s1", "title", "body")
	remind := time.Now().Add(time.Minute)
	done := make(chan struct{})
	go func() {
		defer close(done)
		sendTestLarkReminder(s, "m1", "s1", "title", "body", Todo{ID: "todo_1", RemindAt: &remind})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the reminder keeps trying")
	}
	s.feishuAgentDone("m1", proto.Session{SessionID: "s2"}, "head", "text", "place", false)
	s.feishuMirror(ctx, "m1", "s1")
}

func TestFeishuPushWithTheModuleOnIsNotSkipped(t *testing.T) {
	needsLarkLayer(t)
	s := newTestService(t, newFakeHub())
	report := pushgrade.NewCopyReport(1)
	_ = s.feishuPushTold(t.Context(), "m1", "s1", "title", "body", "", report)
	for _, copy := range report.Answer() {
		if copy.State == pushgrade.CopySkipped {
			t.Fatalf("skipped with the module on: %+v", copy)
		}
	}
}

func TestExtensionPushSkipsItsTurnEndMirror(t *testing.T) {
	for _, main := range []bool{true, false} {
		name := "scheduled task"
		if main {
			name = "main chat"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := channelPushService(t, main)
				s.channelsPushed("server", "s1", "Status", "The notification")
				synctest.Wait()
				s.extensionMirror(context.Background(), "server", "s1")
				got := f.appParams(AppChannels, ChannelsSend)
				if len(got) != 2 {
					t.Fatalf("want one notification per channel and no mirror, got %v", got)
				}
				for _, p := range got {
					if p["text"] != "🔔 Status\n\nThe notification" || p["kind"] != channel.OutPush {
						t.Fatalf("unexpected notification: %v", p)
					}
				}
				if s.pushedLately(channel.Feishu, "server", "s1") {
					t.Fatal("an extension push marked the unconfigured Lark bot")
				}
			})
		})
	}
}

func TestExtensionPushMarksOnlyAfterAllPiecesSucceed(t *testing.T) {
	for _, failAt := range []int{0, 2} {
		name := "all pieces sent"
		if failAt != 0 {
			name = "second piece failed"
		}
		t.Run(name, func(t *testing.T) {
			s, f := channelPushService(t, true)
			f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
				return map[string]any{"channels": []channel.View{{ID: "examplechat", Name: "Example Chat", Source: channel.SourcePlugin,
					Kind: channel.KindIM, Installed: true, Enabled: true, State: channel.StateConnected,
					Capabilities: channel.Capabilities{Push: true, MaxText: 24}}}}, nil
			})
			attempts := 0
			f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) {
				attempts++
				if attempts == failAt {
					return nil, errors.New("channel unavailable")
				}
				return map[string]any{}, nil
			})
			s.channelPush("server", "s1", "Status", strings.Repeat("More details. ", 8))
			if attempts < 2 {
				t.Fatalf("the notification was not split into several pieces: %d sends", attempts)
			}
			if got := s.pushedLately("examplechat", "server", "s1"); got != (failAt == 0) {
				t.Fatalf("mark=%v after failure at piece %d; all pieces must succeed", got, failAt)
			}
		})
	}
}

func TestFailedExtensionPushKeepsItsMirrorAfterOtherChannelsSucceed(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	for _, main := range []bool{true, false} {
		name := "scheduled task"
		if main {
			name = "main chat"
		}
		t.Run(name, func(t *testing.T) {
			s, f := channelPushService(t, main)
			enableChannelPushFeishu(f)
			f.answerApp(AppChannels, ChannelsSend, func(raw json.RawMessage) (any, error) {
				var p struct{ Channel, Text string }
				_ = json.Unmarshal(raw, &p)
				if p.Channel == "otherchat" && strings.HasPrefix(p.Text, "🔔") {
					return nil, &rpc.Error{Code: CodeCannotSend, Message: "cannot send the notification"}
				}
				return map[string]any{}, nil
			})
			s.feishuPush("server", "s1", "Status", "The notification")
			s.channelPush("server", "s1", "Status", "The notification")
			if !s.pushedLately(channel.Feishu, "server", "s1") || !s.pushedLately("examplechat", "server", "s1") ||
				s.pushedLately("otherchat", "server", "s1") {
				t.Fatal("delivery marks must reflect each channel's own result")
			}
			s.extensionMirror(context.Background(), "server", "s1")
			got := f.appParams(AppChannels, ChannelsSend)
			if len(got) != 3 || got[2]["channel"] != "otherchat" || !strings.Contains(got[2]["text"].(string), "The full answer") {
				t.Fatalf("only the failed channel should receive the mirror: %v", got)
			}
		})
	}
}

func TestExtensionPushDoesNotSuppressFeishuMirrorOrRetry(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	synctest.Test(t, func(t *testing.T) {
		s, f := channelPushService(t, true)
		enableChannelPushFeishu(f)
		mirrors := 0
		f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
			var p struct{ UUID string }
			_ = json.Unmarshal(raw, &p)
			if strings.HasPrefix(p.UUID, "m") {
				mirrors++
				if mirrors != 2 {
					return nil, errLost
				}
			}
			return map[string]any{"message_id": "om_push"}, nil
		})
		ctx := context.Background()
		s.channelPush("server", "s1", "Status", "The notification")
		s.feishuMirror(ctx, "server", "s1")
		time.Sleep(2 * feishuMirrorRetry) // sleep-ok: advance only the synctest mirror's retry timer
		if got := f.appParams(AppFeishu, FeishuPost); len(got) != 2 || got[0]["uuid"] == "" || got[0]["uuid"] != got[1]["uuid"] {
			t.Fatalf("an extension push should leave the Lark mirror and its keyed retry due: %v", got)
		}
		s.feishuMirror(ctx, "server", "s1") // the first attempt fails again
		s.feishuPush("server", "s1", "Status", "The notification")
		s.feishuMirror(ctx, "server", "s1")
		time.Sleep(2 * feishuMirrorRetry) // sleep-ok: advance only the synctest mirror's retry timer
		if got := f.appParams(AppFeishu, FeishuPost); len(got) != 4 {
			t.Fatalf("a delivered Lark push should suppress its own mirror and retry: %v", got)
		}
	})
}

func TestExtensionSyncStillRunsWithPushesDisabled(t *testing.T) {
	s, f := channelPushService(t, true)
	s.channelPush("server", "s1", "Status", "The notification")
	s.chans.mu.Lock()
	s.channelPrefLocked("examplechat").Features[channel.FeaturePushes] = false
	s.chans.mu.Unlock()
	s.extensionMirror(context.Background(), "server", "s1")
	got := f.appParams(AppChannels, ChannelsSend)
	if len(got) != 3 || got[2]["channel"] != "examplechat" || !strings.Contains(got[2]["text"].(string), "The full answer") {
		t.Fatalf("sync must still work with pushes disabled: %v", got)
	}
}

func TestExtensionPushMarksOnlyAfterSuccessfulSend(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			s, f := channelPushService(t, true)
			entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			f.answerApp(AppChannels, ChannelsSend, func(raw json.RawMessage) (any, error) {
				var p struct{ Channel string }
				_ = json.Unmarshal(raw, &p)
				if p.Channel == "examplechat" {
					close(entered)
					<-release
					if fail {
						return nil, errors.New("channel unavailable")
					}
				}
				return map[string]any{}, nil
			})
			go func() {
				s.channelPush("server", "s1", "Status", "The notification")
				close(done)
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("the notification was not sent")
			}
			markedInFlight := s.pushedLately("examplechat", "server", "s1")
			close(release)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the notification send did not finish")
			}
			if markedInFlight || s.pushedLately("examplechat", "server", "s1") == fail {
				t.Fatalf("only a completed successful send may mark the channel; in-flight=%v, failure=%v", markedInFlight, fail)
			}
		})
	}
}
