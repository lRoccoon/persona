package recordinghost

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

// AssistantHTTP is the authenticated Assistant bus HTTP call used to replay an
// Assistant-owned upload. The composition root supplies it; the module does not
// hold bus credentials.
type AssistantHTTP interface {
	CallHTTP(ctx context.Context, method, path string, headers http.Header, body []byte) (status int, respHeader http.Header, bodyOut []byte, err error)
}

// ServeExtension is the module's one HTTP entry (extmgr.RuntimeSeams). For an
// extension's request the caller's own X-Persona-* headers are already gone, so
// the ones set here are the host's.
//
// The upload lock comes before admission: an upload waiting for another one
// must not count as running work, or it would hold up a drain or writer switch.
// The lock is per recording, whichever extension serves it, because the
// Assistant's own writer takes the same one; it takes it itself for a request
// no extension serves (id "").
func (s *Service) ServeExtension(w http.ResponseWriter, r *http.Request, id string, caller host.Caller, next func(*http.Request)) {
	if !s.serves(id) {
		// Only the selected writer may answer recording's routes: no other extension, and no fallback without one.
		if s.deps.Writer.RoutesControlled() && assistantwire.MigratableRecordingRoute(r.Method, r.URL.EscapedPath()) {
			writerUnavailable(w)
			return
		}
		if id != "" {
			unlock, _ := lockUpload(r)
			defer unlock()
		}
		next(r)
		return
	}
	unlock, _ := lockUpload(r)
	defer unlock()
	r, release, ok := s.admit(r, id)
	if !ok {
		writerUnavailable(w)
		return
	}
	defer release()
	owner, body, err := s.classifyUpload(r)
	if err != nil {
		writeClassificationError(w, err)
		return
	}
	if owner == meetingbook.UploadSpace {
		s.forwardToAssistant(w, r, caller, body)
		return
	}
	next(s.issueHandoff(r, id, caller))
}

func writerUnavailable(w http.ResponseWriter) {
	apierr.Write(w, http.StatusServiceUnavailable, meetingbook.ErrRecordingWriterUnavailable)
}

// admit counts one request of the recording extension and pins it to the run
// that was open at that moment. Without such a run the request is refused.
func (s *Service) admit(r *http.Request, id string) (*http.Request, func(), bool) {
	runID, generation, release, err := s.deps.Writer.Enter(r.Context())
	if err != nil {
		return r, nil, false
	}
	current, token, ok := s.runCredential(id, generation)
	if !ok || current != runID {
		release()
		return r, nil, false
	}
	return r.WithContext(host.WithProxyCredential(r.Context(), token)), release, true
}

// forwardToAssistant replays an Assistant-owned upload through the injected
// bus and answers verbatim what the Assistant did. The request still holds the
// upload lock; the marker keeps the Assistant from taking it again.
func (s *Service) forwardToAssistant(w http.ResponseWriter, r *http.Request, caller host.Caller, body []byte) {
	role, extension := caller.Identity()
	header := http.Header{}
	for key, value := range map[string]string{
		"Content-Type":                r.Header.Get("Content-Type"),
		assistantwire.RoleHeader:      role,
		assistantwire.ExtensionHeader: extension,
	} {
		if value != "" {
			header.Set(key, value)
		}
	}
	kb.MarkRecordingUploadLockHeld(header)
	path := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	var status int
	var outHeader http.Header
	var outBody []byte
	err := errors.ErrUnsupported // no Assistant configured
	if s.deps.AssistantHTTP != nil {
		status, outHeader, outBody, err = s.deps.AssistantHTTP.CallHTTP(r.Context(), http.MethodPut, path, header, body)
	}
	if err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, i18n.Err("hub-assistant_link.offline"))
		return
	}
	for k, values := range outHeader {
		for _, v := range values {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(outBody)
}
