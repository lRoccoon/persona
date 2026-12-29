package taskapp

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	inboxScopeKeyMin = 6
	judgeEvidenceMin = 4
)

// InboxItemNumber returns the issue or PR number from a GitHub connector thread ("owner/repo#N"), or 0.
func InboxItemNumber(source, thread string) uint64 {
	if source != "github" {
		return 0
	}
	trimmed := strings.TrimSpace(thread)
	if inboxRepoThreadRe.FindStringSubmatch(trimmed) == nil {
		return 0
	}
	_, num, _ := strings.Cut(trimmed, "#")
	n, _ := strconv.ParseUint(num, 10, 64)
	return n
}

// ResolveInboxScope extracts a GitHub repository ("owner/repo", lower-case) or chat/thread scope keys
// from a connector item's source, thread, and tags.
func ResolveInboxScope(source, thread string, eachTag func(func(key, value string))) (repo string, keys []string) {
	if eachTag != nil {
		eachTag(func(key, value string) {
			if v := strings.TrimSpace(value); key == "repo" && strings.Count(v, "/") == 1 && !strings.HasPrefix(v, "/") && !strings.HasSuffix(v, "/") {
				repo = strings.ToLower(v)
			}
		})
	}
	if repo == "" && source == "github" {
		if m := inboxRepoThreadRe.FindStringSubmatch(strings.TrimSpace(thread)); m != nil {
			repo = strings.ToLower(m[1])
		}
	}
	if repo != "" {
		return repo, nil
	}
	add := func(k string) {
		if k = strings.TrimSpace(k); len(k) >= inboxScopeKeyMin && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	parts := strings.Split(thread, ":")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "chat" || parts[i] == "thread" {
			add(parts[i+1])
		}
	}
	if eachTag != nil {
		eachTag(func(key, value string) {
			if key == "chat" {
				add(value)
			}
		})
	}
	return "", keys
}

func repoChar(r byte) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-'
}

// NamesRepo reports whether lower-case text names owner/repo as a whole token.
func NamesRepo(text, repo string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], repo)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(repo)
		if (start == 0 || !repoChar(text[start-1])) && (end == len(text) || !repoChar(text[end]) || text[end] == '.' && (end+1 == len(text) || !repoChar(text[end+1]))) {
			return true
		}
		i = start + 1
	}
}

// DirOfRepo reports whether path contains a segment matching the repository name or its worktree prefix.
func DirOfRepo(path, name string) bool {
	for _, seg := range strings.Split(strings.ToLower(path), "/") {
		if seg == name || strings.HasPrefix(seg, name+"-") {
			return true
		}
	}
	return false
}

// TaskMatchesRepo reports whether task text or any active working directory / space matches owner/repo.
func TaskMatchesRepo(text string, paths []string, repo string) bool {
	if NamesRepo(strings.ToLower(text), repo) {
		return true
	}
	name := repo[strings.IndexByte(repo, '/')+1:]
	for _, p := range paths {
		if DirOfRepo(p, name) {
			return true
		}
	}
	return false
}

// FoldSpace lower-cases s and collapses whitespace runs to single spaces.
func FoldSpace(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// InboxItemRefs extracts the URL ref and GitHub repo#N thread ref for an Inbox item.
func InboxItemRefs(rawURL, repo string, n uint64) (link, thread string) {
	if rawURL != "" {
		link, _ = InboxLinkRef(rawURL)
	}
	if repo != "" && n != 0 {
		thread = GitHubRef(repo, n)
	}
	return link, thread
}

// JudgeEvidence reports whether ev is a valid quote copied from task's title or notes.
func JudgeEvidence(task prompts.InboxTask, ev string) bool {
	ev = FoldSpace(ev)
	if utf8.RuneCountInString(ev) < judgeEvidenceMin {
		return false
	}
	return strings.Contains(FoldSpace(task.Title), ev) || strings.Contains(FoldSpace(task.Notes), ev)
}

// ScopeInboxTasks filters tasks to those matching an Inbox item's repository or thread-key scope.
func ScopeInboxTasks(repo string, keys []string, tasks []prompts.InboxTask, lookup func(id string) (inRepo bool, text string, ok bool)) []prompts.InboxTask {
	if repo == "" && len(keys) == 0 {
		return tasks
	}
	var out []prompts.InboxTask
	for _, task := range tasks {
		inRepo, text, ok := lookup(task.ID)
		if !ok {
			continue
		}
		if repo != "" {
			if inRepo {
				out = append(out, task)
			}
			continue
		}
		if slices.ContainsFunc(keys, func(k string) bool { return strings.Contains(text, k) }) {
			out = append(out, task)
		}
	}
	if repo == "" && len(out) == 0 {
		return tasks
	}
	return out
}
