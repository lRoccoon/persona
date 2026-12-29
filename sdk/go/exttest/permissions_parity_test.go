package exttest_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const bareManifest = `{
	"manifest_version": 1,
	"id": "parity-test",
	"name": "Parity Test",
	"version": "1.0.0",
	"engines": {"extension_protocol": 1},
	"runtime": {"command": "bin/parity-test"},
	"contributes": {}
}`

func startParityHost(t testing.TB, manifest []byte, adjust func(*wire.InitializeParams)) (*exttest.Host, *ext.Hub) {
	t.Helper()
	hubCh := make(chan *ext.Hub, 1)
	var m struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	prog := ext.Program{
		ID:       m.ID,
		Version:  m.Version,
		Manifest: manifest,
		Init: func(_ context.Context, _ *ext.Init, hub *ext.Hub) (map[string]any, error) {
			hubCh <- hub
			return nil, nil
		},
	}
	host := exttest.StartWith(t, manifest, exttest.Serve(t, prog), adjust)
	return host, <-hubCh
}

func assertPermissionDenied(t *testing.T, err error, wantScope string) {
	t.Helper()
	var wireErr *ext.Error
	if !errors.As(err, &wireErr) {
		t.Fatalf("got error %v (%T), want *ext.Error permission_denied", err, err)
	}
	if wireErr.Code != wire.ErrorCodePermissionDenied {
		t.Fatalf("got code %q (msg=%q), want %q", wireErr.Code, wireErr.Message, wire.ErrorCodePermissionDenied)
	}
	if wantScope != "" {
		var data struct {
			Scope string `json:"scope"`
		}
		if json.Unmarshal(wireErr.Data, &data) != nil || data.Scope != wantScope {
			t.Fatalf("got error data %s, want scope %q", string(wireErr.Data), wantScope)
		}
	}
}

