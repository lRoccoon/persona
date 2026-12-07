package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistant/localimage"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// Visual HITP Acceptance Evidence Gate: structured visual verification artifacts
// (screenshots, before/after metric comparison tables, and preview/recording direct links)
// attached to needs_user decisions so UI, dashboard, chart, and data-verification deliverables
// can be verified visually inside a collapsed bordered panel without pushing decision buttons
// off the mobile first screen or ever blocking card delivery on upload/file failures.

const (
	visualEvidenceMaxScreenshots  = 4
	visualEvidenceMaxMetrics      = 8
	visualEvidenceMaxLinks        = 4
	visualEvidenceLabelMaxRunes   = 60
	visualEvidenceCaptionMaxRunes = 140
	visualEvidenceMetricMaxRunes  = 40
	visualEvidenceValueMaxRunes   = 36
	visualEvidenceDeltaMaxRunes   = 24
	visualEvidencePathMaxBytes    = 512
	visualEvidenceMaxImageBytes   = botcard.MaxUploadImageBytes
)

var (
	// visualEvidencePerImageTimeout bounds reading and uploading a single screenshot to Feishu.
	visualEvidencePerImageTimeout = 5 * time.Second
	// visualEvidenceTotalTimeout bounds total visual-evidence preparation time before card send.
	visualEvidenceTotalTimeout = 10 * time.Second
)

// visualEvidence carries structured visual acceptance artifacts for a needs_user decision.
type visualEvidence struct {
	Screenshots []visualScreenshot `json:"screenshots,omitempty"`
	Metrics     []visualMetricRow  `json:"metrics,omitempty"`
	Links       []visualLink       `json:"links,omitempty"`
}

// visualScreenshot is one visual capture attached to a decision.
// ImgKey renders directly as a Feishu Card JSON 2.0 img element inside the collapsed panel;
// Path triggers a bounded, fail-open upload to Feishu before card send; PreviewURL serves as
// both an optional web preview link and the graceful fallback link when upload is unavailable.
type visualScreenshot struct {
	Label       string `json:"label,omitempty"`
	Caption     string `json:"caption,omitempty"`
	ImgKey      string `json:"img_key,omitempty"`
	Path        string `json:"path,omitempty"`
	MachineID   string `json:"machine_id,omitempty"`
	PreviewURL  string `json:"preview_url,omitempty"`
	UploadError string `json:"upload_error,omitempty"`
}

// visualMetricRow is one before/after verification metric comparison row.
type visualMetricRow struct {
	Metric string `json:"metric"`
	Before string `json:"before"`
	After  string `json:"after"`
	Delta  string `json:"delta,omitempty"`
	Status string `json:"status,omitempty"`
}

// visualLink is one preview, recording, dashboard, diff, or report direct link (http/https only).
type visualLink = proto.TodoCardLink

// todoVisualEvidence is the sanitized client-facing visual evidence payload exposed on todoAsk.
// It deliberately omits raw local filesystem paths, machine IDs, and internal upload error markers.
type todoVisualEvidence struct {
	Screenshots []todoVisualScreenshot `json:"screenshots,omitempty"`
	Metrics     []visualMetricRow      `json:"metrics,omitempty"`
	Links       []visualLink           `json:"links,omitempty"`
}

// todoVisualScreenshot is one sanitized screenshot entry exposed to Web/App clients.
type todoVisualScreenshot struct {
	Label      string `json:"label,omitempty"`
	Caption    string `json:"caption,omitempty"`
	ImgKey     string `json:"img_key,omitempty"`
	PreviewURL string `json:"preview_url,omitempty"`
}

// HasAny reports whether ve carries at least one screenshot, metric comparison row, or valid link.
func (ve *visualEvidence) HasAny() bool {
	if ve == nil {
		return false
	}
	return len(ve.Screenshots) > 0 || len(ve.Metrics) > 0 || len(ve.Links) > 0
}

// Clone returns a deep copy of ve (nil when ve is nil).
func (ve *visualEvidence) Clone() *visualEvidence {
	if ve == nil {
		return nil
	}
	cp := &visualEvidence{}
	if len(ve.Screenshots) > 0 {
		cp.Screenshots = append([]visualScreenshot(nil), ve.Screenshots...)
	}
	if len(ve.Metrics) > 0 {
		cp.Metrics = append([]visualMetricRow(nil), ve.Metrics...)
	}
	if len(ve.Links) > 0 {
		cp.Links = append([]visualLink(nil), ve.Links...)
	}
	return cp
}

