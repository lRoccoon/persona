package assistant

import (
	"context"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// workLogLine is what the knowledge base's project timeline gets for a finished turn: its conclusion when the Agents
// business found it done, else its last words (kbAgentDone).
func workLogLine(sess proto.Session) string {
	if w := sess.Work; w != nil && w.Phase == proto.WorkDone && w.Line != "" {
		line := "完成：" + w.Line
		for _, a := range w.Artifacts {
			if a.Kind == "pr" || a.Kind == "doc" {
				line += " " + filepath.ToSlash(a.Ref)
			}
		}
		return line
	}
	return sess.LastText
}

// startFailureText is why an agent did not start on machine with launcher, for the task it was for: the hub's
// sentence in the user's language for a coded refusal (a launcher the new terminal tab cannot run, #1642) or for words
// that name one (a missing directory, Claude Code's sign-in screen: startfailure.WordsText, #24265), else err's text.
func (s *Service) startFailureText(ctx context.Context, machine, launcher string, err error) string {
	code, args := models.CodedStartRefusal(err)
	if code == proto.CodeStartOutcomeUnknown || code == proto.CodeStartIdempotencyExpired {
		return i18n.T(s.lang(ctx), "assistant-tasks.start_outcome_unknown")
	}
	if checkout := managedworkspace.CheckoutMessage(err); code == proto.CodeCheckoutDirty && checkout != nil {
		return checkout.Text(s.lang(ctx))
	}
	if code == "" {
		if problem, ok := managedworkspace.BareWorktreeInUse(err); ok {
			name := s.machineName(machine)
			if problem.Path != "" {
				if owner, ownerPath := s.taskWorkspaceOccupant(ctx, machine, problem.Path, "", false); owner != nil {
					return "task_workspace_worktree_in_use: " + managedworkspace.WorktreeInUseReason(s.lang(ctx), owner.ID, owner.Title, name, problem.Path, ownerPath)
				}
			}
			return "task_workspace_worktree_in_use: " + managedworkspace.WorktreeInUseFallbackReason(s.lang(ctx), name, problem.Path)
		}
		if text := s.linkFailureText(ctx, machine, err); text != "" { // machine busy or link down (#7511)
			return text
		}
		if text := startfailure.WordsText(s.lang(ctx), s.machineName(machine), launcher, err.Error()); text != "" {
			return text
		}
		return err.Error()
	}
	return startfailure.Text(s.lang(ctx), s.machineName(machine), proto.Session{StartError: err.Error(), StartErrorCode: code, StartErrorArgs: args})
}
