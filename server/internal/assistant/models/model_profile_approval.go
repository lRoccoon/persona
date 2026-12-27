package models

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ModelProfileEdit is the exact before/after image shown on the phone. Its apply neither recaptures nor rebases:
// the catalog revision and the complete target profile must still match, or nothing is written.
type ModelProfileEdit struct {
	id       string
	revision int64
	before   ModelProfile
	after    ModelProfile
	changed  []string
	capture  bool
	guard    settings.PayloadGuardVerdict
	digest   string
}

// PrepareModelProfileEdit reads and validates one target under the profile lock, but performs no write.
func (c *Component) PrepareModelProfileEdit(ctx context.Context, id string, capture bool, purposes map[string]assistantwire.ModelBinding, launchers map[string]*LauncherModels) (*ModelProfileEdit, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errors.New("profile id is required; use model_profiles_list")
	}
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	ctx = c.freshModelRead(ctx)
	ps, err := c.ModelProfilesLocked(ctx)
	if err != nil {
		return nil, err
	}
	if len(ps.Profiles) == 0 {
		return nil, ErrModelProfileEmpty
	}
	i := slices.IndexFunc(ps.Profiles, func(p ModelProfile) bool { return p.ID == id })
	if i < 0 {
		return nil, ErrModelProfileNotFound
	}
	before := CloneModelProfile(ps.Profiles[i])
	after := CloneModelProfile(before)
	if capture {
		purposes, launchers, tiers, err := c.CaptureModels(ctx)
		if err != nil {
			return nil, err
		}
		after.Purposes, after.Launchers = purposes, launchers
		if c.collaborationRolesEnabled(ctx) {
			after.Tiers = tiers
		}
	} else {
		if len(purposes) > 0 && after.Purposes == nil {
			after.Purposes = map[string]assistantwire.ModelBinding{}
		}
		for id, b := range purposes {
			after.Purposes[id] = b
		}
		if len(launchers) > 0 && after.Launchers == nil {
			after.Launchers = map[string]LauncherModels{}
		}
		for name, patch := range launchers {
			// Remove before validation so a retired launcher can be dropped without admitting stale references.
			if patch == nil {
				delete(after.Launchers, name)
				continue
			}
			fields := after.Launchers[name]
			edits := LauncherModelFields(patch, nil)
			for i, f := range LauncherModelFields(&fields, nil) {
				if *edits[i].Set != nil {
					*f.Set = ProfileValue(**edits[i].Set)
				}
			}
			after.Launchers[name] = fields
		}
	}
	if err := c.CheckModelProfileForSave(ctx, &after, before.Tiers); err != nil {
		return nil, err
	}
	edit := &ModelProfileEdit{id: id, revision: ps.Revision, before: before, after: after, changed: ModelProfileChangedFields(before, after), capture: capture}
	edit.guard, edit.digest, err = c.profileEditBasis(ctx, edit)
	return edit, err
}

func (p *ModelProfileEdit) ID() string                          { return p.id }
func (p *ModelProfileEdit) Revision() int64                     { return p.revision }
func (p *ModelProfileEdit) Before() ModelProfile                { return CloneModelProfile(p.before) }
func (p *ModelProfileEdit) After() ModelProfile                 { return CloneModelProfile(p.after) }
func (p *ModelProfileEdit) Changed() []string                   { return slices.Clone(p.changed) }
func (p *ModelProfileEdit) Capture() bool                       { return p.capture }
func (p *ModelProfileEdit) Guard() settings.PayloadGuardVerdict { return p.guard }
func (p *ModelProfileEdit) Digest() string                      { return p.digest }

func (c *Component) profileEditBasis(ctx context.Context, p *ModelProfileEdit) (settings.PayloadGuardVerdict, string, error) {
	var guard settings.PayloadGuardVerdict
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return guard, "", err
	}
	ctx = WithManagedSnapshot(ctx, stored)
	if !p.capture {
		guard = settings.EvaluateProfileBindingsGuard(p.before, p.after,
			func(id string) bool { return c.IsAPIProvider(ctx, id) },
			func(name string) bool { return c.IsAPILauncher(ctx, name) },
			func(b assistantwire.ModelBinding) string { return c.BindingAPIWarning(ctx, "api", b) })
		if guard.ReversibleOK() && !p.canRestoreLaunchers(stored) {
			guard = guard.WithoutRestore()
		}
	}
	basis, err := c.modelEvaluator(ctx).profileBindingDigest(p.after.Purposes, p.after.Launchers)
	return guard, bindingDigest(basis, guard.DecisionClass(), guard.ReversibleOK(), p.after.Purposes, p.after.Launchers, p.after.Tiers), err
}

