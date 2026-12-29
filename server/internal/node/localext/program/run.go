package program

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// specSum identifies two starts of the same program and configuration. Renewal is not another start.
func specSum(s proto.PluginNodeStart) string {
	s.LeaseSeconds = 0
	b, _ := json.Marshal(s)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// revisionCurrent enforces the optional release fence on plugin.node.call. Empty requested fields keep old
// hubs working; a mismatch fails explicitly rather than letting an old program answer new behavior.
func revisionCurrent(version string, revision int64, p proto.PluginNodeCall) error {
	if p.ProgramMatches(version, revision) {
		return nil
	}
	return &rpc.Error{
		Code:    proto.CodeExtensionUpdateRequired,
		Message: "extension update required: the extension program on this computer is not the release the Hub requested; wait for its update to finish and try again",
	}
}

// start renews the same running start, replaces another version/settings, and rolls back a failed new version.
func (h *Host) start(ctx context.Context, s proto.PluginNodeStart) (proto.PluginNodeState, error) {
	h.lifecycle.Lock()
	defer h.lifecycle.Unlock()
	state := proto.PluginNodeState{ID: s.ID, Version: s.Version, Revision: s.Revision}
	id := s.ID.String()
	if err := h.checkIdentity(id, s.StorageKey(), s.Revision); err != nil {
		return state, err
	}
	if err := localext.CheckPluginProgram(proto.PluginNodeProgram{ID: s.ID, Version: s.Version}); err != nil {
		return state, err
	}
	if Reserved(id) && !CanHandoff(id) { // never a package: it is this process (builtin.go); a hand-off id may be replaced by an installed package (#16271)
		return state, fmt.Errorf("plugin %s is built into personad", s.ID)
	}
	if s.Keep != extension.KeepLease && s.Keep != extension.KeepAlways {
		return state, fmt.Errorf("plugin %s: keep %q", s.ID, s.Keep)
	}
	dir := h.versionDir(s.StorageKey(), s.Version)
	if _, err := os.Stat(filepath.Join(dir, ".persona-digest")); err != nil {
		state.State = StateMissing
		return state, nil
	}
	sum := specSum(s)
	now := leaseClock(h.now)
	var before *proto.PluginNodeStart
	h.mu.Lock()
	cur := h.running[id]
	// A late start is not a renewal: an expired current run is stopped and started fresh below.
	h.expireLocked(cur, now)
	if cur != nil && cur.sum == sum && !cur.expired {
		h.renewLease(cur, s.LeaseSeconds, now)
		st, why := cur.proc.Status()
		h.mu.Unlock()
		state.State, state.Error = st, why
		return state, nil
	}
	// Copy the old start under the run-table lock: renew mutates the run's LeaseSeconds without taking lifecycle.
	if cur != nil && cur.spec.Version != s.Version {
		prev := cur.spec
		before = &prev
	}
	h.mu.Unlock()
	if cur != nil {
		h.stop(id)
	}
	run, err := h.run(s, sum)
	if err != nil {
		state.State, state.Error = host.StateError, err.Error()
		return state, nil
	}
	wctx, cancel := context.WithTimeout(ctx, host.ReadyWithin)
	err = run.proc.Wait(wctx)
	cancel()
	st, why := run.proc.Status()
	state.State, state.Error = st, why
	if err != nil && before != nil {
		// The new version did not come up: back to the one that ran (its package is still here).
		h.stop(id)
		if _, rerr := h.run(*before, specSum(*before)); rerr == nil {
			h.logf("plugin %s: %s did not come up (%v); running %s again", s.ID, s.Version, err, before.Version)
			return state, fmt.Errorf("%s 没有起来，退回了 %s：%v", s.Version, before.Version, err)
		}
	}
	return state, nil
}

// run starts s's program (nothing of the id is running).
func (h *Host) run(s proto.PluginNodeStart, sum string) (*run, error) {
	dir := h.versionDir(s.StorageKey(), s.Version)
	rel := filepath.FromSlash(s.Command)
	if s.Command == "" || filepath.IsAbs(rel) || strings.HasPrefix(filepath.Clean(rel), "..") {
		return nil, fmt.Errorf("plugin %s: command %q", s.ID, s.Command)
	}
	if err := h.own(s.StorageKey()); err != nil {
		return nil, err
	}
	data := h.dataDir(s.StorageKey())
	if err := os.MkdirAll(data, 0o700); err != nil {
		return nil, err
	}
	var params extension.InitializeParams
	if len(s.Init) > 0 {
		if err := json.Unmarshal(s.Init, &params); err != nil {
			return nil, fmt.Errorf("plugin %s: initialize: %w", s.ID, err)
		}
	}
	id := s.ID.String()
	params.Extension.ID, params.Extension.Version = id, s.Version
	params.Extension.Dir, params.Extension.DataDir = dir, data
	spec := host.Spec{ID: id, Name: s.Name, Command: filepath.Join(dir, rel), Args: s.Args, Dir: dir, CleanEnv: true,
		RPC: s.RPC, HTTP: s.HTTP, Startup: true, Logf: h.logf,
		Env: []string{"PERSONA_PLUGIN_ID=" + id, "PERSONA_PLUGIN_DIR=" + dir, "PERSONA_PLUGIN_DATA=" + data,
			"PERSONA_EXTENSION_ID=" + id, "PERSONA_EXTENSION_DIR=" + dir, "PERSONA_EXTENSION_DATA=" + data}}
	if spec.Name == "" {
		spec.Name = id
	}
	for k, v := range s.Env {
		if compat.ReservedEnv(k) {
			continue // the hub checked the manifest; this only keeps a node from being told otherwise
		}
		spec.Env = append(spec.Env, k+"="+v)
	}
	// macOS privacy attribution for the same Full Disk Access program; empty off darwin/unknown. The process-level
	// probe is taken once here, never at registration. Snapshot the connection-bound implementation under the
	// run-table lock: Acquire replaces it while a connection is attached, and the probe must not run under that lock.
	h.mu.Lock()
	builtins := h.builtins
	h.mu.Unlock()
	via, privacyProgram := builtins.Privacy()
	spec.Env = append(spec.Env, privacyEnv(runtime.GOOS, via, privacyProgram)...)
	if s.HTTP {
		spec.Socket = filepath.Join(h.dir, s.StorageKey(), "run.sock")
		spec.Env = append(spec.Env, "PERSONA_PLUGIN_SOCKET="+spec.Socket, "PERSONA_EXTENSION_SOCKET="+spec.Socket)
	}
	spec.Init = func(context.Context) (extension.InitializeParams, error) { return params, nil }
	r := &run{spec: s, sum: sum, leaseUntil: leaseDeadline(s.LeaseSeconds, leaseClock(h.now))}
	spec.Handle = h.programCalls(r)
	spec.OnEvent = func(event string, params json.RawMessage) {
		h.sendRun(r, "plugin.node.event", proto.PluginNodeEvent{ID: s.ID, Revision: s.Revision, Event: event, Params: proto.PluginNodeEventParams(params)})
	}
	spec.OnUp = func() {
		h.sendRun(r, "plugin.node.state", proto.PluginNodeState{ID: s.ID, Version: s.Version, Revision: s.Revision, State: host.StateRunning})
	}
	r.proc = host.Start(context.Background(), spec) // the process's, not this call's
	h.mu.Lock()
	h.running[id] = r
	h.mu.Unlock()
	return r, nil
}

func (h *Host) sendRun(r *run, event string, params any) {
	h.mu.Lock()
	active := h.running[r.spec.ID.String()] == r && !r.expired
	notify := h.notify
	h.mu.Unlock()
	if active && notify != nil {
		notify(event, params)
	}
}

// programCalls relays closed-set NodeSafe methods to the hub and rejects the rest as unknown.
func (h *Host) programCalls(r *run) func(context.Context, string, json.RawMessage) (any, error) {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if !proto.PluginNodeRelayAllowed(method, r.spec.CallbackMethods) {
			return nil, &rpc.Error{Code: extension.CodeUnknownMethod, Message: "unknown method " + method + " (not one a program on a computer may call)"}
		}
		req, ok := proto.NewPluginNodeHubCall(r.spec.ID, r.spec.Revision, method, params, host.InvocationRun(ctx))
		if !ok {
			return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: method + ": missing host process run"}
		}
		return h.hubCall(ctx, r, req)
	}
}

