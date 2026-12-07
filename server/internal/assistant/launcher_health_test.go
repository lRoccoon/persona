//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A round checks every launcher once per interval; one that fails a known way, with no repair configured, is blocked;
// agents_list shows it, and agent_start goes to a machine where it works (the directory follows the home).
func TestLauncherHealthRoundAndDetour(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.checks["server/work"] = proto.LauncherCheck{Error: "90 秒内没有回答"} // a first timeout: not repaired yet, not used either
	ctx := context.Background()
	s.models().HealthRound(ctx, true)
	r := healthState(s, "l4", "work")
	if r.State != models.HealthBlocked || r.Kind != models.ErrKindModelRoute || !strings.Contains(r.BlockedReason, "no repair agent") || r.Source != "check" {
		t.Fatalf("l4: %+v", r)
	}
	if ok := healthState(s, "box", "work"); ok.State != models.HealthOK || ok.Model != "m" {
		t.Fatalf("box: %+v", ok)
	}
	if r := healthState(s, "server", "work"); r.State != models.HealthFailing || r.Kind != models.ErrKindTimeout || len(f.starts) != 0 {
		t.Fatalf("server: %+v (starts %v)", r, f.starts)
	}
	n := len(f.checked)
	s.models().HealthRound(ctx, true)
	if len(f.checked) != n {
		t.Fatalf("checked again within the interval: %v", f.checked[n:])
	}
	if len(f.pushes) != 0 {
		t.Fatalf("pushed: %+v", f.pushes)
	}

	list := s.describeAgents(ctx, "all", "", "")
	if !strings.Contains(list, "machine=l4 launcher=work · blocked · model_route") || !strings.Contains(list, "machine=server launcher=work · failing · timeout") ||
		strings.Contains(list, "machine=box") {
		t.Fatalf("agents_list:\n%s", list)
	}
	res, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"修 CI"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.starts) != 1 || f.starts[0]["cwd"] != "/Users/me/code/app" || !strings.Contains(res, "runs on box instead") {
		t.Fatalf("start %v: %s", f.starts, res)
	}
	// `work` is the configured default, so it stays with its blocked record: the next Start uses it.
	var kept struct {
		Launchers []models.LauncherWithHealth `json:"launchers"`
	}
	if err := json.Unmarshal(getJSON(t, s, "/api/v1/machines/l4/launchers"), &kept); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(kept.Launchers, func(l models.LauncherWithHealth) bool { return l.Name == "work" })
	if i < 0 || kept.Launchers[i].Health == nil || kept.Launchers[i].Health.State != models.HealthBlocked {
		t.Fatalf("the configured default lost its reason: %+v", kept.Launchers)
	}
	if body := getJSON(t, s, "/api/v1/launchers/health?state=blocked"); !strings.Contains(string(body), `"machine":"l4"`) || strings.Contains(string(body), `"machine":"box"`) {
		t.Fatalf("health: %s", body)
	}

	// Fixed by hand: the next check (forced here) makes it usable again, and the picker offers it again.
	delete(f.checks, "l4/work")
	postJSON(t, s, "/api/v1/launchers/health/check?machine=l4&launcher=work")
	if r := healthState(s, "l4", "work"); r.State != models.HealthOK || r.BlockedReason != "" || r.Fails != 0 {
		t.Fatalf("after the fix: %+v", r)
	}
	if names := launcherNamesAt(t, s, "/api/v1/machines/l4/launchers"); !slices.Contains(names, "work") {
		t.Fatalf("picker still hides the fixed launcher: %v", names)
	}
}

// pointDefaultAt makes name the launcher Model settings › Agents runs with no pick, and makes sure the machine lists
// it: every other launcher is then one the pickers may hide.
func pointDefaultAt(t *testing.T, s *Service, f *fakeHub, name string) {
	t.Helper()
	f.mu.Lock()
	if !slices.ContainsFunc(f.launcherList, func(l proto.Launcher) bool { return l.Name == name }) {
		f.launcherList = append(f.launcherList, proto.Launcher{Name: name})
	}
	f.mu.Unlock()
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher." + name})
}

// A launcher that is not the configured default is hidden while its latest check fails, and comes back when one passes.
func TestPickerHidesAFailedLauncherThatIsNotTheDefault(t *testing.T) {
	s, f := launcherHealthHub(t)
	pointDefaultAt(t, s, f, "other")
	f.mu.Lock()
	f.checks["l4/work"] = proto.LauncherCheck{Error: `API Error: 401 invalid api key`}
	f.mu.Unlock()
	s.models().HealthRound(context.Background(), true)
	if names := launcherNamesAt(t, s, "/api/v1/machines/l4/launchers"); slices.Contains(names, "work") {
		t.Fatalf("picker offers a launcher that failed its check: %v", names)
	}
	delete(f.checks, "l4/work")
	postJSON(t, s, "/api/v1/launchers/health/check?machine=l4&launcher=work")
	if names := launcherNamesAt(t, s, "/api/v1/machines/l4/launchers"); !slices.Contains(names, "work") {
		t.Fatalf("picker still hides the launcher that works again: %v", names)
	}
}

// unavailableAt is what GET path lists off (`unavailable`), by name, asked in lang.
func unavailableAt(t *testing.T, s *Service, path, lang string) map[string]models.UnavailableLauncher {
	t.Helper()
	var body struct {
		Unavailable []models.UnavailableLauncher `json:"unavailable"`
	}
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Accept-Language", lang)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	out := map[string]models.UnavailableLauncher{}
	for _, u := range body.Unavailable {
		out[u.Name] = u
	}
	return out
}

// New Agent lists a launcher whose latest check failed as unavailable, with why, instead of leaving it out (#14535): the
// failure's class on that computer and the record's line, in the request's language, under code launcher_unhealthy; it
// stays out of the launchers (and so of the presets). It goes back to the launchers when a check passes. The configured
// default stays listed with its record, never in both; the main chat also lists failed launchers as unavailable.
func TestNewAgentListsAFailedLauncherAsUnavailable(t *testing.T) {
	s, f := launcherHealthHub(t)
	pointDefaultAt(t, s, f, "other")
	f.mu.Lock()
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "agy", Source: "antigravity", Agent: "agy", DisplayName: "Antigravity"})
	f.checks["l4/work"] = proto.LauncherCheck{Error: "API Error: 401 invalid api key"}
	f.mu.Unlock()
	ctx := context.Background()
	s.models().HealthRound(ctx, true)
	s.models().RecordHealth(ctx, "l4", "agy", models.HealthResult{Err: "Method not found: session/set_mode", Source: models.HealthSourceStart})

	for _, tc := range []struct{ lang, work, agy string }{
		{"en", "Its key or sign-in was rejected in its last check on l4: API Error: 401 invalid api key",
			"Its CLI on l4 is too old. Update it, then test it again: Method not found: session/set_mode"},
		{"zh-Hans", "在 l4 上的上次检查里，Key 或登录被拒绝了：API Error: 401 invalid api key",
			"l4 上的命令行工具版本太旧，更新后再测一次：Method not found: session/set_mode"},
		{"ja", "l4 での前回のチェックで、キーまたはサインインが拒否されました：API Error: 401 invalid api key",
			"l4 の CLI のバージョンが古すぎます。更新してからもう一度テストしてください：Method not found: session/set_mode"},
	} {
		got := unavailableAt(t, s, "/api/v1/machines/l4/launchers", tc.lang)
		work, agy := got["work"], got["agy"]
		if work.Code != models.UnavailableUnhealthy || work.Kind != "launcher" || work.Reason != tc.work {
			t.Errorf("%s: work: %+v", tc.lang, work)
		}
		if agy.Code != models.UnavailableUnhealthy || agy.Agent != "agy" || agy.DisplayName != "Antigravity" || agy.Reason != tc.agy {
			t.Errorf("%s: agy: %+v", tc.lang, agy)
		}
	}
	if names := launcherNamesAt(t, s, "/api/v1/machines/l4/launchers?purpose=agent.new"); slices.Contains(names, "work") || slices.Contains(names, "agy") {
		t.Fatalf("New Agent offers a launcher that failed its check: %v", names)
	}
	if got := unavailableAt(t, s, "/api/v1/machines/l4/launchers?purpose=agent.new", "en"); got["work"].Code != models.UnavailableUnhealthy {
		t.Fatalf("purpose=agent.new does not list work as unavailable: %+v", got)
	}
	if got := unavailableAt(t, s, "/api/v1/machines/l4/launchers?purpose=assistant", "en"); got["work"].Code != models.UnavailableUnhealthy {
		t.Fatalf("the main chat omitted the failed compatible launcher: %+v", got)
	}
	if got := unavailableAt(t, s, "/api/v1/machines/server/launchers", "en"); len(got) != 0 {
		t.Fatalf("a computer whose launchers all work lists some as unavailable: %+v", got)
	}

	f.mu.Lock()
	delete(f.checks, "l4/work")
	f.mu.Unlock()
	postJSON(t, s, "/api/v1/launchers/health/check?machine=l4&launcher=work")
	if names := launcherNamesAt(t, s, "/api/v1/machines/l4/launchers"); !slices.Contains(names, "work") {
		t.Fatalf("a launcher that works again is not offered: %v", names)
	}
	if got := unavailableAt(t, s, "/api/v1/machines/l4/launchers", "en"); got["work"].Name != "" {
		t.Fatalf("a launcher that works again is still unavailable: %+v", got["work"])
	}

	// the configured default keeps its row and record, and is not listed off as well
	pointDefaultAt(t, s, f, "agy")
	if names := launcherNamesAt(t, s, "/api/v1/machines/l4/launchers"); !slices.Contains(names, "agy") {
		t.Fatalf("the configured default is not listed: %v", names)
	}
	if got := unavailableAt(t, s, "/api/v1/machines/l4/launchers", "en"); got["agy"].Name != "" {
		t.Fatalf("the configured default is listed off as well: %+v", got["agy"])
	}
}

