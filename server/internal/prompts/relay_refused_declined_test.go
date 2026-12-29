package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The notice that tells a conversation the owner declined the message it sent an Agent, which that Agent's Claude Code
// held for approval (#25941): in each language, saying the user chose not to deliver it, never that the Agent refused.
func TestRelayRefusedOwnerDeclinedGoldens(t *testing.T) {
	for _, tc := range []struct{ name, lang string }{{"zh-Hans", ""}, {"en", "English"}, {"ja", "日本語"}} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderRelayRefused(RelayRefused{Language: tc.lang, Tool: "agent_send", ID: "0d000000-0000-4000-8000-00000000000a",
				Title: "Order service refactor", Code: "owner_declined", Excerpt: "Pause the database migration you are running now"})
			path := filepath.Join("testdata", "relay_refused.owner_declined."+tc.name+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil || got != string(want) {
				t.Fatalf("%s: got\n%s\nwant (%v)\n%s", path, got, err, want)
			}
			if strings.Contains(got, "refused it") || strings.Contains(got, "拒收") || strings.Contains(got, "拒否") {
				t.Fatalf("the Agent is said to have refused it: %s", got)
			}
		})
	}
}

// The notice that tells a conversation that the Antigravity conversation it wrote to refused the message because it
// was made under a sign-in its computer no longer uses (#36759): in each language, saying why every later message is
// refused too and that the work goes on in a new conversation.
func TestRelayRefusedChannelRequiredGoldens(t *testing.T) {
	for _, tc := range []struct{ name, lang, words string }{{"zh-Hans", "", "新对话"}, {"en", "English", "new conversation"}, {"ja", "日本語", "新しい会話"}} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderRelayRefused(RelayRefused{Language: tc.lang, Tool: "conversation_send", ID: "0d000000-0000-4000-8000-00000000000b",
				Title: "Release follow-up", Code: "channel_required", Excerpt: "Wake up and report where the release stands"})
			path := filepath.Join("testdata", "relay_refused.channel_required."+tc.name+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil || got != string(want) {
				t.Fatalf("%s: got\n%s\nwant (%v)\n%s", path, got, err, want)
			}
			if !strings.Contains(got, "Antigravity") || !strings.Contains(got, tc.words) {
				t.Fatalf("the notice does not say why or what to do: %s", got)
			}
		})
	}
}

// The notice that tells a conversation why the card it raised did not reach the one it was handed to (#44214): in each
// language, with the reason, and that the card is neither lost nor answered.
func TestRelayRefusedCardGoldens(t *testing.T) {
	for _, tc := range []struct{ name, lang, words string }{{"zh-Hans", "", "拒收"}, {"en", "English", "refused it"}, {"ja", "日本語", "拒否"}} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderRelayRefused(RelayRefused{Language: tc.lang, Tool: "Bash", ID: "0d000000-0000-4000-8000-00000000000d",
				Title: "Release follow-up", Code: "unsupported", Excerpt: "Bash: make release", Card: true})
			path := filepath.Join("testdata", "relay_refused.card."+tc.name+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil || got != string(want) {
				t.Fatalf("%s: got\n%s\nwant (%v)\n%s", path, got, err, want)
			}
			if !strings.Contains(got, tc.words) {
				t.Fatalf("the notice does not say why: %s", got)
			}
		})
	}
}

// The notice that tells a conversation its message waits at a conversation that cannot run now (#42355): what is wrong,
// that it goes in by itself, and that sending it again is not needed.
func TestRelayHeldGoldens(t *testing.T) {
	for code, passes := range map[string]bool{"launcher_missing": false, "node_outdated": false, "spending_cap_exceeded": false,
		"machine_offline": false, "agy_mcp_unavailable": true, "cursor_acp_unavailable": true} {
		t.Run(code, func(t *testing.T) {
			got := RenderRelayRefused(RelayRefused{Tool: "conversation_send", ID: "0d000000-0000-4000-8000-00000000000c",
				Title: "Release follow-up", Code: code, Excerpt: "Report where the release stands", Held: true, Passing: passes})
			path := filepath.Join("testdata", "relay_held."+code+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil || got != string(want) {
				t.Fatalf("%s: got\n%s\nwant (%v)\n%s", path, got, err, want)
			}
		})
	}
}

// A message that its conversation could not take for a day (undelivered_24h) is not said to be refused, in any language.
func TestRelayExpiredIsNotCalledRefused(t *testing.T) {
	for lang, words := range map[string]string{"": "24 小时", "English": "24 hours", "日本語": "24 時間"} {
		got := RenderRelayRefused(RelayRefused{Language: lang, Tool: "conversation_send", ID: "0d", Title: "Release follow-up", Code: "undelivered_24h"})
		if !strings.Contains(got, words) || !strings.Contains(got, "(undelivered_24h)") && !strings.Contains(got, "（undelivered_24h）") || strings.Contains(got, "refused it") || strings.Contains(got, "拒收") || strings.Contains(got, "拒否") {
			t.Errorf("%s: %s", lang, got)
		}
	}
}
