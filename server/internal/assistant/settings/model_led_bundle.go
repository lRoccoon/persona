package settings

import (
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// ModelLedBundleKey is the read-only persona_settings key that previews the recommended model_led bundle.
	ModelLedBundleKey = "assistant.model_led_bundle"

	ModelLedTargetPolicy                = "model_led"
	ModelLedRecommendedAgentCards       = "supervised"
	ModelLedRecommendedTaskLessons      = true
	ModelLedRecommendedSupervisionMode  = "all"
	ModelLedRecommendedAutopullIdle     = true
	ModelLedRecommendedBatchMinutes     = 15
	modelLedTrustAccess                 = "edit"
	modelLedOrchestrationPolicyToolKey  = "assistant.orchestration_policy"
	modelLedAgentCardSupervisionToolKey = "assistant.agent_card_supervision"
	modelLedTaskLessonsToolKey          = "assistant.task_lessons"
	modelLedAutoSupervisionModeToolKey  = "assistant.auto_supervision_mode"
	modelLedAutopullIdleToolKey         = "assistant.autopull_idle_directions"
	modelLedSupervisionBatchMinToolKey  = "assistant.supervision_batch_minutes"
)

var modelLedBundleSettingOrder = [...]assistantwire.ModelLedBundleSettingKey{
	assistantwire.BundleAgentCardSupervision,
	assistantwire.BundleTaskLessons,
	assistantwire.BundleAutoSupervisionMode,
	assistantwire.BundleAutopullIdleDirections,
	assistantwire.BundleSupervisionBatchMinutes,
}

// ModelLedBundleValues holds the effective values of the 6 settings covered by the model_led enablement bundle.
type ModelLedBundleValues struct {
	orchestrationPolicy     string
	agentCardSupervision    string
	taskLessons             bool
	autoSupervisionMode     string
	autopullIdleDirections  bool
	supervisionBatchMinutes int
	supervisionBatchPinned  bool
}

// NewModelLedBundleValues constructs a ModelLedBundleValues snapshot.
func NewModelLedBundleValues(
	orchestrationPolicy string,
	agentCardSupervision string,
	taskLessons bool,
	autoSupervisionMode string,
	autopullIdleDirections bool,
	supervisionBatchMinutes int,
	supervisionBatchPinned bool,
) ModelLedBundleValues {
	return ModelLedBundleValues{
		orchestrationPolicy:     orchestrationPolicy,
		agentCardSupervision:    agentCardSupervision,
		taskLessons:             taskLessons,
		autoSupervisionMode:     autoSupervisionMode,
		autopullIdleDirections:  autopullIdleDirections,
		supervisionBatchMinutes: supervisionBatchMinutes,
		supervisionBatchPinned:  supervisionBatchPinned,
	}
}

func (v ModelLedBundleValues) OrchestrationPolicy() string  { return v.orchestrationPolicy }
func (v ModelLedBundleValues) AgentCardSupervision() string { return v.agentCardSupervision }
func (v ModelLedBundleValues) TaskLessons() bool            { return v.taskLessons }
func (v ModelLedBundleValues) AutoSupervisionMode() string  { return v.autoSupervisionMode }
func (v ModelLedBundleValues) AutopullIdleDirections() bool { return v.autopullIdleDirections }
func (v ModelLedBundleValues) SupervisionBatchMinutes() int { return v.supervisionBatchMinutes }
func (v ModelLedBundleValues) SupervisionBatchPinned() bool { return v.supervisionBatchPinned }

// ModelLedBoundDirectory is one raw bound project directory gathered from KB projects or the workspace board.
type ModelLedBoundDirectory struct {
	machineQuery string
	directory    string
	project      string
}

// NewModelLedBoundDirectory constructs a ModelLedBoundDirectory candidate.
func NewModelLedBoundDirectory(machineQuery, directory, project string) ModelLedBoundDirectory {
	return ModelLedBoundDirectory{
		machineQuery: strings.TrimSpace(machineQuery),
		directory:    strings.TrimSpace(directory),
		project:      strings.TrimSpace(project),
	}
}

// ModelLedDeviceInfo describes one known machine for model_led bundle directory resolution.
type ModelLedDeviceInfo struct {
	id      string
	name    string
	sshHost string
	home    TrustHome
	online  bool
}

