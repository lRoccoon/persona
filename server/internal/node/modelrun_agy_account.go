package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// The agy CLI reads its account once when a process starts, keeps it in memory and writes that account's token back at
// every hourly refresh, so a sign-in made after the warm model.run worker started never reaches it (#10368, #17860).
// The worker's key therefore stamps who the CLI is signed in as via a single storage-agnostic canonical stamp
// (agyEffectiveSignInStamp) resolved across antigravity-oauth-token in its data directory and, on macOS, the
// login-keychain item (agyKeychainStamp).
//
// The stamp is the account, not the write. agy rewrites the stored token at every hourly access-token refresh, which
// changes the file's size and mtime and the keychain item's dates for the same account; a stamp of those replaced the
// worker every hour for nothing (#20670). agySignInIdentity hashes the token's email and refresh token instead, the
// same identity as the Antigravity companion's integrations/antigravity/lib/sign-in.js.

const (
	agyKeychainService = "gemini"
	agyKeychainAccount = "antigravity"
	agyKeychainMissing = 44 // `security` exits 44 when the item does not exist
	agyKeychainWait    = 5 * time.Second
)

// agyFileSignInEnv is the agy setting that keeps its sign-in in the token file of its data directory, never the OS
// keyring.
const agyFileSignInEnv = "AGY_CLI_FORCE_FILE_TOKEN_STORAGE"

// agyKeepsFileSignIn reports whether an agy using dataDir must stay on its token file (#19904). agy keeps its sign-in
// in the OS keyring, or in antigravity-oauth-token where it can't use the keyring (an SSH session, say). After saving a
// token to the keyring it deletes that file as a leftover copy, so an agy the node starts from the login session would
// sign out every agy that uses the file. A value env already sets wins.
func agyKeepsFileSignIn(env []string, dataDir string) bool {
	if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, agyFileSignInEnv+"=") }) {
		return false
	}
	_, err := os.Stat(filepath.Join(dataDir, "antigravity-oauth-token"))
	return err == nil
}

// agyFileSignInAssignment is the shell assignment that keeps an agy a script starts on dataDir's token file, or ""
// without the file. A value the environment or the shell's startup files set wins.
func agyFileSignInAssignment(dataDir string) string {
	if !agyKeepsFileSignIn(nil, dataDir) {
		return ""
	}
	return agyFileSignInEnv + `="${` + agyFileSignInEnv + `-1}"`
}

// withAgyFileSignIn is env with agyFileSignInEnv set when agyKeepsFileSignIn says so.
func withAgyFileSignIn(env []string, dataDir string) []string {
	if !agyKeepsFileSignIn(env, dataDir) {
		return env
	}
	return append(slices.Clip(env), agyFileSignInEnv+"=1")
}

// agyKeychainStampFn is replaced in tests.
var agyKeychainStampFn = agyKeychainStamp

// agyKeychainProgram is the macOS keychain tool; tests point it at a fake.
var agyKeychainProgram = "/usr/bin/security"

var agyKeychainDate = lazyre.New(`^\s*"(cdat|mdat)"<timedate>=.*?"([0-9]{14}Z)`)

// agyKeychainCache remembers the item's dates and the identity read for them, so the secret is read only after the
// item was written, about once an hour, not at every model.run.
type agyKeychainCache struct {
	sync.Mutex
	stamp    string // the last answer
	dates    string // the dates the identity (or cdat fallback) was read for
	identity string // non-empty while stamp is cached for dates
}

var agyKeychainLast agyKeychainCache

// agyKeychainStamp answers "keychain:<identity>" for the signed-in account, "keychain:none" without an item, or "" off
// macOS. A failed read keeps the last answer, so a transient failure never looks like a new sign-in.
func agyKeychainStamp() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	return agyKeychainLast.read(agyKeychainProgram)
}

func (c *agyKeychainCache) read(program string) string {
	out, missing, ok := runAgyKeychain(program, false)
	dates := ""
	if ok {
		dates = parseAgyKeychainStamp(out)
	}
	c.Lock()
	switch {
	case missing:
		c.stamp, c.dates, c.identity = "keychain:none", "", ""
		c.Unlock()
		return "keychain:none"
	case dates == "":
		defer c.Unlock()
		return c.stamp
	case dates == c.dates && c.identity != "":
		defer c.Unlock()
		return c.stamp
	}
	c.Unlock()
	// The item was written since the last read: see whose token it holds now. Only a hash of it is kept.
	secret, missing, ok := runAgyKeychain(program, true)
	c.Lock()
	defer c.Unlock()
	switch {
	case missing:
		c.stamp, c.dates, c.identity = "keychain:none", "", ""
	case ok:
		c.dates, c.identity = dates, agySignInIdentity(string(secret))
		c.stamp = "keychain:" + c.identity
	default:
		// Unreadable secret (e.g. non-interactive launchd): use cdat only when available so hourly mdat access-token
		// refreshes do not invalidate the warm worker; retry -w only when dates change again (#22245).
		fallback := agyKeychainCdatFallback(dates)
		c.stamp, c.dates, c.identity = fallback, dates, fallback
	}
	return c.stamp
}

func agyKeychainCdatFallback(dates string) string {
	if parts := strings.Split(dates, ":"); len(parts) >= 2 && parts[1] != "" {
		return "keychain:cdat:" + parts[1]
	}
	return dates
}

