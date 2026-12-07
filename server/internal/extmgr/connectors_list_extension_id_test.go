package extmgr

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/wireids"
)

// newExtensionIDTestManager is a manager with an empty connector registry and extension runtime table.
func newExtensionIDTestManager(t *testing.T) (*Manager, *extensions) {
	t.Helper()
	h := newTestManager(t)
	h.connectors = connector.NewRegistry(nil)
	ps := newExtensions(h.dataDirOrTemp(), nil, h.logf)
	ps.h = h
	h.extensions = ps
	return h, ps
}

func listedByID(t *testing.T, h *Manager) map[string]connector.Info {
	t.Helper()
	out := map[string]connector.Info{}
	for _, info := range h.listedConnectors(context.Background(), true) {
		if _, dup := out[info.ID]; dup {
			t.Fatalf("connector %q listed twice", info.ID)
		}
		out[info.ID] = info
	}
	return out
}

// A tools-only extension whose connector id differs from the extension id reports its hosting extension, so a client
// lists it once under that extension; its tools stay registered and callable.
func TestListedConnectorsReportsHostingExtension(t *testing.T) {
	h, ps := newExtensionIDTestManager(t)
	if err := h.connectors.Add(&exampleConnector{}); err != nil {
		t.Fatal(err)
	}
	hosted := proc.New(proc.Config{
		ID:   "examplephone",
		Name: "Example Phone",
		Manifest: connector.Manifest{
			Capabilities: []connector.Capability{connector.CapStatus, connector.CapTools, connector.CapActions},
			AgentTools:   []string{"examplephone_*"},
		},
		Link: &proc.Link{ID: "examplephone"},
	})
	if err := h.connectors.Add(hosted); err != nil {
		t.Fatal(err)
	}
	ps.mu.Lock()
	ps.byID["example-phone"] = &hubExtension{id: "example-phone", conns: []*proc.Conn{hosted}}
	ps.mu.Unlock()

	got := listedByID(t, h)
	if id := got["examplephone"].ExtensionID; id != wireids.ExtensionID("example-phone") {
		t.Fatalf("examplephone extension_id = %q, want example-phone", id)
	}
	if id := got["example"].ExtensionID; id != "" {
		t.Fatalf("built-in example extension_id = %q, want empty", id)
	}
	if src := got["examplephone"].ConfigSource; src != connector.ConfigSourceExtension {
		t.Fatalf("examplephone config_source = %q, want %q", src, connector.ConfigSourceExtension)
	}
	if !h.connectors.ForAgents("examplephone_run_task") {
		t.Fatal("the hosted connector's agent tools must stay matched")
	}
	if owner := h.connectors.Owner("examplephone_run_task"); owner == nil || owner.ID() != "examplephone" {
		t.Fatalf("examplephone_run_task owner = %v, want examplephone", owner)
	}

	raw, err := json.Marshal(got["examplephone"])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"extension_id":"example-phone"`) {
		t.Fatalf("hosted connector JSON lacks extension_id: %s", raw)
	}
	raw, err = json.Marshal(got["example"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "extension_id") {
		t.Fatalf("built-in connector JSON must omit extension_id for older clients: %s", raw)
	}
}

// Without a live runtime owner, the hub-verified installation identity names the extension; an identity that is
// blank or only spaces names none.
func TestListedConnectorsExtensionIDFromIdentity(t *testing.T) {
	h, _ := newExtensionIDTestManager(t)
	for _, c := range []connector.Connector{
		&identifiedTestConnector{id: "identified", status: connector.Status{State: connector.StateOK},
			caps:  []connector.Capability{connector.CapStatus},
			ident: connector.ExtensionIdentity{Extension: "example-tools", Source: extension.SourceInstalled}},
		&identifiedTestConnector{id: "padded", status: connector.Status{State: connector.StateOK},
			caps:  []connector.Capability{connector.CapStatus},
			ident: connector.ExtensionIdentity{Extension: "  example-padded  ", Source: extension.SourceInstalled}},
		&identifiedTestConnector{id: "blank", status: connector.Status{State: connector.StateOK},
			caps:  []connector.Capability{connector.CapStatus},
			ident: connector.ExtensionIdentity{Extension: "   ", Source: extension.SourceInstalled}},
		&identifiedTestConnector{id: "anonymous", status: connector.Status{State: connector.StateOK},
			caps: []connector.Capability{connector.CapStatus}},
	} {
		if err := h.connectors.Add(c); err != nil {
			t.Fatalf("add %s: %v", c.ID(), err)
		}
	}
	got := listedByID(t, h)
	for id, want := range map[string]wireids.ExtensionID{
		"identified": "example-tools",
		"padded":     "example-padded",
		"blank":      "",
		"anonymous":  "",
	} {
		if have := got[id].ExtensionID; have != want {
			t.Errorf("%s extension_id = %q, want %q", id, have, want)
		}
	}
}

// The live runtime owner wins over a stale installation identity, and a connector whose owner is gone falls back to its
// identity instead of keeping the old owner's id.
func TestListedConnectorsRuntimeOwnerWinsOverIdentity(t *testing.T) {
	h, ps := newExtensionIDTestManager(t)
	owned := proc.New(proc.Config{
		ID:       "owned",
		Name:     "Owned",
		Manifest: connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapTools}},
		Identity: &connector.ExtensionIdentity{Extension: "example-old", Source: extension.SourceInstalled},
	})
	if err := h.connectors.Add(owned); err != nil {
		t.Fatal(err)
	}
	ps.mu.Lock()
	ps.byID["example-new"] = &hubExtension{id: "example-new", conns: []*proc.Conn{owned}}
	ps.mu.Unlock()
	if id := listedByID(t, h)["owned"].ExtensionID; id != "example-new" {
		t.Fatalf("owned extension_id = %q, want example-new (runtime owner)", id)
	}

	ps.mu.Lock()
	delete(ps.byID, "example-new")
	ps.mu.Unlock()
	if id := listedByID(t, h)["owned"].ExtensionID; id != "example-old" {
		t.Fatalf("owned extension_id after its owner left = %q, want example-old (identity)", id)
	}
}

// Listing reads the extension table under its lock while extensions come and go.
func TestListedConnectorsExtensionIDConcurrentWithExtensionChanges(t *testing.T) {
	h, ps := newExtensionIDTestManager(t)
	hosted := proc.New(proc.Config{
		ID:       "racer",
		Name:     "Racer",
		Manifest: connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapTools}},
	})
	if err := h.connectors.Add(hosted); err != nil {
		t.Fatal(err)
	}
	const rounds = 200
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			ps.mu.Lock()
			if i%2 == 0 {
				ps.byID["example-racer"] = &hubExtension{id: "example-racer", conns: []*proc.Conn{hosted}}
			} else {
				delete(ps.byID, "example-racer")
			}
			ps.mu.Unlock()
		}
	}()
	errs := make(chan string, rounds)
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			for _, info := range h.listedConnectors(context.Background(), true) {
				if info.ID == "racer" && info.ExtensionID != "" && info.ExtensionID != "example-racer" {
					errs <- string(info.ExtensionID)
				}
			}
		}
	}()
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("racer extension_id = %q, want example-racer or empty", e)
	}
}
