package models

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRecheckLauncherIfConcurrentStateTransitions(t *testing.T) {
	allowAgedTimeout := func(r LauncherHealth) bool {
		return r.Unusable() &&
			(r.State == HealthFailing || r.State == HealthBlocked) &&
			!r.AgyQuota() &&
			r.Kind == ErrKindTimeout &&
			!r.CheckedAt.IsZero() &&
			time.Since(r.CheckedAt) >= 5*time.Minute
	}

	transitions := []struct {
		name      string
		apply     func(ctx context.Context, s *Component)
		wantState string
		wantKind  string
	}{
		{
			name: "signed_out",
			apply: func(ctx context.Context, s *Component) {
				s.RecordHealth(ctx, "l4", "codex", HealthResult{
					NotLoggedIn: true,
					Agent:       "codex",
					Err:         "Not logged in",
					Source:      HealthSourceCheck,
				})
			},
			wantState: HealthNotLoggedIn,
			wantKind:  ErrKindNotLoggedIn,
		},
		{
			name: "usage_limit",
			apply: func(ctx context.Context, s *Component) {
				reset := time.Now().UTC().Add(2 * time.Hour)
				s.RecordHealth(ctx, "l4", "codex", HealthResult{
					Agent:    "codex",
					Err:      "You've hit your usage limit",
					Kind:     ErrKindUsageLimit,
					ResetsAt: &reset,
					Source:   HealthSourceSession,
				})
			},
			wantState: HealthFailing,
			wantKind:  ErrKindUsageLimit,
		},
		{
			name: "repairing",
			apply: func(ctx context.Context, s *Component) {
				s.SetHealthState(ctx, "l4", "codex", HealthRepairing, "", nil)
			},
			wantState: HealthRepairing,
			wantKind:  ErrKindTimeout,
		},
	}

	seedAgedTimeout := func(t *testing.T, s *Component, f *serviceHost) {
		t.Helper()
		f.mu.Lock()
		f.launcherList = append(f.launcherList, proto.Launcher{Name: "codex", Source: "builtin", Agent: "codex"})
		delete(f.checks, "l4/codex")
		f.mu.Unlock()
		s.RecordHealth(context.Background(), "l4", "codex", HealthResult{
			Agent:  "codex",
			Err:    "workspace routing discovery timed out",
			Kind:   ErrKindTimeout,
			Source: HealthSourceStart,
			At:     time.Now().UTC().Add(-4 * time.Hour),
		})
	}

	countProbes := func(f *serviceHost) int {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, c := range f.checked {
			if c == "l4/codex" {
				n++
			}
		}
		return n
	}

	for _, tc := range transitions {
		t.Run("pre_claim/"+tc.name, func(t *testing.T) {
			s, f := launcherHealthHubL2(t)
			ctx := t.Context()
			seedAgedTimeout(t, s, f)
			checkHooksOnL2(f)

			tc.apply(ctx, s)

			_, _, checked := s.RecheckLauncherIf(ctx, "l4", "codex", 5*time.Minute, allowAgedTimeout)
			if checked {
				t.Fatalf("expected RecheckLauncherIf to skip probe after transition to %s", tc.name)
			}
			if probes := countProbes(f); probes != 0 {
				t.Fatalf("expected 0 probes after pre-claim %s, got %d", tc.name, probes)
			}
			r, bad := s.LauncherUnusable(ctx, "l4", "codex")
			if !bad || r.State != tc.wantState || r.Kind != tc.wantKind {
				t.Fatalf("LauncherUnusable = (%+v, %v), want unusable state=%s kind=%s", r, bad, tc.wantState, tc.wantKind)
			}
		})

		t.Run("in_flight/"+tc.name, func(t *testing.T) {
			s, f := launcherHealthHubL2(t)
			ctx := t.Context()
			seedAgedTimeout(t, s, f)
			entered, release := make(chan struct{}), make(chan struct{})
			k := checkHooksOnL2(f)
			k.onCheck = func(h *serviceHost) {
				h.mu.Unlock()
				close(entered)
				<-release
				h.mu.Lock()
			}

			done := make(chan bool, 1)
			go func() {
				_, _, checked := s.RecheckLauncherIf(ctx, "l4", "codex", 5*time.Minute, allowAgedTimeout)
				done <- checked
			}()

			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("in-flight probe did not start")
			}

			// Transition happens while the probe is in flight.
			tc.apply(ctx, s)

			// A concurrent second recheck caller must reject immediately without waiting on the stale probe
			// or launching a new probe.
			_, _, secondChecked := s.RecheckLauncherIf(ctx, "l4", "codex", 5*time.Minute, allowAgedTimeout)
			if secondChecked {
				t.Fatalf("concurrent second caller should not join or start probe after %s", tc.name)
			}

			close(release)
			select {
			case checked := <-done:
				if !checked {
					t.Fatal("first caller should complete its in-flight probe")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for in-flight probe")
			}

			if probes := countProbes(f); probes != 1 {
				t.Fatalf("expected exactly 1 probe, got %d", probes)
			}
			r, bad := s.LauncherUnusable(ctx, "l4", "codex")
			if !bad || r.State != tc.wantState || r.Kind != tc.wantKind {
				t.Fatalf("stale probe overwrote %s: LauncherUnusable = (%+v, %v), want unusable state=%s kind=%s",
					tc.name, r, bad, tc.wantState, tc.wantKind)
			}
		})
	}
}

