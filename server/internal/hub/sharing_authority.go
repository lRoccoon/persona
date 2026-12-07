package hub

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

type shareRoutingStore interface {
	ShareRouting(context.Context, string, string, string) (db.ShareRoute, error)
	RetireShareMachine(context.Context, string, string) error
	ShareManagerByHandle(context.Context, []byte) (string, error)
	VerifyShareAuthority(context.Context, string, devicewire.ShareAuthority) error
}

type managerShareHandleStore interface {
	EnsureManagerShareHandle(context.Context, string) ([]byte, error)
}

type managerOwnerStore interface {
	ManagerOwnerBindings(context.Context, string) ([]db.ManagerOwnerBinding, error)
	ManagerOwnerBindingByID(context.Context, string, string) (*db.ManagerOwnerBinding, error)
	VerifyManagerOwnerBinding(context.Context, string, string, string) (int64, bool, error)
	BindManagerOwner(context.Context, string, string, string, string, string, int64) (db.ManagerOwnerBinding, error)
	UnbindManagerOwner(context.Context, string, string, string, string, int64) (db.ManagerOwnerBinding, error)
	OwnerSubjectActiveCredentials(context.Context, string, string) ([]string, error)
}

type managerOwnerAutoBindStore interface {
	EnsureSingleOwnerBuiltinManagerBinding(context.Context, string, string) (*db.ManagerOwnerBinding, error)
}

func (h *Hub) shareRoutingStore() shareRoutingStore { s, _ := h.store.(shareRoutingStore); return s }
func (h *Hub) managerShareHandleStore() managerShareHandleStore {
	s, _ := h.store.(managerShareHandleStore)
	return s
}
func (h *Hub) managerOwnerStore() managerOwnerStore { s, _ := h.store.(managerOwnerStore); return s }
func (h *Hub) retireShareMachine(ctx context.Context, id string) error {
	if s := h.shareRoutingStore(); s != nil {
		return s.RetireShareMachine(ctx, h.hubID(), id)
	}
	return nil
}
