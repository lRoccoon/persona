package assistant

import (
	"cmp"
	"context"
	"iter"
	"net/http"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// *Service is every component's platform.Base: each method forwards to the Service method of the same name, so a
// component reaches the store, the hub and the log without *Service. Nothing here holds logic: a change of behaviour
// goes in the method it forwards to. A component's Host adapter holds the Service in a field s and as its platform.Base
// ({s, s}), and adds only what the component takes from elsewhere; embedding *Service would make the compiler write the
// adapter a wrapper for each of the Service's thousands of methods (#23973; closedTasksHost still does, #19908).
var (
	_ platform.Base          = (*Service)(nil)
	_ platform.Routes        = (*Service)(nil)
	_ platform.SessionLookup = (*Service)(nil)
	_ platform.Request       = (*Service)(nil)
)

func (s *Service) Store() Store                                  { return s.store() }
func (s *Service) Lang(ctx context.Context) i18n.Lang            { return s.lang(ctx) }
func (s *Service) Location(ctx context.Context) *time.Location   { return s.location(ctx) }
func (s *Service) Hello(ctx context.Context) assistantwire.Hello { return s.hello(ctx) }
func (s *Service) Call(ctx context.Context, device, method string, params, out any) error {
	return s.call(ctx, device, method, params, out)
}
func (s *Service) AppCall(ctx context.Context, app, method string, params, out any) error {
	return s.appCall(ctx, app, method, params, out)
}
func (s *Service) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return s.session(ctx, machine, id)
}
func (s *Service) Sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	return s.sessions(ctx, machine)
}
func (s *Service) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	return s.device(ctx, id)
}
func (s *Service) Devices(ctx context.Context) []assistantwire.Device     { return s.devices(ctx) }
func (s *Service) Publish(ctx context.Context)                            { s.publish(ctx) }
func (s *Service) Event(ctx context.Context, ev map[string]any)           { s.event(ctx, ev) }
func (s *Service) Push(ctx context.Context, n assistantwire.Notification) { s.push(ctx, n) }
func (s *Service) RunCtx() context.Context                                { return s.runCtx() }
func (s *Service) Logf(format string, args ...any)                        { s.logf(format, args...) }
func (s *Service) WebBase(ctx context.Context) string                     { return s.webBase(ctx) }

// The ports (platform/ports.go), forwarded the same way.

func (s *Service) Handle(pattern string, fn http.HandlerFunc) { s.handle(pattern, fn) }
func (s *Service) NodeSession(machine, id string) (proto.Session, bool) {
	return s.nodeSession(machine, id)
}
func (s *Service) DecoratedSession(machine, sid string) (proto.Session, bool) {
	return s.decoratedSession(machine, sid)
}
func (s *Service) RequestLang(r *http.Request) i18n.Lang { return s.requestLang(r) }

// settingsHost connects settings operations to their existing profile and model owners, the Service in a field.
type settingsHost struct {
	platform.Base
	s *Service
}

var _ settings.Host = settingsHost{}

func (h settingsHost) CopyManager() assistantwire.ManagerID {
	return assistantwire.ManagerID(h.s.managerIdentity())
}
func (v *Settings) copyPreferences() settings.CopyPreferences {
	return settings.CopyPreferences{
		assistantwire.CopyMainTasksQuiet:             settings.BindCopyPreference(&v.MainTasksQuiet, quietOn(v.MainTasksQuiet)),
		assistantwire.CopySupervisedTasksQuietUnread: settings.BindCopyPreference(&v.SupervisedTasksQuietUnread, v.supervisedTasksQuietUnreadOn()),
		assistantwire.CopyMainBackgroundFolded:       settings.BindCopyPreference(&v.MainBackgroundFolded, quietOn(v.MainBackgroundFolded)),
		assistantwire.CopyRecentTaskChats:            settings.BindCopyPreference(&v.RecentTaskChats, v.RecentTaskChats != nil && *v.RecentTaskChats),
		assistantwire.CopyIdleAutoCompact:            settings.BindCopyPreference(&v.IdleAutoCompact, idleAutoCompactOf(*v)),
	}
}
func (h settingsHost) ReadCopyPreferences(ctx context.Context) (settings.CopyPreferences, bool, error) {
	v, ok := h.s.savedSettings(ctx)
	if !ok {
		return nil, false, errAssistantSettingsUnread
	}
	return v.copyPreferences(), v.settingsV2On(), nil
}
func (h settingsHost) UpdateCopyPreferences(ctx context.Context, fn func(settings.CopyPreferences, bool) error) error {
	_, err := h.s.updateSettings(ctx, func(v *Settings) error { return fn(v.copyPreferences(), v.settingsV2On()) })
	return err
}
func (h settingsHost) CopySettingsChanged(ctx context.Context) {
	h.s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{Type: assistantwire.SettingsChangedEventType, Manager: h.CopyManager()})
	h.s.settingsChanged(ctx)
}
func (h settingsHost) RelayCopyTarget(ctx context.Context, req assistantwire.SettingsCopyRelay) (assistantwire.SettingsCopyOutcome, error) {
	var out assistantwire.SettingsCopyOutcome
	err := h.s.appCall(ctx, assistantwire.AppSettings, assistantwire.AppSettingsCopyTarget, req, &out)
	return out, err
}

