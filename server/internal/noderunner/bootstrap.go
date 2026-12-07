package noderunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/cachewarm"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"golang.org/x/net/http/httpproxy"
)

// Prepared owns one detached launch. Close aborts an incomplete launch; after
// Launch the caller owns the Client. The rendezvous carries no on-disk secrets.
type Prepared struct {
	conn      net.Conn
	dec       *json.Decoder
	cmd       *exec.Cmd
	endpoints runnerproto.Endpoints
	done      chan struct{}
	meta      runnerproto.Metadata
}

// Endpoints returns the local cache/gate addresses announced during bootstrap.
func (p *Prepared) Endpoints() runnerproto.Endpoints { return p.endpoints }

func Prepare(ctx context.Context, binary, dir, logs, conv string, resources runnerproto.Resources) (*Prepared, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	socket, _, err := paths(dir, conv)
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(socket)
	if err = os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	if err = privatePath(root, true); err != nil {
		return nil, err
	}
	// A launch id is unique; never remove a rendezvous owned by another launch.
	ln, err := osproc.Listen("unix", socket+".boot")
	if err != nil {
		return nil, err
	}
	defer ln.Close()
	defer os.Remove(socket + ".boot")
	if err = os.Chmod(socket+".boot", 0600); err != nil {
		return nil, err
	}
	cmd := osproc.RunnerCommand(binary, []string{"runner", "--data-dir", dir, "--log-dir", logs, "--conv", conv, "--bootstrap", socket + ".boot"}, conv)
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	// Capture the child's process identity before starting Wait so a fast exit
	// cannot be reaped and have its PID reused before Identify runs.
	pid := cmd.Process.Pid
	procID := osproc.Identify(pid)
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	abort := func() {
		select {
		case <-done:
			return
		default:
		}
		if procID.Start != "" {
			if procID.StillIs(pid) {
				if err := osproc.StopGroup(pid, true); err != nil {
					_ = cmd.Process.Kill()
				}
			}
		} else {
			_ = cmd.Process.Kill()
		}
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
	}
	// Closing the listener wakes Accept on cancellation or early child exit;
	// no polling or fixed sleep.
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	acceptDone := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-done:
			_ = ln.Close()
		case <-acceptDone:
		}
	}()
	c, err := ln.Accept()
	close(acceptDone)
	<-watchDone
	if err != nil {
		select {
		case <-done:
			// The runner ended before it connected: say how, not only that the listener was closed under Accept.
			return nil, fmt.Errorf("runner bootstrap: the runner exited before connecting (%s): %w", cmd.ProcessState, err)
		default:
		}
		abort()
		return nil, fmt.Errorf("runner bootstrap: %w", err)
	}
	stopConn := context.AfterFunc(ctx, func() { _ = c.Close() })
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(30 * time.Second)
	}
	_ = c.SetDeadline(deadline)
	p := &Prepared{conn: c, dec: json.NewDecoder(io.LimitReader(c, maxFrame)), cmd: cmd, done: done}
	if err = json.NewEncoder(c).Encode(resources); err == nil {
		err = p.dec.Decode(&p.endpoints)
	}
	if !stopConn() && err == nil {
		err = ctx.Err()
		if err == nil {
			err = context.Canceled
		}
	}
	if err != nil {
		p.Close()
		abort()
		return nil, errors.New("runner resources unavailable")
	}
	return p, nil
}
func (p *Prepared) Close() error { return p.conn.Close() }
func (p *Prepared) Launch(ctx context.Context, child runnerproto.Child) (*Client, runnerproto.Metadata, error) {
	defer p.Close()
	stop := context.AfterFunc(ctx, func() { _ = p.conn.Close() })
	defer stop()
	var m runnerproto.Metadata
	err := json.NewEncoder(p.conn).Encode(child)
	if err == nil {
		err = p.dec.Decode(&m)
	}
	if err != nil {
		return nil, m, errors.New("runner child launch failed")
	}
	p.meta = m
	// Commit startup before dialing the persistent control socket. If the caller
	// disappears before this acknowledgement, Run tears down its new child.
	if err = json.NewEncoder(p.conn).Encode(true); err != nil {
		p.Wait()
		return nil, m, errors.New("runner launch acknowledgement failed")
	}
	c, err := Dial(ctx, m, 0)
	if err != nil {
		p.Wait()
	}
	return c, m, err
}

