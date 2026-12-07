package larksyncwire

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// The fixture records the official API requirements, independently of the requested packs. In particular,
// field permissions and similarly named list/get permissions must not stand in for API access.
func TestScopePacksCoverSyncReaders(t *testing.T) {
	raw, err := os.ReadFile("testdata/sync_scope_requirements.json")
	if err != nil {
		t.Fatal(err)
	}
	var requirements []struct {
		Reader   string   `json:"reader"`
		URL      string   `json:"url"`
		AnyOf    []string `json:"any_of"`
		FullOnly bool     `json:"full_only"`
	}
	if err := json.Unmarshal(raw, &requirements); err != nil {
		t.Fatal(err)
	}
	for _, tier := range []string{TierDocs, TierFull} {
		scopes := ScopesFor(tier)
		seen := map[string]bool{}
		for _, scope := range scopes {
			if seen[scope] {
				t.Errorf("%s requests duplicate scope %s", tier, scope)
			}
			seen[scope] = true
		}
		for _, required := range requirements {
			if required.FullOnly && tier != TierFull {
				continue
			}
			if !slices.ContainsFunc(required.AnyOf, func(scope string) bool { return slices.Contains(scopes, scope) }) {
				t.Errorf("%s: %s requires one of %v (%s)", tier, required.Reader, required.AnyOf, required.URL)
			}
		}
	}
}

func TestMissingScopes(t *testing.T) {
	if got := MissingScopes(TierDocs, ScopesFor(TierDocs)); got != nil {
		t.Fatalf("all docs scopes granted: got %v, want nil", got)
	}
	if got := MissingScopes(TierFull, ScopesFor(TierFull)); got != nil {
		t.Fatalf("all full scopes granted: got %v, want nil", got)
	}
	// Extra whitespace and extra scopes from TierFull still satisfy TierDocs cleanly.
	withSpaces := make([]string, 0, len(ScopesFor(TierFull)))
	for _, s := range ScopesFor(TierFull) {
		withSpaces = append(withSpaces, " "+s+" ")
	}
	if got := MissingScopes(TierDocs, withSpaces); got != nil {
		t.Fatalf("trimmed full scopes for docs tier: got %v, want nil", got)
	}

	// Docs tier missing two specific scopes reports only those two in ScopesDocs order (no IM scopes).
	partialDocs := slices.DeleteFunc(ScopesFor(TierDocs), func(s string) bool {
		return s == "search:docs:read" || s == "minutes:minutes.search:read"
	})
	wantDocs := []string{"search:docs:read", "minutes:minutes.search:read"}
	if got := MissingScopes(TierDocs, partialDocs); !slices.Equal(got, wantDocs) {
		t.Fatalf("partial docs missing = %v, want %v", got, wantDocs)
	}
	// Unknown tier falls back to TierDocs, matching ScopesFor.
	if got := MissingScopes("unknown", partialDocs); !slices.Equal(got, wantDocs) {
		t.Fatalf("unknown tier missing = %v, want %v", got, wantDocs)
	}

	// Full tier with only docs scopes granted reports exactly ScopesFullExtra.
	if got := MissingScopes(TierFull, ScopesFor(TierDocs)); !slices.Equal(got, ScopesFullExtra) {
		t.Fatalf("full tier with docs granted = %v, want %v", got, ScopesFullExtra)
	}
	// Empty granted list reports the entire tier pack.
	if got := MissingScopes(TierDocs, nil); !slices.Equal(got, ScopesFor(TierDocs)) {
		t.Fatalf("nil granted = %v, want %v", got, ScopesFor(TierDocs))
	}
}

