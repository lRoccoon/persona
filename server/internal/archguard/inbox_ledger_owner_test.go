package archguard

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The Inbox's items, their lock, the saves, the filings, the running round and the user's rules are package
// assistant/inbox/ledger's (#43790, step 2). The compiler keeps the fields and the locks there. These checks keep a
// second copy out of the assistant root, hold the flows that are still there to a list of names that only shrinks, and
// keep what a flow or a source is called out of the ledger.

const (
	inboxLedgerDir  = "inbox/ledger"
	inboxLedgerPath = "github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	// inboxHoldList names the root's functions that hold the items or look at them under a hold, each with the step of
	// #43790 that takes it away. Never add one.
	inboxHoldList = "testdata/inbox_hold.txt"
)

// inboxLedgerState are the ledger's fields under the names they had in the root's book.
var inboxLedgerState = []string{"items", "mark", "filing", "cardFiling", "closing", "autoStarting", "acting", "purgedAt", "listMemo", "batch",
	"loadMu", "loaded", "saving", "running", "epoch", "seq", "mutes", "mutesMu", "policies", "policiesMu", "extRuleVis", "snapshots", "mainHandoff",
	"needsYou", "needsYouMu", "mu", "once", "lang"}

// inboxLedgerTypes are the ledger's types under the names they had in the root.
var inboxLedgerTypes = []string{"inboxWrite", "inboxFiling", "inboxBatch", "inboxListMemo", "inboxStore", "inboxTeller", "threadIndex",
	"doneState", "InboxMute", "InboxPolicy"}

// inboxHolds are the ledger's transitional methods: they hand out the items, or keep other saves, rounds and rule
// changes out while a flow of the root works.
var inboxHolds = map[string]bool{"Hold": true, "TryHold": true, "Held": true, "HoldSaves": true, "HoldRounds": true, "HoldMutes": true, "HoldPolicies": true}

// inboxLedgerFindings lists what a file of the assistant root declares or does that is the ledger's alone.
func inboxLedgerFindings(name string, f *ast.File) []string {
	var out []string
	if strings.HasPrefix(name, "inbox_ledger_") {
		out = append(out, name+" is a file of the ledger")
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.TypeSpec:
			if slices.Contains(inboxLedgerTypes, x.Name.Name) && !x.Assign.IsValid() {
				out = append(out, fmt.Sprintf("%s declares the type %s", name, x.Name.Name))
			}
			if st, ok := x.Type.(*ast.StructType); ok && x.Name.Name == "inboxBook" {
				for _, fl := range st.Fields.List {
					for _, id := range fl.Names {
						if slices.Contains(inboxLedgerState, id.Name) {
							out = append(out, fmt.Sprintf("%s declares inboxBook.%s", name, id.Name))
						}
					}
				}
			}
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				if ix, ok := l.(*ast.IndexExpr); ok && inboxHeldItems(ix.X) {
					out = append(out, name+" puts an item among the held items: use Publish")
				}
			}
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && (id.Name == "delete" || id.Name == "clear") && len(x.Args) > 0 && inboxHeldItems(x.Args[0]) {
				out = append(out, name+" takes an item from the held items: use Drop or Unpublish")
			}
		}
		return true
	})
	return out
}

// inboxHeldItems says whether e is ….Held().Items().
func inboxHeldItems(e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Items" {
		return false
	}
	in, ok := ast.Unparen(sel.X).(*ast.CallExpr)
	if !ok {
		return false
	}
	held, ok := in.Fun.(*ast.SelectorExpr)
	return ok && held.Sel.Name == "Held"
}

