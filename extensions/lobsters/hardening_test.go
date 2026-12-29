package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestMinScoreJSONTagAcceptedByStoriesTool(t *testing.T) {
	f := newFakeLobsters(t)
	a := f.app()
	text, err := a.callTool(t.Context(), "lobsters_stories", json.RawMessage(`{"filter":"hot","min_score":10}`))
	if err != nil {
		t.Fatalf("min_score argument rejected: %v", err)
	}
	if !strings.Contains(text, "Why local-first matters") || strings.Contains(text, "different topic") {
		t.Fatalf("min_score filter did not apply: %s", text)
	}
}

func TestListAndDetailViewCheckViewBoundsDedupAndState(t *testing.T) {
	longTag := strings.Repeat("tag", 800) // 2400 chars > wire.StringMost
	longUser := strings.Repeat("u", 2500)
	longURL := "https://example.com/" + strings.Repeat("a", 2500)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/hottest.json":
			list := []story{
				{ShortID: "dup1", Title: "", Score: 10, Tags: []string{longTag}},
				{ShortID: "dup1", Title: "Duplicate story", Score: 10, Tags: []string{"go"}},
				{ShortID: "../bad", Title: "Invalid ID", Score: 10, Tags: []string{"go"}},
			}
			for i := 1; i <= 310; i++ {
				list = append(list, story{
					ShortID:      fmt.Sprintf("s%d", i),
					Title:        fmt.Sprintf("Story %d", i),
					Score:        i,
					CommentCount: 1,
					Tags:         []string{"go"},
				})
			}
			_ = json.NewEncoder(w).Encode(list)
		case "/s/detail1.json":
			_ = json.NewEncoder(w).Encode(story{
				ShortID:          "detail1",
				Title:            strings.Repeat("T", 2500),
				URL:              longURL,
				CommentsURL:      longURL,
				Score:            5,
				CommentCount:     2,
				Submitter:        longUser,
				Tags:             []string{longTag},
				DescriptionPlain: "\n\n\n",
				Comments: []comment{
					{ShortID: "c1", User: longUser, Score: 1, Depth: 0, Text: "hello"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL)}
	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

	listView, err := a.page(t.Context(), req, pageState{})
	if err != nil {
		t.Fatalf("list page: %v", err)
	}
	if err := wire.CheckView(listView); err != nil {
		t.Fatalf("list CheckView: %v", err)
	}
	if len(listView.Sections[0].Items) > maxViewItems {
		t.Fatalf("list items %d exceed cap %d", len(listView.Sections[0].Items), maxViewItems)
	}

	detailRes, err := a.page(t.Context(), req, pageState{Mode: "detail", StoryID: "detail1"})
	if err != nil {
		t.Fatalf("detail page: %v", err)
	}
	if err := wire.CheckView(detailRes); err != nil {
		t.Fatalf("detail CheckView: %v", err)
	}

	// Han search query of 250 runes must be clipped to <= 200 runes and survive readState on subsequent render.
	searchRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "zh-Hans", UIVersion: 6, Action: "search", Values: map[string]string{"q": strings.Repeat("字", 250)},
	}})
	if err != nil {
		t.Fatalf("han search: %v", err)
	}
	if err := wire.CheckView(searchRes.View); err != nil {
		t.Fatalf("han search CheckView: %v", err)
	}
	st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: searchRes.View.State}})
	if err != nil || utf8.RuneCountInString(st.Query) > 200 {
		t.Fatalf("han query did not round-trip in readState: st=%+v err=%v", st, err)
	}

	// Invalid filter or mode in state must be rejected by readState instead of failing CheckView.
	for _, bad := range []pageState{
		{Filter: "bogus"},
		{Mode: "bogus"},
		{Mode: "detail", StoryID: "../bad"},
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(bad)}}); err == nil {
			t.Errorf("readState accepted invalid state %+v", bad)
		}
	}
}

