package nodeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
)

// RunLarkCLI asks the node before executing. Missing/denied approvals execute nothing.
// This PATH shim does not isolate CLI credentials or prevent direct binary execution.
func RunLarkCLI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "--" {
		fmt.Fprintln(stderr, "lark-cli runtime: expected -- before arguments")
		return 2
	}
	base, err := url.Parse(os.Getenv("PERSONA_LARK_CLI_GATE"))
	if err != nil || base.Scheme != "http" || (base.Hostname() != "127.0.0.1" && base.Hostname() != "::1") || base.Port() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		fmt.Fprintln(stderr, "lark-cli runtime: no valid node approval lease")
		return 1
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "lark-cli runtime: execution directory unavailable")
		return 1
	}
	body, _ := json.Marshal(nodeproto.CLIInvocation{Args: args[1:], Cwd: cwd})
	approvalCtx, cancel := context.WithTimeout(ctx, HookTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(approvalCtx, http.MethodPost, base.String(), bytes.NewReader(body))
	if err != nil {
		return 1
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		fmt.Fprintln(stderr, "lark-cli runtime: node approval unavailable")
		return 1
	}
	defer res.Body.Close()
	var approval nodeproto.CLIApproval
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&approval) != nil || !approval.Allow || !filepath.IsAbs(approval.Bin) {
		fmt.Fprintln(stderr, "lark-cli runtime: operation not approved", approval.Reason)
		return 1
	}
	cmd := exec.CommandContext(ctx, approval.Bin, append(approval.Prefix, args[1:]...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(approval.Bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode()
		}
		fmt.Fprintln(stderr, "lark-cli runtime: CLI could not start")
		return 1
	}
	return 0
}
