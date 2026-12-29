package models

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A launcher's field errors read in each language and keep the values they name.
func TestLauncherProviderErrorsInEachLanguage(t *testing.T) {
	neg, effort := -1, "turbo"
	modelList := []proto.ProviderModel{{ID: "m1", Efforts: []string{"high"}, DefaultEffort: "max"}}
	for _, c := range []struct {
		in       LauncherInput
		zh, en   string
		contains string
	}{
		{LauncherInput{TimeoutMS: &neg}, "超时不能是负数", "Timeout can’t be negative", ""},
		{LauncherInput{Effort: &effort}, "默认的思考档位 \"turbo\" 不支持", "Default thinking effort \"turbo\" isn’t supported", "low"},
		{LauncherInput{Models: &modelList}, "模型 m1 的默认思考档位不在它支持的档位里", "The default thinking effort of model m1 isn’t one it supports", ""},
	} {
		err := c.in.CheckProvider()
		if err == nil {
			t.Fatalf("%+v: no error", c.in)
		}
		zh, en := err.Error(), i18n.Localize(err, i18n.En)
		if !strings.HasPrefix(zh, c.zh) || !strings.HasPrefix(en, c.en) || !strings.Contains(en, c.contains) {
			t.Fatalf("zh %q / en %q", zh, en)
		}
	}
	if err := checkHeaders("X-Ok: 1\nbroken"); i18n.Localize(err, i18n.En) != "Header line 2 must be “Name: value”" {
		t.Fatalf("headers: %v", err)
	}
	if err := CheckEnv("A=1\nbroken"); i18n.Localize(err, i18n.En) != "Environment line 2 must be NAME=value, NAME made of letters, digits and _" {
		t.Fatalf("env: %v", err)
	}
	if err := CheckEnv(strings.Repeat("A=1\n", 51)); i18n.Localize(err, i18n.En) != "At most 50 environment variables" {
		t.Fatalf("env count: %v", err)
	}
}

type modelErrorWriter struct {
	*httptest.ResponseRecorder
	lang i18n.Lang
}

func (w modelErrorWriter) Lang() i18n.Lang { return w.lang }

func TestLauncherModelFailureSummary(t *testing.T) {
	for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
		for _, tc := range []struct{ message, want string }{
			{"agy uses a Gemini API key provider but GEMINI_API_KEY is not set for the Persona companion", "GEMINI_API_KEY"},
			{"GEMINI_API_KEY is not set. Set it on the managed agy launcher or companion.", "GEMINI_API_KEY"},
			{"Gemini provider model list answered HTTP 404", "404"},
			{"Gemini provider model list answered HTTP 401", "401"},
			{"Gemini provider model list answered HTTP 404 https://private.invalid/?key=secret", i18n.T(lang, "apierr-apierr.computer_failed_here")},
		} {
			w := modelErrorWriter{httptest.NewRecorder(), lang}
			writeLauncherModelsErr(w, &rpc.Error{Code: "internal", Message: tc.message})
			var body struct {
				Summary string `json:"user_message"`
				Code    string `json:"code"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != 502 || body.Code != "internal" || !strings.Contains(body.Summary, tc.want) || strings.Contains(body.Summary, "secret") {
				t.Errorf("%s %q: got %d %+v", lang, tc.message, w.Code, body)
			}
		}
	}
}

func TestWriteLauncherModelsErrClaudeMissing(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{
				name: "coded claude_missing from node",
				err:  &rpc.Error{Code: proto.CodeClaudeMissing, Message: "claude 没有给出模型列表：unexpected EOF（zsh:1: command not found: claude）", Data: json.RawMessage(`{"delivered":"none","launcher":"claude"}`)},
			},
			{
				name: "uncoded claude command not found from older node",
				err:  &rpc.Error{Code: "internal", Message: "claude 没有给出模型列表：unexpected EOF（zsh:1: command not found: claude）"},
			},
			{
				name: "uncoded personad launch claude not found",
				err:  &rpc.Error{Code: "", Message: "personad launch: claude not found in PATH or the usual install locations"},
			},
		} {
			w := modelErrorWriter{httptest.NewRecorder(), lang}
			writeLauncherModelsErrFor(w, "Studio", "claude", tc.err)
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("%s %s: unmarshal: %v", lang, tc.name, err)
			}
			want := i18n.T(lang, "apierr-apierr.claude_missing", i18n.Args{"machine": "Studio"})
			if w.Code != 409 || body["code"] != proto.CodeClaudeMissing || body["error"] != want || body["action"] != "install_claude" || body["retryable"] != false {
				t.Errorf("%s %s: got %d %+v (want 409 claude_missing %q)", lang, tc.name, w.Code, body, want)
			}
		}
	}
}
