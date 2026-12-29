package exttest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// sentTargetKeys is the most keys of a sent.record target the hub keeps.
const sentTargetKeys = 20

const (
	managedSecretMost    = 16 << 10
	storageKeyMost       = 128
	recordCollectionMost = 64
)

// hub is the hub's side of the protocol, enough to check a program: it calls, and answers the program's calls to
// the hub as the real one would: it refuses what the manifest does not let the program ask (refuses), keeps a
// connector's secrets in memory, a channel's messages and the sends recorded, answers what answers says, refuses a call
// of the connector, channel or knowledge-base namespace it does not know, and answers another extension point's with {}. What the
// program sends that the schemas describe (wire.Calls) is held to them; what does not hold is in problems.
type hub struct {
	run     Run
	wmu     sync.Mutex
	next    atomic.Int64
	mu      sync.Mutex
	pending map[string]chan frame
	closed  chan struct{}

	manifest *wire.Manifest // what refuses goes by; nil refuses nothing
	config   json.RawMessage
	answers  map[string]func(params json.RawMessage) (any, error)
	secrets  map[string][]byte // by contribution
	events   []Event
	received []wire.ChannelReceiveParams
	sent     []wire.ConnectorSentRecordParams
	problems []string
}

// Event is one the program sent the hub.
type Event struct {
	Name   string
	Params json.RawMessage
}

