package webpublishadapt_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/filetransfer"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakeHubClient struct {
	mu           sync.Mutex
	cfg          assistantwire.ArtifactBusConfig
	cfgErr       error
	blobs        map[string][]byte
	uploads      map[string][]byte
	putChunks    int
	lastSubmit   assistantwire.ArtifactDraftSubmitParams
	submitRes    assistantwire.ArtifactDraftSubmitResult
	submitErr    error
	bindCalls    []assistantwire.ArtifactDraftBindCardParams
	bindErr      error
	withdrawRes  assistantwire.ArtifactDraftWithdrawResult
	withdrawErr  error
	unpublishRes assistantwire.ArtifactUnpublishResult
	unpublishErr error
	lastUnpub    assistantwire.ArtifactUnpublishParams
	listRes      assistantwire.ArtifactConversationListResult
	listErr      error
	order        []string
}

func newFakeHubClient() *fakeHubClient {
	return &fakeHubClient{
		cfg: assistantwire.ArtifactBusConfig{
			Enabled:         true,
			PublicOrigin:    "https://pages.example.com",
			Mode:            "path",
			DefaultNetwork:  "standard",
			DefaultExpiry:   7,
			MaxSiteBytes:    50 << 20,
			MaxFileBytes:    10 << 20,
			MaxFilesPerSite: 500,
		},
		blobs:   map[string][]byte{},
		uploads: map[string][]byte{},
	}
}

func (f *fakeHubClient) ArtifactsConfig(context.Context) (assistantwire.ArtifactBusConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cfgErr != nil {
		return assistantwire.ArtifactBusConfig{}, f.cfgErr
	}
	return f.cfg, nil
}

func (f *fakeHubClient) ArtifactsBlobsHas(_ context.Context, p assistantwire.ArtifactBlobsHasParams) (assistantwire.ArtifactBlobsHasResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var present []string
	for _, h := range p.Hashes {
		if _, ok := f.blobs[h]; ok {
			present = append(present, h)
		}
	}
	return assistantwire.ArtifactBlobsHasResult{Present: present}, nil
}

func (f *fakeHubClient) ArtifactsBlobPut(_ context.Context, p assistantwire.ArtifactBlobPutParams) (assistantwire.ArtifactBlobPutResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putChunks++
	if p.Offset == 0 {
		f.uploads[p.SHA256] = append([]byte(nil), p.Data...)
	} else {
		f.uploads[p.SHA256] = append(f.uploads[p.SHA256], p.Data...)
	}
	buf := f.uploads[p.SHA256]
	if p.Done || int64(len(buf)) == p.TotalBytes {
		sum := sha256.Sum256(buf)
		if hex.EncodeToString(sum[:]) != p.SHA256 {
			return assistantwire.ArtifactBlobPutResult{}, errors.New("checksum mismatch")
		}
		f.blobs[p.SHA256] = buf
		delete(f.uploads, p.SHA256)
		return assistantwire.ArtifactBlobPutResult{SHA256: p.SHA256, SizeBytes: int64(len(buf)), Complete: true}, nil
	}
	return assistantwire.ArtifactBlobPutResult{SHA256: p.SHA256, SizeBytes: int64(len(buf)), Complete: false}, nil
}

func (f *fakeHubClient) ArtifactsDraftSubmit(_ context.Context, p assistantwire.ArtifactDraftSubmitParams) (assistantwire.ArtifactDraftSubmitResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "submit")
	f.lastSubmit = p
	if f.submitErr != nil {
		return assistantwire.ArtifactDraftSubmitResult{}, f.submitErr
	}
	return f.submitRes, nil
}

func (f *fakeHubClient) ArtifactsDraftBindCard(_ context.Context, p assistantwire.ArtifactDraftBindCardParams) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "bind")
	f.bindCalls = append(f.bindCalls, p)
	return f.bindErr
}

func (f *fakeHubClient) ArtifactsDraftWithdraw(_ context.Context, p assistantwire.ArtifactDraftWithdrawParams) (assistantwire.ArtifactDraftWithdrawResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.withdrawErr != nil {
		return assistantwire.ArtifactDraftWithdrawResult{}, f.withdrawErr
	}
	if f.withdrawRes.DraftID == "" {
		return assistantwire.ArtifactDraftWithdrawResult{DraftID: p.DraftID, Status: assistantwire.ArtifactDraftWithdrawn, Withdrawn: true}, nil
	}
	return f.withdrawRes, nil
}

func (f *fakeHubClient) ArtifactsUnpublish(_ context.Context, p assistantwire.ArtifactUnpublishParams) (assistantwire.ArtifactUnpublishResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastUnpub = p
	if f.unpublishErr != nil {
		return assistantwire.ArtifactUnpublishResult{}, f.unpublishErr
	}
	if f.unpublishRes.ArtifactID == "" {
		return assistantwire.ArtifactUnpublishResult{ArtifactID: p.ArtifactID, Status: assistantwire.ArtifactStatusRevoked, Unpublished: true}, nil
	}
	return f.unpublishRes, nil
}

func (f *fakeHubClient) ArtifactsConversationList(_ context.Context, _ assistantwire.ArtifactConversationListParams) (assistantwire.ArtifactConversationListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return assistantwire.ArtifactConversationListResult{}, f.listErr
	}
	return f.listRes, nil
}

type fakeOriginRecord struct {
	machineID string
	origin    string
	ref       string
	ext       string
	found     bool
}

type fakeParentRef struct {
	machineID string
	sessionID string
	origin    string
	found     bool
}

type fakeHost struct {
	mu                sync.Mutex
	builtin           bool
	assistantSession  bool
	sessionMissing    bool
	sessions          map[string]proto.Session // key: machine+"/"+id or id
	devices           []assistantwire.Device
	machineTrustErr   error
	guest             bool
	guestBySession    map[string]bool
	guestErr          error
	outward           bool
	outwardBySession  map[string]bool
	origins           map[string]fakeOriginRecord
	originErr         error
	reporters         map[string]bool
	reporterErr       error
	externalAgents    map[string]bool
	externalAgentErr  error
	inboxLinked       map[string]bool
	inboxErr          error
	todoLinks         map[string][]webpublishadapt.TodoOriginInfo
	todoErr           error
	parents           map[string]fakeParentRef
	parentErr         error
	pageRoutine       bool
	pageRoutineBySess map[string]bool
	pageRoutineErr    error
	routine           bool
	routineBySession  map[string]bool
	routineErr        error
	background        bool
	backgroundBySess  map[string]bool
	privacyErr        error
	privacyCalls      int
	lang              i18n.Lang
	hub               *fakeHubClient
	viewHTML          string
	viewTitle         string
	viewErr           error
	pack              proto.FilePack
	packBytes         []byte
	packErr           error
	packDoneCalled    int
	lastPackDevice    string
	lastPackReq       proto.FilePackRequest
	askFn             func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	asked             []proto.Interaction
	dismissed         []string
	dismissedCh       chan string
	order             []string
}

