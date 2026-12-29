//go:build darwin

package node

// TestIMessagePackageAnswersLikeTheBuiltin is the Mac run (V2) harness for the #16271 iMessage provider hand-off
// (slice T16271-9). It starts the REAL official imessage package's darwin node program through this node's own plugin
// host — the same put/start path the manager uses, with extension.NodePackage repacking the registry tarball for this
// Mac's platform — and calls the wire-reachable reader cases of the T16271-2 parity list through plugin.node.call
// {id: imessage} with the exact golden parameters. It then stops the package with plugin.node.sync and calls the
// built-in reader (localConnector, which reaches the imessage module linked into this test binary) on the SAME
// synthetic home, comparing the decoded JSON of each pair and the code/message of each error pair.
//
// The two T16271-2 connector.list cases share the exact params {} and differ only in the mac dispatch argument the
// parity writer used: list_mac (mac=true, one imessage row) and list_not_mac (mac=false, an empty connector list).
// On a darwin run both live programs derive mac from runtime.GOOS, so this harness reproduces list_mac package-vs-
// built-in over the wire with params {}. list_not_mac is the non-Mac deployment shape and is not wire-reachable from
// the shipped darwin package; its parity is held by TestIMessageParityListCaseContract (this package, through the
// node port on non-darwin hosts), the imessage module's TestLocalConnectorsOnlyOnAMac and the official package's
// golden replay TestParityReaderGoldens/list_not_mac in nwverse/persona-extensions.
//
// The test is opt-in and skips unless both variables are set:
//
//	PERSONA_IMESSAGE_PACKAGE  path to the official imessage package .tar.gz downloaded from the official registry
//	PERSONA_IMESSAGE_HOME     a copy of server/extensions/imessage/reader/testdata/home (the synthetic Mac home)
//
// It needs no Xcode, hub or database; macOS ships /usr/bin/sqlite3, which the reader uses read-only. Cross-compile
// from Linux and run the binary on the Mac:
//
//	cd server
//	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go test -c -o /tmp/node-darwin-arm64.test ./internal/node
//	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go test -c -o /tmp/node-darwin-amd64.test ./internal/node
//	# on the Mac (arm64):
//	PERSONA_IMESSAGE_PACKAGE=/path/to/imessage-<version>.tar.gz \
//	PERSONA_IMESSAGE_HOME=/path/to/the-home-copy \
//	  ./node-darwin-arm64.test -test.run TestIMessagePackageAnswersLikeTheBuiltin -test.v
//
// The optional real-home privacy verdict runs only when PERSONA_IMESSAGE_REAL_HOME_STATUS=1. It calls only
// connector.list with params {} on the user's real home and logs only the closed-set status words (never a guide
// line, the PERSONA_NODE_PRIVACY_PROGRAM path, a name or a number). The privacy-program value is asserted present in
// the started process's host spec but its concrete value is never logged; the real-home decoder is redacting and
// never formats raw list JSON; the re-executed built-in child writes only its status word and its output is not
// relayed. This harness never reads message content from a real home: every parity case runs against the synthetic
// fixture home, and the optional step is status-only.
//
// The binary must be the plain build: with -tags persona_without_imessage or persona_core_only the built-in reader is
// not linked and the test skips (there is then no built-in answer to compare).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
	_ "github.com/nwverse/persona/server/internal/modules/all/node" // wire the built-in imessage reader, as the node composition root does
	"github.com/nwverse/persona/server/internal/node/imessageport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	imessagePackageEnv      = "PERSONA_IMESSAGE_PACKAGE"
	imessageHomeEnv         = "PERSONA_IMESSAGE_HOME"
	imessageRealStatusEnv   = "PERSONA_IMESSAGE_REAL_HOME_STATUS"
	imessageRealChildEnv    = "PERSONA_IMESSAGE_REAL_CHILD"
	imessageRealHomeEnv     = "PERSONA_IMESSAGE_REAL_HOME"
	imessageRealChildOutEnv = "PERSONA_IMESSAGE_REAL_CHILD_OUT"

	// imessageMissingChatID is the no_chat case of the T16271-2 reader list.
	imessageMissingChatID = "imessage-ffffffffffff"
)

