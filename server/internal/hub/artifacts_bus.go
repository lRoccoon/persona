package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func init() {
	handleTypedBus(assistantwire.MethodArtifactsConfig, "artifacts config: ", (*Hub).busArtifactsConfig)
	handleTypedBus(assistantwire.MethodArtifactsBlobsHas, "artifacts blobs has: ", (*Hub).busArtifactsBlobsHas)
	handleTypedBus(assistantwire.MethodArtifactsBlobPut, "artifacts blob put: ", (*Hub).busArtifactsBlobPut)
	handleTypedBus(assistantwire.MethodArtifactsDraftSubmit, "artifacts draft submit: ", (*Hub).busArtifactsDraftSubmit)
	handleTypedBus(assistantwire.MethodArtifactsDraftBindCard, "artifacts draft bind card: ", (*Hub).busArtifactsDraftBindCard)
	handleTypedBus(assistantwire.MethodArtifactsDraftWithdraw, "artifacts draft withdraw: ", (*Hub).busArtifactsDraftWithdraw)
	handleTypedBus(assistantwire.MethodArtifactsUnpublish, "artifacts unpublish: ", (*Hub).busArtifactsUnpublish)
	handleTypedBus(assistantwire.MethodArtifactsConversationList, "artifacts conversation list: ", (*Hub).busArtifactsConversationList)
}

func (h *Hub) requireArtifactManagerBus(c *busConn) error {
	if c == nil || c.ident.Role != bus.RoleManager {
		return &rpc.Error{Code: "forbidden", Message: "only managers can access web publishing drafting RPCs"}
	}
	if h.isMember() {
		return &rpc.Error{Code: "member_hub", Message: "web publishing is managed on the center hub"}
	}
	return nil
}

func (h *Hub) busArtifactsConfig(ctx context.Context, c *busConn, _ buswire.None) (assistantwire.ArtifactBusConfig, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactBusConfig{}, err
	}
	origin := h.artifactsOrigin()
	if origin == "" {
		return assistantwire.ArtifactBusConfig{Enabled: false}, nil
	}
	limits := h.artifactLimits()
	return assistantwire.ArtifactBusConfig{
		Enabled:         true,
		PublicOrigin:    origin,
		Mode:            h.cfg.Artifacts.effectiveMode(),
		DefaultNetwork:  h.cfg.Artifacts.effectiveDefaultNetwork(),
		DefaultExpiry:   7,
		MaxSiteBytes:    limits.MaxSiteBytes,
		MaxFileBytes:    limits.MaxFileBytes,
		MaxFilesPerSite: limits.MaxFilesPerSite,
		GloballyPaused:  h.artifacts.paused.Load(),
	}, nil
}

func (h *Hub) busArtifactsBlobsHas(ctx context.Context, c *busConn, p assistantwire.ArtifactBlobsHasParams) (assistantwire.ArtifactBlobsHasResult, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactBlobsHasResult{}, err
	}
	if h.artifactsOrigin() == "" {
		return assistantwire.ArtifactBlobsHasResult{}, &rpc.Error{Code: "disabled", Message: "web publishing is not configured on this hub"}
	}
	if len(p.Hashes) > 2000 {
		return assistantwire.ArtifactBlobsHasResult{}, &rpc.Error{Code: "invalid_request", Message: "too many hashes"}
	}
	valid := make([]string, 0, len(p.Hashes))
	for _, hash := range p.Hashes {
		if isValidArtifactSHA256(hash) {
			valid = append(valid, hash)
		}
	}
	s, ok := h.artifactStore()
	if !ok {
		return assistantwire.ArtifactBlobsHasResult{}, &rpc.Error{Code: "unavailable", Message: "artifact store unavailable"}
	}
	dbHas, err := s.HasArtifactBlobs(ctx, valid)
	if err != nil {
		return assistantwire.ArtifactBlobsHasResult{}, err
	}
	present := make([]string, 0, len(dbHas))
	for _, hash := range valid {
		if dbHas[hash] && h.artifactBlobExistsOnDisk(hash) {
			present = append(present, hash)
		}
	}
	return assistantwire.ArtifactBlobsHasResult{Present: present}, nil
}

