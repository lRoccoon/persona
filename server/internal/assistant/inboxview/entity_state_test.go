package inboxview_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

type reconStore struct {
	*observedStore
	mu             sync.Mutex
	putInboxCalls  int
	saveExtCalls   int
	putBatches     [][]string
	putErr         error
	putDoneCh      chan struct{}
	progressDoneCh chan string
}

func (s *reconStore) PutInboxItem(ctx context.Context, id string, data []byte, updatedAt time.Time, doneAt *time.Time) error {
	s.mu.Lock()
	s.putInboxCalls++
	putErr := s.putErr
	ch := s.putDoneCh
	s.mu.Unlock()
	var err error
	if putErr != nil {
		err = putErr
	} else {
		err = s.observedStore.PutInboxItem(ctx, id, data, updatedAt, doneAt)
	}
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return err
}

func (s *reconStore) PutInboxItems(ctx context.Context, rows []db.InboxRow) error {
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	s.mu.Lock()
	s.putInboxCalls += len(rows)
	s.putBatches = append(s.putBatches, ids)
	putErr := s.putErr
	ch := s.putDoneCh
	s.mu.Unlock()
	var err error
	if putErr != nil {
		err = putErr
	} else {
		err = s.observedStore.PutInboxItems(ctx, rows)
	}
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return err
}

func (s *reconStore) SaveExternalInboxItems(ctx context.Context, rows []db.InboxRow, events []w.ExternalInboxEvent, now time.Time) error {
	s.mu.Lock()
	s.saveExtCalls++
	s.mu.Unlock()
	return s.observedStore.SaveExternalInboxItems(ctx, rows, events, now)
}

func (s *reconStore) SaveExternalInboxProgress(ctx context.Context, key string, nextAttempt time.Time, plan *w.ExternalInboxPlan, completed bool) error {
	err := s.observedStore.SaveExternalInboxProgress(ctx, key, nextAttempt, plan, completed)
	if err == nil && completed && s.progressDoneCh != nil {
		select {
		case s.progressDoneCh <- key:
		default:
		}
	}
	return err
}

func (s *reconStore) resetCounts() {
	s.mu.Lock()
	s.putInboxCalls = 0
	s.saveExtCalls = 0
	s.mu.Unlock()
}

func (s *reconStore) counts() (putCalls, extCalls int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putInboxCalls, s.saveExtCalls
}

type reconHub struct {
	mu           sync.Mutex
	inboxCfgJSON json.RawMessage
	inboxCfgErr  error
	hello        assistant.Hello
	fallback     func(json.RawMessage) (json.RawMessage, error)
	changedCount atomic.Int64
	changedCh    chan struct{}
	deviceCallCh chan struct{}
	notifies     []assistant.NotifyRequest
	notifyCh     chan assistant.NotifyRequest
}

func (h *reconHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello, nil
}

func (h *reconHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	switch call.Method {
	case w.InboxConfigMethod:
		h.mu.Lock()
		err := h.inboxCfgErr
		raw := h.inboxCfgJSON
		h.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if len(raw) > 0 {
			return raw, nil
		}
		return json.RawMessage(`{}`), nil
	case w.InboxGroupFallback:
		h.mu.Lock()
		fn := h.fallback
		h.mu.Unlock()
		if fn != nil {
			return fn(call.Params)
		}
	}
	return nil, fmt.Errorf("unexpected app call %s", call.Method)
}