// NewModelLedDeviceInfo constructs a ModelLedDeviceInfo record.
func NewModelLedDeviceInfo(id, name, sshHost string, home TrustHome, online bool) ModelLedDeviceInfo {
	return ModelLedDeviceInfo{
		id:      strings.TrimSpace(id),
		name:    strings.TrimSpace(name),
		sshHost: strings.TrimSpace(sshHost),
		home:    home,
		online:  online,
	}
}

// ModelLedBundleSnapshot captures all inputs needed to preview or validate a model_led bundle operation.
type ModelLedBundleSnapshot struct {
	manager     assistantwire.ManagerID
	values      ModelLedBundleValues
	haveTrust   map[string]bool
	devices     []ModelLedDeviceInfo
	boundDirs   []ModelLedBoundDirectory
	trustLoaded bool
}

// NewModelLedBundleSnapshot constructs a ModelLedBundleSnapshot.
func NewModelLedBundleSnapshot(
	manager assistantwire.ManagerID,
	values ModelLedBundleValues,
	haveTrust map[string]bool,
	devices []ModelLedDeviceInfo,
	boundDirs []ModelLedBoundDirectory,
) ModelLedBundleSnapshot {
	clonedTrust := maps.Clone(haveTrust)
	if clonedTrust == nil {
		clonedTrust = map[string]bool{}
	}
	return ModelLedBundleSnapshot{
		manager:     manager,
		values:      values,
		haveTrust:   clonedTrust,
		devices:     slices.Clone(devices),
		boundDirs:   slices.Clone(boundDirs),
		trustLoaded: true,
	}
}

func (s ModelLedBundleSnapshot) trustHomes() map[string]TrustHome {
	if len(s.devices) == 0 {
		return nil
	}
	homes := make(map[string]TrustHome, len(s.devices))
	for _, d := range s.devices {
		if d.id != "" {
			homes[d.id] = d.home
		}
	}
	return homes
}

func (s ModelLedBundleSnapshot) lookupDevice(query string) (ModelLedDeviceInfo, bool) {
	q := strings.TrimSpace(query)
	if q == "" {
		if len(s.devices) == 1 && s.devices[0].id != "" {
			return s.devices[0], true
		}
		return ModelLedDeviceInfo{}, false
	}
	for _, d := range s.devices {
		if d.id != "" && d.id == q {
			return d, true
		}
	}
	for _, d := range s.devices {
		if (d.name != "" && strings.EqualFold(d.name, q)) || (d.sshHost != "" && strings.EqualFold(d.sshHost, q)) {
			return d, true
		}
	}
	return ModelLedDeviceInfo{}, false
}

// ParseProjectBindingDir parses a KB project code directory ("<machine>:<path>" or "<path>").
// Rejects blank, relative, root, URL/UNC, dot/tilde-only, traversal, and .persona paths.
func ParseProjectBindingDir(raw string) (machine, dir string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\r\n\t\x00") {
		return "", "", false
	}
	dir = raw
	if idx := strings.IndexByte(raw, ':'); idx > 1 {
		prefix := raw[:idx]
		if !strings.ContainsAny(prefix, `/\ `) {
			machine = prefix
			dir = strings.TrimSpace(raw[idx+1:])
		}
	}
	if dir == "" || strings.HasPrefix(dir, "//") || strings.HasPrefix(dir, `\\`) {
		return "", "", false
	}
	var rest string
	switch {
	case strings.HasPrefix(dir, "~/"):
		rest = dir[2:]
	case strings.HasPrefix(dir, "/"):
		rest = dir[1:]
	case len(dir) >= 3 &&
		((dir[0] >= 'A' && dir[0] <= 'Z') || (dir[0] >= 'a' && dir[0] <= 'z')) &&
		dir[1] == ':' && (dir[2] == '\\' || dir[2] == '/'):
		rest = dir[3:]
	default:
		return "", "", false
	}
	realSegs := 0
	for _, seg := range strings.FieldsFunc(rest, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." || strings.EqualFold(seg, ".persona") {
			return "", "", false
		}
		if seg == "." || seg == "~" {
			continue
		}
		realSegs++
	}
	if realSegs == 0 {
		return "", "", false
	}
	return machine, dir, true
}

