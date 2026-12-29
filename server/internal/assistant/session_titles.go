package assistant

import (
	"context"
	titlebook "github.com/nwverse/persona/server/internal/assistant/conversation/titles"
	"path"
	"slices"
	"strings"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// isGenericInteractionTitle reports whether title is empty or a generic placeholder
// (e.g. "Persona", "Claude Code", "assistant") rather than a real conversation, direction, or task title.
func isGenericInteractionTitle(title string) bool {
	t := strings.TrimSpace(title)
	if t == "" || t == "." {
		return true
	}
	return strings.EqualFold(t, "persona") ||
		strings.EqualFold(t, "claude code") ||
		strings.EqualFold(t, "assistant")
}

func interactionTrackPolicyBlocked(pol sceneuse.TrackPolicy) bool {
	return pol.Redacts() || pol.DeniesMainRead() || pol.ConfirmsOutbound()
}

type cachedAgentDirs interface {
	CachedHiddenAgentDirs(id string) ([]proto.HiddenAgentDir, string, bool)
}

func (s *Service) interactionSessionIsAssistant(machine string, sess proto.Session) bool {
	if sess.Assistant {
		return true
	}
	if m, ok := s.fleetMachine(machine); ok && fleetIsAssistant(m, sess) {
		return true
	}
	return false
}

// cachedDirectorySessionSupervised checks active task supervision strictly from loaded in-memory todo state (zero DB).
func (s *Service) cachedDirectorySessionSupervised(machine, sid string) (supervised, loaded bool) {
	key := [2]string{s.canonical(machine), sid}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	if !s.todos.loaded {
		return false, false
	}
	t := s.todos.todos[s.todos.activeBySession[key]]
	return t != nil && t.DoneAt == nil && t.Supervision != nil && t.Supervision.Supervisor != "", true
}

// cachedHiddenByDirectory evaluates agents.hidden_dirs strictly from in-memory caches (zero DB, zero hub RPC).
// If hidden rules or todo supervision caches are unloaded, non-assistant sessions fail closed (treated as hidden).
func (s *Service) cachedHiddenByDirectory(machine string, sess proto.Session, hasSess bool, ixCwd string) bool {
	if s.agentDirs == nil {
		return false
	}
	checkSess := sess
	if !hasSess {
		checkSess = proto.Session{MachineID: machine, Cwd: ixCwd}
	}
	if s.interactionSessionIsAssistant(machine, checkSess) {
		return false
	}
	if checkSess.Cwd == "" && ixCwd == "" {
		return true
	}
	var rules []proto.HiddenAgentDir
	var home string
	if cached, ok := s.agentDirs.(cachedAgentDirs); ok {
		var loaded bool
		rules, home, loaded = cached.CachedHiddenAgentDirs(machine)
		if !loaded {
			return true
		}
	} else {
		var err error
		rules, home, err = s.agentDirs.HiddenAgentDirs(context.Background(), machine)
		if err != nil {
			return true
		}
	}
	patterns := proto.HiddenAgentDirPatterns(rules)
	if len(patterns) == 0 {
		return false
	}
	m, _ := s.fleetMachine(machine)
	if home == "" {
		home = m.Home
	}
	matched := (checkSess.Cwd != "" && proto.DirPatternMatchedOn(checkSess.Cwd, home, m.HomeReal, patterns) != "") ||
		(ixCwd != "" && ixCwd != checkSess.Cwd && proto.DirPatternMatchedOn(ixCwd, home, m.HomeReal, patterns) != "")
	if !matched {
		return false
	}
	supervised, loaded := s.cachedDirectorySessionSupervised(machine, checkSess.SessionID)
	return !loaded || !supervised
}

func (s *Service) lookupNodeSession(machine, sid string) (proto.Session, bool) {
	if machine == "" || sid == "" {
		return proto.Session{}, false
	}
	if sess, ok := s.nodeSession(machine, sid); ok {
		return sess, true
	}
	if canon := s.canonical(machine); canon != "" && canon != machine {
		return s.nodeSession(canon, sid)
	}
	return proto.Session{}, false
}

// interactionSameMachine reports whether otherMachine matches ixMachine after canonicalization.
// Empty ixMachine never matches; a legacy empty otherMachine only matches the configured default machine.
func (s *Service) interactionSameMachine(ixMachine, otherMachine, defaultMachine string) bool {
	canonIx := s.canonical(ixMachine)
	if canonIx == "" {
		return false
	}
	if otherMachine == "" {
		def := s.canonical(defaultMachine)
		return def != "" && def == canonIx
	}
	return s.canonical(otherMachine) == canonIx
}

// safeInteractionSettings returns settings without panicking when s.hub is nil (e.g. unit fixtures).
func (s *Service) safeInteractionSettings(ctx context.Context) (Settings, bool) {
	if s.hub != nil {
		return s.settings(ctx), true
	}
	return s.settingsLastGood(ctx)
}

// cachedSpaceBlocked evaluates space policy strictly from in-memory track registry cache (zero DB).
// Unknown or uncached non-empty spaces fail closed.
func (s *Service) cachedSpaceBlocked(space string) bool {
	if space == "" {
		return false
	}
	if space == SpaceHealth {
		return true
	}
	r := &s.trackReg
	r.mu.Lock()
	list := r.list
	r.mu.Unlock()
	if list == nil {
		return true
	}
	for _, e := range list {
		if e.Slug == space {
			return interactionTrackPolicyBlocked(e.policy())
		}
	}
	return true
}

// interactionSpacePolicyBlocked checks canonicalized cross-machine session space policy (track_registry.go sessionSpacePolicyBlocked
// plus DenyMainRead and directory-hidden checks). Returns (blocked, verified), where verified is true only when a concrete
// space or non-empty Cwd was observed on a matching session (preventing empty stubs from bypassing space checks).
func (s *Service) interactionSpacePolicyBlocked(ctx context.Context, hintMachine, sid string) (blocked, verified bool) {
	if s == nil || sid == "" || s.hub == nil {
		return false, false
	}
	if sp, ok := s.selfSpace(ctx, sid); ok && sp != "" {
		if interactionTrackPolicyBlocked(s.trackPolicy(ctx, sp)) {
			return true, true
		}
		verified = true
	}
	// A card's title is resolved before the card is registered, so this reads no more than the policy needs. With the
	// fleet on, session.get answers from this manager's own rows and a machine it does not follow has no session: the
	// row comes from memory (fleetSessionRow, the same directory, space and hidden flag session.get gives) without the
	// unified state session.get adds, which waits on a publishing snapshot's lock and the archive ledgers (#22157).
	lookup := func(mid string) (proto.Session, bool) {
		if !s.fleetOn() {
			return s.session(ctx, mid, sid)
		}
		m, ok := s.fleetMachine(mid)
		if !ok {
			return proto.Session{}, false
		}
		sess, ok, _ := s.fleetSessionRow(ctx, m, sid)
		return sess, ok
	}
	seen := map[string]bool{}
	checkMachine := func(mid string) bool {
		mid = s.canonical(mid)
		if mid == "" || seen[mid] {
			return false
		}
		seen[mid] = true
		if c, ok := lookup(mid); ok {
			sp := runSpace(c)
			if c.HiddenByDirectory() || s.hiddenByDirectory(mid, c) || interactionTrackPolicyBlocked(s.trackPolicy(ctx, sp)) {
				return true
			}
			if c.Cwd != "" || sp != "" {
				verified = true
			}
		}
		return false
	}
	cfg := s.settings(ctx)
	if checkMachine(hintMachine) || checkMachine(cfg.MachineID) || checkMachine(cfg.mainRouteMachine()) || checkMachine(s.conversationMachine(ctx, sid, "")) {
		return true, true
	}
	if !s.fleetOn() {
		// Only the hub's devices can answer then; with the fleet on, the followed machines below are every one that can.
		for _, d := range s.devices(ctx) {
			if checkMachine(d.ID) {
				return true, true
			}
		}
	}
	for _, m := range s.listFleetMachines(false) {
		if checkMachine(m.ID) {
			return true, true
		}
	}
	return false, verified
}

// cachedConversationTitle looks up one session's stored title from memory in O(1) without DB or map cloning.
func (s *Service) cachedConversationTitle(sid string) (titlebook.View, bool) {
	return s.titles.Cached(sid)
}

// cachedDirectionTitle looks up one leader direction's display name and machine from loaded in-memory state in O(1).
func (s *Service) cachedDirectionTitle(cfg Settings, sid string, stored titlebook.View, hasStored bool) (name, machine string, ok bool) {
	if sid == "" || sid == cfg.Main || !slices.Contains(cfg.Leaders, sid) {
		return "", "", false
	}
	d, known, loaded := s.directions().Cached(sid)
	if !loaded || d.Outside != nil {
		return "", "", false
	}
	if known {
		machine = d.MachineID
	}
	if machine == "" && hasStored {
		machine = stored.MachineID()
	}
	if machine == "" {
		machine = cfg.MachineID
	}
	name = d.ShownName(stored.Title(), nil, false)
	return name, machine, name != ""
}

// resolveInteractionLinkTitle resolves a non-generic linked todo/task title from ix.TaskTitle or s.fleet.rep.links, and the to-do it is of.
func (s *Service) resolveInteractionLinkTitle(ix proto.Interaction, allowNonTask bool) (string, wireids.TodoID) {
	if cand := transcript.Title(ix.TaskTitle); !isGenericInteractionTitle(cand) {
		return cand, ix.Titles.TaskTodo
	}
	if ix.MachineID == "" {
		return "", ""
	}
	canonIx := s.canonical(ix.MachineID)
	r := &s.fleet.rep
	r.mu.RLock()
	l, ok := r.links[[2]string{ix.MachineID, ix.SessionID}]
	if !ok && canonIx != "" && canonIx != ix.MachineID {
		l, ok = r.links[[2]string{canonIx, ix.SessionID}]
	}
	r.mu.RUnlock()
	if ok && (l.Task || allowNonTask) {
		if cand := transcript.Title(l.Title); !isGenericInteractionTitle(cand) {
			return cand, wireids.TodoID(l.TodoID)
		}
	}
	return "", ""
}

// resolveInteractionSessionTitleCached is the pure in-memory hot-path resolver used by withTask:
// zero DB, zero hub RPC, zero map cloning, nil-hub safe, and fail-closed when space or main identity cannot be verified.
func (s *Service) resolveInteractionSessionTitleCached(ix proto.Interaction) proto.Interaction {
	if s == nil || ix.MirrorOf != "" {
		return ix
	}
	if ix.SessionID == "" {
		return ix.WithOwnTitle(ix.SessionTitle) // on no to-do, so not a to-do's
	}
	cleaned := transcript.Title(ix.SessionTitle)
	if !isGenericInteractionTitle(cleaned) {
		ix.SessionTitle = cleaned
		return ix
	}
	ix = ix.WithOwnTitle(ix.SessionTitle) // it names nothing, until it is given a to-do's
	if ix.Private || s.meetingHooks().JustMeNow(ix.MachineID, ix.SessionID) {
		return ix
	}
	sess, hasSess := s.lookupNodeSession(ix.MachineID, ix.SessionID)
	if (hasSess && sess.HiddenByDirectory()) || s.cachedHiddenByDirectory(ix.MachineID, sess, hasSess, ix.Cwd) {
		return ix
	}
	if ix.Cwd != "" && s.cachedSpaceBlocked(identity.SpaceAt(ix.Cwd)) {
		return ix
	}
	sessSpace := ""
	if hasSess {
		sessSpace = runSpace(sess)
		if s.cachedSpaceBlocked(sessSpace) {
			return ix
		}
	}
	// Require explicit cwd or space on the interaction or live node session to verify space policy in-memory.
	localSpaceKnown := ix.Cwd != "" || (hasSess && (sess.Cwd != "" || sessSpace != ""))
	cfg, hasCfg := s.cachedSettingsRead()
	isMain := cfg.Main != "" && ix.SessionID == cfg.Main
	mainChecked := hasCfg || (hasSess && !s.interactionSessionIsAssistant(ix.MachineID, sess))
	if !isMain && mainChecked && localSpaceKnown && ix.MachineID != "" {
		stored, hasStored := s.cachedConversationTitle(ix.SessionID)
		// 1. Canonical direction name from loaded in-memory directions.
		if name, dirMachine, ok := s.cachedDirectionTitle(cfg, ix.SessionID, stored, hasStored); ok &&
			s.interactionSameMachine(ix.MachineID, dirMachine, cfg.MachineID) {
			if cand := transcript.Title(name); !isGenericInteractionTitle(cand) {
				return ix.WithOwnTitle(cand)
			}
		}
		// 2. Stored conversation title from loaded in-memory titles.
		if hasStored && s.interactionSameMachine(ix.MachineID, stored.MachineID(), cfg.MachineID) {
			if cand := transcript.Title(stored.Title()); !isGenericInteractionTitle(cand) {
				return ix.WithOwnTitle(cand)
			}
		}
		// 3. Live node session title (non-main only).
		if hasSess {
			if cand := transcript.Title(sess.Title); !isGenericInteractionTitle(cand) {
				return ix.WithOwnTitle(cand)
			}
		}
	}
	// 4. Linked todo/task title (task titles already live on wire; non-task links require verified local space).
	if cand, todo := s.resolveInteractionLinkTitle(ix, !isMain && mainChecked && localSpaceKnown); cand != "" {
		return ix.WithTodoTitle(cand, todo)
	}
	return ix
}

// resolveInteractionSessionTitle resolves an empty or generic SessionTitle once at interaction ingress/creation
// (waitRegisteredInteraction, ownCard, syncCodexInteractions) with full policy verification.
func (s *Service) resolveInteractionSessionTitle(ctx context.Context, ix proto.Interaction) proto.Interaction {
	resolved, _ := s.resolveInteractionSessionTitleCore(ctx, ix, proto.Session{}, false)
	return resolved
}

// resolveAskUserSessionTitle resolves SessionTitle for toolAskUser, preferring direction/stored/verified titles and
// preserving the calling conversation's own non-generic Title when it was not privacy/policy blocked (e.g. a hub
// conversation row whose Cwd was unset) while still blocking main/private/hidden/isolated sessions.
func (s *Service) resolveAskUserSessionTitle(ctx context.Context, ix proto.Interaction, sess proto.Session, hasSess bool) proto.Interaction {
	resolved, blocked := s.resolveInteractionSessionTitleCore(ctx, ix, sess, hasSess)
	if blocked || !hasSess || !isGenericInteractionTitle(transcript.Title(resolved.SessionTitle)) || sess.Title == "" {
		return resolved
	}
	cfg, hasCfg := s.safeInteractionSettings(ctx)
	isMain := cfg.Main != "" && resolved.SessionID == cfg.Main
	mainChecked := hasCfg || !s.interactionSessionIsAssistant(resolved.MachineID, sess)
	if !isMain && mainChecked {
		if cand := transcript.Title(sess.Title); !isGenericInteractionTitle(cand) {
			resolved = resolved.WithOwnTitle(cand)
		}
	}
	return resolved
}

func (s *Service) resolveInteractionSessionTitleCore(ctx context.Context, ix proto.Interaction, extraSess proto.Session, hasExtraSess bool) (proto.Interaction, bool) {
	if s == nil || ix.SessionID == "" || ix.MirrorOf != "" {
		return ix, false
	}
	cleaned := transcript.Title(ix.SessionTitle)
	if !isGenericInteractionTitle(cleaned) {
		if ix.Titles.SessionTodo == "" { // as it came from its node or from the tool that asks
			return ix.WithOwnTitle(cleaned), false
		}
		ix.SessionTitle = cleaned
		return ix, false
	}
	ix = ix.WithOwnTitle(ix.SessionTitle)
	if ix.Private || s.meetingHooks().JustMeNow(ix.MachineID, ix.SessionID) {
		return ix, true
	}
	sess, hasSess := s.lookupNodeSession(ix.MachineID, ix.SessionID)
	if !hasSess && hasExtraSess {
		sess, hasSess = extraSess, true
	}
	if hasSess {
		if sess.HiddenByDirectory() || s.hiddenByDirectory(ix.MachineID, sess) {
			return ix, true
		}
	} else if ix.Cwd != "" && s.hiddenByDirectory(ix.MachineID, proto.Session{MachineID: ix.MachineID, SessionID: ix.SessionID, Cwd: ix.Cwd}) {
		return ix, true
	}
	if hasExtraSess && (extraSess.HiddenByDirectory() || s.hiddenByDirectory(ix.MachineID, extraSess)) {
		return ix, true
	}
	if ix.Cwd != "" {
		if sp := identity.SpaceAt(ix.Cwd); sp != "" && interactionTrackPolicyBlocked(s.trackPolicy(ctx, sp)) {
			return ix, true
		}
	}
	sessSpace := ""
	if hasSess {
		sessSpace = runSpace(sess)
		if sessSpace != "" && interactionTrackPolicyBlocked(s.trackPolicy(ctx, sessSpace)) {
			return ix, true
		}
	}
	extraSpace := ""
	if hasExtraSess {
		extraSpace = runSpace(extraSess)
		if extraSpace != "" && interactionTrackPolicyBlocked(s.trackPolicy(ctx, extraSpace)) {
			return ix, true
		}
	}
	// When no local space is known (including a stub session row with empty Cwd and empty Space),
	// verify cross-machine space policy via hub instead of skipping it; fail closed if space remains unverified.
	localSpaceKnown := ix.Cwd != "" || (hasSess && (sess.Cwd != "" || sessSpace != "")) || (hasExtraSess && (extraSess.Cwd != "" || extraSpace != ""))
	spaceVerified := localSpaceKnown
	if ix.Cwd == "" && sessSpace == "" && extraSpace == "" && s.hub != nil {
		blocked, hubVerified := s.interactionSpacePolicyBlocked(ctx, ix.MachineID, ix.SessionID)
		if blocked {
			return ix, true
		}
		spaceVerified = spaceVerified || hubVerified
	}
	cfg, hasCfg := s.safeInteractionSettings(ctx)
	isMain := cfg.Main != "" && ix.SessionID == cfg.Main
	isAssistant := (hasSess && s.interactionSessionIsAssistant(ix.MachineID, sess)) ||
		(hasExtraSess && s.interactionSessionIsAssistant(ix.MachineID, extraSess))
	mainChecked := hasCfg || ((hasSess || hasExtraSess) && !isAssistant)
	if !isMain && mainChecked && spaceVerified && ix.MachineID != "" {
		var titles map[string]titlebook.View
		var titlesLoaded bool
		loadTitles := func() map[string]titlebook.View {
			if !titlesLoaded {
				titles, _ = s.titles.Snapshot()
				titlesLoaded = true
			}
			return titles
		}
		// 1. Canonical direction name (active leader conversation, excluding external non-conversation directions).
		if len(cfg.Leaders) > 0 {
			if names := s.directionSessionNames(ctx, cfg, loadTitles()); names != nil {
				if name := names[ix.SessionID]; name != "" {
					if d := s.directions().Of(ix.SessionID); (d == nil || d.Outside == nil) &&
						s.interactionSameMachine(ix.MachineID, s.directionMachine(ctx, cfg, ix.SessionID), cfg.MachineID) {
						if cand := transcript.Title(name); !isGenericInteractionTitle(cand) {
							return ix.WithOwnTitle(cand), false
						}
					}
				}
			}
		}
		// 2. Stored conversation title for the same session and machine.
		if t, ok := loadTitles()[ix.SessionID]; ok && s.interactionSameMachine(ix.MachineID, t.MachineID(), cfg.MachineID) {
			if cand := transcript.Title(t.Title()); !isGenericInteractionTitle(cand) {
				return ix.WithOwnTitle(cand), false
			}
		}
		// 3. Live node session title (non-main sessions only; main's raw first message is never its title).
		if hasSess {
			if cand := transcript.Title(sess.Title); !isGenericInteractionTitle(cand) {
				return ix.WithOwnTitle(cand), false
			}
		}
		if hasExtraSess {
			if cand := transcript.Title(extraSess.Title); !isGenericInteractionTitle(cand) {
				return ix.WithOwnTitle(cand), false
			}
		}
	}
	// 4. Linked todo / task title for this exact session.
	if cand, todo := s.resolveInteractionLinkTitle(ix, !isMain && mainChecked && spaceVerified); cand != "" {
		return ix.WithTodoTitle(cand, todo), false
	}
	return ix, false
}

func feishuSessionNames(sess proto.Session, preferTab bool) (label, secondary string) {
	if tab := sess.DisplayTabName(preferTab); tab != "" {
		if title := transcript.Title(sess.Title); preferTab && title != tab {
			secondary = clip(oneLine(title), 70)
		}
		return tab, secondary
	}
	return agentLabel(sess), ""
}

// feishuDirections takes one snapshot for a card or a whole report. Use the same
// display names as the direction tree, including a name the owner just changed.
func (s *Service) feishuDirections(ctx context.Context) map[string]string {
	cfg := s.settings(ctx)
	if len(cfg.Leaders) == 0 {
		return nil
	}
	titles, _ := s.titles.Snapshot()
	return s.directionSessionNames(ctx, cfg, titles)
}

// feishuDirection names the conversation responsible for the work. The main
// conversation and its background supervisor share the Persona direction.
func (s *Service) feishuDirection(ctx context.Context, t Todo, names map[string]string) string {
	supervisor := t.Origin
	if t.Supervision != nil {
		supervisor = t.Supervision.Supervisor
		if _, _, worker := parseLeaderRef(supervisor); worker {
			supervisor, _ = s.supervisorAboveTask(ctx, t)
		}
	}
	if name, isDirection := names[supervisor]; isDirection {
		if strings.TrimSpace(name) == "" {
			name = supervisor
		}
		return "[" + directionowner.CleanName(name) + "] "
	}
	return "[Persona] "
}

// feishuAgentPlaceParts is feishuAgentPlace's parts: the agent, its computer ("" when it says none), and the session's
// other name when the agent goes by its herdr tab name.
func (s *Service) feishuAgentPlaceParts(ctx context.Context, ix proto.Interaction) (agent, machine, secondary string) {
	agent = transcript.Title(ix.SessionTitle)
	sess, listed := s.nodeSession(ix.MachineID, ix.SessionID)
	if listed {
		if m, found := s.fleetMachine(ix.MachineID); found {
			sess.Assistant = fleetIsAssistant(m, sess)
		}
		if sess.HerdrTabName() != "" {
			preferTab := s.useHerdrTabName(ctx)
			if sess.DisplayTabName(preferTab) != "" {
				agent, secondary = feishuSessionNames(sess, preferTab)
			}
		}
	}
	if agent == "" && ix.Kind == proto.IxScreen {
		if listed {
			agent = fleetview.AgentTitle(fleetlive.SessionTitle(&sess), 60)
		}
		if (agent == "" || agent == ".") && ix.Cwd != "" {
			agent = path.Base(ix.Cwd)
		}
		if agent == "" || agent == "." {
			agent = short(ix.SessionID)
		}
	}
	if agent == "" {
		agent = "Persona"
	}
	agent = clip(oneLine(agent), 70)
	if ix.Kind == proto.IxScreen {
		if m, ok := s.fleetMachine(ix.MachineID); ok && m.Name != "" {
			return agent, clip(oneLine(m.Name), 40), secondary
		}
	}
	if d, ok := s.device(ctx, ix.MachineID); ok && d.Name != "" && agent != "Persona" {
		return agent, clip(oneLine(d.Name), 40), secondary
	}
	if ix.Kind == proto.IxScreen && ix.MachineID != "" {
		return agent, clip(oneLine(ix.MachineID), 40), secondary
	}
	return agent, "", secondary
}
