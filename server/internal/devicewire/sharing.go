package devicewire

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// CallerKind says how the hub authenticated a Caller: a paired device, a manager
// (system), an admin session or an anonymous public reader. A kind a newer peer
// made up decodes without error, keeps its raw string and is not Valid (#15397).
type CallerKind string

const (
	CallerKindDevice    CallerKind = "device"
	CallerKindSystem    CallerKind = "system"
	CallerKindAdmin     CallerKind = "admin"
	CallerKindAnonymous CallerKind = "anonymous"
)

// Valid reports whether k is a defined CallerKind value.
func (k CallerKind) Valid() bool {
	switch k {
	case CallerKindDevice, CallerKindSystem, CallerKindAdmin, CallerKindAnonymous:
		return true
	default:
		return false
	}
}

// CredentialID is the device credential the caller authenticated with. The zero
// value marks a caller without device credentials (system, anonymous).
type CredentialID string

// Valid reports whether id is an assigned credential ID (non-empty).
func (id CredentialID) Valid() bool { return id != "" }

// AdmissionID identifies one admission the hub issued for this request. The zero
// value marks a caller that was not admitted by the hub.
type AdmissionID string

// Valid reports whether id is an assigned admission ID (non-empty).
func (id AdmissionID) Valid() bool { return id != "" }

// Caller is installed only by the authenticated hub transport. A display name,
// native transcript role, or client-supplied header never establishes ownership.
// SingleOwnerSelfClaim is set exclusively by a primary hub after verifying that
// the hub currently has exactly one owner_subject matching OwnerSubject (and
// holding the owner_subjects SHARE fence on POST /ownership-claim).
type Caller struct {
	Kind                 CallerKind   `json:"kind"`
	Issuer               string       `json:"issuer,omitempty"`
	CredentialID         CredentialID `json:"credential_id,omitempty"`
	OwnerSubject         string       `json:"owner_subject,omitempty"`
	BindingRevision      int64        `json:"binding_revision,omitempty"`
	AdmissionID          AdmissionID  `json:"admission_id,omitempty"`
	SingleOwnerSelfClaim bool         `json:"single_owner_self_claim,omitempty"`
}

// SubmissionID identifies one submitted input in the share receipts. The zero
// value marks a submission that has no receipt.
type SubmissionID string

// Valid reports whether id is an assigned submission ID (non-empty).
func (id SubmissionID) Valid() bool { return id != "" }

// SubmissionKind is the provenance of a Submission: authenticated human input, a
// relayed message, an owner answer, or an approval clarification. A kind a newer
// peer made up decodes without error, keeps its raw string and is not Valid.
type SubmissionKind string

const (
	SubmissionKindHumanInput SubmissionKind = "human_input"
	SubmissionKindRelay      SubmissionKind = "relay"
	SubmissionKindOwner      SubmissionKind = "owner"
)

// Valid reports whether k is a defined SubmissionKind value.
func (k SubmissionKind) Valid() bool {
	switch k {
	case SubmissionKindHumanInput, SubmissionKindRelay, SubmissionKindOwner, SubmissionApprovalClarification:
		return true
	default:
		return false
	}
}

type Submission struct {
	ID           SubmissionID   `json:"submission_id"`
	Kind         SubmissionKind `json:"kind"`
	OriginalText string         `json:"original_text"`
}

// SubmissionApprovalClarification is created only by the hub after consuming a
// one-time proof bound to an authenticated question on a prepared approval.
const SubmissionApprovalClarification SubmissionKind = "approval_clarification"

type ShareAuthority struct {
	Issuer     string `json:"issuing_authority"`
	Machine    string `json:"machine_reference"`
	Generation string `json:"assignment_generation"`
}

// OwnerSubjectID identifies a trusted sharing owner subject enrolled on the hub.
type OwnerSubjectID string

// Valid reports whether id is a non-empty owner subject ID.
func (id OwnerSubjectID) Valid() bool { return id != "" }

// ManagerShareID identifies a registered manager on the hub bus for assistant sharing.
type ManagerShareID string

// Valid reports whether id is a non-empty manager ID.
func (id ManagerShareID) Valid() bool { return id != "" }

