package assistantwire

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Web publishing bus contract (Hub <-> Manager).
//
// Human-only actions (publishing a draft, restoring a version, republishing,
// turning auto-update on, widening the network level, and enabling downloads)
// intentionally have NO bus RPCs: they are accepted exclusively from a live
// interactive human device over the Hub HTTP API (including direct human
// confirmation of a pending question card). Taking down (unpublishing) an active
// page only reduces public exposure and is exposed as artifacts.unpublish,
// strictly scoped to interactive calls from the originating conversation.
const (
	ArtifactToolName = "web_publish"

	EventArtifactDraftSettled = "artifacts.draft.settled"

	ArtifactNetworkOffline  = "offline"
	ArtifactNetworkStandard = "standard"
	ArtifactNetworkOpen     = "open"
)

// ArtifactID identifies a published static site on the center Hub.
type ArtifactID string

// ArtifactDraftID identifies a pending or settled web publishing draft on the center Hub.
type ArtifactDraftID string

// ArtifactSourceKind identifies what originated a web publishing draft or published site.
type ArtifactSourceKind string

const (
	ArtifactSourceOwnerUpload   ArtifactSourceKind = "owner_upload"
	ArtifactSourceAssistantTool ArtifactSourceKind = "assistant_tool"
	ArtifactSourceAgentSession  ArtifactSourceKind = "agent_session"
)

func (k ArtifactSourceKind) Valid() bool {
	return k == ArtifactSourceOwnerUpload || k == ArtifactSourceAssistantTool || k == ArtifactSourceAgentSession
}

// ArtifactStatus is the lifecycle state of a published static site.
type ArtifactStatus string

const (
	ArtifactStatusActive  ArtifactStatus = "active"
	ArtifactStatusRevoked ArtifactStatus = "revoked"
)

func (s ArtifactStatus) Valid() bool {
	return s == ArtifactStatusActive || s == ArtifactStatusRevoked
}

// ArtifactDraftStatus is the lifecycle state of a web publishing draft.
type ArtifactDraftStatus string

const (
	ArtifactDraftPending   ArtifactDraftStatus = "pending"
	ArtifactDraftPublished ArtifactDraftStatus = "published"
	ArtifactDraftDeclined  ArtifactDraftStatus = "declined"
	ArtifactDraftWithdrawn ArtifactDraftStatus = "withdrawn"
	ArtifactDraftExpired   ArtifactDraftStatus = "expired"
)

func (s ArtifactDraftStatus) Valid() bool {
	switch s {
	case ArtifactDraftPending, ArtifactDraftPublished, ArtifactDraftDeclined, ArtifactDraftWithdrawn, ArtifactDraftExpired:
		return true
	default:
		return false
	}
}

// ArtifactSubmitStatus reports whether a manager draft submission committed an auto-update
// or created a pending confirmation draft.
type ArtifactSubmitStatus string

const (
	ArtifactSubmitPendingConfirmation ArtifactSubmitStatus = "pending_confirmation"
	ArtifactSubmitAutoUpdated         ArtifactSubmitStatus = "auto_updated"
)

func (s ArtifactSubmitStatus) Valid() bool {
	return s == ArtifactSubmitPendingConfirmation || s == ArtifactSubmitAutoUpdated
}

// ArtifactWarningKind classifies a non-blocking draft warning.
type ArtifactWarningKind string

const (
	ArtifactWarningSecretSuspected   ArtifactWarningKind = "secret_suspected"
	ArtifactWarningAbsoluteAssetPath ArtifactWarningKind = "absolute_asset_path"
)

func (k ArtifactWarningKind) Valid() bool {
	return k == ArtifactWarningSecretSuspected || k == ArtifactWarningAbsoluteAssetPath
}

// ArtifactMIME is an allowlisted static-site Content-Type header value.
type ArtifactMIME string

func (m ArtifactMIME) Valid() bool {
	return strings.Contains(string(m), "/")
}

// ArtifactDownloadsPolicy represents an optional download permission preference on a draft submission.
type ArtifactDownloadsPolicy string

const (
	ArtifactDownloadsInherit ArtifactDownloadsPolicy = ""
	ArtifactDownloadsAllow   ArtifactDownloadsPolicy = "allow"
	ArtifactDownloadsDeny    ArtifactDownloadsPolicy = "deny"
)

func (p ArtifactDownloadsPolicy) Valid() bool {
	return p == ArtifactDownloadsInherit || p == ArtifactDownloadsAllow || p == ArtifactDownloadsDeny
}

