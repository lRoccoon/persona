package archguard

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// assistantHubTestLayerRoots are the two manager hubs whose first-level fixture packages are constrained. A direct
// child counts as a production package only when a non-test .go file sits directly in it; nested packages and
// test-only clusters do not.
var assistantHubTestLayerRoots = []string{"internal/assistant", "internal/hub"}

// allowedAssistantHubProductionFixtures is the closed list of historical first-level production fixture packages.
// Entries may be removed when the package is retired or moved into a domain; new entries are never added. Pure
// *_test.go directories and zero-production integration clusters stay outside this list.
var allowedAssistantHubProductionFixtures = map[string]map[string]string{
	"internal/assistant": {
		"modeleval": "historical model-evaluation package with shared production runners; move reusable helpers into an owning domain testkit",
	},
	"internal/hub": {
		"setuproutestest": "historical setup-route fixture package; move reusable production helpers into an owning domain testkit",
		"tunneltest":      "historical SSH tunnel fixture package; move reusable production helpers into an owning domain testkit",
		"upgradetest":     "historical upgrade drill fixture package; move reusable production helpers into an owning domain testkit",
	},
}

// scanAssistantHubTestLayer finds new first-level production fixture packages under root. A package is a fixture
// when its directory name ends in "test" or any production Go file declares //persona:layer testkit, but only when it
// contains production Go: a directory made exclusively of *_test.go is a black-box test cluster and is always allowed.
func scanAssistantHubTestLayer(tree fs.FS, root string, allowed map[string]string) ([]string, error) {
	entries, err := fs.ReadDir(tree, root)
	if err != nil {
		return nil, err
	}
	var findings []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		child := path.Join(root, name)
		files, err := fs.ReadDir(tree, child)
		if err != nil {
			return nil, err
		}
		hasProductionGo := false
		declaresTestkit := false
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".go") {
				continue
			}
			if strings.HasSuffix(file.Name(), "_test.go") {
				continue
			}
			hasProductionGo = true
			src, err := fs.ReadFile(tree, path.Join(child, file.Name()))
			if err != nil {
				return nil, err
			}
			if declaresTestkitLayer(src) {
				declaresTestkit = true
			}
		}
		if !hasProductionGo {
			continue
		}
		if !strings.HasSuffix(name, "test") && !declaresTestkit {
			continue
		}
		if _, ok := allowed[name]; ok {
			continue
		}
		kind := "name ends in \"test\""
		if declaresTestkit && !strings.HasSuffix(name, "test") {
			kind = "declares //persona:layer testkit"
		}
		findings = append(findings, fmt.Sprintf(
			"RULE assistant-hub-test-layer-flat %s contains production Go and %s, but is not a registered historical exception. "+
				"WHY a flat fixture package under %s grows the first-level surface and couples unrelated tests to the root. "+
				"FIX move the production fixture into a second-level domain package such as %s/<domain>/<pkg>test "+
				"declaring //persona:layer testkit, or into server/internal/testkit/*; keep test-only clusters such as "+
				"internal/hub/swarmhttptest, internal/hub/storeguard and %s/integration/<cluster> free of production .go files "+
				"and they need no exception. See docs/operations/testing.md \"Assistant and Hub test placement and fixture layering\".",
			child, kind, root, root, root))
	}
	slices.Sort(findings)
	return findings, nil
}

func assistantHubAllowlistFinding(root string, added []string) string {
	if len(added) == 0 {
		return ""
	}
	return fmt.Sprintf(
		"RULE assistant-hub-test-layer-allowlist-growth %s was added to the flat fixture allowlist for %s, but was not a "+
			"historical fixture at the merge base; the allowlist may only shrink. WHY exceptions are temporary and must not "+
			"become a way to admit new first-level fixture packages. FIX remove the new exception and move the reusable "+
			"production helpers into %s/<domain>/<pkg>test or server/internal/testkit/*; keep test-only clusters without "+
			"production Go. See docs/operations/testing.md \"Assistant and Hub test placement and fixture layering\".",
		strings.Join(added, ", "), root, root)
}