func (*reconHub) Tell(string, any) error                         { return nil }
func (*reconHub) Broadcast(context.Context, assistant.Broadcast) {}
func (h *reconHub) InboxChanged(context.Context, w.InboxChanged) {
	h.changedCount.Add(1)
	if h.changedCh != nil {
		select {
		case h.changedCh <- struct{}{}:
		default:
		}
	}
}
func (*reconHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (h *reconHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	if h.deviceCallCh != nil {
		select {
		case h.deviceCallCh <- struct{}{}:
		default:
		}
	}
	return nil, errors.New("no devices in Inbox test")
}
func (h *reconHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	h.notifies = append(h.notifies, req)
	ch := h.notifyCh
	h.mu.Unlock()
	if ch != nil {
		select {
		case ch <- req:
		default:
		}
	}
	return assistant.NotifyResult{}, nil
}
func (*reconHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func TestExtractTerminalEntityStateBoundaries(t *testing.T) {
	prRef := w.ExternalRef{
		Provider:  "github",
		Channel:   "https://github.com",
		Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"},
		Item:      w.ExternalRefNode{Kind: "pull_request", ID: "42"},
	}
	issueRef := w.ExternalRef{
		Provider:  "github",
		Channel:   "https://github.com",
		Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"},
		Item:      w.ExternalRefNode{Kind: "issue", ID: "43"},
	}
	repoOnly := w.ExternalRef{
		Provider:  "github",
		Channel:   "https://github.com",
		Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"},
	}
	chatThread := w.ExternalRef{
		Provider:  "lark",
		Container: w.ExternalRefNode{Kind: "chat", ID: "oc_1"},
		Item:      w.ExternalRefNode{Kind: "thread", ID: "omt_1"},
	}
	subItem := w.ExternalRef{
		Provider:  "subscription",
		Container: w.ExternalRefNode{Kind: "source", ID: "sub-ci"},
		Item:      w.ExternalRefNode{Kind: "item", ID: "run-9"},
	}

	// Explicit structured terminal states are recognized.
	if ref, st, ok := inboxview.ExtractTerminalEntityState([]w.ExternalRef{prRef}, "merged", nil); !ok || ref != prRef || st != w.ExternalEntityMerged {
		t.Fatalf("PR merged: got (%+v, %q, %v)", ref, st, ok)
	}
	if _, st, ok := inboxview.ExtractTerminalEntityState([]w.ExternalRef{issueRef}, "closed", nil); !ok || st != w.ExternalEntityClosed {
		t.Fatalf("Issue closed: got (%q, %v)", st, ok)
	}
	if _, st, ok := inboxview.ExtractTerminalEntityState([]w.ExternalRef{prRef}, "", []connector.Tag{{Key: "entity_state", Value: "approved"}}); !ok || st != w.ExternalEntityApproved {
		t.Fatalf("tag approved: got (%q, %v)", st, ok)
	}
	if _, st, ok := inboxview.ExtractTerminalEntityState([]w.ExternalRef{chatThread}, "", []connector.Tag{{Key: "entity_state", Value: "resolved"}}); !ok || st != w.ExternalEntityResolved {
		t.Fatalf("explicit resolved tag on thread: got (%q, %v)", st, ok)
	}

	// P0-1: Absence of explicit structured terminal state NEVER emits terminal state (no DoneRead inference!).
	for _, tc := range []struct {
		name        string
		path        []w.ExternalRef
		threadState string
		tags        []connector.Tag
	}{
		{"PR empty threadState (CI green / read)", []w.ExternalRef{prRef}, "", nil},
		{"Issue empty threadState (read)", []w.ExternalRef{issueRef}, "", nil},
		{"Open PR even with stale tag", []w.ExternalRef{prRef}, "open", []connector.Tag{{Key: "entity_state", Value: "closed"}}},
		{"Open issue", []w.ExternalRef{issueRef}, "open", nil},
		{"Container-only ref", []w.ExternalRef{repoOnly}, "closed", nil},
		{"Lark thread empty state", []w.ExternalRef{chatThread}, "", nil},
		{"Subscription empty state", []w.ExternalRef{subItem}, "", nil},
	} {
		if _, st, ok := inboxview.ExtractTerminalEntityState(tc.path, tc.threadState, tc.tags); ok {
			t.Errorf("%s must NOT emit terminal state, got %q", tc.name, st)
		}
	}
}

func TestMatchesExternalEntityRef(t *testing.T) {
	publicPR := w.ExternalRef{
		Provider:  "github",
		Channel:   "https://github.com",
		Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"},
		Item:      w.ExternalRefNode{Kind: "pull_request", ID: "123"},
	}
	for _, match := range []string{
		"github:pr/org/repo#123",
		"github:pull_request/org/repo#123",
		"github:org/repo#123",
		"https://github.com/org/repo/pull/123",
	} {
		if !inboxview.MatchesExternalEntityRef(match, publicPR) {
			t.Errorf("expected %q to match public PR %+v", match, publicPR)
		}
	}
	for _, miss := range []string{
		"github:pr/org/repo#124",
		"github:issue/org/repo#123",
		"gitlab:mr/org/repo!123",
		"https://github.com/org/repo/issues/123",
		"https://ghe.example.com/org/repo/pull/123",
		"",
	} {
		if inboxview.MatchesExternalEntityRef(miss, publicPR) {
			t.Errorf("expected %q NOT to match public PR %+v", miss, publicPR)
		}
	}

	// P2-1: GitHub Enterprise strict Channel isolation.
	ghePR := w.ExternalRef{
		Provider:  "github",
		Channel:   "https://ghe.example.com",
		Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"},
		Item:      w.ExternalRefNode{Kind: "pull_request", ID: "123"},
	}
	if !inboxview.MatchesExternalEntityRef("https://ghe.example.com/org/repo/pull/123", ghePR) {
		t.Errorf("expected same-host GHE URL to match %+v", ghePR)
	}
	for _, miss := range []string{
		"https://github.com/org/repo/pull/123",
		"https://ghe-other.example.com/org/repo/pull/123",
		"github:pr/org/repo#123",
		"github:org/repo#123",
	} {
		if inboxview.MatchesExternalEntityRef(miss, ghePR) {
			t.Errorf("GHE PR must NOT match %q", miss)
		}
	}

	// P2-1: GitLab MR '!' vs Issue '#' strict separation + host isolation (both pull_request from GitLabRef and merge_request).
	glMRCanonical := inboxview.GitLabRef(connector.InboxThing{URL: "https://gitlab.com/group/sub/repo/-/merge_requests/9"})
	glMR := w.ExternalRef{
		Provider:  "gitlab",
		Channel:   "https://gitlab.com",
		Container: w.ExternalRefNode{Kind: "repository", ID: "group/sub/repo"},
		Item:      w.ExternalRefNode{Kind: "merge_request", ID: "9"},
	}
	// P2-C: CanonicalEntityKey normalizes GitLab merge_request and pull_request to the exact same dedup key.
	if k1, k2 := inboxview.CanonicalEntityKey(glMRCanonical), inboxview.CanonicalEntityKey(glMR); k1 != k2 {
		t.Fatalf("CanonicalEntityKey mismatch between GitLab pull_request (%q) and merge_request (%q)", k1, k2)
	}
	for _, target := range []w.ExternalRef{glMRCanonical, glMR} {
		for _, match := range []string{
			"gitlab:mr/group/sub/repo!9",
			"gitlab:group/sub/repo!9",
			"https://gitlab.com/group/sub/repo/-/merge_requests/9",
		} {
			if !inboxview.MatchesExternalEntityRef(match, target) {
				t.Errorf("expected %q to match GitLab MR %+v", match, target)
			}
		}
		for _, miss := range []string{
			"gitlab:group/sub/repo#9",
			"gitlab:issue/group/sub/repo#9",
			"gitlab:group/sub/repo/9",
			"https://gitlab.com/group/sub/repo/-/issues/9",
			"https://gitlab.internal.example/group/sub/repo/-/merge_requests/9",
		} {
			if inboxview.MatchesExternalEntityRef(miss, target) {
				t.Errorf("GitLab MR %+v must NOT match %q", target, miss)
			}
		}
	}

	glIssue := w.ExternalRef{
		Provider:  "gitlab",
		Channel:   "https://gitlab.com",
		Container: w.ExternalRefNode{Kind: "repository", ID: "group/sub/repo"},
		Item:      w.ExternalRefNode{Kind: "issue", ID: "9"},
	}
	if kMR, kIss := inboxview.CanonicalEntityKey(glMR), inboxview.CanonicalEntityKey(glIssue); kMR == kIss {
		t.Fatalf("CanonicalEntityKey must separate GitLab MR and Issue, both gave %q", kMR)
	}
	for _, match := range []string{
		"gitlab:issue/group/sub/repo#9",
		"gitlab:group/sub/repo#9",
		"https://gitlab.com/group/sub/repo/-/issues/9",
	} {
		if !inboxview.MatchesExternalEntityRef(match, glIssue) {
			t.Errorf("expected %q to match GitLab Issue", match)
		}
	}
	for _, miss := range []string{
		"gitlab:group/sub/repo!9",
		"gitlab:mr/group/sub/repo!9",
		"gitlab:group/sub/repo/9",
		"https://gitlab.com/group/sub/repo/-/merge_requests/9",
	} {
		if inboxview.MatchesExternalEntityRef(miss, glIssue) {
			t.Errorf("GitLab Issue must NOT match %q", miss)
		}
	}

	privateGL := w.ExternalRef{
		Provider:  "gitlab",
		Channel:   "https://gitlab.internal.example",
		Container: w.ExternalRefNode{Kind: "repository", ID: "group/repo"},
		Item:      w.ExternalRefNode{Kind: "merge_request", ID: "9"},
	}
	if !inboxview.MatchesExternalEntityRef("https://gitlab.internal.example/group/repo/-/merge_requests/9", privateGL) {
		t.Errorf("expected private GitLab URL to match %+v", privateGL)
	}
	if inboxview.MatchesExternalEntityRef("gitlab:mr/group/repo!9", privateGL) {
		t.Errorf("private GitLab MR must NOT match host-less shorthand")
	}
}

func TestPlanEntityStateReconciliationSafety(t *testing.T) {
	pr := w.ExternalRef{
		Provider:  "github",
		Channel:   "https://github.com",
		Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"},
		Item:      w.ExternalRefNode{Kind: "pull_request", ID: "55"},
	}
	path := []w.ExternalRef{pr}
	cands := []inboxview.EntityCandidate{
		inboxview.NewEntityCandidate("sib-fyi", "author", "fyi", true, false, false, false, false, path, "", "", false, false),
		inboxview.NewEntityCandidate("sib-review", "review_requested", "action", true, false, false, false, false, path, "", "", false, false),
		inboxview.NewEntityCandidate("sib-approval", "approval", "action", true, false, false, false, false, path, "", "", false, false),
		inboxview.NewEntityCandidate("keep-draft", "review_requested", "fyi", true, false, false, true, false, path, "", "", false, false),
		inboxview.NewEntityCandidate("keep-active", "review_requested", "action", true, false, false, false, true, path, "", "", false, false),
		inboxview.NewEntityCandidate("keep-mention", "mention", "action", true, false, false, false, false, path, "", "", false, false),
		inboxview.NewEntityCandidate("keep-vis", "review_requested", "fyi", true, true, false, false, false, path, "", "", false, false),
		inboxview.NewEntityCandidate("keep-muted", "review_requested", "fyi", true, false, true, false, false, path, "", "", false, false),
		inboxview.NewEntityCandidate("src-self", "review_requested", "fyi", true, false, false, false, false, path, "", "", false, false),
		inboxview.NewEntityCandidate("grouped-new", "review_requested", "fyi", true, false, false, false, false, path, "", "", false, false),
		inboxview.NewEntityCandidate("wait-pr", "mention", "action", true, false, false, false, false, path, w.FollowTargetExternalEntity, "github:pr/org/repo#55", true, false),
		inboxview.NewEntityCandidate("wait-woken", "mention", "action", true, false, false, false, false, path, w.FollowTargetExternalEntity, "github:pr/org/repo#55", true, true),
		inboxview.NewEntityCandidate("wait-active", "mention", "action", true, false, false, false, true, path, w.FollowTargetExternalEntity, "github:pr/org/repo#55", true, false),
		inboxview.NewEntityCandidate("wait-vis", "mention", "action", true, true, false, false, false, path, w.FollowTargetExternalEntity, "github:pr/org/repo#55", true, false),
	}

	// Merged supersedes fyi + review_requested + approval, skips excludeIDs, wakes only eligible wait-pr.
	exclude := map[string]bool{"src-self": true, "grouped-new": true}
	plan := inboxview.PlanEntityStateReconciliation(exclude, pr, w.ExternalEntityMerged, cands)
	if !reflect.DeepEqual(plan.SupersedeIDs(), []string{"sib-approval", "sib-fyi", "sib-review"}) {
		t.Fatalf("merged supersedeIDs: got %v, want [sib-approval sib-fyi sib-review]", plan.SupersedeIDs())
	}
	if !reflect.DeepEqual(plan.WakeIDs(), []string{"wait-pr"}) {
		t.Fatalf("merged wakeIDs: got %v, want [wait-pr]", plan.WakeIDs())
	}

	// P2-2: ExternalEntityApproved must NOT supersede review_requested or fyi on multi-reviewer PRs; only explicit approval.
	approvedPlan := inboxview.PlanEntityStateReconciliation(exclude, pr, w.ExternalEntityApproved, cands)
	if !reflect.DeepEqual(approvedPlan.SupersedeIDs(), []string{"sib-approval"}) {
		t.Fatalf("approved supersedeIDs: got %v, want [sib-approval]", approvedPlan.SupersedeIDs())
	}
	if !reflect.DeepEqual(approvedPlan.WakeIDs(), []string{"wait-pr"}) {
		t.Fatalf("approved wakeIDs: got %v, want [wait-pr]", approvedPlan.WakeIDs())
	}
}

func TestInboxFoldedNoiseAndDonePreservesExternalEntityState(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	future := now.Add(24 * time.Hour)

	prRef := w.ExternalRef{
		Provider:  "github",
		Channel:   "https://github.com",
		Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"},
		Item:      w.ExternalRefNode{Kind: "pull_request", ID: "88"},
	}
	prPath, err := externalbindingadapt.Path(prRef)
	if err != nil {
		t.Fatal(err)
	}

	sibReview := assistant.InboxItem{
		ID: "sib-review", Source: "github", Kind: "review_requested", Tier: assistant.TierAction,
		Title: "PR #88 review", StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Last: "r1",
		ExternalPath: prPath,
		Connector:    &assistant.InboxConnector{Thread: "org/repo#88-old-review", ThreadState: "open", URL: "https://github.com/org/repo/pull/88"},
	}
	sibDraft := assistant.InboxItem{
		ID: "sib-draft", Source: "github", Kind: "review_requested", Tier: assistant.TierAction,
		Title: "PR #88 with unsent draft", StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Last: "r2",
		ExternalPath: prPath,
		Connector:    &assistant.InboxConnector{Thread: "org/repo#88-draft", ThreadState: "open", URL: "https://github.com/org/repo/pull/88"},
		Suggestion:   &assistant.InboxSuggestion{Version: 1, Kind: assistant.SuggestReply, Text: "LGTM once green", At: now.Add(-30 * time.Minute)},
	}
	sibVisExcluded := assistant.InboxItem{
		ID: "sib-vis", Source: "github", Kind: "review_requested", Tier: assistant.TierFYI,
		Title: "PR #88 hidden", StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Last: "r3",
		VisibilityExcluded: true,
		ExternalPath:       prPath,
		Connector:          &assistant.InboxConnector{Thread: "org/repo#88-vis", ThreadState: "open", URL: "https://github.com/org/repo/pull/88"},
	}
	since := now.Add(-30 * time.Minute)
	waitCard := assistant.InboxItem{
		ID: "wait-customer", Source: "mail", Tier: assistant.TierAction,
		Title: "Tell customer when PR #88 merges", StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Last: "m1",
		Handling: &assistant.InboxHandling{State: assistant.HandlingWaiting, Since: &since},
		Follow: &assistant.InboxFollow{
			TargetKind:  w.FollowTargetExternalEntity,
			ExternalRef: "github:pr/org/repo#88",
			Who:         "PR #88",
			Next:        "Send release note",
			CheckAt:     &future,
		},
	}
	canonicalCard := assistant.InboxItem{
		ID: "gh-88", Source: "github", Kind: "author", Tier: assistant.TierNoise,
		Title: "PR #88 updates", StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Last: "m-old",
		ExternalPath: prPath,
		Connector:    &assistant.InboxConnector{Thread: "org/repo#88", ThreadState: "open", URL: "https://github.com/org/repo/pull/88"},
	}
	seedItems(t, st, sibReview, sibDraft, sibVisExcluded, waitCard, canonicalCard)

	watch, err := st.CreateExternalWatch(ctx, "watch-pr-88", w.ExternalWatchInput{
		Title:       "Watch PR #88",
		ExternalRef: prPath[0],
		OnMatch:     w.ExternalWatchActionNotify,
		OneShot:     true,
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	s := assistant.New(assistant.Options{
		Hub:     testHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})

	if err := s.InboxCollected(ctx, w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID:  "github",
			Via: "github",
			Things: []connectorwire.InboxThing{{
				Thread:      "org/repo#88",
				Last:        "m-merged",
				At:          now,
				Title:       "PR #88",
				URL:         "https://github.com/org/repo/pull/88",
				ThreadState: "merged",
				Done:        connectorwire.DoneRead,
				Tier:        connectorwire.TierNoise,
			}},
		}},
	}); err != nil {
		t.Fatalf("InboxCollected: %v", err)
	}

	gotReview := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/sib-review", "", "", "en", 200)
	if gotReview.DoneAt == nil || gotReview.DoneBy != "superseded" || gotReview.Now != assistant.NowDoneSuperseded {
		t.Fatalf("sib-review not superseded cleanly: doneAt=%v doneBy=%q now=%q", gotReview.DoneAt, gotReview.DoneBy, gotReview.Now)
	}
	if gotReview.Connector == nil || gotReview.Connector.ThreadState != "merged" {
		t.Fatalf("sib-review ThreadState not updated: %+v", gotReview.Connector)
	}
	if wantReason := inboxview.EntitySupersededReason(i18n.ZhHans, w.ExternalEntityMerged); gotReview.Reason == "" || gotReview.Reason != wantReason {
		t.Fatalf("sib-review Reason = %q, want %q", gotReview.Reason, wantReason)
	}

	gotDraft := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/sib-draft", "", "", "en", 200)
	if gotDraft.DoneAt != nil || gotDraft.Suggestion == nil || gotDraft.Suggestion.Text != "LGTM once green" {
		t.Fatalf("sib-draft unsent reply must be preserved: %+v", gotDraft)
	}

	gotVis := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/sib-vis", "", "", "en", 200)
	if gotVis.DoneAt != nil || gotVis.Connector.ThreadState != "open" {
		t.Fatalf("sib-vis must remain untouched: %+v", gotVis)
	}

	gotWait := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/wait-customer", "", "", "en", 200)
	if gotWait.Follow == nil || !gotWait.Follow.Due || gotWait.Now != assistant.NowCheckDue {
		t.Fatalf("wait-customer should be woken to check_due: follow=%+v now=%q", gotWait.Follow, gotWait.Now)
	}

	ready, err := st.ReadyExternalInboxEvents(ctx, now.Add(time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	foundTerminal := false
	for _, ev := range ready {
		if ev.Ref == prPath[0] && ev.EntityState == w.ExternalEntityMerged {
			foundTerminal = true
		}
	}
	if !foundTerminal {
		t.Fatalf("expected captured terminal external event for watch %s, got ready=%+v", watch.ID, ready)
	}

	// Folded TierNoise with Done=="" (closed issue) STILL supersedes sibling & wakes wait.
	issueRef := w.ExternalRef{
		Provider:  "github",
		Channel:   "https://github.com",
		Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"},
		Item:      w.ExternalRefNode{Kind: "issue", ID: "99"},
	}
	issuePath, err := externalbindingadapt.Path(issueRef)
	if err != nil {
		t.Fatal(err)
	}
	seedItems(t, st,
		assistant.InboxItem{
			ID: "sib-issue-fyi", Source: "github", Kind: "author", Tier: assistant.TierFYI,
			Title: "Issue #99", StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Last: "i1",
			ExternalPath: issuePath,
			Connector:    &assistant.InboxConnector{Thread: "org/repo#99-old", ThreadState: "open", URL: "https://github.com/org/repo/issues/99"},
		},
		assistant.InboxItem{
			ID: "wait-issue", Source: "mail", Tier: assistant.TierAction,
			Title: "Follow Issue #99", StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Last: "i2",
			Handling: &assistant.InboxHandling{State: assistant.HandlingWaiting, Since: &since},
			Follow: &assistant.InboxFollow{
				TargetKind: w.FollowTargetExternalEntity, ExternalRef: "github:issue/org/repo#99",
				Who: "Issue #99", Next: "Close ticket", CheckAt: &future,
			},
		},
	)
	s2 := assistant.New(assistant.Options{
		Hub:     testHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})
	if err := s2.InboxCollected(ctx, w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID:  "github",
			Via: "github",
			Things: []connectorwire.InboxThing{{
				Thread:      "org/repo#99",
				Last:        "i-closed",
				At:          now,
				Title:       "Issue #99",
				URL:         "https://github.com/org/repo/issues/99",
				ThreadState: "closed",
				Tier:        connectorwire.TierNoise,
			}},
		}},
	}); err != nil {
		t.Fatalf("InboxCollected folded noise issue: %v", err)
	}
	gotIssueSib := requestLang[assistant.InboxItem](t, s2, "GET", "/api/v1/inbox/sib-issue-fyi", "", "", "en", 200)
	if gotIssueSib.DoneBy != "superseded" || gotIssueSib.Now != assistant.NowDoneSuperseded {
		t.Fatalf("folded noise failed to supersede issue sibling: %+v", gotIssueSib)
	}
	gotIssueWait := requestLang[assistant.InboxItem](t, s2, "GET", "/api/v1/inbox/wait-issue", "", "", "en", 200)
	if gotIssueWait.Follow == nil || !gotIssueWait.Follow.Due || gotIssueWait.Now != assistant.NowCheckDue {
		t.Fatalf("folded noise failed to wake external_entity wait: %+v", gotIssueWait)
	}
}