func TestSetHealthStateRepairingInvalidatesInFlightMultiProtoProbe(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	ctx := t.Context()
	if err := s.host.Store().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-claude", Channel: "relay", Agent: "claude", BaseURL: "https://relay.example.test"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-codex", Channel: "relay", Agent: "codex", BaseURL: "https://relay.example.test"}},
	}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.launcherList = append(f.launcherList,
		proto.Launcher{Name: "relay-claude", Source: "persona", Agent: "claude"},
		proto.Launcher{Name: "relay-codex", Source: "persona", Agent: "codex"},
	)
	f.mu.Unlock()

	oldAt := time.Now().UTC().Add(-4 * time.Hour)
	s.RecordHealth(ctx, "l4", "relay-claude", HealthResult{Ok: true, Agent: "claude", Source: HealthSourceCheck, At: oldAt})
	s.RecordHealth(ctx, "l4", "relay-codex", HealthResult{Agent: "codex", Err: "request timed out", Kind: ErrKindTimeout, Source: HealthSourceStart, At: oldAt})

	observed, ok := s.LauncherHealth(ctx, "l4", "relay-codex")
	if !ok || observed.State != HealthFailing {
		t.Fatalf("initial relay-codex = (%+v, %v), want failing", observed, ok)
	}

	s.SetHealthState(ctx, "l4", "relay-codex", HealthRepairing, "", nil)
	s.RecordHealth(ctx, "l4", "relay-codex", HealthResult{
		Ok:       true,
		Agent:    "codex",
		Source:   HealthSourceCheck,
		Observed: &observed,
	})

	after, bad := s.LauncherUnusable(ctx, "l4", "relay-codex")
	if !bad || after.State != HealthRepairing {
		t.Fatalf("multi-proto stale probe overwrote repairing: (%+v, %v), want unusable repairing", after, bad)
	}
	if claudeAfter, claudeBad := s.LauncherUnusable(ctx, "l4", "relay-claude"); claudeBad || claudeAfter.State == string(assistantwire.LauncherHealthRepairing) {
		t.Fatalf("sibling relay-claude affected: (%+v, %v)", claudeAfter, claudeBad)
	}
}