// Cardless edits need an exact inverse. New entries can be removed with null. For existing
// entries, check the old fields against both the tool's stricter ID rules and today's catalog.
func (p *ModelProfileEdit) canRestoreLaunchers(stored []StoredLauncher) bool {
	for name, old := range p.before.Launchers {
		next, kept := p.after.Launchers[name]
		if kept && reflect.DeepEqual(next, old) {
			continue
		}
		fields := LauncherModelFields(&next, nil)
		for i, f := range LauncherModelFields(&old, nil) {
			// A field-level null selects the launcher default. It cannot restore an omitted field.
			if *f.Set == nil && *fields[i].Set != nil {
				return false
			}
			if *f.Set != nil && !validManagedLauncherValue(f.Name, **f.Set) {
				return false
			}
		}
		restore := ModelProfile{ID: p.id, Name: p.before.Name, Launchers: map[string]LauncherModels{name: old}}
		if CheckModelProfile(&restore, stored) != nil || len(restore.Launchers) == 0 {
			return false
		}
	}
	return true
}

// ApplyModelProfileEdit commits the approved image without recapturing or rebasing it.
func (c *Component) ApplyModelProfileEdit(ctx context.Context, p *ModelProfileEdit) error {
	ctx = c.freshModelRead(ctx)
	_, err := c.SaveModelProfile(ctx, &p.revision, p.id, ProfileActor{Kind: "assistant"}, func(current *ModelProfile, exists bool) error {
		if !exists || !ProfileSaveImageEqual(*current, p.before) {
			return ErrModelProfileConflict
		}
		_, digest, err := c.profileEditBasis(ctx, p)
		if err != nil {
			return err
		}
		if digest != p.digest {
			return ErrModelProfileConflict
		}
		*current = CloneModelProfile(p.after)
		return nil
	})
	if errors.Is(err, ErrModelProfileConflict) {
		return fmt.Errorf("the model profiles changed after the card was shown, so nothing was saved: %w: %w", approvalops.ErrStale, err)
	}
	return err
}

func (c *Component) PrepareModelProfileRemoval(ctx context.Context, tool string) (ModelProfileApproval, error) {
	c.LockModels()
	defer c.UnlockModels()
	return c.modelProfileRemovalApprovalLocked(ctx, tool)
}

func (c *Component) modelProfileRemovalApprovalLocked(ctx context.Context, tool string) (ModelProfileApproval, error) {
	ps, err := c.ModelProfilesLocked(ctx)
	if err != nil {
		return ModelProfileApproval{}, err
	}
	state, err := c.ReadModelProfileState(ctx)
	if err != nil {
		return ModelProfileApproval{}, err
	}
	proposal := ModelProfileApproval{Revision: ps.Revision, active: state.Active, digest: bindingDigest(tool, state.Active, state.RoleRevision, state.NextRollbackID)}
	lang := c.host.Lang(ctx)
	switch {
	case tool == "model_profile_clear":
		names := make([]string, 0, len(ps.Profiles))
		for _, p := range ps.Profiles {
			names = append(names, p.Name)
		}
		saved := strings.Join(names, ", ")
		if saved == "" {
			saved = i18n.T(lang, "assistant-settings_tool.none")
		}
		proposal.Display = i18n.T(lang, "assistant-model_profiles.confirm_clear",
			i18n.Args{"profiles": i18n.Verbatim(saved), "rollbacks": len(state.RollbackStack())})
	case state.Active == "":
		proposal.Display = i18n.T(lang, "assistant-model_profiles.confirm_already_inactive")
	default:
		name := state.Active
		if i := slices.IndexFunc(ps.Profiles, func(p ModelProfile) bool { return p.ID == state.Active }); i >= 0 {
			name = fmt.Sprintf("%s (%s)", ps.Profiles[i].Name, state.Active)
		}
		proposal.Display = i18n.T(lang, "assistant-model_profiles.confirm_deactivate",
			i18n.Args{"profile": i18n.Verbatim(name)})
	}
	return proposal, nil
}

func (c *Component) ApplyApprovedModelProfileRemoval(ctx context.Context, tool string, approved ModelProfileApproval) error {
	c.LockModels()
	fresh, err := c.modelProfileRemovalApprovalLocked(ctx, tool)
	if err == nil && fresh != approved {
		err = approvalops.ErrStale
	}
	var changed bool
	if err == nil {
		by := ProfileActor{Kind: "assistant"}
		if tool == "model_profile_clear" {
			err = c.ClearModelProfilesLocked(ctx, &approved.Revision, by)
			changed = err == nil
		} else {
			changed, err = c.DeactivateModelProfileLocked(ctx, by)
		}
	}
	c.UnlockModels()
	if err != nil {
		return err
	}
	if changed {
		c.host.ProfileChanged(ctx)
		c.ProfileEvent(ctx, "")
	}
	return nil
}