func TestInboxPollReplayIdempotencyWakeCircuitBreakerAndProtectionMatrix(t *testing.T) {
	base := openStore(t)
	st := &reconStore{observedStore: base}
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	future := now.Add(12 * time.Hour)
	since := now.Add(-30 * time.Minute)

	prRef := w.ExternalRef{
		Provider:  "github",
		Channel:   "https://github.com",
		Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"},
		Item:      w.ExternalRefNode{Kind: "pull_request", ID: "188"},
	}
	prPath, err := externalbindingadapt.Path(prRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateExternalWatch(ctx, "watch-pr-188", w.ExternalWatchInput{
		Title: "Watch PR #188", ExternalRef: prPath[0], OnMatch: w.ExternalWatchActionNotify, OneShot: true,
	}, now); err != nil {
		t.Fatal(err)
	}

	makeSib := func(id string) assistant.InboxItem {
		return assistant.InboxItem{
			ID: id, Source: "github", Kind: "review_requested", Tier: assistant.TierFYI,
			Title: "PR #188 " + id, StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Last: "r-" + id,
			ExternalPath: prPath,
			Connector:    &assistant.InboxConnector{Thread: "org/repo#188-" + id, ThreadState: "open", URL: "https://github.com/org/repo/pull/188"},
		}
	}
	// Protected supersede candidates (P1-5):
	sibHandback := makeSib("keep-handback")
	sibHandback.Suggestion = &assistant.InboxSuggestion{Version: 1, Kind: assistant.SuggestConclusion, Handback: true, Text: "Decide rollout", At: since}

	sibLegacyDraft := makeSib("keep-legacy-draft")
	sibLegacyDraft.Agent = &assistant.InboxAgent{Draft: "Legacy draft text"}

	sibSending := makeSib("keep-sending")
	sibSending.SuggestionAttempts = []*assistant.InboxSuggestionAttempt{{Version: 1, Status: "sending", Text: "Sending..."}}

	sibUnknown := makeSib("keep-unknown")
	sibUnknown.SuggestionAttempts = []*assistant.InboxSuggestionAttempt{{Version: 1, Status: "unknown", Text: "Uncertain..."}}

	sibWake := makeSib("keep-agent-wake")
	sibWake.Agent = &assistant.InboxAgent{Wake: true}

	sibDeferred := makeSib("keep-agent-deferred")
	sibDeferred.Agent = &assistant.InboxAgent{DeferredAt: &since}

	sibRunning := makeSib("keep-agent-running")
	sibRunning.Agent = &assistant.InboxAgent{State: assistant.AgentRunning}

	sibQueued := makeSib("keep-agent-queued")
	sibQueued.Agent = &assistant.InboxAgent{State: assistant.AgentQueued}

	sibTaskFollow := makeSib("keep-follow-task")
	sibTaskFollow.Follow = &assistant.InboxFollow{TargetKind: w.FollowTargetTask, TaskID: "t-1", CheckAt: &future}

	sibCounterparty := makeSib("keep-follow-counterparty")
	sibCounterparty.Follow = &assistant.InboxFollow{TargetKind: w.FollowTargetCounterparty, Who: "Alice", Due: true}

	// Eligible supersede sibling:
	sibEligible := makeSib("sib-eligible")

	// Canonical open PR row:
	canonical := assistant.InboxItem{
		ID: "gh-188", Source: "github", Kind: "author", Tier: assistant.TierNoise,
		Title: "PR #188", StartedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Last: "m-open",
		ExternalPath: prPath,
		Connector:    &assistant.InboxConnector{Thread: "org/repo#188", ThreadState: "open", URL: "https://github.com/org/repo/pull/188"},
	}

	// P0-2 + P1-3 wait cards:
	// 1) Twin ON + matching Agent.Of == Last + HandlingWaiting + Checks=2 -> pulls CheckAt to now WITHOUT resetting Checks!
	waitTwinOK := assistant.InboxItem{
		ID: "wait-twin-ok", Source: "mail", Tier: assistant.TierAction,
		Title: "Wait Twin OK", StartedAt: since, UpdatedAt: since, Last: "w1",
		Agent:    &assistant.InboxAgent{SessionID: "sess-1", MachineID: "mac-1", Of: "w1"},
		Handling: &assistant.InboxHandling{State: assistant.HandlingWaiting, Since: &since},
		Follow: &assistant.InboxFollow{
			TargetKind: w.FollowTargetExternalEntity, ExternalRef: "github:pr/org/repo#188",
			Who: "PR #188", Next: "Notify customer", CheckAt: &future, Checks: 2,
		},
	}
	// 2) Stale Agent.Of != Last -> must surface Follow.Due = true & HandlingDone (never stall!).
	waitStaleOf := assistant.InboxItem{
		ID: "wait-stale-of", Source: "mail", Tier: assistant.TierAction,
		Title: "Wait Stale Of", StartedAt: since, UpdatedAt: since, Last: "w2-new",
		Agent:    &assistant.InboxAgent{SessionID: "sess-2", MachineID: "mac-1", Of: "w2-old"},
		Handling: &assistant.InboxHandling{State: assistant.HandlingWaiting, Since: &since},
		Follow: &assistant.InboxFollow{
			TargetKind: w.FollowTargetExternalEntity, ExternalRef: "github:pr/org/repo#188",
			Who: "PR #188", Next: "Surface stale", CheckAt: &future, Checks: 1,
		},
	}
	// 3) Active HandlingLooking -> must NOT be interrupted or overwritten to HandlingDone!
	waitLooking := assistant.InboxItem{
		ID: "wait-looking", Source: "mail", Tier: assistant.TierAction,
		Title: "Wait Looking", StartedAt: since, UpdatedAt: since, Last: "w3",
		Handling: &assistant.InboxHandling{State: assistant.HandlingLooking, Since: &since},
		Follow: &assistant.InboxFollow{
			TargetKind: w.FollowTargetExternalEntity, ExternalRef: "github:pr/org/repo#188",
			Who: "PR #188", Next: "Active turn", CheckAt: &future,
		},
	}
	// 4) Pending Suggestion on wait card -> must NOT be overwritten to HandlingDone!
	waitPendingSug := assistant.InboxItem{
		ID: "wait-pending-sug", Source: "mail", Tier: assistant.TierAction,
		Title: "Wait Pending Sug", StartedAt: since, UpdatedAt: since, Last: "w4",
		Handling:   &assistant.InboxHandling{State: assistant.HandlingWaiting, Since: &since},
		Suggestion: &assistant.InboxSuggestion{Version: 1, Kind: assistant.SuggestConclusion, Text: "Already drafted", At: since},
		Follow: &assistant.InboxFollow{
			TargetKind: w.FollowTargetExternalEntity, ExternalRef: "github:pr/org/repo#188",
			Who: "PR #188", Next: "Pending sug", CheckAt: &future,
		},
	}

	seedItems(t, base,
		sibHandback, sibLegacyDraft, sibSending, sibUnknown, sibWake, sibDeferred, sibRunning, sibQueued,
		sibTaskFollow, sibCounterparty, sibEligible, canonical,
		waitTwinOK, waitStaleOf, waitLooking, waitPendingSug,
	)

	deviceCallCh := make(chan struct{}, 8)
	hub := &reconHub{inboxCfgJSON: json.RawMessage(`{"agent":{"enabled":true}}`), deviceCallCh: deviceCallCh}
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})

	round := w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID: "github", Via: "github",
			Things: []connectorwire.InboxThing{{
				Thread: "org/repo#188", Last: "m-merged", At: now, Title: "PR #188",
				URL: "https://github.com/org/repo/pull/188", ThreadState: "merged", Done: connectorwire.DoneRead, Tier: connectorwire.TierNoise,
			}},
		}},
	}

	// Poll 1: supersedes eligible sibling, captures watch once, wakes eligible waits once.
	st.resetCounts()
	if err := s.InboxCollected(ctx, round); err != nil {
		t.Fatalf("Poll 1 InboxCollected: %v", err)
	}
	// Wait deterministically for the async handInbox pass triggered by Poll 1 to attempt the Twin wake
	// before inspecting wake state and resetting counters for Poll 2 (zero time.Sleep).
	select {
	case <-deviceCallCh:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for Poll 1 handInbox Twin wake on wait-twin-ok")
	}
	gotEligible := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/sib-eligible", "", "", "en", 200)
	if gotEligible.DoneBy != "superseded" {
		t.Fatalf("sib-eligible should be superseded: %+v", gotEligible)
	}
	// Assert ALL P1-5 protected items stayed open!
	for _, id := range []string{
		"keep-handback", "keep-legacy-draft", "keep-sending", "keep-unknown",
		"keep-agent-wake", "keep-agent-deferred", "keep-agent-running", "keep-agent-queued",
		"keep-follow-task", "keep-follow-counterparty",
	} {
		got := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/"+id, "", "", "en", 200)
		if got.DoneAt != nil {
			t.Fatalf("protected sibling %s must NOT be superseded: doneBy=%q", id, got.DoneBy)
		}
	}
	// Assert P0-2 + P1-3 wake semantics: CheckAt was pulled immediately WITHOUT resetting Checks=2,
	// so handInbox incremented Checks from 2 -> 3 (preserving the inboxFollowUpAskChecks=3 circuit breaker)
	// and transitioned wait-twin-ok into HandlingLooking.
	gotTwinOK := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/wait-twin-ok", "", "", "en", 200)
	if gotTwinOK.Follow == nil || gotTwinOK.Follow.Checks != 3 || gotTwinOK.Follow.Due ||
		gotTwinOK.Handling == nil || gotTwinOK.Handling.State != assistant.HandlingLooking {
		t.Fatalf("wait-twin-ok mismatch (must wake Twin and increment Checks 2->3 without reset): follow=%+v handling=%+v", gotTwinOK.Follow, gotTwinOK.Handling)
	}
	gotStale := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/wait-stale-of", "", "", "en", 200)
	if gotStale.Follow == nil || !gotStale.Follow.Due || gotStale.Follow.CheckAt != nil || gotStale.Handling.State != assistant.HandlingDone || gotStale.Follow.Checks != 1 {
		t.Fatalf("wait-stale-of must surface due+HandlingDone preserving Checks=1: follow=%+v handling=%+v", gotStale.Follow, gotStale.Handling)
	}
	gotLooking := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/wait-looking", "", "", "en", 200)
	if gotLooking.Handling == nil || gotLooking.Handling.State != assistant.HandlingLooking || gotLooking.Follow.Due {
		t.Fatalf("wait-looking active turn must NOT be interrupted: follow=%+v handling=%+v", gotLooking.Follow, gotLooking.Handling)
	}
	gotPendingSug := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/wait-pending-sug", "", "", "en", 200)
	if gotPendingSug.Handling == nil || gotPendingSug.Handling.State != assistant.HandlingWaiting || gotPendingSug.Follow.Due {
		t.Fatalf("wait-pending-sug must NOT be overwritten to HandlingDone: follow=%+v handling=%+v", gotPendingSug.Follow, gotPendingSug.Handling)
	}

	// Poll 2 (P0-2): replaying the exact same merged PR MUST produce 0 DB writes, 0 broadcasts, 0 duplicate watch captures!
	st.resetCounts()
	hub.changedCount.Store(0)
	if err := s.InboxCollected(ctx, round); err != nil {
		t.Fatalf("Poll 2 InboxCollected: %v", err)
	}
	putCalls, extCalls := st.counts()
	if putCalls != 0 || extCalls != 0 || hub.changedCount.Load() != 0 {
		t.Fatalf("Poll 2 replay storm detected: putCalls=%d extCalls=%d broadcasts=%d (want all 0)", putCalls, extCalls, hub.changedCount.Load())
	}

	// Poll 3 (P0-2 persisted dedup watermark): even if wait-twin-ok returns to HandlingWaiting with CheckAt
	// pushed into the future and another thread arrives with ThreadState=="merged" for PR #188, wait-twin-ok MUST NOT wake again!
	rawTwin, err := st.LoadExternalInboxItem(ctx, "wait-twin-ok")
	if err != nil {
		t.Fatal(err)
	}
	var persistedTwin assistant.InboxItem
	if err := json.Unmarshal(rawTwin, &persistedTwin); err != nil {
		t.Fatal(err)
	}
	if len(persistedTwin.TaskEventMarks) == 0 {
		t.Fatalf("expected persisted entity dedup mark on wait-twin-ok")
	}
	persistedTwin.Handling.State = assistant.HandlingWaiting
	persistedTwin.Follow.CheckAt = &future
	seedItems(t, base, persistedTwin)
	sReload := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	if err := sReload.InboxCollected(ctx, w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID: "github", Via: "github",
			Things: []connectorwire.InboxThing{{
				Thread: "org/repo#188-comment2", Last: "m-merged-2", At: now.Add(time.Second), Title: "PR #188 late comment",
				URL: "https://github.com/org/repo/pull/188", ThreadState: "merged", Tier: connectorwire.TierNoise,
			}},
		}},
	}); err != nil {
		t.Fatalf("Poll 3 InboxCollected: %v", err)
	}
	gotTwinAgain := requestLang[assistant.InboxItem](t, sReload, "GET", "/api/v1/inbox/wait-twin-ok", "", "", "en", 200)
	if gotTwinAgain.Follow.CheckAt == nil || !gotTwinAgain.Follow.CheckAt.Equal(future) || gotTwinAgain.Follow.Checks != 3 {
		t.Fatalf("persisted watermark must block duplicate wake for same (ref, merged): follow=%+v", gotTwinAgain.Follow)
	}

	// P1-3 Twin disabled: waiting card with valid Agent.Of == Last surfaces Follow.Due=true + HandlingDone instead of stalling!
	waitTwinOff := assistant.InboxItem{
		ID: "wait-twin-off", Source: "mail", Tier: assistant.TierAction,
		Title: "Wait Twin Off", StartedAt: since, UpdatedAt: since, Last: "wo1",
		Agent:    &assistant.InboxAgent{SessionID: "sess-off", MachineID: "mac-1", Of: "wo1"},
		Handling: &assistant.InboxHandling{State: assistant.HandlingWaiting, Since: &since},
		Follow: &assistant.InboxFollow{
			TargetKind: w.FollowTargetExternalEntity, ExternalRef: "github:pr/org/repo#189",
			Who: "PR #189", Next: "Follow up", CheckAt: &future, Checks: 1,
		},
	}
	seedItems(t, base, waitTwinOff)
	hubOff := &reconHub{inboxCfgJSON: json.RawMessage(`{"agent":{"enabled":false}}`)}
	sOff := assistant.New(assistant.Options{Hub: hubOff, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	if err := sOff.InboxCollected(ctx, w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID: "github", Via: "github",
			Things: []connectorwire.InboxThing{{
				Thread: "org/repo#189", Last: "m189", At: now, Title: "PR #189",
				URL: "https://github.com/org/repo/pull/189", ThreadState: "merged", Done: connectorwire.DoneRead,
			}},
		}},
	}); err != nil {
		t.Fatalf("Twin OFF InboxCollected: %v", err)
	}
	gotOff := requestLang[assistant.InboxItem](t, sOff, "GET", "/api/v1/inbox/wait-twin-off", "", "", "en", 200)
	if gotOff.Follow == nil || !gotOff.Follow.Due || gotOff.Follow.CheckAt != nil || gotOff.Handling.State != assistant.HandlingDone || gotOff.Follow.Checks != 1 {
		t.Fatalf("Twin OFF must surface due+HandlingDone instead of stalling: follow=%+v handling=%+v", gotOff.Follow, gotOff.Handling)
	}
}

