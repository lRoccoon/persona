package turnresume

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"testing"

	"pgregory.net/rapid"
)

func TestDecodeValidatesFence(t *testing.T) {
	raw := json.RawMessage(`{"owner_client_msg_id":"o1","answer_again_after":"r12#0","checkpoint_seq":12,"claim_token":"tok"}`)
	r, err := Decode(raw, "sess", "")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Valid() || r.OwnerID() != "o1" || r.After() != "r12#0" || r.Checkpoint() != 12 || r.ClaimToken() != "tok" {
		t.Fatalf("decoded fence %+v", r)
	}
	if _, err := Decode(raw, "", ""); err == nil {
		t.Fatal("empty session must be rejected")
	}
	if _, err := Decode(raw, "sess", "new"); err == nil {
		t.Fatal("new session must be rejected")
	}
	bad := json.RawMessage(`{"owner_client_msg_id":"","answer_again_after":"a","checkpoint_seq":1,"claim_token":"t"}`)
	if _, err := Decode(bad, "sess", ""); err == nil {
		t.Fatal("missing owner must be rejected")
	}
}

func TestContextRoundTrip(t *testing.T) {
	ctx := With(context.Background(), &Request{ownerID: "o"})
	if From(ctx).OwnerID() != "o" {
		t.Fatal("request not carried by context")
	}
	if From(context.Background()) != nil {
		t.Fatal("missing request must be nil")
	}
}

func TestClaudeToolArgsDisableEveryTool(t *testing.T) {
	want := []string{"--mcp-config", `{"mcpServers":{}}`, "--strict-mcp-config", "--tools", "", "--disallowedTools", "*"}
	if got := ClaudeToolArgs(); len(got) != len(want) {
		t.Fatalf("args=%v want %v", got, want)
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("args[%d]=%q want %q", i, got[i], want[i])
			}
		}
	}
}

func TestDecodeNegativeMatrixAndMetadata(t *testing.T) {
	hashBytes := []byte{10, 20, 30, 40, 50}
	fullRaw := json.RawMessage(`{
		"owner_client_msg_id": "owner-9",
		"answer_again_after": "r42#0",
		"checkpoint_seq": 9223372036854775807,
		"owner_text_hash": "` + base64.StdEncoding.EncodeToString(hashBytes) + `",
		"claim_token": "tok-9",
		"model": "claude-sonnet",
		"effort": "high",
		"config_dir": "/tmp/cfg",
		"model_fingerprint": "fp-1",
		"extra_ignored": true
	}`)
	req, err := Decode(fullRaw, "sess-9", "")
	if err != nil {
		t.Fatalf("Decode(fullRaw) error = %v, want nil", err)
	}
	if !req.Valid() || req.OwnerID() != "owner-9" || req.After() != "r42#0" ||
		req.Checkpoint() != math.MaxInt64 || req.ClaimToken() != "tok-9" {
		t.Fatalf("unexpected decoded request: %+v", req)
	}
	if req.model != "claude-sonnet" || req.effort != "high" || req.configDir != "/tmp/cfg" || req.fingerprint != "fp-1" {
		t.Fatalf("optional metadata not decoded: %+v", req)
	}
	gotHash := req.OwnerHash()
	if !bytes.Equal(gotHash, hashBytes) {
		t.Fatalf("OwnerHash() = %v, want %v", gotHash, hashBytes)
	}
	gotHash[0] ^= 0xff
	if !bytes.Equal(req.OwnerHash(), hashBytes) {
		t.Fatal("mutating OwnerHash() slice mutated Request")
	}

	invalidCases := []struct {
		name         string
		raw          json.RawMessage
		sessionID    string
		newSessionID string
	}{
		{"nil raw", nil, "s", ""},
		{"empty raw", json.RawMessage(``), "s", ""},
		{"malformed json", json.RawMessage(`{"owner_client_msg_id":`), "s", ""},
		{"json null", json.RawMessage(`null`), "s", ""},
		{"wrong checkpoint type", json.RawMessage(`{"owner_client_msg_id":"o","answer_again_after":"a","checkpoint_seq":"1","claim_token":"t"}`), "s", ""},
		{"invalid base64 hash", json.RawMessage(`{"owner_client_msg_id":"o","answer_again_after":"a","checkpoint_seq":1,"claim_token":"t","owner_text_hash":"%%%"}`), "s", ""},
		{"missing after", json.RawMessage(`{"owner_client_msg_id":"o","checkpoint_seq":1,"claim_token":"t"}`), "s", ""},
		{"missing claim_token", json.RawMessage(`{"owner_client_msg_id":"o","answer_again_after":"a","checkpoint_seq":1}`), "s", ""},
		{"zero checkpoint", json.RawMessage(`{"owner_client_msg_id":"o","answer_again_after":"a","checkpoint_seq":0,"claim_token":"t"}`), "s", ""},
		{"negative checkpoint", json.RawMessage(`{"owner_client_msg_id":"o","answer_again_after":"a","checkpoint_seq":-1,"claim_token":"t"}`), "s", ""},
		{"min int64 checkpoint", json.RawMessage(`{"owner_client_msg_id":"o","answer_again_after":"a","checkpoint_seq":-9223372036854775808,"claim_token":"t"}`), "s", ""},
		{"empty session id", fullRaw, "", ""},
		{"non-empty new session id", fullRaw, "s", "new"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Decode(tc.raw, tc.sessionID, tc.newSessionID)
			if err == nil || r != nil {
				t.Fatalf("Decode = (%+v, %v), want (nil, error)", r, err)
			}
		})
	}
}

