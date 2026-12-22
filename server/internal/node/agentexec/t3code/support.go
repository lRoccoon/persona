package t3code

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

const agyAgent = "agy"

// userHome reports the current user's home directory.
func userHome() string {
	h, _ := os.UserHomeDir()
	return h
}

// validID reports whether id is a Persona session id.
func validID(id string) bool { return nodeclient.ValidSessionID(id) }

// runtimeIDRe validates an external runtime id (same grammar as the node registry).
var runtimeIDRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// launcherAgentType classifies a launcher name into the agent kind it runs, matching
// the node launcher registry's workAgent/known-kind behaviour.
func launcherAgentType(name string) string {
	switch name {
	case "pi", "cursor", agyAgent:
		return name
	case "codex", "traex", "omp":
		return name
	}
	return "claude"
}

var t3SQLiteResolver sqlitecli.Resolver

// readSQLiteJSON runs a read-only sqlite query and decodes its JSON rows.
func readSQLiteJSON(ctx context.Context, db string, input io.Reader, into any, query ...string) error {
	sqlite, err := t3SQLiteResolver.Resolve(sqlitecli.FallbackDirs(), time.Now(), exec.LookPath)
	if err != nil {
		return err
	}
	return sqlitecli.ReadJSON(ctx, sqlite, db, input, into, query...)
}

// querySQLite runs a read-only query and decodes its JSON rows.
func querySQLite(ctx context.Context, db, q string, into any) error {
	return readSQLiteJSON(ctx, db, nil, into, q)
}

// writeFileAtomic writes b to path atomically.
func writeFileAtomic(path string, b []byte) error {
	return localpath.WriteAtomic(path, bytes.NewReader(b))
}

// rolloutUUID reports whether id is a canonical 36-character UUID.
func rolloutUUID(id string) bool {
	const idLen = 36
	if len(id) != idLen {
		return false
	}
	for i := range idLen {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
				return false
			}
		}
	}
	return true
}

// uncertain maps an error to the session-execution uncertainty wrapper.
func uncertain(err error) error { return sessionexec.Uncertain(err) }

// refusal builds a coded RPC error whose data records that delivery did not happen.
func refusal(code, message string, data agentjson.Object) error {
	if data == nil {
		data = agentjson.Object{}
	}
	data["delivered"] = sessionexec.DeliveredNone
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: b}
}
