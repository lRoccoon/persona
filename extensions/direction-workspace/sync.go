package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// Directory-backed workspaces keep their live Markdown files outside the
// extension data directory. sync ingests those files idempotently; unlike
// import it tolerates in-place edits and merges them with grants and
// candidates that live in workspace.json. The wip/ tree is never read: only
// the fixed direction files below are opened.
const (
	directionFile = "direction.json"
	currentFile   = "CURRENT.md"
	decisionsFile = "DECISIONS.md"
	historyFile   = "HISTORY.md"
	indexFile     = "INDEX.md"
	wipDir        = "wip"
)

type initRequest struct {
	WorkspaceID string `json:"workspace_id"`
	Title       string `json:"title"`
	Project     string `json:"project_id"`
	ProjectName string `json:"project_name"`
}

type initResult struct {
	WorkspaceID string   `json:"workspace_id"`
	Title       string   `json:"title"`
	Created     []string `json:"created"`
	Existing    []string `json:"existing,omitempty"`
}

type syncResult struct {
	WorkspaceID         string `json:"workspace_id"`
	CurrentBytes        int    `json:"current_bytes"`
	Decisions           int    `json:"decisions"`
	Artifacts           int    `json:"artifacts"`
	Changed             bool   `json:"changed"`
	ProjectionRefreshed bool   `json:"projection_refreshed,omitempty"`
}

// resolveExternalDir canonicalizes an existing directory. A missing leaf is
// resolved through its nearest existing ancestor so path overlap checks still
// work before init creates the directory.
func resolveExternalDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	parent := abs
	for {
		if _, err := os.Lstat(parent); err == nil {
			break
		} else if errors.Is(err, os.ErrNotExist) {
			parent = filepath.Dir(parent)
			continue
		} else {
			return "", err
		}
	}
	real, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(parent, abs)
	if err != nil {
		return "", err
	}
	return filepath.Join(real, rel), nil
}

func resolveStoreDir(s store) (string, error) {
	if s == "" {
		return "", errors.New("set PERSONA_EXTENSION_DATA")
	}
	abs, err := filepath.Abs(string(s))
	if err != nil {
		return "", err
	}
	parent := abs
	for {
		if _, err := os.Lstat(parent); err == nil {
			break
		} else if errors.Is(err, os.ErrNotExist) {
			parent = filepath.Dir(parent)
			continue
		} else {
			return "", err
		}
	}
	real, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(parent, abs)
	if err != nil {
		return "", err
	}
	return filepath.Join(real, rel), nil
}

// ensureSeparate rejects a pilot/source tree nested inside the extension
// data directory or vice versa. It mirrors importPilot's boundary.
func ensureSeparate(src, dst string) error {
	if rel, err := filepath.Rel(src, dst); err != nil || filepath.IsLocal(rel) {
		return errors.New("data directory must be outside the direction directory")
	}
	if rel, err := filepath.Rel(filepath.Join(dst, "directions"), src); err != nil || filepath.IsLocal(rel) {
		return errors.New("direction directory overlaps workspace storage")
	}
	return nil
}

