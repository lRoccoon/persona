package machineremove

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	self = "hub-primary"
	home = "hub-home"
	work = "hub-work"
)

var (
	errAway       = errors.New("manager away")
	errNotPending = errors.New("not pending")
	errSwitching  = errors.New("switching to Persona Link")
)

// coded is the hub's coded refusal as the fake mints it.
type coded struct {
	status int
	code   string
	err    error
}

func (c *coded) Error() string  { return c.err.Error() }
func (c *coded) Unwrap() error  { return c.err }
func (c *coded) Code() string   { return c.code }
func codeOf(err error) *coded   { c, _ := errors.AsType[*coded](err); return c }
func names(hubID string) string { return strings.TrimPrefix(hubID, "hub-") }

// port is a hub whose parts of a removal only say, in order, that they ran.
type port struct {
	did       []string
	holdErr   error
	pending   bool
	rejectErr error
	kept      bool
	keptErr   error
	entry     bool
	paths     []devicewire.PathInfo
	answers   map[string]answer
	callErrs  map[string]error
	lists     map[string]int // how many more times each member's record lists the computer
	primary   string
	audit     map[string]any
}

func (p *port) note(s string) { p.did = append(p.did, s) }

func (p *port) HoldLinkSwitch(_ context.Context, id string) (func(), error) {
	if p.holdErr != nil {
		return nil, p.holdErr
	}
	p.note("hold " + id)
	return func() { p.note("release") }, nil
}
func (p *port) Pending(string) bool { return p.pending }
func (p *port) Reject(_ context.Context, id, _ string) error {
	p.note("reject " + id)
	return p.rejectErr
}
func (p *port) KeeperAway(err error) bool { return errors.Is(err, errAway) }
func (p *port) NotPending(err error) bool { return errors.Is(err, errNotPending) }
func (p *port) Revoke(context.Context, string) (int, error) {
	p.note("revoke")
	return 1, nil
}
func (p *port) RemoveKept(context.Context, string) (bool, error) {
	if p.kept {
		p.note("kept")
	}
	return p.kept, p.keptErr
}
func (p *port) KeeperRefusal(error) (int, string) {
	return http.StatusServiceUnavailable, "assistant_offline"
}
func (p *port) RemoveEntry(string) (bool, error) {
	if p.entry {
		p.note("entry")
	}
	return p.entry, nil
}
func (p *port) ClearKept(context.Context, string) { p.note("clear") }
func (p *port) Gone(id string)                    { p.note("gone " + id) }
func (p *port) Audit(_ context.Context, _, actor string, detail json.RawMessage) {
	p.note("audit " + actor)
	_ = json.Unmarshal(detail, &p.audit)
}
func (p *port) Logf(string, ...any) {}
func (p *port) Lang() i18n.Lang     { return i18n.En }
func (p *port) Refuse(status int, code string, err error) error {
	return &coded{status: status, code: code, err: err}
}
func (p *port) MemberPaths(string) (string, []devicewire.PathInfo) { return self, p.paths }
func (p *port) Call(_ context.Context, hubID, method string, params, out any) error {
	b, _ := json.Marshal(params)
	p.note("call " + names(hubID) + " " + method + " " + string(b))
	if err := p.callErrs[hubID]; err != nil {
		return err
	}
	b, _ = json.Marshal(p.answers[hubID])
	return json.Unmarshal(b, out)
}
func (p *port) Unreachable() error          { return errUnreachable }
func (p *port) HubName(hubID string) string { return names(hubID) }
func (p *port) Lists(hubID, _ string) bool {
	if p.lists[hubID] > 0 {
		p.lists[hubID]--
		return true
	}
	return false
}
func (p *port) Primary(hubID string) bool { return hubID == p.primary }

var errUnreachable = errors.New("that hub cannot be reached now")

func viaMember(hubID, id string) devicewire.PathInfo {
	return devicewire.PathInfo{Via: viaHub, HubID: hubID, ID: id}
}

