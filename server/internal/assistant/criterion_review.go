package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// criterionView uses dated provider facts without rewriting the checked revision or its author.
func criterionView(t Todo, c db.TodoCriterion) db.TodoCriterion {
	proofAt := c.EvidenceAt
	if proofAt == nil {
		proofAt = c.At
	}
	c.Artifacts = artifactViews(t, c.Artifacts, proofAt)
	if c.State == "met" && slices.ContainsFunc(c.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale }) {
		c.State = "pending"
	}
	return c
}

// artifactViews shares dated provider observations across formal criteria and task goals.
func artifactViews(t Todo, artifacts []assistantwire.CriterionArtifact, proofAt *time.Time) []assistantwire.CriterionArtifact {
	artifacts = slices.Clone(artifacts)
	facts := slices.Clone(t.OtherPRs)
	if t.PRStatus != nil {
		facts = append(facts, *t.PRStatus)
	}
	for i := range artifacts {
		a := &artifacts[i]
		// Expiry requires a pinned revision and provider evidence, never an old claim flag.
		a.Stale = false

		for _, observation := range t.criterionObservations {
			if observation.Kind != a.Kind || triageNormalizePRURL(observation.URL) != triageNormalizePRURL(a.URL) || a.Kind == assistantwire.CriterionArtifactKindDeploy && observation.HeadOid != a.HeadOid {
				continue
			}
			observedAt, _ := time.Parse(time.RFC3339Nano, observation.ObservedAt)
			// An Inbox event older than this criterion's own recheck is history, not a new version change.
			if proofAt != nil && observedAt.Before(*proofAt) {
				continue
			}
			prior, _ := time.Parse(time.RFC3339Nano, a.ObservedAt)
			if observedAt.Before(prior) {
				continue
			}
			a.CurrentHeadOid, a.CurrentBuild, a.ObservedAt, a.ObservedState, a.VersionChangedAt = observation.CurrentHeadOid, observation.CurrentBuild, observation.ObservedAt, observation.ObservedState, observation.VersionChangedAt
			changedAt, _ := time.Parse(time.RFC3339Nano, observation.VersionChangedAt)
			a.Stale = a.Kind == assistantwire.CriterionArtifactKindPr && a.ObservedState != "merged" && a.HeadOid != "" && (a.CurrentHeadOid != "" && a.HeadOid != a.CurrentHeadOid || proofAt != nil && changedAt.After(*proofAt))
		}
		if a.Kind == assistantwire.CriterionArtifactKindDeploy {
			// A build identity is not proof that a checked change was removed.
			a.Stale = a.HeadOid != "" && a.ObservedState == "not_in"
		}
		if a.Kind != assistantwire.CriterionArtifactKindPr {
			continue
		}
		for _, f := range facts {
			if triageNormalizePRURL(f.URL) != triageNormalizePRURL(a.URL) {
				continue
			}
			prior, _ := time.Parse(time.RFC3339Nano, a.ObservedAt)
			if f.CheckedAt.Before(prior) {
				continue
			}
			if a.ObservedState == "merged" && f.State != "merged" {
				continue
			}
			a.CurrentHeadOid, a.ObservedAt = f.HeadOID, f.CheckedAt.UTC().Format(time.RFC3339Nano)
			a.ObservedState = "review"
			if f.State == "merged" || f.State == "closed" {
				a.ObservedState = assistantwire.CriterionObservedState(f.State)
			} else if f.Conflicts {
				a.ObservedState = "conflicts"
			}
			if f.State != "merged" && a.HeadOid != "" && f.HeadOID != "" && a.HeadOid != f.HeadOID {
				a.Stale = true
			}
		}
		// A forge-confirmed merge is terminal; later head observations cannot revoke it.
		if a.Kind == assistantwire.CriterionArtifactKindPr && a.ObservedState == "merged" {
			a.Stale = false
		}
	}
	return artifacts
}

func projectCriterionReviews(t *Todo) {
	if t.Supervision == nil {
		return
	}
	for i, c := range t.Supervision.Criteria {
		t.Supervision.Criteria[i] = criterionView(*t, c)
	}
}

// observeCriterionPR adds reference facts without changing delivery roles or the supervision activity clock.
func (s *Service) observeCriterionPR(ctx context.Context, id string, status TodoPRStatus) {
	task, ok := s.todoNow(id)
	if !ok || !slices.ContainsFunc(criterionPRs(task), func(u string) bool { return triageNormalizePRURL(u) == triageNormalizePRURL(status.URL) }) {
		return
	}
	state := assistantwire.CriterionObservedStateReview
	if status.State == "merged" || status.State == "closed" {
		state = assistantwire.CriterionObservedState(status.State)
	} else if status.Conflicts {
		state = "conflicts"
	}
	observation := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: status.URL, CurrentHeadOid: status.HeadOID, ObservedAt: status.CheckedAt.UTC().Format(time.RFC3339Nano), ObservedState: state}
	if err := s.recordCriterionObservation(ctx, id, observation); err != nil {
		s.logf("task %s: criterion observation: %v", id, err)
	}
}

func criterionPRs(t Todo) []string {
	var urls []string
	observed := map[string]string{}
	if t.Supervision == nil {
		return urls
	}
	for _, c := range t.Supervision.Criteria {
		for _, a := range criterionView(t, c).Artifacts {
			if a.Kind == assistantwire.CriterionArtifactKindPr && !slices.Contains(urls, a.URL) {
				urls = append(urls, a.URL)
				observed[a.URL] = a.ObservedAt
			}
		}
	}
	// Goal-only tasks register products on their review rather than a formal criterion ledger.
	if n := len(t.Supervision.Reviews); n > 0 {
		for _, check := range t.Supervision.Reviews[n-1].Checks {
			for _, a := range artifactViews(t, check.Artifacts, &t.Supervision.Reviews[n-1].At) {
				if a.Kind == assistantwire.CriterionArtifactKindPr && !slices.Contains(urls, a.URL) {
					urls = append(urls, a.URL)
					observed[a.URL] = a.ObservedAt
				}
			}
		}
	}
	slices.SortStableFunc(urls, func(a, b string) int { return strings.Compare(observed[a], observed[b]) })
	return urls
}

func (s *Service) refreshServingCriterionBuilds(ctx context.Context) {
	reader, ok := s.hub.(interface {
		ServingBuild(context.Context) (string, error)
	})
	if !ok {
		return
	}
	build, err := reader.ServingBuild(ctx)
	if err != nil || build == "" {
		return
	}
	hub, err := s.runningHubCommit(ctx)
	if err != nil {
		return
	}
	s.observeCriterionDeployment(ctx, build, hub, time.Now().UTC())
}

// Legacy callers can report identity without claiming commit containment.
func (s *Service) observeCriterionBuild(ctx context.Context, build string, at time.Time) {
	s.observeCriterionDeployment(ctx, build, "", at)
}
