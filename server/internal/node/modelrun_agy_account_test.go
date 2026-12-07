package node

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The warm model.run worker follows a new agy sign-in kept in the macOS login keychain, and is not reused after agy
// answered with an account error (#17860). agy's hourly refresh of the same account's token is not a new sign-in
// (#20670).

func warmWorkerPID(t *testing.T, fx *fakeAgyWarmFixture) int {
	t.Helper()
	pool := fx.node.agyPool()
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if pool.soleWorkerLocked() == nil {
		return 0
	}
	return pool.soleWorkerLocked().pid
}

func TestModelRunAgyWarmFollowsKeychainSignIn(t *testing.T) {
	fx := setupFakeAgyWarm(t, nil)
	stamp := "keychain:account:aaaa:bbbb"
	prev := agyKeychainStampFn
	agyKeychainStampFn = func() string { return stamp }
	t.Cleanup(func() { agyKeychainStampFn = prev })

	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "before"}); err != nil {
		t.Fatal(err)
	}
	first := warmWorkerPID(t, fx)
	if first == 0 {
		t.Fatal("expected a warm worker after the first request")
	}
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "same sign-in"}); err != nil {
		t.Fatal(err)
	}
	if got := warmWorkerPID(t, fx); got != first {
		t.Fatalf("same sign-in: expected the warm worker %d to be reused, got %d", first, got)
	}

	stamp = "keychain:account:cccc:dddd" // the user signed in again: the keychain item holds another account
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "after"}); err != nil {
		t.Fatal(err)
	}
	if got := warmWorkerPID(t, fx); got == first || got == 0 {
		t.Fatalf("expected a new warm worker after the keychain sign-in changed, still %d", got)
	}
}

func TestModelRunAgyWarmDropsWorkerAfterAccountError(t *testing.T) {
	fx := setupFakeAgyWarm(t, nil)
	got, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "TRIGGER_QUOTA_LINE"})
	if err != nil {
		t.Fatal(err)
	}
	if ans, ok := got.(proto.ModelRunAnswer); !ok || !strings.Contains(ans.Text, "Individual quota reached") {
		t.Fatalf("expected agy's error line to be answered as before, got %#v", got)
	}
	if got := warmWorkerPID(t, fx); got != 0 {
		t.Fatalf("a worker that answered with a quota error must not be kept for the next request, kept %d", got)
	}
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "next"}); err != nil {
		t.Fatal(err)
	}
	if warmWorkerPID(t, fx) == 0 {
		t.Fatal("expected a fresh warm worker for the next request")
	}
}

func TestAgyAccountTroubleLine(t *testing.T) {
	for _, text := range []string{
		"⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 118h.",
		"⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached.\nResets in 118h.",
		"⚠ RESOURCE_EXHAUSTED: Individual quota reached.",
		"\n⚠ UNAUTHENTICATED (code 401): Please sign in.\n",
		"⚠ UNAUTHENTICATED: Please sign in.",
		"⚠ FAILED_PRECONDITION (code 400): The quota for this project is used up.",
	} {
		if !agyAccountTrouble(text) {
			t.Errorf("expected an account error: %q", text)
		}
	}
	for _, text := range []string{
		"",
		"Here is the answer about quota planning.",
		"⚠ FAILED_PRECONDITION (code 400): The request is not supported here.",
		"Done.\n⚠ RESOURCE_EXHAUSTED (code 429): Slow down.",
		"⚠ Careful: quota planning is important.",
	} {
		if agyAccountTrouble(text) {
			t.Errorf("not an account error: %q", text)
		}
	}
}

func TestParseAgyKeychainStamp(t *testing.T) {
	out := []byte(`keychain: "/Users/me/Library/Keychains/login.keychain-db"
class: "genp"
attributes:
    "acct"<blob>="antigravity"
    "cdat"<timedate>=0x32303236313131323136333930345A00  "20261112163904Z\000"
    "mdat"<timedate>=0x32303236313132383130353334305A00  "20261128105340Z\000"
    "svce"<blob>="gemini"
`)
	if got, want := parseAgyKeychainStamp(out), "keychain:20261112163904Z:20261128105340Z"; got != want {
		t.Fatalf("parseAgyKeychainStamp = %q, want %q", got, want)
	}
	if got := parseAgyKeychainStamp([]byte("class: \"genp\"\n")); got != "" {
		t.Fatalf("no dates: want empty, got %q", got)
	}
}

