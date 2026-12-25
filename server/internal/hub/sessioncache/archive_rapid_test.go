package sessioncache

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestRapidResolveInfoInvariants(t *testing.T) {
	baseTime := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	statuses := []string{
		proto.StatusOffline, proto.StatusDone, proto.StatusIdle,
		proto.StatusWorking, proto.StatusBlocked, proto.StatusUnknown, proto.StatusInterrupted,
	}

	rapid.Check(t, func(rt *rapid.T) {
		const mid, sid, owner = "box-1", "abcd1234", "owner-1"

		listed := rapid.Bool().Draw(rt, "listed")
		var row proto.Session
		if listed {
			row = proto.Session{
				MachineID:           mid,
				SessionID:           sid,
				Title:               rapid.SampledFrom([]string{"", "Archived title"}).Draw(rt, "rowTitle"),
				Status:              rapid.SampledFrom(statuses).Draw(rt, "rowStatus"),
				Archived:            rapid.Bool().Draw(rt, "rowArchived"),
				Assistant:           rapid.Bool().Draw(rt, "rowAssistant"),
				Starting:            rapid.Bool().Draw(rt, "rowStarting"),
				PendingInteractions: rapid.IntRange(0, 1).Draw(rt, "rowPending"),
				UpdatedAt:           baseTime.Add(time.Duration(rapid.IntRange(-10, 10).Draw(rt, "rowDelta")) * time.Second),
			}
			if rapid.Bool().Draw(rt, "rowDeleted") {
				row.SetDeleted(true)
			}
			if rapid.Bool().Draw(rt, "hasArchiveChangedAt") {
				changed := baseTime.Add(time.Duration(rapid.IntRange(-10, 10).Draw(rt, "archDelta")) * time.Second)
				row.ArchiveChangedAt = &changed
			}
		}

		var deleted map[string]time.Time
		if rapid.Bool().Draw(rt, "hasDeletedLedger") {
			deleted = map[string]time.Time{
				sid: baseTime.Add(time.Duration(rapid.IntRange(-5, 5).Draw(rt, "delDelta")) * time.Second),
			}
		}

		errKind := rapid.SampledFrom([]string{
			"none", "not_found", "not_found_no_transcript", "conversation_deleted", "transient",
		}).Draw(rt, "errKind")
		var callErr error
		switch errKind {
		case "not_found":
			callErr = &rpc.Error{Code: proto.CodeNotFound, Message: "missing"}
		case "not_found_no_transcript":
			callErr = &rpc.Error{Code: proto.CodeNotFound, Message: "no transcript", Data: json.RawMessage(`{"reason":"no_transcript"}`)}
		case "conversation_deleted":
			callErr = &rpc.Error{Code: "conversation_deleted", Message: "deleted"}
		case "transient":
			callErr = errors.New("node unreachable")
		}

		// Draw identity, tombstone, archived, and readability dimensions independently so conflicting
		// identity + deletion marker combinations are always explored.
		isObject := rapid.Bool().Draw(rt, "payloadIsObject")
		sidKind := rapid.SampledFrom([]string{"match", "omit", "empty", "wrong", "non_string"}).Draw(rt, "sidKind")
		midKind := rapid.SampledFrom([]string{"match", "omit", "empty", "wrong", "non_string"}).Draw(rt, "midKind")
		payloadDeleted := rapid.Bool().Draw(rt, "payloadDeleted")
		payloadStatusDeleted := rapid.Bool().Draw(rt, "payloadStatusDeleted")
		payloadArchived := rapid.Bool().Draw(rt, "payloadArchived")
		payloadCanFork := rapid.Bool().Draw(rt, "payloadCanFork")
		readability := rapid.SampledFrom([]string{
			"readable", "no_path", "history_unavailable_true", "history_unavailable_omitted",
		}).Draw(rt, "readability")
		activityDelta := rapid.IntRange(-10, 10).Draw(rt, "activityDelta")
		hasActivity := rapid.Bool().Draw(rt, "hasActivity")
		activityAt := baseTime.Add(time.Duration(activityDelta) * time.Second)

		var raw json.RawMessage
		if callErr == nil {
			if !isObject {
				raw = json.RawMessage(`["not-an-object"]`)
			} else {
				m := map[string]any{
					"title": rapid.SampledFrom([]string{"", "Earlier chat"}).Draw(rt, "rawTitle"),
				}
				switch sidKind {
				case "match":
					m["session_id"] = sid
				case "empty":
					m["session_id"] = ""
				case "wrong":
					m["session_id"] = "other-session"
				case "non_string":
					m["session_id"] = 42
				}
				switch midKind {
				case "match":
					m["machine_id"] = mid
				case "empty":
					m["machine_id"] = ""
				case "wrong":
					m["machine_id"] = "other-box"
				case "non_string":
					m["machine_id"] = 99
				}
				if hasActivity {
					m["last_activity"] = activityAt.Format(time.RFC3339Nano)
				}
				switch readability {
				case "readable":
					m["transcript_path"] = "/work/log.jsonl"
					m["history_unavailable"] = false
				case "no_path":
					m["history_unavailable"] = false
				case "history_unavailable_true":
					m["transcript_path"] = "/work/log.jsonl"
					m["history_unavailable"] = true
				case "history_unavailable_omitted":
					m["transcript_path"] = "/work/log.jsonl"
				}
				if payloadArchived {
					m["archived"] = true
				}
				if payloadCanFork {
					m["can_fork"] = true
				}
				if payloadDeleted {
					m["deleted"] = true
				}
				if payloadStatusDeleted {
					m["status"] = "deleted"
				}
				raw, _ = json.Marshal(m)
			}
		}

		gotBody, gotErr := ResolveInfo(raw, callErr, row, listed, mid, sid, owner, deleted)

		// Independent oracle:
		// 1. Authoritative hub/RPC permanent deletion for (mid, sid) always wins.
		if row.IsDeleted() || errKind == "conversation_deleted" {
			if !errors.Is(gotErr, ErrSessionDeleted) || gotBody != nil {
				rt.Fatalf("hub/rpc permanent deletion must return (nil, ErrSessionDeleted), got (%s, %v)", gotBody, gotErr)
			}
			return
		}

		// 2. Conflicting response identity is rejected BEFORE inspecting payload deletion markers,
		// archive overlays, or unlisted synthesis.
		identityConflict := callErr == nil && isObject &&
			(sidKind == "empty" || sidKind == "wrong" || sidKind == "non_string" ||
				midKind == "wrong" || midKind == "non_string")
		if identityConflict {
			if !errors.Is(gotErr, ErrInfoIdentityMismatch) || gotBody != nil {
				rt.Fatalf("conflicting identity (sid=%s mid=%s del=%v statusDel=%v) must return (nil, ErrInfoIdentityMismatch), got (%s, %v)",
					sidKind, midKind, payloadDeleted, payloadStatusDeleted, gotBody, gotErr)
			}
			return
		}

		// 3. Non-conflicting payload permanent deletion markers return ErrSessionDeleted.
		if callErr == nil && isObject && (payloadDeleted || payloadStatusDeleted) {
			if !errors.Is(gotErr, ErrSessionDeleted) || gotBody != nil {
				rt.Fatalf("non-conflicting payload tombstone must return (nil, ErrSessionDeleted), got (%s, %v)", gotBody, gotErr)
			}
			return
		}

		// 4. Listed recoverable deletion hides the row (blocking archive fallback) without permanent deletion.
		if listed && proto.SessionHiddenByDeletion(row, deleted) {
			if !errors.Is(gotErr, ErrSessionHidden) || gotBody != nil {
				rt.Fatalf("listed soft-deleted row must return (nil, ErrSessionHidden), got (%s, %v)", gotBody, gotErr)
			}
			return
		}

		archived := listed && row.Archived && !row.Assistant
		// 5. Call error branches.
		if callErr != nil {
			if archived {
				if gotErr != nil {
					rt.Fatalf("visible archived snapshot must answer on callErr, got %v", gotErr)
				}
				var out proto.Session
				if err := json.Unmarshal(gotBody, &out); err != nil || !out.Archived || out.Manager != owner {
					rt.Fatalf("bad archived snapshot fallback: %s (%v)", gotBody, err)
				}
				return
			}
			_, inDeleted := deleted[sid]
			if !listed && inDeleted && (errKind == "not_found" || errKind == "not_found_no_transcript") {
				if !errors.Is(gotErr, ErrSessionHidden) || gotBody != nil {
					rt.Fatalf("unlisted soft-deleted not_found must return ErrSessionHidden, got (%s, %v)", gotBody, gotErr)
				}
				return
			}
			if gotErr != callErr || gotBody != nil {
				rt.Fatalf("unexpected error mapping: got (%s, %v), want (nil, %v)", gotBody, gotErr, callErr)
			}
			return
		}

		// 6. Listed non-archived passes through raw payload unchanged.
		if listed && !archived {
			if gotErr != nil || !bytes.Equal(gotBody, raw) {
				rt.Fatalf("listed active row mutated: got (%s, %v), want (%s, nil)", gotBody, gotErr, raw)
			}
			return
		}

		// 7. Non-object payload passes through unchanged.
		if !isObject {
			if gotErr != nil || !bytes.Equal(gotBody, raw) {
				rt.Fatalf("non-object raw mutated: got (%s, %v)", gotBody, gotErr)
			}
			return
		}

		// 8. Archived overlay.
		if archived {
			if gotErr != nil {
				rt.Fatalf("archived overlay failed: %v", gotErr)
			}
			var out map[string]any
			if err := json.Unmarshal(gotBody, &out); err != nil || out["archived"] != true {
				rt.Fatalf("archived overlay missing archived=true: %s", gotBody)
			}
			return
		}

		// 9. Unlisted recoverable deletion check uses last_activity strictly after deleted[sid] to recover.
		var parsedAt time.Time
		if hasActivity {
			parsedAt = activityAt
		}
		if proto.SessionHiddenByDeletion(proto.Session{SessionID: sid, Status: proto.StatusOffline, UpdatedAt: parsedAt}, deleted) {
			if !errors.Is(gotErr, ErrSessionHidden) || gotBody != nil {
				rt.Fatalf("unlisted history within deletion window must return ErrSessionHidden, got (%s, %v)", gotBody, gotErr)
			}
			return
		}

		// 10. Non-verified payloads must pass through unmodified without synthesizing a session row.
		if readability != "readable" || sidKind != "match" || payloadArchived {
			if gotErr != nil || !bytes.Equal(gotBody, raw) {
				rt.Fatalf("unverified payload (read=%s sid=%s arch=%v) synthesized row: got (%s, %v)",
					readability, sidKind, payloadArchived, gotBody, gotErr)
			}
			return
		}

		// 11. Verified unlisted history must enforce exact identity and strict read-only capabilities.
		if gotErr != nil {
			rt.Fatalf("verified readable history failed: %v", gotErr)
		}
		var out proto.Session
		if err := json.Unmarshal(gotBody, &out); err != nil {
			rt.Fatalf("invalid synthesized session JSON: %v", err)
		}
		if out.MachineID != mid || out.SessionID != sid || out.Manager != owner || out.Archived ||
			out.CanFork || out.Status != proto.StatusOffline || out.State != proto.StateOffline || out.Title == "" {
			rt.Fatalf("synthesized identity/status mismatch: %+v", out)
		}
		caps := out.Capabilities
		if caps == nil || !caps.Read || caps.Send || caps.Interrupt || caps.Approve || caps.Terminal || caps.Attach || caps.AnswerQuestions {
			rt.Fatalf("synthesized capabilities granted write/live access: %+v", caps)
		}
		for _, flag := range []*bool{caps.Modes, caps.Model, caps.Close, caps.Rename, caps.QueueEdit, caps.QueueSendNow, caps.Rewind, caps.RewindCode} {
			if flag == nil || *flag {
				rt.Fatalf("synthesized capability optional flag not explicitly false: %+v", caps)
			}
		}
	})
}