func TestInboxLiveVisibilityAndUnadmittedPluginIsolation(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	future := now.Add(12 * time.Hour)
	since := now.Add(-30 * time.Minute)

	// 1. Live cfg.Visibility excludes Lark chat "oc_secret" (item is NOT pre-flagged VisibilityExcluded on disk!).
	larkRef := w.ExternalRef{
		Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_secret"}, Item: w.ExternalRefNode{Kind: "thread", ID: "omt_secret"},
	}
	larkPath, err := externalbindingadapt.Path(larkRef)
	if err != nil {
		t.Fatal(err)
	}
	seedItems(t, st,
		assistant.InboxItem{
			ID: "sib-secret", Source: "lark", Kind: assistant.KindGroup, Tier: assistant.TierFYI,
			Title: "Secret thread", StartedAt: since, UpdatedAt: since, Last: "l1",
			Lark: &assistant.InboxLark{FeedID: "oc_secret", IsGroup: true}, ExternalPath: larkPath,
		},
		assistant.InboxItem{
			ID: "wait-secret", Source: "mail", Tier: assistant.TierAction,
			Title: "Wait secret", StartedAt: since, UpdatedAt: since, Last: "w1",
			Handling: &assistant.InboxHandling{State: assistant.HandlingWaiting, Since: &since},
			Follow: &assistant.InboxFollow{
				TargetKind: w.FollowTargetExternalEntity, ExternalRef: "lark:oc_secret#omt_secret",
				Who: "Secret", Next: "Act", CheckAt: &future,
			},
		},
		// Merged survivor whose hidden MergedFrom member is in excluded chat "oc_secret":
		assistant.InboxItem{
			ID: "member-secret", Source: "lark", Kind: assistant.KindGroup, Tier: assistant.TierFYI,
			Title: "Hidden member", StartedAt: since, UpdatedAt: since, Last: "m1",
			MergedInto: "survivor-mixed", Lark: &assistant.InboxLark{FeedID: "oc_secret", IsGroup: true},
		},
		assistant.InboxItem{
			ID: "survivor-mixed", Source: "github", Kind: "review_requested", Tier: assistant.TierFYI,
			Title: "Mixed survivor", StartedAt: since, UpdatedAt: since, Last: "s1",
			MergedFrom: []assistant.InboxMergeRef{{ID: "member-secret", Source: "lark"}},
			Connector:  &assistant.InboxConnector{Thread: "org/repo#301-mix", ThreadState: "open", URL: "https://github.com/org/repo/pull/301"},
			ExternalPath: []w.ExternalRef{{
				Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"}, Item: w.ExternalRefNode{Kind: "pull_request", ID: "301"},
			}},
		},
	)

	hubVis := &reconHub{
		inboxCfgJSON: json.RawMessage(`{"visibility":{"sources":["lark"],"chats":["oc_secret"]}}`),
	}
	sVis := assistant.New(assistant.Options{Hub: hubVis, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	// Source thing in excluded chat "oc_secret" (src==nil) -> MUST NOT supersede or wake!
	if err := sVis.InboxCollected(ctx, w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID: "lark", Via: "lark",
			Things: []connectorwire.InboxThing{{
				Thread: "larkcli:chat:oc_secret:thread:omt_secret", Kind: assistant.KindGroup, Last: "l2", At: now,
				Title: "Resolved", Done: connectorwire.DoneRead,
				Tags: []connector.Tag{{Key: connector.TagChat, Value: "oc_secret"}, {Key: "entity_state", Value: "resolved"}},
			}},
		}},
	}); err != nil {
		t.Fatalf("live visibility InboxCollected: %v", err)
	}
	if got := requestLang[assistant.InboxItem](t, sVis, "GET", "/api/v1/inbox/sib-secret", "", "", "en", 200); got.DoneAt != nil {
		t.Fatalf("live cfg.Visibility excluded source superseded sibling: %+v", got)
	}
	if got := requestLang[assistant.InboxItem](t, sVis, "GET", "/api/v1/inbox/wait-secret", "", "", "en", 200); got.Follow.Due {
		t.Fatalf("live cfg.Visibility excluded source woke wait card: %+v", got)
	}
	// Public GitHub PR #301 merges, but candidate survivor-mixed contains hidden excluded Lark member -> MUST NOT be superseded!
	if err := sVis.InboxCollected(ctx, w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID: "github", Via: "github",
			Things: []connectorwire.InboxThing{{
				Thread: "org/repo#301", Last: "g1", At: now, Title: "PR #301",
				URL: "https://github.com/org/repo/pull/301", ThreadState: "merged", Done: connectorwire.DoneRead,
			}},
		}},
	}); err != nil {
		t.Fatalf("merged member visibility InboxCollected: %v", err)
	}
	if got := requestLang[assistant.InboxItem](t, sVis, "GET", "/api/v1/inbox/survivor-mixed", "", "", "en", 200); got.DoneAt != nil {
		t.Fatalf("survivor with visibility-excluded merged member must NOT be superseded: %+v", got)
	}

	// 2. Unreadable InboxConfigMethod -> fail-closed: 0 supersede, 0 wake!
	pr302 := w.ExternalRef{
		Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"}, Item: w.ExternalRefNode{Kind: "pull_request", ID: "302"},
	}
	seedItems(t, st, assistant.InboxItem{
		ID: "sib-cfg-err", Source: "github", Kind: "review_requested", Tier: assistant.TierFYI,
		Title: "PR #302", StartedAt: since, UpdatedAt: since, Last: "c1",
		ExternalPath: []w.ExternalRef{pr302},
		Connector:    &assistant.InboxConnector{Thread: "org/repo#302-sib", ThreadState: "open", URL: "https://github.com/org/repo/pull/302"},
	})
	hubErr := &reconHub{inboxCfgErr: errors.New("hub unavailable")}
	sErr := assistant.New(assistant.Options{Hub: hubErr, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	if err := sErr.InboxCollected(ctx, w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID: "github", Via: "github",
			Things: []connectorwire.InboxThing{{
				Thread: "org/repo#302", Last: "c2", At: now, Title: "PR #302",
				URL: "https://github.com/org/repo/pull/302", ThreadState: "merged", Done: connectorwire.DoneRead,
			}},
		}},
	}); err != nil {
		t.Fatalf("cfg error InboxCollected: %v", err)
	}
	if got := requestLang[assistant.InboxItem](t, sErr, "GET", "/api/v1/inbox/sib-cfg-err", "", "", "en", 200); got.DoneAt != nil {
		t.Fatalf("config error must fail closed (no supersede): %+v", got)
	}

	// 3. Unadmitted plugin item (Extension: true, no rule tier, non-empty Context) stays in b.batch.items ->
	// MUST NOT reconcile before admit() runs inboxVisibilityModelAllowed!
	pr303 := w.ExternalRef{
		Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"}, Item: w.ExternalRefNode{Kind: "pull_request", ID: "303"},
	}
	seedItems(t, st, assistant.InboxItem{
		ID: "sib-plugin-unadmitted", Source: "github", Kind: "review_requested", Tier: assistant.TierFYI,
		Title: "PR #303", StartedAt: since, UpdatedAt: since, Last: "p1",
		ExternalPath: []w.ExternalRef{pr303},
		Connector:    &assistant.InboxConnector{Thread: "org/repo#303-sib", ThreadState: "open", URL: "https://github.com/org/repo/pull/303"},
	})
	hubPlug := &reconHub{inboxCfgJSON: json.RawMessage(`{}`)}
	sPlug := assistant.New(assistant.Options{Hub: hubPlug, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	// No model configured -> admit() holds back the plugin item without admitting it!
	if err := sPlug.InboxCollected(ctx, w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID: "ext-gh", Via: "github", Extension: true,
			Things: []connectorwire.InboxThing{{
				Thread: "org/repo#303", Last: "p2", At: now, Title: "PR #303", Context: "Unadmitted body",
				URL: "https://github.com/org/repo/pull/303", ThreadState: "merged",
			}},
		}},
	}); err != nil {
		t.Fatalf("unadmitted plugin InboxCollected: %v", err)
	}
	if got := requestLang[assistant.InboxItem](t, sPlug, "GET", "/api/v1/inbox/sib-plugin-unadmitted", "", "", "en", 200); got.DoneAt != nil {
		t.Fatalf("unadmitted plugin item must NOT reconcile before admission: %+v", got)
	}
}

