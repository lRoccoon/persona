package collabwire

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/wireids"
)

// Group aliases CollabGroup so callers in server packages can refer to collabwire.Group while keeping the global
// schema/wire definition name CollabGroup distinct from configuration.Group.
type Group = CollabGroup

// First-party Messages tab source identifiers for multi-agent group collaboration (#18109, #18605).
const (
	MessagingSourceID    = "collab"
	MessagingExtensionID = "collab"
	MessagingSourceName  = "Collab"
)

// Default causal, convergence, and wall-clock guardrails for RunPolicy (#18605 section 2).
const (
	DefaultMaxAutoHandoffs     = 4
	DefaultMaxPingPongPerPair  = 2
	DefaultMaxRounds           = 3
	DefaultMaxNoEvidenceRounds = 2
	DefaultMaxWallClockMs      = int64(300_000)
)

// NormalizedPolicy returns a copy of p with safe Phase 1 defaults filled in for unset zero bounds.
func NormalizedPolicy(p RunPolicy) RunPolicy {
	out := p
	if out.Mode == "" {
		out.Mode = RunPolicyModeLinear
	}
	if out.MaxAutoHandoffs <= 0 {
		out.MaxAutoHandoffs = DefaultMaxAutoHandoffs
	}
	if out.MaxPingPongPerPair <= 0 {
		out.MaxPingPongPerPair = DefaultMaxPingPongPerPair
	}
	if out.MaxRounds <= 0 {
		out.MaxRounds = DefaultMaxRounds
	}
	if out.MaxNoEvidenceRounds <= 0 {
		out.MaxNoEvidenceRounds = DefaultMaxNoEvidenceRounds
	}
	if out.MaxWallClockMs <= 0 {
		out.MaxWallClockMs = DefaultMaxWallClockMs
	}
	if len(p.ParticipantOrder) > 0 {
		out.ParticipantOrder = slices.Clone(p.ParticipantOrder)
	}
	return out
}

// PermitMatches reports whether candidate matches every single-turn authorization token field of active
// (group_id + run_id + epoch + turn_id + speaker_id).
func PermitMatches(active, candidate TurnPermit) bool {
	return active.GroupID != "" &&
		active.GroupID == candidate.GroupID &&
		active.RunID == candidate.RunID &&
		active.Epoch == candidate.Epoch &&
		active.TurnID == candidate.TurnID &&
		active.SpeakerID == candidate.SpeakerID
}

// Bounds from schema/wire/collab.schema.json that values written through the API must stay within, so a stored
// group, member or policy always reads back in a shape schema-conformant clients accept.
const (
	MaxIDRunes          = 128 // GroupID, ParticipantID
	MaxNameRunes        = 200 // CollabGroup.name, GroupMember.display_name
	MaxTopicRunes       = 2000
	MaxAvatarRunes      = 2000
	MaxCapabilities     = 16
	MaxParticipantOrder = 64
)

func checkRunes(field, v string, minRunes, maxRunes int) error {
	n := utf8.RuneCountInString(v)
	if n < minRunes || n > maxRunes {
		return fmt.Errorf("%s must be %d to %d characters", field, minRunes, maxRunes)
	}
	return nil
}

func checkRange(field string, v, lo, hi int64) error {
	if v < lo || v > hi {
		return fmt.Errorf("%s must be between %d and %d", field, lo, hi)
	}
	return nil
}

// CheckRunPolicy reports the first value of p outside the schema's bounds (a zero bound means "the default").
func CheckRunPolicy(p RunPolicy) error {
	if p.Mode != "" && !p.Mode.Valid() {
		return fmt.Errorf("mode %q is not a run policy mode", p.Mode)
	}
	if p.ChairID != "" {
		if err := checkRunes("chair_id", string(p.ChairID), 1, MaxIDRunes); err != nil {
			return err
		}
	}
	for _, c := range []struct {
		field  string
		v, max int64
	}{
		{"max_auto_handoffs", int64(p.MaxAutoHandoffs), 64},
		{"max_ping_pong_per_pair", int64(p.MaxPingPongPerPair), 16},
		{"max_rounds", int64(p.MaxRounds), 32},
		{"max_no_evidence_rounds", int64(p.MaxNoEvidenceRounds), 16},
	} {
		if err := checkRange(c.field, c.v, 0, c.max); err != nil {
			return err
		}
	}
	if p.MaxWallClockMs < 0 {
		return fmt.Errorf("max_wall_clock_ms must not be negative")
	}
	if len(p.ParticipantOrder) > MaxParticipantOrder {
		return fmt.Errorf("participant_order has more than %d members", MaxParticipantOrder)
	}
	for _, id := range p.ParticipantOrder {
		if err := checkRunes("participant_order item", string(id), 1, MaxIDRunes); err != nil {
			return err
		}
	}
	return nil
}

