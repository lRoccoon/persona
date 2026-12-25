package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/wireids"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	healthhistory "github.com/nwverse/persona/server/internal/healthhost/history"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// The compiled Health module is reached only through healthhost; authority gates keep CLAIMED from reviving it.
func (s *Service) healthRoutes(catalogDir string) {
	healthhistory.Routes(s.handle, func() any { return s.store() })
	if l, ok := healthhost.New(s.moduleSwitch, healthHost{s: s, catalogDir: catalogDir}); ok {
		s.healthMod = l
		l.Routes(healthhost.GateHealthRoutes(s.handle, s.legacyHealthOn, func() bool {
			return s.healthProjection(context.Background(), false).Authority == healthhost.AuthorityClaimed
		}))
	}
}

// serveHealthCompat intercepts only the closed set of old Health entry points. LEGACY returns false and the original
// router runs unchanged; history never matches and therefore always stays with R.
func (s *Service) serveHealthCompat(w http.ResponseWriter, r *http.Request) bool {
	transport, _ := s.ext.(healthhost.CompatTransport)
	water := healthhost.NewWaterExtensions(s.hub)
	if water == nil {
		water = healthhost.NewWaterExtensions(s.ext)
	}
	return healthhost.CompatWithWater(w, r, func() healthhost.Projection {
		return s.healthProjection(r.Context(), false)
	}, transport, water)
}

var errHealthDisabled = spacework.ErrHealthDisabled

func (s *Service) healthProjection(ctx context.Context, force bool) healthhost.Projection {
	return s.moduleChanges.HealthProjection(ctx, s.healthMod != nil, s.ext, s.currentStore(), force)
}
func (s *Service) healthClaimed(ctx context.Context) bool {
	return healthhost.Claimed(s.healthProjection(ctx, false))
}

// healthOn controls feature visibility; legacyHealthOn admits compiled-module business calls only in LEGACY.
func (s *Service) healthOn() bool { return s.healthProjection(context.Background(), false).Feature }
func (s *Service) legacyHealthOn() bool {
	return s.healthMod != nil && s.healthProjection(context.Background(), false).Legacy
}
func (s *Service) healthWriteDisabled(ctx context.Context, machine, sid string) bool {
	return spacework.HealthWriteDisabled(ctx, s.healthOn(), machine, sid, s.session, s.selfSpace, s.readNotedSpaces)
}
func (s *Service) healthReminders(ctx context.Context) {
	if s.legacyHealthOn() {
		s.healthMod.ReminderLoop(ctx)
	}
}

func (s *Service) healthOfflineCacheFallback(ctx context.Context, machine, session, name string, args json.RawMessage, origin string, assistant bool, visitor string, callerGuest bool, guestErr error, meta *assistantwire.PhoneFallbackMeta) (proto.ToolResult, bool) {
	if meta == nil || name != "phone_health_summary" || !s.legacyHealthOn() {
		return proto.ToolResult{}, false
	}
	space, known := s.callerSpaceKnown(ctx, machine, session, false)
	return s.healthMod.OfflineCacheFallback(ctx, assistantwire.HealthOfflineFallbackRequest{Tool: name, Args: args, Fallback: meta, Caller: assistantwire.HealthOfflineCaller{
		Assistant: assistant, Guest: callerGuest, GuestErr: guestErr != nil, Visitor: visitor, Room: s.isRoom(session),
		InboxModelCall: s.isInboxModelCall(ctx, machine, session, origin), WebBundleReview: extwire.IsWebBundleReviewSession(session),
		PageRoutine: s.isPageRoutineConversation(ctx, machine, session), Aside: ctx.Value(asideCallerKey{}) != nil, CallerSpace: space, CallerSpaceKnown: known,
	}})
}
func (s *Service) healthCredentialRevoked(ctx context.Context, credID string) {
	if credID != "" && s.legacyHealthOn() {
		s.healthMod.CredentialRevoked(ctx, credID)
	}
}

func (s *Service) healthItems(ctx context.Context) (items []string, present bool, err error) {
	if !s.legacyHealthOn() {
		return nil, false, nil
	}
	items, err = s.healthMod.Items(ctx)
	return items, true, err
}
func (s *Service) healthWorkoutReceived(ctx context.Context, w assistantwire.StrengthWorkout) error {
	if s.healthMod == nil {
		return nil
	}
	if !s.legacyHealthOn() {
		return errHealthDisabled
	}
	return s.healthMod.WorkoutReceived(ctx, w)
}
func withHealth(caps []string, svc *Service) []string {
	on := svc != nil && svc.healthOn() || svc == nil && healthhost.InBuild(moduleswitch.Set{})
	return spacework.FilterHealthCapabilities(caps, on)
}

// healthHost is the core as the Health module reaches it (healthhost.Host).
type healthHost struct {
	s          *Service
	catalogDir string // Options.HealthCatalogDir; the module reads it once, when it is made (health.New)
}