func TestRequestValidAndContextShadowing(t *testing.T) {
	var nilReq *Request
	if nilReq.Valid() {
		t.Fatal("nil Request must not be valid")
	}
	for _, tc := range []struct {
		name string
		req  *Request
		want bool
	}{
		{"empty", &Request{}, false},
		{"missing owner", &Request{after: "a", checkpoint: 1, claimToken: "t"}, false},
		{"missing after", &Request{ownerID: "o", checkpoint: 1, claimToken: "t"}, false},
		{"missing claim", &Request{ownerID: "o", after: "a", checkpoint: 1}, false},
		{"zero checkpoint", &Request{ownerID: "o", after: "a", checkpoint: 0, claimToken: "t"}, false},
		{"negative checkpoint", &Request{ownerID: "o", after: "a", checkpoint: -2, claimToken: "t"}, false},
		{"checkpoint one", &Request{ownerID: "o", after: "a", checkpoint: 1, claimToken: "t"}, true},
		{"max int64 checkpoint", &Request{ownerID: "o", after: "a", checkpoint: math.MaxInt64, claimToken: "t"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.req.Valid(); got != tc.want {
				t.Fatalf("Valid() = %v, want %v", got, tc.want)
			}
		})
	}

	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	r1 := &Request{ownerID: "o1", after: "a1", checkpoint: 1, claimToken: "t1"}
	r2 := &Request{ownerID: "o2", after: "a2", checkpoint: 2, claimToken: "t2"}

	ctx1 := With(parent, r1)
	ctx2 := With(ctx1, r2)
	ctxNil := With(ctx2, nil)
	if From(ctx1) != r1 || From(ctx2) != r2 || From(ctxNil) != nil {
		t.Fatalf("context shadowing broken: ctx1=%v ctx2=%v ctxNil=%v", From(ctx1), From(ctx2), From(ctxNil))
	}
	cancel()
	select {
	case <-ctxNil.Done():
	default:
		t.Fatal("parent cancellation did not propagate through With")
	}
}

func TestRapidRequestDecodeAndCloneInvariants(t *testing.T) {
	nonEmpty := rapid.StringMatching(`[a-zA-Z0-9._:#/-]{1,20}`)

	rapid.Check(t, func(rt *rapid.T) {
		sessID := nonEmpty.Draw(rt, "sessID")
		ownerID := nonEmpty.Draw(rt, "ownerID")
		after := nonEmpty.Draw(rt, "after")
		token := nonEmpty.Draw(rt, "token")
		checkpoint := rapid.Int64Range(1, math.MaxInt64).Draw(rt, "checkpoint")
		hash := rapid.SliceOfN(rapid.Byte(), 0, 32).Draw(rt, "hash")
		badNewSess := nonEmpty.Draw(rt, "badNewSess")

		payload := map[string]any{
			"owner_client_msg_id": ownerID,
			"answer_again_after":  after,
			"checkpoint_seq":      checkpoint,
			"claim_token":         token,
			"owner_text_hash":     hash,
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			rt.Fatal(err)
		}
		req, err := Decode(raw, sessID, "")
		if err != nil {
			rt.Fatalf("valid payload rejected: %v", err)
		}
		if !req.Valid() || req.OwnerID() != ownerID || req.After() != after ||
			req.Checkpoint() != checkpoint || req.ClaimToken() != token {
			rt.Fatalf("decoded fields mismatch: %+v", req)
		}
		gotHash := req.OwnerHash()
		if !bytes.Equal(gotHash, hash) {
			rt.Fatalf("hash mismatch: got %v, want %v", gotHash, hash)
		}
		if len(gotHash) > 0 {
			gotHash[0] ^= 0xff
			if !bytes.Equal(req.OwnerHash(), hash) {
				rt.Fatal("OwnerHash mutation leaked into decoded Request")
			}
		}

		// Perturbing any required fence condition must reject.
		if r, err := Decode(raw, "", ""); err == nil || r != nil {
			rt.Fatal("empty sessionID accepted")
		}
		if r, err := Decode(raw, sessID, badNewSess); err == nil || r != nil {
			rt.Fatal("non-empty newSessionID accepted")
		}
		nonPosCheckpoint := rapid.Int64Range(math.MinInt64, 0).Draw(rt, "nonPosCheckpoint")
		for _, mutated := range []map[string]any{
			{"owner_client_msg_id": "", "answer_again_after": after, "checkpoint_seq": checkpoint, "claim_token": token},
			{"owner_client_msg_id": ownerID, "answer_again_after": "", "checkpoint_seq": checkpoint, "claim_token": token},
			{"owner_client_msg_id": ownerID, "answer_again_after": after, "checkpoint_seq": checkpoint, "claim_token": ""},
			{"owner_client_msg_id": ownerID, "answer_again_after": after, "checkpoint_seq": nonPosCheckpoint, "claim_token": token},
		} {
			badRaw, _ := json.Marshal(mutated)
			if r, err := Decode(badRaw, sessID, ""); err == nil || r != nil {
				rt.Fatalf("mutated request %s accepted", badRaw)
			}
		}
	})
}