func (h settingsHost) SettingsV2Enabled(ctx context.Context) bool { return h.s.SettingsV2Enabled(ctx) }

func (h settingsHost) ManagerSettings(ctx context.Context) iter.Seq[assistantwire.Setting] {
	return func(yield func(assistantwire.Setting) bool) {
		for _, s := range h.s.managedOwnSettings(ctx) {
			if !yield(s.Setting) {
				return
			}
		}
	}
}

func (h settingsHost) ListExtensionSettings(ctx context.Context, filter assistantwire.SettingsFilter) (assistantwire.SettingsCatalog, error) {
	if ext, ok := h.s.ext.(interface {
		ListExtensionSettings(context.Context, assistantwire.SettingsFilter) (assistantwire.SettingsCatalog, error)
	}); ok {
		return ext.ListExtensionSettings(ctx, filter)
	}
	return assistantwire.SettingsCatalog{}, nil
}

func (h settingsHost) SkipLegacySetting(key string) bool { return moduleSettingKeys[key] }

func (h settingsHost) RunHubSetting(ctx context.Context, call assistantwire.ToolCall) proto.ToolResult {
	return h.s.appTool(ctx, AppSettings, call, call.Arguments)
}

func (h settingsHost) AskSetting(ctx context.Context, card proto.Interaction) (proto.Resolution, error) {
	return h.s.ask(ctx, card)
}

func (h settingsHost) WaitSetting(ctx context.Context, card proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error) {
	return h.s.waitPreparedCard(ctx, card, op)
}

func (h settingsHost) EnsureSettingsReadable(ctx context.Context) error {
	return h.s.ensureSettingsReadable(ctx)
}

func (h settingsHost) UpdateLabsSeen(ctx context.Context, update func([]string) ([]string, error)) ([]string, error) {
	saved, err := h.s.updateSettings(ctx, func(v *Settings) error {
		var err error
		v.LabsSeen, err = update(v.LabsSeen)
		return err
	})
	return saved.LabsSeen, err
}

func (h settingsHost) BroadcastLabsSeen(ctx context.Context, event assistantwire.LabsSeenEvent) {
	h.s.broadcastEvent(ctx, event)
}

func (h settingsHost) ReadTierProfiles(ctx context.Context) (int64, []assistantwire.ModelProfile, error) {
	h.s.models().LockModels()
	defer h.s.models().UnlockModels()
	ps, err := h.s.models().ModelProfilesLocked(ctx)
	return ps.Revision, ps.Profiles, err
}

func (h settingsHost) ListTierProfiles(ctx context.Context) (string, []assistantwire.ModelProfile, error) {
	v, err := h.s.models().ModelProfilesView(ctx)
	if err != nil {
		return "", nil, err
	}
	profiles := make([]assistantwire.ModelProfile, 0, len(v.Profiles))
	for _, p := range v.Profiles {
		profiles = append(profiles, p.ModelProfile)
	}
	return v.Active, profiles, nil
}

func (h settingsHost) SaveTierProfiles(ctx context.Context, edit func(int64, []assistantwire.ModelProfile, time.Time) ([]string, error)) (string, error) {
	return h.s.models().SaveTierProfiles(ctx, edit)
}

func (h settingsHost) CheckEditedTiers(tiers map[string]assistantwire.ModelTier, edited string, before *assistantwire.ModelTier) error {
	if err := models.CheckModelTiers(tiers); err != nil {
		return err
	}
	if tier, ok := tiers[edited]; ok {
		return models.CheckTierModel(edited, tier, before)
	}
	return nil
}

func (h settingsHost) ManagedTierLaunchers(ctx context.Context) iter.Seq2[string, bool] {
	return func(yield func(string, bool) bool) {
		for _, l := range h.s.models().StoredLaunchers(ctx) {
			if !yield(l.Name, l.Kind != "api" || models.MessagesAPI(l.API)) {
				return
			}
		}
	}
}