func newFakeHost(hub *fakeHubClient) *fakeHost {
	return &fakeHost{
		builtin:          true,
		assistantSession: true,
		lang:             i18n.Lang("en"),
		hub:              hub,
		dismissedCh:      make(chan string, 4),
	}
}

func (h *fakeHost) AssistantID() string {
	if h.builtin {
		return assistantwire.AssistantID
	}
	return "custom-manager"
}
func (h *fakeHost) CanonicalMachine(m string) string                               { return m }
func (h *fakeHost) ExecutionMachine(_ context.Context, m, _ string, _ bool) string { return m }
func (h *fakeHost) Session(_ context.Context, m, id string) (proto.Session, bool) {
	if h.sessions != nil {
		if s, ok := h.sessions[m+"/"+id]; ok {
			return s, true
		}
		if s, ok := h.sessions[id]; ok {
			return s, true
		}
		return proto.Session{}, false
	}
	if h.sessionMissing {
		return proto.Session{}, false
	}
	return proto.Session{MachineID: m, SessionID: id, Assistant: h.assistantSession}, true
}
func (h *fakeHost) GuestOf(_ context.Context, _, s string) ([]string, bool, error) {
	if h.guestErr != nil {
		return nil, false, h.guestErr
	}
	if h.guestBySession[s] {
		return nil, true, nil
	}
	return nil, h.guest, nil
}
func (h *fakeHost) OutwardReader(_ context.Context, _, s string) bool {
	if h.outwardBySession[s] {
		return true
	}
	return h.outward
}
func (h *fakeHost) ConversationOrigin(_ context.Context, _, s string) (string, string, string, string, bool, error) {
	if h.originErr != nil {
		return "", "", "", "", false, h.originErr
	}
	if rec, ok := h.origins[s]; ok {
		return rec.machineID, rec.origin, rec.ref, rec.ext, rec.found, nil
	}
	return "", "", "", "", false, nil
}
func (h *fakeHost) IsReporter(_ context.Context, s string) (bool, error) {
	if h.reporterErr != nil {
		return false, h.reporterErr
	}
	return h.reporters[s], nil
}
func (h *fakeHost) ExternalAgentOrigin(_ context.Context, m, s string) (string, string, bool, error) {
	if h.externalAgentErr != nil {
		return "", "", false, h.externalAgentErr
	}
	if h.externalAgents[m+"/"+s] || h.externalAgents[s] {
		return "extension", "ext_demo", true, nil
	}
	return "", "", false, nil
}
func (h *fakeHost) InboxSessionLinked(_ context.Context, m, s string, _ bool) (bool, error) {
	if h.inboxErr != nil {
		return false, h.inboxErr
	}
	return h.inboxLinked[m+"/"+s] || h.inboxLinked[s], nil
}
func (h *fakeHost) AgentTodoLinks(_ context.Context, m, s, _ string) ([]webpublishadapt.TodoOriginInfo, error) {
	if h.todoErr != nil {
		return nil, h.todoErr
	}
	if list, ok := h.todoLinks[m+"/"+s]; ok {
		return list, nil
	}
	return h.todoLinks[s], nil
}
func (h *fakeHost) AgentParentSession(_ context.Context, m, s string) (string, string, string, bool, error) {
	if h.parentErr != nil {
		return "", "", "", false, h.parentErr
	}
	if ref, ok := h.parents[m+"/"+s]; ok {
		return ref.machineID, ref.sessionID, ref.origin, ref.found, nil
	}
	if ref, ok := h.parents[s]; ok {
		return ref.machineID, ref.sessionID, ref.origin, ref.found, nil
	}
	return "", "", "", false, nil
}
func (h *fakeHost) PageRoutineOf(_ context.Context, _, s string) (string, string, bool, error) {
	if h.pageRoutineErr != nil {
		return "", "", false, h.pageRoutineErr
	}
	if h.pageRoutine || h.pageRoutineBySess[s] {
		return "rt", "pg", true, nil
	}
	return "", "", false, nil
}
func (h *fakeHost) RoutineConversation(_ context.Context, _, s string) (bool, error) {
	if h.routineErr != nil {
		return false, h.routineErr
	}
	return h.routine || h.routineBySession[s], nil
}
func (h *fakeHost) IsBackground(_ context.Context, s string) bool {
	return h.background || h.backgroundBySess[s]
}
func (h *fakeHost) SupervisionHoldKey(_ context.Context, s string) string { return s }
func (h *fakeHost) ConfirmOutboundOrErr(_ context.Context, _, _, _, _, _, _, _ string, _ json.RawMessage, _ string) error {
	h.mu.Lock()
	h.privacyCalls++
	h.mu.Unlock()
	return h.privacyErr
}
func (h *fakeHost) ReadViewHTML(_ context.Context, _, _, _ string, _ int64) (string, string, error) {
	return h.viewHTML, h.viewTitle, h.viewErr
}
func (h *fakeHost) Devices(context.Context) []assistantwire.Device { return h.devices }
func (h *fakeHost) PhysicalDevices() filetransfer.Physical         { return nil }
func (h *fakeHost) MachineTrust(context.Context, string) error     { return h.machineTrustErr }
func (h *fakeHost) Call(_ context.Context, device, method string, params, out any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch method {
	case proto.MethodFilePack:
		h.lastPackDevice = device
		if req, ok := params.(proto.FilePackRequest); ok {
			h.lastPackReq = req
		}
		if h.packErr != nil {
			return h.packErr
		}
		if dst, ok := out.(*proto.FilePack); ok {
			*dst = h.pack
		}
		return nil
	case "file.chunk":
		req := params.(proto.FileChunkRequest)
		end := int(req.Offset) + req.Length
		if end > len(h.packBytes) {
			end = len(h.packBytes)
		}
		chunk := proto.FileChunk{
			Path:     req.Path,
			Size:     int64(len(h.packBytes)),
			Revision: h.pack.Revision,
			Offset:   req.Offset,
			Data:     h.packBytes[req.Offset:end],
		}
		if dst, ok := out.(*proto.FileChunk); ok {
			*dst = chunk
		}
		return nil
	case proto.MethodFilePackDone:
		h.packDoneCalled++
		return nil
	default:
		return errors.New("unexpected device call " + method)
	}
}
func (h *fakeHost) HubClient() webpublishadapt.HubClient {
	if h.hub == nil {
		return nil
	}
	return h.hub
}
func (h *fakeHost) AskQuestion(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	h.mu.Lock()
	h.asked = append(h.asked, ix)
	if h.hub != nil {
		h.hub.mu.Lock()
		h.hub.order = append(h.hub.order, "ask")
		h.hub.mu.Unlock()
	}
	fn := h.askFn
	h.mu.Unlock()
	if fn != nil {
		return fn(ctx, ix)
	}
	return proto.Resolution{Cancel: true}, nil
}
func (h *fakeHost) DismissQuestion(_ context.Context, interactionID string) {
	h.mu.Lock()
	h.dismissed = append(h.dismissed, interactionID)
	ch := h.dismissedCh
	h.mu.Unlock()
	if ch != nil {
		select {
		case ch <- interactionID:
		default:
		}
	}
}
func (h *fakeHost) Lang(context.Context) i18n.Lang { return h.lang }
func (h *fakeHost) Now() time.Time                 { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }

func makeZipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestPortAvailableFollowsHubConfig(t *testing.T) {
	hub := newFakeHubClient()
	host := newFakeHost(hub)
	p := webpublishadapt.NewPort(host)

	if !p.Available(context.Background()) {
		t.Fatal("expected Available() == true when hub enabled")
	}

	hubOff := newFakeHubClient()
	hubOff.cfg.Enabled = false
	pOff := webpublishadapt.NewPort(newFakeHost(hubOff))
	if pOff.Available(context.Background()) {
		t.Fatal("expected Available() == false when hub disabled")
	}

	hostNonBuiltin := newFakeHost(hub)
	hostNonBuiltin.builtin = false
	if webpublishadapt.NewPort(hostNonBuiltin).Available(context.Background()) {
		t.Fatal("expected Available() == false for non-builtin manager")
	}
}

func TestPortRefusesExcludedConversations(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*fakeHost)
		caller modapi.WebPublishCaller
	}{
		{
			name:   "non-builtin manager",
			mutate: func(h *fakeHost) { h.builtin = false },
			caller: modapi.WebPublishCaller{MachineID: "m1", SessionID: "s1"},
		},
		{
			name:   "missing session",
			mutate: func(h *fakeHost) {},
			caller: modapi.WebPublishCaller{MachineID: "m1", SessionID: ""},
		},
		{
			name:   "unrecognized session fails closed",
			mutate: func(h *fakeHost) { h.sessionMissing = true },
			caller: modapi.WebPublishCaller{MachineID: "m1", SessionID: "s1"},
		},
		{
			name:   "meeting or group guest",
			mutate: func(h *fakeHost) { h.guest = true },
			caller: modapi.WebPublishCaller{MachineID: "m1", SessionID: "s1"},
		},
		{
			name:   "guest lookup error fails closed",
			mutate: func(h *fakeHost) { h.guestErr = errors.New("lookup failed") },
			caller: modapi.WebPublishCaller{MachineID: "m1", SessionID: "s1"},
		},
		{
			name:   "outward reader (Inbox AI twin, Lark /agent, extension)",
			mutate: func(h *fakeHost) { h.outward = true },
			caller: modapi.WebPublishCaller{MachineID: "m1", SessionID: "s1"},
		},
		{
			name:   "page-bound dashboard routine",
			mutate: func(h *fakeHost) { h.pageRoutine = true },
			caller: modapi.WebPublishCaller{MachineID: "m1", SessionID: "s1"},
		},
		{
			name:   "sensitive space privacy refused",
			mutate: func(h *fakeHost) { h.privacyErr = errors.New("privacy check denied") },
			caller: modapi.WebPublishCaller{MachineID: "m1", SessionID: "s1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub := newFakeHubClient()
			host := newFakeHost(hub)
			tc.mutate(host)
			p := webpublishadapt.NewPort(host)
			_, err := p.Execute(context.Background(), tc.caller, modapi.WebPublishRequest{
				Title: "Demo",
				HTML:  "<!doctype html><html><body>hi</body></html>",
			})
			if err == nil {
				t.Fatalf("expected refusal for %s", tc.name)
			}
			if len(hub.bindCalls) != 0 || len(host.asked) != 0 {
				t.Fatalf("excluded caller must not bind or ask card")
			}
		})
	}
}