func TestExternalWatchDeliveryPreservesTerminalEvents(t *testing.T) {
	base := openStore(t)
	doneCh := make(chan string, 16)
	st := &reconStore{observedStore: base, progressDoneCh: doneCh}
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-10 * time.Minute)

	// Setup a repo-level scoped binding so inScoped==true on all PRs in org/watchrepo,
	// exercising both WatchOnly preservation (P1-4a) and TierFYI / ignore / tierTerminalWatchOnly worker paths (P1-4b/c).
	repoRef := w.ExternalRef{
		Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "org/watchrepo"},
	}
	if err := st.CreateTodo(ctx, db.TodoRow{ID: "t-scope", Title: "Scoped repo task", CreatedAt: since, UpdatedAt: since, ItemType: db.ItemTypeTask}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateExternalBinding(ctx, w.ExternalBindingInput{
		ExternalRef: repoRef, TargetKind: w.ExternalTargetTodo, TargetID: "t-scope",
	}); err != nil {
		t.Fatal(err)
	}

	makePR := func(num string) []w.ExternalRef {
		p, err := externalbindingadapt.Path(w.ExternalRef{
			Provider: "github", Channel: "https://github.com",
			Container: w.ExternalRefNode{Kind: "repository", ID: "org/watchrepo"},
			Item:      w.ExternalRefNode{Kind: "pull_request", ID: w.ExternalRefID(num)},
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	prFYI := makePR("201")
	prIgnore := makePR("202")
	prMidClose := makePR("203")

	for _, wc := range []struct {
		id  w.ExternalWatchID
		ref w.ExternalRef
	}{
		{"watch-fyi-201", prFYI[0]},
		{"watch-ignore-202", prIgnore[0]},
		{"watch-midclose-203", prMidClose[0]},
	} {
		if _, err := st.CreateExternalWatch(ctx, wc.id, w.ExternalWatchInput{
			Title: string(wc.id), ExternalRef: wc.ref, OnMatch: w.ExternalWatchActionNotify, OneShot: true,
		}, since); err != nil {
			t.Fatal(err)
		}
	}

	// Fake LLM for triageExternalInboxBatch: returns disposition="ignore" and closes item-midclose-203 mid-flight!
	var sRef atomic.Pointer[assistant.Service]
	llmSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		// Parse input summaries count so verdict array length matches group size.
		var in struct {
			Summaries []string `json:"summaries"`
		}
		if len(body.Messages) > 0 {
			_ = json.Unmarshal([]byte(body.Messages[0].Content), &in)
		}
		if s := sRef.Load(); s != nil && len(in.Summaries) > 0 && strings.Contains(in.Summaries[0], "PR #203") {
			// Close item-midclose-203 while the model is answering so re-gate returns tierTerminalWatchOnly!
			req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/item-midclose-203/done", strings.NewReader(`{}`))
			req.Header.Set(assistant.RoleHeader, "full")
			s.ServeHTTP(httptest.NewRecorder(), req)
		}
		results := make([]map[string]any, max(len(in.Summaries), 1))
		for i := range results {
			results[i] = map[string]any{"disposition": "ignore", "reason": "routine closed notice"}
		}
		resJSON, _ := json.Marshal(map[string]any{"results": results})
		payload, _ := json.Marshal(map[string]any{"content": []map[string]any{{"type": "text", "text": string(resJSON)}}})
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(payload)
	}))
	t.Cleanup(llmSrv.Close)
	keyFile := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}

	notifyCh := make(chan assistant.NotifyRequest, 16)
	hub := &reconHub{
		inboxCfgJSON: json.RawMessage(`{}`),
		hello: assistant.Hello{
			Locale: "en",
			Models: w.HubModels{AI: aiwire.Config{BaseURL: llmSrv.URL, APIKeyFile: keyFile, Model: "synthetic-model"}},
		},
		notifyCh: notifyCh,
	}

	// Seed 3 open PR items and their outbox events directly (and also test InboxCollected WatchOnly preservation on PR #204).
	seedItems(t, base,
		assistant.InboxItem{
			ID: "item-fyi-201", Source: "github", Kind: "author", Tier: assistant.TierFYI,
			TriagedAt: "c201", TriageRev: 1, Last: "c201",
			Title: "PR #201 merged", StartedAt: since, UpdatedAt: now, ExternalPath: prFYI,
			Connector: &assistant.InboxConnector{Thread: "org/watchrepo#201", ThreadState: "merged", URL: "https://github.com/org/watchrepo/pull/201"},
		},
		assistant.InboxItem{
			ID: "item-ignore-202", Source: "github", Kind: "author", Tier: "", Last: "c202",
			Title: "PR #202 closed", StartedAt: since, UpdatedAt: now, ExternalPath: prIgnore,
			Connector: &assistant.InboxConnector{Thread: "org/watchrepo#202", ThreadState: "closed", URL: "https://github.com/org/watchrepo/pull/202"},
		},
		assistant.InboxItem{
			ID: "item-midclose-203", Source: "github", Kind: "author", Tier: "", Last: "c203",
			Title: "PR #203 closed mid-triage", StartedAt: since, UpdatedAt: now, ExternalPath: prMidClose,
			Connector: &assistant.InboxConnector{Thread: "org/watchrepo#203", ThreadState: "closed", URL: "https://github.com/org/watchrepo/pull/203"},
		},
	)
	if err := base.SaveExternalInboxItems(ctx, nil, []w.ExternalInboxEvent{
		{Key: "ev-fyi-201", Ref: prFYI[0], Path: prFYI, InboxID: "item-fyi-201", Cursor: "c201", Title: "PR #201 merged", EntityState: w.ExternalEntityMerged},
		{Key: "ev-ignore-202", Ref: prIgnore[0], Path: prIgnore, InboxID: "item-ignore-202", Cursor: "c202", Title: "PR #202 closed", EntityState: w.ExternalEntityClosed},
		{Key: "ev-midclose-203", Ref: prMidClose[0], Path: prMidClose, InboxID: "item-midclose-203", Cursor: "c203", Title: "PR #203 closed mid-triage", EntityState: w.ExternalEntityClosed},
	}, now); err != nil {
		t.Fatal(err)
	}

	// Also verify prepareExternalInbox preserves WatchOnly=true when inScoped==true (P1-4a).
	pr204 := makePR("204")
	if _, err := st.CreateExternalWatch(ctx, "watch-only-204", w.ExternalWatchInput{
		Title: "watch-only-204", ExternalRef: pr204[0], OnMatch: w.ExternalWatchActionNotify, OneShot: true,
	}, since); err != nil {
		t.Fatal(err)
	}
	seedItems(t, base, assistant.InboxItem{
		ID: "gh-204", Source: "github", Kind: "author", Tier: assistant.TierFYI,
		Title: "PR #204", StartedAt: since, UpdatedAt: since, Last: "o204", ExternalPath: pr204,
		Connector: &assistant.InboxConnector{Thread: "org/watchrepo#204", ThreadState: "open", URL: "https://github.com/org/watchrepo/pull/204"},
	})

	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	sRef.Store(s)

	// Capture PR #204 terminal event BEFORE starting worker so we can assert WatchOnly==true in DB!
	if err := s.InboxCollected(ctx, w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID: "github", Via: "github",
			Things: []connectorwire.InboxThing{{
				Thread: "org/watchrepo#204", Last: "m204", At: now, Title: "PR #204",
				URL: "https://github.com/org/watchrepo/pull/204", ThreadState: "merged", Done: connectorwire.DoneRead,
			}},
		}},
	}); err != nil {
		t.Fatalf("PR #204 InboxCollected: %v", err)
	}
	ready204, err := base.ReadyExternalInboxEvents(ctx, now.Add(time.Minute), 20)
	if err != nil {
		t.Fatal(err)
	}
	found204 := false
	for _, ev := range ready204 {
		if ev.Ref == pr204[0] {
			found204 = true
			if !ev.WatchOnly {
				t.Fatalf("prepareExternalInbox overwrote WatchOnly=true when inScoped=true: %+v", ev)
			}
		}
	}
	if !found204 {
		t.Fatalf("expected captured terminal event for PR #204, got %+v", ready204)
	}

	// Start worker loop and wait deterministically for all 4 events to complete & notify!
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go s.Run(runCtx)

	wantKeys := map[string]bool{"ev-fyi-201": true, "ev-ignore-202": true, "ev-midclose-203": true}
	deadline := time.After(10 * time.Second)
	for len(wantKeys) > 0 {
		select {
		case key := <-doneCh:
			delete(wantKeys, key)
		case <-deadline:
			t.Fatalf("timed out waiting for external inbox worker completion, remaining=%v", wantKeys)
		}
	}
	gotWatches := map[string]bool{}
	wantWatches := []string{"watch-fyi-201", "watch-ignore-202", "watch-midclose-203", "watch-only-204"}
	deadline = time.After(5 * time.Second)
	for len(gotWatches) < len(wantWatches) {
		select {
		case n := <-notifyCh:
			for _, id := range wantWatches {
				if strings.Contains(n.Notification.RelatedKey, id) {
					gotWatches[id] = true
				}
			}
		case <-deadline:
			t.Fatalf("missing watch notifications: got=%v want=%v", gotWatches, wantWatches)
		}
	}
	// Confirm mid-triage closed item (tierTerminalWatchOnly) was completed without creating any auto-todo / delivery!
	for _, id := range []string{"item-midclose-203"} {
		deliveries, err := base.RecentExternalInboxOwners(ctx, prMidClose[0], "")
		if err != nil {
			t.Fatal(err)
		}
		if len(deliveries) != 0 {
			t.Fatalf("%s (tierTerminalWatchOnly) must NOT enter admitExternalPlan, got deliveries=%+v", id, deliveries)
		}
	}
}

