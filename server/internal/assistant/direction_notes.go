package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A direction's notes (#10086; docs/assistant/unified-entry.md "Direction notes"): what the owner writes for one
// direction (its rules, the readings that prove progress, its terms), kept on the direction's record.
//
// They reach two places, and nothing else:
//   - the leader conversation itself, appended to its role policy (supervision_instructions, which the node passes as
//     --append-system-prompt or a Codex thread's developer instructions). The node keeps that policy with the
//     conversation and compares it on every send: a change restarts that one conversation's process, and a resume or
//     a compaction keeps it. The shared CLAUDE.md and every other conversation's prompt cache are untouched. With the
//     notes come the filed project's name and goal, which change rarely; the project's one-line status, which a
//     summary rewrite changes, goes into the per-message context instead (context.go), so it never restarts a leader.
//     A change reaches the policy only on a send that finds the leader idle (Owner.NotesInEffect, #11392): the node refuses
//     to restart a process at work, and the owner's message was lost with that refusal. A switch's preparation is
//     such a send for its new segment (advanceLogicalSwitch, #31715).
//   - a new Agent started for the direction (a task the leader supervises, an agent_start from the leader, or an
//     Agent working in the direction's project): a block beside the project background before its first prompt.

func cleanDirectionNotes(notes string) string { return convpins.CleanDirectionNotes(notes, clip) }

// setDirectionNotes keeps notes on direction id (a leader now or before); "" clears them, and answers them as kept with
// their time. from, when the editor said what it started from, must still be the notes' time, else nothing changes and
// *directionowner.NotesChanged says what is there now. Only that leader's policy changes, on the first message that finds it idle
// (Owner.NotesInEffect), no other conversation's.
func (s *Service) setDirectionNotes(ctx context.Context, id, notes string, from *directionowner.NotesFrom) (string, *time.Time, error) {
	return s.setDirectionNotesMode(ctx, id, notes, from, false)
}

// setCurrentDirectionNotes is the assistant-approved form: unlike the app route, it also refuses a direction that is
// no longer current. Membership, notes_at and the write are checked under the same direction lock.
func (s *Service) setCurrentDirectionNotes(ctx context.Context, id, notes string, from *directionowner.NotesFrom) (string, *time.Time, error) {
	return s.setDirectionNotesMode(ctx, id, notes, from, true)
}

func (s *Service) setDirectionNotesMode(ctx context.Context, id, notes string, from *directionowner.NotesFrom, requireCurrent bool) (string, *time.Time, error) {
	if requireCurrent {
		// Every Leaders update goes through updateSettings (prefs.change). Hold it across the membership check and the
		// notes write so ending or remaking the direction cannot slip between them and produce a false success.
		s.prefs.change.Lock()
		defer s.prefs.change.Unlock()
	}
	notes = cleanDirectionNotes(notes)
	// What a current leader or noted conversation was told before this save: the baseline Owner.NotesInEffect keeps while it
	// works when no send has recorded one yet (a leader from before #11392, or one never sent to since). Read before
	// the lock, since directionPrompt reads the record itself, and used only if the notes are still the ones it read.
	var before *prompts.DirectionNotes
	if slices.Contains(s.settings(ctx).Leaders, id) || s.hasActiveConversationNotes(ctx, id) {
		p := s.directionPrompt(ctx, id)
		before = &p
	}
	legacyLeader := slices.Contains(s.settings(ctx).Leaders, id)
	eligibleSide := !requireCurrent && s.ordinarySideEligible(ctx, id)
	hostMachine := ""
	if eligibleSide || !legacyLeader {
		hostMachine = s.directionMachine(ctx, s.settings(ctx), id)
	}
	mayCreate := func() bool {
		return convpins.CanCreateConversationDirection(id, requireCurrent, s.supervisionRoleOf(ctx, id).IsLeader(), eligibleSide)
	}
	at, saved, err := s.directions().SaveNotes(ctx, directionowner.NewEdit(id, hostMachine, legacyLeader, requireCurrent, mayCreate), notes, from, before)
	if err != nil {
		return "", nil, err
	}
	if saved {
		s.directionsSoon()
	}
	return notes, at, nil
}