func (h *Host) hubCall(ctx context.Context, r *run, p proto.PluginNodeHubCall) (any, error) {
	_, active := h.leaseCurrent(r.spec.ID.String(), r)
	h.mu.Lock()
	call := h.hubCaller
	h.mu.Unlock()
	if !active {
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: p.Method + ": the program is not the one running here"}
	}
	if call == nil {
		return nil, &rpc.Error{Code: extension.CodeUnsupported, Message: p.Method + ": not connected to the hub"}
	}
	var out json.RawMessage
	if err := call(ctx, proto.MethodPluginNodeHubCall, p, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (h *Host) stop(id string) {
	h.mu.Lock()
	r := h.running[id]
	delete(h.running, id)
	if r != nil {
		r.expired = true // a call that already holds the pointer must not pass a later expiry check
	}
	h.mu.Unlock()
	if r != nil {
		r.stopProgram()
	}
}

func (h *Host) renew(p proto.PluginNodeRenew) {
	now := leaseClock(h.now)
	h.mu.Lock()
	var due []*run
	for _, id := range p.IDs {
		r := h.running[id.String()]
		if r == nil {
			continue
		}
		// A late renewal cannot revive the run; only a fresh start does.
		if h.expireLocked(r, now) {
			due = append(due, r)
			continue
		}
		if r.expired {
			continue
		}
		h.renewLease(r, p.LeaseSeconds, now)
	}
	h.mu.Unlock()
	h.reapExpired(due)
}

func (h *Host) status() proto.PluginNodeStates {
	h.expireLeases() // the same deadline as calls and renewal, before reporting a process as running
	h.mu.Lock()
	defer h.mu.Unlock()
	out := proto.PluginNodeStates{Programs: []proto.PluginNodeState{}}
	for id, r := range h.running {
		st := proto.PluginNodeState{ID: proto.PluginNodeExtensionID(id), Version: r.spec.Version, Revision: r.spec.Revision}
		if r.expired {
			st.State = StateLeaseExpired
		} else {
			st.State, st.Error = r.proc.Status()
		}
		out.Programs = append(out.Programs, st)
	}
	slices.SortFunc(out.Programs, func(a, b proto.PluginNodeState) int { return strings.Compare(a.ID.String(), b.ID.String()) })
	return out
}

// callHandoff calls an installed package taking over a built-in id; ok=false means no live package, so the caller falls back.
func (h *Host) CallHandoff(ctx context.Context, p proto.PluginNodeCall) (json.RawMessage, bool, error) {
	id := p.ID.String()
	// Snapshot and expire under the same lock as the sweeper, before the next 30-second tick (#22643).
	r, live := h.leaseCurrent(id, nil)
	if !live {
		return nil, false, nil
	}
	if err := revisionCurrent(r.spec.Version, r.spec.Revision, p); err != nil {
		return nil, true, err
	}
	var out json.RawMessage
	var callParams any
	if len(p.Params) > 0 {
		callParams = json.RawMessage(p.Params)
	}
	if err := r.proc.Call(ctx, p.Method, callParams, &out); err != nil {
		return nil, true, err
	}
	return out, true, nil
}

func (h *Host) call(ctx context.Context, p proto.PluginNodeCall) (json.RawMessage, error) {
	id := p.ID.String()
	if CanHandoff(id) { // an installed package may take over this built-in id while it runs (#16271)
		if out, ok, err := h.CallHandoff(ctx, p); ok {
			return out, err
		}
	}
	if Reserved(id) { // cua, ego, imessage, iphone: in this process, always there (builtin.go)
		h.mu.Lock()
		builtins := h.builtins
		h.mu.Unlock()
		return builtins.Call(ctx, id, p.Method, json.RawMessage(p.Params))
	}
	r, live := h.leaseCurrent(id, nil)
	if !live {
		return nil, &rpc.Error{Code: CodeNotRunning, Message: "plugin " + id + " is not running on this computer"}
	}
	if err := revisionCurrent(r.spec.Version, r.spec.Revision, p); err != nil {
		return nil, err
	}
	var out json.RawMessage
	var params any
	if len(p.Params) > 0 {
		params = p.Params
	}
	if err := r.proc.Call(ctx, p.Method, params, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// dial connects a stream id to the plugin's HTTP socket for the hub's relay.
func (h *Host) dial(ctx context.Context, streamID, plugin string, streams Streams) error {
	r, live := h.leaseCurrent(plugin, nil)
	if !live || !r.spec.HTTP {
		return &rpc.Error{Code: CodeNotRunning, Message: "plugin " + plugin + " serves no HTTP on this computer"}
	}
	if streams == nil {
		return errors.New("plugin.node.dial: no streams on this connection")
	}
	return dialHTTP(ctx, streams, r.proc.Spec().Socket, streamID, plugin)
}

// dialHTTP connects a relayed HTTP stream to a live plugin's Unix socket.
func dialHTTP(ctx context.Context, streams Streams, socket, streamID, plugin string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return &rpc.Error{Code: CodeNotRunning, Message: "plugin " + plugin + " is not answering on this computer"}
	}
	if err := streams.Open(streamID); err != nil {
		_ = c.Close()
		return err
	}
	streams.Start(streamID, c)
	return nil
}

// Handle answers one plugin.node.* method for the node connection; streams belong to this connection only.
func (h *Host) Handle(ctx context.Context, method string, raw json.RawMessage, streams Streams) (any, error) {
	switch method {
	case "plugin.node.identity":
		var p proto.PluginNodeIdentityRequest
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := h.applyIdentities(p.Slots); err != nil {
			return nil, err
		}
		h.lifecycle.Lock()
		reply := proto.PluginNodeIdentityReply{Supported: true, Revision: h.identityRevision()}
		for _, slot := range h.identities {
			reply.Slots = append(reply.Slots, slot)
		}
		h.lifecycle.Unlock()
		return reply, nil
	case "plugin.node.have":
		var p proto.PluginNodeProgram
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return proto.PluginNodeHave{Have: h.has(p)}, nil
	case "plugin.node.put.begin":
		var p proto.PluginNodePutBegin
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		id, err := h.begin(p)
		return map[string]string{"upload_id": id}, err
	case "plugin.node.put.chunk":
		var p proto.PluginNodePutChunk
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, h.chunk(p)
	case "plugin.node.put.commit":
		var p struct {
			UploadID string `json:"upload_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, h.commit(p.UploadID)
	case "plugin.node.start":
		var p proto.PluginNodeStart
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.start(ctx, p)
	case "plugin.node.stop":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		h.stop(p.ID)
		return map[string]bool{"ok": true}, nil
	case "plugin.node.sync":
		var p proto.PluginNodeSync
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.syncRequest(p)
	case "plugin.node.renew":
		var p proto.PluginNodeRenew
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		h.renew(p)
		return map[string]bool{"ok": true}, nil
	case "plugin.node.status":
		return h.status(), nil
	case "plugin.node.dial":
		var p struct {
			ID     string `json:"id"` // the stream (internal/streams), the hub's
			Plugin string `json:"plugin"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.ID == "" {
			return nil, errors.New("plugin.node.dial: need id and plugin")
		}
		return map[string]any{}, h.dial(ctx, p.ID, p.Plugin, streams)
	case "plugin.node.call":
		var p proto.PluginNodeCall
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.call(ctx, p)
	}
	return nil, fmt.Errorf("unknown method %s", method)
}
