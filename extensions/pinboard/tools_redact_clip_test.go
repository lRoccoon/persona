package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBookmarkAndTagToolsRedactBeforeClipBoundaries(t *testing.T) {
	token := testToken
	tokenPrefix := token[:5]
	bookmarkItem := func(description, extended string) bookmark {
		return bookmark{
			Href:        "https://articles.example.com/context?auth_token=" + token,
			Description: description,
			Extended:    extended,
			Tags:        "reading later",
			Time:        "2026-11-10T10:00:00Z",
			Shared:      "no",
			ToRead:      "yes",
		}
	}

	runBookmarkTools := func(t *testing.T, item bookmark) {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("auth_token") != token {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/posts/recent":
				_ = json.NewEncoder(w).Encode(bookmarkList{item})
			case "/posts/all":
				if r.URL.Query().Get("start") == "0" {
					_ = json.NewEncoder(w).Encode(bookmarkList{item})
				} else {
					_ = json.NewEncoder(w).Encode(bookmarkList{})
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, token), receipts: newWriteStore("")}
		for _, name := range []string{"pinboard_recent", "pinboard_all"} {
			out, err := a.callTool(t.Context(), name, json.RawMessage(`{}`))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, leak := range []string{token, tokenPrefix, "auth_token=", "zzuserzz", "zzsecretzz", "zzuse", "zzsecr"} {
				if strings.Contains(out, leak) {
					t.Fatalf("%s leaked %q across a clip boundary:\n%s", name, leak, out)
				}
			}
			if !strings.Contains(out, "[RE") {
				t.Fatalf("%s missing redaction marker:\n%s", name, out)
			}
		}
	}

	t.Run("token across description and notes boundaries", func(t *testing.T) {
		clearProxyEnv(t)
		runBookmarkTools(t, bookmarkItem(
			strings.Repeat("a", 495)+token,
			strings.Repeat("b", 995)+token,
		))
	})
	t.Run("proxy credentials across description and notes boundaries", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("HTTPS_PROXY", "http://zzuserzz:zzsecretzz@proxy.example:8080")
		runBookmarkTools(t, bookmarkItem(
			strings.Repeat("d", 494)+"zzuserzz",
			strings.Repeat("e", 990)+"zzuserzz:zzsecretzz",
		))
	})

	t.Run("token and proxy across tag name boundary", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			proxy string
			tag   string
			leaks []string
		}{
			{"token", "", strings.Repeat("c", 250) + token, []string{token, tokenPrefix}},
			{"proxy", "http://zzuserzz:zzsecretzz@proxy.example:8080", strings.Repeat("f", 250) + "zzuserzz", []string{"zzuserzz", "zzuse"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				clearProxyEnv(t)
				if tc.proxy != "" {
					t.Setenv("HTTPS_PROXY", tc.proxy)
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("auth_token") != token {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]int{tc.tag: 3})
				}))
				t.Cleanup(srv.Close)
				a := &app{client: newClient(srv.URL, token), receipts: newWriteStore("")}
				out, err := a.callTool(t.Context(), "pinboard_tags", json.RawMessage(`{}`))
				if err != nil {
					t.Fatal(err)
				}
				for _, leak := range tc.leaks {
					if strings.Contains(out, leak) {
						t.Fatalf("pinboard_tags leaked %q across the 255-rune boundary:\n%s", leak, out)
					}
				}
				if !strings.Contains(out, "[RE") {
					t.Fatalf("pinboard_tags missing redaction marker:\n%s", out)
				}
			})
		}
	})
}

func TestFormatBookmarksDropsCredentialURLAndKeepsSafeURL(t *testing.T) {
	clearProxyEnv(t)
	token := testToken
	item := bookmark{
		Href:        "https://articles.example.com/context?auth_token=" + token,
		Description: "Safe title",
		Tags:        "reading",
		Time:        "2026-11-10T10:00:00Z",
		ToRead:      "yes",
	}
	out := formatBookmarks(bookmarkList{item}, token)
	if strings.Contains(out, token) || strings.Contains(out, "auth_token=") {
		t.Fatalf("credential URL was not dropped:\n%s", out)
	}
	if !strings.Contains(out, "Safe title") || !strings.Contains(out, "URL: \n") {
		t.Fatalf("bookmark formatting changed unexpectedly:\n%s", out)
	}
	item.Href = "https://articles.example.com/safe"
	out = formatBookmarks(bookmarkList{item}, token)
	if !strings.Contains(out, "URL: https://articles.example.com/safe\n") {
		t.Fatalf("safe URL missing:\n%s", out)
	}
}
