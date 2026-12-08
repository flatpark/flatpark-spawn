package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/internal/proto"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

const testApp = "org.example.SpawnTest"

// TestAgentLevels: every request is checked against the app's policy;
// what is not allowed gets Denied (and runs nothing), every answer carries
// the policy.
func TestAgentLevels(t *testing.T) {
	login := t.TempDir()
	for _, n := range []string{"git", "cat", "sed", "nvim"} {
		writeExe(t, login, n, "#!/bin/sh\necho ran-"+n+"\n")
	}
	cwd := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	state := t.TempDir()
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(via string, args ...string) agentResult {
		t.Helper()
		return runAgentWith(t, agentRun{args: args, loginPath: login, seedCwd: cwd, config: cfg,
			root: state, flags: []string{AppArg + testApp, ViaArg + via}})
	}
	type q struct {
		via, mode, name string
		allowed         bool
	}
	check := func(level string, qs []q) {
		t.Helper()
		for _, c := range qs {
			var r agentResult
			if c.mode == ModeLookup {
				r = run(c.via, ModeLookup, cwd, c.name)
			} else {
				r = run(c.via, ModeExec, cwd, c.name, c.name)
			}
			pol := proto.ParsePolicy(r.policy)
			if pol.Level != level || pol.Gen == "" {
				t.Errorf("%s %s %s %s: policy %+v", level, c.via, c.mode, c.name, pol)
			}
			if c.allowed {
				if r.reply.Kind != proto.Found || (c.mode == ModeExec && r.stdout != "ran-"+filepath.Base(c.name)+"\n") {
					t.Errorf("%s %s %s %s: want it run, got %+v", level, c.via, c.mode, c.name, r)
				}
				continue
			}
			if r.reply.Kind != proto.Denied || r.stdout != "" || !strings.Contains(r.reply.Msg, "level "+level) {
				t.Errorf("%s %s %s %s: want denied, got %+v", level, c.via, c.mode, c.name, r)
			}
		}
	}
	write("local: [sed]\nshims: [nvim]\napps:\n  " + testApp + ":\n    level: listed\n    forward: [git, sed]\n")
	check("listed", []q{
		{ViaAuto, ModeLookup, "git", true},
		{ViaAuto, ModeLookup, "cat", false},
		{ViaAuto, ModeLookup, "nvim", true}, // a shim the preload library met
		{ViaAuto, ModeLookup, "sed", false}, // local wins over forward
		{ViaAuto, ModeExec, "git", true},
		{ViaAuto, ModeExec, "cat", false},
		{ViaAuto, ModeExec, filepath.Join(login, "git"), true},
		{ViaAuto, ModeExec, filepath.Join(login, "cat"), false},
		{ViaShim, ModeExec, "cat", true},
		{ViaShim, ModeExec, "sed", false},
		{ViaExplicit, ModeExec, "cat", true},
		{ViaExplicit, ModeExec, "sed", true},
		{"", ModeExec, "cat", false}, // no kind: automatic
	})
	write("apps:\n  " + testApp + ": {level: explicit}\n")
	check("explicit", []q{
		{ViaAuto, ModeLookup, "git", false},
		{ViaAuto, ModeExec, filepath.Join(login, "git"), false},
		{ViaShim, ModeExec, "git", true},
		{ViaExplicit, ModeExec, "git", true},
	})
	write("default: off\n")
	check("off", []q{
		{ViaAuto, ModeLookup, "git", false},
		{ViaShim, ModeExec, "git", false},
		{ViaExplicit, ModeExec, "git", false},
	})
	if r := run(ViaExplicit, ModeLogin, cwd); r.reply.Kind != proto.Denied {
		t.Errorf("off: the login shell: %+v", r)
	}
	write("default: full\nlocal: [sed]\n")
	check("full", []q{
		{ViaAuto, ModeLookup, "cat", true},
		{ViaAuto, ModeLookup, "sed", false},
		{ViaAuto, ModeExec, filepath.Join(login, "sed"), true}, // local is about names
	})
	write("")
	check("fallback", []q{{ViaAuto, ModeLookup, "cat", true}})

	// A broken file: the defaults, or explicit when it names apps:.
	write("apps: [\n")
	check("explicit", []q{{ViaAuto, ModeLookup, "git", false}, {ViaExplicit, ModeExec, "git", true}})
	write("shims: [\n")
	check("fallback", []q{{ViaAuto, ModeLookup, "git", true}})
}

