package devices

import (
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

// Redeploying a node from the hub (POST /api/v1/machines/{id}/deploy, the button where a machine is not the hub's
// build): deploy.sh leaves every node binary of the build it deployed on the hub machine
// (~/.persona/bin/nodes/personad-<os>-<arch>, and persona-node-<os>-<arch> with its .version), and the manager fetches
// the release's where the hub has none (packages.go), so the hub sends a machine the build of its platform and kind of
// program over ssh, kills the resident node
// if there is one (launchd starts it again from the new binary; `launchctl kickstart` from an ssh session did not always
// take, which is how two Macs kept an old node through deploys), and connects again.

func nodeBinaryDir() string { return identity.NodeBinaryDir() }

// isPersonaNodeBuild: bin is a persona-node build (packages.go picked it: the node binary dir's, or the release's in
// the cache), which the deploy script never puts where personad is.
func isPersonaNodeBuild(bin string) bool {
	return strings.HasPrefix(filepath.Base(bin), nodeproto.ProgramPersonaNode+"-")
}

// deviceNode identifies a device's own executable path for SSH deployment, including paths that hold personad
// from an earlier deployment.
func deviceNode(info proto.NodeInfo) bool {
	return info.Program == nodeproto.ProgramPersonaNode || (info.Executable != "" && update.IsDeviceFile(info.Executable))
}

// remoteTarget is the file an ssh deploy of bin replaces on the machine: the device's own file for a node that runs
// from it (whichever build goes there), never personad's for a persona-node build, else remote_bin.
func remoteTarget(cfg MachineConfig, info proto.NodeInfo, bin string) string {
	if deviceNode(info) && info.Executable != "" {
		return info.Executable
	}
	if isPersonaNodeBuild(bin) {
		return "~/.persona/bin/" + nodeproto.ProgramPersonaNode
	}
	if cfg.RemoteBin != "" {
		return cfg.RemoteBin
	}
	return defaultRemoteBin
}

// gzipPipe is r gzipped as it is read, for an ssh's stdin. The returned cleanup closes the pipe and waits for the
// writer goroutine to return: exec copies a non-*os.File Stdin in its own goroutine and never closes it, so once ssh
// exits early (auth failure, connect timeout, the remote script failing, ctx done) nothing reads it, and the gzip
// writer would block for good (#2377). Closing it makes that Write fail with io.ErrClosedPipe so it returns before the
// caller closes r.
func gzipPipe(r io.Reader) (*io.PipeReader, func()) {
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		zw, _ := gzip.NewWriterLevel(pw, gzip.BestSpeed)
		_, err := io.Copy(zw, r)
		if err == nil {
			err = zw.Close()
		}
		pw.CloseWithError(err)
	}()
	return pr, func() {
		_ = pr.Close()
		<-done
	}
}

// validateSSHHost rejects hosts that could be parsed as ssh options, ssh:// URIs, or inject shell/ProxyCommand
// characters across OpenSSH versions (including CVE-2023-51385).
func validateSSHHost(host string) error {
	if host == "" {
		return errors.New("empty ssh host")
	}
	const badChars = "/`$;|&'\"\\()<>*?"
	for _, r := range host {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(badChars, r) {
			return fmt.Errorf("invalid ssh host %q: contains forbidden character", host)
		}
	}
	hostPart := host
	if user, rest, hasAt := strings.Cut(host, "@"); hasAt {
		if user == "" || rest == "" || strings.ContainsRune(rest, '@') {
			return fmt.Errorf("invalid ssh host %q: malformed user@host", host)
		}
		if strings.HasPrefix(user, "-") || strings.ContainsRune(user, '%') {
			return fmt.Errorf("invalid ssh host %q: invalid username", host)
		}
		hostPart = rest
	}
	if strings.HasPrefix(hostPart, "-") {
		return fmt.Errorf("invalid ssh host %q: must not start with '-'", host)
	}
	if strings.HasPrefix(hostPart, "[") || strings.HasSuffix(hostPart, "]") {
		if !strings.HasPrefix(hostPart, "[") || !strings.HasSuffix(hostPart, "]") {
			return fmt.Errorf("invalid ssh host %q: unmatched bracket", host)
		}
		inner := hostPart[1 : len(hostPart)-1]
		if strings.ContainsAny(inner, "[]") || !validIPv6Literal(inner) {
			return fmt.Errorf("invalid ssh host %q: invalid bracketed IPv6 host", host)
		}
		return nil
	}
	if strings.ContainsAny(hostPart, "[]") {
		return fmt.Errorf("invalid ssh host %q: unexpected bracket", host)
	}
	if strings.ContainsRune(hostPart, '%') && !validIPv6Literal(hostPart) {
		return fmt.Errorf("invalid ssh host %q: forbidden '%%' outside IPv6 zone", host)
	}
	return nil
}

func validIPv6Literal(s string) bool {
	addr, err := netip.ParseAddr(s)
	if err != nil || !addr.Is6() {
		return false
	}
	if z := addr.Zone(); z != "" {
		if strings.HasPrefix(z, "-") {
			return false
		}
		for _, r := range z {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-') {
				return false
			}
		}
	}
	return true
}

