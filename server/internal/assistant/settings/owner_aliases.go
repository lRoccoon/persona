package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// OwnerAliasesKey is the profile's owner_aliases: the names people call the user besides manager.json's assistant.owner.
// They say who the user is (kb.owner, the Inbox's triage), so the user confirms every change (AlwaysOwnersSettings).
const OwnerAliasesKey = "assistant.owner_aliases"

// ownerAliasesEntry replaces the whole list; [] clears it.
func (c LabCatalog[P, C]) ownerAliasesEntry(field func(*P) *[]string) Lab[P, C] {
	title := func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_owner_aliases") }
	saved := func(p P) []string { return append([]string{}, *field(&p)...) } // unset reads as []
	return Lab[P, C]{
		spec:  ManagerEntry(OwnerAliasesKey, []string{"get", "set"}),
		title: title,
		get: func(ctx context.Context) (string, error) {
			v, ok := c.read(ctx)
			if !ok {
				return "", c.unread
			}
			return string(SettingJSON(saved(v))), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (C, error) {
			var zero C
			next, err := parseOwnerAliases(raw)
			if err != nil {
				return zero, err
			}
			v, ok := c.saved(ctx)
			if !ok {
				return zero, c.unread
			}
			return c.prepare(newLabChange(OwnerAliasesKey, func(p P) json.RawMessage { return SettingJSON(saved(p)) }, v, next,
				func(p *P) { *field(p) = next }, saved(v), next, false, title))
		},
	}
}

// parseOwnerAliases takes only what the Inbox's prompts would name the user by, so nothing saved here is left out there.
func parseOwnerAliases(raw json.RawMessage) ([]string, error) {
	var in []string
	if err := json.Unmarshal(raw, &in); err != nil || in == nil {
		return nil, fmt.Errorf("%s must be a list of names; [] clears it", OwnerAliasesKey)
	}
	out := []string{}
	for _, s := range in {
		name, ok := prompts.OwnerAlias(s)
		if !ok {
			return nil, fmt.Errorf("%s takes names of 2 to 40 characters, not addresses, @handles or phone numbers", OwnerAliasesKey)
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	if len(out) > prompts.MaxOwnerAliases {
		return nil, fmt.Errorf("%s takes at most %d names", OwnerAliasesKey, prompts.MaxOwnerAliases)
	}
	return out, nil
}
