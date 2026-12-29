package assistant

import (
	"context"
	"path"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/infotagcap"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/spacestore"
	"github.com/nwverse/persona/server/internal/assistant/trackdispatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// The assistant's tracks (#13104, docs/assistant/health.md): a track is a named place the assistant's conversations
// run in, of a kind (a domain space is one kind), with a directory of its own. Its conversations name it by its slug
// in the field the wire calls space (Session.Space, StartParams.Space, ?space=). The main space ("") is the
// assistant's own directory and is no entry; the health space is the built-in entry, which the manager supplies.
// Every decision on how a track's information is used (the lock screen and channels, extensions, the knowledge base,
// handing it out, the other conversations' file tools) is usage's (usage.go), by the information's categories and the
// scene: a track takes part only through its default categories, never its name or kind.

// The information categories (docs/assistant/health.md), checked here rather than in the database so adding one is a
// code change with its use rules: infoCategoriesVersion goes up with every change to the list.
const (
	categoryHealth        = "health"
	categoryFinance       = "finance"
	categoryRelationships = "relationships"
	categoryEmotion       = "emotion"
	categoryLegalID       = "legal_id"
	infoCategoriesVersion = 1
)

var infoCategories = []string{categoryHealth, categoryFinance, categoryRelationships, categoryEmotion, categoryLegalID}

// normalCategories are cats as the manager keeps them: known ones only, each once, in order. ok is false when one was
// not a known category (it is left out). The tagging normalizes the same way, on the list its Host hands over.
func normalCategories(cats []string) (out []string, ok bool) {
	return infotagcap.Normalize(cats, infoCategories)
}

// validCategories: every one of cats is a known information category.
func validCategories(cats []string) bool {
	for _, c := range cats {
		if !slices.Contains(infoCategories, c) {
			return false
		}
	}
	return true
}

// Track kinds and templates. A kind is the track's type (its defaults); a template the instructions its conversations
// get. Both are checked here, not in the database.
const (
	trackKindSpace = "space"
	// trackTemplateAssistant is kept for the main track's instructions.
	trackTemplateAssistant = "assistant"
	trackTemplateSpace     = "space"
	trackTemplateHealth    = "health"
)

var trackTemplates = []string{trackTemplateAssistant, trackTemplateSpace, trackTemplateHealth}

// trackEntry is one registered track.
type trackEntry struct {
	Supervisor  string
	Slug        string
	Kind        string
	Title       string
	Icon        string
	Description string
	// DefaultCategories are the information categories everything produced in the track carries at least (the
	// tagging default); the health space's is health.
	DefaultCategories []string
	Template          string
	// DirName is the track's directory, relative to the state directory: data, never derived from the kind. The
	// health space's is the manager's (identity.HealthDirName); a new track's defaults to tracks/<slug>.
	DirName  string
	Builtin  bool
	Archived bool
	// ArchivedAt is when it was archived (nil: it is not).
	ArchivedAt *time.Time
	Revision   int64
	// Config is the track's effective config: its kind's, with the track's template, default categories and override
	// (track_kinds.go). Every decision a kind makes reads it, never the kind's name.
	Config assistantwire.TrackKindConfig
	// Override is what the track sets apart from its kind (config_override), as stored.
	Override []byte
	// BoundExtension and BoundInstallation pin the verified extension installation for an extension-kind space.
	BoundExtension    string
	BoundInstallation string
}

// builtinTracks are the tracks every manager has whatever its store holds: the health space, of kind space, with the
// health template and the health category as its overrides of that kind's defaults, in the manager's health
// directory.
func (s *Service) builtinTracks() []trackEntry {
	e := trackEntry{Slug: SpaceHealth, Kind: trackKindHealth, DefaultCategories: []string{categoryHealth},
		Template: trackTemplateHealth, DirName: identity.HealthDirName(s.id), Builtin: true, Revision: 1}
	e.Config, _ = effectiveTrackConfig(builtinKindConfigs()[trackKindHealth], e.Template, e.DefaultCategories, nil)
	return []trackEntry{e}
}

// defaultTrackDir is where a new track of this manager keeps its directory: tracks/<slug> (tracks-<id>/<slug>), the
// same whatever its kind.
func (s *Service) defaultTrackDir(slug string) string {
	return path.Join(identity.TracksDirName(s.id), slug)
}

// trackStore reads the registry (assistant_tracks).
type trackStore interface {
	Tracks(ctx context.Context) ([]db.Track, error)
}

// trackKindStore reads the user's kinds (assistant_track_kinds).
type trackKindStore interface {
	TrackKinds(ctx context.Context) ([]db.TrackKind, error)
}

var (
	_ trackStore     = (*db.DB)(nil)
	_ trackKindStore = (*db.DB)(nil)
)

// trackRegistryTTL bounds how long the manager keeps what it read of the registry.
// trackRegistryErrTTL is the short negative cache TTL used when extension track kinds fail to load,
// preventing DB/extension stampede while letting publishReady's tracksChanged() invalidate immediately.
const (
	trackRegistryTTL    = 30 * time.Second
	trackRegistryErrTTL = 2 * time.Second
)

// trackRegistry caches the registry: read at most once a TTL, and dropped when the registry changes.
type trackRegistry struct {
	docs         *spacestore.Store
	documentOnce sync.Once
	mu           sync.Mutex
	at           time.Time
	list         []trackEntry
	kinds        trackdispatch.Kinds

	// One wake-up per watched track in this manager. Cache expiry or an unrelated
	// registry edit must not strand existing waiters.
	committed map[trackWait]chan struct{}
}

type trackWait struct{ slug, kind string }

// watchCommit binds to the exact registry entry that passed policy. The normal
// listing can use a stale registry during outages, a new subscription cannot.
func (r *trackRegistry) watchCommit(e trackEntry) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Since(r.at) >= trackRegistryTTL || !slices.ContainsFunc(r.list, func(now trackEntry) bool {
		// A kind can tighten policy without changing the track revision.
		return now.Slug == e.Slug && now.Kind == e.Kind && now.Revision == e.Revision && now.DirName == e.DirName &&
			!now.Archived && !now.Builtin && now.Config.Template == trackTemplateSpace && !now.policy().HidesFromExtensions()
	}) {
		return nil
	}
	if r.committed == nil {
		r.committed = make(map[trackWait]chan struct{})
	}
	key := trackWait{e.Slug, e.Kind}
	if r.committed[key] == nil {
		r.committed[key] = make(chan struct{})
	}
	return r.committed[key]
}