// validateRemotePath rejects empty, option-like, directory-like, or multi-line/control remote binary paths
// (anyShellQuote requires one line because csh rejects newlines inside quotes, and remoteTarget may come from
// node-reported NodeInfo.Executable).
func validateRemotePath(remote string) error {
	if remote == "" {
		return errors.New("empty remote target path")
	}
	if strings.HasPrefix(remote, "-") {
		return fmt.Errorf("invalid remote target path %q: must not start with '-'", remote)
	}
	if strings.HasSuffix(remote, "/") {
		return fmt.Errorf("invalid remote target path %q: must name a file", remote)
	}
	for _, r := range remote {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return fmt.Errorf("invalid remote target path %q: contains control character", remote)
		}
	}
	if base := path.Base(remote); base == "." || base == ".." {
		return fmt.Errorf("invalid remote target path %q: invalid file name %q", remote, base)
	}
	return nil
}

// errFallbackOnRedeploy: an update the manager makes by itself found a fallback build (the newest release, another
// version than the hub's), which only an explicit Redeploy sends.
var errFallbackOnRedeploy = errors.New("a fallback build is sent only on Redeploy")

var errAutoNodeUpdatesDisabled = errors.New("automatic node upgrades are disabled")

// errAutoDeployDeferred: an automatic update of a node that cannot hand over stopped waiting for its machine to be idle
// before restarting it (the hub shutting down, the machine gone, automatic updates turned off, another target). Nothing
// is recorded, so the next connection or fleet update tries the same build again.
var errAutoDeployDeferred = errors.New("automatic node update deferred")

// errAutoDeployTarget: the hub's version changed while an automatic update waited for idle.
var errAutoDeployTarget = errors.New("the hub's version changed")

// deployRun is one deployment's private completion signal. Its error is written before done closes and never
// overwritten by a later deployment.
type deployRun struct {
	done chan struct{}
	err  error
}

// Redeploy starts the same explicit deployment as the app's Redeploy route and waits for its outcome. Canceling the
// caller stops only the wait: the deployment keeps its own manager context and machine-card state.
func (d *Devices) Redeploy(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m := d.machineByID(id)
	if m == nil {
		return errUnknownMachine
	}
	run, err := m.startDeployOf(false, false)
	if err != nil {
		return err
	}
	return m.waitDeploy(ctx, run)
}

func (m *Machine) waitDeploy(ctx context.Context, run *deployRun) error {
	if run == nil {
		return errors.New("redeploy is running but its result cannot be awaited")
	}
	select {
	case <-run.done:
		return run.err
	case <-ctx.Done():
		select {
		case <-run.done:
			return run.err
		default:
		}
		return fmt.Errorf("redeploy is still running; its result is not confirmed: %w", ctx.Err())
	}
}

// beginDeployLocked starts one outcome wait for every caller that joins this deployment.
func (m *Machine) beginDeployLocked(phase string) *deployRun {
	m.deploying, m.deployErr, m.deployFailedInstance, m.deployPhase = true, "", "", phase
	m.deploySource, m.deployVersion = "", ""
	m.deployRun = &deployRun{done: make(chan struct{})}
	return m.deployRun
}

func (m *Machine) endDeployLocked(err error) {
	m.deploying, m.deployPhase, m.deployIdleHeld = false, "", false
	m.deployIdleSkip = nil
	if m.deployRun != nil {
		m.deployRun.err = err
		close(m.deployRun.done)
		m.deployRun = nil
	}
}

// startDeploy checks a deploy can start and runs it in the background; the machine list shows its progress. It is the
// explicit Redeploy: any build the node's platform resolves to goes, a fallback too.
func (m *Machine) startDeploy() error {
	_, err := m.startDeployOf(false, false)
	return err
}

// startAutoDeploy is startDeploy for the updates the manager makes by itself (a machine back on another build, the
// update after the hub's): only a build of the hub's own version goes, the hub's or its release's; a fallback build
// is left to Redeploy (errFallbackOnRedeploy), as nobody chose to run another version than the hub's.
func (m *Machine) startAutoDeploy() error {
	_, err := m.startDeployOf(true, false)
	return err
}

// startAutoResend is startAutoDeploy for a machine that answers on another build after the hub's had succeeded there
// (updateOnConnect): its outcome is kept as the second automatic attempt (nodeDeployRecord.Resent), so there is no third.
func (m *Machine) startAutoResend() error {
	_, err := m.startDeployOf(true, true)
	return err
}

