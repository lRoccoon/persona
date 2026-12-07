package supervisequeue

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SetupBackoffMax caps exponential retry backoff for setup-class relay failures (e.g. launcher_missing, claude_missing).
const SetupBackoffMax = time.Hour

// RelayBusyCodes are refusals from a conversation that cannot take a message now and will later.
var RelayBusyCodes = []string{
	assistantwire.CodeConversationBusy, "adapter_busy", assistantwire.CodeConversationCompacting,
	"runtime_away", "assistant_control_failed", "adapter_timeout", "adapter_unavailable",
	"adapter_revision_mismatch", "handover", "node_restarting", devicewire.CodeDeadline,
}

// RelayAdapterSetupCodes are external launcher adapter refusals resolved by fixing the connection setup.
var RelayAdapterSetupCodes = []string{
	"adapter_disabled", "adapter_credentials_missing", "adapter_config_conflict",
	"adapter_scope_required", "adapter_sandbox_unsupported", "adapter_probe_unsupported",
	"adapter_protocol_unsupported", "adapter_runtime_unsupported", "adapter_purpose_unsupported",
	"adapter_platform_unsupported", "adapter_target_not_found", "adapter_model_not_found",
	"adapter_inventory_invalid",
}

// RelaySetupCodes are setup-class refusals the owner resolves by fixing a launcher, runtime, computer, or pick.
var RelaySetupCodes = append([]string{
	proto.CodeClaudeMissing, proto.CodeLauncherMissing, assistantwire.CodeNoDevice,
	proto.CodeNodeOutdated, proto.CodeLauncherOutOfScope, proto.CodeLauncherOwnService,
	assistantwire.CodeLauncherOtherKind, "assistant_launcher_profile_switch", "assistant_model_unresolved",
}, RelayAdapterSetupCodes...)

// PermanentRPCError reports whether err is a permanent downstream RPC failure (archived thread, missing rollout,
// or JSON-RPC -32600 Invalid Request) that should back off exponentially and stop after the retry cap.
func PermanentRPCError(err error) (code string, permanent bool) {
	if err == nil {
		return "", false
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "is archived"):
		return "conversation_archived", true
	case strings.Contains(msg, "no rollout found"):
		return "rollout_missing", true
	case strings.Contains(msg, "-32600"):
		return "permanent_rpc_error", true
	default:
		return "", false
	}
}

// SetupDelay computes the capped exponential retry delay for the n-th consecutive setup-class failure:
// 1*base, 2*base, 4*base, ..., capped at max(base, maxCap). Non-positive base returns 0.
func SetupDelay(base, maxCap time.Duration, fails int) time.Duration {
	if base <= 0 {
		return 0
	}
	if maxCap < base {
		maxCap = base
	}
	if fails < 1 {
		fails = 1
	}
	d := base
	for n := 1; n < fails; n++ {
		if d >= maxCap/2 {
			return maxCap
		}
		d *= 2
	}
	return min(d, maxCap)
}

type setupEntry struct {
	code    string
	machine string
	fails   int
	until   time.Time
}

// SetupTracker tracks in-memory per-conversation exponential backoff for setup-class relay failures.
// Callers synchronize access under their relay queue mutex.
type SetupTracker struct {
	entries map[string]setupEntry
}

// Record notes a setup-class failure for conversation conv on machine with setup code at now, advancing its
// consecutive count for the same code (or resetting to 1 when the code changes) and returning the new backoff delay.
func (t *SetupTracker) Record(conv, machine, code string, base, maxCap time.Duration, now time.Time) time.Duration {
	if t.entries == nil {
		t.entries = map[string]setupEntry{}
	}
	cur := t.entries[conv]
	if cur.code == code {
		cur.fails++
	} else {
		cur.code = code
		cur.fails = 1
	}
	if machine != "" {
		cur.machine = machine
	}
	delay := SetupDelay(base, maxCap, cur.fails)
	cur.until = now.Add(delay)
	t.entries[conv] = cur
	return delay
}

// Remaining returns how much setup-failure backoff remains for conv at now (0 when eligible or untracked).
func (t *SetupTracker) Remaining(conv string, now time.Time) time.Duration {
	e, ok := t.entries[conv]
	if !ok || e.until.IsZero() {
		return 0
	}
	if d := e.until.Sub(now); d > 0 {
		return d
	}
	return 0
}

// Fails returns the consecutive setup-failure count currently tracked for conv.
func (t *SetupTracker) Fails(conv string) int { return t.entries[conv].fails }

// Code returns the active setup failure code tracked for conv, or "".
func (t *SetupTracker) Code(conv string) string { return t.entries[conv].code }

// Machine returns the machine ID recorded for conv's active setup failure, or "".
func (t *SetupTracker) Machine(conv string) string { return t.entries[conv].machine }

// Len returns how many conversations currently have tracked setup-failure backoff state.
func (t *SetupTracker) Len() int { return len(t.entries) }

// Clear removes setup-failure backoff state for conv and reports whether an entry existed.
func (t *SetupTracker) Clear(conv string) bool {
	if _, ok := t.entries[conv]; !ok {
		return false
	}
	delete(t.entries, conv)
	return true
}