func TestAssistantHubTestLayerGuard(t *testing.T) {
	tree := os.DirFS(serverDir)
	mergeBase := domainMergeBase(t)
	for _, root := range assistantHubTestLayerRoots {
		t.Run(strings.TrimPrefix(root, "internal/"), func(t *testing.T) {
			allowed := allowedAssistantHubProductionFixtures[root]
			for name, reason := range allowed {
				t.Logf("historical production fixture exception %s/%s: %s", root, name, reason)
			}
			findings, err := scanAssistantHubTestLayer(tree, root, allowed)
			if err != nil {
				t.Fatal(err)
			}
			if mergeBase != "" {
				base := flatTestLayerExceptionsAtBase(t, mergeBase, root)
				t.Logf("flat fixture exceptions under %s at merge base %s: %v", root, mergeBase[:12], slices.Sorted(maps.Keys(base)))
				if finding := assistantHubAllowlistFinding(root, addedTestLayerExceptions(allowed, base, true)); finding != "" {
					findings = append(findings, finding)
				}
			}
			for _, finding := range findings {
				t.Error(guardDiagnostic(t.Name(), finding, ""))
			}
		})
	}
}

func TestAssistantHubTestLayerGuardPlanted(t *testing.T) {
	tree := fstest.MapFS{
		// The registered historical exceptions.
		"internal/assistant/modeleval/runner.go": {Data: []byte("//persona:layer testkit\npackage modeleval\n")},
		"internal/hub/setuproutestest/routes.go": {Data: []byte("package setuproutestest\n")},
		"internal/hub/tunneltest/tunneltest.go":  {Data: []byte("//persona:layer testkit\npackage tunneltest\n")},
		"internal/hub/upgradetest/drill.go":      {Data: []byte("package upgradetest\n")},
		// An ordinary production domain package is not made a testkit by a declaration in its _test.go file.
		"internal/hub/push/push.go":      {Data: []byte("package push\n")},
		"internal/hub/push/push_test.go": {Data: []byte("//persona:layer testkit\npackage push_test\n")},
		// Pure test clusters, including nested integration suites, are always allowed.
		"internal/hub/swarmhttptest/http_test.go":          {Data: []byte("package swarmhttptest_test\n")},
		"internal/hub/storeguard/store_test.go":            {Data: []byte("package storeguard_test\n")},
		"internal/hub/integration/cluster/cluster_test.go": {Data: []byte("package cluster_test\n")},
		"internal/assistant/memory/integration/kb_test.go": {Data: []byte("package integration_test\n")},
	}
	for _, root := range assistantHubTestLayerRoots {
		findings, err := scanAssistantHubTestLayer(tree, root, allowedAssistantHubProductionFixtures[root])
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 0 {
			t.Fatalf("allowed %s tree produced findings: %v", root, findings)
		}
	}

	tree["internal/assistant/newfixturetest/fixture.go"] = &fstest.MapFile{Data: []byte("package newfixturetest\n")}
	findings, err := scanAssistantHubTestLayer(tree, "internal/assistant", allowedAssistantHubProductionFixtures["internal/assistant"])
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || !strings.Contains(findings[0], "internal/assistant/newfixturetest") {
		t.Fatalf("new *test production package findings = %v", findings)
	}
	for _, want := range []string{"FIX ", "internal/assistant/<domain>/<pkg>test", "server/internal/testkit/*",
		"internal/assistant/integration/<cluster>", "docs/operations/testing.md"} {
		if !strings.Contains(findings[0], want) {
			t.Errorf("finding lacks %q: %s", want, findings[0])
		}
	}

	delete(tree, "internal/assistant/newfixturetest/fixture.go")
	tree["internal/hub/domainfixture/doc.go"] = &fstest.MapFile{
		Data: []byte("//persona:layer testkit\n// Package domainfixture holds a fixture.\npackage domainfixture\n"),
	}
	findings, err = scanAssistantHubTestLayer(tree, "internal/hub", allowedAssistantHubProductionFixtures["internal/hub"])
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || !strings.Contains(findings[0], "declares //persona:layer testkit") {
		t.Fatalf("new testkit-layer production package findings = %v", findings)
	}

	// Removing the production file turns the same directory into an allowed pure test cluster.
	tree["internal/hub/domainfixture/doc_test.go"] = &fstest.MapFile{Data: []byte("package domainfixture\n")}
	delete(tree, "internal/hub/domainfixture/doc.go")
	findings, err = scanAssistantHubTestLayer(tree, "internal/hub", allowedAssistantHubProductionFixtures["internal/hub"])
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("test-only directory was rejected: %v", findings)
	}

	baseExceptions := map[string]bool{"tunneltest": true}
	grown := map[string]string{"tunneltest": "historical", "newfixturetest": "new"}
	if finding := assistantHubAllowlistFinding("internal/hub", addedTestLayerExceptions(grown, baseExceptions, true)); finding == "" ||
		!strings.Contains(finding, "newfixturetest") || !strings.Contains(finding, "may only shrink") {
		t.Fatalf("allowlist growth finding = %q", finding)
	}
	for _, allowed := range []map[string]string{
		{"tunneltest": "historical"},
		{}, // the historical exception was retired: the list shrank.
	} {
		added := addedTestLayerExceptions(allowed, baseExceptions, true)
		if finding := assistantHubAllowlistFinding("internal/hub", added); finding != "" {
			t.Fatalf("shrinking allowlist %v produced finding: %s", allowed, finding)
		}
	}
}

