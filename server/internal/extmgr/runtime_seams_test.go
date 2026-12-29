package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// notingRuntime is a module runtime that withholds one extension and notes what the manager told it.
type notingRuntime struct {
	RuntimeSeams
	withheld string
	changed  []string
	drain    func(manager string, req ExtensionDrainRequest) (ExtensionDrainReport, bool, error)
}

var errWithheldForTest = errors.New("not now")

func (r *notingRuntime) Withheld(id string) error {
	if id == r.withheld {
		return errWithheldForTest
	}
	return nil
}
func (r *notingRuntime) PackageChanged(id string)                 { r.changed = append(r.changed, id) }
func (r *notingRuntime) BindRun(string, *host.Spec)               {}
func (r *notingRuntime) RevokeRun(string, uint64)                 {}
func (r *notingRuntime) Start() (admission func() (func(), bool)) { return nil }
func (r *notingRuntime) Close()                                   {}
func (r *notingRuntime) Drain(_ context.Context, manager string, req ExtensionDrainRequest) (ExtensionDrainReport, bool, error) {
	return r.drain(manager, req)
}

// A built-in its module withholds stays off, says why, and gives its slot to no package; the owner's switch is kept.
func TestAWithheldBuiltinStaysOff(t *testing.T) {
	standards := builtinext.StandardExtensions(moduleswitch.Set{})
	i := slices.IndexFunc(standards, func(d builtinext.StandardExtension) bool { return d.EnabledByDefault && !d.DisableBuiltinHandoff })
	if i < 0 {
		t.Skip("this build has no standard built-in")
	}
	id := standards[i].Subcommand
	for _, runtime := range []*notingRuntime{{withheld: id}, {}, nil} {
		h := newTestManagerWithModules(t, moduleswitch.Set{})
		if runtime != nil {
			h.opts.Runtime = runtime
		}
		withheld := runtime != nil && runtime.withheld != ""
		reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
		if err := h.addStandardBuiltin(reg, standards[i]); err != nil {
			t.Fatal(err)
		}
		if p := reg.Get(id); p == nil || p.Record.Enabled == withheld || reg.CanHandoffBuiltin(id) == withheld {
			t.Errorf("withheld %v: %+v, hand-off %v", withheld, p, reg.CanHandoffBuiltin(id))
		}
		if err := reg.CheckEnable(t.Context(), id, true); errors.Is(err, errWithheldForTest) != withheld {
			t.Errorf("withheld %v: switching it on answers %v", withheld, err)
		}
	}
}

// The module hears of every extension as it is loaded and each time it is applied; one it withholds does not run,
// whatever its row says.
func TestTheRuntimeHearsOfEveryPackage(t *testing.T) {
	h, _ := extensionTestHub(t)
	runtime := &notingRuntime{withheld: "held"}
	h.opts.Runtime = runtime
	startTestExtensions(t, h, ExtensionConfig{ID: "held", Name: "Held", Kind: "voice", Socket: "/nonexistent/held.sock"},
		ExtensionConfig{ID: "free", Name: "Free", Kind: "voice", Socket: "/nonexistent/free.sock"})
	loaded := runtime.changed
	for _, id := range []string{"held", "free"} {
		if !slices.Contains(loaded, id) {
			t.Errorf("%s was loaded and the runtime was not told: %v", id, loaded)
		}
		runtime.changed = nil
		h.extensions.apply(t.Context(), id)
		if !slices.Equal(runtime.changed, []string{id}) {
			t.Errorf("applying %s told %v", id, runtime.changed)
		}
		hp := h.extensions.get(id)
		if runs := hp != nil && hp.proc != nil; runs != (id == "free") {
			t.Errorf("%s runs %v", id, runs)
		}
		if p := h.extensions.reg.Get(id); p == nil || !p.Record.Enabled {
			t.Errorf("%s: the owner's switch was changed: %+v", id, p)
		}
	}
}

func TestADrainAsksTheRuntimeFirst(t *testing.T) {
	for name, tc := range map[string]struct {
		handled bool
		err     error
		code    int
	}{
		"taken over": {handled: true, code: http.StatusOK},
		"a mistake":  {handled: true, err: errWithheldForTest, code: http.StatusBadRequest},
		"left alone": {code: http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := extensionTestHub(t)
			asked := ""
			h.opts.Runtime = &notingRuntime{drain: func(manager string, req ExtensionDrainRequest) (ExtensionDrainReport, bool, error) {
				asked = manager + " " + string(req.ExtensionIDs[0])
				return ExtensionDrainReport{TimedOut: true}, tc.handled, tc.err
			}}
			mux := http.NewServeMux()
			h.registerRoutes(mux)
			r := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/-/drain?manager=m1", strings.NewReader(`{"extension_ids":["x"]}`))
			r = r.WithContext(withPrincipal(r.Context(), principal{Role: roleFull, Owner: true}))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			var report ExtensionDrainReport
			_ = json.Unmarshal(w.Body.Bytes(), &report)
			if w.Code != tc.code || asked != "m1 x" || report.TimedOut != (tc.handled && tc.err == nil) {
				t.Errorf("asked %q, answered %d %s", asked, w.Code, w.Body)
			}
		})
	}
}
