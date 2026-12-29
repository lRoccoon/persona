package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/node/localext/pluginlease"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (ph *pluginHost) renewLease(r *pluginRun, seconds int, now time.Time) {
	r.spec.LeaseSeconds = seconds
	r.leaseUntil = nodekit.PluginLeaseDeadline(seconds, now)
}
func (ph *pluginHost) expireLocked(r *pluginRun, now time.Time) bool {
	return r != nil && nodekit.PluginLeaseExpire(&r.expired, r.spec.Keep == extension.KeepAlways, r.leaseUntil, now)
}

// stopProgram stops the child process once; replacement starts wait through stop.
func (r *pluginRun) stopProgram() {
	r.stopOnce.Do(func() {
		if r.proc != nil {
			r.proc.Stop()
		}
	})
}

// reapExpired starts first-owner process shutdown off the caller's goroutine; the notice is bound to r and
// serialized with replacement by the lifecycle lock.
func (ph *pluginHost) reapExpired(due []*pluginRun) {
	for _, r := range due {
		if ph.logf != nil {
			ph.logf("plugin %s: the hub did not renew its lease; stopped until it is back", r.spec.ID)
		}
		go func(r *pluginRun) {
			r.stopProgram()
			pluginlease.Notice(&ph.lifecycle, func() (func(string, any), bool) {
				ph.mu.Lock()
				defer ph.mu.Unlock()
				return ph.notify, pluginlease.Current(ph.running[r.spec.ID.String()], r, r.expired)
			}, "plugin.node.state", proto.PluginNodeState{ID: r.spec.ID, Version: r.spec.Version, Revision: r.spec.Revision, State: pluginLeaseExpired})
		}(r)
	}
}

// leaseCurrent snapshots id under ph.mu and reaps a newly expired run after unlocking; r, when supplied, must still be registered.
func (ph *pluginHost) leaseCurrent(id string, r *pluginRun) (*pluginRun, bool) {
	now := nodekit.PluginNow(ph.now)
	ph.mu.Lock()
	if r == nil {
		r = ph.running[id]
	}
	var due []*pluginRun
	if ph.expireLocked(r, now) {
		due = append(due, r)
	}
	live := r != nil && !r.expired && ph.running[id] == r
	ph.mu.Unlock()
	ph.reapExpired(due)
	return r, live
}

// start renews the same running start, replaces another version/settings, and rolls back a failed new version.
func (ph *pluginHost) start(ctx context.Context, s proto.PluginNodeStart) (proto.PluginNodeState, error) {
	ph.lifecycle.Lock()
	defer ph.lifecycle.Unlock()
	state := proto.PluginNodeState{ID: s.ID, Version: s.Version, Revision: s.Revision}
	id := s.ID.String()
	if err := ph.checkIdentity(id, s.StorageKey(), s.Revision); err != nil {
		return state, err
	}
	if err := checkProgram(proto.PluginNodeProgram{ID: s.ID, Version: s.Version}); err != nil {
		return state, err
	}
	if slices.Contains(builtinProgramIDs, id) && !builtinHandoffs[id] { // never a package: it is this process (builtin.go); a hand-off id may be replaced by an installed package (#16271)
		return state, fmt.Errorf("plugin %s is built into personad", s.ID)
	}
	if s.Keep != extension.KeepLease && s.Keep != extension.KeepAlways {
		return state, fmt.Errorf("plugin %s: keep %q", s.ID, s.Keep)
	}
	dir := ph.versionDir(s.StorageKey(), s.Version)
	if _, err := os.Stat(filepath.Join(dir, ".persona-digest")); err != nil {
		state.State = pluginStateMissing
		return state, nil
	}
	sum := nodekit.PluginSpecSum(s)
	now := nodekit.PluginNow(ph.now)
	ph.mu.Lock()
	cur := ph.running[id]
	// A late start is not a renewal: an expired current run is stopped and started fresh below.
	ph.expireLocked(cur, now)
	if cur != nil && cur.sum == sum && !cur.expired {
		ph.renewLease(cur, s.LeaseSeconds, now)
		st, why := cur.proc.Status()
		ph.mu.Unlock()
		state.State, state.Error = st, why
		return state, nil
	}
	ph.mu.Unlock()
	var before *proto.PluginNodeStart
	if cur != nil {
		if cur.spec.Version != s.Version {
			prev := cur.spec
			before = &prev
		}
		ph.stop(id)
	}
	run, err := ph.run(s, sum)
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
		ph.stop(id)
		if _, rerr := ph.run(*before, nodekit.PluginSpecSum(*before)); rerr == nil {
			ph.logf("plugin %s: %s did not come up (%v); running %s again", s.ID, s.Version, err, before.Version)
			return state, fmt.Errorf("%s 没有起来，退回了 %s：%v", s.Version, before.Version, err)
		}
	}
	return state, nil
}

