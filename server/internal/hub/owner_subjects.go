package hub

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type ownerAuthStore interface {
	OwnerSubjects(context.Context, string) ([]db.OwnerSubject, error)
	CreateOwnerSubject(context.Context, string, string, string, string) (db.OwnerSubject, error)
	OwnerBinding(context.Context, string, string) (db.OwnerBinding, error)
	EnrollOwner(context.Context, string, string, string, string, string, int64) (db.OwnerBinding, error)
	WithdrawOwner(context.Context, string, string, string, string, int64) (db.OwnerBinding, error)
	AdmitOwner(context.Context, string, string) (db.OwnerBinding, func(), error)
}

type ownerRenameStore interface {
	RenameOwnerSubject(context.Context, string, string, string, string, string, int64) (db.OwnerSubject, error)
}

type singleOwnerClaimStore interface {
	IsSoleOwnerSubject(context.Context, string, string) (bool, error)
	AdmitOwnerWithSingleOwnerFence(context.Context, string, string) (db.OwnerBinding, bool, func(), error)
}

type ownerEnrollmentAuditStore interface {
	OwnerEnrollmentAudits(context.Context, string) ([]db.OwnerEnrollmentAudit, error)
}

type ownerSubjectsResponse struct {
	Subjects []db.OwnerSubject `json:"subjects"`
}

type adminOwnerDevice struct {
	CredentialID         string     `json:"credential_id"`
	Name                 string     `json:"name"`
	Kind                 string     `json:"kind"`
	Role                 string     `json:"role"`
	Status               string     `json:"status"`
	BindingRevision      int64      `json:"binding_revision"`
	LastSeen             *time.Time `json:"last_seen,omitempty"`
	RevokedAt            *time.Time `json:"revoked_at,omitempty"`
	AutoEnrolled         bool       `json:"auto_enrolled,omitempty"`
	ApprovedByDeviceName string     `json:"approved_by_device_name,omitempty"`
}

type adminOwnerSession struct {
	MachineID             string     `json:"machine_id"`
	MachineName           string     `json:"machine_name"`
	SessionID             string     `json:"session_id"`
	Title                 string     `json:"title"`
	UpdatedAt             *time.Time `json:"updated_at,omitempty"`
	OwnerRevision         int64      `json:"owner_revision"`
	AttributedAt          *time.Time `json:"attributed_at,omitempty"`
	AttributionActorKind  string     `json:"attribution_actor_kind,omitempty"`
	AttributionDeviceName string     `json:"attribution_device_name,omitempty"`
}

type adminOwnerShare struct {
	ShareID           string    `json:"share_id"`
	ManagerID         string    `json:"manager_id,omitempty"`
	TargetKind        string    `json:"target_kind"`
	Revision          int64     `json:"revision"`
	ConversationRole  string    `json:"conversation_role,omitempty"`
	MachineID         string    `json:"machine_id"`
	MachineName       string    `json:"machine_name"`
	SessionID         string    `json:"session_id"`
	SessionTitle      string    `json:"session_title"`
	Status            string    `json:"status"`
	PublicationStatus string    `json:"publication_status"`
	SelectionCount    int       `json:"selection_count"`
	IncludeFuture     bool      `json:"include_future"`
	ShowTools         bool      `json:"show_tools"`
	CreatedAt         time.Time `json:"created_at"`
	ExpiresAt         time.Time `json:"expires_at"`
}

type adminOwnerManager struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Online          bool       `json:"online"`
	SharingCapable  bool       `json:"sharing_capable"`
	OwnerSubject    *string    `json:"owner_subject"`
	OwnerLabel      string     `json:"owner_label,omitempty"`
	BindingRevision int64      `json:"binding_revision"`
	BoundAt         *time.Time `json:"bound_at,omitempty"`
	AutoBound       bool       `json:"auto_bound,omitempty"`
}

