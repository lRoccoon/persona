package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestFourLabelRoundTrip(t *testing.T) {
	f, e := newFake(t)
	var info struct{ Version string }
	if json.Unmarshal(manifest, &info) != nil || info.Version == "" || program(nil).Version != info.Version {
		t.Fatal(info, program(nil).Version)
	}
	call := func(method string, p map[string]any) any {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		result, err := e.handleMemory(t.Context(), method, raw)
		if err != nil {
			t.Fatal(method, p, err)
		}
		return result
	}
	write := func(id, space, project, topic, v string) {
		t.Helper()
		p := rpcParams(fixtureGlobalRetain(id, id, v))
		delete(p, "scope")
		delete(p, "space_id")
		p["space"], p["project"], p["topic"] = space, project, topic
		if id == "sensitive" {
			p["categories"] = []string{"health"}
		}
		r := call("retain", p).(receipt)
		if r.Status != "complete" {
			t.Fatal(r)
		}
		f.mu.Lock()
		tags := f.banks[r.BankID].docs[r.DocumentID].Tags
		f.mu.Unlock()
		if !slices.Contains(tags, visibilityTag(canonicalVisibility(v))) || project != "" && !slices.Contains(tags, projectTag(project)) || topic != "" && !slices.Contains(tags, topicTag(topic)) {
			t.Fatal(id, tags)
		}
	}
	write("one", "", "atlas", "plan", "shared")
	write("two", "main", "atlas", "other", "shared")
	write("secret", "", "atlas", "plan", "private")
	write("elsewhere", "", "beta", "plan", "shared")
	write("global", "", "", "", "shared")
	write("global-topic", "", "", "plan", "shared")
	write("hidden", "", "", "", "owner_only")
	write("sensitive", "", "atlas", "plan", "shared")
	write("red", "red", "atlas", "plan", "shared_with_workers")
	write("red-secret", "red", "atlas", "plan", "assistant_only")
	read := func(space, project, topic, v string, want ...string) {
		t.Helper()
		p := rpcParams(entriesV2Params(space, nil, "planning"))
		p["project"], p["topic"], p["visibility"], p["include_assistant_only"] = project, topic, v, true
		raw, err := json.Marshal(call("entries", p))
		if err != nil {
			t.Fatal(err)
		}
		var page struct {
			Entries []struct{ Text, Project, Topic, Space, Visibility string }
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		if space == "" {
			space = "main"
		}
		var got []string
		for _, r := range page.Entries {
			if r.Space != space || r.Visibility != "shared" && (v != "private" || r.Visibility != "private") || r.Project != project && !strings.HasPrefix(r.Text, "global") && project != "" || topic != "" && r.Topic != topic {
				t.Fatal(string(raw))
			}
			got = append(got, r.Text)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%s/%s/%s/%s got %v want %v", space, project, topic, v, got, want)
		}
	}
	read("", "atlas", "", "shared", "global", "global-topic", "one", "two")
	read("main", "atlas", "plan", "shared", "global-topic", "one")
	f.mu.Lock()
	groups := string(f.recallBodies[len(f.recallBodies)-1]["tag_groups"])
	f.mu.Unlock()
	for _, tag := range []string{projectTag("atlas"), topicTag("plan"), visibilityTag("shared"), visibilityTag("shared_with_workers"), documentTag(sourceRef{ID: "global-topic"}.documentID())} {
		if !strings.Contains(groups, tag) {
			t.Fatal(tag, groups)
		}
	}
	for _, tag := range []string{projectTag("beta"), visibilityTag("private"), visibilityTag("owner_only"), visibilityTag("assistant_only"), documentTag(sourceRef{ID: "hidden"}.documentID())} {
		if strings.Contains(groups, tag) {
			t.Fatal(tag, groups)
		}
	}
	read("", "atlas", "plan", "private", "one", "secret", "sensitive")
	read("", "atlas", "", "private", "one", "secret", "sensitive", "two")
	read("", "", "", "shared", "global", "global-topic")
	read("red", "atlas", "", "shared", "red")
	read("red", "atlas", "", "private", "red", "red-secret")
	read("blue", "atlas", "", "shared")
}

func TestFourLabelLegacyLedger(t *testing.T) {
	f, e := newFake(t)
	for _, v := range []string{"assistant_only", "owner_only", "shared_with_workers"} {
		p := fixtureGlobalRetain(v, v, v)
		p.Topic = "atlas"
		retainComplete(t, e, p)
	}
	other := fixtureGlobalRetain("other", "other", "shared_with_workers")
	other.Topic = "beta"
	retainComplete(t, e, other)
	retainComplete(t, e, fixtureGlobalRetain("project:beta", "beta", "shared_with_workers"))
	retainComplete(t, e, fixtureGlobalRetain("shared:global", "global", "shared_with_workers"))
	restarted := *e
	env := entriesV2Params("", []string{"atlas"}, "planning")
	env.Scope, env.Project, env.Visibility = "worker", "atlas", "shared"
	check := func(want ...string) {
		t.Helper()
		page, err := restarted.answerEntries(t.Context(), env)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, entry := range page.Entries {
			got = append(got, entry.Text)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatal(got, want)
		}
	}
	check("global", "shared_with_workers")
	f.mu.Lock()
	groups := string(f.recallBodies[len(f.recallBodies)-1]["tag_groups"])
	f.mu.Unlock()
	if !strings.Contains(groups, documentTag(sourceRef{ID: "shared_with_workers"}.documentID())) || strings.Contains(groups, documentTag(other.Source.documentID())) {
		t.Fatal(groups)
	}
	env.Scope, env.Visibility = "owner", "private"
	check("assistant_only", "owner_only", "shared_with_workers")
	p := fixtureGlobalRetain("assistant_only", "assistant_only", "private")
	p.Project = "atlas"
	raw, _ := json.Marshal(rpcParams(p))
	if _, err := restarted.handleMemory(t.Context(), "retain", raw); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	n := f.submissions
	f.mu.Unlock()
	if n != 6 {
		t.Fatal(n)
	}
	p.Source.Revision++
	p.OperationID = "updated"
	raw, _ = json.Marshal(rpcParams(p))
	if _, err := restarted.handleMemory(t.Context(), "retain", raw); err != nil {
		t.Fatal(err)
	}
	check("assistant_only", "owner_only", "shared_with_workers")
	env.Scope, env.Visibility = "worker", "shared"
	check("global", "shared_with_workers")
}

func TestFourLabelConflictingGrants(t *testing.T) {
	f, e := newFake(t)
	for _, fields := range []map[string]any{
		{"scope": "worker", "visibility": "private"}, {"scope": "space:red", "visibility": "owner_only"}, {"scope": "guest:red", "visibility": "assistant_only"},
		{"space": "blue", "space_id": "red"}, {"visibility": nil}, {"visibility": "unknown"}, {"project": "alpha", "projects": []string{"beta"}},
	} {
		p := rpcParams(entriesV2Params("", nil, "planning"))
		p["include_assistant_only"] = true
		for k, v := range fields {
			p[k] = v
		}
		raw, _ := json.Marshal(p)
		if _, err := e.handleMemory(t.Context(), "entries", raw); err == nil {
			t.Fatal(fields)
		}
	}
	if len(f.calls) != 0 {
		t.Fatal(f.calls)
	}
}

func TestFourLabelLifecycle(t *testing.T) {
	_, e := newFake(t)
	p := fixtureGlobalRetain("async", "shared fact", "shared")
	p.Project, p.Topic, p.Async = "atlas", "plan", true
	params := rpcParams(p)
	params["space"] = "main"
	call := func(method string, fields map[string]any, allow bool) any {
		t.Helper()
		raw, _ := json.Marshal(fields)
		r, err := e.handleMemory(t.Context(), method, raw)
		if (err == nil) != allow {
			t.Fatal(method, r, err)
		}
		return r
	}
	if r := call("retain", params, true).(receipt); r.Status != "submitted" {
		t.Fatal(r)
	}
	params["scope"] = []scope{p.Scope}
	params["visibility"] = []string{"shared"}
	params["project"] = "beta"
	call("receipt", params, false)
	params["project"] = "atlas"
	if r := call("receipt", params, true).(receipt); r.Status != "complete" {
		t.Fatal(r)
	}
	params["scope"], params["visibility"] = "worker", "shared"
	params["limit"], params["query"] = 5, "planning"
	for _, project := range []string{"beta", "atlas"} {
		params["project"] = project
		r := call("recall", params, true).(recallResult)
		if project == "beta" && len(r.Candidates) != 0 || project == "atlas" && (len(r.Candidates) != 1 || r.Candidates[0].Project != project || r.Candidates[0].Topic != "plan") {
			t.Fatal(r)
		}
	}
	params["scope"], params["purge_id"] = p.Scope, "purge-async"
	params["project"] = "beta"
	call("forget", params, false)
	params["project"] = "atlas"
	call("forget", params, true)
}

func TestFourLabelObservationLineage(t *testing.T) {
	_, e := newFake(t)
	env := entriesV2Params("", nil, "planning")
	env.Scope, env.Visibility, env.Project = "worker", "shared", "atlas"
	a, err := e.entriesAccess(env)
	if err != nil {
		t.Fatal(err)
	}
	b := bank{state: bankState{Documents: map[string]documentRecord{}}}
	facts := map[string]providerMemory{}
	obs := providerMemory{ID: "summary", Text: "summary", Type: "observation"}
	for _, row := range []struct{ id, project, v string }{
		{"first", "atlas", "shared"}, {"second", "atlas", "shared"}, {"other", "beta", "shared"}, {"hidden", "atlas", "private"}, {"global", "", "shared"},
	} {
		d := documentRecord{Project: row.project, Topic: "plan", Source: sourceRef{ID: row.id, Revision: 1}, Scope: scope{"global", "main"}, Visibility: row.v}
		id := d.Source.documentID()
		b.state.Documents[id] = d
		facts[row.id] = providerMemory{ID: row.id, Type: "world", DocumentID: id, Tags: d.tags(), Metadata: d.metadata()}
		obs.Tags = append(obs.Tags, d.tags()...)
	}
	for _, id := range []string{"second", "other", "hidden", "global"} {
		obs.SourceFacts = []string{"first", id}
		if _, ok := b.candidate(a, obs, facts); ok != (id == "second") {
			t.Fatal(id, ok)
		}
	}
	forged := facts["first"]
	forged.Tags = slices.DeleteFunc(forged.Tags, func(tag string) bool { return tag == projectTag("atlas") })
	if _, ok := b.factDocument(a, forged); ok {
		t.Fatal("missing project tag accepted")
	}
}

func TestFourLabelHostRPC(t *testing.T) {
	f, e := newFake(t)
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program(e.client.http)), func(p *wire.InitializeParams) {
		p.Config, _ = json.Marshal(e.cfg)
		p.Extension.DataDir = e.dir
	})
	for _, row := range []struct{ id, project, v string }{
		{"shared:rule", "", "shared_with_workers"}, {"project:atlas", "atlas", "shared"}, {"project:beta", "", "shared"}, {"note", "atlas", "owner_only"},
	} {
		p := rpcParams(fixtureGlobalRetain(row.id, row.id, row.v))
		p["space"], p["project"], p["topic"] = "main", row.project, "plan"
		var r receipt
		if err := h.Call("memory.retain", p, &r); err != nil || r.Status != "complete" {
			t.Fatal(row, r, err)
		}
	}
	// Give both pages the same ranking. The fake otherwise iterates a map,
	// which can legitimately invalidate the cursor between requests.
	f.mu.Lock()
	for _, bank := range f.banks {
		for id := range bank.units {
			f.recallOrder = append(f.recallOrder, id)
		}
	}
	slices.Sort(f.recallOrder)
	f.mu.Unlock()
	bad := rpcParams(fixtureGlobalRetain("project:beta", "bad", "shared"))
	bad["project"] = "atlas"
	if err := h.Call("memory.retain", bad, &receipt{}); err == nil {
		t.Fatal("conflicting project accepted")
	}
	for _, grant := range []struct {
		scope, v string
		want     []string
	}{
		{"worker", "shared", []string{"project:atlas", "shared:rule"}},
		{"owner", "private", []string{"note", "project:atlas"}},
	} {
		p := rpcParams(entriesV2Params("", []string{"atlas"}, "planning"))
		p["scope"], p["project"], p["topic"], p["visibility"] = grant.scope, "atlas", "plan", grant.v
		p["limit"] = 1
		var got []string
		for range 2 {
			var page struct {
				Entries []struct{ Text, Project, Space, Topic, Visibility string }
				After   string
			}
			if err := h.Call("memory.entries", p, &page); err != nil || len(page.Entries) != 1 {
				t.Fatal(err, page)
			}
			r := page.Entries[0]
			if r.Space != "main" || r.Topic != "plan" || (r.Visibility == "private") != (r.Text == "note") || (r.Project == "atlas") != (r.Text != "shared:rule") {
				t.Fatal(r)
			}
			got = append(got, r.Text)
			p["after"] = page.After
		}
		slices.Sort(got)
		if !slices.Equal(got, grant.want) {
			t.Fatal(got)
		}
	}
}

