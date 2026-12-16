package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func diskMachineIDs(t *testing.T, h *Hub) []string {
	t.Helper()
	var f struct{ Machines []struct{ ID string } }
	b, err := os.ReadFile(filepath.Join(h.cfg.dir, "hub.json"))
	if err == nil {
		err = json.Unmarshal(b, &f)
	}
	meshNoError(t, err)
	out := []string{}
	for _, m := range f.Machines {
		out = append(out, m.ID)
	}
	return out
}

// A signed-in full device removes a paired computer through DELETE /api/v1/machines/{id}; the hub advertises
// machine_remove, removes the hub.json entry, reports restart.required, and rejects unknown or non-full callers.
func TestDeviceRemovesAComputer(t *testing.T) {
	h := renameHub(t)
	if !slices.Contains(h.features(), featureMachineRemove) {
		t.Fatal("the hub does not advertise machine_remove")
	}
	code, out := call(t, h.routes(), "DELETE", "/api/v1/machines/ren-b", h.cfg.Token, "")
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("DELETE /api/v1/machines/ren-b: %d %v", code, out)
	}
	restart, ok := out["restart"].(map[string]any)
	if !ok || restart["required"] != true {
		t.Fatalf("expected restart.required=true for hub.json removal, got %v", out["restart"])
	}
	if got := diskMachineIDs(t, h); !slices.Equal(got, []string{"ren-a"}) {
		t.Fatalf("hub.json machines after delete = %v, want [ren-a]", got)
	}

	// Removing an unknown computer (or already removed) answers 404 not_found.
	code, out = call(t, h.routes(), "DELETE", "/api/v1/machines/ren-b", h.cfg.Token, "")
	if code != http.StatusNotFound || out["code"] != "not_found" {
		t.Fatalf("second delete: %d %v", code, out)
	}
	code, out = call(t, h.routes(), "DELETE", "/api/v1/machines/unknown", h.cfg.Token, "")
	if code != http.StatusNotFound || out["code"] != "not_found" {
		t.Fatalf("unknown machine: %d %v", code, out)
	}

	// Admin route shares the exact same Hub.removeMachine path and removes ren-a.
	adminMux := http.NewServeMux()
	h.adminMachineRoutes(adminMux)
	code, out = call(t, adminMux, "DELETE", "/api/v1/admin/machines/ren-a", h.cfg.Token, "")
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("DELETE /api/v1/admin/machines/ren-a: %d %v", code, out)
	}
	if got := diskMachineIDs(t, h); len(got) != 0 {
		t.Fatalf("hub.json machines after admin delete = %v, want empty", got)
	}
}

// Non-full devices (answer-only, read-only, extension, or pairing stand-ins) receive 403 forbidden and cannot remove any computer.
func TestDeviceRemoveRequiresFullPrincipal(t *testing.T) {
	h := renameHub(t)
	mux := http.NewServeMux()
	h.machineRemoveRoutes(mux)

	for _, tc := range []struct {
		name string
		p    principal
	}{
		{name: "answer_role", p: principal{ID: "dev-watch", Role: roleAnswer}},
		{name: "readonly_role", p: principal{ID: "dev-ro", Role: roleReadOnly}},
		{name: "pair_standin", p: principal{ID: "dev-phone", Role: roleFull, PairHash: "pair-hash"}},
		{name: "extension_role", p: principal{ID: "ext-1", Role: roleExtension}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("DELETE", "/api/v1/machines/ren-a", nil)
			req = req.WithContext(context.WithValue(req.Context(), principalKey{}, tc.p))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status=%d body=%s, want 403", rec.Code, rec.Body.String())
			}
			var out map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out["code"] != "forbidden" {
				t.Fatalf("code=%v, want forbidden", out["code"])
			}
		})
	}
	if got := diskMachineIDs(t, h); !slices.Equal(got, []string{"ren-a", "ren-b"}) {
		t.Fatalf("hub.json mutated on forbidden call: %v", got)
	}
}

// Removing a computer on the primary removes it from the member hub that has it too (#33195): one only the member
// has (it was 404 not_found), and one both hubs have (it came back at once as the member's computer).
func TestCenterRemovesAMembersComputer(t *testing.T) {
	box, lap := newMeshNode("uid-box", "box", "s1"), newMeshNode("uid-lap", "lap", "s2")
	box.resident, lap.resident = true, true
	center := startTestHub(t, hubB, "Office", []MachineConfig{{ID: "box", Kind: "ssh"}}, []*meshNode{box})
	member := startTestHub(t, hubA, "Home", []MachineConfig{{ID: "lap", Kind: kindLink}, {ID: "box2", Kind: kindLink}}, []*meshNode{lap, box})
	for _, mh := range []*testHub{center, member} { // hub.json as a hub that was set up has it
		b, _ := json.Marshal(map[string]any{"token": "t", "machines": mh.h.cfg.Machines})
		meshNoError(t, os.WriteFile(filepath.Join(mh.h.cfg.dir, "hub.json"), b, 0o600))
	}
	joinAtCenter(t, member, center, hubB)
	tok, _ := center.deviceToken(t, roleFull)
	eventually(t, 20*time.Second, "lap as the member's computer, box with a second path through the member", func() bool {
		ms := center.machines(t, tok)
		return len(ms) == 2 && ms["lap"].Kind == viaHub && len(ms["box"].Paths) == 2
	})
	remove := func(id string, wantCenter, wantMember []string) {
		t.Helper()
		code, b := center.do(t, "DELETE", "/api/v1/machines/"+id, tok, "")
		if code != http.StatusOK || !strings.Contains(string(b), `"member_restart":["Home"]`) {
			t.Fatalf("DELETE %s on the primary: %d %s", id, code, b)
		}
		if c, m := diskMachineIDs(t, center.h), diskMachineIDs(t, member.h); !slices.Equal(c, wantCenter) || !slices.Equal(m, wantMember) {
			t.Fatalf("after removing %s: the primary's hub.json %v (want %v), the member's %v (want %v)", id, c, wantCenter, m, wantMember)
		}
	}
	remove("lap", []string{"box"}, []string{"box2"})
	remove("box", nil, nil)
}