// inboxHolders are the functions of the root's files that use one of the ledger's holds, by name. fields are the struct
// fields that are the Inbox's book (inboxBookNames): a hold is a selector on one of them, or on a variable, parameter
// or receiver that is the book.
func inboxHolders(files map[string]*ast.File, fields map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			books := map[string]bool{}
			book := func(e ast.Expr) bool {
				if u, ok := ast.Unparen(e).(*ast.UnaryExpr); ok && u.Op == token.AND {
					e = u.X
				}
				switch x := ast.Unparen(e).(type) {
				case *ast.Ident:
					return books[x.Name]
				case *ast.SelectorExpr:
					return fields[x.Sel.Name] || x.Sel.Name == "Book"
				}
				return false
			}
			params := func(l *ast.FieldList) {
				if l == nil {
					return
				}
				for _, p := range l.List {
					if namesBook(p.Type) || inboxNamesLedger(p.Type) {
						for _, id := range p.Names {
							books[id.Name] = true
						}
					}
				}
			}
			params(fn.Recv)
			params(fn.Type.Params)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.FuncLit:
					params(x.Type.Params)
				case *ast.AssignStmt:
					for i, l := range x.Lhs {
						if id, ok := l.(*ast.Ident); ok && len(x.Rhs) == len(x.Lhs) && book(x.Rhs[i]) {
							books[id.Name] = true
						}
					}
				case *ast.SelectorExpr:
					if inboxHolds[x.Sel.Name] && book(x.X) {
						name := fn.Name.Name
						if fn.Recv != nil && len(fn.Recv.List) == 1 {
							name = strings.TrimPrefix(typeString(fn.Recv.List[0].Type), "*") + "." + name
						}
						out[name] = true
					}
				}
				return true
			})
		}
	}
	return out
}

func typeString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return "*" + typeString(x.X)
	case *ast.Ident:
		return x.Name
	}
	return ""
}

func inboxNamesLedger(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "Book" {
			if id, ok := s.X.(*ast.Ident); ok && id.Name == "ledger" {
				found = true
			}
		}
		return !found
	})
	return found
}

// readInboxHolds reads the list: "<function> <step>" a line, sorted, # for comments.
func readInboxHolds(src string) (map[string]int, error) {
	out, last := map[string]int{}, ""
	for sc := bufio.NewScanner(strings.NewReader(src)); sc.Scan(); {
		line, _, _ := strings.Cut(sc.Text(), "#")
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		name, step, _ := strings.Cut(line, " ")
		n, err := strconv.Atoi(strings.TrimSpace(step))
		switch {
		case err != nil || n < 3 || n > 8:
			return nil, fmt.Errorf("%q: give the step of #43790 (3 to 8) that takes %s away", line, name)
		case name <= last:
			return nil, fmt.Errorf("%s is out of order or listed twice", name)
		}
		out[name], last = n, name
	}
	return out, nil
}

// inboxHoldsAdded are the functions listed now that the list did not have then.
func inboxHoldsAdded(then, now map[string]int) []string {
	var added []string
	for _, name := range slices.Sorted(maps.Keys(now)) {
		if _, ok := then[name]; !ok {
			added = append(added, name)
		}
	}
	return added
}

// inboxHoldMost is how many functions the list had when the ledger left the root. Lower it with the list; never raise it.
const inboxHoldMost = 110

func TestInboxLedgerStaysWithItsOwner(t *testing.T) {
	const fix = "the ledger decides what of an item is kept: call it, or give it the operation (docs/plans/plan-inbox-vertical-slice.md)"
	inboxOwnerFiles(t, "", func(name string, f *ast.File) {
		for _, finding := range inboxLedgerFindings(name, f) {
			t.Errorf("%s, which is package %s's: %s", finding, inboxLedgerDir, fix)
		}
	})
	inboxOwnerFiles(t, inboxLedgerDir, func(name string, f *ast.File) {
		for _, finding := range inboxLedgerOwnFindings(name, f) {
			t.Errorf("%s: %s", finding, "the ledger names no source and no flow, and calls none: a flow asks it, or it asks through a port (ports.go)")
		}
	})
}

