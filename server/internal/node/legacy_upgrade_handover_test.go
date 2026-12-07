//go:build !windows

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
)

// TestLegacyUpgradeReclaimsUnrecordedCompanionAndStartsFresh reproduces upgrading a pre-session_host_v1
// node (which writes neither a handover snapshot nor companion records) with a companion runtime runner
// into a current session_host_v1 node. Both subcases (the old companion already exited leaving stale
// runner files, and the old companion still running without a handover record) reclaim the predecessor's
// runner at startup, start a fresh companion runner under the new node, report session_host_v1 without
// legacy node_hot_update_v1, and allow node.update.confirm.
func TestLegacyUpgradeReclaimsUnrecordedCompanionAndStartsFresh(t *testing.T) {
	for _, tc := range []struct {
		name        string
		stopOld     bool
		wantReclaim string
	}{
		{name: "stale_companion_runner", stopOld: true, wantReclaim: "reclaimed at startup (stale)"},
		{name: "live_companion_runner", stopOld: false, wantReclaim: "reclaimed at startup (stopped)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetRunnerHandover(t)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()

			// Predecessor ran without handover (handover gate closed): launch a real agy companion
			// runner so its metadata/socket live under dataDir, with no handover snapshot, no
			// companion record, and no update.json.
			dir := t.TempDir()
			data := agyCompanionTestDir(t)
			socket := filepath.Join(dir, "runtime.sock")
			marks := filepath.Join(dir, "marks")
			oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
			t.Cleanup(func() { findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe })
			agyBridgeProbeEvery = 10 * time.Millisecond
			findAgyExecutable = func() string { return "/opt/agent/bin/agy" }
			agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
				script := fmt.Sprintf("echo start >> %q; trap 'echo stopped >> %q; exit 0' TERM; while :; do sleep 0.02; done", marks, marks)
				return exec.Command("/bin/sh", "-c", script), nil
			}

			oldPlatform := handoverPlatformSupported
			handoverPlatformSupported = false
			oldHost := NewRuntimeHost("v1", socket)
			oldHost.setAgyBridge(true)
			waitFor(t, "legacy companion started", func() bool { return slices.Equal(starts(marks), []string{"start"}) })
			var oldConv string
			var oldRunner *runnerProcess
			waitFor(t, "legacy companion supervised", func() bool {
				liveCompanions.Range(func(k, v any) bool {
					if c := v.(*hostedCompanion); c.runner.runtime == agyCompanionRuntime && c.runner.childPID > 0 {
						oldConv = k.(string)
						oldRunner = c.runner
						return false
					}
					return true
				})
				return oldConv != ""
			})
			oldMeta := oldRunner.meta
			if _, err := os.Stat(companionRecordPath(data, oldConv)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("legacy predecessor wrote companion record unexpectedly: %v", err)
			}

			if tc.stopOld {
				// Simulate a legacy node exiting: stop the companion process and leave stale
				// runner metadata on disk, matching the "reclaimed at startup (stale)" field log.
				oldHost.setAgyBridge(false)
				waitFor(t, "legacy companion exited", func() bool {
					return !(osproc.ProcIdentity{Start: oldMeta.StartTime}).StillIs(oldMeta.PID)
				})
				rawMeta, err := json.Marshal(oldMeta)
				if err != nil {
					t.Fatal(err)
				}
				staleDir := filepath.Dir(oldMeta.Socket)
				if err := os.MkdirAll(staleDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(staleDir, oldConv+".json"), rawMeta, 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				// Simulate a legacy predecessor exec'ing while its companion runner stayed alive
				// without writing any handover snapshot or companion record.
				oldRunner.handedOff.Store(true)
				_ = oldRunner.client.Close()
				<-oldRunner.done
				oldRunner.streams.halt()
				oldHost.setAgyBridge(false)
			}
			handoverPlatformSupported = oldPlatform

			// Also leave a second stale runner record (e.g. from an earlier run), mirroring the
			// field deployment where multiple runner records were reclaimed at startup.
			staleExtra := "agyc-deadbeef"
			staleExtraMeta := runnerproto.Metadata{
				Conv:      staleExtra,
				Runtime:   agyCompanionRuntime,
				PID:       1 << 22,
				StartTime: "stale-start",
				Socket:    filepath.Join(filepath.Dir(oldMeta.Socket), staleExtra+".sock"),
			}
			rawExtra, err := json.Marshal(staleExtraMeta)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(oldMeta.Socket), staleExtra+".json"), rawExtra, 0o600); err != nil {
				t.Fatal(err)
			}

			// Successor (current session_host_v1 build) starts on target version v2.
			var logMu sync.Mutex
			var logs []string
			logf := func(format string, args ...any) {
				logMu.Lock()
				logs = append(logs, fmt.Sprintf(format, args...))
				logMu.Unlock()
			}
			adoptOrReclaimRunnersIn(ctx, data, "v2", logf)
			joined := strings.Join(logs, "\n")
			if !strings.Contains(joined, tc.wantReclaim) {
				t.Fatalf("startup logs %q do not contain %q", joined, tc.wantReclaim)
			}
			if !strings.Contains(joined, "reclaimed at startup (stale)") {
				t.Fatalf("startup logs %q missing extra stale reclaim", joined)
			}
			if (osproc.ProcIdentity{Start: oldMeta.StartTime}).StillIs(oldMeta.PID) {
				t.Fatalf("predecessor companion runner pid %d still running after reclaim", oldMeta.PID)
			}

			// New RuntimeHost starts a fresh companion runner and writes its companion record so
			// subsequent session_host_v1 updates preserve it.
			nextHost := NewRuntimeHost("v2", socket)
			nextHost.EnableAutoCompanions()
			nextHost.setAgyBridge(true)
			t.Cleanup(func() { nextHost.setAgyBridge(false) })

			var newConv string
			waitFor(t, "fresh companion started by successor", func() bool {
				liveCompanions.Range(func(k, v any) bool {
					if c := v.(*hostedCompanion); c.runner.runtime == agyCompanionRuntime && c.runner.childPID > 0 && k.(string) != oldConv {
						newConv = k.(string)
						return false
					}
					return true
				})
				return newConv != ""
			})
			if _, err := os.Stat(companionRecordPath(data, newConv)); err != nil {
				t.Fatalf("fresh companion record missing for future handovers: %v", err)
			}

			// Successor's resident Node runs installRunnerAdoptions, advertises session_host_v1,
			// reports nil handover/counters (no snapshot/tx from predecessor), and accepts confirm.
			bf := residentFixture(t, data, "v2")
			bf.n.runtimeHost = nextHost
			bf.n.installRunnerAdoptions()

			info := bf.n.info(ctx)
			if !slices.Contains(info.Capabilities, nodeproto.SessionHost) {
				t.Fatalf("successor capabilities = %v, want %s", info.Capabilities, nodeproto.SessionHost)
			}
			if slices.Contains(info.Capabilities, nodeproto.NodeHotUpdate) {
				t.Fatalf("successor unexpectedly announced retired %s: %v", nodeproto.NodeHotUpdate, info.Capabilities)
			}
			if !info.Instance.Valid() || info.Version != "v2" {
				t.Fatalf("successor identity = version %q instance %+v", info.Version, info.Instance)
			}
			if info.Handover != nil || info.RunnersBefore != nil || info.RunnersReattached != nil {
				t.Fatalf("expected nil handover/counts after legacy predecessor, got handover=%+v before=%v reattached=%v",
					info.Handover, info.RunnersBefore, info.RunnersReattached)
			}
			if _, err := bf.n.handleUpdate(ctx, "node.update.confirm", json.RawMessage(`{"version":"v2"}`)); err != nil {
				t.Fatalf("node.update.confirm refused on healthy legacy->session_host_v1 successor: %v", err)
			}
		})
	}
}