func agyKeyringToken(email, refresh, access string) string {
	doc := `{"token":{"access_token":"` + access + `","token_type":"Bearer","refresh_token":"` + refresh +
		`","expiry":"2026-12-02T16:43:47+08:00","expires_in":3599},"auth_method":"oauth","id_token_email":"` + email + `"}`
	return agyKeyringPrefix + base64.StdEncoding.EncodeToString([]byte(doc))
}

func TestAgySignInIdentity(t *testing.T) {
	before := agySignInIdentity(agyKeyringToken("me@example.com", "rt-a", "at-1"))
	if want := "account:8c2a47d3bdb8d309:ba2fd7183518f57b"; before != want {
		// The value integrations/antigravity/lib/sign-in.js gives for the same token.
		t.Fatalf("identity = %q, want %q", before, want)
	}
	if got := agySignInIdentity(agyKeyringToken("me@example.com", "rt-a", "at-2") + "\n"); got != before {
		t.Fatalf("an access-token refresh changed the identity: %q, then %q", before, got)
	}
	for name, other := range map[string]string{
		"another account":       agyKeyringToken("you@example.com", "rt-b", "at-1"),
		"a new sign-in, same e": agyKeyringToken("me@example.com", "rt-c", "at-1"),
	} {
		if agySignInIdentity(other) == before {
			t.Errorf("%s: expected another identity", name)
		}
	}
	if got, want := agySignInIdentity(`{"access_token":"at-2","refresh_token":"rt-a"}`), "account:e3b0c44298fc1c14:ba2fd7183518f57b"; got != want {
		t.Errorf("plain token file: %q, want %q", got, want)
	}
	if got, want := agySignInIdentity("not a token"), "content:7038d017c27b8ab3"; got != want {
		t.Errorf("unparsable token: %q, want %q", got, want)
	}
	if strings.Contains(before, "rt-a") || strings.Contains(before, "example.com") {
		t.Fatalf("identity leaks the token: %q", before)
	}
}

// agyTokenFileStamp is a test helper wrapping readAgyTokenFileState in the legacy "file:<identity>" format.
func agyTokenFileStamp(path string) string {
	id, _, exists := readAgyTokenFileState(path)
	if !exists {
		return ""
	}
	if strings.HasPrefix(id, "stat:") {
		return id
	}
	return "file:" + id
}

func TestAgyTokenFileStampFollowsTheAccountNotTheWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "antigravity-oauth-token")
	if got := agyTokenFileStamp(path); got != "" {
		t.Fatalf("no file: want empty, got %q", got)
	}
	write := func(email, refresh, access string) string {
		t.Helper()
		if err := os.WriteFile(path, []byte(agyKeyringToken(email, refresh, access)), 0o600); err != nil {
			t.Fatal(err)
		}
		return agyTokenFileStamp(path)
	}
	first := write("me@example.com", "rt-a", "at-1")
	if refreshed := write("me@example.com", "rt-a", "at-two-longer"); refreshed != first {
		t.Fatalf("same account rewritten with a new access token: %q, then %q", first, refreshed)
	}
	if switched := write("you@example.com", "rt-b", "at-1"); switched == first {
		t.Fatal("another account in the file kept the stamp")
	}
}

