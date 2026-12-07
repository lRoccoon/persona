package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
)

const (
	todoAnswersTestPath = "/api/v1/todos"
	todoAnswersFirst    = `{"todos":[{"id":"todo_first"}],"counts":{"open":1}}`
	todoAnswersSecond   = `{"todos":[{"id":"todo_second"}],"counts":{"open":2}}`
	todoAnswersOther    = "m-other"
)

func todoAnswersTestTag(body string) string {
	sum := sha256.Sum256([]byte(body))
	return `W/"tm1-` + hex.EncodeToString(sum[:16]) + `"`
}

func writeTodoAnswerFixture(w http.ResponseWriter, status int, body, tag, revision string) {
	w.Header().Set("Content-Type", "application/json")
	if tag != "" {
		w.Header().Set("ETag", tag)
	}
	if revision != "" {
		w.Header().Set(assistantwire.TodoRevisionHeader, revision)
	}
	w.WriteHeader(status)
	if body != "" {
		_, _ = w.Write([]byte(body))
	}
}

func readTodoAnswerFixture(h *Hub, target, tag string, ask func(http.ResponseWriter, *http.Request, string)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	if tag != "" {
		r.Header.Set("If-None-Match", tag)
	}
	w := httptest.NewRecorder()
	h.mergeList(w, r, "todos", ask)
	return w
}

func addTodoAnswerFixtureManager(h *Hub) {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	h.bus.current = map[string]*busConn{todoAnswersOther: {presence: busPresence{ID: todoAnswersOther, Role: bus.RoleManager}}}
}

func requireTodoAnswerCondition(t *testing.T, r *http.Request, tag string) {
	t.Helper()
	var want []string
	if tag != "" {
		want = []string{tag}
	}
	if got := r.Header.Values("If-None-Match"); !slices.Equal(got, want) {
		t.Fatalf("manager received If-None-Match %q, want %q", got, want)
	}
}

func TestTodoAnswersMixed304MatchesAll200(t *testing.T) {
	h, cold := newTestHub(t), newTestHub(t)
	addTodoAnswerFixtureManager(h)
	addTodoAnswerFixtureManager(cold)
	const previous = `{"todos":[],"counts":{"open":0}}`
	firstTag, oldTag, secondTag := todoAnswersTestTag(todoAnswersFirst), todoAnswersTestTag(previous), todoAnswersTestTag(todoAnswersSecond)
	warm := readTodoAnswerFixture(h, todoAnswersTestPath, `W/"t1-example"`, func(w http.ResponseWriter, r *http.Request, id string) {
		requireTodoAnswerCondition(t, r, "")
		if id == todoAnswersOther {
			writeTodoAnswerFixture(w, http.StatusOK, previous, oldTag, "")
			return
		}
		writeTodoAnswerFixture(w, http.StatusOK, todoAnswersFirst, firstTag, "")
	})
	if warm.Code != http.StatusOK || warm.Body.Len() == 0 {
		t.Fatalf("warm-up: %d %s", warm.Code, warm.Body)
	}
	mixed := readTodoAnswerFixture(h, todoAnswersTestPath, warm.Header().Get("ETag"), func(w http.ResponseWriter, r *http.Request, id string) {
		if id == todoAnswersOther {
			requireTodoAnswerCondition(t, r, oldTag)
			writeTodoAnswerFixture(w, http.StatusOK, todoAnswersSecond, secondTag, "")
			return
		}
		requireTodoAnswerCondition(t, r, firstTag)
		writeTodoAnswerFixture(w, http.StatusNotModified, "", firstTag, "")
	})
	full := readTodoAnswerFixture(cold, todoAnswersTestPath, "", func(w http.ResponseWriter, r *http.Request, id string) {
		requireTodoAnswerCondition(t, r, "")
		if id == todoAnswersOther {
			writeTodoAnswerFixture(w, http.StatusOK, todoAnswersSecond, secondTag, "")
			return
		}
		writeTodoAnswerFixture(w, http.StatusOK, todoAnswersFirst, firstTag, "")
	})
	if tag := full.Header().Get("ETag"); full.Code != http.StatusOK || mixed.Code != http.StatusOK ||
		!strings.HasPrefix(tag, `W/"t1-`) || mixed.Header().Get("ETag") != tag || !bytes.Equal(mixed.Body.Bytes(), full.Body.Bytes()) {
		t.Fatalf("mixed: %d %v %s; all 200: %d %v %s", mixed.Code, mixed.Header(), mixed.Body, full.Code, full.Header(), full.Body)
	}
}