func TestHubScopePermissionParity(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	occurrence := wire.AppointmentOccurrence{
		ExternalRef:   wire.AppointmentRef("appt-alpha"),
		Binding:       wire.AppointmentBinding("binding-alpha"),
		ExpectedDueAt: now,
	}
	sampleLedgerEntry := wire.AssistantLedgerEntry{
		ID:         "entry-alpha",
		Type:       "rule",
		Text:       "Keep replies brief.",
		Quote:      "Keep replies brief.",
		Source:     wire.AssistantEntrySource{Machine: "fixture-computer", Session: "session-alpha"},
		RelayedVia: []string{},
		Scope:      wire.AssistantEntryScope{Executor: "assistant", Machine: []string{}, Project: []string{}},
		At:         now,
		ExpiresAt:  json.RawMessage("null"),
		Trust:      "user_verbatim",
		Status:     "active",
	}

	type hubScopeCase struct {
		method        string
		wantScope     string
		legacyAllowed bool
		wrongGrant    wire.Permissions
		validGrants   []wire.Permissions
		params        any
		answer        any
	}

	cases := []hubScopeCase{
		// browser.* (named-only)
		{
			method:     "browser.machines",
			wantScope:  "browser.run",
			wrongGrant: wire.Permissions{Hub: []string{"machines.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"browser.run"}},
			},
			params: wire.BrowserMachinesParams{},
			answer: wire.BrowserMachinesResult{Machines: []wire.BrowserMachine{}},
		},
		{
			method:     "browser.run",
			wantScope:  "browser.run",
			wrongGrant: wire.Permissions{Hub: []string{"machines.exec"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"browser.run"}},
			},
			params: wire.BrowserRunParams{MachineID: "fixture-computer", Slot: "slot-one", Script: "return 1"},
			answer: wire.BrowserRunResult{Backend: "ego", Output: "1"},
		},

		// appointments.* (named-only)
		{
			method:     "appointments.availability",
			wantScope:  "appointments.read",
			wrongGrant: wire.Permissions{Hub: []string{"appointments.manage"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"appointments.read"}},
			},
			params: wire.AppointmentQuery{ExternalRef: "appt-alpha"},
			answer: wire.AppointmentAvailability{
				Timezone:  "UTC",
				Conflicts: []time.Time{},
				Booking:   wire.AppointmentBooking{State: wire.AppointmentStateAbsent},
			},
		},
		{
			method:     "appointments.book",
			wantScope:  "appointments.manage",
			wrongGrant: wire.Permissions{Hub: []string{"appointments.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"appointments.manage"}},
			},
			params: wire.AppointmentBookParams{ExternalRef: "appt-alpha", DueAt: now},
			answer: wire.AppointmentBooking{State: wire.AppointmentStateBooked},
		},
		{
			method:     "appointments.cancel",
			wantScope:  "appointments.manage",
			wrongGrant: wire.Permissions{Hub: []string{"appointments.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"appointments.manage"}},
			},
			params: occurrence,
			answer: wire.AppointmentBooking{State: wire.AppointmentStateCancelled},
		},
		{
			method:     "appointments.finish",
			wantScope:  "appointments.manage",
			wrongGrant: wire.Permissions{Hub: []string{"appointments.call"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"appointments.manage"}},
			},
			params: occurrence,
			answer: wire.AppointmentBooking{State: wire.AppointmentStateDone},
		},
		{
			method:     "appointments.ring",
			wantScope:  "appointments.call",
			wrongGrant: wire.Permissions{Hub: []string{"appointments.manage"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"appointments.call"}},
			},
			params: wire.AppointmentRingParams{Occurrence: occurrence, Mode: wire.AppointmentRingModeManual},
			answer: wire.AppointmentRingResult{Outcome: wire.AppointmentRingOutcomeAccepted},
		},
		{
			method:     "appointments.status",
			wantScope:  "appointments.call",
			wrongGrant: wire.Permissions{Hub: []string{"appointments.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"appointments.call"}},
			},
			params: wire.AppointmentStatusParams{Occurrence: occurrence, Receipt: "receipt-alpha"},
			answer: wire.AppointmentCallStatus{Found: false},
		},

		// machines.* (pair_link/exec named-only; status allows machines.read, machines.pair, or legacy hub_api)
		{
			method:     "machines.pair_link",
			wantScope:  "machines.pair",
			wrongGrant: wire.Permissions{Hub: []string{"machines.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"machines.pair"}},
			},
			params: wire.MachinesPairLinkParams{Name: "Fixture Computer"},
			answer: wire.MachinesPairLinkResult{MachineID: "fixture-computer", Name: "Fixture Computer", Link: "persona://link?token=abc", ExpiresAt: now.Add(time.Hour)},
		},
		{
			method:        "machines.status",
			wantScope:     "machines.read",
			legacyAllowed: true,
			wrongGrant:    wire.Permissions{Hub: []string{"kb.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"machines.read"}},
				{Hub: []string{"machines.pair"}},
			},
			params: wire.MachinesStatusParams{MachineID: "fixture-computer"},
			answer: wire.MachinesStatusResult{MachineID: "fixture-computer", Exists: true, Online: true, NodeOnline: true},
		},
		{
			method:     "machines.exec",
			wantScope:  "machines.exec",
			wrongGrant: wire.Permissions{Hub: []string{"machines.read", "machines.pair"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"machines.exec"}},
			},
			params: wire.MachinesExecParams{MachineID: "fixture-computer", Argv: []string{"echo", "ok"}},
			answer: wire.MachinesExecResult{MachineID: "fixture-computer", ExitCode: 0, Output: "ok\n", DurationMs: 5},
		},

		// device.relay.* (parameterized named-only scope device.relay:<channel>)
		{
			method:     "device.relay.devices",
			wantScope:  "device.relay:phone_control",
			wrongGrant: wire.Permissions{Hub: []string{"device.relay:other_channel"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"device.relay:phone_control"}},
			},
			params: wire.DeviceRelayDevicesParams{Channel: "phone_control"},
			answer: wire.DeviceRelayDevicesResult{Devices: []wire.DeviceRelayDevice{}},
		},
		{
			method:     "device.relay.call",
			wantScope:  "device.relay:phone_control",
			wrongGrant: wire.Permissions{Hub: []string{"device.relay:other_channel"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"device.relay:phone_control"}},
			},
			params: wire.DeviceRelayCallParams{DeviceID: "fixture-device", Channel: "phone_control", Payload: wire.DeviceRelayPayload(`{"op":"ping"}`)},
			answer: wire.DeviceRelayCallResult{CallID: "call-alpha", DeviceID: "fixture-device", Channel: "phone_control", Ok: true},
		},
		{
			method:     "device.relay.cancel",
			wantScope:  "device.relay:phone_control",
			wrongGrant: wire.Permissions{Hub: []string{"device.relay:other_channel"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"device.relay:phone_control"}},
			},
			params: wire.DeviceRelayCancelParams{DeviceID: "fixture-device", Channel: "phone_control", CallID: "call-alpha"},
			answer: wire.DeviceRelayCancelResult{Cancelled: true},
		},

		// model.complete (named-only)
		{
			method:     "model.complete",
			wantScope:  "models",
			wrongGrant: wire.Permissions{Hub: []string{"models.catalog.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"models"}},
			},
			params: wire.ModelCompleteParams{Messages: []wire.ModelMessage{{Role: "user", Content: "hi"}}},
			answer: wire.ModelCompleteResult{Text: "hello", Model: "fixture-model", StopReason: "end_turn"},
		},

		// assistant.* (read/memory/entries.read/event legacy-allowed; entries.write/withdraw named-only)
		{
			method:        "assistant.conversations",
			wantScope:     "assistant.read",
			legacyAllowed: true,
			wrongGrant:    wire.Permissions{Hub: []string{"assistant.events"}},
			validGrants:   []wire.Permissions{{Hub: []string{"assistant.read"}}},
			params:        wire.AssistantConversationsParams{},
			answer:        wire.AssistantConversationsResult{Items: []wire.AssistantConversation{}},
		},
		{
			method:        "assistant.messages",
			wantScope:     "assistant.read",
			legacyAllowed: true,
			wrongGrant:    wire.Permissions{Hub: []string{"assistant.memory.read"}},
			validGrants:   []wire.Permissions{{Hub: []string{"assistant.read"}}},
			params:        wire.AssistantMessagesParams{ID: "conv-alpha"},
			answer:        wire.AssistantMessagesResult{Messages: []wire.AssistantMessage{}},
		},
		{
			method:        "assistant.session_places",
			wantScope:     "assistant.read",
			legacyAllowed: true,
			wrongGrant:    wire.Permissions{Hub: []string{"assistant.entries.read"}},
			validGrants:   []wire.Permissions{{Hub: []string{"assistant.read"}}},
			params:        wire.AssistantSessionPlacesParams{Ids: []string{"conv-alpha"}},
			answer:        wire.AssistantSessionPlacesResult{Items: []wire.AssistantSessionPlace{}},
		},
		{
			method:        "assistant.memory",
			wantScope:     "assistant.memory.read",
			legacyAllowed: true,
			wrongGrant:    wire.Permissions{Hub: []string{"assistant.read"}},
			validGrants:   []wire.Permissions{{Hub: []string{"assistant.memory.read"}}},
			params:        wire.AssistantMemoryParams{},
			answer:        wire.AssistantMemoryResult{Entries: []wire.AssistantMemoryEntry{}},
		},
		{
			method:        "assistant.entries.list",
			wantScope:     "assistant.entries.read",
			legacyAllowed: true,
			wrongGrant:    wire.Permissions{Hub: []string{"assistant.read"}},
			validGrants:   []wire.Permissions{{Hub: []string{"assistant.entries.read"}}},
			params:        wire.AssistantEntriesParams{},
			answer:        wire.AssistantEntriesResult{Entries: []wire.AssistantLedgerEntry{}},
		},
		{
			method:        "assistant.rulebooks.list",
			wantScope:     "assistant.entries.read",
			legacyAllowed: true,
			wrongGrant:    wire.Permissions{Hub: []string{"assistant.read"}},
			validGrants:   []wire.Permissions{{Hub: []string{"assistant.entries.read"}}},
			params:        wire.AssistantRulebooksListParams{},
			answer:        wire.AssistantRulebooksListResult{Rulebooks: []wire.AssistantRulebookConfig{}},
		},
		{
			method:        "assistant.memory_deliveries.list",
			wantScope:     "assistant.entries.read",
			legacyAllowed: true,
			wrongGrant:    wire.Permissions{Hub: []string{"assistant.memory.read"}},
			validGrants:   []wire.Permissions{{Hub: []string{"assistant.entries.read"}}},
			params:        wire.AssistantMemoryDeliveriesParams{EntryIds: []wire.AssistantMemoryEntryID{"entry-alpha"}, Since: now},
			answer:        wire.AssistantMemoryDeliveriesResult{Deliveries: []wire.AssistantMemoryDelivery{}, RetentionDays: 7},
		},
		{
			method:     "assistant.entries.write",
			wantScope:  "assistant.entries.write",
			wrongGrant: wire.Permissions{Hub: []string{"assistant.entries.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"assistant.entries.write"}},
			},
			params: wire.AssistantEntriesWriteParams{Entry: sampleLedgerEntry},
			answer: wire.AssistantEntriesWriteResult{Entry: sampleLedgerEntry, ID: "entry-alpha", HeadID: "entry-alpha"},
		},
		{
			method:     "assistant.entries.withdraw",
			wantScope:  "assistant.entries.write",
			wrongGrant: wire.Permissions{Hub: []string{"assistant.entries.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"assistant.entries.write"}},
			},
			params: wire.AssistantEntriesWithdrawParams{ID: "entry-alpha", Status: wire.AssistantEntryWithdrawStatusWrong, Reason: "obsolete"},
			answer: wire.AssistantEntriesWithdrawResult{Entry: sampleLedgerEntry, ID: "entry-alpha", HeadID: "entry-alpha"},
		},

		// style.* (resolve legacy-allowed; current/propose/proposal named-only)
		{
			method:        "style.resolve",
			wantScope:     "style.read",
			legacyAllowed: true,
			wrongGrant:    wire.Permissions{Hub: []string{"style.write"}},
			validGrants:   []wire.Permissions{{Hub: []string{"style.read"}}},
			params:        wire.StylePlace{Surface: wire.StyleSurfaceMainChat},
			answer:        wire.StyleResolution{Surface: string(wire.StyleSurfaceMainChat), Level: wire.StyleLevelNone},
		},
		{
			method:     "style.current",
			wantScope:  "style.read",
			wrongGrant: wire.Permissions{Hub: []string{"style.write"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"style.read"}},
			},
			params: wire.StyleCurrentQuery{},
			answer: wire.StyleSet{Cards: []wire.StyleCard{}, Bindings: []wire.StyleBinding{}},
		},
		{
			method:     "style.propose",
			wantScope:  "style.write",
			wrongGrant: wire.Permissions{Hub: []string{"style.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"style.write"}},
			},
			params: wire.StyleProposal{Base: 1, Reason: "refine"},
			answer: wire.StyleProposalStatus{ApprovalID: "approval-alpha", Status: wire.StyleProposalStatePending},
		},
		{
			method:     "style.proposal",
			wantScope:  "style.write",
			wrongGrant: wire.Permissions{Hub: []string{"style.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"style.write"}},
			},
			params: wire.StyleProposalQuery{ApprovalID: "approval-alpha"},
			answer: wire.StyleProposalStatus{ApprovalID: "approval-alpha", Status: wire.StyleProposalStatePending},
		},

		// transcription.* (named-only)
		{
			method:     "transcription.start",
			wantScope:  "transcription",
			wrongGrant: wire.Permissions{Hub: []string{"models"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"transcription"}},
			},
			params: wire.TranscriptionStartParams{},
			answer: wire.TranscriptionStartResult{Job: "job-alpha"},
		},
		{
			method:     "transcription.audio",
			wantScope:  "transcription",
			wrongGrant: wire.Permissions{Hub: []string{"kb.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"transcription"}},
			},
			params: wire.TranscriptionAudioParams{Job: "job-alpha", Data: base64.StdEncoding.EncodeToString([]byte{0, 1})},
			answer: wire.Empty{},
		},
		{
			method:     "transcription.finish",
			wantScope:  "transcription",
			wrongGrant: wire.Permissions{Hub: []string{"kb.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"transcription"}},
			},
			params: wire.TranscriptionJobParams{Job: "job-alpha"},
			answer: wire.TranscriptionFinishResult{Segments: []wire.TranscriptionSegment{}},
		},
		{
			method:     "transcription.cancel",
			wantScope:  "transcription",
			wrongGrant: wire.Permissions{Hub: []string{"kb.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"transcription"}},
			},
			params: wire.TranscriptionJobParams{Job: "job-alpha"},
			answer: wire.Empty{},
		},

		// kb provider RPCs (named-only; kb.sent_markers requires both kb.import_status and sent.read)
		{
			method:     "kb.import_checkpoint",
			wantScope:  "kb.import_status",
			wrongGrant: wire.Permissions{Hub: []string{"kb.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"kb.import_status"}},
			},
			params: wire.KBImportCheckpointParams{},
			answer: wire.KBImportCheckpointResult{State: wire.KBImportStateDone, Approval: "approval-alpha"},
		},
		{
			method:     "kb.sent_markers",
			wantScope:  "kb.import_status",
			wrongGrant: wire.Permissions{Hub: []string{"sent.read"}},
			validGrants: []wire.Permissions{
				{Hub: []string{"kb.import_status", "sent.read"}},
			},
			params: wire.KBSentMarkersParams{Day: "2026-06-01", Approval: "approval-alpha"},
			answer: wire.KBSentMarkersResult{Markers: []wire.KBSentMarker{}},
		},
	}

	ctx := context.Background()
	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			runAttempt := func(name string, grant wire.Permissions, expectAllowed bool, expectScope string) {
				t.Helper()
				t.Run(name, func(t *testing.T) {
					host, extHub := startParityHost(t, []byte(bareManifest), func(p *wire.InitializeParams) {
						p.Granted = grant
					})
					answered := false
					host.Answer(tc.method, func(json.RawMessage) (any, error) {
						answered = true
						return tc.answer, nil
					})
					var raw json.RawMessage
					err := extHub.Call(ctx, tc.method, tc.params, &raw)
					if expectAllowed {
						if err != nil {
							t.Fatalf("expected allowed for grant %+v, got error: %v", grant, err)
						}
						if !answered {
							t.Fatalf("expected Host.Answer to be invoked for %s", tc.method)
						}
						return
					}
					if answered {
						t.Fatalf("Host.Answer was invoked despite missing permission for %s (grant=%+v)", tc.method, grant)
					}
					assertPermissionDenied(t, err, expectScope)
				})
			}

			runAttempt("undeclared", wire.Permissions{}, false, tc.wantScope)
			runAttempt("wrong_scope", tc.wrongGrant, false, tc.wantScope)
			runAttempt("legacy_hub_api", wire.Permissions{HubAPI: true}, tc.legacyAllowed, tc.wantScope)
			for i, g := range tc.validGrants {
				runAttempt("granted_"+strings.Join(g.Hub, "+"), g, true, "")
				if i == 0 && len(g.Hub) > 0 {
					// HubAPI alongside explicit scopes must not widen beyond named scopes.
					runAttempt("hub_api_with_unrelated_scope", wire.Permissions{HubAPI: true, Hub: []string{"notify"}}, false, tc.wantScope)
				}
			}
		})
	}

	// Extra check for kb.sent_markers: having kb.import_status without sent.read must report sent.read.
	t.Run("kb.sent_markers/missing_sent_read", func(t *testing.T) {
		host, extHub := startParityHost(t, []byte(bareManifest), func(p *wire.InitializeParams) {
			p.Granted = wire.Permissions{Hub: []string{"kb.import_status"}}
		})
		answered := false
		host.Answer("kb.sent_markers", func(json.RawMessage) (any, error) {
			answered = true
			return wire.KBSentMarkersResult{Markers: []wire.KBSentMarker{}}, nil
		})
		err := extHub.Call(ctx, "kb.sent_markers", wire.KBSentMarkersParams{Day: "2026-06-01", Approval: "approval-alpha"}, nil)
		if answered {
			t.Fatal("kb.sent_markers reached Host.Answer without sent.read")
		}
		assertPermissionDenied(t, err, "sent.read")
	})
}

func TestSecretsPermissionParity(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	type secretCall struct {
		method string
		params any
		answer any
	}
	callsFor := func(key string) []secretCall {
		return []secretCall{
			{method: "secrets.get", params: wire.SecretsKeyParams{Key: key}, answer: wire.SecretsGetResult{Exists: true, Value: "val"}},
			{method: "secrets.put", params: wire.SecretsPutParams{Key: key, Value: "val"}, answer: wire.SecretsPutResult{Created: true, UpdatedAt: now}},
			{method: "secrets.delete", params: wire.SecretsKeyParams{Key: key}, answer: wire.SecretsDeleteResult{Deleted: true}},
			{method: "secrets.list", params: wire.SecretsListParams{}, answer: wire.SecretsListResult{Keys: []wire.SecretsKeyInfo{}}},
		}
	}

	t.Run("undeclared_denies_all", func(t *testing.T) {
		for _, grant := range []wire.Permissions{{}, {HubAPI: true}, {Secrets: &wire.SecretsPermission{Keys: []string{}}}} {
			host, extHub := startParityHost(t, []byte(bareManifest), func(p *wire.InitializeParams) {
				p.Granted = grant
			})
			for _, tc := range callsFor("vault_key") {
				answered := false
				host.Answer(tc.method, func(json.RawMessage) (any, error) {
					answered = true
					return tc.answer, nil
				})
				err := extHub.Call(ctx, tc.method, tc.params, nil)
				if answered {
					t.Fatalf("%s reached Host.Answer with grant %+v", tc.method, grant)
				}
				assertPermissionDenied(t, err, "")
			}
		}
	})

	t.Run("declared_key_allowed_other_key_denied", func(t *testing.T) {
		host, extHub := startParityHost(t, []byte(bareManifest), func(p *wire.InitializeParams) {
			p.Granted = wire.Permissions{Secrets: &wire.SecretsPermission{Keys: []string{"vault_key"}}}
		})
		for _, tc := range callsFor("vault_key") {
			answered := false
			host.Answer(tc.method, func(json.RawMessage) (any, error) {
				answered = true
				return tc.answer, nil
			})
			if err := extHub.Call(ctx, tc.method, tc.params, nil); err != nil {
				t.Fatalf("%s with declared key failed: %v", tc.method, err)
			}
			if !answered {
				t.Fatalf("%s did not reach Host.Answer", tc.method)
			}
		}
		for _, tc := range callsFor("other_key") {
			if tc.method == "secrets.list" {
				continue
			}
			answered := false
			host.Answer(tc.method, func(json.RawMessage) (any, error) {
				answered = true
				return tc.answer, nil
			})
			err := extHub.Call(ctx, tc.method, tc.params, nil)
			if answered {
				t.Fatalf("%s with undeclared key reached Host.Answer", tc.method)
			}
			assertPermissionDenied(t, err, "")
		}
	})
}

func TestStoragePermissionParity(t *testing.T) {
	ctx := context.Background()
	dataB64 := base64.StdEncoding.EncodeToString([]byte("hello"))
	sortB64 := base64.StdEncoding.EncodeToString([]byte("0001"))
	fingerprint := strings.Repeat("a", 64)
	reqID := "1700000000000:abcdefghijklmnopqrstuv"

	type storageCall struct {
		name   string
		method string
		params any
		answer any
	}

	kvCalls := func(key string) []storageCall {
		return []storageCall{
			{
				name:   "get",
				method: "storage.get",
				params: wire.StorageKeyParams{Key: key},
				answer: wire.StorageEntry{Revision: "rev-one", Data: dataB64},
			},
			{
				name:   "transaction_put",
				method: "storage.transaction",
				params: wire.StorageTransactionParams{
					RequestID:  reqID,
					Operations: []wire.StorageOperation{{Kind: "put", Key: key, Data: dataB64}},
				},
				answer: wire.StorageTransactionResult{Items: []wire.StorageMutationItem{{Key: key, Revision: "rev-one"}}},
			},
		}
	}

	queueCalls := func(key string) []storageCall {
		return []storageCall{
			{
				name:   "transaction_enqueue",
				method: "storage.transaction",
				params: wire.StorageTransactionParams{
					RequestID:  reqID,
					Operations: []wire.StorageOperation{{Kind: "enqueue", Key: key, Dedup: "dedup-one", Data: dataB64}},
				},
				answer: wire.StorageTransactionResult{Items: []wire.StorageMutationItem{{Key: key, JobID: "job-one"}}},
			},
			{
				name:   "queue.list",
				method: "storage.queue.list",
				params: wire.StorageQueueListParams{Key: key},
				answer: wire.StorageQueueListResult{Items: []wire.StorageJob{}},
			},
			{
				name:   "queue.enqueue",
				method: "storage.queue.enqueue",
				params: wire.StorageEnqueueParams{RequestID: reqID, Key: key, Dedup: "dedup-one", Data: dataB64},
				answer: wire.StorageJobResult{ID: "job-one"},
			},
			{
				name:   "queue.claim",
				method: "storage.queue.claim",
				params: wire.StorageClaimParams{RequestID: reqID, Key: key, LeaseSeconds: 30},
				answer: wire.StorageClaimResult{},
			},
			{
				name:   "queue.renew",
				method: "storage.queue.renew",
				params: wire.StorageRenewParams{RequestID: reqID, Key: key, ID: "job-one", Lease: "lease-one", LeaseSeconds: 30},
				answer: wire.StorageJobResult{ID: "job-one", State: "leased"},
			},
			{
				name:   "queue.ack",
				method: "storage.queue.ack",
				params: wire.StorageSettleParams{RequestID: reqID, Key: key, ID: "job-one", Lease: "lease-one"},
				answer: wire.StorageJobResult{ID: "job-one", State: "completed"},
			},
			{
				name:   "queue.forget",
				method: "storage.queue.forget",
				params: wire.StorageSettleParams{RequestID: reqID, Key: key, ID: "job-one"},
				answer: wire.StorageDeleteResult{Deleted: true},
			},
			{
				name:   "queue.retry",
				method: "storage.queue.retry",
				params: wire.StorageRetryParams{RequestID: reqID, Key: key, ID: "job-one", Lease: "lease-one", NotBefore: 1700000060000},
				answer: wire.StorageJobResult{ID: "job-one", State: "pending"},
			},
		}
	}

	blobCalls := func(key string) []storageCall {
		return []storageCall{
			{
				name:   "blob.create",
				method: "storage.blob.create",
				params: wire.StorageBlobCreateParams{RequestID: reqID, Key: key},
				answer: wire.StorageBlobCreateResult{Handle: "handle-one"},
			},
			{
				name:   "blob.write",
				method: "storage.blob.write",
				params: wire.StorageBlobWriteParams{RequestID: reqID, Key: key, Handle: "handle-one", Offset: 0, Data: dataB64},
				answer: wire.StorageBlobWriteResult{Bytes: 5},
			},
			{
				name:   "blob.finish",
				method: "storage.blob.finish",
				params: wire.StorageBlobMutateParams{RequestID: reqID, Key: key, Handle: "handle-one"},
				answer: wire.StorageBlobFinishResult{Handle: "handle-one", Bytes: 5, Complete: true},
			},
			{
				name:   "blob.delete",
				method: "storage.blob.delete",
				params: wire.StorageBlobMutateParams{RequestID: reqID, Key: key, Handle: "handle-one"},
				answer: wire.StorageDeleteResult{Deleted: true},
			},
			{
				name:   "blob.read",
				method: "storage.blob.read",
				params: wire.StorageBlobReadParams{Key: key, Handle: "handle-one", Offset: 0, Limit: 16},
				answer: wire.StorageBlobReadResult{Data: dataB64, Offset: 0, Bytes: 5, Eof: true},
			},
		}
	}

	recordCalls := func(opCol, guardCol string) []storageCall {
		return []storageCall{
			{
				name:   "records.get",
				method: "storage.records.get",
				params: wire.RecordsGetParams{Collection: opCol, Keys: []string{"rec-key-one"}},
				answer: wire.RecordsGetResult{HighSeq: "0", Results: []wire.RecordLookup{{Key: "rec-key-one"}}, Consumed: 1},
			},
			{
				name:   "records.scan",
				method: "storage.records.scan",
				params: wire.RecordsScanParams{Collection: opCol, Order: "seq_asc", Limit: 10},
				answer: wire.RecordsScanResult{HighSeq: "0", Records: []wire.StorageRecord{}},
			},
			{
				name:   "records.commit",
				method: "storage.records.commit",
				params: wire.RecordsCommitParams{
					RequestID:   reqID,
					Fingerprint: fingerprint,
					PartIndex:   0,
					PartCount:   1,
					OpCount:     1,
					TotalBytes:  5,
					Guards:      []wire.RecordGuard{{Collection: guardCol, ExpectedHighSeq: "0"}},
					Ops:         []wire.RecordOperation{{Op: "put", Collection: opCol, Key: "rec-key-one", ExpectedRevision: "0", SortKeyB64: &sortB64, DataB64: &dataB64}},
				},
				answer: wire.RecordsCommitResult{RequestID: reqID, State: "committed", NextPart: 1},
			},
		}
	}

	verifyAll := func(t *testing.T, grant *wire.StoragePermission, calls []storageCall, expectAllowed bool) {
		t.Helper()
		host, extHub := startParityHost(t, []byte(bareManifest), func(p *wire.InitializeParams) {
			p.Granted = wire.Permissions{Storage: grant}
		})
		for _, tc := range calls {
			t.Run(tc.name, func(t *testing.T) {
				answered := false
				host.Answer(tc.method, func(json.RawMessage) (any, error) {
					answered = true
					return tc.answer, nil
				})
				err := extHub.Call(ctx, tc.method, tc.params, nil)
				if expectAllowed {
					if err != nil {
						t.Fatalf("%s expected allowed, got %v", tc.method, err)
					}
					if !answered {
						t.Fatalf("%s did not reach Host.Answer", tc.method)
					}
					return
				}
				if answered {
					t.Fatalf("%s reached Host.Answer despite missing storage grant", tc.method)
				}
				assertPermissionDenied(t, err, "")
			})
		}
	}

	t.Run("nil_storage_denies_all", func(t *testing.T) {
		all := []storageCall{
			{name: "request", method: "storage.request", params: wire.StorageEmptyParams{}, answer: wire.StorageRequestResult{RequestID: reqID}},
			{name: "list", method: "storage.list", params: wire.StorageListParams{}, answer: wire.StorageListResult{Items: []wire.StorageMutationItem{}}},
		}
		all = append(all, kvCalls("settings")...)
		all = append(all, queueCalls("jobs")...)
		all = append(all, blobCalls("blobs/alpha")...)
		all = append(all, recordCalls("entries", "entries")...)
		verifyAll(t, nil, all, false)
	})

	t.Run("kv_grant_allows_exact_and_prefix_denies_others", func(t *testing.T) {
		grant := &wire.StoragePermission{Keys: []string{"settings"}, Patterns: []string{"cache/*"}}
		base := []storageCall{
			{name: "request", method: "storage.request", params: wire.StorageEmptyParams{}, answer: wire.StorageRequestResult{RequestID: reqID}},
			{name: "list", method: "storage.list", params: wire.StorageListParams{}, answer: wire.StorageListResult{Items: []wire.StorageMutationItem{}}},
		}
		verifyAll(t, grant, append(base, append(kvCalls("settings"), kvCalls("cache/alpha")...)...), true)
		verifyAll(t, grant, kvCalls("other"), false)
		verifyAll(t, grant, queueCalls("settings"), false)
		verifyAll(t, grant, blobCalls("settings"), false)
		verifyAll(t, grant, recordCalls("settings", "settings"), false)
	})

	t.Run("queues_grant_requires_flag_and_key", func(t *testing.T) {
		grant := &wire.StoragePermission{Keys: []string{"jobs"}, Queues: true}
		verifyAll(t, grant, queueCalls("jobs"), true)
		verifyAll(t, grant, queueCalls("other"), false)
	})

	t.Run("blobs_grant_requires_flag_and_key", func(t *testing.T) {
		grant := &wire.StoragePermission{Patterns: []string{"blobs/*"}, Blobs: true}
		verifyAll(t, grant, blobCalls("blobs/a"), true)
		verifyAll(t, grant, blobCalls("other/a"), false)
	})

	t.Run("records_grant_exact_and_isolated_from_kv", func(t *testing.T) {
		grant := &wire.StoragePermission{Records: []string{"entries"}}
		verifyAll(t, grant, recordCalls("entries", "entries"), true)
		verifyAll(t, grant, recordCalls("other", "other"), false)
		// Guard referencing an undeclared collection must also be refused.
		verifyAll(t, grant, recordCalls("entries", "other")[2:3], false)
		// Records never imply KV access.
		verifyAll(t, grant, kvCalls("entries"), false)
	})
}

func TestManifestAndFlagPermissionParity(t *testing.T) {
	ctx := context.Background()

	t.Run("gateway_requires_launcher_keys", func(t *testing.T) {
		for _, method := range []string{"gateway.launchers", "gateway.open"} {
			host, extHub := startParityHost(t, []byte(bareManifest), nil)
			answered := false
			host.Answer(method, func(json.RawMessage) (any, error) {
				answered = true
				return map[string]any{"ok": true}, nil
			})
			err := extHub.Call(ctx, method, map[string]any{"launcher": "fixture-launcher"}, nil)
			if answered {
				t.Fatalf("%s reached Host.Answer without launcher_keys", method)
			}
			assertPermissionDenied(t, err, "launcher_keys")

			grantedHost, grantedHub := startParityHost(t, []byte(bareManifest), func(p *wire.InitializeParams) {
				p.Granted = wire.Permissions{LauncherKeys: true}
			})
			grantedHost.Answer(method, func(json.RawMessage) (any, error) {
				answered = true
				return map[string]any{"ok": true}, nil
			})
			if err := grantedHub.Call(ctx, method, map[string]any{"launcher": "fixture-launcher"}, nil); err != nil {
				t.Fatalf("%s with launcher_keys failed: %v", method, err)
			}
			if !answered {
				t.Fatalf("%s did not reach Host.Answer when granted", method)
			}
		}
	})

	t.Run("usage_gateway_accounts_requires_usage_gateways", func(t *testing.T) {
		host, extHub := startParityHost(t, []byte(bareManifest), nil)
		answered := false
		host.Answer("usage.gateway_accounts", func(json.RawMessage) (any, error) {
			answered = true
			return map[string]any{"sources": []any{}, "accounts": []any{}}, nil
		})
		err := extHub.Call(ctx, "usage.gateway_accounts", map[string]any{}, nil)
		if answered {
			t.Fatal("usage.gateway_accounts reached Host.Answer without usage_gateways")
		}
		assertPermissionDenied(t, err, "usage_gateways")

		grantedHost, grantedHub := startParityHost(t, []byte(bareManifest), func(p *wire.InitializeParams) {
			p.Granted = wire.Permissions{UsageGateways: true}
		})
		grantedHost.Answer("usage.gateway_accounts", func(json.RawMessage) (any, error) {
			answered = true
			return map[string]any{"sources": []any{}, "accounts": []any{}}, nil
		})
		if err := grantedHub.Call(ctx, "usage.gateway_accounts", map[string]any{}, nil); err != nil {
			t.Fatalf("usage.gateway_accounts with usage_gateways failed: %v", err)
		}
		if !answered {
			t.Fatal("usage.gateway_accounts did not reach Host.Answer when granted")
		}
	})

	t.Run("cli_call_requires_single_host_integration", func(t *testing.T) {
		host, extHub := startParityHost(t, []byte(bareManifest), nil)
		answered := false
		host.Answer("cli.call", func(json.RawMessage) (any, error) {
			answered = true
			return map[string]any{"ok": true}, nil
		})
		err := extHub.Call(ctx, "cli.call", map[string]any{"op": "status"}, nil)
		if answered {
			t.Fatal("cli.call reached Host.Answer without host_integrations")
		}
		assertPermissionDenied(t, err, "")

		const withCLI = `{
			"manifest_version": 1,
			"id": "parity-cli",
			"name": "Parity CLI",
			"version": "1.0.0",
			"engines": {"extension_protocol": 1},
			"runtime": {"command": "bin/parity-cli"},
			"host_integrations": [{"id": "example-cli", "version": ">=1.0.0"}],
			"contributes": {}
		}`
		grantedHost, grantedHub := startParityHost(t, []byte(withCLI), nil)
		grantedHost.Answer("cli.call", func(json.RawMessage) (any, error) {
			answered = true
			return map[string]any{"ok": true}, nil
		})
		if err := grantedHub.Call(ctx, "cli.call", map[string]any{"op": "status"}, nil); err != nil {
			t.Fatalf("cli.call with host_integrations failed: %v", err)
		}
		if !answered {
			t.Fatal("cli.call did not reach Host.Answer when host_integrations declared")
		}

		const withTwoCLIs = `{
			"manifest_version": 1,
			"id": "parity-cli-two",
			"name": "Parity CLI Two",
			"version": "1.0.0",
			"engines": {"extension_protocol": 1},
			"runtime": {"command": "bin/parity-cli-two"},
			"host_integrations": [
				{"id": "cli-one", "version": ">=1.0.0"},
				{"id": "cli-two", "version": ">=1.0.0"}
			],
			"contributes": {}
		}`
		multiHost, multiHub := startParityHost(t, []byte(withTwoCLIs), nil)
		answered = false
		multiHost.Answer("cli.call", func(json.RawMessage) (any, error) {
			answered = true
			return map[string]any{"ok": true}, nil
		})
		err = multiHub.Call(ctx, "cli.call", map[string]any{"op": "status"}, nil)
		if answered {
			t.Fatal("cli.call reached Host.Answer with 2 host_integrations")
		}
		assertPermissionDenied(t, err, "")
	})

	t.Run("nodes_call_requires_node_program_and_params", func(t *testing.T) {
		host, extHub := startParityHost(t, []byte(bareManifest), nil)
		answered := false
		host.Answer("nodes.call", func(json.RawMessage) (any, error) {
			answered = true
			return map[string]any{"ok": true}, nil
		})
		err := extHub.Call(ctx, "nodes.call", map[string]any{"machine": "fixture-computer", "method": "probe"}, nil)
		if answered {
			t.Fatal("nodes.call reached Host.Answer without manifest.node")
		}
		assertPermissionDenied(t, err, "")

		const withNode = `{
			"manifest_version": 1,
			"id": "parity-node",
			"name": "Parity Node",
			"version": "1.0.0",
			"engines": {"extension_protocol": 1},
			"runtime": {"command": "bin/parity-node"},
			"node": {"command": {"linux-amd64": "node/bin"}, "machines": "machines"},
			"contributes": {}
		}`
		ft := &failures{TB: t}
		grantedHost, grantedHub := startParityHost(ft, []byte(withNode), nil)
		grantedHost.Answer("nodes.call", func(json.RawMessage) (any, error) {
			answered = true
			return map[string]any{"ok": true}, nil
		})
		// Missing machine/method returns unsupported (matching host extension_nodes.go). nodes.call is now
		// described in the wire schema, so the harness also reports the missing required method as a schema problem.
		err = grantedHub.Call(ctx, "nodes.call", map[string]any{"machine": "fixture-computer"}, nil)
		var wireErr *ext.Error
		if !errors.As(err, &wireErr) || wireErr.Code != wire.ErrorCodeUnsupported {
			t.Fatalf("nodes.call missing method: got %v, want unsupported", err)
		}
		if answered {
			t.Fatal("nodes.call with missing method reached Host.Answer")
		}
		if err := grantedHub.Call(ctx, "nodes.call", map[string]any{"machine": "fixture-computer", "method": "probe"}, nil); err != nil {
			t.Fatalf("nodes.call with manifest.node failed: %v", err)
		}
		if !answered {
			t.Fatal("nodes.call did not reach Host.Answer when manifest.node declared")
		}
		ft.runCleanups()
		if len(ft.errs) == 0 || !strings.Contains(strings.Join(ft.errs, "\n"), "nodes.call") {
			t.Fatalf("missing method must be reported as a nodes.call schema violation, got %v", ft.errs)
		}
	})

	t.Run("connector_items_put_requires_items_capability", func(t *testing.T) {
		const withoutItems = `{
			"manifest_version": 1,
			"id": "conn-no-items",
			"name": "Conn No Items",
			"version": "1.0.0",
			"engines": {"extension_protocol": 1},
			"runtime": {"command": "bin/conn"},
			"contributes": {
				"connectors": [{"id": "conn-one", "name": "Conn One", "capabilities": ["status"]}]
			}
		}`
		host, extHub := startParityHost(t, []byte(withoutItems), nil)
		answered := false
		host.Answer("connector.items.put", func(json.RawMessage) (any, error) {
			answered = true
			return wire.ConnectorItemsPut{}, nil
		})
		_, err := extHub.PutItems(ctx, wire.ConnectorItemsPutParams{Contribution: "conn-one", Items: []wire.ConnectorKBItem{}})
		var wireErr *ext.Error
		if !errors.As(err, &wireErr) || wireErr.Code != wire.ErrorCodeNoCapability {
			t.Fatalf("connector.items.put without items capability: got %v, want no_capability", err)
		}
		if answered {
			t.Fatal("connector.items.put reached Host.Answer without items capability")
		}

		withItems := strings.Replace(withoutItems, `"capabilities": ["status"]`, `"capabilities": ["status", "items"]`, 1)
		grantedHost, grantedHub := startParityHost(t, []byte(withItems), nil)
		grantedHost.Answer("connector.items.put", func(json.RawMessage) (any, error) {
			answered = true
			return wire.ConnectorItemsPut{Written: 1}, nil
		})
		res, err := grantedHub.PutItems(ctx, wire.ConnectorItemsPutParams{Contribution: "conn-one", Items: []wire.ConnectorKBItem{}})
		if err != nil || res.Written != 1 || !answered {
			t.Fatalf("connector.items.put with items capability: res=%+v err=%v answered=%v", res, err, answered)
		}
	})

	t.Run("assistant_data_status_requires_no_permission", func(t *testing.T) {
		host, extHub := startParityHost(t, []byte(bareManifest), nil)
		answered := false
		host.Answer("assistant.data_status", func(json.RawMessage) (any, error) {
			answered = true
			return wire.AssistantDataStatusResult{Items: []wire.AssistantDataItem{}}, nil
		})
		res, err := extHub.AssistantDataStatus(ctx)
		if err != nil || !answered || res.Items == nil {
			t.Fatalf("assistant.data_status without scopes: res=%+v err=%v answered=%v", res, err, answered)
		}
	})
}