func TestInboxHoldsAreListed(t *testing.T) {
	src, err := os.ReadFile(inboxHoldList)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := readInboxHolds(string(src))
	if err != nil {
		t.Fatalf("%s: %v", inboxHoldList, err)
	}
	if len(listed) > inboxHoldMost {
		t.Errorf("%s has %d functions and may have %d: the list only shrinks", inboxHoldList, len(listed), inboxHoldMost)
	}
	if base := domainMergeBase(t); base != "" {
		if was := domainGit(t, "ls-tree", "-r", "--name-only", base, "--", "internal/archguard/"+inboxHoldList); strings.TrimSpace(was) != "" {
			then, err := readInboxHolds(domainGit(t, "show", base+":./internal/archguard/"+inboxHoldList))
			if err != nil {
				t.Fatalf("%s at %s: %v", inboxHoldList, base, err)
			}
			for _, name := range inboxHoldsAdded(then, listed) {
				t.Errorf("%s gains %s, which it lacks at the merge base: the list only shrinks", inboxHoldList, name)
			}
		}
	}
	files := assistantFiles(t, token.NewFileSet())
	fields, _ := inboxBookNames(slices.Collect(maps.Values(files)))
	got := inboxHolders(files, fields)
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, ok := listed[name]; !ok {
			t.Errorf("%s holds the Inbox's items and is not in %s: give the ledger the operation it needs instead", name, inboxHoldList)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		if !got[name] {
			t.Errorf("%s lists %s, which holds the items no more: drop its line and lower inboxHoldMost", inboxHoldList, name)
		}
	}
}

// inboxLedgerForeign are packages the ledger does without: the flows', and those that wait for a model or a machine.
var inboxLedgerForeign = regexp.MustCompile(`/internal/(assistant|assistant/(models|task|taskapp|conversation|inboxtranslate|outbound[a-z]*|knowledge|supervis[a-z]*|triagepace|ownerstyle)(/.*)?|connector[a-z]*|devices|hub|agentexec|node|prompts)$`)

// inboxLedgerWords are the sources, vendors and flows the ledger's own names, texts and comments leave out. The stored
// fields it copies are the record's and are not named here.
var inboxLedgerWords = regexp.MustCompile(`(?i)lark|feishu|gmail|imap|e-?mail|\bmail\b|github|gitlab|slack|wechat|telegram|codex|claude|openai|gemini|` +
	`triag|translat|classif|folder|grouping|ownerstyle|supervis`)

// inboxLedgerOwnFindings lists what a file of the ledger names that a flow or a source owns.
func inboxLedgerOwnFindings(name string, f *ast.File) []string {
	var out []string
	for _, imp := range f.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); inboxLedgerForeign.MatchString(path) {
			out = append(out, inboxLedgerDir+"/"+name+" imports "+path)
		}
	}
	word := func(where, s string) {
		if w := inboxLedgerWords.FindString(s); w != "" {
			out = append(out, fmt.Sprintf("%s/%s says %q in %s", inboxLedgerDir, name, w, where))
		}
	}
	for _, g := range f.Comments {
		word("a comment", g.Text())
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				word("a text", x.Value)
			}
		case *ast.Ident:
			word("the name "+x.Name, x.Name)
		case *ast.TypeSpec:
			st, ok := x.Type.(*ast.StructType)
			if !ok || !x.Name.IsExported() {
				return true
			}
			for _, fl := range st.Fields.List {
				for _, id := range fl.Names {
					if fl.Tag == nil && id.IsExported() { // a tagged one is a stored rule's
						out = append(out, fmt.Sprintf("%s/%s exports the field %s.%s", inboxLedgerDir, name, x.Name.Name, id.Name))
					}
				}
			}
		}
		return true
	})
	return out
}

