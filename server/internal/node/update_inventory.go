package node

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func processExecPath(pid int) (string, error) { return doctor.ProcessExecPath(pid) }

func (n *Node) updateInventory(ctx context.Context, target nodeclient.UpdateInventoryTarget) (nodeclient.UpdateInventory, error) {
	return n.collectUpdateInventory(ctx, target, func(ctx context.Context) ([]doctor.UpdateProcess, error) {
		return doctor.UpdateProcessCensus(ctx, updateProcessArgv)
	})
}

func (n *Node) collectUpdateInventory(ctx context.Context, target nodeclient.UpdateInventoryTarget, census func(context.Context) ([]doctor.UpdateProcess, error)) (nodeclient.UpdateInventory, error) {
	out := nodeclient.UpdateInventory{Schema: 1, Capability: nodeproto.ManagerUpdateInventory, Target: target,
		Instance: doctor.UpdateInventoryInstance(), Version: n.Version, Sources: map[string]string{}, Rows: []nodeclient.UpdateActivity{}}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	n.mu.Lock()
	machine, epoch := n.machineID, n.panes.View().Epoch()
	n.mu.Unlock()
	if target.Manager == "" || target.Manager == "assistant" || !validID(target.Main) ||
		target.Machine == "" || machine != target.Machine || n.uid == "" || target.MachineUID != n.uid || !doctor.ValidUpdateRevision(target.AuthorityRevision) {
		return out, errors.New("explicit update inventory identity conflicts or is unavailable")
	}
	if n.sessionScope != nil || n.state == nil || n.stateReady == nil || n.state.isLoading() {
		return out, errors.New("complete node scope/state authority unavailable")
	}
	select {
	case <-n.stateReady:
	default:
		return out, errors.New("node state has not finished loading")
	}
	before, err := census(ctx)
	if err != nil {
		return out, err
	}
	retained, err := n.observeUpdateRetained(ctx, target)
	if err != nil {
		return out, err
	}
	out.Sources["retained-state"] = retained
	processes, structure := n.updateAssistantSet()
	if err := n.updateSourceCoverage(ctx, processes); err != nil {
		return out, err
	}
	for _, p := range processes {
		rows, revision, err := n.observeUpdateAssistant(ctx, p)
		if err != nil {
			return out, err
		}
		out.Rows = append(out.Rows, rows...)
		out.Sources["assistant:"+strconv.Itoa(p.cmd.Process.Pid)] = revision
	}
	r := n.codices
	if r == nil {
		return out, errors.New("Codex source registry unavailable")
	}
	r.mu.Lock()
	config := cloneCodexConfig(r.config)
	remotes := map[string]*codexRemote{}
	for id, c := range r.remotes {
		remotes[id] = c
	}
	r.mu.Unlock()
	coveredEndpoints := map[string]bool{}
	authorities := map[string]doctor.UpdateTerminalSource{}
	for _, spec := range config.Servers {
		c := remotes[spec.ID]
		if c == nil || c.spec != spec {
			return out, errors.New("configured app-server inventory is unavailable")
		}
		observation, err := c.observeUpdateThreads(ctx)
		if err != nil {
			return out, err
		}
		if _, duplicate := authorities[spec.Endpoint]; duplicate {
			return out, errors.New("app-server endpoint has conflicting source identities")
		}
		authorities[spec.Endpoint] = doctor.UpdateTerminalSource{Endpoint: spec.Endpoint, Activity: observation}
		out.Sources["app-server:"+spec.ID] = observation.Revision
		for _, row := range observation.Threads {
			row.ID = codexSourceID(spec.Home, row.ID, config.LegacyHome)
			out.Rows = append(out.Rows, doctor.UpdateCodexActivity("app-server:"+spec.ID, row, observation.Revision))
		}
		coveredEndpoints[spec.Endpoint] = true
	}
	if len(remotes) != len(config.Servers) {
		return out, errors.New("app-server source set changed or is incomplete")
	}
	hostSources := map[string]string{}
	terminalPIDs, err := doctor.ObserveUpdateHosts(ctx, n.hosts.All(), before, authorities, hostSources)
	if err != nil {
		return out, err
	}
	for key, revision := range hostSources {
		out.Sources[key] = revision
	}
	owned := map[int]bool{}
	for _, p := range processes {
		owned[p.cmd.Process.Pid] = true
	}
	if err := doctor.CheckUnobservedAgentProcesses(before, owned, terminalPIDs, coveredEndpoints); err != nil {
		return out, err
	}
	finalRetained, err := n.observeUpdateRetained(ctx, target)
	if err != nil {
		return out, err
	}
	if finalRetained != retained {
		return out, errors.New("retained session authority changed during read")
	}
	finalSources := map[string]string{}
	if err := n.updateSourceCoverage(ctx, processes); err != nil {
		return out, err
	}
	for _, spec := range config.Servers {
		observation, err := remotes[spec.ID].observeUpdateThreads(ctx)
		if err != nil {
			return out, err
		}
		if observation.Revision != authorities[spec.Endpoint].Activity.Revision {
			return out, errors.New("app-server activity changed during complete read")
		}
	}
	if _, err := doctor.ObserveUpdateHosts(ctx, n.hosts.All(), before, authorities, finalSources); err != nil {
		return out, err
	}
	if len(finalSources) != len(hostSources) {
		return out, errors.New("host source membership is incomplete")
	}
	for key, revision := range finalSources {
		if out.Sources[key] != revision {
			return out, errors.New("host coverage changed during read")
		}
	}
	for key, revision := range out.Sources {
		if revision == "" {
			return out, errors.New("source revision unavailable: " + key)
		}
	}
	after, err := census(ctx)
	if err != nil {
		return out, err
	}
	_, finalStructure := n.updateAssistantSet()
	n.mu.Lock()
	unchanged := n.machineID == machine && n.panes.View().Epoch() == epoch
	n.mu.Unlock()
	r.mu.Lock()
	finalConfig := cloneCodexConfig(r.config)
	sameRemotes := len(remotes) == len(r.remotes)
	for id, c := range remotes {
		sameRemotes = sameRemotes && r.remotes[id] == c
	}
	r.mu.Unlock()
	if !unchanged || structure != finalStructure || doctor.UpdateDigest(before) != doctor.UpdateDigest(after) ||
		doctor.UpdateDigest(config) != doctor.UpdateDigest(finalConfig) || !sameRemotes {
		return out, errors.New("node identity or source ownership changed during complete read")
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if err := doctor.FinalizeUpdateInventory(&out, target.Main, structure, doctor.UpdateDigest(after), doctor.UpdateDigest(config)); err != nil {
		return out, err
	}
	return out, nil
}

// Include processes not yet entered in procs, and residents kept across a Hub
// reconnect, not one there for its runner's cleanup alone. A detached/foreign owner is a coverage conflict, never omitted.
func (n *Node) updateAssistantSet() ([]*assistantProc, string) {
	set := map[*assistantProc]bool{}
	n.mu.Lock()
	for _, p := range n.processes.Active() {
		set[p] = true
	}
	for _, p := range n.processes.Keys() {
		set[p] = true
	}
	if n.spare != nil {
		set[n.spare] = true
	}
	n.mu.Unlock()
	liveAssistants.Range(func(k, _ any) bool { p := k.(*assistantProc); set[p] = set[p] || p.alive(); return true })
	out := []*assistantProc{}
	keys := []string{}
	for p, counts := range set {
		if p == nil || !counts {
			continue
		}
		out = append(out, p)
		pid := 0
		if p.cmd != nil && p.cmd.Process != nil {
			pid = p.cmd.Process.Pid
		}
		keys = append(keys, fmt.Sprintf("%p:%d:%t:%p", p, pid, p.alive(), p.owner.Load()))
	}
	sort.Strings(keys)
	sort.Slice(out, func(i, j int) bool { return fmt.Sprintf("%p", out[i]) < fmt.Sprintf("%p", out[j]) })
	return out, doctor.UpdateDigest(keys)
}

// Check the source owners before and after collecting their activity. Fresh
// host snapshots are read separately, after their runtime authorities answer.
func (n *Node) updateSourceCoverage(ctx context.Context, processes []*assistantProc) error {
	for _, p := range processes {
		if p.cmd == nil || p.cmd.Process == nil || !p.alive() {
			return errors.New("assistant process identity is incomplete")
		}
		if owner := p.owner.Load(); owner != nil && owner != n {
			return errors.New("resident assistant owner is changing")
		}
	}
	n.starts.mu.Lock()
	starting := false
	for _, rec := range n.starts.m {
		starting = starting || rec.ended.IsZero()
	}
	n.starts.mu.Unlock()
	_, codexStarting := n.panes.View().Counts()
	if starting || codexStarting > 0 {
		return errors.New("session launch is pending or unresolved")
	}
	if n.runtimes == nil {
		return errors.New("runtime registry unavailable")
	}
	// The built-in Orca bridge's sessions are Orca's chats: Orca's own update read covers them (it refuses any,
	// hostorca_launch.go), so neither its connection nor the chats it once listed is a runtime of its own here.
	// Update-only external agy connections never register, own no sessions, and can only call runtime.package.
	orcaBridge, orcaRead := n.runtimeHost.orcaBridgeInstance(), n.orcaUpdateRead()
	n.runtimes.mu.Lock()
	runtimes := 0
	for _, c := range n.runtimes.conns {
		c.mu.Lock()
		bridge := orcaRead && orcaBridge != "" && c.ready && c.hello.Runtime == orcaRuntimeID && c.hello.Instance == orcaBridge
		updateOnly := !c.ready && c.updateOnly
		c.mu.Unlock()
		if !bridge && !updateOnly {
			runtimes++
		}
	}
	for _, k := range n.runtimes.known {
		if !orcaRead || k.runtime != orcaRuntimeID {
			runtimes++
		}
	}
	n.runtimes.mu.Unlock()
	if runtimes > 0 {
		return errors.New("connected runtime lacks authoritative update inventory")
	}
	if n.runtimeHost != nil {
		n.runtimeHost.dmu.Lock()
		daemons := len(n.runtimeHost.daemons)
		n.runtimeHost.dmu.Unlock()
		if daemons > 0 {
			return errors.New("configured runtime daemon lacks authoritative update inventory")
		}
	}
	n.eng.mu.Lock()
	ready, configured := n.eng.ready, n.eng.botmux != nil
	n.eng.mu.Unlock()
	if ready == nil || !configured {
		return errors.New("host configuration has not settled")
	}
	select {
	case <-ready:
	default:
		return errors.New("host configuration has not settled")
	}
	if n.hosts == nil {
		return errors.New("host configuration unavailable")
	}
	return nil
}
