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
// (FLATPAK_USER_DIR, FLATPAK_SYSTEM_DIR, FLATPAK_CONFIG_DIR). The flatpak it
// calls is FLATPARK_SPAWN_FLATPAK: /usr/bin/flatpak itself (never PATH's
// flatpak, which may be rpak) or a fake.
type setWorld struct {
	root, bin, config, state, user string
	env                            []string
}

func newSetWorld(t *testing.T, flatpak string) setWorld {
	t.Helper()
	root := t.TempDir()
	w := setWorld{root: root, bin: filepath.Join(root, "bin", "flatpark-spawn"),
		config: filepath.Join(root, "config", "flatpark-spawn", "config.yaml"),
		state:  filepath.Join(root, "state", "flatpark-spawn"),
		user:   filepath.Join(root, "flatpak-user")}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(w.bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, w.bin); err != nil {
		t.Fatal(err)
	}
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
		"FLATPARK_SPAWN_FLATPAK=" + flatpak,
		"FAKE=" + root,
	}
	return w
}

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

func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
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

// With the real flatpak: the override file gets the talk-name and loses it.
func TestSetRealFlatpak(t *testing.T) {
	const flatpak = "/usr/bin/flatpak"
	if _, err := os.Stat(flatpak); err != nil {
		t.Skip("no /usr/bin/flatpak")
	}
	w := newSetWorld(t, flatpak)
	w.write(t, w.config, userConfig)
	override := filepath.Join(w.user, "overrides", "com.example.App")
	if !strings.HasPrefix(override, os.TempDir()) {
		t.Fatalf("not isolated: %s", override)
	}

	out, errs, code := w.run(t, "set", "com.example.App", "level=listed", "forward+=gh")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	want := userConfig + "  com.example.App:\n    level: listed\n    forward: [gh]\n"
	if got := read(t, w.config); got != want {
		t.Fatalf("config:\n%s", got)
	}
	if got := read(t, override); !strings.Contains(got, "[Session Bus Policy]\norg.freedesktop.Flatpak=talk\n") {
		t.Fatalf("override:\n%s", got)
	}
	if !strings.Contains(out, "+ gh") || !strings.Contains(out, "permission: flatpak override --user --talk-name=org.freedesktop.Flatpak com.example.App") {
		t.Errorf("output:\n%s", out)
	}

	// A list alone leaves the permission alone.
	st, _ := os.Stat(override)
	if _, errs, code := w.run(t, "set", "com.example.App", "shims-=nvim"); code != 0 {
		t.Fatal(errs)
	}
	if st2, _ := os.Stat(override); !st2.ModTime().Equal(st.ModTime()) {
		t.Error("the override changed for a list")
	}
	if got := read(t, w.config); !strings.HasSuffix(got, "    forward: [gh]\n    shims: [-nvim]\n") {
		t.Fatalf("config:\n%s", got)
	}

	out, errs, code = w.run(t, "set", "com.example.App", "level=off")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if got := read(t, override); !strings.Contains(got, "org.freedesktop.Flatpak=none\n") {
		t.Fatalf("override:\n%s", got)
	}
	if !strings.Contains(out, "switched off") {
		t.Errorf("output:\n%s", out)
	}

	// Back to the default level, the app still configured (its lists):
	// the permission again.
	if _, errs, code := w.run(t, "set", "com.example.App", "level=default"); code != 0 {
		t.Fatal(errs)
	}
	if got := read(t, override); !strings.Contains(got, "org.freedesktop.Flatpak=talk\n") {
		t.Fatalf("override:\n%s", got)
	}
	// The rest of the file never changed.
	if got := read(t, w.config); !strings.HasPrefix(got, userConfig) {
		t.Fatalf("config:\n%s", got)
	}
}

// fakeFlatpak logs its arguments; `info --show-permissions ID` prints
// $FAKE/perms/ID (not installed without it); override fails while
// $FAKE/fail exists.
const fakeFlatpak = `#!/bin/sh
echo "$*" >> "$FAKE/log"
case "$1" in
--installations) echo "$FAKE/system"; exit 0 ;;
info) [ -f "$FAKE/perms/$3" ] && exec cat "$FAKE/perms/$3"; echo "error: $3 not installed" >&2; exit 1 ;;
override) [ -f "$FAKE/fail" ] && { echo boom >&2; exit 1; }; exit 0 ;;
esac
exit 1
`