// inboxLedgerImportAllowed lists the product packages that may import the ledger. The root shell and the ledger
// itself are unrestricted; the later inbox slices (sending, assist, source) and the task bridge call its named
// operations or snapshot queries. Every other package is refused: a subpackage that reaches Hold/Held could mutate
// the items without the root's operation boundary.
func inboxLedgerImportAllowed(rel string) bool {
	rel = filepath.ToSlash(rel)
	// The assistant root package: files directly in internal/assistant, not deeper.
	if strings.HasPrefix(rel, "internal/assistant/") && !strings.Contains(strings.TrimPrefix(rel, "internal/assistant/"), "/") {
		return true
	}
	for _, prefix := range inboxLedgerAllowedPackages {
		if rel == prefix || strings.HasPrefix(rel, prefix+"/") {
			return true
		}
	}
	return false
}

// inboxLedgerAllowedPackages are the packages beyond the root and the ledger that may import the ledger. They may only
// call self-locking named operations and value-snapshot queries (see inboxLedgerHoldEntry); the transitional lock
// entries are reserved for the root shell and the ledger itself.
var inboxLedgerAllowedPackages = []string{
	"internal/assistant/inbox/bulkretry",
	"internal/assistant/inbox/ledger",
	"internal/assistant/inbox/sending",
	"internal/assistant/inbox/assist",
	"internal/assistant/inbox/source",
	"internal/assistant/task/inboxlink",
}

// inboxLedgerHoldEntry reports a method name that takes the items' lock, hands out the held book, or requires the
// caller to already hold it. The root and the ledger itself use these until their flows move; allowed importers must
// not. It matches the transitional names and the Lock*/ *Locked convention the ledger exposes.
func inboxLedgerHoldEntry(name string) bool {
	switch name {
	case "Hold", "TryHold", "Held", "Release", "Lock", "Unlock":
		return true
	}
	return strings.HasPrefix(name, "Lock") || strings.HasSuffix(name, "Locked")
}

// inboxLedgerSubpackageImports reports whether f imports the ledger from a package the boundary does not allow.
func inboxLedgerSubpackageImports(rel string, f *ast.File) bool {
	if inboxLedgerImportAllowed(rel) {
		return false
	}
	for _, imp := range f.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path == inboxLedgerPath {
			return true
		}
	}
	return false
}

// inboxLedgerImportAlias returns the alias the file binds the ledger package to ("ledger" when imported unaliased).
func inboxLedgerImportAlias(f *ast.File) (string, bool) {
	for _, imp := range f.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path == inboxLedgerPath {
			name := "ledger"
			if imp.Name != nil && imp.Name.Name != "" && imp.Name.Name != "_" {
				name = imp.Name.Name
			}
			return name, imp.Name == nil || imp.Name.Name != "_"
		}
	}
	return "", false
}

// inboxLedgerBookVar reports whether e is a variable the file binds to the ledger's Book type or to a holder's Book
// field. It only follows declarations in this file: aliases, parameter passing and reflection are intentionally not
// tracked; the transitional entries disappear with the last root flow.
func inboxLedgerBookVar(f *ast.File, alias string) map[string]bool {
	books := map[string]bool{}
	mark := func(name string) { books[name] = true }
	typeOf := func(e ast.Expr) bool {
		if star, ok := ast.Unparen(e).(*ast.StarExpr); ok {
			e = star.X
		}
		sel, ok := e.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Book" {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && id.Name == alias
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		// Parameters and receivers typed as the ledger Book.
		for _, fl := range []*ast.FieldList{fn.Recv, fn.Type.Params} {
			if fl == nil {
				continue
			}
			for _, p := range fl.List {
				if typeOf(p.Type) {
					for _, id := range p.Names {
						mark(id.Name)
					}
				}
			}
		}
		if fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ValueSpec:
				if typeOf(x.Type) {
					for _, id := range x.Names {
						mark(id.Name)
					}
				}
			case *ast.AssignStmt:
				// x := ledger.New(...)
				for i, rhs := range x.Rhs {
					call, ok := ast.Unparen(rhs).(*ast.CallExpr)
					if !ok || i >= len(x.Lhs) {
						continue
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "New" {
						continue
					}
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == alias {
						if lhs, ok := x.Lhs[i].(*ast.Ident); ok {
							mark(lhs.Name)
						}
					}
				}
			}
			return true
		})
	}
	return books
}

