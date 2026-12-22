package archguard

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// assistant_hub_globals.txt locks the root-package seams that parallel test extraction keeps growing:
//   - hub_fields counts every declared field of the single top-level Hub struct, with the same rule as node_fields;
//   - hub_mutable_globals and assistant_mutable_globals count non-test top-level var names in internal/hub and
//     internal/assistant. The AST rule is exactly the node_globals one: constants do not count, and a single-name
//     var is read-only only for regexp.MustCompile, errors.New and sync.Pool values (a zero sync.Pool declaration
//     included); every other package var counts because Go does not enforce that it stays read-only.
//   - assistant_testkit_lines is the raw total of the assistant root's helper-only testkit_*_test.go files, using
//     isRootSizeTestkitHelper: no top-level Test/Benchmark/Fuzz/Example function. The assistant Service fields are
//     already locked by assistant_root.txt and are deliberately not counted here.
//
// Build tags are ignored for the global counts: the AST sees every root source file. The testkit total is raw too,
// build header included, because it measures the helper files' bulk.
var assistantHubGlobalsKeys = []string{
	"hub_fields",
	"hub_mutable_globals",
	"assistant_mutable_globals",
	"assistant_testkit_lines",
}

const assistantHubGlobalsBaseline = "assistant_hub_globals.txt"

func countAssistantHubGlobals(hubFiles, assistantFiles map[string][]byte) (map[string]int, []string) {
	counts := map[string]int{}
	hubCounts, problems := countPackageRootGlobals(hubFiles, "Hub", "hub_fields", "hub_mutable_globals")
	for key, value := range hubCounts {
		counts[key] = value
	}
	assistantCounts, assistantProblems := countPackageRootGlobals(assistantFiles, "", "", "assistant_mutable_globals")
	problems = append(problems, assistantProblems...)
	for key, value := range assistantCounts {
		counts[key] = value
	}
	for name, src := range assistantFiles {
		if isRootSizeTestkitHelper(name, src) {
			counts["assistant_testkit_lines"] += countGoSourceLines(src)
		}
	}
	return counts, problems
}

// assistantHubGlobalsProblems applies the baseline and merge-base ceilings. When the merge-base has no baseline
// file yet (the change that introduces this ratchet), baseLimits is nil and every key is still held to its actual
// merge-base count; from the next change onward baseLimits is present and a baseline cannot rise either, exactly
// as in root_size_test.go.
func assistantHubGlobalsProblems(counts, limits, baseCounts, baseLimits map[string]int) []string {
	var problems []string
	for _, key := range assistantHubGlobalsKeys {
		limit := limits[key]
		baseLimit, governedAtBase := baseLimits[key]
		if baseLimits != nil && governedAtBase && limit > baseLimit {
			problems = append(problems, fmt.Sprintf("%s baseline rose from %d to %d", key, baseLimit, limit))
		}
		if baseCounts != nil && (baseLimits == nil || governedAtBase) {
			limit = min(limit, baseCounts[key])
		}
		if counts[key] > limit {
			problems = append(problems, fmt.Sprintf("%s is %d, above its baseline %d", key, counts[key], limit))
		}
	}
	return problems
}

