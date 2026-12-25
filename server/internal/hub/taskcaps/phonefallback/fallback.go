// Package phonefallback classifies Hub phone-tool failures and builds the active iOS full-role
// credential allowlist carried inside the private Hub <-> Manager phone.call.v2 envelope.
//
//persona:layer library
package phonefallback

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/proto"
)

// DeviceRecord is one candidate device credential observed by the Hub for offline Health fallback filtering.
// Fields stay unexported to satisfy library domain rules; construct via NewDeviceRecord.
type DeviceRecord struct {
	credentialID     string
	role             string
	revoked          bool
	expired          bool
	osName           string
	pushIPad         bool
	offersHealthTool bool
}

// NewDeviceRecord constructs a DeviceRecord from Hub device metadata.
func NewDeviceRecord(credentialID, role string, revoked, expired bool, osName string, pushIPad, offersHealthTool bool) DeviceRecord {
	return DeviceRecord{
		credentialID:     credentialID,
		role:             role,
		revoked:          revoked,
		expired:          expired,
		osName:           osName,
		pushIPad:         pushIPad,
		offersHealthTool: offersHealthTool,
	}
}

// ActiveIOSFallbackCreds returns the sorted, deduplicated list of active iPhone (iOS full-role) credential IDs
// eligible to serve cached Health summaries. Revoked, expired, non-full, iPadOS, and Android credentials are
// unconditionally excluded.
func ActiveIOSFallbackCreds(records []DeviceRecord) []string {
	if len(records) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(records))
	out := make([]string, 0, len(records))
	for _, r := range records {
		cred := strings.TrimSpace(r.credentialID)
		if cred == "" || seen[cred] || r.revoked || r.expired || r.pushIPad {
			continue
		}
		if r.role != "" && r.role != "full" {
			continue
		}
		if taskcaps.IsIPadOSName(r.osName) || taskcaps.IsAndroidOSName(r.osName) {
			continue
		}
		if !taskcaps.IsIOSPhoneOSName(r.osName) && !(strings.TrimSpace(r.osName) == "" && r.offersHealthTool) {
			continue
		}
		seen[cred] = true
		out = append(out, cred)
	}
	slices.Sort(out)
	return out
}

// CollectDeviceRecords merges Hub token records (when available) with live/registered client OS and health tool hints.
func CollectDeviceRecords(
	tokens []db.DeviceToken,
	hasStore bool,
	now time.Time,
	isRevoked func(string) bool,
	clientOS map[string]string,
	appsOS map[string]string,
	pushPad map[string]bool,
	regs []db.PhoneToolRegistration,
	connectedClients []DeviceRecord,
) []DeviceRecord {
	regHealth := make(map[string]bool, len(regs))
	regPushPad := make(map[string]bool)
	for _, r := range regs {
		if r.CredentialID == "" {
			continue
		}
		if pushPad != nil && (pushPad[r.DeviceID] || pushPad[r.CredentialID]) {
			regPushPad[r.CredentialID] = true
		}
		for _, t := range r.Tools {
			if taskcaps.IsPhoneHealthTool(t.Name) {
				regHealth[r.CredentialID] = true
				break
			}
		}
	}
	connByCred := make(map[string]DeviceRecord, len(connectedClients))
	for _, c := range connectedClients {
		if c.credentialID == "" {
			continue
		}
		prev := connByCred[c.credentialID]
		prev.credentialID = c.credentialID
		if c.osName != "" {
			prev.osName = c.osName
		}
		prev.pushIPad = prev.pushIPad || c.pushIPad
		prev.offersHealthTool = prev.offersHealthTool || c.offersHealthTool
		connByCred[c.credentialID] = prev
	}

	resolveOS := func(cred string) string {
		if c, ok := connByCred[cred]; ok && c.osName != "" {
			return c.osName
		}
		if osName := clientOS[cred]; osName != "" {
			return osName
		}
		return appsOS[cred]
	}
	isPad := func(cred string) bool {
		if c, ok := connByCred[cred]; ok && c.pushIPad {
			return true
		}
		return regPushPad[cred] || (pushPad != nil && pushPad[cred])
	}

	if hasStore {
		out := make([]DeviceRecord, 0, len(tokens))
		for _, tok := range tokens {
			revoked := tok.RevokedAt != nil || (isRevoked != nil && isRevoked(tok.ID))
			expired := tok.ExpiresAt != nil && !tok.ExpiresAt.After(now)
			offersHealth := regHealth[tok.ID] || connByCred[tok.ID].offersHealthTool
			out = append(out, DeviceRecord{
				credentialID:     tok.ID,
				role:             tok.Role,
				revoked:          revoked,
				expired:          expired,
				osName:           resolveOS(tok.ID),
				pushIPad:         isPad(tok.ID),
				offersHealthTool: offersHealth,
			})
		}
		return out
	}

	// Fallback for in-memory hub tests without a backing database.
	creds := make(map[string]bool)
	for cred := range connByCred {
		creds[cred] = true
	}
	for cred := range regHealth {
		creds[cred] = true
	}
	for cred := range clientOS {
		creds[cred] = true
	}
	for cred := range appsOS {
		creds[cred] = true
	}
	out := make([]DeviceRecord, 0, len(creds))
	for cred := range creds {
		out = append(out, DeviceRecord{
			credentialID:     cred,
			role:             "full",
			revoked:          isRevoked != nil && isRevoked(cred),
			osName:           resolveOS(cred),
			pushIPad:         isPad(cred),
			offersHealthTool: regHealth[cred] || connByCred[cred].offersHealthTool,
		})
	}
	return out
}