// tracks are the registered tracks, archived ones included: the built-in ones as the manager has them, then those its
// store registered. A row that is not valid here (its slug, template, categories, directory, kind or override) is left
// out and logged: its conversations get the policy of an unknown track, the strictest. So is a row whose kind is not
// enabled (unknown, or newer than this manager). A store that cannot be read leaves the built-in ones (and what it read
// last).
func (s *Service) tracks(ctx context.Context) []trackEntry {
	list, _ := s.registry(ctx)
	return list
}

// trackKinds are the kinds: the built-in ones, then the user's (disabled ones included, saying why).
func (s *Service) trackKinds(ctx context.Context) trackdispatch.Kinds {
	_, kinds := s.registry(ctx)
	return kinds
}

// registry reads (or gives what it read within the TTL of) the tracks and the kinds.
func (s *Service) registry(ctx context.Context) ([]trackEntry, trackdispatch.Kinds) {
	r := &s.trackReg
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.list != nil && time.Since(r.at) < trackRegistryTTL {
		return r.list, r.kinds
	}
	list, kinds := s.builtinTracks(), trackdispatch.BuiltinKinds(builtinKindOrder, builtinKindConfigs())
	if dp, rev, err := trackdispatch.ReadBuiltin(ctx, s.store(), SpaceHealth); err != nil {
		s.logf("tracks: read builtin overrides: %v", err)
	} else if len(list) > 0 && list[0].Slug == SpaceHealth {
		list[0].Config.Dispatch, list[0].Revision = dp, rev
	}
	kinds, complete := kinds.WithExtensions(ctx, s.trackKindsExt, builtinKindOrder, normalKindConfig, s.logf)
	cacheResult := func() ([]trackEntry, trackdispatch.Kinds) {
		if complete || r.list == nil {
			r.list, r.kinds = list, kinds
		}
		r.at = time.Now()
		if !complete {
			r.at = r.at.Add(trackRegistryErrTTL - trackRegistryTTL)
		}
		return r.list, r.kinds
	}
	st, ok := s.store().(trackStore)
	if !ok {
		return cacheResult()
	}
	fallback := func(source string, err error) ([]trackEntry, trackdispatch.Kinds) {
		s.logf("%s: read: %v", source, err)
		if r.list != nil {
			return r.list, r.kinds
		}
		return list, kinds
	}
	if ks, ok := s.store().(trackKindStore); ok {
		rows, err := ks.TrackKinds(ctx)
		if err != nil {
			return fallback("track kinds", err)
		}
		kinds = kinds.WithRows(rows, builtinKindOrder, parseKindConfig, errKindSchema, s.logf)
	}
	rows, err := st.Tracks(ctx)
	if err != nil {
		return fallback("tracks", err)
	}
	for _, row := range rows {
		if row.Builtin || row.Slug == SpaceHealth {
			continue // the built-in ones are the manager's
		}
		e := trackEntry{Supervisor: row.Supervisor, Slug: row.Slug, Kind: row.Kind, Title: row.Title, Icon: row.Icon, Description: row.Description,
			DefaultCategories: row.DefaultCategories, Template: row.Template, DirName: row.DirName,
			Archived: row.ArchivedAt != nil, ArchivedAt: row.ArchivedAt, Revision: row.Revision, Override: row.ConfigOverride,
			BoundExtension: row.BoundExtension, BoundInstallation: row.BoundInstallation}
		if e.Kind == "" {
			e.Kind = trackKindSpace // a row from before kinds were told
		}
		if e.DirName == "" {
			e.DirName = s.defaultTrackDir(e.Slug)
		}
		if !identity.ValidTrackSlug(e.Slug) || !slices.Contains(trackTemplates, e.Template) || !validCategories(e.DefaultCategories) ||
			!trackdispatch.ValidDir(e.DirName) {
			s.logf("tracks: %q is not valid here (categories v%d): left out", e.Slug, infoCategoriesVersion)
			continue
		}
		k, ok := kinds.Find(e.Kind)
		if !ok || k.Disabled() != "" {
			s.logf("tracks: %q is of kind %q, not enabled here: left out", e.Slug, e.Kind)
			continue
		}
		if e.Config, err = effectiveTrackConfig(k.Config(), e.Template, e.DefaultCategories, e.Override); err != nil {
			s.logf("tracks: %q: %v: left out", e.Slug, err)
			continue
		}
		list = append(list, e)
	}
	return cacheResult()
}

