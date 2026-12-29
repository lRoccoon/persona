package turnresume

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestDecodeAnswerAgainValidationMatrix(t *testing.T) {
	const guardErrSubstr = "assistant.answer_again needs a guarded send"

	validCases := []struct {
		name      string
		raw       json.RawMessage
		sessionID string
		wantAfter string
	}{
		{
			name:      "minimal valid payload",
			raw:       json.RawMessage(`{"answer_again_after":"r12#0","once_id":"once-1"}`),
			sessionID: "sess-1",
			wantAfter: "r12#0",
		},
		{
			name:      "valid payload with extra rpc fields",
			raw:       json.RawMessage(`{"session_id":"sess-2","text":"continue","is_main":false,"answer_again_after":"tail-99","once_id":"once-2","client_msg_id":""}`),
			sessionID: "sess-2",
			wantAfter: "tail-99",
		},
		{
			name:      "opaque special characters in after and once_id",
			raw:       json.RawMessage(`{"answer_again_after":"msg/1:2#3?x=y","once_id":"once:a/b/c"}`),
			sessionID: "sess-3",
			wantAfter: "msg/1:2#3?x=y",
		},
	}
	for _, tc := range validCases {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			got, err := DecodeAnswerAgain(tc.raw, tc.sessionID, "")
			if err != nil {
				t.Fatalf("DecodeAnswerAgain(%s) error = %v, want nil", tc.raw, err)
			}
			if got != tc.wantAfter {
				t.Fatalf("DecodeAnswerAgain = %q, want %q", got, tc.wantAfter)
			}
		})
	}

	invalidCases := []struct {
		name         string
		raw          json.RawMessage
		sessionID    string
		newSessionID string
		wantGuardErr bool
	}{
		{
			name:         "nil raw json",
			raw:          nil,
			sessionID:    "sess-1",
			wantGuardErr: false,
		},
		{
			name:         "empty raw json",
			raw:          json.RawMessage(``),
			sessionID:    "sess-1",
			wantGuardErr: false,
		},
		{
			name:         "malformed json",
			raw:          json.RawMessage(`{"answer_again_after":`),
			sessionID:    "sess-1",
			wantGuardErr: false,
		},
		{
			name:         "json array instead of object",
			raw:          json.RawMessage(`["a","b"]`),
			sessionID:    "sess-1",
			wantGuardErr: false,
		},
		{
			name:         "wrong type for answer_again_after",
			raw:          json.RawMessage(`{"answer_again_after":123,"once_id":"once-1"}`),
			sessionID:    "sess-1",
			wantGuardErr: false,
		},
		{
			name:         "wrong type for once_id",
			raw:          json.RawMessage(`{"answer_again_after":"a1","once_id":true}`),
			sessionID:    "sess-1",
			wantGuardErr: false,
		},
		{
			name:         "wrong type for client_msg_id",
			raw:          json.RawMessage(`{"answer_again_after":"a1","once_id":"once-1","client_msg_id":{}}`),
			sessionID:    "sess-1",
			wantGuardErr: false,
		},
		{
			name:         "json null object",
			raw:          json.RawMessage(`null`),
			sessionID:    "sess-1",
			wantGuardErr: true,
		},
		{
			name:         "empty session id",
			raw:          json.RawMessage(`{"answer_again_after":"a1","once_id":"once-1"}`),
			sessionID:    "",
			wantGuardErr: true,
		},
		{
			name:         "non-empty new session id",
			raw:          json.RawMessage(`{"answer_again_after":"a1","once_id":"once-1"}`),
			sessionID:    "sess-1",
			newSessionID: "new-sess",
			wantGuardErr: true,
		},
		{
			name:         "missing answer_again_after",
			raw:          json.RawMessage(`{"once_id":"once-1"}`),
			sessionID:    "sess-1",
			wantGuardErr: true,
		},
		{
			name:         "empty answer_again_after",
			raw:          json.RawMessage(`{"answer_again_after":"","once_id":"once-1"}`),
			sessionID:    "sess-1",
			wantGuardErr: true,
		},
		{
			name:         "missing once_id",
			raw:          json.RawMessage(`{"answer_again_after":"a1"}`),
			sessionID:    "sess-1",
			wantGuardErr: true,
		},
		{
			name:         "empty once_id",
			raw:          json.RawMessage(`{"answer_again_after":"a1","once_id":""}`),
			sessionID:    "sess-1",
			wantGuardErr: true,
		},
		{
			name:         "non-empty client_msg_id rejected",
			raw:          json.RawMessage(`{"answer_again_after":"a1","once_id":"once-1","client_msg_id":"cm-1"}`),
			sessionID:    "sess-1",
			wantGuardErr: true,
		},
	}
	for _, tc := range invalidCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			got, err := DecodeAnswerAgain(tc.raw, tc.sessionID, tc.newSessionID)
			if err == nil {
				t.Fatalf("DecodeAnswerAgain succeeded with %q, want error", got)
			}
			if got != "" {
				t.Fatalf("DecodeAnswerAgain returned non-empty after %q on error %v", got, err)
			}
			hasGuard := strings.Contains(err.Error(), guardErrSubstr)
			if hasGuard != tc.wantGuardErr {
				t.Fatalf("error = %q, wantGuardErr = %v", err.Error(), tc.wantGuardErr)
			}
		})
	}
}

