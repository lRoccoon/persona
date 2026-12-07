// Package herdr drives herdr's terminals and agents: over its socket API (one JSON line each way; a unix socket, a named
// pipe on Windows), or the herdr CLI when the socket is not there (older herdr, another session) — the CLI is a thin
// client of the same API.
package herdr

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Client struct {
	Bin string
	// Socket is herdr's API socket; empty: the CLI only.
	Socket string
	// Session is the herdr session Socket belongs to ("" the default server): the CLI is told, so it reaches the
	// same server as the socket (session.go).
	Session string
	// Log gets one line when calls to herdr start failing, more and more rarely while they go on (LogBackoff: 30 s
	// after the first, up to an hour apart, with how many failed meanwhile), and one when they work again; nil: silent.
	// Snapshot also logs once per streak of truncated session snapshots.
	Log func(format string, args ...any)

	seq   atomic.Int64
	trips episode
	// noServer backs off the CLI while it, too, finds no server (call).
	noServer cliBackoff
	// lists keeps a `herdr session list` that found nothing running while that cannot have changed (sessionlist.go).
	lists listMemo
	// snapshotCut is separate from transport failures: successful smaller calls do not end a truncation streak.
	snapshotCut atomic.Bool
	now         func() time.Time // the clock note reads; nil: time.Now (tests set it)
}

// episode throttles logging of transport failures (herdr down, socket gone): not one line per poll.
type episode struct {
	mu       sync.Mutex
	failing  bool
	since    time.Time
	log      LogBackoff
	failures int
}

func (c *Client) note(method string, err error) {
	if c.Log == nil {
		return
	}
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	e := &c.trips
	e.mu.Lock()
	defer e.mu.Unlock()
	var he *Error
	// An answer from herdr, even an error one or one cut short (ErrTruncated), means it is reachable.
	if err == nil || errors.As(err, &he) || errors.Is(err, ErrTruncated) {
		if e.failing {
			c.Log("herdr: reachable again after %s (%d failed calls)", now().Sub(e.since).Round(time.Second), e.failures)
		}
		e.failing, e.failures = false, 0
		e.log.Reset()
		return
	}
	e.failures++
	if !e.failing {
		e.failing, e.since = true, now()
	}
	if e.log.Due(now()) {
		c.Log("herdr: %s failed: %v (%d failed calls since %s)", method, err, e.failures, e.since.Format("15:04:05"))
	}
}

func New() *Client { return &Client{Bin: "herdr", Socket: SocketPath(), Session: Session()} }

// SocketPath is where herdr listens: $HERDR_SOCKET_PATH, else herdr.sock in the directory of its session (Session; the
// default server's is its config directory: $XDG_CONFIG_HOME/herdr, else the platform's: ~/.config/herdr,
// %APPDATA%\herdr on Windows; another session's is sessions/<name> below it). On Windows the socket is a named pipe
// named after this path (dialSocket); the path itself is not a file.
func SocketPath() string {
	if p := os.Getenv("HERDR_SOCKET_PATH"); p != "" {
		return p
	}
	return sessionSocket(Session())
}

// configDir is herdr's config directory: $XDG_CONFIG_HOME/herdr, else the platform's ("" when there is no home).
func configDir() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "herdr")
	}
	return platformConfigDir()
}

// Dial connects to herdr's API socket at path (a unix socket; on Windows the named pipe for path): for callers that
// only check that something answers.
func Dial(ctx context.Context, path string) (net.Conn, error) { return dialSocket(ctx, path) }

// Listen listens where herdr serves its API for path (a unix socket; on Windows the named pipe for path): for a
// stand-in herdr in tests, which then answers this package's clients on every platform.
func Listen(path string) (net.Listener, error) { return listenSocket(path) }

// SocketUp reports whether herdr's socket is there to dial (a file on Unix, a named pipe on Windows), without dialing.
func SocketUp() bool {
	p := SocketPath()
	if p == "" {
		return false
	}
	return socketExists(p)
}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

const (
	rpcTimeout = 10 * time.Second
	// maxLine bounds one response line: a whole snapshot or a 1000-line scrollback read is a few MB at most.
	maxLine = 64 << 20
)

// worktreeTimeout bounds a worktree.create: it checks a whole tree out and runs the repository's hooks.
const worktreeTimeout = 2 * time.Minute

// timeoutOf is how long a call may take: a worktree checkout is slow, everything else is one quick request.
func timeoutOf(method string) time.Duration {
	if method == "worktree.create" || method == "worktree.remove" || method == "workspace.close" {
		return worktreeTimeout
	}
	return rpcTimeout
}

// errNoSocket: herdr's socket is not reachable, the CLI may still be (it can find a server we cannot).
var errNoSocket = errors.New("herdr socket unavailable")