// inboxLedgerHoldCalls reports the hold entries an allowed importing package calls on the ledger's book. The root
// package and the ledger itself are exempt: they own the transitional locks.
func inboxLedgerHoldCalls(rel string, f *ast.File) []string {
	if !inboxLedgerAllowedToUse(rel) {
		return nil
	}
	alias, ok := inboxLedgerImportAlias(f)
	if !ok {
		return nil
	}
	books := inboxLedgerBookVar(f, alias)
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || !inboxLedgerHoldEntry(sel.Sel.Name) {
			return true
		}
		x := ast.Unparen(sel.X)
		if u, ok := x.(*ast.UnaryExpr); ok && u.Op == token.AND {
			x = u.X
		}
		held := false
		switch x := x.(type) {
		case *ast.Ident:
			held = books[x.Name]
		case *ast.SelectorExpr:
			// a holder's Book field, e.g. h.Book.Hold()
			held = x.Sel.Name == "Book"
		}
		if held {
			out = append(out, sel.Sel.Name)
		}
		return true
	})
	slices.Sort(out)
	return slices.Compact(out)
}

// inboxLedgerAllowedToUse says whether rel is an importer allowed to call named operations but not the lock entries:
// every allowed package except the root and the ledger package itself with its subpackages.
func inboxLedgerAllowedToUse(rel string) bool {
	rel = filepath.ToSlash(rel)
	if rel == "internal/assistant/inbox/ledger" || strings.HasPrefix(rel, "internal/assistant/inbox/ledger/") {
		return false
	}
	if strings.HasPrefix(rel, "internal/assistant/") && !strings.Contains(strings.TrimPrefix(rel, "internal/assistant/"), "/") {
		return false
	}
	return inboxLedgerImportAllowed(rel)
}

