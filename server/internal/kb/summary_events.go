package kb

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// SummarySourceEntity resolves a retain source ID back to its local entity. The provider limits source IDs to 128
// bytes, so the coordinate uses the singular kind and the canonical ID instead of the full summary path.
func SummarySourceEntity(source string) (kind, id string, ok bool) {
	prefix, id, ok := strings.Cut(source, ":")
	if len(source) > 128 || !ok || id == "" || SafeID(id) != id {
		return "", "", false
	}
	switch prefix {
	case "project":
		return KindProject, id, true
	case "person":
		return KindPerson, id, true
	case "chat":
		return KindChat, id, true
	}
	if kind := privateSummaryKind(prefix); kind != "" {
		return kind, id, true
	}
	return "", "", false
}

// publishSummary runs under applyMu after the user edit commits. A retry can publish a missing receipt, but an old
// op_id cannot publish a different summary that was written after it.
func (s *Store) publishSummary(kind, id, summary string) error {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	return s.publishSummaryLocked(kind, id, replaySummaryBody(kind, summary))
}

// Pin the committed bytes and classification under metaMu. The journal deduplicates retries of the same revision.
func (s *Store) publishSummaryLocked(kind, id string, body []byte) error {
	if !s.recordEvents() {
		return nil
	}
	source := summarySourceID(kind, id)
	if source == "" {
		return nil
	}
	material, err := s.readSummaryLocked(source)
	if err != nil || material.Ref.SourceID == "" {
		return err
	}
	if material.Ref.Digest != sourceDigest(body) {
		return nil
	}
	return s.publishSummaryRef(material.Ref)
}

func summarySourceID(kind, id string) string {
	switch kind {
	case KindProject:
		return "project:" + SafeID(id)
	case KindPerson:
		return "person:" + SafeID(id)
	case KindChat:
		return "chat:" + SafeID(id)
	}
	return ""
}

// Classification can change after the original receipt was acknowledged,
// without changing the file. Give the withdrawal its own journal identity.
func (s *Store) withdrawSummaryLocked(kind, id string, reason string) error {
	source := summarySourceID(kind, id)
	if source == "" || !s.recordEvents() {
		return nil
	}
	material, err := s.readSummaryLocked(source)
	if err != nil || material.Ref.SourceID == "" {
		return err
	}
	ref := material.Ref
	ref.SourceRevision = kbwire.SourceRevision("withdraw-" + reason + "-" + string(ref.SourceRevision))
	return s.publishSummaryRef(ref)
}

func (s *Store) publishSummaryRef(ref kbwire.DurableSourceRef) error {
	ref.ObservedAt = ref.ObservedAt.In(s.Zone())
	return s.publishSourceEvent(kbwire.DurableEvent{
		EventID: sourceEventID(ref), Kind: kbwire.SourceUpdated, ObservedAt: ref.ObservedAt,
		SourceRefs: []kbwire.DurableSourceRef{ref},
	})
}

// Republish statuses. Untyped string constants keep the domain-layer primitive and exported-record ratchets happy;
// callers must not treat every nil error as a successful publication: the batch trigger relies on the status to
// report real outcomes.
const (
	SummaryRepublished       = "published"
	SummaryRepublishExisting = "already_published"
	SummaryRepublishEmpty    = "empty"
	SummaryRepublishDisabled = "events_disabled"
)