// tracksChanged drops what the manager read of the registry, so the next lookup reads it again.
func (s *Service) tracksChanged() { s.invalidateTracks("", "") }

// Invalidate and detach the waiting readers together, before a fresh listing
// can subscribe to the new revision. A failed write only drops cached rows.
func (s *Service) invalidateTracks(slug, kind string) {
	s.prefs.profileFlight.Invalidate()
	s.directionTreeSoon()
	s.directions().SeatsChanged()
	r := &s.trackReg
	r.mu.Lock()
	r.list = nil
	for key, signal := range r.committed {
		if (slug != "" && slug == key.slug) || (kind != "" && kind == key.kind) {
			delete(r.committed, key)
			close(signal)
		}
	}
	r.mu.Unlock()
	s.fleet.told.RulesChanged(toldHost{s})
}

// trackEntryOf is the registered track slug, archived or not.
func (s *Service) trackEntryOf(ctx context.Context, slug string) (trackEntry, bool) {
	if slug == "" {
		return trackEntry{}, false
	}
	for _, e := range s.tracks(ctx) {
		if e.Slug == slug {
			return e, true
		}
	}
	return trackEntry{}, false
}

// trackFocus is the registered track entry's default categories and effective tag focus.
func (s *Service) trackFocus(ctx context.Context, space string) ([]string, []string, bool) {
	e, ok := s.trackEntryOf(ctx, space)
	return e.DefaultCategories, e.Config.TagFocus, ok
}

// trackPolicy is the policy of track space, from what its information carries at least: the main space's (none) has
// every switch off, a registered track's (archived or not) follows its default categories (the health space's, health,
// turns every switch on), and a slug the registry does not know is taken for sensitive (sceneuse.StrictPolicy).
func (s *Service) trackPolicy(ctx context.Context, space string) sceneuse.TrackPolicy {
	if space == "" {
		return usageTables.PolicyOf(infoUse{Known: true})
	}
	e, ok := s.trackEntryOf(ctx, space)
	if !ok {
		return usageTables.PolicyOf(infoUse{SourceTrack: space})
	}
	return e.policy()
}

// denyMainRead: space's track keeps its conversations' pages from the main conversation (TrackPolicy.DeniesMainRead).
func (s *Service) denyMainRead(ctx context.Context, space string) bool {
	return s.trackPolicy(ctx, space).DeniesMainRead()
}

// selfPolicy is the policy of the space conversation self runs in (the assistant's own, all off, for one that cannot
// be told: as before, the tools that reach other conversations then reach the assistant's only).
func (s *Service) selfPolicy(ctx context.Context, self string) sceneuse.TrackPolicy {
	space, _ := s.selfSpace(ctx, self)
	return s.trackPolicy(ctx, space)
}