func (h settingsHost) ComputerTierLaunchers(ctx context.Context, refresh bool) []string {
	var names []string
	for _, m := range h.s.models().ZshrcLaunchers(ctx, refresh) {
		for _, l := range m.Launchers {
			names = append(names, l.Name)
		}
	}
	return names
}

func (h settingsHost) TierPermissionModes(ctx context.Context, launcher string) []string {
	return h.s.models().PermissionModesForLauncher(ctx, "", launcher, nil)
}

func (h settingsHost) ModelLedBundleManager() assistantwire.ManagerID { return h.CopyManager() }

func (h settingsHost) ReadModelLedBundleSnapshot(ctx context.Context) (settings.ModelLedBundleSnapshot, error) {
	return h.s.readModelLedBundleSnapshot(ctx)
}

func (h settingsHost) ApplyModelLedBundleSettings(ctx context.Context, keys []assistantwire.ModelLedBundleSettingKey) (settings.ModelLedBundleValues, error) {
	var batchChanged bool
	saved, err := h.s.updateSettings(ctx, func(v *Settings) error {
		batchChanged = settings.ApplyModelLedSettingKeys(keys, &v.OrchestrationPolicy, &v.AgentCardSupervision,
			&v.AgentCardsToOwner, &v.TaskLessons, &v.AutoSupervisionMode, &v.AutoSupervisionMessages, &v.AutopullIdleDirections, &v.SupervisionBatchMinutes)
		return nil
	})
	if err != nil {
		return settings.ModelLedBundleValues{}, err
	}
	h.s.settingsChanged(ctx)
	if batchChanged {
		h.s.rescheduleSupervision()
	}
	return h.s.modelLedBundleValues(ctx, h.s.effective(ctx, saved)), nil
}

func (h settingsHost) ApplyModelLedBundleTrust(ctx context.Context, initial, working map[string]bool) error {
	return h.s.applyTrustBatch(ctx, initial, working)
}

func (s *Service) modelLedBundleValues(ctx context.Context, eff Settings) settings.ModelLedBundleValues {
	return settings.NewModelLedBundleValues(orchestrationPolicyOf(eff), agentCardSupervisionOf(eff),
		eff.TaskLessons != nil && *eff.TaskLessons, supervisionModeOf(eff), autopullIdleDirectionsOf(eff),
		supervisionBatchMinutesOf(eff), s.hello(ctx).Assistant.SupervisionBatchMinutes != nil)
}

func (s *Service) readModelLedBundleSnapshot(ctx context.Context) (settings.ModelLedBundleSnapshot, error) {
	s.prefs.mu.Lock()
	s.prefs.at = time.Time{}
	s.prefs.mu.Unlock()
	cfg, ok := s.settingsLastGood(ctx)
	if !ok {
		return settings.ModelLedBundleSnapshot{}, errAssistantSettingsUnread
	}
	var haveTrust map[string]bool
	if s.store() != nil {
		var err error
		if haveTrust, err = s.trustedKindsErr(ctx); err != nil {
			return settings.ModelLedBundleSnapshot{}, err
		}
	}
	rawDevs := s.devices(ctx)
	devs := make([]settings.ModelLedDeviceInfo, 0, len(rawDevs))
	for _, d := range rawDevs {
		devs = append(devs, settings.NewModelLedDeviceInfo(d.ID, d.Name, d.SSHHost, settings.NewTrustHome(d.Home, d.HomeReal), d.Online))
	}
	var bound []settings.ModelLedBoundDirectory
	if e, err := s.knowledge.Get(ctx); err == nil && e != nil {
		for _, p := range e.Store.Projects() {
			if !settings.IsActiveProjectStatus(p.Status) {
				continue
			}
			for _, dir := range p.Dirs {
				bound = append(bound, settings.NewModelLedBoundDirectory("", dir, cmp.Or(p.Name, p.Slug)))
			}
		}
	}
	if bs, ok := s.store().(workspaceBoardStore); ok && bs != nil {
		if st, err := bs.WorkspaceBoard(ctx); err == nil {
			for _, c := range st.Cards {
				if !c.Archived && c.MachineID != "" && c.Cwd != "" {
					bound = append(bound, settings.NewModelLedBoundDirectory(s.effectiveBoardMachine(c.MachineID), c.Cwd, c.Title))
				}
			}
		}
	}
	return settings.NewModelLedBundleSnapshot(assistantwire.ManagerID(s.managerIdentity()), s.modelLedBundleValues(ctx, s.effective(ctx, cfg)), haveTrust, devs, bound), nil
}