func healthAs[T any](value any) T                                 { out, _ := value.(T); return out }
func (h healthHost) Logf(format string, args ...any)              { h.s.logf(format, args...) }
func (h healthHost) CatalogDirectory() string                     { return h.catalogDir }
func (h healthHost) Event(ctx context.Context, ev map[string]any) { h.s.event(ctx, ev) }
func (h healthHost) Lang(ctx context.Context) i18n.Lang           { return h.s.lang(ctx) }
func (h healthHost) Timezone(ctx context.Context) string          { return h.s.settings(ctx).Timezone }
func (h healthHost) Location(ctx context.Context) *time.Location  { return h.s.location(ctx) }
func (h healthHost) Standby(ctx context.Context) bool             { return h.s.hello(ctx).Assistant.Standby }
func (h healthHost) QuietPush(ctx context.Context) bool           { return h.s.hello(ctx).QuietPush }
func (h healthHost) UIVersion() int                               { return extension.UIVersion }
func (h healthHost) RunCtx() context.Context                      { return h.s.runCtx() }
func (h healthHost) StrengthAtlasEnabled(ctx context.Context) bool {
	return h.s.settings(ctx).on(featurechannel.FeatureHealthStrengthAtlas())
}
func (h healthHost) Settings() healthhost.Settings { return h.s.store() }
func (h healthHost) IntakeStore() healthhost.IntakeStore {
	return healthAs[healthhost.IntakeStore](h.s.store())
}
func (h healthHost) ImportStore() healthhost.ImportStore {
	return healthAs[healthhost.ImportStore](h.s.store())
}
func (h healthHost) ArchiveStore() healthhost.ArchiveStore {
	return healthAs[healthhost.ArchiveStore](h.s.store())
}
func (h healthHost) OfflineCacheStore() healthhost.OfflineCacheStore {
	return healthAs[healthhost.OfflineCacheStore](h.s.store())
}
func (h healthHost) StrengthStore() healthhost.StrengthStore {
	return healthAs[healthhost.StrengthStore](h.s.store())
}
func (h healthHost) WaterExtensions() healthhost.WaterExtensions {
	if water := healthAs[healthhost.WaterExtensions](h.s.hub); water != nil {
		return water
	}
	return healthhost.NewWaterExtensions(h.s.ext)
}
func (h healthHost) Notify(ctx context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error) {
	ctx = withCardLedger(ctx, cardHealthWater, n.SessionID)
	res, err := h.s.hub.NotifyRequest(ctx, NotifyRequest{Notification: n})
	if err == nil {
		h.s.noteCardResult(ctx, cardHealthWater, n, res)
	}
	return res, err
}
func (h healthHost) FitPage(view *wire.View, version int, l i18n.Lang) error {
	slot, _ := extension.Slot("extension_page")
	_, err := extension.Fit(view, slot, version, l)
	return err
}
func (s *Service) healthStrengthAtlasView(v Settings) *bool {
	if !s.healthOn() {
		return nil
	}
	on := v.on(featurechannel.FeatureHealthStrengthAtlas())
	return &on
}
func (s *Service) healthStrengthAtlasChanged(ctx context.Context) {
	if s.legacyHealthOn() {
		s.healthMod.StrengthAtlasChanged(ctx)
	}
}
func (h healthHost) CardShown(ctx context.Context, c assistantwire.StrengthCard) {
	row := db.AssistantViewRow{ID: c.ID, Conversation: c.Conversation, MachineID: c.MachineID, View: c.View, Version: c.Version, CreatedAt: c.At, UpdatedAt: c.At}
	out, err := views.StoredView(row)
	if err != nil {
		h.s.logf("Health card: %v", err)
		return
	}
	body, err := json.Marshal(map[string]any{"view": out})
	if err != nil {
		h.s.logf("Health card: %v", err)
		return
	}
	h.s.broadcastFeedItem(ctx, c.Conversation, FeedItem{ID: c.FeedID, Conversation: c.Conversation, At: c.At, Kind: assistantwire.FeedView, Ref: c.ID, Body: body})
}
func (h healthHost) CardChanged(ctx context.Context, c assistantwire.StrengthCard) {
	if c.CreatedAt.IsZero() {
		if st, ok := h.s.store().(views.ViewStore); ok {
			if row, err := st.AssistantView(ctx, c.Conversation, c.ID); err == nil {
				c.CreatedAt = row.CreatedAt
			} else {
				h.s.logf("Health card timestamp: %v", err)
			}
		}
	}

	v, err := wire.ParseAssistantView(c.View)
	if err != nil {
		h.s.logf("Health card: %v", err)
		return
	}
	h.s.conversationEvent(ctx, c.Conversation, assistantwire.AssistantViewEvent{Conversation: wireids.ConversationID(c.Conversation),
		Type: assistantwire.AssistantViewChanged, View: wire.AssistantView{ID: c.ID, Conversation: c.Conversation, Version: c.Version, View: *v, CreatedAt: c.CreatedAt, UpdatedAt: c.At}})
}
func (h healthHost) PageLink(ctx context.Context, ui, state string) string {
	base := h.s.webBase(ctx)
	if base == "" {
		return ""
	}
	return deeplink.Web(base, deeplink.Extension("-health-intake", ui, state))
}
