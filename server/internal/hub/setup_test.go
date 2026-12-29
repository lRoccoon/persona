package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/i18n"
)

var updateGolden = flag.Bool("update-hubjson-golden", false, "rewrite testdata/hubjson/*.golden.json")

// pinSetupLang has SetupCommand print in l whatever the machine's locale says: no installer language, a terminal in l.
func pinSetupLang(t *testing.T, l i18n.Lang) {
	t.Helper()
	t.Setenv("PERSONA_INSTALL_LANG", "")
	for _, k := range i18n.TerminalEnv {
		t.Setenv(k, "")
	}
	t.Setenv("PERSONA_LANG", string(l))
}

func setupTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, k := range []string{"PERSONA_HOME", "PERSONA_LOCAL_NODE",
		"PERSONA_DATABASE_URL", "PERSONA_PUBLIC_URL", "PERSONA_LISTEN"} {
		t.Setenv(k, "")
	}
	return home
}

// realPath is p with symlinks resolved, as hubBinary returns the binary: macOS's default temp dir, where t.TempDir()
// goes without GOTMPDIR, is under /var, a symlink to /private/var.
func realPath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// normalizeHost takes this machine's host name and a generated token out of a config, for goldens.
func normalizeHost(s, token string) string {
	host, _ := os.Hostname()
	short := strings.Split(host, ".")[0]
	if token != "" {
		s = strings.ReplaceAll(s, token, "<generated token>")
	}
	s = strings.ReplaceAll(s, host, "<host>")
	if short != host {
		s = strings.ReplaceAll(s, `"`+short+`"`, `"<host>"`)
	}
	return s
}

// Old hub.json files load exactly as before: the new-install defaults (docs/assistant/onboarding.md 4.1) are not in
// defaultConfig(), so a file without "public" or "admin.first_setup" gets no TLS and no LAN setup code.
func TestLegacyHubJSONLoadsUnchanged(t *testing.T) {
	for _, name := range []string{"dbsh-only", "handwritten-no-public"} {
		t.Run(name, func(t *testing.T) {
			home := setupTestHome(t)
			in, err := os.ReadFile(filepath.Join("testdata", "hubjson", name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(home, ".persona")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "hub.json"), in, 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfig()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Public.TLSListen != "" || cfg.Admin.FirstSetup != "" {
				t.Fatalf("new-install defaults leaked into an old file: public %+v admin %+v", cfg.Public, cfg.Admin)
			}
			loaded, _ := json.MarshalIndent(cfg, "", "  ")
			file, _ := os.ReadFile(filepath.Join(dir, "hub.json"))
			generated := ""
			if !bytes.Contains(in, []byte(`"token"`)) {
				generated = cfg.Token
			}
			got := "// the config the hub runs with\n" + normalizeHost(string(loaded), generated) +
				"\n// hub.json after loading\n" + normalizeHost(string(file), generated) + "\n"
			golden := filepath.Join("testdata", "hubjson", name+".golden.json")
			if *updateGolden {
				if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run go test -run TestLegacyHubJSONLoadsUnchanged -update-hubjson-golden)", err)
			}
			if got != string(want) {
				t.Fatalf("an old hub.json loads differently now:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestNewInstallDefaultsAreNotDefaults(t *testing.T) {
	setupTestHome(t)
	d := defaultConfig()
	if d.Public.TLSListen != "" || d.Admin.FirstSetup != "" {
		t.Fatalf("defaultConfig has new-install defaults: %+v %+v", d.Public, d.Admin)
	}
	lan := ip4(192, 168, 1, 20)
	n := newInstallConfig(installInputs{lanIP: lan, listen: ":18660", tls: ":18662", agents: true})
	if n.Public.TLSListen != lan+":18662" || n.PublicURL != "http://"+lan+":18660" || n.Admin.FirstSetup != "code" || len(n.Machines) != 1 {
		t.Fatalf("new install: %+v %s %+v %+v", n.Public, n.PublicURL, n.Admin, n.Machines)
	}
	if n := newInstallConfig(installInputs{lanIP: lan, listen: ":18660", tls: ":18662", outside: true}); n.Public.TLSListen != ":18662" || len(n.Machines) != 0 || n.Machines == nil {
		t.Fatalf("outside, no agents: %+v %#v", n.Public, n.Machines)
	}
	if n := newInstallConfig(installInputs{listen: ":18660", tls: ":18662"}); n.Public.TLSListen != "" || !strings.Contains(n.PublicURL, ":18660") || n.InitialLocale != "" {
		t.Fatalf("no LAN address: TLS stays off: %+v %s %q", n.Public, n.PublicURL, n.InitialLocale)
	}
	if n := newInstallConfig(installInputs{listen: ":18660", tls: ":18662", locale: i18n.En}); n.InitialLocale != i18n.En || d.InitialLocale != "" {
		t.Fatalf("the install language: %q, default %q", n.InitialLocale, d.InitialLocale)
	}
}

// fakeHub answers what setup asks the running hub: health, endpoints, a pair code and a setup code, and the roster
// with the built-in manager online as a service of its own.
func fakeHub(t *testing.T, token *string, passwordSet bool) (port int) {
	t.Helper()
	return fakeHubWith(t, token, passwordSet, func() bool { return true })
}

// fakeHubWith is fakeHub with builtinOnline saying whether the built-in manager's service is on the bus.
func fakeHubWith(t *testing.T, token *string, passwordSet bool, builtinOnline func() bool) (port int) {
	t.Helper()
	mux := http.NewServeMux()
	auth := func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer "+*token }
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]any{"ok": true}) })
	mux.HandleFunc("GET /api/v1/endpoints", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r) {
			w.WriteHeader(401)
			return
		}
		writeJSON(w, map[string]any{"endpoints": []any{}})
	})
	mux.HandleFunc("POST /api/v1/auth/pair-codes", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r) {
			w.WriteHeader(401)
			return
		}
		writeJSON(w, map[string]any{"token": "jp_test", "url": "http://hub.example.com:1", "expires_at": time.Now().Add(10 * time.Minute)})
	})
	mux.HandleFunc("GET /api/v1/managers", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r) {
			w.WriteHeader(401)
			return
		}
		writeJSON(w, map[string]any{"managers": []federation.ManagerInfo{{ID: "assistant", Builtin: true, Online: builtinOnline(), Deploy: "service"}}})
	})
	mux.HandleFunc("POST /api/v1/admin/setup-code", func(w http.ResponseWriter, r *http.Request) {
		if passwordSet {
			writeErrCode(w, 409, "already_set", errors.New("set"))
			return
		}
		writeJSON(w, map[string]any{"code": "ABCD-EFGH", "expires_at": time.Now().Add(10 * time.Minute)})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ = strconv.Atoi(p)
	return port
}

type fakeCommands struct {
	calls   []string
	envs    []string
	replies map[string]fakeReply // by the call's prefix
}

type fakeReply struct {
	out string
	err bool
}

func (f *fakeCommands) run(_ context.Context, env []string, name string, args ...string) ([]byte, error) {
	call := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, call)
	f.envs = append(f.envs, env...)
	best := ""
	for prefix := range f.replies {
		if strings.HasPrefix(call, prefix) && len(prefix) > len(best) {
			best = prefix
		}
	}
	if best == "" {
		return nil, nil
	}
	r := f.replies[best]
	if r.err {
		return []byte(r.out), errors.New("exit status 1")
	}
	return []byte(r.out), nil
}

