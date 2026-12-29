package assistant

import (
	"context"
	"slices"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (p workspaceConfigPort) Directions(ctx context.Context) ([]modapi.WorkspaceDirection, error) {
	list, err := p.s.directionList(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]modapi.WorkspaceDirection, 0, len(list))
	for _, view := range list {
		out = append(out, workspaceDirection(view))
	}
	return out, nil
}

func (p workspaceConfigPort) Direction(ctx context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	list, err := p.s.directionList(ctx)
	if err != nil {
		return modapi.WorkspaceDirection{}, err
	}
	i := slices.IndexFunc(list, func(view leaderView) bool { return view.ID == string(id) })
	if i < 0 {
		return modapi.WorkspaceDirection{}, directionowner.ErrNoDirection
	}
	return workspaceDirection(list[i]), nil
}

func (p workspaceConfigPort) CreateDirection(ctx context.Context, in modapi.WorkspaceDirectionCreate) (modapi.WorkspaceDirection, error) {
	view, err := p.s.createOutsideDirection(ctx, directionCreateInput{
		Name: in.Name, Project: in.Project, MachineID: string(in.MachineID), SessionID: string(in.SessionID),
	})
	if err != nil {
		return modapi.WorkspaceDirection{}, err
	}
	return workspaceDirection(*view), nil
}

func (p workspaceConfigPort) RenameDirection(ctx context.Context, id modapi.WorkspaceDirectionID, name string) (string, error) {
	err := p.s.setDirectionName(ctx, string(id), name, directionowner.ByUser)
	return directionowner.CleanName(name), err
}

func (p workspaceConfigPort) EditDirectionNotes(ctx context.Context, id modapi.WorkspaceDirectionID, edit modapi.WorkspaceDirectionNotes) (modapi.WorkspaceDirectionNotes, error) {
	from := &directionowner.NotesFrom{}
	if edit.NotesAt != nil {
		from.At = &edit.NotesAt.Time
	}
	notes, at, err := p.s.setDirectionNotes(ctx, string(id), edit.Notes, from)
	return schedule.WorkspaceDirectionNotes(notes, at), err
}

func (p workspaceConfigPort) EndDirection(ctx context.Context, id modapi.WorkspaceDirectionID) (bool, error) {
	if _, err := p.Direction(ctx, id); err != nil {
		return false, err
	}
	return p.s.endDirection(ctx, string(id))
}

func workspaceDirection(view leaderView) modapi.WorkspaceDirection {
	out := modapi.WorkspaceDirection{
		WorkspaceDirectionNotes: schedule.WorkspaceDirectionNotes(view.Notes, view.NotesAt),
		ID:                      modapi.WorkspaceDirectionID(view.ID), Name: view.Name, Title: view.Title, Project: view.Project, TenureID: modapi.WorkspaceTenureID(view.tenureID),
		At: view.At, External: view.External, MachineID: wireids.MachineID(view.MachineID),
		SessionID: modapi.WorkspaceSessionID(view.SessionID),
	}
	if view.EndedAt != nil {
		out.EndedAt = *view.EndedAt
	}
	return out
}
