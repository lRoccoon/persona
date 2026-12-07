package inboxview

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ExtractTerminalEntityState extracts a concrete external entity reference and terminal state
// strictly from explicit structured connector signals (threadState or explicit state tags).
// Container-only references (Item.ID == ""), explicitly open entities, and read-only DoneRead
// markers never produce a terminal entity state.
func ExtractTerminalEntityState(
	path []assistantwire.ExternalRef,
	threadState string,
	tags []connector.Tag,
) (assistantwire.ExternalRef, assistantwire.ExternalEntityState, bool) {
	if len(path) == 0 || path[0].Item.ID == "" {
		return assistantwire.ExternalRef{}, "", false
	}
	ref := path[0]
	if ts := strings.ToLower(strings.TrimSpace(threadState)); ts != "" {
		if ts == string(assistantwire.ExternalEntityOpen) {
			return assistantwire.ExternalRef{}, "", false
		}
		if st, ok := parseTerminalEntityState(ts); ok {
			return ref, st, true
		}
	}
	for _, key := range [...]string{"entity_state", "thread_state", "state"} {
		val := strings.ToLower(strings.TrimSpace(ThingTag(tags, key)))
		if val == "" {
			continue
		}
		if val == string(assistantwire.ExternalEntityOpen) {
			return assistantwire.ExternalRef{}, "", false
		}
		if st, ok := parseTerminalEntityState(val); ok {
			return ref, st, true
		}
	}
	return assistantwire.ExternalRef{}, "", false
}

func parseTerminalEntityState(raw string) (assistantwire.ExternalEntityState, bool) {
	switch raw {
	case "merged":
		return assistantwire.ExternalEntityMerged, true
	case "closed":
		return assistantwire.ExternalEntityClosed, true
	case "resolved":
		return assistantwire.ExternalEntityResolved, true
	case "approved":
		return assistantwire.ExternalEntityApproved, true
	case "completed", "done":
		return assistantwire.ExternalEntityCompleted, true
	default:
		return "", false
	}
}

// CanonicalEntityKey returns a stable deduplication key for a concrete external entity reference.
func CanonicalEntityKey(ref assistantwire.ExternalRef) string {
	norm := normalizeEntityRef(ref)
	return strings.ToLower(string(norm.Provider)) + "|" +
		strings.ToLower(string(norm.Channel)) + "|" +
		strings.ToLower(string(norm.Container.Kind)) + ":" + strings.ToLower(string(norm.Container.ID)) + "|" +
		strings.ToLower(string(canonicalEntityItemKind(norm.Provider, norm.Item.Kind))) + ":" + strings.ToLower(string(norm.Item.ID))
}

func normalizeEntityRef(ref assistantwire.ExternalRef) assistantwire.ExternalRef {
	if path, err := externalbindingadapt.Path(ref); err == nil && len(path) > 0 {
		return path[0]
	}
	return ref
}

// EntityStateLabel returns the localized display word for a terminal ExternalEntityState.
func EntityStateLabel(lang i18n.Lang, state assistantwire.ExternalEntityState) string {
	switch state {
	case assistantwire.ExternalEntityMerged:
		return i18n.T(lang, "assistant-inbox.entity_state_merged")
	case assistantwire.ExternalEntityClosed:
		return i18n.T(lang, "assistant-inbox.entity_state_closed")
	case assistantwire.ExternalEntityResolved:
		return i18n.T(lang, "assistant-inbox.entity_state_resolved")
	case assistantwire.ExternalEntityApproved:
		return i18n.T(lang, "assistant-inbox.entity_state_approved")
	case assistantwire.ExternalEntityCompleted:
		return i18n.T(lang, "assistant-inbox.entity_state_completed")
	default:
		return ""
	}
}

// EntitySupersededReason formats the localized reason stored on a superseded sibling card.
func EntitySupersededReason(lang i18n.Lang, state assistantwire.ExternalEntityState) string {
	return i18n.T(lang, "assistant-inbox.entity_superseded_reason", i18n.Args{
		"state": EntityStateLabel(lang, state),
	})
}

// EntitySupersededChainText returns the localized chain text for a superseded sibling card.
func EntitySupersededChainText(lang i18n.Lang) string {
	return i18n.T(lang, "assistant-inbox_chain.done_superseded")
}

// EntityTerminalChainText formats the localized chain text for waking an external-entity wait.
func EntityTerminalChainText(lang i18n.Lang, state assistantwire.ExternalEntityState) string {
	return i18n.T(lang, "assistant-inbox_chain.entity_event_terminal", i18n.Args{
		"state": EntityStateLabel(lang, state),
	})
}

