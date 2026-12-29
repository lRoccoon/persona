package settings

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestOwnerAliasesSetting(t *testing.T) {
	type profile struct{ aliases []string }
	var saved profile
	read := func(context.Context) (profile, bool) { return saved, true }
	entry := NewLabCatalog(read, read, func(context.Context, profile) bool { return true },
		func(ch LabChange[profile]) (LabChange[profile], error) { return ch, nil }, nil).
		ownerAliasesEntry(func(p *profile) *[]string { return &p.aliases })
	set := func(raw string) LabChange[profile] {
		t.Helper()
		ch, err := entry.set(t.Context(), json.RawMessage(raw))
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		return ch
	}
	get := func() string {
		t.Helper()
		got, err := entry.get(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if got := get(); got != "[]" {
		t.Errorf("unset reads %s", got)
	}
	if _, same := set(`[]`).Unchanged(); !same {
		t.Error("clearing an unset list asks the user")
	}
	ch := set(`[" Alex ","Alex","Алекс"]`)
	if card := ch.CardText(i18n.En); !strings.Contains(card, "(none) → Alex, Алекс") {
		t.Errorf("card %q", card)
	}
	if _, _, _, alone := ch.Reversible(); alone {
		t.Error("the assistant may change the user's names by itself")
	}
	_ = ch.Assign(&saved)
	if got := get(); got != `["Alex","Алекс"]` || !slices.Equal(saved.aliases, []string{"Alex", "Алекс"}) {
		t.Errorf("saved %s, %q", got, saved.aliases)
	}
	if _, same := set(`["Alex","Алекс"]`).Unchanged(); !same {
		t.Error("the saved list is a change")
	}
	if err := ch.Check(saved); err == nil {
		t.Error("an approval of an older list still applies")
	}
	_ = set(`[]`).Assign(&saved)
	if got := get(); got != "[]" {
		t.Errorf("cleared reads %s", got)
	}

	for _, bad := range []string{``, `null`, `"Alex"`, `[1]`, `[""]`, `["A"]`, `["alex@example.com"]`, `["@alex"]`, `["+1 555 0100"]`,
		`["` + strings.Repeat("a", 41) + `"]`, `["Aa","Ab","Ac","Ad","Ae","Af","Ag","Ah","Ai"]`} {
		if _, err := entry.set(t.Context(), json.RawMessage(bad)); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
}

func TestOwnerAliasesAreTheOwnersToChange(t *testing.T) {
	if !AlwaysOwners(OwnerAliasesKey, false) || !AlwaysOwners(OwnerAliasesKey, true) || !IsTemplateExcluded(OwnerAliasesKey) ||
		ReversibleSettingAutoApproved(OwnerAliasesKey) || InternalFleetAutoApproved(OwnerAliasesKey) {
		t.Errorf("%s changes without the owner's own yes", OwnerAliasesKey)
	}
}