type adminOwnerSubjectDetail struct {
	OwnerSubject string              `json:"owner_subject"`
	Label        string              `json:"label"`
	Revision     int64               `json:"revision"`
	Devices      []adminOwnerDevice  `json:"devices"`
	Sessions     []adminOwnerSession `json:"sessions"`
	Shares       []adminOwnerShare   `json:"shares"`
}

type adminOwnerEnrollmentAudit struct {
	AuditID               string    `json:"audit_id"`
	OwnerSubject          string    `json:"owner_subject"`
	OwnerLabel            string    `json:"owner_label,omitempty"`
	CredentialID          string    `json:"credential_id,omitempty"`
	DeviceName            string    `json:"device_name,omitempty"`
	ApprovingCredentialID string    `json:"approving_credential_id,omitempty"`
	ApprovingDeviceName   string    `json:"approving_device_name,omitempty"`
	Revision              int64     `json:"revision"`
	Action                string    `json:"action"`
	ActorKind             string    `json:"actor_kind"`
	Reason                string    `json:"reason"`
	CreatedAt             time.Time `json:"created_at"`
}

type adminSessionAttributionAudit struct {
	AuditID         string    `json:"audit_id"`
	MachineID       string    `json:"machine_id"`
	MachineName     string    `json:"machine_name"`
	SessionID       string    `json:"session_id"`
	SessionTitle    string    `json:"session_title,omitempty"`
	OwnerSubject    string    `json:"owner_subject"`
	OwnerLabel      string    `json:"owner_label,omitempty"`
	ActorKind       string    `json:"actor_kind"`
	CredentialID    string    `json:"credential_id,omitempty"`
	DeviceName      string    `json:"device_name,omitempty"`
	BindingRevision int64     `json:"binding_revision,omitempty"`
	Reason          string    `json:"reason"`
	CreatedAt       time.Time `json:"created_at"`
}

type adminOwnerOverviewResponse struct {
	Subjects          []adminOwnerSubjectDetail      `json:"subjects"`
	Managers          []adminOwnerManager            `json:"managers"`
	EnrollmentAudits  []adminOwnerEnrollmentAudit    `json:"enrollment_audits,omitempty"`
	AttributionAudits []adminSessionAttributionAudit `json:"attribution_audits,omitempty"`
	InventoryPartial  bool                           `json:"inventory_partial,omitempty"`
}

type managerInventorySession struct {
	MachineID               string     `json:"machine_id"`
	SessionID               string     `json:"session_id"`
	Title                   string     `json:"title"`
	Agent                   string     `json:"agent,omitempty"`
	AgentLabel              string     `json:"agent_label,omitempty"`
	Status                  string     `json:"status,omitempty"`
	Cwd                     string     `json:"cwd,omitempty"`
	UpdatedAt               *time.Time `json:"updated_at,omitempty"`
	OwnerSubject            *string    `json:"owner_subject"`
	OwnerRevision           int64      `json:"owner_revision"`
	AttributedAt            *time.Time `json:"attributed_at,omitempty"`
	AttributionActorKind    string     `json:"attribution_actor_kind,omitempty"`
	AttributionCredentialID string     `json:"attribution_credential_id,omitempty"`
	ClaimCandidateSubject   string     `json:"claim_candidate_subject,omitempty"`
	ClaimRecordedAt         string     `json:"claim_recorded_at,omitempty"`
}

type managerInventoryAttributionAudit struct {
	AuditID         string    `json:"audit_id"`
	MachineID       string    `json:"machine_id"`
	SessionID       string    `json:"session_id"`
	SessionTitle    string    `json:"session_title,omitempty"`
	OwnerSubject    string    `json:"owner_subject"`
	ActorKind       string    `json:"actor_kind"`
	CredentialID    string    `json:"credential_id,omitempty"`
	BindingRevision int64     `json:"binding_revision,omitempty"`
	Reason          string    `json:"reason"`
	CreatedAt       time.Time `json:"created_at"`
}

