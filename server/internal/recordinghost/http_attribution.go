package recordinghost

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/kb"
)

// Recording owner-selected Agent handoffs (Wave C5c2). The owner's app calls the
// public handoff route; the host authenticates that principal and mints a
// one-time opaque ref bound to this recording, the selected Agent, the
// installed recording package and its current UDS grant generation. The
// extension presents the ref on the private session port, where the Assistant
// consumes it atomically. The raw ref is shown only in a trusted forwarding
// header and its SHA-256 hash is stored.

const (
	ownerActionTTL       = 5 * time.Minute
	handoffPathSuffix    = "/handoff"
	handoffBodyMost      = 64 << 10
	uploadBodyMost       = 16 << 20
	ownerActionHeader    = "X-Persona-Recording-Owner-Action"
	uploadRoutePrefix    = "/api/v1/recordings/"
	recordingOwnerAction = db.RecordingOwnerActionPurposeHandoff
)

type handoffBody struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
}

// UploadClassifier is the Assistant-owned upload ownership authority
// (meetingbook.Ports satisfies it). The module only classifies; it never parses
// or stores recording business data.
type UploadClassifier interface {
	ClassifyUpload(ctx context.Context, id string, body []byte) (int, error)
}

// uploadItemID is the recording r uploads, "" for any other request. Only
// PUT /{id} is an upload: the writes below an item (its title, its audio) are
// the extension's alone.
func uploadItemID(r *http.Request) string {
	if r.Method != http.MethodPut {
		return ""
	}
	id := PackageContract("").ItemID(r.URL.EscapedPath())
	if decoded, err := url.PathUnescape(id); err == nil {
		return decoded
	}
	return id
}

// classifyUpload reads an upload's bounded body, asks the Assistant which
// writer owns it, and restores the body for that writer. Other requests are
// left alone (owner 0).
func (s *Service) classifyUpload(r *http.Request) (owner int, body []byte, err error) {
	id := uploadItemID(r)
	if id == "" || r.Body == nil {
		return 0, nil, nil
	}
	classifier := s.uploadClassifier()
	if classifier == nil {
		return 0, nil, meetingbook.ErrRecordingOwnershipUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, uploadBodyMost+1))
	if err != nil {
		return 0, nil, meetingbook.NewUploadClassificationError(http.StatusBadRequest, "bad_recording_upload")
	}
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), r.Body))
	owner, err = classifier.ClassifyUpload(r.Context(), id, raw)
	return owner, raw, err
}

// writeClassificationError emits the stable upload ownership status/code.
func writeClassificationError(w http.ResponseWriter, err error) {
	status, code := http.StatusServiceUnavailable, "recording_ownership_unavailable"
	if typedStatus, typedCode, ok := meetingbook.UploadClassificationStatus(err); ok {
		status, code = typedStatus, typedCode
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"code":"` + code + `","error":"` + code + `"}`))
}

func (s *Service) uploadClassifier() UploadClassifier {
	if s.deps.Provider == nil {
		return nil
	}
	raw := s.deps.Provider()
	if classifier, ok := raw.(UploadClassifier); ok {
		return classifier
	}
	if dedicated, ok := raw.(interface{ HostC5c2Port() any }); ok {
		if classifier, ok := dedicated.HostC5c2Port().(UploadClassifier); ok {
			return classifier
		}
	}
	return nil
}

// lockUpload acquires the process-wide first-upload gate for an upload. The
// bool is false for any other request, which needs no ownership serialization.
func lockUpload(r *http.Request) (unlock func(), locked bool) {
	id := uploadItemID(r)
	if id == "" {
		return func() {}, false
	}
	if canonical, ok := kb.RecordingID(id); ok {
		id = canonical
	}
	return kb.LockRecordingUpload(id), true
}

// issueHandoff runs only for an owner-authenticated POST
// /recordings/{id}/handoff proxied to the served extension. It never rejects the
// legacy path: without a durable store or run binding the request continues
// without a ref and Agent-mode private sends stay fail-closed.
func (s *Service) issueHandoff(r *http.Request, id string, caller host.Caller) *http.Request {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, handoffPathSuffix) {
		return r
	}
	device, ok := caller.OwnerDevice()
	if !ok {
		return r
	}
	store := s.ownerActions()
	if store == nil {
		return r
	}
	extKey, generation := s.runBinding(id)
	if generation == "" {
		return r
	}
	if r.Body == nil {
		return r
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, handoffBodyMost+1))
	// Restore the unread remainder too: this inspection must not truncate an
	// oversized body before the writer's own validation reports it.
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), r.Body))
	if err != nil || len(raw) > handoffBodyMost {
		return r
	}
	var in handoffBody
	if json.Unmarshal(raw, &in) != nil {
		return r // the extension/legacy handler reports its normal 400
	}
	in.MachineID, in.SessionID = strings.TrimSpace(in.MachineID), strings.TrimSpace(in.SessionID)
	recordingID := recordingIDFromHandoffPath(r.URL.Path)
	if recordingID == "" || in.MachineID == "" || in.SessionID == "" {
		return r
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return r
	}
	ref := hex.EncodeToString(nonce[:])
	err = store.PutOwnerActionGrant(r.Context(), ref, db.RecordingOwnerAction{
		RecordingID: recordingID, Purpose: recordingOwnerAction,
		MachineID: in.MachineID, SessionID: in.SessionID, ApproverDevice: device,
		ExtensionKey: extKey, Generation: generation, ExpiresAt: time.Now().UTC().Add(ownerActionTTL),
	})
	if err != nil {
		s.Logf("recording owner action: issue: %v", err)
		return r
	}
	r = r.Clone(r.Context())
	r.Header.Set(ownerActionHeader, ref)
	return r
}

// recordingIDFromHandoffPath extracts the single {id} segment from
// /api/v1/recordings/{id}/handoff. Escaped slashes are not accepted: the route
// classifiers keep an encoded slash inside one segment.
func recordingIDFromHandoffPath(path string) string {
	if !strings.HasPrefix(path, uploadRoutePrefix) || !strings.HasSuffix(path, handoffPathSuffix) {
		return ""
	}
	id := strings.TrimSuffix(strings.TrimPrefix(path, uploadRoutePrefix), handoffPathSuffix)
	id = strings.TrimSuffix(id, "/")
	if id == "" || strings.ContainsAny(id, "/") {
		return ""
	}
	return id
}
