package machineid

import (
	"regexp"
	"strings"
	"testing"
)

// adminMachineID is the hub's check of a computer's id (internal/hub admin_machines.go): every slug passes it.
var adminMachineID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

func TestSlug(t *testing.T) {
	for _, tc := range []struct{ name, os, want string }{
		{"小林的 MacBook", "mac", "macbook"},
		{"MacBook Pro (2024)", "", "macbook-pro-2024"},
		{"书房", "windows", "windows"},
		{"书房", "", "computer"},
		{"--x__y--", "", "x-y"},
		{strings.Repeat("a", 80), "", strings.Repeat("a", 40)},
	} {
		if got := Slug(tc.name, tc.os); got != tc.want || !adminMachineID.MatchString(got) {
			t.Fatalf("%q: %q, want %q", tc.name, got, tc.want)
		}
	}
}
