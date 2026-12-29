package panebind

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

func TestReportedConversationTakesOnlyKnownReporters(t *testing.T) {
	const conversation = "aaaaaaaa-1111-4222-8333-444444444444"
	row := func(change func(*host.Agent)) host.Agent {
		a := host.Agent{Agent: "agy", PaneID: "w1:p1",
			AgentSession: &host.AgentSession{Source: "herdr:antigravity_cli", Agent: "agy", Kind: "id", Value: conversation}}
		change(&a)
		return a
	}
	good := row(func(*host.Agent) {})
	presence := row(func(a *host.Agent) { a.AgentSession.Source = PresenceSource })
	if ReportedConversation(good) != conversation || ReportedConversation(presence) != conversation {
		t.Fatal("a known reporter was not taken")
	}
	claude := row(func(a *host.Agent) { a.Agent = "claude" })
	for name, a := range map[string]host.Agent{
		"another source":      row(func(a *host.Agent) { a.AgentSession.Source = "custom:persona" }),
		"another agent":       claude,
		"another agent's own": row(func(a *host.Agent) { a.AgentSession.Agent = "claude" }),
		"another kind":        row(func(a *host.Agent) { a.AgentSession.Kind = "path" }),
		"upper case":          row(func(a *host.Agent) { a.AgentSession.Value = "AAAAAAAA-1111-4222-8333-444444444444" }),
		"no session":          row(func(a *host.Agent) { a.AgentSession = nil }),
	} {
		if got := ReportedConversation(a); got != "" {
			t.Errorf("%s: taken as %q", name, got)
		}
	}
	unnamed := host.Agent{Agent: "agy", PaneID: "w1:p2"}
	if got, want := PaneRows([]host.Agent{good, claude, unnamed}), []panes.AgyRow{panes.NewAgyRow("w1:p1", conversation), panes.NewAgyRow("w1:p2", "")}; !slices.Equal(got, want) {
		t.Errorf("rows %v, want %v", got, want)
	}
}