const permsTalk = "[Context]\nshared=network;\n\n[Session Bus Policy]\norg.freedesktop.Flatpak=talk\n"

func newFakeWorld(t *testing.T) setWorld {
	t.Helper()
	root := t.TempDir()
	fake := filepath.Join(root, "flatpak")
	if err := os.WriteFile(fake, []byte(fakeFlatpak), 0o755); err != nil {
		t.Fatal(err)
	}
	return newSetWorld(t, fake)
}

func (w setWorld) log(t *testing.T) string {
	b, _ := os.ReadFile(filepath.Join(w.root, "log"))
	os.Remove(filepath.Join(w.root, "log"))
	return string(b)
}

func TestSetPermission(t *testing.T) {
	w := newFakeWorld(t)
	w.write(t, w.config, userConfig)
	w.write(t, filepath.Join(w.root, "perms", "com.example.Editor"), permsTalk)

	// Has it already: no override.
	out, errs, code := w.run(t, "set", "com.example.Editor", "level=full")
	if code != 0 || !strings.Contains(out, "permission: has org.freedesktop.Flatpak already") {
		t.Fatalf("%d\n%s%s", code, out, errs)
	}
	if l := w.log(t); strings.Contains(l, "override") {
		t.Errorf("log: %s", l)
	}

	out, _, code = w.run(t, "set", "com.example.Editor", "level=off")
	if l := w.log(t); code != 0 || !strings.Contains(l, "override --user --no-talk-name=org.freedesktop.Flatpak com.example.Editor\n") {
		t.Fatalf("%d %s\nlog: %s", code, out, l)
	}

	// The permission from the whole session bus survives --no-talk-name.
	w.write(t, filepath.Join(w.root, "perms", "com.example.Bus"), "[Context]\nsockets=wayland;session-bus;\n")
	out, _, _ = w.run(t, "set", "com.example.Bus", "level=off")
	if !strings.Contains(out, "! com.example.Bus still reaches org.freedesktop.Flatpak") {
		t.Errorf("session-bus: %s", out)
	}

	// A list for an app without the permission: a hint, no override.
	w.write(t, filepath.Join(w.root, "perms", "com.example.Bare"), "[Context]\nshared=network;\n")
	w.log(t)
	out, _, _ = w.run(t, "set", "com.example.Bare", "forward+=git")
	if !strings.Contains(out, "has no --talk-name=org.freedesktop.Flatpak") || strings.Contains(w.log(t), "override") {
		t.Errorf("hint: %s", out)
	}

	// flatpak fails after the file was written: said so, exit 1.
	w.write(t, filepath.Join(w.root, "fail"), "")
	out, errs, code = w.run(t, "set", "com.example.New", "level=listed")
	if code != 1 || !strings.Contains(errs, "config.yaml was changed, but the permission was not") ||
		!strings.Contains(errs, "run it yourself: flatpak override --user --talk-name=org.freedesktop.Flatpak com.example.New") {
		t.Fatalf("%d\n%s%s", code, out, errs)
	}
	if !strings.Contains(read(t, w.config), "  com.example.New:\n    level: listed\n") {
		t.Error("config not written")
	}
}