func TestAnswerAgainContextIsolationAndShadowing(t *testing.T) {
	type foreignKey struct{}

	if got := AnswerAgainFrom(nil); got != "" {
		t.Fatalf("AnswerAgainFrom(nil) = %q, want empty", got)
	}
	if got := AnswerAgainFrom(context.Background()); got != "" {
		t.Fatalf("AnswerAgainFrom(Background) = %q, want empty", got)
	}

	nilDerived := WithAnswerAgain(nil, "tail-0")
	if nilDerived == nil {
		t.Fatal("WithAnswerAgain(nil, ...) returned nil context")
	}
	if got := AnswerAgainFrom(nilDerived); got != "tail-0" {
		t.Fatalf("AnswerAgainFrom(nilDerived) = %q, want tail-0", got)
	}

	parent, cancel := context.WithCancel(context.WithValue(context.Background(), foreignKey{}, "foreign-val"))
	defer cancel()

	req := &Request{ownerID: "o1", after: "r1", checkpoint: 2, claimToken: "tok1"}
	withReq := With(parent, req)
	withAfter := WithAnswerAgain(withReq, "tail-1")
	shadowed := WithAnswerAgain(withAfter, "tail-2")
	cleared := WithAnswerAgain(shadowed, "")

	if AnswerAgainFrom(withReq) != "" {
		t.Fatalf("With() leaked into AnswerAgainFrom: %q", AnswerAgainFrom(withReq))
	}
	if AnswerAgainFrom(withAfter) != "tail-1" {
		t.Fatalf("withAfter = %q, want tail-1", AnswerAgainFrom(withAfter))
	}
	if AnswerAgainFrom(shadowed) != "tail-2" {
		t.Fatalf("shadowed = %q, want tail-2", AnswerAgainFrom(shadowed))
	}
	if AnswerAgainFrom(cleared) != "" {
		t.Fatalf("cleared = %q, want empty", AnswerAgainFrom(cleared))
	}
	// Parent contexts stay immutable after child shadowing.
	if AnswerAgainFrom(withAfter) != "tail-1" || AnswerAgainFrom(shadowed) != "tail-2" {
		t.Fatal("child WithAnswerAgain mutated parent context")
	}
	// Resume request and foreign values survive untouched through WithAnswerAgain.
	if From(cleared) != req {
		t.Fatalf("From(cleared) = %v, want %v", From(cleared), req)
	}
	if got := cleared.Value(foreignKey{}); got != "foreign-val" {
		t.Fatalf("foreign context value = %v, want foreign-val", got)
	}

	cancel()
	select {
	case <-cleared.Done():
	default:
		t.Fatal("parent cancellation did not propagate through WithAnswerAgain")
	}
}

func TestRapidAnswerAgainKeyProperties(t *testing.T) {
	nonEmptyASCII := rapid.StringMatching(`[a-zA-Z0-9._:#/-]{1,24}`)

	rapid.Check(t, func(rt *rapid.T) {
		sessionID := nonEmptyASCII.Draw(rt, "sessionID")
		after := nonEmptyASCII.Draw(rt, "after")
		onceID := nonEmptyASCII.Draw(rt, "onceID")
		extraKey := rapid.StringMatching(`extra_[a-z]{1,8}`).Draw(rt, "extraKey")
		extraVal := rapid.String().Draw(rt, "extraVal")
		badNewSession := nonEmptyASCII.Draw(rt, "badNewSession")
		badClientMsgID := nonEmptyASCII.Draw(rt, "badClientMsgID")

		// Constructive valid payload decodes to exact after regardless of extra fields.
		payload := map[string]any{
			"answer_again_after": after,
			"once_id":            onceID,
			extraKey:             extraVal,
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			rt.Fatal(err)
		}
		got, err := DecodeAnswerAgain(raw, sessionID, "")
		if err != nil {
			rt.Fatalf("valid payload rejected: %v", err)
		}
		if got != after {
			rt.Fatalf("decoded after = %q, want %q", got, after)
		}

		// Perturbing any single guard invariant must reject and return empty after.
		if v, err := DecodeAnswerAgain(raw, "", ""); err == nil || v != "" {
			rt.Fatalf("empty sessionID accepted: (%q, %v)", v, err)
		}
		if v, err := DecodeAnswerAgain(raw, sessionID, badNewSession); err == nil || v != "" {
			rt.Fatalf("non-empty newSessionID accepted: (%q, %v)", v, err)
		}

		for _, mutation := range []map[string]any{
			{"answer_again_after": "", "once_id": onceID},
			{"answer_again_after": after, "once_id": ""},
			{"answer_again_after": after, "once_id": onceID, "client_msg_id": badClientMsgID},
		} {
			badRaw, err := json.Marshal(mutation)
			if err != nil {
				rt.Fatal(err)
			}
			if v, err := DecodeAnswerAgain(badRaw, sessionID, ""); err == nil || v != "" {
				rt.Fatalf("mutated payload %s accepted: (%q, %v)", badRaw, v, err)
			}
		}

		// Context key isolation and shadowing algebra.
		after2 := nonEmptyASCII.Draw(rt, "after2")
		req := &Request{ownerID: sessionID, after: after, checkpoint: 1, claimToken: onceID}
		base := WithAnswerAgain(context.Background(), after)
		withReq := With(base, req)
		child := WithAnswerAgain(withReq, after2)
		if AnswerAgainFrom(base) != after || AnswerAgainFrom(withReq) != after {
			rt.Fatal("With() disturbed AnswerAgainFrom")
		}
		if AnswerAgainFrom(child) != after2 {
			rt.Fatalf("shadowed AnswerAgainFrom = %q, want %q", AnswerAgainFrom(child), after2)
		}
		if From(child) != req {
			rt.Fatal("WithAnswerAgain disturbed From()")
		}
	})
}