func (h *Hub) busArtifactsBlobPut(ctx context.Context, c *busConn, p assistantwire.ArtifactBlobPutParams) (assistantwire.ArtifactBlobPutResult, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactBlobPutResult{}, err
	}
	if h.artifactsOrigin() == "" {
		return assistantwire.ArtifactBlobPutResult{}, &rpc.Error{Code: "disabled", Message: "web publishing is not configured on this hub"}
	}
	if !isValidArtifactSHA256(p.SHA256) {
		return assistantwire.ArtifactBlobPutResult{}, &rpc.Error{Code: "invalid_request", Message: "invalid sha256"}
	}
	limits := h.artifactLimits()
	if p.TotalBytes < 0 || p.TotalBytes > limits.MaxFileBytes {
		return assistantwire.ArtifactBlobPutResult{}, &rpc.Error{Code: "file_too_large", Message: "blob exceeds max_file_bytes"}
	}
	if p.Offset < 0 || p.Offset+int64(len(p.Data)) > p.TotalBytes {
		return assistantwire.ArtifactBlobPutResult{}, &rpc.Error{Code: "invalid_request", Message: "chunk exceeds declared total_bytes"}
	}

	key := c.managerID() + ":" + p.SHA256
	now := time.Now().UTC()

	h.artifacts.uploadsMu.Lock()
	if h.artifacts.uploads == nil {
		h.artifacts.uploads = map[string]*artifactChunkUpload{}
	}
	u := h.artifacts.uploads[key]
	if p.Offset == 0 {
		u = &artifactChunkUpload{
			sha256:     p.SHA256,
			totalBytes: p.TotalBytes,
			buf:        make([]byte, 0, p.TotalBytes),
			updatedAt:  now,
		}
		h.artifacts.uploads[key] = u
	}
	if u == nil || u.totalBytes != p.TotalBytes || u.received != p.Offset {
		h.artifacts.uploadsMu.Unlock()
		return assistantwire.ArtifactBlobPutResult{}, &rpc.Error{Code: "invalid_request", Message: "out-of-order chunk upload"}
	}
	u.buf = append(u.buf, p.Data...)
	u.received += int64(len(p.Data))
	u.updatedAt = now
	done := p.Done || u.received == u.totalBytes
	var full []byte
	if done {
		if u.received != u.totalBytes {
			h.artifacts.uploadsMu.Unlock()
			return assistantwire.ArtifactBlobPutResult{}, &rpc.Error{Code: "invalid_request", Message: "incomplete blob upload"}
		}
		full = u.buf
		delete(h.artifacts.uploads, key)
	}
	h.artifacts.uploadsMu.Unlock()

	if !done {
		return assistantwire.ArtifactBlobPutResult{SHA256: p.SHA256, SizeBytes: u.received, Complete: false}, nil
	}
	sum := sha256.Sum256(full)
	if hex.EncodeToString(sum[:]) != p.SHA256 {
		return assistantwire.ArtifactBlobPutResult{}, &rpc.Error{Code: "checksum_mismatch", Message: "uploaded blob sha256 mismatch"}
	}
	if _, err := h.putArtifactBlobBytes(ctx, full, limits.MaxTotalHubBytes, now); err != nil {
		if errors.Is(err, db.ErrArtifactQuotaExceeded) {
			return assistantwire.ArtifactBlobPutResult{}, &rpc.Error{Code: "quota_exceeded", Message: "hub published pages storage quota exceeded"}
		}
		return assistantwire.ArtifactBlobPutResult{}, err
	}
	return assistantwire.ArtifactBlobPutResult{SHA256: p.SHA256, SizeBytes: int64(len(full)), Complete: true}, nil
}

func errArtifactManagerOwnerUnbound() error {
	return &rpc.Error{
		Code:    "manager_owner_unbound",
		Message: "This assistant isn't bound to a sharing owner yet. Ask an administrator to bind it under Hub Admin › Sharing › Sharing owners › Assistants on the primary hub, then try again.",
	}
}

