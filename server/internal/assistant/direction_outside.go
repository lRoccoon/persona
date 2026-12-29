package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Outside directions (#8236) have an ordinary direction record and current-leader membership, but deliberately no
// Persona conversation. Their optional Agent reference is metadata for opening the work, not task supervision: the
// existing missing-conversation route sends the direction's task signals to the main chat.
var errDirectionInvalid = errors.New("invalid direction")

type directionCreateInput struct {
	Name      string `json:"name"`
	Project   string `json:"project"`
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

func directionInvalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errDirectionInvalid, fmt.Sprintf(format, args...))
}

// createOutsideDirection creates a direction without creating a conversation, title, model turn or to-do. The settings
// membership, ordinary record and outside marker are committed together; caches change only after that commit.
func (s *Service) createOutsideDirection(ctx context.Context, in directionCreateInput) (*leaderView, error) {
	name := directionowner.CleanName(in.Name)
	if name == "" {
		return nil, directionInvalidf("name is required")
	}
	if strings.TrimSpace(in.Project) == "" {
		return nil, directionInvalidf("project is required")
	}
	project, err := s.todoProject(ctx, in.Project)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errDirectionInvalid, err)
	}
	machine, session := strings.TrimSpace(in.MachineID), strings.TrimSpace(in.SessionID)
	if (machine == "") != (session == "") {
		return nil, directionInvalidf("machine_id and session_id must be supplied together")
	}
	ref := db.OutsideDirection{}
	if machine != "" {
		am, ok := s.device(ctx, machine)
		if !ok {
			return nil, directionInvalidf("no machine %q on this assistant manager", machine)
		}
		c, ok := s.session(ctx, am.ID, session)
		if !ok {
			return nil, directionInvalidf("no session %q on machine %q", session, am.ID)
		}
		if c.Assistant {
			return nil, directionInvalidf("the external session must be a coding Agent, not a Persona conversation")
		}
		ref = db.OutsideDirection{MachineID: am.ID, SessionID: c.SessionID}
	}
	if _, ok := s.store().(outsideDirectionStore); !ok {
		return nil, errors.New("outside directions need the assistant manager database")
	}
	if err := s.repairDirectionLeaders(ctx); err != nil {
		return nil, err
	}
	id, now := "dir_"+randomHex(16), time.Now().UTC()
	var view *leaderView
	for {
		var fenceWait chan struct{}
		_, err = s.updateSettingsSave(ctx, func(v *Settings) error {
			if len(v.Leaders) >= leadersMost {
				return convpins.WrapLocalized(directionowner.ErrConflict, convpins.DirectionLimitError(leadersMost))
			}
			if slices.Contains(v.Leaders, id) {
				return fmt.Errorf("%w: direction id already exists", directionowner.ErrConflict)
			}
			v.Leaders = append(slices.Clone(v.Leaders), id)
			return nil
		}, func(ctx context.Context, w settings.ProfileEdit, profile storedSettings) error {
			if err := s.directions().CreateOutside(ctx, id, name, project, now, ref, profile, outsideWrite{s, w, ref, &fenceWait}); err != nil {
				return err
			}
			view = &leaderView{External: true, MachineID: ref.MachineID, SessionID: ref.SessionID, By: directionowner.ByUser, At: now}
			view.ID, view.Title, view.Name, view.Project = id, name, name, project
			return nil
		})
		if errors.Is(err, idleclose.ErrCloseFenceActive) && fenceWait != nil {
			select {
			case <-fenceWait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		break
	}
	if err != nil {
		return nil, err
	}
	s.settingsChanged(ctx)
	s.directionsSoon()
	return view, nil
}

// outsideDirectionStore is the manager database's conversationless-direction persistence. It is separate from Store's
// base settings contract so lightweight assistant stores keep their existing behavior; outside creation requires it.
type outsideDirectionStore interface {
	OutsideDirections(context.Context) (map[string]db.OutsideDirection, error)
	CreateOutsideDirection(context.Context, string, db.OutsideDirection, map[string]any) error
}

// outsideWrite commits a new outside direction with the settings commit under way. wait is the close of its Agent that
// is running right now, when that refused it.
type outsideWrite struct {
	s    *Service
	w    settings.ProfileEdit
	ref  db.OutsideDirection
	wait *chan struct{}
}

func (o outsideWrite) Fenced() error {
	if o.ref.MachineID != "" && o.ref.SessionID != "" {
		if ch := o.s.idleCloseFenceFor(o.ref.MachineID, o.ref.SessionID); ch != nil {
			*o.wait = ch
			return idleclose.ErrCloseFenceActive
		}
	}
	return nil
}

func (o outsideWrite) Create(ctx context.Context, id string, ref db.OutsideDirection, values map[string]any) error {
	st, w := o.w.Store(), o.w
	if settings.Conditional(st) {
		writer, ok := st.(interface {
			CreateOutsideDirectionWithRevision(context.Context, string, db.OutsideDirection, int64, map[string]any) error
		})
		if !ok {
			return errors.New("outside directions need revision-checked storage")
		}
		err := writer.CreateOutsideDirectionWithRevision(ctx, id, ref, w.Revision(), values)
		if errors.Is(err, db.ErrSettingRevisionConflict) {
			return fmt.Errorf("%w: %w", directionowner.ErrConflict, err)
		}
		return err
	}
	if writer, ok := st.(outsideDirectionStore); ok {
		return writer.CreateOutsideDirection(ctx, id, ref, values)
	}
	return errors.New("outside directions need the assistant manager database")
}

// writeDirectionProgress reports on any current direction, conversation-backed or outside. Holding the settings write
// lock keeps an end from slipping between the current-direction check and the durable report.
func (s *Service) writeDirectionProgress(ctx context.Context, id string, in assistantwire.LeaderProgressInput) (*leaderView, error) {
	p, err := supervisequeue.NormalizeProgress(in, time.Now().UTC())
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errDirectionInvalid, err)
	}
	s.prefs.change.Lock()
	defer s.prefs.change.Unlock()
	cfg, ok := s.savedSettings(ctx)
	if !ok {
		return nil, errors.New("the assistant's settings could not be read")
	}
	if id == "" || id == cfg.Main || !slices.Contains(cfg.Leaders, id) {
		return nil, directionowner.ErrNoDirection
	}
	if _, err := s.leaderProgressReport(ctx, id, p); err != nil {
		return nil, err
	}
	d := s.directions().Of(id)
	if d == nil {
		// The report is durable and its event is queued. A response-decoration read must not turn that committed write
		// into an apparent failure that a caller might retry; GET leaders will fill in the ordinary metadata again.
		view := leaderView{Progress: &p}
		view.ID, view.Title, view.Name = id, id, id
		return &view, nil
	}
	titles, _ := s.titles.Snapshot()
	pnames, pok := s.projectNames(ctx, d.Project)
	view := directionLeaderView(id, d, titles[id].Title(), pnames, pok, "", "")
	s.directionsSoon()
	return &view, nil
}

func directionNodeReply(view *leaderView, err error) map[string]any {
	return convpins.DirectionNodeReply(view, err,
		func(e error) bool { return errors.Is(e, errDirectionInvalid) },
		func(e error) bool {
			return errors.Is(e, directionowner.ErrNoDirection) || errors.Is(e, directionowner.ErrConflict)
		},
	)
}

func (s *Service) directionOutsideRoutes() {
	convpins.DirectionOutsideRoutes(s.handle, todoWriter, s.createOutsideDirection, s.writeDirectionProgress, func(err error) int {
		switch {
		case errors.Is(err, errDirectionInvalid):
			return http.StatusBadRequest
		case errors.Is(err, directionowner.ErrNoDirection):
			return http.StatusNotFound
		case errors.Is(err, directionowner.ErrConflict):
			return http.StatusConflict
		default:
			return http.StatusServiceUnavailable
		}
	})
}
