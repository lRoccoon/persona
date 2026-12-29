package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/localext/program"
)

// pluginBuiltins is the node-root half of the plugin program owner: the in-process built-in programs and the
// process-level macOS privacy attribution. The only per-connection operation it holds is the LCU caller, which
// is nil until a hub connection exists, exactly as before.
type pluginBuiltins struct {
	lcu lcuCaller
}

func (b pluginBuiltins) Call(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return callBuiltin(ctx, id, method, params, b.lcu)
}

func (pluginBuiltins) Privacy() (string, string) {
	privacy := nodePrivacyValues()
	return privacy.via, privacy.program
}

func init() {
	register(&nodeBindings, "plugin.node.", func(n *Node, t *Methods) {
		t.bindPrefix("plugin.node.", func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			var lcu lcuCaller
			if n.peer != nil {
				lcu = n.lcuComputerCall
			}
			// n.streams is a typed-nil *streams.Mux before a connection carries streams; convert it to a true
			// nil interface so the host's "no streams" check stays exact.
			var streams program.Streams
			if n.streams != nil {
				streams = n.streams
			}
			host := program.Acquire(n.dir, n.logger.Printf, n.peer, pluginBuiltins{lcu: lcu})
			return host.Handle(ctx, method, raw, streams)
		})
	})
}