func TestWriteGroupAndMigratedTerminalReconciliation(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	future := now.Add(12 * time.Hour)
	since := now.Add(-30 * time.Minute)

	// 1. P2-3: applyMigrated preserves multi-account Lark Channel ("2") and reconciles only account 2!
	acc2Ref := w.ExternalRef{
		Provider: "lark", Channel: "2",
		Container: w.ExternalRefNode{Kind: "chat", ID: "oc_multi"},
		Item:      w.ExternalRefNode{Kind: "thread", ID: "omt_9"},
	}
	acc1Ref := w.ExternalRef{
		Provider:  "lark",
		Container: w.ExternalRefNode{Kind: "chat", ID: "oc_multi"},
		Item:      w.ExternalRefNode{Kind: "thread", ID: "omt_9"},
	}
	seedItems(t, st,
		assistant.InboxItem{
			ID: "sib-lark-acc2", Source: "larkcli", Kind: assistant.KindGroup, Tier: assistant.TierFYI,
			Title: "Account 2 thread", StartedAt: since, UpdatedAt: since, Last: "a2-1",
			Connector:    &assistant.InboxConnector{Thread: "larkcli:chat:oc_multi:thread:omt_9:acc2"},
			ExternalPath: []w.ExternalRef{acc2Ref},
		},
		assistant.InboxItem{
			ID: "sib-lark-acc1", Source: "larkcli", Kind: assistant.KindGroup, Tier: assistant.TierFYI,
			Title: "Account 1 thread", StartedAt: since, UpdatedAt: since, Last: "a1-1",
			Connector:    &assistant.InboxConnector{Thread: "larkcli:chat:oc_multi:thread:omt_9:acc1"},
			ExternalPath: []w.ExternalRef{acc1Ref},
		},
	)

	// 2. P1-2: writeGroup does NOT self-supersede a newly grouped fyi/review terminal event, while superseding prior sibling!
	pr401 := w.ExternalRef{
		Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"}, Item: w.ExternalRefNode{Kind: "pull_request", ID: "401"},
	}
	seedItems(t, st,
		assistant.InboxItem{
			ID: "sib-grouped-old", Source: "grp-gh", Kind: "review_requested", Tier: assistant.TierFYI,
			Title: "Old PR #401", StartedAt: since, UpdatedAt: since, Last: "g-old",
			ExternalPath: []w.ExternalRef{pr401},
			Connector:    &assistant.InboxConnector{Thread: "org/repo#401-old", ThreadState: "open", URL: "https://github.com/org/repo/pull/401"},
		},
		assistant.InboxItem{
			ID: "wait-grouped-401", Source: "mail", Tier: assistant.TierAction,
			Title: "Wait PR #401", StartedAt: since, UpdatedAt: since, Last: "wg1",
			Handling: &assistant.InboxHandling{State: assistant.HandlingWaiting, Since: &since},
			Follow: &assistant.InboxFollow{
				TargetKind: w.FollowTargetExternalEntity, ExternalRef: "github:pr/org/repo#401",
				Who: "PR #401", Next: "Proceed", CheckAt: &future,
			},
		},
	)

	groupDone := make(chan struct{}, 8)
	fallbackFn := func(json.RawMessage) (json.RawMessage, error) {
		out, _ := json.Marshal(connectorwire.GroupFallbackResult{
			New: []connectorwire.GroupNew{{
				Key:      "ev-1",
				Messages: []string{"msg-1"},
				Title:    "PR #401 closed update",
				RuleTier: connectorwire.TierFYI,
			}},
		})
		return out, nil
	}
	hub := &reconHub{inboxCfgJSON: json.RawMessage(`{}`), fallback: fallbackFn}
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})

	// Wrap InboxCollected for migrated Lark account 2 terminal resolution:
	rawLarkBlock, _ := json.Marshal(assistant.InboxLark{AccountID: 2, FeedID: "oc_multi", IsGroup: true})
	if err := s.InboxCollected(ctx, w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID: "lark", Via: "lark", Migrated: true,
			Things: []connectorwire.InboxThing{{
				Thread: "chat:2:oc_multi", Kind: assistant.KindGroup, Last: "a2-done", At: now,
				Title: "Resolved", Done: connectorwire.DoneRead,
				OpenURL: "https://applink.feishu.cn/client/thread/open?open_chat_id=oc_multi&open_thread_id=omt_9",
				Tags:    []connector.Tag{{Key: "entity_state", Value: "resolved"}},
				Extra:   &connectorwire.ThingExtra{Source: "lark", Lark: rawLarkBlock},
			}},
		}},
	}); err != nil {
		t.Fatalf("applyMigrated InboxCollected: %v", err)
	}
	if got2 := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/sib-lark-acc2", "", "", "en", 200); got2.DoneBy != "superseded" {
		t.Fatalf("applyMigrated must supersede matching account-2 sibling: %+v", got2)
	}
	if got1 := requestLang[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/sib-lark-acc1", "", "", "en", 200); got1.DoneAt != nil {
		t.Fatalf("applyMigrated account-2 event must NOT cross-supersede account-1 sibling: %+v", got1)
	}

	// Trigger writeGroup via a Group:true, Meta:false source whose fallback returns a new TierFYI event on closed PR #401.
	hub2 := &reconHub{
		inboxCfgJSON: json.RawMessage(`{}`),
		fallback:     fallbackFn,
		changedCh:    groupDone,
	}
	st2 := &reconStore{observedStore: st}
	sGrp := assistant.New(assistant.Options{Hub: hub2, Store: func() assistant.Store { return st2 }, Modules: []modapi.Module{}})
	if err := sGrp.InboxCollected(ctx, w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID: "grp-gh", Via: "github", Group: true, Meta: false,
			Things: []connectorwire.InboxThing{{
				Thread: "org/repo#401", Kind: "review_requested", Last: "g-new", At: now,
				Title: "PR #401 closed", URL: "https://github.com/org/repo/pull/401",
				ThreadState: "closed", Tier: connectorwire.TierFYI,
				Group: &connectorwire.ThingGroup{
					Batch: "batch-401",
					New:   []string{"msg-1"},
				},
			}},
		}},
	}); err != nil {
		t.Fatalf("grouped InboxCollected: %v", err)
	}
	// Wait deterministically for writeGroup goroutine to save and broadcast InboxChanged (zero time.Sleep).
	select {
	case <-groupDone:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for writeGroup reconciliation")
	}

	// Prior sibling MUST be superseded and waiter MUST be woken; newly grouped event MUST remain open (no self-supersede!).
	if gotOld := requestLang[assistant.InboxItem](t, sGrp, "GET", "/api/v1/inbox/sib-grouped-old", "", "", "en", 200); gotOld.DoneBy != "superseded" {
		t.Fatalf("writeGroup failed to supersede prior sibling: %+v", gotOld)
	}
	if gotWait := requestLang[assistant.InboxItem](t, sGrp, "GET", "/api/v1/inbox/wait-grouped-401", "", "", "en", 200); gotWait.Follow == nil || !gotWait.Follow.Due {
		t.Fatalf("writeGroup failed to wake external_entity wait: %+v", gotWait)
	}
	type listResp struct {
		Items []assistant.InboxItem `json:"items"`
	}
	listed := requestLang[listResp](t, sGrp, "GET", "/api/v1/inbox?sources=all", "", "", "en", 200)
	foundNewOpen := false
	for _, it := range listed.Items {
		if it.Source == "grp-gh" && it.ID != "sib-grouped-old" {
			if it.DoneAt != nil {
				t.Fatalf("newly grouped event %s self-superseded! doneBy=%q", it.ID, it.DoneBy)
			}
			foundNewOpen = true
		}
	}
	if !foundNewOpen {
		t.Fatalf("expected newly grouped open event for grp-gh, got items=%d", len(listed.Items))
	}
}