// call runs one API method and decodes its result into out. cli is the same call as herdr CLI arguments, used when
// the socket is not reachable or does not know the method (an older herdr); nil means there is no CLI equivalent.
//
// With no socket, the CLI is run only while it may find a server the socket does not: once it says there is none
// (server_not_running), calls without a socket get that answer again, without running herdr, for 1 s, then 2 s, …
// up to 30 s (cliBackoff). A node polls herdr about twice a second, so a computer with herdr installed and no server
// running used to start two herdr processes a second. A socket that answers, or a CLI that does, ends the backoff: a
// server the CLI reaches and the socket does not is never backed off.
func (c *Client) call(ctx context.Context, method string, params any, out any, cli ...string) error {
	err := c.rpc(ctx, method, params, out)
	if err == nil {
		c.noServer.reset()
		return nil
	}
	if len(cli) == 0 || !fallback(err) {
		return err
	}
	noSocket := errors.Is(err, errNoSocket)
	if noSocket {
		if last := c.noServer.skip(c.clock()); last != nil {
			return last
		}
	}
	err = c.run(ctx, out, cli...)
	if err == nil {
		c.noServer.reset()
	} else if noSocket && serverNotRunning(err) {
		c.noServer.failed(err, c.clock())
	}
	return err
}

// clock is the time call and note read: c.now when a test set it.
func (c *Client) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// serverNotRunning: the CLI found no herdr server to talk to.
func serverNotRunning(err error) bool {
	var he *Error
	return errors.As(err, &he) && he.Code == "server_not_running"
}

// cliBackoff is how long the CLI is not run again after it found no server: the gap doubles from cliBackoffFirst to
// cliBackoffMax with each such answer, and err is that answer, returned meanwhile.
type cliBackoff struct {
	mu    sync.Mutex
	until time.Time
	gap   time.Duration
	err   error
}

const (
	cliBackoffFirst = time.Second
	cliBackoffMax   = 30 * time.Second
)

// skip is the CLI's last answer while it is backed off at now, nil when it may run.
func (b *cliBackoff) skip(now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil && now.Before(b.until) {
		return b.err
	}
	return nil
}

// failed records that the CLI found no server at now (err): it is not run again for a gap twice the last one.
func (b *cliBackoff) failed(err error, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gap = min(max(2*b.gap, cliBackoffFirst), cliBackoffMax)
	b.until, b.err = now.Add(b.gap), err
}

// reset: herdr answered, so the next call without a socket tries the CLI again at once.
func (b *cliBackoff) reset() {
	b.mu.Lock()
	b.until, b.gap, b.err = time.Time{}, 0, nil
	b.mu.Unlock()
}

// fallback: errors the CLI might not have (no socket here, a method this herdr does not know).
func fallback(err error) bool {
	var he *Error
	if errors.As(err, &he) {
		return he.Code == "invalid_request" && strings.Contains(he.Message, "unknown variant")
	}
	return errors.Is(err, errNoSocket)
}

func (c *Client) rpc(ctx context.Context, method string, params any, out any) error {
	err := c.rpcOnce(ctx, method, params, out)
	if ctx.Err() == nil { // a caller giving up is not herdr failing
		c.note(method, err)
	}
	return err
}

func (c *Client) rpcOnce(ctx context.Context, method string, params any, out any) error {
	if cerr := ctx.Err(); cerr != nil {
		return fmt.Errorf("herdr %s: %w", method, cerr)
	}
	if c.Socket == "" {
		return errNoSocket
	}
	dctx, cancel := context.WithTimeout(ctx, timeoutOf(method))
	defer cancel()
	conn, err := dialSocket(dctx, c.Socket)
	if err != nil {
		// A caller that gave up while connecting gets its own error, not "no socket": the CLI fallback would only
		// start herdr under a context that has already ended and report that failure instead (#16008).
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("herdr %s: %w", method, cerr)
		}
		// A dial timeout indicates a busy/overloaded herdr rather than a missing socket (#13578).
		var ne net.Error
		if dctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			return fmt.Errorf("herdr %s: %w", method, err)
		}
		return fmt.Errorf("%w: %w", errNoSocket, err)
	}
	defer conn.Close()
	return c.rpcConn(dctx, conn, method, params, out)
}

func (c *Client) rpcConn(ctx context.Context, conn net.Conn, method string, params any, out any) error {
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) }) // cancelled callers do not wait
	defer stop()
	if params == nil {
		params = struct{}{}
	}
	req, err := json.Marshal(request{ID: "persona:" + strconv.FormatInt(c.seq.Add(1), 10), Method: method, Params: params})
	if err != nil {
		return err
	}
	if _, err := conn.Write(append(req, '\n')); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("herdr %s: %w", method, cerr)
		}
		return fmt.Errorf("herdr %s: %w", method, err)
	}
	r := answerReaders.Get().(*bufio.Reader)
	r.Reset(conn)
	line, err := readLine(r, maxLine) // a copy: r goes back to the pool
	r.Reset(nil)
	answerReaders.Put(r)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("herdr %s: %w", method, cerr)
		}
		return fmt.Errorf("herdr %s: %w", method, err)
	}
	return decodeResponse(method, line, out)
}

// request is one call as herdr reads it: the bytes json.Marshal made of a map of the same three keys (sorted, so in this
// order), without building the map.
type request struct {
	ID     string `json:"id"`
	Method string `json:"method"`
	Params any    `json:"params"`
}