func TestPortFirstPublishBindsCardBeforeAskAndReturnsPublishedURLOnPhoneConfirm(t *testing.T) {
	hub := newFakeHubClient()
	hub.submitRes = assistantwire.ArtifactDraftSubmitResult{
		Status:               assistantwire.ArtifactSubmitPendingConfirmation,
		DraftID:              "drf_01",
		Revision:             1,
		ContentSHA256:        "abc123",
		PreviewURL:           "https://pages.example.com/p/prevtok01/",
		NetworkLevel:         "standard",
		AllowDownloads:       false,
		SuggestedExpiryDays:  7,
		AllowAutoUpdateOptIn: true,
		FileCount:            1,
		TotalBytes:           44,
	}
	host := newFakeHost(hub)
	p := webpublishadapt.NewPort(host)

	host.askFn = func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
		if ix.Kind != proto.IxQuestion {
			t.Errorf("card kind = %q, want question", ix.Kind)
		}
		if ix.ToolName != assistantwire.ArtifactToolName {
			t.Errorf("tool name = %q, want %q", ix.ToolName, assistantwire.ArtifactToolName)
		}
		if ix.Format != "markdown" {
			t.Errorf("format = %q, want markdown", ix.Format)
		}
		if len(ix.Questions) != 1 {
			t.Fatalf("questions len = %d, want 1", len(ix.Questions))
		}
		q := ix.Questions[0]
		if !strings.Contains(q.Question, "https://pages.example.com/p/prevtok01/") {
			t.Errorf("question markdown missing preview URL: %s", q.Question)
		}
		if len(q.Options) != 3 {
			t.Fatalf("options len = %d, want 3 (publish, publish+auto, decline)", len(q.Options))
		}
		// Simulate Hub's artifactInteractionGate emitting EventArtifactDraftSettled when owner taps option 2.
		p.OnDraftSettled(assistantwire.ArtifactDraftSettledEvent{
			DraftID:        "drf_01",
			InteractionID:  wireids.InteractionID(ix.ID),
			ConversationID: "conv-1",
			Status:         assistantwire.ArtifactDraftPublished,
			ArtifactID:     "art_01",
			Version:        1,
			AutoUpdate:     true,
			URL:            "https://pages.example.com/s/pubtok01/",
		})
		return proto.Resolution{Answers: map[string]string{q.Question: q.Options[1].Label}}, nil
	}

	res, err := p.Execute(context.Background(), modapi.WebPublishCaller{
		MachineID: "mac-1",
		SessionID: "conv-1",
	}, modapi.WebPublishRequest{
		Title: "Quarterly Report",
		HTML:  "<!doctype html><html><body>ok</body></html>",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Status != modapi.WebPublishOutcomePublished {
		t.Fatalf("status = %q, want published", res.Status)
	}
	if res.ArtifactID != "art_01" || res.Version != 1 || !res.AutoUpdate || res.URL != "https://pages.example.com/s/pubtok01/" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if strings.Join(hub.order, ",") != "submit,bind,ask" {
		t.Fatalf("call order = %v, want [submit bind ask]", hub.order)
	}
	if len(hub.bindCalls) != 1 || hub.bindCalls[0].PublishAutoLabel == "" {
		t.Fatalf("expected bind card with PublishAutoLabel: %+v", hub.bindCalls)
	}
	if !hub.lastSubmit.Interactive || !hub.lastSubmit.AllowAutoUpdateOptIn {
		t.Fatalf("interactive owner chat must send Interactive=true and AllowAutoUpdateOptIn=true")
	}
}

func TestPortWebAppSettlementDismissesPhoneCardAndUnblocksAsk(t *testing.T) {
	hub := newFakeHubClient()
	hub.submitRes = assistantwire.ArtifactDraftSubmitResult{
		Status:               assistantwire.ArtifactSubmitPendingConfirmation,
		DraftID:              "drf_web",
		Revision:             1,
		ContentSHA256:        "sha_web",
		PreviewURL:           "https://pages.example.com/p/prevweb/",
		NetworkLevel:         "standard",
		SuggestedExpiryDays:  7,
		AllowAutoUpdateOptIn: true,
		FileCount:            1,
		TotalBytes:           30,
	}
	host := newFakeHost(hub)
	p := webpublishadapt.NewPort(host)

	unblock := make(chan struct{})
	host.askFn = func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
		go func() {
			p.OnDraftSettled(assistantwire.ArtifactDraftSettledEvent{
				DraftID:       "drf_web",
				InteractionID: wireids.InteractionID(ix.ID),
				Status:        assistantwire.ArtifactDraftPublished,
				ArtifactID:    "art_web",
				Version:       1,
				URL:           "https://pages.example.com/s/webpub/",
			})
			close(unblock)
		}()
		<-unblock
		return proto.Resolution{Dismiss: true}, nil
	}

	res, err := p.Execute(context.Background(), modapi.WebPublishCaller{
		MachineID: "mac-1",
		SessionID: "conv-1",
	}, modapi.WebPublishRequest{
		Title: "Web Confirmed",
		HTML:  "<!doctype html><html><body>web</body></html>",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Status != modapi.WebPublishOutcomePublished || res.URL != "https://pages.example.com/s/webpub/" {
		t.Fatalf("unexpected result: %+v", res)
	}
	// Verify DismissQuestion was triggered to close the phone card.
	select {
	case <-host.dismissedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for DismissQuestion")
	}
	host.mu.Lock()
	dismissedCount := len(host.dismissed)
	host.mu.Unlock()
	if dismissedCount != 1 {
		t.Fatalf("dismissed calls = %d, want 1", dismissedCount)
	}
}

func TestPortDeclineOrCancelNeverReturnsPublicURL(t *testing.T) {
	hub := newFakeHubClient()
	hub.submitRes = assistantwire.ArtifactDraftSubmitResult{
		Status:               assistantwire.ArtifactSubmitPendingConfirmation,
		DraftID:              "drf_dec",
		Revision:             1,
		ContentSHA256:        "sha_dec",
		PreviewURL:           "https://pages.example.com/p/prevdec/",
		NetworkLevel:         "standard",
		SuggestedExpiryDays:  7,
		AllowAutoUpdateOptIn: true,
	}
	host := newFakeHost(hub)
	p := webpublishadapt.NewPort(host)
	host.askFn = func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
		p.OnDraftSettled(assistantwire.ArtifactDraftSettledEvent{
			DraftID:       "drf_dec",
			InteractionID: wireids.InteractionID(ix.ID),
			Status:        assistantwire.ArtifactDraftDeclined,
		})
		return proto.Resolution{Cancel: true}, nil
	}

	res, err := p.Execute(context.Background(), modapi.WebPublishCaller{MachineID: "m1", SessionID: "c1"}, modapi.WebPublishRequest{
		Title: "Declined",
		HTML:  "<html><body>no</body></html>",
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Status != modapi.WebPublishOutcomeDeclined || res.URL != "" {
		t.Fatalf("declined must have status=declined and empty URL, got %+v", res)
	}
}

func TestPortRoutineAndBackgroundAreDraftOnlyWithoutAutoUpdateOption(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*fakeHost)
	}{
		{"scheduled routine", func(h *fakeHost) { h.routine = true }},
		{"background supervisor", func(h *fakeHost) { h.background = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newFakeHubClient()
			hub.submitRes = assistantwire.ArtifactDraftSubmitResult{
				Status:               assistantwire.ArtifactSubmitPendingConfirmation,
				DraftID:              "drf_rt",
				Revision:             1,
				ContentSHA256:        "sha_rt",
				PreviewURL:           "https://pages.example.com/p/prevrt/",
				NetworkLevel:         "standard",
				SuggestedExpiryDays:  7,
				AllowAutoUpdateOptIn: false,
			}
			host := newFakeHost(hub)
			tc.set(host)
			p := webpublishadapt.NewPort(host)

			var gotOpts int
			host.askFn = func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
				gotOpts = len(ix.Questions[0].Options)
				return proto.Resolution{Cancel: true}, nil
			}
			_, err := p.Execute(context.Background(), modapi.WebPublishCaller{MachineID: "m1", SessionID: "c1"}, modapi.WebPublishRequest{
				Title: "Digest",
				HTML:  "<html><body>digest</body></html>",
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if hub.lastSubmit.Interactive || hub.lastSubmit.AllowAutoUpdateOptIn {
				t.Fatalf("unattended caller must send Interactive=false and AllowAutoUpdateOptIn=false")
			}
			if gotOpts != 2 {
				t.Fatalf("confirm card options = %d, want 2 (no auto-update option)", gotOpts)
			}
			if len(hub.bindCalls) != 1 || hub.bindCalls[0].PublishAutoLabel != "" {
				t.Fatalf("bind card must omit PublishAutoLabel for non-interactive caller: %+v", hub.bindCalls)
			}
		})
	}
}

func TestPortAutoUpdateSkipsCardAndFallbackShowsWarnings(t *testing.T) {
	// 1. Direct auto-update skips card completely.
	hub := newFakeHubClient()
	hub.submitRes = assistantwire.ArtifactDraftSubmitResult{
		Status:       assistantwire.ArtifactSubmitAutoUpdated,
		ArtifactID:   "art_auto",
		Version:      3,
		URL:          "https://pages.example.com/s/autotok/",
		NetworkLevel: "standard",
	}
	host := newFakeHost(hub)
	p := webpublishadapt.NewPort(host)

	res, err := p.Execute(context.Background(), modapi.WebPublishCaller{MachineID: "m1", SessionID: "c1"}, modapi.WebPublishRequest{
		Title:            "Dashboard v3",
		HTML:             "<html><body>v3</body></html>",
		TargetArtifactID: "art_auto",
		Note:             "updated metrics",
	})
	if err != nil {
		t.Fatalf("auto-update Execute: %v", err)
	}
	if res.Status != modapi.WebPublishOutcomeAutoUpdated || res.Version != 3 || res.URL != "https://pages.example.com/s/autotok/" {
		t.Fatalf("unexpected auto-update result: %+v", res)
	}
	if len(host.asked) != 0 || len(hub.bindCalls) != 0 {
		t.Fatalf("auto-update must not show confirm card")
	}

	// 2. Fallback (e.g. secret_warning) shows confirm card containing fallback reason & masked warning snippet.
	hub2 := newFakeHubClient()
	hub2.submitRes = assistantwire.ArtifactDraftSubmitResult{
		Status:         assistantwire.ArtifactSubmitPendingConfirmation,
		DraftID:        "drf_fb",
		Revision:       1,
		ContentSHA256:  "sha_fb",
		PreviewURL:     "https://pages.example.com/p/prevfb/",
		FallbackReason: "secret_warning",
		NetworkLevel:   "standard",
		Warnings: []assistantwire.ArtifactWarning{{
			Kind:    assistantwire.ArtifactWarningSecretSuspected,
			Rule:    "private_key_block",
			File:    "index.html",
			Line:    4,
			Snippet: "-----BEGIN...KEY-----",
		}},
		AllowAutoUpdateOptIn: true,
	}
	host2 := newFakeHost(hub2)
	var questionText string
	host2.askFn = func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
		questionText = ix.Questions[0].Question
		return proto.Resolution{Cancel: true}, nil
	}
	p2 := webpublishadapt.NewPort(host2)
	_, err = p2.Execute(context.Background(), modapi.WebPublishCaller{MachineID: "m1", SessionID: "c1"}, modapi.WebPublishRequest{
		Title:            "Dashboard v4",
		HTML:             "<html><body>v4</body></html>",
		TargetArtifactID: "art_auto",
	})
	if err != nil {
		t.Fatalf("fallback Execute: %v", err)
	}
	if !strings.Contains(questionText, "index.html") || !strings.Contains(questionText, "https://pages.example.com/p/prevfb/") {
		t.Fatalf("fallback card must mention warning file and preview URL; got: %s", questionText)
	}
}

func TestPortSourcePathDirectoryUnpacksAndAlwaysCallsFilePackDoneAndDedupsBlobs(t *testing.T) {
	zipData := makeZipBytes(t, map[string]string{
		"dist/index.html":    "<!doctype html><html><script src=\"./assets/app.js\"></script></html>",
		"dist/assets/app.js": "console.log('hello');",
	})
	sum := sha256.Sum256(zipData)

	hub := newFakeHubClient()
	// Pre-populate app.js blob on Hub to verify blob dedup skips re-uploading it.
	jsSum := sha256.Sum256([]byte("console.log('hello');"))
	jsHash := hex.EncodeToString(jsSum[:])
	hub.blobs[jsHash] = []byte("console.log('hello');")
	hub.submitRes = assistantwire.ArtifactDraftSubmitResult{
		Status:     assistantwire.ArtifactSubmitAutoUpdated,
		ArtifactID: "art_dir",
		Version:    1,
		URL:        "https://pages.example.com/s/dirtok/",
	}

	host := newFakeHost(hub)
	host.pack = proto.FilePack{
		Kind:     proto.FilePackDir,
		Path:     "/tmp/pack-123.zip",
		Name:     "dist",
		Size:     int64(len(zipData)),
		Revision: "rev-1",
		SHA256:   hex.EncodeToString(sum[:]),
		Temp:     true,
	}
	host.packBytes = zipData

	p := webpublishadapt.NewPort(host)
	res, err := p.Execute(context.Background(), modapi.WebPublishCaller{MachineID: "m1", SessionID: "c1"}, modapi.WebPublishRequest{
		Title:      "Vite App",
		SourcePath: "~/app/dist",
	})
	if err != nil {
		t.Fatalf("Execute source_path: %v", err)
	}
	if res.Status != modapi.WebPublishOutcomeAutoUpdated {
		t.Fatalf("status = %q", res.Status)
	}
	if host.packDoneCalled != 1 {
		t.Fatalf("file.pack.done called %d times, want 1", host.packDoneCalled)
	}
	if len(hub.lastSubmit.Files) != 2 {
		t.Fatalf("submitted files = %d, want 2 (wrapper dist/ stripped)", len(hub.lastSubmit.Files))
	}
	if hub.putChunks != 1 {
		t.Fatalf("blob put chunks = %d, want 1 (app.js deduped, only index.html uploaded)", hub.putChunks)
	}

	// Verify checksum mismatch fails closed and still calls file.pack.done.
	host.pack.SHA256 = strings.Repeat("0", 64)
	host.packDoneCalled = 0
	if _, err := p.Execute(context.Background(), modapi.WebPublishCaller{MachineID: "m1", SessionID: "c1"}, modapi.WebPublishRequest{
		Title:      "Corrupted",
		SourcePath: "~/app/dist",
	}); err == nil {
		t.Fatal("expected checksum mismatch error")
	}
	if host.packDoneCalled != 1 {
		t.Fatalf("file.pack.done must run even on error, got %d", host.packDoneCalled)
	}
}

func TestPortFromViewListAndWithdraw(t *testing.T) {
	hub := newFakeHubClient()
	hub.submitRes = assistantwire.ArtifactDraftSubmitResult{
		Status:     assistantwire.ArtifactSubmitAutoUpdated,
		ArtifactID: "art_view",
		Version:    1,
		URL:        "https://pages.example.com/s/viewtok/",
	}
	hub.listRes = assistantwire.ArtifactConversationListResult{
		Artifacts: []assistantwire.ArtifactSummaryItem{{ArtifactID: "art_view", Title: "Chart", Status: assistantwire.ArtifactStatusActive}},
	}
	host := newFakeHost(hub)
	host.viewHTML = "<section>Chart</section>"
	host.viewTitle = "Chart Card"

	p := webpublishadapt.NewPort(host)

	// from_view wraps fragment into full HTML document.
	res, err := p.Execute(context.Background(), modapi.WebPublishCaller{MachineID: "m1", SessionID: "c1"}, modapi.WebPublishRequest{
		FromView: &modapi.WebPublishFromView{ID: modapi.WebPublishViewID("view_01"), Version: 1},
	})
	if err != nil {
		t.Fatalf("from_view: %v", err)
	}
	if res.Status != modapi.WebPublishOutcomeAutoUpdated || hub.lastSubmit.Title != "Chart Card" {
		t.Fatalf("unexpected from_view result/title: %+v / %q", res, hub.lastSubmit.Title)
	}

	// list action.
	listRes, err := p.Execute(context.Background(), modapi.WebPublishCaller{MachineID: "m1", SessionID: "c1"}, modapi.WebPublishRequest{
		Action: modapi.WebPublishActionList,
	})
	if err != nil || listRes.Status != modapi.WebPublishOutcomeListed || len(listRes.Artifacts) != 1 {
		t.Fatalf("list: res=%+v err=%v", listRes, err)
	}

	// withdraw action.
	wdRes, err := p.Execute(context.Background(), modapi.WebPublishCaller{MachineID: "m1", SessionID: "c1"}, modapi.WebPublishRequest{
		Action:  modapi.WebPublishActionWithdraw,
		DraftID: "drf_01",
	})
	if err != nil || wdRes.Status != modapi.WebPublishOutcomeWithdrawn {
		t.Fatalf("withdraw: res=%+v err=%v", wdRes, err)
	}
}

func TestWebPublishUnboundManagerLocalizedErrors(t *testing.T) {
	unboundErr := &rpc.Error{Code: "manager_owner_unbound", Message: "raw unbound"}
	cases := []struct {
		lang      i18n.Lang
		wantPath  string
		wantAdmin string
	}{
		{i18n.En, "Hub Admin › Sharing › Sharing owners › Assistants", "administrator"},
		{i18n.ZhHans, "管理后台「会话分享 › 分享所有者 › 助手归属」", "管理员"},
		{i18n.Ja, "管理画面「会話共有 › 共有所有者 › アシスタントの帰属」", "管理者"},
	}

	for _, tc := range cases {
		t.Run(string(tc.lang), func(t *testing.T) {
			hub := newFakeHubClient()
			hub.submitErr = unboundErr
			hub.listErr = unboundErr
			hub.withdrawErr = unboundErr
			hub.unpublishErr = unboundErr
			host := newFakeHost(hub)
			host.lang = tc.lang
			p := webpublishadapt.NewPort(host)
			caller := modapi.WebPublishCaller{MachineID: "m1", SessionID: "c1"}

			reqs := []modapi.WebPublishRequest{
				{Title: "Demo", HTML: "<h1>Hi</h1>"},
				{Action: modapi.WebPublishActionList},
				{Action: modapi.WebPublishActionWithdraw, DraftID: "drf_1"},
				{Action: modapi.WebPublishActionUnpublish, TargetArtifactID: "art_1"},
			}
			for _, req := range reqs {
				_, err := p.Execute(context.Background(), caller, req)
				if err == nil {
					t.Fatalf("action=%q: expected error, got nil", req.Action)
				}
				msg := err.Error()
				if !strings.Contains(msg, tc.wantPath) || !strings.Contains(msg, tc.wantAdmin) {
					t.Fatalf("action=%q lang=%s error=%q missing path %q or admin %q", req.Action, tc.lang, msg, tc.wantPath, tc.wantAdmin)
				}
			}
		})
	}
}

func TestPortUnpublishActionInteractiveOnlyAndScoping(t *testing.T) {
	caller := modapi.WebPublishCaller{MachineID: "m1", SessionID: "c1"}

	// Interactive unpublish succeeds and forwards conversation + reason.
	hub := newFakeHubClient()
	host := newFakeHost(hub)
	p := webpublishadapt.NewPort(host)
	res, err := p.Execute(context.Background(), caller, modapi.WebPublishRequest{
		Action:           modapi.WebPublishActionUnpublish,
		TargetArtifactID: "art_live_1",
		Note:             "No longer needed",
	})
	if err != nil || res.Status != modapi.WebPublishOutcomeUnpublished || res.ArtifactID != "art_live_1" {
		t.Fatalf("interactive unpublish = (%+v, %v)", res, err)
	}
	if hub.lastUnpub.ArtifactID != "art_live_1" || hub.lastUnpub.ConversationID != "c1" || !hub.lastUnpub.Interactive || hub.lastUnpub.Reason != "No longer needed" {
		t.Fatalf("unexpected unpublish params: %+v", hub.lastUnpub)
	}

	// Missing target_artifact_id fails cleanly.
	if _, err := p.Execute(context.Background(), caller, modapi.WebPublishRequest{
		Action: modapi.WebPublishActionUnpublish,
	}); err == nil {
		t.Fatal("expected error for missing target_artifact_id")
	}

	// Scheduled routine and background supervisor cannot unpublish live pages.
	for _, tc := range []struct {
		name                string
		routine, background bool
	}{
		{"routine", true, false},
		{"background", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h2 := newFakeHost(newFakeHubClient())
			h2.routine = tc.routine
			h2.background = tc.background
			p2 := webpublishadapt.NewPort(h2)
			if _, err := p2.Execute(context.Background(), caller, modapi.WebPublishRequest{
				Action:           modapi.WebPublishActionUnpublish,
				TargetArtifactID: "art_live_1",
			}); err == nil || !strings.Contains(err.Error(), "interactive") {
				t.Fatalf("%s unpublish err = %v, want interactive refusal", tc.name, err)
			}
		})
	}
}