// assistantHubExportTestLineLimit is the hard total ceiling for each root package's white-box export helpers. Such
// files expose unexported internals to tests; they must stay a small compatibility surface rather than become a
// second backdoor package.
const assistantHubExportTestLineLimit = 150

func assistantHubExportTestFinding(root string, total int, names []string) string {
	if total <= assistantHubExportTestLineLimit {
		return ""
	}
	return fmt.Sprintf(
		"RULE assistant-hub-export-test-lines %s export_test.go plus export_*_test.go total %d lines, above the hard limit %d: %s. "+
			"WHY the root's white-box export surface must not grow into a second test-only API. "+
			"FIX move helpers to the consuming domain's testkit file or a second-level //persona:layer testkit package, and expose "+
			"cross-package diagnostic state as a production read-only snapshot or typed RPC instead. "+
			"See docs/operations/testing.md \"Assistant and Hub test placement and fixture layering\".",
		root, total, assistantHubExportTestLineLimit, strings.Join(names, ", "))
}

func TestAssistantHubExportTestLineLimit(t *testing.T) {
	tree := os.DirFS(serverDir)
	for _, root := range assistantHubTestLayerRoots {
		t.Run(strings.TrimPrefix(root, "internal/"), func(t *testing.T) {
			total, names, err := scanExportTestLines(tree, root)
			if err != nil {
				t.Fatal(err)
			}
			if finding := assistantHubExportTestFinding(root, total, names); finding != "" {
				t.Error(guardDiagnostic(t.Name(), finding, ""))
			}
		})
	}
}

func TestAssistantHubExportTestLineLimitPlanted(t *testing.T) {
	lines := func(n int) []byte { return []byte(strings.Repeat("// export helper\n", n)) }
	tree := fstest.MapFS{
		"internal/assistant/export_test.go":    {Data: lines(100)},
		"internal/assistant/export_kb_test.go": {Data: lines(50)},
		"internal/assistant/exports_test.go":   {Data: lines(1000)}, // not the export_* pattern
		"internal/assistant/export_helper.go":  {Data: lines(1000)}, // production file, not a test export
		"internal/assistant/kb/export_test.go": {Data: lines(1000)}, // nested package, not the root
		"internal/hub/export_test.go":          {Data: lines(150)},
	}
	total, names, err := scanExportTestLines(tree, "internal/assistant")
	if err != nil {
		t.Fatal(err)
	}
	if total != 150 {
		t.Fatalf("assistant total = %d, want 150; files %v", total, names)
	}
	if finding := assistantHubExportTestFinding("internal/assistant", total, names); finding != "" {
		t.Fatalf("exactly 150 lines must pass: %s", finding)
	}
	total, _, err = scanExportTestLines(tree, "internal/hub")
	if err != nil {
		t.Fatal(err)
	}
	if finding := assistantHubExportTestFinding("internal/hub", total, nil); finding != "" {
		t.Fatalf("exactly 150 hub lines must pass: %s", finding)
	}

	tree["internal/assistant/export_kb_test.go"] = &fstest.MapFile{Data: lines(51)}
	total, names, err = scanExportTestLines(tree, "internal/assistant")
	if err != nil {
		t.Fatal(err)
	}
	finding := assistantHubExportTestFinding("internal/assistant", total, names)
	if total != 151 || finding == "" {
		t.Fatalf("151 lines: total=%d finding=%q", total, finding)
	}
	for _, want := range []string{"internal/assistant", "151", "150", "export_test.go (100 lines)",
		"export_kb_test.go (51 lines)", "FIX ", "docs/operations/testing.md"} {
		if !strings.Contains(finding, want) {
			t.Errorf("finding lacks %q: %s", want, finding)
		}
	}
}