// Bus methods available to a Manager for drafting, listing, and withdrawing web publishing artifacts.
var (
	MethodArtifactsConfig           = buswire.Method[buswire.None, ArtifactBusConfig]{Name: "artifacts.config"}
	MethodArtifactsBlobsHas         = buswire.Method[ArtifactBlobsHasParams, ArtifactBlobsHasResult]{Name: "artifacts.blobs.has"}
	MethodArtifactsBlobPut          = buswire.Method[ArtifactBlobPutParams, ArtifactBlobPutResult]{Name: "artifacts.blob.put"}
	MethodArtifactsDraftSubmit      = buswire.Method[ArtifactDraftSubmitParams, ArtifactDraftSubmitResult]{Name: "artifacts.draft.submit"}
	MethodArtifactsDraftBindCard    = buswire.Method[ArtifactDraftBindCardParams, buswire.None]{Name: "artifacts.draft.bind_interaction"}
	MethodArtifactsDraftWithdraw    = buswire.Method[ArtifactDraftWithdrawParams, ArtifactDraftWithdrawResult]{Name: "artifacts.draft.withdraw"}
	MethodArtifactsUnpublish        = buswire.Method[ArtifactUnpublishParams, ArtifactUnpublishResult]{Name: "artifacts.unpublish"}
	MethodArtifactsConversationList = buswire.Method[ArtifactConversationListParams, ArtifactConversationListResult]{Name: "artifacts.conversation.list"}
)

type ArtifactBusConfig struct {
	Enabled         bool   `json:"enabled"`
	PublicOrigin    string `json:"public_origin,omitempty"`
	Mode            string `json:"mode,omitempty"`
	DefaultNetwork  string `json:"default_network,omitempty"`
	DefaultExpiry   int    `json:"default_expiry_days,omitempty"`
	MaxSiteBytes    int64  `json:"max_site_bytes,omitempty"`
	MaxFileBytes    int64  `json:"max_file_bytes,omitempty"`
	MaxFilesPerSite int    `json:"max_files_per_site,omitempty"`
	GloballyPaused  bool   `json:"globally_paused,omitempty"`
}

type ArtifactFileEntry struct {
	Path        string       `json:"path"`
	SHA256      string       `json:"sha256"`
	SizeBytes   int64        `json:"size_bytes"`
	ContentType ArtifactMIME `json:"content_type"`
}

type ArtifactWarning struct {
	Kind    ArtifactWarningKind `json:"kind"`
	Rule    string              `json:"rule,omitempty"`
	File    string              `json:"file,omitempty"`
	Line    int                 `json:"line,omitempty"`
	Snippet string              `json:"snippet,omitempty"`
	Message string              `json:"message,omitempty"`
}

type ArtifactBlobsHasParams struct {
	Hashes []string `json:"hashes"`
}

type ArtifactBlobsHasResult struct {
	Present []string `json:"present"`
}

type ArtifactBlobPutParams struct {
	SHA256     string `json:"sha256"`
	TotalBytes int64  `json:"total_bytes"`
	Offset     int64  `json:"offset"`
	Data       []byte `json:"data"`
	Done       bool   `json:"done"`
}

type ArtifactBlobPutResult struct {
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
	Complete  bool   `json:"complete"`
}

type ArtifactDraftSubmitParams struct {
	SourceKind           ArtifactSourceKind      `json:"source_kind,omitempty"`
	MachineID            wireids.MachineID       `json:"machine_id"`
	ConversationID       wireids.ConversationID  `json:"conversation_id"`
	SourceMachineName    string                  `json:"source_machine_name,omitempty"`
	SourceSessionTitle   string                  `json:"source_session_title,omitempty"`
	SourceTodoID         wireids.TodoID          `json:"source_todo_id,omitempty"`
	SourceTodoTitle      string                  `json:"source_todo_title,omitempty"`
	Interactive          bool                    `json:"interactive"`
	AllowAutoUpdateOptIn bool                    `json:"allow_auto_update_opt_in"`
	TargetArtifactID     ArtifactID              `json:"target_artifact_id,omitempty"`
	Title                string                  `json:"title"`
	Summary              string                  `json:"summary,omitempty"`
	NetworkLevel         string                  `json:"network_level,omitempty"`
	DownloadsPolicy      ArtifactDownloadsPolicy `json:"downloads_policy,omitempty"`
	SuggestedExpiryDays  *int                    `json:"suggested_expiry_days,omitempty"`
	Note                 string                  `json:"note,omitempty"`
	Files                []ArtifactFileEntry     `json:"files"`
}