// BuildModelLedBundlePreview constructs the canonical preview shared by HTTP clients and persona_settings.
func BuildModelLedBundlePreview(snap ModelLedBundleSnapshot) assistantwire.ModelLedBundlePreview {
	v := snap.values
	currentPolicy := v.orchestrationPolicy
	if currentPolicy == "" {
		currentPolicy = "guided"
	}
	agentCards := v.agentCardSupervision
	if agentCards == "" {
		agentCards = "main_only"
	}
	supervisionMode := v.autoSupervisionMode
	if supervisionMode == "" {
		supervisionMode = "all"
	}
	batchMinutes := v.supervisionBatchMinutes
	if batchMinutes < 0 {
		batchMinutes = 0
	}

	batchAlreadyMet := batchMinutes == ModelLedRecommendedBatchMinutes
	settingsList := []assistantwire.ModelLedBundleSettingItem{
		{
			Key:          assistantwire.BundleAgentCardSupervision,
			ToolKey:      modelLedAgentCardSupervisionToolKey,
			Current:      agentCards,
			Recommended:  ModelLedRecommendedAgentCards,
			ValueKind:    assistantwire.BundleValueEnum,
			AlreadyMet:   agentCards == ModelLedRecommendedAgentCards,
			DefaultCheck: agentCards != ModelLedRecommendedAgentCards,
		},
		{
			Key:          assistantwire.BundleTaskLessons,
			ToolKey:      modelLedTaskLessonsToolKey,
			Current:      strconv.FormatBool(v.taskLessons),
			Recommended:  strconv.FormatBool(ModelLedRecommendedTaskLessons),
			ValueKind:    assistantwire.BundleValueBool,
			AlreadyMet:   v.taskLessons == ModelLedRecommendedTaskLessons,
			DefaultCheck: v.taskLessons != ModelLedRecommendedTaskLessons,
		},
		{
			Key:          assistantwire.BundleAutoSupervisionMode,
			ToolKey:      modelLedAutoSupervisionModeToolKey,
			Current:      supervisionMode,
			Recommended:  ModelLedRecommendedSupervisionMode,
			ValueKind:    assistantwire.BundleValueEnum,
			AlreadyMet:   supervisionMode == ModelLedRecommendedSupervisionMode,
			DefaultCheck: supervisionMode != ModelLedRecommendedSupervisionMode,
		},
		{
			Key:          assistantwire.BundleAutopullIdleDirections,
			ToolKey:      modelLedAutopullIdleToolKey,
			Current:      strconv.FormatBool(v.autopullIdleDirections),
			Recommended:  strconv.FormatBool(ModelLedRecommendedAutopullIdle),
			ValueKind:    assistantwire.BundleValueBool,
			AlreadyMet:   v.autopullIdleDirections == ModelLedRecommendedAutopullIdle,
			DefaultCheck: v.autopullIdleDirections != ModelLedRecommendedAutopullIdle,
		},
		{
			Key:          assistantwire.BundleSupervisionBatchMinutes,
			ToolKey:      modelLedSupervisionBatchMinToolKey,
			Current:      strconv.Itoa(batchMinutes),
			Recommended:  strconv.Itoa(ModelLedRecommendedBatchMinutes),
			ValueKind:    assistantwire.BundleValueMinutes,
			AlreadyMet:   batchAlreadyMet,
			Pinned:       v.supervisionBatchPinned && !batchAlreadyMet,
			DefaultCheck: !batchAlreadyMet && !v.supervisionBatchPinned,
		},
	}

	homes := snap.trustHomes()
	haveTrust := snap.haveTrust
	if haveTrust == nil {
		haveTrust = map[string]bool{}
	}

	seenCandidate := map[string]int{}
	seenTrusted := map[string]bool{}
	seenSkippedOffline := map[string]bool{}
	directories := make([]assistantwire.ModelLedBundleDirectoryItem, 0, len(snap.boundDirs))

	for _, raw := range snap.boundDirs {
		machineQuery := raw.machineQuery
		rawDir := raw.directory
		if rawDir == "" {
			continue
		}
		if machineQuery == "" {
			m, d, ok := ParseProjectBindingDir(rawDir)
			if !ok {
				continue
			}
			machineQuery, rawDir = m, d
		} else {
			_, d, ok := ParseProjectBindingDir(rawDir)
			if !ok {
				continue
			}
			rawDir = d
		}
		dev, known := snap.lookupDevice(machineQuery)
		if !known {
			if machineQuery != "" {
				skipKey := strings.ToLower(machineQuery) + "|" + rawDir
				seenSkippedOffline[skipKey] = true
			}
			continue
		}
		normDir := TrustDir(rawDir, dev.home)
		if normDir == "" {
			if !dev.online {
				seenSkippedOffline[dev.id+"|"+rawDir] = true
			}
			continue
		}
		if !TrustTreeDir(normDir, dev.home) {
			continue
		}
		key := dev.id + "|" + normDir + "|" + modelLedTrustAccess
		if TrustCovers(haveTrust, homes, key) {
			seenTrusted[key] = true
			continue
		}
		if idx, exists := seenCandidate[key]; exists {
			if directories[idx].Project == "" && raw.project != "" {
				directories[idx].Project = raw.project
			}
			continue
		}
		machineName := dev.name
		if machineName == "" {
			machineName = dev.id
		}
		seenCandidate[key] = len(directories)
		directories = append(directories, assistantwire.ModelLedBundleDirectoryItem{
			Key:          key,
			Machine:      wireids.MachineID(dev.id),
			MachineName:  machineName,
			Directory:    normDir,
			Project:      raw.project,
			Online:       dev.online,
			DefaultCheck: dev.online,
		})
	}

	slices.SortFunc(directories, func(a, b assistantwire.ModelLedBundleDirectoryItem) int {
		if a.Online != b.Online {
			if a.Online {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(strings.ToLower(a.MachineName), strings.ToLower(b.MachineName)); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Directory, b.Directory); c != 0 {
			return c
		}
		return cmp.Compare(a.Key, b.Key)
	})

	return assistantwire.ModelLedBundlePreview{
		Manager:             snap.manager,
		CurrentPolicy:       currentPolicy,
		TargetPolicy:        ModelLedTargetPolicy,
		PolicyAlreadyMet:    currentPolicy == ModelLedTargetPolicy,
		Settings:            settingsList,
		Directories:         directories,
		AlreadyTrustedCount: len(seenTrusted),
		SkippedOfflineCount: len(seenSkippedOffline),
	}
}

type modelLedBatchChangeWire struct {
	Action string `json:"action"`
	Key    string `json:"key"`
	Value  any    `json:"value"`
}

type modelLedTrustValueWire struct {
	Machine   string `json:"machine"`
	Directory string `json:"directory"`
	Access    string `json:"access"`
}

type modelLedToolPreviewWire struct {
	CurrentPolicy        string                                      `json:"current_policy"`
	TargetPolicy         string                                      `json:"target_policy"`
	PolicyAlreadyMet     bool                                        `json:"policy_already_met"`
	PendingSettings      []assistantwire.ModelLedBundleSettingItem   `json:"pending_settings"`
	AlreadyMetSettings   []string                                    `json:"already_met_settings"`
	PinnedSettings       []string                                    `json:"pinned_settings,omitempty"`
	TrustDirectories     []assistantwire.ModelLedBundleDirectoryItem `json:"trust_directories"`
	AlreadyTrustedCount  int                                         `json:"already_trusted_count"`
	SkippedOfflineCount  int                                         `json:"skipped_offline_count"`
	RecommendedChanges   []modelLedBatchChangeWire                   `json:"recommended_changes"`
	ApprovalCardRequired bool                                        `json:"approval_card_required"`
	NextStep             string                                      `json:"next_step"`
}

func recommendedValueForSetting(key assistantwire.ModelLedBundleSettingKey) (any, bool) {
	switch key {
	case assistantwire.BundleAgentCardSupervision:
		return ModelLedRecommendedAgentCards, true
	case assistantwire.BundleTaskLessons:
		return ModelLedRecommendedTaskLessons, true
	case assistantwire.BundleAutoSupervisionMode:
		return ModelLedRecommendedSupervisionMode, true
	case assistantwire.BundleAutopullIdleDirections:
		return ModelLedRecommendedAutopullIdle, true
	case assistantwire.BundleSupervisionBatchMinutes:
		return ModelLedRecommendedBatchMinutes, true
	default:
		return nil, false
	}
}

func validModelLedBundleSettingKey(key assistantwire.ModelLedBundleSettingKey) bool {
	return slices.Contains(modelLedBundleSettingOrder[:], key)
}

// FormatModelLedBundleToolPreview encodes the read-only persona_settings preview payload, including
// ready-to-submit batch items for persona_settings changes (approval card always required).
func FormatModelLedBundleToolPreview(preview assistantwire.ModelLedBundlePreview) (string, error) {
	pending := make([]assistantwire.ModelLedBundleSettingItem, 0, len(preview.Settings))
	alreadyMet := make([]string, 0, len(preview.Settings))
	pinned := make([]string, 0, 1)
	changes := make([]modelLedBatchChangeWire, 0, 1+len(preview.Settings)+len(preview.Directories))

	if !preview.PolicyAlreadyMet {
		changes = append(changes, modelLedBatchChangeWire{
			Action: "set",
			Key:    modelLedOrchestrationPolicyToolKey,
			Value:  ModelLedTargetPolicy,
		})
	}
	for _, item := range preview.Settings {
		if item.AlreadyMet {
			alreadyMet = append(alreadyMet, item.ToolKey)
			continue
		}
		if item.Pinned {
			pinned = append(pinned, item.ToolKey)
			continue
		}
		pending = append(pending, item)
		if val, ok := recommendedValueForSetting(item.Key); ok && item.DefaultCheck {
			changes = append(changes, modelLedBatchChangeWire{
				Action: "set",
				Key:    item.ToolKey,
				Value:  val,
			})
		}
	}
	for _, dir := range preview.Directories {
		if !dir.DefaultCheck {
			continue
		}
		changes = append(changes, modelLedBatchChangeWire{
			Action: "add",
			Key:    trustSettingKey,
			Value: modelLedTrustValueWire{
				Machine:   dir.Machine.String(),
				Directory: dir.Directory,
				Access:    modelLedTrustAccess,
			},
		})
	}

	nextStep := "Review the pending items with the user (they may uncheck any item or switch mode only), then submit the chosen subset via persona_settings with action=\"batch\" and changes=[...] so the user approves everything on one atomic card."
	if len(changes) == 0 {
		nextStep = "model_led and all recommended companion settings and bound directories are already enabled; no changes needed."
	}
	out := modelLedToolPreviewWire{
		CurrentPolicy:        preview.CurrentPolicy,
		TargetPolicy:         preview.TargetPolicy,
		PolicyAlreadyMet:     preview.PolicyAlreadyMet,
		PendingSettings:      pending,
		AlreadyMetSettings:   alreadyMet,
		PinnedSettings:       pinned,
		TrustDirectories:     preview.Directories,
		AlreadyTrustedCount:  preview.AlreadyTrustedCount,
		SkippedOfflineCount:  preview.SkippedOfflineCount,
		RecommendedChanges:   changes,
		ApprovalCardRequired: true,
		NextStep:             nextStep,
	}
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// ModelLedBundleBatchChangesJSON returns the JSON array of recommended persona_settings batch changes
// for callers or tests that want to feed the bundle directly into persona_settings.
func ModelLedBundleBatchChangesJSON(preview assistantwire.ModelLedBundlePreview) (json.RawMessage, error) {
	changes := make([]modelLedBatchChangeWire, 0, 1+len(preview.Settings)+len(preview.Directories))
	if !preview.PolicyAlreadyMet {
		changes = append(changes, modelLedBatchChangeWire{
			Action: "set",
			Key:    modelLedOrchestrationPolicyToolKey,
			Value:  ModelLedTargetPolicy,
		})
	}
	for _, item := range preview.Settings {
		if item.AlreadyMet || item.Pinned || !item.DefaultCheck {
			continue
		}
		if val, ok := recommendedValueForSetting(item.Key); ok {
			changes = append(changes, modelLedBatchChangeWire{
				Action: "set",
				Key:    item.ToolKey,
				Value:  val,
			})
		}
	}
	for _, dir := range preview.Directories {
		if !dir.DefaultCheck {
			continue
		}
		changes = append(changes, modelLedBatchChangeWire{
			Action: "add",
			Key:    trustSettingKey,
			Value: modelLedTrustValueWire{
				Machine:   dir.Machine.String(),
				Directory: dir.Directory,
				Access:    modelLedTrustAccess,
			},
		})
	}
	raw, err := json.Marshal(changes)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

type modelLedBundleHost interface {
	ModelLedBundleManager() assistantwire.ManagerID
	ReadModelLedBundleSnapshot(context.Context) (ModelLedBundleSnapshot, error)
	ApplyModelLedBundleSettings(context.Context, []assistantwire.ModelLedBundleSettingKey) (ModelLedBundleValues, error)
	ApplyModelLedBundleTrust(context.Context, map[string]bool, map[string]bool) error
}

// ModelLedBundleRoutes registers GET/POST /api/v1/assistant/settings/model-led-bundle on the manager's HTTP relay.
func ModelLedBundleRoutes(handle func(string, http.HandlerFunc), h modelLedBundleHost) {
	handle(assistantwire.RouteModelLedBundlePreview, handleModelLedBundlePreview(h))
	handle(assistantwire.RouteModelLedBundleApply, handleModelLedBundleApply(h))
}

func handleModelLedBundlePreview(h modelLedBundleHost) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(assistantwire.RoleHeader) != "full" {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		manager := h.ModelLedBundleManager()
		if !RequireManager(w, r, string(manager), true) {
			return
		}
		snap, err := h.ReadModelLedBundleSnapshot(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		apierr.WriteJSON(w, BuildModelLedBundlePreview(snap))
	}
}

type modelLedApplyPlan struct {
	applySettings []assistantwire.ModelLedBundleSettingKey
	skipSettings  []assistantwire.ModelLedBundleSettingKey
	addedTrust    []string
	skippedTrust  []string
	initialTrust  map[string]bool
	nextTrust     map[string]bool
}

func planModelLedBundleApply(snap ModelLedBundleSnapshot, req assistantwire.ModelLedBundleApplyRequest) (modelLedApplyPlan, error) {
	preview := BuildModelLedBundlePreview(snap)
	byKey := make(map[assistantwire.ModelLedBundleSettingKey]assistantwire.ModelLedBundleSettingItem, len(preview.Settings))
	for _, item := range preview.Settings {
		byKey[item.Key] = item
	}

	var plan modelLedApplyPlan
	seenSetting := map[assistantwire.ModelLedBundleSettingKey]bool{}
	for _, key := range req.SettingKeys {
		if !validModelLedBundleSettingKey(key) {
			return modelLedApplyPlan{}, fmt.Errorf("unknown model_led bundle setting %q", key)
		}
		if seenSetting[key] {
			continue
		}
		seenSetting[key] = true
		item := byKey[key]
		if item.AlreadyMet || item.Pinned {
			plan.skipSettings = append(plan.skipSettings, key)
			continue
		}
		plan.applySettings = append(plan.applySettings, key)
	}

	initialTrust := maps.Clone(snap.haveTrust)
	if initialTrust == nil {
		initialTrust = map[string]bool{}
	}
	workingTrust := maps.Clone(initialTrust)
	homes := snap.trustHomes()

	seenDir := map[string]bool{}
	for _, rawKey := range req.DirectoryKeys {
		machine, dir, access, ok := SplitTrustKey(strings.TrimSpace(rawKey))
		if !ok || access != modelLedTrustAccess {
			return modelLedApplyPlan{}, fmt.Errorf("invalid tasks.trust directory key %q", rawKey)
		}
		dev, known := snap.lookupDevice(machine)
		if !known {
			return modelLedApplyPlan{}, fmt.Errorf("unknown computer %q in directory key", machine)
		}
		normDir := TrustDir(dir, dev.home)
		if normDir == "" || !TrustTreeDir(normDir, dev.home) {
			return modelLedApplyPlan{}, fmt.Errorf("directory %q on %q cannot be added to tasks.trust", dir, dev.id)
		}
		canonKey := dev.id + "|" + normDir + "|" + modelLedTrustAccess
		if seenDir[canonKey] {
			continue
		}
		seenDir[canonKey] = true
		if TrustCovers(workingTrust, homes, canonKey) {
			plan.skippedTrust = append(plan.skippedTrust, canonKey)
			continue
		}
		workingTrust[canonKey] = true
		plan.addedTrust = append(plan.addedTrust, canonKey)
	}

	plan.initialTrust = initialTrust
	plan.nextTrust = workingTrust
	return plan, nil
}

func handleModelLedBundleApply(h modelLedBundleHost) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if r.Header.Get(assistantwire.RoleHeader) != "full" {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		manager := h.ModelLedBundleManager()
		if !RequireManager(w, r, string(manager), true) {
			return
		}
		var req assistantwire.ModelLedBundleApplyRequest
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, assistantwire.ModelLedBundleBodyMax))
		if err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, assistantwire.CodeBadRequest, i18n.Err("http-status.bad_request"))
			return
		}
		if len(strings.TrimSpace(string(body))) > 0 {
			if err := jsonv2.Unmarshal(body, &req, jsonv2.RejectUnknownMembers(true)); err != nil {
				apierr.WriteCode(w, http.StatusBadRequest, assistantwire.CodeBadRequest, i18n.Err("http-status.bad_request"))
				return
			}
		}
		snap, err := h.ReadModelLedBundleSnapshot(ctx)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		plan, err := planModelLedBundleApply(snap, req)
		if err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, assistantwire.CodeBadRequest, err)
			return
		}
		trustCommitted := false
		if len(plan.addedTrust) > 0 {
			if err := h.ApplyModelLedBundleTrust(ctx, plan.initialTrust, plan.nextTrust); err != nil {
				if errors.Is(err, approval.ErrStale) {
					apierr.WriteCode(w, http.StatusConflict, "configuration_conflict", i18n.Err("http-status.conflict"))
					return
				}
				apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
				return
			}
			trustCommitted = true
		}
		after, err := h.ApplyModelLedBundleSettings(ctx, plan.applySettings)
		if err != nil {
			if trustCommitted {
				_ = h.ApplyModelLedBundleTrust(context.WithoutCancel(ctx), plan.nextTrust, plan.initialTrust)
			}
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		apierr.WriteJSON(w, assistantwire.ModelLedBundleApplyResult{
			Manager:                 manager,
			OrchestrationPolicy:     after.orchestrationPolicy,
			AgentCardSupervision:    after.agentCardSupervision,
			TaskLessons:             after.taskLessons,
			AutoSupervisionMode:     after.autoSupervisionMode,
			AutopullIdleDirections:  after.autopullIdleDirections,
			SupervisionBatchMinutes: after.supervisionBatchMinutes,
			AppliedSettings:         plan.applySettings,
			SkippedSettings:         plan.skipSettings,
			AddedTrustKeys:          plan.addedTrust,
			SkippedTrustKeys:        plan.skippedTrust,
		})
	}
}

