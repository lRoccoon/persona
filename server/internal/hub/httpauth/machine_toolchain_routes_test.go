package httpauth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMachineAgentCLIRoutesGateAndInvalidate(t *testing.T) {
	var (
		calledMethod string
		calledParams any
		busCalled    []string
	)
	newMux := func(full bool, responder func(w http.ResponseWriter, r *http.Request, method string, params any, outdated string) (json.RawMessage, bool)) *http.ServeMux {
		mux := http.NewServeMux()
		RegisterMachineToolchainRoutes(mux, MachineOpsDeps{
			FullDevice:   func(*http.Request) bool { return full },
			Actor:        func(*http.Request) string { return "dev-1" },
			MachineOwner: func(string) string { return assistantwire.AssistantID },
			CallBus: func(_ context.Context, managerID, method string, params, _ any) error {
				p := params.(assistantwire.ReadinessInvalidateParams)
				busCalled = append(busCalled, managerID+":"+method+":"+string(p.MachineID))
				return nil
			},
			WithMachine: func(fn func(http.ResponseWriter, *http.Request, string, MachineNodeCall)) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					mid := r.PathValue("mid")
					fn(w, r, mid, func(w http.ResponseWriter, r *http.Request, method string, params any, _ time.Duration, outdated string, _ i18n.Args, _ ...func(error) bool) (json.RawMessage, bool) {
						calledMethod, calledParams = method, params
						return responder(w, r, method, params, outdated)
					})
				}
			},
		})
		return mux
	}

	// Non-full devices are refused before the node is contacted.
	muxDenied := newMux(false, func(http.ResponseWriter, *http.Request, string, any, string) (json.RawMessage, bool) {
		t.Fatal("node should not be called for non-full device")
		return nil, false
	})
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/machines/m1/agent-clis/claude/install"},
		{http.MethodGet, "/api/v1/machines/m1/agent-clis/install?cli=claude"},
	} {
		w := httptest.NewRecorder()
		muxDenied.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403", tc.method, tc.path, w.Code)
		}
	}

	// Older node triggers outdated key so hub maps unknown method to 409 node_outdated.
	var seenOutdated string
	muxOld := newMux(true, func(w http.ResponseWriter, _ *http.Request, _ string, _ any, outdated string) (json.RawMessage, bool) {
		seenOutdated = outdated
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"` + proto.CodeNodeOutdated + `"}`))
		return nil, false
	})
	wOld := httptest.NewRecorder()
	muxOld.ServeHTTP(wOld, httptest.NewRequest(http.MethodPost, "/api/v1/machines/m1/agent-clis/claude/install", nil))
	if wOld.Code != http.StatusConflict || seenOutdated != "hub-machine.node_no_agent_cli_install" {
		t.Fatalf("old node response = %d outdated=%q", wOld.Code, seenOutdated)
	}

	// Installing does not invalidate readiness yet; installed status with invalidate_if_installed=1 does.
	const installingJSON = `{"cli":"claude","state":"installing","step":"downloading installer"}`
	const installedJSON = `{"supported":["claude","codex"],"clis":[{"cli":"claude","state":"installed","version":"2.1.500"}]}`
	muxOK := newMux(true, func(_ http.ResponseWriter, _ *http.Request, method string, _ any, _ string) (json.RawMessage, bool) {
		if method == proto.MethodAgentCLIInstall {
			return json.RawMessage(installingJSON), true
		}
		return json.RawMessage(installedJSON), true
	})

	wInstall := httptest.NewRecorder()
	muxOK.ServeHTTP(wInstall, httptest.NewRequest(http.MethodPost, "/api/v1/machines/m1/agent-clis/claude/install", nil))
	if wInstall.Code != http.StatusOK || strings.TrimSpace(wInstall.Body.String()) != installingJSON {
		t.Fatalf("POST install = %d %s", wInstall.Code, wInstall.Body.String())
	}
	if calledMethod != proto.MethodAgentCLIInstall || calledParams != (proto.AgentCLIInstallParams{CLI: "claude"}) {
		t.Fatalf("install call = %s %#v", calledMethod, calledParams)
	}
	if len(busCalled) != 0 {
		t.Fatalf("unexpected readiness invalidate while installing: %v", busCalled)
	}

	wStatus := httptest.NewRecorder()
	muxOK.ServeHTTP(wStatus, httptest.NewRequest(http.MethodGet, "/api/v1/machines/m1/agent-clis/install?cli=claude&invalidate_if_installed=1", nil))
	if wStatus.Code != http.StatusOK || strings.TrimSpace(wStatus.Body.String()) != installedJSON {
		t.Fatalf("GET status = %d %s", wStatus.Code, wStatus.Body.String())
	}
	if len(busCalled) != 1 || busCalled[0] != assistantwire.AssistantID+":"+assistantwire.MethodReadinessInvalidate+":m1" {
		t.Fatalf("busCalled = %v, want single readiness invalidate for m1", busCalled)
	}
}
