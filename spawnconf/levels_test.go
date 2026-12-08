package spawnconf

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const appVS = "com.visualstudio.code"

func TestLevelsSchema(t *testing.T) {
	c, e := parse(t, `default: listed
shims: [nvim, rg]
local: [python3]
apps:
  com.visualstudio.code:
    level: full
    forward: [git, gh, ~/bin/mise, /usr/bin/../bin/node, git]
    shims: [-nvim, fd]
    local: [-python3, sed]
  com.example.Empty:
  com.example.Off: {level: off}
`)
	if e != nil {
		t.Fatal(e)
	}
	want := Config{
		Default:           Listed,
		UseLoginShellPath: true,
		Shims:             []string{"nvim", "rg"},
		Local:             []string{"python3"},
		Apps: map[string]App{
			appVS: {Level: Full, Forward: []string{"git", "gh", home + "/bin/mise", "/usr/bin/node"},
				Shims: []string{"-nvim", "fd"}, Local: []string{"-python3", "sed"}},
			"com.example.Empty": {},
			"com.example.Off":   {Level: Off},
		},
	}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("got  %+v\nwant %+v", c, want)
	}
	// `off` is a string in YAML 1.2 (yaml.v3), not false.
	if c, e := parse(t, "default: off\n"); e != nil || c.Default != Off {
		t.Fatalf("default: off: %+v %v", c, e)
	}
}

func TestLevelsErrors(t *testing.T) {
	for _, tc := range []struct {
		body, want string
		strict     bool
	}{
		{"default: ful\n", `config.yaml:1: default: unknown level "ful" (did you mean full?)`, true},
		{"default: true\n", "config.yaml:1: default must be one of off, explicit, listed, fallback, full", true},
		{"default: [full]\n", "config.yaml:1: default must be one of", true},
		{"apps: [a]\n", "config.yaml:1: apps must be a mapping of app ids", true},
		{"apps:\n  code: {level: full}\n", `config.yaml:2: apps: "code" is not a Flatpak app id`, true},
		{"apps:\n  com.a.B: {levle: full}\n", `config.yaml:2: apps.com.a.B: unknown key "levle" (did you mean level?)`, true},
		{"apps:\n  com.a.B: {include_path: [/x]}\n", `apps.com.a.B: unknown key "include_path" (known: level, forward, local, shims)`, true},
		{"apps:\n  com.a.B: {level: listed, level: full}\n", `apps.com.a.B: "level" is set twice`, true},
		{"apps:\n  com.a.B: full\n", "config.yaml:2: apps.com.a.B must be a mapping", true},
		{"apps:\n  com.a.B:\n    forward: [-git]\n", `apps.com.a.B.forward: "-git": there is no global forward list`, true},
		{"apps:\n  com.a.B:\n    forward: [/app/bin/x]\n", "not supported in this version", true},
		{"apps:\n  com.a.B:\n    forward: [rel/x]\n", `"rel/x" is not a command name or an absolute path`, true},
		{"apps:\n  com.a.B:\n    forward: [\"a b\"]\n", `"a b" is not a command name`, true},
		{"apps:\n  com.a.B:\n    shims: [-a/b]\n", `apps.com.a.B.shims: "-a/b" is not a command name`, true},
		{"shims: [-nvim]\n", `shims: "-nvim": -name removes a global entry, only below apps.<id>`, false},
		{"local: [-sed]\n", `local: "-sed": -name removes`, false},
		{"local: [a/b]\n", `local: "a/b" is not a command name`, false},
		// A syntax error before or after apps:/default: still counts.
		{"shims: [a\napps:\n  com.a.B: {level: listed}\n", "YAML syntax", true},
		{"\"default\": explicit\nshims: [a\n", "YAML syntax", true},
		{"shims: [a, b\nexclude_path: [/x]\n", "YAML syntax", false},
		{"# default: full\nshims: [a/b]\n", "is not a command name", false},
	} {
		_, e := parse(t, tc.body)
		if e == nil || !strings.Contains(e.Error(), tc.want) || e.Strict != tc.strict {
			t.Errorf("%q:\n got  %v (strict %v)\n want %s (strict %v)", tc.body, e, e != nil && e.Strict, tc.want, tc.strict)
		}
	}
}

