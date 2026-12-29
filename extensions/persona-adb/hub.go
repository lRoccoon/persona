package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	minConfigTimeoutSeconds     = 5
	defaultConfigTimeoutSeconds = 30
	maxConfigTimeoutSeconds     = 120
)

// hubConfig is the manifest configuration subset.
type hubConfig struct {
	Machines              []string `json:"machines"`
	ADBPath               string   `json:"adb_path"`
	RequireConfirmation   *bool    `json:"require_confirmation"`
	AllowedSerials        []string `json:"allowed_serials"`
	CommandTimeoutSeconds int      `json:"command_timeout_seconds"`
}

func (c hubConfig) confirmationRequired() bool {
	return c.RequireConfirmation == nil || *c.RequireConfirmation
}

func (c hubConfig) machine() string {
	if len(c.Machines) > 0 {
		return strings.TrimSpace(c.Machines[0])
	}
	return ""
}

func (c hubConfig) timeoutS() int {
	if c.CommandTimeoutSeconds <= 0 {
		return defaultConfigTimeoutSeconds
	}
	if c.CommandTimeoutSeconds < minConfigTimeoutSeconds {
		return minConfigTimeoutSeconds
	}
	if c.CommandTimeoutSeconds > maxConfigTimeoutSeconds {
		return maxConfigTimeoutSeconds
	}
	return c.CommandTimeoutSeconds
}

func (c hubConfig) allowedSerials() []string {
	var out []string
	for _, s := range c.AllowedSerials {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// hubApp holds the hub-side runtime state.
// Lock order: mu is never held while acquiring leases.mu, ledger.mu, audit.mu,
// or performing RPC/filesystem I/O.
type hubApp struct {
	mu            sync.RWMutex
	cfg           hubConfig
	hub           *ext.Hub
	audit         *auditLog
	leases        *leaseTable
	ledger        *writeLedger
	dataDir       string
	fallbackDir   string
	renewEvery    time.Duration
	actionTimeout time.Duration
	started       time.Time
	fileSeq       atomic.Uint64
}

func hubProgram() ext.Program {
	app := &hubApp{
		leases:  newLeaseTable(),
		ledger:  newWriteLedger(maxCompletedWriteIDs),
		started: time.Now(),
	}
	return ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			var cfg hubConfig
			var dataDir string
			if in != nil {
				if err := in.Config(&cfg); err != nil {
					return nil, err
				}
				dataDir = in.Info().DataDir
			}
			app.mu.Lock()
			app.cfg = cfg
			app.hub = hub
			app.dataDir = dataDir
			app.audit = newAuditLog(dataDir)
			if app.leases == nil {
				app.leases = newLeaseTable()
			}
			if app.ledger == nil {
				app.ledger = newWriteLedger(maxCompletedWriteIDs)
			}
			app.mu.Unlock()
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			"connector": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				return app.handleConnector(ctx, method, params)
			},
		},
	}
}

func (a *hubApp) snapshot() (hubConfig, *ext.Hub, *auditLog) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	cfg := a.cfg
	if len(cfg.Machines) > 0 {
		cfg.Machines = append([]string(nil), cfg.Machines...)
	}
	if len(cfg.AllowedSerials) > 0 {
		cfg.AllowedSerials = append([]string(nil), cfg.AllowedSerials...)
	}
	return cfg, a.hub, a.audit
}

func (a *hubApp) leaseTable() *leaseTable {
	a.mu.RLock()
	l := a.leases
	a.mu.RUnlock()
	if l != nil {
		return l
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.leases == nil {
		a.leases = newLeaseTable()
	}
	return a.leases
}

func (a *hubApp) writeLedger() *writeLedger {
	a.mu.RLock()
	w := a.ledger
	a.mu.RUnlock()
	if w != nil {
		return w
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ledger == nil {
		a.ledger = newWriteLedger(maxCompletedWriteIDs)
	}
	return a.ledger
}

func (a *hubApp) leaseRenewInterval() time.Duration {
	a.mu.RLock()
	d := a.renewEvery
	a.mu.RUnlock()
	if d > 0 {
		return d
	}
	return defaultLeaseRenew
}

func (a *hubApp) actionWriteTimeout() time.Duration {
	a.mu.RLock()
	d := a.actionTimeout
	a.mu.RUnlock()
	if d > 0 {
		return d
	}
	return defaultDetachedActionTimeout
}

type connectorEnvelope struct {
	Contribution   string          `json:"contribution"`
	Name           string          `json:"name"`
	Args           json.RawMessage `json:"args"`
	RequestID      string          `json:"request_id"`
	ConversationID string          `json:"conversation_id,omitempty"`
}

type toolListResult struct {
	Tools []tool `json:"tools"`
}

type toolCallResult struct {
	Text string `json:"text"`
}

type actionDescriptor struct {
	Name    string `json:"name"`
	Visible string `json:"visible"`
}

type describeActionResult struct {
	Action     actionDescriptor `json:"action"`
	Summary    string           `json:"summary"`
	Categories []string         `json:"categories"`
}

type doActionResult struct {
	Text      string `json:"text"`
	RequestID string `json:"request_id"`
}

type statusResult struct {
	OK             bool             `json:"ok"`
	Extension      string           `json:"extension"`
	Version        string           `json:"version"`
	Machine        string           `json:"machine"`
	Confirmation   bool             `json:"confirmation"`
	AllowedDevices []string         `json:"allowedDevices"`
	State          string           `json:"state"`
	Message        string           `json:"message,omitempty"`
	Devices        []adbwire.Device `json:"devices,omitempty"`
}

type nodeCallRequest struct {
	Machine string       `json:"machine"`
	Method  string       `json:"method"`
	Params  adbwire.Call `json:"params"`
}

func decodeObject(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("expected JSON object")
	}
	if err := adbwire.CheckStrictJSONObject(raw, adbwire.MaxRPCJSONBytes); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing tokens")
	}
	return nil
}

