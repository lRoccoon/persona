package setupservice

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestHasAgents(t *testing.T) {
	for _, c := range []struct {
		name       string
		onPath     string
		inLocalBin string
		localNode0 bool
		want       bool
	}{
		{name: "claude on PATH", onPath: "claude", want: true},
		{name: "herdr on PATH", onPath: "herdr", want: true},
		{name: "herdr in ~/.local/bin", inLocalBin: "herdr", want: true},
		{name: "claude in ~/.local/bin", inLocalBin: "claude", want: true},
		{name: "no agents", want: false},
		{name: "PERSONA_LOCAL_NODE=0 overrides claude", onPath: "claude", localNode0: true, want: false},
		{name: "PERSONA_LOCAL_NODE=0 overrides herdr in ~/.local/bin", inLocalBin: "herdr", localNode0: true, want: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			if c.inLocalBin != "" {
				binDir := filepath.Join(home, ".local", "bin")
				if err := os.MkdirAll(binDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(binDir, c.inLocalBin), []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			getenv := func(k string) string {
				if k == "PERSONA_LOCAL_NODE" && c.localNode0 {
					return "0"
				}
				return ""
			}
			lookPath := func(name string) (string, error) {
				if c.onPath != "" && name == c.onPath {
					return "/usr/bin/" + name, nil
				}
				return "", errors.New("not found")
			}
			dirs := []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin")}
			if got := HasAgents(getenv, lookPath, home, dirs); got != c.want {
				t.Fatalf("HasAgents() = %v, want %v", got, c.want)
			}
		})
	}
}
