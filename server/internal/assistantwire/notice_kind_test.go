package assistantwire

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestNoticeKind(t *testing.T) {
	for _, tt := range []struct {
		kind NoticeKind
		wire string
	}{
		{NoticeReport(), `"report"`},
		{NoticePush(), `"push"`},
		{NoticeTask(), `"task"`},
	} {
		if !tt.kind.Known() {
			t.Errorf("%#v: want a known notice kind", tt.kind)
		}
		if got, err := json.Marshal(tt.kind); err != nil || string(got) != tt.wire {
			t.Errorf("marshal %#v = %s, %v, want %s", tt.kind, got, err, tt.wire)
		}
	}
}

func TestUnknownNoticeKindIsADefect(t *testing.T) {
	for _, raw := range []string{"", "unknown"} {
		t.Run(raw, func(t *testing.T) {
			kind := NoticeKind{wire: raw}
			if kind.Known() {
				t.Fatalf("%q is not a notice kind", raw)
			}
			defer func() {
				r := recover()
				want := fmt.Sprintf("assistantwire.NoticeKind: unknown notice kind %q", raw)
				if err, ok := r.(error); !ok || err.Error() != want {
					t.Errorf("RequireKnown panic = %v, want %q", r, want)
				}
			}()
			kind.RequireKnown()
		})
	}
}

func TestSelfCheckAutopullOutcomeValid(t *testing.T) {
	valid := []SelfCheckAutopullOutcome{
		SelfCheckAutopullWoken,
		SelfCheckAutopullReplenishWoken,
		SelfCheckAutopullNoReadyTodos,
		SelfCheckAutopullAllRestOrExternal,
		SelfCheckAutopullNoBoundRepo,
		SelfCheckAutopullAtCap,
		SelfCheckAutopullCooldown,
		SelfCheckAutopullQualityBackoff,
		SelfCheckAutopullLeaderBusy,
		SelfCheckAutopullPendingDecision,
		SelfCheckAutopullQuotaLimit,
		SelfCheckAutopullNoHeadroom,
		SelfCheckAutopullLeaderOffline,
		SelfCheckAutopullPolicyBlocked,
		SelfCheckAutopullTickCap,
		SelfCheckAutopullDisabled,
		SelfCheckAutopullNotYetSwept,
	}
	for _, o := range valid {
		if !o.Valid() {
			t.Fatalf("outcome %q should be valid", o)
		}
	}
	for _, bad := range []SelfCheckAutopullOutcome{"", "unknown_reason"} {
		if bad.Valid() {
			t.Fatalf("outcome %q should be invalid", bad)
		}
	}
}

func TestResolvedLaunchWireSwappedLauncher(t *testing.T) {
	for _, kind := range []LaunchNoticeKind{
		LaunchNoticeLauncherSwapped,
		LaunchNoticeNote,
		LaunchNoticePairSwitchedReadonly,
		LaunchNoticePairSwitchedUnhealthy,
	} {
		r := ResolvedLaunchWire{Notices: []LaunchNoticeWire{{Kind: kind}}}
		if !r.SwappedLauncher() {
			t.Errorf("SwappedLauncher(%q) = false, want true", kind)
		}
	}
	for _, kind := range []LaunchNoticeKind{
		LaunchNoticeModelUnverified,
		LaunchNoticeDefaultModelReplaced,
		LaunchNoticeDefaultEffortDropped,
		LaunchNoticeDefaultSpeedDowngraded,
		LaunchNoticeCapabilityClamped,
		LaunchNoticeBridgedExperimental,
	} {
		r := ResolvedLaunchWire{Notices: []LaunchNoticeWire{{Kind: kind}}}
		if r.SwappedLauncher() {
			t.Errorf("SwappedLauncher(%q) = true, want false", kind)
		}
	}
	if (ResolvedLaunchWire{}).SwappedLauncher() {
		t.Error("SwappedLauncher(empty) = true, want false")
	}
}
