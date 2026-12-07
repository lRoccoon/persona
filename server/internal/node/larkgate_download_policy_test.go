package node

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
)

func newDownloadPolicyTestNode(t *testing.T, policy proto.CommandGatePolicy, mode string) (*Node, *fakeHub, string, string) {
	t.Helper()
	home := t.TempDir()
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "Downloads"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := olCfg()
	cfg.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"}
	cfg.Policy = policy
	n, fh := readCardBypassNode(t, cfg)
	n.home = home
	n.dir = filepath.Join(home, ".persona")
	n.persistModes(testThread, mode, "")
	n.larkRisks = map[string]string{
		"\x00im +messages-resources-download": "write",
		"\x00im +messages-send":               "write",
		"\x00im +chat-messages-list":          "read",
	}
	return n, fh, home, work
}

func TestLarkDownloadPolicyMatrix(t *testing.T) {
	needsLarkGate(t)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires Unix path ownership and permission checks")
	}

	const dl = `lark-cli im +messages-resources-download --message-id om_1 --file-key img_1 --type image`

	t.Run("default disabled keeps strict behavior", func(t *testing.T) {
		for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
			for _, out := range []string{
				"/tmp/persona-test-disabled-image.png",
				"~/Downloads/report.pdf",
				"./artifacts/img.png",
			} {
				n, fh, _, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: false}, mode)
				res, err := n.larkCheckOutcome(context.Background(), testThread, work, dl+" --output "+out,
					proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if res.decision == "allow" || len(fh.interactions()) != 1 {
					t.Fatalf("mode=%s out=%s: decision=%q cards=%d, want card when disabled", mode, out, res.decision, len(fh.interactions()))
				}
			}
		}
	})

	t.Run("enabled allows ordinary local paths without card", func(t *testing.T) {
		for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
			n, fh, home, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, mode)
			tmpSubdir := t.TempDir()
			existingRegular := filepath.Join(tmpSubdir, "existing.png")
			if err := os.WriteFile(existingRegular, []byte("ok"), 0o600); err != nil {
				t.Fatal(err)
			}
			tmpDirect := filepath.Join("/tmp", "persona-dl-test-"+filepath.Base(tmpSubdir)+".png")
			t.Cleanup(func() { _ = os.Remove(tmpDirect) })

			for _, cmd := range []string{
				dl + " --output " + tmpDirect,
				dl + " --output " + existingRegular,
				dl + " --output ~/Downloads/report.pdf",
				dl + " --output ./artifacts/img.png",
				"mkdir -p ./artifacts && " + dl + " --output ./artifacts/img2.png",
				// Existing default-safe path inside ~/.persona/lark-read must remain allowed (superset).
				"cd " + filepath.Join(home, ".persona", "lark-read", "om_1") + " && " + dl + " --output lark-im-resources/img_1.png",
			} {
				before := len(fh.interactions())
				res, err := n.larkCheckOutcome(context.Background(), testThread, work, cmd,
					proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if mode == proto.ModeBypass && res.decision != "allow" {
					t.Fatalf("mode=%s cmd=%q: decision=%q reason=%q, want allow", mode, cmd, res.decision, res.reason)
				}
				if len(fh.interactions()) != before {
					t.Fatalf("mode=%s cmd=%q raised unexpected card: %+v", mode, cmd, fh.interactions()[before:])
				}
			}
		}
	})

	t.Run("hard redline 2 denies lark-cli config paths even when enabled", func(t *testing.T) {
		n, fh, _, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		for _, out := range []string{"~/.lark-cli/config.json", "~/.config/lark-cli/x"} {
			res, err := n.larkCheckOutcome(context.Background(), testThread, work, dl+" --output "+out,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			if res.decision != "deny" || len(fh.interactions()) != 0 {
				t.Fatalf("out=%s: decision=%q cards=%d, want hard DENY", out, res.decision, len(fh.interactions()))
			}
		}
	})

	t.Run("rejects traversal, credentials, shell startup, dual output, symlinks, variables, unknown flags, missing output, dir changes, and mixed sends", func(t *testing.T) {
		n, fh, home, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)

		// Set up symlink escape fixtures and filesystem hazard fixtures.
		sshDir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		bashrc := filepath.Join(home, ".bashrc")
		if err := os.WriteFile(bashrc, []byte("# rc\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		tmpBase := t.TempDir()
		symlinkDirToSSH := filepath.Join(tmpBase, "okdir")
		if err := os.Symlink(sshDir, symlinkDirToSSH); err != nil {
			t.Fatal(err)
		}
		symlinkFileToRC := filepath.Join(tmpBase, "link.png")
		if err := os.Symlink(bashrc, symlinkFileToRC); err != nil {
			t.Fatal(err)
		}
		danglingSymlink := filepath.Join(tmpBase, "dangling.png")
		if err := os.Symlink(filepath.Join(home, ".zshrc"), danglingSymlink); err != nil {
			t.Fatal(err)
		}
		danglingDirLink := filepath.Join(home, "Downloads", "dangling_dir")
		if err := os.Symlink(filepath.Join(home, ".nonexistent_target"), danglingDirLink); err != nil {
			t.Fatal(err)
		}
		homeLinkToSSH := filepath.Join(home, "Downloads", "to_ssh")
		if err := os.Symlink(sshDir, homeLinkToSSH); err != nil {
			t.Fatal(err)
		}
		worldWritableDir := filepath.Join(tmpBase, "world_writable")
		if err := os.MkdirAll(worldWritableDir, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(worldWritableDir, 0o777); err != nil {
			t.Fatal(err)
		}
		existingDirTarget := filepath.Join(tmpBase, "adir")
		if err := os.MkdirAll(existingDirTarget, 0o700); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name string
			cmd  string
		}{
			// Traversal
			{"dotdot absolute", dl + " --output /tmp/a/../../etc/cron.d/pwn"},
			{"dotdot relative", dl + " --output ../outside.png"},
			// Other credentials / state
			{"ssh authorized_keys", dl + " --output ~/.ssh/authorized_keys"},
			{"persona hub.json", dl + " --output ~/.persona/hub.json"},
			{"claude settings", dl + " --output ~/.claude/settings.json"},
			{"dotenv", dl + " --output ./.env"},
			{"gemini oauth token", dl + " --output ~/.gemini/antigravity-cli/antigravity-oauth-token"},
			// Shell RC / config / system dirs
			{"zshrc", dl + " --output ~/.zshrc"},
			{"bashrc", dl + " --output ~/.bashrc"},
			{"local bin git", dl + " --output ~/.local/bin/git"},
			{"dotconfig", dl + " --output ~/.config/git/config"},
			{"etc hosts", dl + " --output /etc/hosts"},
			{"usr bin", dl + " --output /usr/local/bin/helper"},
			// Dual --output (pflag last-wins)
			{"dual output second unsafe", dl + " --output " + filepath.Join(tmpBase, "ok.png") + " --output ~/.ssh/id_rsa"},
			{"dual output first unsafe", dl + " --output ~/.ssh/id_rsa --output " + filepath.Join(tmpBase, "ok.png")},
			// Symlink escapes and filesystem target hazards
			{"tmp symlink dir to ssh", dl + " --output " + filepath.Join(symlinkDirToSSH, "authorized_keys")},
			{"home symlink dir to ssh", dl + " --output " + filepath.Join(homeLinkToSSH, "authorized_keys")},
			{"symlink file to bashrc", dl + " --output " + symlinkFileToRC},
			{"dangling symlink file", dl + " --output " + danglingSymlink},
			{"dangling symlink ancestor", dl + " --output " + filepath.Join(danglingDirLink, "out.png")},
			{"world writable tmp subdir", dl + " --output " + filepath.Join(worldWritableDir, "out.png")},
			{"existing directory target", dl + " --output " + existingDirTarget},
			// Directory change before relative path
			{"cd before relative output", "cd ~/.ssh && " + dl + " --output authorized_keys"},
			// Variables / wildcards / file URI / ~otheruser / trailing slash
			{"quoted var", dl + ` --output "$OUT"`},
			{"unquoted var", dl + ` --output $OUT`},
			{"wildcard", dl + ` --output /tmp/img*.png`},
			{"file uri", dl + ` --output file:///tmp/a.png`},
			{"other user home", dl + ` --output ~other/a.png`},
			{"trailing slash", dl + " --output " + filepath.Join(tmpBase, "dir") + "/"},
			// Unknown flags
			{"short -o flag", dl + " -o " + filepath.Join(tmpBase, "a.png")},
			{"unknown flag", dl + " --unknown " + filepath.Join(tmpBase, "a.png")},
			// Missing --output
			{"missing output", `lark-cli im +messages-resources-download --message-id om_1 --file-key f_1 --type file`},
			// Remote ssh
			{"ssh remote download", `ssh host.example '` + dl + ` --output /tmp/a.png'`},
			// Mixed with outward write (Hard Redline 1)
			{"mixed with send", dl + " --output " + filepath.Join(tmpBase, "a.png") + ` && lark-cli im +messages-send --chat-id oc_1 --text hi`},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				before := len(fh.interactions())
				res, err := n.larkCheckOutcome(context.Background(), testThread, work, tc.cmd,
					proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if res.decision == "allow" {
					t.Fatalf("%s (%q) was allowed without card; want card or deny", tc.name, tc.cmd)
				}
				if len(fh.interactions()) == before && res.decision != "deny" {
					t.Fatalf("%s (%q): decision=%q with no card", tc.name, tc.cmd, res.decision)
				}
			})
		}
	})

	t.Run("scope boundaries block relaxed download for space, inbox, guest, and remote runtime", func(t *testing.T) {
		tmpTarget := filepath.Join(t.TempDir(), "scoped.png")
		cmd := dl + " --output " + tmpTarget

		// 1. Space session (inSpace)
		nSpace, fhSpace, homeSpace, _ := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		spaceDir := filepath.Join(homeSpace, ".persona", "health")
		if err := os.MkdirAll(spaceDir, 0o700); err != nil {
			t.Fatal(err)
		}
		res, err := nSpace.larkCheckOutcome(context.Background(), testThread, spaceDir, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision == "allow" || len(fhSpace.interactions()) != 1 {
			t.Fatalf("space session: decision=%q cards=%d err=%v, want card", res.decision, len(fhSpace.interactions()), err)
		}

		// 2. origin:inbox session -> DENY (Hard Redline 3)
		nInbox, fhInbox, _, workInbox := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeDefault)
		nInbox.procs[testThread].origin = originInbox
		res, err = nInbox.larkCheckOutcome(context.Background(), testThread, workInbox, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision != "deny" || len(fhInbox.interactions()) != 0 {
			t.Fatalf("inbox session: decision=%q cards=%d err=%v, want DENY", res.decision, len(fhInbox.interactions()), err)
		}

		// 3. Guest session -> card
		nGuest, fhGuest, _, workGuest := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		stGuest, _ := nGuest.state.get(testThread)
		stGuest.Guest = []string{"kb_search"}
		nGuest.state.put(testThread, stGuest)
		res, err = nGuest.larkCheckOutcome(context.Background(), testThread, workGuest, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision == "allow" || len(fhGuest.interactions()) != 1 {
			t.Fatalf("guest session: decision=%q cards=%d err=%v, want card", res.decision, len(fhGuest.interactions()), err)
		}

		// 4. Remote runtime session -> card
		nRemote, fhRemote, _, workRemote := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		nRemote.gates().markRemote(testThread)
		res, err = nRemote.larkCheckOutcome(context.Background(), testThread, workRemote, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision == "allow" || len(fhRemote.interactions()) != 1 {
			t.Fatalf("remote runtime session: decision=%q cards=%d err=%v, want card", res.decision, len(fhRemote.interactions()), err)
		}
	})

	t.Run("hard redline 4 keeps explicit deny and confirm rules", func(t *testing.T) {
		tmpTarget := filepath.Join(t.TempDir(), "ruled.png")
		cmd := dl + " --output " + tmpTarget

		nDeny, fhDeny, _, workDeny := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		nDeny.larkCfg.Rules = []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-resources-download", Action: "deny"}}
		res, err := nDeny.larkCheckOutcome(context.Background(), testThread, workDeny, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision != "deny" || len(fhDeny.interactions()) != 0 {
			t.Fatalf("explicit deny rule: decision=%q cards=%d err=%v", res.decision, len(fhDeny.interactions()), err)
		}

		nConfirm, fhConfirm, _, workConfirm := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeDefault)
		nConfirm.larkCfg.Rules = []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-resources-download", Action: "confirm"}}
		res, err = nConfirm.larkCheckOutcome(context.Background(), testThread, workConfirm, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision == "allow" || len(fhConfirm.interactions()) != 1 {
			t.Fatalf("explicit confirm rule: decision=%q cards=%d err=%v", res.decision, len(fhConfirm.interactions()), err)
		}
	})

	t.Run("node invalidation fails closed and zeroes effective policy", func(t *testing.T) {
		tmpTarget := filepath.Join(t.TempDir(), "invalidated.png")
		cmd := dl + " --output " + tmpTarget

		n, fh, _, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		// Disconnect peer so assistantLark does not refresh from fakeHub.
		n.peer = nil
		if _, err := n.invalidateAssistantLark(context.Background(), buswire.None{}); err != nil {
			t.Fatal(err)
		}
		if n.larkCfg.Policy != (proto.CommandGatePolicy{}) {
			t.Fatalf("invalidated cache did not zero Policy: %+v", n.larkCfg.Policy)
		}
		res, err := n.larkCheckOutcome(context.Background(), testThread, work, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision != "deny" || len(fh.interactions()) != 0 {
			t.Fatalf("invalidated node: decision=%q cards=%d err=%v, want fail-closed deny", res.decision, len(fh.interactions()), err)
		}
	})
}

func TestLarkDownloadTargetHardening(t *testing.T) {
	needsLarkGate(t)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires Unix path ownership and permission checks")
	}

	const dl = `lark-cli im +messages-resources-download --message-id om_1 --file-key img_1 --type image`

	t.Run("sharedTempRootOf includes os.TempDir and its resolved path", func(t *testing.T) {
		if got := sharedTempRootOf("/TMP/sub/out.png"); got != "/TMP" {
			t.Fatalf("sharedTempRootOf(/TMP/sub/out.png) = %q, want %q", got, "/TMP")
		}
		base := t.TempDir()
		realTmp := filepath.Join(base, "private-var-folders-T")
		if err := os.MkdirAll(realTmp, 0o700); err != nil {
			t.Fatal(err)
		}
		linkTmp := filepath.Join(base, "var-folders-T")
		if err := os.Symlink(realTmp, linkTmp); err != nil {
			t.Fatal(err)
		}
		origRoots := downloadSharedTempRoots
		downloadSharedTempRoots = []string{"/private/var/tmp", "/private/tmp", "/var/tmp"}
		t.Cleanup(func() { downloadSharedTempRoots = origRoots })
		t.Setenv("TMPDIR", linkTmp+string(os.PathSeparator))

		if got := sharedTempRootOf(filepath.Join(linkTmp, "sub", "out.png")); got != linkTmp {
			t.Fatalf("sharedTempRootOf(linkTmp/sub/out.png) = %q, want %q", got, linkTmp)
		}
		wantReal := realPath(realTmp)
		if got := sharedTempRootOf(filepath.Join(wantReal, "sub", "out.png")); got != wantReal {
			t.Fatalf("sharedTempRootOf(realTmp/sub/out.png) = %q, want %q", got, wantReal)
		}
		if got := sharedTempRootOf(filepath.Join(linkTmp+"2", "out.png")); got != "" {
			t.Fatalf("sharedTempRootOf(sibling prefix) = %q, want empty", got)
		}

		// Under custom TMPDIR, group-writable (0770) and symlink subdirs must be rejected as isUnderTmp,
		// while private 0700 subdirs remain allowed.
		groupDir := filepath.Join(realTmp, "group_writable")
		if err := os.MkdirAll(groupDir, 0o770); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(groupDir, 0o770); err != nil {
			t.Fatal(err)
		}
		if safeDownloadFilesystemTarget(filepath.Join(linkTmp, "group_writable", "out.png")) {
			t.Fatal("group-writable subdir under custom TMPDIR must be rejected")
		}
		if safeDownloadFilesystemTarget(filepath.Join(wantReal, "group_writable", "out.png")) {
			t.Fatal("group-writable subdir under resolved custom TMPDIR must be rejected")
		}
		privDir := filepath.Join(realTmp, "private_dir")
		if err := os.MkdirAll(privDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if !safeDownloadFilesystemTarget(filepath.Join(wantReal, "private_dir", "out.png")) {
			t.Fatal("private 0700 subdir under resolved custom TMPDIR should be allowed")
		}
	})

	t.Run("non-sticky world-writable dirs outside temp roots are rejected", func(t *testing.T) {
		base := t.TempDir()
		home := filepath.Join(base, "home")
		work := filepath.Join(home, "work")
		publicDir := filepath.Join(home, "public")
		nestedDir := filepath.Join(publicDir, "nested")
		stickyDir := filepath.Join(home, "sticky")
		for _, d := range []string{work, publicDir, nestedDir, stickyDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(publicDir, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(stickyDir, os.ModeSticky|0o777); err != nil {
			t.Fatal(err)
		}

		// Simulate home outside any temp root (like real $HOME on Linux/macOS).
		origRoots := downloadSharedTempRoots
		downloadSharedTempRoots = []string{"/private/var/tmp", "/private/tmp", "/var/tmp"}
		t.Cleanup(func() { downloadSharedTempRoots = origRoots })
		otherTmp := filepath.Join(base, "other-tmp")
		if err := os.MkdirAll(otherTmp, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", otherTmp)

		if safeDownloadFilesystemTarget(filepath.Join(publicDir, "out.png")) {
			t.Fatal("direct output inside non-sticky 0777 dir outside temp roots must be rejected")
		}
		if safeDownloadFilesystemTarget(filepath.Join(nestedDir, "out.png")) {
			t.Fatal("nested output under non-sticky 0777 ancestor outside temp roots must be rejected")
		}
		if !safeDownloadFilesystemTarget(filepath.Join(work, "out.png")) {
			t.Fatal("private 0700 dir under home should be allowed")
		}
		if !safeDownloadFilesystemTarget(filepath.Join(stickyDir, "out.png")) {
			t.Fatal("sticky 01777 dir outside temp roots should be allowed")
		}
	})

	t.Run("symlinked dir under home into unsafe temp or world-writable dir is rejected", func(t *testing.T) {
		base := t.TempDir()
		home := filepath.Join(base, "home")
		downloads := filepath.Join(home, "Downloads")
		work := filepath.Join(home, "work")
		fakeTmp := filepath.Join(base, "fake-tmp")
		unsafeTmpGroup := filepath.Join(fakeTmp, "unsafe_0770")
		unsafeTmpWorld := filepath.Join(fakeTmp, "unsafe_0777")
		privTmp := filepath.Join(fakeTmp, "priv_0700")
		homeWorld := filepath.Join(home, "world_writable")
		for _, d := range []string{downloads, work, unsafeTmpGroup, unsafeTmpWorld, privTmp, homeWorld} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(unsafeTmpGroup, 0o770); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unsafeTmpWorld, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(homeWorld, 0o777); err != nil {
			t.Fatal(err)
		}
		dropGroup := filepath.Join(downloads, "drop_group")
		dropWorld := filepath.Join(downloads, "drop_world")
		dropHomeWorld := filepath.Join(downloads, "drop_home_world")
		dropPrivTmp := filepath.Join(downloads, "drop_priv_tmp")
		dropWork := filepath.Join(downloads, "drop_work")
		// Multi-hop symlink hopping through an unsafe temp dir back to safe work.
		tmpHop := filepath.Join(unsafeTmpGroup, "hop")
		dropMultiHop := filepath.Join(downloads, "drop_multihop")
		// Symlink inside private temp dir reached through home symlink.
		privTmpHop := filepath.Join(privTmp, "inner_hop")
		for _, link := range [][2]string{
			{unsafeTmpGroup, dropGroup},
			{unsafeTmpWorld, dropWorld},
			{homeWorld, dropHomeWorld},
			{privTmp, dropPrivTmp},
			{work, dropWork},
			{work, tmpHop},
			{tmpHop, dropMultiHop},
			{work, privTmpHop},
		} {
			if err := os.Symlink(link[0], link[1]); err != nil {
				t.Fatal(err)
			}
		}

		origRoots := downloadSharedTempRoots
		downloadSharedTempRoots = []string{"/private/var/tmp", "/private/tmp", "/var/tmp"}
		t.Cleanup(func() { downloadSharedTempRoots = origRoots })
		t.Setenv("TMPDIR", fakeTmp)

		opts := larkDownloadOpts{relaxedPath: true, cwd: work, home: home}
		for _, tc := range []struct {
			name string
			out  string
			want bool
		}{
			{"symlink to group-writable temp subdir", filepath.Join(dropGroup, "out.png"), false},
			{"symlink to group-writable temp subdir missing nested", filepath.Join(dropGroup, "newsub", "out.png"), false},
			{"symlink to world-writable temp subdir", filepath.Join(dropWorld, "out.png"), false},
			{"symlink to home non-sticky world-writable dir", filepath.Join(dropHomeWorld, "out.png"), false},
			{"multi-hop symlink through unsafe temp dir", filepath.Join(dropMultiHop, "out.png"), false},
			{"symlink inside private temp dir", filepath.Join(dropPrivTmp, "inner_hop", "out.png"), false},
			{"symlink to private temp dir", filepath.Join(dropPrivTmp, "out.png"), true},
			{"symlink to safe work dir", filepath.Join(dropWork, "out.png"), true},
		} {
			if got := safeRelaxedLarkDownloadOutput(tc.out, opts); got != tc.want {
				t.Errorf("%s (%s): got %v, want %v", tc.name, tc.out, got, tc.want)
			}
		}
	})

	t.Run("case-folded startup paths and macOS LaunchAgents are rejected", func(t *testing.T) {
		n, fh, home, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		for _, tc := range []struct {
			name string
			out  string
		}{
			{"upper .CONFIG", "~/.CONFIG/git/config"},
			{"mixed .Config", "~/.Config/app/settings.json"},
			{"upper .LOCAL/bin", "~/.LOCAL/bin/git"},
			{"mixed .local/BIN", "~/.local/BIN/git"},
			{"upper .LOCAL/BIN", "~/.LOCAL/BIN/tool"},
			{"macOS LaunchAgents", "~/Library/LaunchAgents/com.example.agent.plist"},
			{"lowercase launchagents", "~/library/launchagents/com.example.agent.plist"},
			{"upper LIBRARY LaunchAgents", "~/LIBRARY/LaunchAgents/com.example.agent.plist"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := len(fh.interactions())
				res, err := n.larkCheckOutcome(context.Background(), testThread, work, dl+" --output "+tc.out,
					proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if res.decision == "allow" {
					t.Fatalf("%s (%s) was auto-allowed; want confirm or deny", tc.name, tc.out)
				}
				if len(fh.interactions()) == before && res.decision != "deny" {
					t.Fatalf("%s (%s): decision=%q with no card", tc.name, tc.out, res.decision)
				}
			})
		}

		// Direct unit checks for case-folded home prefix and safe sibling paths.
		if !isSystemOrShellStartupPath("/users/alice/.bashrc", "/Users/Alice") {
			t.Fatal("case-folded home prefix dotfile must be rejected")
		}
		if !isSystemOrShellStartupPath("/USERS/ALICE/.CONFIG/fish/config.fish", "/Users/Alice") {
			t.Fatal("case-folded home prefix .CONFIG must be rejected")
		}
		if !isSystemOrShellStartupPath("/users/alice/Library/LaunchAgents/a.plist", "/Users/Alice") {
			t.Fatal("case-folded home prefix LaunchAgents must be rejected")
		}
		if isSystemOrShellStartupPath(filepath.Join(home, "Library", "Caches", "img.png"), home) {
			t.Fatal("~/Library/Caches should not be treated as a startup path")
		}
		if isSystemOrShellStartupPath(filepath.Join(home, ".local", "share", "img.png"), home) {
			t.Fatal("~/.local/share should not be treated as a startup path")
		}
	})

	t.Run("symlinked dir to other-owner temp subdir and safeLarkCLITempOutput existing file owner", func(t *testing.T) {
		base := t.TempDir()
		home := filepath.Join(base, "home")
		downloads := filepath.Join(home, "Downloads")
		fakeTmp := filepath.Join(base, "fake-tmp")
		otherTmpDir := filepath.Join(fakeTmp, "other_user_dir")
		for _, d := range []string{downloads, otherTmpDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		dropOther := filepath.Join(downloads, "drop_other")
		if err := os.Symlink(otherTmpDir, dropOther); err != nil {
			t.Fatal(err)
		}

		uid := os.Geteuid()
		roots := downloadTempRootsFor([]string{"/private/var/tmp", "/private/tmp", "/var/tmp"}, fakeTmp)
		samePath := func(a, b string) bool {
			ca, cb := filepath.Clean(a), filepath.Clean(b)
			return ca == cb || realPath(ca) == realPath(cb)
		}
		otherOwnerOf := func(info os.FileInfo, p string) fileOwner {
			if samePath(p, otherTmpDir) {
				return fileOwner{uid: uid + 1, ok: true}
			}
			return fileInfoSys(info, p)
		}
		if safeDownloadFilesystemTargetWith(filepath.Join(dropOther, "out.png"), uid, otherOwnerOf, roots) {
			t.Fatal("symlink into another user's temp subdir must be rejected")
		}
		if !safeDownloadFilesystemTargetWith(filepath.Join(dropOther, "out.png"), uid, fileInfoSys, roots) {
			t.Fatal("symlink into current user's private temp subdir should be allowed")
		}

		// Defect 5: safeLarkCLITempOutput must verify ownership of an existing regular target file.
		resDir := filepath.Join(fakeTmp, "lark-im-resources")
		if err := os.MkdirAll(resDir, 0o700); err != nil {
			t.Fatal(err)
		}
		existing := filepath.Join(resDir, "image.png")
		if err := os.WriteFile(existing, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if !safeLarkCLITempOutputForUID(existing, uid, fileInfoSys) {
			t.Fatal("existing regular file owned by current user should be allowed")
		}
		fileOwnedByOther := func(info os.FileInfo, p string) fileOwner {
			if samePath(p, existing) {
				return fileOwner{uid: uid + 1, ok: true}
			}
			return fileInfoSys(info, p)
		}
		if safeLarkCLITempOutputForUID(existing, uid, fileOwnedByOther) {
			t.Fatal("existing regular file owned by another user must be rejected")
		}
		fileOwnerUnknown := func(info os.FileInfo, p string) fileOwner {
			if samePath(p, existing) {
				return fileOwner{}
			}
			return fileInfoSys(info, p)
		}
		if safeLarkCLITempOutputForUID(existing, uid, fileOwnerUnknown) {
			t.Fatal("existing regular file with unknown owner must be rejected")
		}
	})
}