func TestAssistantHubGlobalsOnlyShrinks(t *testing.T) {
	hubFiles := readRootGoFiles(t, filepath.Join(serverDir, "internal", "hub"))
	assistantFiles := readRootGoFiles(t, filepath.Join(serverDir, "internal", "assistant"))
	counts, problems := countAssistantHubGlobals(hubFiles, assistantFiles)
	if len(problems) != 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	text := readTestdata(t, assistantHubGlobalsBaseline)
	limits, problems := parseRootBaseline(assistantHubGlobalsBaseline, text, assistantHubGlobalsKeys)
	if len(problems) != 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	if os.Getenv("ASSISTANT_HUB_GLOBALS_UPDATE") != "" {
		text = lowerRootCounts(text, counts)
		if err := os.WriteFile(filepath.Join("testdata", assistantHubGlobalsBaseline), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		limits, problems = parseRootBaseline(assistantHubGlobalsBaseline, text, assistantHubGlobalsKeys)
		if len(problems) != 0 {
			t.Fatal(strings.Join(problems, "; "))
		}
	}
	var baseCounts, baseLimits map[string]int
	if mergeBase := domainMergeBase(t); mergeBase != "" {
		baseHub := rootFilesAt(t, mergeBase, "internal/hub", maps.Clone(hubFiles))
		baseAssistant := rootFilesAt(t, mergeBase, "internal/assistant", maps.Clone(assistantFiles))
		var baseProblems []string
		baseCounts, baseProblems = countAssistantHubGlobals(baseHub, baseAssistant)
		if len(baseProblems) != 0 {
			t.Fatalf("the merge-base assistant/hub root packages: %s", strings.Join(baseProblems, "; "))
		}
		if before, ok := testdataAtBase(t, mergeBase, assistantHubGlobalsBaseline); ok {
			baseLimits, problems = parseRootBaseline(assistantHubGlobalsBaseline, before, assistantHubGlobalsKeys)
			if len(problems) != 0 {
				t.Fatal(strings.Join(problems, "; "))
			}
		}
	}
	t.Logf("assistant/hub roots: %v", counts)
	for _, problem := range assistantHubGlobalsProblems(counts, limits, baseCounts, baseLimits) {
		t.Error(guardDiagnostic(t.Name(), "RULE assistant-hub-globals-only-shrinks "+problem,
			"Reuse an existing field or pass the dependency through the call; move test helpers into their owning domain"))
	}
}

func TestPlantedAssistantHubGlobalsGrowth(t *testing.T) {
	hubFiles := map[string][]byte{
		"hub.go": []byte(`package hub

import (
	"errors"
	"regexp"
	"sync"
)

type Hub struct {
	a, b int
	embedded
}

var expression = regexp.MustCompile("x")
var errExample = errors.New("x")
var pool = &sync.Pool{}
var zeroPool sync.Pool
var mutable int
var first, second string
var _ = errors.New("blank")
`),
	}
	assistantFiles := map[string][]byte{
		"service.go": []byte(`package assistant

var helper = errors.New("x")
var mutable int
`),
		"testkit_fake_test.go":     []byte("package assistant\n\nfunc sharedHelper() {}\n"),
		"testkit_withtest_test.go": []byte("package assistant\n\nfunc TestHidden(t *testing.T) {}\n"),
		"helpers_test.go":          []byte("package assistant\n\nfunc ordinaryHelper() {}\n"),
	}
	counts, problems := countAssistantHubGlobals(hubFiles, assistantFiles)
	if len(problems) != 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	if counts["hub_fields"] != 3 || counts["hub_mutable_globals"] != 3 ||
		counts["assistant_mutable_globals"] != 1 || counts["assistant_testkit_lines"] != 3 {
		t.Fatalf("unexpected planted counts: %v", counts)
	}
	// First introduction: no merge-base baseline, but the base counts still cap every key.
	if problems := assistantHubGlobalsProblems(counts, counts, counts, nil); len(problems) != 0 {
		t.Fatalf("equal counts without a base baseline failed: %v", problems)
	}
	for _, key := range assistantHubGlobalsKeys {
		higher := maps.Clone(counts)
		higher[key]++
		for _, problems := range [][]string{
			assistantHubGlobalsProblems(higher, counts, nil, nil),
			assistantHubGlobalsProblems(higher, higher, counts, higher),
			assistantHubGlobalsProblems(counts, higher, counts, counts),
			assistantHubGlobalsProblems(higher, counts, counts, nil),
		} {
			if len(problems) != 1 || !strings.HasPrefix(problems[0], key+" ") {
				t.Errorf("expected only %s to fail, got %q", key, problems)
			}
		}
	}
}
