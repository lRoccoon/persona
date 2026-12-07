//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCriterionDeployProofUsesCommitContainment(t *testing.T) {
	for _, tc := range []struct {
		name, pin, manifest string
		contains            map[string]bool
		want                assistantwire.CriterionObservedState
		stale               bool
	}{
		{"new build retains checked commit", mergeSHA, mergeSHA + " retained change", nil, "included", false},
		{"provider confirms removal", mergeSHA, "", map[string]bool{newHub: false}, "not_in", true},
		{"truncated manifest alone cannot prove removal", mergeSHA, "", nil, "unknown", false},
		{"legacy build without commit is unverified", "", "", nil, "unknown", false},
		{"stale manifest cannot prove inclusion", mergeSHA, mergeSHA + " retained change", nil, "unknown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, task := newSupervisedService(t)
			task = seedCriterionEvidence(t, s, task)
			_, _, err := s.updateSupervision(context.Background(), task.ID, func(v *Supervision) bool {
				v.Criteria[1].Artifacts[0].HeadOid = tc.pin
				return true
			})
			if err != nil {
				t.Fatal(err)
			}
			head := newHub
			if tc.name == "stale manifest cannot prove inclusion" {
				head = oldHub
			}
			writeDeployed(t, s, head, tc.manifest)
			forge := &fakeForge{sha: mergeSHA, contains: tc.contains}
			s.deploy.forge = forge
			s.observeCriterionDeployment(context.Background(), "new-build", newHub, time.Now().UTC())
			raw := todoNow(s, task.ID)
			got := formatTodo(raw).Supervision.Criteria[1]
			artifact := got.Artifacts[0]
			if artifact.Stale != tc.stale || artifact.ObservedState != tc.want || artifact.Build != "build-1" || artifact.CurrentBuild != "new-build" {
				t.Fatalf("proof: %+v", artifact)
			}
			if raw.Supervision.Criteria[1].State != "met" {
				t.Fatal("provider projection overwrote supervisor claim")
			}
			if (got.State == "pending") != tc.stale {
				t.Fatalf("criterion: %+v", got)
			}
			if tc.want == "included" && forge.compareCalls != 0 {
				t.Fatal("trusted receipt unnecessarily queried forge")
			}

			if tc.stale {
				writeDeployed(t, s, newHub, mergeSHA+" restored change")
				s.observeCriterionDeployment(context.Background(), "another-build", newHub, time.Now().UTC().Add(time.Second))
				restored := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[1]
				if restored.State != "met" || restored.Artifacts[0].Stale {
					t.Fatalf("restored containment still expired: %+v", restored)
				}
			}
		})
	}
}

func TestCriterionUnchangedDeploymentObservationRefreshesOnlyMatchingHead(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx := context.Background()
	const other = "dddddddddddddddddddddddddddddddddddddddd"
	start := time.Now().UTC().Add(-time.Minute)
	proofAt := start.Add(-time.Minute)
	_, _, err := s.updateSupervision(ctx, task.ID, func(v *Supervision) bool {
		if len(v.Criteria) < 2 {
			t.Fatalf("expected two criteria, got %d", len(v.Criteria))
		}
		for i, head := range []string{mergeSHA, other} {
			v.Criteria[i].Artifacts = []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, HeadOid: head}}
			v.Criteria[i].EvidenceAt = &proofAt
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	observations := []assistantwire.CriterionArtifact{
		{Kind: assistantwire.CriterionArtifactKindDeploy, HeadOid: mergeSHA, Build: "build-a", CurrentBuild: "current-a", ObservedState: "included", ObservedAt: start.Format(time.RFC3339Nano)},
		{Kind: assistantwire.CriterionArtifactKindDeploy, HeadOid: other, Build: "build-b", CurrentBuild: "current-b", ObservedState: "included", ObservedAt: start.Add(time.Second).Format(time.RFC3339Nano)},
	}
	for _, observation := range observations {
		if err := s.recordCriterionObservation(ctx, task.ID, observation); err != nil {
			t.Fatal(err)
		}
	}
	repeated := observations[1]
	repeated.ObservedAt = start.Add(2 * time.Second).Format(time.RFC3339Nano)
	if err := s.recordCriterionObservation(ctx, task.ID, repeated); err != nil {
		t.Fatal(err)
	}

	wantServed := map[string]string{mergeSHA: observations[0].ObservedAt, other: repeated.ObservedAt}
	for _, row := range todoNow(s, task.ID).criterionObservations {
		if row.ObservedAt != wantServed[row.HeadOid] {
			t.Fatalf("served observation for %s has time %s, want %s", row.HeadOid, row.ObservedAt, wantServed[row.HeadOid])
		}
	}
	for _, criterion := range formatTodo(todoNow(s, task.ID)).Supervision.Criteria {
		if len(criterion.Artifacts) != 1 {
			t.Fatalf("expected one deploy artifact, got %+v", criterion.Artifacts)
		}
		artifact := criterion.Artifacts[0]
		if artifact.ObservedAt != wantServed[artifact.HeadOid] {
			t.Fatalf("projected artifact for %s has time %s, want %s", artifact.HeadOid, artifact.ObservedAt, wantServed[artifact.HeadOid])
		}
	}
	persisted, err := s.criterionObservationRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantPersisted := map[string]string{mergeSHA: observations[0].ObservedAt, other: observations[1].ObservedAt}
	for _, row := range persisted[task.ID] {
		if row.ObservedAt != wantPersisted[row.HeadOid] {
			t.Fatalf("unchanged observation wrote time for %s: got %s, want %s", row.HeadOid, row.ObservedAt, wantPersisted[row.HeadOid])
		}
	}
}

func TestCriterionDeploymentObservationsArePerCommit(t *testing.T) {
	s, _, task := newSupervisedService(t)
	task = seedCriterionEvidence(t, s, task)
	const other = "dddddddddddddddddddddddddddddddddddddddd"
	_, _, err := s.updateSupervision(context.Background(), task.ID, func(v *Supervision) bool {
		v.Criteria[0].Artifacts = []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, HeadOid: mergeSHA, Build: "old"}}
		v.Criteria[1].Artifacts = []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, HeadOid: other, Build: "old"}}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	writeDeployed(t, s, newHub, mergeSHA+" retained change")
	s.deploy.forge = &fakeForge{sha: other, contains: map[string]bool{newHub: false}}
	s.observeCriterionDeployment(context.Background(), "new", newHub, time.Now().UTC())
	got := formatTodo(todoNow(s, task.ID)).Supervision.Criteria
	if got[0].Artifacts[0].Stale || !got[1].Artifacts[0].Stale {
		t.Fatalf("observations crossed commit scope: %+v", got)
	}
}
