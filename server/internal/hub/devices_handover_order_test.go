package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

var (
	staleShareHandle = []byte("stale-handle-001")
	freshShareHandle = []byte("fresh-handle-002")
)

// devicesConfigLog captures outgoing devices.config notifications written to a busConn peer.
type devicesConfigLog struct {
	mu      sync.Mutex
	configs []devicewire.Config
}

func (l *devicesConfigLog) Write(b []byte) (int, error) {
	var frame struct {
		Event  string          `json:"event"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(b, &frame) == nil && frame.Event == devicewire.EventConfig {
		var cfg devicewire.Config
		if json.Unmarshal(frame.Params, &cfg) == nil {
			l.mu.Lock()
			l.configs = append(l.configs, cfg)
			l.mu.Unlock()
		}
	}
	return len(b), nil
}

func (l *devicesConfigLog) all() []devicewire.Config {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]devicewire.Config(nil), l.configs...)
}

type blockingDevicesHandleStore struct {
	settingsStore
	onHandle func(ctx context.Context, managerID string) ([]byte, error)
}

func (s *blockingDevicesHandleStore) EnsureManagerShareHandle(ctx context.Context, managerID string) ([]byte, error) {
	if s.onHandle != nil {
		return s.onHandle(ctx, managerID)
	}
	return append([]byte(nil), freshShareHandle...), nil
}

type blockingBusIdents struct {
	memIdents
	onList func(ctx context.Context) ([]db.BusIdentity, error)
}

func (b *blockingBusIdents) BusIdentities(ctx context.Context) ([]db.BusIdentity, error) {
	if b.onList != nil {
		return b.onList(ctx)
	}
	return b.memIdents.BusIdentities(ctx)
}

func configHasMachine(cfg devicewire.Config, machineID string) bool {
	return slices.ContainsFunc(cfg.Machines, func(raw json.RawMessage) bool {
		var m struct{ ID string } // "id", matched as encoding/json matches a field's name
		return json.Unmarshal(raw, &m) == nil && m.ID == machineID
	})
}

func sentConfigOf(t *testing.T, h *Hub, id string) devicewire.Config {
	t.Helper()
	h.devices.mu.Lock()
	b := append([]byte(nil), h.devices.sent[id]...)
	h.devices.mu.Unlock()
	var cfg devicewire.Config
	if len(b) > 0 {
		if err := json.Unmarshal(b, &cfg); err != nil {
			t.Fatalf("unmarshal d.sent[%q]: %v", id, err)
		}
	}
	return cfg
}

func TestPushDevicesConfigSerializesConcurrentPushesWithoutStaleOverwrite(t *testing.T) {
	h := newTestHub(t)
	h.devices.started = true
	h.devices.entries = []MachineConfig{{ID: "m-old"}}

	log := &devicesConfigLog{}
	c := rosterConn(h, devicesOwner, log)
	c.presence = busPresence{ID: devicesOwner, Role: bus.RoleManager}

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	h.store = &blockingDevicesHandleStore{
		onHandle: func(_ context.Context, _ string) ([]byte, error) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			if n == 1 {
				close(firstEntered)
				<-releaseFirst
				return append([]byte(nil), staleShareHandle...), nil
			}
			return append([]byte(nil), freshShareHandle...), nil
		},
	}

	// Start Push 1: pauses in devicesConfigFor and will return staleShareHandle.
	push1Done := make(chan struct{})
	go func() {
		defer close(push1Done)
		h.pushDevicesConfigNow()
	}()
	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("push 1 did not enter devicesConfigFor")
	}

	// Start Push 2 concurrently; without per-manager serialization it overtakes Push 1,
	// delivers freshShareHandle, and then Push 1 overwrites it with staleShareHandle.
	push2Done := make(chan struct{})
	go func() {
		defer close(push2Done)
		h.pushDevicesConfigNow()
	}()

	waitOvertake := time.NewTimer(50 * time.Millisecond)
	select {
	case <-push2Done:
	case <-waitOvertake.C:
	}
	waitOvertake.Stop()
	close(releaseFirst)

	select {
	case <-push1Done:
	case <-time.After(2 * time.Second):
		t.Fatal("push 1 did not finish")
	}
	select {
	case <-push2Done:
	case <-time.After(2 * time.Second):
		t.Fatal("push 2 did not finish")
	}

	got := log.all()
	if len(got) == 0 {
		t.Fatal("expected at least one devices.config notification")
	}
	last := got[len(got)-1]
	if !bytes.Equal(last.ShareRoutingHandle, freshShareHandle) {
		t.Fatalf("last delivered devices.config handle = %q, want %q (got %d events)", last.ShareRoutingHandle, freshShareHandle, len(got))
	}
	if sent := sentConfigOf(t, h, devicesOwner); !bytes.Equal(sent.ShareRoutingHandle, freshShareHandle) {
		t.Fatalf("d.sent[%q] handle = %q, want %q", devicesOwner, sent.ShareRoutingHandle, freshShareHandle)
	}
}

func TestPushDevicesConfigDoesNotOverwriteNewerDevicesHello(t *testing.T) {
	h := newTestHub(t)
	h.devices.started = true
	h.devices.entries = []MachineConfig{{ID: "m-old"}}

	log := &devicesConfigLog{}
	c := rosterConn(h, devicesOwner, log)
	c.presence = busPresence{ID: devicesOwner, Role: bus.RoleManager}

	pushEntered := make(chan struct{})
	releasePush := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	h.store = &blockingDevicesHandleStore{
		onHandle: func(_ context.Context, _ string) ([]byte, error) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			if n == 1 {
				close(pushEntered)
				<-releasePush
				return append([]byte(nil), staleShareHandle...), nil
			}
			return append([]byte(nil), freshShareHandle...), nil
		},
	}

	pushDone := make(chan struct{})
	go func() {
		defer close(pushDone)
		h.pushDevicesConfigNow()
	}()
	select {
	case <-pushEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("push did not enter devicesConfigFor")
	}

	helloRes := make(chan *devicewire.Config, 1)
	go func() {
		helloRes <- h.devicesHello(devicesOwner)
	}()

	var helloCfg *devicewire.Config
	waitOvertake := time.NewTimer(50 * time.Millisecond)
	select {
	case helloCfg = <-helloRes:
	case <-waitOvertake.C:
	}
	waitOvertake.Stop()
	close(releasePush)

	if helloCfg == nil {
		select {
		case helloCfg = <-helloRes:
		case <-time.After(2 * time.Second):
			t.Fatal("devicesHello did not finish")
		}
	}
	select {
	case <-pushDone:
	case <-time.After(2 * time.Second):
		t.Fatal("push did not finish")
	}

	if !bytes.Equal(helloCfg.ShareRoutingHandle, freshShareHandle) {
		t.Fatalf("devicesHello handle = %q, want %q", helloCfg.ShareRoutingHandle, freshShareHandle)
	}
	if sent := sentConfigOf(t, h, devicesOwner); !bytes.Equal(sent.ShareRoutingHandle, freshShareHandle) {
		t.Fatalf("d.sent[%q] handle = %q, want %q (stale push clobbered devicesHello)", devicesOwner, sent.ShareRoutingHandle, freshShareHandle)
	}
}

func TestPushDevicesConfigSkipsConnectionDuringPendingManagerHello(t *testing.T) {
	h := newTestHub(t)
	h.devices.started = true
	h.devices.entries = []MachineConfig{{ID: "m-old"}}

	helloMidEntered := make(chan struct{})
	releaseHelloMid := make(chan struct{})
	var midOnce sync.Once
	h.store = &blockingDevicesHandleStore{}
	h.bus.idents = &blockingBusIdents{
		onList: func(_ context.Context) ([]db.BusIdentity, error) {
			midOnce.Do(func() { close(helloMidEntered) })
			<-releaseHelloMid
			return nil, nil
		},
	}

	log := &devicesConfigLog{}
	c := &busConn{
		ident:   db.BusIdentity{ID: devicesOwner, Role: bus.RoleManager, Name: "chief"},
		peer:    rpc.New("h", log),
		helloed: make(chan struct{}),
	}
	params, err := json.Marshal(busManagerHello{
		ID:           devicesOwner,
		Capabilities: []string{assistantwire.CapabilityConfigOwn},
	})
	if err != nil {
		t.Fatal(err)
	}

	helloDone := make(chan busHelloReply, 1)
	helloErr := make(chan error, 1)
	go func() {
		res, err := h.managerHello(t.Context(), c, params)
		if err != nil {
			helloErr <- err
			return
		}
		helloDone <- res.(busHelloReply)
	}()

	select {
	case <-helloMidEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("managerHello did not reach busManagers between busAccept and devicesHello")
	}

	// Config changes while managerHello is between busAccept and devicesHello.
	h.devices.mu.Lock()
	h.devices.entries = append(h.devices.entries, MachineConfig{ID: "m-new"})
	h.devices.mu.Unlock()
	h.pushDevicesConfigNow()

	if got := log.all(); len(got) != 0 {
		t.Fatalf("sent %d premature devices.config event(s) before managerHello completed devicesHello", len(got))
	}

	close(releaseHelloMid)
	select {
	case err := <-helloErr:
		t.Fatalf("managerHello failed: %v", err)
	case reply := <-helloDone:
		if reply.Devices == nil || !configHasMachine(*reply.Devices, "m-new") {
			t.Fatalf("managerHello reply.Devices missing m-new: %+v", reply.Devices)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("managerHello did not finish")
	}
}

func TestSupersededConnectionCannotReceiveStalePushOrOverwriteSent(t *testing.T) {
	h := newTestHub(t)
	h.devices.started = true
	h.devices.entries = []MachineConfig{{ID: "m-old"}}

	log1 := &devicesConfigLog{}
	c1 := rosterConn(h, devicesOwner, log1)
	c1.presence = busPresence{ID: devicesOwner, Role: bus.RoleManager}

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	h.store = &blockingDevicesHandleStore{
		onHandle: func(_ context.Context, _ string) ([]byte, error) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			if n == 1 {
				close(firstEntered)
				<-releaseFirst
				return append([]byte(nil), staleShareHandle...), nil
			}
			return append([]byte(nil), freshShareHandle...), nil
		},
	}

	// Push 1 begins for c1 and pauses in EnsureManagerShareHandle.
	pushDone := make(chan struct{})
	go func() {
		defer close(pushDone)
		h.pushDevicesConfigNow()
	}()
	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("push 1 did not enter devicesConfigFor")
	}

	// Replacement connection c2 takes over and runs devicesHello.
	log2 := &devicesConfigLog{}
	c2 := rosterConn(h, devicesOwner, log2)
	c2.presence = busPresence{ID: devicesOwner, Role: bus.RoleManager}

	helloDone := make(chan *devicewire.Config, 1)
	go func() {
		helloDone <- h.devicesHello(devicesOwner)
	}()

	var helloCfg *devicewire.Config
	waitOvertake := time.NewTimer(50 * time.Millisecond)
	select {
	case helloCfg = <-helloDone:
	case <-waitOvertake.C:
	}
	waitOvertake.Stop()
	close(releaseFirst)

	select {
	case <-pushDone:
	case <-time.After(2 * time.Second):
		t.Fatal("push 1 did not finish")
	}
	if helloCfg == nil {
		select {
		case helloCfg = <-helloDone:
		case <-time.After(2 * time.Second):
			t.Fatal("c2 devicesHello did not finish")
		}
	}

	if !bytes.Equal(helloCfg.ShareRoutingHandle, freshShareHandle) {
		t.Fatalf("c2 devicesHello handle = %q, want %q", helloCfg.ShareRoutingHandle, freshShareHandle)
	}
	for _, ev := range log2.all() {
		if !bytes.Equal(ev.ShareRoutingHandle, freshShareHandle) {
			t.Fatalf("replacement connection c2 received stale devices.config from c1's push: handle=%q", ev.ShareRoutingHandle)
		}
	}
	if sent := sentConfigOf(t, h, devicesOwner); !bytes.Equal(sent.ShareRoutingHandle, freshShareHandle) {
		t.Fatalf("d.sent[%q] handle = %q, want %q after superseded c1 push finished", devicesOwner, sent.ShareRoutingHandle, freshShareHandle)
	}
}

func TestReconnectReceivesConfigEvenWhenIdenticalToPriorConnSent(t *testing.T) {
	h := newTestHub(t)
	h.devices.started = true
	h.devices.entries = []MachineConfig{{ID: "m-one"}}

	log1 := &devicesConfigLog{}
	c1 := rosterConn(h, devicesOwner, log1)
	c1.presence = busPresence{ID: devicesOwner, Role: bus.RoleManager}
	h.pushDevicesConfigNow()
	if got := log1.all(); len(got) != 1 || !configHasMachine(got[0], "m-one") {
		t.Fatalf("c1 configs = %+v, want 1 config with m-one", got)
	}

	// c1 disconnects and c2 replaces it without changing the config payload.
	h.busEnded(c1)
	log2 := &devicesConfigLog{}
	c2 := rosterConn(h, devicesOwner, log2)
	c2.presence = busPresence{ID: devicesOwner, Role: bus.RoleManager}
	h.pushDevicesConfigNow()

	if got := log2.all(); len(got) != 1 || !configHasMachine(got[0], "m-one") {
		t.Fatalf("reconnected c2 configs = %+v, want 1 config with m-one", got)
	}
}
