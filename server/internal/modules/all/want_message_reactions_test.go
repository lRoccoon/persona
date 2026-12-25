//go:build !persona_without_message_reactions && !persona_core_only

package all

func init() { wantModules = append(wantModules, "message-reactions") }