func TestRegistrations(t *testing.T) {
	got := registrations(self, []devicewire.PathInfo{
		{Via: "link", HubID: self, ID: "box"},
		viaMember(home, "box2"),
		viaMember(home, "box2"), // the same registration twice
		viaMember(work, "box"),
		viaMember(self, "box"), // this hub's own
		viaMember("", "box"),
		viaMember(work, ""),
	})
	want := []registration{{hubID: home, machineID: "box2"}, {hubID: work, machineID: "box"}}
	if !slices.Equal(got, want) {
		t.Fatalf("registrations = %v, want %v", got, want)
	}
}

func TestRead(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ans         answer
		err         error
		status      int
		code        string
		gone        bool
		unreachable bool
	}{
		{name: "removed", ans: answer{Removed: true}},
		{name: "no longer there", ans: answer{Code: "not_found", Error: "no such computer"}, gone: true},
		{name: "away", err: errUnreachable, unreachable: true, status: 503, code: "member_unreachable"},
		{name: "outdated", err: errors.New("unknown mesh call machine.remove"), status: 409, code: "member_outdated"},
		{name: "call failed", err: errors.New("timeout"), status: 502, code: "member_failed"},
		{name: "refused", ans: answer{Code: "assistant_offline", Error: "its manager is away"}, status: 502, code: "member_failed"},
		{name: "refused without a reason", ans: answer{Code: "link_switch_in_progress"}, status: 502, code: "member_failed"},
		{name: "no answer", status: 502, code: "member_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, code, why, gone := read("Home", tc.ans, tc.err, tc.unreachable)
			if status != tc.status || code != tc.code || gone != tc.gone || (why == nil) != (tc.code == "") {
				t.Fatalf("read = %d %q %v gone=%v, want %d %q gone=%v", status, code, why, gone, tc.status, tc.code, tc.gone)
			}
			if why != nil && !strings.Contains(i18n.Localize(why, i18n.En), `"Home"`) {
				t.Fatalf("the refusal does not name the member: %s", i18n.Localize(why, i18n.En))
			}
		})
	}
}

// Every member that has the computer removes it before anything of the primary's goes; one that keeps running it
// until a restart is named, and the audit names them all.
func TestRemoveAsksTheMembersFirst(t *testing.T) {
	p := &port{entry: true, paths: []devicewire.PathInfo{viaMember(home, "box2"), viaMember(work, "box")},
		answers: map[string]answer{home: {Removed: true, RestartRequired: true}, work: {Removed: true}}}
	restart, err := Remove(context.Background(), p, "box", "dev-1", "device")
	if err != nil || !slices.Equal(restart, []string{"home"}) {
		t.Fatalf("Remove = %v, %v; want [home]", restart, err)
	}
	want := []string{"hold box",
		`call home machine.remove {"machine_id":"box2","actor":"dev-1"}`,
		`call work machine.remove {"machine_id":"box","actor":"dev-1"}`,
		"revoke", "entry", "clear", "audit dev-1", "release"}
	if !slices.Equal(p.did, want) {
		t.Fatalf("did %q,\nwant %q", p.did, want)
	}
	if got := p.audit["members"]; len(got.([]any)) != 2 || p.audit["via"] != "device" {
		t.Fatalf("audit %v", p.audit)
	}
}

// A member that cannot remove it stops the removal before the primary touches anything; later members are not asked.
func TestRemoveStopsAtTheFirstMemberThatCannot(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		ans  answer
		code string
	}{
		{name: "away", err: errUnreachable, code: "member_unreachable"},
		{name: "outdated", err: errors.New("unknown mesh call machine.remove"), code: "member_outdated"},
		{name: "refused", ans: answer{Code: "assistant_offline", Error: "away"}, code: "member_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &port{entry: true, paths: []devicewire.PathInfo{viaMember(home, "box2"), viaMember(work, "box")},
				answers: map[string]answer{home: tc.ans}, callErrs: map[string]error{home: tc.err}}
			_, err := Remove(context.Background(), p, "box", "dev-1", "device")
			if c := codeOf(err); c == nil || c.code != tc.code {
				t.Fatalf("Remove: %v, want %s", err, tc.code)
			}
			if want := []string{"hold box", `call home machine.remove {"machine_id":"box2","actor":"dev-1"}`, "release"}; !slices.Equal(p.did, want) {
				t.Fatalf("did %q, want %q", p.did, want)
			}
		})
	}
}

