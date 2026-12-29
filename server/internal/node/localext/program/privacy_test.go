package program

import (
	"slices"
	"testing"
)

func TestNodePrivacyEnv(t *testing.T) {
	for _, c := range []struct {
		name               string
		goos, via, program string
		want               []string
	}{
		{name: "linux nothing", goos: "linux", via: "launchd", program: "/usr/local/bin/persona-node", want: nil},
		{name: "windows nothing", goos: "windows", via: "", program: `C:\persona\persona-node.exe`, want: nil},
		{name: "darwin ssh both", goos: "darwin", via: "ssh", program: "/usr/local/bin/persona-node",
			want: []string{"PERSONA_NODE_VIA=ssh", "PERSONA_NODE_PRIVACY_PROGRAM=/usr/local/bin/persona-node"}},
		{name: "darwin launchd both", goos: "darwin", via: "launchd", program: "/Users/me/Library/LaunchAgents/com.persona.node.plist",
			want: []string{"PERSONA_NODE_VIA=launchd", "PERSONA_NODE_PRIVACY_PROGRAM=/Users/me/Library/LaunchAgents/com.persona.node.plist"}},
		{name: "darwin unknown via program only", goos: "darwin", via: "", program: "/usr/local/bin/persona-node",
			want: []string{"PERSONA_NODE_PRIVACY_PROGRAM=/usr/local/bin/persona-node"}},
		{name: "darwin known via empty program", goos: "darwin", via: "ssh", program: "",
			want: []string{"PERSONA_NODE_VIA=ssh"}},
		{name: "darwin both unknown", goos: "darwin", via: "", program: "", want: nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := privacyEnv(c.goos, c.via, c.program)
			if !slices.Equal(got, c.want) {
				t.Fatalf("privacyEnv(%q, %q, %q) = %v, want %v", c.goos, c.via, c.program, got, c.want)
			}
		})
	}
}