// PolicyText returns all user-visible text carried by ve for exitPolicy / redaction checks.
func (ve *visualEvidence) PolicyText() string {
	if !ve.HasAny() {
		return ""
	}
	var parts []string
	for _, ss := range ve.Screenshots {
		if ss.Label != "" {
			parts = append(parts, ss.Label)
		}
		if ss.Caption != "" {
			parts = append(parts, ss.Caption)
		}
		if ss.PreviewURL != "" {
			parts = append(parts, ss.PreviewURL)
		}
	}
	for _, m := range ve.Metrics {
		parts = append(parts, m.Metric, m.Before, m.After, m.Delta)
	}
	for _, lk := range ve.Links {
		parts = append(parts, lk.Label, lk.URL)
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// ToTodoView converts ve into a sanitized client-facing todoVisualEvidence (omitting raw local
// paths, machine IDs, and unsafe URLs). Returns nil when nothing safe remains.
func (ve *visualEvidence) ToTodoView() *todoVisualEvidence {
	if !ve.HasAny() {
		return nil
	}
	out := &todoVisualEvidence{}
	for i, ss := range ve.Screenshots {
		if i >= visualEvidenceMaxScreenshots {
			break
		}
		var item todoVisualScreenshot
		item.Label = clipWordSafe(oneLine(ss.Label), visualEvidenceLabelMaxRunes)
		item.Caption = clipWordSafe(oneLine(ss.Caption), visualEvidenceCaptionMaxRunes)
		if botcard.ValidImageKey(strings.TrimSpace(ss.ImgKey)) {
			item.ImgKey = strings.TrimSpace(ss.ImgKey)
		}
		if u, ok := botcard.NormalizeVisualURL(strings.TrimSpace(ss.PreviewURL)); ok {
			item.PreviewURL = u
		}
		if item.Label != "" || item.Caption != "" || item.ImgKey != "" || item.PreviewURL != "" {
			out.Screenshots = append(out.Screenshots, item)
		}
	}
	for i, m := range ve.Metrics {
		if i >= visualEvidenceMaxMetrics {
			break
		}
		row := visualMetricRow{
			Metric: clipWordSafe(oneLine(m.Metric), visualEvidenceMetricMaxRunes),
			Before: clipWordSafe(oneLine(m.Before), visualEvidenceValueMaxRunes),
			After:  clipWordSafe(oneLine(m.After), visualEvidenceValueMaxRunes),
			Delta:  clipWordSafe(oneLine(m.Delta), visualEvidenceDeltaMaxRunes),
			Status: normalizeVisualMetricStatus(m.Status),
		}
		if row.Metric != "" && (row.Before != "" || row.After != "") {
			out.Metrics = append(out.Metrics, row)
		}
	}
	seenLinks := map[string]bool{}
	for _, lk := range ve.Links {
		if len(out.Links) >= visualEvidenceMaxLinks {
			break
		}
		u, ok := botcard.NormalizeVisualURL(strings.TrimSpace(lk.URL))
		if !ok || seenLinks[u] {
			continue
		}
		seenLinks[u] = true
		label := clipWordSafe(oneLine(lk.Label), visualEvidenceLabelMaxRunes)
		if label == "" {
			label = visualLinkFallbackLabel(u)
		}
		out.Links = append(out.Links, visualLink{
			Label: label,
			URL:   u,
			Kind:  normalizeVisualLinkKind(lk.Kind),
		})
	}
	if len(out.Screenshots) == 0 && len(out.Metrics) == 0 && len(out.Links) == 0 {
		return nil
	}
	return out
}

func normalizeVisualMetricStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "improved", "regressed", "unchanged", "pass", "fail", "warn":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func normalizeVisualLinkKind(raw proto.TodoCardLinkKind) proto.TodoCardLinkKind {
	normalized := proto.TodoCardLinkKind(strings.ToLower(strings.TrimSpace(string(raw))))
	if normalized.Valid() {
		return normalized
	}
	return ""
}

func visualLinkFallbackLabel(u string) string {
	if parsed, err := url.Parse(u); err == nil && parsed.Hostname() != "" {
		return clipWordSafe(parsed.Hostname(), 40)
	}
	return clipWordSafe(u, 40)
}

// validateVisualImagePathSyntax enforces strict syntactic path hygiene before any path is stored
// or read: no NUL/control characters, no URL schemes, no home-directory "~" expansion, no ".."
// traversal segments across "/" or "\", and only supported raster image extensions
// (.png, .jpg, .jpeg, .webp, .gif).
func validateVisualImagePathSyntax(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("path is empty")
	}
	if len(p) > visualEvidencePathMaxBytes {
		return "", errors.New("path is too long")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return "", errors.New("path contains control characters")
		}
	}
	if strings.HasPrefix(p, "~") {
		return "", errors.New("home-relative ('~') image paths are not allowed")
	}
	lower := strings.ToLower(p)
	for _, scheme := range []string{"http://", "https://", "file://", "javascript:", "data:"} {
		if strings.HasPrefix(lower, scheme) {
			return "", errors.New("path must be a file path, not a URL")
		}
	}
	if strings.ContainsRune(p, '\\') {
		return "", errors.New("path must use forward slashes without backslashes")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", errors.New("path traversal ('..') is not allowed")
		}
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
	default:
		return "", errors.New("path must reference a PNG, JPEG, WebP, or GIF image")
	}
	return p, nil
}

