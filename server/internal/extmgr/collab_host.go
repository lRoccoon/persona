package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/collab"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Multi-agent group collaboration (#18605) as a first-party messaging source. The engine (internal/collab) runs here,
// in the manager, beside the extensions' messaging sources: its groups are the Messages tab's "collab" source, served
// in-process instead of through an extension program. It is off by default; the owner turns it on in Settings
// (PUT /api/v1/settings/collab), and only then does GET /api/v1/messaging list it.
//
// Its state is one snapshot in the settings table (collabStateKey), saved on every change and rolled back when a save
// fails (collab.NewKVStore). Without a database (a hub with no Postgres, the tests) it lives in memory only.

const (
	collabEnabledKey = "collab.enabled"
	collabStateKey   = "collab.state"
	// collabOwnerID is the owner's participant id in every group: the Messages tab sends as it.
	collabOwnerID collabwire.ParticipantID = "owner"
	// collabDetailMessages is how many of a group's latest messages its detail carries.
	collabDetailMessages = 200
)

var (
	errCollabValue       = i18n.Err("hub-collab.value")
	errCollabFullAccess  = i18n.Err("hub-collab.full_access")
	errCollabOff         = i18n.Err("hub-collab.off")
	errCollabUnavailable = i18n.Err("hub-collab.unavailable")
	errCollabNeedsDevice = i18n.Err("hub-collab.needs_device")
)

// collabHost is the engine and its Messages adapter, made on first use.
type collabHost struct {
	mu      sync.Mutex
	known   bool // enabled was read from the store
	enabled bool
	engine  *collab.Engine
	adapter *collab.MessagingAdapter
	handler http.Handler
	// executor hands issued turns to the members (collab_executor.go); pollInterval is how often a transport looks
	// for an answer (0: defaultCollabPollInterval; the tests set it).
	executor     *collab.Executor
	pollInterval time.Duration

	// Coalesced messaging.changed pushes for the source, as an extension's are (extension_messaging.go).
	pushMu  sync.Mutex
	pending *wire.MessagingChanged
	timer   *time.Timer
}

type collabSetting struct {
	Enabled  bool `json:"enabled"`
	Writable bool `json:"writable"`
}

// collabOn says whether the owner turned group collaboration on.
func (h *Manager) collabOn(ctx context.Context) (bool, error) {
	c := &h.collab
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.known {
		return c.enabled, nil
	}
	if h.store != nil {
		var v *bool
		if _, err := h.store.Setting(ctx, collabEnabledKey, &v); err != nil {
			return false, err
		}
		c.enabled = v != nil && *v
	}
	c.known = true
	return c.enabled, nil
}

// collabOnNow is collabOn for callers with no way to report an error (the features list, the sources list).
func (h *Manager) collabOnNow() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	on, err := h.collabOn(ctx)
	if err != nil {
		h.logf("collab: reading whether it is on: %v", err)
	}
	return on
}

func (h *Manager) setCollab(ctx context.Context, enabled bool) (collabSetting, error) {
	c := &h.collab
	c.mu.Lock()
	if h.store != nil {
		if err := h.store.PutSetting(ctx, collabEnabledKey, enabled); err != nil {
			c.mu.Unlock()
			return collabSetting{}, err
		}
	}
	changed := !c.known || c.enabled != enabled
	c.known, c.enabled = true, enabled
	c.mu.Unlock()
	if changed {
		// The apps read the sources again (settings_changed) and the hub its features (messaging).
		h.pushCollabChanged(wire.MessagingChanged{Source: collabwire.MessagingSourceID, SettingsChanged: true})
		h.sendReport()
	}
	return collabSetting{Enabled: enabled, Writable: true}, nil
}

// collabEngine is the engine, made on first use from the saved snapshot.
func (h *Manager) collabEngine(ctx context.Context) (*collab.Engine, *collab.MessagingAdapter, http.Handler, error) {
	c := &h.collab
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.engine != nil {
		return c.engine, c.adapter, c.handler, nil
	}
	var store collab.Store
	if h.store == nil {
		store = collab.NewMemoryStore()
	} else {
		st := h.store
		kv, err := collab.NewKVStore(func() ([]byte, error) {
			var raw json.RawMessage
			if _, err := st.Setting(ctx, collabStateKey, &raw); err != nil {
				return nil, err
			}
			return raw, nil
		}, func(raw []byte) error {
			// A save outlives the request that made the change: a client that leaves must not undo it half-way.
			saveCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return st.PutSetting(saveCtx, collabStateKey, json.RawMessage(raw))
		})
		if err != nil {
			return nil, nil, nil, err
		}
		store = kv
	}
	c.engine = collab.NewEngine(store, collab.WithMessagingChangedSink(h.pushCollabChanged))
	c.adapter = collab.NewMessagingAdapter(c.engine, collab.WithOwnerParticipant(collabOwnerID, h.collabOwnerName()))
	c.handler = c.adapter.Handler()
	h.collabStarted(c.engine)
	return c.engine, c.adapter, c.handler, nil
}

