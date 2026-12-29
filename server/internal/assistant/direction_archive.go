package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	"github.com/nwverse/persona/server/internal/assistant/settings"
)

// Only the manager's archive and deletion records establish that a conversation ended.
// A direction may have no conversation at all, or its computer may be offline with an empty inventory.
func (s *Service) inactiveDirectionLeaders(ctx context.Context, leaders []string) ([]string, error) {
	if len(leaders) == 0 {
		return nil, nil
	}
	deleted, err := s.deletedConversationsSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	archived, err := s.archive().Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return s.inactiveLeaders(ctx, leaders, archived, deleted)
}

func (s *Service) inactiveLeaders(ctx context.Context, leaders []string, archived archive.Snapshot, deleted map[string]deletedConversation) ([]string, error) {
	gone := map[string][]string{}
	for _, row := range deleted {
		if !row.Hidden && slices.Contains(leaders, row.ID) {
			gone[row.ID] = append(gone[row.ID], row.Machine)
		}
	}
	var inactive []string
	for _, id := range leaders {
		if !archived.Has(id) && len(gone[id]) == 0 {
			continue
		}
		d, _, loaded := s.directions().Snapshot(ctx, id)
		if !loaded {
			return nil, errDirectionUnavailable
		}
		if d.Outside != nil {
			continue
		}
		// Archives are keyed by conversation ID; deletion tombstones also name a computer.
		host := d.MachineID
		if !archived.Has(id) && host == "" {
			cfg := s.settings(ctx)
			// A computer-specific tombstone cannot evict a member with no recorded host.
			if slices.Contains(cfg.Leaders, id) {
				continue
			}
			// A new pin needs a verifiable target, including when deletion raced admission.
			_, host, _ = s.leaderCandidateSession(ctx, cfg, id)
			if host == "" {
				inactive = append(inactive, id)
				continue
			}
		}
		if archived.Has(id) || slices.ContainsFunc(gone[id], func(machine string) bool {
			return s.sameMachine(machine, host)
		}) {
			inactive = append(inactive, id)
		}
	}
	return inactive, nil
}

// Older managers archived conversations without ending their directions. Recheck membership and evidence under
// the same lock used by archive, restore and pin. A restored, explicitly re-pinned chat keeps its new direction.
func (s *Service) repairDirectionLeaders(ctx context.Context) error {
	inactive, err := s.inactiveDirectionLeaders(ctx, s.settings(ctx).Leaders)
	if err != nil || len(inactive) == 0 {
		return err
	}
	changed := false
	_, err = s.updateProfile(ctx, func(v *Settings, write settings.ProfileEdit) error {
		var deleted map[string]deletedConversation
		archived, err := archive.Read(ctx, write.ReadGuarded)
		if err != nil {
			return err
		}
		if err := write.ReadGuarded(ctx, deletedConversationsKey, &deleted); err != nil {
			return err
		}
		inactive, err = s.inactiveLeaders(ctx, v.Leaders, archived, deleted)
		if err != nil || len(inactive) == 0 {
			return err
		}
		changed = true
		v.Leaders = slices.DeleteFunc(slices.Clone(v.Leaders), func(id string) bool { return slices.Contains(inactive, id) })
		return nil
	}, profileEditOptions{changed: &changed})
	if err != nil || len(inactive) == 0 {
		return err
	}
	for _, id := range inactive {
		s.finishEndedDirection(context.WithoutCancel(ctx), id)
	}
	s.settingsChanged(ctx)
	return nil
}

// Until the first reconciliation after an upgrade, public snapshots can already omit confirmed inactive members.
// Unreadable evidence keeps the last known membership.
func (s *Service) listedDirectionLeaders(ctx context.Context, ids []string) []string {
	inactive, _ := s.inactiveDirectionLeaders(ctx, ids)
	if len(inactive) == 0 {
		return ids
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(inactive, id) })
}
