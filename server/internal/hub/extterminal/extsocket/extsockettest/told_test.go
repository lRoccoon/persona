// The to-dos an extension reads on sessions, cards and chats, with a whole hub: its own database, a manager on the bus, an
// extension's token and the owner's over HTTP, and the extension's socket.
package extsockettest_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/updateprogram/upgradetest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	toldA, toldB  = "todo_00000000000000aa", "todo_00000000000000bb"
	ownerToken    = "told-test-owner"
	extToken      = "pext_told-test"
	secondManager = "m-0b0b0b"
)

// busToken is manager id's credential on the bus.
func busToken(id string) string { return "jb_told_test_token_of_" + id }

// toldFixture is a hub, the manager that lists sessions b1 (on the open to-do toldA) and b2 (toldB, completed) of computer mb, and
// an extension of it. frames are what the extension's socket was sent.
type toldFixture struct {
	url  string
	peer *rpc.Peer
	drop func() // ends the manager's connection

	mu     sync.Mutex
	frames []string
}

func newToldFixture(t *testing.T) *toldFixture {
	t.Helper()
	base := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	dsn, _ := upgradetest.Database(t, base, db.HubSet)
	store, err := db.Open(t.Context(), dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{assistantwire.AssistantID, secondManager} {
		sum := sha256.Sum256([]byte(busToken(id)))
		if err := store.SaveBusIdentity(t.Context(), db.BusIdentity{ID: id, Role: bus.RoleManager, Name: id}, hex.EncodeToString(sum[:])); err != nil {
			t.Fatal(err)
		}
	}
	store.Close()
	f := &toldFixture{url: "http://" + startHub(t, dsn)}
	f.connect(t, assistantwire.AssistantID, nil)
	f.report(t)
	conn, _, err := websocket.Dial(t.Context(), strings.Replace(f.url, "http", "ws", 1)+"/api/v1/ws", &websocket.DialOptions{HTTPHeader: headers(extToken)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = conn.CloseNow() })
	conn.SetReadLimit(4 << 20)
	go func() {
		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				return
			}
			f.mu.Lock()
			f.frames = append(f.frames, string(raw))
			f.mu.Unlock()
		}
	}()
	return f
}

