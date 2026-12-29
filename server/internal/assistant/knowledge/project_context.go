package knowledge

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// WorkspaceProvider supplies fresh, explicitly shared publications. It never
// receives a project lookup, a bearer grant or conversation metadata.
type WorkspaceProvider interface {
	WorkspacePublications(context.Context) ([]kbwire.WorkspacePublication, error)
}

// ProjectWorkspaces returns the current shared publications for an authorized direction read.
func (c *Component) ProjectWorkspaces(ctx context.Context, project string, allowed bool) []kbwire.WorkspaceContext {
	if !allowed || project == "" {
		return nil
	}
	return projectContext(ctx, c.workspaces, project)
}

// projectContext builds a new allowlist for each read. Ignore failures and
// ambiguous duplicate rows, including an older publication beside a rebind.
func projectContext(ctx context.Context, provider WorkspaceProvider, project string) []kbwire.WorkspaceContext {
	projectID, err := kbwire.ParseProjectID(project)
	if provider == nil || err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	rows, err := provider.WorkspacePublications(ctx)
	if err != nil || ctx.Err() != nil {
		return nil
	}
	seen := make(map[kbwire.WorkspaceID]int, len(rows))
	for _, row := range rows {
		seen[row.Binding.WorkspaceID]++
	}
	var result []kbwire.WorkspaceContext
	for _, row := range rows {
		b := row.Binding
		if !row.Authorized || b != row.Published || !b.Valid() || b.ProjectID != projectID ||
			seen[b.WorkspaceID] != 1 || strings.TrimSpace(row.Brief) == "" {
			continue
		}
		view := kbwire.WorkspaceContext{WorkspaceBinding: b, Brief: row.Brief}
		for _, d := range row.Decisions {
			if d.Status == "confirmed" && strings.TrimSpace(d.Text) != "" {
				view.Decisions = append(view.Decisions, d.Text)
			}
		}
		for _, a := range row.Artifacts {
			if a.Public && strings.TrimSpace(a.Summary) != "" {
				view.Artifacts = append(view.Artifacts, a.Summary)
			}
		}
		result = append(result, view)
	}
	slices.SortFunc(result, func(a, b kbwire.WorkspaceContext) int {
		return cmp.Compare(a.WorkspaceID.String(), b.WorkspaceID.String())
	})
	return result
}
