package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/prompts"
)

// inboxScope is where an item is from: a GitHub repository (owner/repo, lower case), or else a chat thread's ids.
type inboxScope struct {
	repo string
	keys []string
}

const judgeEvidenceMin = 4

// inboxScopeOf is the scope of item it. Under b.mu.
func inboxScopeOf(it *InboxItem) inboxScope {
	c := it.Connector
	if c == nil {
		return inboxScope{}
	}
	repo, keys := taskapp.ResolveInboxScope(it.Source, c.Thread, func(fn func(key, value string)) {
		for _, tag := range c.Tags {
			fn(tag.Key, tag.Value)
		}
	})
	return inboxScope{repo: repo, keys: keys}
}

func taskOfRepo(t Todo, repo string) bool {
	paths := make([]string, 0, len(t.Agents)+len(t.Spaces))
	for _, a := range t.Agents {
		if a.DismissedAt == nil {
			paths = append(paths, a.Cwd)
		}
	}
	for _, sp := range t.Spaces {
		paths = append(paths, sp.Space)
	}
	return taskapp.TaskMatchesRepo(taskText(t), paths, repo)
}

func (s *Service) scopeInboxTasks(sc inboxScope, tasks []prompts.InboxTask) []prompts.InboxTask {
	return taskapp.ScopeInboxTasks(sc.repo, sc.keys, tasks, func(id string) (bool, string, bool) {
		t, ok := s.todoNow(id)
		return ok && sc.repo != "" && taskOfRepo(t, sc.repo), t.Title + "\n" + t.Notes, ok
	})
}

func inboxTaskLinkEligible(it *InboxItem) bool {
	c := it.Connector
	if c == nil {
		return taskapp.InboxTaskLinkEligible(it.Source, it.Kind, "", false, nil)
	}
	return taskapp.InboxTaskLinkEligible(it.Source, it.Kind, c.Thread, c.OwnerPromise != nil, func(fn func(string, string)) {
		for _, tag := range c.Tags {
			fn(tag.Key, tag.Value)
		}
	})
}