// imessageParityQueries are the query strings used by the imessage module's search tests
// (changes_test.go TestSearch and TestSearchDoesNotMatchMaskedCodeDigits), run with the parity writer's
// {limit 20, days 36500, keep contacts} parameters. The last three exercise the multi-chat fixture's strings;
// against the standard synthetic home they simply answer empty on both sides.
var imessageParityQueries = []string{
	"周五",
	"验证码",
	"EXAMPLE.COM",
	"示例",
	" ",
	"123456",
	"1234",
	"654321",
	"482913",
	"verification code",
}

type imessageCase struct {
	name   string
	method string
	params json.RawMessage
}

type imessageCaseResult struct {
	raw json.RawMessage // the package's decoded answer payload
	err error           // the package's RPC error, if any
}

// imessageParity records the package phase's cases and answers so the built-in phase can replay the identical
// requests after the package is stopped.
type imessageParity struct {
	t       *testing.T
	n       *Node
	prog    proto.PluginNodeProgram
	pkg     []byte
	start   proto.PluginNodeStart
	cases   []imessageCase
	results map[string]imessageCaseResult
}

// TestIMessagePackageAnswersLikeTheBuiltin runs the opt-in Mac parity harness described in the file comment.
func TestIMessagePackageAnswersLikeTheBuiltin(t *testing.T) {
	pkgPath := os.Getenv(imessagePackageEnv)
	home := os.Getenv(imessageHomeEnv)
	if pkgPath == "" || home == "" {
		t.Skipf("opt-in Mac parity harness: set %s to the official imessage package .tar.gz and %s to a copy of "+
			"server/extensions/imessage/reader/testdata/home, cross-compile this package for darwin and run the test "+
			"binary on a Mac (see the comment at the top of this file)", imessagePackageEnv, imessageHomeEnv)
	}
	if imessageport.Serve(nodeModules()) == nil {
		t.Skip("the built-in imessage reader is not linked into this test binary (build without -tags " +
			"persona_without_imessage/persona_core_only, or with the imessage module switched off); there is no " +
			"built-in answer to compare the package against")
	}

	// Capture the real home before the test overrides HOME for the synthetic parity run; the optional real-home step
	// uses it.
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("resolve the real home: %v", err)
	}
	// The synthetic home is fixed for the whole parity run. Set it before the built-in reader's once-per-process
	// home is computed and before any package process starts: HOME is in the plugin host's clean PassEnv, so the
	// package child reads the same synthetic home.
	t.Setenv("HOME", home)

	platform := runtime.GOOS + "-" + runtime.GOARCH // darwin-arm64 or darwin-amd64 on the Mac running this binary
	root := unpackIMessagePackage(t, pkgPath)
	manifest := loadIMessageManifest(t, root)
	if manifest.ID != imessagewire.ID {
		t.Fatalf("package manifest id %q, want %q", manifest.ID, imessagewire.ID)
	}
	if manifest.NodeProgram() == nil {
		t.Fatalf("package %s %s declares no node program", manifest.ID, manifest.Version)
	}
	command, ok := manifest.Node.Command.For(platform)
	if !ok {
		t.Fatalf("package %s %s has no node command for platform %s", manifest.ID, manifest.Version, platform)
	}

	// Repack the unpacked registry package into this platform's node package with the same function the manager's
	// node sync uses (extmgr.startExtensionNode → extension.NodePackageFile → extension.NodePackage).
	var pkgBuf bytes.Buffer
	if err := extension.NodePackage(manifest, root, platform, &pkgBuf); err != nil {
		t.Fatalf("build the %s node package: %v", platform, err)
	}
	pkgBytes := pkgBuf.Bytes()
	digest := sha256.Sum256(pkgBytes)
	prog := proto.PluginNodeProgram{
		ID:      imessagewire.ID,
		Version: manifest.Version,
		Digest:  hex.EncodeToString(digest[:]),
	}

	n, _ := pluginTestNode(t)
	t.Cleanup(func() {
		_, _ = pluginCall(t, n, "plugin.node.stop", map[string]string{"id": imessagewire.ID})
	})
	if err := put(t, n, prog, pkgBytes); err != nil {
		t.Fatalf("install the package through plugin.node.put: %v", err)
	}

	// Mirror the manager's start request for the selected Mac, including the
	// configuration the reader receives at initialization.
	start := startParams(manifest.Version, "")
	start.ID = imessagewire.ID
	start.Name = manifest.Name
	start.Command = command
	start.Args = manifest.Node.Args
	if len(start.Args) == 0 {
		start.Args = []string{"node"}
	}
	start.Env = manifest.Node.Env
	start.RPC = manifest.Node.SpeaksRPC()
	if keep := manifest.Node.KeepRunning; keep != "" {
		start.Keep = keep
	}
	initPayload, err := json.Marshal(extension.InitializeParams{
		Extension: extension.ExtensionInfo{ID: imessagewire.ID, Version: manifest.Version},
		Config:    json.RawMessage(`{"machines":["mac"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	start.Init = proto.PluginNodeInitPayload(initPayload)

	startRes, err := pluginCall(t, n, "plugin.node.start", start)
	if err != nil {
		t.Fatalf("start the imessage package: %v", err)
	}
	state, ok := startRes.(proto.PluginNodeState)
	if !ok || state.State != "running" {
		t.Fatalf("imessage package start state: %+v (call error: %v)", startRes, err)
	}

	// The node appends PERSONA_NODE_PRIVACY_PROGRAM to the spawned program's environment from the same process-level
	// attribution Builtins.Privacy reports (privacy_env.go). The value is asserted present here; the package's own
	// no_permission guide in the optional real-home run is the end-to-end receipt that it reached the child.
	privacyProgram := nodePrivacyValues().program
	if privacyProgram == "" {
		t.Fatal("the node privacy attribution has no non-empty PROGRAM value")
	}
	// Log presence only: the value is the concrete privacy-program path (the node executable or the LaunchAgent
	// program TCC attributes the grant to), which is machine-specific and must not appear in test logs or PR evidence.
	t.Log("the node privacy attribution used for the package environment is non-empty")

	h := &imessageParity{t: t, n: n, prog: prog, pkg: pkgBytes, start: start, results: map[string]imessageCaseResult{}}

	// Package phase: every wire-reachable T16271-2 reader case while the real package runs under id imessage.
	// The two list cases share the exact golden params {}; on this darwin run only list_mac (mac=true) is
	// wire-reachable, so register it under its canonical name with the exact params. list_not_mac (mac=false,
	// empty list) cannot be produced by a darwin program over the wire; its parity is guarded by
	// TestIMessageParityListCaseContract and the side-specific golden/unit tests named in the file comment.
	for _, lc := range imessageParityListCases {
		if lc.Mac {
			h.recordPackage(lc.Name, imessagewire.MethodList, lc.Params)
		}
	}
	h.recordPackage("chats_all", "connector.chats", map[string]any{"id": imessagewire.ID, "limit": 50})
	var chatsAll struct {
		Chats []struct {
			ID string `json:"id"`
		} `json:"chats"`
	}
	if h.results["chats_all"].err != nil {
		t.Fatalf("package chats_all failed: %v", h.results["chats_all"].err)
	}
	if err := json.Unmarshal(h.results["chats_all"].raw, &chatsAll); err != nil {
		t.Fatalf("decode package chats_all %s: %v", h.results["chats_all"].raw, err)
	}
	var chatIDs []string
	for _, c := range chatsAll.Chats {
		chatIDs = append(chatIDs, c.ID)
	}
	if len(chatIDs) == 0 {
		t.Fatal("chats_all returned no conversations on the synthetic home")
	}

	h.recordPackage("chats_small", "connector.chats", map[string]any{"id": imessagewire.ID, "limit": 2})
	var chatsSmall struct {
		Before string `json:"before"`
	}
	if h.results["chats_small"].err == nil {
		_ = json.Unmarshal(h.results["chats_small"].raw, &chatsSmall)
	}
	h.recordPackage("chats_small_next", "connector.chats", map[string]any{
		"id": imessagewire.ID, "limit": 2, "before": chatsSmall.Before,
	})
	h.recordPackage("chats_contacts", "connector.chats", map[string]any{
		"id": imessagewire.ID, "limit": 50, "keep": "contacts",
	})

	// One older pair per conversation of chats_all: the app view (no keep) and the Persona view (keep=contacts).
	for _, id := range chatIDs {
		h.recordPackage("older_"+id, "connector.older", map[string]any{
			"id": imessagewire.ID, "chat": id, "limit": 200,
		})
		h.recordPackage("older_contacts_"+id, "connector.older", map[string]any{
			"id": imessagewire.ID, "chat": id, "limit": 200, "keep": "contacts",
		})
	}

	h.recordPackage("changes_first", "connector.changes", map[string]any{
		"id": imessagewire.ID, "cursor": "", "limit": 300, "days": 36500, "keep": "contacts",
	})
	h.recordPackage("changes_small", "connector.changes", map[string]any{
		"id": imessagewire.ID, "cursor": "", "limit": 3, "days": 36500, "keep": "contacts",
	})
	var changesSmall struct {
		Next string `json:"next"`
	}
	if h.results["changes_small"].err == nil {
		_ = json.Unmarshal(h.results["changes_small"].raw, &changesSmall)
	}
	h.recordPackage("changes_small_next", "connector.changes", map[string]any{
		"id": imessagewire.ID, "cursor": changesSmall.Next, "limit": 3, "days": 36500, "keep": "contacts",
	})

	for i, query := range imessageParityQueries {
		h.recordPackage(fmt.Sprintf("search_%02d", i), "connector.search", map[string]any{
			"id": imessagewire.ID, "query": query, "limit": 20, "days": 36500, "keep": "contacts",
		})
	}

	// The coded and plain error cases of the T16271-2 list.
	h.recordPackage("err_no_chat", "connector.older", map[string]any{
		"id": imessagewire.ID, "chat": imessageMissingChatID, "limit": 200,
	})
	h.recordPackage("err_unknown_method", "connector.nope", map[string]any{"id": imessagewire.ID})
	h.recordPackage("err_other_id", "connector.chats", map[string]any{"id": "other", "limit": 50})

	// Stop the package with the same empty sync the manager sends when the id is no longer installed; the hand-off
	// resolver now answers from the built-in reader in this process.
	if _, err := pluginCall(t, n, "plugin.node.sync", proto.PluginNodeSync{
		Programs:  []proto.PluginNodeProgram{},
		Installed: []string{},
	}); err != nil {
		t.Fatalf("plugin.node.sync without the package: %v", err)
	}

	// Built-in phase: replay the identical requests through localConnector on the same synthetic home and compare.
	for _, c := range h.cases {
		builtinRes, builtinErr := localConnector(context.Background(), c.method, c.params)
		h.compare(c.name, c.method, builtinRes, builtinErr)
	}

	// Optional, explicitly requested real-home privacy verdict: status-only, never content.
	if os.Getenv(imessageRealStatusEnv) == "1" {
		runIMessageRealHomeStatus(t, h, realHome, privacyProgram)
	}
}

// recordPackage runs one case against the running package and stores the answer and the exact request for replay.
func (h *imessageParity) recordPackage(name, method string, params any) {
	h.t.Helper()
	rawParams, err := json.Marshal(params)
	if err != nil {
		h.t.Fatalf("%s: marshal params: %v", name, err)
	}
	raw, callErr := handoffCall(h.t, h.n, method, json.RawMessage(rawParams))
	h.cases = append(h.cases, imessageCase{name: name, method: method, params: rawParams})
	h.results[name] = imessageCaseResult{raw: raw, err: callErr}
}

// compare pairs the package result with the built-in result: successes compare as decoded JSON values (key order and
// whitespace irrelevant); errors compare code and message.
func (h *imessageParity) compare(name, method string, builtin any, builtinErr error) {
	h.t.Helper()
	pkg := h.results[name]
	if (pkg.err == nil) != (builtinErr == nil) {
		h.t.Fatalf("%s (%s): error presence differs — package: %v; built-in: %v", name, method, pkg.err, builtinErr)
	}
	if pkg.err != nil {
		pkgCode, pkgMessage := imessageErrorCodeMessage(pkg.err)
		builtinCode, builtinMessage := imessageErrorCodeMessage(builtinErr)
		if pkgCode != builtinCode || pkgMessage != builtinMessage {
			h.t.Fatalf("%s (%s): error differs — package code=%q message=%q; built-in code=%q message=%q",
				name, method, pkgCode, pkgMessage, builtinCode, builtinMessage)
		}
		h.t.Logf("case %-28s error code=%q message=%q matches", name, pkgCode, pkgMessage)
		return
	}

	var pkgValue, builtinValue any
	if err := json.Unmarshal(pkg.raw, &pkgValue); err != nil {
		h.t.Fatalf("%s: decode package answer %s: %v", name, pkg.raw, err)
	}
	builtinJSON, err := json.Marshal(builtin)
	if err != nil {
		h.t.Fatalf("%s: marshal built-in answer: %v", name, err)
	}
	if err := json.Unmarshal(builtinJSON, &builtinValue); err != nil {
		h.t.Fatalf("%s: decode built-in answer %s: %v", name, builtinJSON, err)
	}
	if !reflect.DeepEqual(pkgValue, builtinValue) {
		h.t.Fatalf("%s (%s): answers differ\npackage:\n%s\nbuilt-in:\n%s",
			name, method, indentIMessageJSON(pkg.raw), indentIMessageJSON(builtinJSON))
	}
	h.t.Logf("case %-28s answers equal", name)
}

// imessageErrorCodeMessage normalizes an error from either side to its RPC code and message. The package's RPC errors
// decode as *rpc.Error; a plain reader error (for example the blank-query validation) round-trips with an empty code.
func imessageErrorCodeMessage(err error) (code, message string) {
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		return rpcErr.Code, rpcErr.Message
	}
	if err != nil {
		return "", err.Error()
	}
	return "", ""
}

func indentIMessageJSON(b []byte) string {
	var buf bytes.Buffer
	if err := json.Indent(&buf, b, "", "  "); err != nil {
		return string(b)
	}
	return buf.String()
}

// unpackIMessagePackage unpacks the downloaded registry tarball into a fresh temp directory and returns the directory
// that contains the manifest (the archive may have a single top-level directory).
func unpackIMessagePackage(t *testing.T, pkgPath string) string {
	t.Helper()
	fi, err := os.Stat(pkgPath)
	if err != nil || fi.IsDir() {
		t.Fatalf("%s %q is not a readable package file: %v", imessagePackageEnv, pkgPath, err)
	}
	dir := filepath.Join(t.TempDir(), "package")
	if err := extension.UnpackNodePackage(pkgPath, dir); err != nil {
		t.Fatalf("unpack the package %s: %v", pkgPath, err)
	}
	return imessageManifestRoot(t, dir)
}

func imessageManifestRoot(t *testing.T, dir string) string {
	t.Helper()
	if imessageHasManifest(dir) {
		return dir
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 1 && entries[0].IsDir() && imessageHasManifest(filepath.Join(dir, entries[0].Name())) {
		return filepath.Join(dir, entries[0].Name())
	}
	t.Fatalf("the package has no %s (or legacy %s) at its root or in its single top-level directory",
		extension.ManifestFile, extension.LegacyManifestFile)
	return ""
}

func imessageHasManifest(dir string) bool {
	for _, name := range []string{extension.ManifestFile, extension.LegacyManifestFile} {
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && !fi.IsDir() {
			return true
		}
	}
	return false
}

func loadIMessageManifest(t *testing.T, root string) *extension.Manifest {
	t.Helper()
	data, err := os.ReadFile(extension.ManifestPath(root))
	if err != nil {
		data, err = os.ReadFile(filepath.Join(root, extension.LegacyManifestFile))
		if err != nil {
			t.Fatalf("read the package manifest in %s: %v", root, err)
		}
	}
	manifest, err := extension.Parse(data)
	if err != nil {
		t.Fatalf("parse and validate the package manifest: %v", err)
	}
	return manifest
}

// runIMessageRealHomeStatus is the optional, approval-gated step: compare the macOS privacy verdict (status word
// only) of the package and the built-in on the user's REAL home. The package is restarted with HOME pointed at the
// real home; the built-in verdict is taken in a re-executed child test process because the imessage reader binds its
// home once per process (the synthetic parity run already bound this process to the synthetic home).
func runIMessageRealHomeStatus(t *testing.T, h *imessageParity, realHome, privacyProgram string) {
	t.Helper()
	t.Setenv("HOME", realHome)

	if _, err := pluginCall(t, h.n, "plugin.node.stop", map[string]string{"id": imessagewire.ID}); err != nil {
		t.Fatalf("stop the package before the real-home check: %v", err)
	}
	if err := put(t, h.n, h.prog, h.pkg); err != nil {
		t.Fatalf("real-home check: reinstall the package: %v", err)
	}
	if _, err := pluginCall(t, h.n, "plugin.node.start", h.start); err != nil {
		t.Fatalf("real-home check: start the package: %v", err)
	}
	// Only connector.list, with the exact T16271-2 list params {}: no content method is called on the real home.
	raw, err := handoffCall(t, h.n, imessagewire.MethodList, imessageParityListParams)
	if err != nil {
		t.Fatalf("real-home check: package connector.list call failed: %v", err)
	}
	// Redacting decode: failure messages never contain the raw real-home answer or its guide lines.
	verdict, err := decodeIMessageListVerdict(raw)
	if err != nil {
		t.Fatalf("real-home check: decode the package connector.list verdict: %v", err)
	}
	pkgStatus, pkgGuide := verdict.Status, verdict.Guide
	builtinStatus := imessageRealBuiltinStatusChild(t, realHome)

	// Log only the closed-set status words: never a guide line, the privacy-program path, a contact name, a
	// number or any path from the real home.
	t.Logf("real-home connector.list status words: package=%s builtin=%s", pkgStatus, builtinStatus)
	if pkgStatus != builtinStatus {
		t.Fatalf("real-home privacy verdicts differ: package status %q, built-in status %q", pkgStatus, builtinStatus)
	}
	if pkgStatus == "no_permission" {
		// The guide is used only for this in-memory substring check; it is never logged.
		if privacyProgram == "" || !strings.Contains(strings.Join(pkgGuide, "\n"), privacyProgram) {
			t.Fatal("the package's no_permission guide does not name the PERSONA_NODE_PRIVACY_PROGRAM value")
		}
		t.Log("real-home no_permission: the package guide names PERSONA_NODE_PRIVACY_PROGRAM (yes)")
	}
}

// imessageRealBuiltinStatusChild re-executes this test binary as TestIMessageRealHomeBuiltinChild with HOME set to the
// real home and returns the built-in reader's connector.list status word. The child writes ONLY the status word to
// its verdict file. The child's stdout/stderr are discarded and its failure output is never relayed: a child test
// failure could print real-home guide lines or paths, and the parent reports only the exit error. To debug the child
// directly, run the named test with PERSONA_IMESSAGE_REAL_CHILD=1, PERSONA_IMESSAGE_REAL_HOME and
// PERSONA_IMESSAGE_REAL_CHILD_OUT set and -test.v.
func imessageRealBuiltinStatusChild(t *testing.T, realHome string) string {
	t.Helper()
	outFile := filepath.Join(t.TempDir(), "real-builtin-status.json")
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("locate the running test binary: %v", err)
	}
	cmd := exec.Command(self, "-test.run=^TestIMessageRealHomeBuiltinChild$", "-test.v=false")
	// Discard the child's output explicitly: it must neither inherit the parent's test streams nor be captured and
	// relayed, because a child failure could print real-home guide lines or user-specific paths.
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.Env = append(os.Environ(),
		imessageRealChildEnv+"=1",
		imessageRealHomeEnv+"="+realHome,
		imessageRealChildOutEnv+"="+outFile,
	)
	if err := cmd.Run(); err != nil {
		t.Fatalf("built-in real-home status child failed: %v (child output is withheld because it may contain "+
			"real-home guide lines or paths; run TestIMessageRealHomeBuiltinChild directly to debug)", err)
	}
	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read the built-in child verdict: %v", err)
	}
	var verdict struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(data, &verdict); err != nil {
		t.Fatalf("decode the built-in child status verdict: %v", err)
	}
	return verdict.Status
}

// TestIMessageRealHomeBuiltinChild is the fresh-process half of the optional real-home check. It runs only when the
// parent re-executes the binary with PERSONA_IMESSAGE_REAL_CHILD=1; a normal test run skips it. It calls only
// connector.list with params {} through the built-in reader and writes ONLY the status word to the file named by
// PERSONA_IMESSAGE_REAL_CHILD_OUT. The guide and any error detail are never written or logged.
func TestIMessageRealHomeBuiltinChild(t *testing.T) {
	if os.Getenv(imessageRealChildEnv) != "1" {
		t.Skip("helper re-executed by TestIMessagePackageAnswersLikeTheBuiltin only")
	}
	realHome := os.Getenv(imessageRealHomeEnv)
	outFile := os.Getenv(imessageRealChildOutEnv)
	if realHome == "" || outFile == "" {
		t.Fatalf("the child needs %s and %s", imessageRealHomeEnv, imessageRealChildOutEnv)
	}
	t.Setenv("HOME", realHome)

	status := ""
	res, err := localConnector(context.Background(), imessagewire.MethodList, imessageParityListParams)
	if err == nil {
		raw, marshalErr := json.Marshal(res)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		verdict, decodeErr := decodeIMessageListVerdict(raw)
		if decodeErr != nil {
			// The redacting decoder's error never contains the raw real-home answer.
			t.Fatalf("decode built-in real-home connector.list status: %v", decodeErr)
		}
		status = verdict.Status
	}
	// On a call failure the child still writes the status-only document (empty status); the parent's status
	// comparison fails with status words only. The error detail stays in the child process.
	if err := os.WriteFile(outFile, imessageChildVerdictJSON(status), 0o600); err != nil {
		t.Fatalf("write the child status verdict: %v", err)
	}
}

// TestPluginPrivacyEnvReachesProgram starts the real test plugin through the host's start path on macOS and
// reads only a presence boolean from its receipt: the concrete privacy program path must never leave the child.
// It is darwin-only; the Linux build compiles it but does not run it.
func TestPluginPrivacyEnvReachesProgram(t *testing.T) {
	n, _ := pluginTestNode(t)
	prog, pkg := testPackage(t, "1.0.0")
	if err := put(t, n, prog, pkg); err != nil {
		t.Fatal(err)
	}
	st, err := pluginCall(t, n, "plugin.node.start", startParams("1.0.0", "rpc"))
	if err != nil || st.(proto.PluginNodeState).State != "running" {
		t.Fatalf("start: %+v %v", st, err)
	}
	t.Cleanup(func() {
		_, _ = pluginCall(t, n, "plugin.node.stop", map[string]string{"id": "notes"})
	})
	out, err := pluginCall(t, n, "plugin.node.call", proto.PluginNodeCall{ID: "notes", Method: "demo.env"})
	if err != nil {
		t.Fatal(err)
	}
	var env map[string]string
	if err := json.Unmarshal(out.(json.RawMessage), &env); err != nil {
		t.Fatal(err)
	}
	if env["privacyProgramSet"] != "true" {
		t.Fatalf("the started program did not receive PERSONA_NODE_PRIVACY_PROGRAM: %v", env)
	}
}
