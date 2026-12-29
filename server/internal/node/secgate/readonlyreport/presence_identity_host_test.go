package readonlyreport

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDiscoveryDropsFoldingAndKeepsAllowlist(t *testing.T) {
	h := &reportHost{
		reg: New(),
		tools: []proto.Tool{
			{Name: "todo_repositories_get", DeferLoading: true},
			{Name: "report_to_supervisor", DeferLoading: true},
			{Name: "task_plan", DeferLoading: true},
		},
	}
	h.presence = readyPresence(map[string]string{testPane: testSess1}, map[string]host.Agent{testSess1: codexAgent(testPane, testSess1)})
	token, err := h.reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	h.reg.Bind(token, testPane, testSess1, false)
	reply, ok := HandleRPC(context.Background(), NewRPCRequest("mcp.tools", "", token, nil, nil, false, ""), h).(assistantwire.MCPLocalToolsReply)
	if !ok || reply.Folding || reply.SOTASurface || len(reply.Tools) != 2 || reply.Tools[0].DeferLoading || reply.Tools[1].DeferLoading {
		t.Fatalf("discovery reply = %+v", reply)
	}
}

func TestPresenceNormalizesIdentityAndWaitingRows(t *testing.T) {
	const public = "c0de-10000000000000000000000000000001"
	const native = "50000000-0000-4000-8000-000000000001"
	pane := "w1:p2"
	panes := map[string]string{pane: public}
	agent := host.Agent{Agent: "codex", PaneID: pane, AgentSession: &host.AgentSession{Kind: "id", Value: native}}
	resolve := func(id string, a host.Agent) string {
		if id == public && a.SessionID() == native {
			return public
		}
		return a.SessionID()
	}
	p := resolvedBy(BuildPresence(panes, nil, map[string]host.Agent{public: agent}, nil, true), resolve)
	if !SessionLive(public, pane, p) {
		t.Fatal("normalized non-default Codex home identity was treated as another session")
	}
	other := codexAgent(pane, otherUUID)
	if SessionLive(public, pane, resolvedBy(BuildPresence(panes, nil, map[string]host.Agent{otherUUID: other}, nil, true), resolve)) {
		t.Fatal("true session switch kept the old grant live")
	}
	waiting := BuildPresence(map[string]string{pane: waitIDVal}, nil,
		map[string]host.Agent{waitIDVal: {Agent: "codex", PaneID: pane}}, nil, true)
	if SessionLive(waitIDVal, pane, waiting) {
		t.Fatal("placeholder without waiting row kept liveness")
	}
	withWait := BuildPresenceWithWaiting(func(string) string { return waitIDVal }, map[string]host.Agent{waitIDVal: {Agent: "codex", PaneID: pane}}, nil, func(string) string { return waitIDVal }, true)
	if !SessionLive(waitIDVal, pane, withWait) || SessionLive(testSess1, pane, withWait) {
		t.Fatal("waiting placeholder liveness mismatch")
	}
}

func TestPerHostReadinessKeepsUnobservedHostGrant(t *testing.T) {
	const herdrPane, orcaPane = "w1:p2", "orca:t1:l1"
	reg := New()
	tokA, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	tokB, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	reg.Bind(tokA, herdrPane, testSess1, false)
	reg.Bind(tokB, orcaPane, testSess2, false)
	partial := BuildPresence(map[string]string{herdrPane: testSess1, orcaPane: testSess2},
		nil, map[string]host.Agent{testSess1: codexAgent(herdrPane, testSess1)}, nil, true).
		WithHostReadiness(func(pane string) bool { return host.ParsePane(pane).Kind == host.Herdr })
	if _, status := reg.Check(tokA, partial); status != StatusLive {
		t.Fatalf("observed host grant status = %s", status)
	}
	if _, status := reg.Check(tokB, partial); status != StatusPending || !reg.Has(tokB) {
		t.Fatalf("unobserved host grant status = %s has=%v", status, reg.Has(tokB))
	}
	reg.Prune(partial, nil)
	if !reg.Has(tokB) {
		t.Fatal("Prune revoked a grant while its terminal host was unobserved")
	}
	recovered := BuildPresence(map[string]string{herdrPane: testSess1, orcaPane: testSess2},
		nil, map[string]host.Agent{testSess1: codexAgent(herdrPane, testSess1), testSess2: codexAgent(orcaPane, testSess2)}, nil, true).
		WithHostReadiness(func(string) bool { return true })
	if _, status := reg.Check(tokB, recovered); status != StatusLive {
		t.Fatalf("recovered host grant status = %s", status)
	}
	dead := BuildPresence(map[string]string{herdrPane: testSess1, orcaPane: testSess2},
		nil, map[string]host.Agent{testSess1: codexAgent(herdrPane, testSess1)}, nil, true).
		WithHostReadiness(func(string) bool { return true })
	if _, status := reg.Check(tokB, dead); status != StatusDead || reg.Has(tokB) {
		t.Fatalf("observed dead host grant status = %s has=%v", status, reg.Has(tokB))
	}
}