func TestMissingScopesLegacyCoarseAndFineGrainedCompatibility(t *testing.T) {
	// 1. Legacy coarse-grained read-only scopes satisfy both TierDocs and TierFull with zero false positives.
	legacyDocs := []string{
		"offline_access",
		"search:message",
		"drive:drive:readonly", // covers Drive listing, file download, and Sheets
		"drive:drive.metadata:readonly",
		"docx:document:readonly",
		"docs:document.content:read",
		"bitable:app:readonly", // covers Base tables and records
		"wiki:wiki:readonly",   // covers Wiki spaces, child nodes, and get_node
		"minutes:minutes:readonly",
		"minutes:minutes.transcript:export",
		"search:docs:read",
		"minutes:minutes.search:read",
	}
	if got := MissingScopes(TierDocs, legacyDocs); got != nil {
		t.Fatalf("legacy coarse docs scopes: got missing %v, want nil", got)
	}
	legacyFull := append(slices.Clone(legacyDocs),
		"im:chat:readonly", // covers chats, chat info, and chat members
		"im:message:readonly",
		"im:message.group_msg:get_as_user",
		"im:message.p2p_msg:get_as_user",
		"contact:user.base:readonly",
		"contact:contact.base:readonly",
	)
	if got := MissingScopes(TierFull, legacyFull); got != nil {
		t.Fatalf("legacy coarse full scopes: got missing %v, want nil", got)
	}

	// 2. Enterprise fine-grained read-only scopes (including alternate official read-only scopes
	// drive:file:readonly and minutes:minute:download) satisfy both tiers without any banned coarse scope.
	fineDocs := []string{
		"offline_access",
		"search:message",
		"space:document:retrieve",
		"drive:file:readonly",
		"drive:drive.metadata:readonly",
		"docx:document:readonly",
		"docs:document.content:read",
		"sheets:spreadsheet:read",
		"base:table:read",
		"base:record:retrieve",
		"wiki:node:read",
		"wiki:node:retrieve",
		"wiki:space:retrieve",
		"minutes:minutes.basic:read",
		"minutes:minute:download",
		"search:docs:read",
		"minutes:minutes.search:read",
	}
	if got := MissingScopes(TierDocs, fineDocs); got != nil {
		t.Fatalf("fine-grained docs scopes: got missing %v, want nil", got)
	}
	fineFull := append(slices.Clone(fineDocs),
		"im:chat:read",
		"im:chat.members:read",
		"im:message:readonly",
		"im:message.group_msg:get_as_user",
		"im:message.p2p_msg:get_as_user",
		"contact:user.base:readonly",
		"contact:contact.base:readonly",
	)
	if got := MissingScopes(TierFull, fineFull); got != nil {
		t.Fatalf("fine-grained full scopes: got missing %v, want nil", got)
	}

	// 3. Partial fine-grained coverage reports only the exact missing preferred fine-grained scope(s),
	// never already-satisfied siblings or legacy coarse scopes.
	partialFine := slices.DeleteFunc(slices.Clone(fineDocs), func(s string) bool {
		return s == "drive:file:readonly" || s == "base:record:retrieve" || s == "wiki:node:read"
	})
	wantPartial := []string{"drive:file:download", "base:record:retrieve", "wiki:node:read"}
	if got := MissingScopes(TierDocs, partialFine); !slices.Equal(got, wantPartial) {
		t.Fatalf("partial fine-grained missing = %v, want %v", got, wantPartial)
	}

	// 4. Unverified / insufficient scopes must NOT falsely satisfy endpoints they do not cover:
	// - drive:drive.metadata:readonly alone does not cover GET /drive/v1/files (needs space:document:retrieve or drive:drive:readonly)
	// - sheets:spreadsheet.meta:read alone does not cover GET /sheets/v2/.../values/:range (needs sheets:spreadsheet:read)
	// - base:record:read covers records/batch_get, not records/search (needs base:record:retrieve or bitable:app:readonly)
	// - wiki:space:read covers GET /wiki/v2/spaces/:id, not GET /wiki/v2/spaces (needs wiki:space:retrieve or wiki:wiki:readonly)
	// - im:chat:read alone does not cover GET /im/v1/chats/:id/members (needs im:chat.members:read or im:chat:readonly)
	insufficient := []string{
		"offline_access",
		"search:message",
		"drive:file:download",
		"drive:drive.metadata:readonly",
		"docx:document:readonly",
		"docs:document.content:read",
		"sheets:spreadsheet.meta:read",
		"base:app:read",
		"base:table:read",
		"base:record:read",
		"wiki:node:read",
		"wiki:node:retrieve",
		"wiki:space:read",
		"minutes:minutes.basic:read",
		"minutes:minutes.transcript:export",
		"search:docs:read",
		"minutes:minutes.search:read",
		"im:chat:read",
		"im:message:readonly",
		"im:message.group_msg:get_as_user",
		"im:message.p2p_msg:get_as_user",
		"contact:user.base:readonly",
		"contact:contact.base:readonly",
	}
	wantInsufficient := []string{
		"space:document:retrieve",
		"sheets:spreadsheet:read",
		"base:record:retrieve",
		"wiki:space:retrieve",
		"im:chat.members:read",
	}
	if got := MissingScopes(TierFull, insufficient); !slices.Equal(got, wantInsufficient) {
		t.Fatalf("insufficient scopes missing = %v, want %v", got, wantInsufficient)
	}
}

