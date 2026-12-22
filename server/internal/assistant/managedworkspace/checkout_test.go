package managedworkspace

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTaskCheckoutRefusalKeepsTheNodeCode(t *testing.T) {
	data, _ := json.Marshal(map[string]string{"path": "/wt/app/left", "branch": "task/x"})
	node := &rpc.Error{Code: proto.CodeCheckoutDirty, Message: "dirty", Data: data}
	err := ownCheckoutRefusal(node)
	var re *rpc.Error
	if err == nil || !errors.As(err, &re) || re.Code != proto.CodeCheckoutDirty || !strings.Contains(err.Error(), "/wt/app/left") {
		t.Fatalf("refusal = %v", err)
	}
	if ownCheckoutRefusal(errors.New("other")) != nil || ownCheckoutRefusal(&rpc.Error{Code: "worktree_failed"}) != nil {
		t.Fatal("an unclassified failure must fall back to creation")
	}
	if !spacework.PathWithin("/wt/app/task-x", "/wt/app") || spacework.PathWithin("/wt/app-other", "/wt/app") ||
		!spacework.PathWithin(`c:\WT\app\x`, `C:\wt\app`) || spacework.PathWithin("/wt/app", "") {
		t.Fatal("nodePathWithin")
	}
}
