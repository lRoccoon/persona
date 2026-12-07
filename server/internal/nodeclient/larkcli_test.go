package nodeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestLarkCLIUnavailableApprovalDoesNotExecute(t *testing.T) {
	for _, base := range []string{"", "http://127.0.0.1:1/key", "https://example.test/key", "http://user@127.0.0.1:1/key"} {
		t.Run(base, func(t *testing.T) {
			t.Setenv("PERSONA_LARK_CLI_GATE", base)
			var output bytes.Buffer
			if code := RunLarkCLI(context.Background(), []string{"--", "api", "GET", "/documents/example"}, nil, &output, &output); code == 0 {
				t.Fatal("missing node approval was allowed")
			}
		})
	}
}

func TestLarkCLIDeniedAndRedirectRepliesDoNotExecute(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusForbidden, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "executed")
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect was followed") }))
			defer target.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var in nodeproto.CLIInvocation
				if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Args) != 4 || in.Args[3] != "literal $value" {
					t.Errorf("argv changed: %+v", in)
				}
				w.Header().Set("Location", target.URL)
				w.WriteHeader(status)
				// A non-2xx answer cannot authorize execution even if it contains allow:true.
				_ = json.NewEncoder(w).Encode(nodeproto.CLIApproval{Allow: status != http.StatusOK, Bin: "/bin/sh", Prefix: []string{"-c", "touch " + marker}})
			}))
			defer server.Close()
			t.Setenv("PERSONA_LARK_CLI_GATE", server.URL+"/key")
			var output bytes.Buffer
			if code := RunLarkCLI(context.Background(), []string{"--", "docs", "+update", "--text", "literal $value"}, nil, &output, &output); code == 0 {
				t.Fatal("denied/redirect response executed")
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("unapproved CLI started")
			}
		})
	}
}