type ArtifactDraftSubmitResult struct {
	Status               ArtifactSubmitStatus `json:"status"`
	DraftID              ArtifactDraftID      `json:"draft_id,omitempty"`
	Revision             int64                `json:"revision,omitempty"`
	ContentSHA256        string               `json:"content_sha256,omitempty"`
	PreviewURL           string               `json:"preview_url,omitempty"`
	FallbackReason       string               `json:"fallback_reason,omitempty"`
	Warnings             []ArtifactWarning    `json:"warnings,omitempty"`
	NetworkLevel         string               `json:"network_level"`
	AllowDownloads       bool                 `json:"allow_downloads"`
	SuggestedExpiryDays  int                  `json:"suggested_expiry_days"`
	AllowAutoUpdateOptIn bool                 `json:"allow_auto_update_opt_in"`
	FileCount            int                  `json:"file_count"`
	TotalBytes           int64                `json:"total_bytes"`
	// Set only when Status == ArtifactSubmitAutoUpdated.
	ArtifactID ArtifactID `json:"artifact_id,omitempty"`
	Version    int        `json:"version,omitempty"`
	URL        string     `json:"url,omitempty"`
	ExpiresAt  time.Time  `json:"expires_at,omitzero"`
}

type ArtifactDraftBindCardParams struct {
	DraftID          ArtifactDraftID       `json:"draft_id"`
	ExpectedRevision int64                 `json:"expected_revision"`
	InteractionID    wireids.InteractionID `json:"interaction_id"`
	QuestionText     string                `json:"question_text"`
	PublishLabel     string                `json:"publish_label"`
	PublishAutoLabel string                `json:"publish_auto_label,omitempty"`
	DeclineLabel     string                `json:"decline_label"`
}

type ArtifactDraftWithdrawParams struct {
	DraftID        ArtifactDraftID        `json:"draft_id"`
	SourceKind     ArtifactSourceKind     `json:"source_kind,omitempty"`
	MachineID      wireids.MachineID      `json:"machine_id,omitempty"`
	ConversationID wireids.ConversationID `json:"conversation_id,omitempty"`
}

type ArtifactDraftWithdrawResult struct {
	DraftID   ArtifactDraftID     `json:"draft_id"`
	Status    ArtifactDraftStatus `json:"status"`
	Withdrawn bool                `json:"withdrawn"`
}

type ArtifactUnpublishParams struct {
	ArtifactID     ArtifactID             `json:"artifact_id"`
	MachineID      wireids.MachineID      `json:"machine_id"`
	ConversationID wireids.ConversationID `json:"conversation_id"`
	Interactive    bool                   `json:"interactive"`
	Reason         string                 `json:"reason,omitempty"`
}

type ArtifactUnpublishResult struct {
	ArtifactID  ArtifactID     `json:"artifact_id"`
	Status      ArtifactStatus `json:"status"`
	Unpublished bool           `json:"unpublished"`
}

type ArtifactConversationListParams struct {
	SourceKind     ArtifactSourceKind     `json:"source_kind,omitempty"`
	MachineID      wireids.MachineID      `json:"machine_id,omitempty"`
	ConversationID wireids.ConversationID `json:"conversation_id,omitempty"`
}

type ArtifactSummaryItem struct {
	ArtifactID         ArtifactID         `json:"artifact_id"`
	Title              string             `json:"title"`
	Status             ArtifactStatus     `json:"status"`
	CurrentVersion     int                `json:"current_version"`
	NetworkLevel       string             `json:"network_level"`
	AllowDownloads     bool               `json:"allow_downloads"`
	FileCount          int                `json:"file_count"`
	TotalBytes         int64              `json:"total_bytes"`
	AutoUpdateEnabled  bool               `json:"auto_update_enabled"`
	SameConversation   bool               `json:"same_conversation"`
	SourceKind         ArtifactSourceKind `json:"source_kind,omitempty"`
	SourceMachineID    wireids.MachineID  `json:"source_machine_id,omitempty"`
	SourceMachineName  string             `json:"source_machine_name,omitempty"`
	SourceSessionID    wireids.SessionID  `json:"source_session_id,omitempty"`
	SourceSessionTitle string             `json:"source_session_title,omitempty"`
	SourceTodoID       wireids.TodoID     `json:"source_todo_id,omitempty"`
	SourceTodoTitle    string             `json:"source_todo_title,omitempty"`
	ExpiresAt          time.Time          `json:"expires_at,omitzero"`
	UpdatedAt          time.Time          `json:"updated_at"`
}

