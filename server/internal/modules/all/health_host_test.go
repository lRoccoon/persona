//go:build !persona_without_health && !persona_core_only

package all

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

// Migrate once, then give each test a clean copy. Tests reuse fixed draft and batch IDs.
var healthTemplate = sync.OnceValues(func() (string, error) {
	ctx := context.Background()
	u, err := dbtest.Template(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		return "", err
	}
	d, err := db.Open(ctx, u, db.ManagerSet)
	if err != nil {
		return "", err
	}
	d.Close()
	return db.DatabaseName(u), nil
})

func healthDB(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	template, err := healthTemplate()
	if err != nil {
		t.Fatal(err)
	}
	u, err := dbtest.Copy(t.Context(), base, template)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dbtest.Return(dbtest.ForTest(context.Background(), t.Name()), base, u); err != nil {
			t.Logf("dbtest: database not reused: %v", err)
		}
	})
	d, err := db.Open(t.Context(), u, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

// Use the registered Health layer so tests exercise the same routes and tools as the manager.
type healthService struct {
	healthhost.Layer
	*http.ServeMux
}

func serveHealth(t *testing.T, host healthhost.Host) *healthService {
	t.Helper()
	layer, ok := healthhost.New(moduleswitch.Set{}, host)
	if !ok {
		t.Fatal("Health is missing from the build")
	}
	mux := http.NewServeMux()
	layer.Routes(func(pattern string, handler http.HandlerFunc) { mux.HandleFunc(pattern, handler) })
	return &healthService{layer, mux}
}

func intakeHTTP(s http.Handler, method, path, body, role string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(assistantwire.RoleHeader, role)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

type healthTestHost struct {
	t        *testing.T
	d        *db.DB
	strength healthhost.StrengthStore
	water    healthhost.WaterExtensions
	dir      string
	atlas    bool
	loc      *time.Location
	pageBase string
}

func newHealthHost(t *testing.T, d *db.DB) *healthTestHost {
	return &healthTestHost{t: t, d: d, strength: d, loc: time.UTC}
}

func (h *healthTestHost) Logf(format string, args ...any)                         { h.t.Logf(format, args...) }
func (h *healthTestHost) Settings() healthhost.Settings                           { return h.d }
func (h *healthTestHost) IntakeStore() healthhost.IntakeStore                     { return h.d }
func (h *healthTestHost) StrengthStore() healthhost.StrengthStore                 { return h.strength }
func (h *healthTestHost) StrengthAtlasEnabled(context.Context) bool               { return h.atlas }
func (h *healthTestHost) CatalogDirectory() string                                { return h.dir }
func (h *healthTestHost) RunCtx() context.Context                                 { return h.t.Context() }
func (h *healthTestHost) CardShown(context.Context, assistantwire.StrengthCard)   {}
func (h *healthTestHost) CardChanged(context.Context, assistantwire.StrengthCard) {}
func (h *healthTestHost) PageLink(_ context.Context, ui, state string) string {
	if h.pageBase == "" {
		return ""
	}
	return h.pageBase + "/extension/-health-intake/" + ui + "?state=" + url.QueryEscape(state)
}
func (h *healthTestHost) ImportStore() healthhost.ImportStore             { return h.d }
func (h *healthTestHost) ArchiveStore() healthhost.ArchiveStore           { return h.d }
func (h *healthTestHost) OfflineCacheStore() healthhost.OfflineCacheStore { return h.d }
func (h *healthTestHost) WaterExtensions() healthhost.WaterExtensions     { return h.water }
func (h *healthTestHost) Event(context.Context, map[string]any)           {}
func (h *healthTestHost) Lang(ctx context.Context) i18n.Lang              { return i18n.From(ctx).Or(i18n.En) }
func (h *healthTestHost) Timezone(context.Context) string                 { return h.loc.String() }
func (h *healthTestHost) Location(context.Context) *time.Location         { return h.loc }
func (h *healthTestHost) Standby(context.Context) bool                    { return false }
func (h *healthTestHost) QuietPush(context.Context) bool                  { return false }
func (h *healthTestHost) UIVersion() int                                  { return 11 }
func (h *healthTestHost) Notify(context.Context, assistantwire.Notification) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{}, nil
}

// Keep the original view for assertions. The offline library compatibility test also runs the core's version fitting.
func (h *healthTestHost) FitPage(*wire.View, int, i18n.Lang) error { return nil }