func TestConcurrentInitAndReadsNoRace(t *testing.T) {
	f := newFakeLobsters(t)
	a := f.app()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"tags":["programming"],"min_score":1}`),
	}}

	ctx := context.Background()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				_, _ = a.init(ctx, in, nil)
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				_, _ = a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
				_, _ = a.callTool(ctx, "lobsters_stories", json.RawMessage(`{}`))
			}
		}()
	}
	wg.Wait()
}

func TestValidIDRejectsURLMetaCharactersAndPathInjection(t *testing.T) {
	f := newFakeLobsters(t)
	a := f.app()

	for _, bad := range []string{
		"story1?foo=bar",
		"story1#frag",
		"story1%2f..%2fadmin",
		"..",
		"a\\b",
		"story 1",
		"story.1",
	} {
		raw, _ := json.Marshal(map[string]string{"id": bad})
		if _, err := a.callTool(t.Context(), "lobsters_story", raw); err == nil {
			t.Errorf("lobsters_story accepted unsafe story ID %q", bad)
		}
	}
	f.mu.Lock()
	hits := len(f.hits)
	f.mu.Unlock()
	if hits != 0 {
		t.Fatalf("unsafe story IDs still reached upstream server (%d requests)", hits)
	}
}

func TestCanceledRequestReturnsContextCanceledAndPreservesStatus(t *testing.T) {
	f := newFakeLobsters(t)
	a := f.app()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := a.callTool(ctx, "lobsters_stories", json.RawMessage(`{"filter":"hot"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled callTool err = %v, want context.Canceled", err)
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("canceled request corrupted connector status: %+v", st)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type trackingBody struct {
	closes atomic.Int32
	err    error
}

func (b *trackingBody) Read([]byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	return 0, io.EOF
}

func (b *trackingBody) Close() error {
	b.closes.Add(1)
	return nil
}

func TestNegativeCommentDepthDoesNotPanic(t *testing.T) {
	item := story{
		ShortID:     "neg1",
		Title:       "Negative depth story",
		URL:         "https://example.com/neg",
		CommentsURL: "https://lobste.rs/s/neg1/neg",
		Score:       5,
		Comments: []comment{
			{ShortID: "c1", User: "alice", Score: 2, Depth: -3, Text: "comment body"},
		},
	}

	out := formatStory(item, true)
	if !strings.Contains(out, "by alice") || !strings.Contains(out, "comment body") {
		t.Fatalf("unexpected formatted story: %q", out)
	}

	v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", StoryID: "neg1"}, item)
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("detailView CheckView: %v", err)
	}
}

func TestTransportErrorsRedactCredentialsCloseBodyAndWrapDeadline(t *testing.T) {
	t.Run("closes body and redacts proxy credentials and auth headers", func(t *testing.T) {
		body := &trackingBody{}
		c := newClient("https://lobste.rs")
		c.http = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{"https://evil.example/"}},
					Body:       body,
				}, nil
			}),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New(`proxyconnect tcp: Get "http://proxyuser:supersecret99@proxy.internal:8080/": Proxy-Authorization: Basic dXNlcjpwYXNz`)
			},
		}
		a := &app{client: c}
		_, err := a.callTool(t.Context(), "lobsters_stories", json.RawMessage(`{"filter":"hot"}`))
		if err == nil {
			t.Fatal("expected transport error")
		}
		if got := body.closes.Load(); got != 1 {
			t.Fatalf("response body close count = %d, want exactly 1 (closed once by net/http)", got)
		}
		for _, leak := range []string{"supersecret99", "proxyuser", "dXNlcjpwYXNz"} {
			if strings.Contains(err.Error(), leak) {
				t.Fatalf("returned error leaked %q: %v", leak, err)
			}
			if statusErr, _ := a.status()["error"].(string); strings.Contains(statusErr, leak) {
				t.Fatalf("status error leaked %q: %s", leak, statusErr)
			}
		}
	})

	t.Run("preserves DeadlineExceeded on Do and body Read", func(t *testing.T) {
		cDo := newClient("https://lobste.rs")
		cDo.http = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("request failed: %w", context.DeadlineExceeded)
			}),
		}
		if _, err := cDo.stories(t.Context(), false); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errUnavailable) {
			t.Fatalf("Do deadline err = %v, want wrapped errUnavailable + DeadlineExceeded", err)
		}

		cRead := newClient("https://lobste.rs")
		cRead.http = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       &trackingBody{err: context.DeadlineExceeded},
				}, nil
			}),
		}
		if _, err := cRead.stories(t.Context(), false); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errUnavailable) {
			t.Fatalf("Read deadline err = %v, want wrapped errUnavailable + DeadlineExceeded", err)
		}
	})

	t.Run("honors pre-canceled context even with warm cache", func(t *testing.T) {
		f := newFakeLobsters(t)
		c := newClient(f.srv.URL)
		if _, err := c.stories(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := c.stories(ctx, false); !errors.Is(err, context.Canceled) {
			t.Fatalf("cached canceled read err = %v, want context.Canceled", err)
		}
	})

	t.Run("nil context does not panic", func(t *testing.T) {
		f := newFakeLobsters(t)
		a := f.app()
		//nolint:staticcheck // intentionally testing nil context safety
		if _, err := a.client.stories(nil, false); err != nil {
			t.Fatalf("nil ctx stories: %v", err)
		}
		//nolint:staticcheck // intentionally testing nil context safety
		if _, err := a.connector(nil, "tools.call", json.RawMessage(`{"name":"lobsters_stories","args":{}}`)); err != nil {
			t.Fatalf("nil ctx connector: %v", err)
		}
	})
}