func (a *hubApp) handleConnector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch method {
	case "status":
		return a.status(ctx)
	case "tools.list":
		// With cards disabled the hub calls write tools directly through
		// tools.call, so they must be listed; otherwise only reads are listed
		// and writes are offered through actions.list + actions.do.
		cfg, _, _ := a.snapshot()
		if !cfg.confirmationRequired() {
			return toolListResult{Tools: allTools()}, nil
		}
		return toolListResult{Tools: readTools}, nil
	case "tools.call":
		var in connectorEnvelope
		if err := decodeObject(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		cfg, _, _ := a.snapshot()
		if isWriteTool(in.Name) && cfg.confirmationRequired() {
			return nil, fmt.Errorf("tool %s requires confirmation via actions.do while require_confirmation is enabled", in.Name)
		}
		text, err := a.callTool(ctx, in.Name, in.Args, false)
		if err != nil {
			return nil, err
		}
		return toolCallResult{Text: text}, nil
	case "actions.list":
		return toolListResult{Tools: actionTools}, nil
	case "actions.describe":
		var in connectorEnvelope
		if err := decodeObject(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		return a.describeAction(ctx, in.Name, in.Args)
	case "actions.do":
		var in connectorEnvelope
		if err := decodeObject(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		reqID := strings.TrimSpace(in.RequestID)
		if reqID == "" {
			return nil, errors.New("actions.do needs a nonempty request_id")
		}
		return a.doAction(ctx, reqID, in.Name, in.Args)
	default:
		return nil, ext.UnknownMethod("connector." + method)
	}
}

func (a *hubApp) status(ctx context.Context) (statusResult, error) {
	if err := ctx.Err(); err != nil {
		return statusResult{}, err
	}
	cfg, _, _ := a.snapshot()
	st := statusResult{
		OK:             true,
		Extension:      about.ID,
		Version:        about.Version,
		Machine:        cfg.machine(),
		Confirmation:   cfg.confirmationRequired(),
		AllowedDevices: cfg.AllowedSerials,
	}
	if cfg.machine() == "" {
		st.State = "not_configured"
		st.Message = "未选择 ADB 跳板节点：在扩展设置里选择一台与手机同局域网、已 adb 配对的 Persona 节点。"
		return st, nil
	}
	ping := a.nodeCall(ctx, cfg.machine(), adbwire.Call{Op: "ping"})
	if err := ctx.Err(); err != nil {
		return statusResult{}, err
	}
	if ping.Error != "" || !ping.OK {
		st.State = "node_unreachable"
		st.Message = "跳板节点不可达或 persona-adb node 程序未运行：" + ping.Message
		return st, nil
	}
	devs := a.listDevices(ctx)
	if err := ctx.Err(); err != nil {
		return statusResult{}, err
	}
	// Hub connector status gate only accepts connectorwire.StateOK ("ok");
	// any other state (including the extension's internal "ready") makes the
	// registry refuse every tool call as "<name> is not available: ready".
	st.State = "ok"
	st.Devices = devs.Devices
	return st, nil
}

func nodeCallErrResult(ctx context.Context, err error) adbwire.Result {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "canceled", Message: "node call canceled"}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "timeout", Message: "node call timed out"}
	}
	var coded *ext.Error
	if errors.As(err, &coded) {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "node_" + coded.Code, Message: coded.Message}
	}
	return adbwire.Result{OK: false, ExitCode: -1, Error: "node_call_failed", Message: err.Error()}
}

// nodeCall forwards one adbwire.Call to the configured machine's node
// program through the hub nodes.call channel.
func (a *hubApp) nodeCall(ctx context.Context, machine string, call adbwire.Call) adbwire.Result {
	if err := ctx.Err(); err != nil {
		return nodeCallErrResult(ctx, err)
	}
	_, hub, _ := a.snapshot()
	if hub == nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "no_hub", Message: "hub handle unavailable"}
	}
	var out adbwire.Result
	err := hub.NodesCall(ctx, wire.HubMachineID(machine), "connector.call", call, &out)
	if err != nil {
		return nodeCallErrResult(ctx, err)
	}
	return out
}