func TestSetDefaultMismatch(t *testing.T) {
	w := newFakeWorld(t)
	w.write(t, w.config, userConfig)
	ext := "[Application]\nname=x\n\n[Extension org.flatpark.Spawn]\ndirectory=lib/flatpark-spawn\n"
	for dir, apps := range map[string][]string{w.user: {"com.example.Spawned", "com.example.Plain", "com.example.Editor"},
		filepath.Join(w.root, "system"): {"com.example.System"}} {
		for _, id := range apps {
			md := ext
			if id == "com.example.Plain" {
				md = "[Application]\nname=x\n"
			}
			w.write(t, filepath.Join(dir, "app", id, "current", "active", "metadata"), md)
			w.write(t, filepath.Join(w.root, "perms", id), permsTalk)
		}
	}
	out, errs, code := w.run(t, "set", "--default", "level=off")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	// Editor has a level of its own; Plain does not use flatpark-spawn.
	want := "Permission and level no longer match (set a level for each, which also sets its permission):\n" +
		"  com.example.Spawned: level off, has --talk-name=org.freedesktop.Flatpak\n" +
		"  com.example.System: level off, has --talk-name=org.freedesktop.Flatpak\n"
	if !strings.HasSuffix(out, want) || !strings.Contains(out, "default: fallback → off") {
		t.Fatalf("output:\n%s", out)
	}
	if l := w.log(t); strings.Contains(l, "override") {
		t.Errorf("--default changed a permission: %s", l)
	}
	// Back: nothing newly inconsistent.
	out, _, _ = w.run(t, "set", "--default", "level=fallback")
	if strings.Contains(out, "no longer match") {
		t.Errorf("output:\n%s", out)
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

// Inside an app that cannot reach the host (no talk-name; here no session
// bus at all): exit 2, with the two ways to give it the permission.
func TestSetInSandboxNoHost(t *testing.T) {
	info := filepath.Join(t.TempDir(), ".flatpak-info")
	if err := os.WriteFile(info, []byte("[Application]\nname=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func(old string) { flatpakInfo = old }(flatpakInfo)
	flatpakInfo = info
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "no-bus"))
	t.Setenv("FLATPAK_ID", "com.example.Me")
	var out, errb bytes.Buffer
	code := runSet([]string{"com.example.App", "level=full", "forward+=it's"}, &out, &errb)
	if !strings.HasPrefix(errb.String(), "flatpark-spawn: set: cannot reach the host from com.example.Me: ") {
		t.Errorf("first line: %s", errb.String())
	}
	// The one-off way first, the override second with what it also does.
	want := "It runs on the host, which needs this app to have --talk-name=org.freedesktop.Flatpak. Give it that for this one run:\n" +
		"  flatpak run --talk-name=org.freedesktop.Flatpak --command=flatpark-spawn com.example.Me set com.example.App level=full 'forward+=it'\\''s'\n" +
		"or for good, on the host, and run this again:\n" +
		"  flatpak override --user --talk-name=org.freedesktop.Flatpak com.example.Me\n" +
		"(that also switches flatpark-spawn on for com.example.Me from then on, at its level: default: unless it has its own)\n" +
		"(The FlatPark manager does the same without a terminal.)\n"
	if !strings.HasSuffix(errb.String(), want) {
		t.Errorf("got\n%s\nwant the end\n%s", errb.String(), want)
	}
	if code != 2 || out.Len() != 0 {
		t.Errorf("exit %d, stdout %q", code, out.String())
	}
	errb.Reset()
	if code := checkApp("com.example.App", &out, &errb); code != 2 || !strings.Contains(errb.String(), "flatpark-spawn: check: cannot reach the host") {
		t.Errorf("check: %d %s", code, errb.String())
	}
	// --help needs no host.
	out.Reset()
	if code := runSet([]string{"--help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "--reset") {
		t.Errorf("help: %d", code)
	}
}

// The host end of an app's set/check: --x-cli SUBCOMMAND ..., as
// HostCommand runs it.
func TestHostCLI(t *testing.T) {
	w := newFakeWorld(t)
	out, errs, code := w.run(t, "--x-cli", "set", "com.example.App", "shims+=rg")
	if code != 0 || !strings.Contains(read(t, w.config), "  com.example.App:\n    shims: [rg]\n") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if out, _, code := w.run(t, "--x-cli", "check", "com.example.App"); code != 0 || !strings.Contains(out, "shims      rg\n") {
		t.Errorf("check: %d %s", code, out)
	}
	for _, args := range [][]string{{"--x-cli"}, {"--x-cli", "login"}, {"--x-cli", "check"}, {"--x-cli", "check", "nope"}} {
		if _, errs, code := w.run(t, args...); code != 2 || !strings.Contains(errs, "expected set ... or check APP-ID") {
			t.Errorf("%v: %d %s", args, code, errs)
		}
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
	w.write(t, filepath.Join(w.root, "perms", "com.example.Editor"), permsTalk)
	out, errs, code := w.run(t, "check", "com.example.Editor")
	if code != 0 {
		t.Fatalf("%d\n%s%s", code, out, errs)
	}
	want := `config: ~/../config/flatpark-spawn/config.yaml (found)

com.example.Editor
  level      listed (from default:)
  forward    git, gh
  local      python3 (global)
  shims      rg (global), fd, -nvim (drops the global nvim)
  permission ✓ --talk-name=org.freedesktop.Flatpak

status: ~/../state/flatpark-spawn/status/com.example.Editor.json: none yet (the host side writes it when the app starts)
`
	// HOME is a sibling of the config directory: no ~ in the paths.
	want = strings.ReplaceAll(want, "~/..", w.root)
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}

	st := spawnconf.Status{Version: "0.3.0", Updated: "2026-11-29T10:00:00Z", Level: spawnconf.Fallback,
		Forward: []spawnconf.Lookup{{Name: "git", Path: "/usr/bin/git"}, {Name: "gh", Missing: true}},
		Shims:   []spawnconf.Lookup{{Name: "rg", Path: "/usr/bin/rg"}}}
	b, _ := json.Marshal(st)
	w.write(t, filepath.Join(w.state, "status", "com.example.Editor.json"), string(b))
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

	// Off with the permission; an app the file does not name.
	out, _, code = w.run(t, "check", "com.example.Other")
	if code != 0 || !strings.Contains(out, "  (no apps.com.example.Other in the file)\n") ||
		!strings.Contains(out, "permission ? (flatpak info com.example.Other failed") {
		t.Errorf("%d\n%s", code, out)
	}
	w.write(t, filepath.Join(w.root, "perms", "com.example.Off"), permsTalk)
	if _, errs, code := w.run(t, "set", "com.example.Off", "level=off"); code != 0 {
		t.Fatal(errs)
	}
	w.write(t, filepath.Join(w.root, "perms", "com.example.Off"), permsTalk) // the fake did not take it away
	out, _, code = w.run(t, "check", "com.example.Off")
	if code != 1 || !strings.Contains(out, "permission ✗ the level is off, but the app has --talk-name") {
		t.Errorf("%d\n%s", code, out)
	}
	// `check` alone keeps 0.2's behaviour; a non-id is a host command.
	if out, _, _ := w.run(t, "check"); !strings.Contains(out, "use_login_shell_path") {
		t.Errorf("check:\n%s", out)
	}
}

func TestSetReset(t *testing.T) {
	w := newFakeWorld(t)
	w.write(t, w.config, userConfig)
	w.write(t, filepath.Join(w.root, "perms", "com.example.Editor"), permsTalk)

	// --reset removes apps.<id>; the permission stays, said so.
	out, errs, code := w.run(t, "set", "com.example.Editor", "--reset")
	if code != 0 {
		t.Fatalf("%d\n%s%s", code, out, errs)
	}
	want := strings.Replace(userConfig, "  com.example.Editor:\n    level: listed\n    forward: [git]\n", "", 1)
	if got := read(t, w.config); got != want {
		t.Fatalf("config:\n%s", got)
	}
	for _, s := range []string{"apps.com.example.Editor: removed\n",
		"permission: left as it is (has --talk-name=org.freedesktop.Flatpak); com.example.Editor now follows default: fallback\n"} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in\n%s", s, out)
		}
	}
	if l := w.log(t); strings.Contains(l, "override") {
		t.Errorf("--reset changed the permission: %s", l)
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

	// Reset into default: off while the app has the permission: a warning.
	w.write(t, w.config, "default: off\napps:\n  com.example.Editor: {level: listed}\n")
	out, _, _ = w.run(t, "set", "com.example.Editor", "--reset")
	if !strings.Contains(out, "now follows default: off\n! com.example.Editor is at level off but can still reach the host itself; "+
		"flatpark-spawn set com.example.Editor level=off removes the permission\n") {
		t.Errorf("%s", out)
	}
	if l := w.log(t); strings.Contains(l, "override") {
		t.Errorf("--reset changed the permission: %s", l)
	}
}
