package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/toolfold"
	"golang.org/x/sync/errgroup"
)

const toolVisibilityKey = "assistant.tool_visibility"

type toolVisibilityBook struct {
	change  sync.Mutex
	current atomic.Pointer[assistantwire.ToolVisibilityPolicies]
}

// transitioning is a distinct pointer. Discovery during invalidation must not put the old policy back in the node's newly cleared cache.
var transitioningToolVisibility = &assistantwire.ToolVisibilityPolicies{}

func (s *Service) readToolVisibility(ctx context.Context) (*assistantwire.ToolVisibilityPolicies, error) {
	var policy *assistantwire.ToolVisibilityPolicies
	if st := s.store(); st != nil {
		found, err := st.Setting(ctx, toolVisibilityKey, &policy)
		if err != nil {
			return nil, err
		}
		if found && policy == nil {
			return nil, errors.New("stored MCP tool visibility policy is null")
		}
	}
	if policy == nil {
		policy = &assistantwire.ToolVisibilityPolicies{}
	}
	if err := foldadapt.NormalizeVisibility(policy); err != nil {
		return nil, err
	}
	return policy, nil
}

func (s *Service) toolVisibilityPolicies(ctx context.Context) (*assistantwire.ToolVisibilityPolicies, bool) {
	book := &s.toolVisibility
	policy := book.current.Load()
	if policy == nil {
		fresh, err := s.readToolVisibility(ctx)
		if err == nil {
			book.current.CompareAndSwap(nil, fresh)
		} else {
			s.logf("mcp visibility: read settings: %v", err)
		}
		policy = book.current.Load()
	}
	return policy, policy != nil && policy != transitioningToolVisibility
}

var visibilityOpen = assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
var visibilityFailClosed = assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityFailClosed}

// Visibility is an additional restriction on the caller's existing tool authorization. Session-less discovery is a registration catalog and confers no call authority.
func (s *Service) toolVisibilityDecision(ctx context.Context, machine, session string, discovery bool) (decision assistantwire.ToolVisibilityDecision) {
	if parent, aside, err := s.asideAuthority(ctx, machine, session, ""); err != nil {
		return visibilityFailClosed
	} else if aside {
		session = parent
	}
	if session != "" && assistantwire.IsConnectingDiscovery(ctx) {
		defer func() {
			if decision.Mode == assistantwire.ToolVisibilityOpen {
				decision.Mode = assistantwire.ToolVisibilityCheck
			}
		}()
	}
	policy, ok := s.toolVisibilityPolicies(ctx)
	if !ok {
		return visibilityFailClosed
	}
	return foldadapt.EvaluateVisibility(policy, time.Now(), machine, session, discovery, s.canonical, func() bool { return s.sotaToolSurfaceOn(ctx) }, func() (bool, error) {
		binding, found, err := s.startingAssistants.Profiles().Lookup(ctx, s.store(), s.canonical(machine), session, s.sameMachine, s.queryStartOpStatus)
		return found && binding.Profile().IsRouter(), err
	}, func() (assistantwire.ToolVisibilityRole, bool) {
		return s.toolVisibilityRole(ctx, machine, session)
	})
}

func checkNotRouterRole(ctx context.Context, s *Service, sessionID, role string) error {
	return s.startingAssistants.Profiles().CheckRoleChange(ctx, s.store(), sessionID, role, s.queryStartOpStatus)
}

func isRouterSessionRestricted(ctx context.Context, s *Service, sessionID string) bool {
	isRouter, err := s.startingAssistants.Profiles().IsRouterSession(ctx, s.store(), sessionID, s.queryStartOpStatus)
	return isRouter || err != nil
}

func (s *Service) toolVisibilityRole(ctx context.Context, machine, session string) (assistantwire.ToolVisibilityRole, bool) {
	if binding, ok, err := s.startingAssistants.Profiles().Lookup(ctx, s.store(), s.canonical(machine), session, s.sameMachine, s.queryStartOpStatus); err != nil {
		return "", false
	} else if ok && binding.Profile().IsRouter() {
		return assistantwire.ToolRoleRouter, true
	}
	cfg, ok := s.settingsLastGood(ctx)
	if !ok {
		return "", false
	}
	cfg = s.effective(ctx, cfg)
	sameMachine := func(expected string) bool {
		if s.sameMachine(machine, expected) {
			return true
		}
		// The logical caller has already been mapped to the root by the tool entry point.
		caller, ok := ctx.Value(logicalhistory.LogicalAuthenticatedKey{}).(logicalhistory.LogicalAuthenticated)
		return ok && caller.Machine == machine && caller.Session == session && s.sameMachine(caller.PhysicalMachine, expected)
	}
	switch {
	case cfg.Main == session && (sameMachine(cfg.mainRouteMachine()) || sameMachine(s.confirmedMainMachine(ctx, cfg))):
		return assistantwire.ToolRoleMain, true
	case cfg.BackgroundSupervisor == session && sameMachine(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID)),
		s.isBackgroundCallerOn(ctx, machine, session):
		return assistantwire.ToolRoleBackground, true
	case s.supervisionRoleOf(ctx, session).IsLeader():
		if seat, _ := s.activeSupervisor(ctx, session); seat.IsSpace() {
			if sameMachine(s.directionMachine(ctx, cfg, session)) {
				return assistantwire.ToolRoleLeader, true
			}
			return assistantwire.ToolRoleOrdinary, true
		}
		direction, _, loaded := s.directions().Snapshot(ctx, session)
		if !loaded {
			return "", false
		}
		if direction.Outside == nil && sameMachine(cmp.Or(direction.MachineID, cfg.MachineID)) {
			return assistantwire.ToolRoleLeader, true
		}
	}
	return assistantwire.ToolRoleOrdinary, true
}

