package assistant

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/convproject"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

type tagsHost struct {
	platform.Base
	s *Service
}

func (s *Service) tagEditor() convtags.Editor[storedSettings] {
	return convtags.NewEditor[storedSettings](tagsHost{s, s}, &s.prefs.change, &s.tags)
}

// Organize chats (convorganize, #32854) reads the assistant as GET /api/v1/assistant answers it, group membership
// included (#33538), leaves the registry's supervisors out and runs on Sorting's model.
func (h tagsHost) Snapshot(ctx context.Context) ([]byte, []string, error) {
	cfg, members, ok := h.s.settingsAndMembership(ctx)
	if !ok {
		return nil, nil, errors.New("read conversation groups and members")
	}
	v := h.s.viewWithSettings(ctx, h.s.effective(ctx, cfg), false)
	members.Apply(v.Conversations, v.Manager, h.s.sameMachine)
	raw, err := json.Marshal(v)
	return raw, h.s.supervisors(ctx).ActiveIDs(ctx), err
}
func (h tagsHost) Model(ctx context.Context) (*ai.Client, error) {
	_, err := h.s.models().ResolveModel(ctx, models.PurposeOrganize)
	return h.s.models().PurposeModel(models.PurposeOrganize), err
}
func (tagsHost) ValidConversationID(id string) bool { return validSessionID(id) }
func (tagsHost) GroupFields(record storedSettings) ([]assistantwire.ConversationGroup, []string) {
	v := record.Value()
	return v.ConversationGroups, v.ConversationTagFilters
}
func (tagsHost) WithGroupFields(record storedSettings, groups []assistantwire.ConversationGroup, filters []string) storedSettings {
	v := record.Value()
	v.ConversationGroups, v.ConversationTagFilters = groups, filters
	return record.With(v)
}

// stageConversationDefaultTagsLocked keeps a new channel conversation's defaults in the
// transaction that delivers its receipt. The profile write lock precedes the channel and tag books.
func (s *Service) stageConversationDefaultTagsLocked(ctx context.Context, st Store, run *channel.Run, tags []string, save func(map[string]int64, convtags.Records) (bool, error)) error {
	return s.tagEditor().CommitDefaultsLocked(ctx, st, run.MachineID, run.SessionID, tags, titleByAssistant, save)
}

func (h tagsHost) LegacyGroups(ctx context.Context) []assistantwire.ConversationGroup {
	return h.s.settings(ctx).ConversationGroups
}

func (tagsHost) CompareGroupRename(ctx context.Context, st convtags.GroupStore, expected map[string]int64, values map[string]any, from, to string) (map[string]int64, bool, error) {
	return convtags.CompareGroupRenameAdmissions(ctx, st, expected, values, from, to)
}

func (h tagsHost) TagTarget(ctx context.Context, st settings.RevisionStore, profile *storedSettings, machine, id string) (string, int64, error) {
	s := h.s
	return convtags.ResolveTagTarget(ctx, st, deletedConversationsKey, machine, id, func() string {
		if profile == nil {
			return s.directionMachineNow(ctx, id)
		}
		return s.directionMachine(ctx, s.effective(ctx, profile.Value()), id)
	}, validSessionID, s.conversationAvailable, s.physicalAliases, func(rows map[string]deletedConversation, alias, id string) bool {
		_, deleted := lookupRuntimeListID(rows, alias, id)
		return deleted
	}, s.conversationDeletedError)
}

// Only the JSON profile and tags committed together. Refresh just the independent digest, from that same store.
// A read outage after commit expires the cache, but must not report that the durable mutation failed.
func (h tagsHost) InstallGroupProfile(ctx context.Context, st settings.RevisionStore, profile *storedSettings) {
	digest, err := settings.ReadDigest(ctx, st)
	h.s.prefs.profile.InstallGroup(profile, digest, err, func(p storedSettings) *int { return p.Value().attentionDigest }, withProfileDigest)
}