func TestPortAgentSessionFirstPublishRecordsProvenanceAndRequiresOwnerConfirm(t *testing.T) {
	hub := newFakeHubClient()
	hub.submitRes = assistantwire.ArtifactDraftSubmitResult{
		Status:               assistantwire.ArtifactSubmitPendingConfirmation,
		DraftID:              "drf_ag1",
		Revision:             1,
		ContentSHA256:        "deadbeef",
		PreviewURL:           "https://pages.example.com/p/tok/",
		NetworkLevel:         assistantwire.ArtifactNetworkStandard,
		SuggestedExpiryDays:  7,
		AllowAutoUpdateOptIn: true,
		FileCount:            1,
		TotalBytes:           64,
	}
	host := newFakeHost(hub)
	host.devices = []assistantwire.Device{{ID: "laptop-1", Name: "Work Laptop"}}
	host.sessions = map[string]proto.Session{
		"laptop-1/ag-1": {
			MachineID: "laptop-1",
			SessionID: "ag-1",
			Assistant: false,
			Title:     "Landing page polish",
			Cwd:       "/work/site",
		},
	}
	host.todoLinks = map[string][]webpublishadapt.TodoOriginInfo{
		"laptop-1/ag-1": {webpublishadapt.NewTodoOriginInfo("todo_42", "Launch demo", true, true, time.Time{}, "", "", "", "", "")},
	}
	zipRaw := makeZipBytes(t, map[string]string{
		"dist/index.html": "<!doctype html><html><body>agent build</body></html>",
	})
	sum := sha256.Sum256(zipRaw)
	host.pack = proto.FilePack{
		Kind:   proto.FilePackDir,
		Name:   "dist",
		Path:   "/tmp/p-1/dist.zip",
		Size:   int64(len(zipRaw)),
		SHA256: hex.EncodeToString(sum[:]),
		Temp:   true,
	}
	host.packBytes = zipRaw

	p := webpublishadapt.NewPort(host)
	caller := modapi.WebPublishCaller{MachineID: "laptop-1", SessionID: "ag-1"}
	if !p.CanDraft(context.Background(), caller) {
		t.Fatal("expected owner Agent session to be eligible for drafting")
	}

	// from_view is assistant-only.
	if _, err := p.Execute(context.Background(), caller, modapi.WebPublishRequest{
		FromView: &modapi.WebPublishFromView{ID: "view_1", Version: 1},
	}); err == nil || !strings.Contains(err.Error(), "assistant conversations") {
		t.Fatalf("expected from_view rejection for Agent session, got err=%v", err)
	}

	host.askFn = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
		p.OnDraftSettled(assistantwire.ArtifactDraftSettledEvent{
			DraftID:       "drf_ag1",
			InteractionID: wireids.InteractionID(ix.ID),
			Status:        assistantwire.ArtifactDraftPublished,
			ArtifactID:    "art_ag1",
			Version:       1,
			URL:           "https://pages.example.com/s/ag1/",
		})
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Publish"}}, nil
	}

	res, err := p.Execute(context.Background(), caller, modapi.WebPublishRequest{
		Title:      "Product Preview",
		Summary:    "Drafted from local build",
		SourcePath: "./dist",
	})
	if err != nil {
		t.Fatalf("Execute agent source_path: %v", err)
	}
	if res.Status != modapi.WebPublishOutcomePublished || res.URL != "https://pages.example.com/s/ag1/" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if host.lastPackDevice != "laptop-1" || host.lastPackReq.Path != "./dist" || host.lastPackReq.Cwd != "/work/site" {
		t.Fatalf("file.pack target = (%q, %+v), want laptop-1 ./dist cwd=/work/site", host.lastPackDevice, host.lastPackReq)
	}
	if hub.lastSubmit.SourceKind != assistantwire.ArtifactSourceAgentSession ||
		hub.lastSubmit.MachineID != "laptop-1" ||
		hub.lastSubmit.SourceMachineName != "Work Laptop" ||
		hub.lastSubmit.ConversationID != "ag-1" ||
		hub.lastSubmit.SourceSessionTitle != "Landing page polish" ||
		hub.lastSubmit.SourceTodoID != "todo_42" ||
		hub.lastSubmit.SourceTodoTitle != "Launch demo" ||
		!hub.lastSubmit.Interactive || !hub.lastSubmit.AllowAutoUpdateOptIn {
		t.Fatalf("unexpected submit params: %+v", hub.lastSubmit)
	}
	if len(host.asked) != 1 {
		t.Fatalf("asked = %d, want 1", len(host.asked))
	}
	ix := host.asked[0]
	if !ix.OutwardWrite || !ix.NoHandBack || ix.ToolName != assistantwire.ArtifactToolName {
		t.Fatalf("unexpected interaction flags: outward=%v noHandBack=%v tool=%q", ix.OutwardWrite, ix.NoHandBack, ix.ToolName)
	}
	q := ix.Questions[0]
	if !strings.Contains(q.Question, "Landing page polish") || !strings.Contains(q.Question, "Work Laptop") || !strings.Contains(q.Question, "Launch demo") {
		t.Fatalf("confirmation card markdown missing Agent provenance:\n%s", q.Question)
	}
	if len(q.Options) < 2 || !strings.Contains(q.Options[1].Label, "Agent session") {
		t.Fatalf("expected Agent-session auto-update option copy, got options=%+v", q.Options)
	}
	var payload assistantwire.ArtifactConfirmCardPayload
	if err := json.Unmarshal(ix.ToolInput, &payload); err != nil {
		t.Fatalf("unmarshal ToolInput: %v", err)
	}
	if payload.SourceKind != assistantwire.ArtifactSourceAgentSession ||
		payload.SourceMachineID != "laptop-1" ||
		payload.SourceMachineName != "Work Laptop" ||
		payload.SourceSessionID != "ag-1" ||
		payload.SourceSessionTitle != "Landing page polish" ||
		payload.SourceTodoID != "todo_42" ||
		payload.SourceTodoTitle != "Launch demo" {
		t.Fatalf("unexpected card payload provenance: %+v", payload)
	}
}

