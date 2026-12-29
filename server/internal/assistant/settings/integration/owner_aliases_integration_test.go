package integration_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// The names people call the owner decide what the Inbox takes as addressed to them. Whatever the assistant may do by
// itself, it asks first, alone or as a batch, and a contact handle is refused without asking.
func TestTheAssistantAsksBeforeItChangesTheOwnersNames(t *testing.T) {
	for _, policy := range []string{settings.OrchestrationGuided, settings.OrchestrationAutonomous} {
		for _, reversible := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, reversible settings by itself: %v", policy, reversible), func(t *testing.T) {
				ctx, store := t.Context(), newDurableBatchMemStore()
				if err := store.PutSetting(ctx, "assistant", map[string]any{"main": "main-sess", "machine_id": "server", "orchestration_policy": policy}); err != nil {
					t.Fatal(err)
				}
				hub := newBatchTestHub("en", reversible, assistant.Device{ID: "server", Name: "Dev Host", Online: true, Reachable: true})
				hub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "main-sess", Assistant: true}}
				s := newBatchService(t, hub, store)
				stored := func() []string {
					t.Helper()
					var saved struct {
						OwnerAliases []string `json:"owner_aliases"`
					}
					if _, err := store.Setting(ctx, "assistant", &saved); err != nil {
						t.Fatal(err)
					}
					return saved.OwnerAliases
				}
				set := func(names []string, batch bool) map[string]any {
					args := map[string]any{"action": "set", "key": settings.OwnerAliasesKey, "value": names}
					if batch {
						args = map[string]any{"action": "batch", "changes": []any{args}}
					}
					return args
				}
				var now []string
				for _, step := range []struct {
					to         []string
					yes, batch bool
				}{{[]string{"Alex"}, false, false}, {[]string{"Alex", "Lex"}, true, true}, {[]string{}, false, true}, {[]string{}, true, false}} {
					done := make(chan proto.ToolResult, 1)
					go func() { done <- callSettingsTool(ctx, s, "main-sess", set(step.to, step.batch)) }()
					card := awaitBatchCard(t, hub)
					if card.Kind != proto.IxPermission || card.ToolName != settings.ToolName || !slices.Equal(stored(), now) {
						t.Fatalf("to %q: the card %+v, stored %q before the answer", step.to, card, stored())
					}
					answerCard(t, ctx, s, card.ID, step.yes)
					res := <-done
					if step.yes {
						now = step.to
					}
					if res.IsError || !slices.Equal(stored(), now) || strings.Contains(toolResultText(res), "declined") == step.yes {
						t.Fatalf("to %q, allowed %v: %q, stored %q", step.to, step.yes, toolResultText(res), stored())
					}
				}
				for _, batch := range []bool{false, true} {
					if res := callSettingsTool(ctx, s, "main-sess", set([]string{"alex@example.com"}, batch)); !res.IsError || len(stored()) != 0 {
						t.Errorf("batch %v: an address was taken: %q, stored %q", batch, toolResultText(res), stored())
					}
				}
				select {
				case card := <-hub.cards:
					t.Errorf("asked the owner about an address: %+v", card)
				default:
				}
			})
		}
	}
}