// answerReaders are the readers calls read herdr's answer through. Every call is a connection of its own, and a node
// makes about 15 a minute for each resting Claude (pane.read every 5 s, pane.process_info every 15 s): a new 64 KiB
// reader each was most of what the node allocated at rest. 16 KiB holds a pane read or process info whole; a bigger
// answer (a snapshot) only grows the copy readLine makes. Small, because the resting reads of many agents come due
// together and the pool keeps a reader for each.
var answerReaders = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, 16<<10) }}

// ErrTruncated: herdr's answer stopped short. herdr 0.9.4 on macOS writes an answer to its socket in one go, and
// past the socket's 8192-byte buffer the rest is lost: a big answer (60 colored lines of a wide pane, a session
// snapshot) never arrives whole (#6039). A caller that can do with less asks for less.
var ErrTruncated = errors.New("answer cut short (over 8 KB)")

func decodeResponse(method string, line []byte, out any) error {
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *Error          `json:"error"`
	}
	if err := json.Unmarshal(line, &env); err != nil {
		if strings.Contains(err.Error(), "unexpected end of JSON input") {
			return fmt.Errorf("herdr %s: %w", method, ErrTruncated)
		}
		return fmt.Errorf("herdr %s: decode: %v", method, err)
	}
	if env.Error != nil {
		return env.Error
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(env.Result, out)
}

// readLine reads one newline-terminated line of at most max bytes.
func readLine(r *bufio.Reader, max int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > max {
			return nil, fmt.Errorf("response line over %d bytes", max)
		}
		switch {
		case err == nil:
			return bytes.TrimRight(buf, "\r\n"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case len(buf) > 0 && errors.Is(err, io.EOF):
			return buf, nil
		default:
			return nil, err
		}
	}
}

func decodeCLIError(stderr []byte) *Error {
	var env struct {
		Error *Error `json:"error"`
	}
	if json.Unmarshal(stderr, &env) == nil && env.Error != nil {
		return env.Error
	}
	return nil
}

// run executes herdr with args and decodes `.result` into out.
func (c *Client) run(ctx context.Context, out any, args ...string) error {
	limit := 20 * time.Second
	if len(args) > 0 && args[0] == "worktree" {
		limit = worktreeTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(runCtx, c.Bin, args...)
	cmd.Env = c.env()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("herdr %s: %w", strings.Join(args[:min(2, len(args))], " "), cerr)
		}
		if he := decodeCLIError(stderr.Bytes()); he != nil {
			return he
		}
		return fmt.Errorf("herdr %s: %w: %s", strings.Join(args[:min(2, len(args))], " "), err, strings.TrimSpace(stderr.String()))
	}
	if out == nil {
		return nil
	}
	var env struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		return fmt.Errorf("herdr %s: decode: %v", args[0], err)
	}
	return json.Unmarshal(env.Result, out)
}

// runRaw executes herdr with args and returns stdout as raw text, decoding JSON error envelopes from stderr.
func (c *Client) runRaw(ctx context.Context, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, c.Bin, args...)
	cmd.Env = c.env()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		label := strings.Join(args[:min(2, len(args))], " ")
		if cerr := ctx.Err(); cerr != nil {
			return "", fmt.Errorf("herdr %s: %w", label, cerr)
		}
		if he := decodeCLIError(stderr.Bytes()); he != nil {
			return "", he
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("herdr %s: %w: %s", label, err, msg)
		}
		return "", fmt.Errorf("herdr %s: %w", label, err)
	}
	return stdout.String(), nil
}

func IsNotFound(err error) bool {
	var he *Error
	return errors.As(err, &he) && strings.HasSuffix(he.Code, "not_found")
}

// IsPaneNotFound reports whether herdr rejected a call because its target pane no longer exists.
func IsPaneNotFound(err error) bool {
	return IsErrorCode(err, "pane_not_found")
}

// IsErrorCode reports whether herdr returned the given RPC error code.
func IsErrorCode(err error, code string) bool {
	var he *Error
	return errors.As(err, &he) && he.Code == code
}

// IsBlocked: herdr refused an agent prompt because it takes the agent to be waiting on the user (agent_blocked).
func IsBlocked(err error) bool {
	var he *Error
	return errors.As(err, &he) && he.Code == "agent_blocked"
}

// AgentSession is what an agent integration reported about its session. Source identifies the reporting integration,
// Agent names the agent, and Kind describes Value (for example, kind "id" carries a session ID).
type AgentSession struct {
	Source string `json:"source"`
	Agent  string `json:"agent"`
	Kind   string `json:"kind"`
	Value  string `json:"value"`
}

type Agent struct {
	Agent         string        `json:"agent"`
	AgentSession  *AgentSession `json:"agent_session"`
	Name          string        `json:"name"`
	AgentStatus   string        `json:"agent_status"`
	LaunchPending bool          `json:"launch_pending,omitempty"`
	Cwd           string        `json:"cwd"`
	ForegroundCwd string        `json:"foreground_cwd"`
	PaneID        string        `json:"pane_id"`
	TabID         string        `json:"tab_id"`
	WorkspaceID   string        `json:"workspace_id"`
	RestoreError  string        `json:"restore_error,omitempty"`
	Title         string        `json:"terminal_title_stripped"`
	// RawTitle keeps what the stripped title drops, e.g. the spinner a busy TUI puts in front ("⠸ fix the build").
	RawTitle string            `json:"terminal_title"`
	Tokens   map[string]string `json:"tokens,omitempty"`
}