func TestLevelsFallbackOnError(t *testing.T) {
	// No apps: or default: the defaults, level fallback for every app.
	c, err := Parse([]byte("include_paths: [/x]\n"), "c", home)
	if err == nil || Resolve(c, appVS).Level != Fallback {
		t.Fatalf("without apps:/default: %v %+v", err, c)
	}
	// With them: level explicit, no lists.
	c, err = Parse([]byte("shims: [nvim]\napps:\n  com.visualstudio.code: {level: listd, forward: [git]}\n"), "c", home)
	eff := Resolve(c, appVS)
	if err == nil || eff.Level != Explicit || len(eff.Shims) != 0 || len(eff.Forward) != 0 {
		t.Fatalf("with apps: %v %+v", err, eff)
	}
	// Unreadable: what it says is unknown, so explicit.
	dir := t.TempDir()
	c, exists, err := Load(dir, home) // a directory: EISDIR
	if err == nil || !exists || Resolve(c, appVS).Level != Explicit {
		t.Fatalf("unreadable: %v %v %+v", exists, err, c)
	}
}

func TestExplicitForwardWarns(t *testing.T) {
	c, e := parse(t, "default: explicit\napps:\n  com.a.B:\n    forward: [git]\n  com.a.C:\n    level: listed\n    forward: [git]\n")
	if e != nil {
		t.Fatal(e)
	}
	if len(c.Warnings) != 1 || c.Warnings[0].Line != 4 || !strings.Contains(c.Warnings[0].Msg, "apps.com.a.B.forward is ignored") {
		t.Fatalf("warnings: %+v", c.Warnings)
	}
	if eff := Resolve(c, "com.a.B"); eff.Level != Explicit || len(eff.Forward) != 0 {
		t.Fatalf("explicit ignores forward: %+v", eff)
	}
	if eff := Resolve(c, "com.a.C"); eff.Level != Listed || !reflect.DeepEqual(eff.Forward, []string{"git"}) {
		t.Fatalf("listed keeps it: %+v", eff)
	}
}

