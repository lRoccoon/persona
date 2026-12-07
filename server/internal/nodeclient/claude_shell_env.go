package nodeclient

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// persistAssistantShellPATH runs only in the managed Assistant's SessionStart hook.
// Claude evaluates its hook env file after restoring the Bash shell snapshot;
// inherited PATH alone therefore cannot keep the node's CLI shim first.
// Persist only the directory, never the lease or the rest of the environment.
func persistAssistantShellPATH(input []byte, getenv func(string) string) error {
	var event struct {
		Event string `json:"hook_event_name"`
	}
	if json.Unmarshal(input, &event) != nil || event.Event != "SessionStart" || runtime.GOOS == "windows" || getenv("PERSONA_ASSISTANT") != "1" || getenv("PERSONA_LARK_CLI_GATE") == "" {
		return nil
	}
	bin, envFile := getenv("PERSONA_ASSISTANT_BIN"), getenv("CLAUDE_ENV_FILE")
	if !filepath.IsAbs(bin) || !filepath.IsAbs(envFile) {
		return errors.New("managed Assistant shell environment is unavailable")
	}
	if info, err := os.Lstat(envFile); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("session environment is not a regular file")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	quoted := "'" + strings.ReplaceAll(bin, "'", `'\''`) + "'"
	// Idempotent on resume and repeated sourcing, without replacing user exports.
	script := "\n# Persona managed command path, after the Claude shell snapshot.\nif [ \"${PATH%%:*}\" != " + quoted + " ]; then\n  export PATH=" + quoted + "${PATH:+:\"$PATH\"}\nfi\n"
	f, err := os.OpenFile(envFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(script)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