func TestTagOnlyTerminalWatermarkAndAdmitBatchWriteDedupRollback(t *testing.T) {
	base := openStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-10 * time.Minute)

	// 1. P2-B: tag-only terminal state (empty ThreadState + entity_state tag) on an open connector item
	// stamps Connector.ThreadState on Poll 1 so Poll 2 immediately short-circuits with 0 DB writes / 0 broadcasts!
	tagRef := w.ExternalRef{
		Provider: "github", Container: w.ExternalRefNode{Kind: "repository", ID: "org/repo"}, Item: w.ExternalRefNode{Kind: "issue", ID: "502"},
	}
	seedItems(t, base, assistant.InboxItem{
		ID: "gh-502-open", Source: "github", Kind: "author", Tier: assistant.TierFYI,
		Title: "Issue #502", StartedAt: since, UpdatedAt: since, Last: "t1",
		ExternalPath: []w.ExternalRef{tagRef},
		Connector:    &assistant.InboxConnector{Thread: "org/repo#502", ThreadState: "", URL: "https://github.com/org/repo/issues/502"},
	})
	stTag := &reconStore{observedStore: base}
	hubTag := &reconHub{inboxCfgJSON: json.RawMessage(`{}`)}
	sTag := assistant.New(assistant.Options{Hub: hubTag, Store: func() assistant.Store { return stTag }, Modules: []modapi.Module{}})
	tagRound := w.InboxRound{
		Round: w.RoundFull,
		Sources: []w.InboxSource{{
			ID: "github", Via: "github",
			Things: []connectorwire.InboxThing{{
				Thread: "org/repo#502", Last: "t2", At: now, Title: "Issue #502",
				URL:  "https://github.com/org/repo/issues/502",
				Done: connectorwire.DoneRead,
				Tags: []connector.Tag{{Key: "entity_state", Value: "resolved"}},
			}},
		}},
	}
	if err := sTag.InboxCollected(ctx, tagRound); err != nil {
		t.Fatalf("tag-only Poll 1: %v", err)
	}
	gotTag := requestLang[assistant.InboxItem](t, sTag, "GET", "/api/v1/inbox/gh-502-open", "", "", "en", 200)
	if gotTag.Connector == nil || gotTag.Connector.ThreadState != "resolved" {
		t.Fatalf("Poll 1 must stamp Connector.ThreadState=resolved from tag, got %+v", gotTag.Connector)
	}
	stTag.resetCounts()
	hubTag.changedCount.Store(0)
	if err := sTag.InboxCollected(ctx, tagRound); err != nil {
		t.Fatalf("tag-only Poll 2: %v", err)
	}
	putCalls, extCalls := stTag.counts()
	if putCalls != 0 || extCalls != 0 || hubTag.changedCount.Load() != 0 {
		t.Fatalf("tag-only Poll 2 must short-circuit with 0 writes/broadcasts, got put=%d ext=%d broadcasts=%d", putCalls, extCalls, hubTag.changedCount.Load())
	}

	// 2. P2-A: same-batch admit() with open sibling + merged terminal item for the same PR #501:
	// (a) on save success, PutInboxItems receives NO duplicate item IDs and supersedes the sibling in-place;
	// (b) on save failure, BOTH newly admitted items roll back cleanly out of b.items (neither leaks).
	makeBatchRound := func(suffix string) w.InboxRound {
		return w.InboxRound{
			Round: w.RoundFull,
			Sources: []w.InboxSource{{
				ID: "ext-gh-" + suffix, Via: "github", Extension: true,
				Things: []connectorwire.InboxThing{
					{
						Thread: "org/repo#501-open-" + suffix, Kind: "review_requested", Last: "a1", At: now.Add(-time.Second),
						Title: "PR #501 review", Context: "Please review PR #501",
						URL: "https://github.com/org/repo/pull/501", ThreadState: "open",
						Extra: &connectorwire.ThingExtra{RuleTier: string(connectorwire.TierFYI)},
					},
					{
						Thread: "org/repo#501-merged-" + suffix, Kind: "author", Last: "a2", At: now,
						Title: "PR #501 merged", Context: "PR #501 merged to main",
						URL: "https://github.com/org/repo/pull/501", ThreadState: "merged",
						Extra: &connectorwire.ThingExtra{RuleTier: string(connectorwire.TierFYI)},
					},
				},
			}},
		}
	}

	// (a) Save succeeds: single deduplicated batch write + sibling superseded.
	admitChangedOK := make(chan struct{}, 8)
	stOK := &reconStore{observedStore: base}
	hubOK := &reconHub{inboxCfgJSON: json.RawMessage(`{}`), changedCh: admitChangedOK}
	sOK := assistant.New(assistant.Options{Hub: hubOK, Store: func() assistant.Store { return stOK }, Modules: []modapi.Module{}})
	if err := sOK.InboxCollected(ctx, makeBatchRound("ok")); err != nil {
		t.Fatalf("admit OK InboxCollected: %v", err)
	}
	select {
	case <-admitChangedOK:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for admit() batch save (OK)")
	}
	stOK.mu.Lock()
	batches := append([][]string(nil), stOK.putBatches...)
	stOK.mu.Unlock()
	if len(batches) == 0 {
		t.Fatalf("expected PutInboxItems call from admit()")
	}
	for _, ids := range batches {
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				t.Fatalf("duplicate item ID %q in same admit() PutInboxItems batch: %v", id, ids)
			}
			seen[id] = true
		}
	}
	type listResp struct {
		Items []assistant.InboxItem `json:"items"`
	}
	listedOK := requestLang[listResp](t, sOK, "GET", "/api/v1/inbox?sources=all", "", "", "en", 200)
	var foundSuperseded, foundMergedOpen bool
	for _, it := range listedOK.Items {
		if it.Source != "ext-gh-ok" {
			continue
		}
		if it.Kind == "review_requested" && it.DoneBy == "superseded" {
			foundSuperseded = true
		}
		if it.Kind == "author" && it.DoneAt == nil {
			foundMergedOpen = true
		}
	}
	if !foundSuperseded || !foundMergedOpen {
		t.Fatalf("same-batch admit() should supersede review sibling and keep merged item open: superseded=%v mergedOpen=%v", foundSuperseded, foundMergedOpen)
	}

	// (b) Save fails: undoWrites must cleanly delete BOTH newly created items from memory (no leaked unsaved rows!).
	undoneCh := make(chan struct{}, 8)
	stFail := &reconStore{observedStore: base, putErr: errors.New("synthetic batch write failure")}
	hubFail := &reconHub{inboxCfgJSON: json.RawMessage(`{}`)}
	sFail := assistant.New(assistant.Options{
		Hub:     hubFail,
		Store:   func() assistant.Store { return stFail },
		Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			if strings.Contains(fmt.Sprintf(format, args...), "could not be saved; it is undone") {
				undoneCh <- struct{}{}
			}
		},
	})
	if err := sFail.InboxCollected(ctx, makeBatchRound("fail")); err != nil {
		t.Fatalf("admit fail InboxCollected: %v", err)
	}
	for range 2 {
		select {
		case <-undoneCh:
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for admit() undoWrites rollback of both items")
		}
	}
	listedFail := requestLang[listResp](t, sFail, "GET", "/api/v1/inbox?sources=all", "", "", "en", 200)
	for _, it := range listedFail.Items {
		if it.Source == "ext-gh-fail" {
			t.Fatalf("failed admit() batch leaked unsaved item %s into memory (doneBy=%q)", it.ID, it.DoneBy)
		}
	}
}
