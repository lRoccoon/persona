// Package webpublishadapt implements modapi.WebPublishPort for drafting,
// owner-confirmed publishing, auto-updating, listing, and withdrawing static sites.
//
//persona:layer application
package webpublishadapt

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/filetransfer"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	configCacheEnabledTTL  = 30 * time.Second
	configCacheDisabledTTL = 5 * time.Second
	settlementWaitGrace    = 3 * time.Second
)

// HubClient is the narrow set of web publishing bus RPCs exposed by BusHub.
// Human-only actions (publish, restore, republish, auto-update toggle, network widening,
// enabling downloads) deliberately have no methods here.
type HubClient interface {
	ArtifactsConfig(ctx context.Context) (assistantwire.ArtifactBusConfig, error)
	ArtifactsBlobsHas(ctx context.Context, p assistantwire.ArtifactBlobsHasParams) (assistantwire.ArtifactBlobsHasResult, error)
	ArtifactsBlobPut(ctx context.Context, p assistantwire.ArtifactBlobPutParams) (assistantwire.ArtifactBlobPutResult, error)
	ArtifactsDraftSubmit(ctx context.Context, p assistantwire.ArtifactDraftSubmitParams) (assistantwire.ArtifactDraftSubmitResult, error)
	ArtifactsDraftBindCard(ctx context.Context, p assistantwire.ArtifactDraftBindCardParams) error
	ArtifactsDraftWithdraw(ctx context.Context, p assistantwire.ArtifactDraftWithdrawParams) (assistantwire.ArtifactDraftWithdrawResult, error)
	ArtifactsUnpublish(ctx context.Context, p assistantwire.ArtifactUnpublishParams) (assistantwire.ArtifactUnpublishResult, error)
	ArtifactsConversationList(ctx context.Context, p assistantwire.ArtifactConversationListParams) (assistantwire.ArtifactConversationListResult, error)
}