// collabStarted attaches the member executor to a new engine (called under collab.mu).
func (h *Manager) collabStarted(eng *collab.Engine) {
	x := collab.NewExecutor(eng, h.newCollabTransport(), h.logf)
	x.Start()
	h.collab.executor = x
}

// stopCollab cancels the turns in flight (the manager stopping, a test ending).
func (h *Manager) stopCollab() {
	h.collab.mu.Lock()
	x := h.collab.executor
	h.collab.mu.Unlock()
	if x != nil {
		x.Close()
	}
}

func (h *Manager) collabOwnerName() string {
	if n := strings.TrimSpace(h.ownerName()); n != "" {
		return n
	}
	return "Owner"
}

// pushCollabChanged coalesces the source's changes over a second, then pushes them to the apps as
// {type: messaging, source: collab, conversations, settings_changed?}.
func (h *Manager) pushCollabChanged(ev wire.MessagingChanged) {
	c := &h.collab
	c.pushMu.Lock()
	defer c.pushMu.Unlock()
	ev.Source = collabwire.MessagingSourceID
	if c.pending == nil {
		cp := ev
		cp.Conversations = slices.Clone(ev.Conversations)
		c.pending = &cp
	} else {
		mergeMessagingChanged(c.pending, &ev)
	}
	if c.timer == nil {
		c.timer = time.AfterFunc(time.Second, h.flushCollabChanged)
	}
}

func (h *Manager) flushCollabChanged() {
	c := &h.collab
	c.pushMu.Lock()
	ev := c.pending
	c.pending, c.timer = nil, nil
	c.pushMu.Unlock()
	if ev == nil {
		return
	}
	conversations := ev.Conversations
	if conversations == nil {
		conversations = []string{}
	}
	h.broadcast(extwire.MessagingChangedEvent{
		Type:            extwire.EventMessagingChanged,
		Source:          ev.Source,
		Conversations:   conversations,
		SettingsChanged: ev.SettingsChanged,
	})
}

// collabMessagingSource is the source as GET /api/v1/messaging lists it.
func collabMessagingSource() wire.MessagingSource {
	it := collab.CollabMessagingItem()
	return wire.MessagingSource{Extension: collabwire.MessagingExtensionID, ID: it.ID, Name: it.Name, Icon: it.Icon,
		Capabilities: it.Capabilities}
}

// serveCollabMessaging answers /api/v1/messaging/collab/... in-process. It keeps the protocol's route list and the
// owner's-own-device write gate the extensions' sources have.
func (h *Manager) serveCollabMessaging(w http.ResponseWriter, r *http.Request, rest string) {
	if _, ok := lookupMessagingRoute(r.Method, rest); !ok {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("no such messaging route"))
		return
	}
	if refuseMessagingWrite(w, r) {
		return
	}
	if !h.collabReady(w, r) {
		return
	}
	_, _, handler, err := h.collabEngine(r.Context())
	if err != nil {
		h.logf("collab: starting: %v", err)
		writeErrCode(w, http.StatusServiceUnavailable, "collab_unavailable", errCollabUnavailable)
		return
	}
	handler.ServeHTTP(w, r)
}

// collabReady answers 404 when collaboration is off (as for a source nobody has) and says whether it is on.
func (h *Manager) collabReady(w http.ResponseWriter, r *http.Request) bool {
	on, err := h.collabOn(r.Context())
	if err != nil {
		h.logf("collab: reading whether it is on: %v", err)
		writeErrCode(w, http.StatusServiceUnavailable, "collab_unavailable", errCollabUnavailable)
		return false
	}
	if !on {
		writeErrCode(w, http.StatusNotFound, "collab_off", errCollabOff)
		return false
	}
	return true
}

