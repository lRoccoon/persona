package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// What the Lark workbench (the lark module's workbench.go) reads of the assistant: the agents at work and the
// computers, counted for the home and Today cards.

// wbIdleFor is how recently an idle agent must have moved to count as one of the owner's.
const wbIdleFor = 48 * time.Hour

func (s *Service) workbenchCount(ctx context.Context, now time.Time) (assistantwire.WorkbenchCounts, []assistantwire.WorkbenchAgent) {
	var c assistantwire.WorkbenchCounts
	var busy []assistantwire.WorkbenchAgent
	for _, d := range s.devices(ctx) {
		c.Machines++
		if d.Online {
			c.Online++
		}
		list, _ := s.sessions(ctx, d.ID)
		for _, sess := range list {
			if sess.Assistant || sess.HiddenByDirectory() {
				continue
			}
			switch sess.State {
			case proto.StateNeedsYou, proto.StateWorking:
				c.Working++
				busy = append(busy, assistantwire.WorkbenchAgent{Machine: d.ID, MachineName: d.Name, Session: sess})
			case proto.StateUnread:
				c.Unread++
				busy = append(busy, assistantwire.WorkbenchAgent{Machine: d.ID, MachineName: d.Name, Session: sess})
			case proto.StateIdle:
				if now.Sub(sess.UpdatedAt) < wbIdleFor {
					c.Idle++
				}
			}
		}
	}
	order := map[string]int{proto.StateNeedsYou: 0, proto.StateWorking: 1, proto.StateUnread: 2}
	slices.SortStableFunc(busy, func(a, b assistantwire.WorkbenchAgent) int { return order[a.Session.State] - order[b.Session.State] })
	c.Pending = len(s.visiblePendingInteractions())
	return c, busy
}