// toolVisibilityRefusal checks owner visibility and the S2 baseline, returning the call's scene for telemetry.
func (s *Service) toolVisibilityRefusal(ctx context.Context, machine, session, name string, assistant bool) (toolfold.Scene, error) {
	name = compat.MCPToolIdentity(name)
	decision := s.toolVisibilityDecision(ctx, machine, session, false)
	if !foldadapt.SOTAVisibilityAllows(decision, name) {
		return toolfold.Scene{}, i18n.Err("assistant-tool_visibility.refused")
	}
	scene := s.toolFoldingScene(ctx, machine, session, assistant, s.isGuest(ctx, machine, session), nil)
	if toolfold.SOTAAuthority(name) != name && (!scene.SupportsSOTASurface() || !s.sotaToolSurfaceOn(ctx)) {
		return scene, i18n.Err("assistant-tool_visibility.refused")
	}
	prefs := s.ToolSettings(ctx)
	if key := foldadapt.S2RefusalKey(prefs.Folds(), scene, prefs.SensitiveMode(), name, s.ext, decision.Allowlist); key != "" {
		return scene, i18n.Err(key)
	}
	return scene, nil
}

func (s *Service) invalidateNodeToolVisibility(ctx context.Context) error {
	if s.devs == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var group errgroup.Group
	group.SetLimit(8)
	for _, id := range s.devs.ConnectedNodeIDs() {
		group.Go(func() error {
			err := s.nodeCall(ctx, id, assistantwire.NodeMCPVisibilityInvalidate, struct{}{}, nil)
			if err == nil || err.Error() == "unknown method" || err.Error() == "unknown method "+assistantwire.NodeMCPVisibilityInvalidate {
				return nil
			}
			return fmt.Errorf("invalidate MCP visibility on %s: %w", id, err)
		})
	}
	return group.Wait()
}

func (s *Service) saveToolVisibility(ctx context.Context, policy *assistantwire.ToolVisibilityPolicies) error {
	st := s.store()
	if st == nil {
		return errors.New("MCP tool visibility requires the settings store")
	}
	book := &s.toolVisibility
	book.change.Lock()
	defer book.change.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	before := book.current.Swap(transitioningToolVisibility)
	defer s.mcpChanges.Notify()
	if err := s.invalidateNodeToolVisibility(ctx); err != nil {
		book.current.Store(before)
		return err
	}
	if err := st.PutSetting(ctx, toolVisibilityKey, policy); err != nil {
		book.current.Store(before)
		return err
	}
	book.current.Store(policy)
	return nil
}

// Read the independent policy under its writer lock. A reconnect always
// fences discovery. An update with the same policy needs no node fanout.
func (s *Service) refreshToolVisibility(ctx context.Context, reconnect, placementChanged bool, apply func()) {
	book := &s.toolVisibility
	book.change.Lock()
	defer book.change.Unlock()
	readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	fresh, err := s.readToolVisibility(readCtx)
	cancel()
	refresh := reconnect || err == nil && !reflect.DeepEqual(book.current.Load(), fresh)
	if refresh {
		before := book.current.Swap(transitioningToolVisibility)
		if err = errors.Join(err, s.invalidateNodeToolVisibility(ctx)); err != nil {
			fresh = before
		}
	}
	if err != nil {
		s.logf("mcp visibility: refresh: %v", err)
	}
	apply()
	if refresh {
		book.current.Store(fresh)
	}
	if s.updateToolLanguage(ctx) || refresh || placementChanged {
		s.mcpChanges.Notify()
	}
}

func (s *Service) toolVisibilityRoutes() {
	toolscope.VisibilityRoutes(s.handle, s.toolVisibilityPolicies, s.saveToolVisibility, s.logf)
}