func TestResolveInfoSharedFixtureContract(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test path")
	}
	fixturePath := filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "spec", "fixtures", "session-info", "cases.json")
	data, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read shared fixture: %v", err)
	}
	var doc struct {
		Version int `json:"version"`
		Detail  []struct {
			Name     string          `json:"name"`
			Expected string          `json:"expected"`
			Body     json.RawMessage `json:"body"`
		} `json:"detail"`
		Errors []struct {
			Name     string `json:"name"`
			Status   int    `json:"status"`
			Body     string `json:"body"`
			Expected string `json:"expected"`
		} `json:"errors"`
		Server []struct {
			Name               string               `json:"name"`
			MachineID          string               `json:"machine_id"`
			SessionID          string               `json:"session_id"`
			Owner              string               `json:"owner"`
			Listed             bool                 `json:"listed"`
			Row                proto.Session        `json:"row"`
			DeletedLedger      map[string]time.Time `json:"deleted_ledger"`
			CallError          *rpc.Error           `json:"call_error"`
			RawBody            json.RawMessage      `json:"raw_body"`
			ExpectedOutcome    string               `json:"expected_outcome"`
			ExpectedHTTPStatus int                  `json:"expected_http_status"`
			ExpectedCode       string               `json:"expected_code"`
		} `json:"server"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || doc.Version != 1 {
		t.Fatalf("invalid shared fixture: %v", err)
	}
	if len(doc.Detail) == 0 || len(doc.Errors) == 0 || len(doc.Server) == 0 {
		t.Fatalf("shared fixture must define detail, errors, and server cases")
	}

	// Replay every server case through ResolveInfo and InfoHTTPError, asserting exact HTTP status,
	// wire error code, i18n message key validity, and payload semantics.
	for _, tc := range doc.Server {
		t.Run(tc.Name, func(t *testing.T) {
			var callErr error
			if tc.CallError != nil {
				callErr = tc.CallError
			}
			gotBody, gotErr := ResolveInfo(tc.RawBody, callErr, tc.Row, tc.Listed, tc.MachineID, tc.SessionID, tc.Owner, tc.DeletedLedger)
			switch tc.ExpectedOutcome {
			case "synthesized_unlisted":
				if gotErr != nil {
					t.Fatalf("ResolveInfo error: %v", gotErr)
				}
				if !bytes.Contains(gotBody, []byte(`"send":false`)) {
					t.Fatalf("synthesized_unlisted raw JSON missing explicit \"send\":false: %s", gotBody)
				}
				if !bytes.Contains(gotBody, []byte(`"can_fork":false`)) {
					t.Fatalf("synthesized_unlisted raw JSON missing explicit \"can_fork\":false: %s", gotBody)
				}
				var raw struct {
					Capabilities map[string]any `json:"capabilities"`
				}
				if err := json.Unmarshal(gotBody, &raw); err != nil {
					t.Fatalf("unmarshal raw capabilities: %v", err)
				}
				if sendVal, present := raw.Capabilities["send"]; !present || sendVal != false {
					t.Fatalf("synthesized_unlisted capabilities.send = (%v, %v), want (false, true): %s", sendVal, present, gotBody)
				}
				if readVal, present := raw.Capabilities["read"]; !present || readVal != true {
					t.Fatalf("synthesized_unlisted capabilities.read = (%v, %v), want (true, true): %s", readVal, present, gotBody)
				}
				var out proto.Session
				if err := json.Unmarshal(gotBody, &out); err != nil {
					t.Fatalf("unmarshal synthesized session: %v", err)
				}
				if out.MachineID != tc.MachineID || out.SessionID != tc.SessionID || out.Manager != tc.Owner ||
					out.Archived || out.CanFork || out.Status != proto.StatusOffline || out.State != proto.StateOffline ||
					out.Capabilities == nil || !out.Capabilities.Read || out.Capabilities.Send || out.Capabilities.Terminal {
					t.Fatalf("unexpected synthesized session: %s", gotBody)
				}
				if tc.ExpectedHTTPStatus != http.StatusOK {
					t.Fatalf("expected HTTP 200 in fixture, got %d", tc.ExpectedHTTPStatus)
				}
			case "passthrough":
				if gotErr != nil || !bytes.Equal(gotBody, tc.RawBody) {
					t.Fatalf("expected passthrough (%s), got (%s, %v)", tc.RawBody, gotBody, gotErr)
				}
			case "archived_overlay", "archived_snapshot":
				if gotErr != nil {
					t.Fatalf("archived outcome failed: %v", gotErr)
				}
				var out map[string]any
				if err := json.Unmarshal(gotBody, &out); err != nil || out["archived"] != true ||
					out["machine_id"] != tc.MachineID || out["session_id"] != tc.SessionID {
					t.Fatalf("bad archived reply: %s (%v)", gotBody, err)
				}
			case "deleted", "hidden", "identity_mismatch":
				if gotBody != nil {
					t.Fatalf("error outcome returned body: %s", gotBody)
				}
				status, code, msgKey, ok := InfoHTTPError(gotErr)
				if !ok {
					t.Fatalf("InfoHTTPError(%v) = not ok", gotErr)
				}
				if status != tc.ExpectedHTTPStatus || code != tc.ExpectedCode {
					t.Fatalf("InfoHTTPError(%v) = (%d, %q), want (%d, %q)", gotErr, status, code, tc.ExpectedHTTPStatus, tc.ExpectedCode)
				}
				if msg := i18n.T(i18n.En, msgKey); msg == "" || msg == msgKey {
					t.Fatalf("invalid i18n key %q -> %q", msgKey, msg)
				}
			case "rpc_error":
				if gotBody != nil {
					t.Fatalf("rpc_error returned body: %s", gotBody)
				}
				if _, _, _, mapped := InfoHTTPError(gotErr); mapped {
					t.Fatalf("rpc_error unexpectedly mapped by InfoHTTPError: %v", gotErr)
				}
				var remote *rpc.Error
				if !errors.As(gotErr, &remote) || remote.Code != tc.ExpectedCode {
					t.Fatalf("got err %v, want rpc.Error code %q", gotErr, tc.ExpectedCode)
				}
			default:
				t.Fatalf("unknown expected_outcome %q", tc.ExpectedOutcome)
			}
		})
	}

	// Verify every server-emitted error code and reason is also covered by the shared error fixture.
	seen := map[string]bool{}
	for _, tc := range doc.Errors {
		var body map[string]any
		if json.Unmarshal([]byte(tc.Body), &body) == nil {
			if code, _ := body["code"].(string); code != "" {
				seen[code] = true
			}
			if reason, _ := body["reason"].(string); reason != "" {
				seen["reason:"+reason] = true
			}
		}
	}
	for _, want := range []string{"conversation_deleted", "session_hidden", "invalid_session_info", "not_found", "reason:no_transcript", "reason:unknown_session"} {
		if !seen[want] {
			t.Errorf("shared fixture errors missing %q", want)
		}
	}
}