// ApplyModelLedSettingKeys writes model_led and the chosen companion values through the caller's field pointers.
func ApplyModelLedSettingKeys(
	keys []assistantwire.ModelLedBundleSettingKey,
	policy *string,
	agentCards *string,
	agentCardsToOwner **bool,
	taskLessons **bool,
	supervisionMode *string,
	supervisionMessages **bool,
	autopullIdle **bool,
	batchMinutes **int,
) (batchChanged bool) {
	*policy = ModelLedTargetPolicy
	for _, key := range keys {
		switch key {
		case assistantwire.BundleAgentCardSupervision:
			toOwner := false
			*agentCards = ModelLedRecommendedAgentCards
			*agentCardsToOwner = &toOwner
		case assistantwire.BundleTaskLessons:
			on := ModelLedRecommendedTaskLessons
			*taskLessons = &on
		case assistantwire.BundleAutoSupervisionMode:
			on := true
			*supervisionMode = ModelLedRecommendedSupervisionMode
			*supervisionMessages = &on
		case assistantwire.BundleAutopullIdleDirections:
			on := ModelLedRecommendedAutopullIdle
			*autopullIdle = &on
		case assistantwire.BundleSupervisionBatchMinutes:
			mins := ModelLedRecommendedBatchMinutes
			*batchMinutes = &mins
			batchChanged = true
		}
	}
	return batchChanged
}

// IsActiveProjectStatus reports whether a KB project's status makes its bound directories eligible for model_led trust.
func IsActiveProjectStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "merged", "ignored", "done", "paused":
		return false
	default:
		return true
	}
}