// RepublishProjectSummary re-sends the receipt for the summary bytes currently on disk without changing the file.
// The caller already holds applyMu and is the owner path. All reads and the receipt append happen under metaMu so a
// concurrent background rewrite cannot swap classification or bytes between the eligibility check and the publish.
// Eligibility mirrors the retain lane's project checks so a receipt can never be published for a merged, ignored,
// reference-only, local-only or classified project. The final privacy and worker-grant gates still run when the
// event is consumed. Lock order: applyMu -> metaMu -> sourceEvents journal lock.
func (e *Engine) RepublishProjectSummary(id string) (slug, status string, err error) {
	project, err := e.findReplayProject(id)
	if err != nil {
		return "", "", err
	}
	if project == nil {
		return "", "", ErrNotFound
	}
	slug = project.Slug
	s := e.Store
	if !s.recordEvents() {
		return slug, SummaryRepublishDisabled, nil
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	// Re-read under the lock: the object from name resolution may already be stale after a concurrent rewrite.
	current, ok, err := s.ProjectStrict(slug)
	if err != nil {
		return slug, "", err
	}
	if !ok {
		return slug, "", ErrNotFound
	}
	if !current.Live() || current.Status == "ignored" || current.referenceOnly() || current.LocalOnly ||
		len(current.SensitiveCategories) != 0 {
		return slug, "", ErrInvalidProjectSource
	}
	material, err := s.readSummaryLocked("project:" + slug)
	if err != nil {
		return slug, "", err
	}
	if material.Ref.SourceID == "" || strings.TrimSpace(material.Content) == "" {
		return slug, SummaryRepublishEmpty, nil
	}
	exists, err := s.hasSourceRef(material.Ref)
	if err != nil {
		return slug, "", err
	}
	if exists {
		return slug, SummaryRepublishExisting, nil
	}
	if err := s.publishSummaryRef(material.Ref); err != nil {
		return slug, "", err
	}
	return slug, SummaryRepublished, nil
}

// ReadSummaryRef verifies a receipt against the current file and classification. A newer or deleted summary is
// settled without replaying any older text, even if a writer had staged the older request before a restart.
func (s *Store) ReadSummaryRef(ref kbwire.DurableSourceRef) (kbwire.RetainMaterial, kbwire.SourceAvailability, error) {
	if _, _, ok := SummarySourceEntity(string(ref.SourceID)); ref.Kind != kbwire.SourceSummary || !ok {
		return kbwire.RetainMaterial{}, kbwire.SourceUnverified, nil
	}
	if known, err := s.hasSourceRef(ref); !known || err != nil {
		return kbwire.RetainMaterial{}, kbwire.SourceUnverified, err
	}
	if strings.HasPrefix(string(ref.SourceRevision), "withdraw-") {
		return kbwire.RetainMaterial{}, kbwire.SourceUnavailable, nil
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	material, err := s.currentSummaryLocked(ref)
	if err != nil || material.Ref.SourceID == "" {
		return kbwire.RetainMaterial{}, kbwire.SourceUnavailable, err
	}
	if !material.Ref.Equal(ref) {
		return kbwire.RetainMaterial{}, kbwire.SourceSuperseded, nil
	}
	material.Ref.ObservedAt = ref.ObservedAt
	return material, kbwire.SourceAvailable, nil
}

func (s *Store) readSummaryLocked(source string) (kbwire.RetainMaterial, error) {
	kind, id, ok := SummarySourceEntity(source)
	if !ok {
		return kbwire.RetainMaterial{}, nil
	}
	ref := kbwire.DurableSourceRef{Kind: kbwire.SourceSummary, SourceID: kbwire.SourceID(source), SourceEpoch: "summary"}
	material := kbwire.RetainMaterial{ArchiveSource: kbwire.SourceSummary}
	switch kind {
	case KindProject:
		p, ok, err := s.ProjectStrict(id)
		if err != nil || !ok || SafeID(p.Slug) != id || !p.Live() || p.Status == "ignored" || p.referenceOnly() || p.LocalOnly {
			return kbwire.RetainMaterial{}, err
		}
		// Older consumers still mirror this receipt and treat it as an unavailable chat. The source ID cannot
		// match a chat archive identity, even if a chat has this ID.
		ref.ChatID = kbwire.ArchiveChatID("kb-summary-" + sourceDigest([]byte(source)))
		ref.SourceEpoch = kbwire.SourceEpoch(p.Created.UTC().Format(time.RFC3339Nano))
		material.Context = kbwire.RetainContext("Project summary", p.Name)
		material.Categories = p.SensitiveCategories
	case KindPerson:
		p, ok, err := s.PersonStrict(id)
		if err != nil || !ok || p.ID != id || p.Status == "ignored" {
			return kbwire.RetainMaterial{}, err
		}
		ref.ChatID = kbwire.ArchiveChatID("kb-summary-" + sourceDigest([]byte(source)))
		material.Connector = p.Connector
		material.Context = kbwire.RetainContext("Person summary", p.Name)
		material.Categories = p.SensitiveCategories
	case KindChat:
		chat, ok, err := s.ChatStrict(id)
		if err != nil || !ok || chat.ID != id {
			return kbwire.RetainMaterial{}, err
		}
		ref.ChatID = kbwire.ArchiveChatID(id)
		if chat.SourceEpoch != "" {
			ref.SourceEpoch = chat.SourceEpoch
		}
		material.Connector, material.ArchiveSource = chat.Connector, chat.Source
		material.Context = kbwire.RetainContext("Conversation summary", chat.Name)
		material.Categories = chat.SensitiveCategories
	default:
		return s.privateSummaryLocked(kind, id, ref)
	}
	path := s.path(kind, id, "summary.md")
	raw, ok, err := readRegularFileStrict(path)
	if err != nil || !ok {
		return kbwire.RetainMaterial{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return kbwire.RetainMaterial{}, err
	}
	ref.ObservedAt = info.ModTime().UTC()
	return summaryRevision(material, ref, raw), nil
}

func summaryRevision(material kbwire.RetainMaterial, ref kbwire.DurableSourceRef, raw []byte) kbwire.RetainMaterial {
	ref.Digest = sourceDigest(raw)
	// An unchanged write keeps the file's revision. A later return to the same text is a new event.
	ref.SourceRevision = kbwire.SourceRevision(fmt.Sprintf("%d-%s", ref.ObservedAt.UnixNano(), ref.Digest))
	material.Ref, material.Content = ref, string(raw)
	return material
}

// Publish only the body of the authenticated edit. Other timeline lines can
// have different grants. Pin the source and body (including any replay marker)
// so a retry can never pick up an unrelated edit or a later replacement.
func (s *Store) publishProjectLog(id string, u UserUpdate) error {
	if !s.recordEvents() {
		return nil
	}
	src := u.Source
	if src == "" {
		src = "Persona"
	}
	tail := logSep + src + logSep + sanitizeLogBody(src, u.Log)
	if u.OpID != "" {
		tail = keyedProjectLogRecord(src, u.Log, u.OpID).current
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	mat, err := s.projectLogMaterialLocked(id, tail, "")
	if err != nil || mat.Ref.SourceID == "" {
		return err
	}
	// The same content may be appended again at a different wall time.
	if known, err := s.matchSourceRef(mat.Ref, true); err != nil || known {
		return err
	}
	return s.publishSummaryRef(mat.Ref)
}

func (s *Store) currentSummaryLocked(ref kbwire.DurableSourceRef) (kbwire.RetainMaterial, error) {
	if kind, id, ok := SummarySourceEntity(string(ref.SourceID)); ok && kind == KindProject && strings.HasPrefix(string(ref.SourceRevision), "log-") {
		mat, err := s.projectLogMaterialLocked(id, "", ref.SourceRevision)
		// The caller verified the exact published receipt. Reuse its instant
		// when the unchanged local timestamp is read in another time zone.
		if mat.Ref.SourceRevision == ref.SourceRevision {
			mat.Ref.ObservedAt = ref.ObservedAt
		}
		return mat, err
	}
	if kind, id, ok := SummarySourceEntity(string(ref.SourceID)); ok && kind == KindProject && strings.HasPrefix(string(ref.SourceRevision), "decision-") {
		var current kbwire.RetainMaterial
		err := s.visitDecisionsLocked(id, func(_ string, m kbwire.RetainMaterial) error {
			if m.Ref.SourceRevision == ref.SourceRevision {
				current = m
			}
			return nil
		})
		return current, err
	}
	material, err := s.readSummaryLocked(string(ref.SourceID))
	if err != nil || material.Ref.SourceID == "" {
		return kbwire.RetainMaterial{}, err
	}
	text := material.Content
	// Keep a journal coordinate even when the replacement cannot be sent.
	// Recheck embedded links before dispatch without rewriting the digest.
	kind, _, _ := SummarySourceEntity(string(ref.SourceID))
	if len(text) > kbwire.RetainContentMost || !utf8.ValidString(text) || strings.TrimSpace(text) == "" ||
		kind == KindPerson && filterPersonSummary(text, nil, s.hiddenSummaryLink) != text {
		return kbwire.RetainMaterial{}, nil
	}
	return material, nil
}

func (s *Store) projectLogMaterialLocked(id, tail string, revision kbwire.SourceRevision) (kbwire.RetainMaterial, error) {
	var found kbwire.RetainMaterial
	err := s.visitProjectLogsLocked(id, tail, revision, func(m kbwire.RetainMaterial) bool {
		found = m
		return false
	})
	return found, err
}

// visitProjectLogsLocked visits matching rows newest first, using the same
// revision and legacy receipt rules for snapshot and single-row reads.
func (s *Store) visitProjectLogsLocked(id, tail string, revision kbwire.SourceRevision, visit func(kbwire.RetainMaterial) bool) error {
	p, ok, err := s.ProjectStrict(id)
	if err != nil || !ok || p.Slug != id || !p.Live() || p.Status == "ignored" || p.referenceOnly() || p.LocalOnly {
		return err
	}
	raw, exists, err := readRegularFileStrict(s.path(KindProject, id, "log.md"))
	if err != nil || !exists {
		return err
	}
	lines := bytes.Split(raw, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		line := string(lines[i])
		if len(line) <= 18 || !strings.HasPrefix(line, "- ") || tail != "" && line[18:] != tail {
			continue
		}
		// Rezone rewrites only the wall clock. Keep the author and replay
		// marker in the revision, and verify old full-line receipts exactly.
		rev := kbwire.SourceRevision("log-v2-" + sourceDigest(lines[i][18:]))
		if revision != "" && !strings.HasPrefix(string(revision), "log-v2-") {
			rev = kbwire.SourceRevision("log-" + sourceDigest(lines[i]))
		}
		if revision != "" && revision != rev {
			continue
		}
		stamp, err := time.ParseInLocation("2006-01-02 15:04", line[2:18], s.Zone())
		if err != nil {
			continue
		}
		_, body, ok := strings.Cut(strings.TrimPrefix(withoutReplayLogMarker(line)[18:], logSep), logSep)
		if !ok || body == "" || !utf8.ValidString(body) {
			continue
		}
		source := "project:" + id
		ref := kbwire.DurableSourceRef{Kind: kbwire.SourceSummary, SourceID: kbwire.SourceID(source), SourceEpoch: kbwire.SourceEpoch(p.Created.UTC().Format(time.RFC3339Nano)), ChatID: kbwire.ArchiveChatID("kb-summary-" + sourceDigest([]byte(source))), SourceRevision: rev, Digest: sourceDigest([]byte(body)), ObservedAt: stamp.UTC()}
		if revision == "" && tail == "" {
			legacy := ref
			legacy.SourceRevision = kbwire.SourceRevision("log-" + sourceDigest(lines[i]))
			if known, err := s.matchSourceRef(legacy, true); err != nil {
				return err
			} else if known {
				ref = legacy
			}
		}
		m := kbwire.RetainMaterial{Ref: ref, ArchiveSource: kbwire.SourceSummary, Categories: p.SensitiveCategories, Content: body, Context: kbwire.RetainContext("Project timeline", p.Name)}
		if !visit(m) {
			break
		}
	}
	return nil
}

// PublishAcceptedDecisions publishes only this authorized settlement. Repeating
// the settlement repairs missing receipts without reviving retired choices.
func (s *Store) PublishAcceptedDecisions(slug string, in AcceptedProjectMemoryInput) error {
	if !s.recordEvents() || in.todoID == "" || in.doneAt.IsZero() {
		return nil
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	prefix := in.settlementID() + "/"
	return s.visitDecisionsLocked(slug, func(id string, m kbwire.RetainMaterial) error {
		if strings.HasPrefix(id, prefix) {
			return s.publishSummaryRef(m.Ref)
		}
		return nil
	})
}

func (s *Store) visitDecisionsLocked(slug string, visit func(string, kbwire.RetainMaterial) error) error {
	p, ok, err := s.ProjectStrict(slug)
	if err != nil || !ok || p.Slug != slug || !p.Live() || p.Status == "ignored" || p.referenceOnly() || p.LocalOnly || len(p.SensitiveCategories) != 0 {
		return err
	}
	s.mu.Lock()
	rows, _, err := s.projectMemoryRecordsLocked(slug)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return visitCurrentDecisions(p, rows, visit)
}

func visitCurrentDecisions(p *Project, rows []ProjectMemoryRecord, visit func(string, kbwire.RetainMaterial) error) error {
	slug := p.Slug
	hidden := map[string]bool{}
	for _, r := range rows {
		hidden[r.SupersedesID] = true
	}
	source := "project:" + slug
	for _, r := range rows {
		if hidden[r.ID] || r.Type != ProjectMemoryDecision || r.Verification != ProjectMemoryAccepted || strings.TrimSpace(r.Decision) == "" {
			continue
		}
		stamp, err := time.Parse(time.RFC3339Nano, r.RecordedAt)
		if err != nil {
			continue
		}
		text := strings.TrimSpace(r.Question + " " + r.Decision + " " + r.Reason)
		ref := kbwire.DurableSourceRef{Kind: kbwire.SourceSummary, SourceID: kbwire.SourceID(source), SourceEpoch: kbwire.SourceEpoch(p.Created.UTC().Format(time.RFC3339Nano)), ChatID: kbwire.ArchiveChatID("kb-summary-" + sourceDigest([]byte(source))), SourceRevision: kbwire.SourceRevision("decision-" + sourceDigest([]byte(r.ID))), Digest: sourceDigest([]byte(text)), ObservedAt: stamp.UTC()}
		if err := visit(r.ID, kbwire.RetainMaterial{Ref: ref, ArchiveSource: kbwire.SourceSummary, Content: text, Context: kbwire.RetainContext("Project decision", p.Name)}); err != nil {
			return err
		}
	}
	return nil
}

// HasProjectEvidence covers projects with published decisions or timeline entries but no summary.
func (s *Store) HasProjectEvidence(slug string) bool {
	if strings.TrimSpace(s.Summary(KindProject, slug)) != "" {
		return true
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if m, err := s.projectLogMaterialLocked(slug, "", ""); err == nil && m.Ref.SourceID != "" {
		if known, err := s.matchSourceRef(m.Ref, true); err == nil && known {
			return true
		}
	}
	found := false
	err := s.visitDecisionsLocked(slug, func(_ string, m kbwire.RetainMaterial) error {
		if !found {
			known, err := s.hasSourceRef(m.Ref)
			found = known && err == nil
			return err
		}
		return nil
	})
	return err == nil && found
}

func (s *Store) hiddenSummaryLink(kind, id string) bool {
	// Recording snapshots require recFilesMu before metaMu, which is already held.
	if kind == KindRecording || SafeID(id) != id {
		return true
	}
	if kind == KindProject {
		p, ok, err := s.ProjectStrict(id)
		return err != nil || !ok || p.Slug != id || p.LocalOnly || !p.Live() || p.Status == "ignored" || len(p.SensitiveCategories) != 0
	}
	if kind == KindChat {
		c, ok, err := s.ChatStrict(id)
		return err != nil || !ok || c.ID != id || len(c.SensitiveCategories) != 0
	}
	sensitive, category, exists, err := (&Engine{Store: s}).entitySensitivityStrict(kind, id)
	return err != nil || !exists || DocSensitive(sensitive, category)
}