// CheckGroupID reports a group id outside the schema's bounds.
func CheckGroupID(id GroupID) error { return checkRunes("group id", string(id), 1, MaxIDRunes) }

// CheckGroupFields reports a group name or topic outside the schema's bounds; name is checked as it will be stored
// (trimmed).
func CheckGroupFields(name, topic string) error {
	if err := checkRunes("name", strings.TrimSpace(name), 1, MaxNameRunes); err != nil {
		return err
	}
	return checkRunes("topic", strings.TrimSpace(topic), 0, MaxTopicRunes)
}

// CheckMemberFields reports the first field of a member request outside the schema's bounds: the ids, the display
// name, the avatar, the endpoint and its capabilities, and an agent_ref that names both its machine and session.
func CheckMemberFields(r AddMemberRequest) error {
	if err := checkRunes("participant_id", string(r.ParticipantID), 1, MaxIDRunes); err != nil {
		return err
	}
	if err := checkRunes("display_name", strings.TrimSpace(r.DisplayName), 1, MaxNameRunes); err != nil {
		return err
	}
	if err := checkRunes("avatar", r.Avatar, 0, MaxAvatarRunes); err != nil {
		return err
	}
	if r.Kind != "" && !r.Kind.Valid() {
		return fmt.Errorf("kind %q is not a participant kind", r.Kind)
	}
	if r.Role != "" && !r.Role.Valid() {
		return fmt.Errorf("role %q is not a member role", r.Role)
	}
	b := r.Binding
	if b.EndpointKind != "" && !b.EndpointKind.Valid() {
		return fmt.Errorf("endpoint_kind %q is not an endpoint kind", b.EndpointKind)
	}
	if len(b.Capabilities) > MaxCapabilities {
		return fmt.Errorf("binding has more than %d capabilities", MaxCapabilities)
	}
	for _, c := range b.Capabilities {
		if !c.Valid() {
			return fmt.Errorf("capability %q is not a binding capability", c)
		}
	}
	if b.AgentRef != nil && (strings.TrimSpace(string(b.AgentRef.Machine)) == "" || strings.TrimSpace(string(b.AgentRef.Session)) == "") {
		return fmt.Errorf("agent_ref needs both machine and session")
	}
	return nil
}

// HasBindingCapability reports whether b negotiated capability cap.
func HasBindingCapability(b ParticipantBinding, cap BindingCapability) bool {
	return slices.Contains(b.Capabilities, cap)
}

// ActiveReactionsForRevision returns reactions pinned to m's current revision. Reactions on earlier revisions never
// migrate across substantive edits (#18605 section 2.2).
func ActiveReactionsForRevision(m GroupMessage) []MessageReaction {
	var out []MessageReaction
	for _, r := range m.Reactions {
		if r.TargetRevision == m.Revision {
			out = append(out, r)
		}
	}
	return out
}

// ActiveAnnotationsForRevision returns inline annotations anchored to m's current revision.
func ActiveAnnotationsForRevision(m GroupMessage) []MessageAnnotation {
	var out []MessageAnnotation
	for _, a := range m.Annotations {
		if a.TargetRevision == m.Revision {
			out = append(out, a)
		}
	}
	return out
}

// CreateGroupRequest creates a new collaboration group in the collab store.
type CreateGroupRequest struct {
	ID            GroupID
	Name          string
	Topic         string
	Visibility    GroupVisibility
	Pinned        bool
	Muted         bool
	DefaultPolicy RunPolicy
}

// AddMemberRequest registers or updates a participant in a collaboration group.
type AddMemberRequest struct {
	GroupID       GroupID
	ParticipantID ParticipantID
	DisplayName   string
	Avatar        string
	Kind          ParticipantKind
	Role          GroupMemberRole
	Binding       ParticipantBinding
}

// PostMessageRequest submits a human/owner or system message into a group.
type PostMessageRequest struct {
	GroupID      GroupID
	SenderID     ParticipantID
	Text         string
	Mentions     []ParticipantID
	ReplyTo      GroupMessageID
	EvidenceRefs []string
	ClientID     wireids.ClientMsgID
}

// PostMessageResult reports the stored message and any run state or relay drafts created by the message.
type PostMessageResult struct {
	Message     GroupMessage
	Run         *GroupRun
	RelayDrafts []GroupMessage
	DedupeHit   bool
}

// StartRoundtableRequest initializes a chaired roundtable run in draft_agenda or confirmed state.
type StartRoundtableRequest struct {
	GroupID       GroupID
	Topic         string
	Agenda        []string
	Policy        RunPolicy
	AutoConfirm   bool
	InitiatedByID ParticipantID
}