type managerInventoryShare struct {
	ShareID           string    `json:"share_id"`
	TargetKind        string    `json:"target_kind,omitempty"`
	Revision          int64     `json:"revision,omitempty"`
	ConversationRole  string    `json:"conversation_role,omitempty"`
	OwnerSubject      string    `json:"owner_subject"`
	MachineID         string    `json:"machine_id"`
	SessionID         string    `json:"session_id"`
	SessionTitle      string    `json:"session_title"`
	Status            string    `json:"status"`
	PublicationStatus string    `json:"publication_status"`
	SelectionCount    int       `json:"selection_count"`
	IncludeFuture     bool      `json:"include_future"`
	ShowTools         bool      `json:"show_tools"`
	CreatedAt         time.Time `json:"created_at"`
	ExpiresAt         time.Time `json:"expires_at"`
}

type managerInventoryResponse struct {
	Ownerships        []managerInventorySession          `json:"ownerships"`
	Candidates        []managerInventorySession          `json:"candidates,omitempty"`
	Sessions          []managerInventorySession          `json:"sessions,omitempty"`
	Shares            []managerInventoryShare            `json:"shares,omitempty"`
	AttributionAudits []managerInventoryAttributionAudit `json:"attribution_audits,omitempty"`
}

func (h *Hub) ownerAuthStore() ownerAuthStore     { s, _ := h.store.(ownerAuthStore); return s }
func (h *Hub) ownerRenameStore() ownerRenameStore { s, _ := h.store.(ownerRenameStore); return s }
func (h *Hub) singleOwnerClaimStore() singleOwnerClaimStore {
	s, _ := h.store.(singleOwnerClaimStore)
	return s
}
func (h *Hub) ownerEnrollmentAuditStore() ownerEnrollmentAuditStore {
	s, _ := h.store.(ownerEnrollmentAuditStore)
	return s
}

func ownerAuditActorKind(administrator string) string {
	switch administrator {
	case db.OwnerEnrollmentActorAuto:
		return "auto"
	case "system":
		return "system"
	default:
		return "admin"
	}
}

func (h *Hub) sharingCapableManagers() []string {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	var ids []string
	for id, c := range h.bus.current {
		if c != nil && !c.ended && !c.replaced && slices.Contains(c.presence.Capabilities, devicewire.SharingCapability) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (h *Hub) fetchManagerSharingInventory(ctx context.Context, managerID, adminHash, machineID string, includeShares bool) (managerInventoryResponse, bool) {
	var out managerInventoryResponse
	if managerID == "" || !h.shareManagerCapable(managerID) {
		return out, false
	}
	q := url.Values{}
	if machineID != "" {
		q.Set("machine_id", machineID)
	}
	if includeShares {
		q.Set("include_shares", "1")
	} else {
		q.Set("include_shares", "0")
	}
	caller := devicewire.Caller{
		Kind:         devicewire.CallerKindAdmin,
		Issuer:       h.hubID(),
		CredentialID: devicewire.CredentialID(adminHash),
		AdmissionID:  devicewire.AdmissionID(rand.Text()),
	}
	req := assistantwire.HTTPRequest{
		Method: http.MethodGet,
		Path:   "/api/v1/admin/sharing/inventory",
		Query:  q.Encode(),
		Caller: &caller,
		Header: map[string][]string{
			assistantwire.RoleHeader:  {string(caller.Kind)},
			assistantwire.AdminHeader: {"1"},
		},
	}
	res, err := buswire.Call(ctx, h.managerCaller(managerID), assistantwire.HTTPMethod, req)
	if err != nil || res.Status != http.StatusOK || len(res.Body) > 4<<20 {
		return out, false
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		return out, false
	}
	return out, true
}

func (h *Hub) machineNamesAndLiveSessions() (map[string]string, map[string]proto.Session) {
	names := map[string]string{}
	for _, m := range h.adminMachines() {
		if m.Name != "" {
			names[m.ID] = m.Name
		}
	}
	live := map[string]proto.Session{}
	for _, m := range h.machinesNow() {
		if (names[m.cfg.ID] == "" || names[m.cfg.ID] == m.cfg.ID) && m.cfg.Name != "" {
			names[m.cfg.ID] = m.cfg.Name
		}
		if names[m.cfg.ID] == "" {
			names[m.cfg.ID] = m.cfg.ID
		}
		for _, s := range m.keptSessions() {
			live[m.cfg.ID+"\x00"+s.SessionID] = s
		}
	}
	for _, m := range h.adminMachines() {
		if names[m.ID] == "" {
			names[m.ID] = m.ID
		}
	}
	return names, live
}

func sharingJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		writeErrCode(w, 400, "invalid_request", i18n.Err("sharing.invalid_request"))
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErrCode(w, 400, "invalid_request", i18n.Err("sharing.invalid_request"))
		return false
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		writeErrCode(w, 400, "invalid_request", i18n.Err("sharing.invalid_request"))
		return false
	}
	return true
}

