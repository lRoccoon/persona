package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/page"
	"github.com/nwverse/persona-extensions/extensions/github/internal/serve"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// gatedPage blocks each Action until the test releases it, counting actions in flight.
type gatedPage struct {
	entered   chan struct{}
	releaseMu sync.Mutex
	release   []chan struct{}
	inflight  atomic.Int32
}

func newGatedPage() *gatedPage {
	return &gatedPage{entered: make(chan struct{}, 64)}
}

func (p *gatedPage) Render(context.Context, *ext.UIRequest) (*wire.View, error) {
	return &wire.View{}, nil
}
func (p *gatedPage) RenderCard(context.Context, *ext.UIRequest) (*wire.View, error) {
	return &wire.View{}, nil
}
func (p *gatedPage) KeepBadge(context.Context, *ext.Hub, time.Duration) {}

func (p *gatedPage) Action(_ context.Context, _ *ext.UIRequest) (*wire.ActionResult, error) {
	rel := make(chan struct{})
	p.releaseMu.Lock()
	p.release = append(p.release, rel)
	p.releaseMu.Unlock()
	p.inflight.Add(1)
	defer p.inflight.Add(-1)
	select {
	case p.entered <- struct{}{}:
	default:
	}
	<-rel
	return &wire.ActionResult{Toast: "done"}, nil
}

func (p *gatedPage) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-p.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("page action did not start")
	}
}

func (p *gatedPage) releaseOne() {
	p.releaseMu.Lock()
	defer p.releaseMu.Unlock()
	if len(p.release) > 0 {
		close(p.release[0])
		p.release = p.release[1:]
	}
}

func TestActionRejectedWhileDrainedAndResumes(t *testing.T) {
	a := &app{page: newGatedPage()}
	a.drain.Enable(true)
	if _, err := a.drain.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil {
		t.Fatal(err)
	}

	if res, err := a.action(t.Context(), &ext.UIRequest{}); err == nil || res != nil {
		t.Fatalf("action while drained: %+v, %v", res, err)
	}

	if _, err := a.drain.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionResume}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = a.action(context.Background(), &ext.UIRequest{})
	}()
	a.page.(*gatedPage).waitEntered(t)
	a.page.(*gatedPage).releaseOne()
	<-done
}

// The program's Drain handler, the connector namespace and the page action share the app's one gate: one drain
// pauses all three, and a page write still in flight keeps the receipt unsafe.
func TestProgramSharesOneDrainGate(t *testing.T) {
	p := newGatedPage()
	a := &app{page: p}
	a.drain.Enable(true)
	prog := program(a)

	pageDone := make(chan struct{})
	go func() {
		defer close(pageDone)
		_, _ = prog.UI[page.ID].Action(context.Background(), &ext.UIRequest{})
	}()
	p.waitEntered(t)

	if res, err := prog.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil ||
		res.SafeToCutover {
		t.Fatalf("drain with a page write running: %+v, %v", res, err)
	}
	if _, err := prog.Namespaces[serve.Namespace](t.Context(), "manifest", nil); err == nil {
		t.Fatal("connector call admitted while drained")
	}

	p.releaseOne()
	<-pageDone
	if res, err := prog.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil ||
		!res.SafeToCutover {
		t.Fatalf("status after page write: %+v, %v", res, err)
	}
}
