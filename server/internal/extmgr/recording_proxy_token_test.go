package extmgr

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension/host"
)

func TestProxySendsOnlyTheRuntimesCredential(t *testing.T) {
	hp := &hubExtension{id: "notes"}
	hp.setProxy("notes")
	var got []string
	hp.proxy.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = append(got, r.Header.Get("Authorization"))
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
	})
	serve := func(id string, trusted bool) {
		req := httptest.NewRequest(http.MethodPut, "http://hub/api/v1/extensions/"+id+"/recordings/x", nil)
		req.Header.Set("Authorization", "Bearer caller-secret")
		if trusted {
			req = req.WithContext(host.WithProxyCredential(req.Context(), "run-token"))
		}
		w := httptest.NewRecorder()
		hp.proxy.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
		}
	}
	serve("notes", true)
	serve("notes", false)
	want := []string{"Bearer run-token", ""}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("authorization headers = %q, want %q", got, want)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
