package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRecallRPCLegacySpaceDefaultsAndNormalization(t *testing.T) {
	_, e := newFake(t)
	retainComplete(t, e, fixtureGlobalRetain("legacy-space", "LEGACY-SPACE-1", "shared_with_workers"))
	legacy := func(mutate func(map[string]any)) json.RawMessage {
		t.Helper()
		p := map[string]any{
			"owner_id":   "test-owner",
			"dataset_id": "default",
			"visibility": []string{"shared_with_workers"},
			"scope":      []map[string]string{{"kind": "global", "id": "main"}},
			"query":      "LEGACY",
			"limit":      20,
		}
		if mutate != nil {
			mutate(p)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	accepted := []struct {
		name   string
		mutate func(map[string]any)
		want   int
	}{
		{"space_id main", func(p map[string]any) { p["space_id"] = "main" }, 1},
		{"space main without space_id", func(p map[string]any) { p["space"] = "main" }, 1},
		{"omitted space defaults main", nil, 1},
		{"space red selects red bank", func(p map[string]any) { p["space"] = "red" }, 0},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			result, err := e.recallRPC(t.Context(), legacy(tc.mutate))
			if err != nil {
				t.Fatal(err)
			}
			recall, ok := result.(recallResult)
			if !ok || len(recall.Candidates) != tc.want {
				t.Fatalf("recall = %#v, want %d candidates", result, tc.want)
			}
		})
	}
	denied := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"space conflict", func(p map[string]any) { p["space"], p["space_id"] = "red", "main" }},
		{"invalid space only", func(p map[string]any) { p["space"] = "BAD SPACE" }},
		{"invalid space_id", func(p map[string]any) { p["space_id"] = "BAD SPACE" }},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := e.recallRPC(t.Context(), legacy(tc.mutate)); err != errDenied {
				t.Fatalf("recall error = %v, want denied", err)
			}
		})
	}
}

func TestEntriesLeaveTheDeadlineToTheHost(t *testing.T) {
	_, e := newFake(t)
	retainComplete(t, e, fixtureGlobalRetain("deadline", "Orchard irrigation", "shared_with_workers"))
	e.cfg.TimeoutSeconds = 10 // the fixture's own limit is as short as the host's
	const host = 2 * time.Second
	var left time.Duration
	e = learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
		if deadline, ok := req.Context().Deadline(); ok && strings.HasSuffix(req.URL.Path, "/memories/recall") {
			left = time.Until(deadline)
		}
		return nil, false, nil
	})
	if _, err := e.answerEntries(t.Context(), entriesV2Params("", nil, "Orchard")); err != nil {
		t.Fatal(err)
	}
	if left <= host {
		t.Fatalf("adapter leaves %v, less than the host's %v", left, host)
	}
}

func TestRecallAcceptsNullOptionalProviderArrays(t *testing.T) {
	_, e := newFake(t)
	p := fixtureGlobalRetain("null-arrays", "NULL-ARRAY-TEXT", "shared_with_workers")
	retainComplete(t, e, p)
	state := loadStateFor(t, e, p.partition)
	doc := state.Documents[p.Source.documentID()]
	response := func(mutate func(map[string]any)) *engine {
		t.Helper()
		item := map[string]any{
			"id":              "fact-null-arrays",
			"text":            "NULL-ARRAY-TEXT",
			"type":            "world",
			"document_id":     p.Source.documentID(),
			"metadata":        doc.metadata(),
			"tags":            doc.tags(),
			"source_fact_ids": nil,
			"scores":          nil,
		}
		body := map[string]any{"results": []any{item}, "source_facts": nil}
		if mutate != nil {
			mutate(body)
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
			if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/memories/recall") {
				return jsonHTTPResponse(req, http.StatusOK, raw), true, nil
			}
			return nil, false, nil
		})
	}
	a := access{partition: p.partition, Scopes: []scope{p.Scope}, Visibility: []string{p.Visibility}}
	result, err := response(nil).recall(t.Context(), recallRequest{access: a, Query: "NULL-ARRAY", Limit: 10})
	if err != nil || result.Degraded != "" || len(result.Candidates) != 1 || result.Candidates[0].Text != "NULL-ARRAY-TEXT" {
		t.Fatalf("null optional arrays rejected: %+v %v", result, err)
	}
	observation := response(func(body map[string]any) {
		item := body["results"].([]any)[0].(map[string]any)
		item["type"] = "observation"
		item["id"] = "observation-null-parents"
	})
	result, err = observation.recall(t.Context(), recallRequest{access: a, Query: "NULL-ARRAY", Limit: 10})
	if err != nil || result.Degraded != "" || len(result.Candidates) != 0 {
		t.Fatalf("observation with null parents = %+v %v", result, err)
	}
}