// The failure classes each have their words; a class the picker has none for says the check failed, and a long record
// line is clipped to one short line.
func TestUnhealthyUnavailableWordsEachClass(t *testing.T) {
	long := strings.Repeat("x", 400) + "\nsecond line"
	got := models.UnhealthyUnavailable(i18n.En, "box", []models.UnhealthyLauncher{
		{ConfiguredLauncher: ConfiguredLauncher{Launcher: proto.Launcher{Name: "a"}, AgentType: "codex"}, Record: models.LauncherHealth{Kind: models.ErrKindUsageLimit}},
		{ConfiguredLauncher: ConfiguredLauncher{Launcher: proto.Launcher{Name: "b"}}, Record: models.LauncherHealth{Kind: "something_new", Error: long}},
	})
	if len(got) != 2 || got[0].Reason != "Reached its subscription usage limit on box" || got[0].Agent != "codex" {
		t.Fatalf("usage limit: %+v", got)
	}
	if !strings.HasPrefix(got[1].Reason, "Failed its last check on box: xxx") || strings.Contains(got[1].Reason, "\n") || len([]rune(got[1].Reason)) > 200 {
		t.Fatalf("unknown class with a long line: %q", got[1].Reason)
	}
	for _, kind := range []string{models.ErrKindAuth, models.ErrKindModelRoute, models.ErrKindCLIOutdated, models.ErrKindTimeout, models.ErrKindUsageLimit, models.ErrKindUpstream, models.ErrKindOnboarding, models.ErrKindOther} {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			if text := i18n.T(lang, models.UnhealthyReasonKey(kind), i18n.Args{"machine": "box"}); !strings.Contains(text, "box") || strings.Contains(text, "unhealthy_") {
				t.Errorf("%s %s: %q", kind, lang, text)
			}
		}
	}
}

// A launcher never checked is offered as before (#4437): no result is not a failure, and the checks are off unless the
// manager turns them on.
func TestLauncherPickerKeepsWhatWasNeverChecked(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.mu.Lock()
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "fresh"})
	f.mu.Unlock()
	// No round yet: nothing has a record, and none is hidden.
	if names := launcherNamesAt(t, s, "/api/v1/machines/server/launchers"); !slices.Contains(names, "fresh") {
		t.Fatalf("picker hides a launcher never checked: %v", names)
	}
	if r, ok := s.models().LauncherHealth(context.Background(), "server", "fresh"); ok {
		t.Fatalf("never checked, yet a record: %+v", r)
	}
}

// A health store that cannot be read hides nothing: the records are read lazily, so a hub that just restarted (or a
// database that is briefly away) must not empty the pickers (#4437).
func TestLauncherPickerHidesNothingWhenTheRecordsCannotBeRead(t *testing.T) {
	st := &memStore{}
	s, f := launcherHealthHubOn(t, func(t *testing.T, f *fakeHub) *Service { return newServiceOn(t, f, st) })
	pointDefaultAt(t, s, f, "other")
	f.checks["l4/work"] = proto.LauncherCheck{Error: `API Error: 400 Bare Claude model name cannot be routed`}
	s.models().HealthRound(context.Background(), true)
	if names := launcherNamesAt(t, s, "/api/v1/machines/l4/launchers"); slices.Contains(names, "work") {
		t.Fatalf("picker offers a launcher recorded as blocked: %v", names)
	}

	st.FailKey(models.LaunchersHealthKey, errors.New("database is restarting"))
	restarted, rf := launcherHealthHubOn(t, func(t *testing.T, f *fakeHub) *Service { return newServiceOn(t, f, st) })
	pointDefaultAt(t, restarted, rf, "other") // the fixture's own creation pointed it back at work
	if names := launcherNamesAt(t, restarted, "/api/v1/machines/l4/launchers"); !slices.Contains(names, "work") {
		t.Fatalf("an unreadable store hid the launcher: %v", names)
	}
}