func (f *fakeCommands) called(prefix string) bool {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func testSetupEnv(t *testing.T, home string, o setupOptions, cmds *fakeCommands, have ...string) (*setupEnv, *bytes.Buffer) {
	t.Helper()
	root := filepath.Join(home, ".persona")
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "personad"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("PERSONA_HUB_SOCKET", "")
	var out bytes.Buffer
	e := &setupEnv{
		home: home, root: root, goos: "linux", uid: 1000, user: "someone", out: &out, o: o,
		l:      i18n.ZhHans, // the tests read the zh-Hans wording, which must not change (#5520)
		run:    cmds.run,
		runTTY: func(context.Context, string, ...string) error { return errors.New("no terminal") },
		lookPath: func(name string) (string, error) {
			for _, h := range have {
				if h == name {
					return "/usr/bin/" + name, nil
				}
			}
			return "", errors.New("not found")
		},
		ask:          func(string) (bool, bool) { return false, false },
		lanIPv4:      func() string { return ip4(192, 168, 1, 20) },
		portFree:     func(int) bool { return true },
		exe:          func() (string, error) { return "/nonexistent", nil },
		pingDB:       func(context.Context, string) error { return nil },
		doctor:       func(context.Context, string, bool, i18n.Lang) []string { return nil },
		getenv:       func(string) string { return "" },
		sleep:        func(time.Duration) {},
		isContainer:  func() bool { return false },
		builtinCode:  func(context.Context, *Config) (string, error) { return "mi_setup", nil },
		voidCode:     func(context.Context, *Config, string) error { return nil },
		keptMachines: func(context.Context, *Config) (map[string]string, error) { return nil, nil },
		healthWait:   time.Second, dbWait: time.Second,
		dbContainer: setupDBContainer, dbVolume: setupDBVolume, dbPort: setupDBPort,
	}
	return e, &out
}

// A new install: the whole file with the new defaults, the database container db.sh would make, the socket units,
// and at the end the pair link and the admin URL with the setup code (--json: one object a line).
func TestSetupNewInstall(t *testing.T) {
	home := setupTestHome(t)
	var token string
	port := fakeHub(t, &token, false)
	cmds := &fakeCommands{replies: map[string]fakeReply{
		"docker ps -a":               {out: ""},
		"docker port":                {out: "127.0.0.1:18661\n"},
		"systemctl --user is-active": {err: true},
		"loginctl show-user":         {out: "no\n"},
		"loginctl enable-linger":     {err: true, out: "Access denied"},
		"docker info":                {out: "27.0\n"},
	}}
	o := setupOptions{listen: ":" + strconv.Itoa(port), tls: ":18662", json: true}
	e, out := testSetupEnv(t, home, o, cmds, "docker", "systemctl", "loginctl", "herdr")
	// The hub "starts" when the units do: the token is what setup wrote.
	e.pingDB = func(context.Context, string) error {
		cfg, _ := readHubJSON(e.root)
		raw, _ := cfg.Get("token")
		_ = json.Unmarshal(raw, &token)
		return nil
	}
	if err := e.setup(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var cfg Config
	b, _ := os.ReadFile(filepath.Join(e.root, "hub.json"))
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	lan := ip4(192, 168, 1, 20)
	if cfg.Public.TLSListen != lan+":18662" || cfg.PublicURL != "http://"+lan+":"+strconv.Itoa(port) || cfg.Admin.FirstSetup != "code" ||
		cfg.Token == "" || len(cfg.Machines) != 1 || !strings.HasPrefix(cfg.DatabaseURL, "postgres://persona:") || !strings.Contains(cfg.DatabaseURL, "@127.0.0.1:18661/persona") {
		t.Fatalf("hub.json: %s", b)
	}
	if fi, _ := os.Stat(filepath.Join(e.root, "hub.json")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("hub.json mode %v", fi.Mode())
	}
	// db.sh's container, the password through the environment only.
	run := ""
	for _, c := range cmds.calls {
		if strings.HasPrefix(c, "docker run") {
			run = c
		}
	}
	if !strings.Contains(run, "--name persona-postgres") || !strings.Contains(run, "-v persona-pgdata:/var/lib/postgresql") ||
		!strings.Contains(run, "-p 127.0.0.1:18661:5432") || !strings.HasSuffix(run, "postgres:18-alpine postgres -c wal_compression=lz4 -c checkpoint_timeout=15min -c checkpoint_completion_target=0.9 -c max_wal_size=1GB -c max_connections=200 -c superuser_reserved_connections=5 -c client_connection_check_interval=1s") || strings.Contains(run, "POSTGRES_PASSWORD=") {
		t.Fatalf("docker run: %q", run)
	}
	if len(cmds.envs) != 3 || !strings.HasPrefix(cmds.envs[0], "POSTGRES_PASSWORD=") {
		t.Fatalf("password env: %v", cmds.envs)
	}
	// The built-in manager: its own service, bound by the manager's program with the code in its environment only.
	if cfg.Assistant.Mode != AssistantModeService {
		t.Fatalf("assistant.mode %q:\n%s", cfg.Assistant.Mode, b)
	}
	install := filepath.Join(e.root, "bin", "personad") + " manager install --builtin --join http://127.0.0.1:" + strconv.Itoa(port)
	if !cmds.called(install) || strings.Join(cmds.envs[1:], " ") != "PERSONA_HOME="+e.root+" PERSONA_MANAGER_CODE=mi_setup" {
		t.Fatalf("manager install: %v %v", cmds.calls, cmds.envs)
	}
	for _, c := range cmds.calls {
		if strings.Contains(c, "mi_setup") {
			t.Fatalf("the code on a command line: %q", c)
		}
	}
	// hub-systemd.sh's units; the TLS address is bound, so FreeBind.
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	socket, _ := os.ReadFile(filepath.Join(unitDir, "personad.socket"))
	if !strings.Contains(string(socket), "ListenStream="+strconv.Itoa(port)+"\nListenStream="+lan+":18662\n") || !strings.Contains(string(socket), "FreeBind=true") {
		t.Fatalf("socket unit:\n%s", socket)
	}
	for _, c := range []string{"systemctl --user daemon-reload", "systemctl --user enable personad", "systemctl --user stop personad.socket personad", "systemctl --user enable personad.socket", "systemctl --user start personad.socket", "systemctl --user start personad"} {
		if !cmds.called(c) {
			t.Fatalf("no %q in %v", c, cmds.calls)
		}
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var steps []string
	for _, l := range lines[:len(lines)-1] {
		var s struct {
			Step   string `json:"step"`
			OK     bool   `json:"ok"`
			Detail string `json:"detail"`
			Next   string `json:"next"`
		}
		if err := json.Unmarshal([]byte(l), &s); err != nil || s.Step == "" || !s.OK {
			t.Fatalf("step line %q", l)
		}
		steps = append(steps, s.Step)
		if s.Step == "service" && !strings.Contains(s.Next, "sudo loginctl enable-linger someone") {
			t.Fatalf("linger not offered: %q", l)
		}
	}
	if strings.Join(steps, ",") != "config,database,service,health,manager,doctor" {
		t.Fatalf("steps %v", steps)
	}
	var done map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &done); err != nil || done["done"] != true ||
		!strings.HasPrefix(done["pair_url"].(string), "persona://pair?") ||
		done["admin_url"] != "http://"+lan+":"+strconv.Itoa(port)+"/admin#setup=ABCD-EFGH" || done["setup_code"] != "ABCD-EFGH" || done["expires_at"] == "" {
		t.Fatalf("done line %q", lines[len(lines)-1])
	}
	// Again: nothing changes, nothing restarts.
	before, _ := os.ReadFile(filepath.Join(e.root, "hub.json"))
	cmds.calls = nil
	cmds.replies["systemctl --user is-active"] = fakeReply{}
	cmds.replies["loginctl show-user"] = fakeReply{out: "yes\n"}
	out.Reset()
	if err := e.setup(context.Background()); err != nil {
		t.Fatalf("again: %v\n%s", err, out)
	}
	if after, _ := os.ReadFile(filepath.Join(e.root, "hub.json")); string(after) != string(before) {
		t.Fatalf("second run changed hub.json:\n%s\n%s", before, after)
	}
	if cmds.called("systemctl --user restart") || cmds.called("systemctl --user stop") || cmds.called("docker run") {
		t.Fatalf("second run restarted things: %v", cmds.calls)
	}
	// An upgrade (install.sh --hub replaced bin/personad): the units are the same, the running hub is the old one.
	if err := os.WriteFile(filepath.Join(e.root, "bin", "personad"), []byte("#!/bin/sh\n# new\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmds.calls = nil
	out.Reset()
	if err := e.setup(context.Background()); err != nil {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	if !cmds.called("systemctl --user restart personad") || cmds.called("systemctl --user stop") {
		t.Fatalf("upgrade did not restart the hub: %v", cmds.calls)
	}
}

// A hub.json a hub already ran with (a token, no "public") keeps every byte: no TLS, no LAN setup code.
func TestSetupKeepsAnExistingHubJSON(t *testing.T) {
	home := setupTestHome(t)
	token := "handwritten-token"
	port := fakeHub(t, &token, true)
	cmds := &fakeCommands{replies: map[string]fakeReply{"loginctl show-user": {out: "yes\n"}}}
	e, out := testSetupEnv(t, home, setupOptions{listen: ":18660", tls: ":18662", listenSet: true}, cmds, "systemctl", "loginctl")
	file := `{"token":"handwritten-token","listen":":` + strconv.Itoa(port) + `","public_url":"http://hub.example.com:1","database_url":"postgres://x"}`
	if err := os.WriteFile(filepath.Join(e.root, "hub.json"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.setup(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(e.root, "hub.json")); string(b) != file {
		t.Fatalf("hub.json changed: %s", b)
	}
	socket, _ := os.ReadFile(filepath.Join(home, ".config", "systemd", "user", "personad.socket"))
	if strings.Contains(string(socket), "18662") || strings.Contains(string(socket), "FreeBind") {
		t.Fatalf("socket unit:\n%s", socket)
	}
	text := out.String()
	for _, want := range []string{"已有的值不改", "--listen、--tls 只用于新装", "管理员密码已经设过了", "http://" + ip4(192, 168, 1, 20) + ":" + strconv.Itoa(port) + "/admin\n", "persona://pair?"} {
		if !strings.Contains(text, want) {
			t.Fatalf("no %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "#setup=") {
		t.Fatalf("a setup code with the password set:\n%s", text)
	}
}

// A hub installed before claude / herdr (#4083): rerunning setup once they are there adds this machine while hub.json
// has "machines": [] (including in a container when PERSONA_LOCAL_NODE!=0), and restarts the hub; never with
// PERSONA_LOCAL_NODE=0, without herdr/claude, over existing machines, or while a manager keeps any machine.
func TestSetupAddsTheLocalMachineLater(t *testing.T) {
	for _, c := range []struct {
		name, prog, machines  string
		localNode0, container bool
		kept                  map[string]string
		keptErr, dbStopped    bool
		want                  string // the one machine's kind afterwards, "" for none
	}{
		{name: "empty list, claude", prog: "claude", machines: `,"machines":[]`, want: "local"},
		{name: "empty list, herdr", prog: "herdr", machines: `,"machines":[]`, want: "local"},
		{name: "empty list, no agents", machines: `,"machines":[]`},
		{name: "PERSONA_LOCAL_NODE=0", prog: "claude", machines: `,"machines":[]`, localNode0: true},
		{name: "in a container, claude", prog: "claude", machines: `,"machines":[]`, container: true, want: "local"},
		{name: "in a container, herdr", prog: "herdr", machines: `,"machines":[]`, container: true, want: "local"},
		{name: "in a container, no agents", machines: `,"machines":[]`, container: true},
		{name: "in a container, PERSONA_LOCAL_NODE=0", prog: "claude", machines: `,"machines":[]`, container: true, localNode0: true},
		{name: "machines listed", prog: "claude", machines: `,"machines":[{"id":"remote1","name":"remote1","kind":"ssh"}]`, want: "ssh"},
		{name: "a manager keeps this machine", prog: "claude", machines: `,"machines":[]`, kept: map[string]string{"host1": "assistant"}},
		{name: "a manager keeps another machine", prog: "claude", machines: `,"machines":[]`, kept: map[string]string{"remote1": "mgr-b"}},
		{name: "who keeps what does not read", prog: "claude", machines: `,"machines":[]`, keptErr: true},
		{name: "the database was stopped", prog: "claude", machines: `,"machines":[]`, dbStopped: true, want: "local"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := setupTestHome(t)
			token := "existing-token"
			port := fakeHub(t, &token, true)
			cmds := &fakeCommands{replies: map[string]fakeReply{"loginctl show-user": {out: "yes\n"}}}
			e, out := testSetupEnv(t, home, setupOptions{listen: ":18660", tls: ":18662"}, cmds, "systemctl", "loginctl", c.prog)
			e.getenv = func(k string) string {
				if k == "PERSONA_LOCAL_NODE" && c.localNode0 {
					return "0"
				}
				return ""
			}
			e.isContainer = func() bool { return c.container }
			if c.dbStopped {
				cmds.replies["docker ps -a"] = fakeReply{out: setupDBContainer + "\n"}
				e.pingDB = func(context.Context, string) error {
					if !cmds.called("docker start " + setupDBContainer) {
						return errors.New("connection refused")
					}
					return nil
				}
			}
			reads := 0
			e.keptMachines = func(_ context.Context, cfg *Config) (map[string]string, error) {
				reads++
				if cfg.DatabaseURL != "postgres://x" || (c.dbStopped && !cmds.called("docker start "+setupDBContainer)) {
					t.Errorf("who keeps what read before the database step: %q, calls %v", cfg.DatabaseURL, cmds.calls)
				}
				if c.keptErr {
					return nil, errors.New("connection refused")
				}
				return c.kept, nil
			}
			write := func(machines string) {
				file := `{"token":"existing-token","listen":":` + strconv.Itoa(port) + `","public_url":"http://hub.example.com:1","database_url":"postgres://x"` + machines + `}`
				if err := os.WriteFile(filepath.Join(e.root, "hub.json"), []byte(file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// A first run installs the service, so the second has nothing but the machine to restart the hub for.
			write(`,"machines":[{"id":"remote1","name":"remote1","kind":"ssh"}]`)
			if err := e.setup(context.Background()); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if reads != 0 {
				t.Fatalf("who keeps what read %d times over a hub.json that lists machines", reads)
			}
			write(c.machines)
			cmds.calls = nil
			cmds.replies["systemctl --user is-active"] = fakeReply{}
			out.Reset()
			if err := e.setup(context.Background()); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			var cfg Config
			if b, err := os.ReadFile(filepath.Join(e.root, "hub.json")); err != nil || json.Unmarshal(b, &cfg) != nil {
				t.Fatalf("hub.json: %v", err)
			}
			if len(cfg.Machines) > 1 || (len(cfg.Machines) == 1 && cfg.Machines[0].Kind != c.want) || (len(cfg.Machines) == 0) != (c.want == "") {
				t.Fatalf("machines %+v, want one %q", cfg.Machines, c.want)
			}
			added := c.want == "local"
			if strings.Contains(out.String(), "补上本机") != added || strings.Contains(out.String(), "hub.json 补了本机") != added ||
				cmds.called("systemctl --user restart personad") != added {
				t.Fatalf("added=%v: calls %v, output:\n%s", added, cmds.calls, out)
			}
			if wantReads := c.machines == `,"machines":[]` && !c.localNode0 && c.prog != ""; (reads == 1) != wantReads || reads > 1 {
				t.Fatalf("who keeps what read %d times, want it read: %v", reads, wantReads)
			}
			if said := strings.Contains(out.String(), "有问题｜配置：hub.json 里没有电脑，但读不了哪些电脑归管理者管（connection refused）"); said != c.keptErr {
				t.Fatalf("read failure said=%v, want %v:\n%s", said, c.keptErr, out)
			}
			// Fresh config() path: verify same container/agent/PERSONA_LOCAL_NODE rules for initial setup.
			if c.machines == `,"machines":[]` && !c.keptErr && !c.dbStopped && len(c.kept) == 0 {
				fe, fout := testSetupEnv(t, setupTestHome(t), setupOptions{listen: ":18660", tls: ":18662", noService: true}, &fakeCommands{}, c.prog)
				fe.getenv, fe.isContainer = e.getenv, e.isContainer
				if _, err := fe.config(); err != nil {
					t.Fatalf("fresh config: %v\n%s", err, fout)
				}
				var fcfg Config
				if b, err := os.ReadFile(filepath.Join(fe.root, "hub.json")); err != nil || json.Unmarshal(b, &fcfg) != nil {
					t.Fatalf("fresh hub.json: %v", err)
				} else if wantLocal := c.want == "local"; (len(fcfg.Machines) == 1 && fcfg.Machines[0].Kind == "local") != wantLocal || (!wantLocal && !bytes.Contains(b, []byte(`"machines": []`))) {
					t.Fatalf("fresh machines=%+v (wantLocal=%v) in %s", fcfg.Machines, wantLocal, b)
				}
			}
		})
	}
}

// Setup reads who keeps what as the hub does, from the hub's own settings and migrating nothing: a machine whose manager
// is gone does not count, none recorded reads as none, and so does a database without the hub's settings (a hub from
// before them); any other failure is one, naming the setting.
func TestSetupReadsTheKeptMachines(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set (scripts/test/test-server.sh runs this on the hub machine)")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	var before json.RawMessage
	if _, err := database.Setting(ctx, machinesKeptKey, &before); err != nil {
		t.Fatal(err)
	}
	put := func(v any) {
		if err := database.PutSetting(ctx, machinesKeptKey, v); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { put(before) })
	cfg := &Config{DatabaseURL: url}
	put(nil)
	if kept, err := keptMachines(ctx, cfg); err != nil || len(kept) != 0 {
		t.Fatalf("none recorded: %v %v", kept, err)
	}
	put(map[string]string{"host1": assistantwire.AssistantID, "remote1": "gone-" + randomHex(6)})
	if kept, err := keptMachines(ctx, cfg); err != nil || !maps.Equal(kept, map[string]string{"host1": assistantwire.AssistantID}) {
		t.Fatalf("kept %v %v, want host1 by the built-in manager only", kept, err)
	}
	put("not a map")
	if kept, err := keptMachines(ctx, cfg); err == nil || !strings.Contains(err.Error(), machinesKeptKey) {
		t.Fatalf("a value that does not read: %v %v, want an error naming %s", kept, err, machinesKeptKey)
	}

	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	schema := "setup_kept_" + randomHex(6)
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	u, err := neturl.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	if kept, err := keptMachines(ctx, &Config{DatabaseURL: u.String()}); err != nil || len(kept) != 0 {
		t.Fatalf("no hub_settings: %v %v, want nothing kept", kept, err)
	}
	var tables int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = $1`, schema).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("%d tables in %s afterwards (%v), want none: setup migrates nothing", tables, schema, err)
	}
}

// A hub listening on loopback only (#4484): the admin URL is the loopback one that opens, said to work on this
// machine only; the same --listen / --tls again says nothing about not changing them.
func TestSetupLoopbackHubAdminURL(t *testing.T) {
	home := setupTestHome(t)
	token := "handwritten-token"
	port := fakeHub(t, &token, false)
	listen := "127.0.0.1:" + strconv.Itoa(port)
	cmds := &fakeCommands{replies: map[string]fakeReply{"loginctl show-user": {out: "yes\n"}}}
	o := setupOptions{listen: listen, tls: "127.0.0.1:18662", listenSet: true, tlsSet: true}
	e, out := testSetupEnv(t, home, o, cmds, "systemctl", "loginctl")
	file := `{"token":"handwritten-token","listen":"` + listen + `","database_url":"postgres://x","public":{"tls_listen":"127.0.0.1:18662"}}`
	if err := os.WriteFile(filepath.Join(e.root, "hub.json"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.setup(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	text := out.String()
	for _, want := range []string{"http://" + listen + "/admin#setup=ABCD-EFGH\n", "只能在这台电脑上打开", "在这台电脑的浏览器里打开"} {
		if !strings.Contains(text, want) {
			t.Fatalf("no %q in:\n%s", want, text)
		}
	}
	for _, not := range []string{ip4(192, 168, 1, 20), "只用于新装", "用手机浏览器"} {
		if strings.Contains(text, not) {
			t.Fatalf("%q in:\n%s", not, text)
		}
	}
	// --json says so too.
	e.o.json = true
	out.Reset()
	if err := e.setup(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var done map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &done); err != nil || done["admin_local_only"] != true ||
		done["admin_url"] != "http://"+listen+"/admin#setup=ABCD-EFGH" {
		t.Fatalf("done line %q", lines[len(lines)-1])
	}
}

func TestSetupAdminURL(t *testing.T) {
	lan := ip4(192, 168, 1, 20)
	e := &setupEnv{l: i18n.ZhHans, lanIPv4: func() string { return lan }}
	for _, c := range []struct {
		listen, public, want string
		local                bool
	}{
		{":18660", "", "http://" + lan + ":18660/admin", false},
		{"0.0.0.0:18660", "", "http://" + lan + ":18660/admin", false},
		{"[::]:18660", "", "http://" + lan + ":18660/admin", false},
		{"127.0.0.1:18660", "", "http://127.0.0.1:18660/admin", true},
		{"localhost:18660", "", "http://127.0.0.1:18660/admin", true},
		{"[::1]:18660", "", "http://[::1]:18660/admin", true},
		{ip4(10, 0, 0, 5) + ":18660", "", "http://" + ip4(10, 0, 0, 5) + ":18660/admin", false},
	} {
		if got, local := e.adminURL(&Config{Listen: c.listen, PublicURL: c.public}); got != c.want || local != c.local {
			t.Errorf("adminURL(%q) = %q, %v; want %q, %v", c.listen, got, local, c.want, c.local)
		}
	}
	// No LAN address found: public_url's host, else a placeholder.
	e.lanIPv4 = func() string { return "" }
	if got, _ := e.adminURL(&Config{Listen: ":18660", PublicURL: "http://hub.example.com:18660"}); got != "http://hub.example.com:18660/admin" {
		t.Errorf("from public_url: %q", got)
	}
}

// Rerunning with --listen / --tls (#4484): only a value that differs from hub.json's is mentioned, with both sides.
func TestSetupKeptListenNote(t *testing.T) {
	lan := ip4(192, 168, 1, 20)
	file := func(s string) *jsonObject {
		o, err := parseJSONObject([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	fresh := file(`{"token":"x","listen":":18660","public":{"tls_listen":"` + lan + `:18662"}}`)
	for _, c := range []struct {
		name string
		o    setupOptions
		raw  *jsonObject
		want []string // "" when there is no note
	}{
		{"flags not given", setupOptions{listen: ":1", tls: ":2"}, fresh, nil},
		{"same as a new install wrote", setupOptions{listen: ":18660", tls: ":18662", listenSet: true, tlsSet: true}, fresh, nil},
		{"spelled differently", setupOptions{listen: "0.0.0.0:18660", tls: lan + ":18662", listenSet: true, tlsSet: true}, fresh, nil},
		{"no listen in the file", setupOptions{listen: ":18660", listenSet: true}, file(`{"token":"x"}`), nil},
		{"other listen", setupOptions{listen: ":18760", listenSet: true}, fresh, []string{"listen 仍是 :18660（这次给的 --listen :18760）", "只用于新装"}},
		{"tls off in the file", setupOptions{tls: ":18662", tlsSet: true}, file(`{"token":"x"}`), []string{"public.tls_listen 仍是 空（没开 TLS）（这次给的 --tls :18662）"}},
		{"other tls host", setupOptions{tls: "127.0.0.1:18662", tlsSet: true}, fresh, []string{"public.tls_listen 仍是 " + lan + ":18662"}},
	} {
		e := &setupEnv{l: i18n.ZhHans, o: c.o, lanIPv4: func() string { return lan }}
		got := e.keptListenNote(c.raw)
		if len(c.want) == 0 && got != "" {
			t.Errorf("%s: note %q", c.name, got)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in %q", c.name, w, got)
			}
		}
	}
}

// db.sh wrote only database_url (no hub has run): the new-install defaults fill in around it.
func TestSetupFillsAFileNoHubHasRead(t *testing.T) {
	home := setupTestHome(t)
	var token string
	port := fakeHub(t, &token, false)
	cmds := &fakeCommands{replies: map[string]fakeReply{"loginctl show-user": {out: "yes\n"}}}
	e, out := testSetupEnv(t, home, setupOptions{listen: ":" + strconv.Itoa(port), tls: ":18662"}, cmds, "systemctl", "loginctl")
	if err := os.WriteFile(filepath.Join(e.root, "hub.json"), []byte(`{"database_url":"postgres://dbsh","admin":{"access":"loopback"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e.pingDB = func(_ context.Context, u string) error {
		cfg, _ := readHubJSON(e.root)
		raw, _ := cfg.Get("token")
		_ = json.Unmarshal(raw, &token)
		if u != "postgres://dbsh" {
			return errors.New("wrong database")
		}
		return nil
	}
	if err := e.setup(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var cfg Config
	b, _ := os.ReadFile(filepath.Join(e.root, "hub.json"))
	_ = json.Unmarshal(b, &cfg)
	if cfg.DatabaseURL != "postgres://dbsh" || cfg.Admin.Access != "loopback" || cfg.Admin.FirstSetup != "code" || cfg.Public.TLSListen == "" || cfg.Token == "" {
		t.Fatalf("hub.json: %s", b)
	}
	if cmds.called("docker") {
		t.Fatalf("docker with a database_url: %v", cmds.calls)
	}
}

// The language the installer ran in (PERSONA_INSTALL_LANG, or --lang) goes into a new hub.json as initial_locale
// (#5519); one it does not know records none, and a hub.json a hub has run with keeps every byte.
func TestSetupRecordsTheInstallLanguage(t *testing.T) {
	for _, tc := range []struct {
		name, env string
		flag      i18n.Lang
		want      string
	}{
		{"installer", "en", "", `"initial_locale":"en"`},
		{"flag over the installer", "en", i18n.Ja, `"initial_locale":"ja"`},
		{"unknown", "fr", "", ""},
		{"none", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := setupTestHome(t)
			var token string
			port := fakeHub(t, &token, false)
			cmds := &fakeCommands{replies: map[string]fakeReply{"loginctl show-user": {out: "yes\n"}}}
			o := setupOptions{listen: ":" + strconv.Itoa(port), tls: ":18662", lang: tc.flag}
			e, out := testSetupEnv(t, home, o, cmds, "systemctl", "loginctl")
			e.getenv = func(k string) string {
				if k == "PERSONA_INSTALL_LANG" {
					return tc.env
				}
				return ""
			}
			if err := os.WriteFile(filepath.Join(e.root, "hub.json"), []byte(`{"database_url":"postgres://dbsh"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			e.pingDB = func(context.Context, string) error {
				cfg, _ := readHubJSON(e.root)
				raw, _ := cfg.Get("token")
				_ = json.Unmarshal(raw, &token)
				return nil
			}
			if err := e.setup(context.Background()); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			b, _ := os.ReadFile(filepath.Join(e.root, "hub.json"))
			compact := strings.Join(strings.Fields(string(b)), "")
			if tc.want != "" && !strings.Contains(compact, tc.want) || tc.want == "" && strings.Contains(compact, "initial_locale") {
				t.Fatalf("want %q in hub.json: %s", tc.want, b)
			}
			// Again with another language: the file a hub has run with keeps its own.
			e.getenv = func(k string) string {
				if k == "PERSONA_INSTALL_LANG" {
					return "zh-Hans"
				}
				return ""
			}
			e.o.lang = ""
			out.Reset()
			if err := e.setup(context.Background()); err != nil {
				t.Fatalf("again: %v\n%s", err, out)
			}
			if after, _ := os.ReadFile(filepath.Join(e.root, "hub.json")); string(after) != string(b) {
				t.Fatalf("a rerun changed hub.json:\n%s\n%s", b, after)
			}
		})
	}
	// An unknown --lang stops before anything is set up; in a temporary home all the same, in case it ever did not.
	setupTestHome(t)
	pinSetupLang(t, i18n.ZhHans)
	var out, errOut bytes.Buffer
	if err := SetupCommand(context.Background(), []string{"--lang", "fr", "--no-service", "--manager-service"}, &out, &errOut); err == nil || !strings.Contains(err.Error(), "--lang") {
		t.Fatalf("--lang fr: %v", err)
	}
}

func TestSetupStopsWithoutADatabase(t *testing.T) {
	home := setupTestHome(t)
	for _, goos := range []string{"linux", "darwin"} {
		e, out := testSetupEnv(t, home, setupOptions{listen: ":18660", tls: ":18662"}, &fakeCommands{})
		e.goos = goos
		e.portFree = func(p int) bool { return p != 5432 || goos == "darwin" }
		_ = os.Remove(filepath.Join(e.root, "hub.json"))
		if err := e.setup(context.Background()); !errors.Is(err, ErrSetupStopped) {
			t.Fatalf("%s: %v", goos, err)
		}
		text := out.String()
		want := "装 Docker Desktop 或 OrbStack 后重跑这条命令"
		if goos == "linux" {
			want = "5432 端口上像是有 Postgres"
		}
		if !strings.Contains(text, want) || strings.Contains(text, "常驻") {
			t.Fatalf("%s:\n%s", goos, text)
		}
	}
}

func TestSetupDockerNotUsable(t *testing.T) {
	home := setupTestHome(t)
	cmds := &fakeCommands{replies: map[string]fakeReply{"docker info": {err: true, out: "permission denied while trying to connect to the Docker daemon socket"}}}
	e, out := testSetupEnv(t, home, setupOptions{listen: ":18660", tls: ":18662"}, cmds, "docker")
	if err := e.setup(context.Background()); !errors.Is(err, ErrSetupStopped) || !strings.Contains(out.String(), "usermod -aG docker someone") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// The container is there (an earlier run, db.sh) but hub.json lost its address: the password comes from the container.
func TestSetupReusesTheContainer(t *testing.T) {
	home := setupTestHome(t)
	cmds := &fakeCommands{replies: map[string]fakeReply{
		"docker ps -a":   {out: "persona-postgres\n"},
		"docker inspect": {out: "PATH=/usr/bin\nPOSTGRES_PASSWORD=abc123\n"},
		"docker port":    {out: "127.0.0.1:18661\n"},
	}}
	e, out := testSetupEnv(t, home, setupOptions{listen: ":1", tls: ":18662", noService: true}, cmds, "docker")
	_ = e.setup(context.Background()) // stops at health: nothing runs
	b, _ := os.ReadFile(filepath.Join(e.root, "hub.json"))
	if !strings.Contains(string(b), `"database_url": "postgres://persona:abc123@127.0.0.1:18661/persona?sslmode=disable"`) || cmds.called("docker run") {
		t.Fatalf("%s\n%v\n%s", b, cmds.calls, out)
	}
	if !strings.Contains(out.String(), "personad hub run") {
		t.Fatalf("--no-service should say how to run it:\n%s", out)
	}
}

// Another program on 18660 / 18662: a new install moves along by 100.
func TestSetupMovesOffBusyPorts(t *testing.T) {
	home := setupTestHome(t)
	e, out := testSetupEnv(t, home, setupOptions{listen: ":18660", tls: ":18662"}, &fakeCommands{})
	e.portFree = func(p int) bool { return p != 18660 }
	if _, err := e.config(); err != nil {
		t.Fatal(err)
	}
	var cfg Config
	b, _ := os.ReadFile(filepath.Join(e.root, "hub.json"))
	_ = json.Unmarshal(b, &cfg)
	if cfg.Listen != ":18760" || !strings.HasSuffix(cfg.Public.TLSListen, ":18762") || !strings.HasSuffix(cfg.PublicURL, ":18760") || !strings.Contains(out.String(), "改用 18760 / 18762") {
		t.Fatalf("%s\n%s", b, out)
	}
}

func TestSetupOutsideOpensTLSOnAnExistingFile(t *testing.T) {
	home := setupTestHome(t)
	e, _ := testSetupEnv(t, home, setupOptions{listen: ":18660", tls: ":18662", outside: true}, &fakeCommands{})
	_ = os.WriteFile(filepath.Join(e.root, "hub.json"), []byte(`{"token":"t","public":{"tls_listen":"`+ip4(192, 168, 1, 20)+`:18672","advertise":["x"]}}`), 0o600)
	if _, err := e.config(); err != nil {
		t.Fatal(err)
	}
	var cfg Config
	b, _ := os.ReadFile(filepath.Join(e.root, "hub.json"))
	_ = json.Unmarshal(b, &cfg)
	if cfg.Public.TLSListen != ":18672" || len(cfg.Public.Advertise) != 1 || cfg.Token != "t" {
		t.Fatalf("%s", b)
	}
}

func TestSetupMacLaunchAgent(t *testing.T) {
	home := setupTestHome(t)
	var token string
	port := fakeHub(t, &token, false)
	cmds := &fakeCommands{replies: map[string]fakeReply{"launchctl print": {err: true}}}
	e, out := testSetupEnv(t, home, setupOptions{listen: ":" + strconv.Itoa(port), tls: ":18662"}, cmds)
	e.goos, e.uid = "darwin", 501
	e.run = func(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
		if name == "launchctl" && len(args) > 0 && args[0] == "bootstrap" { // the hub comes up with the agent
			cfg, _ := readHubJSON(e.root)
			raw, _ := cfg.Get("token")
			_ = json.Unmarshal(raw, &token)
		}
		return cmds.run(ctx, env, name, args...)
	}
	_ = os.WriteFile(filepath.Join(e.root, "hub.json"), []byte(`{"database_url":"postgres://x"}`), 0o600)
	if err := e.setup(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	plist, _ := os.ReadFile(filepath.Join(home, "Library", "LaunchAgents", "com.persona.hub.plist"))
	bin := realPath(t, filepath.Join(e.root, "bin", "personad"))
	if !strings.Contains(string(plist), "<string>"+bin+"</string><string>hub</string>") || !strings.Contains(string(plist), "<key>PERSONA_HOME</key><string>"+e.root+"</string>") {
		t.Fatalf("plist:\n%s", plist)
	}
	if !cmds.called("launchctl bootstrap gui/501 " + filepath.Join(home, "Library", "LaunchAgents", "com.persona.hub.plist")) {
		t.Fatalf("calls %v", cmds.calls)
	}
	if !strings.Contains(out.String(), "▀") && !strings.Contains(out.String(), "█") {
		t.Fatalf("no QR code:\n%s", out)
	}
}

// admin.first_setup "code" (new installs): a LAN source needs the setup code too; old files keep loopback only.
func TestAdminFirstSetupCodeFromTheLAN(t *testing.T) {
	h, _, mux := adminTestHub(t)
	lan := &adminClient{t: t, h: mux, remote: ip4(192, 168, 1, 20) + ":1"}
	if _, st, _ := lan.do("GET", "/api/v1/admin/state", ""); st["setup_code_required"] != false {
		t.Fatalf("old file: %v", st)
	}
	h.cfg.Admin.FirstSetup = "code"
	if _, st, _ := lan.do("GET", "/api/v1/admin/state", ""); st["setup_code_required"] != true || st["can_setup"] != true {
		t.Fatalf("first_setup code: %v", st)
	}
	if code, out, _ := lan.do("POST", "/api/v1/admin/setup", `{"password":"a good password"}`); code != 403 || out["code"] != "setup_code_required" {
		t.Fatalf("no code: %d %v", code, out)
	}
	setup, _ := h.adminCore().NewSetupCode()
	if code, st, _ := lan.do("POST", "/api/v1/admin/setup", `{"password":"a good password","setup_code":"`+setup+`"}`); code != 200 || st["logged_in"] != true {
		t.Fatalf("with the code: %d %v", code, st)
	}
}

func TestFillMissing(t *testing.T) {
	dst, _ := parseJSONObject([]byte(`{"a":1,"admin":{"access":"lan"},"machines":[{"id":"x"}],"n":null}`))
	src, _ := parseJSONObject([]byte(`{"a":2,"admin":{"access":"any","first_setup":"code"},"machines":[],"b":3,"n":{"x":1}}`))
	if err := fillMissing(dst, src); err != nil {
		t.Fatal(err)
	}
	got, _ := dst.Indented()
	var v map[string]any
	_ = json.Unmarshal(got, &v)
	admin := v["admin"].(map[string]any)
	if v["a"] != float64(1) || v["b"] != float64(3) || admin["access"] != "lan" || admin["first_setup"] != "code" || len(v["machines"].([]any)) != 1 || v["n"] != nil {
		t.Fatalf("%s", got)
	}
}

// A TLS address this machine does not have (the LAN address moved): the hub starts without TLS instead of not at all.
func TestTLSAddressGone(t *testing.T) {
	addr := net.JoinHostPort(ip4(192, 0, 2, 77), "0") // TEST-NET-1: never this machine's
	_, err := net.Listen("tcp", addr)
	if err == nil {
		t.Skip("this machine has the address")
	}
	if !tlsAddressGone(addr, err) {
		t.Fatalf("%v not taken for a vanished address", err)
	}
	if _, err := net.Listen("tcp", "bad:addr:x"); tlsAddressGone(":18662", err) {
		t.Fatal("no host: not a vanished address")
	}
}

// Setup finds a launch agent through a user-configured .persona symlink and does
// not install a second agent or restart an unchanged binary twice.
func TestSetupMacFindsAnAgentThroughASymlink(t *testing.T) {
	home := setupTestHome(t)
	token := "t"
	port := fakeHub(t, &token, true)
	cmds := &fakeCommands{replies: map[string]fakeReply{}}
	e, out := testSetupEnv(t, home, setupOptions{listen: ":" + strconv.Itoa(port), tls: ":18662"}, cmds)
	e.goos, e.uid = "darwin", 501
	if err := os.Rename(e.root, filepath.Join(home, "state")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("state", filepath.Join(home, ".persona")); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(e.root, "hub.json"), []byte(`{"token":"t","listen":":`+strconv.Itoa(port)+`","database_url":"postgres://x"}`), 0o600)
	agents := filepath.Join(home, "Library", "LaunchAgents")
	_ = os.MkdirAll(agents, 0o755)
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>com.example.myhub</string>
  <key>ProgramArguments</key><array><string>~/.persona/bin/personad</string><string>hub</string></array>
  <key>KeepAlive</key><true/>
</dict></plist>
`
	if err := os.WriteFile(filepath.Join(agents, "myhub.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	e.portFree = func(int) bool { return false } // the old hub holds the port
	if err := e.setup(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(agents, "com.persona.hub.plist")); err == nil || cmds.called("launchctl bootstrap") {
		t.Fatalf("a second agent: %v", cmds.calls)
	}
	if !cmds.called("launchctl kickstart -k gui/501/com.example.myhub") {
		t.Fatalf("not restarted for the new binary: %v", cmds.calls)
	}
	cmds.calls = nil
	if err := e.setup(context.Background()); err != nil || cmds.called("launchctl kickstart") {
		t.Fatalf("again: %v %v", err, cmds.calls)
	}
}

// A hub running some other way (a terminal) on a Mac: no agent that could not get the port and restart forever.
func TestSetupMacHubRunningElsewhere(t *testing.T) {
	home := setupTestHome(t)
	token := "t"
	port := fakeHub(t, &token, true)
	cmds := &fakeCommands{replies: map[string]fakeReply{"launchctl print": {err: true}}}
	e, out := testSetupEnv(t, home, setupOptions{listen: ":" + strconv.Itoa(port), tls: ":18662"}, cmds)
	e.goos, e.uid = "darwin", 501
	_ = os.WriteFile(filepath.Join(e.root, "hub.json"), []byte(`{"token":"t","listen":":`+strconv.Itoa(port)+`","database_url":"postgres://x"}`), 0o600)
	if err := e.setup(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if cmds.called("launchctl bootstrap") || !strings.Contains(out.String(), "不是 launchd 服务起的") {
		t.Fatalf("calls %v\n%s", cmds.calls, out)
	}
}

// A container on the host's network listens on database_url's port inside, not 5432 (db.sh's PGPORT).
func TestStartContainerHostNetwork(t *testing.T) {
	home := setupTestHome(t)
	cmds := &fakeCommands{replies: map[string]fakeReply{"docker inspect -f {{.HostConfig.NetworkMode}}": {out: "host\n"}}}
	e, _ := testSetupEnv(t, home, setupOptions{}, cmds, "docker")
	if err := e.startContainer(context.Background(), "postgres://persona:p@127.0.0.1:5544/persona?sslmode=disable"); err != nil {
		t.Fatal(err)
	}
	if !cmds.called("docker exec persona-postgres pg_isready -h 127.0.0.1 -p 5544 ") {
		t.Fatalf("%v", cmds.calls)
	}
	cmds.replies["docker inspect -f {{.HostConfig.NetworkMode}}"] = fakeReply{out: "bridge\n"}
	cmds.calls = nil
	_ = e.startContainer(context.Background(), "postgres://persona:p@127.0.0.1:5544/persona")
	if !cmds.called("docker exec persona-postgres pg_isready -h 127.0.0.1 -p 5432 ") {
		t.Fatalf("%v", cmds.calls)
	}
}

// personad.socket binds a moved LAN address anyway (FreeBind): the hub says so instead of TLS going quiet.
func TestAddressNotLocal(t *testing.T) {
	lan := ip4(192, 168, 1, 20)
	addrs := func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP(lan), Mask: net.CIDRMask(24, 32)}}, nil
	}
	if _, gone := addressNotLocal(lan+":18662", addrs); gone {
		t.Fatal("own address taken for gone")
	}
	if host, gone := addressNotLocal(ip4(192, 168, 1, 21)+":18662", addrs); !gone || host != ip4(192, 168, 1, 21) {
		t.Fatal("moved address not noticed")
	}
	if _, gone := addressNotLocal(":18662", addrs); gone {
		t.Fatal("every address taken for gone")
	}
}

// The language setup prints in (#5520): --lang, else the installer's (PERSONA_INSTALL_LANG, when it is one), else the
// terminal's (PERSONA_LANG, LC_ALL, LC_MESSAGES, LANG; C is English).
func TestSetupLang(t *testing.T) {
	for _, c := range []struct {
		name    string
		flag    i18n.Lang
		install string
		env     map[string]string // the terminal's
		want    i18n.Lang
	}{
		{"--lang first", i18n.En, "ja", map[string]string{"PERSONA_LANG": "zh-Hans"}, i18n.En},
		{"the installer's next", "", "ja", map[string]string{"PERSONA_LANG": "zh-Hans"}, i18n.Ja},
		{"an unknown installer language is none", "", "fr", map[string]string{"PERSONA_LANG": "zh-Hans"}, i18n.ZhHans},
		{"PERSONA_LANG over the locale", "", "", map[string]string{"PERSONA_LANG": "ja", "LC_ALL": "zh_CN.UTF-8"}, i18n.Ja},
		{"LC_ALL over LANG", "", "", map[string]string{"LC_ALL": "zh_CN.UTF-8", "LANG": "ja_JP.UTF-8"}, i18n.ZhHans},
		{"LANG", "", "", map[string]string{"LANG": "ja_JP.UTF-8"}, i18n.Ja},
		{"C is English", "", "", map[string]string{"LC_ALL": "C", "LANG": "zh_CN.UTF-8"}, i18n.En},
		{"nothing set is English", "", "", nil, i18n.En},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, k := range i18n.TerminalEnv {
				t.Setenv(k, c.env[k])
			}
			getenv := func(k string) string {
				if k == "PERSONA_INSTALL_LANG" {
					return c.install
				}
				return ""
			}
			if got := setupLang(c.flag, getenv); got != c.want {
				t.Errorf("setupLang(%q) with PERSONA_INSTALL_LANG=%q, %v: %q, want %q", c.flag, c.install, c.env, got, c.want)
			}
		})
	}
	// newSetupEnv reads the installer's language from the environment.
	setupTestHome(t)
	pinSetupLang(t, i18n.ZhHans)
	t.Setenv("PERSONA_INSTALL_LANG", "ja")
	if e, err := newSetupEnv(&bytes.Buffer{}, setupOptions{}); err != nil || e.l != i18n.Ja {
		t.Fatalf("newSetupEnv: %v, %v", e, err)
	}
	if e, err := newSetupEnv(&bytes.Buffer{}, setupOptions{lang: i18n.En}); err != nil || e.l != i18n.En {
		t.Fatalf("newSetupEnv --lang en: %v, %v", e, err)
	}
}

// What SetupCommand says before setup runs: the flags' usage in the terminal's language (it is written before
// --lang is read), its errors in the language setup prints in.
func TestSetupCommandWording(t *testing.T) {
	setupTestHome(t)
	for _, c := range []struct {
		terminal i18n.Lang
		args     []string
		want     string
	}{
		{i18n.En, []string{"--no-service", "--manager-service"}, "--manager-service installs the built-in manager’s own service, so it can’t go with --no-service"},
		{i18n.ZhHans, []string{"--lang", "ja", "--no-service", "--manager-service"}, "--manager-service は内蔵マネージャーの常駐サービスをインストールするため"},
		{i18n.Ja, []string{"extra"}, "hub setup は位置引数を受け付けません"},
		{i18n.ZhHans, []string{"--listen", "nope"}, `"nope" 不是有效的监听地址：写成 :端口 或 地址:端口`},
		{i18n.En, []string{"--lang", "fr"}, "--lang must be en, zh-Hans or ja"},
		{i18n.ZhHans, []string{"--lang", "fr"}, "--lang 只能是 en、zh-Hans 或 ja"},
	} {
		pinSetupLang(t, c.terminal)
		var out, errOut bytes.Buffer
		if err := SetupCommand(context.Background(), c.args, &out, &errOut); err == nil || err.Error() != c.want && !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%s %v: %v, want %q", c.terminal, c.args, err, c.want)
		}
	}
	for l, want := range map[i18n.Lang]string{
		i18n.En:     "ask nothing and take every default",
		i18n.ZhHans: "不问问题，都按默认做",
		i18n.Ja:     "質問せず、すべて既定値で進めます",
	} {
		pinSetupLang(t, l)
		var out, errOut bytes.Buffer
		if err := SetupCommand(context.Background(), []string{"-h"}, &out, &errOut); !errors.Is(err, flag.ErrHelp) ||
			!strings.Contains(errOut.String(), want) || strings.Contains(errOut.String(), "hub-setup.") {
			t.Errorf("%s usage (%v):\n%s", l, err, errOut.String())
		}
	}
}

var setupCJK = regexp.MustCompile(`[　-〿぀-ヿ㐀-䶿一-鿿！-｠]`)

// A new install prints every line from the catalogs in the language it was given (#5520): English and Japanese
// in their own words, zh-Hans as before; --json keeps its machine fields (step, ok, the last line's) and words
// detail and next in that language too.
func TestSetupPrintsInItsLanguage(t *testing.T) {
	run := func(t *testing.T, l i18n.Lang, asJSON bool) string {
		t.Helper()
		home := setupTestHome(t)
		var token string
		port := fakeHub(t, &token, false)
		cmds := &fakeCommands{replies: map[string]fakeReply{
			"docker ps -a":               {out: ""},
			"docker port":                {out: "127.0.0.1:18661\n"},
			"systemctl --user is-active": {err: true},
			"loginctl show-user":         {out: "no\n"},
			"loginctl enable-linger":     {err: true, out: "Access denied"},
			"docker info":                {out: "27.0\n"},
		}}
		o := setupOptions{listen: ":" + strconv.Itoa(port), tls: ":18662", json: asJSON}
		e, out := testSetupEnv(t, home, o, cmds, "docker", "systemctl", "loginctl", "herdr")
		e.l = l
		e.pingDB = func(context.Context, string) error {
			cfg, _ := readHubJSON(e.root)
			raw, _ := cfg.Get("token")
			_ = json.Unmarshal(raw, &token)
			return nil
		}
		if err := e.setup(context.Background()); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if strings.Contains(out.String(), "hub-setup.") {
			t.Fatalf("%s: a catalog key printed:\n%s", l, out)
		}
		return out.String()
	}
	for _, c := range []struct {
		l    i18n.Lang
		want []string
	}{
		{i18n.En, []string{"Setting up the hub (personad hub setup)\nDone | Configuration: Wrote ", "Done | Database: Created Postgres in Docker",
			"Done | Service: Installed and started the background service", "; linger isn’t on",
			"  Next: Run sudo loginctl enable-linger someone so the hub keeps running", "Done | Startup: The hub is running",
			"Done | Manager: The built-in manager is a service of its own", "Done | Self-check: No problems found",
			"\nThe hub is set up.\n\n1. Scan this QR code with the Persona app to pair your phone (valid for ",
			"2. Open this address in a browser on your phone and set an administrator password", "\nOnce these expire, run personad hub setup again"}},
		{i18n.Ja, []string{"ハブのセットアップ（personad hub setup）\n完了｜設定：", "完了｜データベース：Docker に Postgres を作成し",
			"完了｜常駐サービス：常駐サービスをインストールして起動しました", "。linger が無効です",
			"  次の手順：sudo loginctl enable-linger someone を実行すると", "完了｜自己診断：問題は見つかりませんでした",
			"\nハブのセットアップが完了しました。\n\n1. Persona アプリでこの QR コードを読み取り", "2. スマートフォンのブラウザーで次のアドレスを開き"}},
		{i18n.ZhHans, []string{"安装 hub（personad hub setup）\n完成｜配置：已写好 ", "完成｜数据库：建好了 Docker 里的 Postgres（容器 persona-postgres，数据卷 persona-pgdata），地址写进了 hub.json\n",
			"完成｜常驻：装好了常驻服务（systemd 用户服务 personad，端口归 personad.socket）并启动；没打开 linger：你退出登录后 hub 会停\n",
			"  下一步：运行 sudo loginctl enable-linger someone，让 hub 在你退出登录、电脑重启后也接着运行\n",
			"完成｜启动：hub 在运行，本机检查 /api/v1/health 通过\n", "完成｜自检：没发现问题\n",
			"\nhub 装好了。\n\n1. 用 Persona App 扫这个二维码，配对你的手机（", "2. 用手机浏览器打开下面的地址，设一个管理员密码（设置码已经带在地址里，",
			"\n过期了就再运行一次 personad hub setup（已经装好的不会重做），或者 personad hub pair 只出配对码。\n"}},
	} {
		t.Run(string(c.l), func(t *testing.T) {
			text := run(t, c.l, false)
			for _, w := range c.want {
				if !strings.Contains(text, w) {
					t.Errorf("no %q in:\n%s", w, text)
				}
			}
			if c.l == i18n.En && setupCJK.MatchString(text) {
				t.Errorf("CJK in the English output %q:\n%s", setupCJK.FindString(text), text)
			}
			lines := strings.Split(strings.TrimSpace(run(t, c.l, true)), "\n")
			for _, line := range lines[:len(lines)-1] {
				var s struct {
					Step   string `json:"step"`
					OK     *bool  `json:"ok"`
					Detail string `json:"detail"`
					Next   string `json:"next"`
				}
				if err := json.Unmarshal([]byte(line), &s); err != nil || setupStepNames[s.Step] == "" || s.OK == nil || s.Detail == "" {
					t.Fatalf("step line %q", line)
				}
				if c.l == i18n.En && setupCJK.MatchString(s.Detail+s.Next) {
					t.Errorf("CJK in an English step line %q", line)
				}
				if c.l != i18n.ZhHans && (strings.Contains(s.Detail, "已") || strings.Contains(s.Next, "运行")) {
					t.Errorf("zh-Hans in a %s step line %q", c.l, line)
				}
			}
			var done map[string]any
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &done); err != nil || done["done"] != true || done["pair_url"] == nil ||
				done["admin_url"] == nil || done["setup_code"] != "ABCD-EFGH" || done["expires_at"] == nil {
				t.Fatalf("done line %q", lines[len(lines)-1])
			}
		})
	}
}
