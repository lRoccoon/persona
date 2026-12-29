package node

import (
	"context"

	"strings"

	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func (n *Node) cursorApprovalOn(ctx context.Context, pane string) (*screen.CursorApproval, error) {
	text, err := n.readPane(ctx, pane, "visible", 60)
	if err != nil {
		return nil, err
	}
	return screen.ReadCursorApproval(text), nil
}

func (n *Node) cursorApprovalCards(ctx context.Context) []proto.Interaction {
	v := n.panes.View()
	agents := make(map[string]host.Agent, v.AgentCount())
	for id, a := range v.Agents() {
		if a.Agent == cursorAgent {
			agents[id] = a
		}
	}
	now := time.Now()
	open := map[string]bool{}
	var out []proto.Interaction
	for id, a := range agents {
		if n.liveStatus(id, a, now) != proto.StatusBlocked {
			continue
		}
		d, err := n.cursorApprovalOn(ctx, a.PaneID)
		if err != nil || d == nil {
			continue
		}
		ix := n.cursorApprovalCard(ctx, id, a, d, now)
		open[ix.ID] = true
		out = append(out, ix)
	}
	n.cursorAsk.Keep(open)
	return out
}

func (n *Node) cursorApprovalCard(ctx context.Context, session string, a host.Agent, d *screen.CursorApproval, now time.Time) proto.Interaction {
	hooked := n.cursorPanes.PaneCommand(a.PaneID, now)
	id := cursor.ApprovalID(session, d.Rev())
	createdAt := n.cursorAsk.CreatedAt(id, now)
	return cursor.BuildApprovalCard(i18n.From(ctx), cursorAgent, session, a.Title, a.Cwd, id, d, hooked, createdAt, now)
}

func (n *Node) cursorAnswer(ctx context.Context, session, id string, createdAt time.Time, r proto.Resolution) error {
	lang := i18n.From(ctx)
	changed := func() error { return refusal(screen.PromptChanged, i18n.T(lang, "node-cursor.approval_changed"), nil) }
	if r.Dismiss {
		n.cx.dismiss(session, id)
		return nil
	}
	if r.Allow == nil {
		return refusal("answer_invalid", i18n.T(lang, "node-cursor.approval_no_choice"), nil)
	}
	defer n.execution().Writes().Take(session)()
	a, ok := n.agent(session)
	if !ok || a.Agent != cursorAgent {
		return changed()
	}
	if at, ok := n.cursorAsk.Seen(id); !createdAt.IsZero() && (!ok || !at.Equal(createdAt)) {
		return changed()
	}
	d, err := n.cursorApprovalOn(ctx, a.PaneID)
	if err != nil {
		return err
	}
	if d == nil || cursor.ApprovalID(session, d.Rev()) != id {
		return changed()
	}
	role, key, label, ok := cursor.ResolveApprovalOption(d, *r.Allow, r.Always)
	if !ok {
		return refusal("answer_invalid", i18n.T(lang, "node-cursor.approval_no_option"), nil)
	}
	if err := n.sendKeys(ctx, a.PaneID, key); err != nil {
		return err
	}
	gone := false
	for deadline := time.Now().Add(cursor.ApprovalWaitDuration()); time.Now().Before(deadline); {
		time.Sleep(codexStep)
		if now, err := n.cursorApprovalOn(ctx, a.PaneID); err == nil && (now == nil || now.Rev() != d.Rev()) {
			gone = true
			break
		}
	}
	if !gone {
		return uncertain(refusal("answer_not_taken", i18n.T(lang, "node-cursor.approval_still_open", i18n.Args{"option": label}), nil))
	}
	n.cx.hold(session, id)
	if role == screen.CursorDecline && strings.TrimSpace(r.Message) != "" {
		time.Sleep(codexStep)
		if err := n.hostPrompt(ctx, a.PaneID, strings.TrimSpace(r.Message)); err != nil {
			return err
		}
		n.workSent.mark(a.PaneID, time.Now())
	}
	n.notifySessionsSoon()
	return nil
}