func (s store) initDir(dir string, req initRequest) (initResult, error) {
	src, err := resolveExternalDir(dir)
	if err != nil {
		return initResult{}, err
	}
	dst, err := resolveStoreDir(s)
	if err != nil {
		return initResult{}, err
	}
	if err = ensureSeparate(src, dst); err != nil {
		return initResult{}, err
	}
	if err = os.MkdirAll(src, 0755); err != nil {
		return initResult{}, err
	}
	id := strings.TrimSpace(req.WorkspaceID)
	if id == "" {
		id = filepath.Base(src)
	}
	if !validID.MatchString(id) {
		return initResult{}, errors.New("workspace_id must be 1-96 ASCII letters, digits, underscores or hyphens")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = id
	}
	result := initResult{WorkspaceID: id, Title: title}

	// Minimal direction.json: the importer also accepts the "project" alias
	// and ancestor projects.json, but the scaffold writes the canonical keys.
	fileMeta := struct {
		WorkspaceID string `json:"workspace_id"`
		Title       string `json:"title"`
		Project     string `json:"project_id,omitempty"`
		ProjectName string `json:"project_name,omitempty"`
		Revision    int    `json:"binding_revision,omitempty"`
	}{
		WorkspaceID: id,
		Title:       title,
		Project:     strings.TrimSpace(req.Project),
		ProjectName: strings.TrimSpace(req.ProjectName),
	}
	if fileMeta.Project != "" {
		fileMeta.Revision = 1
	}
	metaRaw, err := json.MarshalIndent(fileMeta, "", "  ")
	if err != nil {
		return result, err
	}
	scaffold := map[string][]byte{
		directionFile: append(metaRaw, '\n'),
		currentFile:   []byte("# Current\n\nOne screen only: active goal, current state, next step and blockers. Move older timeline entries to HISTORY.md.\n"),
		decisionsFile: []byte("# Decisions\n\n| id | decision | status | reason | supersedes_id |\n| --- | --- | --- | --- | --- |\n"),
		historyFile:   []byte("# History\n\nOlder timeline entries rolled from CURRENT.md.\n"),
		indexFile:     []byte("# Artifact index\n\n| id | summary | source | status | date |\n| --- | --- | --- | --- | --- |\n"),
	}
	for _, name := range []string{directionFile, currentFile, decisionsFile, historyFile, indexFile} {
		path := filepath.Join(src, name)
		if _, err := os.Lstat(path); err == nil {
			result.Existing = append(result.Existing, name)
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return result, err
		}
		if err = os.WriteFile(path, scaffold[name], 0600); err != nil {
			return result, err
		}
		result.Created = append(result.Created, name)
	}
	if err = os.MkdirAll(filepath.Join(src, wipDir), 0755); err != nil {
		return result, err
	}
	// Validate an existing direction.json so a re-run never silently adopts a
	// different workspace identity.
	raw, err := os.ReadFile(filepath.Join(src, directionFile))
	if err != nil {
		return result, err
	}
	var existing pilotMeta
	if err = json.Unmarshal(raw, &existing); err != nil {
		return result, err
	}
	// Stable ID precedence matches parsePilot and the documented contract.
	if cmpID := cmpOr(existing.Stable, existing.Workspace, existing.Direction, existing.ID, filepath.Base(src)); cmpID != id {
		return result, errors.New("existing direction.json names a different workspace_id")
	}
	return result, nil
}

// mappingRoot finds the nearest ancestor carrying projects.json. Mapping
// files are only ever parsed for binding metadata; their path values are
// never opened.
func mappingRoot(src string) (string, string) {
	cur := src
	for {
		if _, err := os.Stat(filepath.Join(cur, "projects.json")); err == nil {
			rel, err := filepath.Rel(cur, src)
			if err == nil {
				return cur, rel
			}
			return cur, "."
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return src, "."
		}
		cur = parent
	}
}

func (s store) syncDir(dir string) (syncResult, error) {
	if s == "" {
		return syncResult{}, errors.New("set PERSONA_EXTENSION_DATA")
	}
	src, err := resolveExternalDir(dir)
	if err != nil {
		return syncResult{}, err
	}
	if info, err := os.Stat(src); err != nil {
		return syncResult{}, err
	} else if !info.IsDir() {
		return syncResult{}, errors.New("direction directory not found")
	}
	dst, err := resolveStoreDir(s)
	if err != nil {
		return syncResult{}, err
	}
	if err = ensureSeparate(src, dst); err != nil {
		return syncResult{}, err
	}
	root, rel := mappingRoot(src)
	tree, err := os.OpenRoot(root)
	if err != nil {
		return syncResult{}, err
	}
	defer tree.Close()
	var total int64
	// fs.FS paths use slash separators even when filepath.Rel reports OS ones.
	incoming, err := parsePilot(tree.FS(), filepath.ToSlash(rel), &total)
	if err != nil {
		return syncResult{}, err
	}
	result := syncResult{WorkspaceID: incoming.ID}
	err = s.update(incoming.ID, true, func(w *workspace) error {
		changed, refreshed, mergeErr := mergeSynced(w, incoming)
		if mergeErr != nil {
			return mergeErr
		}
		if !changed {
			return unchanged
		}
		result.Changed = true
		result.ProjectionRefreshed = refreshed
		result.CurrentBytes = len(w.Current)
		result.Decisions = len(w.Decisions)
		result.Artifacts = len(w.Index)
		return nil
	})
	if err != nil {
		return syncResult{}, err
	}
	// Even a no-op sync reports what the store holds.
	if !result.Changed {
		if w, loadErr := s.load(incoming.ID); loadErr == nil {
			result.CurrentBytes = len(w.Current)
			result.Decisions = len(w.Decisions)
			result.Artifacts = len(w.Index)
		}
	}
	return result, nil
}

