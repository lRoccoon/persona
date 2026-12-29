package node

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Startup-question classification, choice policy and the shell-settle polling loop moved to
// node/agentexec/termhost (shellsettle.go). This file keeps the Node timing overrides, the kept-tab registry,
// and the RPC refusal formatting (#2570, #10365).

const (
	shellSettleWait   = termhost.ShellSettleWait
	shellQuietFor     = termhost.ShellQuietFor
	shellQuestionWait = termhost.ShellQuestionWait
	shellSettlePoll   = termhost.ShellSettlePoll
	keptQuestionWait  = termhost.KeptQuestionWait
	keptStartWait     = termhost.KeptStartWait
)

// shellWaits is how long this node's starts wait for a new tab's shell: at most, its screen unchanged, a question.
func (n *Node) shellWaits() (settle, quiet, ask time.Duration) {
	settle, quiet, ask = shellSettleWait, shellQuietFor, shellQuestionWait
	if n.shellSettle > 0 {
		settle = n.shellSettle
	}
	if n.shellQuiet > 0 {
		quiet = n.shellQuiet
	}
	if n.shellAsk > 0 {
		ask = n.shellAsk
	}
	return settle, quiet, ask
}

func lastLine(screen string) string { return nodekit.LastLine(screen) }

type settleShellDeps struct{ n *Node }

var _ termhost.SettleShellDeps = settleShellDeps{}

func (d settleShellDeps) ReadPane(ctx context.Context, pane, source string, lines int) (string, error) {
	return d.n.readPane(ctx, pane, source, lines)
}
func (settleShellDeps) IsNoScreen(err error) bool { return orcahost.NoScreen(err) }
func (d settleShellDeps) ShellBackOrUnknown(ctx context.Context, pane string) bool {
	return d.n.shellBackOrUnknown(ctx, pane)
}

// settleShell waits until the shell of the tab a start made, pane, is at rest before the start types into it.
func (n *Node) settleShell(ctx context.Context, pane string) error {
	if n.shellSettled || herdrCoreProgramIn(ctx) != nil {
		return nil
	}
	settle, quiet, ask := n.shellWaits()
	if c := keptClaimOf(ctx); c != nil && c.pane == pane && !answeredOf(ctx) && !c.k.typed && ask > keptQuestionWait {
		ask = keptQuestionWait
	}
	q, full, waiting, err := termhost.SettleShell(ctx, settleShellDeps{n: n}, pane, settle, quiet, ask, shellSettlePoll)
	if err != nil {
		return err
	}
	if waiting {
		return shellWaiting(q, full, ask)
	}
	return nil
}

// shellWaiting is the refusal of a start whose new tab's shell stayed on question for wait: nothing was typed.
func shellWaiting(question, screen string, wait time.Duration) error {
	data := map[string]any{"line": question, "screen": lastLines(screen, 12)}
	for k, v := range termhost.QuestionChoices(question).Args() {
		data[k] = v
	}
	return refusal(proto.CodeShellWaiting, "the new tab's shell is waiting for an answer: "+question+
		" (on screen for "+wait.String()+"; nothing was typed, and the tab is kept open)\n"+lastLines(screen, 12), data)
}

// keptStart is the tab of a failed start left open (keepStartTab).
type keptStart struct {
	id      string // the session id the start would have had ("" for an agent whose id it learns later)
	launch  host.Launcher
	created *host.Created
	ws      string
	until   time.Time
	taken   bool // a start holds it (claimKeptTab): only that start settles or releases it
	// typed: something was typed into it since its start failed: an answer to its question (start.answer) or the
	// assistant's keys (start.keys). Its question then stays the last line written until the shell prints more, so the
	// start that claims it next waits that out as in a new tab (answeredOf) rather than end at once (keptQuestionWait).
	typed bool
}

// keepStartTab keeps the tab of a start that failed waiting on its shell or on the agent's screen, created, open for
// keptStartWait instead of closing it, and returns until when: someone may answer the question or look at what
// stopped. Then it is closed (closeNewTab), unless an agent was bound to its pane meanwhile.
func (n *Node) keepStartTab(launch host.Launcher, created *host.Created, ws, id string) time.Time {
	pane := created.Pane.String()
	until := time.Now().Add(keptStartWait)
	n.mu.Lock()
	if n.keptStarts == nil {
		n.keptStarts = map[string]keptStart{}
	}
	n.keptStarts[pane] = keptStart{id: id, launch: launch, created: created, ws: ws, until: until}
	n.mu.Unlock()
	time.AfterFunc(keptStartWait, func() { n.expireKeptStart(pane, until) })
	return until
}

// expireKeptStart closes the kept tab on pane kept until until, once that has passed, when no agent is bound to it.
func (n *Node) expireKeptStart(pane string, until time.Time) {
	n.mu.Lock()
	v := n.panes.View()
	k, ok := n.keptStarts[pane]
	if !ok || k.taken || !k.until.Equal(until) { // a start holding it sets its timer again if it lets it go
		n.mu.Unlock()
		return
	}
	delete(n.keptStarts, pane)
	bound := v.Session(pane) != ""
	for _, a := range v.Agents() { // an agent that came up there after all (a stalled claude that went on)
		bound = bound || a.PaneID == pane
	}
	n.mu.Unlock()
	if bound {
		return
	}
	n.closeNewTab(context.Background(), k.launch, k.created, k.ws)
}

// withKeptTab is err, a start's refusal, saying where its tab is kept and until when (pane, kept_until), for whoever
// looks at or answers it. Any other error is returned as it is.
func withKeptTab(err error, pane string, until time.Time) error {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return err
	}
	data := map[string]any{}
	if len(re.Data) > 0 {
		_ = json.Unmarshal(re.Data, &data)
	}
	data["pane"] = pane
	data["kept_until"] = until.UTC().Format(time.RFC3339)
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: re.Code, Message: re.Message, Data: b}
}