// startHub runs a hub on database dsn with computer mb until the test ends, and gives its address.
func startHub(t *testing.T, dsn string) string {
	t.Helper()
	home, addr := t.TempDir(), upgradetest.Address(t)
	raw, err := json.Marshal(map[string]any{"listen": addr, "database_url": dsn, "token": ownerToken, "assistant": map[string]any{"external": true},
		"machines": []map[string]any{{"id": "mb", "name": "mb", "kind": "local"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_DATABASE_URL", "")
	t.Setenv("PERSONA_LISTEN", "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- hub.Run(ctx, update.Build{Version: "v0.0.0-test"}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("the hub did not stop")
		}
	})
	eventually(t, "the hub answers", func() bool {
		select {
		case err := <-done:
			done <- err
			t.Fatalf("the hub stopped: %v", err)
		default:
		}
		resp, err := http.Get("http://" + addr + "/api/v1/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	return addr
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.After(20 * time.Second); !ok(); {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("not in time: %s", what)
		}
	}
}

func headers(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client": {"cli/dev"}, "X-Persona-Client-Protocol": {strconv.Itoa(max(2, proto.MinClientProtocol))},
		"X-Persona-Min-Hub-Protocol": {"1"}, "X-Persona-App-Build": {strconv.Itoa(max(1, proto.MinAppBuild))}, "Content-Type": {"application/json"}}
}

// connect connects manager id, with hello beside its id in its handshake, as the one that lists and tells from now on.
func (f *toldFixture) connect(t *testing.T, id string, hello map[string]any) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ws, err := bus.Dial(ctx, f.url, busToken(id), nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	drop := func() { cancel(); _ = ws.CloseNow() }
	t.Cleanup(drop)
	conn := bus.NewConn(ctx, ws)
	peer := rpc.New("manager", conn)
	peer.OnEvent = func(string, json.RawMessage) {}
	peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		return answer(method, params)
	}
	go func() { _ = peer.Serve(ctx, conn) }()
	f.peer, f.drop = peer, drop
	f.hello(t, id, hello)
}

func (f *toldFixture) hello(t *testing.T, id string, more map[string]any) {
	t.Helper()
	params := map[string]any{"id": id}
	for k, v := range more {
		params[k] = v
	}
	f.call(t, assistantwire.MethodHello, params)
}

func (f *toldFixture) call(t *testing.T, method string, params any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := f.peer.Call(ctx, method, params, nil); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
}

// tell is an event of the manager's.
func (f *toldFixture) tell(t *testing.T, event string, params any) {
	t.Helper()
	if err := f.peer.Notify(event, params); err != nil {
		t.Fatal(err)
	}
}

// report has the manager say that computer mb is on.
func (f *toldFixture) report(t *testing.T) {
	t.Helper()
	f.tell(t, devicewire.EventState, devicewire.States{Machines: []devicewire.State{{Connected: true, ConnectedAt: time.Now().UTC(), Machine: proto.Machine{ID: "mb", Name: "mb", Online: true}}}})
}

// answer is what a manager answers the hub: who a token is of, and for computer mb a chat with a task's notice.
func answer(method string, params json.RawMessage) (any, error) {
	switch {
	case method == extwire.MethodAuthorize:
		return extwire.Authorized{OK: true, Extension: "bx", Name: "BX", Scopes: []string{extwire.ScopeAgentsRead, extwire.ScopeAgentsControl}}, nil
	case strings.Contains(string(params), `"session.info"`):
		var call struct {
			Params struct {
				SessionID string `json:"session_id"`
			} `json:"params"`
		}
		if err := json.Unmarshal(params, &call); err != nil {
			return nil, err
		}
		if call.Params.SessionID == "b3" {
			return nil, errors.New("the computer is off")
		}
		return map[string]any{"session_id": call.Params.SessionID, "task_id": toldA, "cwd": "/work/project"}, nil
	case strings.Contains(string(params), `"session.start"`):
		started := proto.Session{SessionID: "b9", Cwd: "/work/project", Agent: "claude"}
		started.SetCreationID(toldA)
		return map[string]any{"session": started}, nil
	case strings.Contains(string(params), `"session.items"`):
		return map[string]any{"items": []proto.Item{{ID: "i1", Role: "user", Kind: proto.KindText,
			Text: prompts.RenderTaskNotice(prompts.TaskNotice{Title: "OPEN-TITLE", Machine: "mb", State: "done", Text: "Ready"})}}}, nil
	}
	return map[string]any{}, nil
}

func do(t *testing.T, token, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = headers(token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(raw)
}

// get is what the token reads at path.
func (f *toldFixture) get(t *testing.T, token, path string) string {
	t.Helper()
	code, body := do(t, token, http.MethodGet, f.url+path, "")
	if code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, code, body)
	}
	return body
}

// read is what the extension reads at path.
func (f *toldFixture) read(t *testing.T, path string) string {
	t.Helper()
	return f.get(t, extToken, path)
}

func rows() []proto.Session {
	open := proto.Session{MachineID: "mb", SessionID: "b1", Title: "B-SESSION", Cwd: "/work/project", Todo: &proto.TodoRef{ID: toldA, Title: "OPEN-TITLE"}}
	done := proto.Session{MachineID: "mb", SessionID: "b2", Title: "B-SESSION-2", Cwd: "/work/project"}
	done.SetCompletedTodo(&proto.TodoRef{ID: toldB, Title: "DONE-TITLE"})
	open.SetCreationID(toldA) // each was started for it
	done.SetCreationID(toldB)
	return []proto.Session{open, done}
}

// list has the manager tell the hub its whole list, with the to-dos extensions may be told of.
func (f *toldFixture) list(t *testing.T, told ...wireids.TodoID) {
	t.Helper()
	f.tell(t, assistantwire.EventFleetSessions, assistantwire.FleetSessions{MachineID: "mb", Sessions: rows(), TodosTold: told})
}

// retell has it tell them alone, on the list's base-th patch.
func (f *toldFixture) retell(t *testing.T, base int, told ...wireids.TodoID) {
	t.Helper()
	if told == nil {
		told = []wireids.TodoID{}
	}
	f.tell(t, assistantwire.EventFleetSessionsPatch, assistantwire.FleetSessionsPatch{MachineID: "mb", Base: &base,
		Rows: map[wireids.SessionID]assistantwire.FleetSessionRow{}, TodosTold: &told})
}

// named are the to-dos a text names, by id or title.
func named(text string) string {
	var out []string
	for _, w := range []string{toldA, "OPEN-TITLE", toldB, "DONE-TITLE"} {
		if strings.Contains(text, w) {
			out = append(out, w)
		}
	}
	return strings.Join(out, " ")
}

const everyToldName = toldA + " OPEN-TITLE " + toldB + " DONE-TITLE"

// last is the last frame of type typ with text in it that the extension's socket was sent.
func (f *toldFixture) last(typ, text string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, raw := range slices.Backward(f.frames) {
		if strings.Contains(raw, `"type":"`+typ+`"`) && strings.Contains(raw, text) {
			return raw
		}
	}
	return ""
}

func (f *toldFixture) lastSessions() string { return f.last("sessions", "") }

// names are the to-dos the extension reads by name in the list.
func (f *toldFixture) names(t *testing.T) string { t.Helper(); return named(f.read(t, toldLists[0])) }

var toldLists = []string{"/api/v1/sessions?machine_id=mb", "/api/v1/sessions?limit=50", "/api/v1/sessions?limit=50&summary=1"}

// An extension reads the to-do of a session when the manager says it may, in the lists and over its socket, and a change of that
// alone reaches it, both ways, with no row changed.
func TestAnExtensionReadsTheTodosOfSessionsItMayBeToldOf(t *testing.T) {
	f := newToldFixture(t)
	reads := func(when, want string) {
		t.Helper()
		eventually(t, when+": the socket", func() bool { raw := f.lastSessions(); return raw != "" && named(raw) == want })
		for _, path := range toldLists {
			if body := f.read(t, path); named(body) != want || !strings.Contains(body, "B-SESSION-2") {
				t.Errorf("%s: GET %s names %q, want %q: %s", when, path, named(body), want, body)
			}
		}
	}
	f.list(t)
	reads("a manager that says none", "")
	since := struct{ Revision string }{}
	_ = json.Unmarshal([]byte(f.read(t, "/api/v1/sessions?limit=50")), &since)
	f.retell(t, 0, toldA, toldB)
	reads("both may be told of", everyToldName)
	// What changed since the read before are the two rows, now with their to-dos.
	if body := f.read(t, "/api/v1/sessions?limit=50&since="+since.Revision); named(body) != everyToldName {
		t.Errorf("since %q: %s", since.Revision, body)
	}
	f.retell(t, 1, toldB)
	reads("one is taken back", toldB+" DONE-TITLE")
	f.retell(t, 2)
	reads("all are taken back", "")
	f.list(t, toldA)
	reads("a new list with one", toldA+" OPEN-TITLE")
}

// To one it may not be told of the lists answer as if the session were on none: a filter, a count, a search.
func TestAnExtensionFindsNoSessionByATodoItMayNotBeToldOf(t *testing.T) {
	f := newToldFixture(t)
	f.list(t)
	eventually(t, "the list", func() bool { return strings.Contains(f.lastSessions(), "B-SESSION-2") })
	total := func(path string) (n int, body string) {
		body = f.read(t, path)
		var page struct {
			Total    int
			Sessions []json.RawMessage
			Counts   struct{ Todo map[string]int }
			Todo     map[string]int
		}
		_ = json.Unmarshal([]byte(body), &page)
		return max(page.Total, len(page.Sessions)) + len(page.Counts.Todo) + len(page.Todo), body
	}
	const by, absent = "/api/v1/sessions?limit=50&todo=" + toldA, "/api/v1/sessions?limit=50&todo=todo_0000000000000fff"
	const words = "/api/v1/sessions?limit=50&search=OPEN-TITLE"
	none, _ := total(absent)
	for _, path := range []string{by, words} {
		if n, body := total(path); n != none || named(body) != "" {
			t.Errorf("GET %s finds it: %s", path, body)
		}
	}
	if n, body := total("/api/v1/sessions?limit=50&todo=none"); n != 2 {
		t.Errorf("both sessions are on no to-do it may be told of: %s", body)
	}
	if _, body := total("/api/v1/sessions?counts=1"); named(body) != "" {
		t.Errorf("the counts name it: %s", body)
	}
	f.retell(t, 0, toldA)
	eventually(t, "told of it", func() bool { return named(f.lastSessions()) == toldA+" OPEN-TITLE" })
	for _, path := range []string{by, words} {
		if n, body := total(path); n == none {
			t.Errorf("GET %s does not find it: %s", path, body)
		}
	}
	if _, body := total("/api/v1/sessions?counts=1"); !strings.Contains(body, toldA) {
		t.Errorf("the counts leave it out: %s", body)
	}
}

// What a manager said is forgotten when it may be old: with a message of it that cannot be applied, which may have taken a to-do
// back; with a newer connection of it, another handshake or a handover, after which it says it anew with its lists; and when the
// computer is given to another manager.
func TestWhatExtensionsMayBeToldOfIsForgottenWhenItMayBeOld(t *testing.T) {
	t.Setenv(assistantwire.EnvHotHandover, "on")
	const manager = assistantwire.AssistantID
	f := newToldFixture(t)
	f.hello(t, manager, map[string]any{"writer_epoch": 10})
	list := func(when string) {
		t.Helper()
		f.list(t, toldA)
		eventually(t, when, func() bool { return f.names(t) == toldA+" OPEN-TITLE" })
	}
	forgotten := func(when string) {
		t.Helper()
		if got := f.names(t); got != "" {
			t.Errorf("%s: it still reads %q", when, got)
		}
	}
	list("the first list")
	f.retell(t, 7, toldA)
	eventually(t, "forgotten with a patch of another list", func() bool { return f.names(t) == "" && named(f.lastSessions()) == "" })
	list("a new list")
	f.hello(t, manager, map[string]any{"writer_epoch": 10})
	forgotten("another handshake")
	list("its list after that")
	f.drop()
	f.connect(t, manager, map[string]any{"writer_epoch": 10})
	forgotten("a newer connection")
	f.report(t)
	list("its list after that")

	handover := func(phase assistantwire.HandoverPhase, epoch, next int64) {
		t.Helper()
		f.call(t, assistantwire.MethodManagerHandover, assistantwire.ManagerHandover{Phase: phase, Epoch: epoch, ExpectedNextEpoch: next, Generation: 1, HoldMS: 15000})
	}
	handover(assistantwire.HandoverPhaseBegin, 10, 11)
	f.connect(t, manager, map[string]any{"writer_epoch": 11, "probation": true, "handover": 1})
	handover(assistantwire.HandoverPhaseConfirmed, 11, 0)
	eventually(t, "forgotten with a handover", func() bool { return f.names(t) == "" })
	f.report(t)
	list("the list of the one that took over")

	// Another manager's computer, and back.
	first := f.peer
	f.connect(t, secondManager, nil)
	for _, to := range []string{secondManager, manager} {
		if code, body := do(t, ownerToken, http.MethodPost, f.url+"/api/v1/managers/"+to+"/machines", `{"machine_id":"mb"}`); code != http.StatusOK {
			t.Fatalf("the computer given to %s: %d %s", to, code, body)
		}
	}
	f.drop()
	f.peer = first
	f.report(t)
	eventually(t, "the list it had", func() bool { return strings.Contains(f.get(t, ownerToken, toldLists[0]), "OPEN-TITLE") })
	forgotten("its manager is another one, and again this one")
}

// A card names its to-do, and in its titles the to-dos they are of, under the same rule: also a card that came before the manager
// said so, and one whose to-do was deleted since. A title that is the session's own stays.
func TestAnExtensionReadsTheTodosOfCardsItMayBeToldOf(t *testing.T) {
	f := newToldFixture(t)
	const own, title, lent = "todo_00000000000000cc", "THE-TITLE-IT-HAD", "THE-NAME-IT-WAS-LENT"
	card := func(id, sessionTitle string, titles proto.CardTitles) {
		t.Helper()
		f.tell(t, assistantwire.EventFleetInteraction, assistantwire.FleetInteraction{Titles: titles, Interaction: proto.Interaction{ID: id, MachineID: "mb",
			SessionID: "b1", Cwd: "/work/project", Kind: proto.IxQuestion, Summary: "a question", TaskTitle: title, SessionTitle: sessionTitle, TodoID: own,
			ToolInput: json.RawMessage(`{"todo_id":"` + own + `","command":"make"}`)}})
	}
	reads := func(when, id string, want ...string) {
		t.Helper()
		is := func(raw string) bool {
			return strings.Contains(raw, "a question") && strings.Contains(raw, `"command":"make"`) && !slices.ContainsFunc([]string{own, title, lent, "B-SESSION", "project"}, func(word string) bool {
				return strings.Contains(strings.ReplaceAll(raw, "/work/project", ""), word) != slices.Contains(want, word)
			})
		}
		eventually(t, when, func() bool { return is(f.last("interaction", id)) })
		var pending struct{ Interactions []json.RawMessage }
		_ = json.Unmarshal([]byte(f.read(t, "/api/v1/interactions")), &pending)
		for _, raw := range pending.Interactions {
			if strings.Contains(string(raw), id) && !is(string(raw)) {
				t.Errorf("%s: GET has %s", when, raw)
			}
		}
	}
	f.list(t, toldB)
	card("ix_1", lent, proto.CardTitles{SessionTodo: toldA, TaskTodo: toldA})
	reads("about to-dos it may not be told of", "ix_1")
	f.retell(t, 0, toldA, own)
	reads("it may now: the card again", "ix_1", own, title, lent)
	card("ix_2", lent, proto.CardTitles{})
	reads("nobody knows whose its titles are", "ix_2", own)
	card("ix_3", lent, proto.CardTitles{SessionTodo: "todo_deleted", TaskTodo: toldA})
	reads("the to-do its session's title was of is deleted", "ix_3", own, title)
	card("ix_4", "B-SESSION", proto.CardTitles{TaskTodo: toldB})
	reads("nobody knows, but the list has it for the session's", "ix_4", own, "B-SESSION")
	card("ix_5", "project", proto.CardTitles{Own: true, TaskTodo: toldB})
	reads("the session's own", "ix_5", own, "project")
	f.retell(t, 1, toldA)
	reads("its own to-do is taken back", "ix_1", title, lent)
	f.mu.Lock()
	count := len(f.frames)
	f.mu.Unlock()
	f.retell(t, 2, toldA, "todo_00000000000000dd") // of no row and no card
	card("ix_6", "project", proto.CardTitles{Own: true, TaskTodo: toldA})
	reads("the next card", "ix_6", title, "project")
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, raw := range f.frames[count:] {
		if strings.Contains(raw, `"type":"sessions"`) || strings.Contains(raw, `"type":"interaction"`) && !strings.Contains(raw, "ix_6") {
			t.Errorf("sent again although it reads as before: %s", raw)
		}
	}
}

// Which to-dos may be named says nothing of the rows. The hub knows more of those of a computer that went away than the list it was
// told, and the owner's apps read them as they did; a patch of the rows still follows.
func TestTheOwnersListStaysWhenOnlyTheNamesChange(t *testing.T) {
	f := newToldFixture(t)
	open := rows()[0]
	open.Status, open.State = proto.StatusWorking, proto.StateWorking
	f.tell(t, assistantwire.EventFleetSessions, assistantwire.FleetSessions{MachineID: "mb", Sessions: []proto.Session{open, rows()[1]}, TodosTold: []wireids.TodoID{toldA, toldB}})
	eventually(t, "the list", func() bool { return f.names(t) == everyToldName })
	owners := func() (all string) {
		t.Helper()
		for _, path := range toldLists {
			all += f.get(t, ownerToken, path) + "\n"
		}
		return regexp.MustCompile(`"revision":"[^"]*"`).ReplaceAllString(all, "")
	}
	f.tell(t, devicewire.EventState, devicewire.States{Machines: []devicewire.State{{Machine: proto.Machine{ID: "mb", Name: "mb"}}}})
	eventually(t, "the computer went away", func() bool { return !strings.Contains(owners(), `"status":"working"`) })
	away := owners()
	f.retell(t, 0, toldB)
	eventually(t, "one is taken back", func() bool { return f.names(t) == toldB+" DONE-TITLE" })
	if now := owners(); now != away {
		t.Errorf("the owner's apps read\n%s\nand before\n%s", now, away)
	}
	base := 1
	open.Title = "B-SESSION-AGAIN"
	row, err := json.Marshal(open)
	if err != nil {
		t.Fatal(err)
	}
	f.tell(t, assistantwire.EventFleetSessionsPatch, assistantwire.FleetSessionsPatch{MachineID: "mb", Base: &base,
		Rows: map[wireids.SessionID]assistantwire.FleetSessionRow{"b1": assistantwire.FleetSessionRow(row)}})
	eventually(t, "the next patch, of a row", func() bool {
		return strings.Contains(f.read(t, toldLists[0]), "B-SESSION-AGAIN") && f.names(t) == toldB+" DONE-TITLE"
	})
}

// A cursor holds the pages as they were when the first was read. It ends when a to-do is taken back; the owner's goes on.
func TestACursorDoesNotNameWhatWasTakenBack(t *testing.T) {
	f := newToldFixture(t)
	f.list(t, toldA, toldB)
	eventually(t, "the list", func() bool { return f.names(t) == everyToldName })
	next := func(token string) string {
		t.Helper()
		var page struct {
			Next string `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(f.get(t, token, "/api/v1/sessions?limit=1")), &page); err != nil || page.Next == "" {
			t.Fatalf("a page of one has no next one: %+v (%v)", page, err)
		}
		return f.url + "/api/v1/sessions?limit=1&cursor=" + url.QueryEscape(page.Next)
	}
	theirs, owners := next(extToken), next(ownerToken)
	if code, body := do(t, extToken, http.MethodGet, theirs, ""); code != http.StatusOK || named(body) == "" {
		t.Fatalf("the next page: %d %s", code, body)
	}
	f.retell(t, 0)
	eventually(t, "both are taken back", func() bool { return f.names(t) == "" })
	if code, body := do(t, extToken, http.MethodGet, theirs, ""); code == http.StatusOK || !strings.Contains(body, "cursor_expired") || named(body) != "" {
		t.Errorf("the next page of before: %d %s", code, body)
	}
	if code, body := do(t, ownerToken, http.MethodGet, owners, ""); code != http.StatusOK || named(body) == "" {
		t.Errorf("the owner's next page: %d %s", code, body)
	}

	// The same for one that only an archived row is on, which a search has.
	const old = "todo_00000000000000ee"
	row := proto.Session{MachineID: "mb", SessionID: "b3", Title: "B-SESSION-OLD", Cwd: "/work/project", Archived: true}
	row.SetCompletedTodo(&proto.TodoRef{ID: old, Title: "OLD-TITLE"})
	f.tell(t, assistantwire.EventFleetArchived, assistantwire.FleetArchived{MachineID: "mb", Sessions: []proto.Session{row}})
	f.list(t, toldA, toldB, old)
	eventually(t, "the list with all three", func() bool { return f.names(t) == everyToldName })
	page := f.url + "/api/v1/sessions?search=B-SESSION&summary=1&roots=1&limit=1&include_archived=1"
	at := page
	for range 5 { // to the page that has it
		code, body := do(t, extToken, http.MethodGet, at, "")
		var read struct {
			Next string `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(body), &read); err != nil || code != http.StatusOK {
			t.Fatalf("a page of the search: %d %s", code, body)
		}
		if strings.Contains(body, old) || read.Next == "" {
			break
		}
		at = page + "&cursor=" + url.QueryEscape(read.Next)
	}
	if _, body := do(t, extToken, http.MethodGet, at, ""); at == page || !strings.Contains(body, old) {
		t.Fatalf("no later page of the search has the archived row's to-do: %s", body)
	}
	f.retell(t, 0, toldA, toldB)
	eventually(t, "the search ends too", func() bool {
		code, body := do(t, extToken, http.MethodGet, at, "")
		return code != http.StatusOK && strings.Contains(body, "cursor_expired") && !strings.Contains(body, old)
	})
}

// All pending cards at once, as after a handshake, come before the lists: each is sent again once its to-do may be named.
func TestCardsBeforeTheFirstListAreNamedAfterIt(t *testing.T) {
	f := newToldFixture(t)
	f.tell(t, assistantwire.EventFleetInteractions, assistantwire.FleetInteractions{Titles: map[wireids.InteractionID]proto.CardTitles{"ix_1": {TaskTodo: toldA}},
		Interactions: []proto.Interaction{{ID: "ix_1", MachineID: "mb", SessionID: "b1", Cwd: "/work/project", Kind: proto.IxQuestion, TaskTitle: "OPEN-TITLE"}}})
	eventually(t, "the card", func() bool { return f.last("interaction", "ix_1") != "" })
	if raw := f.last("interaction", "ix_1"); strings.Contains(raw, "OPEN-TITLE") {
		t.Fatalf("named before the manager said so: %s", raw)
	}
	f.list(t, toldA)
	eventually(t, "the card again", func() bool { return strings.Contains(f.last("interaction", "ix_1"), "OPEN-TITLE") })
	f.retell(t, 7, toldA) // no patch of that list: what was said is forgotten, on the cards too
	eventually(t, "the card without it", func() bool { return !strings.Contains(f.last("interaction", "ix_1"), "OPEN-TITLE") })
}

// The archived rows and the notice of a task in a chat go by the same rule as the list, on every route that has them.
func TestAnExtensionReadsTheTodosOfArchivedRowsAndNotices(t *testing.T) {
	f := newToldFixture(t)
	row := proto.Session{MachineID: "mb", SessionID: "b3", Title: "B-ARCHIVED", Cwd: "/work/project", Archived: true}
	row.SetCompletedTodo(&proto.TodoRef{ID: toldA, Title: "OPEN-TITLE"})
	row.SetCreationID(toldA)
	row.SetArchiveSource(&proto.ArchiveSource{Kind: "assistant", Action: proto.ArchiveActionTaskRetired, TodoID: toldA})
	other := row
	other.SessionID, other.Title = "b4", "B-OTHER"
	f.tell(t, assistantwire.EventFleetArchived, assistantwire.FleetArchived{MachineID: "mb", Sessions: []proto.Session{row, other}})
	f.call(t, assistantwire.MethodSnapshot, assistantwire.Snapshot{Epoch: "told", Seq: 1, Todos: &assistantwire.TodoReport{Links: []assistantwire.TodoLink{{MachineID: "mb", SessionID: "b1", TodoID: toldA, Title: "OPEN-TITLE", Task: true}}}})
	for _, told := range [][]wireids.TodoID{nil, {toldA}} {
		f.list(t, told...)
		eventually(t, "the list", func() bool {
			body := f.read(t, toldLists[0])
			return strings.Contains(body, "B-SESSION-2") && strings.Contains(body, toldA) == (told != nil)
		})
		for path, what := range map[string]string{
			"/api/v1/sessions?summary=0&limit=50&machine_id=mb&session_id=b3&include_archived=1": "completed_todo",
			"/api/v1/sessions?search=B-ARCHIVED&summary=1&roots=1&limit=40&include_archived=1":   "completed_todo",
			"/api/v1/sessions/mb/b3/info":  "completed_todo", // its computer does not answer: the row as kept
			"/api/v1/sessions/mb/b1/items": "todo_id",
			"/api/v1/sessions/mb/b1/info":  "task_id",        // a computer says for which task it started it
			"/api/v1/sessions/mb/b4/info":  "archive_source", // and the hub adds what it has of an archived one
		} {
			// A notice's words are the chat's own: they have the title whoever reads them. Its id is what the hub adds.
			names := func(body string) bool {
				return strings.Contains(body, toldA) || what == "completed_todo" && strings.Contains(body, "OPEN-TITLE")
			}
			if body := f.read(t, path); names(body) != (told != nil) || strings.Contains(body, what) && told == nil && what == "completed_todo" {
				t.Errorf("told of %v: GET %s: %s", told, path, body)
			}
			if body := f.get(t, ownerToken, path); !names(body) || !strings.Contains(body, what) {
				t.Errorf("told of %v: the owner's GET %s: %s", told, path, body)
			}
		}
	}
}

// The session an extension starts is answered to it by the same rule.
func TestAnExtensionReadsTheTodosOfASessionItStarts(t *testing.T) {
	f := newToldFixture(t)
	started := proto.Session{MachineID: "mb", SessionID: "b9", Title: "B-STARTED", Cwd: "/work/project"} // which the hub waits for in the list
	for _, told := range [][]wireids.TodoID{nil, {toldA}} {
		f.tell(t, assistantwire.EventFleetSessions, assistantwire.FleetSessions{MachineID: "mb", Sessions: append(rows(), started), TodosTold: told})
		eventually(t, "the list", func() bool {
			body := f.read(t, toldLists[0])
			return strings.Contains(body, "B-STARTED") && strings.Contains(body, toldA) == (told != nil)
		})
		start := `{"machine_id":"mb","cwd":"/work/project","agent":"claude","prompt":"Hello"}`
		code, body := do(t, extToken, http.MethodPost, f.url+"/api/v1/sessions", start)
		if code != http.StatusOK || !strings.Contains(body, `"b9"`) || strings.Contains(body, toldA) != (told != nil) {
			t.Errorf("told of %v: %d %s", told, code, body)
		}
		if code, body := do(t, ownerToken, http.MethodPost, f.url+"/api/v1/sessions", start); code != http.StatusOK || !strings.Contains(body, toldA) {
			t.Errorf("told of %v: the owner reads %d %s", told, code, body)
		}
	}
}

// What an extension is not told of is left out of its answers alone: the rows and cards the hub keeps, which share what they
// point to with the ones the extension reads, are as before, and the owner reads every word again.
func TestTheOwnerReadsEveryWordAfterAnExtension(t *testing.T) {
	f := newToldFixture(t)
	f.list(t)
	f.tell(t, assistantwire.EventFleetInteraction, assistantwire.FleetInteraction{Titles: proto.CardTitles{TaskTodo: toldA}, Interaction: proto.Interaction{ID: "ix_1", MachineID: "mb",
		SessionID: "b1", Cwd: "/work/project", Kind: proto.IxQuestion, Summary: "a question", TaskTitle: "OPEN-TITLE", TodoID: toldB}})
	eventually(t, "the list and the card", func() bool {
		return strings.Contains(f.lastSessions(), "B-SESSION-2") && strings.Contains(f.read(t, "/api/v1/interactions"), "ix_1")
	})
	paths := append(slices.Clone(toldLists), "/api/v1/sessions", "/api/v1/sessions?limit=50&todo="+toldA, "/api/v1/sessions?limit=50&search=OPEN-TITLE",
		"/api/v1/sessions?counts=1", "/api/v1/sessions?limit=50&catalog=1", "/api/v1/interactions")
	owner := func() (answers []string) {
		for _, path := range paths {
			answers = append(answers, f.get(t, ownerToken, path))
		}
		return answers
	}
	before := owner()
	if all := strings.Join(before, "\n"); named(all) != everyToldName || named(before[0]) != everyToldName {
		t.Fatalf("the owner reads %q before: %s", named(all), before[0])
	}
	for _, path := range paths {
		if body := f.read(t, path); named(body) != "" {
			t.Errorf("GET %s names %q to the extension: %s", path, named(body), body)
		}
	}
	for i, after := range owner() {
		if after != before[i] {
			t.Errorf("the owner's GET %s changed after an extension read it:\n%s\n%s", paths[i], before[i], after)
		}
	}
}
