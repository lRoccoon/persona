//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// fakeScopeExtensions is an extension manager with one Inbox scope provider.
type fakeScopeExtensions struct {
	ExtensionTools
	scopes   []modapi.InboxScope
	channels map[modapi.InboxScopeID][]modapi.InboxScopeChannel
	down     *bool
	asked    *int
}

func (f fakeScopeExtensions) ConnectorTool(string) bool { return false }

func (f fakeScopeExtensions) InboxScopes(context.Context) ([]modapi.InboxScope, []modapi.InboxScopeProvider) {
	if *f.down {
		return nil, []modapi.InboxScopeProvider{{ProviderID: "ext/agents", Provider: "Agents"}}
	}
	return f.scopes, nil
}

func (f fakeScopeExtensions) InboxScopeChannels(_ context.Context, id modapi.InboxScopeID) (modapi.InboxScope, []modapi.InboxScopeChannel, error) {
	*f.asked++
	if *f.down {
		return modapi.InboxScope{}, nil, errors.New("provider is restarting")
	}
	for _, sc := range f.scopes {
		if sc.ID == id {
			return sc, f.channels[id], nil
		}
	}
	return modapi.InboxScope{}, nil, modapi.ErrInboxScopeUnknown
}

func channelThing(thread string, ch *connectorwire.ThingChannel, at time.Time) connector.InboxThing {
	t := thing("a", at)
	t.Thread, t.Channel = thread, ch
	return t
}

// A thing's channel is kept on the item's connector block and listed; one that does not hold is left out and the
// thing still becomes an item; a later move without one clears it.
func TestConnectorThingChannelIsKept(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now()
	apply := func(things ...connector.InboxThing) {
		h.Service.inbox.mu.Lock()
		defer h.Service.inbox.mu.Unlock()
		h.Service.inbox.applyConnector("example", "Example", things, now)
	}
	apply(
		channelThing("t1", &connectorwire.ThingChannel{ID: "room-1", Kind: "group", Name: " Release room "}, now.Add(-time.Hour)),
		channelThing("t2", &connectorwire.ThingChannel{ID: "room-2", Kind: "Not A Kind"}, now.Add(-time.Hour)),
		channelThing("t3", nil, now.Add(-time.Hour)),
		channelThing("t4", &connectorwire.ThingChannel{Kind: "group"}, now.Add(-time.Hour)),
	)
	byThread := map[string]*InboxItem{}
	for _, it := range openItems(h) {
		byThread[it.Connector.Thread] = it
	}
	if len(byThread) != 4 {
		t.Fatalf("items: %d", len(byThread))
	}
	if ch := byThread["t1"].Connector.Channel; ch == nil || *ch != (connectorwire.ThingChannel{ID: "room-1", Kind: "group", Name: "Release room"}) {
		t.Fatalf("t1 channel %+v", ch)
	}
	if ch := byThread["t2"].Connector.Channel; ch == nil || ch.Kind != connectorwire.ChannelOther {
		t.Fatalf("a kind the hub does not know was not kept as other: %+v", ch)
	}
	if byThread["t3"].Connector.Channel != nil || byThread["t4"].Connector.Channel != nil {
		t.Fatalf("no channel, or one that does not hold, was kept: %+v %+v", byThread["t3"].Connector.Channel, byThread["t4"].Connector.Channel)
	}
	_, list := inboxCall(t, h.routes(), "GET", "/api/v1/inbox?sources=all", "")
	listed := 0
	for _, raw := range list["items"].([]any) {
		block, _ := raw.(map[string]any)["connector"].(map[string]any)
		if ch, ok := block["channel"].(map[string]any); ok {
			listed++
			if block["thread"] == "t1" && (ch["id"] != "room-1" || ch["kind"] != "group" || ch["name"] != "Release room") {
				t.Fatalf("listed channel %v", ch)
			}
		}
	}
	if listed != 2 {
		t.Fatalf("items listed with a channel: %d", listed)
	}
	moved := channelThing("t1", nil, now.Add(-time.Minute))
	moved.Last = "b"
	apply(moved)
	if byThread["t1"].Last != "b" || byThread["t1"].Connector.Channel != nil {
		t.Fatalf("a move without a channel kept the old one: %+v", byThread["t1"].Connector)
	}
}