// TestLegacyHotUpdateUpgradeAdoptsClaudeAndReplacesUnrecordedCompanion verifies that when a
// legacy node_hot_update_v1 predecessor (no session_host_v1, no v2 snapshot, no companion record)
// leaves both a live Claude conversation (with its v1 handover record and update.json) and an
// unrecorded live companion runner, the session_host_v1 successor adopts the Claude conversation,
// reclaims and restarts the companion runner without racing verification, and confirms. When the
// Claude conversation runner is lost instead, node.update.confirm stays refused with before=1/reattached=0.
func TestLegacyHotUpdateUpgradeAdoptsClaudeAndReplacesUnrecordedCompanion(t *testing.T) {
	t.Run("claude_adopted_and_companion_restarted", func(t *testing.T) {
		resetRunnerHandover(t)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		data := agyCompanionTestDir(t)
		socket := filepath.Join(t.TempDir(), "runtime.sock")
		marks := filepath.Join(t.TempDir(), "marks")
		oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
		t.Cleanup(func() { findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe })
		agyBridgeProbeEvery = 10 * time.Millisecond
		findAgyExecutable = func() string { return "/opt/agent/bin/agy" }
		agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
			script := fmt.Sprintf("echo start >> %q; trap 'echo stopped >> %q; exit 0' TERM; while :; do sleep 0.02; done", marks, marks)
			return exec.Command("/bin/sh", "-c", script), nil
		}

		// Start a real Claude conversation runner and an unrecorded companion runner on predecessor v1.
		a := residentFixture(t, data, "v1")
		writeScript(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+fakeCLI, 0o700)
		convID := newUUID()
		p, err := a.n.spawnClaude(convID, t.TempDir(), "claude", false, false, cliExec())
		if err != nil {
			t.Fatal(err)
		}
		a.n.mu.Lock()
		a.n.procs[convID] = p
		a.n.mu.Unlock()
		if err := p.control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": "default"}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.stdin.Write([]byte("{\"type\":\"user\"}\n")); err != nil {
			t.Fatal(err)
		}
		cliWait(t, "first Claude turn answered on legacy node", func() bool { return deltaHellos(a) >= 1 })

		oldHost := NewRuntimeHost("v1", socket)
		oldHost.setAgyBridge(true)
		waitFor(t, "predecessor companion started", func() bool { return slices.Equal(starts(marks), []string{"start"}) })
		var oldCompConv string
		var oldCompRunner *runnerProcess
		waitFor(t, "predecessor companion supervised", func() bool {
			liveCompanions.Range(func(k, v any) bool {
				if c := v.(*hostedCompanion); c.runner.runtime == agyCompanionRuntime && c.runner.childPID > 0 {
					oldCompConv = k.(string)
					oldCompRunner = c.runner
					return false
				}
				return true
			})
			return oldCompConv != ""
		})

		// Simulate a legacy node_hot_update_v1 exit (pre-v2 snapshot, pre-companion record):
		// write update.json and the Claude v1 handover record, remove the companion record,
		// and detach both runners without writing run/handover/gen-1.json.
		if err := writeRunnerRecord(data, p.snapshot(p.runner.appliedCursor(), nil), nil); err != nil {
			t.Fatal(err)
		}
		if err := writeRunnerTx(data, &runnerTx{
			ID:       "u-legacy",
			Target:   "v2",
			From:     "v1",
			Runners:  []string{convID},
			Outcomes: map[string]string{convID: "handed_over"},
			Exited:   true,
		}); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(companionRecordPath(data, oldCompConv))
		killNodeOf(a, p)
		oldCompRunner.handedOff.Store(true)
		_ = oldCompRunner.client.Close()
		<-oldCompRunner.done
		oldCompRunner.streams.halt()
		oldHost.setAgyBridge(false)

		// Successor v2 adopts Claude via importLegacyRunnerRecords and reclaims the unrecorded companion.
		bf := residentFixture(t, data, "v2")
		adoptOrReclaimRunnersIn(ctx, data, "v2", func(string, ...any) {})
		nextHost := NewRuntimeHost("v2", socket)
		nextHost.EnableAutoCompanions()
		nextHost.setAgyBridge(true)
		t.Cleanup(func() { nextHost.setAgyBridge(false) })
		bf.n.runtimeHost = nextHost

		bf.n.installRunnerAdoptions()
		adopted := bf.n.keeper.adopt(bf.n)
		bf.n.resumeAssistants(adopted)
		if len(adopted) != 1 || adopted[0].id != convID {
			t.Fatalf("adopted Claude conversations = %v, want [%s]", adopted, convID)
		}
		t.Cleanup(func() { adopted[0].stop() })

		// Fresh companion starts cleanly once adoption finishes.
		waitFor(t, "successor started fresh companion", func() bool {
			found := false
			liveCompanions.Range(func(k, v any) bool {
				if c := v.(*hostedCompanion); c.runner.runtime == agyCompanionRuntime && c.runner.childPID > 0 && k.(string) != oldCompConv {
					found = true
					return false
				}
				return true
			})
			return found
		})

		info := bf.n.info(ctx)
		if !slices.Contains(info.Capabilities, nodeproto.SessionHost) {
			t.Fatalf("capabilities = %v, want %s", info.Capabilities, nodeproto.SessionHost)
		}
		if info.RunnersBefore == nil || info.RunnersReattached == nil || *info.RunnersBefore != 1 || *info.RunnersReattached != 1 {
			t.Fatalf("counts = %v / %v, want 1 / 1", info.RunnersBefore, info.RunnersReattached)
		}
		if info.Handover == nil || !info.Handover.Committed() || info.Handover.Update != "u-legacy" || info.Handover.Before != 1 || info.Handover.Reattached != 1 {
			t.Fatalf("handover report = %+v, want committed 1/1 for u-legacy", info.Handover)
		}
		if _, err := bf.n.handleUpdate(ctx, "node.update.confirm", json.RawMessage(`{"version":"v2"}`)); err != nil {
			t.Fatalf("node.update.confirm failed after adopting Claude conversation: %v", err)
		}
		// Adopted Claude conversation continues serving turns on the successor.
		if _, err := adopted[0].stdin.Write([]byte("{\"type\":\"user\"}\n")); err != nil {
			t.Fatal(err)
		}
		cliWait(t, "turn answered through adopted Claude conversation on v2", func() bool { return deltaHellos(bf) >= 1 })
	})

	t.Run("zero_claude_and_companion_restarted", func(t *testing.T) {
		resetRunnerHandover(t)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		data := agyCompanionTestDir(t)
		socket := filepath.Join(t.TempDir(), "runtime.sock")
		marks := filepath.Join(t.TempDir(), "marks")
		oldFind, oldCmd, oldProbe := findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery
		t.Cleanup(func() { findAgyExecutable, agyBridgeCommand, agyBridgeProbeEvery = oldFind, oldCmd, oldProbe })
		agyBridgeProbeEvery = 10 * time.Millisecond
		findAgyExecutable = func() string { return "/opt/agent/bin/agy" }
		agyBridgeCommand = func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
			script := fmt.Sprintf("echo start >> %q; trap 'echo stopped >> %q; exit 0' TERM; while :; do sleep 0.02; done", marks, marks)
			return exec.Command("/bin/sh", "-c", script), nil
		}

		// Predecessor with node_hot_update_v1 (no session_host_v1), 0 Claude conversations,
		// 1 live unrecorded companion runner: writes update.json with empty Runners and no v2 snapshot.
		oldHost := NewRuntimeHost("v1", socket)
		oldHost.setAgyBridge(true)
		waitFor(t, "predecessor companion started", func() bool { return slices.Equal(starts(marks), []string{"start"}) })
		var oldCompConv string
		var oldCompRunner *runnerProcess
		waitFor(t, "predecessor companion supervised", func() bool {
			liveCompanions.Range(func(k, v any) bool {
				if c := v.(*hostedCompanion); c.runner.runtime == agyCompanionRuntime && c.runner.childPID > 0 {
					oldCompConv = k.(string)
					oldCompRunner = c.runner
					return false
				}
				return true
			})
			return oldCompConv != ""
		})
		if err := writeRunnerTx(data, &runnerTx{ID: "u-empty-legacy", Target: "v2", From: "v1", Runners: []string{}, Exited: true}); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(companionRecordPath(data, oldCompConv))
		oldCompRunner.handedOff.Store(true)
		_ = oldCompRunner.client.Close()
		<-oldCompRunner.done
		oldCompRunner.streams.halt()
		oldHost.setAgyBridge(false)

		bf := residentFixture(t, data, "v2")
		adoptOrReclaimRunnersIn(ctx, data, "v2", func(string, ...any) {})
		nextHost := NewRuntimeHost("v2", socket)
		nextHost.EnableAutoCompanions()
		nextHost.setAgyBridge(true)
		t.Cleanup(func() { nextHost.setAgyBridge(false) })
		bf.n.runtimeHost = nextHost
		bf.n.installRunnerAdoptions()

		waitFor(t, "successor started fresh companion", func() bool {
			found := false
			liveCompanions.Range(func(k, v any) bool {
				if c := v.(*hostedCompanion); c.runner.runtime == agyCompanionRuntime && c.runner.childPID > 0 && k.(string) != oldCompConv {
					found = true
					return false
				}
				return true
			})
			return found
		})

		info := bf.n.info(ctx)
		if !slices.Contains(info.Capabilities, nodeproto.SessionHost) || slices.Contains(info.Capabilities, nodeproto.NodeHotUpdate) {
			t.Fatalf("capabilities = %v, want only %s", info.Capabilities, nodeproto.SessionHost)
		}
		if info.Handover != nil {
			t.Fatalf("expected nil handover without predecessor snapshot, got %+v", info.Handover)
		}
		if info.RunnersBefore == nil || info.RunnersReattached == nil || *info.RunnersBefore != 0 || *info.RunnersReattached != 0 {
			t.Fatalf("counts = %v / %v, want 0 / 0", info.RunnersBefore, info.RunnersReattached)
		}
		if _, err := bf.n.handleUpdate(ctx, "node.update.confirm", json.RawMessage(`{"version":"v2"}`)); err != nil {
			t.Fatalf("node.update.confirm failed: %v", err)
		}
	})

	t.Run("lost_claude_conversation_refuses_confirmation", func(t *testing.T) {
		resetRunnerHandover(t)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		data := agyCompanionTestDir(t)
		lostConv := newUUID()
		if err := writeRunnerRecord(data, runnerRecord{
			Conv:        lostConv,
			RunnerPID:   1 << 22,
			RunnerStart: "dead-runner",
			Launcher:    "claude",
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := writeRunnerTx(data, &runnerTx{
			ID:       "u-lost",
			Target:   "v2",
			From:     "v1",
			Runners:  []string{lostConv},
			Outcomes: map[string]string{lostConv: "handed_over"},
			Exited:   true,
		}); err != nil {
			t.Fatal(err)
		}

		bf := residentFixture(t, data, "v2")
		adoptOrReclaimRunnersIn(ctx, data, "v2", func(string, ...any) {})
		bf.n.installRunnerAdoptions()

		info := bf.n.info(ctx)
		if info.RunnersBefore == nil || info.RunnersReattached == nil || *info.RunnersBefore != 1 || *info.RunnersReattached != 0 {
			t.Fatalf("counts = %v / %v, want 1 / 0 when Claude runner was lost", info.RunnersBefore, info.RunnersReattached)
		}
		if _, err := bf.n.handleUpdate(ctx, "node.update.confirm", json.RawMessage(`{"version":"v2"}`)); !errors.Is(err, errRunnerHandoverIncomplete) {
			t.Fatalf("node.update.confirm err = %v, want errRunnerHandoverIncomplete", err)
		}
	})
}