func (m *Machine) startDeployOf(auto, resend bool) (*deployRun, error) {
	if auto && !m.d.config().AutoUpdateNodes {
		return nil, errAutoNodeUpdatesDisabled
	}
	if m.d.linkSwitchUnfinished(m.cfg.ID) { // the switch replaces the node's connection and may install its service
		return nil, errLinkSwitchDeploy
	}
	m.mu.Lock()
	if m.deploying {
		run := m.deployRun
		if !auto {
			m.skipIdleWaitLocked()
		}
		m.mu.Unlock()
		return run, nil
	}
	blocked := m.canDeployLocked()
	info, linked := m.info, m.rpcDeploymentLocked()
	m.mu.Unlock()
	if blocked != nil {
		return nil, blocked
	}
	// The build for its platform and kind of program (packages.go): looked up afresh, a release's manifest at most.
	// lookupShared enforces packageLookup internally so a site timeout still runs offline fallbacks and caches backoff.
	pkg, err := m.d.nodePackageForInfo(m.d.deployContext(), info)
	m.d.changed() // what the machine should run may be another build now
	if err != nil {
		return nil, err
	}
	if auto {
		cfg := m.d.config()
		if !cfg.AutoUpdateNodes {
			return nil, errAutoNodeUpdatesDisabled
		}
		if pkg.Fallback || pkg.Version != cfg.HubVersion {
			return nil, errFallbackOnRedeploy
		}
	}
	if fallbackWouldDowngrade(m.d.hubVersion(), info, pkg) {
		return nil, fallbackDowngradeErr(info, pkg)
	}
	// A temporary local node takes the manager's build when spawned. For a
	// resident, never put a stand-in release into a shared local executable.
	if m.cfg.Kind == "local" && (pkg.Fallback || pkg.Version != m.d.hubVersion()) {
		return nil, i18n.Err("hub-machine.deploy_local")
	}
	if linked {
		return m.startRPCDeploymentRunOf(pkg, nil, auto, resend)
	}
	m.mu.Lock()
	if m.deploying {
		run := m.deployRun
		if !auto {
			m.skipIdleWaitLocked()
		}
		m.mu.Unlock()
		return run, nil
	}
	var prevInstance proto.NodeInstanceID
	if m.info.Instance.Valid() {
		prevInstance = m.info.Instance.ID
	}
	// A node that cannot hand over (a non-resident `personad node --stdio` over ssh, say) stops with its connection,
	// and every conversation it runs with it: an update nobody asked for waits until the machine is idle, before the
	// upload and again before the reconnect (#23086). A manual Redeploy goes at once, as it always has.
	var skip chan struct{}
	phase := "transferring"
	if auto {
		skip, phase = make(chan struct{}), "waiting_idle"
	}
	run := m.beginDeployLocked(phase)
	m.deployIdleSkip = skip
	m.mu.Unlock()
	m.d.changed()
	target := pkg.Version
	go func() {
		ctx := m.d.deployContext()
		var gate func(context.Context) error
		if skip != nil {
			gate = func(ctx context.Context) error { return m.waitAutoDeployIdle(ctx, skip, target) }
		}
		var bin string
		var err error
		if gate != nil {
			err = gate(ctx)
		}
		if err == nil {
			m.setDeployPhase("transferring")
			bin, err = m.fetchDeployment(ctx, pkg) // a release's: downloaded and checked first (still "transferring")
		}
		if err == nil {
			err = m.d.CheckDevelopmentTarget(ctx, pkg.development)
		}
		if err == nil {
			err = m.deployGated(ctx, bin, target, gate)
		}
		if err == nil {
			m.refreshRelay(ctx) // a resident persona-node's ssh relay too (deploy_relay.go)
		}
		deferred := errors.Is(err, errAutoDeployDeferred)
		m.mu.Lock()
		m.endDeployLocked(err)
		if err != nil && !deferred {
			m.deployErr = err.Error()
			m.deployFailedInstance = prevInstance
		}
		m.mu.Unlock()
		switch {
		case deferred:
			m.d.logf("[%s] update to build %s: %v", m.cfg.ID, target, err)
		case err != nil:
			m.d.logf("[%s] deploy: %v", m.cfg.ID, err)
		default:
			m.d.logf("[%s] deployed build %s", m.cfg.ID, target)
		}
		if !deferred {
			m.saveDeployOutcome(ctx, deployOutcome{target: target, from: info.Version, prevInstance: prevInstance, auto: auto, resent: resend}, err)
		}
		m.d.changed()
	}()
	return run, nil
}

// skipIdleWaitLocked lets an automatic update waiting for idle go on at once: a manual Redeploy joined it.
func (m *Machine) skipIdleWaitLocked() {
	if m.deployIdleSkip != nil {
		close(m.deployIdleSkip)
		m.deployIdleSkip = nil
	}
}

// setDeployPhase shows the running deployment's stage on the machine's card.
func (m *Machine) setDeployPhase(phase string) {
	m.mu.Lock()
	changed := m.deploying && m.deployPhase != phase
	if changed {
		m.deployPhase = phase
	}
	m.mu.Unlock()
	if changed {
		m.d.changed()
	}
}