func TestRememberProjectRevision(t *testing.T) {
	for _, v := range []string{"private", "shared"} {
		t.Run(v, func(t *testing.T) {
			_, e := newFake(t)
			id := "remember-note"
			if v == "shared" {
				id = "shared:body:note"
			}
			p := fixtureGlobalRetain(id, "A planning note", v)
			p.fromRPC = true
			retainComplete(t, e, p)
			q := p
			q.Source.Revision, q.OperationID, q.Project = 2, "relink", "atlas"
			if v == "shared" {
				q.Scope = scope{"project", "atlas"}
			}
			retainComplete(t, e, q)
			retainComplete(t, e, q)
			if _, err := e.retain(t.Context(), p); err != errConflict {
				t.Fatalf("stale revision: %v", err)
			}
			for _, project := range []string{"atlas", "beta"} {
				env := entriesV2Params("", []string{project}, "planning")
				env.Project, env.Visibility, env.Scope = project, audience(v), "owner"
				if v == "shared" {
					env.Scope = "worker"
				}
				page, err := e.answerEntries(t.Context(), env)
				if err != nil || (project == "atlas" && len(page.Entries) != 1) || (project == "beta" && len(page.Entries) != 0) {
					t.Fatalf("project %s: %+v %v", project, page, err)
				}
			}
			q.Visibility, q.OperationID, q.Source.Revision = map[string]string{"private": "shared", "shared": "private"}[v], "change-visibility", 3
			if _, err := e.retain(t.Context(), q); err != errConflict {
				t.Fatalf("visibility changed: %v", err)
			}
		})
	}
}

