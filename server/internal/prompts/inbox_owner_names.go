package prompts

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxOwnerAliases and maxOwnerAliasRunes bound the aliases a prompt names.
const (
	MaxOwnerAliases    = 8
	maxOwnerAliasRunes = 40
)

// OwnerAlias is one of the user's saved aliases on one line; false when it does not read as a name. Contact handles (an
// address, an @handle, a phone number) are not names: knowledge.kbOwnerState keeps the user's handles out of prompts,
// so one saved as an alias stays out too. A single character names nobody (triagepace.NamesOwner).
func OwnerAlias(s string) (string, bool) {
	s = strings.Join(strings.Fields(s), " ")
	n := utf8.RuneCountInString(s)
	return s, n >= 2 && n <= maxOwnerAliasRunes && !strings.ContainsAny(s, "@＠") && strings.ContainsFunc(s, unicode.IsLetter)
}

// ownerNames are owner (assistant.owner) and those aliases that are names, once each.
func ownerNames(owner string, aliases []string) []string {
	var names []string
	if owner = strings.TrimSpace(owner); owner != "" {
		names = append(names, owner)
	}
	kept := 0
	for _, a := range aliases {
		if a, ok := OwnerAlias(a); ok && kept < MaxOwnerAliases && !slices.Contains(names, a) {
			names, kept = append(names, a), kept+1
		}
	}
	return names
}
