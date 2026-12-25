package assistantwire

import "github.com/nwverse/persona/server/internal/proto"

// PhoneCallV2 is the Hub <-> Manager private bus RPC for phone tool calls that returns
// structured offline fallback metadata alongside proto.ToolResult without modifying proto.ToolResult.
const PhoneCallV2 = "phone.call.v2"

// FailureKind values carried inside PhoneFallbackMeta.
const (
	PhoneFallbackOffline        = "offline"
	PhoneFallbackPrimaryOffline = "primary_offline"
	PhoneFallbackTimeout        = "timeout"
	PhoneFallbackNotOffered     = "not_offered"
	PhoneFallbackNoIOSDevice    = "no_ios_device"
	PhoneFallbackDisabled       = "disabled"
)

// PhoneCallResponse is the private Hub <-> Manager envelope for phone.call.v2.
// Manager unwraps and strips Fallback before returning Result to nodes, transcripts, or models.
type PhoneCallResponse struct {
	Result   proto.ToolResult   `json:"result"`
	Fallback *PhoneFallbackMeta `json:"fallback,omitempty"`
}

// PhoneFallbackMeta carries Hub-side offline classification and the live active iOS full-role credential allowlist.
type PhoneFallbackMeta struct {
	FailureKind                 string   `json:"failure_kind,omitempty"`
	PrimaryCred                 string   `json:"primary_cred,omitempty"`
	ActiveIOSFallbackCreds      []string `json:"active_ios_fallback_creds,omitempty"`
	ActiveIOSCredsAuthoritative bool     `json:"active_ios_creds_authoritative,omitempty"`
}
