package permconfirm

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Worktree is stored only in the hub's plan. The preview predicts a checkout,
// while the engine chooses its final path on creation or reuse.
type Worktree struct{ state worktreeState }

type worktreeState struct {
	Source         string `json:"source"`
	Preview        string `json:"preview"`
	Branch         string `json:"branch"`
	Snapshot       string `json:"snapshot,omitempty"`
	Repository     string `json:"repository,omitempty"`
	PhysicalSource string `json:"physical_source,omitempty"`
	Admitted       string `json:"admitted,omitempty"`
}

func (w Worktree) MarshalJSON() ([]byte, error)     { return json.Marshal(w.state) }
func (w *Worktree) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &w.state) }

// ReviewWorktree binds the fresh card to its source, including the node naming
// plan's repository snapshot even when another repository would get the same path.
func ReviewWorktree(p *assistantwire.TaskPermissionPreview, source string, ws *assistantwire.TaskWorkspace, r *assistantwire.TaskWorkspaceResolved, snapshot string, read func(string) proto.RepositoryIdentity) *Worktree {
	if ws == nil || ws.Mode != assistantwire.WorkspaceModeNew || r == nil || IsNativeConfirmation(*p) {
		return nil
	}
	w := &Worktree{worktreeState{Source: source, Preview: p.Workspace, Branch: r.Branch, Snapshot: snapshot}}
	if snapshot == "" {
		id := read(source)
		if !verifiedRepository(id) {
			p.Reason, p.UnverifiedCause, p.AllowedModes = "unverified", CauseTargetUnresolved, []string{}
			return nil
		}
		w.state.Repository = sourceKey(id)
		w.state.PhysicalSource = Revision([]string{id.Cwd, id.Root})
	}
	p.Revision = Revision([]any{p.Revision, w})
	return w
}

// Older v1 nodes resolve the common directory but do not report file IDs.
// A node that advertises the proof must supply it, even at preview time.
func verifiedRepository(id proto.RepositoryIdentity) bool {
	return id.Version == 1 && id.PathResolved && id.IsRepo && proto.NodeAbs(id.Cwd) && proto.NodeAbs(id.Root) &&
		proto.NodeAbs(id.CommonDir) && (!id.CommonDirFingerprintSupported || id.CommonDirFingerprint != "")
}

// Preserve the stored source binding, including fingerprints from nodes that
// already sent them before the capability flag existed.
func sourceKey(id proto.RepositoryIdentity) string {
	return Revision([]string{id.CommonDir, id.CommonDirFingerprint, id.Origin})
}

// CheckEngineSource rejects stale cards before the engine can create a checkout.
func (w *Worktree) CheckEngineSource(source string, read func(string) proto.RepositoryIdentity) error {
	if w == nil {
		return nil
	}
	_, err := w.checkedSource(source, read)
	return err
}

func (w *Worktree) checkedSource(source string, read func(string) proto.RepositoryIdentity) (proto.RepositoryIdentity, error) {
	s := w.state
	if s.Snapshot != "" || s.Repository == "" || s.Source != source {
		return proto.RepositoryIdentity{}, ErrExecutionPermissionChanged
	}
	id := read(source)
	if !verifiedRepository(id) || sourceKey(id) != s.Repository || Revision([]string{id.Cwd, id.Root}) != s.PhysicalSource {
		return proto.RepositoryIdentity{}, ErrExecutionPermissionChanged
	}
	return id, nil
}

// AdmitEngine checks both ends after creation or lookup, including on retries.
func (w *Worktree) AdmitEngine(r *assistantwire.TaskWorkspaceResolved, read func(string) proto.RepositoryIdentity) (*Worktree, error) {
	if w == nil {
		return nil, nil
	}
	source, err := w.checkedSource(w.state.Source, read)
	if err != nil {
		return w, err
	}
	bound, err := w.admit(r, "")
	if err != nil {
		return w, err
	}
	checkout := read(r.Path)
	// A relative origin resolves against each checkout root. Only the common
	// directory and its file ID are shared across linked worktrees.
	if !verifiedRepository(checkout) || checkout.CommonDir != source.CommonDir || checkout.CommonDirFingerprint != source.CommonDirFingerprint ||
		checkout.Cwd != checkout.Root || checkout.Root == source.Root {
		return w, ErrExecutionPermissionChanged
	}
	return bound, nil
}

// Admit binds exactly one engine receipt or ready naming operation. A retry
// cannot move a grant to another checkout, even on the same machine.
func (w *Worktree) Admit(r *assistantwire.TaskWorkspaceResolved, snapshot string) (*Worktree, error) {
	if w == nil {
		return nil, nil
	}
	if snapshot == "" {
		return w, ErrExecutionPermissionChanged
	}
	return w.admit(r, snapshot)
}

func (w *Worktree) admit(r *assistantwire.TaskWorkspaceResolved, snapshot string) (*Worktree, error) {
	s := w.state
	if r == nil || !proto.NodeAbs(r.Path) || r.Path == s.Source || !r.Created && !r.Reused ||
		s.Branch != r.Branch || s.Snapshot != snapshot || snapshot != "" && r.Path != s.Preview ||
		s.Admitted != "" && s.Admitted != r.Path {
		return w, ErrExecutionPermissionChanged
	}
	s.Admitted = r.Path
	return &Worktree{s}, nil
}

// Target leaves the reviewed card immutable. A resolved path or a created
// flag alone never authorizes a different launch directory.
func (w *Worktree) Target(p *assistantwire.TaskPermissionPreview, machine, cwd string, ws *assistantwire.TaskWorkspace, r *assistantwire.TaskWorkspaceResolved) (*assistantwire.TaskPermissionPreview, error) {
	if w == nil {
		return p, nil
	}
	s := w.state
	if s.Snapshot == "" && s.Repository == "" || p == nil || p.Machine != machine || p.Workspace != s.Preview || ws == nil || ws.Mode != assistantwire.WorkspaceModeNew ||
		ws.Branch != "" && ws.Branch != s.Branch || r == nil || r.Machine != machine || r.Branch != s.Branch {
		return nil, ErrExecutionPermissionChanged
	}
	if s.Admitted == "" {
		if cwd != s.Source || r.Path != s.Preview || r.Created || r.Reused {
			return nil, ErrExecutionPermissionChanged
		}
		return p, nil
	}
	if cwd != s.Admitted || r.Path != s.Admitted || !r.Created && !r.Reused {
		return nil, ErrExecutionPermissionChanged
	}
	target := *p
	target.Workspace = s.Admitted
	return &target, nil
}