// Process is one of a pane's foreground processes.
type Process struct {
	PID  int    `json:"pid"`
	Name string `json:"name"`
	// Argv0 is what it was started as: Claude Code renames its process to its version ("2.1.312"), argv0 still says
	// claude; a login shell's starts with "-". herdr 0.9.5 reports Argv instead.
	Argv0 string `json:"argv0"`
	// Argv is its command line, what herdr 0.9.5 reports in place of argv0.
	Argv []string `json:"argv"`
}

type paneProcessInfo struct {
	ShellPID   int       `json:"shell_pid"`
	Foreground []Process `json:"foreground_processes"`
}

func (c *Client) paneProcessInfo(ctx context.Context, pane string) (paneProcessInfo, error) {
	var out struct {
		ProcessInfo paneProcessInfo `json:"process_info"`
	}
	// pane_id, never target: given a target herdr answers for the focused pane.
	if err := c.call(ctx, "pane.process_info", map[string]any{"pane_id": pane}, &out, "pane", "process-info", "--pane", pane); err != nil {
		return paneProcessInfo{}, err
	}
	return out.ProcessInfo, nil
}

// PaneShellProcesses returns a pane's shell PID (0 when herdr does not report one) and its foreground processes.
func (c *Client) PaneShellProcesses(ctx context.Context, pane string) (shellPID int, foreground []Process, err error) {
	info, err := c.paneProcessInfo(ctx, pane)
	return info.ShellPID, info.Foreground, err
}

// PaneForeground returns a pane's foreground processes.
func (c *Client) PaneForeground(ctx context.Context, pane string) ([]Process, error) {
	info, err := c.paneProcessInfo(ctx, pane)
	return info.Foreground, err
}

// PaneShell names the original shell when it is in the process report. A startup command may put a different
// shell in the foreground. Without a shell PID, use the first reported process, the foreground group leader.
func (c *Client) PaneShell(ctx context.Context, pane string) (Process, error) {
	info, err := c.paneProcessInfo(ctx, pane)
	if err != nil {
		return Process{}, err
	}
	if info.ShellPID == 0 && len(info.Foreground) > 0 {
		return info.Foreground[0], nil
	}
	for _, p := range info.Foreground {
		if p.PID == info.ShellPID {
			return p, nil
		}
	}
	return Process{}, nil
}

// PaneProcesses returns the pids of a pane's foreground processes, Claude Code's own first (claudeRank). herdr lists
// the foreground group's leader first: a wrapper when the launcher runs claude under one ("<wrapper> run -- <claude
// arguments>"), and the port scan takes the first pid for the agent itself, whose own listeners are no server it runs
// (node ports.go).
func (c *Client) PaneProcesses(ctx context.Context, pane string) ([]int, error) {
	procs, err := c.PaneForeground(ctx, pane)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(procs, func(a, b Process) int { return claudeRank(a) - claudeRank(b) })
	pids := make([]int, len(procs))
	for i, p := range procs {
		pids[i] = p.PID
	}
	return pids, nil
}

// claudeRank is how surely p is Claude Code itself, 0 surest: a process named after a version, as Claude Code names
// itself ("2.1.312"); then one whose name or program file says claude, not a folder on the way to it (a wrapper may
// live in one named after claude); then anything else.
func claudeRank(p Process) int {
	if versionName(p.Name) {
		return 0
	}
	started := p.Argv0
	if started == "" && len(p.Argv) > 0 {
		started = p.Argv[0]
	}
	if strings.Contains(p.Name, "claude") || strings.Contains(filepath.Base(started), "claude") {
		return 1
	}
	return 2
}

// versionName: name is a version number, three or more dot-separated runs of digits ("2.1.312").
func versionName(name string) bool {
	parts := strings.Split(name, ".")
	if len(parts) < 3 {
		return false
	}
	for _, part := range parts {
		if part == "" || strings.Trim(part, "0123456789") != "" {
			return false
		}
	}
	return true
}

func (a Agent) SessionID() string {
	if a.AgentSession != nil && a.AgentSession.Kind == "id" {
		return a.AgentSession.Value
	}
	return ""
}

