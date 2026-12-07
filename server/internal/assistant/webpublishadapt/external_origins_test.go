package webpublishadapt

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type memExtOriginStore struct {
	vals map[string][]byte
	err  error
}

func (m *memExtOriginStore) Setting(_ context.Context, key string, dst any) (bool, error) {
	if m.err != nil {
		return false, m.err
	}
	raw, ok := m.vals[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

func (m *memExtOriginStore) PutSetting(_ context.Context, key string, value any) error {
	if m.err != nil {
		return m.err
	}
	if m.vals == nil {
		m.vals = map[string][]byte{}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.vals[key] = raw
	return nil
}

func TestExternalAgentOriginStorePersistsAndFailsClosed(t *testing.T) {
	ctx := context.Background()
	st := &memExtOriginStore{}
	var book ExternalAgentOriginStore

	if err := book.Record(ctx, st, nil, "server", assistantwire.AgentExternalOriginParams{
		MachineID: "server",
		SessionID: "ag-ext-1",
		Role:      assistantwire.AgentExternalRoleExtension,
		Extension: "ext_bot",
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	// Must persist under assistant.external_agent_origins without touching assistant.origins.
	if _, polluted := st.vals["assistant.origins"]; polluted {
		t.Fatal("external agent origin must NOT pollute assistant.origins")
	}

	// Reload in a fresh store instance (simulating manager restart).
	var reloaded ExternalAgentOriginStore
	role, ext, external, err := reloaded.Lookup(ctx, st, nil, "server", "ag-ext-1", func(a, b string) bool { return a == b })
	if err != nil || !external || role != "extension" || ext != "ext_bot" {
		t.Fatalf("reloaded Lookup = (%q, %q, %v, %v), want (extension, ext_bot, true, nil)", role, ext, external, err)
	}
	if _, _, external, err := reloaded.Lookup(ctx, st, nil, "server", "ag-owner", func(a, b string) bool { return a == b }); err != nil || external {
		t.Fatalf("ordinary Agent Lookup = (%v, %v), want (false, nil)", external, err)
	}

	// Unreadable store must return an error so security gates fail closed.
	var broken ExternalAgentOriginStore
	if _, _, _, err := broken.Lookup(ctx, &memExtOriginStore{err: errors.New("db down")}, nil, "server", "ag-owner", nil); err == nil {
		t.Fatal("expected fail-closed error when external origin store cannot be read")
	}
}
