package taskworkspace

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func TestBackendWorkspaceCapabilityFieldsAreAdditive(t *testing.T) {
	legacy := []byte(`{"capability":"task_workspace_v1","start":true}`)
	var caps Capabilities
	if err := json.Unmarshal(legacy, &caps); err != nil || caps.Capability != Capability || !caps.Start ||
		caps.EmptyRepositories || caps.LocalGit {
		t.Fatal(caps, err)
	}
	encoded, err := json.Marshal(caps)
	if err != nil || string(encoded) != string(legacy) {
		t.Fatalf("legacy capability shape: %s, %v", encoded, err)
	}
}

func TestReadyLocalRepositoryMustMatchFrozenSource(t *testing.T) {
	local := &repositorywire.LocalCheckout{CommonDir: "/example/repository/.git", Commit: strings.Repeat("a", 40)}
	repo := repositorywire.PreparationRepository{RepoID: "local", Local: local}
	record := Record{
		State: "ready",
		Plan: workspacenaming.Plan{
			Source:       workspacenaming.Source{Repositories: repositorywire.PreparationSnapshot{Repositories: []repositorywire.PreparationRepository{repo}}},
			Repositories: []workspacenaming.RepositoryPlan{{RepoID: repo.RepoID, RelativePath: ".", AbsolutePath: "/example/workspace", TaskBranch: "task/example"}},
		},
		Repositories: []Instance{{
			RepoID: repo.RepoID, Input: repo, RelativePath: ".", Path: "/example/workspace", TaskBranch: "task/example",
			State: "ready", ResolvedCommit: local.Commit, CommonDir: local.CommonDir,
		}},
	}
	if err := ValidateReady(record); err != nil {
		t.Fatal(err)
	}
	record.Repositories[0].ResolvedCommit = strings.Repeat("b", 40)
	if err := ValidateReady(record); err == nil {
		t.Fatal("accepted an unrelated commit")
	}
	record.Repositories[0].ResolvedCommit = local.Commit
	record.Repositories[0].CommonDir = "/example/replacement/.git"
	if err := ValidateReady(record); err == nil {
		t.Fatal("accepted a replacement Git directory")
	}
}

func TestValidateReadyHandlesTruncatedAndReorderedSourceRepositories(t *testing.T) {
	localA := &repositorywire.LocalCheckout{CommonDir: "/example/a/.git", Commit: strings.Repeat("a", 40)}
	localB := &repositorywire.LocalCheckout{CommonDir: "/example/b/.git", Commit: strings.Repeat("b", 40)}
	repoA := repositorywire.PreparationRepository{RepoID: "repo-a", Local: localA}
	repoB := repositorywire.PreparationRepository{RepoID: "repo-b", Local: localB}

	// Empty or shorter Source.Repositories.Repositories must return result_mismatch, never panic.
	truncated := Record{
		State:       "ready",
		OperationID: "op-1",
		Plan: workspacenaming.Plan{
			RootPath: "/example/ws",
			Repositories: []workspacenaming.RepositoryPlan{
				{RepoID: "repo-a", RelativePath: "a", AbsolutePath: "/example/ws/a", TaskBranch: "task/a"},
			},
		},
		Repositories: []Instance{{
			RepoID: "repo-a", Input: repoA, RelativePath: "a", Path: "/example/ws/a", TaskBranch: "task/a",
			State: "ready", ResolvedCommit: localA.Commit, CommonDir: localA.CommonDir,
		}},
	}
	if err := ValidateReady(truncated); err == nil || err.Error() != "task_workspace_result_mismatch" {
		t.Fatalf("truncated source repositories: got %v, want task_workspace_result_mismatch", err)
	}

	// Reordered Source.Repositories.Repositories with matching RepoIDs must succeed by RepoID lookup.
	reordered := Record{
		State:       "ready",
		OperationID: "op-2",
		Plan: workspacenaming.Plan{
			RootPath: "/example/ws",
			Source: workspacenaming.Source{
				Repositories: repositorywire.PreparationSnapshot{
					Repositories: []repositorywire.PreparationRepository{repoB, repoA},
				},
			},
			Repositories: []workspacenaming.RepositoryPlan{
				{RepoID: "repo-a", RelativePath: "a", AbsolutePath: "/example/ws/a", TaskBranch: "task/a"},
				{RepoID: "repo-b", RelativePath: "b", AbsolutePath: "/example/ws/b", TaskBranch: "task/b"},
			},
		},
		Repositories: []Instance{
			{
				RepoID: "repo-a", Input: repoA, RelativePath: "a", Path: "/example/ws/a", TaskBranch: "task/a",
				State: "ready", ResolvedCommit: localA.Commit, CommonDir: localA.CommonDir,
			},
			{
				RepoID: "repo-b", Input: repoB, RelativePath: "b", Path: "/example/ws/b", TaskBranch: "task/b",
				State: "ready", ResolvedCommit: localB.Commit, CommonDir: localB.CommonDir,
			},
		},
	}
	if err := ValidateReady(reordered); err != nil {
		t.Fatalf("reordered source repositories rejected: %v", err)
	}

	// Extra or duplicate source entries must be rejected with result_mismatch.
	extraSource := reordered
	extraSource.Plan.Source.Repositories.Repositories = []repositorywire.PreparationRepository{repoA, repoB, {RepoID: "repo-c"}}
	if err := ValidateReady(extraSource); err == nil || err.Error() != "task_workspace_result_mismatch" {
		t.Fatalf("extra source repository: got %v, want task_workspace_result_mismatch", err)
	}
}

// current_branch is additive: an older Node omits it and an older Manager
// ignores it, so a rolling upgrade keeps reading the same instance.
func TestInstanceCurrentBranchIsAdditive(t *testing.T) {
	var legacy Instance
	if err := json.Unmarshal([]byte(`{"repo_id":"web","task_branch":"persona/todo_example","current_head":"abc","dirty":false}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.CurrentBranch != "" || legacy.CurrentHead != "abc" {
		t.Fatalf("legacy instance: %+v", legacy)
	}
	if encoded, err := json.Marshal(legacy); err != nil || strings.Contains(string(encoded), "current_branch") {
		t.Fatalf("empty current_branch was encoded: %s, %v", encoded, err)
	}
	feature := Instance{RepoID: "web", TaskBranch: "persona/todo_example", CurrentBranch: "feat/example"}
	encoded, err := json.Marshal(feature)
	if err != nil || !strings.Contains(string(encoded), `"current_branch":"feat/example"`) {
		t.Fatalf("feature branch encoding: %s, %v", encoded, err)
	}
	var decoded Instance
	if err := json.Unmarshal(encoded, &decoded); err != nil || decoded.CurrentBranch != "feat/example" {
		t.Fatalf("feature branch round trip: %+v, %v", decoded, err)
	}
}