// validateVisualEvidence validates and normalizes visual_evidence on task_review(needs_user).
// Security-sensitive fields (URL schemes, img_key format, path traversal, closed enums) fail fast
// with actionable errors; excess items beyond card budgets are capped cleanly and long strings are
// clipped word-safe.
func validateVisualEvidence(in *visualEvidence) (*visualEvidence, error) {
	if in == nil {
		return nil, nil
	}
	out := &visualEvidence{}
	for idx, ss := range in.Screenshots {
		if len(out.Screenshots) >= visualEvidenceMaxScreenshots {
			break
		}
		item := visualScreenshot{
			Label:     clipWordSafe(oneLine(ss.Label), visualEvidenceLabelMaxRunes),
			Caption:   clipWordSafe(oneLine(ss.Caption), visualEvidenceCaptionMaxRunes),
			ImgKey:    strings.TrimSpace(ss.ImgKey),
			Path:      strings.TrimSpace(ss.Path),
			MachineID: strings.TrimSpace(ss.MachineID),
		}
		if item.ImgKey != "" && !botcard.ValidImageKey(item.ImgKey) {
			return nil, fmt.Errorf("visual_evidence.screenshots[%d].img_key: invalid Feishu img_key format", idx)
		}
		if rawPreview := strings.TrimSpace(ss.PreviewURL); rawPreview != "" {
			norm, ok := botcard.NormalizeVisualURL(rawPreview)
			if !ok {
				return nil, fmt.Errorf("visual_evidence.screenshots[%d].preview_url: must be a valid http(s) URL without whitespace or control characters", idx)
			}
			item.PreviewURL = norm
		}
		if item.Path != "" {
			cleanPath, err := validateVisualImagePathSyntax(item.Path)
			if err != nil {
				return nil, fmt.Errorf("visual_evidence.screenshots[%d].path: %w", idx, err)
			}
			item.Path = cleanPath
		}
		if item.ImgKey == "" && item.Path == "" && item.PreviewURL == "" {
			return nil, fmt.Errorf("visual_evidence.screenshots[%d]: must specify at least one of img_key, path, or preview_url", idx)
		}
		out.Screenshots = append(out.Screenshots, item)
	}

	for idx, m := range in.Metrics {
		if len(out.Metrics) >= visualEvidenceMaxMetrics {
			break
		}
		metric := clipWordSafe(oneLine(m.Metric), visualEvidenceMetricMaxRunes)
		before := clipWordSafe(oneLine(m.Before), visualEvidenceValueMaxRunes)
		after := clipWordSafe(oneLine(m.After), visualEvidenceValueMaxRunes)
		delta := clipWordSafe(oneLine(m.Delta), visualEvidenceDeltaMaxRunes)
		rawStatus := strings.TrimSpace(m.Status)
		status := normalizeVisualMetricStatus(rawStatus)
		if rawStatus != "" && status == "" {
			return nil, fmt.Errorf("visual_evidence.metrics[%d].status: must be one of improved, regressed, unchanged, pass, fail, warn", idx)
		}
		if metric == "" || (before == "" && after == "") {
			return nil, fmt.Errorf("visual_evidence.metrics[%d]: metric and at least one of before/after are required", idx)
		}
		out.Metrics = append(out.Metrics, visualMetricRow{
			Metric: metric,
			Before: before,
			After:  after,
			Delta:  delta,
			Status: status,
		})
	}

	seenURLs := map[string]bool{}
	for idx, lk := range in.Links {
		if len(out.Links) >= visualEvidenceMaxLinks {
			break
		}
		rawURL := strings.TrimSpace(lk.URL)
		normURL, ok := botcard.NormalizeVisualURL(rawURL)
		if !ok {
			return nil, fmt.Errorf("visual_evidence.links[%d].url: must be a valid http(s) URL without whitespace or control characters", idx)
		}
		rawKind := lk.Kind
		kind := normalizeVisualLinkKind(rawKind)
		if strings.TrimSpace(string(rawKind)) != "" && kind == "" {
			return nil, fmt.Errorf("visual_evidence.links[%d].kind: must be one of preview, recording, report, dashboard, diff", idx)
		}
		if seenURLs[normURL] {
			continue
		}
		seenURLs[normURL] = true
		label := clipWordSafe(oneLine(lk.Label), visualEvidenceLabelMaxRunes)
		if label == "" {
			label = visualLinkFallbackLabel(normURL)
		}
		out.Links = append(out.Links, visualLink{
			Label: label,
			URL:   normURL,
			Kind:  kind,
		})
	}

	if !out.HasAny() {
		return nil, nil
	}
	return out, nil
}

// ---- Privacy / Isolation Gate & Bounded Fail-Open Image Upload ----

// askPolicyBlocked reports whether task t or its pending ask a must be withheld from outbound
// Feishu surfaces (including uploading visual evidence to Feishu cloud, embedding visual evidence
// on Feishu decision cards, and listing tasks on Feishu batch decision cards). It fails closed on
// track/space isolation (Health/Redact/ConfirmOutbound), store lookup errors (via todoPolicyBlocked),
// private "Just me" turns across the ask and all bound agents/conversations, and content-level
// exitPolicy matches (including text inside a.VisualEvidence).
func (s *Service) askPolicyBlocked(ctx context.Context, t Todo, a *acceptAsk) bool {
	hintMachine := ""
	if a != nil && strings.TrimSpace(a.MachineID) != "" {
		hintMachine = strings.TrimSpace(a.MachineID)
	} else if ag := lastAgent(t); ag.MachineID != "" {
		hintMachine = ag.MachineID
	}
	if s.todoPolicyBlocked(ctx, hintMachine, t) {
		return true
	}

	cfg := s.settings(ctx)
	checkJustMeSession := func(sid string) bool {
		if sid == "" {
			return false
		}
		for _, m := range []string{hintMachine, cfg.MachineID, cfg.mainRouteMachine(), s.conversationMachine(ctx, sid, "")} {
			if m != "" && s.justMeNow(m, sid) {
				return true
			}
		}
		return false
	}
	if a != nil && a.MachineID != "" && a.SessionID != "" && s.justMeNow(a.MachineID, a.SessionID) {
		return true
	}
	if checkJustMeSession(t.Origin) {
		return true
	}
	if t.Supervision != nil && t.Supervision.Supervisor != "" && checkJustMeSession(t.Supervision.Supervisor) {
		return true
	}
	for _, ag := range t.Agents {
		if ag.MachineID != "" && ag.SessionID != "" && s.justMeNow(ag.MachineID, ag.SessionID) {
			return true
		}
		if ag.Cwd != "" {
			if sp := identity.SpaceAt(ag.Cwd); sp != "" {
				if pol := s.trackPolicy(ctx, sp); pol.ConfirmOutbound || pol.Redact {
					return true
				}
			}
		}
		if ag.SessionID != "" && s.sessionSpacePolicyBlocked(ctx, ag.MachineID, ag.SessionID) {
			return true
		}
	}

	var visualText string
	var parts []string
	if title := strings.TrimSpace(t.Title); title != "" {
		parts = append(parts, title)
	}
	if notes := strings.TrimSpace(t.Notes); notes != "" {
		parts = append(parts, notes)
	}
	if a != nil {
		if h, d := decisionHeadlineAndDetail(a); h != "" || d != "" {
			parts = append(parts, h, d)
		}
		if r := strings.TrimSpace(a.Reason); r != "" {
			parts = append(parts, r)
		}
		if c := fullCostOfWaiting(a); c != "" {
			parts = append(parts, c)
		}
		for _, o := range a.Options {
			parts = append(parts, o.Label, o.LeadsTo)
		}
		if vt := a.VisualEvidence.PolicyText(); vt != "" {
			visualText = vt
			parts = append(parts, vt)
		}
	}
	combinedText := strings.Join(parts, "\n")
	if combinedText == "" {
		return false
	}

	sessionID := t.Origin
	if sessionID == "" && t.Supervision != nil {
		sessionID = t.Supervision.Supervisor
	}
	checkExit := func(sid, space string) bool {
		// Inspect visual evidence text directly first so long task notes cannot clip it past infoTagTurnText.
		if visualText != "" {
			if pol := s.exitPolicy(ctx, visualText, sid, space); pol.Redact || pol.ConfirmOutbound {
				return true
			}
		}
		if pol := s.exitPolicy(ctx, combinedText, sid, space); pol.Redact || pol.ConfirmOutbound {
			return true
		}
		return false
	}
	space, _ := s.selfSpace(ctx, sessionID)
	if checkExit(sessionID, space) {
		return true
	}
	if t.Supervision != nil && t.Supervision.Supervisor != "" && t.Supervision.Supervisor != sessionID {
		supSpace, _ := s.selfSpace(ctx, t.Supervision.Supervisor)
		if checkExit(t.Supervision.Supervisor, supSpace) {
			return true
		}
	}
	for _, sp := range t.Spaces {
		if checkExit(sessionID, sp.Space) {
			return true
		}
	}
	for _, ag := range t.Agents {
		if sp := identity.SpaceAt(ag.Cwd); sp != "" {
			if checkExit(sessionID, sp) {
				return true
			}
		}
	}
	return false
}