func TestRequestScopesForPreservesLegacyCoarseAndUsesFineGrainedForMissing(t *testing.T) {
	// Fresh authorization requests preferred fine-grained scopes with no banned legacy coarse scopes.
	if got := RequestScopesFor(TierDocs, nil); !slices.Equal(got, ScopesFor(TierDocs)) {
		t.Fatalf("fresh docs request = %v, want %v", got, ScopesFor(TierDocs))
	}
	// Existing legacy app keeps its already-granted coarse scopes (deduplicated) to avoid OAuth 20027,
	// while requesting preferred fine-grained scopes for missing requirements.
	legacyGranted := []string{
		"offline_access",
		"search:message",
		"drive:drive:readonly",
		"drive:drive.metadata:readonly",
		"docx:document:readonly",
		"docs:document.content:read",
		"bitable:app:readonly",
		"wiki:wiki:readonly",
		"minutes:minutes:readonly",
		"minutes:minutes.transcript:export",
	}
	got := RequestScopesFor(TierDocs, legacyGranted)
	want := []string{
		"offline_access",
		"search:message",
		"drive:drive:readonly",
		"drive:drive.metadata:readonly",
		"docx:document:readonly",
		"docs:document.content:read",
		"bitable:app:readonly",
		"wiki:wiki:readonly",
		"minutes:minutes:readonly",
		"minutes:minutes.transcript:export",
		"search:docs:read",
		"minutes:minutes.search:read",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("legacy reauth request = %v, want %v", got, want)
	}
	// Upgrading a legacy docs binding to TierFull keeps legacy docs scopes and adds fine-grained IM scopes.
	gotFull := RequestScopesFor(TierFull, legacyGranted)
	wantFull := append(slices.Clone(want), ScopesFullExtra...)
	if !slices.Equal(gotFull, wantFull) {
		t.Fatalf("legacy upgrade request = %v, want %v", gotFull, wantFull)
	}
}

func TestMissingScopesFromError(t *testing.T) {
	// Real Feishu Sheets 99991672 error lists drive:drive:readonly alongside sheets:spreadsheet:readonly and not the
	// requested sheets:spreadsheet:read: the narrow legacy name wins, so Drive listing/download are not falsely blamed.
	sheetsErr := "lark sheet values: scope Access denied. One of the following scopes is required: [drive:drive, drive:drive:readonly, sheets:spreadsheet, sheets:spreadsheet:readonly]"
	if got := MissingScopesFromError(TierDocs, sheetsErr, nil); !slices.Equal(got, []string{"sheets:spreadsheet:read"}) {
		t.Fatalf("sheets error mapped to %v, want [sheets:spreadsheet:read]", got)
	}
	// An error naming the requested sheets scope matches it directly.
	if got := MissingScopesFromError(TierDocs, "required one of: [sheets:spreadsheet:read, sheets:spreadsheet:readonly]", nil); !slices.Equal(got, []string{"sheets:spreadsheet:read"}) {
		t.Fatalf("new-style sheets error mapped to %v, want [sheets:spreadsheet:read]", got)
	}
	// A broad legacy scope named alone still blames every ungranted reader it stands in for.
	wantDrive := []string{"space:document:retrieve", "drive:file:download", "sheets:spreadsheet:read"}
	if got := MissingScopesFromError(TierDocs, "missing drive:drive:readonly", nil); !slices.Equal(got, wantDrive) {
		t.Fatalf("drive:drive:readonly error mapped to %v, want %v", got, wantDrive)
	}
	// Direct fine-grained scope in 99991672 error matches cleanly.
	wikiErr := "Access denied. One of the following scopes is required: [wiki:node:read, wiki:wiki, wiki:wiki:readonly]"
	if got := MissingScopesFromError(TierDocs, wikiErr, nil); !slices.Equal(got, []string{"wiki:node:read"}) {
		t.Fatalf("wiki error mapped to %v, want [wiki:node:read]", got)
	}
	// Legacy error naming only a coarse scope maps to unsatisfied preferred fine-grained scope(s).
	if got := MissingScopesFromError(TierDocs, "missing minutes:minutes:readonly", nil); !slices.Equal(got, []string{"minutes:minutes.basic:read"}) {
		t.Fatalf("legacy minutes error mapped to %v, want [minutes:minutes.basic:read]", got)
	}
	if got := MissingScopesFromError(TierFull, "missing im:chat:readonly", []string{"im:chat:read"}); !slices.Equal(got, []string{"im:chat.members:read"}) {
		t.Fatalf("partial legacy im:chat error mapped to %v, want [im:chat.members:read]", got)
	}
}