func TestRecheckLauncherIfPersistsGatewayAuthAndRespectsSnapshot(t *testing.T) {
	allowAgedTimeout := func(r LauncherHealth) bool {
		return r.Unusable() &&
			(r.State == HealthFailing || r.State == HealthBlocked) &&
			!r.AgyQuota() &&
			r.Kind == ErrKindTimeout &&
			!r.CheckedAt.IsZero() &&
			time.Since(r.CheckedAt) >= 5*time.Minute
	}

	seedManagedGateway := func(t *testing.T, s *Component, f *serviceHost) {
		t.Helper()
		ctx := t.Context()
		if err := s.host.Store().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{
			{ManagedLauncher: proto.ManagedLauncher{Name: "gw-auth", Agent: "claude", BaseURL: "https://gateway.example.test"}},
		}); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.launcherList = append(f.launcherList, proto.Launcher{Name: "gw-auth", Source: "persona", Agent: "claude"})
		f.checks["l4/gw-auth"] = proto.LauncherCheck{
			OK:    false,
			Agent: "claude",
			Error: `API Error: 401 {"error":"invalid or missing API key"}`,
		}
		f.mu.Unlock()
		s.RecordHealth(ctx, "l4", "gw-auth", HealthResult{
			Agent:  "claude",
			Err:    "request timed out",
			Kind:   ErrKindTimeout,
			Source: HealthSourceStart,
			At:     time.Now().UTC().Add(-4 * time.Hour),
		})
	}

	t.Run("persists_gateway_auth_failure", func(t *testing.T) {
		s, f := launcherHealthHubL2(t)
		ctx := t.Context()
		seedManagedGateway(t, s, f)
		checkHooksOnL2(f)

		res, got, checked := s.RecheckLauncherIf(ctx, "l4", "gw-auth", 5*time.Minute, allowAgedTimeout)
		if !checked || !got || res.Ok {
			t.Fatalf("RecheckLauncherIf = (%+v, %v, %v), want failed check", res, got, checked)
		}
		r, bad := s.LauncherUnusable(ctx, "l4", "gw-auth")
		if !bad || r.State != HealthFailing || r.Kind != ErrKindAuth {
			t.Fatalf("persisted health = (%+v, %v), want HealthFailing/ErrKindAuth", r, bad)
		}

		// Even after cooldown clears, the persisted ErrKindAuth must stop any further probes.
		s.health.Mu.Lock()
		delete(s.health.RecheckAt, HealthKey("l4", "gw-auth"))
		s.health.Mu.Unlock()
		_, _, secondChecked := s.RecheckLauncherIf(ctx, "l4", "gw-auth", 5*time.Minute, allowAgedTimeout)
		if secondChecked {
			t.Fatal("expected zero follow-up probes after ErrKindAuth persisted")
		}
	})

	snapshotTransitions := []struct {
		name      string
		apply     func(ctx context.Context, s *Component)
		wantBad   bool
		wantState string
		wantKind  string
	}{
		{
			name: "concurrent_ok",
			apply: func(ctx context.Context, s *Component) {
				s.RecordHealth(ctx, "l4", "gw-auth", HealthResult{Ok: true, Agent: "claude", Model: "claude-sonnet", Source: HealthSourceCheck})
			},
			wantBad:   false,
			wantState: HealthOK,
		},
		{
			name: "concurrent_repairing",
			apply: func(ctx context.Context, s *Component) {
				s.SetHealthState(ctx, "l4", "gw-auth", HealthRepairing, "", nil)
			},
			wantBad:   true,
			wantState: HealthRepairing,
			wantKind:  ErrKindTimeout,
		},
		{
			name: "concurrent_usage_limit",
			apply: func(ctx context.Context, s *Component) {
				reset := time.Now().UTC().Add(2 * time.Hour)
				s.RecordHealth(ctx, "l4", "gw-auth", HealthResult{
					Agent: "claude", Err: "You've hit your usage limit", Kind: ErrKindUsageLimit, ResetsAt: &reset, Source: HealthSourceSession,
				})
			},
			wantBad:   true,
			wantState: HealthFailing,
			wantKind:  ErrKindUsageLimit,
		},
	}

	for _, tc := range snapshotTransitions {
		t.Run("snapshot_race/"+tc.name, func(t *testing.T) {
			s, f := launcherHealthHubL2(t)
			ctx := t.Context()
			seedManagedGateway(t, s, f)
			entered, release := make(chan struct{}), make(chan struct{})
			k := checkHooksOnL2(f)
			k.onCheck = func(h *serviceHost) {
				h.mu.Unlock()
				close(entered)
				<-release
				h.mu.Lock()
			}

			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _, _ = s.RecheckLauncherIf(ctx, "l4", "gw-auth", 5*time.Minute, allowAgedTimeout)
			}()

			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("in-flight probe did not start")
			}
			tc.apply(ctx, s)
			close(release)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for in-flight probe")
			}

			r, bad := s.LauncherUnusable(ctx, "l4", "gw-auth")
			if bad != tc.wantBad {
				t.Fatalf("after %s: unusable=%v (%+v), want %v", tc.name, bad, r, tc.wantBad)
			}
			cur, ok := s.LauncherHealth(ctx, "l4", "gw-auth")
			if !ok || cur.State != tc.wantState || cur.Kind != tc.wantKind {
				t.Fatalf("stale auth probe overwrote %s: (%+v, %v), want state=%s kind=%s", tc.name, cur, ok, tc.wantState, tc.wantKind)
			}
		})
	}

	t.Run("native_words_only_401_does_not_clear_active_failure", func(t *testing.T) {
		s, f := launcherHealthHubL2(t)
		ctx := t.Context()
		f.mu.Lock()
		f.launcherList = append(f.launcherList, proto.Launcher{Name: "codex", Source: "builtin", Agent: "codex"})
		f.checks["l4/codex"] = proto.LauncherCheck{
			OK:    false,
			Agent: "codex",
			Error: "401 Unauthorized",
		}
		f.mu.Unlock()
		s.RecordHealth(ctx, "l4", "codex", HealthResult{
			Agent:  "codex",
			Err:    "request timed out",
			Kind:   ErrKindTimeout,
			Source: HealthSourceStart,
			At:     time.Now().UTC().Add(-4 * time.Hour),
		})
		checkHooksOnL2(f)

		_, got, checked := s.RecheckLauncherIf(ctx, "l4", "codex", 5*time.Minute, allowAgedTimeout)
		if !checked || !got {
			t.Fatalf("expected probe to run: got=%v checked=%v", got, checked)
		}
		r, bad := s.LauncherUnusable(ctx, "l4", "codex")
		if !bad || r.State != HealthFailing {
			t.Fatalf("words-only native 401 cleared failing state: (%+v, %v), want unusable failing", r, bad)
		}
	})
}
