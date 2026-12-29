package node

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// opencode (docs/integrations/opencode.md). An opencode in a herdr pane is a herdr session, as a pi there is (pi.go): the pane, its
// space and tab, the terminal and the keys are herdr's, and so are the state and the session id (herdr's opencode
// plugin reports both from the TUI). Its conversation and its control (send, interrupt, cards, live text) come from
// the Persona plugin in the opencode server process, a runtime (runtimes.go) that lists the session by the same id;
// the node joins the two rows into one. Without the plugin the row is terminal-only and says what is missing.
//
// Every other agent herdr reports that Persona has no reader for (otherAgent) is listed the same way, with nothing
// but its terminal.

const opencodeAgent = "opencode"

// opencodeTitle lives in nodekit so pure opencode row helpers stay out of the root node package.
var opencodeTitle = nodekit.OpencodeTitle

// opencodeSession is the session the opencode in pane a runs: what herdr's plugin reported (the opencode session id),
// else what the plugin in the server said (the pane in its list, when it knew it).
func (n *Node) opencodeSession(a host.Agent) string {
	if id := a.SessionID(); id != "" && runtimeIDRe.MatchString(id) {
		return id
	}
	if id := n.runtimes.sessionInPane(a.PaneID, n.ownPane); id != "" {
		return id
	}
	return n.panes.View().Session(a.PaneID)
}

// mergeOpencodeRow completes a herdr opencode row with what the plugin lists for the same session.
// Without a plugin the row says what is missing.
func (n *Node) mergeOpencodeRow(s *proto.Session) {
	r, _, ok := n.runtimes.rowOf(s.SessionID)
	if !ok {
		s.ReadOnlyReason = opencodeNoPlugin
		return
	}
	nodekit.MergeOpencodeRow(s, r, recentBackgroundEnded)
}

const opencodeNoPlugin = "这个 opencode 没有装 Persona 的插件：手机上只能看终端。把插件装进 opencode（见 docs/integrations/opencode.md）并重启 opencode 服务，就能看对话、发消息"

// otherAgent: an agent herdr reports that no branch of setAgents reads (gemini, amp…): listed with its terminal only.
// A work agent (pi through its extension, cursor and agy through the pane herdr drives) is read elsewhere, so not here.
func otherAgent(a host.Agent) bool {
	switch a.Agent {
	case "", "claude", "codex", traexAgent, piAgent, ompAgent, opencodeAgent, cursorAgent, agyAgent:
		return false
	}
	return host.ParsePane(a.PaneID).Kind != host.Botmux
}

// otherSession is the id of the terminal-only row of the pane a runs: the agent and its pane, which is what the row
// is (the agent's own session id is not one Persona can use).
func otherSession(a host.Agent) string { return light.OtherSessionID(a.Agent, a.PaneID) }

// terminalOnly: the agent of session id has no reader here (a pi or opencode without its extension, or another agent);
// ok false for sessions that have one.
func (n *Node) terminalOnly(id string) (reader terminalReader, ok bool) {
	a, found := n.agent(id)
	if !found {
		return terminalReader{}, false
	}
	switch {
	case light.IsPiFamily(a.Agent):
		return terminalReader{kind: a.Agent, notice: light.NoExtensionNotice(a.Agent), code: light.NoExtensionCode(a.Agent)}, true
	case a.Agent == opencodeAgent:
		return terminalReader{kind: opencodeAgent, notice: opencodeNoPlugin, code: "opencode_no_extension"}, true
	case otherAgent(a):
		return terminalReader{kind: a.Agent, notice: light.OtherNoReader(a.Agent), code: "terminal_only"}, true
	}
	return terminalReader{}, false
}

// terminalReader is what a terminal-only pane answers with: the agent, the notice and the code a refused send carries.
type terminalReader struct{ kind, notice, code string }

// terminalOnlyCalls answers the calls only a reader of the agent's conversation could, for a pane that has none: an
// empty conversation saying so, no sending (typing into a TUI blind is not safe), Esc for interrupt. Terminal calls
// are herdr's as usual (handled false).
func (n *Node) terminalOnlyCalls(ctx context.Context, method, id string, r terminalReader) (any, error, bool) {
	switch method {
	case "session.items":
		return map[string]any{"items": []proto.Item{{ID: r.kind + "#0", Seq: 1, Role: "system", Kind: "notice", Text: r.notice,
			TS: time.Now().UTC()}}, "has_more": false, "history": r.kind + "-pane:" + id, "to_seq": 1}, nil, true
	case "session.item", "session.image", "session.visualization":
		return nil, fmt.Errorf("no item"), true
	case "session.watch", "session.unwatch":
		return okResult(nil), nil, true
	case "session.send":
		return nil, refusal(r.code, r.notice+"。这次没有发送。", nil), true
	case "session.interrupt":
		a, _ := n.agent(id)
		err := n.sendKeys(ctx, a.PaneID, "escape")
		return okResult(err), err, true
	case "session.modes", "session.queue.edit", "session.queue.send_now":
		return nil, refusal("unsupported", r.kind+" 没有这个操作", nil), true
	}
	return nil, nil, false
}