// EntityCandidate snapshots the visibility, handling, and follow state of one Inbox item
// for deterministic terminal-entity reconciliation.
type EntityCandidate struct {
	id                  string
	kind                string
	tier                string
	open                bool
	visibilityExcluded  bool
	muted               bool
	hasUnsentReply      bool
	activeOwnerHandling bool
	path                []assistantwire.ExternalRef
	followTargetKind    assistantwire.InboxFollowTargetKind
	followExternalRef   string
	followCheckPending  bool
	wokenForState       bool
}

// NewEntityCandidate constructs an EntityCandidate for PlanEntityStateReconciliation.
func NewEntityCandidate(
	id, kind, tier string,
	open, visibilityExcluded, muted, hasUnsentReply, activeOwnerHandling bool,
	path []assistantwire.ExternalRef,
	followTargetKind assistantwire.InboxFollowTargetKind,
	followExternalRef string,
	followCheckPending, wokenForState bool,
) EntityCandidate {
	return EntityCandidate{
		id:                  id,
		kind:                kind,
		tier:                tier,
		open:                open,
		visibilityExcluded:  visibilityExcluded,
		muted:               muted,
		hasUnsentReply:      hasUnsentReply,
		activeOwnerHandling: activeOwnerHandling,
		path:                path,
		followTargetKind:    followTargetKind,
		followExternalRef:   followExternalRef,
		followCheckPending:  followCheckPending,
		wokenForState:       wokenForState,
	}
}

// EntityReconciliationPlan holds the deterministic sets of sibling items to supersede
// and waiting external-entity follow items to wake immediately.
type EntityReconciliationPlan struct {
	supersedeIDs []string
	wakeIDs      []string
}

func (p EntityReconciliationPlan) SupersedeIDs() []string { return p.supersedeIDs }
func (p EntityReconciliationPlan) WakeIDs() []string      { return p.wakeIDs }
func (p EntityReconciliationPlan) Empty() bool {
	return len(p.supersedeIDs) == 0 && len(p.wakeIDs) == 0
}

// PlanEntityStateReconciliation selects prior open sibling cards to supersede and matching
// FollowTargetExternalEntity waits to wake when a concrete external entity reaches a terminal state.
// Visibility-excluded items, muted items, unsent owner reply drafts, actively handled items,
// and IDs in excludeIDs are never superseded; active turns and already-woken states are never re-woken.
func PlanEntityStateReconciliation(
	excludeIDs map[string]bool,
	target assistantwire.ExternalRef,
	state assistantwire.ExternalEntityState,
	candidates []EntityCandidate,
) EntityReconciliationPlan {
	if target.Item.ID == "" || !state.IsTerminal() {
		return EntityReconciliationPlan{}
	}
	normTarget := normalizeEntityRef(target)
	var plan EntityReconciliationPlan
	for _, cand := range candidates {
		if !cand.open || cand.visibilityExcluded || cand.muted {
			continue
		}
		if cand.followTargetKind == assistantwire.FollowTargetExternalEntity &&
			MatchesExternalEntityRef(cand.followExternalRef, normTarget) {
			if cand.followCheckPending && !cand.wokenForState && !cand.activeOwnerHandling && !cand.hasUnsentReply {
				plan.wakeIDs = append(plan.wakeIDs, cand.id)
			}
			continue
		}
		if excludeIDs[cand.id] || len(cand.path) == 0 || !sameConcreteEntity(normalizeEntityRef(cand.path[0]), normTarget) {
			continue
		}
		if cand.hasUnsentReply || cand.activeOwnerHandling {
			continue
		}
		if canSupersedeForState(cand.kind, cand.tier, normTarget.Item.Kind, state) {
			plan.supersedeIDs = append(plan.supersedeIDs, cand.id)
		}
	}
	slices.Sort(plan.supersedeIDs)
	slices.Sort(plan.wakeIDs)
	return plan
}

func canSupersedeForState(candKind, candTier string, itemKind assistantwire.ExternalRefKind, state assistantwire.ExternalEntityState) bool {
	// A single "approved" signal on a multi-reviewer PR/MR must not dismiss other reviewers' requests.
	if state == assistantwire.ExternalEntityApproved {
		return strings.EqualFold(strings.TrimSpace(candKind), "approval") || strings.EqualFold(string(itemKind), "approval")
	}
	return candTier == "fyi" || isReviewNotificationKind(candKind)
}

func isReviewNotificationKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "review_requested", "review", "approval", "merge_request", "pull_request":
		return true
	default:
		return false
	}
}

// MatchesExternalEntityRef checks whether a Follow.ExternalRef string (URL or canonical key such as
// "github:pr/org/repo#123" or "gitlab:mr/group/project!9") names the same concrete entity as target.
// Host/channel boundaries are enforced via externalbindingadapt normalization, and GitLab strictly
// separates merge requests ('!') from issues ('#').
func MatchesExternalEntityRef(raw string, target assistantwire.ExternalRef) bool {
	if target.Item.ID == "" {
		return false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	normTarget := normalizeEntityRef(target)
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		var parsed assistantwire.ExternalRef
		switch normTarget.Provider {
		case assistantwire.ExternalProviderGitHub:
			parsed = GitHubRef(connector.InboxThing{URL: trimmed})
		case "gitlab":
			parsed = GitLabRef(connector.InboxThing{URL: trimmed})
		}
		if parsed.Provider == "" || parsed.Item.ID == "" {
			return false
		}
		return sameConcreteEntity(normalizeEntityRef(parsed), normTarget)
	}
	prov, rest, ok := strings.Cut(trimmed, ":")
	if !ok || !strings.EqualFold(strings.TrimSpace(prov), string(normTarget.Provider)) {
		return false
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return false
	}
	// Host-less shorthand keys apply only to the provider's default host (never cross GHE / private instances).
	switch normTarget.Provider {
	case assistantwire.ExternalProviderGitHub:
		if normTarget.Channel != "" {
			return false
		}
	case "gitlab":
		if normTarget.Channel != "" && !strings.EqualFold(string(normTarget.Channel), "https://gitlab.com") {
			return false
		}
	}
	wantContainer := strings.ToLower(string(normTarget.Container.ID))
	wantItem := strings.ToLower(string(normTarget.Item.ID))
	if prefix, after, hasSlash := strings.Cut(rest, "/"); hasSlash && matchesEntityKindPrefix(prefix, normTarget.Item.Kind) {
		rest = after
	}
	restLower := strings.ToLower(rest)
	if wantContainer == "" {
		return restLower == wantItem
	}
	for _, sep := range allowedEntitySeparators(normTarget.Provider, normTarget.Item.Kind) {
		if restLower == wantContainer+sep+wantItem {
			return true
		}
	}
	return false
}

func allowedEntitySeparators(provider assistantwire.ExternalProvider, kind assistantwire.ExternalRefKind) []string {
	switch provider {
	case "gitlab":
		if kind == assistantwire.ExternalKindPull || kind == "merge_request" {
			return []string{"!"}
		}
		if kind == assistantwire.ExternalKindIssue {
			return []string{"#"}
		}
	case assistantwire.ExternalProviderGitHub:
		return []string{"#"}
	}
	return []string{"#", "!", "/"}
}

func canonicalEntityItemKind(provider assistantwire.ExternalProvider, kind assistantwire.ExternalRefKind) assistantwire.ExternalRefKind {
	if provider == "gitlab" && kind == "merge_request" {
		return assistantwire.ExternalKindPull
	}
	return kind
}

func sameConcreteEntity(a, b assistantwire.ExternalRef) bool {
	if a.Provider == "" || a.Provider != b.Provider || a.Item.ID == "" || b.Item.ID == "" {
		return false
	}
	if canonicalEntityItemKind(a.Provider, a.Item.Kind) != canonicalEntityItemKind(b.Provider, b.Item.Kind) ||
		!strings.EqualFold(string(a.Item.ID), string(b.Item.ID)) {
		return false
	}
	if a.Container.Kind != b.Container.Kind || !strings.EqualFold(string(a.Container.ID), string(b.Container.ID)) {
		return false
	}
	return strings.EqualFold(string(a.Channel), string(b.Channel))
}

func matchesEntityKindPrefix(prefix string, kind assistantwire.ExternalRefKind) bool {
	p := strings.ToLower(strings.TrimSpace(prefix))
	if p == "" {
		return false
	}
	if p == strings.ToLower(string(kind)) {
		return true
	}
	switch kind {
	case assistantwire.ExternalKindPull:
		return p == "pr" || p == "pull" || p == "pulls" || p == "mr" || p == "merge_request" || p == "merge_requests"
	case "merge_request":
		return p == "mr" || p == "merge_requests" || p == "pr" || p == "pull_request"
	case assistantwire.ExternalKindIssue:
		return p == "issues"
	default:
		return false
	}
}