func TestPortAgentSessionRoutineOriginIsDraftOnly(t *testing.T) {
	hub := newFakeHubClient()
	hub.submitRes = assistantwire.ArtifactDraftSubmitResult{
		Status:     assistantwire.ArtifactSubmitPendingConfirmation,
		DraftID:    "drf_rt",
		Revision:   1,
		PreviewURL: "https://pages.example.com/p/rt/",
	}
	host := newFakeHost(hub)
	host.sessions = map[string]proto.Session{
		"m1/ag-rt": {MachineID: "m1", SessionID: "ag-rt", Assistant: false, Title: "Nightly docs"},
	}
	host.todoLinks = map[string][]webpublishadapt.TodoOriginInfo{
		"m1/ag-rt": {webpublishadapt.NewTodoOriginInfo("todo_rt", "Nightly", true, false, time.Time{}, "", "conv-routine", "", "", "")},
	}
	host.origins = map[string]fakeOriginRecord{
		"conv-routine": {machineID: "m1", origin: "task", found: true},
	}
	host.routineBySession = map[string]bool{"conv-routine": true}

	p := webpublishadapt.NewPort(host)
	_, err := p.Execute(context.Background(), modapi.WebPublishCaller{MachineID: "m1", SessionID: "ag-rt"}, modapi.WebPublishRequest{
		Title: "Nightly Report",
		HTML:  "<!doctype html><html><body>ok</body></html>",
	})
	if err != nil {
		t.Fatalf("routine-origin Agent draft should be allowed as draft-only: %v", err)
	}
	if hub.lastSubmit.Interactive || hub.lastSubmit.AllowAutoUpdateOptIn {
		t.Fatalf("routine-origin Agent must be draft-only (no auto-update): %+v", hub.lastSubmit)
	}
}

