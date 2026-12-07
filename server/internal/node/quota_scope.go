package node

import (
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

func quotaProfileScope(agent, dir string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	return agent + ":" + codexUsageKey(realPath(dir))
}

func runtimeQuotaScope(runtime, launcher string) string {
	return proto.RuntimeQuotaScope(runtime, launcher)
}

// Fill only configuration known to select a profile. A dynamic shell wrapper
// stays on the older launcher-scoped path until it can identify its profile.
func launcherQuotaScopes(list []proto.Launcher) []proto.Launcher {
	list = slices.Clone(list)
	for i := range list {
		l := &list[i]
		if l.QuotaScope != "" {
			continue
		}
		if l.Agent == "" && l.BaseURL == "" {
			l.QuotaScope = quotaProfileScope("claude", l.ConfigDir)
		}
	}
	return list
}

func (n *Node) setTerminalQuotaScope(s *proto.Session) {
	if s.TurnErrorKind != proto.TurnErrorUsageLimit {
		return
	}
	var scope string
	switch s.Agent {
	case "", "claude":
		if path := n.claudeTranscript(s.SessionID, false); path != "" {
			projects := filepath.Dir(filepath.Dir(path))
			if filepath.Base(projects) == "projects" {
				scope = quotaProfileScope("claude", filepath.Dir(projects))
			}
		}
	case "codex":
		if src, ok := n.codexSource(s.SessionID); ok {
			scope = quotaProfileScope("codex", src.home)
		}
	}
	if scope != "" {
		s.SetQuotaScope(scope)
	}
}