// AssistantShareAuthority carries the hub's live manager-to-owner binding proof
// over the bus (never in HTTP headers or public JSON).
type AssistantShareAuthority struct {
	Issuer          wireids.HubID  `json:"issuing_authority"`
	Manager         ManagerShareID `json:"manager_id"`
	OwnerSubject    OwnerSubjectID `json:"owner_subject"`
	BindingRevision int64          `json:"binding_revision"`
}

type callerContextKey struct{}
type shareAuthorityKey struct{}
type assistantShareAuthorityKey struct{}
type ownerAnswerKey struct{}

// WithOwnerAnswer carries a card answer's provenance from the authenticated hub bus to Devices.
func WithOwnerAnswer(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerAnswerKey{}, true)
}

func IsOwnerAnswer(ctx context.Context) bool {
	ok, _ := ctx.Value(ownerAnswerKey{}).(bool)
	return ok
}

// WithoutOwnerAnswer prevents a delegated answer or derived message from
// inheriting the authenticated owner's card provenance.
func WithoutOwnerAnswer(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerAnswerKey{}, false)
}

func WithShareAuthority(ctx context.Context, a ShareAuthority) context.Context {
	return context.WithValue(ctx, shareAuthorityKey{}, a)
}
func ShareAuthorityOf(ctx context.Context) ShareAuthority {
	a, _ := ctx.Value(shareAuthorityKey{}).(ShareAuthority)
	return a
}

// ShareAuthorityReporter keeps private authority outside JSON and HTTP headers.
type ShareAuthorityReporter interface{ SetShareAuthority(ShareAuthority) }

// WithAssistantShareAuthority attaches live hub-verified manager-to-owner binding
// authority for assistant sharing to ctx.
func WithAssistantShareAuthority(ctx context.Context, a AssistantShareAuthority) context.Context {
	return context.WithValue(ctx, assistantShareAuthorityKey{}, a)
}

// AssistantShareAuthorityOf reads hub-verified assistant sharing authority from ctx.
func AssistantShareAuthorityOf(ctx context.Context) AssistantShareAuthority {
	a, _ := ctx.Value(assistantShareAuthorityKey{}).(AssistantShareAuthority)
	return a
}

// AssistantShareAuthorityReporter keeps assistant sharing authority outside JSON and HTTP headers.
type AssistantShareAuthorityReporter interface {
	SetAssistantShareAuthority(AssistantShareAuthority)
}

func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerContextKey{}, c)
}
func CallerOf(ctx context.Context) Caller { c, _ := ctx.Value(callerContextKey{}).(Caller); return c }

// ShareRoutes belong to the devices manager, not the hub's business storage.
var ShareRoutes = []string{
	"GET /api/v1/sessions/{mid}/{sid}/share-catalog",
	"POST /api/v1/sessions/{mid}/{sid}/share-preview",
	"GET /api/v1/sessions/{mid}/{sid}/share-preview/{preview_id}",
	"GET /api/v1/sessions/{mid}/{sid}/ownership-claim",
	"POST /api/v1/sessions/{mid}/{sid}/ownership-claim",
	"POST /api/v1/agent-shares",
	"GET /api/v1/agent-shares",
	"GET /api/v1/agent-shares/{share_id}",
	"GET /api/v1/agent-shares/{share_id}/messages",
	"PATCH /api/v1/agent-shares/{share_id}",
	"DELETE /api/v1/agent-shares/{share_id}",
	"GET /api/v1/assistant-shares/conversations/{mid}/{sid}/share-catalog",
	"POST /api/v1/assistant-shares/conversations/{mid}/{sid}/share-preview",
	"GET /api/v1/assistant-shares/conversations/{mid}/{sid}/share-preview/{preview_id}",
	"POST /api/v1/assistant-shares",
	"GET /api/v1/assistant-shares",
	"GET /api/v1/assistant-shares/{share_id}",
	"GET /api/v1/assistant-shares/{share_id}/messages",
	"PATCH /api/v1/assistant-shares/{share_id}",
	"DELETE /api/v1/assistant-shares/{share_id}",
}

const SharingCapability = "agent_sharing.v1"
const ProjectionMethod = "session.share_projection"
const ProjectionCapability = "share_projection.v1"
const AgyProjectionCapability = "share_projection_agy.v1"
const CreationCapability = "creation_receipt.v1"
const TodoCreationCapability = "todo_creation_id.v1"

// ShareDelegationKind distinguishes Step 1 turn-bound candidate claims from
// Step 2 owner-initiated plan-card direct starts.
type ShareDelegationKind string

