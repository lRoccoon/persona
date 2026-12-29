package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// agyMainCompactSessions places the main and direction lead conversations on the nodes that run their active
// sessions. The broader model-following role also includes the background supervisor.
func (s *Service) agyMainCompactSessions(ctx context.Context, cfg Settings) map[string][]string {
	refs := s.leadSessions(ctx, cfg)
	// Outside directions map a synthetic leader ID to an Agent. Only assistant leads qualify here.
	refs = slices.DeleteFunc(refs, func(ref SessionRef) bool {
		return ref.SessionID == cfg.BackgroundSupervisor || !s.supervisionRoleOf(ctx, ref.SessionID).IsLeader()
	})
	if cfg.Main != "" {
		refs = append(refs, SessionRef{MachineID: cfg.mainRouteMachine(), SessionID: cfg.Main})
	}
	store, hasLogical := s.store().(logicalhistory.LogicalConversationStore)
	byMachine := make(map[string][]string)
	for _, ref := range refs {
		if hasLogical {
			c, err := store.LogicalConversation(ctx, ref.MachineID, ref.SessionID)
			if err != nil {
				continue
			}
			if c != nil {
				active, ok := c.Active()
				if c.Deleted || !ok {
					continue
				}
				ref = SessionRef{MachineID: active.MachineID, SessionID: active.SessionID}
			}
		}
		if ref.MachineID != "" && ref.SessionID != "" {
			byMachine[ref.MachineID] = append(byMachine[ref.MachineID], ref.SessionID)
		}
	}
	return byMachine
}

type agyNodeConfigPush struct {
	mu          sync.Mutex
	policyMu    sync.Mutex // serialize policy snapshots for connects and live updates
	pushMu      sync.Mutex
	lastPolicy  map[string]string
	pendingByID map[string][]string
}

func (b *agyNodeConfigPush) rememberPolicy(machine, policy string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.lastPolicy[machine] == policy {
		return false
	}
	if b.lastPolicy == nil {
		b.lastPolicy = make(map[string]string)
	}
	b.lastPolicy[machine] = policy
	return true
}

func (b *agyNodeConfigPush) forgetPolicy(machine string) {
	b.mu.Lock()
	delete(b.lastPolicy, machine)
	b.mu.Unlock()
}