func TestResolve(t *testing.T) {
	c, e := parse(t, `shims: [nvim, rg]
local: [python3, node]
apps:
  com.visualstudio.code:
    level: listed
    forward: [git, node, /usr/bin/node, /opt/x/bin/gh, sed]
    shims: [-nvim, fd, rg]
    local: [-python3, sed]
  com.example.Off:
    level: off
    shims: [x]
`)
	if e != nil {
		t.Fatal(e)
	}
	got := Resolve(c, appVS)
	want := Effective{AppID: appVS, Level: Listed, Configured: true,
		// node and sed are local, as a name and as a path's basename
		Forward: []string{"git", "/opt/x/bin/gh"},
		Local:   []string{"node", "sed"},
		Shims:   []string{"rg", "fd"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	other := Resolve(c, "com.example.Other")
	if other.Level != Fallback || other.Configured || !reflect.DeepEqual(other.Shims, []string{"nvim", "rg"}) ||
		!reflect.DeepEqual(other.Local, []string{"python3", "node"}) || other.Forward != nil {
		t.Fatalf("no apps entry: the default and the global lists: %+v", other)
	}
	if off := Resolve(c, "com.example.Off"); off.Level != Off || off.Shims != nil || off.Local != nil {
		t.Fatalf("off has nothing: %+v", off)
	}
	if d := Resolve(Default(), ""); d.Level != Fallback {
		t.Fatalf("no file: %+v", d)
	}
	if !got.Forwards("git") || !got.Forwards("/usr/bin/git") || !got.Forwards("/opt/x/bin/gh") ||
		got.Forwards("gh") || got.Forwards("/usr/bin/gh") || got.Forwards("node") || got.Forwards("a/git") {
		t.Error("Forwards: names by name or basename, paths exactly")
	}
}

func TestAllows(t *testing.T) {
	mk := func(level Level) Effective {
		return Effective{Level: level, Forward: []string{"git", "/opt/x/gh"}, Local: []string{"sed"}, Shims: []string{"nvim", "sed"}}
	}
	type q struct {
		kind   Request
		target string
	}
	all := []q{
		{ReqExplicit, "cat"}, {ReqShim, "nvim"}, {ReqShim, "sed"}, {ReqAuto, "cat"}, {ReqAuto, "git"},
		{ReqAuto, "nvim"}, {ReqAuto, "sed"}, {ReqAuto, "/usr/bin/git"}, {ReqAuto, "/opt/x/gh"},
		{ReqAuto, "/usr/bin/cat"}, {ReqAuto, "/usr/bin/sed"},
	}
	want := map[Level][]bool{
		Off:      {false, false, false, false, false, false, false, false, false, false, false},
		Explicit: {true, true, false, false, false, true, false, false, false, false, false},
		Listed:   {true, true, false, false, true, true, false, true, true, false, false},
		Fallback: {true, true, false, true, true, true, false, true, true, true, true},
		Full:     {true, true, false, true, true, true, false, true, true, true, true},
	}
	for _, l := range Levels {
		e := mk(l)
		for i, r := range all {
			if got := e.Allows(r.kind, r.target); got != want[l][i] {
				t.Errorf("%s: %v %s: got %v", l, r.kind, r.target, got)
			}
		}
	}
}

func TestValidAppID(t *testing.T) {
	for id, want := range map[string]bool{
		"com.visualstudio.code": true, "org.flatpark.FpsE2E.Fd": true, "io.github.a_b.C-d": true,
		"com.example": false, "com..x": false, "com.1x.y": false, "com.a-b.c": false, "a/b.c.d": false,
		"": false, "com.example.App ": false, strings.Repeat("a.", 128) + "b": false,
	} {
		if got := ValidAppID(id); got != want {
			t.Errorf("%q: %v", id, got)
		}
	}
}

func TestHostPaths(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, tc := range []struct {
		env  map[string]string
		root string
	}{
		// On the host: the Flatpak user directory's flatpark-spawn/.
		{map[string]string{"HOME": "/h"}, "/h/.local/share/flatpak/flatpark-spawn"},
		{map[string]string{"HOME": "/h", "XDG_DATA_HOME": "/d", "HOST_XDG_DATA_HOME": "/no"}, "/d/flatpak/flatpark-spawn"},
		{map[string]string{"HOME": "/h", "XDG_DATA_HOME": "/d", "FLATPAK_USER_DIR": "/u/"}, "/u/flatpark-spawn"},
		{map[string]string{"HOME": "/h", "XDG_DATA_HOME": "rel"}, "/h/.local/share/flatpak/flatpark-spawn"},
		// In a sandbox: XDG_DATA_HOME is the app's own, HOST_XDG_DATA_HOME
		// the host's.
		{map[string]string{"HOME": "/h", "FLATPAK_ID": "com.a.B", "XDG_DATA_HOME": "/h/.var/app/com.a.B/data"},
			"/h/.local/share/flatpak/flatpark-spawn"},
		{map[string]string{"HOME": "/h", "FLATPAK_ID": "com.a.B", "HOST_XDG_DATA_HOME": "/hd"}, "/hd/flatpak/flatpark-spawn"},
		// FLATPARK_SPAWN_ROOT, inside and out; only absolute.
		{map[string]string{"HOME": "/h", "FLATPAK_ID": "com.a.B", "FLATPARK_SPAWN_ROOT": "/t/root/"}, "/t/root"},
		{map[string]string{"HOME": "/h", "FLATPARK_SPAWN_ROOT": "rel"}, "/h/.local/share/flatpak/flatpark-spawn"},
	} {
		p := HostPaths(env(tc.env))
		want := Paths{Root: tc.root, Config: tc.root + "/config.yaml", State: tc.root}
		if p != want {
			t.Errorf("%v: %+v, want %+v", tc.env, p, want)
		}
		if Path(env(tc.env)) != want.Config || RootPath(env(tc.env)) != tc.root {
			t.Errorf("%v: Path/RootPath differ from HostPaths", tc.env)
		}
		if f := p.StatusFile("com.a.B"); f != tc.root+"/status/com.a.B.json" {
			t.Errorf("%v: status file %s", tc.env, f)
		}
	}
}

func TestMigrateConfig(t *testing.T) {
	dir := t.TempDir()
	m := map[string]string{"HOME": dir, "XDG_CONFIG_HOME": filepath.Join(dir, "cfg"), "XDG_DATA_HOME": filepath.Join(dir, "data")}
	env := func(k string) string { return m[k] }
	legacy := filepath.Join(dir, "cfg", "flatpark-spawn", "config.yaml")
	root := filepath.Join(dir, "data", "flatpak", "flatpark-spawn")
	if moved, err := MigrateConfig(env); moved || err != nil {
		t.Fatalf("nothing to move: %v %v", moved, err)
	}
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("default: full\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Not with FLATPARK_SPAWN_ROOT (a test's ROOT), not in a sandbox.
	for _, k := range []string{"FLATPARK_SPAWN_ROOT", "FLATPAK_ID"} {
		m[k] = "/x"
		if moved, _ := MigrateConfig(env); moved {
			t.Errorf("moved with %s", k)
		}
		delete(m, k)
	}
	if moved, err := MigrateConfig(env); !moved || err != nil {
		t.Fatalf("move: %v %v", moved, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "config.yaml")); string(b) != "default: full\n" {
		t.Errorf("ROOT/config.yaml: %q", b)
	}
	if _, err := os.Stat(legacy + ".moved"); err != nil {
		t.Error(err)
	}
	// A ROOT/config.yaml already there wins; the old file stays.
	if err := os.WriteFile(legacy, []byte("default: off\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if moved, _ := MigrateConfig(env); moved {
		t.Error("moved over an existing file")
	}
	if b, _ := os.ReadFile(legacy); string(b) != "default: off\n" {
		t.Error("the old file changed")
	}
}

func TestReadStatus(t *testing.T) {
	p := Paths{State: t.TempDir()}
	if _, err := p.ReadStatus(appVS); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("no file: %v", err)
	}
	if _, err := p.ReadStatus("../x"); err == nil {
		t.Fatal("an invalid id is an error")
	}
	if p.StatusFile(appVS) != filepath.Join(p.State, "status", appVS+".json") {
		t.Fatal(p.StatusFile(appVS))
	}
	body := `{"version":"0.3.0","updated":"2026-11-29T10:00:00Z","level":"listed","config_error":"",
"shims":[{"name":"nvim","path":"/usr/bin/nvim"},{"name":"rg","missing":true}],
"forward":[{"name":"git","path":"/usr/bin/git"},{"name":"gh","missing":true}],"future_field":1}`
	if err := os.MkdirAll(filepath.Dir(p.StatusFile(appVS)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.StatusFile(appVS), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := p.ReadStatus(appVS)
	want := Status{Version: "0.3.0", Updated: "2026-11-29T10:00:00Z", Level: Listed,
		Shims:   []Lookup{{Name: "nvim", Path: "/usr/bin/nvim"}, {Name: "rg", Missing: true}},
		Forward: []Lookup{{Name: "git", Path: "/usr/bin/git"}, {Name: "gh", Missing: true}}}
	if err != nil || !reflect.DeepEqual(s, want) {
		t.Fatalf("%v\n got  %+v\n want %+v", err, s, want)
	}
}