const (
	ShareDelegationTurnCandidate ShareDelegationKind = "turn_candidate"
	ShareDelegationPlanStart     ShareDelegationKind = "plan_start"
)

// Valid reports whether k is a defined ShareDelegationKind value.
func (k ShareDelegationKind) Valid() bool {
	return k == ShareDelegationTurnCandidate || k == ShareDelegationPlanStart
}

// ShareCreationMode instructs the devices manager whether a verified new
// session start writes a direct ownership intent or a pending-claim intent.
type ShareCreationMode string

const (
	ShareCreationDirect    ShareCreationMode = "direct"
	ShareCreationCandidate ShareCreationMode = "candidate"
)

// Valid reports whether m is a defined ShareCreationMode value.
func (m ShareCreationMode) Valid() bool {
	return m == ShareCreationDirect || m == ShareCreationCandidate
}

// SharePlanID identifies a task plan referenced by a delegated sharing proof.
type SharePlanID string

// Valid reports whether id is non-empty.
func (id SharePlanID) Valid() bool { return id != "" }

// ShareDelegationRequest carries a hub-issued delegation token on an internal
// delegated session start so the center hub can live-verify ownership eligibility.
type ShareDelegationRequest struct {
	Kind                ShareDelegationKind `json:"kind"`
	Token               string              `json:"token"`
	ConversationMachine wireids.MachineID   `json:"conversation_machine_id,omitempty"`
	ConversationSession wireids.SessionID   `json:"conversation_session_id,omitempty"`
	ClientMsgID         wireids.ClientMsgID `json:"client_msg_id,omitempty"`
	PlanID              SharePlanID         `json:"plan_id,omitempty"`
	TaskIndex           int                 `json:"task_index,omitempty"`
	TodoID              wireids.TodoID      `json:"todo_id,omitempty"`
}

const MethodShareVerifyDelegation = "sharing.verify_delegation"

// ShareVerifyDelegationParams asks the center hub to verify a delegation token
// for a newly created session on MachineID.
type ShareVerifyDelegationParams struct {
	MachineID  wireids.MachineID      `json:"machine_id"`
	Delegation ShareDelegationRequest `json:"delegation"`
}

// ShareVerifyDelegationResult is the center hub's live verification verdict.
type ShareVerifyDelegationResult struct {
	Verified  bool              `json:"verified"`
	Caller    Caller            `json:"caller,omitempty"`
	Authority ShareAuthority    `json:"share_authority,omitempty"`
	Mode      ShareCreationMode `json:"share_mode,omitempty"`
}

var ShareVerifyDelegationMethod = buswire.Method[ShareVerifyDelegationParams, ShareVerifyDelegationResult]{Name: MethodShareVerifyDelegation}

type shareDelegationKey struct{}

// WithShareDelegation attaches an internal delegated sharing request to ctx.
func WithShareDelegation(ctx context.Context, req ShareDelegationRequest) context.Context {
	return context.WithValue(ctx, shareDelegationKey{}, req)
}

// ShareDelegationOf reads an internal delegated sharing request from ctx.
func ShareDelegationOf(ctx context.Context) (ShareDelegationRequest, bool) {
	req, ok := ctx.Value(shareDelegationKey{}).(ShareDelegationRequest)
	return req, ok
}

// ShareMessageID names one projected message a ShareSelection selects, as the
// catalog and preview list it. Publishing re-hashes it into a
// PublicShareMessageID, so a selection ID never becomes a public page ID. The
// zero value selects nothing.
type ShareMessageID string

// Valid reports whether id is an assigned selection message ID (non-empty).
func (id ShareMessageID) Valid() bool { return id != "" }

type ShareSelection struct {
	Mode          string           `json:"mode"`
	FromMessageID ShareMessageID   `json:"from_message_id,omitempty"`
	MessageIDs    []ShareMessageID `json:"message_ids,omitempty"`
}

// ShareExecutionKind is the shape of one ShareExecution: native transcript text
// or a tool call. A kind a newer peer made up decodes without error, keeps its
// raw string and is not Valid.
type ShareExecutionKind string

const (
	ShareExecutionKindText ShareExecutionKind = "text"
	ShareExecutionKindTool ShareExecutionKind = "tool"
)