// runAgyKeychain runs `security find-generic-password` for agy's item, with -w (the secret) when secret is set.
// missing reports that the item does not exist; ok that out holds an answer.
func runAgyKeychain(program string, secret bool) (out []byte, missing, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), agyKeychainWait)
	defer cancel()
	args := []string{"find-generic-password", "-s", agyKeychainService, "-a", agyKeychainAccount}
	if secret {
		args = append(args, "-w")
	}
	out, err := exec.CommandContext(ctx, program, args...).Output()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return out, false, true
	case errors.As(err, &exitErr) && exitErr.ExitCode() == agyKeychainMissing:
		return nil, true, false
	}
	return nil, false, false
}

func agyFileStorageMode(env []string) string {
	var raw string
	found := false
	prefix := agyFileSignInEnv + "="
	for _, kv := range env {
		if val, ok := strings.CutPrefix(kv, prefix); ok {
			raw, found = val, true
		}
	}
	if !found {
		raw, found = os.LookupEnv(agyFileSignInEnv)
	}
	if !found {
		return "auto"
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true":
		return "force"
	default:
		return "off"
	}
}

func canonicalAgyKeychainStamp(item string) string {
	if item == "keychain:none" {
		return "none"
	}
	if rest, ok := strings.CutPrefix(item, "keychain:"); ok {
		if strings.HasPrefix(rest, "account:") || strings.HasPrefix(rest, "content:") {
			return rest
		}
	}
	return item
}

func readAgyTokenFileState(path string) (identity string, valid bool, exists bool) {
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		id, ok := parseAgyToken(string(data))
		return id, ok, true
	case errors.Is(err, os.ErrNotExist):
		return "", false, false
	default:
		return fmt.Sprintf("stat:%+v", statAgyFileStamp(path)), false, true
	}
}

// agyEffectiveSignInStamp resolves the canonical storage-agnostic sign-in identity for a warm agy worker, matching
// integrations/antigravity/src/sign-in.ts so moving the same account between antigravity-oauth-token and the macOS
// login keychain does not invalidate the worker.
func agyEffectiveSignInStamp(tokenPath string, env []string) string {
	mode := agyFileStorageMode(env)
	if mode == "off" {
		kc := agyKeychainStampFn()
		if kc != "" || agyRuntimeGOOS == "darwin" {
			return canonicalAgyKeychainStamp(kc)
		}
		fileID, _, exists := readAgyTokenFileState(tokenPath)
		if !exists {
			return "none"
		}
		return fileID
	}
	fileID, valid, exists := readAgyTokenFileState(tokenPath)
	if mode == "force" || (mode == "auto" && valid) {
		if !exists {
			return "none"
		}
		return fileID
	}
	kc := agyKeychainStampFn()
	if kc == "" {
		if !exists {
			return "none"
		}
		return fileID
	}
	canonical := canonicalAgyKeychainStamp(kc)
	if !exists {
		return canonical
	}
	if canonical == "none" {
		return fileID
	}
	return fileID + " " + canonical
}

const agyKeyringPrefix = "go-keyring-base64:"

func parseAgyToken(text string) (identity string, valid bool) {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return "content:" + agySignInDigest(""), false
	}
	doc := raw
	if rest, ok := strings.CutPrefix(raw, agyKeyringPrefix); ok {
		b, err := base64.StdEncoding.DecodeString(rest)
		if err != nil {
			return "content:" + agySignInDigest(raw), false
		}
		doc = strings.TrimSpace(string(b))
		if doc == "" {
			return "content:" + agySignInDigest(raw), false
		}
	}
	var value struct {
		Email        *string         `json:"id_token_email"`
		Token        json.RawMessage `json:"token"`
		RefreshToken *string         `json:"refresh_token"`
		AccessToken  *string         `json:"access_token"`
	}
	if json.Unmarshal([]byte(doc), &value) == nil {
		refresh := value.RefreshToken
		access := value.AccessToken
		var token struct {
			RefreshToken *string `json:"refresh_token"`
			AccessToken  *string `json:"access_token"`
		}
		if len(value.Token) > 0 && value.Token[0] == '{' && json.Unmarshal(value.Token, &token) == nil {
			refresh = token.RefreshToken
			access = token.AccessToken
		}
		email, rt, at := agyDeref(value.Email), agyDeref(refresh), agyDeref(access)
		if strings.TrimSpace(email) != "" || strings.TrimSpace(rt) != "" {
			return "account:" + agySignInDigest(email) + ":" + agySignInDigest(rt), true
		}
		return "content:" + agySignInDigest(raw), strings.TrimSpace(at) != ""
	}
	return "content:" + agySignInDigest(raw), false
}

// agySignInIdentity is who a stored agy token belongs to: hashes of its email and refresh token (an access-token
// refresh keeps both), or a hash of the whole value when it does not parse. Nothing in the clear leaves it.
func agySignInIdentity(text string) string {
	id, _ := parseAgyToken(text)
	return id
}

func agyDeref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func agySignInDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

func parseAgyKeychainStamp(out []byte) string {
	dates := map[string]string{}
	for _, line := range bytes.Split(out, []byte("\n")) {
		if m := agyKeychainDate.FindSubmatch(line); m != nil {
			dates[string(m[1])] = string(m[2])
		}
	}
	if dates["mdat"] == "" {
		return ""
	}
	return "keychain:" + dates["cdat"] + ":" + dates["mdat"]
}

// agyAccountTrouble reports whether a turn's whole answer is agy's quota or sign-in error line (proto.CLIErrorKind):
// the worker that gave it may hold an account the CLI has since left, so it is not kept for the next request.
func agyAccountTrouble(text string) bool {
	kind, _ := proto.CLIErrorKind(text)
	return kind == proto.CLIErrorQuota || kind == proto.CLIErrorSignedOut
}
