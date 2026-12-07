package memrecall

import (
	"strings"
	"testing"
)

// The H6 scope predicate: with the owner switch off (the default) only the main
// conversation is open, preserving the historical main-only gate; with it on every
// non-main owner-personal conversation (direction leaders, space/track and ordinary
// chats) is open. Authorization and sensitivity filtering stay in the assistant root
// package and are tested there.
func TestEntityRecallOpen(t *testing.T) {
	cases := []struct {
		name     string
		switchOn bool
		isMain   bool
		want     bool
	}{
		{"default off keeps main", false, true, true},
		{"default off blocks leader/other", false, false, false},
		{"switch on keeps main", true, true, true},
		{"switch on opens leader/space/other", true, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := EntityRecallOpen(c.switchOn, c.isMain); got != c.want {
				t.Fatalf("EntityRecallOpen(switch=%v, isMain=%v) = %v, want %v", c.switchOn, c.isMain, got, c.want)
			}
		})
	}
}

func TestHighDiscriminabilitySubject(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantNorm  string
		wantASCII bool
		wantOK    bool
	}{
		{"ascii service", "acme-gateway", "acme-gateway", true, true},
		{"normalizes case and spaces", "  Acme   Gateway ", "acme gateway", true, true},
		{"repo path", "org/acme-gateway", "org/acme-gateway", true, true},
		{"english stopword", "persona", "", false, false},
		{"chinese stopword", "任务", "", false, false},
		{"ascii too short", "ST", "st", true, false},
		{"two ascii letters", "ab", "ab", true, false},
		{"digits without letter", "123", "123", true, false},
		{"chinese person", "张伟", "张伟", false, true},
		{"chinese project", "星河项目", "星河项目", false, true},
		{"emoji only", "🔥", "", false, false},
		{"empty", "", "", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			norm, ascii, ok := HighDiscriminabilitySubject(c.raw)
			if ok != c.wantOK || ascii != c.wantASCII || (ok && norm != c.wantNorm) {
				t.Fatalf("HighDiscriminabilitySubject(%q) = (%q, %v, %v), want (%q, %v, %v)",
					c.raw, norm, ascii, ok, c.wantNorm, c.wantASCII, c.wantOK)
			}
		})
	}
}

func TestMatchEntityInQuery(t *testing.T) {
	cases := []struct {
		name    string
		query   string // already lowercased by the root caller, as the contract requires
		subject string
		want    bool
		wantLen int
	}{
		{"ascii whole word hit", "please check acme-gateway status", "acme-gateway", true, len("acme-gateway")},
		{"subject case normalized", "check acme-gateway now", "ACME-GATEWAY", true, len("acme-gateway")},
		{"ascii substring rejected", "the acme-gatewayx cluster", "acme-gateway", false, 0},
		{"ascii prefix boundary rejected", "xacme-gateway is up", "acme-gateway", false, 0},
		{"short ascii never matches", "see st here", "ST", false, 0},
		{"repo segment matches", "look at acme-gateway repo", "nwverse/acme-gateway", true, len("acme-gateway")},
		{"repo full path also matches", "see nwverse/acme-gateway", "nwverse/acme-gateway", true, len("nwverse/acme-gateway")},
		{"generic stopword never matches", "review the persona workflow", "persona", false, 0},
		{"chinese substring hit", "帮我看一下张伟的安排", "张伟", true, 2},            // i18n-ignore: test fixture
		{"chinese generic stopword rejected", "检查任务和测试", "任务", false, 0},  // i18n-ignore: test fixture
		{"chinese longer subject contained", "星河项目今天上线", "星河项目", true, 4}, // i18n-ignore: test fixture
		{"empty query", "", "acme-gateway", false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n, ok := MatchEntityInQuery(c.query, c.subject)
			if ok != c.want || (ok && n != c.wantLen) {
				t.Fatalf("MatchEntityInQuery(%q, %q) = (%d, %v), want (%d, %v)", c.query, c.subject, n, ok, c.wantLen, c.want)
			}
		})
	}
}