func TestTodoAnswers304KeepsManagerTodos(t *testing.T) {
	h := newTestHub(t)
	addTodoAnswerFixtureManager(h)
	tag := todoAnswersTestTag(todoAnswersSecond)
	var revalidate bool
	ask := func(w http.ResponseWriter, r *http.Request, id string) {
		if id == todoAnswersOther {
			if revalidate {
				requireTodoAnswerCondition(t, r, tag)
				writeTodoAnswerFixture(w, http.StatusNotModified, "", tag, "")
				return
			}
			writeTodoAnswerFixture(w, http.StatusOK, todoAnswersSecond, tag, "")
			return
		}
		writeTodoAnswerFixture(w, http.StatusOK, todoAnswersFirst, "", "")
	}
	readTodoAnswerFixture(h, todoAnswersTestPath, "", ask)
	revalidate = true
	got := readTodoAnswerFixture(h, todoAnswersTestPath, "", ask)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"id":"todo_second"`) {
		t.Fatalf("the 304 manager lost its row: %d %s", got.Code, got.Body)
	}
}

func TestTodoAnswers304UsesCurrentRevision(t *testing.T) {
	const oldRev, newRev = `W/"tr1-old"`, `W/"tr1-new"`
	for _, tc := range []struct{ name, revision string }{{"new", newRev}, {"missing", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			tag := todoAnswersTestTag(todoAnswersFirst)
			first := readTodoAnswerFixture(h, todoAnswersTestPath, "", func(w http.ResponseWriter, r *http.Request, _ string) {
				w.Header().Set("Cache-Control", "no-cache")
				writeTodoAnswerFixture(w, http.StatusOK, todoAnswersFirst, tag, oldRev)
			})
			got := readTodoAnswerFixture(h, todoAnswersTestPath, first.Header().Get("ETag"), func(w http.ResponseWriter, r *http.Request, _ string) {
				requireTodoAnswerCondition(t, r, tag)
				w.Header().Set("Cache-Control", "no-store")
				writeTodoAnswerFixture(w, http.StatusNotModified, "", tag, tc.revision)
			})
			header := http.Header{assistantwire.TodoRevisionHeader: {tc.revision}}
			want, _ := todoRevisionOfAnswers([]listAnswer{{id: assistantwire.AssistantID, status: http.StatusOK, header: header}})
			if first.Header().Get(assistantwire.TodoRevisionHeader) == "" || got.Code != http.StatusNotModified || got.Body.Len() != 0 ||
				got.Header().Get("Cache-Control") != "no-store" || got.Header().Get(assistantwire.TodoRevisionHeader) != want {
				t.Fatalf("initial revision %q, after 304: %d %v %s, want revision %q", first.Header().Get(assistantwire.TodoRevisionHeader), got.Code, got.Header(), got.Body, want)
			}
			if tc.revision == "" && len(got.Header().Values(assistantwire.TodoRevisionHeader)) != 0 {
				t.Fatalf("a manager omitted its revision but the hub set %v", got.Header())
			}
		})
	}
}

func TestTodoAnswers304RetriesAfterEviction(t *testing.T) {
	h := newTestHub(t)
	tag := todoAnswersTestTag(todoAnswersFirst)
	full := func(w http.ResponseWriter, _ *http.Request, _ string) {
		writeTodoAnswerFixture(w, http.StatusOK, todoAnswersFirst, tag, "")
	}
	warm := readTodoAnswerFixture(h, todoAnswersTestPath, "", full)
	var conditions []string
	got := readTodoAnswerFixture(h, todoAnswersTestPath, `W/"t1-example"`, func(w http.ResponseWriter, r *http.Request, _ string) {
		conditions = append(conditions, r.Header.Get("If-None-Match"))
		if len(conditions) == 1 {
			for i := range todoAnswersPerManager {
				target := todoAnswersTestPath + "?closed_limit=" + strconv.Itoa(i+1)
				readTodoAnswerFixture(h, target, "", full)
			}
			writeTodoAnswerFixture(w, http.StatusNotModified, "", tag, "")
			return
		}
		full(w, r, "")
	})
	if !slices.Equal(conditions, []string{tag, ""}) || got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), warm.Body.Bytes()) {
		t.Fatalf("manager received %q, response %d %s, want one unconditional retry and %s", conditions, got.Code, got.Body, warm.Body)
	}
}

func TestTodoAnswersLegacyManagerNeverReceivesCondition(t *testing.T) {
	h := newTestHub(t)
	for _, managerTag := range []string{"", `W/"t1-0123456789abcdef0123456789abcdef"`, `W/"tm1-xyz"`} {
		for range 2 {
			got := readTodoAnswerFixture(h, todoAnswersTestPath, `W/"t1-example"`, func(w http.ResponseWriter, r *http.Request, _ string) {
				requireTodoAnswerCondition(t, r, "")
				writeTodoAnswerFixture(w, http.StatusOK, todoAnswersFirst, managerTag, "")
			})
			if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"id":"todo_first"`) {
				t.Fatalf("legacy response: %d %s", got.Code, got.Body)
			}
		}
	}
}