// Conversations returns the sorted list of conversation IDs with tracked setup-failure state.
func (t *SetupTracker) Conversations() []string {
	if len(t.entries) == 0 {
		return nil
	}
	out := make([]string, 0, len(t.entries))
	for conv := range t.entries {
		out = append(out, conv)
	}
	slices.Sort(out)
	return out
}

// ClearMatching removes tracked setup-failure entries for which match(conv, machine) is true and returns
// the sorted conversation IDs cleared along with their recorded machine IDs (parallel slice).
func (t *SetupTracker) ClearMatching(match func(conv, machine string) bool) (convs, machines []string) {
	if len(t.entries) == 0 {
		return nil, nil
	}
	for conv := range t.entries {
		if match(conv, t.entries[conv].machine) {
			convs = append(convs, conv)
		}
	}
	slices.Sort(convs)
	machines = make([]string, len(convs))
	for i, conv := range convs {
		machines[i] = t.entries[conv].machine
		delete(t.entries, conv)
	}
	return convs, machines
}

// SetupNoticeRecorded reports whether the owner has already been notified for (conv, code).
func SetupNoticeRecorded(notified map[string][]string, conv, code string) bool {
	return code != "" && slices.Contains(notified[conv], code)
}

// MarkSetupNotice records that the owner has been notified for (conv, code), returning the updated map and
// whether a new entry was added.
func MarkSetupNotice(notified map[string][]string, conv, code string) (map[string][]string, bool) {
	if conv == "" || code == "" || slices.Contains(notified[conv], code) {
		return notified, false
	}
	next := maps.Clone(notified)
	if next == nil {
		next = map[string][]string{}
	}
	next[conv] = append(slices.Clone(next[conv]), code)
	return next, true
}

// ClearSetupNotice removes all recorded setup notices for conv (e.g. after a successful delivery or launcher pick change).
func ClearSetupNotice(notified map[string][]string, conv string) (map[string][]string, bool) {
	if conv == "" || len(notified[conv]) == 0 {
		return notified, false
	}
	next := maps.Clone(notified)
	delete(next, conv)
	if len(next) == 0 {
		return nil, true
	}
	return next, true
}

// ExtractMissingLauncher extracts the missing launcher name from err (preferring rpc.Error.Data.launcher,
// then common shell/start error patterns, and finally "Claude Code" for claude_missing).
func ExtractMissingLauncher(err error, code string) string {
	var re *rpc.Error
	if errors.As(err, &re) && len(re.Data) > 0 {
		var d struct {
			Launcher string `json:"launcher"`
		}
		if json.Unmarshal(re.Data, &d) == nil {
			if l := strings.TrimSpace(d.Launcher); l != "" {
				return l
			}
		}
	}
	if err != nil {
		msg := err.Error()
		if idx := strings.Index(msg, "command not found:"); idx >= 0 {
			rest := strings.TrimSpace(msg[idx+len("command not found:"):])
			if fields := strings.Fields(rest); len(fields) > 0 {
				return strings.TrimRight(fields[0], ",.;)")
			}
		}
		if idx := strings.Index(msg, ": command not found"); idx > 0 {
			prefix := strings.TrimSpace(msg[:idx])
			if sep := strings.LastIndexAny(prefix, ": \t\n"); sep >= 0 {
				prefix = strings.TrimSpace(prefix[sep+1:])
			}
			if prefix != "" {
				return prefix
			}
		}
		if idx := strings.Index(msg, " did not start"); idx > 0 {
			cand := strings.TrimSpace(msg[:idx])
			if sep := strings.LastIndex(cand, ": "); sep >= 0 {
				cand = strings.TrimSpace(cand[sep+2:])
			}
			if cand != "" && !strings.ContainsAny(cand, " \t\n") {
				return cand
			}
		}
		if idx := strings.Index(msg, "launcher "); idx >= 0 {
			rest := msg[idx+len("launcher "):]
			if end := strings.Index(rest, " is not on "); end > 0 {
				if cand := strings.TrimSpace(rest[:end]); cand != "" {
					return cand
				}
			}
		}
	}
	if code == proto.CodeClaudeMissing {
		return "Claude Code"
	}
	return ""
}

// SetupHeldNotice builds the one-time owner notification telling the owner that messages to convName are held
// until its launcher or setup is fixed, naming the conversation and missing launcher when known.
func SetupHeldNotice(lang i18n.Lang, machine, conv, convName, code, launcher string) assistantwire.Notification {
	title := i18n.T(lang, "assistant-conversations.relay_setup_held_title")
	body := i18n.T(lang, "assistant-conversations.relay_setup_held_generic", i18n.Args{"conversation": convName})
	if strings.TrimSpace(launcher) != "" {
		body = i18n.T(lang, "assistant-conversations.relay_setup_held_launcher", i18n.Args{
			"conversation": convName,
			"launcher":     strings.TrimSpace(launcher),
		})
	}
	sum := sha256.Sum256([]byte(conv + "\x00" + code))
	return assistantwire.Notification{
		ID:         "relay_setup_" + hex.EncodeToString(sum[:8]),
		DeviceID:   machine,
		SessionID:  conv,
		RelatedKey: "relay.setup." + conv + "." + code,
		Level:      assistantwire.LevelP1,
		Title:      title,
		Body:       body,
	}
}