// GET /api/v1/inbox/scopes lists the providers' scopes; ?scope narrows the list on the server and echoes the scope;
// an unknown scope is 404, a provider that cannot be asked 503 scope_unavailable with no list; the unscoped list is
// what it was.
func TestInboxScopedList(t *testing.T) {
	h := newInboxHub(t)
	now := time.Now()
	h.Service.inbox.mu.Lock()
	h.Service.inbox.applyConnector("example", "Example", []connector.InboxThing{
		channelThing("t1", &connectorwire.ThingChannel{ID: "room-1", Kind: "group", Name: "Release room"}, now.Add(-time.Hour)),
		channelThing("t2", &connectorwire.ThingChannel{ID: "room-2", Kind: "direct"}, now.Add(-time.Hour)),
		channelThing("t3", nil, now.Add(-time.Hour)),
	}, now)
	h.Service.inbox.mu.Unlock()

	const id = "ext/agents/agent:reviewer"
	down, asked := false, 0
	scope := modapi.InboxScope{ID: modapi.InboxScopeID(id), Name: "Reviewer", Provider: "Agents", ProviderID: "ext/agents"}
	h.Service.ext = fakeScopeExtensions{ExtensionTools: h.Service.ext, scopes: []modapi.InboxScope{scope},
		channels: map[modapi.InboxScopeID][]modapi.InboxScopeChannel{modapi.InboxScopeID(id): {{Source: "example", ID: "room-1"}}}, down: &down, asked: &asked}
	mux := h.routes()

	code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/scopes", "")
	scopes, _ := out["scopes"].([]any)
	if code != 200 || len(scopes) != 1 || scopes[0].(map[string]any)["id"] != id || scopes[0].(map[string]any)["provider"] != "Agents" ||
		scopes[0].(map[string]any)["provider_id"] != "ext/agents" {
		t.Fatalf("scopes: %d %v", code, out)
	}
	if _, has := out["unavailable"]; has {
		t.Fatalf("every provider answered, yet one is unavailable: %v", out)
	}

	threads := func(out map[string]any) []string {
		var got []string
		for _, raw := range out["items"].([]any) {
			got = append(got, raw.(map[string]any)["connector"].(map[string]any)["thread"].(string))
		}
		return got
	}
	scoped := "/api/v1/inbox?sources=all&scope=" + url.QueryEscape(id)
	code, out = inboxCall(t, mux, "GET", scoped+"&since=anything", "")
	if got := threads(out); code != 200 || len(got) != 1 || got[0] != "t1" {
		t.Fatalf("scoped list: %d %v", code, got)
	}
	echo, _ := out["scope"].(map[string]any)
	if echo["id"] != id || echo["name"] != "Reviewer" || len(echo["channels"].([]any)) != 1 {
		t.Fatalf("scope echoed: %v", out["scope"])
	}
	if _, has := out["cursor"]; has {
		t.Fatal("a scoped list carried a cursor")
	}
	if _, has := out["triage"]; !has {
		t.Fatal("a scoped list has no triage")
	}

	// Asked again within the keeping time, the provider is not asked again.
	inboxCall(t, mux, "GET", scoped, "")
	if asked != 1 {
		t.Fatalf("the provider was asked %d times", asked)
	}

	code, out = inboxCall(t, mux, "GET", "/api/v1/inbox?sources=all", "")
	if got := threads(out); code != 200 || len(got) != 3 {
		t.Fatalf("unscoped list: %d %v", code, got)
	}
	if _, has := out["scope"]; has {
		t.Fatal("the unscoped list names a scope")
	}

	code, out = inboxCall(t, mux, "GET", "/api/v1/inbox?sources=all&scope="+url.QueryEscape("ext/agents/gone"), "")
	if code != 404 || out["items"] != nil {
		t.Fatalf("unknown scope: %d %v", code, out)
	}

	// A failure is not kept, and is never an empty or unfiltered list.
	down = true
	h.Service.inbox.scopes.mu.Lock()
	h.Service.inbox.scopes.channels = nil
	h.Service.inbox.scopes.mu.Unlock()
	code, out = inboxCall(t, mux, "GET", scoped, "")
	if code != 503 || out["code"] != assistantwire.CodeInboxScopeUnavailable || out["items"] != nil {
		t.Fatalf("provider down: %d %v", code, out)
	}
	// The scope list names the provider that could not be asked, and that read is not kept either.
	h.Service.inbox.scopes.mu.Lock()
	h.Service.inbox.scopes.listAt = time.Time{}
	h.Service.inbox.scopes.mu.Unlock()
	code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/scopes", "")
	gone, _ := out["unavailable"].([]any)
	if scopes, _ := out["scopes"].([]any); code != 200 || len(scopes) != 0 || len(gone) != 1 || gone[0].(map[string]any)["provider_id"] != "ext/agents" {
		t.Fatalf("scopes with the provider down: %d %v", code, out)
	}
	down = false
	if code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/scopes", ""); code != 200 || len(out["scopes"].([]any)) != 1 || out["unavailable"] != nil {
		t.Fatalf("scopes after the provider came back: %d %v", code, out)
	}
	if code, out = inboxCall(t, mux, "GET", scoped, ""); code != 200 || len(threads(out)) != 1 {
		t.Fatalf("after the provider came back: %d %v", code, out)
	}
}

// Without an extension manager that offers scopes the route answers none, and a scope is unknown.
func TestInboxScopesWithoutProvider(t *testing.T) {
	h := newInboxHub(t)
	mux := h.routes()
	code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/scopes", "")
	if scopes, ok := out["scopes"].([]any); code != 200 || !ok || len(scopes) != 0 {
		t.Fatalf("scopes: %d %v", code, out)
	}
	if code, _ := inboxCall(t, mux, "GET", "/api/v1/inbox?scope=a%2Fb%2Fc", ""); code != 404 {
		t.Fatalf("a scope without a provider: %d", code)
	}
}