// prepareVisualEvidence resolves any local/agent-machine screenshot paths in a.VisualEvidence into
// Feishu img_keys before posting a decision card. It enforces the fail-closed privacy gate BEFORE
// any local file read, node file.chunk RPC, or Feishu upload, operates on a deep clone to avoid
// sharing mutable pointers across goroutines, and degrades strictly fail-open per screenshot so
// upload or file errors NEVER block or fail sending the decision card.
func (s *Service) prepareVisualEvidence(ctx context.Context, t Todo, a *acceptAsk) bool {
	if a == nil || a.VisualEvidence == nil || len(a.VisualEvidence.Screenshots) == 0 {
		return false
	}
	if s.askPolicyBlocked(ctx, t, a) {
		s.logf("task %s: visual evidence upload skipped by privacy/isolation policy", t.ID)
		return false
	}
	needsWork := false
	for i := range a.VisualEvidence.Screenshots {
		if i >= visualEvidenceMaxScreenshots {
			break
		}
		ss := a.VisualEvidence.Screenshots[i]
		if !botcard.ValidImageKey(strings.TrimSpace(ss.ImgKey)) && strings.TrimSpace(ss.Path) != "" {
			needsWork = true
			break
		}
	}
	if !needsWork {
		return false
	}

	totalCtx, totalCancel := context.WithTimeout(ctx, visualEvidenceTotalTimeout)
	defer totalCancel()

	ve := a.VisualEvidence.Clone()
	changed := false
	limit := min(len(ve.Screenshots), visualEvidenceMaxScreenshots)
	for i := 0; i < limit; i++ {
		ss := &ve.Screenshots[i]
		if botcard.ValidImageKey(strings.TrimSpace(ss.ImgKey)) || strings.TrimSpace(ss.Path) == "" {
			continue
		}
		if totalCtx.Err() != nil {
			ss.UploadError = "timeout"
			changed = true
			continue
		}
		imgCtx, imgCancel := context.WithTimeout(totalCtx, visualEvidencePerImageTimeout)
		name, data, code, err := s.readVisualScreenshotBytes(imgCtx, t, *ss)
		if err != nil {
			imgCancel()
			ss.UploadError = code
			changed = true
			s.logf("task %s: visual evidence screenshot[%d] degraded (%s): %v", t.ID, i, code, err)
			continue
		}
		var res struct {
			ImageKey string `json:"image_key"`
		}
		err = s.appCall(imgCtx, AppFeishu, FeishuUploadImage, map[string]any{
			"name": name,
			"data": data,
		}, &res)
		imgCancel()
		if err != nil || !botcard.ValidImageKey(res.ImageKey) {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(imgCtx.Err(), context.DeadlineExceeded) || errors.Is(totalCtx.Err(), context.DeadlineExceeded) {
				ss.UploadError = "timeout"
			} else {
				ss.UploadError = "upload_failed"
			}
			changed = true
			s.logf("task %s: visual evidence screenshot[%d] upload degraded (%s): %v", t.ID, i, ss.UploadError, err)
			continue
		}
		ss.ImgKey = res.ImageKey
		ss.UploadError = ""
		changed = true
	}
	if changed {
		a.VisualEvidence = ve
	}
	return changed
}

func (s *Service) readVisualScreenshotBytes(ctx context.Context, t Todo, ss visualScreenshot) (name string, data []byte, errCode string, err error) {
	cleanPath, syntaxErr := validateVisualImagePathSyntax(ss.Path)
	if syntaxErr != nil {
		return "", nil, "invalid_path", syntaxErr
	}
	root := strings.TrimSpace(s.visualEvidenceRoot)
	reqMachine := strings.TrimSpace(ss.MachineID)
	hubMachine := strings.TrimSpace(s.settings(ctx).MachineID)
	// When a hub-local artifact root is configured and the request targets the local hub (either
	// implicitly with empty machine_id or explicitly naming hubMachine), ALWAYS enforce local root
	// containment so setting machine_id cannot bypass visualEvidenceRoot.
	if root != "" && (reqMachine == "" || (hubMachine != "" && s.sameMachine(reqMachine, hubMachine))) {
		return readContainedLocalImage(root, cleanPath)
	}
	// Never read uncontained arbitrary paths from the assistant host's filesystem or personal home
	// directories. Remote agent artifacts require an absolute canonical path strictly inside a
	// task-bound agent's working directory (TodoAgent.Cwd) and are fetched via node file.chunk RPC
	// (which also enforces node/pathguard.go secret protections; note PERSONA_HOME/task-workspaces
	// and repos are node-internal control directories kept off-limits by pathguard.go).
	if !strings.HasPrefix(cleanPath, "/") {
		return "", nil, "invalid_path", errors.New("remote image path must be an absolute path inside the task workspace")
	}
	normPath := path.Clean(cleanPath)
	if normPath != cleanPath {
		return "", nil, "invalid_path", errors.New("image path must be canonical")
	}
	machine, allowedCwds, ok := s.visualEvidenceRemoteTarget(t, reqMachine)
	if !ok {
		return "", nil, "invalid_path", errors.New("machine is not bound to a workspace of this task")
	}
	if !pathStrictlyUnderAny(normPath, allowedCwds) {
		return "", nil, "invalid_path", errors.New("image path is outside the task's bound agent workspace")
	}
	return s.readTaskMachineImage(ctx, machine, normPath)
}