// Keep the last confirmed retention and other settings. Only a settled read may mark them fresh again.
func (h tagsHost) InvalidateGroupProfile(before int64) {
	h.s.prefs.profile.Invalidate(&before)
}

func (h tagsHost) GroupsChanged(ctx context.Context) {
	h.s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{
		Type: assistantwire.SettingsChangedEventType, Manager: assistantwire.ManagerID(h.s.managerIdentity()),
	})
	h.s.settingsChanged(ctx)
}

func (h tagsHost) SyncResidents(ctx context.Context, profile *storedSettings, prevGroups, nextGroups []assistantwire.ConversationGroup, prevRecords, nextRecords convtags.Records, touchedIDs []string) (convtags.ResidentTransition, error) {
	v := profile.Value()
	tr, err := h.s.syncResidentsInMemory(ctx, &v, prevGroups, nextGroups, prevRecords, nextRecords, touchedIDs)
	if err == nil && tr.ProfileChanged() {
		*profile = profile.With(v)
	}
	return tr, err
}

func (s *Service) syncResidentsInMemory(ctx context.Context, v *Settings, prevGroups, nextGroups []assistantwire.ConversationGroup, prevRecords, nextRecords convtags.Records, touchedIDs []string) (convtags.ResidentTransition, error) {
	v.PinnedConversations = v.normalizedPins()
	isOutside := convtags.NewOutsideChecker(ctx, s.store(), func(id string) bool { d := s.directions().Of(id); return d != nil && d.Outside != nil })
	var tr convtags.ResidentTransition
	_, err := s.updateProfile(ctx, nil, profileEditOptions{
		inMemory: v,
		leaders: func(seats *[]string, _ settings.ProfileEdit) error {
			var err error
			tr, err = convtags.SyncResidentSeats(ctx, v.Main, v.BackgroundSupervisor, prevGroups, nextGroups, prevRecords, nextRecords, touchedIDs,
				seats, &v.PinnedConversations, &v.AgentConversations, leadersMost, convpins.DropPin, convpins.HasPin, convpins.DropPlacement, convpins.End,
				func(id string) (string, bool, error) {
					if s.archive().Has(id) || isRouterSessionRestricted(ctx, s, id) {
						return "", false, nil
					}
					machine, _, _, err := resolveEditableConversation(ctx, s, *v, id, convpins.ErrRole, convpins.ErrMissing)
					return convtags.ClassifyPromoteResult(machine, err, convpins.ErrRole, convpins.ErrMissing, convpins.ErrUnavailable)
				},
				isOutside, func(limit int) error {
					return convpins.WrapLocalized(convtags.ErrResidentLimit, convpins.DirectionLimitError(limit))
				})
			return err
		},
	})
	return tr, err
}

func (h tagsHost) ResidentsChanged(ctx context.Context, prevProfile, nextProfile storedSettings, tr convtags.ResidentTransition) {
	s, cctx := h.s, context.WithoutCancel(ctx)
	prev, next := prevProfile.Value(), nextProfile.Value()
	convtags.FinishResidentTransition(prev.Main, prev.BackgroundSupervisor, next.Main, next.BackgroundSupervisor, tr,
		s.directions().ProfileChanged, func(a, b []string) { s.directionRolesChanged(cctx, a, b) },
		func(id, machine string) { s.promoteResidentDirection(cctx, id, machine) },
		func(id string) { s.finishEndedDirectionWithHandBack(cctx, id, false) }, s.directionsSoon)
}

func (s *Service) promoteResidentDirection(ctx context.Context, id, machine string) {
	if _, prior, err := s.directions().Promote(ctx, id, machine, "", ""); err == nil {
		convpins.FinishPinPromotion(ctx, id, short(id), prior, s.directionTodoOps(), s.directionTreeSoon, s.directionsSoon)
	}
}

func (s *Service) finishProfileResidents(ctx context.Context, tr convtags.ResidentTransition) {
	cctx := context.WithoutCancel(ctx)
	convtags.FinishResidentEffects(tr, func(id, machine string) { s.promoteResidentDirection(cctx, id, machine) }, func(id string) { s.finishEndedDirectionWithHandBack(cctx, id, false) }, s.directionsSoon)
}