// A fake `security` that answers the dates from datesFile and, with -w, the secret from secretFile, counting -w reads.
func fakeAgySecurity(t *testing.T) (program, datesFile, secretFile, readsFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	dir := t.TempDir()
	datesFile, secretFile, readsFile = filepath.Join(dir, "dates"), filepath.Join(dir, "secret"), filepath.Join(dir, "reads")
	program = filepath.Join(dir, "security")
	script := `#!/bin/sh
[ -f "` + datesFile + `" ] || exit 44
for a; do
  if [ "$a" = -w ]; then echo x >> "` + readsFile + `"; cat "` + secretFile + `"; exit 0; fi
done
m=$(cat "` + datesFile + `")
echo '    "cdat"<timedate>=0x00  "20261112163904Z\000"'
echo "    \"mdat\"<timedate>=0x00  \"${m}\\000\""
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, datesFile, secretFile, readsFile
}

func TestAgyKeychainStampReadsTheSecretOnlyAfterTheItemChanged(t *testing.T) {
	program, datesFile, secretFile, readsFile := fakeAgySecurity(t)
	set := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads := func() int {
		data, _ := os.ReadFile(readsFile)
		return strings.Count(string(data), "x")
	}
	var c agyKeychainCache
	if got := c.read(program); got != "keychain:none" {
		t.Fatalf("no item: %q", got)
	}

	set(datesFile, "20261202064805Z")
	set(secretFile, agyKeyringToken("me@example.com", "rt-a", "at-1"))
	first := c.read(program)
	if !strings.HasPrefix(first, "keychain:account:") || reads() != 1 {
		t.Fatalf("first read: stamp %q after %d secret reads", first, reads())
	}
	if again := c.read(program); again != first || reads() != 1 {
		t.Fatalf("unchanged item: stamp %q after %d secret reads, want %q after 1", again, reads(), first)
	}

	// agy's hourly refresh: the item is written again for the same account.
	set(datesFile, "20261202074348Z")
	set(secretFile, agyKeyringToken("me@example.com", "rt-a", "at-2"))
	if refreshed := c.read(program); refreshed != first || reads() != 2 {
		t.Fatalf("same-account refresh: stamp %q after %d secret reads, want %q after 2", refreshed, reads(), first)
	}

	// Another account signs in.
	set(datesFile, "20261202080000Z")
	set(secretFile, agyKeyringToken("you@example.com", "rt-b", "at-3"))
	if switched := c.read(program); switched == first || !strings.HasPrefix(switched, "keychain:account:") {
		t.Fatalf("new account: stamp %q, want a new identity", switched)
	}

	// A failed read keeps the last answer.
	last := c.read(program)
	if got := c.read(filepath.Join(t.TempDir(), "missing-security")); got != last {
		t.Fatalf("failed read: %q, want the last answer %q", got, last)
	}

	if err := os.Remove(datesFile); err != nil {
		t.Fatal(err)
	}
	if got := c.read(program); got != "keychain:none" {
		t.Fatalf("item removed: %q", got)
	}
}

func TestAgyKeychainStampFallsBackToCdatWhenSecretUnreadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state")
	readsFile := filepath.Join(dir, "reads")
	program := filepath.Join(dir, "security")
	script := `#!/bin/sh
mode=$(sed -n 1p "` + stateFile + `")
cdat=$(sed -n 2p "` + stateFile + `")
mdat=$(sed -n 3p "` + stateFile + `")
if [ "$mode" = "none" ]; then exit 44; fi
for a; do
  if [ "$a" = -w ]; then echo x >> "` + readsFile + `"; exit 1; fi
done
[ -n "$cdat" ] && echo "    \"cdat\"<timedate>=0x00  \"${cdat}\\000\""
echo "    \"mdat\"<timedate>=0x00  \"${mdat}\\000\""
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	setState := func(mode, cdat, mdat string) {
		t.Helper()
		if err := os.WriteFile(stateFile, []byte(mode+"\n"+cdat+"\n"+mdat+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads := func() int {
		data, _ := os.ReadFile(readsFile)
		return strings.Count(string(data), "x")
	}

	var c agyKeychainCache
	setState("present", "20261112163904Z", "20261202055253Z")
	first := c.read(program)
	if want := "keychain:cdat:20261112163904Z"; first != want {
		t.Fatalf("first unreadable secret = %q, want %q", first, want)
	}
	if again := c.read(program); again != first || reads() != 1 {
		t.Fatalf("unchanged dates: stamp %q after %d secret reads, want %q after 1", again, reads(), first)
	}

	// Hourly mdat updates with constant cdat must not flap the stamp.
	setState("present", "20261112163904Z", "20261202065253Z")
	if got := c.read(program); got != first {
		t.Fatalf("hourly mdat #1 changed stamp: %q, want %q", got, first)
	}
	setState("present", "20261112163904Z", "20261202075253Z")
	if got := c.read(program); got != first || reads() != 3 {
		t.Fatalf("hourly mdat #2: stamp %q after %d reads, want %q after 3", got, reads(), first)
	}

	// Sign-out (exit 44) transitions cleanly to keychain:none.
	setState("none", "", "")
	if got := c.read(program); got != "keychain:none" {
		t.Fatalf("sign-out = %q, want keychain:none", got)
	}

	// New sign-in with a new cdat changes the stamp.
	setState("present", "20261203120000Z", "20261203120000Z")
	second := c.read(program)
	if want := "keychain:cdat:20261203120000Z"; second != want || second == first {
		t.Fatalf("new cdat = %q, want %q (different from %q)", second, want, first)
	}

	// Missing cdat falls back to full dates without crashing.
	setState("present", "", "20261203130000Z")
	if got, want := c.read(program), "keychain::20261203130000Z"; got != want {
		t.Fatalf("missing cdat = %q, want %q", got, want)
	}
}

func TestAgyKeychainStampRecoversWhenSecretBecomesReadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state")
	secretFile := filepath.Join(dir, "secret")
	readsFile := filepath.Join(dir, "reads")
	program := filepath.Join(dir, "security")
	script := `#!/bin/sh
mode=$(sed -n 1p "` + stateFile + `")
cdat=$(sed -n 2p "` + stateFile + `")
mdat=$(sed -n 3p "` + stateFile + `")
for a; do
  if [ "$a" = -w ]; then
    echo x >> "` + readsFile + `"
    if [ "$mode" = "unreadable" ]; then exit 1; fi
    cat "` + secretFile + `"
    exit 0
  fi
done
echo "    \"cdat\"<timedate>=0x00  \"${cdat}\\000\""
echo "    \"mdat\"<timedate>=0x00  \"${mdat}\\000\""
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	setState := func(mode, cdat, mdat string) {
		t.Helper()
		if err := os.WriteFile(stateFile, []byte(mode+"\n"+cdat+"\n"+mdat+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads := func() int {
		data, _ := os.ReadFile(readsFile)
		return strings.Count(string(data), "x")
	}

	var c agyKeychainCache
	setState("unreadable", "20261112163904Z", "20261202055253Z")
	fallback := c.read(program)
	if want := "keychain:cdat:20261112163904Z"; fallback != want {
		t.Fatalf("unreadable secret = %q, want %q", fallback, want)
	}
	if got := canonicalAgyKeychainStamp(fallback); got != fallback {
		t.Fatalf("canonical fallback = %q, want %q", got, fallback)
	}
	if again := c.read(program); again != fallback || reads() != 1 {
		t.Fatalf("unchanged dates while unreadable: %q after %d reads, want %q after 1", again, reads(), fallback)
	}

	// Once dates advance and `security -w` becomes readable again, cache recovers to account:<e>:<r>.
	token := agyKeyringToken("me@example.com", "rt-a", "at-2")
	if err := os.WriteFile(secretFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	setState("readable", "20261112163904Z", "20261202065253Z")
	wantAcct := agySignInIdentity(token)
	recovered := c.read(program)
	if want := "keychain:" + wantAcct; recovered != want || reads() != 2 {
		t.Fatalf("recovered secret = %q after %d reads, want %q after 2", recovered, reads(), want)
	}
	if got := canonicalAgyKeychainStamp(recovered); got != wantAcct {
		t.Fatalf("canonical recovered = %q, want %q", got, wantAcct)
	}
	if again := c.read(program); again != recovered || reads() != 2 {
		t.Fatalf("cached after recovery: %q after %d reads, want %q after 2", again, reads(), recovered)
	}

	// Also verify agyEffectiveSignInStamp surfaces the fallback -> canonical account transition.
	prevKC := agyKeychainStampFn
	t.Cleanup(func() { agyKeychainStampFn = prevKC })
	t.Setenv(agyFileSignInEnv, "")
	if err := os.Unsetenv(agyFileSignInEnv); err != nil {
		t.Fatal(err)
	}
	missingToken := filepath.Join(dir, "antigravity-oauth-token")
	agyKeychainStampFn = func() string { return fallback }
	if got := agyEffectiveSignInStamp(missingToken, nil); got != fallback {
		t.Fatalf("effective stamp while unreadable = %q, want %q", got, fallback)
	}
	agyKeychainStampFn = func() string { return recovered }
	if got := agyEffectiveSignInStamp(missingToken, nil); got != wantAcct {
		t.Fatalf("effective stamp after recovery = %q, want %q", got, wantAcct)
	}
}

func TestAgyEffectiveSignInStampCanonicalAndWarmReuse(t *testing.T) {
	tokenJSON := func(email, refresh, access string) string {
		return `{"token":{"access_token":"` + access + `","refresh_token":"` + refresh + `","expires_in":3599},"id_token_email":"` + email + `"}`
	}
	acctA := agySignInIdentity(tokenJSON("alpha@example.com", "rt-a", "at-1"))
	acctB := agySignInIdentity(tokenJSON("beta@example.com", "rt-b", "at-1"))

	// 1. Direct unit checks for auto, force, and off storage modes.
	dir := t.TempDir()
	tokPath := filepath.Join(dir, "antigravity-oauth-token")
	kc := "keychain:" + acctA
	kcCalls := 0
	prevKC := agyKeychainStampFn
	agyKeychainStampFn = func() string {
		kcCalls++
		return kc
	}
	t.Cleanup(func() { agyKeychainStampFn = prevKC })
	t.Setenv(agyFileSignInEnv, "")
	if err := os.Unsetenv(agyFileSignInEnv); err != nil {
		t.Fatal(err)
	}

	// auto mode: coexist -> delete file -> recreate file for same account returns identical canonical stamp.
	if err := os.WriteFile(tokPath, []byte(tokenJSON("alpha@example.com", "rt-a", "at-1")), 0o600); err != nil {
		t.Fatal(err)
	}
	sCoexist := agyEffectiveSignInStamp(tokPath, nil)
	if sCoexist != acctA {
		t.Fatalf("coexist stamp = %q, want %q", sCoexist, acctA)
	}
	if kcCalls != 0 {
		t.Fatalf("valid token file in auto mode must not query keychain, got %d calls", kcCalls)
	}
	if err := os.Remove(tokPath); err != nil {
		t.Fatal(err)
	}
	sKeychainOnly := agyEffectiveSignInStamp(tokPath, nil)
	if sKeychainOnly != sCoexist {
		t.Fatalf("after file delete, same-account keychain stamp = %q, want %q", sKeychainOnly, sCoexist)
	}
	if err := os.WriteFile(tokPath, []byte(tokenJSON("alpha@example.com", "rt-a", "at-2")), 0o600); err != nil {
		t.Fatal(err)
	}
	sRecreated := agyEffectiveSignInStamp(tokPath, nil)
	if sRecreated != sCoexist {
		t.Fatalf("after file recreate, same-account stamp = %q, want %q", sRecreated, sCoexist)
	}

	// auto mode: deleting file when keychain holds another account B immediately changes stamp.
	kc = "keychain:" + acctB
	if err := os.Remove(tokPath); err != nil {
		t.Fatal(err)
	}
	if got := agyEffectiveSignInStamp(tokPath, nil); got != acctB || got == sCoexist {
		t.Fatalf("cross-account fallback = %q, want %q", got, acctB)
	}

	// auto mode: both file absent and keychain signed out -> "none".
	kc = "keychain:none"
	if got := agyEffectiveSignInStamp(tokPath, nil); got != "none" {
		t.Fatalf("signed-out stamp = %q, want none", got)
	}

	// off mode (AGY_CLI_FORCE_FILE_TOKEN_STORAGE=0): ignores stray token file create/update/delete.
	kc = "keychain:" + acctA
	offEnv := []string{agyFileSignInEnv + "=0"}
	if got := agyEffectiveSignInStamp(tokPath, offEnv); got != acctA {
		t.Fatalf("off mode (no file) = %q, want %q", got, acctA)
	}
	if err := os.WriteFile(tokPath, []byte(tokenJSON("alpha@example.com", "rt-a", "at-stray")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := agyEffectiveSignInStamp(tokPath, offEnv); got != acctA {
		t.Fatalf("off mode (same-account stray file) = %q, want %q", got, acctA)
	}
	if err := os.WriteFile(tokPath, []byte(tokenJSON("beta@example.com", "rt-b", "at-stray")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := agyEffectiveSignInStamp(tokPath, offEnv); got != acctA {
		t.Fatalf("off mode (other-account stray file) = %q, want %q", got, acctA)
	}
	if err := os.Remove(tokPath); err != nil {
		t.Fatal(err)
	}
	if got := agyEffectiveSignInStamp(tokPath, offEnv); got != acctA {
		t.Fatalf("off mode (deleted stray file) = %q, want %q", got, acctA)
	}

	// force mode (AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1): ignores keychain completely.
	callsBeforeForce := kcCalls
	forceEnv := []string{agyFileSignInEnv + "=1"}
	if got := agyEffectiveSignInStamp(tokPath, forceEnv); got != "none" {
		t.Fatalf("force mode (no file) = %q, want none", got)
	}
	if kcCalls != callsBeforeForce {
		t.Fatalf("force mode must not query keychain")
	}

	// 2. End-to-end warm worker reuse across file delete/recreate for same account, and replacement on switch / sign-out.
	fx := setupFakeAgyWarm(t, nil)
	fxToken := filepath.Join(fx.realAgy, "antigravity-oauth-token")
	if err := os.WriteFile(fxToken, []byte(tokenJSON("alpha@example.com", "rt-a", "at-1")), 0o600); err != nil {
		t.Fatal(err)
	}
	kc = "keychain:" + acctA
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "coexist"}); err != nil {
		t.Fatal(err)
	}
	pidA := warmWorkerPID(t, fx)
	if pidA == 0 {
		t.Fatal("expected warm worker after initial request")
	}

	if err := os.Remove(fxToken); err != nil {
		t.Fatal(err)
	}
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "keychain-only"}); err != nil {
		t.Fatal(err)
	}
	if got := warmWorkerPID(t, fx); got != pidA {
		t.Fatalf("deleting token file for same keychain account replaced warm worker: %d -> %d", pidA, got)
	}

	if err := os.WriteFile(fxToken, []byte(tokenJSON("alpha@example.com", "rt-a", "at-2")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "recreated"}); err != nil {
		t.Fatal(err)
	}
	if got := warmWorkerPID(t, fx); got != pidA {
		t.Fatalf("recreating token file for same account replaced warm worker: %d -> %d", pidA, got)
	}

	// Deleting file when keychain actually holds account B must replace the warm worker.
	kc = "keychain:" + acctB
	if err := os.Remove(fxToken); err != nil {
		t.Fatal(err)
	}
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "switch-to-b"}); err != nil {
		t.Fatal(err)
	}
	pidB := warmWorkerPID(t, fx)
	if pidB == 0 || pidB == pidA {
		t.Fatalf("expected warm worker replacement when switching to keychain account B, PID stayed %d", pidB)
	}

	// Signing out both storages must replace the warm worker again.
	kc = "keychain:none"
	if _, err := runModelWithNode(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "signed-out"}); err != nil {
		t.Fatal(err)
	}
	if got := warmWorkerPID(t, fx); got == 0 || got == pidB {
		t.Fatalf("expected warm worker replacement on full sign-out, PID stayed %d", got)
	}
}