// waitAutoDeployIdle holds an automatic update of a node that cannot hand over until the machine is idle, by the
// same check the update protocol waits on (nodeUpdateBusy), without pausing new headless turns: it asks again every
// deployRetry. It returns nil once the machine is idle or a manual Redeploy closed skip, and an error wrapping
// errAutoDeployDeferred when the wait ends otherwise; the caller then records nothing.
func (m *Machine) waitAutoDeployIdle(ctx context.Context, skip <-chan struct{}, target string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer m.holdFleet(false)
	go func() { // a Redeploy does not wait for an idle check in flight
		select {
		case <-skip:
			cancel()
		case <-ctx.Done():
		}
	}()
	skipped := func() bool {
		select {
		case <-skip:
			return true
		default:
			return false
		}
	}
	deferred := func(err error) error {
		if skipped() {
			return nil
		}
		return fmt.Errorf("%w: %w", errAutoDeployDeferred, err)
	}
	first := true
	for {
		if !first {
			select {
			case <-ctx.Done():
				return deferred(ctx.Err())
			case <-time.After(m.deployRetry):
			}
		}
		first = false
		if skipped() {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return deferred(err)
		}
		cfg := m.d.config()
		if !cfg.AutoUpdateNodes {
			return deferred(errAutoNodeUpdatesDisabled)
		}
		if cfg.HubVersion != target {
			return deferred(errAutoDeployTarget)
		}
		if !m.isOnline() {
			return deferred(i18n.Err("hub-machine.deploy_offline"))
		}
		busy, err := m.nodeUpdateBusy(ctx, false)
		if err != nil {
			return deferred(err)
		}
		if !busy {
			return nil
		}
		m.holdFleet(true)
		m.setDeployPhase("waiting_idle")
	}
}

// holdFleet marks the machine's update as waiting on a busy node (true) or not: only while it is, the fleet update
// goes on to the other machines (updateNodes); an idle one is still updated before the next.
func (m *Machine) holdFleet(waiting bool) {
	m.mu.Lock()
	m.deployIdleHeld = waiting && m.deploying
	m.mu.Unlock()
}

// deployExitWrapper is the deploy script's exit status when bin is a script (remote_bin a wrapper that sets the node's
// environment, PERSONA_HOME say, and execs personad): replacing it would move the node to another data directory and
// machine uid, so nothing is replaced and the owner updates the binary the wrapper runs.
const deployExitWrapper = 5

// deployScript installs the gzipped binary on stdin as bin and asks a
// legacy resident service using it to reload once idle.
// The staged binary must run `version` before it can replace the installed one.
// An installed file that is a script is never replaced (deployExitWrapper); one that is replaced is kept as bin.prev.
// personaNode: the binary is persona-node, which never replaces a file that is not persona-node already (a personad,
// which may run a hub or a manager too, put there since the node said what it runs). The file says which it is in
// node-update-check; a build that does not say is personad.
func deployScript(bin string, personaNode bool) string {
	keep := ""
	if personaNode {
		keep = `if [ -e "$b" ] && ! "$b" node-update-check 2>/dev/null | grep -q '"program":"persona-node"'; then rm -f "$b.new"; ` +
			`echo "$b is personad, which may run a hub or a manager too: not replacing it with persona-node" >&2; exit 3; fi; `
	}
	return posixCommand("set -e; " + resolveDeployTarget(bin) + `gzip -dc > "$b.new"; chmod 755 "$b.new"; ` + keep +
		`if ! "$b.new" version >/dev/null; then rm -f "$b.new"; echo "$b failed its staged version check: keeping the current binary and node" >&2; exit 4; fi; ` +
		`if [ -f "$b" ] && [ "$(head -c 2 "$b")" = '#!' ]; then rm -f "$b.new"; ` +
		`echo "$b is a script, not personad: not replacing it (update the personad it runs instead)" >&2; exit ` + strconv.Itoa(deployExitWrapper) + `; fi; ` +
		`if [ -f "$b" ]; then ln -f "$b" "$b.prev" 2>/dev/null || cp -p "$b" "$b.prev"; fi; ` +
		`mv "$b.new" "$b"; ` + reloadLegacyResident)
}

// resolveDeployTarget is the start of a script that sets b to the file a deploy of bin writes: its directory made and
// resolved, and an old daemon name that links to personad taken as personad; any other link exits deployExitWrapper.
func resolveDeployTarget(bin string) string {
	legacy := shellQuote(compat.DaemonBinary)
	return "b=" + remoteShellPath(bin) + `; mkdir -p -- "$(dirname -- "$b")"; d=$(cd -P -- "$(dirname -- "$b")" && pwd); b="$d/${b##*/}"; ` +
		`if [ -L "$b" ]; then case "${b##*/}:$(readlink "$b")" in ` + legacy + `:personad|` + legacy + `:"$d/personad") b="$d/personad";; *) exit ` +
		strconv.Itoa(deployExitWrapper) + `;; esac; fi; `
}