// Version is the running server's version (ServerVersion), else the CLI's (`herdr --version`).
func (c *Client) Version(ctx context.Context) string {
	if v := c.ServerVersion(ctx); v != "" {
		return v
	}
	out, err := exec.CommandContext(ctx, c.Bin, "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "herdr"))
}

// ServerVersion is the version the server on c's socket answers ping with ("0.9.5"), "" when it does not answer or
// names none. It never falls back to the CLI's: a binary upgraded in place says the new version while the server that
// was started from the old one still runs.
func (c *Client) ServerVersion(ctx context.Context) string {
	var pong struct {
		Version string `json:"version"`
	}
	if c.rpc(ctx, "ping", nil, &pong) != nil {
		return ""
	}
	return pong.Version
}

func (c *Client) Agents(ctx context.Context) ([]Agent, error) {
	var res struct {
		Agents []Agent `json:"agents"`
	}
	err := c.call(ctx, "agent.list", nil, &res, "agent", "list")
	return res.Agents, err
}

func (c *Client) AgentGet(ctx context.Context, target string) (*Agent, error) {
	var res struct {
		Agent Agent `json:"agent"`
	}
	if err := c.call(ctx, "agent.get", map[string]any{"target": target}, &res, "agent", "get", target); err != nil {
		return nil, err
	}
	return &res.Agent, nil
}

// PaneGet reads the pane record, including restore errors omitted by agent.get.
func (c *Client) PaneGet(ctx context.Context, id string) (*Agent, error) {
	var res struct {
		Pane Agent `json:"pane"`
	}
	if err := c.call(ctx, "pane.get", map[string]any{"pane_id": id}, &res, "pane", "get", id); err != nil {
		return nil, err
	}
	return &res.Pane, nil
}

type Workspace struct {
	ID       string `json:"workspace_id"`
	Label    string `json:"label"`
	Number   int    `json:"number"`
	Cwd      string `json:"cwd,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Focused  bool   `json:"focused,omitempty"`
	Worktree *struct {
		RepoRoot         string `json:"repo_root"`
		CheckoutPath     string `json:"checkout_path"`
		IsLinkedWorktree bool   `json:"is_linked_worktree"`
	} `json:"worktree,omitempty"`
}

type Tab struct {
	ID          string `json:"tab_id"`
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
	Number      int    `json:"number"`
	Focused     bool   `json:"focused,omitempty"`
}

// Snapshot is the whole live layout: workspaces, tabs, panes, agents and focus.
type Snapshot struct {
	// InventoryIncomplete means a successful reply omitted the pane or agent inventory
	// (or a list needed to reconstruct it). Display callers can still use its fields,
	// but destructive callers must not treat missing data as confirmed absence.
	InventoryIncomplete bool        `json:"-"`
	Workspaces          []Workspace `json:"workspaces"`
	Tabs                []Tab       `json:"tabs"`
	Agents              []Agent     `json:"agents"`
	// Panes is every pane, agent or not (agent empty): where agents herdr does not detect, such as a compatible CLI, are found.
	Panes []Agent `json:"panes"`
	// Layouts are the tabs' split layouts: where each pane sits in its tab (layout.go).
	Layouts []TabLayout `json:"layouts"`
	// FocusedWorkspaceID, FocusedTabID and FocusedPaneID are what herdr shows now, shared by every client of the
	// session (empty from a herdr that does not say).
	FocusedWorkspaceID string `json:"focused_workspace_id"`
	FocusedTabID       string `json:"focused_tab_id"`
	FocusedPaneID      string `json:"focused_pane_id"`
}

func (c *Client) Workspaces(ctx context.Context) ([]Workspace, error) {
	var res struct {
		Workspaces []Workspace `json:"workspaces"`
	}
	err := c.call(ctx, "workspace.list", nil, &res, "workspace", "list")
	return res.Workspaces, err
}

type Created struct {
	Workspace *Workspace `json:"workspace"`
	Tab       struct {
		ID string `json:"tab_id"`
	} `json:"tab"`
	RootPane struct {
		ID string `json:"pane_id"`
	} `json:"root_pane"`
}

// WorkspaceCreate opens a workspace in cwd without moving the computer's focus; env ("KEY=VALUE") is added to the
// environment its first pane's shell starts with.
func (c *Client) WorkspaceCreate(ctx context.Context, cwd, label string, env ...string) (*Created, error) {
	return c.createWithEnv(ctx, "workspace.create", map[string]any{"cwd": cwd, "label": label, "focus": false},
		[]string{"workspace", "create", "--cwd", cwd, "--label", label, "--no-focus"}, env)
}

// createWithEnv is workspace.create / tab.create with env ("KEY=VALUE", herdr's `env` object and `--env`). A herdr
// that refuses the request because it has no `env` (one before environment support) is asked again without it: the
// shell then starts without those variables, as before, rather than no terminal opening.
func (c *Client) createWithEnv(ctx context.Context, method string, params map[string]any, cli []string, env []string) (*Created, error) {
	vars := map[string]string{}
	var flags []string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			vars[k] = v
			flags = append(flags, "--env", kv)
		}
	}
	var res Created
	if len(vars) == 0 {
		err := c.call(ctx, method, params, &res, cli...)
		return &res, err
	}
	with := map[string]any{"env": vars}
	for k, v := range params {
		with[k] = v
	}
	err := c.call(ctx, method, with, &res, append(slices.Clone(cli), flags...)...)
	if err == nil || !envRefused(err) {
		return &res, err
	}
	res = Created{}
	err = c.call(ctx, method, params, &res, cli...)
	return &res, err
}

// envRefused: herdr answered that it does not take the request as given (an unknown `env` field or `--env` flag),
// so nothing was created.
func envRefused(err error) bool {
	var he *Error
	if errors.As(err, &he) {
		return strings.Contains(strings.ToLower(he.Code+" "+he.Message), "env") ||
			strings.Contains(strings.ToLower(he.Message), "unknown field")
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "--env") || strings.Contains(msg, "unexpected argument")
}

// WorktreeCreated is what worktree.create opened: the new workspace (with its first tab and pane) and the checkout.
type WorktreeCreated struct {
	Created
	Worktree struct {
		Path   string `json:"path"`
		Branch string `json:"branch"`
	} `json:"worktree"`
}

// WorktreeCreate has herdr make a Git worktree checkout at path (an absolute path) from the repository of a workspace
// and open it as a workspace grouped under that one, without moving the computer's focus. An existing local branch is
// checked out; any other name becomes a new branch from base when given, else from the workspace's HEAD. herdr never forces anything: a branch
// checked out elsewhere, or a path git refuses, is an error.
func (c *Client) WorktreeCreate(ctx context.Context, workspace, branch, path string, base ...string) (*WorktreeCreated, error) {
	params := map[string]any{"workspace_id": workspace, "branch": branch, "path": path, "focus": false}
	args := []string{"worktree", "create", "--workspace", workspace, "--branch", branch, "--path", path}
	if len(base) > 0 && base[0] != "" {
		params["base"] = base[0]
		args = append(args, "--base", base[0])
	}
	var res WorktreeCreated
	err := c.call(ctx, "worktree.create", params, &res, append(args, "--no-focus")...)
	return &res, err
}

// WorktreeCreateFromCwd is WorktreeCreate from a main checkout that has no open workspace.
func (c *Client) WorktreeCreateFromCwd(ctx context.Context, cwd, branch, path string, base ...string) (*WorktreeCreated, error) {
	params := map[string]any{"cwd": cwd, "branch": branch, "path": path, "focus": false}
	args := []string{"worktree", "create", "--cwd", cwd, "--branch", branch, "--path", path}
	if len(base) > 0 && base[0] != "" {
		params["base"] = base[0]
		args = append(args, "--base", base[0])
	}
	var res WorktreeCreated
	err := c.call(ctx, "worktree.create", params, &res, append(args, "--no-focus")...)
	return &res, err
}

// TabCreate opens a tab in a workspace without moving the computer's focus; env ("KEY=VALUE") is added to the
// environment its shell starts with.
func (c *Client) TabCreate(ctx context.Context, workspace, cwd, label string, env ...string) (*Created, error) {
	return c.createWithEnv(ctx, "tab.create", map[string]any{"workspace_id": workspace, "cwd": cwd, "label": label, "focus": false},
		[]string{"tab", "create", "--workspace", workspace, "--cwd", cwd, "--label", label, "--no-focus"}, env)
}

func (c *Client) TabRename(ctx context.Context, tab, label string) error {
	return c.call(ctx, "tab.rename", map[string]any{"tab_id": tab, "label": label}, nil, "tab", "rename", tab, label)
}

func (c *Client) WorkspaceRename(ctx context.Context, workspace, label string) error {
	return c.call(ctx, "workspace.rename", map[string]any{"workspace_id": workspace, "label": label}, nil,
		"workspace", "rename", workspace, label)
}

func (c *Client) WorkspaceClose(ctx context.Context, workspace string) error {
	return c.call(ctx, "workspace.close", map[string]any{"workspace_id": workspace}, nil, "workspace", "close", workspace)
}

func (c *Client) WorktreeRemove(ctx context.Context, workspace string, force bool) error {
	args := []string{"worktree", "remove", "--workspace", workspace}
	if force {
		args = append(args, "--force")
	}
	return c.call(ctx, "worktree.remove", map[string]any{"workspace_id": workspace, "force": force}, nil, args...)
}

func (c *Client) TabClose(ctx context.Context, tab string) error {
	return c.call(ctx, "tab.close", map[string]any{"tab_id": tab}, nil, "tab", "close", tab)
}

func (c *Client) PaneClose(ctx context.Context, pane string) error {
	return c.call(ctx, "pane.close", map[string]any{"pane_id": pane}, nil, "pane", "close", pane)
}

// PaneCloseIf pins the close connection before the final check. A server
// replacement between the check and the write cannot receive the close.
// Attempted is true once the request may have reached the original server.
func (c *Client) PaneCloseIf(ctx context.Context, pane string, check func() bool) (attempted bool, err error) {
	if c.Socket == "" {
		return false, errNoSocket
	}
	ctx, cancel := context.WithTimeout(ctx, timeoutOf("session.snapshot")+timeoutOf("pane.close"))
	defer cancel()
	conn, err := dialSocket(ctx, c.Socket)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	if !check() || ctx.Err() != nil {
		return false, nil
	}
	return true, c.rpcConn(ctx, conn, "pane.close", map[string]any{"pane_id": pane}, nil)
}

// PaneSplit splits a pane (direction "right" or "down") without moving the computer's focus, the new pane starting
// in cwd (the host's choice when empty). It returns the new pane's id.
func (c *Client) PaneSplit(ctx context.Context, pane, direction, cwd string) (string, error) {
	var res struct {
		Pane struct {
			ID string `json:"pane_id"`
		} `json:"pane"`
	}
	params := map[string]any{"target_pane_id": pane, "direction": direction, "focus": false}
	cli := []string{"pane", "split", pane, "--direction", direction, "--no-focus"}
	if cwd != "" {
		params["cwd"] = cwd
		cli = append(cli, "--cwd", cwd)
	}
	if err := c.call(ctx, "pane.split", params, &res, cli...); err != nil {
		return "", err
	}
	return res.Pane.ID, nil
}

// TabPanes counts the panes in a tab (a split tab holds more than the agent's own).
func (c *Client) TabPanes(ctx context.Context, workspace, tab string) (int, error) {
	var res struct {
		Panes []struct {
			TabID string `json:"tab_id"`
		} `json:"panes"`
	}
	if err := c.call(ctx, "pane.list", map[string]any{"workspace_id": workspace}, &res, "pane", "list", "--workspace", workspace); err != nil {
		return 0, err
	}
	n := 0
	for _, p := range res.Panes {
		if p.TabID == tab {
			n++
		}
	}
	return n, nil
}

// PaneRun types command and presses enter.
func (c *Client) PaneRun(ctx context.Context, pane, command string) error {
	return c.call(ctx, "pane.send_input", map[string]any{"pane_id": pane, "text": command, "keys": []string{"Enter"}}, nil,
		"pane", "run", pane, command)
}

// PaneRead reads a pane as plain text. source is visible, recent, recent-unwrapped (the CLI's spelling) or detection.
func (c *Client) PaneRead(ctx context.Context, pane, source string, lines int) (string, error) {
	return c.paneRead(ctx, pane, source, lines, false)
}

// PaneReadANSI reads a pane with its colors and styles (SGR escapes kept): what tells grey text from typed text.
func (c *Client) PaneReadANSI(ctx context.Context, pane, source string, lines int) (string, error) {
	return c.paneRead(ctx, pane, source, lines, true)
}

func (c *Client) paneRead(ctx context.Context, pane, source string, lines int, ansi bool) (string, error) {
	var res struct {
		Read struct {
			Text string `json:"text"`
		} `json:"read"`
	}
	params := map[string]any{"pane_id": pane, "source": strings.ReplaceAll(source, "-", "_"), "lines": lines}
	if ansi {
		params["format"] = "ansi"
		params["strip_ansi"] = false
	}
	err := c.rpc(ctx, "pane.read", params, &res)
	if err == nil {
		c.noServer.reset()
		return res.Read.Text, nil
	}
	if !fallback(err) {
		return "", err
	}
	noSocket := errors.Is(err, errNoSocket)
	if noSocket {
		if last := c.noServer.skip(c.clock()); last != nil {
			return "", last
		}
	}
	args := []string{"pane", "read", pane, "--source", source, "--lines", fmt.Sprint(lines)}
	if ansi {
		args = append(args, "--format", "ansi")
	}
	text, err := c.runRaw(ctx, args...)
	if err == nil {
		c.noServer.reset()
		return text, nil
	}
	if noSocket && serverNotRunning(err) {
		c.noServer.failed(err, c.clock())
	}
	return "", err
}

func (c *Client) PaneSendText(ctx context.Context, pane, text string) error {
	return c.call(ctx, "pane.send_text", map[string]any{"pane_id": pane, "text": text}, nil, "pane", "send-text", pane, text)
}

func (c *Client) PaneSendKeys(ctx context.Context, pane string, keys ...string) error {
	return c.call(ctx, "pane.send_keys", map[string]any{"pane_id": pane, "keys": keys}, nil, append([]string{"pane", "send-keys", pane}, keys...)...)
}

func (c *Client) AgentPrompt(ctx context.Context, target, text string) error {
	return c.call(ctx, "agent.prompt", map[string]any{"target": target, "text": text}, nil, "agent", "prompt", target, text)
}

func (c *Client) AgentRename(ctx context.Context, target, name string) error {
	return c.call(ctx, "agent.rename", map[string]any{"target": target, "name": name}, nil, "agent", "rename", target, name)
}

// Subscription is one entry of events.subscribe: {"type": "pane.created"}, or per pane
// {"type": "pane.agent_status_changed", "pane_id": "w1:p2"}.
type Subscription map[string]string

// SubscriptionStarted is the event Subscribe reports first, when herdr has accepted the subscriptions.
const SubscriptionStarted = "subscription_started"

// Event is one pushed event: its kind and payload. herdr 0.9 names kinds as its subscriptions do
// ("pane.agent_status_changed"); older ones with underscores ("pane_agent_status_changed").
type Event struct {
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

// Subscribe keeps one events.subscribe stream open, calling fn for each event, until ctx ends or herdr closes the
// stream (it drops subscribers that fall behind), and returns why it stopped. The first event is
// SubscriptionStarted, once herdr accepted the subscriptions. A connection takes one subscribe
// call — a second is silently ignored — so a changed set of subscriptions needs a new call.
func (c *Client) Subscribe(ctx context.Context, subs []Subscription, fn func(Event)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.Socket == "" {
		return errNoSocket
	}
	dctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	conn, err := dialSocket(dctx, c.Socket)
	cancel()
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return fmt.Errorf("%w: %w", errNoSocket, err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	req, err := json.Marshal(map[string]any{"id": "persona:events", "method": "events.subscribe",
		"params": map[string]any{"subscriptions": subs}})
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(rpcTimeout))
	if _, err := conn.Write(append(req, '\n')); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return err
	}
	r := bufio.NewReaderSize(conn, 64<<10)
	line, err := readLine(r, maxLine)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return fmt.Errorf("herdr events.subscribe: %w", err)
	}
	if err := decodeResponse("events.subscribe", line, nil); err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Time{})
	fn(Event{Event: SubscriptionStarted})
	for {
		line, err := readLine(r, maxLine)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("herdr events: %w", err)
		}
		var ev struct {
			Event
			Error *Error `json:"error"`
		}
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		if ev.Error != nil { // events_lost: herdr gave up on us
			return ev.Error
		}
		if ev.Event.Event != "" {
			fn(ev.Event)
		}
	}
}

// PaneReportMetadata reports metadata tokens for a pane (e.g. todo tokens).
// tokens contains keys to set (value != nil) and keys to clear (value == nil).
func (c *Client) PaneReportMetadata(ctx context.Context, paneID, source string, tokens map[string]*string) error {
	params := map[string]any{
		"pane_id": paneID,
		"source":  source,
		"tokens":  tokens,
	}
	cliArgs := []string{"pane", "report-metadata", paneID, "--source", source}
	keys := make([]string, 0, len(tokens))
	for k := range tokens {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v := tokens[k]; v != nil {
			cliArgs = append(cliArgs, "--token", fmt.Sprintf("%s=%s", k, *v))
		} else {
			cliArgs = append(cliArgs, "--clear-token", k)
		}
	}
	return c.call(ctx, "pane.report_metadata", params, nil, cliArgs...)
}

// PaneReportResume tells herdr how to resume the pane's agent after a server restart: argv replaces herdr's
// built-in resume command (`claude --resume <id>`) for this pane. When herdr already detects the agent process in
// the pane (Claude, Codex, pi…), pane.report_agent_session accepts resume_argv without claiming lifecycle authority,
// so herdr's own screen and OSC detection continues to decide agent_status; pane.clear_agent_authority drops any stale
// authority an older node left for source without clearing another integration's (such as herdr:pi). Only when herdr
// rejects the session report with resume_not_accepted (an agent process herdr does not detect natively, such as a
// compatible CLI) does it claim the pane with pane.report_agent first. herdr types argv into the restored pane's
// shell, quoting elements that need it; no element may contain an apostrophe. herdr before 0.9.2 answers ok and drops
// resume_argv: callers check ServerVersion first (node/herdrresume.go herdrDropsResume).
func (c *Client) PaneReportResume(ctx context.Context, pane, source, agent, sessionID string, argv []string) error {
	seq := ReportSeq()
	_ = c.rpc(ctx, "pane.clear_agent_authority", map[string]any{
		"pane_id": pane, "source": source, "seq": seq,
	}, nil)
	err := c.rpc(ctx, "pane.report_agent_session", map[string]any{
		"pane_id": pane, "source": source, "agent": agent, "seq": seq + 1,
		"agent_session_id": sessionID, "resume_argv": argv,
	}, nil)
	var he *Error
	if errors.As(err, &he) && he.Code == "resume_not_accepted" {
		if rerr := c.rpc(ctx, "pane.report_agent", map[string]any{
			"pane_id": pane, "source": source, "agent": agent, "state": "idle", "seq": seq + 2,
		}, nil); rerr != nil {
			return rerr
		}
		return c.rpc(ctx, "pane.report_agent_session", map[string]any{
			"pane_id": pane, "source": source, "agent": agent, "seq": seq + 3,
			"agent_session_id": sessionID, "resume_argv": argv,
		}, nil)
	}
	return err
}

// ServerID names the server instance listening on c's socket: every server start (a restart, a live handoff, an
// upgrade) binds the socket anew, so its modification time changes. "" when there is no socket. A reporter compares it
// to the one it reported to: state a server keeps only in memory (or an older herdr ignored, such as resume_argv
// before 0.9.2) has to be reported again to a new one.
func (c *Client) ServerID() string {
	if c.Socket == "" {
		return ""
	}
	fi, err := os.Stat(c.Socket)
	if err != nil {
		return ""
	}
	return strconv.FormatInt(fi.ModTime().UnixNano(), 10)
}

// ReportSeq orders a reporter's reports (herdr drops one older than the last it took); tests fix it.
var ReportSeq = func() int64 { return time.Now().UnixNano() }

// Panes lists panes, including panes with no detected agent. An empty workspace lists all panes.
func (c *Client) Panes(ctx context.Context, workspace string) ([]Agent, error) {
	var res struct {
		Panes []Agent `json:"panes"`
	}
	params := map[string]any{}
	args := []string{"pane", "list"}
	if workspace != "" {
		params["workspace_id"] = workspace
		args = append(args, "--workspace", workspace)
	}
	err := c.call(ctx, "pane.list", params, &res, args...)
	return res.Panes, err
}

// PaneCount is how many panes the server has, in every workspace (socket only: no CLI fallback, which could reach
// another server).
func (c *Client) PaneCount(ctx context.Context) (int, error) {
	var res struct {
		Panes []json.RawMessage `json:"panes"`
	}
	if err := c.rpc(ctx, "pane.list", map[string]any{}, &res); err != nil {
		return 0, err
	}
	return len(res.Panes), nil
}

// ServerStop stops the server listening on c's socket (socket only, like PaneCount).
func (c *Client) ServerStop(ctx context.Context) error {
	return c.rpc(ctx, "server.stop", map[string]any{}, nil)
}