func (h *Hub) busArtifactsDraftSubmit(ctx context.Context, c *busConn, p assistantwire.ArtifactDraftSubmitParams) (assistantwire.ArtifactDraftSubmitResult, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactDraftSubmitResult{}, err
	}
	if h.artifactsOrigin() == "" {
		return assistantwire.ArtifactDraftSubmitResult{}, &rpc.Error{Code: "disabled", Message: "web publishing is not configured on this hub"}
	}
	s, ok := h.artifactStore()
	if !ok {
		return assistantwire.ArtifactDraftSubmitResult{}, &rpc.Error{Code: "unavailable", Message: "artifact store unavailable"}
	}
	issuer := h.hubID()
	ownerSubject, err := s.ResolveArtifactManagerOwner(ctx, issuer, c.managerID())
	if err != nil {
		if errors.Is(err, db.ErrOwnerAdmission) {
			return assistantwire.ArtifactDraftSubmitResult{}, errArtifactManagerOwnerUnbound()
		}
		return assistantwire.ArtifactDraftSubmitResult{}, err
	}

	limits := h.artifactLimits()
	entries, totalBytes, err := validateArtifactManifestEntries(p.Files, limits)
	if err != nil {
		return assistantwire.ArtifactDraftSubmitResult{}, &rpc.Error{Code: "invalid_bundle", Message: err.Error()}
	}

	// Verify every referenced blob exists and matches size, and load text files for scanning.
	scanInputs := make([]artifactFileInput, 0, len(entries))
	for i := range entries {
		data, err := h.readArtifactBlob(entries[i].SHA256)
		if err != nil {
			return assistantwire.ArtifactDraftSubmitResult{}, &rpc.Error{Code: "missing_blob", Message: fmt.Sprintf("missing blob %s for %s", entries[i].SHA256, entries[i].Path)}
		}
		if int64(len(data)) != entries[i].SizeBytes {
			return assistantwire.ArtifactDraftSubmitResult{}, &rpc.Error{Code: "invalid_bundle", Message: fmt.Sprintf("size mismatch for %s", entries[i].Path)}
		}
		if isArtifactTextFile(entries[i].Path, string(entries[i].ContentType)) {
			scanInputs = append(scanInputs, artifactFileInput{
				Path:        entries[i].Path,
				ContentType: string(entries[i].ContentType),
				Bytes:       data,
			})
		}
	}

	mode := h.cfg.Artifacts.effectiveMode()
	var warnings []assistantwire.ArtifactWarning
	if mode == "" || mode == artifactModePath {
		warnings = append(warnings, detectAbsoluteAssetWarnings(scanInputs)...)
	}
	hasSecretWarning := false
	if h.cfg.Artifacts.secretScanEnabled() {
		secFindings := scanArtifactSecrets(scanInputs)
		if len(secFindings) > 0 {
			hasSecretWarning = true
			warnings = append(warnings, secFindings...)
		}
	}

	sourceKind := p.SourceKind
	if sourceKind == "" {
		sourceKind = assistantwire.ArtifactSourceAssistantTool
	}
	if sourceKind != assistantwire.ArtifactSourceAssistantTool && sourceKind != assistantwire.ArtifactSourceAgentSession {
		return assistantwire.ArtifactDraftSubmitResult{}, &rpc.Error{Code: "invalid_request", Message: "invalid source_kind"}
	}

	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = "Untitled page"
	}
	if len(title) > 200 {
		title = title[:200]
	}
	summary := strings.TrimSpace(p.Summary)
	if len(summary) > 1000 {
		summary = summary[:1000]
	}
	machineID := strings.TrimSpace(string(p.MachineID))
	convID := strings.TrimSpace(string(p.ConversationID))
	sourceMachineName := rowText(strings.TrimSpace(p.SourceMachineName), 128)
	sourceSessionTitle := rowText(strings.TrimSpace(p.SourceSessionTitle), 200)
	sourceMachineName, sourceSessionTitle = h.resolveArtifactOriginDisplay(machineID, convID, sourceMachineName, sourceSessionTitle)
	sourceTodoID := rowText(strings.TrimSpace(string(p.SourceTodoID)), 128)
	sourceTodoTitle := rowText(strings.TrimSpace(p.SourceTodoTitle), 200)

	netLevel := strings.ToLower(strings.TrimSpace(p.NetworkLevel))
	if netLevel == "" {
		netLevel = h.cfg.Artifacts.effectiveDefaultNetwork()
	}
	if !validArtifactNetworkLevel(netLevel) {
		return assistantwire.ArtifactDraftSubmitResult{}, &rpc.Error{Code: "invalid_request", Message: "invalid network_level"}
	}
	if !p.DownloadsPolicy.Valid() {
		return assistantwire.ArtifactDraftSubmitResult{}, &rpc.Error{Code: "invalid_request", Message: "invalid downloads_policy"}
	}
	allowDL := h.cfg.Artifacts.DefaultAllowDownloads
	switch p.DownloadsPolicy {
	case assistantwire.ArtifactDownloadsAllow:
		allowDL = true
	case assistantwire.ArtifactDownloadsDeny:
		allowDL = false
	}
	suggestedDays := 7
	if p.SuggestedExpiryDays != nil {
		if _, valid := parseArtifactExpiryDays(*p.SuggestedExpiryDays, time.Now().UTC()); !valid {
			return assistantwire.ArtifactDraftSubmitResult{}, &rpc.Error{Code: "invalid_expiry", Message: "invalid suggested_expiry_days"}
		}
		suggestedDays = *p.SuggestedExpiryDays
	}

	manifestJSON, _ := json.Marshal(entries)
	warningsJSON, _ := json.Marshal(warnings)
	contentSHA := computeArtifactContentSHA256(entries, netLevel, allowDL)
	now := time.Now().UTC()

	// Check whether updating an existing artifact is eligible for direct auto-update.
	var fallbackReason string
	targetID := string(p.TargetArtifactID)
	if targetID != "" {
		target, err := s.GetArtifactForOwner(ctx, issuer, ownerSubject, targetID)
		if err != nil {
			if errors.Is(err, db.ErrArtifactNotFound) {
				return assistantwire.ArtifactDraftSubmitResult{}, &rpc.Error{Code: "not_found", Message: "target artifact not found"}
			}
			return assistantwire.ArtifactDraftSubmitResult{}, err
		}
		// Default network/downloads to target's current policy when caller omitted them on update.
		if strings.TrimSpace(p.NetworkLevel) == "" {
			netLevel = target.NetworkLevel
		}
		if p.DownloadsPolicy == assistantwire.ArtifactDownloadsInherit {
			allowDL = target.AllowDownloads
		}
		contentSHA = computeArtifactContentSHA256(entries, netLevel, allowDL)

		switch {
		case h.artifacts.paused.Load():
			fallbackReason = "globally_paused"
		case !p.Interactive:
			fallbackReason = "unattended_caller"
		case target.Status != "active" || (target.ExpiresAt != nil && !target.ExpiresAt.After(now)):
			fallbackReason = "artifact_inactive"
		case !target.AutoUpdateEnabled:
			fallbackReason = "auto_update_disabled"
		case !db.ArtifactAutoUpdateSourceKindMatches(target.AutoUpdateSourceKind, string(sourceKind)) ||
			target.AutoUpdateManager != c.managerID() ||
			target.AutoUpdateMachine != machineID ||
			target.AutoUpdateConversation != convID ||
			convID == "":
			fallbackReason = "conversation_changed"
		case artifactNetworkRankForHub(netLevel) > artifactNetworkRankForHub(target.NetworkLevel):
			fallbackReason = "network_escalated"
		case !target.AllowDownloads && allowDL:
			fallbackReason = "downloads_escalated"
		case hasSecretWarning:
			fallbackReason = "secret_warning"
		default:
			updated, err := s.AutoUpdateArtifact(ctx, db.ArtifactAutoUpdateInput{
				ArtifactID:     target.ArtifactID,
				Issuer:         issuer,
				OwnerSubject:   ownerSubject,
				SourceKind:     string(sourceKind),
				Manager:        c.managerID(),
				Machine:        machineID,
				MachineName:    sourceMachineName,
				Conversation:   convID,
				SessionTitle:   sourceSessionTitle,
				TodoID:         sourceTodoID,
				TodoTitle:      sourceTodoTitle,
				Title:          title,
				Summary:        summary,
				NetworkLevel:   netLevel,
				AllowDownloads: allowDL,
				EntryPath:      "index.html",
				ManifestJSON:   manifestJSON,
				ContentSHA256:  contentSHA,
				TotalBytes:     totalBytes,
				FileCount:      len(entries),
				Note:           strings.TrimSpace(p.Note),
				MaxVersions:    limits.MaxVersionsPerSite,
				Now:            now,
			})
			if err == nil {
				var pubURL string
				if rawTok, err := h.openArtifactLinkToken(updated.TokenSealed); err == nil {
					pubURL = h.artifactPublicURL(rawTok)
				}
				var expTime time.Time
				if updated.ExpiresAt != nil {
					expTime = *updated.ExpiresAt
				}
				return assistantwire.ArtifactDraftSubmitResult{
					Status:              assistantwire.ArtifactSubmitAutoUpdated,
					ContentSHA256:       updated.ContentSHA256,
					Warnings:            warnings,
					NetworkLevel:        updated.NetworkLevel,
					AllowDownloads:      updated.AllowDownloads,
					SuggestedExpiryDays: suggestedDays,
					FileCount:           updated.FileCount,
					TotalBytes:          updated.TotalBytes,
					ArtifactID:          assistantwire.ArtifactID(updated.ArtifactID),
					Version:             updated.CurrentVersion,
					URL:                 pubURL,
					ExpiresAt:           expTime,
				}, nil
			}
			if !errors.Is(err, db.ErrArtifactAutoUpdateBlocked) {
				return assistantwire.ArtifactDraftSubmitResult{}, err
			}
			fallbackReason = "auto_update_blocked"
		}
	}

	// Never allow auto-update opt-in for non-interactive callers or missing conversation IDs.
	allowAutoOptIn := p.Interactive && p.AllowAutoUpdateOptIn && convID != ""

	draft, err := s.CreateArtifactDraft(ctx, db.ArtifactDraftInput{
		Issuer:              issuer,
		OwnerSubject:        ownerSubject,
		SourceKind:          string(sourceKind),
		SourceManager:       c.managerID(),
		SourceMachine:       machineID,
		SourceMachineName:   sourceMachineName,
		SourceConversation:  convID,
		SourceSessionTitle:  sourceSessionTitle,
		SourceTodoID:        sourceTodoID,
		SourceTodoTitle:     sourceTodoTitle,
		AllowAutoUpdateOpt:  allowAutoOptIn,
		TargetArtifactID:    targetID,
		Title:               title,
		Summary:             summary,
		NetworkLevel:        netLevel,
		AllowDownloads:      allowDL,
		EntryPath:           "index.html",
		ManifestJSON:        manifestJSON,
		ContentSHA256:       contentSHA,
		TotalBytes:          totalBytes,
		FileCount:           len(entries),
		WarningsJSON:        warningsJSON,
		SuggestedExpiryDays: suggestedDays,
		FallbackReason:      fallbackReason,
		ExpiresAt:           now.Add(artifactDraftTTL),
		Now:                 now,
	}, limits.MaxPendingDraftsPerOwner)
	if err != nil {
		if errors.Is(err, db.ErrArtifactQuotaExceeded) {
			return assistantwire.ArtifactDraftSubmitResult{}, &rpc.Error{Code: "quota_exceeded", Message: "too many pending drafts"}
		}
		return assistantwire.ArtifactDraftSubmitResult{}, err
	}

	previewURL, err := h.mintPreviewURL(ctx, s, issuer, ownerSubject, "draft", draft.DraftID, draft.Revision, artifactDraftPreviewTTL, now)
	if err != nil {
		return assistantwire.ArtifactDraftSubmitResult{}, err
	}

	return assistantwire.ArtifactDraftSubmitResult{
		Status:               assistantwire.ArtifactSubmitPendingConfirmation,
		DraftID:              assistantwire.ArtifactDraftID(draft.DraftID),
		Revision:             draft.Revision,
		ContentSHA256:        draft.ContentSHA256,
		PreviewURL:           previewURL,
		FallbackReason:       fallbackReason,
		Warnings:             warnings,
		NetworkLevel:         draft.NetworkLevel,
		AllowDownloads:       draft.AllowDownloads,
		SuggestedExpiryDays:  draft.SuggestedExpiryDays,
		AllowAutoUpdateOptIn: draft.AllowAutoUpdateOptIn,
		FileCount:            draft.FileCount,
		TotalBytes:           draft.TotalBytes,
	}, nil
}