// visualEvidenceRemoteTarget resolves the remote task-bound machine and its valid non-root agent
// workspace directories permitted to serve a screenshot via node file.chunk RPC. It NEVER grants
// implicit access to hubMachine unless a task agent is explicitly bound there with a non-root Cwd.
func (s *Service) visualEvidenceRemoteTarget(t Todo, requested string) (machine string, cwds []string, ok bool) {
	requested = strings.TrimSpace(requested)
	validCwd := func(raw string) (string, bool) {
		c := strings.TrimSpace(raw)
		if c == "" || strings.ContainsRune(c, '\\') || strings.HasPrefix(c, "~") || !strings.HasPrefix(c, "/") {
			return "", false
		}
		for _, seg := range strings.Split(c, "/") {
			if seg == ".." {
				return "", false
			}
		}
		c = path.Clean(c)
		if c == "/" || c == "." || c == "" {
			return "", false
		}
		return c, true
	}

	targetMachine := requested
	if targetMachine == "" {
		if ag := lastAgent(t); ag.MachineID != "" {
			if _, okCwd := validCwd(ag.Cwd); okCwd {
				targetMachine = ag.MachineID
			}
		}
		if targetMachine == "" {
			for i := len(t.Agents) - 1; i >= 0; i-- {
				if t.Agents[i].MachineID != "" {
					if _, okCwd := validCwd(t.Agents[i].Cwd); okCwd {
						targetMachine = t.Agents[i].MachineID
						break
					}
				}
			}
		}
	}
	if targetMachine == "" {
		return "", nil, false
	}

	seen := map[string]bool{}
	var canonicalMachine string
	for _, ag := range t.Agents {
		if ag.MachineID == "" {
			continue
		}
		if ag.MachineID != targetMachine && !s.sameMachine(targetMachine, ag.MachineID) {
			continue
		}
		if canonicalMachine == "" {
			canonicalMachine = ag.MachineID
		}
		if c, okCwd := validCwd(ag.Cwd); okCwd && !seen[c] {
			seen[c] = true
			cwds = append(cwds, c)
		}
	}
	if canonicalMachine == "" || len(cwds) == 0 {
		return "", nil, false
	}
	return canonicalMachine, cwds, true
}

func pathStrictlyUnderAny(cleanAbs string, allowedRoots []string) bool {
	if !strings.HasPrefix(cleanAbs, "/") {
		return false
	}
	for _, root := range allowedRoots {
		if root == "" || root == "/" {
			continue
		}
		prefix := strings.TrimRight(root, "/") + "/"
		if strings.HasPrefix(cleanAbs, prefix) && len(cleanAbs) > len(prefix) {
			return true
		}
	}
	return false
}

// readContainedLocalImage reads an image strictly contained inside root (localimage.Read: os.OpenRoot, the root's real
// path, regular files, the 5 MiB cap and PNG/JPEG/WebP/GIF magic bytes) and names it for an attachment.
func readContainedLocalImage(root, relOrAbs string) (string, []byte, string, error) {
	rel, data, code, err := localimage.Read(root, relOrAbs)
	if err != nil {
		return "", nil, code, err
	}
	name := sanitizeAttachmentName(filepath.Base(rel))
	if name == "" {
		name = "evidence.png"
	}
	return name, data, "", nil
}

// readTaskMachineImage reads a bounded image file from machine via Persona's node file.chunk RPC
// (which applies node pathguard rules), enforcing <= 5 MiB size and real image magic bytes.
func (s *Service) readTaskMachineImage(ctx context.Context, machine, p string) (string, []byte, string, error) {
	var head proto.FileChunk
	if err := s.call(ctx, machine, "file.chunk", proto.FileChunkRequest{Path: p}, &head); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return "", nil, "timeout", err
		}
		return "", nil, "read_failed", err
	}
	if head.Size <= 0 {
		return "", nil, "invalid_format", errors.New("image file is empty")
	}
	if head.Size > visualEvidenceMaxImageBytes {
		return "", nil, "too_large", fmt.Errorf("image exceeds %d MiB limit", visualEvidenceMaxImageBytes>>20)
	}
	data := make([]byte, 0, min(head.Size, int64(proto.FileDownloadChunkBytes)))
	for int64(len(data)) < head.Size {
		var chunk proto.FileChunk
		remaining := head.Size - int64(len(data))
		req := proto.FileChunkRequest{
			Path:     p,
			Offset:   int64(len(data)),
			Length:   int(min(int64(proto.FileDownloadChunkBytes), remaining)),
			Revision: head.Revision,
		}
		if err := s.call(ctx, machine, "file.chunk", req, &chunk); err != nil {
			if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				return "", nil, "timeout", err
			}
			return "", nil, "read_failed", err
		}
		if len(chunk.Data) == 0 {
			return "", nil, "read_failed", errors.New("image stream ended early")
		}
		if int64(len(chunk.Data)) > visualEvidenceMaxImageBytes-int64(len(data)) || int64(len(chunk.Data)) > remaining {
			return "", nil, "too_large", errors.New("image exceeded size limit while reading")
		}
		data = append(data, chunk.Data...)
	}
	if _, _, ok := botcard.DetectImageMIME(data); !ok {
		return "", nil, "invalid_format", errors.New("file bytes are not PNG, JPEG, WebP, or GIF")
	}
	name := sanitizeAttachmentName(head.Name)
	if name == "" {
		name = sanitizeAttachmentName(p)
	}
	if name == "" {
		name = "evidence.png"
	}
	return name, data, "", nil
}

