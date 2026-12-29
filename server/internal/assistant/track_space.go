package assistant

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The state block of a SPACE.md: what Persona keeps there, between these two lines (prompts/assistant/space_md.md).
const (
	spaceStateBegin = "<!-- persona:managed:state:begin -->"
	spaceStateEnd   = "<!-- persona:managed:state:end -->"
)

// spaceTrack is an active, non-health space in this manager's tracks directory.
func (s *Service) spaceTrack(ctx context.Context, slug string) (trackEntry, bool) {
	e, ok := s.trackEntryOf(ctx, slug)
	if !ok || e.Builtin || e.Archived || e.Config.Template != trackTemplateSpace || !identity.TrackDirOf(e.DirName, s.id) {
		return trackEntry{}, false
	}
	return e, true
}

// spaceCwd is the directory of space ("" the assistant's own) on d: the health space's, or a track's whose template is
// space (spaceTrack, #13472); "" for a space that has none here, so nothing starts in the assistant's directory in
// its stead.
func (s *Service) spaceCwd(ctx context.Context, d Device, space string) string {
	switch space {
	case "":
		return s.assistantCwd(d)
	case SpaceHealth:
		return s.healthCwd(d)
	}
	if e, ok := s.spaceTrack(ctx, space); ok {
		return identity.StateDirOn(d.Home, d.DataDir, e.DirName)
	}
	return ""
}

// spaceExtensionBinding returns the durable claim pinned when the space was created; the manager verifies it.
func (s *Service) spaceExtensionBinding(ctx context.Context, space string) (exttools.SpaceBinding, bool) {
	e, ok := s.spaceTrack(ctx, space)
	if !ok || e.BoundExtension == "" || e.BoundInstallation == "" {
		return exttools.SpaceBinding{}, false
	}
	k, ok := s.trackKinds(ctx).Find(e.Kind)
	if !ok || !k.OwnedBy(e.BoundExtension) {
		return exttools.SpaceBinding{}, false
	}
	return exttools.SpaceBinding(connector.NewSpaceBinding(space, e.Kind, e.BoundExtension, e.BoundInstallation)), true
}

func (s *Service) verifySpaceExtension(ctx context.Context, space, extension string) bool {
	b, ok := s.spaceExtensionBinding(ctx, space)
	v, verifier := s.ext.(exttools.SpaceBinder)
	return ok && verifier && (extension == "" || b.Extension() == extension) && v.VerifySpaceExtension(ctx, b)
}

func (s *Service) extensionSpaceCall(ctx context.Context, machine, session string) (string, bool, exttools.SpaceBinding) {
	space, known := s.callerSpaceKnown(ctx, machine, session, false)
	if machine == "" && session == "" {
		known = true
	}
	if space == SpaceHealth { // the builtin Health space binds only to the exact claimed installation generation
		return space, known, s.healthTell().HealthSpaceBinding(ctx, known, session)
	}
	binding, _ := s.spaceExtensionBinding(ctx, space)
	return space, known, binding
}

func (s *Service) spaceTracks(ctx context.Context) []string {
	var out []string
	for _, e := range s.tracks(ctx) {
		if _, ok := s.spaceTrack(ctx, e.Slug); ok {
			out = append(out, e.Slug)
		}
	}
	slices.Sort(out)
	return out
}

func trackRel(e trackEntry) string { return path.Join(compat.StateDir, e.DirName) }

func (s *Service) trackSpaceNode(machine string) bool {
	nodes, ok := s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	return ok && nodes.NodeAnnounced(machine, nodeproto.TrackSpaces)
}

// spaceClaudeMD is the space baseline the node follows with the track's SPACE.md.
func (s *Service) spaceClaudeMD(ctx context.Context, here string, e trackEntry, workGuide bool) string {
	hello := s.hello(ctx)
	d := prompts.AssistantSpaceClaudeMD{AutoCompact: s.automaticCompactPolicy(ctx), Owner: strings.TrimSpace(hello.Owner), Assistant: hello.AssistantName, Title: oneLine(e.Title), DirName: e.DirName,
		Language: answerLanguage(hello.Locale), WorkGuide: workGuide, CollaborationRoles: s.collaborationRolesEnabled(ctx)}
	if e.Config.Domain == "general" && spaceprofileadapt.FromConfig(e.Slug, e.DirName, e.Config, "").Domain == "general" {
		d.Notes = s.notes(ctx)
	}
	if d.Title == "" {
		d.Title = e.Slug
	}
	devices := s.devices(ctx)
	if i := slices.IndexFunc(devices, func(d Device) bool { return d.ID == here }); i >= 0 {
		if cwd := s.assistantCwd(devices[i]); cwd != "" {
			d.StateDir = path.Dir(cwd)
		}
	}
	return prompts.RenderAssistantSpaceClaudeMD(d)
}

// initialSpaceMD is track e's first SPACE.md, in the owner's language.
func (s *Service) initialSpaceMD(ctx context.Context, e trackEntry) string {
	return prompts.RenderInitialSpaceMD(convpins.DirectionLang(s.lang(ctx)), e.Title, e.Slug)
}

// prepareTrackSoon initializes new documents even when no computer is online.
func (s *Service) prepareTrackSoon(slug string) {
	ctx := s.runCtx()
	if e, ok := s.spaceTrack(ctx, slug); ok {
		if docs := s.spaceDocs(); docs != nil {
			if err := docs.InitNew(ctx, slug, s.initialSpaceMD(ctx, e)); err != nil {
				s.logf("space document: initialize %q: %v", slug, err)
			}
		}
	}
}

func (s *Service) spaceConversationDispatch(ctx context.Context, space string) *assistantwire.TrackDispatchDefaults {
	space = strings.TrimSpace(space)
	if space == SpaceHealth {
		if e, ok := s.trackEntryOf(ctx, SpaceHealth); ok {
			return e.Config.Dispatch
		}
		return nil
	}
	if t, ok := s.spaceTrack(ctx, space); ok {
		return t.Config.Dispatch
	}
	return nil
}
