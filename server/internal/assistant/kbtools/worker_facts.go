package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

type quotaStore interface {
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// Reserve before contacting the provider. Concurrent sessions, retries and
// restarts share one durable task budget, including unsuccessful attempts.
func reserveWorkerSearch(ctx context.Context, store any, task string) bool {
	st, ok := store.(quotaStore)
	if !ok || task == "" {
		return false
	}
	_, err := st.UpdateSetting(ctx, "assistant.worker_memory_queries."+task, func(raw json.RawMessage) (json.RawMessage, error) {
		var used int
		if len(raw) > 0 && (json.Unmarshal(raw, &used) != nil || used < 1 || used >= 20) {
			return nil, errors.New("worker memory budget unavailable")
		}
		return json.Marshal(used + 1)
	})
	return err == nil
}

// WorkerSearch receives the task and project only from the authenticated fleet
// session. Recheck after the provider call in case the task closed or moved.
func (c *Component) WorkerSearch(store any, authorize func(context.Context) (string, string), logf func(string, ...any)) knowledge.MemorySearch {
	return func(ctx context.Context, query string) ([]assistantwire.KBAgentMatch, string, bool) {
		if !memoryQueryAllowed(query) || c.host.OutwardReader(ctx) {
			return nil, "", false
		}
		start := time.Now()
		ctx, cancel := context.WithTimeout(ctx, semanticSearchTimeout)
		defer cancel()
		task, project := authorize(ctx)
		if task == "" || ctx.Err() != nil {
			return nil, "", false
		}
		e, err := c.host.Knowledge(ctx)
		if err != nil || e == nil || e.Store == nil || project != "" && !workerProject(e, project) || !reserveWorkerSearch(ctx, store, task) {
			return nil, "", false
		}
		var ids []proto.AssistantEntryID
		var counts workerRecallCounts
		defer func() {
			logf("worker memory at=%s task=%q ids=%q elapsed=%s merged=%d screened=%d project_denied=%d verified=%d",
				start.UTC().Format(time.RFC3339Nano), task, ids, time.Since(start),
				counts.merged, counts.screened, counts.projectDenied, counts.verified)
		}()
		source, versioned := c.memorySource.(interface{ MemorySourcesGeneration() uint64 })
		var generation uint64
		if versioned {
			generation = source.MemorySourcesGeneration()
		}
		entries, ok := c.readSharedFacts(ctx, e, strings.TrimSpace(query), project, &counts)
		if !ok {
			return nil, "unavailable", false
		}
		if ctx.Err() != nil {
			return nil, "unavailable", false
		}
		if id, p := authorize(ctx); id != task || p != project || p != "" && !workerProject(e, p) || ctx.Err() != nil {
			return nil, "", false
		}
		if c.host.OutwardReader(ctx) || versioned && source.MemorySourcesGeneration() != generation {
			return nil, "", false
		}
		rows, status, limited := c.workerFacts(ctx, e, entries, project)
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		return rows, status, limited
	}
}

func workerProject(e *kb.Engine, slug string) bool {
	if slug == "" || kb.SafeID(slug) != slug {
		return false
	}
	p, ok, err := e.Store.ProjectStrict(slug)
	return err == nil && ok && p.Slug == slug && !p.LocalOnly && p.Mode != "reference-only" && p.Live() && p.Status != "ignored" && len(p.SensitiveCategories) == 0
}

// WorkerProjectAllowed reports whether slug is a live, non-sensitive project
// that worker memory may use. It is the same gate the handoff and worker
// search paths apply.
func WorkerProjectAllowed(e *kb.Engine, slug string) bool { return workerProject(e, slug) }

// Require an explicit grant for the current document. Older shared coordinates may predate revision digests.
func workerSource(e *kb.Engine, ref, project string) bool {
	if kind, id, ok := kb.SummarySourceEntity(ref); ok {
		return kind == kb.KindProject && id == project && workerProject(e, id) && !e.ArchiveHidden(kind, id) && e.Store.HasProjectEvidence(id)
	}
	// Imported Markdown has no host document. The negotiated worker read
	// enforces its live visibility and purge state in the provider ledger.
	if name, ok := strings.CutPrefix(ref, "external:"); ok {
		return safeOpaqueSegment(name) && strings.HasSuffix(name, ".md") && !strings.Contains(name, ":") && !e.ArchiveHidden(kb.KindDoc, name)
	}
	kind, id, ok := retainedSourceEntity(ref)
	if !ok || kind != kb.KindDoc || !strings.HasPrefix(ref, "shared:") || kb.SafeID(id) != id || e.ArchiveHidden(kind, id) {
		return false
	}
	doc, found, err := e.Store.ItemStrict(kind, id)
	if err != nil || !found || doc.ID != id || !kb.MatchesRememberSource(doc, ref) {
		return false
	}
	for _, slug := range doc.Projects {
		if slug != project || !workerProject(e, slug) {
			return false
		}
	}
	return true
}

// A batch may contain many results for one project. Rebuild this snapshot
// for every delivery attempt, including retries after a prepared handoff.
type projectChecks map[string]func(string) (time.Time, bool)

func (checks projectChecks) verify(e *kb.Engine, ref, text string) (time.Time, bool) {
	kind, id, ok := kb.SummarySourceEntity(ref)
	if !ok || kind != kb.KindProject {
		return time.Time{}, true
	}
	if checks[id] == nil {
		checks[id] = e.Store.ProjectFactCheck(id)
	}
	return checks[id](text)
}

func (checks projectChecks) worker(e *kb.Engine, entry memoryapp.Entry, project string, counts *workerRecallCounts) (memoryapp.Entry, bool) {
	text := entry.Assistant("").Text
	ok := entry.AllSources(func(ref string) bool {
		if !workerSource(e, ref, project) {
			return false
		}
		stamp, valid := checks.verify(e, ref, text)
		if !valid && counts != nil {
			counts.projectDenied++
		}
		entry = entry.AtObservation(stamp)
		return valid
	})
	return entry, ok
}

// Only aggregate counts reach the journal. Never log queries or rejected text.
type workerRecallCounts struct {
	merged, screened, projectDenied, verified int
}

// Search and handoff use the same authenticated project and live source checks.
func (c *Component) sharedFacts(ctx context.Context, e *kb.Engine, query, project string) ([]memoryapp.Entry, bool) {
	return c.readSharedFacts(ctx, e, query, project, &workerRecallCounts{})
}

func (c *Component) readSharedFacts(ctx context.Context, e *kb.Engine, query, project string, counts *workerRecallCounts) ([]memoryapp.Entry, bool) {
	reader, ok := c.memorySource.(memorySearchReader)
	if !ok || !reader.PrimaryMemoryConfigured() {
		return nil, false
	}
	params := wire.MemoryEntriesParams{Query: query, Layers: []string{"fact"}}
	if project != "" {
		params.Projects = []string{project}
	}
	// The handoff opening read owns a deadline without a named scope:
	// its caller deadline is exempt from both shared and scope failure counts.
	merged, ok := recallPrimaryFacts(ctx, reader, params, false, extwire.MemoryTimeoutScopeUnspecified)
	if !ok {
		return nil, false
	}
	scene := memoryapp.NewScene("", "", params.Projects, "").ForTask()
	checks := projectChecks{}
	var allowed []memoryapp.Entry
	counts.merged = len(merged.Entries())
	for _, entry := range merged.Entries() {
		if !scene.Includes(entry) {
			continue
		}
		text := entry.Assistant("").Text
		if entry.WorkerFact(project) && !credentialText(text) && !privateFactText(text) && !kb.AutomatedStatus(text) {
			counts.screened++
			if checked, ok := checks.worker(e, entry, project, counts); ok {
				allowed = append(allowed, checked)
			}
		}
	}
	counts.verified = len(allowed)
	return allowed, ctx.Err() == nil
}

func (c *Component) workerFacts(ctx context.Context, e *kb.Engine, entries []memoryapp.Entry, project string) ([]assistantwire.KBAgentMatch, string, bool) {
	note := i18n.T(c.host.Lang(ctx), "assistant-settings_tool.agent_memory_notice")
	var rows []assistantwire.KBAgentMatch
	checks := projectChecks{}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return nil, "unavailable", false
		}
		text := memoryapp.FactLine(entry.Assistant("").Text)

		if _, ok := checks.worker(e, entry, project, nil); !ok {
			continue
		}
		row := assistantwire.KBAgentMatch{Kind: "memory", ID: proto.AssistantEntryID(entry.ID()), Text: text, Note: note}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, "empty", false
	}
	return rows, "ok", false
}