func TestPortAgentSessionRefusesExternalOriginsFailClosed(t *testing.T) {
	makeAgentHost := func() *fakeHost {
		h := newFakeHost(newFakeHubClient())
		h.sessions = map[string]proto.Session{
			"m1/ag-1": {MachineID: "m1", SessionID: "ag-1", Assistant: false, Title: "Worker"},
		}
		return h
	}

	cases := []struct {
		name   string
		ctx    func() context.Context
		mutate func(*fakeHost)
		caller modapi.WebPublishCaller
	}{
		{
			name:   "archived agent session",
			mutate: func(h *fakeHost) { s := h.sessions["m1/ag-1"]; s.Archived = true; h.sessions["m1/ag-1"] = s },
		},
		{
			name: "deleted agent session",
			mutate: func(h *fakeHost) {
				s := h.sessions["m1/ag-1"]
				s.SetDeleted(true)
				h.sessions["m1/ag-1"] = s
			},
		},
		{
			name: "hidden-by-directory agent session",
			mutate: func(h *fakeHost) {
				s := h.sessions["m1/ag-1"]
				s.SetHiddenByDirectory(true)
				h.sessions["m1/ag-1"] = s
			},
		},
		{
			name:   "untrusted computer",
			mutate: func(h *fakeHost) { h.machineTrustErr = errors.New("untrusted") },
		},
		{
			name:   "guest agent session",
			mutate: func(h *fakeHost) { h.guestBySession = map[string]bool{"ag-1": true} },
		},
		{
			name:   "extension opened_by session",
			mutate: func(h *fakeHost) { s := h.sessions["m1/ag-1"]; s.OpenedBy = "ext_1"; h.sessions["m1/ag-1"] = s },
		},
		{
			name:   "session origin inbox",
			mutate: func(h *fakeHost) { s := h.sessions["m1/ag-1"]; s.Origin = "inbox"; h.sessions["m1/ag-1"] = s },
		},
		{
			name:   "session origin lark_agent",
			mutate: func(h *fakeHost) { s := h.sessions["m1/ag-1"]; s.Origin = "lark_agent"; h.sessions["m1/ag-1"] = s },
		},
		{
			name: "session origin unknown fails closed",
			mutate: func(h *fakeHost) {
				s := h.sessions["m1/ag-1"]
				s.Origin = "third_party_webhook"
				h.sessions["m1/ag-1"] = s
			},
		},
		{
			name:   "node attested origin inbox",
			ctx:    func() context.Context { return webpublishadapt.WithNodeOrigin(context.Background(), "inbox") },
			mutate: func(*fakeHost) {},
		},
		{
			name:   "hub recorded extension-started agent",
			mutate: func(h *fakeHost) { h.externalAgents = map[string]bool{"m1/ag-1": true} },
		},
		{
			name:   "external agent store unreadable fails closed",
			mutate: func(h *fakeHost) { h.externalAgentErr = errors.New("db down") },
		},
		{
			name:   "inbox-linked agent session",
			mutate: func(h *fakeHost) { h.inboxLinked = map[string]bool{"m1/ag-1": true} },
		},
		{
			name:   "inbox store unreadable fails closed",
			mutate: func(h *fakeHost) { h.inboxErr = errors.New("inbox db down") },
		},
		{
			name:   "origin store unreadable fails closed",
			mutate: func(h *fakeHost) { h.originErr = errors.New("origins db down") },
		},
		{
			name:   "reporter store unreadable fails closed",
			mutate: func(h *fakeHost) { h.reporterErr = errors.New("reporters db down") },
		},
		{
			name: "todo created from inbox item",
			mutate: func(h *fakeHost) {
				h.todoLinks = map[string][]webpublishadapt.TodoOriginInfo{
					"m1/ag-1": {webpublishadapt.NewTodoOriginInfo("todo_inb", "Reply customer", true, false, time.Time{}, "lark:chat1:1", "", "", "", "")},
				}
			},
		},
		{
			name: "todo originated from lark_agent conversation",
			mutate: func(h *fakeHost) {
				h.todoLinks = map[string][]webpublishadapt.TodoOriginInfo{
					"m1/ag-1": {webpublishadapt.NewTodoOriginInfo("todo_lk", "Lark req", true, false, time.Time{}, "", "conv-lark", "", "", "")},
				}
				h.origins = map[string]fakeOriginRecord{
					"conv-lark": {machineID: "m1", origin: "lark_agent", found: true},
				}
			},
		},
		{
			name: "todo originated from reporter conversation",
			mutate: func(h *fakeHost) {
				h.todoLinks = map[string][]webpublishadapt.TodoOriginInfo{
					"m1/ag-1": {webpublishadapt.NewTodoOriginInfo("todo_rep", "Reporter req", true, false, time.Time{}, "", "conv-rep", "", "", "")},
				}
				h.reporters = map[string]bool{"conv-rep": true}
			},
		},
		{
			name: "todo plan originated from extension conversation",
			mutate: func(h *fakeHost) {
				h.todoLinks = map[string][]webpublishadapt.TodoOriginInfo{
					"m1/ag-1": {webpublishadapt.NewTodoOriginInfo("todo_ext", "Ext plan", true, false, time.Time{}, "", "", "", "", "conv-ext")},
				}
				h.origins = map[string]fakeOriginRecord{
					"conv-ext": {machineID: "m1", origin: "user", ext: "ext_bot", found: true},
				}
			},
		},
		{
			name: "todo supervised by guest conversation",
			mutate: func(h *fakeHost) {
				h.todoLinks = map[string][]webpublishadapt.TodoOriginInfo{
					"m1/ag-1": {webpublishadapt.NewTodoOriginInfo("todo_gst", "Guest task", true, false, time.Time{}, "", "", "", "conv-guest", "")},
				}
				h.guestBySession = map[string]bool{"conv-guest": true}
			},
		},
		{
			name:   "todo store unreadable fails closed",
			mutate: func(h *fakeHost) { h.todoErr = errors.New("todos db down") },
		},
		{
			name: "subagent of inbox AI twin via closed intermediate agent",
			mutate: func(h *fakeHost) {
				s := h.sessions["m1/ag-1"]
				s.IsSubagent = true
				s.ParentSessionID = "ag-parent-closed"
				h.sessions["m1/ag-1"] = s
				h.parents = map[string]fakeParentRef{
					"m1/ag-parent-closed": {machineID: "m1", sessionID: "conv-inbox", found: true},
				}
				h.origins = map[string]fakeOriginRecord{
					"conv-inbox": {machineID: "m1", origin: "inbox", found: true},
				}
			},
		},
		{
			name: "subagent of extension-started agent",
			mutate: func(h *fakeHost) {
				h.parents = map[string]fakeParentRef{
					"m1/ag-1": {machineID: "m1", sessionID: "ag-ext-parent", found: true},
				}
				h.externalAgents = map[string]bool{"m1/ag-ext-parent": true}
			},
		},
		{
			name: "orphan subagent without parent fails closed",
			mutate: func(h *fakeHost) {
				s := h.sessions["m1/ag-1"]
				s.IsSubagent = true
				h.sessions["m1/ag-1"] = s
			},
		},
		{
			name:   "parent lookup error fails closed",
			mutate: func(h *fakeHost) { h.parentErr = errors.New("custody db down") },
		},
		{
			name: "lineage depth overflow fails closed",
			mutate: func(h *fakeHost) {
				h.parents = map[string]fakeParentRef{}
				prev := "ag-1"
				for i := 0; i < 20; i++ {
					next := "ag-anc-" + string(rune('a'+i))
					h.parents["m1/"+prev] = fakeParentRef{machineID: "m1", sessionID: next, found: true}
					prev = next
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := makeAgentHost()
			tc.mutate(host)
			ctx := context.Background()
			if tc.ctx != nil {
				ctx = tc.ctx()
			}
			caller := tc.caller
			if caller.MachineID == "" {
				caller = modapi.WebPublishCaller{MachineID: "m1", SessionID: "ag-1"}
			}
			p := webpublishadapt.NewPort(host)
			if p.CanDraft(ctx, caller) {
				t.Fatalf("CanDraft = true for %s, want false", tc.name)
			}
			if _, err := p.Execute(ctx, caller, modapi.WebPublishRequest{
				Title: "Blocked",
				HTML:  "<!doctype html><html><body>no</body></html>",
			}); err == nil {
				t.Fatalf("Execute succeeded for %s, want refusal", tc.name)
			}
		})
	}
}

func TestPortAgentSessionAllowsOwnerSubagent(t *testing.T) {
	hub := newFakeHubClient()
	hub.submitRes = assistantwire.ArtifactDraftSubmitResult{
		Status:     assistantwire.ArtifactSubmitPendingConfirmation,
		DraftID:    "drf_sub",
		Revision:   1,
		PreviewURL: "https://pages.example.com/p/sub/",
	}
	host := newFakeHost(hub)
	host.sessions = map[string]proto.Session{
		"m1/ag-parent": {MachineID: "m1", SessionID: "ag-parent", Assistant: false, Title: "Main Dev"},
		"m1/ag-child":  {MachineID: "m1", SessionID: "ag-child", Assistant: false, IsSubagent: true, ParentSessionID: "ag-parent", Title: "Docs Helper"},
	}
	p := webpublishadapt.NewPort(host)
	caller := modapi.WebPublishCaller{MachineID: "m1", SessionID: "ag-child"}
	if !p.CanDraft(context.Background(), caller) {
		t.Fatal("expected subagent of owner Agent session to be eligible")
	}
	if _, err := p.Execute(context.Background(), caller, modapi.WebPublishRequest{
		Title: "Subagent Page",
		HTML:  "<!doctype html><html><body>hello</body></html>",
	}); err != nil {
		t.Fatalf("Execute subagent: %v", err)
	}
	if hub.lastSubmit.SourceKind != assistantwire.ArtifactSourceAgentSession || hub.lastSubmit.SourceSessionTitle != "Docs Helper" {
		t.Fatalf("unexpected submit params: %+v", hub.lastSubmit)
	}
}