// One only members had (the primary lists it as theirs) is removed, not 404; it leaves the list at once unless a
// member runs it until a restart. A member that no longer has it counts as done.
func TestRemoveOneOnlyMembersHad(t *testing.T) {
	p := &port{paths: []devicewire.PathInfo{viaMember(home, "lap")}, answers: map[string]answer{home: {Removed: true}}}
	if restart, err := Remove(context.Background(), p, "lap", "admin", "admin"); err != nil || restart != nil {
		t.Fatalf("Remove = %v, %v", restart, err)
	}
	if !slices.Contains(p.did, "gone lap") || p.audit["via"] != nil {
		t.Fatalf("did %q, audit %v", p.did, p.audit)
	}

	p = &port{paths: []devicewire.PathInfo{viaMember(home, "lap")}, answers: map[string]answer{home: {Removed: true, RestartRequired: true}}}
	if restart, err := Remove(context.Background(), p, "lap", "admin", "admin"); err != nil || !slices.Equal(restart, []string{"home"}) {
		t.Fatalf("Remove = %v, %v", restart, err)
	}
	if slices.Contains(p.did, "gone lap") {
		t.Fatalf("listed until the member restarts, but did %q", p.did)
	}

	p = &port{paths: []devicewire.PathInfo{viaMember(home, "lap")}, answers: map[string]answer{home: {Code: "not_found"}}}
	if _, err := Remove(context.Background(), p, "lap", "admin", "admin"); codeOf(err) == nil || codeOf(err).status != 404 {
		t.Fatalf("gone everywhere already: %v, want 404", err)
	}
}

// The removal's own steps, unchanged: a link switch refuses it, a pending one is rejected, one its manager keeps goes
// there (or the keeper's refusal), and an unknown one is 404.
func TestRemoveSteps(t *testing.T) {
	ctx := context.Background()
	p := &port{holdErr: errSwitching, entry: true}
	if _, err := Remove(ctx, p, "box", "a", "device"); !errors.Is(err, errSwitching) || len(p.did) != 0 {
		t.Fatalf("while it switches: %v, did %q", err, p.did)
	}
	p = &port{pending: true, entry: true}
	if _, err := Remove(ctx, p, "box", "a", "device"); err != nil || !slices.Equal(p.did, []string{"hold box", "reject box", "release"}) {
		t.Fatalf("pending: %v, did %q", err, p.did)
	}
	p = &port{pending: true, rejectErr: errAway}
	if _, err := Remove(ctx, p, "box", "a", "device"); codeOf(err) == nil || codeOf(err).code != "assistant_offline" {
		t.Fatalf("pending, keeper away: %v", err)
	}
	p = &port{pending: true, rejectErr: errNotPending, entry: true}
	if _, err := Remove(ctx, p, "box", "a", "device"); err != nil || !slices.Contains(p.did, "entry") {
		t.Fatalf("confirmed meanwhile: %v, did %q", err, p.did)
	}
	p = &port{kept: true, entry: true}
	if _, err := Remove(ctx, p, "box", "a", "device"); err != nil || slices.Contains(p.did, "entry") {
		t.Fatalf("kept: %v, did %q", err, p.did)
	}
	p = &port{kept: true, keptErr: errAway}
	if _, err := Remove(ctx, p, "box", "a", "device"); codeOf(err) == nil || codeOf(err).status != 503 {
		t.Fatalf("kept, keeper away: %v", err)
	}
	p = &port{}
	if _, err := Remove(ctx, p, "nope", "a", "device"); codeOf(err) == nil || codeOf(err).code != "not_found" {
		t.Fatalf("unknown: %v", err)
	}
}

// The primary waits for the member's next record, which no longer lists the computer, but not for long.
func TestRemoveWaitsForTheMembersRecord(t *testing.T) {
	p := &port{paths: []devicewire.PathInfo{viaMember(home, "lap")}, answers: map[string]answer{home: {Removed: true}},
		lists: map[string]int{home: 3}}
	if _, err := Remove(context.Background(), p, "lap", "a", "device"); err != nil || p.lists[home] != 0 {
		t.Fatalf("Remove: %v, the record still listed it %d more times", err, p.lists[home])
	}
	defer func(was time.Duration) { letGoWait = was }(letGoWait)
	letGoWait = 50 * time.Millisecond
	p.lists[home] = 1 << 30
	start := time.Now()
	if waitLetGo(context.Background(), p, registration{hubID: home, machineID: "lap"}) || time.Since(start) > 2*time.Second {
		t.Fatalf("still listed, but let go after %v", time.Since(start))
	}
}