func TestSharedSummaryRetiresPrivateAfterCommit(t *testing.T) {
	f, e := newFake(t)
	old := fixtureGlobalRetain("project:atlas", "Old planning summary", "assistant_only")
	old.Source.Segment = "legacy"
	retainComplete(t, e, old)
	check := func(want string) {
		t.Helper()
		env := entriesV2Params("", nil, "planning")
		env.Scope, env.Visibility = "owner", "private"
		page, err := e.answerEntries(t.Context(), env)
		if err != nil || len(page.Entries) != 1 || page.Entries[0].Text != want {
			t.Fatalf("want only %q, got %+v %v", want, page, err)
		}
	}
	next := fixtureGlobalRetain(old.Source.ID, "New planning summary", "shared")
	next.Scope, next.Project, next.Source.Segment, next.Source.Revision = scope{"project", "atlas"}, "atlas", "shared", 2
	next.Async, next.OperationID = true, "publish"
	f.pauseRetain = true
	r, err := e.retain(t.Context(), next)
	if err != nil || r.Status != "submitted" {
		t.Fatalf("%+v %v", r, err)
	}
	check(old.Content)
	f.mu.Lock()
	f.pauseRetain = false
	f.mu.Unlock()
	r, err = e.operationReceipt(t.Context(), receiptRequest{access: access{partition: next.partition, Scopes: []scope{next.Scope}, Visibility: []string{next.Visibility}}, OperationID: next.OperationID})
	mustComplete(t, r, err)
	check(next.Content)
	retainComplete(t, e, old)
	check(next.Content)
	f.mu.Lock()
	defer f.mu.Unlock()
	var groups []struct {
		Not struct{ Tags []string } `json:"not"`
	}
	if err := json.Unmarshal(f.recallBodies[len(f.recallBodies)-1]["tag_groups"], &groups); err != nil {
		t.Fatal(err)
	}
	for _, group := range groups {
		if slices.Contains(group.Not.Tags, sourceTag(next.Source.ID, "")) {
			t.Fatal("shared summary excluded with private predecessor")
		}
	}
}

