package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The active cards are cardbook's (#42495), whose unexported fields the compiler guards. This keeps the root from
// growing a table of its own again under one of the names it had; the list is empty and only shrinks.
//
// Scan syntax, not receiver spelling: an alias of s.fleet must not evade the guard, so every selector with one of these
// names counts. No other type of the root has a member called so.
var cardDoors = []string{"interactions", "ixMapLocked", "cardByIDLocked"}

var cardAccessSites = siteList{
	rule: "card-access",
	name: "card_access.txt",
	does: "touches the active cards",
	gone: "touches them that often",
	why:  "a card's state changes under cardbook's lock, and a reader that holds a live card or the map can change or outlive it",
	fix: "read cardbook.Book's View, ViewsOf or Views (server/internal/assistant/conversation/cardbook), or give it an " +
		"operation that decides the question; never add a line",
	good: "server/internal/assistant/task_stages.go",
	doc:  `see docs/server/architecture.md "The assistant root package"`,
}

// cardAccesses are the keys of f's accesses: package|declaration|occurrence. The occurrence keeps a listed function from
// lending its permission to another access, and leaving the file out lets a function move with its line.
func cardAccesses(f *ast.File) []string {
	var keys []string
	for _, decl := range f.Decls {
		name, n := "package", 0
		if fn, ok := decl.(*ast.FuncDecl); ok {
			if name = fn.Name.Name; fn.Recv != nil {
				name = receiverName(fn) + "." + name
			}
		}
		ast.Inspect(decl, func(x ast.Node) bool {
			if sel, ok := x.(*ast.SelectorExpr); ok && slices.Contains(cardDoors, sel.Sel.Name) {
				n++
				keys = append(keys, fmt.Sprintf("internal/assistant|%s|%d", name, n))
			}
			return true
		})
	}
	return keys
}

func TestCardAccessOnlyShrinks(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(serverDir, "internal", "assistant", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no files in internal/assistant: %v", err)
	}
	var found []string
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		found = append(found, cardAccesses(f)...)
	}
	listed := readSites(t, cardAccessSites)
	for _, problem := range cardAccessSites.judge(found, listed) {
		t.Error(guardDiagnostic(t.Name(), problem, cardAccessSites.fix))
	}
	if base := domainMergeBase(t); base != "" {
		if text, exists := testdataAtBase(t, base, cardAccessSites.name); exists {
			before, problems, err := cardAccessSites.parse(strings.NewReader(text))
			if err != nil || len(problems) > 0 {
				t.Fatalf("invalid card access list at the merge base: %v %v", err, problems)
			}
			for _, added := range supervisionBaselineGrowth(listed, before) {
				t.Error(guardDiagnostic(t.Name(), "RULE card-access added permission "+added, cardAccessSites.fix))
			}
		}
	}
	t.Logf("card accesses: %d", len(found))
}

func TestCardAccessFindsANewReader(t *testing.T) {
	listed := map[string]string{"internal/assistant|Service.old|1": "listed"}
	const old = "func (s *Service) old() { _ = s.fleet.interactions[id] }\n"
	for _, tc := range []struct{ name, src, want string }{
		{"a new function", old + "func (s *Service) fresh() { for range s.fleet.interactions {} }", "Service.fresh|1"},
		{"a second access in a listed one", "func (s *Service) old() { _ = s.fleet.interactions[a]; _ = s.fleet.interactions[b] }", "Service.old|2"},
		{"an alias of the book", old + "func (s *Service) fresh() { f := &s.fleet; _ = len(f.interactions) }", "Service.fresh|1"},
		{"the map from its accessor", old + "func (s *Service) fresh() { s.ixMapLocked()[id] = p }", "Service.fresh|1"},
		{"a live card from its accessor", old + "func fresh(s *Service) { get := s.fleet.cardByIDLocked; get(id) }", "fresh|1"},
		{"a function literal", old + "var fresh = func(s *Service) int { return len(s.fleet.interactions) }", "package|1"},
		{"a listed one that stopped", "func (s *Service) old() {}", "lists internal/assistant|Service.old|1, which no longer"},
		{"views only", old + "func (s *Service) fresh() { for range s.fleet.activeCardViews() {} }", ""},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package assistant\n"+tc.src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(cardAccessSites.judge(cardAccesses(f), listed), "\n")
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	grown := map[string]string{"internal/assistant|Service.old|1": "listed", "internal/assistant|Service.fresh|1": "added with its line"}
	if got := supervisionBaselineGrowth(grown, listed); len(got) != 1 || got[0] != "internal/assistant|Service.fresh|1" {
		t.Errorf("a line added beside its access: %q", got)
	}
}

func TestDigestRecheckUsesInboxInterface(t *testing.T) {
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, filepath.Join(serverDir, "internal", "assistant", "supervise_digest.go"), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "digestEntryRecheck" {
			continue
		}
		for call := range ast.Preorder(fn.Body) {
			expr, ok := call.(*ast.CallExpr)
			if !ok {
				continue
			}
			sel, ok := expr.Fun.(*ast.SelectorExpr)
			if !ok {
				continue
			}
			switch sel.Sel.Name {
			case "inboxSignalsOn", "inboxSignalHolds", "acceptedFeedbackHolds", "taskInboxUnhandled":
				t.Errorf("%s: use the supervision Inbox interface for %s", fs.Position(sel.Pos()), sel.Sel.Name)
			}
		}
		return
	}
	t.Fatal("digestEntryRecheck not found")
}