// Capture groups and membership together. Reading them never publishes a snapshot or retries a write.
func (s *Service) settingsAndMembership(ctx context.Context) (Settings, convtags.Membership, bool) {
	st, ok := s.store().(settings.RevisionStore)
	if !ok {
		v, ok := s.settingsLastGood(ctx)
		return v, convtags.Membership{}, ok && s.tags.LegacyViewOK()
	}
	b := &s.prefs
	b.change.Lock()
	defer b.change.Unlock()
	for retry := false; ; retry = true {
		cached, fresh, pending, publish := b.profile.PairedRead(retry)
		p, members, err := s.tags.View(ctx, st, cached, fresh, pending, func(p *storedSettings, d *int) (*storedSettings, bool) {
			*p = withProfileDigest(*p, d)
			return publish(p)
		})
		if err != nil {
			s.logf("read conversation groups and members: %v", err)
			return Settings{}, convtags.Membership{}, false
		}
		if p != nil {
			return p.Value(), members, true
		}
		if ctx.Err() != nil {
			return Settings{}, convtags.Membership{}, false
		}
	}
}

func (s *Service) conversationTagsRecords() (convtags.Records, bool) {
	return s.tags.Records(context.Background(), s)
}

func (s *Service) setConversationTags(ctx context.Context, machine, id string, tags []string, by string) (bool, error) {
	return s.tagEditor().ReplaceTags(ctx, machine, id, tags, by, nil)
}

// toolConversationTagsSet is the conversation_tags_set MCP tool.
func (s *Service) toolConversationTagsSet(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var target proto.Session
	return convtags.RunTagSetTool(ctx, s.tagEditor(), args, self,
		func(id string) (string, string, string, error) {
			c, err := s.accessibleConversation(ctx, self, id)
			if err != nil {
				return "", "", "", err
			}
			target = c
			return c.MachineID, c.SessionID, conversationName(c, s.settings(ctx).Main), nil
		},
		func(machine, sid, name string, project json.RawMessage) (string, error) {
			return s.convProjects.Tool(ctx, convProjectHost{s}, machine, sid, project, func(p string) error {
				return s.confirmCrossSpaceMutation(ctx, self, target, "conversation_tags_set", p, "project of "+name, args, "nothing changed")
			})
		},
		func(_, name, summary string, proposal json.RawMessage) error {
			return s.confirmCrossSpaceMutation(ctx, self, target, "conversation_tags_set", summary, "tag "+name, proposal, "nothing changed")
		}, titleByAssistant)
}

type convProjectHost struct{ s *Service } // convproject's Host

func (h convProjectHost) Store() convproject.Store                     { return h.s.store() }
func (h convProjectHost) Engine(c context.Context) (*kb.Engine, error) { return h.s.knowledge.Get(c) }
func (h convProjectHost) Conversation(ctx context.Context, id string) (string, []string, error) {
	titles, _ := h.s.titles.Snapshot()
	tags, _ := h.s.conversationTagsRecords()
	words := []string{titles[id].Title()}
	if tags[id] != nil {
		words = append(words, tags[id].Tags...)
	}
	machine := h.s.directionMachineNow(ctx, id)
	return machine, words, h.s.conversationAvailable(ctx, machine, id)
}

// A space default applies only after an explicit or conversation project.
// A stale default must not prevent an otherwise valid task from being created.
func (s *Service) inheritedProject(ctx context.Context, id, given string) string {
	h := convProjectHost{s}
	if v := s.convProjects.Inherited(ctx, h, id, given); v != "" {
		return v
	}
	slug, known := s.conversationSpace(ctx, id)
	if known && slug != "" {
		for _, project := range s.spaceProfile(ctx, slug).Projects {
			if v, err := convproject.Resolve(ctx, h, project); err == nil {
				return v
			}
		}
	}
	return ""
}
