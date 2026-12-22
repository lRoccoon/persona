package models

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// triageCallSites are where each of Sorting's operations calls its model: the file (relative to this package), the
// function, and the purpose argument it must pass. The Inbox's call sites are in the assistant root package, whose
// tests may not grow (archguard's TestAssistantRootOnlyShrinks), so this reads their source; what a purpose's calls
// are counted under is TestTriageOperationsFollowSortingAndAreCountedOnTheirOwn's, and Agent naming's own call is run
// in its package (TestAgentNamingCountedUnderItsOwnPurpose).
var triageCallSites = []struct{ file, fn, purpose string }{
	{"../inbox_triage.go", "triageModelIn", assistantwire.PurposeInboxTriageItem},
	{"../inbox_group.go", "askGroup", assistantwire.PurposeInboxTriageGroup},
	{"../inbox_settle.go", "askSettledVerdict", assistantwire.PurposeInboxTriageRecheck},
	{"../inbox_owner_response.go", "classifyOwnerPromise", assistantwire.PurposeInboxTriagePromise},
	{"../inbox_merge.go", "rewriteMergedTitle", assistantwire.PurposeInboxTriageTitle},
	{"../inbox_external_worker.go", "askExternalInboxTriage", assistantwire.PurposeInboxTriageRoute},
	{"../agentnaming/agent_naming.go", "NameFromDialogue", assistantwire.PurposeAgentNaming},
}

// modelCallers take the purpose at the given argument.
var modelCallers = map[string]int{"inboxModelJSON": 1, "inboxModelComplete": 1, "PurposeModel": 0, "PurposeModelFor": 0}

// wireConstants maps assistantwire's constant names to their values (assistantwire.PurposeInboxTriageItem → its id).
func wireConstants(t *testing.T, fset *token.FileSet) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(fset, "../../assistantwire/model_rpc.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			for i, name := range v.Names {
				if i < len(v.Values) {
					if lit, ok := v.Values[i].(*ast.BasicLit); ok {
						out[name.Name], _ = strconv.Unquote(lit.Value)
					}
				}
			}
		}
	}
	return out
}

// rootConstants maps the assistant root package's purpose constants to the expression they stand for.
func rootConstants(t *testing.T, fset *token.FileSet) map[string]ast.Expr {
	t.Helper()
	f, err := parser.ParseFile(fset, "../inbox_hub.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]ast.Expr{}
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
			for _, s := range g.Specs {
				v := s.(*ast.ValueSpec)
				for i, name := range v.Names {
					if i < len(v.Values) {
						out[name.Name] = v.Values[i]
					}
				}
			}
		}
	}
	return out
}

func TestTriageOperationCallSites(t *testing.T) {
	fset := token.NewFileSet()
	wire, local := wireConstants(t, fset), rootConstants(t, fset)
	// purposeOf reads an argument as the purpose it names: a string, assistantwire's constant (under any import name)
	// or a root constant standing for one.
	var purposeOf func(e ast.Expr) string
	purposeOf = func(e ast.Expr) string {
		switch e := e.(type) {
		case *ast.BasicLit:
			s, _ := strconv.Unquote(e.Value)
			return s
		case *ast.SelectorExpr:
			return wire[e.Sel.Name]
		case *ast.Ident:
			if v, ok := local[e.Name]; ok {
				return purposeOf(v)
			}
		}
		return ""
	}
	covered := map[string]bool{}
	for _, site := range triageCallSites {
		f, err := parser.ParseFile(fset, filepath.FromSlash(site.file), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		var calls []string
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name != site.fn {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if at, ok := modelCallers[sel.Sel.Name]; ok && at < len(call.Args) {
					var b bytes.Buffer
					_ = printer.Fprint(&b, fset, call.Args[at])
					if got := purposeOf(call.Args[at]); got != site.purpose {
						t.Errorf("%s %s calls its model under %s (%q), want %q", site.file, site.fn, b.String(), got, site.purpose)
					}
					calls = append(calls, b.String())
				}
				return true
			})
		}
		if len(calls) != 1 {
			t.Errorf("%s %s: %d model calls (%v), want one", site.file, site.fn, len(calls), calls)
		}
		covered[site.purpose] = true
	}
	for _, op := range assistantwire.TriageOperations {
		if !covered[op] {
			t.Errorf("%s has no call site here", op)
		}
	}
}
