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
	Source   string `json:"source"`
	Preview  string `json:"preview"`
	Branch   string `json:"branch"`
	Snapshot string `json:"snapshot,omitempty"`
	Admitted string `json:"admitted,omitempty"`
}

func (w Worktree) MarshalJSON() ([]byte, error)     { return json.Marshal(w.state) }
func (w *Worktree) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &w.state) }

// ReviewWorktree binds the fresh card to its source, including the node naming
// plan's repository snapshot even when another repository would get the same path.
func ReviewWorktree(p *assistantwire.TaskPermissionPreview, source string, ws *assistantwire.TaskWorkspace, r *assistantwire.TaskWorkspaceResolved, snapshot string) *Worktree {
	if ws == nil || ws.Mode != assistantwire.WorkspaceModeNew || r == nil || IsNativeConfirmation(*p) {
		return nil
	}
	w := &Worktree{worktreeState{Source: source, Preview: p.Workspace, Branch: r.Branch, Snapshot: snapshot}}
	p.Revision = Revision([]any{p.Revision, w})
	return w
}

// Admit binds exactly one engine receipt or ready naming operation. A retry
// cannot move a grant to another checkout, even on the same machine.
func (w *Worktree) Admit(r *assistantwire.TaskWorkspaceResolved, snapshot string) (*Worktree, error) {
	if w == nil {
		return nil, nil
	}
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
	if p == nil || p.Machine != machine || p.Workspace != s.Preview || ws == nil || ws.Mode != assistantwire.WorkspaceModeNew ||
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
