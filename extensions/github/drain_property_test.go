package main

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/github/internal/page"
	"github.com/nwverse/persona-extensions/extensions/github/internal/proto"
	"github.com/nwverse/persona-extensions/extensions/github/internal/serve"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// propConnector is both a write entry and the poller loop: serve injects the shared gate through
// WithWorkGate, and Watch admits one round per poll exactly like the production connector.
type propConnector struct {
	gate connector.WorkGate

	writeActive atomic.Int32
	writeEnter  chan struct{}
	writeRel    chan struct{}

	pollActive atomic.Int32
	polls      atomic.Int64
	pollMu     sync.Mutex
	pollRel    chan struct{}
}

func newPropConnector() *propConnector {
	return &propConnector{
		writeEnter: make(chan struct{}, 16),
		writeRel:   make(chan struct{}),
		pollRel:    make(chan struct{}),
	}
}

func (p *propConnector) ID() string   { return "github" }
func (p *propConnector) Name() string { return "GitHub" }
func (p *propConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{
		connector.CapActions, connector.CapEvents,
	}}
}
func (p *propConnector) Actions() []proto.Tool { return nil }
func (p *propConnector) Describe(context.Context, string, json.RawMessage) (connector.Action, string, error) {
	return connector.Action{}, "", nil
}
func (p *propConnector) Do(_ context.Context, _ string, _ json.RawMessage) (connector.WriteResult, error) {
	p.writeActive.Add(1)
	defer p.writeActive.Add(-1)
	select {
	case p.writeEnter <- struct{}{}:
	default:
	}
	<-p.writeRel
	return connector.WriteResult{Text: "ok"}, nil
}

func (p *propConnector) WithWorkGate(g connector.WorkGate) { p.gate = g }

