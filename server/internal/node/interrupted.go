package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// A machine or terminal-host restart takes herdr's panes with it (#1879). A restart of personad alone (an update)
// leaves the host and its panes running, so restart classification compares against the actual host/herdr boundary
// (restartBoundaryForPane) rather than only n.boot.node, and exempts explicit clean stops.

func (n *Node) markInterrupted(rows []proto.Session, live map[string]bool) {
	n.markInterruptedIn(rows, live, nil)
}

func (n *Node) markInterruptedIn(rows []proto.Session, live map[string]bool, pass *codexListPass) {
	var open map[string]bool
	var scanComplete bool
	for i := range rows {
		s := &rows[i]
		if s.Status != proto.StatusOffline || live[s.SessionID] {
			continue
		}
		st, ok := n.state.get(s.SessionID)
		if !ok || st.Pane == "" || st.StartedAt.IsZero() {
			continue
		}
		hostStart := n.paneHostStartTime(st.Pane)
		interrupted, recordRestart, boundary := nodekit.ClassifyRestartInterruption(st.StartedAt, st.RanAt, st.StopCause, st.StopCauseAt, n.boot.node, n.boot.host, hostStart, restartWindow)
		if !interrupted {
			continue
		}
		if !n.paneHostAnswered(st.Pane) {
			continue
		}
		if open == nil {
			open, scanComplete = n.openClaudeSessions(pass)
		}
		if open[s.SessionID] {
			continue
		}
		s.Status = proto.StatusInterrupted
		if scanComplete && s.State == "" {
			s.SetRestartGone(true)
		}
		if recordRestart {
			n.state.stopped(s.SessionID, proto.StopRestart)
			n.logf("session %s: stopped by the restart (last seen running %s before it)", short(s.SessionID),
				boundary.Sub(time.Unix(st.RanAt, 0)).Round(time.Second))
		}
	}
}

func (n *Node) paneHostStartTime(pane string) time.Time {
	if n.hosts != nil {
		if ref := n.hosts.Ref(pane); ref.Kind == host.Herdr {
			if hh, ok := n.hosts.Get(host.Herdr).(*herdrHost); ok {
				return hh.ServerStartedAtCached(ref.ID)
			}
		}
	}
	return time.Time{}
}

func (n *Node) restartBoundaryForPane(pane string) time.Time {
	return nodekit.RestartBoundary(n.boot.node, n.boot.host, n.paneHostStartTime(pane))
}

func (n *Node) paneHostAnswered(pane string) bool {
	kind := n.hosts.Ref(pane).Kind
	if n.sessionScope != nil || n.hosts.Get(kind) == nil {
		return true
	}
	answered := n.panes.View().HostAnswered(kind)
	return answered
}

func (n *Node) openClaudeSessions(pass *codexListPass) (map[string]bool, bool) {
	procs, complete := n.liveClaudesCheckedIn(pass)
	open := map[string]bool{}
	for _, c := range procs {
		if !c.Spare && c.SessionID != "" {
			open[c.SessionID] = true
		}
	}
	return open, complete
}