// machine.remove on a member: only its primary asks; a removal there answers whether the member runs it until a
// restart, a refusal its code.
func TestServe(t *testing.T) {
	ctx := context.Background()
	params := func(s string) json.RawMessage { return json.RawMessage(s) }
	if _, err := Serve(ctx, &port{primary: self, entry: true}, work, params(`{"machine_id":"box"}`)); err == nil {
		t.Fatal("a hub that is not the primary removed a computer")
	}
	if _, err := Serve(ctx, &port{primary: self}, self, params(`{}`)); err == nil {
		t.Fatal("no machine_id, no error")
	}
	for _, tc := range []struct {
		name string
		p    *port
		want answer
	}{
		{name: "in hub.json", p: &port{primary: self, entry: true}, want: answer{Removed: true, RestartRequired: true}},
		{name: "kept by its manager", p: &port{primary: self, kept: true}, want: answer{Removed: true}},
		{name: "unknown", p: &port{primary: self}, want: answer{Code: "not_found", Error: "There’s no such computer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Serve(ctx, tc.p, self, params(`{"machine_id":"lap","actor":"dev-1"}`))
			if err != nil || got != tc.want {
				t.Fatalf("Serve = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
	p := &port{primary: self, entry: true}
	if _, err := Serve(ctx, p, self, params(`{"machine_id":"lap"}`)); err != nil || p.audit["via"] != "center" ||
		!slices.Contains(p.did, "audit center") {
		t.Fatalf("Serve: %v, audit %v, did %q", err, p.audit, p.did)
	}
}

// A member that already removed it from its hub.json (an earlier try whose answer was lost) answers not_found, but runs
// it until it restarts: its record still lists it. That member counts as having removed it, and is named in
// member_restart; the computer is not taken out of what the primary shows.
func TestRemoveRetriedAfterAMemberDroppedItFromHubJSON(t *testing.T) {
	defer func(was time.Duration) { letGoWait = was }(letGoWait)
	letGoWait = 50 * time.Millisecond
	p := &port{paths: []devicewire.PathInfo{viaMember(home, "lap")}, answers: map[string]answer{home: {Code: "not_found"}},
		lists: map[string]int{home: 1 << 30}}
	if restart, err := Remove(context.Background(), p, "lap", "a", "device"); err != nil || !slices.Equal(restart, []string{"home"}) {
		t.Fatalf("only the member had it: Remove = %v, %v; want [home]", restart, err)
	}
	p = &port{paths: []devicewire.PathInfo{viaMember(home, "lap"), viaMember(work, "lap")},
		answers: map[string]answer{home: {Code: "not_found"}, work: {Removed: true}}, lists: map[string]int{home: 1 << 30}}
	restart, err := Remove(context.Background(), p, "lap", "a", "device")
	if err != nil || !slices.Equal(restart, []string{"home"}) || slices.Contains(p.did, "gone lap") {
		t.Fatalf("Remove = %v, %v, did %q; want [home], still listed until home restarts", restart, err, p.did)
	}
}

// A hub on the way with no route to the member is the member being away too: over the relay its error arrives as the
// hub's text, not its value.
func TestRemoveRelayedUnreachable(t *testing.T) {
	p := &port{entry: true, paths: []devicewire.PathInfo{viaMember(home, "box2")},
		callErrs: map[string]error{home: &rpc.Error{Message: errUnreachable.Error()}}}
	_, err := Remove(context.Background(), p, "box", "a", "device")
	if c := codeOf(err); c == nil || c.status != http.StatusServiceUnavailable || c.code != "member_unreachable" {
		t.Fatalf("Remove: %v, want 503 member_unreachable", err)
	}
	if want := []string{"hold box", `call home machine.remove {"machine_id":"box2","actor":"a"}`, "release"}; !slices.Equal(p.did, want) {
		t.Fatalf("did %q, want %q", p.did, want)
	}
}