func (h *Manager) collabRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/settings/collab", h.collabSettingsHTTP)
	api.HandleFunc("PUT /api/v1/settings/collab", h.collabSettingsHTTP)
	api.HandleFunc("GET /api/v1/collab/groups", h.collabAPI(h.listCollabGroups))
	api.HandleFunc("POST /api/v1/collab/groups", h.collabAPI(h.createCollabGroup))
	api.HandleFunc("GET /api/v1/collab/groups/{id}", h.collabAPI(h.getCollabGroup))
	api.HandleFunc("POST /api/v1/collab/groups/{id}/members", h.collabAPI(h.addCollabMember))
	api.HandleFunc("POST /api/v1/collab/groups/{id}/takeover", h.collabAPI(h.collabRunControl("takeover")))
	api.HandleFunc("POST /api/v1/collab/groups/{id}/runs/{run}/pause", h.collabAPI(h.collabRunControl("pause")))
	api.HandleFunc("POST /api/v1/collab/groups/{id}/runs/{run}/stop", h.collabAPI(h.collabRunControl("stop")))
	api.HandleFunc("POST /api/v1/collab/groups/{id}/messages/{msg}/relay", h.collabAPI(h.postCollabRelay))
}

func (h *Manager) collabSettingsHTTP(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r.Context())
	if p.Role != roleFull || p.Paired || p.Extension != "" {
		writeErr(w, http.StatusForbidden, errCollabFullAccess)
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		on, err := h.collabOn(r.Context())
		if err != nil {
			h.logf("collab: reading whether it is on: %v", err)
			writeErrCode(w, http.StatusServiceUnavailable, "collab_unavailable", errCollabUnavailable)
			return
		}
		writeJSON(w, collabSetting{Enabled: on, Writable: true})
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeBodyErr(w, err, errCollabValue)
		return
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF || in.Enabled == nil {
		writeBodyErr(w, err, errCollabValue)
		return
	}
	state, err := h.setCollab(r.Context(), *in.Enabled)
	if err != nil {
		h.logf("collab: saving the setting: %v", err)
		writeErrCode(w, http.StatusServiceUnavailable, "collab_unavailable", errCollabUnavailable)
		return
	}
	writeJSON(w, state)
}

// collabAPI is a group collaboration route: the owner's full-access apps only, collaboration on, and every write
// from one of the owner's own signed-in devices (a group's writes reach Agents, as a messaging send does).
func (h *Manager) collabAPI(fn func(http.ResponseWriter, *http.Request, *collab.Engine)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := principalOf(r.Context())
		if p.Role != roleFull || p.Paired || p.Extension != "" {
			writeErr(w, http.StatusForbidden, errCollabFullAccess)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !byOwnDevice(r.Context()) {
			writeErrCode(w, http.StatusForbidden, codeMessagingWriteNeedsDevice, errCollabNeedsDevice)
			return
		}
		if !h.collabReady(w, r) {
			return
		}
		eng, _, _, err := h.collabEngine(r.Context())
		if err != nil {
			h.logf("collab: starting: %v", err)
			writeErrCode(w, http.StatusServiceUnavailable, "collab_unavailable", errCollabUnavailable)
			return
		}
		fn(w, r, eng)
	}
}

// writeCollabErr maps the engine's errors onto HTTP.
func (h *Manager) writeCollabErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, collab.ErrNotFound), errors.Is(err, collab.ErrNotGroupMember):
		writeErrCode(w, http.StatusNotFound, "not_found", err)
	case errors.Is(err, collab.ErrInvalidInput), errors.Is(err, collab.ErrInvalidPolicy), errors.Is(err, collab.ErrDuplicateEntity):
		writeErrCode(w, http.StatusBadRequest, "invalid", err)
	case errors.Is(err, collab.ErrInvalidTransition), errors.Is(err, collab.ErrStaleTurnPermit):
		writeErrCode(w, http.StatusConflict, "conflict", err)
	case errors.Is(err, collab.ErrUnauthorizedSpeaker):
		writeErrCode(w, http.StatusForbidden, "forbidden", err)
	case errors.Is(err, collab.ErrGuardrailTripped):
		writeErrCode(w, http.StatusConflict, "guardrail", err)
	default:
		h.logf("collab: %v", err)
		writeErrCode(w, http.StatusServiceUnavailable, "collab_unavailable", errCollabUnavailable)
	}
}

// collabMemberIn is a member as the apps send it.
type collabMemberIn struct {
	ParticipantID collabwire.ParticipantID      `json:"participant_id"`
	DisplayName   string                        `json:"display_name"`
	Avatar        string                        `json:"avatar,omitempty"`
	Kind          collabwire.ParticipantKind    `json:"kind"`
	Role          collabwire.GroupMemberRole    `json:"role"`
	Binding       collabwire.ParticipantBinding `json:"binding"`
}

func (in collabMemberIn) request(groupID collabwire.GroupID) collabwire.AddMemberRequest {
	return collabwire.AddMemberRequest{GroupID: groupID, ParticipantID: in.ParticipantID, DisplayName: in.DisplayName,
		Avatar: in.Avatar, Kind: in.Kind, Role: in.Role, Binding: in.Binding}
}

