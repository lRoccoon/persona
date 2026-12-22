package node

import (
	"context"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// localServices gives a manager session the local protocols. The listeners
// and the authority to change them stay with the process that started them.
type localServices struct {
	runtime *RuntimeHost
	hooks   *hookDispatch
}

func (o *socketOwner) startLocal(ctx context.Context, config LocalConfig, rh *RuntimeHost, offline *standby, logf func(string, ...any)) (*localServices, func()) {
	o.setLogf(logf)
	ctx, cancel := context.WithCancel(ctx)
	wake := make(chan struct{}, 1)
	lastErr := make(map[string]string)
	check := func(path string, hook bool) {
		before := o.binding(path)
		reason, err := o.checkReason(ctx, path, hook, 0)
		switch {
		case err != nil && ctx.Err() == nil:
			if msg := err.Error(); lastErr[path] != msg {
				lastErr[path] = msg
				logf("check socket %s: %v", path, err)
			}
		case err == nil:
			delete(lastErr, path)
			if o.binding(path) != before {
				if reason != "" {
					logf("socket %s %s, re-creating", path, reason)
				}
				logf("listening on %s", path)
			}
		}
	}
	if config.AttachPath != "" && o.hasEndpoint(config.AttachPath) {
		check(config.AttachPath, false)
	}
	check(config.HookPath, true)
	check(config.RuntimePath, false)
	rh.start(ctx, wake)
	hooks := &hookDispatch{offline: offline, started: make(chan struct{}), refresh: func(ctx context.Context, n *Node) {
		refreshReadonlySocket(ctx, n, o, config.HookPath)
	}}
	var workers sync.WaitGroup
	workers.Go(func() {
		if offline == nil {
			select {
			case <-ctx.Done():
				return
			case <-hooks.started: // a standalone can answer as soon as its one session is ready
			}
		}
		o.serve(ctx, config.HookPath, logf, func() {
			clearRestartMark()
			if _, err := ensureLaunchKey(filepath.Join(config.DataDir, "launch.key")); err != nil {
				logf("launch key: %v", err)
			}
		}, func(c net.Conn, binding *socketBinding) { hooks.accept(ctx, c, binding) })
	})
	workers.Go(func() {
		o.serve(ctx, config.RuntimePath, logf, rh.startAutoCompanions, func(c net.Conn, _ *socketBinding) {
			rh.bgWG.Go(func() { rh.serve(ctx, c) })
		})
	})
	workers.Go(func() {
		tick := time.NewTicker(socketCheckEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if config.AttachPath != "" && o.hasEndpoint(config.AttachPath) {
					check(config.AttachPath, false)
				}
				check(config.HookPath, true)
			case <-wake:
			}
			select { // a periodic and an early runtime check can share one check
			case <-wake:
			default:
			}
			check(config.RuntimePath, false)
		}
	})
	return &localServices{runtime: rh, hooks: hooks}, func() {
		cancel()
		workers.Wait()
		hooks.offlineCalls.Wait()
		rh.stop()
	}
}

type hookSession struct {
	ctx      context.Context
	replayed <-chan struct{}
	handle   func(context.Context, net.Conn, *socketBinding)
}

type hookDispatch struct {
	mu           sync.Mutex
	offline      *standby
	online       sessionexec.ConnectionRef[*hookSession]
	offlineCalls sync.WaitGroup // counted under mu before an online session seals the spool
	started      chan struct{}  // standalone's first handler is ready
	refresh      func(context.Context, *Node)
}

func (d *hookDispatch) accept(ctx context.Context, c net.Conn, binding *socketBinding) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if session := d.online.Load(); session != nil && session.ctx.Err() == nil {
		go session.serve(c, binding)
	} else if d.offline != nil {
		d.offlineCalls.Go(func() { d.offline.serve(ctx, c) })
	} else {
		_ = c.Close()
	}
}

func (s *hookSession) serve(c net.Conn, binding *socketBinding) {
	if s.replayed != nil {
		select {
		case <-s.replayed:
		case <-s.ctx.Done():
			_ = c.Close()
			return
		}
	}
	s.handle(s.ctx, c, binding)
}

// activate seals offline admission and waits for accepted standby calls to
// finish writing the spool before starting the replay. New connections select
// this session once. If it ends, its requests keep its cancellation and peer.
func (d *hookDispatch) activate(ctx context.Context, n *Node, start func()) func() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.offlineCalls.Wait()
	start()
	binding := d.online.Bind(&hookSession{ctx: ctx, replayed: n.replayed, handle: n.serveHookConn})
	if d.offline == nil {
		close(d.started)
	}
	d.refresh(ctx, n)
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		binding.Release()
	}
}