// Host provides the narrow core dependencies needed by webpublishadapt.
type Host interface {
	AssistantID() string
	CanonicalMachine(machine string) string
	ExecutionMachine(ctx context.Context, machine, session string) string
	Session(ctx context.Context, machine, id string) (proto.Session, bool)
	GuestOf(ctx context.Context, machine, session string) ([]string, bool, error)
	OutwardReader(ctx context.Context, machine, session string) bool
	PageRoutineOf(ctx context.Context, machine, session string) (string, string, bool, error)
	RoutineConversation(ctx context.Context, machine, session string) (bool, error)
	IsBackground(ctx context.Context, id string) bool
	SupervisionHoldKey(ctx context.Context, self string) string
	ConfirmOutboundOrErr(ctx context.Context, machine, self, targetMachine, targetSession, tool, text, summary string, args json.RawMessage, nothing string) error
	ReadViewHTML(ctx context.Context, machine, session, viewID string, version int64) (string, string, error)
	Devices(ctx context.Context) []assistantwire.Device
	PhysicalDevices() filetransfer.Physical
	MachineTrust(ctx context.Context, id string) error
	Call(ctx context.Context, device, method string, params, out any) error
	HubClient() HubClient
	AskQuestion(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	DismissQuestion(ctx context.Context, interactionID string)
	Lang(ctx context.Context) i18n.Lang
	Now() time.Time
}

type draftWaiter struct {
	draftID       assistantwire.ArtifactDraftID
	interactionID wireids.InteractionID
	once          sync.Once
	done          chan struct{}
	mu            sync.Mutex
	settled       bool
	event         assistantwire.ArtifactDraftSettledEvent
}

func (w *draftWaiter) resolve(ev assistantwire.ArtifactDraftSettledEvent) {
	w.once.Do(func() {
		w.mu.Lock()
		w.settled = true
		w.event = ev
		w.mu.Unlock()
		close(w.done)
	})
}

func (w *draftWaiter) get() (assistantwire.ArtifactDraftSettledEvent, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.event, w.settled
}

// Port implements modapi.WebPublishPort.
type Port struct {
	host Host

	cfgMu       sync.Mutex
	cfgCached   assistantwire.ArtifactBusConfig
	cfgCachedAt time.Time
	cfgValid    bool

	mu            sync.Mutex
	byDraft       map[assistantwire.ArtifactDraftID]*draftWaiter
	byInteraction map[wireids.InteractionID]*draftWaiter
	settledEarly  map[assistantwire.ArtifactDraftID]assistantwire.ArtifactDraftSettledEvent
}

// NewPort builds a WebPublishPort backed by host.
func NewPort(host Host) *Port {
	return &Port{
		host:          host,
		byDraft:       map[assistantwire.ArtifactDraftID]*draftWaiter{},
		byInteraction: map[wireids.InteractionID]*draftWaiter{},
		settledEarly:  map[assistantwire.ArtifactDraftID]assistantwire.ArtifactDraftSettledEvent{},
	}
}

func (p *Port) now() time.Time {
	if p != nil && p.host != nil {
		if t := p.host.Now(); !t.IsZero() {
			return t.UTC()
		}
	}
	return time.Now().UTC()
}

func (p *Port) isBuiltinManager() bool {
	if p == nil || p.host == nil {
		return false
	}
	id := p.host.AssistantID()
	return id == "" || id == assistantwire.AssistantID
}

// Available reports whether web publishing is configured and enabled on the center Hub.
func (p *Port) Available(ctx context.Context) bool {
	if !p.isBuiltinManager() {
		return false
	}
	hub := p.host.HubClient()
	if hub == nil {
		return false
	}
	now := p.now()
	p.cfgMu.Lock()
	if p.cfgValid {
		ttl := configCacheDisabledTTL
		if p.cfgCached.Enabled {
			ttl = configCacheEnabledTTL
		}
		if now.Sub(p.cfgCachedAt) < ttl {
			enabled := p.cfgCached.Enabled
			p.cfgMu.Unlock()
			return enabled
		}
	}
	p.cfgMu.Unlock()

	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cfg, err := hub.ArtifactsConfig(cctx)
	if err != nil {
		return false
	}
	p.cfgMu.Lock()
	p.cfgCached = cfg
	p.cfgCachedAt = now
	p.cfgValid = true
	p.cfgMu.Unlock()
	return cfg.Enabled
}

// OnDraftSettled receives Hub push notifications whenever a draft is published or declined
// (from either iPhone question card or Web App) and unblocks any waiting tool invocation.
func (p *Port) OnDraftSettled(ev assistantwire.ArtifactDraftSettledEvent) {
	if p == nil || (ev.DraftID == "" && ev.InteractionID == "") {
		return
	}
	p.mu.Lock()
	w := p.byDraft[ev.DraftID]
	if w == nil && ev.InteractionID != "" {
		w = p.byInteraction[ev.InteractionID]
	}
	if w == nil && ev.DraftID != "" {
		if len(p.settledEarly) > 64 {
			clear(p.settledEarly)
		}
		p.settledEarly[ev.DraftID] = ev
		p.mu.Unlock()
		return
	}
	var dismissID string
	if w != nil {
		dismissID = string(cmp.Or(ev.InteractionID, w.interactionID))
	}
	p.mu.Unlock()

	if w != nil {
		w.resolve(ev)
	}
	if dismissID != "" && p.host != nil {
		go p.host.DismissQuestion(context.Background(), dismissID)
	}
}

func (p *Port) registerWaiter(draftID assistantwire.ArtifactDraftID, interactionID wireids.InteractionID) *draftWaiter {
	w := &draftWaiter{
		draftID:       draftID,
		interactionID: interactionID,
		done:          make(chan struct{}),
	}
	p.mu.Lock()
	if ev, ok := p.settledEarly[draftID]; ok {
		delete(p.settledEarly, draftID)
		w.settled = true
		w.event = ev
		close(w.done)
	}
	p.byDraft[draftID] = w
	if interactionID != "" {
		p.byInteraction[interactionID] = w
	}
	p.mu.Unlock()
	return w
}

func (p *Port) unregisterWaiter(w *draftWaiter) {
	if w == nil {
		return
	}
	p.mu.Lock()
	if p.byDraft[w.draftID] == w {
		delete(p.byDraft, w.draftID)
	}
	if w.interactionID != "" && p.byInteraction[w.interactionID] == w {
		delete(p.byInteraction, w.interactionID)
	}
	p.mu.Unlock()
}

func (p *Port) checkCaller(ctx context.Context, caller modapi.WebPublishCaller) (canonMachine, session string, interactive bool, err error) {
	if !p.isBuiltinManager() {
		return "", "", false, errors.New("web_publish: only the built-in assistant may draft published web pages")
	}
	machine := strings.TrimSpace(string(caller.MachineID))
	session = strings.TrimSpace(string(caller.SessionID))
	if machine == "" || session == "" {
		return "", "", false, errors.New("web_publish: requires an active assistant conversation")
	}
	if sess, ok := p.host.Session(ctx, machine, session); !ok || !sess.Assistant {
		return "", "", false, errors.New("web_publish: only assistant conversations may draft published web pages")
	}
	if _, guest, gerr := p.host.GuestOf(ctx, machine, session); gerr != nil || guest {
		return "", "", false, errors.New("web_publish: meeting or group guest conversations cannot publish web pages")
	}
	if p.host.OutwardReader(ctx, machine, session) {
		return "", "", false, errors.New("web_publish: outward conversations (Inbox AI twin, Lark /agent, extensions) cannot publish web pages")
	}
	if _, _, pageRoutine, perr := p.host.PageRoutineOf(ctx, machine, session); perr != nil || pageRoutine {
		return "", "", false, errors.New("web_publish: dashboard routines cannot publish web pages")
	}

	routine, rerr := p.host.RoutineConversation(ctx, machine, session)
	background := p.host.IsBackground(ctx, p.host.SupervisionHoldKey(ctx, session))
	// Routines and background supervisor may only prepare drafts (never auto-update, never offer auto-update opt-in).
	interactive = rerr == nil && !routine && !background
	canonMachine = p.host.CanonicalMachine(machine)
	return canonMachine, session, interactive, nil
}

func (p *Port) resolveTargetMachine(ctx context.Context, callerMachine, query string) (string, error) {
	if query == "" {
		return p.host.CanonicalMachine(callerMachine), nil
	}
	phys := p.host.PhysicalDevices()
	if phys == nil {
		return "", fmt.Errorf("cannot resolve machine %q: physical devices unavailable", query)
	}
	raw := p.host.Devices(ctx)
	catalog := make([]devices.Summary, len(raw))
	for i, m := range raw {
		catalog[i] = devices.Summary{ID: m.ID, Name: m.Name, SSHHost: m.SSHHost, Home: m.Home, Online: m.Online}
	}
	id, name, ok := filetransfer.Target(phys, catalog, query)
	if !ok {
		return "", fmt.Errorf("no machine found matching %q", query)
	}
	if err := p.host.MachineTrust(ctx, id); err != nil {
		return "", fmt.Errorf("%s is not confirmed yet", name)
	}
	return id, nil
}

// Execute runs one web_publish tool call (publish, list, or withdraw).
func (p *Port) Execute(ctx context.Context, caller modapi.WebPublishCaller, req modapi.WebPublishRequest) (modapi.WebPublishResult, error) {
	canonMachine, session, interactive, err := p.checkCaller(ctx, caller)
	if err != nil {
		return modapi.WebPublishResult{}, err
	}
	if !req.Action.Valid() {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: invalid action %q (use publish, list, withdraw, or unpublish)", req.Action)
	}
	if !req.NetworkLevel.Valid() {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: invalid network_level %q (use offline, standard, or open)", req.NetworkLevel)
	}
	if !req.DownloadsPolicy.Valid() {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: invalid downloads_policy %q (use allow or deny)", req.DownloadsPolicy)
	}

	hub := p.host.HubClient()
	if hub == nil {
		return modapi.WebPublishResult{}, errors.New("web_publish: hub connection does not support web publishing")
	}
	cfg, err := hub.ArtifactsConfig(ctx)
	if err != nil {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: read hub configuration: %w", err)
	}
	if !cfg.Enabled {
		return modapi.WebPublishResult{}, errors.New("web_publish: web publishing is not configured on this hub")
	}

	action := req.Action
	if action == "" {
		action = modapi.WebPublishActionPublish
	}
	switch action {
	case modapi.WebPublishActionList:
		res, err := hub.ArtifactsConversationList(ctx, assistantwire.ArtifactConversationListParams{
			MachineID:      wireids.MachineID(canonMachine),
			ConversationID: wireids.ConversationID(session),
		})
		if err != nil {
			return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
		}
		return modapi.WebPublishResult{
			Status:    modapi.WebPublishOutcomeListed,
			Artifacts: res.Artifacts,
			Drafts:    res.Drafts,
		}, nil

	case modapi.WebPublishActionWithdraw:
		if strings.TrimSpace(string(req.DraftID)) == "" {
			return modapi.WebPublishResult{}, errors.New("web_publish: draft_id is required for action=withdraw")
		}
		res, err := hub.ArtifactsDraftWithdraw(ctx, assistantwire.ArtifactDraftWithdrawParams{
			DraftID:        req.DraftID,
			ConversationID: wireids.ConversationID(session),
		})
		if err != nil {
			return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
		}
		p.mu.Lock()
		w := p.byDraft[req.DraftID]
		var dismissID string
		if w != nil {
			dismissID = string(w.interactionID)
		}
		p.mu.Unlock()
		if w != nil {
			w.resolve(assistantwire.ArtifactDraftSettledEvent{
				DraftID:       req.DraftID,
				InteractionID: w.interactionID,
				Status:        assistantwire.ArtifactDraftWithdrawn,
			})
		}
		if dismissID != "" {
			p.host.DismissQuestion(ctx, dismissID)
		}
		return modapi.WebPublishResult{
			Status:  modapi.WebPublishOutcomeWithdrawn,
			DraftID: res.DraftID,
		}, nil

	case modapi.WebPublishActionUnpublish:
		if !interactive {
			return modapi.WebPublishResult{}, errors.New("web_publish: only interactive owner conversations may unpublish a live page")
		}
		if strings.TrimSpace(string(req.TargetArtifactID)) == "" {
			return modapi.WebPublishResult{}, errors.New("web_publish: target_artifact_id is required for action=unpublish")
		}
		res, err := hub.ArtifactsUnpublish(ctx, assistantwire.ArtifactUnpublishParams{
			ArtifactID:     req.TargetArtifactID,
			MachineID:      wireids.MachineID(canonMachine),
			ConversationID: wireids.ConversationID(session),
			Interactive:    interactive,
			Reason:         strings.TrimSpace(req.Note),
		})
		if err != nil {
			return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
		}
		msg := "Unpublished the page; its public link is now disabled."
		if !res.Unpublished {
			msg = "This page was already unpublished."
		}
		return modapi.WebPublishResult{
			Status:     modapi.WebPublishOutcomeUnpublished,
			ArtifactID: res.ArtifactID,
			Message:    msg,
		}, nil

	case modapi.WebPublishActionPublish:
		return p.executePublish(ctx, hub, cfg, caller, canonMachine, session, interactive, req)
	default:
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: unsupported action %q", action)
	}
}

func (p *Port) executePublish(
	ctx context.Context,
	hub HubClient,
	cfg assistantwire.ArtifactBusConfig,
	caller modapi.WebPublishCaller,
	canonMachine, session string,
	interactive bool,
	req modapi.WebPublishRequest,
) (modapi.WebPublishResult, error) {
	sourceCount := 0
	if strings.TrimSpace(req.HTML) != "" {
		sourceCount++
	}
	if strings.TrimSpace(req.SourcePath) != "" {
		sourceCount++
	}
	if req.FromView != nil {
		sourceCount++
	}
	if sourceCount != 1 {
		return modapi.WebPublishResult{}, errors.New("web_publish: specify exactly one of html, source_path, or from_view")
	}
	if req.SuggestedExpiryDays != nil {
		switch *req.SuggestedExpiryDays {
		case 0, 1, 7, 30:
		default:
			return modapi.WebPublishResult{}, errors.New("web_publish: suggested_expiry_days must be 1, 7, 30, or 0 (long-term)")
		}
	}

	limits := limitsFromConfig(cfg)
	title := strings.TrimSpace(req.Title)
	summary := strings.TrimSpace(req.Summary)

	var rawFiles []bundleFile
	switch {
	case strings.TrimSpace(req.HTML) != "":
		rawFiles = []bundleFile{{
			path:  "index.html",
			bytes: wrapHTMLIfFragment(req.HTML, title),
		}}
	case req.FromView != nil:
		if req.FromView.ID == "" || req.FromView.Version < 1 {
			return modapi.WebPublishResult{}, errors.New("web_publish: from_view requires id and positive version")
		}
		htmlBody, viewTitle, err := p.host.ReadViewHTML(ctx, string(caller.MachineID), session, string(req.FromView.ID), req.FromView.Version)
		if err != nil {
			return modapi.WebPublishResult{}, err
		}
		if title == "" {
			title = strings.TrimSpace(viewTitle)
		}
		rawFiles = []bundleFile{{
			path:  "index.html",
			bytes: wrapHTMLIfFragment(htmlBody, title),
		}}
	default:
		execMachine := p.host.ExecutionMachine(ctx, string(caller.MachineID), session)
		targetMachine, err := p.resolveTargetMachine(ctx, execMachine, strings.TrimSpace(req.Machine))
		if err != nil {
			return modapi.WebPublishResult{}, fmt.Errorf("web_publish: %w", err)
		}
		files, fallbackName, err := p.readSourcePath(ctx, targetMachine, strings.TrimSpace(req.SourcePath), limits)
		if err != nil {
			return modapi.WebPublishResult{}, fmt.Errorf("web_publish: %w", err)
		}
		if title == "" {
			title = strings.TrimSuffix(strings.TrimSuffix(fallbackName, ".zip"), ".html")
		}
		rawFiles = files
	}

	if title == "" {
		title = "Untitled page"
	}

	files, manifestEntries, err := prepareBundle(rawFiles, limits)
	if err != nil {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: %w", err)
	}

	// Enforce outbound privacy confirmation for sensitive spaces before uploading any bytes to Hub.
	rawArgs, _ := json.Marshal(req)
	if err := p.host.ConfirmOutboundOrErr(ctx, string(caller.MachineID), session, "", "", assistantwire.ArtifactToolName, bundlePreviewText(title, summary, files), "web_publish: "+title, rawArgs, "nothing was published"); err != nil {
		return modapi.WebPublishResult{}, err
	}

	if err := uploadMissingBlobs(ctx, hub, files); err != nil {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: %w", err)
	}

	submitRes, err := hub.ArtifactsDraftSubmit(ctx, assistantwire.ArtifactDraftSubmitParams{
		MachineID:            wireids.MachineID(canonMachine),
		ConversationID:       wireids.ConversationID(session),
		Interactive:          interactive,
		AllowAutoUpdateOptIn: interactive,
		TargetArtifactID:     req.TargetArtifactID,
		Title:                title,
		Summary:              summary,
		NetworkLevel:         string(req.NetworkLevel),
		DownloadsPolicy:      req.DownloadsPolicy,
		SuggestedExpiryDays:  req.SuggestedExpiryDays,
		Note:                 strings.TrimSpace(req.Note),
		Files:                manifestEntries,
	})
	if err != nil {
		return modapi.WebPublishResult{}, p.formatHubError(ctx, err)
	}

	if submitRes.Status == assistantwire.ArtifactSubmitAutoUpdated {
		return modapi.WebPublishResult{
			Status:         modapi.WebPublishOutcomeAutoUpdated,
			ArtifactID:     submitRes.ArtifactID,
			Version:        submitRes.Version,
			URL:            submitRes.URL,
			AutoUpdate:     true,
			ExpiresAt:      submitRes.ExpiresAt,
			NetworkLevel:   submitRes.NetworkLevel,
			AllowDownloads: submitRes.AllowDownloads,
			Warnings:       submitRes.Warnings,
			Message:        "Updated the published page automatically.",
		}, nil
	}

	card := buildConfirmCard(p.host.Lang(ctx), p.now(), canonMachine, session, title, summary, req.TargetArtifactID, submitRes)
	ixID := wireids.InteractionID(card.interaction.ID)
	waiter := p.registerWaiter(submitRes.DraftID, ixID)
	defer p.unregisterWaiter(waiter)

	if err := hub.ArtifactsDraftBindCard(ctx, assistantwire.ArtifactDraftBindCardParams{
		DraftID:          submitRes.DraftID,
		ExpectedRevision: submitRes.Revision,
		InteractionID:    ixID,
		QuestionText:     card.questionText,
		PublishLabel:     card.publishLabel,
		PublishAutoLabel: card.publishAutoLabel,
		DeclineLabel:     card.declineLabel,
	}); err != nil {
		return modapi.WebPublishResult{}, fmt.Errorf("web_publish: bind confirmation card: %w", err)
	}

	resolution, askErr := p.host.AskQuestion(ctx, card.interaction)

	// Wait briefly for Hub's EventArtifactDraftSettled if AskQuestion finished with an answer
	// before the async bus notification arrived.
	settled, hasSettled := waiter.get()
	if !hasSettled && askErr == nil && !resolution.Cancel && !resolution.Dismiss {
		timer := time.NewTimer(settlementWaitGrace)
		select {
		case <-waiter.done:
			settled, hasSettled = waiter.get()
		case <-timer.C:
			settled, hasSettled = waiter.get()
		case <-ctx.Done():
		}
		timer.Stop()
	} else if !hasSettled {
		// Check once more non-blockingly in case settlement raced with cancel/dismiss.
		settled, hasSettled = waiter.get()
	}

	if hasSettled {
		switch settled.Status {
		case assistantwire.ArtifactDraftPublished:
			return modapi.WebPublishResult{
				Status:         modapi.WebPublishOutcomePublished,
				DraftID:        submitRes.DraftID,
				ArtifactID:     settled.ArtifactID,
				Version:        settled.Version,
				URL:            settled.URL,
				AutoUpdate:     settled.AutoUpdate,
				ExpiresAt:      settled.ExpiresAt,
				NetworkLevel:   submitRes.NetworkLevel,
				AllowDownloads: submitRes.AllowDownloads,
				FallbackReason: submitRes.FallbackReason,
				Warnings:       submitRes.Warnings,
				Message:        "Published after owner confirmation.",
			}, nil
		case assistantwire.ArtifactDraftWithdrawn:
			return modapi.WebPublishResult{
				Status:  modapi.WebPublishOutcomeWithdrawn,
				DraftID: submitRes.DraftID,
				Message: "Draft was withdrawn before publishing.",
			}, nil
		default:
			return modapi.WebPublishResult{
				Status:         modapi.WebPublishOutcomeDeclined,
				DraftID:        submitRes.DraftID,
				FallbackReason: submitRes.FallbackReason,
				Warnings:       submitRes.Warnings,
				Message:        "The owner chose not to publish this page.",
			}, nil
		}
	}

	// Never return a public URL when confirmation was cancelled, timed out, or not settled.
	return modapi.WebPublishResult{
		Status:         modapi.WebPublishOutcomeCancelled,
		DraftID:        submitRes.DraftID,
		FallbackReason: submitRes.FallbackReason,
		Warnings:       submitRes.Warnings,
		Message:        "Confirmation ended without publishing; no public page was created.",
	}, nil
}

func (p *Port) formatHubError(ctx context.Context, err error) error {
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == "manager_owner_unbound" {
		return errors.New(i18n.T(p.host.Lang(ctx).Or(i18n.En), "artifacts.manager_owner_unbound"))
	}
	return fmt.Errorf("web_publish: %w", err)
}