func TestScopeEquivalentsStayBackedByOfficialAuditFixture(t *testing.T) {
	// Every scope in ScopesFor(TierFull) that has equivalents must stay aligned with the official API fixture.
	// Guard against adding any unverified coarse scope to ScopesFor.
	for _, banned := range []string{"drive:drive:readonly", "bitable:app:readonly", "wiki:wiki:readonly", "minutes:minutes:readonly", "im:chat:readonly", "sheets:spreadsheet:readonly"} {
		if slices.Contains(ScopesFor(TierFull), banned) {
			t.Errorf("ScopesFor(TierFull) still requests replaceable legacy coarse scope %s", banned)
		}
	}
}

// Tenants on fine-grained scopes offer sheets:spreadsheet:read and no longer sheets:spreadsheet:readonly. A grant with
// either name (or drive:drive:readonly) satisfies the sheets readers; a fresh authorization or registration asks for the
// new name only, and authorizing an app again keeps a legacy name it already holds.
func TestSheetsScopeAcceptsNewAndLegacyNames(t *testing.T) {
	without := func(drop string, add ...string) []string {
		return append(slices.DeleteFunc(ScopesFor(TierFull), func(s string) bool { return s == drop }), add...)
	}
	for name, granted := range map[string][]string{
		"new name with metadata":  without("sheets:spreadsheet:read", "sheets:spreadsheet:read", "sheets:spreadsheet.meta:read"),
		"legacy name":             without("sheets:spreadsheet:read", "sheets:spreadsheet:readonly"),
		"legacy coarse drive":     without("sheets:spreadsheet:read", "drive:drive:readonly"),
		"requested pack verbatim": ScopesFor(TierFull),
	} {
		if got := MissingScopes(TierFull, granted); got != nil {
			t.Errorf("%s: missing %v, want none", name, got)
		}
	}
	if got := MissingScopes(TierDocs, without("sheets:spreadsheet:read", "sheets:spreadsheet.meta:read")); !slices.Equal(got, []string{"sheets:spreadsheet:read"}) {
		t.Errorf("metadata only: missing %v, want [sheets:spreadsheet:read]", got)
	}

	for _, tier := range []string{TierDocs, TierFull} {
		fresh := RequestScopesFor(tier, nil)
		if !slices.Contains(fresh, "sheets:spreadsheet:read") || slices.Contains(fresh, "sheets:spreadsheet:readonly") {
			t.Errorf("%s fresh request %v, want sheets:spreadsheet:read and not the legacy name", tier, fresh)
		}
		if !slices.Contains(ScopesFor(tier), "sheets:spreadsheet:read") || slices.Contains(ScopesFor(tier), "sheets:spreadsheet:readonly") {
			t.Errorf("%s registration scopes %v, want sheets:spreadsheet:read and not the legacy name", tier, ScopesFor(tier))
		}
	}
	legacy := RequestScopesFor(TierDocs, without("sheets:spreadsheet:read", "sheets:spreadsheet:readonly"))
	if !slices.Contains(legacy, "sheets:spreadsheet:readonly") || slices.Contains(legacy, "sheets:spreadsheet:read") {
		t.Errorf("legacy reauth request %v, want the held sheets:spreadsheet:readonly kept", legacy)
	}
}