// setDirectionAutoReviewPolicy updates direction id's auto-review policy (nil expected skips CAS).
// Lock order mirrors setDirectionNotesMode: s.prefs.change, then the records' own.
func (s *Service) setDirectionAutoReviewPolicy(ctx context.Context, id string, policy assistantwire.AutoReviewPolicy, expected *assistantwire.AutoReviewPolicy, requireCurrent bool) (assistantwire.AutoReviewPolicy, error) {
	if !policy.Valid() {
		return "", fmt.Errorf("invalid auto_review_policy %q", policy)
	}
	if requireCurrent {
		s.prefs.change.Lock()
		defer s.prefs.change.Unlock()
	}
	legacyLeader := slices.Contains(s.settings(ctx).Leaders, id)
	eligibleSide := !requireCurrent && s.ordinarySideEligible(ctx, id)
	hostMachine := ""
	if eligibleSide || !legacyLeader {
		hostMachine = s.directionMachine(ctx, s.settings(ctx), id)
	}
	mayCreate := func() bool {
		return convpins.CanCreateConversationDirection(id, requireCurrent, s.supervisionRoleOf(ctx, id).IsLeader(), eligibleSide)
	}
	saved, err := s.directions().SavePolicy(ctx, directionowner.NewEdit(id, hostMachine, legacyLeader, requireCurrent, mayCreate), policy, expected)
	if err != nil {
		return "", err
	}
	if saved {
		s.directionsSoon()
	}
	return policy, nil
}

func notesChangedInfo(err error) (string, *time.Time, bool) {
	var ch *directionowner.NotesChanged
	if errors.As(err, &ch) {
		return ch.Notes, ch.At, true
	}
	return "", nil, false
}

func (s *Service) directionNotesRoutes() {
	convpins.DirectionNotesRoutes(s.handle,
		func(ctx context.Context, id string, p assistantwire.AutoReviewPolicy) (assistantwire.AutoReviewPolicy, error) {
			return s.setDirectionAutoReviewPolicy(ctx, id, p, nil, false)
		},
		func(ctx context.Context, id, notes string, hasFrom bool, fromAt *time.Time) (string, *time.Time, error) {
			if hasFrom {
				return s.setDirectionNotes(ctx, id, notes, &directionowner.NotesFrom{At: fromAt})
			}
			return s.setDirectionNotes(ctx, id, notes, nil)
		},
		func(err error) bool { return errors.Is(err, directionowner.ErrNoDirection) }, notesChangedInfo)
}

func writeDirectionNotesError(w http.ResponseWriter, err error) {
	convpins.WriteDirectionNotesError(w, err, func(e error) bool { return errors.Is(e, directionowner.ErrNoDirection) }, notesChangedInfo)
}

// directionPrompt is what direction id is told of itself: its name, notes and filed project's name and goal (the
// knowledge base unread: no project line; the notes still go).
func (s *Service) directionPrompt(ctx context.Context, id string) prompts.DirectionNotes {
	out := prompts.DirectionNotes{Lang: convpins.DirectionLang(s.lang(ctx))}
	d := s.directions().Of(id)
	if d == nil {
		return out
	}
	out.Notes = d.Notes
	out.Name = s.leaderNames(ctx, []string{id})[id]
	project := cmp.Or(d.Project, s.convProjects.Project(ctx, s.store(), id))
	if project != "" {
		if e, err := s.knowledge.Get(ctx); err == nil && e != nil {
			if p, ok := kbProjectBySlug(e, project); ok {
				out.ProjectName, out.ProjectGoal = oneLine(p.Name), clip(oneLine(p.Goal), 300)
			}
		}
	}
	if out.Notes == "" {
		// Without the owner's notes a project's goal alone is not added: a leader without notes keeps its policy as
		// it was before notes existed, and a project being rewritten never restarts it.
		out.ProjectGoal = ""
	}
	return out
}