func TestUpstreamInvalidJSONUpdatesConnectorStatusWhileInvalidUserInputDoesNot(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "not valid json")
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL)}
	if _, err := a.callTool(t.Context(), "lobsters_stories", json.RawMessage(`{"filter":"hot"}`)); err == nil {
		t.Fatal("expected invalid JSON error")
	}
	st := a.status()
	if st["state"] != "error" || st["error"] == nil {
		t.Fatalf("upstream invalid JSON was swallowed from status: %+v", st)
	}

	// Bad user input must not poison a clean app's status.
	clean := newFakeLobsters(t).app()
	if _, err := clean.callTool(t.Context(), "lobsters_story", json.RawMessage(`{"id":"../bad"}`)); err == nil {
		t.Fatal("expected invalid story ID error")
	}
	if st := clean.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("bad user ID corrupted status: %+v", st)
	}
}

func TestBlankTagsClipTextBoundsAndToolLimits(t *testing.T) {
	// clipText must never exceed limit when limit <= 0.
	if got := clipText("hello", 0); got != "" {
		t.Fatalf("clipText(hello, 0) = %q, want empty", got)
	}
	if got := clipText("hello", -5); got != "" {
		t.Fatalf("clipText(hello, -5) = %q, want empty", got)
	}
	if got := clipText("hello", 1); utf8.RuneCountInString(got) > 1 {
		t.Fatalf("clipText(hello, 1) = %q exceeds 1 rune", got)
	}

	// Blank tags in config or tool input must not hide stories or exclude blank upstream tags.
	items := []story{
		{ShortID: "s1", Title: "Go tips", Score: 10, Tags: []string{"go", ""}},
		{ShortID: "s2", Title: "Rust tips", Score: 8, Tags: []string{"rust"}},
	}
	got := filterStories(items, config{Tags: []string{"", "   "}, ExcludeTags: []string{"  "}}, []string{"  "}, "", 0)
	if len(got) != 2 {
		t.Fatalf("blank tags filtered out stories: got %d, want 2", len(got))
	}

	// Overlong tag (> 60 runes), trailing JSON tokens, non-object JSON, and oversized payloads must be rejected.
	a := newFakeLobsters(t).app()
	longTag, _ := json.Marshal(map[string]any{"tags": []string{strings.Repeat("x", 61)}})
	if _, err := a.callTool(t.Context(), "lobsters_stories", longTag); err == nil {
		t.Fatal("accepted tag exceeding 60 runes")
	}
	for _, bad := range []string{
		`{"filter":"hot"} {"extra":1}`,
		`{"filter":"hot"} trailing`,
		`["hot"]`,
		`"hot"`,
		`{"filter":"` + strings.Repeat("a", maxArgsBytes+10) + `"}`,
		`{"filter":"hot"}` + strings.Repeat(" ", maxArgsBytes),
	} {
		if _, err := a.callTool(t.Context(), "lobsters_stories", json.RawMessage(bad)); err == nil {
			t.Errorf("accepted malformed tool args %q", clipText(bad, 60))
		}
	}

	// Combined output of lobsters_stories across 30 huge stories must stay <= 90000 runes.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var list []story
		bigTag := strings.Repeat("tag", 400)
		for i := range 30 {
			list = append(list, story{
				ShortID:     fmt.Sprintf("big%d", i),
				Title:       strings.Repeat("title ", 100),
				URL:         "https://example.com/" + strings.Repeat("p", 3500),
				CommentsURL: "https://lobste.rs/s/big/" + strings.Repeat("c", 3500),
				Submitter:   strings.Repeat("u", 200),
				Score:       10,
				Tags:        []string{bigTag, bigTag},
			})
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	defer srv.Close()
	bigApp := &app{client: newClient(srv.URL)}
	text, err := bigApp.callTool(t.Context(), "lobsters_stories", json.RawMessage(`{"limit":30}`))
	if err != nil {
		t.Fatalf("lobsters_stories big list: %v", err)
	}
	if runes := utf8.RuneCountInString(text); runes > 90000 {
		t.Fatalf("lobsters_stories combined output = %d runes, want <= 90000", runes)
	}
}

func TestPageNilRequestStateBoundsTitlesAndMonotonicClock(t *testing.T) {
	if _, err := readState(nil); err == nil {
		t.Fatal("readState(nil) succeeded, want error")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"f":"hot","unknown":1}`}}); err == nil {
		t.Fatal("readState accepted unknown JSON field")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"list","s":"../bad"}`}}); err == nil {
		t.Fatal("readState accepted invalid StoryID in list mode")
	}
	oversized := fmt.Sprintf(`{"q":"%s"}`, strings.Repeat("a", wire.StateMost+10))
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: oversized}}); err == nil {
		t.Fatal("readState accepted oversized state")
	}
	paddedOversized := `{"f":"hot"}` + strings.Repeat(" ", wire.StateMost)
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: paddedOversized}}); err == nil {
		t.Fatal("readState accepted whitespace-padded oversized state")
	}

	f := newFakeLobsters(t)
	a := f.app()
	vNew, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Filter: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if vNew.Title != textsFor("en").newest {
		t.Fatalf("new feed View.Title = %q, want %q", vNew.Title, textsFor("en").newest)
	}
	if _, err := a.page(t.Context(), nil, pageState{}); err != nil {
		t.Fatalf("page with nil request failed: %v", err)
	}

	// Empty/whitespace detail title must fall back to StoryID rather than rendering blank.
	emptyTitle := story{ShortID: "story9", Title: "   ", Score: 3, Submitter: "bob"}
	dv := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", StoryID: "story9"}, emptyTitle)
	if dv.Title != "story9" {
		t.Fatalf("detailView blank title = %q, want %q", dv.Title, "story9")
	}
	if err := wire.CheckView(dv); err != nil {
		t.Fatalf("detailView CheckView: %v", err)
	}

	// Additive hub field in connector envelope must remain accepted, while trailing garbage is rejected.
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"lobsters","future_field":true}`)); err != nil {
		t.Fatalf("connector rejected additive field: %v", err)
	}
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"lobsters"} trailing`)); err == nil {
		t.Fatal("connector accepted trailing JSON")
	}

	// Monotonic wall-clock lastOK on a fresh app: an older wall-clock timestamp (even if it were read
	// after an earlier monotonic tick) must not move last_sync backwards.
	freshApp := newApp()
	t1 := time.Date(2026, 12, 29, 12, 0, 10, 0, time.UTC)
	t0 := t1.Add(-5 * time.Second)
	freshApp.recordAt(nil, t1)
	freshApp.recordAt(nil, t0)
	gotSync, _ := freshApp.status()["last_sync"].(time.Time)
	if !gotSync.Equal(t1) {
		t.Fatalf("last_sync regressed to %v, want %v", gotSync, t1)
	}
	// Strip monotonic reading so wall-clock comparison prevents NTP rollback regression.
	nowWithMono := time.Now()
	freshApp2 := newApp()
	freshApp2.recordAt(nil, nowWithMono)
	gotWall, _ := freshApp2.status()["last_sync"].(time.Time)
	if !gotWall.Equal(nowWithMono.UTC().Round(0)) {
		t.Fatalf("last_sync = %v, want %v", gotWall, nowWithMono.UTC().Round(0))
	}
	// Confirm stored timestamp has monotonic reading stripped.
	if strings.Contains(gotWall.String(), "m=") {
		t.Fatalf("last_sync retained monotonic clock reading: %s", gotWall.String())
	}
}

func TestRedactNetworkErrorRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.SampledFrom([]string{"", "dial tcp ", "İznik error: ", "ß-check: ", "proxyconnect "}).Draw(rt, "prefix")
		ordinary := rapid.StringMatching(`[a-z0-9._-]{4,12}`).Draw(rt, "ordinary")
		secretUser := "u_" + rapid.StringMatching(`[a-zA-Z0-9]{6,12}`).Draw(rt, "user")
		secretPass := "p_" + rapid.StringMatching(`[a-zA-Z0-9]{8,16}`).Draw(rt, "pass")
		secretTok := "tok_" + rapid.StringMatching(`[a-zA-Z0-9]{8,16}`).Draw(rt, "tok")
		host := rapid.StringMatching(`[a-z]{3,8}\.internal:8080`).Draw(rt, "host")
		hdrName := rapid.SampledFrom([]string{"Authorization:", "authorization:", "Proxy-Authorization:", "PROXY-AUTHORIZATION:"}).Draw(rt, "hdr")
		withURL := rapid.Bool().Draw(rt, "withURL")
		withHdr := rapid.Bool().Draw(rt, "withHdr")

		var parts []string
		parts = append(parts, prefix+"marker_"+ordinary)
		if withURL {
			parts = append(parts, fmt.Sprintf(`Get "http://%s:%s@%s/hottest.json"`, secretUser, secretPass, host))
		}
		if withHdr {
			parts = append(parts, fmt.Sprintf(`%s Basic %s, next`, hdrName, secretTok))
		}
		msg := strings.Join(parts, " ")
		got := redactNetworkError(msg)

		if !utf8.ValidString(got) {
			rt.Fatalf("redacted output is invalid UTF-8: %q", got)
		}
		if !strings.Contains(got, "marker_"+ordinary) {
			rt.Fatalf("ordinary text lost: in=%q out=%q", msg, got)
		}
		if withURL {
			if strings.Contains(got, secretPass) || strings.Contains(got, secretUser) {
				rt.Fatalf("URL userinfo leaked: in=%q out=%q", msg, got)
			}
			if !strings.Contains(got, "http://[REDACTED]@"+host) {
				rt.Fatalf("host not preserved after URL redaction: in=%q out=%q", msg, got)
			}
		}
		if withHdr && strings.Contains(got, secretTok) {
			rt.Fatalf("auth header token leaked: in=%q out=%q", msg, got)
		}
		if twice := redactNetworkError(got); twice != got {
			rt.Fatalf("redactNetworkError not idempotent: once=%q twice=%q", got, twice)
		}
	})
}

func TestTextComponentsCapAndClipRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		lineCount := rapid.IntRange(0, 6).Draw(rt, "lines")
		lines := make([]string, lineCount)
		alphabet := []string{"a", "字", "🚀", " ", "x"}
		for i := range lineCount {
			seg := rapid.SampledFrom(alphabet).Draw(rt, fmt.Sprintf("ch_%d", i))
			rep := rapid.IntRange(0, 2200).Draw(rt, fmt.Sprintf("rep_%d", i))
			lines[i] = strings.Repeat(seg, rep)
		}
		text := strings.Join(lines, "\n")
		limit := rapid.IntRange(-2, 12).Draw(rt, "limit")

		comps := textComponents(text, limit)
		wantMax := max(0, limit)
		if len(comps) > wantMax {
			rt.Fatalf("textComponents len=%d > limit=%d", len(comps), wantMax)
		}
		var joined strings.Builder
		for i, c := range comps {
			rc := utf8.RuneCountInString(c.Text)
			if rc == 0 || rc > 2000 || !utf8.ValidString(c.Text) {
				rt.Fatalf("component %d invalid: runes=%d valid=%v", i, rc, utf8.ValidString(c.Text))
			}
			joined.WriteString(c.Text)
		}
		// Concatenation of returned components must match the exact prefix of non-empty lines joined without newlines.
		noNewlines := strings.ReplaceAll(text, "\n", "")
		if !strings.HasPrefix(noNewlines, joined.String()) {
			rt.Fatalf("textComponents output is not a prefix of input text")
		}

		capN := rapid.IntRange(-1, 8).Draw(rt, "capN")
		orig := append([]wire.Component(nil), comps...)
		capped := capComponents(comps, capN)
		if len(capped) > max(0, capN) {
			rt.Fatalf("capComponents len=%d > capN=%d", len(capped), capN)
		}
		// Must not mutate caller's backing slice.
		for i := range orig {
			if comps[i].Text != orig[i].Text || comps[i].Type != orig[i].Type {
				rt.Fatalf("capComponents mutated caller slice at index %d", i)
			}
		}
		if capN > 0 && len(comps) > capN {
			last := capped[len(capped)-1].Text
			if !strings.HasSuffix(last, " […]") || utf8.RuneCountInString(last) > 2000 {
				rt.Fatalf("capComponents truncation marker/bound invalid: runes=%d suffix=%v", utf8.RuneCountInString(last), strings.HasSuffix(last, " […]"))
			}
		}

		clipLim := rapid.IntRange(-2, 40).Draw(rt, "clipLim")
		sample := rapid.String().Draw(rt, "clipText")
		clipped := clipText(sample, clipLim)
		if rc := utf8.RuneCountInString(clipped); rc > max(0, clipLim) {
			rt.Fatalf("clipText(%q, %d) = %q (%d runes) exceeded limit", sample, clipLim, clipped, rc)
		}
		if clipLim > 0 && utf8.RuneCountInString(sample) <= clipLim && clipped != sample {
			rt.Fatalf("clipText modified short string: in=%q out=%q", sample, clipped)
		}
	})
}