func artifactNetworkRankForHub(level string) int {
	switch level {
	case artifactNetOffline:
		return 0
	case artifactNetStandard:
		return 1
	case artifactNetOpen:
		return 2
	default:
		return 99
	}
}

func (h *Hub) busArtifactsDraftBindCard(ctx context.Context, c *busConn, p assistantwire.ArtifactDraftBindCardParams) (buswire.None, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return buswire.None{}, err
	}
	if p.DraftID == "" || p.InteractionID == "" || p.PublishLabel == "" || p.DeclineLabel == "" || p.ExpectedRevision <= 0 {
		return buswire.None{}, &rpc.Error{Code: "invalid_request", Message: "draft_id, expected_revision, interaction_id, publish_label and decline_label are required"}
	}
	s, ok := h.artifactStore()
	if !ok {
		return buswire.None{}, &rpc.Error{Code: "unavailable", Message: "artifact store unavailable"}
	}
	err := s.BindArtifactDraftInteraction(ctx, h.hubID(), c.managerID(), string(p.DraftID), p.ExpectedRevision, string(p.InteractionID), db.ArtifactInteractionBinding{
		QuestionText:     p.QuestionText,
		PublishLabel:     p.PublishLabel,
		PublishAutoLabel: p.PublishAutoLabel,
		DeclineLabel:     p.DeclineLabel,
	}, time.Now().UTC())
	if err != nil {
		if errors.Is(err, db.ErrArtifactDraftChanged) {
			return buswire.None{}, &rpc.Error{Code: "draft_changed", Message: "draft changed"}
		}
		if errors.Is(err, db.ErrArtifactInvalidState) {
			return buswire.None{}, &rpc.Error{Code: "invalid_state", Message: "auto-update option not permitted for this draft"}
		}
		if errors.Is(err, db.ErrArtifactNotFound) {
			return buswire.None{}, &rpc.Error{Code: "not_found", Message: "draft not found"}
		}
		return buswire.None{}, err
	}
	return buswire.None{}, nil
}