// TestInboxLedgerStaysOutOfSubpackages keeps packages outside the allowlist from importing the ledger, and keeps
// allowlisted importers from reaching its transitional lock entries. They call self-locking named operations or
// value-snapshot queries instead.
func TestInboxLedgerStaysOutOfSubpackages(t *testing.T) {
	root := filepath.Join(serverDir, "internal")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(serverDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if inboxLedgerSubpackageImports(rel, f) {
			t.Errorf("%s imports %s: only the root shell and %s's named operations may be reached; add the package to the allowlist only after its flow uses operations, not holds", rel, inboxLedgerPath, strings.Join(inboxLedgerAllowedPackages, ", "))
		}
		for _, entry := range inboxLedgerHoldCalls(rel, f) {
			t.Errorf("%s calls ledger entry %s: call a named operation that locks, checks and saves itself, or a value-snapshot query; the transitional hold entries stay in the root and the ledger", rel, entry)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestInboxLedgerComingBackIsFound(t *testing.T) {
	parse := func(name, src string) *ast.File {
		t.Helper()
		f, err := parser.ParseFile(token.NewFileSet(), name, "package p\n"+src, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	for _, tc := range []struct{ name, src, want string }{
		{"inbox_book.go", "type inboxBook struct {\n\t*ledger.Book\n\titems map[string]*InboxItem\n}", "declares inboxBook.items"},
		{"inbox_book.go", "type inboxBook struct { mu sync.Mutex }", "declares inboxBook.mu"},
		{"another.go", "type inboxWrite struct{ it *InboxItem }", "declares the type inboxWrite"},
		{"inbox_ledger_save.go", "func save() {}", "is a file of the ledger"},
		{"inbox_mail.go", "func (b *inboxBook) f(it *InboxItem) { b.Held().Items()[it.ID] = it }", "puts an item among the held items"},
		{"inbox_mail.go", "func (b *inboxBook) f(id string) { delete(b.Held().Items(), id) }", "takes an item from the held items"},
	} {
		if got := inboxLedgerFindings(tc.name, parse(tc.name, tc.src)); !strings.Contains(strings.Join(got, "\n"), tc.want) {
			t.Errorf("%s with %q: found %q, want %q", tc.name, tc.src, got, tc.want)
		}
	}
	if got := inboxLedgerFindings("inbox_book.go", parse("inbox_book.go", "type inboxBook struct {\n\t*ledger.Book\n\tpace triagepace.Book\n}\ntype InboxMute = ledger.InboxMute\n"+
		"func (b *inboxBook) f(id string) { it := b.Held().Items()[id]; it.Read = true; b.Publish(id, it) }")); len(got) != 0 {
		t.Errorf("the book that is left: found %q, want nothing", got)
	}
	for src, want := range map[string][]string{
		"func (s *Service) f() { b := &s.inbox; b.Hold(); defer b.Release(); _ = b.Held().Items() }":               {"Service.f"},
		"func (s *Service) f() { s.inbox.Hold() }":                                                                 {"Service.f"},
		"func (b *inboxBook) f() int { return len(b.Held().Items()) }":                                             {"inboxBook.f"},
		"func f(b *inboxBook) { g(b.Hold, b.Release) }":                                                            {"f"},
		"func f(l *ledger.Book) { l.TryHold() }":                                                                   {"f"},
		"func (s *Service) f() { l := s.inbox.Book; l.HoldSaves() }":                                               {"Service.f"},
		"func (s *Service) f() { go func() { s.inbox.HoldMutes() }() }":                                            {"Service.f"},
		"func (s *Service) f() { defer s.mainConversation().Hold().Release(); _ = s.writerLease.Held() }":          nil,
		"func (s *Service) f() { s.inbox.SaveUndo(nil, nil, nil); s.inbox.SnapshotItemListed(`x`) }":               nil,
		"func f(a *Ask) bool { return a.Held() }\ntype Service struct { inbox inboxBook; writerLease *leaseBook }": nil,
	} {
		file := parse("x.go", src)
		if got := slices.Sorted(maps.Keys(inboxHolders(map[string]*ast.File{"x.go": file}, map[string]bool{"inbox": true}))); !slices.Equal(got, want) {
			t.Errorf("%s: holders %q, want %q", src, got, want)
		}
	}
	for src, want := range map[string]string{
		"Service.a 3\nService.a 4": "listed twice", "Service.b 3\nService.a 3": "out of order", "Service.a": "give the step", "Service.a 9": "give the step",
	} {
		if _, err := readInboxHolds(src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("list %q: %v, want %q", src, err, want)
		}
	}
	if got, err := readInboxHolds("# why\nService.a 3\nService.b 8 # its bridge\n"); err != nil || got["Service.a"] != 3 || got["Service.b"] != 8 {
		t.Errorf("a good list: %v %v", got, err)
	}
	then := map[string]int{"Service.a": 3, "Service.b": 4}
	if got := inboxHoldsAdded(then, map[string]int{"Service.a": 3, "Service.c": 3}); !slices.Equal(got, []string{"Service.c"}) {
		t.Errorf("one gone and one new: %q, want the new one", got)
	}
	if got := inboxHoldsAdded(then, map[string]int{"Service.b": 5}); len(got) != 0 {
		t.Errorf("a shorter list: %q, want nothing", got)
	}
	for src, want := range map[string]string{
		"import \"" + strings.TrimSuffix(inboxLedgerPath, "/inbox/ledger") + "/models\"": "imports ",
		"import \"" + strings.TrimSuffix(inboxLedgerPath, "/inbox/ledger") + "\"":        "imports ",
		"func (b *Book) triageAgain() {}":                                                `says "triag"`,
		"const source = \"lark\"":                                                        `says "lark"`,
		"// after the mail round\nfunc f() {}":                                           `says "mail"`,
		"type Book struct{ Items map[string]int }":                                       "exports the field Book.Items",
	} {
		if got := inboxLedgerOwnFindings("book.go", parse("book.go", src)); !strings.Contains(strings.Join(got, "\n"), want) {
			t.Errorf("ledger with %q: found %q, want %q", src, got, want)
		}
	}
	if got := inboxLedgerOwnFindings("book.go", parse("book.go", "import \""+strings.TrimSuffix(inboxLedgerPath, "ledger")+"record\"\ntype Book struct{ items map[string]*record.InboxItem }\n"+
		"type InboxMute struct{ ID string `json:\"id\"` }")); len(got) != 0 {
		t.Errorf("the ledger's own code: found %q, want nothing", got)
	}
	// The import boundary: the root, the ledger and the later inbox slices/task bridge may import; other packages may
	// not. Allowlisted importers may call named operations only, never the transitional lock entries.
	importFile := parse("x.go", "import \""+inboxLedgerPath+"\"\n")
	for rel, want := range map[string]bool{
		"internal/assistant/inbox_book.go":                false,
		"internal/assistant/inbox/ledger/book.go":         false,
		"internal/assistant/inbox/ledger/ledgertest/x.go": false,
		"internal/assistant/inbox/sending/x.go":           false,
		"internal/assistant/inbox/assist/x.go":            false,
		"internal/assistant/inbox/source/x.go":            false,
		"internal/assistant/inbox/source/sub/x.go":        false,
		"internal/assistant/task/inboxlink/x.go":          false,
		"internal/assistant/inboxread/clone.go":           true,
		"internal/assistant/task/taskapp/x.go":            true,
		"internal/hub/x.go":                               true,
	} {
		if got := inboxLedgerSubpackageImports(rel, importFile); got != want {
			t.Errorf("import boundary for %s: reported %v, want %v", rel, got, want)
		}
	}
	// An allowlisted importer calling Hold/Held/Lock*/ *Locked is reported; a named operation is not.
	for _, tc := range []struct {
		rel  string
		src  string
		want []string
	}{
		{
			rel: "internal/assistant/inbox/sending/x.go",
			src: `import ledger "` + inboxLedgerPath + `"
func f(b *ledger.Book) { b.Hold(); b.Held().Items() }`,
			want: []string{"Held", "Hold"},
		},
		{
			rel: "internal/assistant/task/inboxlink/x.go",
			src: `import "` + inboxLedgerPath + `"
func f(b *ledger.Book) { b.Lock(); defer b.Unlock() }`,
			want: []string{"Lock", "Unlock"},
		},
		{
			rel: "internal/assistant/inbox/assist/x.go",
			src: `import "` + inboxLedgerPath + `"
func f(b *ledger.Book) { b.DoLocked() }`,
			want: []string{"DoLocked"},
		},
		{
			rel: "internal/assistant/inbox/source/x.go",
			src: `import "` + inboxLedgerPath + `"
func f(b *ledger.Book) { _ = b.SavedItems() }`,
			want: nil,
		},
	} {
		file := parse("x.go", tc.src)
		if got := inboxLedgerHoldCalls(tc.rel, file); !slices.Equal(got, tc.want) {
			t.Errorf("hold entries for %s: %v, want %v", tc.rel, got, tc.want)
		}
	}
	// The root and the ledger itself stay exempt even when they call the entries.
	rootSrc := `import "` + inboxLedgerPath + `"
func f(s *Service) { s.inbox.Hold() }`
	if got := inboxLedgerHoldCalls("internal/assistant/inbox_book.go", parse("inbox_book.go", rootSrc)); len(got) != 0 {
		t.Errorf("root must keep the transitional holds: %v", got)
	}
}