// ---- Card & Plain-Text Rendering ----

func visualEvidenceSummary(l i18n.Lang, ve *visualEvidence) string {
	if !ve.HasAny() {
		return ""
	}
	var parts []string
	if n := min(len(ve.Screenshots), visualEvidenceMaxScreenshots); n > 0 {
		parts = append(parts, i18n.T(l, "assistant-reports.decision_visual_count_screenshots", i18n.Args{"count": n}))
	}
	if n := len(visualMetricRowsFiltered(ve)); n > 0 {
		parts = append(parts, i18n.T(l, "assistant-reports.decision_visual_count_metrics", i18n.Args{"count": n}))
	}
	validLinks := 0
	seen := map[string]bool{}
	for _, lk := range ve.Links {
		if validLinks >= visualEvidenceMaxLinks {
			break
		}
		if u, ok := botcard.NormalizeVisualURL(strings.TrimSpace(lk.URL)); ok && !seen[u] {
			seen[u] = true
			validLinks++
		}
	}
	if validLinks > 0 {
		parts = append(parts, i18n.T(l, "assistant-reports.decision_visual_count_links", i18n.Args{"count": validLinks}))
	}
	return strings.Join(parts, " · ")
}

func visualEvidenceMetaCue(l i18n.Lang, ve *visualEvidence) string {
	summary := visualEvidenceSummary(l, ve)
	if summary == "" {
		return ""
	}
	return i18n.T(l, "assistant-reports.decision_visual_cue", i18n.Args{"summary": summary})
}

func visualEvidencePanelTitle(l i18n.Lang, ve *visualEvidence, hasFollowUp bool) string {
	if hasFollowUp {
		return i18n.T(l, "assistant-reports.decision_details_visual_with_send_title")
	}
	summary := visualEvidenceSummary(l, ve)
	if summary == "" {
		return i18n.T(l, "assistant-reports.decision_details_title")
	}
	return i18n.T(l, "assistant-reports.decision_details_visual_title", i18n.Args{"summary": summary})
}

func visualLinkKindLabel(l i18n.Lang, kind proto.TodoCardLinkKind) string {
	switch normalizeVisualLinkKind(kind) {
	case "preview":
		return i18n.T(l, "assistant-reports.decision_visual_link_kind_preview")
	case "recording":
		return i18n.T(l, "assistant-reports.decision_visual_link_kind_recording")
	case "report":
		return i18n.T(l, "assistant-reports.decision_visual_link_kind_report")
	case "dashboard":
		return i18n.T(l, "assistant-reports.decision_visual_link_kind_dashboard")
	case "diff":
		return i18n.T(l, "assistant-reports.decision_visual_link_kind_diff")
	default:
		return ""
	}
}

func formatVisualMetricDelta(delta, status string) string {
	d := clipWordSafe(oneLine(delta), visualEvidenceDeltaMaxRunes)
	var badge string
	switch normalizeVisualMetricStatus(status) {
	case "improved", "pass":
		badge = "✅"
	case "regressed", "fail":
		badge = "❌"
	case "warn":
		badge = "⚠️"
	case "unchanged":
		badge = "➖"
	}
	switch {
	case badge != "" && d != "":
		return badge + " " + d
	case badge != "":
		return badge
	default:
		return d
	}
}

func visualMetricRowsFiltered(ve *visualEvidence) []visualMetricRow {
	if ve == nil || len(ve.Metrics) == 0 {
		return nil
	}
	rows := make([]visualMetricRow, 0, min(len(ve.Metrics), visualEvidenceMaxMetrics))
	for _, m := range ve.Metrics {
		if len(rows) >= visualEvidenceMaxMetrics {
			break
		}
		metric := clipWordSafe(oneLine(m.Metric), visualEvidenceMetricMaxRunes)
		before := clipWordSafe(oneLine(m.Before), visualEvidenceValueMaxRunes)
		after := clipWordSafe(oneLine(m.After), visualEvidenceValueMaxRunes)
		if metric == "" || (before == "" && after == "") {
			continue
		}
		rows = append(rows, visualMetricRow{
			Metric: metric,
			Before: before,
			After:  after,
			Delta:  clipWordSafe(oneLine(m.Delta), visualEvidenceDeltaMaxRunes),
			Status: normalizeVisualMetricStatus(m.Status),
		})
	}
	return rows
}

// visualMetricsColumnElements renders before/after metric comparisons as Card JSON 2.0 weighted
// column_set rows legal inside a collapsible_panel (where tag="table" is forbidden by Feishu).
func visualMetricsColumnElements(l i18n.Lang, rows []visualMetricRow) []map[string]any {
	if len(rows) == 0 {
		return nil
	}
	hasDelta := false
	for _, r := range rows {
		if r.Delta != "" || r.Status != "" {
			hasDelta = true
			break
		}
	}
	headers := []string{
		i18n.T(l, "assistant-reports.decision_visual_col_metric"),
		i18n.T(l, "assistant-reports.decision_visual_col_before"),
		i18n.T(l, "assistant-reports.decision_visual_col_after"),
	}
	weights := []int{2, 1, 1}
	if hasDelta {
		headers = append(headers, i18n.T(l, "assistant-reports.decision_visual_col_delta"))
		weights = append(weights, 1)
	}
	out := make([]map[string]any, 0, len(rows)+1)
	if hdr := botcard.MetricColumnsRow(headers, weights, true); hdr != nil {
		out = append(out, hdr)
	}
	for _, r := range rows {
		cells := []string{r.Metric, r.Before, r.After}
		if hasDelta {
			cells = append(cells, formatVisualMetricDelta(r.Delta, r.Status))
		}
		if rowEl := botcard.MetricColumnsRow(cells, weights, false); rowEl != nil {
			out = append(out, rowEl)
		}
	}
	return out
}