func (h *Hub) busArtifactsDraftWithdraw(ctx context.Context, c *busConn, p assistantwire.ArtifactDraftWithdrawParams) (assistantwire.ArtifactDraftWithdrawResult, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactDraftWithdrawResult{}, err
	}
	if p.DraftID == "" {
		return assistantwire.ArtifactDraftWithdrawResult{}, &rpc.Error{Code: "invalid_request", Message: "draft_id is required"}
	}
	s, ok := h.artifactStore()
	if !ok {
		return assistantwire.ArtifactDraftWithdrawResult{}, &rpc.Error{Code: "unavailable", Message: "artifact store unavailable"}
	}
	issuer := h.hubID()
	ownerSubject, err := s.ResolveArtifactManagerOwner(ctx, issuer, c.managerID())
	if err != nil {
		if errors.Is(err, db.ErrOwnerAdmission) {
			return assistantwire.ArtifactDraftWithdrawResult{}, errArtifactManagerOwnerUnbound()
		}
		return assistantwire.ArtifactDraftWithdrawResult{}, err
	}
	if p.SourceKind == assistantwire.ArtifactSourceAgentSession && (p.MachineID == "" || p.ConversationID == "") {
		return assistantwire.ArtifactDraftWithdrawResult{}, &rpc.Error{Code: "invalid_request", Message: "machine_id and conversation_id are required for agent_session draft withdrawal"}
	}
	draft, err := s.WithdrawArtifactDraftByManager(ctx, issuer, ownerSubject, c.managerID(), string(p.DraftID), string(p.SourceKind), string(p.MachineID), string(p.ConversationID), time.Now().UTC())
	if errors.Is(err, db.ErrArtifactNotFound) {
		return assistantwire.ArtifactDraftWithdrawResult{}, &rpc.Error{Code: "not_found", Message: "draft not found"}
	}
	if err != nil {
		return assistantwire.ArtifactDraftWithdrawResult{}, err
	}
	return assistantwire.ArtifactDraftWithdrawResult{
		DraftID:   assistantwire.ArtifactDraftID(draft.DraftID),
		Status:    assistantwire.ArtifactDraftStatus(draft.Status),
		Withdrawn: draft.Status == "withdrawn",
	}, nil
}