// normForTest is the simple normalization the root's normalizeMemoryLine reduces to
// for dedup keys in these pure tests: lowercase, whitespace fields joined by one space.
func normForTest(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func entityFixture() []EntityEntry {
	return []EntityEntry{
		NewEntityEntry("mem:low-rank", "low rank note about acme-gateway", []string{"acme-gateway"}, 10, 0),
		NewEntityEntry("mem:high-rank", "high rank note about acme-gateway", []string{"acme-gateway"}, 900, 1),
		NewEntityEntry("mem:two-hits", "two subject hits", []string{"acme-gateway", "zhangwei"}, 500, 2),
		NewEntityEntry("mem:longest", "longest subject wins tie", []string{"acme-gateway-prod"}, 500, 3),
		NewEntityEntry("mem:no-hit", "unrelated buildbox note", []string{"buildbox"}, 999, 4),
		NewEntityEntry("mem:dup-id", "already delivered by id", []string{"acme-gateway"}, 999, 5),
		NewEntityEntry("mem:dup-text", "standing line already present", []string{"acme-gateway"}, 999, 6),
		NewEntityEntry("mem:empty-norm", "   ", []string{"acme-gateway"}, 999, 7),
	}
}

// TestMatchEntityEntriesRankingAndDedup exercises the shared selection core: matching,
// the four-key stable ranking, and per-turn dedup against IDs and normalized text.
func TestMatchEntityEntriesRankingAndDedup(t *testing.T) {
	// The query mentions the short subject, the longer subject and a second distinct
	// subject so every ranking signal is exercised with real hits.
	query := "check acme-gateway and acme-gateway-prod and zhangwei"
	entries := entityFixture()
	dedup := NewTurnDedup()
	dedup.Add("mem:dup-id", "")
	dedup.Add("", normForTest("standing line already present"))

	got := MatchEntityEntries(query, entries, dedup, normForTest)
	if len(got) != 4 {
		ids := make([]string, 0, len(got))
		for _, m := range got {
			ids = append(ids, m.Entry().ID())
		}
		t.Fatalf("matched %d entries %v, want 4 (two-hits, longest, high-rank, low-rank)", len(got), ids)
	}
	// Two distinct subject hits rank first regardless of rank.
	if got[0].Entry().ID() != "mem:two-hits" || got[0].HitCount() != 2 {
		t.Fatalf("first = %+v, want mem:two-hits with 2 hits", got[0])
	}
	// Among single-hit matches, the longer matched subject (acme-gateway-prod, 17 bytes)
	// outranks acme-gateway (12) even at equal rank.
	if got[1].Entry().ID() != "mem:longest" || got[1].LongestHit() != len("acme-gateway-prod") {
		t.Fatalf("second = %+v, want mem:longest", got[1])
	}
	// Equal hit/longest: higher Rank wins.
	if got[2].Entry().ID() != "mem:high-rank" {
		t.Fatalf("third = %s, want mem:high-rank", got[2].Entry().ID())
	}
	if got[3].Entry().ID() != "mem:low-rank" {
		t.Fatalf("fourth = %s, want mem:low-rank", got[3].Entry().ID())
	}

	// A nil dedup is a safe no-op and every matching candidate is returned.
	all := MatchEntityEntries(query, entries[:4], nil, normForTest)
	if len(all) != 4 {
		t.Fatalf("nil dedup matched %d, want 4", len(all))
	}

	// A nil normalization callback skips no candidate on empty normalization; dedup by
	// ID still works, and ranking is unchanged.
	noNorm := MatchEntityEntries(query, entries[:2], NewTurnDedup(), nil)
	if len(noNorm) != 2 || noNorm[0].Entry().ID() != "mem:high-rank" {
		t.Fatalf("nil norm callback result = %+v", noNorm)
	}
}

// The final ranking key is the candidate's Order in the visible list, which follows
// the memory batch's importance order (the most important entry is last). The verbatim
// root comparator prefers the later index on otherwise-equal signals, so the more
// important candidate comes first; this pins that semantics during the move.
func TestMatchEntityEntriesOrderTieBreakPrefersLater(t *testing.T) {
	entries := []EntityEntry{
		NewEntityEntry("a", "a note", []string{"acme-gateway"}, 100, 0),
		NewEntityEntry("b", "b note", []string{"acme-gateway"}, 100, 1),
		NewEntityEntry("c", "c note", []string{"acme-gateway"}, 100, 2),
	}
	got := MatchEntityEntries("acme-gateway", entries, nil, normForTest)
	if len(got) != 3 || got[0].Entry().ID() != "c" || got[1].Entry().ID() != "b" || got[2].Entry().ID() != "a" {
		t.Fatalf("order tie-break = %v, want c,b,a (later importance order first)", got)
	}
}
