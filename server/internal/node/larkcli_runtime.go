package node

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// larkCLIRuntimeSession records a prepared argv shim, not a credential sandbox.
func (n *Node) larkCLIRuntimeSession(session string) bool {
	gp := n.gateProxyIfInit()
	if gp == nil || session == "" {
		return false
	}
	gp.mu.Lock()
	defer gp.mu.Unlock()
	for _, key := range gp.keys {
		if key.command == "lark-cli" && key.session == session {
			return true
		}
	}
	return false
}

func larkCLIOnlyCommand(cfg proto.AssistantLark, v larkVerdict, command string) bool {
	if !larkCLIRe.MatchString(command) || len(v.unread) > 0 {
		return false
	}
	for _, c := range v.calls {
		if !c.CLI {
			return false
		}
	}
	for _, g := range cfg.Gates {
		if strings.Contains(command, g.Command) {
			return false
		}
	}
	return true
}

// serveLarkCLIApproval uses the lease's session and latched space/remote context.
// Cwd can make restrictions stricter, never clear them. Execution stays in the shim.
func (n *Node) serveLarkCLIApproval(w http.ResponseWriter, r *http.Request, key gateKey, rest string) {
	if r.Method != http.MethodPost || rest != "" || key.session == "" {
		http.Error(w, "invalid CLI approval request", http.StatusBadRequest)
		return
	}
	var in nodeproto.CLIInvocation
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if decoder.Decode(&in) != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid CLI arguments", http.StatusBadRequest)
		return
	}
	cfg := n.assistantLark(r.Context())
	reply := nodeproto.CLIApproval{}
	defer func() { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(reply) }()
	if n.assistantLarkInvalid() || cfg.CLI == nil || len(in.Args) == 0 {
		return
	}
	c, reason, known := parseLarkCLIArgs(in.Args, n.larkCLIRisk(cfg), key.remote || n.isRemoteRuntimeSession(key.session), true)
	if reason != "" {
		reply.Reason = reason
		return
	}
	if reason := larkInvalidClientIDReason(c); reason != "" {
		reply.Reason = reason
		return
	}
	command := "lark-cli " + shellJoinCLI(in.Args)
	origin, _ := n.assistantOriginCwd(key.session)
	if origin == originInbox && (!known || inboxLarkOutbound(cfg, larkVerdict{calls: []larkCall{c}}, command)) {
		reply.Reason = inboxLarkRefusal
		return
	}
	decision := "confirm"
	if known {
		decision = larkDecision(cfg, c)
	}
	if decision == "deny" {
		reply.Reason = i18n.T(i18n.From(r.Context()), "node-larkgate.runtime_denied")
		return
	}
	confirmWrites := key.space || key.remote || n.isRemoteRuntimeSession(key.session) || identity.InSpace(in.Cwd)
	mode, _ := n.modesOf(key.session)
	bypass := !confirmWrites && mode == proto.ModeBypass && n.isAssistantSession(key.session) && n.guestOf(key.session) == nil
	if confirmWrites && (!known || !larkCallRead(cfg.Gates, c)) {
		decision = "confirm"
	}
	if bypass && known && decision != "allow" && larkCallCanBypass(cfg.Gates, c) {
		decision = "allow"
	}
	if decision != "allow" {
		lang := i18n.From(r.Context())
		v := larkVerdict{calls: []larkCall{c}, unknown: !known}
		ix := proto.Interaction{SessionID: key.session, Cwd: in.Cwd, ExecutionCwd: in.Cwd, Kind: proto.IxPermission, ToolName: callTitle(cfg.Gates, c), CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC()}
		ix.ToolInput, _ = json.Marshal(map[string]any{"command": command})
		ix.GatedCommand = summarizeGatedCommand(cfg.Gates, v, command)
		ix.Summary = larkSummaryWithContext(cfg.Gates, []larkCall{c}, n.larkCardContexts(r.Context(), cfg, []larkCall{c}), lang)
		ix.WriteOperation = larkKnownWrite(c)
		ix.OutwardWrite = !known || larkCallOutwardWrite(cfg.Gates, c)
		describeLarkDownloadApproval(&ix, cfg.Gates, v, command, false, lang)
		if known && !confirmWrites && !bypass && !c.isCLIResourceDownload() {
			ix.AlwaysKeys = []string{"lark:" + larkPattern(c)}
		}
		out, err := n.confirmLark(r.Context(), key.session, ix, nil, confirmWrites, ix.ToolName)
		if err != nil || out.decision != "allow" {
			reply.Reason = out.reason
			return
		}
	}
	reply.Bin = n.larkCLIBin(cfg.CLI)
	reply.Prefix = larkCLIProfile(cfg.CLI)
	reply.Allow = reply.Bin != "" && r.Context().Err() == nil
}

// shellJoinCLI is display only; execution carries the original argv array.
func shellJoinCLI(args []string) string {
	words := make([]string, len(args))
	for i, arg := range args {
		words[i] = shellQuote(arg)
	}
	return strings.Join(words, " ")
}
