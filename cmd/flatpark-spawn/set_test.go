package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// setWorld runs this test binary as flatpark-spawn on the host, with
// everything it may touch in a temporary directory: HOME, the XDG
// directories, and the Flatpak installations and overrides
// (FLATPAK_USER_DIR, FLATPAK_SYSTEM_DIR, FLATPAK_CONFIG_DIR); ROOT is the
// default below FLATPAK_USER_DIR. The flatpak it calls is
// FLATPARK_SPAWN_FLATPAK, a fake. The binary is a copy in a payload
// directory (bin/, lib/, VERSION), which enable deploys.
type setWorld struct {
	root, bin, config, state, user string
	env                            []string
}

// fakeFlatpak logs its arguments; `info -m ID` prints $FAKE/meta/ID and
// `info --show-permissions ID` $FAKE/perms/ID (not installed without the
// first).
const fakeFlatpak = `#!/bin/sh
echo "$*" >> "$FAKE/log"
case "$1 $2" in
"info -m") [ -f "$FAKE/meta/$3" ] && exec cat "$FAKE/meta/$3" ;;
"info --show-permissions") [ -f "$FAKE/meta/$3" ] && { cat "$FAKE/meta/$3"; cat "$FAKE/perms/$3" 2>/dev/null; exit 0; } ;;
esac
echo "error: $3 not installed" >&2
exit 1
`

const testVersion = "0.4.0"

const permsTalk = "[Session Bus Policy]\norg.freedesktop.Flatpak=talk\n"