// HandoffFacts runs before a worker session exists. The dispatch host owns
// the task grant and rechecks it after the bounded read.
func (c *Component) HandoffFacts(ctx context.Context, query, project, lang string, authorize func(context.Context) bool) []proto.AssistantEntry {
	rows, _ := c.PrepareHandoff(ctx, query, project, lang, authorize)
	return rows
}

// PrepareHandoff keeps the live grant separate from the bounded provider read.
// Every launch attempt validates the selected sources without querying the
// provider again or relying on the already expired read context.
func (c *Component) PrepareHandoff(ctx context.Context, query, project, lang string, authorize func(context.Context) bool) ([]proto.AssistantEntry, func(context.Context) bool) {
	return c.prepareHandoff(ctx, query, project, lang, authorize, BeginWorkerHandoff())
}

func (c *Component) prepareHandoff(ctx context.Context, query, project, lang string, authorize func(context.Context) bool, trace *handoffTrace) ([]proto.AssistantEntry, func(context.Context) bool) {
	trace.outcome = "todo_denied"
	ctx, cancel := context.WithTimeout(ctx, memoryapp.HandoffReadTimeout)
	defer cancel()
	// Screen the original text before stripping quoted replies; quotes may
	// contain credentials, while only the user's new text is searched.
	if !memoryQueryAllowed(query) || c.host.OutwardReader(ctx) || !authorize(ctx) {
		if !memoryQueryAllowed(query) {
			trace.outcome = "query_denied"
		} else if c.host.OutwardReader(ctx) {
			trace.outcome = "outward_reader"
		}
		return nil, nil
	}
	query = stripQuotedReply(query)
	e, err := c.host.Knowledge(ctx)
	if err != nil || e == nil || e.Store == nil {
		trace.outcome = "knowledge_unavailable"
		return nil, nil
	}
	if project != "" && !workerProject(e, project) {
		trace.outcome = "project_denied"
		return nil, nil
	}
	source, versioned := c.memorySource.(interface{ MemorySourcesGeneration() uint64 })
	var generation uint64
	if versioned {
		generation = source.MemorySourcesGeneration()
	}
	facts, ok := c.readSharedFacts(ctx, e, query, project, &trace.counts)
	if !ok || !authorize(ctx) || project != "" && !workerProject(e, project) || ctx.Err() != nil {
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			trace.outcome = "timeout"
		case ctx.Err() != nil:
			trace.outcome = "cancelled"
		case !ok:
			trace.outcome = "read_unavailable"
		default:
			trace.outcome = "grant_changed"
		}
		return nil, nil
	}
	trace.outcome = "prepared"
	rows := memoryapp.SharedOpening(facts, lang)
	trace.selected = len(rows)
	if len(rows) == 0 {
		trace.outcome = trace.emptyReason()
		return nil, nil
	}
	selected := make(map[proto.AssistantEntryID]bool, len(rows))
	for _, row := range rows {
		selected[row.ID] = true
	}
	var selectedFacts []memoryapp.Entry
	for _, fact := range facts {
		if selected[fact.Assistant(lang).ID] {
			selectedFacts = append(selectedFacts, fact)
		}
	}
	return rows, func(send context.Context) bool {
		if send.Err() != nil || c.host.OutwardReader(send) || !authorize(send) || project != "" && !workerProject(e, project) {
			return false
		}
		checks := projectChecks{}
		for _, fact := range selectedFacts {
			if _, ok := checks.worker(e, fact, project, nil); !ok {
				return false
			}
		}
		return send.Err() == nil && (!versioned || source.MemorySourcesGeneration() == generation)
	}
}