func (h *Hub) busArtifactsUnpublish(ctx context.Context, c *busConn, p assistantwire.ArtifactUnpublishParams) (assistantwire.ArtifactUnpublishResult, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactUnpublishResult{}, err
	}
	if !p.Interactive {
		return assistantwire.ArtifactUnpublishResult{}, &rpc.Error{Code: "forbidden", Message: "only interactive owner conversations can unpublish a live page"}
	}
	if p.ArtifactID == "" || p.ConversationID == "" {
		return assistantwire.ArtifactUnpublishResult{}, &rpc.Error{Code: "invalid_request", Message: "artifact_id and conversation_id are required"}
	}
	s, ok := h.artifactStore()
	if !ok {
		return assistantwire.ArtifactUnpublishResult{}, &rpc.Error{Code: "unavailable", Message: "artifact store unavailable"}
	}
	issuer := h.hubID()
	ownerSubject, err := s.ResolveArtifactManagerOwner(ctx, issuer, c.managerID())
	if err != nil {
		if errors.Is(err, db.ErrOwnerAdmission) {
			return assistantwire.ArtifactUnpublishResult{}, errArtifactManagerOwnerUnbound()
		}
		return assistantwire.ArtifactUnpublishResult{}, err
	}
	art, revokedNow, err := s.RevokeArtifactByAssistant(
		ctx, issuer, ownerSubject, c.managerID(), string(p.MachineID), string(p.ConversationID),
		string(p.ArtifactID), p.Reason, time.Now().UTC(),
	)
	if errors.Is(err, db.ErrArtifactNotFound) {
		return assistantwire.ArtifactUnpublishResult{}, &rpc.Error{Code: "not_found", Message: "published page not found"}
	}
	if errors.Is(err, db.ErrArtifactOriginMismatch) {
		return assistantwire.ArtifactUnpublishResult{}, &rpc.Error{Code: "origin_mismatch", Message: "only the conversation that published this page can take it down"}
	}
	if err != nil {
		return assistantwire.ArtifactUnpublishResult{}, err
	}
	return assistantwire.ArtifactUnpublishResult{
		ArtifactID:  assistantwire.ArtifactID(art.ArtifactID),
		Status:      assistantwire.ArtifactStatus(art.Status),
		Unpublished: revokedNow,
	}, nil
}