func (s *Service) hasActiveConversationNotes(ctx context.Context, id string) bool {
	d := s.directions().Of(id)
	return d != nil && convpins.ShouldApplyConversationNotes(s.isLeader(ctx, id), true, d.ConversationOnly, d.EndedAt != nil, d.Outside != nil, d.Notes != "")
}

// leaderPolicy is the policy in effect for a direction's or noted conversation. Notes and the leader/side role move together on
// a send that finds it idle. A busy send keeps both the role and notes already running, and the same in-flight outcome
// handling puts back a move the node refused. That covers ending and re-pinning a direction in either order.
func (s *Service) leaderPolicy(ctx context.Context, id, policy string, idle bool, role supervisionrole.Role, cfg Settings) (string, error) {
	if policy == "" || id == "" {
		return policy, nil
	}
	block := ""
	if s.isLeader(ctx, id) || s.hasActiveConversationNotes(ctx, id) {
		block = prompts.RenderDirectionNotes(s.directionPrompt(ctx, id))
	}
	block, held, err := s.directions().NotesInEffect(ctx, id, block, idle, role)
	if err != nil {
		return "", err
	}
	if held != role {
		policy = s.supervisionPolicyOf().PolicyForRole(held, cfg.supervisionPolicyFor(held))
	}
	if block != "" {
		policy += "\n\n" + block
	}
	return policy, nil
}

// directionRolesChanged has the records take over the roles of the conversations that joined or left the leaders, once
// that membership is committed (Owner.RolesMoved).
func (s *Service) directionRolesChanged(ctx context.Context, before, after []string) {
	cfg, machines := s.settings(ctx), map[string]string{}
	for _, id := range slices.Concat(before, after) {
		if !slices.Contains(before, id) || !slices.Contains(after, id) {
			machines[id] = s.directionMachine(ctx, cfg, id)
		}
	}
	s.directions().RolesMoved(ctx, before, after, machines)
}

func leadIdle(c proto.Session, known bool) bool {
	return convpins.LeadIdle(c, known, backgroundRunning(c))
}

// directionContext is the block a new Agent gets for the directions its work belongs to: the direction of lead (the
// leader conversation supervising or starting it; "" none) and those filed under one of the projects slugs. Only
// directions with notes, current ones, each once, the lead's first; at most projectContextMost of them.
func (s *Service) directionContext(ctx context.Context, lead string, slugs []string) string {
	cfg := s.settings(ctx)
	var ids []string
	if lead != "" && (slices.Contains(cfg.Leaders, lead) || s.hasActiveConversationNotes(ctx, lead)) {
		ids = append(ids, lead)
	}
	if len(slugs) > 0 {
		records, _ := s.directions().All(ctx)
		for _, id := range slices.Sorted(maps.Keys(records)) {
			d := records[id]
			proj := cmp.Or(d.Project, s.convProjects.Project(ctx, s.store(), id))
			if d.EndedAt == nil && d.Notes != "" && proj != "" && slices.Contains(slugs, proj) && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	var blocks []string
	for _, id := range ids {
		if !slices.Contains(cfg.Leaders, id) && !s.hasActiveConversationNotes(ctx, id) {
			continue
		}
		if block := prompts.RenderTodoDirection(s.directionPrompt(ctx, id)); block != "" {
			blocks = append(blocks, block)
		}
		if len(blocks) == projectContextMost {
			break
		}
	}
	return strings.Join(blocks, "\n\n")
}

// directionStatus is the one-line status of the project leader id's direction is filed under, for its per-message
// context; "" when the direction has no notes (a leader without them sees its context as before), no project, or the
// knowledge base cannot be read.
func (s *Service) directionStatus(ctx context.Context, id string) string {
	d := s.directions().Of(id)
	if d == nil || d.Notes == "" || d.Project == "" {
		return ""
	}
	e, err := s.knowledge.Get(ctx)
	if err != nil || e == nil {
		return ""
	}
	if p, ok := kbProjectBySlug(e, d.Project); ok {
		return clip(oneLine(p.OneLine), 300)
	}
	return ""
}