type ArtifactDraftSummaryItem struct {
	DraftID            ArtifactDraftID     `json:"draft_id"`
	Title              string              `json:"title"`
	Status             ArtifactDraftStatus `json:"status"`
	Revision           int64               `json:"revision"`
	TargetArtifact     ArtifactID          `json:"target_artifact_id,omitempty"`
	NetworkLevel       string              `json:"network_level"`
	AllowDownloads     bool                `json:"allow_downloads"`
	FileCount          int                 `json:"file_count"`
	TotalBytes         int64               `json:"total_bytes"`
	SourceKind         ArtifactSourceKind  `json:"source_kind,omitempty"`
	SourceMachineID    wireids.MachineID   `json:"source_machine_id,omitempty"`
	SourceMachineName  string              `json:"source_machine_name,omitempty"`
	SourceSessionID    wireids.SessionID   `json:"source_session_id,omitempty"`
	SourceSessionTitle string              `json:"source_session_title,omitempty"`
	SourceTodoID       wireids.TodoID      `json:"source_todo_id,omitempty"`
	SourceTodoTitle    string              `json:"source_todo_title,omitempty"`
	ExpiresAt          time.Time           `json:"expires_at"`
	UpdatedAt          time.Time           `json:"updated_at"`
}

type ArtifactConversationListResult struct {
	Artifacts []ArtifactSummaryItem      `json:"artifacts"`
	Drafts    []ArtifactDraftSummaryItem `json:"drafts"`
}

// ArtifactDraftSettledEvent is pushed from Hub to the draft's Manager whenever a
// pending draft is published or declined by the owner (via Web App or question card).
type ArtifactDraftSettledEvent struct {
	DraftID        ArtifactDraftID        `json:"draft_id"`
	InteractionID  wireids.InteractionID  `json:"interaction_id,omitempty"`
	ConversationID wireids.ConversationID `json:"conversation_id,omitempty"`
	Status         ArtifactDraftStatus    `json:"status"`
	ArtifactID     ArtifactID             `json:"artifact_id,omitempty"`
	Version        int                    `json:"version,omitempty"`
	AutoUpdate     bool                   `json:"auto_update,omitempty"`
	URL            string                 `json:"url,omitempty"`
	ExpiresAt      time.Time              `json:"expires_at,omitzero"`
}

// ArtifactConfirmCardPayload is carried in Interaction.ToolInput for web_publish
// question cards so rich clients (such as the Web App) can render an embedded
// preview iframe, lifetime picker, and auto-update toggle while iPhone renders
// the standard IxQuestion card directly.
type ArtifactConfirmCardPayload struct {
	DraftID              ArtifactDraftID    `json:"draft_id"`
	Revision             int64              `json:"revision"`
	ContentSHA256        string             `json:"content_sha256"`
	PreviewURL           string             `json:"preview_url"`
	Title                string             `json:"title"`
	Summary              string             `json:"summary,omitempty"`
	TargetArtifactID     ArtifactID         `json:"target_artifact_id,omitempty"`
	NetworkLevel         string             `json:"network_level"`
	AllowDownloads       bool               `json:"allow_downloads"`
	SuggestedExpiryDays  int                `json:"suggested_expiry_days"`
	AllowAutoUpdateOptIn bool               `json:"allow_auto_update_opt_in"`
	FileCount            int                `json:"file_count"`
	TotalBytes           int64              `json:"total_bytes"`
	FallbackReason       string             `json:"fallback_reason,omitempty"`
	Warnings             []ArtifactWarning  `json:"warnings,omitempty"`
	SourceKind           ArtifactSourceKind `json:"source_kind,omitempty"`
	SourceMachineID      wireids.MachineID  `json:"source_machine_id,omitempty"`
	SourceMachineName    string             `json:"source_machine_name,omitempty"`
	SourceSessionID      wireids.SessionID  `json:"source_session_id,omitempty"`
	SourceSessionTitle   string             `json:"source_session_title,omitempty"`
	SourceTodoID         wireids.TodoID     `json:"source_todo_id,omitempty"`
	SourceTodoTitle      string             `json:"source_todo_title,omitempty"`
}