func (h *Hub) busArtifactsConversationList(ctx context.Context, c *busConn, p assistantwire.ArtifactConversationListParams) (assistantwire.ArtifactConversationListResult, error) {
	if err := h.requireArtifactManagerBus(c); err != nil {
		return assistantwire.ArtifactConversationListResult{}, err
	}
	s, ok := h.artifactStore()
	if !ok {
		return assistantwire.ArtifactConversationListResult{}, &rpc.Error{Code: "unavailable", Message: "artifact store unavailable"}
	}
	issuer := h.hubID()
	ownerSubject, err := s.ResolveArtifactManagerOwner(ctx, issuer, c.managerID())
	if err != nil {
		if errors.Is(err, db.ErrOwnerAdmission) {
			return assistantwire.ArtifactConversationListResult{}, errArtifactManagerOwnerUnbound()
		}
		return assistantwire.ArtifactConversationListResult{}, err
	}
	now := time.Now().UTC()
	arts, err := s.ListArtifactsForOwner(ctx, issuer, ownerSubject)
	if err != nil {
		return assistantwire.ArtifactConversationListResult{}, err
	}
	origins, err := s.ListArtifactOriginConversationsForOwner(ctx, issuer, ownerSubject)
	if err != nil {
		return assistantwire.ArtifactConversationListResult{}, err
	}
	drafts, err := s.ListArtifactDraftsForOwner(ctx, issuer, ownerSubject, now)
	if err != nil {
		return assistantwire.ArtifactConversationListResult{}, err
	}
	listSourceKind := p.SourceKind
	if listSourceKind == "" {
		listSourceKind = assistantwire.ArtifactSourceAssistantTool
	}
	artOut := make([]assistantwire.ArtifactSummaryItem, 0, len(arts))
	for _, a := range arts {
		sameConv := p.ConversationID != "" &&
			db.ArtifactAutoUpdateSourceKindMatches(a.AutoUpdateSourceKind, string(listSourceKind)) &&
			a.AutoUpdateManager == c.managerID() &&
			a.AutoUpdateMachine == string(p.MachineID) &&
			a.AutoUpdateConversation == string(p.ConversationID)
		if !sameConv && p.ConversationID != "" {
			if orig, ok := origins[a.ArtifactID]; ok &&
				orig.SourceKind == string(listSourceKind) &&
				orig.SourceManager == c.managerID() &&
				orig.SourceConversation == string(p.ConversationID) &&
				((listSourceKind == assistantwire.ArtifactSourceAgentSession && orig.SourceMachine != "" && orig.SourceMachine == string(p.MachineID)) ||
					(listSourceKind != assistantwire.ArtifactSourceAgentSession && (orig.SourceMachine == "" || p.MachineID == "" || orig.SourceMachine == string(p.MachineID)))) {
				sameConv = true
			}
		}
		if listSourceKind == assistantwire.ArtifactSourceAgentSession && !sameConv {
			continue
		}
		var expTime time.Time
		if a.ExpiresAt != nil {
			expTime = *a.ExpiresAt
		}
		machineName, sessionTitle := h.resolveArtifactOriginDisplay(a.SourceMachine, a.SourceSession, a.SourceMachineName, a.SourceSessionTitle)
		artOut = append(artOut, assistantwire.ArtifactSummaryItem{
			ArtifactID:         assistantwire.ArtifactID(a.ArtifactID),
			Title:              a.Title,
			Status:             assistantwire.ArtifactStatus(a.Status),
			CurrentVersion:     a.CurrentVersion,
			NetworkLevel:       a.NetworkLevel,
			AllowDownloads:     a.AllowDownloads,
			FileCount:          a.FileCount,
			TotalBytes:         a.TotalBytes,
			AutoUpdateEnabled:  a.AutoUpdateEnabled,
			SameConversation:   sameConv,
			SourceKind:         artifactSourceKindOf(a.SourceKind, a.AutoUpdateConversation),
			SourceMachineID:    wireids.MachineID(a.SourceMachine),
			SourceMachineName:  machineName,
			SourceSessionID:    wireids.SessionID(a.SourceSession),
			SourceSessionTitle: sessionTitle,
			SourceTodoID:       wireids.TodoID(a.SourceTodoID),
			SourceTodoTitle:    a.SourceTodoTitle,
			ExpiresAt:          expTime,
			UpdatedAt:          a.UpdatedAt,
		})
	}
	draftOut := make([]assistantwire.ArtifactDraftSummaryItem, 0, len(drafts))
	for _, d := range drafts {
		if listSourceKind == assistantwire.ArtifactSourceAgentSession {
			if d.SourceKind != string(assistantwire.ArtifactSourceAgentSession) ||
				d.SourceMachine != string(p.MachineID) ||
				d.SourceConversation != string(p.ConversationID) {
				continue
			}
		}
		machineName, sessionTitle := h.resolveArtifactOriginDisplay(d.SourceMachine, d.SourceConversation, d.SourceMachineName, d.SourceSessionTitle)
		draftOut = append(draftOut, assistantwire.ArtifactDraftSummaryItem{
			DraftID:            assistantwire.ArtifactDraftID(d.DraftID),
			Title:              d.Title,
			Status:             assistantwire.ArtifactDraftStatus(d.Status),
			Revision:           d.Revision,
			TargetArtifact:     assistantwire.ArtifactID(d.TargetArtifactID),
			NetworkLevel:       d.NetworkLevel,
			AllowDownloads:     d.AllowDownloads,
			FileCount:          d.FileCount,
			TotalBytes:         d.TotalBytes,
			SourceKind:         assistantwire.ArtifactSourceKind(d.SourceKind),
			SourceMachineID:    wireids.MachineID(d.SourceMachine),
			SourceMachineName:  machineName,
			SourceSessionID:    wireids.SessionID(d.SourceConversation),
			SourceSessionTitle: sessionTitle,
			SourceTodoID:       wireids.TodoID(d.SourceTodoID),
			SourceTodoTitle:    d.SourceTodoTitle,
			ExpiresAt:          d.ExpiresAt,
			UpdatedAt:          d.UpdatedAt,
		})
	}
	return assistantwire.ArtifactConversationListResult{
		Artifacts: artOut,
		Drafts:    draftOut,
	}, nil
}