func (in collabMemberIn) check() error {
	if strings.TrimSpace(string(in.ParticipantID)) == "" || strings.TrimSpace(in.DisplayName) == "" {
		return errCollabValue
	}
	if collabwire.CheckMemberFields(in.request("")) != nil {
		return errCollabValue
	}
	if in.ParticipantID == collabOwnerID || in.Kind == collabwire.ParticipantKindHuman || in.Role == collabwire.GroupMemberRoleOwner {
		return errCollabValue // the owner is added by the hub, never by a request
	}
	if !in.Kind.Valid() || !in.Role.Valid() || !in.Binding.EndpointKind.Valid() {
		return errCollabValue
	}
	return nil
}

type collabGroupDetail struct {
	Group     collabwire.Group          `json:"group"`
	Members   []collabwire.GroupMember  `json:"members"`
	ActiveRun *collabwire.GroupRun      `json:"active_run,omitempty"`
	Runs      []collabwire.GroupRun     `json:"runs"`
	Messages  []collabwire.GroupMessage `json:"messages"`
	Budget    collabwire.BudgetView     `json:"budget"`
}

func decodeCollabBody(w http.ResponseWriter, r *http.Request, out any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		writeBodyErr(w, err, errCollabValue)
		return false
	}
	return true
}

func (h *Manager) listCollabGroups(w http.ResponseWriter, r *http.Request, eng *collab.Engine) {
	groups, err := eng.ListGroups(r.Context())
	if err != nil {
		h.writeCollabErr(w, err)
		return
	}
	if groups == nil {
		groups = []collabwire.Group{}
	}
	writeJSON(w, collabwire.GroupsResult{Groups: groups})
}

func (h *Manager) createCollabGroup(w http.ResponseWriter, r *http.Request, eng *collab.Engine) {
	var in struct {
		Name    string               `json:"name"`
		Topic   string               `json:"topic"`
		Policy  collabwire.RunPolicy `json:"default_policy"`
		Members []collabMemberIn     `json:"members"`
	}
	if !decodeCollabBody(w, r, &in) {
		return
	}
	if collabwire.CheckGroupFields(in.Name, in.Topic) != nil || collabwire.CheckRunPolicy(in.Policy) != nil || len(in.Members) > 32 {
		writeErr(w, http.StatusBadRequest, errCollabValue)
		return
	}
	seen := map[collabwire.ParticipantID]bool{}
	for _, m := range in.Members {
		if m.check() != nil || seen[m.ParticipantID] {
			writeErr(w, http.StatusBadRequest, errCollabValue)
			return
		}
		seen[m.ParticipantID] = true
	}
	ctx := r.Context()
	// The group, its owner and its members are saved as one change: a failed save leaves no half-made group.
	members := make([]collabwire.AddMemberRequest, 0, len(in.Members)+1)
	members = append(members, collabwire.AddMemberRequest{ParticipantID: collabOwnerID, DisplayName: h.collabOwnerName(),
		Kind: collabwire.ParticipantKindHuman, Role: collabwire.GroupMemberRoleOwner,
		Binding: collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindHumanDevice}})
	for _, m := range in.Members {
		members = append(members, m.request(""))
	}
	g, _, err := eng.CreateGroupWithMembers(ctx, collabwire.CreateGroupRequest{Name: in.Name, Topic: in.Topic,
		Visibility: collabwire.GroupVisibilityPrivate, DefaultPolicy: in.Policy}, members)
	if err != nil {
		h.writeCollabErr(w, err)
		return
	}
	detail, err := collabDetail(ctx, eng, g.ID)
	if err != nil {
		h.writeCollabErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(detail)
}

func (h *Manager) getCollabGroup(w http.ResponseWriter, r *http.Request, eng *collab.Engine) {
	detail, err := collabDetail(r.Context(), eng, collabwire.GroupID(r.PathValue("id")))
	if err != nil {
		h.writeCollabErr(w, err)
		return
	}
	writeJSON(w, detail)
}

func (h *Manager) addCollabMember(w http.ResponseWriter, r *http.Request, eng *collab.Engine) {
	var in collabMemberIn
	if !decodeCollabBody(w, r, &in) {
		return
	}
	if in.check() != nil {
		writeErr(w, http.StatusBadRequest, errCollabValue)
		return
	}
	groupID := collabwire.GroupID(r.PathValue("id"))
	if _, err := eng.GetGroup(r.Context(), groupID); err != nil {
		h.writeCollabErr(w, err)
		return
	}
	m, err := eng.AddMember(r.Context(), in.request(groupID))
	if err != nil {
		h.writeCollabErr(w, err)
		return
	}
	writeJSON(w, collabwire.MemberResult{Member: m})
}