// nodeCallText forwards an Op=text call and decodes the structured trace.
func (a *hubApp) nodeCallText(ctx context.Context, machine string, call adbwire.Call) adbwire.TextResult {
	if err := ctx.Err(); err != nil {
		return adbwire.TextResult{Result: nodeCallErrResult(ctx, err)}
	}
	_, hub, _ := a.snapshot()
	var out adbwire.TextResult
	if hub == nil {
		return adbwire.TextResult{Result: adbwire.Result{OK: false, ExitCode: -1, Error: "no_hub", Message: "hub handle unavailable"}}
	}
	err := hub.NodesCall(ctx, wire.HubMachineID(machine), "connector.call", call, &out)
	if err != nil {
		return adbwire.TextResult{Result: nodeCallErrResult(ctx, err)}
	}
	return out
}

// nodeCallDevices forwards and decodes into a richer devices report.
func (a *hubApp) nodeCallDevices(ctx context.Context, machine string, call adbwire.Call) adbwire.DevicesResult {
	if err := ctx.Err(); err != nil {
		return adbwire.DevicesResult{Result: nodeCallErrResult(ctx, err)}
	}
	_, hub, _ := a.snapshot()
	var out adbwire.DevicesResult
	if hub == nil {
		return adbwire.DevicesResult{Result: adbwire.Result{OK: false, ExitCode: -1, Error: "no_hub", Message: "hub handle unavailable"}}
	}
	err := hub.NodesCall(ctx, wire.HubMachineID(machine), "connector.call", call, &out)
	if err != nil {
		return adbwire.DevicesResult{Result: nodeCallErrResult(ctx, err)}
	}
	return out
}

// nodeCallMDNS forwards an mdns discovery call and decodes the richer result.
func (a *hubApp) nodeCallMDNS(ctx context.Context, machine string, call adbwire.Call) adbwire.MDNSResult {
	if err := ctx.Err(); err != nil {
		return adbwire.MDNSResult{Result: nodeCallErrResult(ctx, err)}
	}
	_, hub, _ := a.snapshot()
	var out adbwire.MDNSResult
	if hub == nil {
		return adbwire.MDNSResult{Result: adbwire.Result{OK: false, ExitCode: -1, Error: "no_hub", Message: "hub handle unavailable"}}
	}
	err := hub.NodesCall(ctx, wire.HubMachineID(machine), "connector.call", call, &out)
	if err != nil {
		return adbwire.MDNSResult{Result: nodeCallErrResult(ctx, err)}
	}
	return out
}

func (a *hubApp) listDevices(ctx context.Context) adbwire.DevicesResult {
	if err := ctx.Err(); err != nil {
		return adbwire.DevicesResult{Result: nodeCallErrResult(ctx, err)}
	}
	cfg, _, _ := a.snapshot()
	machine := cfg.machine()
	if machine == "" {
		return adbwire.DevicesResult{Result: adbwire.Result{OK: false, ExitCode: -1, Error: "no_machine", Message: "no ADB jump node configured"}}
	}
	return a.nodeCallDevices(ctx, machine, adbwire.Call{Op: "devices"})
}

// authorizeSerial applies serial syntax validation, the owner's serial
// allow-list, and resolves an empty selector against the online device set.
func (a *hubApp) authorizeSerial(ctx context.Context, serial string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	cfg, _, _ := a.snapshot()
	allowed := cfg.allowedSerials()
	allowedSet := make(map[string]bool, len(allowed))
	for _, s := range allowed {
		allowedSet[s] = true
	}

	serial = strings.TrimSpace(serial)
	if serial == "" {
		devs := a.listDevices(ctx)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !devs.OK {
			return "", fmt.Errorf("cannot resolve device: %s", devs.Message)
		}
		var ready []adbwire.Device
		for _, d := range devs.Devices {
			if d.State != "device" {
				continue
			}
			if len(allowedSet) > 0 && !allowedSet[d.Serial] {
				continue
			}
			ready = append(ready, d)
		}
		if len(ready) == 0 {
			if len(allowedSet) > 0 {
				return "", errors.New("no online adb device matching allowed_serials")
			}
			return "", errors.New("no authorized online adb device (state=device); check pairing and wireless debugging")
		}
		if len(ready) > 1 {
			return "", errors.New("multiple adb devices online; pass serial explicitly or configure allowed_serials")
		}
		serial = ready[0].Serial
	}

	validSerial, err := adbwire.ValidateSerial(serial)
	if err != nil {
		return "", fmt.Errorf("invalid serial: %w", err)
	}
	if len(allowedSet) > 0 && !allowedSet[validSerial] {
		return "", fmt.Errorf("serial %q is not in allowed_serials", validSerial)
	}
	return validSerial, nil
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