// ixSpace is the space interaction ix belongs to: its directory's (a directory inside a space counts,
// identity.SpaceAt: this only hides, so a `cd` that left the hook in a subfolder must not show the card, #2368), else
// its conversation's space. spaceOf, which classifies, stays exact.
func (s *Service) ixSpace(ctx context.Context, ix proto.Interaction) string {
	if ix.Cwd != "" {
		return identity.SpaceAt(ix.Cwd)
	}
	if ix.SessionID != "" && ix.MachineID == s.settings(ctx).MachineID {
		space, _ := s.selfSpace(ctx, ix.SessionID)
		return space
	}
	return ""
}

// ixPolicy is the policy of the space interaction ix belongs to (ixSpace).
func (s *Service) ixPolicy(ctx context.Context, ix proto.Interaction) sceneuse.TrackPolicy {
	return s.trackPolicy(ctx, s.ixSpace(ctx, ix))
}

// redactedNotice is what a push or a channel says for something redacted from track space: the health space's notice
// for a track whose default categories carry health (as it always said there), else only that there is news, not
// even which track.
func (s *Service) redactedNotice(ctx context.Context, l i18n.Lang, space string) (title, body string) {
	if floor, _ := s.trackFloor(ctx, space); slices.Contains(floor, categoryHealth) {
		return spaceNotice(l)
	}
	return i18n.T(l, "assistant-health.sensitive_notice_title"), i18n.T(l, "assistant-health.sensitive_notice_body")
}

// sessionSpacePolicyBlocked reports whether session sid lives in an isolated/redacting track on
// settings.MachineID, MainMachineID, hintMachine, or any known device.
func (s *Service) sessionSpacePolicyBlocked(ctx context.Context, hintMachine, sid string, toMain ...bool) bool {
	if sid == "" {
		return false
	}
	if s.selfPolicy(ctx, sid).BlocksTaskTransfer(toMain...) {
		return true
	}
	seen := map[string]bool{}
	checkMachine := func(mid string) bool {
		mid = s.canonical(mid)
		if mid == "" || seen[mid] {
			return false
		}
		seen[mid] = true
		c, ok := s.session(ctx, mid, sid)
		return ok && s.trackPolicy(ctx, runSpace(c)).BlocksTaskTransfer(toMain...)
	}
	cfg := s.settings(ctx)
	if checkMachine(hintMachine) || checkMachine(cfg.MachineID) || checkMachine(cfg.mainRouteMachine()) || checkMachine(s.conversationMachine(ctx, sid, "")) {
		return true
	}
	return slices.ContainsFunc(s.devices(ctx), func(d Device) bool { return checkMachine(d.ID) })
}

func (e trackEntry) policy() sceneuse.TrackPolicy {
	return usageTables.PolicyOf(infoUse{Categories: e.DefaultCategories, Known: true, SourceTrack: e.Slug, Rules: sceneuse.TrackRules(e.DefaultCategories, e.Config.Usage)})
}

// trackKindOf is the kind of track space: the main track's (orchestration) for "", a registered track's own, "" for a
// track the registry does not know.
func (s *Service) trackKindOf(ctx context.Context, space string) string {
	if space == "" {
		return trackKindOrchestration
	}
	e, _ := s.trackEntryOf(ctx, space)
	return e.Kind
}

// trackRules are the usage rules of track space (its effective config's, #13472): none for the main space or a track
// the registry does not know (its information is taken for sensitive anyway).
func (s *Service) trackRules(ctx context.Context, space string) []assistantwire.TrackUsageRule {
	e, _ := s.trackEntryOf(ctx, space)
	return sceneuse.TrackRules(e.DefaultCategories, e.Config.Usage)
}

// trackKnown: slug is the main space ("") or a registered track that is not archived: what a conversation, a task or
// a list may name.
func (s *Service) trackKnown(ctx context.Context, slug string) bool {
	e, ok := s.trackEntryOf(ctx, slug)
	return slug == "" || (ok && !e.Archived)
}

// denyDir is one track directory a node denies the assistant's other conversations (assistant.prepare deny_dirs):
// relative to the machine's home, as assistant.prepare's dir, with its track's slug.
type denyDir struct {
	Dir   string `json:"dir"`
	Track string `json:"track"`
}

// trackDenyDirs are the directories of the registered tracks the assistant's other conversations' Read and Edit are
// denied (DenyMainRead; archived ones too: their files stay), for the node to add to the health spaces it finds itself
// (nodeproto.DenyDirs). The health space is not listed: every node finds every manager's. Never nil: an empty list
// tells the node none is.
func (s *Service) trackDenyDirs(ctx context.Context) []denyDir {
	out := []denyDir{}
	for _, e := range s.tracks(ctx) {
		if e.Builtin || !s.trackPolicy(ctx, e.Slug).DeniesMainRead() {
			continue
		}
		out = append(out, denyDir{Dir: path.Join(compat.StateDir, e.DirName), Track: e.Slug})
	}
	return out
}
