package taskworkspace

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/modapi"
)

type directionsResponse struct {
	Manager    modapi.WorkspaceManagerID   `json:"manager"`
	Directions []modapi.WorkspaceDirection `json:"directions"`
}

type directionResponse struct {
	Manager   modapi.WorkspaceManagerID `json:"manager"`
	Direction modapi.WorkspaceDirection `json:"direction"`
}

type directionNameResponse struct {
	Name string `json:"name"`
}

type directionEndResponse struct {
	Ended bool `json:"ended"`
}

func configRoutes(p modapi.WorkspaceConfigPort) []workspaceRoute {
	return []workspaceRoute{
		{"GET", "/directions", serveWorkspace(p, func(r *http.Request) (directionsResponse, error) {
			list, err := p.Directions(r.Context())
			return directionsResponse{p.Manager(), list}, err
		})},
		{"GET", "/directions/{id}", serveWorkspace(p, func(r *http.Request) (directionResponse, error) {
			item, err := p.Direction(r.Context(), directionID(r))
			return directionResponse{p.Manager(), item}, err
		})},
		{"POST", "/directions", serveConfigBody(p, func(r *http.Request, in modapi.WorkspaceDirectionCreate) (directionResponse, error) {
			item, err := p.CreateDirection(r.Context(), in)
			return directionResponse{p.Manager(), item}, err
		})},
		{"PUT", "/directions/{id}/name", serveConfigBody(p, func(r *http.Request, in struct {
			Name *string `json:"name"`
		}) (directionNameResponse, error) {
			if in.Name == nil {
				return directionNameResponse{}, modapi.ErrWorkspaceConfigInvalid
			}
			name, err := p.RenameDirection(r.Context(), directionID(r), *in.Name)
			return directionNameResponse{Name: name}, err
		})},
		{"PUT", "/directions/{id}/notes", serveConfigBody(p, func(r *http.Request, in struct {
			Notes   *string                        `json:"notes"`
			NotesAt *modapi.WorkspaceNotesRevision `json:"notes_at"`
		}) (modapi.WorkspaceDirectionNotes, error) {
			if in.Notes == nil {
				return modapi.WorkspaceDirectionNotes{}, modapi.ErrWorkspaceConfigInvalid
			}
			return p.EditDirectionNotes(r.Context(), directionID(r), modapi.WorkspaceDirectionNotes{Notes: *in.Notes, NotesAt: in.NotesAt})
		})},
		{"POST", "/directions/{id}/end", serveWorkspace(p, func(r *http.Request) (directionEndResponse, error) {
			ended, err := p.EndDirection(r.Context(), directionID(r))
			return directionEndResponse{Ended: ended}, err
		})},
		{"GET", "/workspace-profiles", serveWorkspace(p, func(r *http.Request) (modapi.WorkspaceProfile, error) {
			return p.Profile(r.Context())
		})},
		{"PUT", "/workspace-profiles", serveConfigBody(p, func(r *http.Request, in modapi.WorkspaceProfileEdit) (modapi.WorkspaceProfile, error) {
			return p.EditProfile(r.Context(), in)
		})},
		{"GET", "/attention-prefs", serveWorkspace(p, func(r *http.Request) (modapi.WorkspaceAttentionPrefs, error) {
			return p.AttentionPrefs(r.Context())
		})},
		{"PUT", "/attention-prefs", serveConfigBody(p, func(r *http.Request, in attentionEdit) (modapi.WorkspaceAttentionPrefs, error) {
			if in.Minutes == nil {
				return modapi.WorkspaceAttentionPrefs{}, modapi.ErrWorkspaceConfigInvalid
			}
			return p.SaveAttentionPrefs(r.Context(), *in.Minutes)
		})},
	}
}

type attentionEdit struct {
	Minutes *int `json:"digest_window_minutes"`
}

func directionID(r *http.Request) modapi.WorkspaceDirectionID {
	return modapi.WorkspaceDirectionID(r.PathValue("id"))
}

func serveConfigBody[I, O any](p modapi.WorkspaceConfigPort, run func(*http.Request, I) (O, error)) http.HandlerFunc {
	return serveWorkspaceBody(p, 64<<10, run)
}