// Valid reports whether k is a defined ShareExecutionKind value.
func (k ShareExecutionKind) Valid() bool {
	return k == ShareExecutionKindText || k == ShareExecutionKindTool
}

// ShareToolID identifies the tool call a ShareExecution renders. Publishing
// re-hashes it per share namespace, like the message IDs. The zero value marks
// an execution with no tool call.
type ShareToolID string

// Valid reports whether id is an assigned tool ID (non-empty).
func (id ShareToolID) Valid() bool { return id != "" }

type ShareExecution struct {
	Kind      ShareExecutionKind `json:"kind"`
	Text      string             `json:"text,omitempty"`
	ToolID    ShareToolID        `json:"tool_id,omitempty"`
	Name      string             `json:"name,omitempty"`
	Arguments string             `json:"arguments,omitempty"`
	Results   []ShareResult      `json:"results,omitempty"`
}
type ShareResult struct {
	Text string `json:"text"`
}

// PublicShareMessageID identifies one message inside a share. Snapshots and
// ingestion mint it at random; publishing re-hashes it per share namespace, so
// the same message never keeps one ID across shares. The zero value marks a
// projected message whose public ID has not been assigned yet.
type PublicShareMessageID string

// Valid reports whether id is an assigned public message ID (non-empty).
func (id PublicShareMessageID) Valid() bool { return id != "" }

// PublicShareRole is the author of a PublicShareMessage: the user or the
// assistant. Public pages render exactly these two values.
type PublicShareRole string

const (
	PublicShareRoleUser      PublicShareRole = "user"
	PublicShareRoleAssistant PublicShareRole = "assistant"
)

// Valid reports whether r is a defined PublicShareRole value.
func (r PublicShareRole) Valid() bool {
	return r == PublicShareRoleUser || r == PublicShareRoleAssistant
}

type PublicShareMessage struct {
	ID        PublicShareMessageID `json:"message_id"`
	Role      PublicShareRole      `json:"role"`
	Text      string               `json:"text"`
	Execution []ShareExecution     `json:"execution,omitempty"`
}

// Frontier captures physical EOF separately from the last complete record. A row
// already partially present at enable time remains pre-existing when completed.
type ShareFrontier struct {
	Incarnation        string           `json:"incarnation"`
	Adapter            string           `json:"adapter"`
	Source             string           `json:"source_identity"`
	Branch             string           `json:"branch"`
	Boundary           int64            `json:"complete_record_boundary"`
	EOF                int64            `json:"observed_eof"`
	PrefixHash         string           `json:"accepted_prefix_sha256"`
	PartialHash        string           `json:"partial_prefix_sha256"`
	SubmissionSequence int64            `json:"submission_sequence"`
	FirstSeen          map[string]int64 `json:"first_seen"`
}
type ShareProjectionRequest struct {
	Inspect     bool              `json:"inspect,omitempty"`
	SessionID   wireids.SessionID `json:"session_id"`
	Incarnation string            `json:"incarnation"`
	Previous    *ShareFrontier    `json:"previous,omitempty"`
}
type ShareProjectionMessage struct {
	Submission bool   `json:"submission,omitempty"`
	Identity   string `json:"identity"`
	FirstSeen  int64  `json:"first_seen"`
	// Timestamp orders trusted submitted input alongside native replies; it is
	// never included in PublicShareMessage and never establishes eligibility.
	Timestamp time.Time          `json:"timestamp,omitempty"`
	Message   PublicShareMessage `json:"message"`
}
type ShareProjection struct {
	Complete  bool                     `json:"complete"`
	Reason    string                   `json:"reason,omitempty"`
	Frontier  ShareFrontier            `json:"frontier"`
	Messages  []ShareProjectionMessage `json:"messages"`
	Omitted   int                      `json:"omitted_messages"`
	Omissions []string                 `json:"omissions"`
}

type modeActorKey struct{}

// WithModeActor carries display-only provenance from a trusted bus request.
func WithModeActor(ctx context.Context, a *Actor) context.Context {
	return context.WithValue(ctx, modeActorKey{}, a)
}

func ModeActorOf(ctx context.Context) *Actor {
	a, _ := ctx.Value(modeActorKey{}).(*Actor)
	return a
}

// AssistantModeActor identifies an internal assistant request in existing timeline clients.
func AssistantModeActor() *Actor { return &Actor{Kind: "assistant", DeviceName: "Persona"} }