// run starts s's program (nothing of the id is running).
func (ph *pluginHost) run(s proto.PluginNodeStart, sum string) (*pluginRun, error) {
	dir := ph.versionDir(s.StorageKey(), s.Version)
	rel := filepath.FromSlash(s.Command)
	if s.Command == "" || filepath.IsAbs(rel) || strings.HasPrefix(filepath.Clean(rel), "..") {
		return nil, fmt.Errorf("plugin %s: command %q", s.ID, s.Command)
	}
	if err := ph.own(s.StorageKey()); err != nil {
		return nil, err
	}
	data := ph.dataDir(s.StorageKey())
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
		RPC: s.RPC, HTTP: s.HTTP, Startup: true, Logf: ph.logf,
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
	// macOS privacy attribution for the same Full Disk Access program; empty off darwin/unknown.
	privacy := nodePrivacyValues()
	spec.Env = append(spec.Env, nodePrivacyEnv(runtime.GOOS, privacy.via, privacy.program)...)
	if s.HTTP {
		spec.Socket = filepath.Join(ph.dir, s.StorageKey(), "run.sock")
		spec.Env = append(spec.Env, "PERSONA_PLUGIN_SOCKET="+spec.Socket, "PERSONA_EXTENSION_SOCKET="+spec.Socket)
	}
	spec.Init = func(context.Context) (extension.InitializeParams, error) { return params, nil }
	r := &pluginRun{spec: s, sum: sum, leaseUntil: nodekit.PluginLeaseDeadline(s.LeaseSeconds, nodekit.PluginNow(ph.now))}
	spec.Handle = ph.programCalls(r)
	spec.OnEvent = func(event string, params json.RawMessage) {
		ph.sendRun(r, "plugin.node.event", proto.PluginNodeEvent{ID: s.ID, Revision: s.Revision, Event: event, Params: proto.PluginNodeEventParams(params)})
	}
	spec.OnUp = func() {
		ph.sendRun(r, "plugin.node.state", proto.PluginNodeState{ID: s.ID, Version: s.Version, Revision: s.Revision, State: host.StateRunning})
	}
	r.proc = host.Start(context.Background(), spec) // the process's, not this call's
	ph.mu.Lock()
	ph.running[id] = r
	ph.mu.Unlock()
	return r, nil
}

func (ph *pluginHost) sendRun(r *pluginRun, event string, params any) {
	ph.mu.Lock()
	active := ph.running[r.spec.ID.String()] == r && !r.expired
	notify := ph.notify
	ph.mu.Unlock()
	if active && notify != nil {
		notify(event, params)
	}
}

// programCalls relays closed-set NodeSafe methods to the hub and rejects the rest as unknown.
func (ph *pluginHost) programCalls(r *pluginRun) func(context.Context, string, json.RawMessage) (any, error) {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if !proto.PluginNodeRelayAllowed(method, r.spec.CallbackMethods) {
			return nil, &rpc.Error{Code: extension.CodeUnknownMethod, Message: "unknown method " + method + " (not one a program on a computer may call)"}
		}
		req, ok := proto.NewPluginNodeHubCall(r.spec.ID, r.spec.Revision, method, params, host.InvocationRun(ctx))
		if !ok {
			return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: method + ": missing host process run"}
		}
		return ph.hubCall(ctx, r, req)
	}
}