// Meta builds a PhoneFallbackMeta value for one Hub failure branch.
func Meta(kind, primaryCred string, activeCreds []string, authoritative bool) *assistantwire.PhoneFallbackMeta {
	return &assistantwire.PhoneFallbackMeta{
		FailureKind:                 kind,
		PrimaryCred:                 primaryCred,
		ActiveIOSFallbackCreds:      activeCreds,
		ActiveIOSCredsAuthoritative: authoritative,
	}
}

// Response wraps a proto.ToolResult and optional private fallback metadata into PhoneCallResponse.
func Response(result proto.ToolResult, meta *assistantwire.PhoneFallbackMeta) assistantwire.PhoneCallResponse {
	return assistantwire.PhoneCallResponse{Result: result, Fallback: meta}
}

// DisabledResponse builds the PhoneCallResponse when the Health module is disabled.
func DisabledResponse(text string) assistantwire.PhoneCallResponse {
	return Response(proto.TextResult(text, true), Meta(assistantwire.PhoneFallbackDisabled, "", nil, false))
}

// NotOfferedResponse builds the PhoneCallResponse when a phone is connected without offering the tool.
func NotOfferedResponse(text string) assistantwire.PhoneCallResponse {
	return Response(proto.TextResult(text, true), Meta(assistantwire.PhoneFallbackNotOffered, "", nil, false))
}

// NoIOSDeviceResponse builds the PhoneCallResponse when only an iPad is connected and no paired iPhone exists.
func NoIOSDeviceResponse(text string) assistantwire.PhoneCallResponse {
	return Response(proto.TextResult(text, true), Meta(assistantwire.PhoneFallbackNoIOSDevice, "", nil, false))
}

// PrimaryOfflineResponse builds the PhoneCallResponse when the configured primary device is unreachable.
func PrimaryOfflineResponse(text, primaryCred string, activeCreds []string, authoritative bool) assistantwire.PhoneCallResponse {
	return Response(proto.TextResult(text, true), Meta(assistantwire.PhoneFallbackPrimaryOffline, primaryCred, activeCreds, authoritative))
}

// OfflineResponse builds the PhoneCallResponse when no phone is connected in Automatic mode.
func OfflineResponse(text string, activeCreds []string, authoritative bool) assistantwire.PhoneCallResponse {
	return Response(proto.TextResult(text, true), Meta(assistantwire.PhoneFallbackOffline, "", activeCreds, authoritative))
}