// Capable nodes use update RPC directly. Older installations check their
// managed services and signal only the main process using the replaced image.
// Must remain a single line because deployScript wraps it with anyShellQuote
// and csh/tcsh reject newlines inside quotes.
const reloadLegacyResident = `if [ -d /proc ] && command -v systemctl >/dev/null; then ` +
	`for unit in personad-node.service persona-node.service ` + compat.HubService + `-node.service; do ` +
	`pid=$(systemctl --user show --property=MainPID --value "$unit" 2>/dev/null) || continue; ` +
	`case "$pid" in ''|*[!0-9]*) continue;; esac; ` +
	`[ "$pid" -gt 1 ] || continue; ` +
	`exe=$(readlink "/proc/$pid/exe" 2>/dev/null) || continue; ` +
	`[ "$exe" = "$b (deleted)" ] || continue; ` +
	`awk '$1 == "SigCgt:" && $2 ~ /[13579bdf]$/ { ok=1 } END { exit !ok }' "/proc/$pid/status" 2>/dev/null || continue; ` +
	`kill -HUP "$pid" 2>/dev/null || true; ` +
	`break; ` +
	`done; ` +
	`elif command -v launchctl >/dev/null; then ` +
	`for label in com.persona.node ` + compat.NodeLabel + `; do ` +
	`job=$(launchctl print "gui/$(id -u)/$label" 2>/dev/null) || continue; ` +
	`exe=$(printf '%s\n' "$job" | sed -n 's/^[[:space:]]*program = //p' | head -n 1); ` +
	`[ -n "$exe" ] || continue; ` +
	`exed=$(cd -P -- "$(dirname -- "$exe")" 2>/dev/null && pwd) && exep="$exed/${exe##*/}" || exep="$exe"; ` +
	`[ "$exep" = "$b" ] || [ "$exe" = "$b" ] || { [ "$exep" = "$d/` + compat.DaemonBinary + `" ] && [ "$b" = "$d/personad" ]; } || { [ "$exe" = "$d/` + compat.DaemonBinary + `" ] && [ "$b" = "$d/personad" ]; } || continue; ` +
	`pid=$(printf '%s\n' "$job" | sed -n 's/^[[:space:]]*pid = //p' | head -n 1); ` +
	`case "$pid" in ''|*[!0-9]*) continue;; esac; ` +
	`[ "$pid" -gt 1 ] || continue; ` +
	`kill -HUP "$pid" 2>/dev/null || true; ` +
	`break; ` +
	`done; ` +
	`fi`

// remoteShellPath is bin for a POSIX shell on the machine: quoted, with a leading ~/ as the remote $HOME.
func remoteShellPath(bin string) string {
	if rest, ok := strings.CutPrefix(bin, "~/"); ok {
		return `"$HOME"/` + shellQuote(rest)
	}
	return shellQuote(bin)
}

// shellQuote quotes s for a POSIX shell only (the script inside posixCommand); a remote command goes through
// anyShellQuote.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// posixCommand is a remote command that runs a POSIX sh script on any machine. sshd hands the remote command to the
// user's login shell, which is not always a POSIX shell: on a machine whose login shell is fish the script failed at
// its first assignment and nothing was installed (#1770). `sh -c <script>` reads the same in sh, bash, zsh, fish and
// csh once the script is quoted by anyShellQuote; sh then runs the script itself.
func posixCommand(script string) string { return "sh -c " + anyShellQuote(script) }