// mergeSynced applies directory content onto the store while preserving
// candidates, worker grants and the KB projection selection. The directory
// owns the brief and the decisions/artifact rows it lists; store-only rows
// (approved through MCP/CLI) are retained. It reports whether the stored state
// changed and whether the active KB brief was refreshed.
func mergeSynced(w *workspace, in workspace) (changed, refreshed bool, err error) {
	before := *w
	if in.Title != "" && w.Title != in.Title {
		w.Title = in.Title
	}
	// A non-empty binding in the directory is authoritative. A project or
	// display-name change goes through bind, which bumps the revision and
	// drops the projection; an unchanged binding keeps the live revision and
	// stamp even if an external mapping advertises another revision.
	if in.Project != "" || in.Name != "" {
		if w.Project != in.Project || w.Name != in.Name {
			if err = w.bind(in.Project, in.Name); err != nil {
				return false, false, err
			}
		}
	}
	if w.Current != in.Current {
		w.Current = in.Current
	}
	var decisions []decision
	if decisions, _, err = mergeDecisions(w.Decisions, in.Decisions); err != nil {
		return false, false, err
	}
	w.Decisions = decisions
	var artifacts []artifact
	if artifacts, _ = mergeArtifacts(w.Index, in.Index); err != nil {
		return false, false, err
	}
	w.Index = artifacts
	if w.Imported != in.Imported {
		w.Imported = in.Imported
	}
	if w.Projection != nil && w.Projection.KB != nil &&
		*w.Projection.KB == w.publicationBinding() &&
		w.Project != "" && validProjectID(w.Project) && w.Revision > 0 &&
		strings.TrimSpace(w.Current) != "" && w.Projection.Brief != w.Current {
		// Refresh only the shared brief text. The grant digest, KB stamp and
		// selected IDs stay untouched; selected decisions and artifacts are
		// resolved from current records on every read.
		w.Projection.Brief = w.Current
		refreshed = true
	}
	// before shares the Projection pointer, so a brief-only mutation is
	// invisible to DeepEqual; refreshed is the authoritative signal.
	changed = refreshed || !reflect.DeepEqual(before, *w)
	return changed, refreshed, nil
}

func mergeDecisions(existing, incoming []decision) ([]decision, bool, error) {
	out := append([]decision(nil), existing...)
	index := make(map[string]int, len(out))
	for i := range out {
		index[out[i].ID] = i
	}
	changed := false
	for _, d := range incoming {
		if i, ok := index[d.ID]; ok {
			if out[i] != d {
				out[i] = d
				changed = true
			}
			continue
		}
		index[d.ID] = len(out)
		out = append(out, d)
		changed = true
	}
	if err := validateDecisions(out); err != nil {
		return nil, false, err
	}
	return out, changed, nil
}

// validateDecisions mirrors the DECISIONS.md parser rules for the merged
// set, including cross-source supersession. It mutates statuses only on the
// copy it is given.
func validateDecisions(ds []decision) error {
	seen := map[string]bool{}
	for _, d := range ds {
		if !validID.MatchString(d.ID) || strings.TrimSpace(d.Text) == "" || strings.TrimSpace(d.Reason) == "" {
			return errors.New("invalid decision")
		}
		if d.Status != "confirmed" && d.Status != "proposed" && d.Status != "withdrawn" && d.Status != "superseded" {
			return errors.New("invalid decision status")
		}
		if seen[d.ID] {
			return errors.New("duplicate decision ID")
		}
		seen[d.ID] = true
	}
	find := func(id string) *decision {
		for i := range ds {
			if ds[i].ID == id {
				return &ds[i]
			}
		}
		return nil
	}
	for _, d := range ds {
		if d.Supersedes == "" || (d.Status != "confirmed" && d.Status != "superseded") {
			continue
		}
		prior := find(d.Supersedes)
		if prior == nil || prior.ID == d.ID || (prior.Status != "confirmed" && prior.Status != "superseded") {
			return errors.New("invalid supersession")
		}
		prior.Status = "superseded"
	}
	return nil
}

func mergeArtifacts(existing, incoming []artifact) ([]artifact, bool) {
	out := append([]artifact(nil), existing...)
	index := make(map[string]int, len(out))
	for i := range out {
		index[out[i].ID] = i
	}
	changed := false
	for _, a := range incoming {
		if i, ok := index[a.ID]; ok {
			// The public flag is owner-controlled outside the Markdown index;
			// refreshing metadata must never silently unpublish an artifact.
			a.Public = out[i].Public
			if out[i] != a {
				out[i] = a
				changed = true
			}
			continue
		}
		index[a.ID] = len(out)
		out = append(out, a)
		changed = true
	}
	return out, changed
}

func decodeOptional(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		if err == nil {
			return errors.New("expected one JSON object")
		}
		return err
	}
	return nil
}

func cmpOr(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
