package kbtools

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
)

type handoffLeader func(context.Context) string

// Allows keeps the original explicit-source grant unless a direction was
// needed. A rejected direction must never degrade into an unscoped read, and
// unchanged is false once the todo no longer names the source it started with.
func (live handoffLeader) Allows(ctx context.Context, unchanged, required bool, explicit, saved, resolved string) bool {
	if !unchanged {
		return false
	}
	if required {
		return resolved != "" && live(ctx) == resolved
	}
	return explicit != "" || saved != ""
}

// HandoffLeader reads the current direction on each authorization attempt.
// A plan cannot substitute another source or project for the one recorded on
// the todo; agrees reports whether the two match.
func HandoffLeader(origin, project, todoOrigin, todoProject string, found bool, leader func(context.Context, string) bool, bound func(context.Context, string) (string, string)) (live handoffLeader, agrees bool) {
	agrees = found && todoOrigin == origin && (project == "" || todoProject == "" || project == todoProject)
	return func(ctx context.Context) string {
		if !agrees || !leader(ctx, origin) {
			return ""
		}
		slug, _ := bound(ctx, origin)
		return slug
	}, agrees
}

// ResolveHandoffProject reports whether authorization depends on the live
// direction binding. A directory match never serves as proof of that binding.
func ResolveHandoffProject(ctx context.Context, host Host, explicit, machine, dir string, leader func(context.Context) string) (project string, directionRequired bool) {
	e, err := host.Knowledge(ctx)
	if err != nil || e == nil || e.Store == nil {
		return strings.TrimSpace(explicit), false // an unavailable store must not drop the project the task names
	}
	var slugs []string
	if dir = strings.TrimSpace(dir); machine != "" && dir != "" {
		for _, p := range e.ProjectsForDir(machine, dir) {
			if p != nil {
				slugs = append(slugs, p.Slug)
			}
		}
	}
	matched := memoryapp.UniqueProjectSlug(slugs)
	var leaderSlug string
	if strings.TrimSpace(explicit) == "" && matched == "" {
		leaderSlug = leader(ctx)
	}
	project = memoryapp.ResolveHandoffProject(explicit, matched, leaderSlug, func(slug string) bool {
		return WorkerProjectAllowed(e, slug)
	})
	return project, leaderSlug != ""
}