func (ph *pluginHost) hubCall(ctx context.Context, r *pluginRun, p proto.PluginNodeHubCall) (any, error) {
	_, active := ph.leaseCurrent(r.spec.ID.String(), r)
	ph.mu.Lock()
	call := ph.hubCaller
	ph.mu.Unlock()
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

func (ph *pluginHost) stop(id string) {
	ph.mu.Lock()
	r := ph.running[id]
	delete(ph.running, id)
	if r != nil {
		r.expired = true // a call that already holds the pointer must not pass a later expiry check
	}
	ph.mu.Unlock()
	if r != nil {
		r.stopProgram()
	}
}

func (ph *pluginHost) renew(p proto.PluginNodeRenew) {
	now := nodekit.PluginNow(ph.now)
	ph.mu.Lock()
	var due []*pluginRun
	for _, id := range p.IDs {
		r := ph.running[id.String()]
		if r == nil {
			continue
		}
		// A late renewal cannot revive the run; only a fresh start does.
		if ph.expireLocked(r, now) {
			due = append(due, r)
			continue
		}
		if r.expired {
			continue
		}
		ph.renewLease(r, p.LeaseSeconds, now)
	}
	ph.mu.Unlock()
	ph.reapExpired(due)
}

func (ph *pluginHost) status() proto.PluginNodeStates {
	ph.expireLeases() // the same deadline as calls and renewal, before reporting a process as running
	ph.mu.Lock()
	defer ph.mu.Unlock()
	out := proto.PluginNodeStates{Programs: []proto.PluginNodeState{}}
	for id, r := range ph.running {
		st := proto.PluginNodeState{ID: proto.PluginNodeExtensionID(id), Version: r.spec.Version, Revision: r.spec.Revision}
		if r.expired {
			st.State = pluginLeaseExpired
		} else {
			st.State, st.Error = r.proc.Status()
		}
		out.Programs = append(out.Programs, st)
	}
	slices.SortFunc(out.Programs, func(a, b proto.PluginNodeState) int { return strings.Compare(a.ID.String(), b.ID.String()) })
	return out
}

// callHandoff calls an installed package taking over a built-in id; ok=false means no live package, so the caller falls back.
func (ph *pluginHost) callHandoff(ctx context.Context, p proto.PluginNodeCall) (json.RawMessage, bool, error) {
	id := p.ID.String()
	// Snapshot and expire under the same lock as the sweeper, before the next 30-second tick (#22643).
	r, live := ph.leaseCurrent(id, nil)
	if !live {
		return nil, false, nil
	}
	if err := nodekit.PluginRevisionCurrent(r.spec.Version, r.spec.Revision, p); err != nil {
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

func (ph *pluginHost) call(ctx context.Context, p proto.PluginNodeCall) (json.RawMessage, error) {
	id := p.ID.String()
	if builtinHandoffs[id] { // an installed package may take over this built-in id while it runs (#16271)
		if out, ok, err := ph.callHandoff(ctx, p); ok {
			return out, err
		}
	}
	if slices.Contains(builtinProgramIDs, id) { // cua, ego, imessage, iphone: in this process, always there (builtin.go)
		ph.mu.Lock()
		lcu := ph.lcu
		ph.mu.Unlock()
		return callBuiltin(ctx, id, p.Method, json.RawMessage(p.Params), lcu)
	}
	r, live := ph.leaseCurrent(id, nil)
	if !live {
		return nil, &rpc.Error{Code: pluginNotRunning, Message: "plugin " + id + " is not running on this computer"}
	}
	if err := nodekit.PluginRevisionCurrent(r.spec.Version, r.spec.Revision, p); err != nil {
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

// watchLeases stops lease-kept programs when their lease runs out; "always" ones go on. A returning hub starts them again.
func (ph *pluginHost) watchLeases() {
	nodekit.WatchPluginLeases(ph.expireLeases)
}

func (ph *pluginHost) expireLeases() {
	now := nodekit.PluginNow(ph.now)
	ph.mu.Lock()
	var due []*pluginRun
	for _, r := range ph.running {
		if ph.expireLocked(r, now) {
			due = append(due, r)
		}
	}
	ph.mu.Unlock()
	ph.reapExpired(due)
}

// dialPlugin connects stream id to the plugin's HTTP socket for the hub's relay.
func (n *Node) dialPlugin(ctx context.Context, ph *pluginHost, id, plugin string) error {
	r, live := ph.leaseCurrent(plugin, nil)
	if !live || !r.spec.HTTP {
		return &rpc.Error{Code: pluginNotRunning, Message: "plugin " + plugin + " serves no HTTP on this computer"}
	}
	if n.streams == nil {
		return errors.New("plugin.node.dial: no streams on this connection")
	}
	return nodekit.PluginDialHTTP(ctx, n.streams, r.proc.Spec().Socket, id, plugin)
}