func runBootstrap(ctx context.Context, socket, dir, conv, version string) error {
	c, err := net.DialTimeout("unix", socket, 10*time.Second)
	if err != nil {
		return errors.New("runner rendezvous unavailable")
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	dec := json.NewDecoder(io.LimitReader(c, maxFrame))
	var resources runnerproto.Resources
	if err = dec.Decode(&resources); err != nil {
		return errors.New("invalid runner resources")
	}
	endpoints := runnerproto.Endpoints{}
	var cache *cachewarm.Proxy
	if resources.CacheUpstream != "" {
		cache, err = cachewarm.NewWithProxy(conv, resources.CacheUpstream, resourceProxy(resources.ProxyEnv), log.Printf)
		if err != nil {
			return errors.New("runner cache setup failed")
		}
		defer cache.Close()
		endpoints.CacheBase = cache.BaseURL()
	}
	if resources.GateSocket != "" {
		gate, base, err := newGateForwarder(resources.GateSocket)
		if err != nil {
			return err
		}
		defer gate.Close()
		endpoints.GateBase = base
	}
	if err = json.NewEncoder(c).Encode(endpoints); err != nil {
		return err
	}
	var child runnerproto.Child
	if err = dec.Decode(&child); err != nil {
		return errors.New("invalid runner child")
	}
	o := NewOptions(dir, conv, version, child.Argv)
	o.environment, o.cwd, o.runtime = child.Env, child.Cwd, child.Runtime
	if cache != nil { // a nil *cachewarm.Proxy must stay a nil capability
		o.cache = cache
		o.cachePolicy = resources.CachePolicy
	}
	o.commandLine = child.CommandLine
	o.ready = func(m runnerproto.Metadata) error {
		if err := json.NewEncoder(c).Encode(m); err != nil {
			return err
		}
		var acknowledged bool
		if err := dec.Decode(&acknowledged); err != nil {
			return err
		}
		if !acknowledged {
			return errors.New("runner launch not acknowledged")
		}
		return nil
	}
	return Run(ctx, o)
}

func resourceProxy(env map[string]string) func(*http.Request) (*url.URL, error) {
	value := func(lower, upper string) string {
		if v := strings.TrimSpace(env[lower]); v != "" {
			return v
		}
		return strings.TrimSpace(env[upper])
	}
	all := value("all_proxy", "ALL_PROXY")
	h, s := value("http_proxy", "HTTP_PROXY"), value("https_proxy", "HTTPS_PROXY")
	noProxy := value("no_proxy", "NO_PROXY")
	base := (&httpproxy.Config{HTTPProxy: h, HTTPSProxy: s, NoProxy: noProxy}).ProxyFunc()
	var allBase func(*url.URL) (*url.URL, error)
	if all != "" {
		allBase = (&httpproxy.Config{HTTPProxy: all, HTTPSProxy: all, NoProxy: noProxy}).ProxyFunc()
	}
	return func(r *http.Request) (*url.URL, error) {
		if r == nil || r.URL == nil {
			return nil, nil
		}
		p, err := base(r.URL)
		if err != nil || p != nil {
			return p, err
		}
		if allBase != nil {
			return allBase(r.URL)
		}
		return nil, nil
	}
}

// A conversation's cache proxy is the host's optional cache capability.
var _ cacheCapability = (*cachewarm.Proxy)(nil)

func applyCache(p cacheCapability, data []byte) error {
	var control runnerproto.CacheControl
	if json.Unmarshal(data, &control) != nil {
		return errors.New("invalid cache control")
	}
	switch control.Action {
	case "input":
		p.Input()
	case "confirm":
		p.Confirm(control.Message)
	case "forget":
		p.Forget()
	case "tick":
		p.Tick(context.Background(), control.Now, control.Policy, control.Idle)
	case "close-listener":
		p.CloseListener()
	default:
		return errors.New("invalid cache action")
	}
	return nil
}

// Wait joins the launcher and removes only this launch's stale rendezvous after
// its exact runner identity is gone. A crashed runner must not block resume.
func (p *Prepared) Wait() {
	m := p.meta
	// This is a newly launched process owned by this adapter, never an adopted
	// runner. A lost control stream must not leave a second writer after resume.
	if m.ChildPID > 1 && m.ChildStartTime != "" && (osproc.ProcIdentity{Start: m.ChildStartTime}).StillIs(m.ChildPID) {
		_ = osproc.StopSession(m.ChildPID, true)
	}
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		return
	}
	if m.PID < 2 || (osproc.ProcIdentity{Start: m.StartTime}).StillIs(m.PID) {
		return
	}
	// Names share the socket's directory (conventional run/runners root or the deterministic short mirror).
	root := filepath.Dir(m.Socket)
	meta := filepath.Join(root, m.Conv+".json")
	current, err := ReadMetadata(meta)
	if err != nil || current.PID != m.PID || current.StartTime != m.StartTime {
		return
	}
	_ = os.Remove(m.Socket)
	_ = os.Remove(meta)
	_ = os.RemoveAll(filepath.Join(root, m.Conv+".events"))
	_ = os.Remove(filepath.Join(root, m.Conv+".ended"))
	_ = os.Remove(filepath.Join(root, m.Conv+".gate"))
	_ = os.Remove(m.Socket + ".boot")
}