func TestCodexPanePublicIDNonDefaultHomeAndNormalize(t *testing.T) {
	legacy, other := filepath.Join(t.TempDir(), ".codex"), filepath.Join(t.TempDir(), "other-codex")
	const raw = "50000000-0000-4000-8000-000000000055"
	pub := CodexPanePublicID(testPane, raw, false, legacy, "/base", func(string) string { return legacy }, nil,
		func(home, raw string) string { return codexhome.SourceID(home, raw, legacy) },
		func(string) []string { return []string{legacy, other} }, func(home, _ string) bool { return home == other })
	if pub == raw || !strings.HasPrefix(pub, "c0de-") {
		t.Fatalf("non-default public ID = %q", pub)
	}
	if same := CodexPanePublicID(testPane, raw, false, legacy, "/base", func(string) string { return legacy }, nil,
		func(home, raw string) string { return codexhome.SourceID(home, raw, legacy) }, nil, nil); same != raw {
		t.Fatalf("legacy raw ID = %q", same)
	}
	normalize := func(pane, thread string, publicFor func(string, string) string) string {
		return NormalizeCodexThread(pane, thread, publicFor)
	}
	if got := normalize(testPane, raw, func(_, r string) string { return pub }); got != pub {
		t.Fatalf("normalized first thread = %q", got)
	}
	if got := normalize(testPane, waitIDVal, func(_, r string) string { return pub }); got != "" {
		t.Fatalf("placeholder accepted as thread = %q", got)
	}
	if got := ResolveCodexSession(pub, codexAgent(testPane, raw), func(p, r string) bool { return p == pub && r == raw }, nil); got != pub {
		t.Fatalf("resolved known non-default session = %q", got)
	}
	if got := ResolveCodexSession(pub, codexAgent(testPane, otherUUID), func(string, string) bool { return false }, func(string, string) string { return otherUUID }); got != otherUUID {
		t.Fatalf("session switch resolved to old session = %q", got)
	}
}

type hostStub struct {
	host.Host
	kind string
}

func (h hostStub) Kind() string { return h.kind }

func TestNodeReadinessPerHostPartialSnapshot(t *testing.T) {
	const herdrPane, orcaPane = "w1:p2", "orca:t1:l1"
	bound := func(pane string) string { return map[string]string{herdrPane: testSess1, orcaPane: testSess2}[pane] }
	agents := map[string]host.Agent{testSess1: codexAgent(herdrPane, testSess1), testSess2: codexAgent(orcaPane, testSess2)}
	registry := host.NewRegistry(hostStub{kind: host.Herdr}, hostStub{kind: host.Orca})
	partial := BuildPresenceWithWaiting(bound, agents, nil, nil, false).
		WithNodeReadiness(false, nil, 1, 0, 0, true, answeredBy(host.Herdr), registry)
	if !partial.ReadyFor(herdrPane) || partial.ReadyFor(orcaPane) {
		t.Fatalf("partial snapshot readiness herdr=%v orca=%v", partial.ReadyFor(herdrPane), partial.ReadyFor(orcaPane))
	}
	recovered := BuildPresenceWithWaiting(bound, agents, nil, nil, false).
		WithNodeReadiness(false, nil, 1, 0, 0, true, answeredBy(host.Herdr, host.Orca), registry)
	if !recovered.ReadyFor(orcaPane) {
		t.Fatal("recovered host not ready")
	}
	removed := BuildPresenceWithWaiting(bound, agents, nil, nil, false).
		WithNodeReadiness(false, nil, 1, 0, 0, true, answeredBy(host.Herdr), host.NewRegistry(hostStub{kind: host.Herdr}))
	if !removed.ReadyFor(orcaPane) {
		t.Fatal("removed host should be judged rather than left pending")
	}
}

// resolvedBy is p with every Codex row resolved by resolve.
func resolvedBy(p Presence, resolve func(id string, a host.Agent) string) Presence {
	p.codexIdentity = func(id string, a host.Agent) (string, bool) { return resolve(id, a), true }
	return p
}

func answeredBy(kinds ...string) func(kind string) bool {
	return func(kind string) bool { return slices.Contains(kinds, kind) }
}