// collabDetail is a group with its members, runs and latest messages, for the group's own page.
func collabDetail(ctx context.Context, eng *collab.Engine, id collabwire.GroupID) (collabGroupDetail, error) {
	g, err := eng.GetGroup(ctx, id)
	if err != nil {
		return collabGroupDetail{}, err
	}
	members, err := eng.ListMembers(ctx, id)
	if err != nil {
		return collabGroupDetail{}, err
	}
	runs, err := eng.ListRuns(ctx, id)
	if err != nil {
		return collabGroupDetail{}, err
	}
	msgs, _, _, err := eng.ListGroupMessages(ctx, id, 0, 0, collabDetailMessages)
	if err != nil {
		return collabGroupDetail{}, err
	}
	budget, err := eng.Budget(ctx, id)
	if err != nil {
		return collabGroupDetail{}, err
	}
	out := collabGroupDetail{Group: g, Members: members, Runs: runs, Messages: msgs, Budget: budget}
	if out.Members == nil {
		out.Members = []collabwire.GroupMember{}
	}
	if out.Runs == nil {
		out.Runs = []collabwire.GroupRun{}
	}
	if out.Messages == nil {
		out.Messages = []collabwire.GroupMessage{}
	}
	if g.ActiveRunID != "" {
		for i := range runs {
			if runs[i].ID == g.ActiveRunID {
				r := runs[i]
				out.ActiveRun = &r
			}
		}
	}
	return out, nil
}

// collabRunControl is the owner's pause, takeover and end: each bumps the group's epoch, revokes the turn in flight
// (its member is told to stop) and files any answer that still arrives as a late reply that wakes nobody.
func (h *Manager) collabRunControl(action string) func(http.ResponseWriter, *http.Request, *collab.Engine) {
	return func(w http.ResponseWriter, r *http.Request, eng *collab.Engine) {
		var in struct {
			Reason string `json:"reason"`
		}
		if r.ContentLength != 0 && !decodeCollabBody(w, r, &in) {
			return
		}
		groupID, runID := collabwire.GroupID(r.PathValue("id")), collabwire.GroupRunID(r.PathValue("run"))
		var (
			g   collabwire.Group
			run *collabwire.GroupRun
			err error
		)
		switch action {
		case "takeover":
			g, run, err = eng.Takeover(r.Context(), groupID, collabOwnerID, in.Reason)
		case "pause":
			g, run, err = eng.PauseRun(r.Context(), groupID, runID, collabOwnerID, in.Reason)
		default:
			g, run, err = eng.EndRun(r.Context(), groupID, runID, collabOwnerID, in.Reason)
		}
		if err != nil {
			h.writeCollabErr(w, err)
			return
		}
		writeJSON(w, collabwire.RunResult{Group: g, Run: run})
	}
}

// postCollabRelay forwards a relay draft to the personal Agent it is for, by the owner's own hand: a member that has not
// negotiated safe sends never gets group context any other way (#18605 section 1).
func (h *Manager) postCollabRelay(w http.ResponseWriter, r *http.Request, eng *collab.Engine) {
	var in struct {
		Text string `json:"text"`
	}
	if !decodeCollabBody(w, r, &in) {
		return
	}
	text := strings.TrimSpace(in.Text)
	groupID, msgID := collabwire.GroupID(r.PathValue("id")), collabwire.GroupMessageID(r.PathValue("msg"))
	ctx := r.Context()
	draft, err := eng.Message(ctx, groupID, msgID)
	if err != nil {
		h.writeCollabErr(w, err)
		return
	}
	if draft.Kind != collabwire.GroupMessageKindRelayDraft || text == "" {
		writeErr(w, http.StatusBadRequest, errCollabValue)
		return
	}
	members, err := eng.ListMembers(ctx, groupID)
	if err != nil {
		h.writeCollabErr(w, err)
		return
	}
	var conv string
	for _, m := range members {
		if m.ParticipantID == draft.SenderID {
			conv = strings.TrimSpace(string(m.Binding.ConversationID))
		}
	}
	if conv == "" || h.agents == nil {
		writeErrCode(w, http.StatusConflict, "unreachable", errCollabUnavailable)
		return
	}
	res, err := h.agents.Send(ctx, conv, agents.NewClientID(), text, "collab")
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, collabwire.RelayResult{Sent: true, Duplicate: res != nil && res.Duplicate})
}
