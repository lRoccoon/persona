package managedworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// CheckoutIdentity returns an uncached reader. A cached result cannot attest
// that the directory still belongs to the repository the owner reviewed.
func (c Component) CheckoutIdentity(ctx context.Context, machine string) func(string) proto.RepositoryIdentity {
	return func(cwd string) proto.RepositoryIdentity {
		var id proto.RepositoryIdentity
		if err := c.host.Call(ctx, machine, proto.MethodGitStatus, proto.GitIdentityParams{Cwd: cwd, IdentityOnly: true}, &id); err != nil {
			return proto.RepositoryIdentity{}
		}
		return id
	}
}

// ReusableCheckout verifies the engine receipt before the hub checks occupancy.
// Only an automatically named branch can fall back to creation after a lookup error.
func ReusableCheckout(prep proto.WorktreePrepare, err error, branch string, own bool) (*proto.WorktreeCreateResult, error) {
	if err != nil {
		if own {
			err = ownCheckoutRefusal(err)
		}
		return nil, err
	}
	at := prep.Existing
	if at == nil {
		return nil, nil
	}
	if !proto.NodeAbs(at.Path) || at.Branch != branch {
		return nil, i18n.ErrEnglish("assistant-tasks_workspace.engine_checkout")
	}
	if own && !at.InCheckouts && !spacework.PathWithin(at.Path, prep.Path) {
		return nil, i18n.ErrEnglish("assistant-tasks_workspace.own_checkout_elsewhere",
			i18n.Args{"branch": branch, "path": at.Path})
	}
	return &proto.WorktreeCreateResult{Path: at.Path, Branch: at.Branch}, nil
}

// CreationError preserves the node code on a collision at the task's own path.
func CreationError(err error) error {
	if path, taken := taskworkspace.PathTaken(err); taken {
		return taskCheckoutRefusal{i18n.ErrEnglish("assistant-tasks_workspace.own_path_taken",
			i18n.Args{"path": path}).(*i18n.Message), err}
	}
	return err
}

func ownCheckoutRefusal(err error) error {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return nil
	}
	var data struct{ Branch, Path, Owner, Files string }
	_ = json.Unmarshal(re.Data, &data)
	args := i18n.Args{"branch": data.Branch, "path": data.Path, "owner": data.Owner}
	var key string
	switch re.Code {
	case proto.CodeCheckoutDirty:
		key = "own_checkout_dirty"
		if data.Files != "" {
			key = "own_checkout_dirty_files"
			args["files"] = data.Files
		}
		message := i18n.ErrEnglish("assistant-tasks_workspace."+key, args).(*i18n.Message)
		return fmt.Errorf("%w (%s)", taskCheckoutRefusal{message, err}, data.Path)
	case proto.CodeCheckoutInUse:
		key = "own_checkout_in_use"
	case proto.CodeCheckoutChanged, proto.CodeCheckoutUnverified:
		key = "own_checkout_unverified"
	default:
		return nil
	}
	return taskCheckoutRefusal{i18n.ErrEnglish("assistant-tasks_workspace."+key, args).(*i18n.Message), err}
}

type taskCheckoutRefusal struct {
	*i18n.Message
	node error
}

func (e taskCheckoutRefusal) Unwrap() []error { return []error{e.Message, e.node} }

// CheckoutMessage extracts the localized refusal without the node's diagnostic suffix.
func CheckoutMessage(err error) *i18n.Message {
	var checkout taskCheckoutRefusal
	if errors.As(err, &checkout) {
		return checkout.Message
	}
	return nil
}