// SubmitTurnRequest submits a bounded agent or participant turn under a single-turn TurnPermit.
type SubmitTurnRequest struct {
	Permit       TurnPermit
	Text         string
	Mentions     []ParticipantID
	ReplyTo      GroupMessageID
	EvidenceRefs []string
	ClientID     wireids.ClientMsgID
	// Tokens is what the turn cost (its prompt and answer), counted against the group budget; 0 estimates it from Text.
	Tokens int
}

// SubmitTurnResult reports the recorded message, updated run state, and whether a stale post-takeover reply was quarantined.
type SubmitTurnResult struct {
	Message     GroupMessage
	Run         GroupRun
	RelayDrafts []GroupMessage
	Quarantined bool
	DedupeHit   bool
}

// ChairDecisionRequest drives roundtable chair evaluation after statements / feedback_window.
type ChairDecisionRequest struct {
	GroupID               GroupID
	RunID                 GroupRunID
	ChairID               ParticipantID
	Converged             bool
	Summary               string
	NextSpeakerOrder      []ParticipantID
	RequiresOwnerDecision bool
	LinkedTodoIDs         []wireids.TodoID
	DecisionCardRef       string
}

// EditMessageRequest performs an in-place edit on a group message, advancing revision on substantive text changes.
type EditMessageRequest struct {
	GroupID   GroupID
	MessageID GroupMessageID
	ActorID   ParticipantID
	NewText   string
}

// ToggleReactionRequest pins or removes a reaction on a message's current revision.
type ToggleReactionRequest struct {
	GroupID   GroupID
	MessageID GroupMessageID
	ActorID   ParticipantID
	Key       string
	Remove    bool
}

// AddAnnotationRequest attaches a revision-anchored inline annotation to a message.
type AddAnnotationRequest struct {
	GroupID        GroupID
	MessageID      GroupMessageID
	ActorID        ParticipantID
	Kind           AnnotationKind
	TargetRevision int
	BlockID        MessageBlockID
	QuoteHash      string
	Text           string
}

// CreateOrgNodeRequest creates a formal organizational or direction node.
type CreateOrgNodeRequest struct {
	ID                 OrgNodeID
	Name               string
	Kind               OrgNodeKind
	OwnerParticipantID ParticipantID
	LeaderID           LeaderID
	Description        string
}

// AddReportingEdgeRequest creates a reporting or dotted_collab edge between two OrgNodes in a planning cycle.
type AddReportingEdgeRequest struct {
	ID           ReportingEdgeID
	ChildNodeID  OrgNodeID
	ParentNodeID OrgNodeID
	Kind         OrgEdgeKind
	CycleID      OrgCycleID
}

// ReassignParentRequest atomically moves child_node_id to a new administrative parent_node_id in cycle_id.
type ReassignParentRequest struct {
	NewEdgeID    ReportingEdgeID
	ChildNodeID  OrgNodeID
	ParentNodeID OrgNodeID
	CycleID      OrgCycleID
}

// CreateObjectiveRequest creates an OKR Objective owned by an OrgNode.
type CreateObjectiveRequest struct {
	ID                ObjectiveID
	OrgNodeID         OrgNodeID
	CycleID           OrgCycleID
	Title             string
	ParentObjectiveID ObjectiveID
	Status            OKRStatus
}

// UpsertKeyResultRequest creates or updates a KeyResult, preserving unknown when Current is nil.
type UpsertKeyResultRequest struct {
	ID            KeyResultID
	ObjectiveID   ObjectiveID
	Title         string
	Unit          string
	Baseline      *float64
	Current       *float64
	Target        *float64
	ConfidenceBps int
	EvidenceRefs  []string
}

// LinkGroupOrgRequest associates a virtual collaboration Group and an OrgNode (many-to-many).
type LinkGroupOrgRequest struct {
	GroupID   GroupID
	OrgNodeID OrgNodeID
	Relation  GroupOrgRelation
}

// LinkTodoRequest creates a many-to-many work link between a Persona todo and collaboration/org/OKR entities.
type LinkTodoRequest struct {
	ID          WorkLinkID
	TodoID      wireids.TodoID
	GroupID     GroupID
	OrgNodeID   OrgNodeID
	KeyResultID KeyResultID
	LeaderID    LeaderID
	Relation    WorkLinkRelation
	BlockerID   CollabBlockerID
}

// TodoLinkFilter queries CollabTodoLink associations across dimensions.
type TodoLinkFilter struct {
	TodoID      wireids.TodoID
	GroupID     GroupID
	OrgNodeID   OrgNodeID
	KeyResultID KeyResultID
	LeaderID    LeaderID
	Relation    WorkLinkRelation
}
