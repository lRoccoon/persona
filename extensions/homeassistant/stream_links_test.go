package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStreamLinks(t *testing.T) {
	const viewer = "https://cameras.example.com/"
	limit := viewer + strings.Repeat("x", 2048-len(viewer))
	rows := []string{
		"camera.porch " + viewer,
		"camera.porch  " + limit,
		"camera.* " + viewer,
		"light.porch " + viewer,
		"camera.porch",
	}
	for _, target := range []string{
		"javascript:void(0)", "data:,x", "file:///x", "http://cameras.example.com/",
		"//cameras.example.com/", "https:///x", "https://:443/x",
		"https://user:pass@cameras.example.com/", "https://user@cameras.example.com/",
		"https://999.999/", "https://bad..example.com/", "https://-bad.example.com/", "https://cameras.example.com:65536/",
		viewer + "a b", viewer + "x\ny", viewer + "x\t", viewer + "%0d", viewer + "%zz",
		viewer + "?key=private\x7f", limit + "x",
	} {
		rows = append(rows, "camera.porch "+target)
	}
	var logs []string
	links := parseStreamLinks(rows, func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	})
	if len(links) != 1 || links["camera.porch"] != limit || len(logs) != len(rows)-2 {
		t.Fatalf("got %d links and %d warnings", len(links), len(logs))
	}
	for i, msg := range logs {
		if !strings.Contains(msg, fmt.Sprintf("line %d ", i+3)) || strings.ContainsAny(msg, "@/") ||
			strings.Contains(msg, "private") || strings.Contains(msg, "camera.porch") {
			t.Fatalf("unsafe or missing warning for line %d", i+3)
		}
	}
}

func TestStreamLinksIgnoreBlankRows(t *testing.T) {
	links := parseStreamLinks([]string{"", "   ", "\t  "}, t.Errorf)
	if len(links) != 0 {
		t.Fatal("blank rows created stream links")
	}
}

func TestCameraStreamLinkVisibility(t *testing.T) {
	const target = "https://cameras.example.com/porch?mode=live#player"
	f := newFakeHA(t)
	for _, id := range []string{"camera.porch", "camera.other", "camera.away"} {
		f.state[id] = State{EntityID: id, State: "idle"}
	}
	f.state["camera.off"] = State{EntityID: "camera.off", State: "unavailable"}
	f.areas = `[["living","Living",["camera.porch","camera.other","camera.off"]],["away","Away",["camera.away"]]]`
	cfg := Config{URL: f.srv.URL, HiddenAreas: []string{"Away"}}
	a := newTestApp(t, f, cfg)
	check := func(id, locale string, version int, want string) {
		t.Helper()
		v := renderLocale(t, a, version, locale, pageState{Entity: id})
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, section := range v.Sections {
			for i, c := range section.Items {
				if c.Type == wire.ComponentLink {
					count++
					if i == 0 || section.Items[i-1].Type != wire.ComponentImage || c.URL != target || c.Title != want {
						t.Fatalf("unexpected link for %s (%s)", id, locale)
					}
				}
			}
		}
		if (count == 0) != (want == "") || count > 1 {
			t.Fatalf("got %d links for %s (%s)", count, id, locale)
		}
	}
	check("camera.porch", "en", 6, "")
	cfg.StreamLinks = []string{"camera.porch " + target, "camera.away " + target, "camera.off " + target}
	a.configure(cfg, f.token)
	check("camera.porch", "zh-Hans", 6, "查看实时画面")
	check("camera.porch", "en-US", 6, "Watch live")
	check("camera.porch", "ja-JP", 6, "ライブ映像を見る")
	check("camera.porch", "en", 5, "")
	for _, id := range []string{"camera.away", "camera.off", "camera.other", "camera.missing", "light.living"} {
		check(id, "en", 6, "")
	}
	cfg.StreamLinks = nil
	a.configure(cfg, f.token)
	check("camera.porch", "en", 6, "")
}
