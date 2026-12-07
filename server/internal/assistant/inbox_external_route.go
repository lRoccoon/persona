package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

type externalTarget = w.ExternalInboxTarget
type externalDelivery = w.ExternalInboxDelivery
type externalPlan = w.ExternalInboxPlan
type externalSelection = taskapp.ExternalSelection
type externalCandidate = taskapp.ExternalCandidate

// This is the complete candidate record sent to the triage model.
type externalCandidateBrief struct {
	externalTarget
	Title  string `json:"title"`
	Scope  string `json:"scope"`
	Status string `json:"status"`
}

type externalTriageInput struct {
	Candidates []externalCandidateBrief `json:"candidates"`
	Summaries  []string                 `json:"summaries"`
}

type externalVerdict struct {
	Disposition string           `json:"disposition"`
	Owner       *externalTarget  `json:"action_owner,omitempty"`
	FYI         []externalTarget `json:"fyi,omitempty"`
}

type externalInboxTriager func(context.Context, externalTriageInput) ([]externalVerdict, error)

func selectExternalCandidates(work w.ExternalInboxWork, config w.ExternalRoutingConfiguration,
	brief func(externalTarget) (externalCandidateBrief, bool)) (externalSelection, error) {
	return taskapp.SelectExternalCandidates(work, config, func(target externalTarget) (string, string, string, bool) {
		if brief == nil {
			return "", "", "", false
		}
		b, ok := brief(target)
		return b.Title, b.Scope, b.Status, ok
	})
}

func deterministicExternalPlan(work w.ExternalInboxWork, sel externalSelection, tier string) (externalPlan, bool) {
	return taskapp.DeterministicExternalPlan(work, sel, tier, TierFYI)
}

func externalPlanFromVerdict(work w.ExternalInboxWork, sel externalSelection, v externalVerdict) (externalPlan, error) {
	return taskapp.ExternalPlanFromVerdict(work, sel, v.Disposition, v.Owner, v.FYI)
}

var errExternalVerdict = taskapp.ErrExternalVerdict
