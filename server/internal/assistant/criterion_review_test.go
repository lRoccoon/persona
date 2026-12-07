//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func seedCriterionEvidence(t *testing.T, s *Service, task Todo) Todo {
	t.Helper()
	at := time.Now().UTC().Add(-time.Minute)
	_, _, err := s.updateSupervision(context.Background(), task.ID, func(v *Supervision) bool {
		v.applyChecks(completeReviewChecks(task), at, "supervisor:conv1")
		v.Criteria[0].Artifacts = []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/example/demo/pull/12", HeadOid: "old-head"}}
		v.Criteria[1].Artifacts = []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "build-1"}}
		for i := range v.Criteria {
			v.Criteria[i].EvidenceAt = &at
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	return formatTodo(todoNow(s, task.ID))
}

func TestCriterionRevisionExpiresOnlyChangedEvidence(t *testing.T) {
	s, _, task := newSupervisedService(t)
	task = seedCriterionEvidence(t, s, task)
	s.observeCriterionPR(context.Background(), task.ID, TodoPRStatus{URL: task.Supervision.Criteria[0].Artifacts[0].URL, HeadOID: "new-head", State: "open", CheckedAt: time.Now().UTC()})
	changed := formatTodo(todoNow(s, task.ID))
	if !changed.Supervision.Criteria[0].Artifacts[0].Stale || changed.Supervision.Criteria[1].Artifacts[0].Stale {
		t.Fatal("expiry crossed criterion scope")
	}
	if changed.Supervision.Criteria[0].Artifacts[0].HeadOid != "old-head" {
		t.Fatal("observation rewrote checked head")
	}
	s.observeCriterionBuild(context.Background(), "build-2", time.Now().UTC())
	got := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[1]
	if got.Artifacts[0].Stale || got.Artifacts[0].Build != "build-1" || got.Artifacts[0].CurrentBuild != "build-2" {
		t.Fatalf("build identity alone invalidated proof: %+v", got)
	}
}

func TestCriterionObservationsDoNotRefreshProgress(t *testing.T) {
	s, _, task := newSupervisedService(t)
	task = seedCriterionEvidence(t, s, task)
	before := todoNow(s, task.ID).Supervision.UpdatedAt
	status := TodoPRStatus{URL: task.Supervision.Criteria[0].Artifacts[0].URL, HeadOID: "new-head", State: "open", CheckedAt: time.Now().UTC()}
	s.observeCriterionPR(context.Background(), task.ID, status)
	view := formatTodo(todoNow(s, task.ID))
	observedAt := view.Supervision.Criteria[0].Artifacts[0].ObservedAt
	status.CheckedAt = status.CheckedAt.Add(time.Second)
	s.observeCriterionPR(context.Background(), task.ID, status)
	after := todoNow(s, task.ID)
	if !after.Supervision.UpdatedAt.Equal(before) || after.Supervision.Criteria[0].Artifacts[0].CurrentHeadOid != "" {
		t.Fatal("an observation changed authored progress or persisted facts in the evidence claim")
	}
	if got := formatTodo(after).Supervision.Criteria[0].Artifacts[0].ObservedAt; got == observedAt {
		t.Fatal("unchanged successful observation did not refresh served read time")
	}
	status.HeadOID = "old-head"
	status.CheckedAt = status.CheckedAt.Add(time.Second)
	s.observeCriterionPR(context.Background(), task.ID, status)
	restored := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[0]
	if !restored.Artifacts[0].Stale {
		t.Fatal("restoring an old head bypassed recheck")
	}
}

func TestCriterionObservationsPersistSeparately(t *testing.T) {
	database := todoTestDB(t)
	s, f, task := newSupervisedServiceOn(t, database)
	task = seedCriterionEvidence(t, s, task)
	before := todoNow(s, task.ID).Supervision.UpdatedAt
	s.observeCriterionPR(context.Background(), task.ID, TodoPRStatus{URL: task.Supervision.Criteria[0].Artifacts[0].URL, HeadOID: "new-head", State: "open", CheckedAt: time.Now().UTC()})
	restarted := newServiceOn(t, f, database)
	if err := restarted.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw := todoNow(restarted, task.ID)
	if !raw.Supervision.UpdatedAt.Equal(before.Truncate(time.Microsecond)) || raw.Supervision.Criteria[0].Artifacts[0].HeadOid != "old-head" {
		t.Fatalf("observer changed authored evidence across restart: before=%s after=%s head=%s", before.Format(time.RFC3339Nano), raw.Supervision.UpdatedAt.Format(time.RFC3339Nano), raw.Supervision.Criteria[0].Artifacts[0].HeadOid)
	}
	if !formatTodo(raw).Supervision.Criteria[0].Artifacts[0].Stale {
		t.Fatal("restart lost provider freshness evidence")
	}
}

func TestCriterionMergedProofRemainsSatisfied(t *testing.T) {
	at := time.Now().UTC()
	for _, cached := range []bool{false, true} {
		t.Run(map[bool]string{false: "provider facts", true: "observation cache"}[cached], func(t *testing.T) {
			artifact := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/example/demo/pull/12", HeadOid: "checked-head", Stale: true}
			task := Todo{}
			if cached {
				task.criterionObservations = []assistantwire.CriterionArtifact{{Kind: artifact.Kind, URL: artifact.URL, CurrentHeadOid: "merge-head", ObservedState: "merged", ObservedAt: at.Format(time.RFC3339Nano), VersionChangedAt: at.Format(time.RFC3339Nano)}}
			} else {
				task.OtherPRs = []TodoPRStatus{{URL: artifact.URL, State: "merged", HeadOID: "merge-head", CheckedAt: at}}
			}
			proofAt := at.Add(-time.Hour)
			result := criterionView(task, db.TodoCriterion{State: "met", EvidenceAt: &proofAt, Artifacts: []assistantwire.CriterionArtifact{artifact}})
			if result.State != "met" || result.Artifacts[0].Stale {
				t.Fatalf("terminal merge invalidated checked proof: %+v", result)
			}
		})
	}
}

func TestCriterionReturnFreezeRejectsExpiredUnreturnedEvidence(t *testing.T) {
	s, _, task := newSupervisedService(t)
	task = seedCriterionEvidence(t, s, task)
	_, _, err := s.updateSupervision(context.Background(), task.ID, func(v *Supervision) bool {
		v.Criteria[1].ReturnPending = true
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	s.observeCriterionPR(context.Background(), task.ID, TodoPRStatus{URL: task.Supervision.Criteria[0].Artifacts[0].URL, HeadOID: "changed-head", State: "open", CheckedAt: time.Now().UTC()})
	before := todoNow(s, task.ID)
	if before.Supervision.Criteria[0].Artifacts[0].Stale || criterionView(before, before.Supervision.Criteria[0]).State != "pending" {
		t.Fatal("fixture must have only read-time expiry")
	}
	raw, _ := json.Marshal(map[string]any{"todo_id": task.ID, "verdict": reviewAccepted, "user_check": true, "note": "Verify returned criterion", "checks": completeReviewChecks(before)})
	_, err = s.toolTaskReview(context.Background(), "conv1", raw)
	if err == nil {
		t.Fatal("accepted expired non-returned evidence during scoped rework")
	}
	if !strings.Contains(err.Error(), "accepted:") {
		t.Fatalf("unexpected refusal: %v", err)
	}
	after := todoNow(s, task.ID)
	if len(after.Supervision.Reviews) != len(before.Supervision.Reviews) || after.Supervision.State != before.Supervision.State {
		t.Fatal("refused review changed task state")
	}
}
