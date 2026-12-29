package setupservice

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
)

// The socket unit is hub-systemd.sh's (keep the two in step); FreeBind only with an address-bound listener.
func TestHubUnitsMatchHubSystemd(t *testing.T) {
	want := "[Unit]\nDescription=Persona hub's listening sockets (docs/operations/hub-restart.md)\n\n[Socket]\nListenStream=18660\nListenStream=18662\n" +
		"Backlog=4096\nNoDelay=true\nService=personad.service\n\n[Install]\nWantedBy=sockets.target\n"
	if got := HubSocketUnit([]string{":18660", ":18662"}); got != want {
		t.Fatalf("socket:\n%s", got)
	}
	svc := HubServiceUnit("/home/someone/.persona", false, true, false)
	for _, line := range []string{
		"Description=Persona hub (personad)",
		`ExecStart="/home/someone/.persona/bin/personad" hub`,
		"Wants=personad.socket",
		"OOMPolicy=continue",
		"MemoryLow=1536M",
		"CPUWeight=1000",
		"IOWeight=1000",
		"OOMScoreAdjust=100",
		`Environment="PERSONA_HOME=/home/someone/.persona"`,
		"Restart=always",
	} {
		if !strings.Contains(svc, line+"\n") {
			t.Fatalf("no %q in:\n%s", line, svc)
		}
	}
	// Older systemd (<243) does not support OOMPolicy=; other directives stay intact.
	oldSvc := HubServiceUnitForSystemd("/home/someone/.persona", false, true, false, 241)
	if strings.Contains(oldSvc, "OOMPolicy=") {
		t.Fatalf("systemd < 243 must omit OOMPolicy=:\n%s", oldSvc)
	}
	for _, line := range []string{"MemoryLow=1536M", "CPUWeight=1000", "IOWeight=1000", "OOMScoreAdjust=100"} {
		if !strings.Contains(oldSvc, line+"\n") {
			t.Fatalf("old systemd missing %q:\n%s", line, oldSvc)
		}
	}
	// hub-systemd.sh's for a unit that runs persona-hub.
	svc = HubServiceUnit("/home/someone/.persona", true, true, false)
	for _, line := range []string{"Description=Persona hub (persona-hub)", `ExecStart="/home/someone/.persona/bin/persona-hub" run`, "Wants=personad.socket", "OOMPolicy=continue", "MemoryLow=1536M"} {
		if !strings.Contains(svc, line+"\n") {
			t.Fatalf("no %q in:\n%s", line, svc)
		}
	}
}

func TestLaunchdJob(t *testing.T) {
	job, ok := updateprogram.ParseLaunchdJob([]byte(`<plist version="1.0"><dict><key>Label</key><string>a.b</string><key>Program</key><string>/x/personad</string><key>RunAtLoad</key><true/></dict></plist>`))
	if !ok || job.Label() != "a.b" || !slices.Equal(job.Args(), []string{"/x/personad"}) || job.Disabled() {
		t.Fatalf("%+v %v", job, ok)
	}
	// Program is what runs; ProgramArguments[0] only names it.
	job, ok = updateprogram.ParseLaunchdJob([]byte(`<plist version="1.0"><dict><key>Program</key><string>/x/persona-hub</string><key>ProgramArguments</key><array><string>/x/personad</string><string>hub</string></array><key>Disabled</key><true/></dict></plist>`))
	if !ok || !slices.Equal(job.Args(), []string{"/x/persona-hub", "hub"}) || !job.Disabled() {
		t.Fatalf("%+v %v", job, ok)
	}
	if _, ok := updateprogram.ParseLaunchdJob([]byte("bplist00")); ok {
		t.Fatal("binary plist parsed")
	}
}