// TimeoutResponse builds the PhoneCallResponse when waiting for the phone times out.
// When primaryCred is non-empty, PrimaryCred is propagated so Manager never falls back to a secondary device's cache.
func TimeoutResponse(name string, args json.RawMessage, confirmed bool, primaryCred string, activeCreds []string, authoritative bool) assistantwire.PhoneCallResponse {
	return Response(TimeoutToolResult(name, args, confirmed), Meta(assistantwire.PhoneFallbackTimeout, primaryCred, activeCreds, authoritative))
}

// TimeoutToolResult returns the exact user-facing timeout ToolResult for a phone tool call.
func TimeoutToolResult(name string, args json.RawMessage, confirmed bool) proto.ToolResult {
	if confirmed {
		return proto.TextResult("Timed out waiting for the user to approve this on the phone. The approval may still be "+
			"open there, or the change may already be saved: check first (list the events / reminders / alarms / contacts, or "+
			"ask the user about a playlist) and do not just call it again.", true)
	}
	if PhoneMediaActs(name, args) {
		return proto.TextResult("Timed out waiting for the iPhone (is the Persona app still open?). It may have been done "+
			"already: check what is playing first (phone_media_control with action status) and do not just call it again.", true)
	}
	return proto.TextResult("Timed out waiting for the iPhone (is the Persona app still open?).", true)
}

// PhoneMediaActs reports whether a phone media call changes playback state rather than only reading status.
func PhoneMediaActs(name string, args json.RawMessage) bool {
	var in struct{ Action string }
	_ = json.Unmarshal(args, &in)
	return name == "phone_media_play" || name == "phone_media_control" && in.Action != "status"
}

// ConfirmedTools are the phone tools that wait for owner confirmation on the phone before completing.
var ConfirmedTools = map[string]bool{
	"phone_calendar_create_event": true,
	"phone_calendar_update_event": true,
	"phone_calendar_delete_event": true,
	"phone_reminders_create":      true,
	"phone_reminders_complete":    true,
	"phone_reminders_update":      true,
	"phone_reminders_delete":      true,
	"phone_health_write_sample":   true,
	"phone_alarm_create":          true,
	"phone_timer_start":           true,
	"phone_alarm_cancel":          true,
	"phone_messages_compose":      true,
	"phone_call_start":            true,
	"phone_shortcuts_register":    true,
	"phone_home_control":          true,
	"phone_home_run_scene":        true,
	"phone_contacts_create":       true,
	"phone_contacts_update":       true,
}

// OnScreenTools work only while Persona is in the foreground on the phone (never woken by silent push).
var OnScreenTools = map[string]bool{
	"phone_clipboard_get":         true,
	"phone_clipboard_set":         true,
	"phone_health_request_access": true,
}

// NotOnScreenMessage is returned when no foreground phone can serve an on-screen tool.
const NotOnScreenMessage = "Persona is not open on the user's phone, and the phone lets only the app on screen use the " +
	"clipboard or ask for Health access: ask the user to open Persona, then retry."

// NotConnectedMessage is returned when no phone is connected and silent push wake did not bring one online.
const NotConnectedMessage = "The user's iPhone is not connected and did not wake up in the background: ask them to open the Persona app, then retry."

// AutonomousEligible is the hub's independent secondary check for autonomous phone writes.
func AutonomousEligible(name string, args json.RawMessage, confirmedTools map[string]bool) bool {
	read := func(in any) bool { return len(args) == 0 || json.Unmarshal(args, in) == nil }
	switch name {
	case "phone_health_request_access":
		return false
	case "phone_clipboard_set":
		var in struct{ File string }
		return read(&in) && strings.TrimSpace(in.File) == ""
	case "phone_home_control":
		var in struct{ Control string }
		guarded := []string{"lock", "door", "garage_door", "security_system"}
		return read(&in) && !slices.Contains(guarded, strings.ToLower(strings.TrimSpace(in.Control)))
	}
	return confirmedTools[name]
}