func (p *propConnector) Watch(ctx context.Context, _ func(connector.Scope)) error {
	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()
	for {
		finish, ok := p.gate.Begin()
		if ok {
			p.polls.Add(1)
			p.pollActive.Add(1)
			p.pollMu.Lock()
			rel := p.pollRel
			p.pollMu.Unlock()
			select {
			case <-rel:
			case <-ctx.Done():
				p.pollActive.Add(-1)
				finish()
				return nil
			}
			p.pollActive.Add(-1)
			finish()
		}
		timer.Reset(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
	}
}

func (p *propConnector) releaseWrite() {
	close(p.writeRel)
	p.writeRel = make(chan struct{})
}

func (p *propConnector) releasePoll() {
	p.pollMu.Lock()
	rel := p.pollRel
	p.pollRel = make(chan struct{})
	p.pollMu.Unlock()
	close(rel)
}

// TestDrainPropertyAcrossAllWork interleaves connector writes, page writes and poll rounds under random
// drain/resume sequences. SafeToCutover may be reported only while none of the three is in flight, and a paused
// program starts no new write or poll.
func TestDrainPropertyAcrossAllWork(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		synctest.Test(t, func(t *testing.T) {
			conn := newPropConnector()
			ui := newGatedPage()
			app := &app{page: ui}

			prog := serve.Program("github", "1.0.0", nil,
				func(serve.Init, connector.Secrets) (connector.Connector, error) { return conn, nil },
				&app.drain)
			prog.UI = map[string]ext.Page{page.ID: {Action: app.action}}

			init := &ext.Init{InitializeParams: wire.InitializeParams{
				Hub:       wire.HubInfo{Capabilities: []string{wire.HubCapabilityExtensionDrain}},
				Extension: &wire.ExtensionInfo{ID: "github"},
			}}
			if _, err := prog.Init(t.Context(), init, nil); err != nil {
				t.Fatal(err)
			}

			handler := prog.Namespaces[serve.Namespace]
			pageAction := prog.UI[page.ID].Action
			drain := app.drain.Handler()

			var paused bool
			var connDone, pageDone chan struct{}
			var connRunning, pageRunning bool
			requestID := 0

			assertReceipt := func() {
				res, err := drain(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus})
				if err != nil {
					t.Fatalf("status: %v", err)
				}
				busy := conn.writeActive.Load() > 0 || ui.inflight.Load() > 0 || conn.pollActive.Load() > 0
				if busy && res.SafeToCutover {
					t.Fatalf("safe while work in flight: %+v write=%d page=%d poll=%d",
						res, conn.writeActive.Load(), ui.inflight.Load(), conn.pollActive.Load())
				}
				if !busy && !res.SafeToCutover {
					t.Fatalf("not safe while idle: %+v", res)
				}
			}
			advance := func() {
				<-time.After(61 * time.Millisecond)
				synctest.Wait()
			}

			for step := 0; step < 120; step++ {
				switch rapid.IntRange(0, 7).Draw(rt, "op") {
				case 0: // start a connector write
					if connRunning {
						break
					}
					requestID++
					id := requestID
					params := json.RawMessage(`{"request_id":"req-` + itoa(id) +
						`","name":"github_comment","args":{"repo":"o/r","number":1,"body":"hi"}}`)
					startedWhilePaused := paused
					connDone = make(chan struct{})
					connRunning = true
					go func() {
						defer close(connDone)
						_, err := handler(context.Background(), serve.MDo, params)
						// Admission happened before the pause: it may finish after drain; one admitted while
						// paused must be refused at once.
						if startedWhilePaused && err == nil {
							t.Error("connector write admitted while paused")
						}
					}()
					if startedWhilePaused {
						<-connDone
						connRunning = false
					} else {
						select {
						case <-conn.writeEnter:
						case <-time.After(time.Second):
							t.Fatal("connector write did not start")
						}
					}
				case 1: // finish a connector write
					if !connRunning {
						break
					}
					conn.releaseWrite()
					<-connDone
					connRunning = false
				case 2: // start a page write
					if pageRunning {
						break
					}
					startedWhilePaused := paused
					pageDone = make(chan struct{})
					pageRunning = true
					go func() {
						defer close(pageDone)
						_, err := pageAction(context.Background(), &ext.UIRequest{})
						if startedWhilePaused && err == nil {
							t.Error("page action admitted while paused")
						}
					}()
					if startedWhilePaused {
						<-pageDone
						pageRunning = false
					} else {
						ui.waitEntered(t)
					}
				case 3: // finish a page write
					if !pageRunning {
						break
					}
					ui.releaseOne()
					<-pageDone
					pageRunning = false
				case 4: // drain
					res, err := drain(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
					if err != nil {
						t.Fatal(err)
					}
					paused = true
					if res.Drained && conn.writeActive.Load() == 0 &&
						ui.inflight.Load() == 0 && conn.pollActive.Load() == 0 {
						// idle: Drained true is the expected paused-and-idle receipt
						_ = res
					}
				case 5: // resume
					res, err := drain(t.Context(), wire.DrainParams{Action: wire.DrainActionResume})
					if err != nil || !res.Resumed {
						t.Fatalf("resume: %+v, %v", res, err)
					}
					paused = false
				case 6: // advance the poll timer: no new round may start while paused
					before := conn.polls.Load()
					advance()
					if paused && conn.polls.Load() != before {
						t.Fatal("poll started while paused")
					}
				case 7: // release an in-flight poll, or let the timer try the next round
					if conn.pollActive.Load() > 0 {
						conn.releasePoll()
						advance()
					} else {
						advance()
					}
				}
				synctest.Wait()
				assertReceipt()
			}

			if connRunning {
				conn.releaseWrite()
				<-connDone
			}
			if pageRunning {
				ui.releaseOne()
				<-pageDone
			}
			conn.releasePoll()
			if paused {
				_, _ = drain(t.Context(), wire.DrainParams{Action: wire.DrainActionResume})
			}
			advance()
			assertReceipt()
		})
	})
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
