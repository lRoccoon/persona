package program

// privacyEnv are the environment variables every node program gets about the macOS privacy attribution the
// node itself runs under (#16271). A package that takes over the built-in imessage program is a child of the
// node process; TCC's responsible-process attribution is inherited across fork/exec, so the node's existing
// Full Disk Access covers it, and the package's denial guide must name the same program the built-in reader names.
//
// PERSONA_NODE_VIA is how the node was started ("launchd" or "ssh"; omitted when unknown) and
// PERSONA_NODE_PRIVACY_PROGRAM is the program TCC holds the grant to. Both are set only on darwin and only
// when known; on Linux and Windows the slice is nil and the child environment is unchanged. The names carry
// the reserved PERSONA_ prefix (compat.ReservedEnv), so no manifest's env can set or override them.
func privacyEnv(goos, via, program string) []string {
	if goos != "darwin" {
		return nil
	}
	var env []string
	if via != "" {
		env = append(env, "PERSONA_NODE_VIA="+via)
	}
	if program != "" {
		env = append(env, "PERSONA_NODE_PRIVACY_PROGRAM="+program)
	}
	return env
}