type frame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Event  string          `json:"event,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ext.Error      `json:"error,omitempty"`
}

func newHub(run Run) *hub {
	return &hub{run: run, pending: map[string]chan frame{}, closed: make(chan struct{}),
		answers: map[string]func(json.RawMessage) (any, error){}, secrets: map[string][]byte{}}
}

func (h *hub) serve(ctx context.Context) {
	defer close(h.closed)
	sc := bufio.NewScanner(h.run.FromProgram)
	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
	for sc.Scan() {
		var f frame
		if json.Unmarshal(sc.Bytes(), &f) != nil {
			continue
		}
		switch {
		case f.Method != "":
			if f.ID == "" {
				continue
			}
			go h.answer(f)
		case f.Event != "":
			h.mu.Lock()
			h.events = append(h.events, Event{f.Event, append(json.RawMessage(nil), f.Params...)})
			h.mu.Unlock()
			if _, ok := wire.Calls[f.Event]; ok {
				h.holds(f.Event, wire.ValidateParams(f.Event, f.Params))
			}
		case f.ID != "" && (f.Result != nil || f.Error != nil):
			h.mu.Lock()
			ch := h.pending[f.ID]
			delete(h.pending, f.ID)
			h.mu.Unlock()
			if ch != nil {
				ch <- f
			}
		}
	}
}

func wireError(err error) *ext.Error {
	var e *ext.Error
	if errors.As(err, &e) {
		return e
	}
	var c ext.Coded
	if errors.As(err, &c) {
		code, data := c.WireError()
		return &ext.Error{Message: c.Error(), Code: code, Data: data}
	}
	return &ext.Error{Message: err.Error()}
}

// answer answers one of the program's calls.
func (h *hub) answer(f frame) {
	if _, ok := wire.Calls[f.Method]; ok {
		h.holds(f.Method, wire.ValidateParams(f.Method, f.Params))
	}
	res, err := h.result(f.Method, f.Params)
	out := frame{ID: f.ID}
	if err != nil {
		out.Error = wireError(err)
	} else {
		b, merr := json.Marshal(res)
		if merr != nil {
			b = json.RawMessage("{}")
		}
		out.Result = b
	}
	_ = h.write(out)
}

func (h *hub) result(method string, params json.RawMessage) (any, error) {
	h.mu.Lock()
	f := h.answers[method]
	m, config := h.manifest, h.config
	h.mu.Unlock()
	call, described := wire.Calls[method]
	ns, _, _ := strings.Cut(method, ".")
	if !described || call.From != "program" {
		if ns == ext.ConnectorNamespace || ns == ext.ChannelNamespace || ns == "kb" {
			return nil, ext.UnknownMethod(method)
		}
		if err := refuses(m, config, method, params); err != nil {
			return nil, err
		}
		if f != nil {
			return f(params)
		}
		return struct{}{}, nil // another extension point's: the test answers it with Answer
	}
	// What the real hub refuses before it answers: another extension's contribution, a scope not granted.
	if err := refuses(m, config, method, params); err != nil {
		return nil, err
	}
	res, err := h.answerOf(f, method, params)
	if err == nil {
		raw, merr := json.Marshal(res)
		if merr == nil {
			h.holds(method+" (the host's answer)", wire.ValidateResult(method, raw))
		}
	}
	return res, err
}

// answerOf is the test's answer (Answer, which replaces the host's own), else the host's own: a connector's secrets in memory, a channel's
// messages kept, and for what needs a hub's data (the knowledge base, a computer's token) the error a hub without
// it answers.
func (h *hub) answerOf(f func(json.RawMessage) (any, error), method string, params json.RawMessage) (any, error) {
	if f != nil {
		return f(params)
	}
	c := ext.Contribution(params)
	switch method {
	case ext.ChannelNamespace + ".receive":
		var p wire.ChannelReceiveParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		h.mu.Lock()
		h.received = append(h.received, p)
		h.mu.Unlock()
	case ext.ChannelNamespace + ".press": // nothing asked here: a test answers it with Host.Answer
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusOver, Text: "exttest: no question here"}, nil
	case ext.SentNamespace + ".record":
		var p wire.ConnectorSentRecordParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		// As the hub keeps it: 20 keys of the target at most, in key order. (The ledger being down, no_database, is
		// Host.Answer's to simulate.)
		if len(p.Target) > sentTargetKeys {
			keys := make([]string, 0, len(p.Target))
			for k := range p.Target {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys[sentTargetKeys:] {
				delete(p.Target, k)
			}
		}
		h.mu.Lock()
		h.sent = append(h.sent, p)
		h.mu.Unlock()
	case ext.ConnectorNamespace + ".secrets.load":
		h.mu.Lock()
		defer h.mu.Unlock()
		if data, ok := h.secrets[c]; ok {
			return wire.ConnectorSecret{Data: base64.StdEncoding.EncodeToString(data)}, nil
		}
		return wire.ConnectorSecret{}, nil
	case ext.ConnectorNamespace + ".secrets.save":
		var p wire.ConnectorSecretSaveParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		data, err := base64.StdEncoding.DecodeString(p.Data)
		if err != nil {
			return nil, err
		}
		h.mu.Lock()
		h.secrets[c] = data
		h.mu.Unlock()
	case ext.ConnectorNamespace + ".secrets.delete":
		h.mu.Lock()
		delete(h.secrets, c)
		h.mu.Unlock()
	case "style.current": // empty revision-0 set before any save; a test overrides with Host.Answer
		return defaultStyleCurrent(params)
	case "style.resolve": // no-card resolution for the empty revision-0 set; a test overrides with Host.Answer
		return defaultStyleResolve(params)
	}
	switch {
	case method == "review.run":
		return nil, &ext.Error{Code: "review_unavailable", Message: "exttest: no reviewer here (answer it with Host.Answer)"}
	case method == "machines.usage_snapshot":
		return nil, &ext.Error{Code: "usage_unavailable", Message: "exttest: no local usage here (answer it with Host.Answer)"}
	case method == "nodes.call":
		return nil, &ext.Error{Code: wire.NodesErrorCodeOffline, Message: "exttest: computer is offline (answer nodes.call with Host.Answer)"}
	case strings.HasPrefix(method, "kb."):
		return nil, &ext.Error{Code: wire.KBErrorCodeKbUnavailable, Message: "exttest: no knowledge base here (answer " + method + " with Host.Answer)"}
	case method == ext.ConnectorNamespace+".credentials.gh_token":
		return nil, &ext.Error{Code: wire.ConnectorErrorCodeNoMachine, Message: "exttest: no computer here (answer it with Host.Answer)"}
	case strings.HasPrefix(method, ext.ConnectorNamespace+".posts.") || method == ext.ConnectorNamespace+".archive.chats":
		return nil, &ext.Error{Message: "exttest: no knowledge base here (answer " + method + " with Host.Answer)"}
	}
	return struct{}{}, nil
}

func decodeStrictStyleParams(method string, params json.RawMessage, out any) error {
	raw := bytes.TrimSpace(params)
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return &ext.Error{Code: "invalid_params", Message: method + ": " + err.Error()}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return &ext.Error{Code: "invalid_params", Message: method + ": params hold more than one value"}
	}
	return nil
}

func defaultStyleCurrent(params json.RawMessage) (any, error) {
	var q wire.StyleCurrentQuery
	if err := decodeStrictStyleParams("style.current", params, &q); err != nil {
		return nil, err
	}
	if q.Revision < 0 {
		return nil, &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "revision must not be negative"}
	}
	if q.Revision > 0 {
		return nil, &ext.Error{
			Code:    wire.StyleErrorCodeNotFound,
			Message: fmt.Sprintf("exttest: no tone card revision %d (answer style.current with Host.Answer)", q.Revision),
		}
	}
	return wire.StyleSet{
		Revision: 0,
		Cards:    []wire.StyleCard{},
		Bindings: []wire.StyleBinding{},
	}, nil
}

func defaultStyleResolve(params json.RawMessage) (any, error) {
	var p wire.StylePlace
	if err := decodeStrictStyleParams("style.resolve", params, &p); err != nil {
		return nil, err
	}
	switch {
	case !p.Surface.Valid():
		return nil, &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "unknown surface " + strconv.Quote(string(p.Surface))}
	case p.Audience != "" && !p.Audience.Valid():
		return nil, &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "unknown audience " + strconv.Quote(string(p.Audience))}
	case p.Setting != "" && !p.Setting.Valid():
		return nil, &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "unknown setting " + strconv.Quote(string(p.Setting))}
	case p.Lang != "" && !p.Lang.Valid():
		return nil, &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "unknown lang " + strconv.Quote(string(p.Lang))}
	case p.Signals != nil && p.Signals.Chat != "" && !p.Signals.Chat.Valid():
		return nil, &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "unknown chat " + strconv.Quote(string(p.Signals.Chat))}
	case p.Signals != nil && p.Signals.Reach != "" && !p.Signals.Reach.Valid():
		return nil, &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "unknown reach " + strconv.Quote(string(p.Signals.Reach))}
	case p.Signals != nil && ((p.Signals.Members != nil && *p.Signals.Members < 0) || (p.Signals.OwnerDays != nil && *p.Signals.OwnerDays < 0)):
		return nil, &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "members and owner_days must be zero or more"}
	}
	speaker := wire.StyleSpeakerPersonaToOwner
	switch p.Surface {
	case wire.StyleSurfaceInboxDraft, wire.StyleSurfaceToneAdapt, wire.StyleSurfaceChannelReply:
		speaker = wire.StyleSpeakerAsOwner
	}
	var setting wire.StyleSetting
	switch p.Audience {
	case wire.StyleAudienceOwner, wire.StyleAudienceAgent:
	case wire.StyleAudienceContact, wire.StyleAudienceGroup:
		if p.Setting != "" {
			setting = p.Setting
		} else {
			setting = deriveStyleSetting(p.Signals)
		}
	default:
		setting = p.Setting
	}
	return wire.StyleResolution{
		Revision: 0,
		Surface:  string(p.Surface),
		Speaker:  string(speaker),
		Audience: p.Audience,
		Setting:  setting,
		Level:    wire.StyleLevelNone,
	}, nil
}

func deriveStyleSetting(sig *wire.StyleSignals) wire.StyleSetting {
	if sig == nil ||
		sig.Chat == wire.StyleChatShapeAnnouncement ||
		sig.Chat == wire.StyleChatShapeBroadcast ||
		sig.Reach != wire.StyleReachInternal ||
		sig.Chat == "" {
		return wire.StyleSettingPublicProfessional
	}
	if (sig.Chat == wire.StyleChatShapeGroup || sig.Chat == wire.StyleChatShapeTopic) &&
		(sig.Members == nil || *sig.Members < 0 || *sig.Members > 10) {
		return wire.StyleSettingLargeGroup
	}
	if sig.OwnerDays != nil && *sig.OwnerDays >= 3 && *sig.OwnerDays <= 30 {
		return wire.StyleSettingFamiliar
	}
	return wire.StyleSettingLargeGroup
}

// refuses is the real hub's default-deny refusal of a program's call, or nil: undeclared hub scopes (named-only or
// legacy full-hub according to the host's InEveryScope rules), undeclared managed secrets or storage keys/collections/
// queues/blobs, missing launcher_keys/usage_gateways/gh_login flags, missing node or host_integrations declarations,
// another extension's connector or channel (no_contribution), missing connector capabilities (no_capability), or
// malformed scope-bearing parameters (invalid_params / unsupported).
func refuses(m *wire.Manifest, config json.RawMessage, method string, params json.RawMessage) error {
	if m == nil {
		return nil
	}
	var perms wire.Permissions
	var connectors []wire.ConnectorItem
	var channels []wire.ChannelItem
	if m.Permissions != nil {
		perms = *m.Permissions
	}
	if m.Contributes != nil {
		connectors, channels = m.Contributes.Connectors, m.Contributes.Channel
	}
	// hub_api is the legacy full grant only when no explicit permissions.hub scopes are declared (the hub's FullHub).
	fullHub := perms.HubAPI && len(perms.Hub) == 0
	hasScope := func(scope string, legacyAllowed bool) bool {
		return (legacyAllowed && fullHub) || slices.Contains(perms.Hub, scope)
	}
	denied := func(scope string) error {
		data, _ := json.Marshal(map[string]string{"scope": scope})
		return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": requires " + scope, Data: data}
	}
	c := ext.Contribution(params)
	switch ns, rest, _ := strings.Cut(method, "."); ns {
	case "secrets":
		switch rest {
		case "get", "put", "delete", "list":
			if perms.Secrets == nil || len(perms.Secrets.Keys) == 0 {
				return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": requires permissions.secrets"}
			}
			var input wire.SecretsPutParams
			if json.Unmarshal(params, &input) != nil || (rest == "put" && len(input.Value) > managedSecretMost) {
				return &ext.Error{Code: "invalid_params", Message: method + ": invalid params"}
			}
			if rest != "list" && !secretsAllows(perms.Secrets, input.Key) {
				return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": key is not declared in permissions.secrets"}
			}
		}
	case "storage":
		return refusesStorage(perms.Storage, method, rest, params)
	case "browser":
		if (rest == "machines" || rest == "run") && !hasScope("browser.run", false) {
			return denied("browser.run")
		}
	case "appointments":
		var scope string
		switch rest {
		case "availability":
			scope = "appointments.read"
		case "book", "cancel", "finish":
			scope = "appointments.manage"
		case "ring", "status":
			scope = "appointments.call"
		}
		if scope != "" && !hasScope(scope, false) {
			return denied(scope)
		}
	case "device":
		if rest == "relay.devices" || rest == "relay.call" || rest == "relay.cancel" {
			var target struct {
				Channel string `json:"channel"`
			}
			if len(bytes.TrimSpace(params)) == 0 {
				return &ext.Error{Code: "invalid_params", Message: method + ": params must be a JSON object with channel"}
			}
			if err := json.Unmarshal(params, &target); err != nil {
				return &ext.Error{Code: "invalid_params", Message: method + ": " + err.Error()}
			}
			if !validExtensionID(target.Channel) {
				return &ext.Error{Code: "invalid_params", Message: method + ": invalid channel"}
			}
			scope := "device.relay:" + target.Channel
			if !hasScope(scope, false) {
				return denied(scope)
			}
		}
	case "model":
		if rest == "complete" && !hasScope("models", false) {
			return denied("models")
		}
	case "style":
		switch rest {
		case "resolve":
			if !hasScope("style.read", true) {
				return denied("style.read")
			}
		case "current":
			if !hasScope("style.read", false) {
				return denied("style.read")
			}
		case "propose", "proposal":
			if !hasScope("style.write", false) {
				return denied("style.write")
			}
		}
	case "transcription":
		switch rest {
		case "start", "audio", "finish", "cancel":
			if !hasScope("transcription", false) {
				return denied("transcription")
			}
		}
	case "review":
		var request wire.ReviewRunParams
		if rest != "run" || len(params) > 64<<10 || wire.ValidateParams(method, params) != nil || json.Unmarshal(params, &request) != nil || len(request.Instructions) > 8192 || strings.TrimSpace(request.Instructions) == "" {
			return &ext.Error{Code: "invalid_params", Message: "invalid review request"}
		}
		if !hasScope("review.run", false) {
			return denied("review.run")
		}
	case "machines":
		switch rest {
		case "usage_snapshot":
			var request wire.MachineUsageParams
			if len(params) > 256 || wire.ValidateParams(method, params) != nil || json.Unmarshal(params, &request) != nil {
				return &ext.Error{Code: "invalid_params", Message: "invalid machine usage request"}
			}
			var settings struct {
				Machine wire.UsageMachineID `json:"usage_machine"`
			}
			if !hasScope("machines.usage.read", false) || json.Unmarshal(config, &settings) != nil || settings.Machine != request.MachineID {
				return denied("machines.usage.read")
			}
		case "pair_link":
			if !hasScope("machines.pair", false) {
				return denied("machines.pair")
			}
		case "status":
			if !hasScope("machines.read", true) && !hasScope("machines.pair", false) {
				return denied("machines.read")
			}
		case "exec":
			if !hasScope("machines.exec", false) {
				return denied("machines.exec")
			}
		}
	case "activity":
		var request wire.ActivityReadParams
		if rest != "read" || json.Unmarshal(params, &request) != nil || !request.Selector.Valid() {
			return &ext.Error{Code: "invalid_params", Message: "invalid activity request"}
		}
		if scope := "activity.read:" + string(request.Selector); !hasScope(scope, false) {
			return denied(scope)
		}
	case "kb":
		switch rest {
		case "import_checkpoint":
			if !hasScope("kb.import_status", false) {
				return denied("kb.import_status")
			}
		case "sent_markers":
			if !hasScope("kb.import_status", false) {
				return denied("kb.import_status")
			}
			if !hasScope("sent.read", false) {
				return denied("sent.read")
			}
		default:
			scope := "kb.read"
			legacyAllowed := true
			switch rest {
			case "update", "put_recording", "put_doc":
				scope = "kb.write"
			case "put_speaker_turns", "read_recording_audio", "ack_recording_audio", "regenerate_recap":
				// These scopes have the same name as their RPC and are never implied by the legacy grant.
				scope, legacyAllowed = method, false
			}
			if !hasScope(scope, legacyAllowed) {
				return denied(scope)
			}
		}
	case "assistant":
		switch rest {
		case "conversations", "messages", "session_places":
			if !hasScope("assistant.read", true) {
				return denied("assistant.read")
			}
		case "memory":
			if !hasScope("assistant.memory.read", true) {
				return denied("assistant.memory.read")
			}
		case "entries.list", "rulebooks.list", "memory_deliveries.list":
			if !hasScope("assistant.entries.read", true) {
				return denied("assistant.entries.read")
			}
		case "entries.write", "entries.withdraw":
			if !hasScope("assistant.entries.write", false) {
				return denied("assistant.entries.write")
			}
		case "event":
			if !hasScope("assistant.events", true) {
				return denied("assistant.events")
			}
		}
	case "gateway":
		if (rest == "launchers" || rest == "open") && !perms.LauncherKeys {
			return denied("launcher_keys")
		}
	case "usage":
		if rest == "gateway_accounts" && !perms.UsageGateways {
			return denied("usage_gateways")
		}
	case "cli":
		if rest == "call" && len(m.HostIntegrations) != 1 {
			return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "host CLI: no declared integration"}
		}
	case "nodes":
		if rest == "call" {
			var p wire.NodesCallParams
			if json.Unmarshal(params, &p) != nil || p.Machine == "" || p.Method == "" {
				return &ext.Error{Code: wire.ErrorCodeUnsupported, Message: "nodes.call: machine and method"}
			}
			if !hasNodeProgram(m) {
				return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "nodes.call: the plugin has no program on computers"}
			}
		}
	case ext.SentNamespace:
		// Only a connector of its own that declares sends_as_user (the hub's registry check), with a target that is an
		// object and a text (which may be empty).
		if !slices.ContainsFunc(connectors, func(it wire.ConnectorItem) bool { return it.ID == c && it.SendsAsUser }) {
			return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": " + c + " is not a connector that declares sends_as_user"}
		}
		var p struct {
			Target map[string]json.RawMessage `json:"target"`
			Text   *string                    `json:"text"`
		}
		if err := json.Unmarshal(params, &p); err != nil || p.Target == nil || p.Text == nil {
			return &ext.Error{Code: "invalid_params", Message: method + ": target (an object) and text are required"}
		}
	case ext.ChannelNamespace:
		if c == "" && len(channels) == 1 {
			return nil
		}
		if !slices.ContainsFunc(channels, func(it wire.ChannelItem) bool { return it.ID == c }) {
			return ext.NoContribution(c)
		}
	case ext.ConnectorNamespace:
		i := slices.IndexFunc(connectors, func(it wire.ConnectorItem) bool { return it.ID == c })
		if i < 0 && len(connectors) == 1 {
			i = 0 // the hub routes an extension's call to its only connector, whatever it names
		}
		if i < 0 {
			return ext.NoContribution(c)
		}
		switch {
		case rest == "credentials.gh_token" && !perms.GhLogin:
			return denied("gh_login")
		case rest == "items.put" && !slices.Contains(connectors[i].Capabilities, wire.ConnectorCapabilityItems):
			return &ext.Error{Code: wire.ErrorCodeNoCapability, Message: c + " does not declare items"}
		case (strings.HasPrefix(rest, "posts.") || rest == "archive.chats") &&
			!slices.Contains(connectors[i].Capabilities, wire.ConnectorCapabilityArchive):
			return &ext.Error{Code: wire.ErrorCodeNoCapability, Message: c + " does not declare an archive"}
		}
	}
	return nil
}

// hasNodeProgram reports whether m declares a packaged program on computers, matching the hub's
// Manifest.NodeProgram() != nil (m.Node != nil and command is not the built-in sentinel "builtin").
func hasNodeProgram(m *wire.Manifest) bool {
	if m == nil || m.Node == nil {
		return false
	}
	var cmd string
	if json.Unmarshal(m.Node.Command, &cmd) == nil && cmd == "builtin" {
		return false
	}
	return true
}

func refusesStorage(grant *wire.StoragePermission, method, rest string, params json.RawMessage) error {
	switch rest {
	case "request", "get", "list", "transaction",
		"queue.list", "queue.enqueue", "queue.claim", "queue.renew", "queue.ack", "queue.forget", "queue.retry",
		"blob.create", "blob.write", "blob.finish", "blob.delete", "blob.read",
		"records.get", "records.scan", "records.commit":
	default:
		return nil
	}
	if grant == nil {
		return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": requires permissions.storage"}
	}
	switch rest {
	case "request", "list":
		return nil
	case "get":
		var in wire.StorageKeyParams
		if json.Unmarshal(params, &in) != nil {
			return &ext.Error{Code: "invalid_params", Message: method + ": invalid params"}
		}
		if !storageAllowsKey(grant, in.Key) {
			return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": key is not declared in permissions.storage"}
		}
	case "transaction":
		var in wire.StorageTransactionParams
		if json.Unmarshal(params, &in) != nil {
			return &ext.Error{Code: "invalid_params", Message: method + ": invalid params"}
		}
		for _, op := range in.Operations {
			if !storageAllowsKey(grant, op.Key) {
				return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": key is not declared in permissions.storage"}
			}
			if (op.Kind == "enqueue" || op.Kind == "ack") && !grant.Queues {
				return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": requires permissions.storage.queues"}
			}
		}
	case "queue.list", "queue.enqueue", "queue.claim", "queue.renew", "queue.ack", "queue.forget", "queue.retry":
		if !grant.Queues {
			return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": requires permissions.storage.queues"}
		}
		var in wire.StorageKeyParams
		if json.Unmarshal(params, &in) != nil {
			return &ext.Error{Code: "invalid_params", Message: method + ": invalid params"}
		}
		if !storageAllowsKey(grant, in.Key) {
			return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": key is not declared in permissions.storage"}
		}
	case "blob.create", "blob.write", "blob.finish", "blob.delete", "blob.read":
		if !grant.Blobs {
			return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": requires permissions.storage.blobs"}
		}
		var in wire.StorageKeyParams
		if json.Unmarshal(params, &in) != nil {
			return &ext.Error{Code: "invalid_params", Message: method + ": invalid params"}
		}
		if !storageAllowsKey(grant, in.Key) {
			return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": key is not declared in permissions.storage"}
		}
	case "records.get":
		var in wire.RecordsGetParams
		if json.Unmarshal(params, &in) != nil {
			return &ext.Error{Code: "invalid_params", Message: method + ": invalid params"}
		}
		if !storageAllowsRecord(grant, in.Collection) {
			return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": collection is not declared in permissions.storage.records"}
		}
	case "records.scan":
		var in wire.RecordsScanParams
		if json.Unmarshal(params, &in) != nil {
			return &ext.Error{Code: "invalid_params", Message: method + ": invalid params"}
		}
		if !storageAllowsRecord(grant, in.Collection) {
			return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": collection is not declared in permissions.storage.records"}
		}
	case "records.commit":
		var in wire.RecordsCommitParams
		if json.Unmarshal(params, &in) != nil {
			return &ext.Error{Code: "invalid_params", Message: method + ": invalid params"}
		}
		for _, op := range in.Ops {
			if !storageAllowsRecord(grant, op.Collection) {
				return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": collection is not declared in permissions.storage.records"}
			}
		}
		for _, guard := range in.Guards {
			if !storageAllowsRecord(grant, guard.Collection) {
				return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: method + ": collection is not declared in permissions.storage.records"}
			}
		}
	}
	return nil
}

func validExtensionID(id string) bool {
	if len(id) < 1 || len(id) > 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func validStorageKey(key string) bool {
	if key == "" || len(key) > storageKeyMost || strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") {
		return false
	}
	for _, part := range strings.Split(key, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	for _, c := range key {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' && c != '/' {
			return false
		}
	}
	return true
}

func storagePrefix(pattern string) (string, bool) {
	prefix, ok := strings.CutSuffix(pattern, "*")
	if !ok || prefix == "" || len(pattern) > storageKeyMost || strings.Contains(prefix, "*") {
		return "", false
	}
	if !validStorageKey(strings.TrimSuffix(prefix, "/")) {
		return "", false
	}
	return prefix, true
}

func secretsAllows(grant *wire.SecretsPermission, key string) bool {
	return grant != nil && validStorageKey(key) && slices.Contains(grant.Keys, key)
}

func storageAllowsKey(grant *wire.StoragePermission, key string) bool {
	if grant == nil || !validStorageKey(key) {
		return false
	}
	if slices.Contains(grant.Keys, key) {
		return true
	}
	for _, pattern := range grant.Patterns {
		if prefix, ok := storagePrefix(pattern); ok && strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func validRecordCollection(s string) bool {
	if len(s) < 1 || len(s) > recordCollectionMost || !(s[0] >= 'a' && s[0] <= 'z') {
		return false
	}
	for i := 1; i < len(s); i++ {
		ch := s[i]
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '.' && ch != '_' && ch != '-' {
			return false
		}
	}
	return true
}

func storageAllowsRecord(grant *wire.StoragePermission, collection string) bool {
	return grant != nil && validRecordCollection(collection) && slices.Contains(grant.Records, collection)
}

// holds notes a message that does not hold to its schema.
func (h *hub) holds(what string, err error) {
	if err == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.problems = append(h.problems, fmt.Sprintf("%s: does not hold to schema/extension: %v", what, err))
}

func (h *hub) takeProblems() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.problems
	h.problems = nil
	return p
}

func (h *hub) write(f frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	h.wmu.Lock()
	defer h.wmu.Unlock()
	_, err = h.run.ToProgram.Write(append(b, '\n'))
	return err
}

// notify sends the program an event (event.kb.changed…).
func (h *hub) notify(event string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return h.write(frame{Event: event, Params: raw})
}

func (h *hub) call(ctx context.Context, method string, params, out any) error {
	id := fmt.Sprintf("h%d", h.next.Add(1))
	ch := make(chan frame, 1)
	h.mu.Lock()
	h.pending[id] = ch
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.pending, id)
		h.mu.Unlock()
	}()
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	if err := h.write(frame{ID: id, Method: method, Params: raw}); err != nil {
		return err
	}
	select {
	case f := <-ch:
		if f.Error != nil {
			return f.Error
		}
		if out != nil && len(f.Result) > 0 {
			return json.Unmarshal(f.Result, out)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%s: no answer: %w", method, ctx.Err())
	case <-h.closed:
		return fmt.Errorf("%s: the program closed its stdout", method)
	}
}