func (s *Service) pendingInteractionSessionsFor(machine string) []string {
	if machine == "" {
		return []string{}
	}
	seen := map[string]struct{}{}
	for _, v := range s.fleet.cards.Views() {
		if !v.Claimed() && v.MachineID() == machine && v.SessionID() != "" {
			seen[v.SessionID()] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for sid := range seen {
		out = append(out, sid)
	}
	sort.Strings(out)
	return out
}

func (s *Service) agyNodeConfigureCall(ctx context.Context, machine string) (devicewire.NodeCall, bool) {
	s.agyNodePush.policyMu.Lock()
	defer s.agyNodePush.policyMu.Unlock()
	saved, ok := s.settingsLastGood(ctx)
	if !ok {
		return devicewire.NodeCall{}, false
	}
	cfg := s.effective(ctx, saved)
	policy := cfg.IdleCompact.AgyPolicy(mainCompactWindowOf(cfg))
	policy.MainCompactSessions = s.agyMainCompactSessions(ctx, cfg)[machine]
	encoded, err := json.Marshal(policy)
	if err != nil {
		return devicewire.NodeCall{}, false
	}
	pending := s.pendingInteractionSessionsFor(machine)
	wbc := cfg.on(featurechannel.FeatureWorktreeBuildCache())
	raw, err := json.Marshal(map[string]any{
		"agy_idle_compaction":          json.RawMessage(encoded),
		"pending_interaction_sessions": pending,
		"worktree_build_cache":         wbc,
	})
	if err != nil {
		return devicewire.NodeCall{}, false
	}
	// Do not latch lastPolicy before the connect-time node.configure RPC succeeds: if delivery fails or times out,
	// a later syncAgyIdleCompactionToNodes must still push the policy instead of mistaking it for already delivered.
	s.agyNodePush.forgetPolicy(machine)
	s.agyNodePush.mu.Lock()
	if s.agyNodePush.pendingByID == nil {
		s.agyNodePush.pendingByID = map[string][]string{}
	}
	s.agyNodePush.pendingByID[machine] = slices.Clone(pending)
	s.agyNodePush.mu.Unlock()
	return devicewire.NodeCall{MachineID: machine, Method: "node.configure", Params: raw}, true
}

func (s *Service) syncAgyIdleCompactionToNodes(ctx context.Context) {
	d := s.devs
	if d == nil {
		return
	}
	s.agyNodePush.policyMu.Lock()
	defer s.agyNodePush.policyMu.Unlock()
	saved, ok := s.settingsLastGood(ctx)
	if !ok {
		return
	}
	cfg := s.effective(ctx, saved)
	policy := cfg.IdleCompact.AgyPolicy(mainCompactWindowOf(cfg))
	sessions := s.agyMainCompactSessions(ctx, cfg)
	wbc := cfg.on(featurechannel.FeatureWorktreeBuildCache())
	wbcTag := "0"
	if wbc {
		wbcTag = "1"
	}
	for _, m := range d.List() {
		if !m.Online || s.machinePending(ctx, m.ID) {
			continue
		}
		policy.MainCompactSessions = sessions[m.ID]
		encoded, err := json.Marshal(policy)
		if err != nil {
			continue
		}
		raw, err := json.Marshal(map[string]any{
			"agy_idle_compaction":  json.RawMessage(encoded),
			"worktree_build_cache": wbc,
		})
		if err != nil {
			continue
		}
		key := string(encoded) + "|wbc=" + wbcTag
		if !s.agyNodePush.rememberPolicy(m.ID, key) {
			continue
		}
		go func() {
			s.agyNodePush.pushMu.Lock()
			defer s.agyNodePush.pushMu.Unlock()
			s.agyNodePush.mu.Lock()
			current := s.agyNodePush.lastPolicy[m.ID] == key
			s.agyNodePush.mu.Unlock()
			if !current {
				return
			}
			cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := d.CallNode(cctx, m.ID, "node.configure", raw); err != nil {
				s.agyNodePush.mu.Lock()
				if s.agyNodePush.lastPolicy[m.ID] == key {
					delete(s.agyNodePush.lastPolicy, m.ID)
				}
				s.agyNodePush.mu.Unlock()
				s.logf("[%s] agy idle compaction configure: %v", m.ID, err)
			}
		}()
	}
}

func (s *Service) syncPendingInteractionsToNode(machine string) {
	d := s.devs
	if d == nil || machine == "" || !d.Has(machine) {
		return
	}
	pending := s.pendingInteractionSessionsFor(machine)
	s.agyNodePush.mu.Lock()
	prev, seen := s.agyNodePush.pendingByID[machine]
	if seen && slices.Equal(prev, pending) {
		s.agyNodePush.mu.Unlock()
		return
	}
	if !seen && len(pending) == 0 {
		if s.agyNodePush.pendingByID == nil {
			s.agyNodePush.pendingByID = map[string][]string{}
		}
		s.agyNodePush.pendingByID[machine] = []string{}
		s.agyNodePush.mu.Unlock()
		return
	}
	if s.agyNodePush.pendingByID == nil {
		s.agyNodePush.pendingByID = map[string][]string{}
	}
	s.agyNodePush.pendingByID[machine] = slices.Clone(pending)
	s.agyNodePush.mu.Unlock()
	go func() {
		s.agyNodePush.pushMu.Lock()
		defer s.agyNodePush.pushMu.Unlock()
		latest := s.pendingInteractionSessionsFor(machine)
		raw, err := json.Marshal(map[string]any{"pending_interaction_sessions": latest})
		if err != nil {
			return
		}
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := d.CallNode(cctx, machine, "node.configure", raw); err != nil {
			s.logf("[%s] pending interactions configure: %v", machine, err)
		}
	}()
}