func visualMetricsBulletMarkdown(l i18n.Lang, rows []visualMetricRow) string {
	if len(rows) == 0 {
		return ""
	}
	lines := []string{i18n.T(l, "assistant-reports.decision_visual_metrics_heading")}
	for _, r := range rows {
		line := "- **" + botcard.EscapeMarkdownSafe(r.Metric) + "**: " +
			botcard.EscapeMarkdownSafe(r.Before) + " → " + botcard.EscapeMarkdownSafe(r.After)
		if d := formatVisualMetricDelta(r.Delta, r.Status); d != "" {
			line += " (" + botcard.EscapeMarkdownSafe(d) + ")"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// visualEvidencePanelElements builds the Card JSON 2.0 elements placed inside the decision card's
// bordered collapsible panel: compact before/after metric comparison rows (weighted column_set
// rows legal inside collapsible_panel, degrading to bullet markdown when component/byte budget is
// tight), screenshots (native img blocks when a valid img_key is available, or graceful
// preview-link / plain-text notes on degradation), and direct preview/recording links.
func visualEvidencePanelElements(l i18n.Lang, ve *visualEvidence, useColumns bool) []map[string]any {
	if !ve.HasAny() {
		return nil
	}
	var els []map[string]any

	// 1. Before / After metric comparison (column_set rows or compact bullet fallback when tight).
	if rows := visualMetricRowsFiltered(ve); len(rows) > 0 {
		if useColumns {
			els = append(els, botcard.MarkdownBlock(i18n.T(l, "assistant-reports.decision_visual_metrics_heading")))
			els = append(els, visualMetricsColumnElements(l, rows)...)
		} else {
			els = append(els, botcard.MarkdownBlock(visualMetricsBulletMarkdown(l, rows)))
		}
	}

	// 2. Visual captures (screenshots with img_key or graceful fallback).
	if len(ve.Screenshots) > 0 {
		limit := min(len(ve.Screenshots), visualEvidenceMaxScreenshots)
		var pendingLines []string
		headingAdded := false
		ensureHeading := func() {
			if !headingAdded {
				pendingLines = append(pendingLines, i18n.T(l, "assistant-reports.decision_visual_screenshots_heading"))
				headingAdded = true
			}
		}
		flushLines := func() {
			if len(pendingLines) > 0 {
				els = append(els, botcard.MarkdownBlock(strings.Join(pendingLines, "\n")))
				pendingLines = nil
			}
		}
		for i := 0; i < limit; i++ {
			ss := ve.Screenshots[i]
			label := clipWordSafe(oneLine(ss.Label), visualEvidenceLabelMaxRunes)
			if label == "" {
				label = i18n.T(l, "assistant-reports.decision_visual_screenshot_default", i18n.Args{"n": i + 1})
			}
			caption := clipWordSafe(oneLine(ss.Caption), visualEvidenceCaptionMaxRunes)
			safePreview, hasPreview := botcard.NormalizeVisualURL(strings.TrimSpace(ss.PreviewURL))
			imgKey := strings.TrimSpace(ss.ImgKey)

			ensureHeading()
			if botcard.ValidImageKey(imgKey) {
				line := "**" + botcard.EscapeMarkdownSafe(label) + "**"
				if caption != "" {
					line += " — " + botcard.EscapeMarkdownSafe(caption)
				}
				if hasPreview {
					line += " · [" + botcard.EscapeMarkdownSafe(i18n.T(l, "assistant-reports.decision_visual_link_kind_preview")) + "](" + safePreview + ")"
				}
				pendingLines = append(pendingLines, line)
				flushLines()
				alt := label
				if caption != "" {
					alt = label + ": " + caption
				}
				if img := botcard.ImageBlock(imgKey, alt); img != nil {
					els = append(els, img)
				}
				continue
			}

			// Graceful degradation: never expose local filesystem paths or raw OS errors.
			line := "- **" + botcard.EscapeMarkdownSafe(label) + "**"
			if caption != "" {
				line += " — " + botcard.EscapeMarkdownSafe(caption)
			}
			if hasPreview {
				linkMD := "[" + botcard.EscapeMarkdownSafe(label) + "](" + safePreview + ")"
				line += " · " + i18n.T(l, "assistant-reports.decision_visual_screenshot_fallback_link", i18n.Args{"link": linkMD})
			} else {
				line += " · " + botcard.EscapeMarkdownSafe(i18n.T(l, "assistant-reports.decision_visual_screenshot_unavailable"))
			}
			pendingLines = append(pendingLines, line)
		}
		flushLines()
	}

	// 3. Preview / recording / report direct links (http/https only).
	if len(ve.Links) > 0 {
		var linkLines []string
		seen := map[string]bool{}
		for _, lk := range ve.Links {
			if len(linkLines) >= visualEvidenceMaxLinks {
				break
			}
			safeURL, ok := botcard.NormalizeVisualURL(strings.TrimSpace(lk.URL))
			if !ok || seen[safeURL] {
				continue
			}
			seen[safeURL] = true
			label := clipWordSafe(oneLine(lk.Label), visualEvidenceLabelMaxRunes)
			if label == "" {
				label = visualLinkFallbackLabel(safeURL)
			}
			kindPrefix := ""
			if kindLabel := visualLinkKindLabel(l, lk.Kind); kindLabel != "" {
				kindPrefix = botcard.EscapeMarkdownSafe(kindLabel) + ": "
			}
			linkLines = append(linkLines, "- "+kindPrefix+"["+botcard.EscapeMarkdownSafe(label)+"]("+safeURL+")")
		}
		if len(linkLines) > 0 {
			block := i18n.T(l, "assistant-reports.decision_visual_links_heading") + "\n" + strings.Join(linkLines, "\n")
			els = append(els, botcard.MarkdownBlock(block))
		}
	}

	return els
}

// appendBoundedDecisionPanel attaches the bordered collapsible_panel carrying optional visual
// evidence elements plus text detail sections while guaranteeing the finished Feishu Card JSON 2.0
// (including its actual trailing note, link buttons measured dynamically via buildTail, and
// workbench stamp headroom) stays strictly within botcard.MaxFeishuCardComponents (200) and
// botcard.MaxBytes (24000).
func appendBoundedDecisionPanel(c *botcard.Card, l i18n.Lang, title string, ve *visualEvidence, detailSections []string, buildTail func(*botcard.Card)) {
	if !ve.HasAny() {
		if len(detailSections) > 0 {
			c.Panel(title, false, strings.Join(detailSections, "\n\n"))
		}
		return
	}
	var tailComps, tailBytes int
	if buildTail != nil {
		tailProbe := botcard.NewCard("", "", "")
		buildTail(tailProbe)
		tailComps = botcard.CountComponents(tailProbe.Body.Elements)
		tailBytes = botcard.ElementBytes(buildTail)
	}
	// Reserve headroom for extmgr's decorateFeishuDMCard workbench stamp button (+3 components, ~600 B).
	const (
		stampReserveComponents = 4
		stampReserveBytes      = 700
	)
	reserveComponents := tailComps + stampReserveComponents
	reserveBytes := tailBytes + stampReserveBytes
	baseComps := botcard.CountComponents(c.Body.Elements)
	baseBytes := len(c.JSON())
	fits := func(elems []map[string]any) bool {
		if len(elems) == 0 {
			return false
		}
		probe := botcard.NewCard("", "", "")
		probe.PanelElements(title, false, elems...)
		panelComps := botcard.CountComponents(probe.Body.Elements)
		if baseComps+panelComps+reserveComponents > botcard.MaxFeishuCardComponents {
			return false
		}
		panelBytes := botcard.ElementBytes(func(tmp *botcard.Card) {
			tmp.PanelElements(title, false, elems...)
		})
		return baseBytes+panelBytes+reserveBytes <= botcard.MaxBytes
	}

	buildElems := func(useColumns bool, details []string) []map[string]any {
		var elems []map[string]any
		elems = append(elems, visualEvidencePanelElements(l, ve, useColumns)...)
		if len(details) > 0 {
			elems = append(elems, botcard.MarkdownBlock(strings.Join(details, "\n\n")))
		}
		return elems
	}

	// Fast path: full visual column_set metrics + screenshots + links + all text details fit cleanly.
	if elems := buildElems(true, detailSections); fits(elems) {
		c.PanelElements(title, false, elems...)
		return
	}
	// Degrade metric column_set rows to compact bullet markdown when component or byte budget is tight.
	if elems := buildElems(false, detailSections); fits(elems) {
		c.PanelElements(title, false, elems...)
		return
	}
	// Drop trailing text detail sections progressively while keeping visual evidence intact.
	keptDetails := append([]string(nil), detailSections...)
	for len(keptDetails) > 0 {
		keptDetails = keptDetails[:len(keptDetails)-1]
		if elems := buildElems(false, keptDetails); fits(elems) {
			c.PanelElements(title, false, elems...)
			return
		}
	}
	// Last resort: drop trailing elements from visual evidence until within caps.
	vis := visualEvidencePanelElements(l, ve, false)
	for len(vis) > 0 {
		if fits(vis) {
			c.PanelElements(title, false, vis...)
			return
		}
		vis = vis[:len(vis)-1]
	}
}

// formatVisualEvidencePlain renders a concise plain-text summary of ve for Web/App question
// views (todoAsk.Question) and push notifications (decisionLines), without leaking local paths.
func formatVisualEvidencePlain(l i18n.Lang, ve *visualEvidence) string {
	if !ve.HasAny() {
		return ""
	}
	var sections []string
	if rows := visualMetricRowsFiltered(ve); len(rows) > 0 {
		lines := []string{strings.Trim(i18n.T(l, "assistant-reports.decision_visual_metrics_heading"), "*")}
		for _, r := range rows {
			line := "- " + r.Metric + ": " + r.Before + " → " + r.After
			if d := formatVisualMetricDelta(r.Delta, r.Status); d != "" {
				line += " (" + d + ")"
			}
			lines = append(lines, line)
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	if len(ve.Screenshots) > 0 {
		limit := min(len(ve.Screenshots), visualEvidenceMaxScreenshots)
		lines := []string{strings.Trim(i18n.T(l, "assistant-reports.decision_visual_screenshots_heading"), "*")}
		for i := 0; i < limit; i++ {
			ss := ve.Screenshots[i]
			label := clipWordSafe(oneLine(ss.Label), visualEvidenceLabelMaxRunes)
			if label == "" {
				label = i18n.T(l, "assistant-reports.decision_visual_screenshot_default", i18n.Args{"n": i + 1})
			}
			line := "- " + label
			if capText := clipWordSafe(oneLine(ss.Caption), visualEvidenceCaptionMaxRunes); capText != "" {
				line += ": " + capText
			}
			if safeURL, ok := botcard.NormalizeVisualURL(strings.TrimSpace(ss.PreviewURL)); ok {
				line += " (" + safeURL + ")"
			}
			lines = append(lines, line)
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	if len(ve.Links) > 0 {
		seen := map[string]bool{}
		var linkLines []string
		for _, lk := range ve.Links {
			if len(linkLines) >= visualEvidenceMaxLinks {
				break
			}
			safeURL, ok := botcard.NormalizeVisualURL(strings.TrimSpace(lk.URL))
			if !ok || seen[safeURL] {
				continue
			}
			seen[safeURL] = true
			label := clipWordSafe(oneLine(lk.Label), visualEvidenceLabelMaxRunes)
			if label == "" {
				label = visualLinkFallbackLabel(safeURL)
			}
			prefix := ""
			if kindLabel := visualLinkKindLabel(l, lk.Kind); kindLabel != "" {
				prefix = "[" + kindLabel + "] "
			}
			linkLines = append(linkLines, "- "+prefix+label+": "+safeURL)
		}
		if len(linkLines) > 0 {
			sections = append(sections, strings.Trim(i18n.T(l, "assistant-reports.decision_visual_links_heading"), "*")+"\n"+strings.Join(linkLines, "\n"))
		}
	}
	return strings.Join(sections, "\n\n")
}
