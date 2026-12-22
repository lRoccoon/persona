package nodekit

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCodexThreadTitle(t *testing.T) {
	const raw = "native-thread"
	observed, name := raw, ""
	var reject string
	var reads int
	var writes []string
	title := NewCodexThreadTitle(raw, func(ctx context.Context, method string, params, out any) error {
		p := params.(map[string]any)
		if _, ok := ctx.Deadline(); !ok || p["threadId"] != raw {
			t.Fatalf("unbounded call or wrong ID: %v", p)
		}
		if reject == method {
			return errors.New("unsupported")
		}
		switch method {
		case "thread/read":
			reads++
			if p["includeTurns"] != false {
				t.Fatal("requested the transcript")
			}
			b, _ := json.Marshal(map[string]any{"thread": map[string]string{"id": observed, "name": name}})
			return json.Unmarshal(b, out)
		case "thread/name/set":
			name = p["name"].(string)
			writes = append(writes, name)
			return nil
		default:
			t.Fatalf("unexpected method %q", method)
			return nil
		}
	})
	write := func(s string) error {
		return NameCodexThread(t.Context(), "scoped", s, func(string) *CodexThreadTitle { return title }, t.Context().Err)
	}
	set := func(s string) {
		t.Helper()
		if err := write(s); err != nil {
			t.Fatal(err)
		}
	}
	observed = "different"
	set("Wrong thread")
	observed, name = raw, "Already named"
	set("Unexpected")
	name = ""
	for _, method := range []string{"thread/read", "thread/name/set"} {
		reject = method
		if write("Unconfirmed") == nil {
			t.Fatalf("%s failure lost", method)
		}
	}
	reject = ""
	set(" First name ")
	set("First name")
	set("Refined")
	name = "My name"
	set("Late result")
	if !slices.Equal(writes, []string{"First name", "Refined"}) || name != "My name" || reads != 7 {
		t.Fatalf("writes = %q, name = %q, reads = %d", writes, name, reads)
	}
}

func TestCodexThreadTitleWithoutCreatingConnection(t *testing.T) {
	absent := func(string) *CodexThreadTitle { return nil }
	if err := NameCodexThread(t.Context(), "resumed", "Late update", absent, t.Context().Err); err != nil {
		t.Fatal(err)
	}
}

func TestCodexTitleChecksRouteAfterRead(t *testing.T) {
	for _, change := range []string{"route", "connection"} {
		t.Run(change, func(t *testing.T) {
			const id = "scoped"
			var routes sessionexec.Routes
			admission, err := routes.Admit(id, proto.SessionRouteRef{}, "manager:1")
			if err != nil {
				t.Fatal(err)
			}
			var active *CodexThreadTitle
			lookup := func(session string) *CodexThreadTitle {
				if session != id {
					t.Fatalf("lookup for %q, want %q", session, id)
				}
				return active
			}
			active = NewCodexThreadTitle("native", func(_ context.Context, method string, params, out any) error {
				if method != "thread/read" || params.(map[string]any)["threadId"] != "native" {
					t.Fatalf("unexpected %s %v", method, params)
				}
				if change == "route" {
					routes.Advance(id, proto.SessionRouteRef{}, "manager:2")
				} else {
					active = nil
				}
				return json.Unmarshal([]byte(`{"thread":{"id":"native"}}`), out)
			})
			err = NameCodexThread(t.Context(), id, "Late title", lookup, admission.Check)
			var stale *rpc.Error
			if change == "connection" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("retired connection: %v", err)
				}
			} else if !errors.As(err, &stale) || stale.Code != proto.CodeStaleRoute {
				t.Fatalf("retired route: %v", err)
			}
		})
	}
}