func TestCommittedRetainSemanticReplay(t *testing.T) {
	f, e := newFake(t)
	old := fixtureGlobalRetain("chat:sample", "unchanged text", "assistant_only")
	old.Source.Revision = 813
	old.Source.Segment = "day"
	old.Timestamp = "2026-12-01T00:00:00Z"
	first := retainComplete(t, e, old)
	p := old
	p.Visibility, p.Context, p.fromRPC, p.Async = "private", "Chat segment", true, true
	f.mu.Lock()
	calls := len(f.calls)
	f.mu.Unlock()
	for _, key := range []string{old.OperationID, "current", "current"} {
		p.OperationID = key
		r, err := e.retain(t.Context(), p)
		mustComplete(t, r, err)
		if r.OperationID != key || r.DocumentID != first.DocumentID || r.Revision != 813 {
			t.Fatal(r)
		}
	}
	for name, change := range map[string]func(*retainRequest){
		"content":    func(q *retainRequest) { q.Content += "!" },
		"project":    func(q *retainRequest) { q.Project = "other" },
		"topic":      func(q *retainRequest) { q.Topic = "other" },
		"visibility": func(q *retainRequest) { q.Visibility = "shared" },
		"categories": func(q *retainRequest) { q.Categories = []string{"health"} },
		"scope":      func(q *retainRequest) { q.Scope = scope{"project", "other"} },
	} {
		q := p
		q.OperationID = "reject-" + name
		change(&q)
		if _, err := e.retain(t.Context(), q); err != errConflict {
			t.Fatalf("%s: %v", name, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != calls || f.submissions != 1 {
		t.Fatal("replay reached provider")
	}
}