func newSetWorld(t *testing.T) setWorld {
	t.Helper()
	root := t.TempDir()
	fake := filepath.Join(root, "flatpak")
	if err := os.WriteFile(fake, []byte(fakeFlatpak), 0o755); err != nil {
		t.Fatal(err)
	}
	user := filepath.Join(root, "flatpak-user")
	w := setWorld{root: root, bin: filepath.Join(root, "payload", "bin", "flatpark-spawn"),
		config: filepath.Join(user, "flatpark-spawn", "config.yaml"),
		state:  filepath.Join(user, "flatpark-spawn"),
		user:   user}
	self, err := os.ReadFile(mustExecutable(t))
	if err != nil {
		t.Fatal(err)
	}
	w.write(t, w.bin, string(self))
	if err := os.Chmod(w.bin, 0o755); err != nil {
		t.Fatal(err)
	}
	w.write(t, filepath.Join(root, "payload", "lib", "libflatpark-spawn.so"), "lib")
	w.write(t, filepath.Join(root, "payload", "VERSION"), testVersion+"\n")
	w.env = []string{
		"FPS_RUN_MAIN=1", "LC_ALL=C", "PATH=/usr/bin:/bin", "SHELL=/bin/sh",
		"HOME=" + filepath.Join(root, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(root, "config"),
		"XDG_STATE_HOME=" + filepath.Join(root, "state"),
		"XDG_DATA_HOME=" + filepath.Join(root, "data"),
		"XDG_RUNTIME_DIR=" + filepath.Join(root, "run"),
		"FLATPAK_USER_DIR=" + w.user,
		"FLATPAK_SYSTEM_DIR=" + filepath.Join(root, "flatpak-system"),
		"FLATPAK_CONFIG_DIR=" + filepath.Join(root, "flatpak-config"),
		"FLATPARK_SPAWN_FLATPAK=" + fake,
		"FAKE=" + root,
	}
	return w
}

func mustExecutable(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

// newFakeWorld is newSetWorld (the name the tests used before 0.4).
func newFakeWorld(t *testing.T) setWorld { return newSetWorld(t) }

func (w setWorld) run(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(w.bin, args...)
	cmd.Env = w.env
	cmd.Dir = w.root
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

func (w setWorld) write(t *testing.T, file, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// install makes the fake flatpak know app, with metadata md.
func (w setWorld) install(t *testing.T, app, md string) {
	t.Helper()
	w.write(t, filepath.Join(w.root, "meta", app), md)
	if err := os.MkdirAll(filepath.Join(w.user, "app", app, "current"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (w setWorld) override(app string) string { return filepath.Join(w.user, "overrides", app) }

func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (w setWorld) log(t *testing.T) string {
	b, _ := os.ReadFile(filepath.Join(w.root, "log"))
	os.Remove(filepath.Join(w.root, "log"))
	return string(b)
}

const userConfig = `# my settings
default: fallback   # 0.3's default

shims:
  - nvim   # for vscode-neovim

apps:
  # the editor
  com.example.Editor:
    level: listed
    forward: [git]
`

const appMeta = "[Application]\nname=com.example.App\n\n[Environment]\nZYPAK_LD_PRELOAD=/app/lib/z.so\n"

// The switch from the command line: enable deploys the payload and
// writes the override, set re-applies it, disable takes it out again.
func TestEnableSetDisable(t *testing.T) {
	w := newSetWorld(t)
	w.write(t, w.config, userConfig)
	w.install(t, "com.example.App", appMeta)
	root := w.state
	override := w.override("com.example.App")
	if !strings.HasPrefix(override, os.TempDir()) {
		t.Fatalf("not isolated: %s", override)
	}

	out, errs, code := w.run(t, "enable", "com.example.App")
	if code != 0 {
		t.Fatalf("%d\n%s%s", code, out, errs)
	}
	got := read(t, override)
	for _, want := range []string{
		"filesystems=" + root + "/" + testVersion + ":ro;" + root + "/apps/com.example.App:create;\n",
		"[Session Bus Policy]\norg.freedesktop.Flatpak=talk\n",
		"FLATPARK_SPAWN_ENABLE=1\n", "FLATPARK_SPAWN_TALK=1\n", "FLATPARK_SPAWN_ROOT=" + root + "\n",
		"LD_PRELOAD=" + root + "/" + testVersion + "/lib/libflatpark-spawn.so\n",
		"ZYPAK_LD_PRELOAD=" + root + "/" + testVersion + "/lib/libflatpark-spawn.so:/app/lib/z.so\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("override: no %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "home;") {
		t.Errorf("home below full:\n%s", got)
	}
	if b, err := os.ReadFile(filepath.Join(root, testVersion, "bin", "flatpark-spawn")); err != nil || len(b) == 0 {
		t.Errorf("payload not deployed: %v", err)
	}
	if p := read(t, filepath.Join(root, "apps", "com.example.App", "policy")); p != "format 1\ngen 0\nlevel fallback\n" {
		t.Errorf("policy %q", p)
	}
	if l, err := os.Readlink(filepath.Join(root, "apps", "com.example.App", "shims-"+testVersion, "nvim")); err != nil ||
		l != filepath.Join(root, testVersion, "bin", "flatpark-spawn") {
		t.Errorf("shim: %q %v", l, err)
	}
	if !strings.Contains(out, "flatpark-spawn on for com.example.App: payload 0.4.0, level fallback") || !strings.Contains(out, "Restart com.example.App") {
		t.Errorf("output:\n%s", out)
	}

	// Level full: home and /tmp; back to listed: gone again.
	out, errs, code = w.run(t, "set", "com.example.App", "level=full")
	if code != 0 || !strings.Contains(read(t, override), ";home;/tmp;\n") || !strings.Contains(read(t, override), "FLATPARK_SPAWN_FS=home,/tmp\n") ||
		!strings.Contains(out, "now sees home, /tmp") {
		t.Fatalf("full: %d\n%s%s\n%s", code, out, errs, read(t, override))
	}
	if p := read(t, filepath.Join(root, "apps", "com.example.App", "policy")); p != "format 1\ngen 0\nlevel full\n" {
		t.Errorf("policy %q", p)
	}
	out, _, code = w.run(t, "set", "com.example.App", "level=listed", "forward+=gh")
	if code != 0 || strings.Contains(read(t, override), "home;") || strings.Contains(read(t, override), "FLATPARK_SPAWN_FS") ||
		!strings.Contains(out, "no longer sees home, /tmp") {
		t.Fatalf("listed: %d\n%s\n%s", code, out, read(t, override))
	}
	if p := read(t, filepath.Join(root, "apps", "com.example.App", "policy")); p != "format 1\ngen 0\nlevel listed\nforward gh\n" {
		t.Errorf("policy %q", p)
	}
	// set no longer touches a talk-name.
	if strings.Contains(w.log(t), "override") {
		t.Error("set ran flatpak override")
	}

	out, _, code = w.run(t, "status")
	if code != 0 || !strings.Contains(out, "com.example.App  listed    payload 0.4.0") {
		t.Errorf("status: %d\n%s", code, out)
	}

	cfg := read(t, w.config)
	out, errs, code = w.run(t, "disable", "com.example.App")
	if code != 0 {
		t.Fatalf("%d\n%s%s", code, out, errs)
	}
	if _, err := os.Stat(override); err == nil {
		t.Errorf("override left:\n%s", read(t, override))
	}
	if _, err := os.Stat(filepath.Join(root, "apps", "com.example.App")); err == nil {
		t.Error("the app's directory left")
	}
	if read(t, w.config) != cfg {
		t.Error("disable changed config.yaml")
	}
	// set for an app that is off: a note.
	if out, _, _ := w.run(t, "set", "com.example.App", "level=full"); !strings.Contains(out, "com.example.App: flatpark-spawn is off for it (flatpark-spawn enable com.example.App") {
		t.Errorf("off: %s", out)
	}
}

func TestEnableLevelOffAndMigration(t *testing.T) {
	w := newSetWorld(t)
	// A 0.3 config.yaml, default: off: moved into ROOT, and the app gets
	// level fallback.
	legacy := filepath.Join(w.root, "config", "flatpark-spawn", "config.yaml")
	w.write(t, legacy, "# old\ndefault: off\n")
	w.install(t, "com.example.App", "[Application]\nname=x\n\n[Session Bus Policy]\norg.freedesktop.Flatpak=talk\n")
	out, errs, code := w.run(t, "enable", "com.example.App")
	if code != 0 {
		t.Fatalf("%d\n%s%s", code, out, errs)
	}
	if got := read(t, w.config); got != "# old\ndefault: off\napps:\n  com.example.App:\n    level: fallback\n" {
		t.Errorf("config:\n%s", got)
	}
	if _, err := os.Stat(legacy); err == nil {
		t.Error("the old file is still there")
	}
	if read(t, legacy+".moved") != "# old\ndefault: off\n" {
		t.Error("no config.yaml.moved")
	}
	if !strings.Contains(out, "moved ") || !strings.Contains(out, "apps.com.example.App.level: fallback (it was at level off)") {
		t.Errorf("output:\n%s", out)
	}
	// The manifest has the talk-name: the override does not.
	if got := read(t, w.override("com.example.App")); strings.Contains(got, "Session Bus Policy") || strings.Contains(got, "FLATPARK_SPAWN_TALK") {
		t.Errorf("override:\n%s", got)
	}
}

func TestManageErrorsAndStatus(t *testing.T) {
	w := newSetWorld(t)
	if out, _, code := w.run(t, "enable", "--help"); code != 0 || !strings.Contains(out, "Usage:") {
		t.Errorf("help: %d", code)
	}
	for _, args := range [][]string{{"enable"}, {"enable", "a", "b"}, {"enable", "nope"}, {"disable"}, {"status", "x.y.Z"}} {
		if _, errs, code := w.run(t, args...); code != 2 || !strings.Contains(errs, "flatpark-spawn: "+args[0]+": ") {
			t.Errorf("%v: %d %s", args, code, errs)
		}
	}
	if _, errs, code := w.run(t, "enable", "com.example.Missing"); code != 1 || !strings.Contains(errs, "not installed") {
		t.Errorf("not installed: %d %s", code, errs)
	}
	if out, _, code := w.run(t, "status"); code != 0 || !strings.Contains(out, "apps: none") {
		t.Errorf("status, none: %d %s", code, out)
	}
	// Leftovers: a payload that is gone, an app that is gone.
	w.install(t, "com.example.App", appMeta)
	if _, errs, code := w.run(t, "enable", "com.example.App"); code != 0 {
		t.Fatal(errs)
	}
	os.RemoveAll(filepath.Join(w.state, testVersion))
	os.RemoveAll(filepath.Join(w.user, "app", "com.example.App"))
	out, _, code := w.run(t, "status")
	if code != 1 || !strings.Contains(out, "✗ com.example.App: its override points at") || !strings.Contains(out, "✗ com.example.App: not installed") ||
		!strings.Contains(out, "flatpark-spawn disable com.example.App removes its entries") {
		t.Errorf("status: %d\n%s", code, out)
	}
	// sync after a hand edit.
	w.write(t, w.config, "default: full\n")
	if out, errs, code := w.run(t, "sync"); code != 0 || !strings.Contains(out, "com.example.App: synced (level full") {
		t.Errorf("sync: %d %s %s", code, out, errs)
	}
	if p := read(t, filepath.Join(w.state, "apps", "com.example.App", "policy")); p != "format 1\ngen 0\nlevel full\n" {
		t.Errorf("policy %q", p)
	}
	if _, errs, code := w.run(t, "sync", "com.example.Other"); code != 1 || !strings.Contains(errs, "not switched on") {
		t.Errorf("sync of an app that is off: %d %s", code, errs)
	}
}

// In a sandbox the switch is refused: it is the host's.
func TestManageInSandbox(t *testing.T) {
	info := filepath.Join(t.TempDir(), ".flatpak-info")
	if err := os.WriteFile(info, []byte("[Application]\nname=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func(old string) { flatpakInfo = old }(flatpakInfo)
	flatpakInfo = info
	var out, errb bytes.Buffer
	if code := runManage("enable", []string{"com.example.App"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "works on the host") {
		t.Errorf("%d %s", code, errb.String())
	}
}

func TestSetErrors(t *testing.T) {
	w := newFakeWorld(t)
	out, _, code := w.run(t, "set", "--help")
	if code != 0 || !strings.Contains(out, "level=default") {
		t.Errorf("help: %d %s", code, out)
	}
	for _, args := range [][]string{
		{"set"}, {"set", "com.example.App"}, {"set", "nope", "level=full"}, {"set", "com.example.App", "level=max"},
		{"set", "com.example.App", "level+=full"}, {"set", "com.example.App", "forward=git"}, {"set", "com.example.App", "path+=x"},
		{"set", "--default", "level=default"}, {"set", "--default", "forward+=git"}, {"set", "com.example.App", "shims+=-x"},
		{"set", "--default", "--reset"}, {"set", "com.example.App", "level=unset"}, {"set", "com.example.App", "--rest"},
	} {
		if _, errs, code := w.run(t, args...); code != 2 || !strings.Contains(errs, "flatpark-spawn: set: ") {
			t.Errorf("%v: %d %s", args, code, errs)
		}
	}
	// A file with an error is left alone.
	bad := "# mine\nshimz: [nvim]\n"
	w.write(t, w.config, bad)
	_, errs, code := w.run(t, "set", "com.example.App", "level=full")
	if code != 1 || !strings.Contains(errs, `config.yaml:2: unknown key "shimz" (did you mean shims?)`) || read(t, w.config) != bad {
		t.Errorf("%d %s", code, errs)
	}
	if _, err := os.Stat(filepath.Join(w.root, "log")); err == nil {
		t.Error("flatpak called for a file that was not changed")
	}
	// Nothing to change: 0, the file as it was.
	w.write(t, w.config, userConfig)
	out, _, code = w.run(t, "set", "com.example.Editor", "forward+=git")
	if code != 0 || !strings.Contains(out, "nothing to change") || read(t, w.config) != userConfig {
		t.Errorf("%d %s", code, out)
	}
}

// Inside an app, set and check APP-ID are the host's: one sentence with the
// host command to run (this same file: the payload has the same path
// there) or Parkland, exit 2, the host never asked.
func TestSetInSandbox(t *testing.T) {
	info := filepath.Join(t.TempDir(), ".flatpak-info")
	if err := os.WriteFile(info, []byte("[Application]\nname=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func(old string) { flatpakInfo = old }(flatpakInfo)
	flatpakInfo = info
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := runSet([]string{"com.example.App", "level=full"}, &out, &errb)
	want := "flatpark-spawn: set works on the host: run `" + exe + " set ...` there, or use Parkland\n"
	if code != 2 || out.Len() != 0 || errb.String() != want {
		t.Errorf("set: exit %d, stdout %q, stderr %q, want %q", code, out.String(), errb.String(), want)
	}
	errb.Reset()
	if code := checkApp("com.example.App", &out, &errb); code != 2 ||
		errb.String() != "flatpark-spawn: check works on the host: run `"+exe+" check ...` there, or use Parkland\n" {
		t.Errorf("check: %d %s", code, errb.String())
	}
	// --help needs no host.
	out.Reset()
	if code := runSet([]string{"--help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "--reset") {
		t.Errorf("help: %d", code)
	}
}

func TestParseSet(t *testing.T) {
	app, ops, err := parseSet([]string{"com.example.App", "level=listed", "forward+=git", "forward-=gh",
		"local+=sed", "local-=awk", "shims+=rg", "shims-=nvim", "level=default"})
	want := []spawnconf.Op{
		spawnconf.SetLevel("com.example.App", spawnconf.Listed),
		spawnconf.Add("com.example.App", "forward", "git"), spawnconf.Remove("com.example.App", "forward", "gh"),
		spawnconf.Add("com.example.App", "local", "sed"), spawnconf.Remove("com.example.App", "local", "awk"),
		spawnconf.Add("com.example.App", "shims", "rg"), spawnconf.Remove("com.example.App", "shims", "nvim"),
		spawnconf.ClearLevel("com.example.App"),
	}
	if err != nil || app != "com.example.App" || !reflect.DeepEqual(ops, want) {
		t.Fatalf("%q %v %v", app, ops, err)
	}
	app, ops, err = parseSet([]string{"--default", "level=off", "shims+=a=b", "level=unset"})
	if err != nil || app != "" || !reflect.DeepEqual(ops, []spawnconf.Op{spawnconf.SetLevel("", spawnconf.Off),
		spawnconf.Add("", "shims", "a=b"), spawnconf.ClearLevel("")}) {
		t.Fatalf("%q %v %v", app, ops, err)
	}
	app, ops, err = parseSet([]string{"com.example.App", "--reset", "level=full"})
	if err != nil || !reflect.DeepEqual(ops, []spawnconf.Op{spawnconf.DeleteApp(app), spawnconf.SetLevel(app, spawnconf.Full)}) {
		t.Fatalf("%q %v %v", app, ops, err)
	}
}

func TestCheckApp(t *testing.T) {
	w := newFakeWorld(t)
	w.write(t, w.config, `default: listed
shims: [nvim, rg]
local: [python3]
apps:
  com.example.Editor:
    forward: [git, gh]
    shims: [-nvim, fd]
`)
	w.install(t, "com.example.Editor", "[Application]\nname=x\n")
	out, errs, code := w.run(t, "check", "com.example.Editor")
	if code != 0 {
		t.Fatalf("%d\n%s%s", code, out, errs)
	}
	want := `config: ~/../flatpak-user/flatpark-spawn/config.yaml (found)

com.example.Editor
  level      listed (from default:)
  forward    git, gh
  local      python3 (global)
  shims      rg (global), fd, -nvim (drops the global nvim)
  switch     off: flatpark-spawn does nothing for this app (flatpark-spawn enable com.example.Editor, or Parkland)

status: ~/../flatpak-user/flatpark-spawn/status/com.example.Editor.json: none yet (the host side writes it at the app's first request)
`
	// HOME is a sibling of the Flatpak directory: no ~ in the paths.
	want = strings.ReplaceAll(want, "~/..", w.root)
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}

	st := spawnconf.Status{Version: "0.3.0", Updated: "2026-11-29T10:00:00Z", Level: spawnconf.Fallback,
		Forward: []spawnconf.Lookup{{Name: "git", Path: "/usr/bin/git"}, {Name: "gh", Missing: true}},
		Shims:   []spawnconf.Lookup{{Name: "rg", Path: "/usr/bin/rg"}}}
	b, _ := json.Marshal(st)
	w.write(t, filepath.Join(w.state, "status", "com.example.Editor.json"), string(b))
	w.write(t, filepath.Join(w.root, "perms", "com.example.Editor"), permsTalk)
	out, _, code = w.run(t, "check", "com.example.Editor")
	for _, s := range []string{
		"  ! written at level fallback: the app follows the file at its next request to the host\n",
		"  forward\n    ✓ git → /usr/bin/git\n    ✗ gh  not found on the host\n",
		"  shims\n    ✓ rg → /usr/bin/rg\n    ? fd not looked up yet\n",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in\n%s", s, out)
		}
	}
	if code != 1 {
		t.Errorf("a name missing on the host: exit %d", code)
	}

	// An app the file does not name, not installed.
	out, _, code = w.run(t, "check", "com.example.Other")
	if code != 0 || !strings.Contains(out, "  (no apps.com.example.Other in the file)\n") ||
		!strings.Contains(out, "? flatpak info com.example.Other failed") {
		t.Errorf("%d\n%s", code, out)
	}
	// On, and the talk-name revoked by an override.
	if _, errs, code := w.run(t, "enable", "com.example.Editor"); code != 0 {
		t.Fatal(errs)
	}
	out, _, code = w.run(t, "check", "com.example.Editor")
	if !strings.Contains(out, "  switch     on (payload 0.4.0, talk-name added by the switch)\n") {
		t.Errorf("on: %d\n%s", code, out)
	}
	os.Remove(filepath.Join(w.root, "perms", "com.example.Editor")) // the fake shows no talk-name
	out, _, code = w.run(t, "check", "com.example.Editor")
	if code != 1 || !strings.Contains(out, "✗ no --talk-name=org.freedesktop.Flatpak after the overrides") {
		t.Errorf("revoked: %d\n%s", code, out)
	}
	// `check` alone keeps 0.2's behaviour; a non-id is a host command.
	if out, _, _ := w.run(t, "check"); !strings.Contains(out, "use_login_shell_path") {
		t.Errorf("check:\n%s", out)
	}
}

func TestSetReset(t *testing.T) {
	w := newFakeWorld(t)
	w.write(t, w.config, userConfig)

	// --reset removes apps.<id>.
	out, errs, code := w.run(t, "set", "com.example.Editor", "--reset")
	if code != 0 {
		t.Fatalf("%d\n%s%s", code, out, errs)
	}
	want := strings.Replace(userConfig, "  com.example.Editor:\n    level: listed\n    forward: [git]\n", "", 1)
	if got := read(t, w.config); got != want {
		t.Fatalf("config:\n%s", got)
	}
	for _, s := range []string{"apps.com.example.Editor: removed\n"} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in\n%s", s, out)
		}
	}
	// Again: nothing to change, nothing said about permissions.
	if out, _, code := w.run(t, "set", "com.example.Editor", "--reset"); code != 0 || !strings.Contains(out, "nothing to change") ||
		strings.Contains(out, "permission") {
		t.Errorf("%d %s", code, out)
	}

	// --default level=unset removes default: (its line, comment and all).
	out, _, code = w.run(t, "set", "--default", "level=unset")
	if code != 0 || !strings.Contains(out, "default: removed (fallback → fallback, the built-in default)") {
		t.Fatalf("%d %s", code, out)
	}
	if got := read(t, w.config); got != strings.Replace(want, "default: fallback   # 0.3's default\n", "", 1) {
		t.Fatalf("config:\n%s", got)
	}

}