// TestAgentStatusFile: an app's start writes its status file in full; a
// later request writes it again only after the configuration changed, with
// the cached login PATH, and never records what ran.
func TestAgentStatusFile(t *testing.T) {
	login := t.TempDir()
	writeExe(t, login, "git", "#!/bin/sh\necho ran-git\n")
	writeExe(t, login, "nvim", "#!/bin/sh\n")
	writeExe(t, login, "cat", "#!/bin/sh\necho ran-cat\n")
	cwd := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	state := filepath.Join(t.TempDir(), "state")
	paths := spawnconf.Paths{State: state}
	run := func(app string, args ...string) agentResult {
		t.Helper()
		return runAgentWith(t, agentRun{args: args, loginPath: login, seedCwd: cwd, config: cfg,
			root: state, flags: []string{AppArg + app, ViaArg + ViaAuto}})
	}
	body := "shims: [nvim, rg]\napps:\n  " + testApp + ":\n    level: listed\n    forward: [git, gh, /opt/none/x]\n"
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := run(testApp, ModePolicy, cwd); r.reply.Kind != proto.None {
		t.Fatalf("policy: %+v", r)
	}
	st, err := paths.ReadStatus(testApp)
	if err != nil {
		t.Fatal(err)
	}
	want := spawnconf.Status{Level: spawnconf.Listed,
		Shims:   []spawnconf.Lookup{{Name: "nvim", Path: filepath.Join(login, "nvim")}, {Name: "rg", Missing: true}},
		Forward: []spawnconf.Lookup{{Name: "git", Path: filepath.Join(login, "git")}, {Name: "gh", Missing: true}, {Name: "/opt/none/x", Missing: true}}}
	if st.Level != want.Level || fmt.Sprint(st.Shims) != fmt.Sprint(want.Shims) || fmt.Sprint(st.Forward) != fmt.Sprint(want.Forward) ||
		st.ConfigError != "" || st.Updated == "" || st.Version == "" || st.Generation == "" {
		t.Fatalf("status %+v", st)
	}
	mtime := func() int64 {
		fi, err := os.Stat(paths.StatusFile(testApp))
		if err != nil {
			t.Fatal(err)
		}
		return fi.ModTime().UnixNano()
	}
	before := mtime()
	if r := run(testApp, ModeExec, cwd, "git", "git"); r.stdout != "ran-git\n" {
		t.Fatalf("exec: %+v", r)
	}
	if mtime() != before {
		t.Error("an unchanged configuration rewrote the status file")
	}
	if r := runAgentWith(t, agentRun{args: []string{ModeExec, cwd, "cat", "cat"}, loginPath: login, seedCwd: cwd, config: cfg,
		root: state, flags: []string{AppArg + testApp, ViaArg + ViaExplicit}}); r.stdout != "ran-cat\n" {
		t.Fatalf("explicit exec: %+v", r)
	}
	if b, _ := os.ReadFile(paths.StatusFile(testApp)); strings.Contains(string(b), "cat") || mtime() != before {
		t.Errorf("the status records what ran: %s", b)
	}
	// The configuration changes: the next request brings it up to date.
	if err := os.WriteFile(cfg, []byte("apps:\n  "+testApp+": {level: full}\n  bad.app.name: {level: nope}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(testApp, ModeLookup, cwd, "cat")
	st, err = paths.ReadStatus(testApp)
	if err != nil || st.Level != spawnconf.Explicit || !strings.Contains(st.ConfigError, "unknown level \"nope\"") || len(st.Forward) != 0 {
		t.Fatalf("after a broken change: %+v %v", st, err)
	}
	// No status for an app without a (valid) id, nor for another app.
	run("", ModePolicy, cwd)
	if _, err := paths.ReadStatus("org.example.Other"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("other app: %v", err)
	}
	// A status directory that cannot be written does not stop a request.
	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, spawnconf.StatusDir), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r := runAgentWith(t, agentRun{args: []string{ModeExec, cwd, "cat", "cat"}, loginPath: login, seedCwd: cwd,
		config: cfg + ".none", root: blocked, flags: []string{AppArg + testApp}})
	if r.stdout != "ran-cat\n" || r.stderr != "" {
		t.Fatalf("unwritable state: %+v", r)
	}
}

// TestAppID: the app id comes from the control socket's peer's
// .flatpak-info when there is one, else from the argument.
func TestAppID(t *testing.T) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pair[0])
	defer unix.Close(pair[1])
	proc := t.TempDir()
	info := filepath.Join(proc, fmt.Sprint(os.Getpid()), "root", ".flatpak-info")
	if got := AppID(pair[0], "org.example.Claimed", proc); got != "org.example.Claimed" {
		t.Errorf("no .flatpak-info: %q", got)
	}
	if got := AppID(pair[0], "not-an-id", proc); got != "" {
		t.Errorf("no .flatpak-info, invalid argument: %q", got)
	}
	if err := os.MkdirAll(filepath.Dir(info), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "[Runtime]\nname=org.example.Wrong\n\n[Application]\nruntime=runtime/x\nname = org.example.Real\n\n[Instance]\nname=org.example.Wrong2\n"
	if err := os.WriteFile(info, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := AppID(pair[0], "org.example.Claimed", proc); got != "org.example.Real" {
		t.Errorf("the peer's .flatpak-info wins: %q", got)
	}
	if got := AppID(pair[0], "", proc); got != "org.example.Real" {
		t.Errorf("no argument: %q", got)
	}
	if err := os.WriteFile(info, []byte("[Application]\nname=../x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := AppID(pair[0], "org.example.Claimed", proc); got != "org.example.Claimed" {
		t.Errorf("an invalid name in .flatpak-info: %q", got)
	}
	if got := AppID(-1, "org.example.Claimed", proc); got != "org.example.Claimed" {
		t.Errorf("no socket: %q", got)
	}
}

// TestAgentPolicyMode: the preload library's refresh gets the app's
// current policy and nothing else: no login shell runs (here: one that
// would leave a mark), and a broken file prints no warning on the app's
// stderr (the refresh comes every 30 s).
func TestAgentPolicyMode(t *testing.T) {
	cwd := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	mark := filepath.Join(t.TempDir(), "ran")
	shell := filepath.Join(t.TempDir(), "shell")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\ntouch '"+mark+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ body, level string }{
		{"apps:\n  " + testApp + ":\n    level: listed\n    forward: [git]\n", "listed"},
		{"default: full\n", "full"},
		{"default: off\n", "off"},
		{"apps: [\n", "explicit"},
	} {
		if err := os.WriteFile(cfg, []byte(tc.body), 0o644); err != nil {
			t.Fatal(err)
		}
		r := runAgentWith(t, agentRun{args: []string{ModePolicy, cwd}, seedCwd: cwd, shell: shell, config: cfg,
			root: t.TempDir(), flags: []string{AppArg + testApp}})
		pol := proto.ParsePolicy(r.policy)
		if r.status != 0 || r.reply.Kind != proto.None || pol.Level != tc.level || pol.Gen == "" || r.stderr != "" {
			t.Errorf("%q: %+v, policy %+v", tc.body, r, pol)
		}
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("a policy refresh ran the login shell")
	}
}

// TestAgentWritesPolicy: the agent writes the app's policy file itself, on
// the host (ROOT/apps/<app>/policy, the sandbox's path too), of this
// version's format, before it answers; the reply carries no policy. Not
// for an app without its directory (not switched on).
func TestAgentWritesPolicy(t *testing.T) {
	login := t.TempDir()
	writeExe(t, login, "git", "#!/bin/sh\n")
	cwd := t.TempDir()
	root := t.TempDir()
	cfg := filepath.Join(root, spawnconf.FileName)
	if err := os.WriteFile(cfg, []byte("default: listed\napps:\n  "+testApp+": {forward: [git]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	appDir := filepath.Join(root, names.AppsDir, testApp)
	// A lookup cache of an earlier generation: emptied with the new policy.
	if err := os.MkdirAll(filepath.Join(appDir, names.CacheCwd, "old"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := runAgentWith(t, agentRun{args: []string{ModeLookup, cwd, "git"}, loginPath: login, seedCwd: cwd,
		root: root, flags: []string{AppArg + testApp, ViaArg + ViaAuto}})
	pol := proto.ParsePolicy(r.policy)
	if r.reply.Kind != proto.Found || !strings.HasPrefix(r.policy, "format 1\ngen ") || pol.Level != "listed" ||
		strings.Join(pol.Forward, ",") != "git" || !strings.HasSuffix(r.reply.Gen, "."+pol.Gen) {
		t.Fatalf("%+v, policy %q", r.reply, r.policy)
	}
	if _, err := os.Stat(filepath.Join(appDir, names.CacheCwd, "old")); err == nil {
		t.Error("the lookup cache of the old generation survived")
	}
	// Not switched on: nothing written.
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, spawnconf.FileName), []byte("default: full\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runAgentWith(t, agentRun{args: []string{ModePolicy, cwd}, seedCwd: cwd, root: other,
		flags: []string{AppArg + testApp}, noAppDir: true})
	if _, err := os.Stat(filepath.Join(other, names.AppsDir)); err == nil {
		t.Error("wrote below ROOT for an app that is not switched on")
	}
}
