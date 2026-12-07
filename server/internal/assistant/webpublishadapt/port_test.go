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

type fakeHost struct {
	mu               sync.Mutex
	builtin          bool
	assistantSession bool
	guest            bool
	guestErr         error
	outward          bool
	pageRoutine      bool
	pageRoutineErr   error
	routine          bool
	routineErr       error
	background       bool
	privacyErr       error
	privacyCalls     int
	lang             i18n.Lang
	hub              *fakeHubClient
	viewHTML         string
	viewTitle        string
	viewErr          error
	pack             proto.FilePack
	packBytes        []byte
	packErr          error
	packDoneCalled   int
	askFn            func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	asked            []proto.Interaction
	dismissed        []string
	dismissedCh      chan string
	order            []string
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
func (h *fakeHost) CanonicalMachine(m string) string                       { return m }
func (h *fakeHost) ExecutionMachine(_ context.Context, m, _ string) string { return m }
func (h *fakeHost) Session(_ context.Context, _, id string) (proto.Session, bool) {
	return proto.Session{SessionID: id, Assistant: h.assistantSession}, true
}
func (h *fakeHost) GuestOf(_ context.Context, _, _ string) ([]string, bool, error) {
	return nil, h.guest, h.guestErr
}
func (h *fakeHost) OutwardReader(_ context.Context, _, _ string) bool { return h.outward }
func (h *fakeHost) PageRoutineOf(_ context.Context, _, _ string) (string, string, bool, error) {
	if h.pageRoutine {
		return "rt", "pg", true, h.pageRoutineErr
	}
	return "", "", false, h.pageRoutineErr
}
func (h *fakeHost) RoutineConversation(_ context.Context, _, _ string) (bool, error) {
	return h.routine, h.routineErr
}
func (h *fakeHost) IsBackground(_ context.Context, _ string) bool         { return h.background }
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
func (h *fakeHost) Devices(context.Context) []assistantwire.Device { return nil }
func (h *fakeHost) PhysicalDevices() filetransfer.Physical         { return nil }
func (h *fakeHost) MachineTrust(context.Context, string) error     { return nil }
func (h *fakeHost) Call(_ context.Context, _, method string, params, out any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch method {
	case proto.MethodFilePack:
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
			name:   "non-assistant coding agent session",
			mutate: func(h *fakeHost) { h.assistantSession = false },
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
