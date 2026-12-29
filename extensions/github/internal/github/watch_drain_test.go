package github

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// drainRoundTripper answers the few endpoints Watch reaches and can hold a notification poll in flight.
type drainRoundTripper struct {
	mu       sync.Mutex
	requests int
	noteHits atomic.Int32
	holdNote chan struct{}
	entered  chan struct{}
}

func (rt *drainRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.requests++
	hold := rt.holdNote
	entered := rt.entered
	rt.mu.Unlock()

	if req.URL.Path == "/notifications" {
		rt.noteHits.Add(1)
		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
		if hold != nil {
			select {
			case <-hold:
			case <-req.Context().Done():
			}
		}
	}
	body := `{"login":"me","id":1}`
	header := http.Header{"X-RateLimit-Limit": {"5000"}, "X-RateLimit-Remaining": {"4000"},
		"X-RateLimit-Reset": {"9999999999"}}
	if req.URL.Path == "/notifications" {
		body = `[]`
	}
	return &http.Response{StatusCode: 200, Header: header,
		Body: io.NopCloser(bytes.NewBufferString(body)), Request: req}, nil
}

func drainConnector(t *testing.T, rt *drainRoundTripper) *Connector {
	t.Helper()
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac",
		func(context.Context, string) (string, error) { return "tok", nil })
	c.client.Transport = rt
	c.check(context.Background())
	if !c.signedIn() {
		t.Fatalf("connector not signed in: %+v", c.Status(context.Background()))
	}
	return c
}

// A drained connector skips polls (and therefore cursor saves) but its Watch keeps running; after resume it polls
// again. Virtual time makes the 60 s default interval instant.
func TestWatchSkipsPollsWhileDrainedAndResumes(t *testing.T) {
	oldDefault := pollDefault
	pollDefault = 10 * time.Millisecond
	t.Cleanup(func() { pollDefault = oldDefault })

	synctest.Test(t, func(t *testing.T) {
		var gate ext.DrainGate
		gate.Enable(true)
		rt := &drainRoundTripper{}
		c := drainConnector(t, rt)
		c.WithWorkGate(&gate)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		watchDone := make(chan error, 1)
		go func() { watchDone <- c.Watch(ctx, func(connector.Scope) {}) }()

		synctest.Wait()
		if got := rt.noteHits.Load(); got == 0 {
			t.Fatal("Watch did not start polling")
		}

		handler := gate.Handler()
		if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil ||
			!res.SafeToCutover {
			t.Fatalf("drain while idle: %+v, %v", res, err)
		}
		before := rt.noteHits.Load()

		// Cross several poll intervals while drained: no new notification request, no Watch exit.
		<-time.After(50 * time.Millisecond)
		synctest.Wait()
		if got := rt.noteHits.Load(); got != before {
			t.Fatalf("polls started while drained: %d -> %d", before, got)
		}
		select {
		case err := <-watchDone:
			t.Fatalf("Watch exited while drained: %v", err)
		default:
		}

		if _, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionResume}); err != nil {
			t.Fatal(err)
		}
		<-time.After(30 * time.Millisecond)
		synctest.Wait()
		if got := rt.noteHits.Load(); got <= before {
			t.Fatalf("no poll after resume: %d -> %d", before, got)
		}
		select {
		case err := <-watchDone:
			t.Fatalf("Watch exited after resume: %v", err)
		default:
		}
	})
}

// A poll already in flight when drain is asked keeps the program unsafe until it returns; the release then lets
// drain report safe, and no next poll starts while paused.
func TestDrainWaitsForInflightPoll(t *testing.T) {
	oldDefault := pollDefault
	pollDefault = 10 * time.Millisecond
	t.Cleanup(func() { pollDefault = oldDefault })

	synctest.Test(t, func(t *testing.T) {
		var gate ext.DrainGate
		gate.Enable(true)
		entered := make(chan struct{}, 1)
		hold := make(chan struct{})
		rt := &drainRoundTripper{entered: entered, holdNote: hold}
		c := drainConnector(t, rt)
		c.WithWorkGate(&gate)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { _ = c.Watch(ctx, func(connector.Scope) {}) }()
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("first poll did not start")
		}

		handler := gate.Handler()
		res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
		if err != nil || res.SafeToCutover {
			t.Fatalf("drain during poll: %+v, %v", res, err)
		}

		close(hold)
		synctest.Wait()
		// The poll released; status now reports safe even though the gate stays paused.
		if res, err := handler(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil ||
			!res.SafeToCutover {
			t.Fatalf("status after poll finished: %+v, %v", res, err)
		}
		before := rt.noteHits.Load()
		<-time.After(50 * time.Millisecond)
		synctest.Wait()
		if got := rt.noteHits.Load(); got != before {
			t.Fatalf("a new poll started while paused: %d -> %d", before, got)
		}
	})
}