func TestTodoAnswersIsolatesRequestShapes(t *testing.T) {
	const query = "?fields=list&closed_limit=50"
	const reordered = "?closed_limit=50&fields=list"
	full := principal{Role: roleFull}
	extA := principal{Role: roleExtension, Extension: "extension-a", Manager: assistantwire.AssistantID}
	extB := principal{Role: roleExtension, Extension: "extension-b", Manager: assistantwire.AssistantID}
	tag := todoAnswersTestTag(todoAnswersFirst)
	for _, tc := range []struct {
		name, suffix, lang string
		warmAs, readAs     principal
		want               string
	}{
		{"query", "?fields=list&closed_limit=1", "en", full, full, ""},
		{"reordered query", reordered, "en", full, full, tag},
		{"query credential", reordered + "&token=example", "en", full, full, tag},
		{"role", query, "en", full, principal{Role: roleReadOnly}, ""},
		{"language", query, "ja", full, full, ""},
		{"extension", query, "en", extA, extB, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			read := func(suffix, lang string, p principal, want string) {
				t.Helper()
				r := httptest.NewRequest(http.MethodGet, todoAnswersTestPath+suffix, nil)
				r.Header.Set("Accept-Language", lang)
				r = r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
				w := httptest.NewRecorder()
				h.mergeList(w, r, "todos", func(w http.ResponseWriter, r *http.Request, _ string) {
					requireTodoAnswerCondition(t, r, want)
					writeTodoAnswerFixture(w, http.StatusOK, todoAnswersFirst, tag, "")
				})
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"todo_first"`) {
					t.Fatalf("shape %q: %d %s", suffix, w.Code, w.Body)
				}
			}
			read(query, "en", tc.warmAs, "")
			read(tc.suffix, tc.lang, tc.readAs, tc.want)
		})
	}
}

func TestTodoAnswers5xxDoesNotReuseBody(t *testing.T) {
	h := newTestHub(t)
	addTodoAnswerFixtureManager(h)
	tag := todoAnswersTestTag(todoAnswersSecond)
	for _, fail := range []bool{false, true} {
		got := readTodoAnswerFixture(h, todoAnswersTestPath, "", func(w http.ResponseWriter, r *http.Request, id string) {
			if id != todoAnswersOther {
				writeTodoAnswerFixture(w, http.StatusOK, todoAnswersFirst, "", "")
				return
			}
			if fail {
				requireTodoAnswerCondition(t, r, tag)
				writeTodoAnswerFixture(w, http.StatusServiceUnavailable, `{"error":"manager unavailable"}`, "", "")
				return
			}
			writeTodoAnswerFixture(w, http.StatusOK, todoAnswersSecond, tag, "")
		})
		if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"id":"todo_first"`) ||
			strings.Contains(got.Body.String(), `"id":"todo_second"`) == fail {
			t.Fatalf("manager failure=%v: %d %s", fail, got.Code, got.Body)
		}
	}
}

func TestTodoAnswers304RecordsOwners(t *testing.T) {
	h := newTestHub(t)
	tag := todoAnswersTestTag(todoAnswersFirst)
	readTodoAnswerFixture(h, todoAnswersTestPath, "", func(w http.ResponseWriter, _ *http.Request, _ string) {
		writeTodoAnswerFixture(w, http.StatusOK, todoAnswersFirst, tag, "")
	})
	h.forgetTodoOwner("todo_first")
	readTodoAnswerFixture(h, todoAnswersTestPath, "", func(w http.ResponseWriter, r *http.Request, _ string) {
		requireTodoAnswerCondition(t, r, tag)
		writeTodoAnswerFixture(w, http.StatusNotModified, "", tag, "")
	})
	if owner := h.todoOwner("todo_first"); owner != assistantwire.AssistantID {
		t.Fatalf("owner read from a 304: %q, want %q", owner, assistantwire.AssistantID)
	}
}

func TestTodoAnswersPagedReadStripsCondition(t *testing.T) {
	h := newTestHub(t)
	for _, selector := range []string{"", "&manager=" + assistantwire.AssistantID} {
		for range 2 {
			got := readTodoAnswerFixture(h, todoAnswersTestPath+"?limit=1"+selector, `W/"t1-example"`, func(w http.ResponseWriter, r *http.Request, _ string) {
				requireTodoAnswerCondition(t, r, "")
				const page = `{"todos":[{"id":"todo_first"}],"has_more":false}`
				writeTodoAnswerFixture(w, http.StatusOK, page, todoAnswersTestTag(page), "")
			})
			if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"id":"todo_first"`) {
				t.Fatalf("page: %d %s", got.Code, got.Body)
			}
		}
	}
}

func TestTodoAnswersCopiesBodyAndHeaders(t *testing.T) {
	var c todoAnswers
	const id = assistantwire.AssistantID
	shape := todoAnswerShape{path: todoAnswersTestPath}
	tag := todoAnswersTestTag(todoAnswersFirst)
	a := listAnswer{id: id, body: []byte(todoAnswersFirst), header: http.Header{"Etag": {tag}}}
	c.keep(shape, c.generation(), a)
	a.body[0] = '['
	a.header["Etag"][0] = "changed"
	kept := c.get(id, shape)
	if string(kept.body) != todoAnswersFirst || kept.header.Get("ETag") != tag || kept.tag != tag {
		t.Fatalf("original buffer or header mutation changed the kept response: %q %v", kept.body, kept.header)
	}
}

func TestTodoAnswersBounds(t *testing.T) {
	var c todoAnswers
	shape := todoAnswerShape{path: todoAnswersTestPath}
	gen := c.generation()
	tag := todoAnswersTestTag(todoAnswersFirst)
	large := listAnswer{header: http.Header{"Etag": {tag}}, body: make([]byte, 6<<20)}
	for _, id := range []string{"m-first", "m-second", "m-third"} {
		large.id = id
		c.keep(shape, gen, large)
	}
	if c.size > todoAnswersMaxSize || c.get("m-first", shape).tag != "" ||
		c.get("m-second", shape).tag == "" || c.get("m-third", shape).tag == "" {
		t.Fatalf("global budget: %d bytes across %d managers", c.size, len(c.byManager))
	}
	large.id, large.body = "m-oversize", make([]byte, todoAnswerMaxSize+1)
	sizeBefore := c.size
	c.keep(shape, gen, large)
	if c.get(large.id, shape).tag != "" || c.size != sizeBefore {
		t.Fatalf("an oversized response was retained or evicted another response: %d bytes", c.size)
	}
}

func TestTodoAnswersManagerRemovalFreesEntries(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = &memIdents{}
	if _, err := h.createBusToken(t.Context(), todoAnswersOther, "Example manager"); err != nil {
		t.Fatal(err)
	}
	addTodoAnswerFixtureManager(h)
	const named = todoAnswersTestPath + "?manager=" + todoAnswersOther
	shape := h.todoAnswerShape(httptest.NewRequest(http.MethodGet, named, nil))
	tag := todoAnswersTestTag(todoAnswersSecond)
	ask := func(w http.ResponseWriter, _ *http.Request, _ string) {
		writeTodoAnswerFixture(w, http.StatusOK, todoAnswersSecond, tag, "")
	}
	readTodoAnswerFixture(h, named, "", ask)
	if h.todoAnswers.get(todoAnswersOther, shape).tag != tag {
		t.Fatal("warm-up did not keep the tagged answer")
	}
	readTodoAnswerFixture(h, named, "", func(w http.ResponseWriter, r *http.Request, id string) {
		requireTodoAnswerCondition(t, r, tag)
		if ok, err := h.revokeBusToken(t.Context(), todoAnswersOther); !ok || err != nil {
			t.Fatalf("remove manager: %v %v", ok, err)
		}
		ask(w, r, id)
	})
	// The fake connection is still in the live roster while its token is revoked.
	readTodoAnswerFixture(h, named, "", func(w http.ResponseWriter, r *http.Request, id string) {
		requireTodoAnswerCondition(t, r, "")
		ask(w, r, id)
	})
	if h.todoAnswers.get(todoAnswersOther, shape).tag != "" || h.todoAnswers.size != 0 {
		t.Fatal("replies from the removed manager repopulated the cache")
	}
}