// anyShellQuote quotes s as one word that POSIX shells, fish and csh all read back as s. Inside single quotes fish
// still takes \\ and \' as escapes and csh still expands !history (POSIX shells take all three literally), so a quote,
// a backslash or a ! is put outside the quotes, backslash-escaped, which every one of them reads alike. s must be one
// line: csh rejects a newline inside quotes.
func anyShellQuote(s string) string {
	return "'" + strings.NewReplacer(`'`, `'\''`, `\`, `'\\'`, `!`, `'\!'`).Replace(s) + "'"
}

// deployBaseline captures the node connection and process identity observed before a deploy starts, so post-deploy
// verification never succeeds on the pre-deploy connection or an unreplaced resident process.
type deployBaseline struct {
	peer        *rpc.Peer
	connectedAt time.Time
	instance    proto.NodeInstanceID
	version     string
}

func (m *Machine) deployBaseline() deployBaseline {
	m.mu.Lock()
	defer m.mu.Unlock()
	var inst proto.NodeInstanceID
	if m.info.Instance.Valid() {
		inst = m.info.Instance.ID
	}
	return deployBaseline{
		peer:        m.peer,
		connectedAt: m.connectedAt,
		instance:    inst,
		version:     m.info.Version,
	}
}

// deploy installs bin, the build target, on the machine and waits for its new node process to come back running it.
// Transfer is bounded by inactivity (deployTransferIdle) rather than a short total deadline so slow links that keep
// moving bytes are not cut off, and post-deploy verification keeps its own deployWait budget.
func (m *Machine) deploy(ctx context.Context, bin, target string) error {
	return m.deployGated(ctx, bin, target, nil)
}

// deployGated is deploy with beforeRestart, when set, run between an ssh install and the reconnect that restarts the
// node on it (an automatic update waits for idle there again: the upload took a while). Over tailcat the node restarts
// itself once it has the binary, so there is nothing to hold.
func (m *Machine) deployGated(ctx context.Context, bin, target string, beforeRestart func(context.Context) error) error {
	base := m.deployBaseline()
	m.mu.Lock()
	via := m.via
	m.mu.Unlock()
	if via == "tailcat" { // no ssh to it now: the node takes the binary over tailcat itself
		uploadCtx, touch, stopUpload := newIdleContext(ctx, deployTransferIdle)
		err := m.deployTailcat(uploadCtx, bin, touch)
		timedOut := errors.Is(uploadCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		stopUpload()
		if err != nil {
			if timedOut {
				err = context.DeadlineExceeded
			}
			return explain(i18n.Err("devices-deploy.install_failed", i18n.Args{"err": err.Error()}), err)
		}
		// The node exits about a second after answering: reconnecting before that would land on the old one.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(deployTailcatSettle):
		}
		return m.waitDeployedFrom(ctx, target, base)
	}
	m.mu.Lock()
	remote := remoteTarget(m.cfg, m.info, bin)
	m.mu.Unlock()
	if err := validateRemotePath(remote); err != nil {
		return explain(i18n.Err("devices-deploy.install_failed", i18n.Args{"err": err.Error()}), err)
	}
	host, err := m.deployHost()
	if err != nil {
		return explain(i18n.Err("devices-deploy.install_failed", i18n.Args{"err": err.Error()}), err)
	}
	// The guard keeps persona-node off a file that is not the device's own (a personad installed since the node said
	// what it runs); the device's file takes either program.
	if err := sshInstall(ctx, host, remote, bin, isPersonaNodeBuild(bin) && !update.IsDeviceFile(remote)); err != nil {
		return err
	}
	if beforeRestart != nil {
		if err := beforeRestart(ctx); err != nil {
			return err
		}
		m.setDeployPhase("transferring")
	}
	err = m.waitDeployedFrom(ctx, target, base)
	if err != nil && m.rollBackMissedReturn(ctx, host, remote, target) {
		return rolledBackErr(err) // the build it had is back (deploy_rollback.go)
	}
	return err
}

// deployHost is the ssh host a deploy reaches m by: its ssh_host, else its id.
func (m *Machine) deployHost() (string, error) {
	host := m.cfg.SSHHost
	if host == "" {
		host = m.cfg.ID
	}
	return host, validateSSHHost(host)
}

// sshArgs are ssh's arguments for running command on host for a deploy: no prompt, no shared or forwarded channel.
func sshArgs(host, command string) []string {
	return []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-o", "ClearAllForwardings=yes", "--", host, command}
}

// sshInstall installs bin at remote on host with deployScript (guard: see deployScript's personaNode). The transfer is
// bounded by inactivity (deployTransferIdle) rather than a short total deadline, so a slow link that keeps moving
// bytes is not cut off.
func sshInstall(ctx context.Context, host, remote, bin string, guard bool) error {
	f, err := os.Open(bin)
	if err != nil {
		return err
	}
	defer f.Close()
	uploadCtx, touch, stopUpload := newIdleContext(ctx, deployTransferIdle)
	defer stopUpload()
	cmd := exec.CommandContext(uploadCtx, "ssh", sshArgs(host, deployScript(remote, guard))...)
	pr, closePipe := gzipPipe(f)
	defer closePipe()
	cmd.Stdin = progressReader{r: pr, onProgress: touch}
	if out, err := cmd.CombinedOutput(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == deployExitWrapper {
			return i18n.Err("devices-deploy.wrapper", i18n.Args{"path": remote})
		}
		timedOut := errors.Is(uploadCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		if timedOut {
			err = context.DeadlineExceeded
		}
		msg := strings.TrimSpace(string(out))
		switch {
		case msg == "":
			msg = err.Error()
		case timedOut && !strings.Contains(msg, err.Error()):
			msg = msg + ": " + err.Error()
		}
		return explain(i18n.Err("devices-deploy.install_failed", i18n.Args{"err": msg}), err)
	}
	return nil
}

// deployWait bounds how long waitDeployed waits for the machine to come back (variables for tests): the new node
// answers within a few seconds, a resident one waits for launchd's restart (ThrottleInterval 10 s), and over tailcat
// the new node first brings its endpoint up again. deployTransferIdle bounds upload stalls with no byte progress.
var (
	deployWait          = 2 * time.Minute
	deployPoll          = 2 * time.Second
	deployTransferIdle  = 2 * time.Minute
	deployTailcatSettle = 5 * time.Second
)

// waitText is how long a wait was, in the owner's words.
func waitText(l i18n.Lang, d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return i18n.T(l, "devices-deploy.minutes", i18n.Args{"count": int(d / time.Minute)})
	}
	return i18n.T(l, "devices-deploy.seconds", i18n.Args{"count": int(d.Round(time.Second) / time.Second)})
}

// deployedReady reports whether a post-deploy connection proves a new process is up and running target.
func deployedReady(target string, base deployBaseline, online bool, peer *rpc.Peer, connectedAt time.Time, info proto.NodeInfo) bool {
	if !online || target == "" || info.Version == "" || info.Version != target {
		return false
	}
	if base.peer != nil && (peer == nil || peer == base.peer) {
		return false
	}
	if base.peer == nil && !base.connectedAt.IsZero() && !connectedAt.After(base.connectedAt) {
		return false
	}
	if base.instance != "" {
		if info.Instance.Valid() {
			return info.Instance.ID != base.instance
		}
		// The pre-deploy node reported node_instance_v1; accept a replacement without Instance only when
		// downgrading to an older build that does not announce node_instance_v1 and changed version.
		return !nodeHas(info, nodeproto.NodeInstance) && info.Version != base.version
	}
	if base.version != "" && info.Version == base.version && !info.Instance.Valid() {
		// Pre-deploy node had no node_instance_v1 and version did not change: a fresh SSH/tailcat
		// connection alone could still be attached to the unreplaced resident process.
		return false
	}
	return true
}

// waitDeployed reconnects and waits for a new node process to come back running target.
func (m *Machine) waitDeployed(ctx context.Context, target string) error {
	return m.waitDeployedFrom(ctx, target, m.deployBaseline())
}

func (m *Machine) waitDeployedFrom(ctx context.Context, target string, base deployBaseline) error {
	start := time.Now()
	m.mu.Lock()
	alreadyReplaced := (base.peer != nil || !base.connectedAt.IsZero()) && deployedReady(target, base, m.online, m.peer, m.connectedAt, m.info)
	m.mu.Unlock()
	if alreadyReplaced {
		return nil
	}
	m.reconnect()
	deadline := start.Add(deployWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(deployPoll):
		}
		m.mu.Lock()
		ready := deployedReady(target, base, m.online, m.peer, m.connectedAt, m.info)
		m.mu.Unlock()
		if ready {
			return nil
		}
	}
	m.mu.Lock()
	online, peer, connectedAt, info, why := m.online, m.peer, m.connectedAt, m.info, m.err
	if m.dialErrAt.Before(start) {
		why = "" // how the old connection ended (our own reconnect), not why the new node is not reached
	}
	m.mu.Unlock()
	if deployedReady(target, base, online, peer, connectedAt, info) {
		return nil // came back just now
	}
	if !online {
		// Not connected: what it runs is not known (m.info is still the node from before the deploy), so saying it
		// "still runs" that build sent the owner to restart a node that may not start at all (#3393).
		l := i18n.Default // Keep stored errors canonical; the hub translates at response time.
		if why != "" {
			return i18n.Err("devices-deploy.not_back_why", i18n.Args{"wait": waitText(l, deployWait), "why": why})
		}
		return i18n.Err("devices-deploy.not_back", i18n.Args{"wait": waitText(l, deployWait)})
	}
	if target != "" && info.Version == target {
		return i18n.Err("devices-deploy.not_restarted", i18n.Args{"version": info.Version})
	}
	return i18n.Err("devices-deploy.still_old", i18n.Args{"version": cmp.Or(info.Version, "unknown")})
}

// updateNodes redeploys each connected machine whose node is not the hub's build, one at a time, and queues the
// update of an offline one reached over its link or connector (devices.update_nodes: the hub updated itself and put
// the release's node binaries where "Redeploy" takes them).
func (d *Devices) updateNodes(ctx context.Context) {
	if !d.config().AutoUpdateNodes {
		return
	}
	for _, m := range d.machinesNow() {
		m.mu.Lock()
		temporary := m.cfg.Kind == "local" && !m.residentUpdateLocked()
		online, info := m.online, m.info
		offlineLinked := !online && !temporary && m.rpcDeploymentLocked()
		m.mu.Unlock()
		if temporary || isMacBundleManaged(info) {
			continue
		}
		if offlineLinked {
			if err := m.queueOfflineNodeUpdate(ctx); err != nil {
				d.logf("update: [%s] queue node update: %v", m.cfg.ID, err)
			}
			continue
		}
		if !online || !buildDiffers(d.hubVersion(), info.Version) {
			continue
		}
		// An explicit package check must look beyond a cached fallback. A
		// private publisher may have activated the exact build since then.
		if err := m.startAutoDeploy(); err != nil {
			d.logf("update: [%s] %v", m.cfg.ID, err)
			continue
		}
		for i := 0; i < 500; i++ { // cap fleet serialization per machine so one slow update does not block the rest
			m.mu.Lock()
			// A machine waiting for its work to finish (#23086) does not hold the rest of the fleet; one that is idle and
			// only passing through waiting_idle still goes before the next.
			busy := m.deploying && !m.deployIdleHeld
			m.mu.Unlock()
			if !busy {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

// updateOnConnect gives a machine that comes back on another node build the hub's own (conn.go serve has just
// connected it). Only a hub that updates itself asks the manager to redeploy (selfupdate.go confirm ->
// devices.update_nodes); scripts/deploy/deploy.sh writes the hub's binaries where Redeploy takes them and restarts
// the hub, which is a plain start, so a machine that was asleep then, or that it could not reach, kept the old
// node: serve only logged the mismatch and the machine showed the version mismatch until someone pressed Redeploy.
//
// One attempt per machine and build: its outcome is kept (node.deploy.<id>, so it is known again after a hub
// restart) and a build that failed (the machine unreachable, a node that cannot run it, one that rolled back after
// a failed start) is not sent again on every reconnect. Redeploy still tries. When that record cannot be read it
// does not deploy either: it could not record the outcome, so a flapping machine would get a transfer per reconnect.
//
// A build that succeeded and that the machine no longer answers on is sent once more (#24544): another node program
// on the computer answers now, such as a resident node that started after the update and that the ssh relay hands
// the connection to (#24268), or a build put back by hand. The record keeps that this was the second attempt, so a
// machine back on another build again waits for Redeploy.
func (m *Machine) updateOnConnect(ctx context.Context) {
	if !m.d.config().AutoUpdateNodes {
		return
	}
	m.mu.Lock()
	online, deploying, info := m.online, m.deploying, m.info
	temporary := m.cfg.Kind == "local" && !m.residentUpdateLocked()
	m.mu.Unlock()
	if temporary || isMacBundleManaged(info) || m.d.hubVersion() == "" || !online || deploying {
		return
	}
	if m.d.linkSwitchUnfinished(m.cfg.ID) { // nothing recorded: the next connection after the switch looks again
		return
	}
	// The hub's build, or the release's its platform resolves to. Not known while the release site is away: nothing is
	// sent or recorded then (a queued update waits too), and the next connection looks again.
	pkg, known := m.d.resolvedPackageKnown(ctx, info)
	if !known {
		m.d.logf("[%s] node %s: which build it should run is not known now (the release site does not answer)", m.cfg.ID, info.Version)
		return
	}
	version := pkg.Version
	if !nodeMismatch(version, info) {
		return
	}
	if pkg.Fallback {
		// Another version than the hub's: offered on the machine's card, sent only when someone chooses Redeploy.
		m.d.logf("[%s] node %s is not build %s, a fallback (not the hub's version): sent only on Redeploy", m.cfg.ID, info.Version, version)
		return
	}
	resend := false
	if m.d.opts.Store != nil {
		var record nodeDeployRecord
		found, err := m.d.opts.Store.Setting(ctx, m.deployRecordKey(), &record)
		switch {
		case err != nil:
			m.d.logf("[%s] read the last node update: %v", m.cfg.ID, err)
			return
		case found && record.Target == version && record.State == "succeeded" && !record.Resent:
			resend = true
		case found && record.Target == version:
			return // this build was tried already: a queued one continues in nodeUpdateConnected, a failed one waits for Redeploy
		}
	}
	start := m.startAutoDeploy
	if resend {
		start = m.startAutoResend
		m.d.logf("[%s] node %s is not build %s, which succeeded there before: send it that once more", m.cfg.ID, info.Version, version)
	} else {
		m.d.logf("[%s] node %s is not build %s: send it that", m.cfg.ID, info.Version, version)
	}
	if err := start(); errors.Is(err, errFallbackOnRedeploy) {
		m.d.logf("[%s] build %s turned out a fallback: sent only on Redeploy", m.cfg.ID, version)
	} else if err != nil {
		m.d.logf("[%s] update: %v", m.cfg.ID, err)
		// the reason stays on the machine's card, as a failed Redeploy's does
		var prevInstance proto.NodeInstanceID
		if info.Instance.Valid() {
			prevInstance = info.Instance.ID
		}
		m.mu.Lock()
		m.deployErr = err.Error()
		m.deployFailedInstance = prevInstance
		m.mu.Unlock()
		m.d.changed()
		m.saveDeployOutcome(ctx, deployOutcome{target: version, from: info.Version, prevInstance: prevInstance, auto: true, resent: resend}, err)
	}
}

// deployOutcome is which deploy saveDeployOutcome keeps: its target build, the build the machine ran before it
// (from) and its node process, and whether the manager made it by itself (auto) as updateOnConnect's second attempt
// (resent; nodeDeployRecord.Auto, Resent).
type deployOutcome struct {
	target, from string
	prevInstance proto.NodeInstanceID
	auto, resent bool
}

// saveDeployOutcome keeps what came of a deploy over ssh or tailcat (the update protocol saves its own,
// deploy_rpc.go), so updateOnConnect does not send a machine the same build again on every reconnect. A failed
// automatic one is told to the owner (deploy_notice.go).
func (m *Machine) saveDeployOutcome(ctx context.Context, o deployOutcome, err error) {
	if o.target == "" {
		return
	}
	record := nodeDeployRecord{Target: o.target, State: "succeeded", At: time.Now().UTC(), PreviousInstance: o.prevInstance,
		Resent: o.resent, Auto: o.auto, From: o.from}
	m.mu.Lock()
	if m.deployVersion == o.target {
		record.Source = m.deploySource
	}
	m.mu.Unlock()
	if err != nil {
		record.State, record.Error = "failed", err.Error()
	}
	if saveErr := m.saveDeployRecord(ctx, record); saveErr != nil {
		m.d.logf("[%s] save node deployment: %v", m.cfg.ID, saveErr)
	}
	if !errors.Is(err, errAutoNodeUpdatesDisabled) { // switched off as it started: nothing went wrong on the machine
		m.tellAutoUpdateFailed(ctx, record)
	}
}
