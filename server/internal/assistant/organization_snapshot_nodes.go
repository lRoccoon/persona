package assistant

import "slices"

// organizationBuild keeps the frozen legacy direction projection in the root adapter. The organization component
// receives its answer through Host.Direction rather than reading Settings.Leaders itself.
type organizationBuild = orgHost

func (b *organizationBuild) currentDirection(id string) bool {
	if id == "" || !slices.Contains(b.cfg.Leaders, id) {
		return false
	}
	d := b.s.directions().Of(id)
	return d != nil && d.EndedAt == nil
}
