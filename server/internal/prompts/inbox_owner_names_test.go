package prompts

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Both prompts that grade the Inbox say whose name is the user's, in each language. With no name they give no form of
// address: a pronoun in its place is what a message's "you" would match. The wording is in the assistant's goldens.
func TestInboxPromptsNameTheUserOnlyWhenConfigured(t *testing.T) {
	addressed := regexp.MustCompile(` ?[(（][^()（）]*Alex Example[)）]`)
	for _, language := range []string{"", "English", "日本語"} {
		for name, render := range map[string]func(owner string, aliases ...string) string{
			"triage": func(owner string, aliases ...string) string {
				return RenderInboxTriage(InboxTriage{Language: language, Owner: owner, Aliases: aliases})
			},
			"group": func(owner string, aliases ...string) string {
				return RenderInboxGroup(InboxGroup{Language: language, Owner: owner, Aliases: aliases})
			},
		} {
			t.Run(name+"/"+language, func(t *testing.T) {
				named, unnamed := strings.Split(render("Alex Example", "Lex", "alex@example.com"), "\n"), strings.Split(render(""), "\n")
				if len(named) != len(unnamed) {
					t.Fatalf("%d lines with a name, %d without", len(named), len(unnamed))
				}
				if first := addressed.ReplaceAllString(named[0], ""); first == named[0] || first != unnamed[0] {
					t.Errorf("a form of address without a name:\n%s\n%s", named[0], unnamed[0])
				}
				var differ []int
				for i := range named {
					if named[i] != unnamed[i] {
						differ = append(differ, i)
					}
				}
				if len(differ) != 2 {
					t.Fatalf("lines %v depend on the name, want the first and the one of the user's names", differ)
				}
				names, unknown := named[differ[1]], unnamed[differ[1]]
				if !strings.Contains(names, "Alex Example") || !strings.Contains(names, "Lex") || strings.Contains(names, "alex@example.com") || unknown == "" {
					t.Errorf("the user's names:\n%s\nand none:\n%s", names, unknown)
				}
				if only := render("", "Lex"); strings.Contains(only, unknown) || !strings.Contains(only, "Lex") {
					t.Errorf("an alias alone does not name the user:\n%s", only)
				}
			})
		}
	}
}

// Whom a group message's "you" is, in both prompts.
func TestInboxTiersSayWhomAGroupMessageAddresses(t *testing.T) {
	for name, text := range map[string]string{
		"triage": RenderInboxTriage(InboxTriage{Language: "English"}), "group": RenderInboxGroup(InboxGroup{Language: "English"}),
	} {
		for _, want := range []string{"The user's name is not configured", "is addressed to whoever it names, @s or replies to",
			"it is someone else's matter: never choose action", "@ or name someone else (even with"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: missing %q in:\n%s", name, want, text)
			}
		}
	}
}

// A contact handle saved as an alias never reaches a prompt.
func TestOwnerNamesKeepsContactHandlesOut(t *testing.T) {
	aliases := []string{" Lex ", "Lex", "alex@example.com", "@alex", "＠alex", "+1 555 0100", "", "A", strings.Repeat("a", maxOwnerAliasRunes+1), "Alex Example", "Алекс\nПример"}
	if got, want := ownerNames(" Alex Example ", aliases), []string{"Alex Example", "Lex", "Алекс Пример"}; !slices.Equal(got, want) {
		t.Errorf("names %q, want %q", got, want)
	}
	many := make([]string, MaxOwnerAliases+3)
	for i := range many {
		many[i] = "Alias " + string(rune('A'+i))
	}
	if got := ownerNames("Alex Example", many); len(got) != 1+MaxOwnerAliases {
		t.Errorf("%d names: %q", len(got), got)
	}
	if got := ownerNames(" ", nil); len(got) != 0 {
		t.Errorf("names out of nothing: %q", got)
	}
}