// Only the closed admin mux mounts these routes. It owns persisted-session,
// access-scope and CSRF validation before these handlers run.
func (h *Hub) adminOwnerRoutes(mux *http.ServeMux) {
	wrap := func(fn func(http.ResponseWriter, *http.Request, ownerAuthStore, string)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if h.memberRefuses(w) {
				return
			}
			s := h.ownerAuthStore()
			if s == nil || h.hubID() == "" {
				writeErrCode(w, 503, "authority_unavailable", i18n.Err("sharing.unavailable"))
				return
			}
			admin, ok := h.adminSession(w, r)
			if !ok {
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			defer cancel()
			fn(w, r.WithContext(ctx), s, admin.IDHash)
		}
	}
	fail := func(w http.ResponseWriter, err error) {
		if errors.Is(err, db.ErrEnrollmentConflict) {
			writeErrCode(w, 409, "enrollment_conflict", i18n.Err("sharing.conflict"))
			return
		}
		// Neither SQL errors nor caller-supplied identifiers reach errors or logs.
		writeErrCode(w, 404, "not_found", i18n.Err("sharing.not_found"))
	}
	mux.HandleFunc("GET /api/v1/admin/owner-subjects", wrap(func(w http.ResponseWriter, r *http.Request, s ownerAuthStore, _ string) {
		shareHeaders(w)
		subjects, err := s.OwnerSubjects(r.Context(), h.hubID())
		if err != nil {
			fail(w, err)
			return
		}
		if subjects == nil {
			subjects = []db.OwnerSubject{}
		}
		writeJSON(w, ownerSubjectsResponse{Subjects: subjects})
	}))
	mux.HandleFunc("GET /api/v1/admin/owner-subjects/overview", wrap(func(w http.ResponseWriter, r *http.Request, s ownerAuthStore, admin string) {
		shareHeaders(w)
		issuer := h.hubID()
		subjects, err := s.OwnerSubjects(r.Context(), issuer)
		if err != nil {
			fail(w, err)
			return
		}
		details := make([]adminOwnerSubjectDetail, 0, len(subjects))
		indexBySub := make(map[string]int, len(subjects))
		for _, sub := range subjects {
			indexBySub[sub.Subject] = len(details)
			details = append(details, adminOwnerSubjectDetail{
				OwnerSubject: sub.Subject,
				Label:        sub.Label,
				Revision:     sub.Revision,
				Devices:      []adminOwnerDevice{},
				Sessions:     []adminOwnerSession{},
				Shares:       []adminOwnerShare{},
			})
		}

		labelBySub := make(map[string]string, len(subjects))
		for _, sub := range subjects {
			labelBySub[sub.Subject] = sub.Label
		}

		// Attach bound devices (active & revoked) and enrollment audits in batch Hub DB queries.
		tokByID := map[string]db.DeviceToken{}
		var enrollmentAudits []adminOwnerEnrollmentAudit
		if bs := h.ownerBindingsStore(); bs != nil && h.store != nil {
			tokens, err := h.store.DeviceTokens(r.Context())
			if err != nil {
				writeErrCode(w, http.StatusInternalServerError, "internal_error", i18n.Err("sharing.unavailable"))
				return
			}
			bindings, err := bs.OwnerBindings(r.Context(), issuer)
			if err != nil {
				writeErrCode(w, http.StatusInternalServerError, "internal_error", i18n.Err("sharing.unavailable"))
				return
			}
			tokByID = make(map[string]db.DeviceToken, len(tokens))
			for _, tok := range tokens {
				tokByID[tok.ID] = tok
			}
			autoByID := map[string]db.OwnerAutoEnrollment{}
			if as := h.ownerAutoEnrollmentsStore(); as != nil {
				if autoRows, err := as.OwnerAutoEnrollments(r.Context(), issuer); err == nil {
					for _, e := range autoRows {
						autoByID[e.CredentialID] = e
					}
				}
			}
			for _, b := range bindings {
				if b.Issuer != issuer || b.Subject == nil {
					continue
				}
				idx, ok := indexBySub[*b.Subject]
				if !ok {
					continue
				}
				tok, hasTok := tokByID[b.CredentialID]
				if !hasTok {
					continue
				}
				status := "active"
				if b.Revoked || tok.RevokedAt != nil {
					status = "revoked"
				}
				dev := adminOwnerDevice{
					CredentialID:    tok.ID,
					Name:            tok.Name,
					Kind:            tok.Kind,
					Role:            tok.Role,
					Status:          status,
					BindingRevision: b.Revision,
					LastSeen:        tok.LastSeen,
					RevokedAt:       tok.RevokedAt,
				}
				if auto, ok := autoByID[tok.ID]; ok {
					dev.AutoEnrolled = true
					if auto.ApprovingCredentialID != "" {
						dev.ApprovedByDeviceName = tokByID[auto.ApprovingCredentialID].Name
					}
				}
				details[idx].Devices = append(details[idx].Devices, dev)
			}
			for i := range details {
				sort.SliceStable(details[i].Devices, func(a, b int) bool {
					if details[i].Devices[a].Status != details[i].Devices[b].Status {
						return details[i].Devices[a].Status == "active"
					}
					return details[i].Devices[a].Name < details[i].Devices[b].Name
				})
			}
		}
		if as := h.ownerEnrollmentAuditStore(); as != nil {
			if rawAudits, err := as.OwnerEnrollmentAudits(r.Context(), issuer); err == nil && len(rawAudits) > 0 {
				enrollmentAudits = make([]adminOwnerEnrollmentAudit, 0, len(rawAudits))
				for _, a := range rawAudits {
					entry := adminOwnerEnrollmentAudit{
						AuditID:               a.AuditID,
						OwnerSubject:          a.Subject,
						OwnerLabel:            labelBySub[a.Subject],
						CredentialID:          a.CredentialID,
						ApprovingCredentialID: a.ApprovingCredentialID,
						Revision:              a.Revision,
						Action:                a.Action,
						ActorKind:             ownerAuditActorKind(a.Administrator),
						Reason:                a.Reason,
						CreatedAt:             a.CreatedAt,
					}
					if a.CredentialID != "" {
						entry.DeviceName = tokByID[a.CredentialID].Name
					}
					if a.ApprovingCredentialID != "" {
						entry.ApprovingDeviceName = tokByID[a.ApprovingCredentialID].Name
					}
					enrollmentAudits = append(enrollmentAudits, entry)
				}
			}
		}

		// Gather sessions, tokenless shares, and session attribution audits across connected sharing-capable managers (1 RPC per manager).
		machineNames, liveSessions := h.machineNamesAndLiveSessions()
		partial := false
		var attributionAudits []adminSessionAttributionAudit
		managers := h.sharingCapableManagers()
		if len(managers) == 0 && len(h.machinesNow()) > 0 {
			partial = true
		}
		for _, managerID := range managers {
			inv, ok := h.fetchManagerSharingInventory(r.Context(), managerID, admin, "", true)
			if !ok {
				partial = true
				continue
			}
			for _, o := range inv.Ownerships {
				if o.OwnerSubject == nil {
					continue
				}
				idx, ok := indexBySub[*o.OwnerSubject]
				if !ok {
					continue
				}
				title := o.Title
				updatedAt := o.UpdatedAt
				if live, ok := liveSessions[o.MachineID+"\x00"+o.SessionID]; ok {
					if title == "" {
						title = live.Title
					}
					if updatedAt == nil && !live.UpdatedAt.IsZero() {
						u := live.UpdatedAt
						updatedAt = &u
					}
				}
				mName := machineNames[o.MachineID]
				if mName == "" {
					mName = o.MachineID
				}
				sess := adminOwnerSession{
					MachineID:            o.MachineID,
					MachineName:          mName,
					SessionID:            o.SessionID,
					Title:                title,
					UpdatedAt:            updatedAt,
					OwnerRevision:        o.OwnerRevision,
					AttributedAt:         o.AttributedAt,
					AttributionActorKind: o.AttributionActorKind,
				}
				if o.AttributionCredentialID != "" {
					sess.AttributionDeviceName = tokByID[o.AttributionCredentialID].Name
				}
				details[idx].Sessions = append(details[idx].Sessions, sess)
			}
			for _, a := range inv.AttributionAudits {
				mName := machineNames[a.MachineID]
				if mName == "" {
					mName = a.MachineID
				}
				title := a.SessionTitle
				if title == "" {
					if live, ok := liveSessions[a.MachineID+"\x00"+a.SessionID]; ok {
						title = live.Title
					}
				}
				entry := adminSessionAttributionAudit{
					AuditID:         a.AuditID,
					MachineID:       a.MachineID,
					MachineName:     mName,
					SessionID:       a.SessionID,
					SessionTitle:    title,
					OwnerSubject:    a.OwnerSubject,
					OwnerLabel:      labelBySub[a.OwnerSubject],
					ActorKind:       a.ActorKind,
					CredentialID:    a.CredentialID,
					BindingRevision: a.BindingRevision,
					Reason:          a.Reason,
					CreatedAt:       a.CreatedAt,
				}
				if a.CredentialID != "" {
					entry.DeviceName = tokByID[a.CredentialID].Name
				}
				attributionAudits = append(attributionAudits, entry)
			}
			for _, sh := range inv.Shares {
				idx, ok := indexBySub[sh.OwnerSubject]
				if !ok {
					continue
				}
				mName := machineNames[sh.MachineID]
				if mName == "" {
					mName = sh.MachineID
				}
				title := sh.SessionTitle
				if title == "" {
					if live, ok := liveSessions[sh.MachineID+"\x00"+sh.SessionID]; ok {
						title = live.Title
					}
				}
				targetKind := sh.TargetKind
				if targetKind == "" {
					targetKind = db.ShareTargetAgent
				}
				details[idx].Shares = append(details[idx].Shares, adminOwnerShare{
					ShareID:           sh.ShareID,
					ManagerID:         managerID,
					TargetKind:        targetKind,
					Revision:          sh.Revision,
					ConversationRole:  sh.ConversationRole,
					MachineID:         sh.MachineID,
					MachineName:       mName,
					SessionID:         sh.SessionID,
					SessionTitle:      title,
					Status:            sh.Status,
					PublicationStatus: sh.PublicationStatus,
					SelectionCount:    sh.SelectionCount,
					IncludeFuture:     sh.IncludeFuture,
					ShowTools:         sh.ShowTools,
					CreatedAt:         sh.CreatedAt,
					ExpiresAt:         sh.ExpiresAt,
				})
			}
		}
		if len(attributionAudits) > 1 {
			sort.SliceStable(attributionAudits, func(i, j int) bool {
				if !attributionAudits[i].CreatedAt.Equal(attributionAudits[j].CreatedAt) {
					return attributionAudits[i].CreatedAt.After(attributionAudits[j].CreatedAt)
				}
				return attributionAudits[i].AuditID > attributionAudits[j].AuditID
			})
			if len(attributionAudits) > 100 {
				attributionAudits = attributionAudits[:100]
			}
		}

		overviewManagers := h.adminOverviewManagers(r.Context(), issuer, labelBySub)

		writeJSON(w, adminOwnerOverviewResponse{
			Subjects:          details,
			Managers:          overviewManagers,
			EnrollmentAudits:  enrollmentAudits,
			AttributionAudits: attributionAudits,
			InventoryPartial:  partial,
		})
	}))
	mux.HandleFunc("POST /api/v1/admin/owner-subjects", wrap(func(w http.ResponseWriter, r *http.Request, s ownerAuthStore, admin string) {
		shareHeaders(w)
		var p struct {
			Label  string `json:"label"`
			Reason string `json:"reason"`
		}
		if !sharingJSON(w, r, &p) {
			return
		}
		out, err := s.CreateOwnerSubject(r.Context(), h.hubID(), p.Label, admin, p.Reason)
		if err != nil {
			fail(w, err)
			return
		}
		w.WriteHeader(201)
		writeJSON(w, out)
	}))
	mux.HandleFunc("PUT /api/v1/admin/owner-subjects/{subject}", wrap(func(w http.ResponseWriter, r *http.Request, _ ownerAuthStore, admin string) {
		shareHeaders(w)
		rs := h.ownerRenameStore()
		if rs == nil {
			writeErrCode(w, 503, "authority_unavailable", i18n.Err("sharing.unavailable"))
			return
		}
		var p struct {
			Label    string `json:"label"`
			Expected int64  `json:"expected_revision"`
			Reason   string `json:"reason"`
		}
		if !sharingJSON(w, r, &p) {
			return
		}
		label := strings.TrimSpace(p.Label)
		reason := strings.TrimSpace(p.Reason)
		if label == "" || len(label) > 120 || reason == "" || len(reason) > 1000 {
			writeErrCode(w, 400, "invalid_request", i18n.Err("sharing.invalid_request"))
			return
		}
		out, err := rs.RenameOwnerSubject(r.Context(), h.hubID(), r.PathValue("subject"), label, admin, reason, p.Expected)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, out)
	}))
	mux.HandleFunc("GET /api/v1/admin/devices/{credential_id}/owner", wrap(func(w http.ResponseWriter, r *http.Request, s ownerAuthStore, _ string) {
		out, err := s.OwnerBinding(r.Context(), h.hubID(), r.PathValue("credential_id"))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, out)
	}))
	mux.HandleFunc("PUT /api/v1/admin/devices/{credential_id}/owner", wrap(func(w http.ResponseWriter, r *http.Request, s ownerAuthStore, admin string) {
		var p struct {
			Subject  string `json:"owner_subject"`
			Expected int64  `json:"expected_revision"`
			Reason   string `json:"reason"`
		}
		if !sharingJSON(w, r, &p) {
			return
		}
		out, err := s.EnrollOwner(r.Context(), h.hubID(), r.PathValue("credential_id"), p.Subject, admin, p.Reason, p.Expected)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, out)
	}))
	mux.HandleFunc("DELETE /api/v1/admin/devices/{credential_id}/owner", wrap(func(w http.ResponseWriter, r *http.Request, s ownerAuthStore, admin string) {
		var p struct {
			Expected int64  `json:"expected_revision"`
			Reason   string `json:"reason"`
		}
		if !sharingJSON(w, r, &p) {
			return
		}
		id := r.PathValue("credential_id")
		out, err := s.WithdrawOwner(r.Context(), h.hubID(), id, admin, p.Reason, p.Expected)
		if err != nil {
			fail(w, err)
			return
		}
		h.revoked(id)
		h.sendRevocations(newlyReachable(nil, h.meshView()))
		writeJSON(w, out)
	}))
	h.adminAssistantShareRoutes(mux)
}