// A managed provider whose setting cannot be read is not a launcher that was deleted: a message must not be refused as
// launcher_missing on a failed read (#4437).
func TestUnreadableProviderListIsNotALauncherDeletion(t *testing.T) {
	st := &memStore{}
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "work"}}
	s := newServiceOn(t, f, st)
	ctx := context.Background()
	if err := s.models().PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{{Name: "gw", BaseURL: "http://127.0.0.1:1", Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	if _, state := s.readinessLauncher(ctx, "server", "gw"); state != launcherThere {
		t.Fatalf("a configured managed launcher is not seen: %d", state)
	}
	st.FailKey(models.LaunchersManagedKey, errors.New("database is restarting"))
	if _, state := s.readinessLauncher(ctx, "server", "gw"); state != launcherUnknownHere {
		t.Fatalf("an unreadable provider list was read as a deletion: %d", state)
	}
}

// The launcher the configuration runs with no pick stays listed even when its latest check failed, with its record:
// the next start will use it, and the form must be able to say why it may fail instead of going silent (#4437).
func TestPickerKeepsTheConfiguredDefaultWithItsReason(t *testing.T) {
	s, _ := launcherHealthHub(t)
	s.models().HealthRound(context.Background(), true)
	var body struct {
		Launchers []models.LauncherWithHealth `json:"launchers"`
		Default   map[string]string           `json:"default"`
	}
	raw := getJSON(t, s, "/api/v1/machines/l4/launchers")
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Default["provider"] != "work" {
		t.Fatalf("the fixture's default is not work: %s", raw)
	}
	var kept *models.LauncherWithHealth
	for i, l := range body.Launchers {
		if l.Name == "work" {
			kept = &body.Launchers[i]
		}
	}
	if kept == nil || kept.Health == nil || kept.Health.State != models.HealthBlocked || kept.Health.Kind != models.ErrKindModelRoute {
		t.Fatalf("the configured default lost its reason: %s", raw)
	}
	// The same machine's main-chat list has no such default, so the failed launcher is hidden there.
	if names := launcherNamesAt(t, s, "/api/v1/machines/l4/launchers?purpose=assistant"); slices.Contains(names, "work") {
		t.Fatalf("the main chat's list offers the launcher that failed: %v", names)
	}
}

// The machines are checked spaces apart (healthStagger): every one runs the same probe prompt, and a model gateway
// that pins it to one upstream account serves a burst of them behind one another until each times out.
func TestLauncherHealthStaggersMachines(t *testing.T) {
	s, f := launcherHealthHub(t)
	models.HealthStagger = 150 * time.Millisecond
	s.models().HealthRound(context.Background(), true)
	if len(f.checkedAt) != 3 {
		t.Fatalf("checked %v", f.checked)
	}
	for i := 1; i < len(f.checkedAt); i++ {
		if gap := f.checkedAt[i].Sub(f.checkedAt[i-1]); gap < 120*time.Millisecond { // a little under for waking from the timer
			t.Fatalf("checks %d and %d only %v apart; the machines are not staggered (%v)", i-1, i, gap, f.checked)
		}
	}
}

// A check that times out is asked once more at once: a gateway can leave one request silent while the account
// answers the next. Only a second timeout in a row is recorded; other errors are recorded without a second check.
func TestLauncherHealthRetriesATimeoutOnce(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.checks["server/work"] = proto.LauncherCheck{Error: "90 秒内没有回答；signal: killed"} // answers the next time
	f.checks["box/work"] = proto.LauncherCheck{Error: "90 秒内没有回答"}                   // silent twice
	f.onCheck = func(f *fakeHub) {
		if n := len(f.checked); n > 0 && f.checked[n-1] == "server/work" && slices.Contains(f.checked[:n-1], "server/work") {
			delete(f.checks, "server/work")
		}
	}
	s.models().HealthRound(context.Background(), true)
	count := func(key string) int {
		n := 0
		for _, c := range f.checked {
			if c == key {
				n++
			}
		}
		return n
	}
	if r := healthState(s, "server", "work"); r.State != models.HealthOK || r.Fails != 0 || count("server/work") != 2 {
		t.Fatalf("server: %+v after %d checks (%v)", r, count("server/work"), f.checked)
	}
	if r := healthState(s, "box", "work"); r.State != models.HealthFailing || r.Kind != models.ErrKindTimeout || r.Fails != 1 || count("box/work") != 2 {
		t.Fatalf("box: %+v after %d checks (%v)", r, count("box/work"), f.checked)
	}
	if r := healthState(s, "l4", "work"); r.Kind != models.ErrKindModelRoute || count("l4/work") != 1 {
		t.Fatalf("l4: %+v after %d checks (%v)", r, count("l4/work"), f.checked)
	}
}

// Off unless hub.json turns it on: no checks, no repairs; a failed start still counts.
func TestLauncherHealthOffByDefault(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.hello.Agents.LauncherHealth.Enabled = nil
	f.hello.Agents.LauncherHealth.Repair.Skill = "agent-cli-setup"
	s.models().HealthRound(context.Background(), true)
	if len(f.checked) != 0 || len(f.starts) != 0 || len(s.models().HealthRecords(context.Background(), "", "")) != 0 {
		t.Fatalf("checked %v, starts %v", f.checked, f.starts)
	}
	f.mu.Lock()
	f.checks["box/work"] = proto.LauncherCheck{Error: "90 秒内没有回答"} // the follow-up check fails too
	f.failStart = errors.New("session.start: context deadline exceeded")
	f.mu.Unlock()
	if _, err := s.runTool(context.Background(), "server", "conv9", "agent_start", json.RawMessage(`{"machine":"box","cwd":"/Users/me/x","prompt":"hi"}`)); err == nil {
		t.Fatal("started")
	}
	if r := healthState(s, "box", "work"); r.Fails == 0 || r.State != models.HealthFailing {
		t.Fatalf("not recorded: %+v", r)
	}
}

// A CLI too old is the node's to update; the launcher checks again and works.
func TestLauncherHealthUpgradesTheCLI(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.checks["l4/work"] = proto.LauncherCheck{Agent: "claude", Error: "error: unknown option '--plugin-dir'"}
	f.repairRes = &proto.LauncherRepair{OK: true, Output: "Successfully updated"}
	f.onRepair = func(f *fakeHub) { delete(f.checks, "l4/work") }
	s.models().HealthRound(context.Background(), true)
	r := healthState(s, "l4", "work")
	if r.State != models.HealthOK || r.Repair == nil || r.Repair.Action != models.LauncherRepairUpgrade || !r.Repair.OK || len(f.repairs) != 1 || f.repairs[0]["action"] != "upgrade_cli" {
		t.Fatalf("%+v (repairs %v)", r, f.repairs)
	}
}

// Without a node that can update it, and with a repair skill configured, an agent on the assistant's machine gets the
// broken launchers (on a quiet todo); once it stops they are checked again: fixed, or blocked with what it said.
func TestLauncherHealthRepairAgent(t *testing.T) {
	for _, fixed := range []bool{true, false} {
		s, f := launcherHealthHub(t)
		f.hello.Agents.LauncherHealth.Repair.Skill = "agent-cli-setup"
		ctx := context.Background()
		s.models().HealthRound(ctx, true)
		r := healthState(s, "l4", "work")
		if r.State != models.HealthRepairing || r.Repair == nil || r.Repair.Action != "agent" || len(f.starts) != 1 {
			t.Fatalf("repairing: %+v, starts %v", r, f.starts)
		}
		start := f.starts[0]
		prompt, _ := start["prompt"].(string)
		if start["cwd"] != "/home/me" || start["launcher"] != "work" || start["permission_mode"] != "bypassPermissions" || !strings.Contains(prompt, "agent-cli-setup") ||
			!strings.Contains(prompt, "Bare Claude model name") || !strings.Contains(prompt, "ssh l4-ssh") {
			t.Fatalf("repair start: %v", start)
		}
		todo := onlyTodo(s)
		if !todo.Quiet || todo.Origin != "" || len(todo.Agents) != 1 || todo.Agents[0].MachineID != "server" {
			t.Fatalf("todo: %+v", todo)
		}
		// Not before it has had a moment, nor while it works.
		f.mu.Lock()
		f.sessions["server"] = []proto.Session{{SessionID: "s1", MachineID: "server", State: proto.StateWorking, Status: proto.StatusWorking}}
		f.mu.Unlock()
		s.models().FollowRepairs(ctx, s.models().HealthConfig(ctx))
		if healthState(s, "l4", "work").State != models.HealthRepairing {
			t.Fatal("followed too early")
		}
		s.models().HealthState().Mu.Lock()
		s.models().HealthState().Repairs["l4"].StartedAt = time.Now().Add(-3 * time.Minute)
		s.models().HealthState().Mu.Unlock()
		s.models().FollowRepairs(ctx, s.models().HealthConfig(ctx))
		if healthState(s, "l4", "work").State != models.HealthRepairing {
			t.Fatal("followed while it works")
		}
		f.mu.Lock()
		f.sessions["server"] = []proto.Session{{SessionID: "s1", MachineID: "server", State: proto.StateUnread, Status: proto.StatusIdle, LastText: "reconfigured the gateway"}}
		if fixed {
			delete(f.checks, "l4/work")
		}
		f.mu.Unlock()
		s.models().FollowRepairs(ctx, s.models().HealthConfig(ctx))
		r = healthState(s, "l4", "work")
		if fixed && (r.State != models.HealthOK || r.Repair == nil || !r.Repair.OK) {
			t.Fatalf("fixed: %+v", r)
		}
		if !fixed && (r.State != models.HealthBlocked || !strings.Contains(r.BlockedReason, "reconfigured the gateway")) {
			t.Fatalf("not fixed: %+v", r)
		}
		if len(s.models().HealthState().Repairs) != 0 || len(f.pushes) != 0 {
			t.Fatalf("repairs left %v, pushes %v", s.models().HealthState().Repairs, f.pushes)
		}
	}
}

// A start that fails counts against the launcher there (a check follows to confirm); a dropped link does not.
func TestLauncherHealthRecordsFailedStarts(t *testing.T) {
	s, f := launcherHealthHub(t)
	delete(f.checks, "l4/work")
	f.checks["box/work"] = proto.LauncherCheck{Error: "90 秒内没有回答"}
	f.failStart = errors.New("session.start: context deadline exceeded")
	ctx := context.Background()
	if _, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"box","cwd":"/Users/me/x","prompt":"hi"}`)); err == nil {
		t.Fatal("started")
	}
	waitFor(t, "the follow-up check", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.checked) > 0
	})
	waitFor(t, "the record", func() bool { r := healthState(s, "box", "work"); return r.Source == "check" && r.Fails == 2 })
	if r := healthState(s, "box", "work"); r.State != models.HealthFailing || r.Kind != models.ErrKindTimeout {
		t.Fatalf("%+v", r)
	}
	s.models().RecordStartFailure(ctx, "l4", "work", fmt.Errorf("session.start: %w", rpc.ErrClosed))
	if _, ok := s.models().LauncherHealth(ctx, "l4", "work"); ok {
		t.Fatal("a dropped link counted")
	}
}

// A task planned on a machine whose launcher does not work there is put on one where it does, and says why.
func TestLauncherHealthMovesPlannedTasks(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	f.checks["server/work"] = proto.LauncherCheck{Error: "90 秒内没有回答"}
	ctx := context.Background()
	s.models().HealthRound(ctx, true)
	res, err := s.toolTaskPlan(ctx, "conv9", json.RawMessage(`{"tasks":[{"title":"修 CI","permission":"bypassPermissions","prompt":"修 CI","machine":"l4","cwd":"~/code/app","launcher":"work",
		"readonly":false,"user_requested":false,"machine_policy":"flexible","why":"代码在那"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	id := regexp.MustCompile(`plan_[0-9a-f]+`).FindString(res)
	p, err := s.loadPlan(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if task := p.Tasks[0]; task.Machine != "box" || task.Cwd != "/Users/me/code/app" || !strings.Contains(task.Why, "failed its health check on l4") {
		t.Fatalf("task: %+v", task)
	}
}

// A refusal on the detour happens before any session starts, so the placement
// records the attempted detour target as failed with no confirmed choice.
func TestAgentStartRecordsRefusedHealthDetour(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.checks["server/work"] = proto.LauncherCheck{Error: "unavailable"}
	s.models().HealthRound(ctx, true)
	s.devs = &resourceDevs{
		fleetDevs: newFleetDevs(),
		machines:  map[string]*proto.Machine{"box": admissionMachine(8)},
		samples:   map[string]*proto.MetricSample{"box": admissionSample(99, 16<<30, 2<<30, 1)},
	}
	_, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"Check CI"}`))
	if !isAdmissionDenied(err) || len(f.starts) != 0 {
		t.Fatalf("expected admission refusal on the detour, got %v, starts %v", err, f.starts)
	}
	p := onlyStoredPlacement(t, s.store().(models.SettingsPrefixStore))
	checkPlacementGolden(t, &p, "v1 enforce l4 ->  (assistant-tasks.admission_load) | l4 launcher_unhealthy | server launcher_unhealthy | box assistant-tasks.admission_load health=0")
	if p.Status != placementStatusFailed || p.Target != "box" || p.Choice != "" || p.SessionID != "" || p.Error == "" {
		t.Fatalf("refused health detour placement = %+v, want failed targeting box with empty choice/session", p)
	}
}

func TestAgentStartDetourRecomputesLauncherPermission(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.zshrc = map[string][]proto.Launcher{
		"l4":     {{Name: "work", Agent: "claude"}},
		"server": {{Name: "work", Agent: "codex"}},
		"box":    {{Name: "work", Agent: "claude"}},
	}
	ctx := context.Background()
	s.models().HealthRound(ctx, true) // l4/work is blocked, so the start moves to box.
	res, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"修 CI"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, "runs on server instead") || len(f.starts) != 1 {
		t.Fatalf("start was not detoured: %v, %s", f.starts, res)
	}
	if got := f.starts[0]["permission_mode"]; got != nil {
		t.Fatalf("detour to Codex inherited Claude permission %v", got)
	}
}

// A start aimed at a machine whose launcher has a failing record probes that machine once on the spot: when the
// launcher works now (fixed since the record), the record is cleared and the start stays on the asked machine (#2018).
func TestLauncherHealthRecheckClearsStaleRecord(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	s.models().HealthRound(ctx, true) // l4/work fails and is blocked
	if r := healthState(s, "l4", "work"); !r.Unusable() {
		t.Fatalf("seed record: %+v", r)
	}
	delete(f.checks, "l4/work") // the launcher was fixed after the record was written
	n := len(f.checked)
	res, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"修 CI"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.checked) != n+1 || f.checked[n] != "l4/work" {
		t.Fatalf("on-demand check: %v", f.checked[n:])
	}
	if r := healthState(s, "l4", "work"); r.State != models.HealthOK || r.Fails != 0 || r.Source != "check" {
		t.Fatalf("record not cleared: %+v", r)
	}
	if len(f.starts) != 1 || f.starts[0]["cwd"] != "/home/me/code/app" {
		t.Fatalf("the start did not stay on l4: %v", f.starts)
	}
	if strings.Contains(res, "runs on") {
		t.Fatalf("the start was rerouted: %s", res)
	}
}

// An on-demand probe that still fails leaves the record untouched and the start reroutes as before; a second start
// within healthRecheckThrottle trusts that answer and does not probe again. A machine that cannot answer the probe
// gives no result and reroutes the same way.
func TestLauncherHealthRecheckThrottleAndFailure(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.checks["server/work"] = proto.LauncherCheck{Error: "90 秒内没有回答"} // box is the only healthy alternative
	s.models().HealthRound(ctx, true)
	before := healthState(s, "l4", "work")
	n := len(f.checked)
	res, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"修 CI"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.checked) != n+1 || f.checked[n] != "l4/work" {
		t.Fatalf("on-demand check: %v", f.checked[n:])
	}
	if len(f.starts) != 1 || f.starts[0]["cwd"] != "/Users/me/code/app" || !strings.Contains(res, "runs on box instead") {
		t.Fatalf("not rerouted: starts %v, answer %s", f.starts, res)
	}
	if r := healthState(s, "l4", "work"); r.CheckedAt != before.CheckedAt || r.Fails != before.Fails || r.State != before.State {
		t.Fatalf("the failed probe changed the record: before %+v, after %+v", before, r)
	}

	// Throttled: the next start does not probe again but still reroutes.
	n = len(f.checked)
	if _, err := s.runTool(ctx, "server", "conv10", "agent_start", json.RawMessage(`{"machine":"l4","cwd":"/home/me/code/app","prompt":"再修"}`)); err != nil {
		t.Fatal(err)
	}
	if len(f.checked) != n {
		t.Fatalf("probed again within the throttle: %v", f.checked[n:])
	}
	if len(f.starts) != 2 {
		t.Fatalf("starts: %v", f.starts)
	}

	// The node can no longer answer: the probe gives no result and the detour still moves the start to a healthy one.
	l4 := f.devices[1]
	f.mu.Lock()
	delete(f.sessions, "l4")
	f.mu.Unlock()
	s.models().HealthState().Mu.Lock()
	delete(s.models().HealthState().RecheckAt, models.HealthKey("l4", "work"))
	s.models().HealthState().Mu.Unlock()
	if _, got, checked := s.models().RecheckLauncherNow(ctx, "l4", "work"); !checked || got {
		t.Fatalf("want no answer from the gone machine, got checked=%v got=%v", checked, got)
	}
	alt, _, moved := s.models().HealthDetour(ctx, l4, "work")
	if !moved || alt.ID != "box" {
		t.Fatalf("unreachable detour: moved=%v alt=%s", moved, alt.ID)
	}
}

// A fresh usage limit waits for the recheck throttle (TestUsageLimitRuleUnknownResetIsRechecked: after it); a
// launcher missing from the terminal's shell cannot be rechecked in the probe's login shell, where it runs fine.
func TestLauncherHealthRecheckSkipsSpecialRecords(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "usage limit reached", Source: "check"})
	if r := healthState(s, "l4", "work"); r.Kind != models.ErrKindUsageLimit {
		t.Fatalf("seed usage_limit: %+v", r)
	}
	n := len(f.checked)
	if _, note, moved := s.models().HealthDetour(ctx, f.devices[1], "work"); !moved || !strings.Contains(note, "usage limit") {
		t.Fatalf("usage limit detour: moved=%v note=%q", moved, note)
	}
	if len(f.checked) != n {
		t.Fatalf("a usage limit was probed: %v", f.checked[n:])
	}

	editHealth(s, "l4", "work", func(r *models.LauncherHealth) {
		r.State, r.Kind, r.BlockedReason = models.HealthBlocked, models.ErrKindNotInTerminal, "the new tab's shell (bash) has no command work"
	})
	n = len(f.checked)
	if _, note, moved := s.models().HealthDetour(ctx, f.devices[1], "work"); !moved || !strings.Contains(note, models.ErrKindNotInTerminal) {
		t.Fatalf("terminal detour: moved=%v note=%q", moved, note)
	}
	if len(f.checked) != n {
		t.Fatalf("a terminal-shell record was probed: %v", f.checked[n:])
	}
}

// Two starts for the same failing launcher at once run one on-demand probe; the second waits for its answer.
func TestLauncherHealthRecheckSingleFlight(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "broken", Source: "check"})
	delete(f.checks, "l4/work") // the probe now succeeds; the stale record is what is wrong
	release, entered := make(chan struct{}), make(chan struct{})
	f.onCheck = func(*fakeHub) {
		close(entered)
		<-release
	}
	type answer struct {
		res     models.HealthResult
		got     bool
		checked bool
	}
	answers := make(chan answer, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r, g, c := s.models().RecheckLauncherNow(context.Background(), "l4", "work")
		answers <- answer{r, g, c}
	}()
	<-entered
	waitFor(t, "the in-flight probe", func() bool {
		s.models().HealthState().Mu.Lock()
		n := len(s.models().HealthState().Recheck)
		s.models().HealthState().Mu.Unlock()
		return n == 1
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		r, g, c := s.models().RecheckLauncherNow(context.Background(), "l4", "work")
		answers <- answer{r, g, c}
	}()
	// Both callers must be parked in recheckLauncherNow before the probe is allowed to finish, or the second one
	// could arrive after the cleanup and take the throttle branch instead of joining the probe.
	waitFor(t, "the second caller to join the probe", func() bool {
		s.models().HealthState().Mu.Lock()
		rc := s.models().HealthState().Recheck[models.HealthKey("l4", "work")]
		joined := rc != nil && rc.Waiters >= 1
		s.models().HealthState().Mu.Unlock()
		return joined
	})
	close(release)
	wg.Wait()
	for i := 0; i < 2; i++ {
		a := <-answers
		if !a.checked || !a.got || !a.res.Ok {
			t.Fatalf("caller %d got %+v", i, a)
		}
	}
	s.models().HealthState().Mu.Lock()
	left := len(s.models().HealthState().Recheck)
	s.models().HealthState().Mu.Unlock()
	if left != 0 {
		t.Fatalf("in-flight entries left: %d", left)
	}
	f.mu.Lock()
	probes := 0
	for _, c := range f.checked {
		if c == "l4/work" {
			probes++
		}
	}
	f.mu.Unlock()
	if probes != 1 {
		t.Fatalf("probes ran: %d", probes)
	}
}

func postJSON(t *testing.T, s *Service, path string) []byte {
	t.Helper()
	w := serve(s, "POST", path, "")
	if w.Code != 200 {
		t.Fatalf("POST %s: %d %s", path, w.Code, w.Body)
	}
	return w.Body.Bytes()
}

// A start the node turned down before running the launcher (a directory that is not there, a coded refusal of the
// request) says nothing about the launcher: it is not recorded, and a planned task is not moved off the machine for it
// (#3790). A failure of the run itself, or the machine not able to run it now, still counts.
func TestLauncherHealthIgnoresRefusedStarts(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	delete(f.checks, "l4/work")
	ctx := context.Background()
	for _, err := range []error{
		&rpc.Error{Message: "directory /home/me/nope does not exist"},
		fmt.Errorf("session.start: %w", &rpc.Error{Message: `unknown permission mode "yolo"`}),
		&rpc.Error{Message: "invalid model"},
		&rpc.Error{Code: "codex_needs_prompt", Message: "新建 Codex 会话要连第一条消息一起发"},
		&rpc.Error{Code: proto.CodeNodeOutdated, Message: "node too old"},
		&rpc.Error{Code: "ultracode_unsupported", Message: "Claude Code 版本太旧"},
		&rpc.Error{Code: "readonly_unsupported", Message: "This launcher cannot enforce read-only mode"},
		&rpc.Error{Code: proto.CodeDirectoryUntypable, Message: "a directory name with a tab"},
	} {
		s.models().RecordStartFailure(ctx, "l4", "work", err)
		if r, ok := s.models().LauncherHealth(ctx, "l4", "work"); ok {
			t.Fatalf("%v counted against the launcher: %+v", err, r)
		}
	}
	for _, err := range []error{
		&rpc.Error{Message: "wait for claude session: context deadline exceeded"},
		&rpc.Error{Code: "engine_missing", Message: "herdr is not running"},
		&rpc.Error{Code: "runtime_away", Message: "runtime not connected"},
		errors.New("session.start: context deadline exceeded"),
	} {
		if models.StartRefused(err) {
			t.Fatalf("%v read as a refused request", err)
		}
	}

	f.mu.Lock()
	f.failStart = &rpc.Error{Message: "directory /home/me/nope does not exist"}
	f.mu.Unlock()
	s.startPlanTask("plan_x", "conv1", 0, PlanTask{Title: "修 CI", Prompt: "修 CI", Machine: "l4", Cwd: "/home/me/nope", Launcher: "work", Permission: "bypassPermissions"}, false)
	f.mu.Lock()
	starts := append([]map[string]any(nil), f.starts...)
	checked := len(f.checked)
	f.mu.Unlock()
	if len(starts) != 1 || checked != 0 {
		t.Fatalf("a bad directory was retried elsewhere or checked: starts %v, checks %d", starts, checked)
	}
	if r, ok := s.models().LauncherHealth(ctx, "l4", "work"); ok {
		t.Fatalf("recorded: %+v", r)
	}
}

func TestLauncherHealthAfterStartError(t *testing.T) {
	for _, tc := range []struct {
		name, sessionID, code, message string
		state                          string
		checks                         int
	}{
		{"Paseo missing directory", "", "bad_request", "没有这个目录：~/missing", models.HealthOK, 0},
		{"invalid start parameters", "", "bad_request", "invalid start parameters", models.HealthOK, 0},
		{"Go node missing directory", "", "", "directory /home/me/missing does not exist", models.HealthOK, 0},
		{"native archive restore failed", "s1", "native_archive_failed", "Codex cannot restore its archived session", models.HealthOK, 0},
		{"native archive busy", "s1", "native_archive_busy", "the agent is working", models.HealthOK, 0},
		{"native archive live", "s1", "native_archive_live", "Codex still has this session open", models.HealthOK, 0},
		{"codex takeover refusal", "s1", "codex_takeover_writer_busy", "writer busy", models.HealthOK, 0},
		{"single-session uncoded resume failure", "s1", "", "Error: Failed to resume session from /tmp/rollout.jsonl: thread/resume failed: list_turns is not supported yet (code -32601)", models.HealthOK, 0},
		{"Paseo provider failed", "", "start_failed", "Provider unavailable", models.HealthFailing, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := launcherHealthHubOn(t, newStorelessService)
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				before := s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Ok: true, Source: models.HealthSourceCheck})
				s.models().StartEnded(ctx, StartEnded{MachineID: "l4", SessionID: tc.sessionID, Launcher: "work", Code: tc.code, Error: tc.message})
				synctest.Wait()
				after := healthState(s, "l4", "work")
				if after.State != tc.state || tc.state == models.HealthOK && after.Rev != before.Rev {
					t.Fatalf("health after %q: %+v, want state %q (before: %+v)", tc.message, after, tc.state, before)
				}
				if got := checkedNow(f); len(got) != tc.checks {
					t.Fatalf("checks = %v, want %d", got, tc.checks)
				}
			})
		})
	}
}

// The main chat's menu follows the same rule as New Agent's (#4437): a launcher whose latest check failed is not
// offered there either, and comes back with a passing one.
func TestMainChatPickerHidesWhatFailed(t *testing.T) {
	s, f := launcherHealthHub(t)
	pointDefaultAt(t, s, f, "other")
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.other"})
	s.models().HealthRound(context.Background(), true)
	const main = "/api/v1/machines/l4/launchers?purpose=assistant"
	if names := launcherNamesAt(t, s, main); slices.Contains(names, "work") {
		t.Fatalf("the main chat's menu offers the launcher that failed: %v", names)
	}
	delete(f.checks, "l4/work")
	postJSON(t, s, "/api/v1/launchers/health/check?machine=l4&launcher=work")
	if names := launcherNamesAt(t, s, main); !slices.Contains(names, "work") {
		t.Fatalf("the main chat's menu still hides the fixed launcher: %v", names)
	}
}

func TestAssistantPickerListsExhaustedLauncherWithReset(t *testing.T) {
	s, f := launcherHealthHub(t)
	pointDefaultAt(t, s, f, "other")
	f.mu.Lock()
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "work", Source: "claude", Agent: "claude", DisplayName: "Work", Assistant: true})
	f.mu.Unlock()
	ctx := context.Background()
	reset := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "subscription usage limit", Kind: models.ErrKindUsageLimit, ResetsAt: &reset, Source: models.HealthSourceSession})
	for _, configured := range []string{"other", "work"} {
		setModel(t, s, "assistant", ModelBinding{Provider: "launcher." + configured})
		path := "/api/v1/machines/l4/launchers?purpose=assistant"
		got := unavailableAt(t, s, path, "en")["work"]
		if got.Code != models.UnavailableUnhealthy || got.Agent != "claude" || got.ResetsAt == nil || !got.ResetsAt.Equal(reset) {
			t.Fatalf("default %s: missing exhausted launcher/reset: %+v", configured, got)
		}
		if slices.Contains(launcherNamesAt(t, s, path), "work") {
			t.Fatalf("default %s: exhausted launcher is selectable", configured)
		}
	}
}

// stuckHealthStore is a database whose launcher health setting never answers a write.
type stuckHealthStore struct{ *fleetMem }

func (s stuckHealthStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == models.LaunchersHealthKey {
		<-ctx.Done()
		return ctx.Err()
	}
	return s.fleetMem.PutSetting(ctx, key, v)
}

// A launcher health save that the database does not answer gives up at historyTimeout: the health lock, which every
// start and readiness check takes, is not held for good (#5467).
func TestLauncherHealthSaveIsBounded(t *testing.T) {
	shortHistoryTimeout(t, 100*time.Millisecond)
	ft := newFleetTestOn(t, stuckHealthStore{newFleetMem()})
	s := ft.s
	done := make(chan models.LauncherHealth, 1)
	go func() {
		done <- s.models().RecordHealth(context.Background(), "mac", "claude", models.HealthResult{Ok: true, Source: "check"})
	}()
	select {
	case r := <-done:
		if r.State != models.HealthOK {
			t.Fatalf("record = %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("recording a launcher's health waits for the database for good")
	}
	got := make(chan bool, 1)
	go func() { _, ok := s.models().LauncherHealth(context.Background(), "mac", "claude"); got <- ok }()
	select {
	case ok := <-got:
		if !ok {
			t.Fatal("the record is not kept in memory when it could not be saved")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reading launcher health waits behind the stuck save")
	}
}

func TestNativeNotLoggedInVsManagedAuthFailure(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.mu.Lock()
	f.sessions["worker"] = nil
	f.devices = []Device{
		{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.50"},
	}
	f.zshrc = map[string][]proto.Launcher{
		"worker": {
			{Name: "claude", Source: "builtin", Agent: "claude"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
			{Name: "agy", Source: "antigravity", Agent: "agy", BuiltinCompanion: true},
		},
	}
	f.checks = map[string]proto.LauncherCheck{
		"worker/claude": {Agent: "claude", Error: "Not logged in · Please run /login"},
		"worker/codex":  {Agent: "codex", NotLoggedIn: true, Error: "not logged in"},
		"worker/agy":    {Agent: "agy", Error: "⚠ UNAUTHENTICATED (code 401): Please sign in."},
		"worker/gw":     {Agent: "claude", Error: `API Error: 401 {"error":"invalid or missing API key"}`},
	}
	f.mu.Unlock()
	if err := s.models().PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{{
		ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example", Model: "claude-opus-5-5"},
		Share:           "all",
	}}); err != nil {
		t.Fatal(err)
	}

	s.models().HealthRound(ctx, true)
	// Also record a native agy failure directly (agy is a runtime launcher, so periodic round skips until asked/failed).
	s.models().RecordHealth(ctx, "worker", "agy", models.HealthResult{Agent: "agy", Err: "⚠ UNAUTHENTICATED (code 401): Please sign in.", Source: models.HealthSourceCheck})

	for _, tc := range []struct {
		launcher string
		channel  string
	}{
		{"claude", "native:claude"},
		{"codex", "native:codex"},
		{"agy", "native:agy"},
	} {
		r, ok := s.models().LauncherHealth(ctx, "worker", tc.launcher)
		if !ok {
			t.Fatalf("%s: missing record", tc.launcher)
		}
		if r.Channel != tc.channel || r.ChannelKind != proto.ChannelNative {
			t.Fatalf("%s: channel=%q kind=%q, want %q native", tc.launcher, r.Channel, r.ChannelKind, tc.channel)
		}
		if r.State != models.HealthNotLoggedIn || r.Kind != models.ErrKindNotLoggedIn || r.Fails != 0 || r.Repairs != 0 || r.BlockedReason != "" {
			t.Fatalf("%s: want neutral not_logged_in with zero fails/repairs, got %+v", tc.launcher, r)
		}
		if r.Failing() {
			t.Fatalf("%s: not_logged_in must never be failing()", tc.launcher)
		}
		if r.UnusableForDispatch() != (tc.launcher == "codex") { // only codex's came from a sign-in check (#24277)
			t.Fatalf("%s: unusableForDispatch() = %v", tc.launcher, r.UnusableForDispatch())
		}
		if r.RepairNow() {
			t.Fatalf("%s: not_logged_in must never trigger repairNow()", tc.launcher)
		}
	}

	// Managed channel encountering 401 MUST stay failing/blocked red alert.
	gw, ok := s.models().LauncherHealth(ctx, "worker", "gw")
	if !ok {
		t.Fatal("gw: missing record")
	}
	if gw.Channel != "gw" || gw.ChannelKind != proto.ChannelManaged {
		t.Fatalf("gw: channel=%q kind=%q, want gw managed", gw.Channel, gw.ChannelKind)
	}
	if !gw.Failing() || gw.Kind != models.ErrKindAuth || gw.Fails < 1 {
		t.Fatalf("gw: managed 401 must remain failing(auth), got %+v", gw)
	}
	if gw.State != models.HealthBlocked { // no repair skill configured -> repairMachine blocks managed failing(auth)
		t.Fatalf("gw: want blocked after unconfigured repair, got %+v", gw)
	}

	// GET /api/v1/launchers/health?state=failing and GET /api/v1/execution/health?state=failing NEVER include not_logged_in.
	for _, endpoint := range []string{"/api/v1/launchers/health?state=failing", "/api/v1/execution/health?state=failing"} {
		body := string(getJSON(t, s, endpoint))
		if strings.Contains(body, `"not_logged_in"`) || strings.Contains(body, `"native:claude"`) {
			t.Fatalf("%s leaked not_logged_in: %s", endpoint, body)
		}
	}

	// GET /api/v1/execution/health supports ?machine=, ?channel=, ?state=.
	var resp struct {
		Records []models.LauncherHealth `json:"records"`
	}
	if err := json.Unmarshal(getJSON(t, s, "/api/v1/execution/health?machine=worker&state=not_logged_in"), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Records) != 3 {
		t.Fatalf("want 3 not_logged_in records, got %+v", resp.Records)
	}
	if err := json.Unmarshal(getJSON(t, s, "/api/v1/execution/health?channel=native:codex"), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Records) != 1 || resp.Records[0].Channel != "native:codex" {
		t.Fatalf("channel filter mismatch: %+v", resp.Records)
	}

	// healthLines (agents_list) must exclude not_logged_in, while still showing managed gw fault.
	lines := s.models().HealthLines(ctx, "worker")
	if strings.Contains(lines, "claude") || strings.Contains(lines, "codex") || strings.Contains(lines, "agy") {
		t.Fatalf("healthLines leaked not_logged_in: %s", lines)
	}
	if !strings.Contains(lines, "launcher=gw") {
		t.Fatalf("healthLines dropped managed failure: %s", lines)
	}

	// Native Codex coded start error (CodeCodexNotLoggedIn) normalizes to not_logged_in, not red alert.
	s.models().RecordStartFailure(ctx, "worker", "codex", fmt.Errorf("session.start: %w", &rpc.Error{
		Code:    proto.CodeCodexNotLoggedIn,
		Message: "Codex stopped on sign-in screen",
	}))
	if r := healthState(s, "worker", "codex"); r.State != models.HealthNotLoggedIn || r.Kind != models.ErrKindNotLoggedIn || r.Fails != 0 {
		t.Fatalf("native codex coded sign-in error did not normalize: %+v", r)
	}
}

func TestHealthLoadLockedMigratesLegacyNativeAuthIdempotently(t *testing.T) {
	st := &memStore{}
	f := newFakeHub().withMachine()
	ctx := context.Background()
	now := time.Now().UTC()

	// Seed pre-PR-2 persisted records: native claude/codex blocked with auth, plus managed gw blocked with auth.
	seed := models.HealthStore{
		Records: []models.LauncherHealth{
			{Machine: "worker", Launcher: "claude", Agent: "claude", State: models.HealthBlocked, Kind: models.ErrKindAuth, Error: "Not logged in · Please run /login", CheckedAt: now, Source: models.HealthSourceCheck, Fails: 4, Repairs: 2, BlockedReason: "no repair agent"},
			{Machine: "worker", Launcher: "codex", Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindAuth, Error: "401 Unauthorized", CheckedAt: now, Source: models.HealthSourceCheck, Fails: 2},
			{Machine: "worker", Launcher: "gw", Agent: "claude", Channel: "gw", ChannelKind: proto.ChannelManaged, State: models.HealthBlocked, Kind: models.ErrKindAuth, Error: "401 invalid API key", CheckedAt: now, Source: models.HealthSourceCheck, Fails: 3, BlockedReason: "no repair agent"},
		},
	}
	if err := st.PutSetting(ctx, models.LaunchersHealthKey, seed); err != nil {
		t.Fatal(err)
	}

	s1 := newServiceOn(t, f, st)
	for _, launcher := range []string{"claude", "codex"} {
		r, ok := s1.models().LauncherHealth(ctx, "worker", launcher)
		if !ok || r.State != models.HealthNotLoggedIn || r.Kind != models.ErrKindNotLoggedIn || r.Fails != 0 || r.Repairs != 0 || r.BlockedReason != "" {
			t.Fatalf("first load %s: got %+v (ok=%v)", launcher, r, ok)
		}
		if r.Channel != proto.NativeChannel(launcher) || r.ChannelKind != proto.ChannelNative {
			t.Fatalf("first load %s: channel=%q kind=%q", launcher, r.Channel, r.ChannelKind)
		}
	}
	if gw, ok := s1.models().LauncherHealth(ctx, "worker", "gw"); !ok || gw.State != models.HealthBlocked || gw.Kind != models.ErrKindAuth || gw.Fails != 3 {
		t.Fatalf("first load managed gw must stay blocked(auth): %+v (ok=%v)", gw, ok)
	}

	// Second reload from persisted store must be completely idempotent.
	s2 := newServiceOn(t, f, st)
	for _, launcher := range []string{"claude", "codex"} {
		r, ok := s2.models().LauncherHealth(ctx, "worker", launcher)
		if !ok || r.State != models.HealthNotLoggedIn || r.Kind != models.ErrKindNotLoggedIn || r.Fails != 0 {
			t.Fatalf("second load %s: got %+v (ok=%v)", launcher, r, ok)
		}
	}
}

func TestMultiProtocolChannelEndpointsAndInstalledRuntimeFiltering(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.mu.Lock()
	f.sessions["worker"] = nil
	f.devices = []Device{
		{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.50"},
	}
	// worker has claude and codex installed, NOT agy.
	f.zshrc = map[string][]proto.Launcher{
		"worker": {
			{Name: "claude", Source: "builtin", Agent: "claude"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
		},
	}
	f.checks = map[string]proto.LauncherCheck{
		"worker/claude":      {Agent: "claude", NotLoggedIn: true, Error: "not logged in"},
		"worker/codex":       {Agent: "codex", NotLoggedIn: true, Error: "not logged in"},
		"worker/relay":       {OK: true, Agent: "claude", Model: "claude-opus-5-5", Millis: 120},
		"worker/relay-codex": {OK: false, Agent: "codex", Error: `API Error: 401 {"error":"invalid API key"}`},
	}
	f.mu.Unlock()

	if err := s.models().SaveChannel(ctx, proto.ChannelConfig{
		Name:    "relay",
		BaseURL: "https://gw.example",
		APIKey:  "test-key",
		Share:   "all",
		Endpoints: []proto.ChannelEndpoint{
			{Protocol: proto.ProtocolAnthropicMessages},
			{Protocol: proto.ProtocolOpenAIResponses, BaseURL: "https://gw.example/v1"},
			{Protocol: proto.ProtocolGeminiNative},
		},
		Aliases: []proto.LauncherAlias{},
	}, nil); err != nil {
		t.Fatal(err)
	}
	// Configure explicit alias names for the three runtimes.
	catalog, _ := s.models().ReadChannelCatalog(ctx)
	catalog[0].AliasNames = []models.ChannelAliasName{
		{Runtime: "claude", Name: "relay"},
		{Runtime: "codex", Name: "relay-codex"},
		{Runtime: "agy", Name: "agy-relay"},
	}
	if err := s.models().PutSetting(ctx, models.ExecChannelsKey, catalog); err != nil {
		t.Fatal(err)
	}
	s.models().ExecChannelState().Set(catalog)

	// Trigger POST /api/v1/execution/health/check for channel=relay on worker.
	raw := postJSON(t, s, "/api/v1/execution/health/check?machine=worker&channel=relay")
	var resp struct {
		Records []models.LauncherHealth `json:"records"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode response: %v (%s)", err, raw)
	}
	if len(resp.Records) != 1 || resp.Records[0].Channel != "relay" {
		t.Fatalf("want 1 deduplicated channel record for relay, got %+v", resp.Records)
	}
	// agy is NOT installed on worker, so agy-relay must NOT have been probed!
	if slices.Contains(f.checked, "worker/agy-relay") {
		t.Fatalf("probed uninstalled runtime protocol agy-relay: %v", f.checked)
	}
	if !slices.Contains(f.checked, "worker/relay") || !slices.Contains(f.checked, "worker/relay-codex") {
		t.Fatalf("missing expected protocol probes: %v", f.checked)
	}
	rec := resp.Records[0]
	if rec.State != models.HealthFailing || rec.Kind != models.ErrKindAuth {
		t.Fatalf("aggregate channel state = %q (%q), want failing(auth): %+v", rec.State, rec.Kind, rec)
	}
	if len(rec.Endpoints) != 2 {
		t.Fatalf("want 2 protocol endpoints, got %+v", rec.Endpoints)
	}
	// Protocol endpoints do not overwrite each other: anthropic_messages stays ok while openai_responses is failing(auth).
	claudeView, ok := s.models().LauncherHealth(ctx, "worker", "relay")
	if !ok || claudeView.State != models.HealthOK || claudeView.Model != "claude-opus-5-5" {
		t.Fatalf("anthropic_messages endpoint projection = %+v (ok=%v), want ok", claudeView, ok)
	}
	codexView, ok := s.models().LauncherHealth(ctx, "worker", "relay-codex")
	if !ok || codexView.State != models.HealthFailing || codexView.Kind != models.ErrKindAuth {
		t.Fatalf("openai_responses endpoint projection = %+v (ok=%v), want failing(auth)", codexView, ok)
	}
	if _, exists := s.models().LauncherHealth(ctx, "worker", "agy-relay"); exists {
		t.Fatal("unprobed gemini_native endpoint should not exist")
	}
}

func TestNotLoggedInKeepsRuntimesAndAllowsManagedChannelInJudgeMachine(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.mu.Lock()
	f.sessions["worker"] = nil
	f.devices = []Device{
		{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.50"},
	}
	f.zshrc = map[string][]proto.Launcher{
		"worker": {
			{Name: "claude", Source: "builtin", Agent: "claude"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
		},
	}
	f.mu.Unlock()
	// Save seen launchers snapshot so execDeclOf sees worker as Known with claude and codex installed.
	if err := s.models().PutSetting(ctx, models.LaunchersZshrcKey, map[string][]proto.Launcher{
		"worker": {
			{Name: "claude", Source: "builtin", Agent: "claude"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.models().SaveChannel(ctx, proto.ChannelConfig{
		Name:    "relay",
		BaseURL: "https://gw.example",
		APIKey:  "test-key",
		Share:   "all",
		Endpoints: []proto.ChannelEndpoint{
			{Protocol: proto.ProtocolAnthropicMessages},
			{Protocol: proto.ProtocolOpenAIResponses, BaseURL: "https://gw.example/v1"},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Mark native:claude and native:codex as not_logged_in on worker.
	s.models().RecordHealth(ctx, "worker", "claude", models.HealthResult{Agent: "claude", NotLoggedIn: true, Err: "not logged in", Source: models.HealthSourceCheck})
	s.models().RecordHealth(ctx, "worker", "codex", models.HealthResult{Agent: "codex", NotLoggedIn: true, Err: "not logged in", Source: models.HealthSourceCheck})

	d := s.models().ExecDecl(ctx)
	mr := d.Machines["worker"]
	// mr.Runtimes MUST NOT hide claude or codex!
	if !slices.Contains(mr.Runtimes, "claude") || !slices.Contains(mr.Runtimes, "codex") {
		t.Fatalf("mr.Runtimes hid installed runtimes: %+v", mr.Runtimes)
	}

	// Native channels are blocked with ReasonChannelNotLoggedIn.
	vNativeClaude := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"}, "worker")
	if !vNativeClaude.Blocked() {
		t.Fatalf("native:claude should be blocked when not_logged_in: %+v", vNativeClaude)
	}
	if !slices.ContainsFunc(vNativeClaude.Reasons, func(r models.ExecReason) bool { return r.Code == proto.ReasonChannelNotLoggedIn }) {
		t.Fatalf("native:claude missing ReasonChannelNotLoggedIn: %+v", vNativeClaude.Reasons)
	}
	// Verify i18n wording for ReasonChannelNotLoggedIn in all 3 locales.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		wire := vNativeClaude.ProtoVerdict(lang)
		if len(wire.Reasons) == 0 || strings.Contains(wire.Reasons[0].Text, "reason_channel_not_logged_in") {
			t.Fatalf("missing i18n text for %s: %+v", lang, wire.Reasons)
		}
	}

	// Managed channel on the SAME machine is 100% allowed for both claude and codex!
	for _, rt := range []string{"claude", "codex"} {
		vManaged := d.Judge(proto.ExecutionSpec{Runtime: rt, Channel: "relay"}, "worker")
		if vManaged.Blocked() {
			t.Fatalf("%s + relay on worker was wrongly blocked: %+v", rt, vManaged.Reasons)
		}
	}

	// Resolve with empty channel automatically picks managed relay instead of blocked native:claude.
	vAuto := d.Resolve(proto.ExecutionSpec{Runtime: "claude"}, "worker")
	if vAuto.Blocked() || vAuto.Spec.Channel != "relay" {
		t.Fatalf("resolve(claude, worker) = %+v, want allowed on relay", vAuto)
	}

	// Validate HTTP endpoint returns ReasonChannelNotLoggedIn cleanly.
	req := httptest.NewRequest("POST", "/api/v1/execution/validate", strings.NewReader(`{"machine":"worker","spec":{"runtime":"claude","channel":"native:claude"}}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), string(proto.ReasonChannelNotLoggedIn)) {
		t.Fatalf("POST /execution/validate: %d %s", w.Code, w.Body.String())
	}
}

// #24277: a default launcher a sign-in check found signed out leaves New Agent's launchers for unavailable, a signed-in
// one of its kind is the default and any start that names none runs it, saying so; words alone hide nothing, a start
// that names it is refused, and with launcher health off the rounds still check it, so signing in brings it back.
func TestSignedOutDefaultLeavesThePickersUntilSignIn(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx, path := context.Background(), "/api/v1/machines/worker/launchers"
	f.mu.Lock()
	f.sessions["worker"], f.hello.Agents.LauncherHealth.Enabled = nil, nil
	f.devices = []Device{{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.50"}}
	f.zshrc = map[string][]proto.Launcher{"worker": {{Name: "claude", Source: "builtin"}, {Name: "aster", Source: "path"}}}
	f.checks = map[string]proto.LauncherCheck{"worker/claude": {Agent: "claude", NotLoggedIn: true, Error: "not logged in"}}
	f.mu.Unlock()
	pointDefaultAt(t, s, f, "claude")
	shows := func(want string) {
		var body struct{ Default map[string]string }
		if err := json.Unmarshal(getJSON(t, s, path), &body); err != nil || body.Default["provider"] != want ||
			slices.Contains(launcherNamesAt(t, s, path), "claude") != (want == "claude") || (unavailableAt(t, s, path, "en")["claude"].Code == "") == (want == "aster") {
			t.Fatalf("want default %s: %v %v %v", want, body.Default, launcherNamesAt(t, s, path), err)
		}
	}
	s.models().RecordHealth(ctx, "worker", "claude", models.HealthResult{Agent: "claude", Err: "Not logged in · Please run /login", Source: models.HealthSourceStart})
	shows("claude") // the words alone
	editHealth(s, "worker", "claude", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-models.HealthNotLoggedInRecheck) })
	s.models().HealthRound(ctx, true)
	probes := checkedCount(f, "worker/claude")
	shows("aster")
	nctx, note := models.WithLauncherNote(ctx)
	if params, err := s.AgentStartParams(nctx, AgentStartParams{MachineID: "worker", Params: map[string]any{"cwd": "/home/me", "launcher": ""}}); err != nil || params["launcher"] != "aster" || !strings.Contains(*note, "aster") {
		t.Fatalf("New Agent kept the default: %v %q %v", params, *note, err)
	}
	if res, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"worker","cwd":"/home/me","prompt":"hi"}`)); err != nil || startsOf(f)[0]["launcher"] != "aster" || !strings.Contains(res, "aster") {
		t.Fatalf("an agent's start ran %v, said %q (%v)", startsOf(f), res, err)
	}
	if _, err := s.runTool(ctx, "server", "conv9", "agent_start", json.RawMessage(`{"machine":"worker","cwd":"/home/me","prompt":"hi","launcher":"claude"}`)); err == nil {
		t.Fatalf("an agent's start named the signed-out launcher and ran: %v", startsOf(f))
	}
	if s.models().HealthRound(ctx, true); checkedCount(f, "worker/claude") != probes {
		t.Fatal("checked again within healthNotLoggedInRecheck")
	}
	f.mu.Lock()
	f.checks["worker/claude"] = proto.LauncherCheck{OK: true, Agent: "claude", Model: "claude-opus-5-5"} // signed in
	f.mu.Unlock()
	editHealth(s, "worker", "claude", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-models.HealthNotLoggedInRecheck) })
	s.models().HealthRound(ctx, true)
	shows("claude")
}

func TestMachinesListExcludesNotLoggedInFromFailingLaunchers(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.mu.Lock()
	f.devices = []Device{
		{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true},
	}
	f.mu.Unlock()
	s.devs = newFleetDevs()

	s.models().RecordHealth(ctx, "worker", "claude", models.HealthResult{Agent: "claude", NotLoggedIn: true, Err: "not logged in", Source: models.HealthSourceCheck})
	snaps, _, _, err := s.collectMachineSnapshots(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 1 {
		t.Fatalf("snaps = %d", len(snaps))
	}
	if len(snaps[0].summary.FailingLaunchers) != 0 {
		t.Fatalf("FailingLaunchers included not_logged_in: %+v", snaps[0].summary.FailingLaunchers)
	}
	failed, _ := snaps[0].facts.FailingLaunchers.Value.([]models.LauncherHealth)
	if len(failed) != 0 {
		t.Fatalf("facts.FailingLaunchers included not_logged_in: %+v", failed)
	}
}

// A Claude start whose pre-start auth probe authoritatively reported signed-out (node/claude_start_signin.go)
// is the launcher's sign-in, recorded as auth from its code, whatever language the node's words are in, never
// set aside as a stalled start; another launcher may still work, and a task keeps the code for the hub to word.
func TestClaudeSignInStartCountsAsAuth(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		release := make(chan struct{})
		f.onCheck = func(*fakeHub) { <-release } // the start's record, before the check it calls for replaces it
		err := fmt.Errorf("session.start: %w", &rpc.Error{Code: proto.CodeClaudeNotLoggedIn,
			Message: "这台电脑上的 Claude Code 启动入口「claude」还没有登录，Agent 没有启动。请在这台电脑的终端里使用该启动入口运行 `claude auth login` 登录，再重新启动 Agent。"}) // i18n-ignore: a node's words in its default language
		if models.StartStalled(err) || models.StartRefused(err) || !launcherSpecificFailure(err) {
			t.Fatalf("stalled %v, refused %v, launcher's %v", models.StartStalled(err), models.StartRefused(err), launcherSpecificFailure(err))
		}
		if code, _ := models.CodedStartRefusal(err); code != proto.CodeClaudeNotLoggedIn {
			t.Fatalf("task code %q", code)
		}
		s.models().RecordStartFailure(ctx, "l4", "work", err)
		synctest.Wait()
		if r := healthState(s, "l4", "work"); r.Kind != models.ErrKindAuth || r.Source != models.HealthSourceStart || r.State == models.HealthOK {
			t.Fatalf("recorded %+v", r)
		}
		close(release)
		synctest.Wait()
	})
}

// A Codex start that met its sign-in screen (node/codex_start.go) is the launcher's sign-in: recorded as auth from its
// code, whatever language the node's words are in, never set aside as a stalled start; another launcher may still work,
// and a task keeps the code for the hub to word.
func TestCodexSignInStartCountsAsAuth(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		release := make(chan struct{})
		f.onCheck = func(*fakeHub) { <-release } // the start's record, before the check it calls for replaces it
		err := fmt.Errorf("session.start: %w", &rpc.Error{Code: proto.CodeCodexNotLoggedIn,
			Message: "电脑上的 Codex 还没登录：它打开后停在登录界面，Agent 没有启动。\n› 1. Sign in with ChatGPT"}) // i18n-ignore: a node's words in its default language
		if models.StartStalled(err) || models.StartRefused(err) || !launcherSpecificFailure(err) {
			t.Fatalf("stalled %v, refused %v, launcher's %v", models.StartStalled(err), models.StartRefused(err), launcherSpecificFailure(err))
		}
		if code, _ := models.CodedStartRefusal(err); code != proto.CodeCodexNotLoggedIn {
			t.Fatalf("task code %q", code)
		}
		s.models().RecordStartFailure(ctx, "l4", "work", err)
		synctest.Wait()
		if r := healthState(s, "l4", "work"); r.Kind != models.ErrKindAuth || r.Source != models.HealthSourceStart || r.State == models.HealthOK {
			t.Fatalf("recorded %+v", r)
		}
		close(release)
		synctest.Wait()
	})
}

// An agy start whose bounded registration wait expired after the tab was opened and the command typed (#24107) is a
// failure of that launcher/runtime on the computer (the embedded Antigravity runtime package may be missing), not a
// pre-run request refusal: the code names a timeout for launcher health, the start is recorded against the launcher
// health, and another launcher on the same computer stays a retry suggestion. The task keeps the agy_start_timeout
// code for the hub to word in the user's language.
func TestAgyStartTimeoutCountsAsLauncherTimeout(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		release := make(chan struct{})
		f.onCheck = func(*fakeHub) { <-release } // the start's record, before the check it calls for replaces it
		err := fmt.Errorf("session.start: %w", &rpc.Error{Code: proto.CodeAgyStartTimeout,
			Message: "Antigravity opened a terminal tab on this computer and the start command was typed, but its agent did not register in time, so the start failed. Check the Antigravity runtime in that terminal, then try again.\nthis personad carries no Antigravity runtime package (built without go generate ./internal/runtimepkg)"})
		if models.StartStalled(err) || models.StartRefused(err) {
			t.Fatalf("agy start timeout must be a launcher/runtime failure, not a stalled or pre-run refusal: stalled=%v refused=%v", models.StartStalled(err), models.StartRefused(err))
		}
		if kind := models.CodedLauncherErrorKind(err); kind != models.ErrKindTimeout {
			t.Fatalf("CodedLauncherErrorKind = %q, want %q", kind, models.ErrKindTimeout)
		}
		if !launcherSpecificFailure(err) {
			t.Fatal("agy start timeout must count as a launcher-specific failure so another launcher is suggested")
		}
		if code, _ := models.CodedStartRefusal(err); code != proto.CodeAgyStartTimeout {
			t.Fatalf("task code %q, want %q", code, proto.CodeAgyStartTimeout)
		}
		s.models().RecordStartFailure(ctx, "l4", "work", err)
		synctest.Wait()
		if r := healthState(s, "l4", "work"); r.Kind != models.ErrKindTimeout {
			t.Fatalf("recorded kind = %q, want %q (full %+v)", r.Kind, models.ErrKindTimeout, r)
		}
		if r := healthState(s, "l4", "work"); r.Source != models.HealthSourceStart || r.State == models.HealthOK {
			t.Fatalf("recorded source/state = %v/%v", r.Source, r.State)
		}
		close(release)
		synctest.Wait()
	})
}
