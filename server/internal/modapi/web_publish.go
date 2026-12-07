package modapi

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// WebPublishToolName is the MCP tool exposed by the web-publishing module while a publishing origin is configured.
const WebPublishToolName = assistantwire.ArtifactToolName

// WebPublishAction selects the operation of web_publish.
type WebPublishAction string

const (
	WebPublishActionPublish   WebPublishAction = "publish"
	WebPublishActionList      WebPublishAction = "list"
	WebPublishActionWithdraw  WebPublishAction = "withdraw"
	WebPublishActionUnpublish WebPublishAction = "unpublish"
)

// Valid reports whether a is a valid web_publish action.
func (a WebPublishAction) Valid() bool {
	return a == "" || a == WebPublishActionPublish || a == WebPublishActionList || a == WebPublishActionWithdraw || a == WebPublishActionUnpublish
}

// WebPublishNetwork selects the network policy requested on a draft.
type WebPublishNetwork string

const (
	WebPublishNetworkDefault  WebPublishNetwork = ""
	WebPublishNetworkOffline  WebPublishNetwork = assistantwire.ArtifactNetworkOffline
	WebPublishNetworkStandard WebPublishNetwork = assistantwire.ArtifactNetworkStandard
	WebPublishNetworkOpen     WebPublishNetwork = assistantwire.ArtifactNetworkOpen
)

// Valid reports whether n is a valid network policy value.
func (n WebPublishNetwork) Valid() bool {
	return n == WebPublishNetworkDefault || n == WebPublishNetworkOffline || n == WebPublishNetworkStandard || n == WebPublishNetworkOpen
}

// WebPublishOutcomeStatus reports the final outcome of a web_publish tool call.
type WebPublishOutcomeStatus string

const (
	WebPublishOutcomePublished   WebPublishOutcomeStatus = "published"
	WebPublishOutcomeAutoUpdated WebPublishOutcomeStatus = "auto_updated"
	WebPublishOutcomeDeclined    WebPublishOutcomeStatus = "declined"
	WebPublishOutcomeCancelled   WebPublishOutcomeStatus = "cancelled"
	WebPublishOutcomeWithdrawn   WebPublishOutcomeStatus = "withdrawn"
	WebPublishOutcomeUnpublished WebPublishOutcomeStatus = "unpublished"
	WebPublishOutcomeListed      WebPublishOutcomeStatus = "listed"
)

// Valid reports whether s is a valid web_publish outcome status.
func (s WebPublishOutcomeStatus) Valid() bool {
	switch s {
	case WebPublishOutcomePublished, WebPublishOutcomeAutoUpdated, WebPublishOutcomeDeclined,
		WebPublishOutcomeCancelled, WebPublishOutcomeWithdrawn, WebPublishOutcomeUnpublished, WebPublishOutcomeListed:
		return true
	default:
		return false
	}
}

// WebPublishViewID identifies a live view card (view_...) in the calling conversation.
type WebPublishViewID string

// WebPublishFromView identifies a live view card in the calling conversation whose HTML component should be published.
type WebPublishFromView struct {
	ID      WebPublishViewID `json:"id"`
	Version int64            `json:"version"`
}

// WebPublishCaller identifies the assistant conversation or Agent session invoking web_publish.
type WebPublishCaller struct {
	MachineID wireids.MachineID
	SessionID wireids.SessionID
}

// WebPublishRequest is the validated input to WebPublishPort.Execute.
type WebPublishRequest struct {
	Action              WebPublishAction                      `json:"action,omitempty"`
	Title               string                                `json:"title,omitempty"`
	Summary             string                                `json:"summary,omitempty"`
	HTML                string                                `json:"html,omitempty"`
	SourcePath          string                                `json:"source_path,omitempty"`
	Machine             string                                `json:"machine,omitempty"`
	FromView            *WebPublishFromView                   `json:"from_view,omitempty"`
	TargetArtifactID    assistantwire.ArtifactID              `json:"target_artifact_id,omitempty"`
	DraftID             assistantwire.ArtifactDraftID         `json:"draft_id,omitempty"`
	NetworkLevel        WebPublishNetwork                     `json:"network_level,omitempty"`
	DownloadsPolicy     assistantwire.ArtifactDownloadsPolicy `json:"downloads_policy,omitempty"`
	SuggestedExpiryDays *int                                  `json:"suggested_expiry_days,omitempty"`
	Note                string                                `json:"note,omitempty"`
}

// WebPublishResult is the structured JSON returned to the assistant model.
type WebPublishResult struct {
	Status         WebPublishOutcomeStatus                  `json:"status"`
	DraftID        assistantwire.ArtifactDraftID            `json:"draft_id,omitempty"`
	ArtifactID     assistantwire.ArtifactID                 `json:"artifact_id,omitempty"`
	Version        int                                      `json:"version,omitempty"`
	URL            string                                   `json:"url,omitempty"`
	AutoUpdate     bool                                     `json:"auto_update,omitempty"`
	ExpiresAt      time.Time                                `json:"expires_at,omitzero"`
	NetworkLevel   string                                   `json:"network_level,omitempty"`
	AllowDownloads bool                                     `json:"allow_downloads,omitempty"`
	FallbackReason string                                   `json:"fallback_reason,omitempty"`
	Warnings       []assistantwire.ArtifactWarning          `json:"warnings,omitempty"`
	Artifacts      []assistantwire.ArtifactSummaryItem      `json:"artifacts,omitempty"`
	Drafts         []assistantwire.ArtifactDraftSummaryItem `json:"drafts,omitempty"`
	Message        string                                   `json:"message,omitempty"`
}

// WebPublishPort is the narrow core port backing the web-publishing built-in module.
type WebPublishPort interface {
	Available(ctx context.Context) bool
	CanDraft(ctx context.Context, caller WebPublishCaller) bool
	Execute(ctx context.Context, caller WebPublishCaller, req WebPublishRequest) (WebPublishResult, error)
	OnDraftSettled(ev assistantwire.ArtifactDraftSettledEvent)
}
