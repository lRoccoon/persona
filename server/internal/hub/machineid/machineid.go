// Package machineid makes the id of a computer the hub adds from what it is called: the name the admin page or a
// computer's code gives, or an ssh computer's host.
//
//persona:layer library
package machineid

import "strings"

// Slug is an id for a computer named name (which may be Chinese): its ASCII letters and digits, lower case, the rest
// one "-" between them; with none, the system's name (os: mac, linux, windows), else "computer". Not checked against
// the ids there are.
func Slug(name, os string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		default:
			dash = true
		}
		if b.Len() >= 40 {
			break
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		switch os {
		case "mac", "linux", "windows":
			return os
		}
		return "computer"
	}
	return s
}
