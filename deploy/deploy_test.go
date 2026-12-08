package deploy

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/internal/proto"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

const app = "org.example.App"

// world is a Deploy below a temporary $HOME, with the payload of version
// 0.4.0 installed and the app installed in the user installation.
func world(t *testing.T) *Deploy {
	t.Helper()
	// Not t.TempDir: a subtest's name (with ',' or "'") would be in it.
	home, err := os.MkdirTemp("", "fps-deploy-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	d := &Deploy{
		Root:    filepath.Join(home, ".local/share/flatpak/flatpark-spawn"),
		Home:    home,
		UID:     1000,
		UserDir: filepath.Join(home, ".local/share/flatpak"),
	}
	if _, err := d.Install(payload("0.4.0")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(d.UserDir, "app", app, "current"), 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func payload(version string) fstest.MapFS {
	return fstest.MapFS{
		"VERSION":                  {Data: []byte(version + "\n"), Mode: 0o644},
		"bin/flatpark-spawn":       {Data: []byte("#!/bin/sh\necho " + version + "\n"), Mode: 0o755},
		"lib/libflatpark-spawn.so": {Data: []byte("lib " + version), Mode: 0o644},
		"share/fish/vendor_functions.d/fish_command_not_found.fish": {Data: []byte("function x; end\n"), Mode: 0o644},
	}
}

func entryMap(es []Entry) map[string]string {
	m := map[string]string{}
	for _, e := range es {
		m[e.Group+"|"+e.Key+"|"+e.Value] = e.Flag()
	}
	return m
}

func flags(es []Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Flag())
	}
	return out
}

func TestEntries(t *testing.T) {
	d := world(t)
	es, err := d.Entries(app, "0.4.0", Metadata{Env: map[string]string{"ZYPAK_LD_PRELOAD": "/app/lib/z.so"}}, spawnconf.Fallback)
	if err != nil {
		t.Fatal(err)
	}
	r := d.Root
	want := []string{
		"--filesystem=~/.local/share/flatpak/flatpark-spawn/0.4.0:ro",
		"--filesystem=~/.local/share/flatpak/flatpark-spawn/apps/" + app + ":create",
		"--talk-name=org.freedesktop.Flatpak",
		"--env=FLATPARK_SPAWN_TALK=1",
		"--env=FLATPARK_SPAWN_ENABLE=1",
		"--env=FLATPARK_SPAWN_ROOT=" + r,
		"--env=FLATPARK_SPAWN_CACHE=" + r + "/apps/" + app,
		"--env=FLATPARK_SPAWN_SHIMS=" + r + "/apps/" + app + "/shims-0.4.0",
		"--env=LD_PRELOAD=" + r + "/0.4.0/lib/libflatpark-spawn.so",
		"--env=ZYPAK_LD_PRELOAD=" + r + "/0.4.0/lib/libflatpark-spawn.so:/app/lib/z.so",
		"--env=TMPDIR=/run/user/1000/app/" + app,
		`--env=BASH_FUNC_command_not_found_handle%%=() { ` + r + `/0.4.0/bin/flatpark-spawn --x-shell "${0##*/}" "$@"; }`,
	}
	if got := flags(es); !reflect.DeepEqual(got, want) {
		t.Errorf("entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, e := range es {
		if !d.Owned(e.Group, e.Key, e.Value) && e.Group != GroupSessionBus {
			t.Errorf("not recognised as the switch's: %s", e.Flag())
		}
	}

	// The manifest has the talk-name: not written; level full: home and
	// /tmp, marked.
	md := ParseMetadata([]byte("[Context]\nfilesystems=xdg-download;\n\n[Session Bus Policy]\norg.freedesktop.Flatpak=talk\n"))
	es, err = d.Entries(app, "0.4.0", md, spawnconf.Full)
	if err != nil {
		t.Fatal(err)
	}
	m := entryMap(es)
	if _, ok := m[GroupSessionBus+"|"+TalkName+"|talk"]; ok {
		t.Error("talk-name written although the manifest has it")
	}
	for _, k := range []string{"Context|filesystems|home", "Context|filesystems|/tmp", "Environment|FLATPARK_SPAWN_FS|home,/tmp"} {
		if _, ok := m[k]; !ok {
			t.Errorf("full: no %s in %v", k, flags(es))
		}
	}
	for _, grant := range []string{"home:ro", "host"} {
		md := md
		md.Filesystems = append(md.Filesystems[:len(md.Filesystems):len(md.Filesystems)], grant)
		es, _ = d.Entries(app, "0.4.0", md, spawnconf.Full)
		m = entryMap(es)
		if _, ok := m["Context|filesystems|home"]; ok {
			t.Errorf("full: home written although the manifest grants %s", grant)
		}
		if _, ok := m["Environment|FLATPARK_SPAWN_FS|/tmp"]; !ok {
			t.Errorf("full: FLATPARK_SPAWN_FS should list /tmp alone: %v", flags(es))
		}
	}

	if _, err := d.Entries("not an id", "0.4.0", Metadata{}, spawnconf.Full); err == nil {
		t.Error("an invalid app id")
	}
	if _, err := d.Entries(app, "../x", Metadata{}, spawnconf.Full); err == nil {
		t.Error("an invalid version")
	}
	bad := *d
	bad.Root = "/a;b"
	if _, err := bad.Entries(app, "0.4.0", Metadata{}, spawnconf.Full); err == nil {
		t.Error("a ROOT with ';'")
	}
	// A helper path with a space is quoted in the handler.
	spaced := *d
	spaced.Root = "/home/a b/root"
	es, _ = spaced.Entries(app, "0.4.0", Metadata{}, spawnconf.Fallback)
	if got := es[len(es)-1].Value; got != `() { '/home/a b/root/0.4.0/bin/flatpark-spawn' --x-shell "${0##*/}" "$@"; }` {
		t.Errorf("quoted handler: %s", got)
	}
}

// userOverride is an override as flatpak writes it, with entries of the
// user's own in every group the switch writes to.
const userOverride = `[Context]
filesystems=xdg-documents;~/src:ro;

[Session Bus Policy]
org.example.Other=talk

[Environment]
LD_PRELOAD=/app/lib/mine.so
EDITOR=nvim
`

func writeOverride(t *testing.T, d *Deploy, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(d.UserDir, "overrides"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.OverrideFile(app), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readOverride(t *testing.T, d *Deploy) (string, bool) {
	t.Helper()
	b, err := os.ReadFile(d.OverrideFile(app))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b), true
}

func enable(t *testing.T, d *Deploy, version string, md Metadata, level spawnconf.Level) error {
	t.Helper()
	es, err := d.Entries(app, version, md, level)
	if err != nil {
		t.Fatal(err)
	}
	return d.WriteOverride(app, es, md)
}

// TestOverrideRoundTrip: writing the switch's entries and removing them
// again leaves the override file as it was, byte for byte, or absent when
// there was none; also through a change of level and of version.
func TestOverrideRoundTrip(t *testing.T) {
	mdZypak := Metadata{Env: map[string]string{"LD_PRELOAD": "/app/lib/m.so", "ZYPAK_LD_PRELOAD": "/app/lib/z.so"}}
	for _, tc := range []struct {
		name, before string
		md           Metadata
		steps        []spawnconf.Level
	}{
		{"no file", "", Metadata{}, []spawnconf.Level{spawnconf.Fallback}},
		{"no file, full then fallback", "", Metadata{}, []spawnconf.Level{spawnconf.Full, spawnconf.Fallback, spawnconf.Full}},
		{"a file of the user's", userOverride, Metadata{}, []spawnconf.Level{spawnconf.Listed}},
		{"a file of the user's, full", userOverride, Metadata{}, []spawnconf.Level{spawnconf.Full}},
		{"the manifest's preload", "", mdZypak, []spawnconf.Level{spawnconf.Fallback}},
		{"the user's talk-name, host and TMPDIR", "[Context]\nfilesystems=host;\n\n[Session Bus Policy]\norg.freedesktop.Flatpak=talk\n\n[Environment]\nTMPDIR=/var/tmp\n",
			Metadata{}, []spawnconf.Level{spawnconf.Full, spawnconf.Explicit}},
		{"one group only", "[Environment]\nEDITOR=vi\n", Metadata{}, []spawnconf.Level{spawnconf.Full}},
		{"talk-name revoked by the user", "[Session Bus Policy]\norg.freedesktop.Flatpak=none\n", Metadata{}, []spawnconf.Level{spawnconf.Fallback}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := world(t)
			if tc.before != "" {
				writeOverride(t, d, tc.before)
			}
			for _, l := range tc.steps {
				if err := enable(t, d, "0.4.0", tc.md, l); err != nil {
					t.Fatal(err)
				}
				st, err := d.State(app)
				if err != nil || !st.On || st.Version != "0.4.0" {
					t.Fatalf("state after enable at %s: %+v %v", l, st, err)
				}
			}
			mid, _ := readOverride(t, d)
			if tc.before != "" && !strings.Contains(tc.before, "flatpark") {
				// What the user had is all still there.
				for _, l := range strings.Split(strings.TrimSpace(tc.before), "\n") {
					if strings.HasPrefix(l, "filesystems=") || strings.HasPrefix(l, "LD_PRELOAD=") {
						continue
					}
					if !strings.Contains(mid, l) {
						t.Errorf("line %q lost while on:\n%s", l, mid)
					}
				}
			}
			if err := d.RemoveOverride(app, tc.md); err != nil {
				t.Fatal(err)
			}
			after, exists := readOverride(t, d)
			if tc.before == "" && exists {
				t.Errorf("left a file:\n%s", after)
			} else if after != tc.before {
				t.Errorf("not as before.\nbefore:\n%s\nwhile on:\n%s\nafter:\n%s", tc.before, mid, after)
			}
			if st, _ := d.State(app); st.On {
				t.Errorf("still on: %+v", st)
			}
		})
	}
}

func TestOverrideKeepsTheUsers(t *testing.T) {
	d := world(t)
	writeOverride(t, d, "[Session Bus Policy]\norg.freedesktop.Flatpak=none\n\n[Environment]\nTMPDIR=/var/tmp\nLD_PRELOAD=/app/lib/mine.so\n")
	if err := enable(t, d, "0.4.0", Metadata{}, spawnconf.Full); err != nil {
		t.Fatal(err)
	}
	got, _ := readOverride(t, d)
	for _, want := range []string{"org.freedesktop.Flatpak=none\n", "TMPDIR=/var/tmp\n",
		"LD_PRELOAD=" + d.Lib("0.4.0") + ":/app/lib/mine.so\n", "filesystems=" + d.display(d.PayloadDir("0.4.0")) + ":ro;"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "FLATPARK_SPAWN_TALK") {
		t.Errorf("the user's talk-name marked as the switch's:\n%s", got)
	}
	st, _ := d.State(app)
	if st.Talk || !reflect.DeepEqual(st.FS, []string{"home", "/tmp"}) {
		t.Errorf("state %+v", st)
	}
}

// TestLevelChange: leaving full removes the filesystems the switch added,
// and only those.
func TestLevelChange(t *testing.T) {
	d := world(t)
	writeOverride(t, d, "[Context]\nfilesystems=/tmp;\n")
	if err := enable(t, d, "0.4.0", Metadata{}, spawnconf.Full); err != nil {
		t.Fatal(err)
	}
	got, _ := readOverride(t, d)
	if !strings.Contains(got, "filesystems=/tmp;") || !strings.Contains(got, ";home;") || !strings.Contains(got, "FLATPARK_SPAWN_FS=home\n") {
		t.Fatalf("full:\n%s", got)
	}
	if err := enable(t, d, "0.4.0", Metadata{}, spawnconf.Fallback); err != nil {
		t.Fatal(err)
	}
	got, _ = readOverride(t, d)
	if strings.Contains(got, "home;") || strings.Contains(got, "FLATPARK_SPAWN_FS") || !strings.Contains(got, "filesystems=/tmp;") {
		t.Fatalf("back to fallback:\n%s", got)
	}
}

// TestFullFromHost: an override from a 0.4 preview, which gave level full
// `host`, gets `home` instead when synced, and the old grant goes.
func TestFullFromHost(t *testing.T) {
	d := world(t)
	if err := enable(t, d, "0.4.0", Metadata{}, spawnconf.Full); err != nil {
		t.Fatal(err)
	}
	got, _ := readOverride(t, d)
	got = strings.Replace(got, ";home;", ";host;", 1)
	got = strings.Replace(got, "FLATPARK_SPAWN_FS=home,/tmp", "FLATPARK_SPAWN_FS=host,/tmp", 1)
	writeOverride(t, d, got)
	if err := enable(t, d, "0.4.0", Metadata{}, spawnconf.Full); err != nil {
		t.Fatal(err)
	}
	got, _ = readOverride(t, d)
	if strings.Contains(got, "host;") || !strings.Contains(got, ";home;") || !strings.Contains(got, "FLATPARK_SPAWN_FS=home,/tmp\n") {
		t.Fatalf("after sync:\n%s", got)
	}
}

func TestOnlyUp(t *testing.T) {
	d := world(t)
	if _, err := d.Install(payload("0.4.1")); err != nil {
		t.Fatal(err)
	}
	if err := enable(t, d, "0.4.1", Metadata{}, spawnconf.Fallback); err != nil {
		t.Fatal(err)
	}
	before, _ := readOverride(t, d)
	if err := enable(t, d, "0.4.0", Metadata{}, spawnconf.Fallback); !errors.Is(err, ErrDowngrade) {
		t.Fatalf("downgrade: %v", err)
	}
	if after, _ := readOverride(t, d); after != before {
		t.Error("a refused downgrade changed the file")
	}
	if _, err := d.Install(payload("0.5.0")); err != nil {
		t.Fatal(err)
	}
	if err := enable(t, d, "0.5.0", Metadata{}, spawnconf.Fallback); err != nil {
		t.Fatal(err)
	}
	got, _ := readOverride(t, d)
	if strings.Contains(got, "0.4.1") || !strings.Contains(got, "/0.5.0/lib/") {
		t.Errorf("upgrade left the old version:\n%s", got)
	}
}

func TestCompareVersions(t *testing.T) {
	order := []string{"0.0.0-dev", "0.3.2", "0.3.2-dirty", "0.3.2-3-g5f60766", "0.3.2-3-g5f60766-dirty", "0.3.2-12-gabc", "0.3.10", "0.4.0", "1.0.0"}
	for i := range order {
		for j := range order {
			want := cmp(i, j)
			if got := CompareVersions(order[i], order[j]); got != want {
				t.Errorf("CompareVersions(%s, %s) = %d, want %d", order[i], order[j], got, want)
			}
		}
	}
}

func TestInstall(t *testing.T) {
	d := world(t)
	b, err := os.ReadFile(d.Helper("0.4.0"))
	if err != nil || string(b) != "#!/bin/sh\necho 0.4.0\n" {
		t.Fatalf("helper: %q %v", b, err)
	}
	if st, _ := os.Stat(d.Helper("0.4.0")); st.Mode().Perm() != 0o755 {
		t.Errorf("helper mode %v", st.Mode())
	}
	if st, _ := os.Stat(d.Lib("0.4.0")); st.Mode().Perm() != 0o644 {
		t.Errorf("lib mode %v", st.Mode())
	}
	if _, err := os.Stat(filepath.Join(d.PayloadDir("0.4.0"), "share/fish/vendor_functions.d/fish_command_not_found.fish")); err != nil {
		t.Error(err)
	}
	// Again: nothing to do. Another build of the same version: refused.
	if v, err := d.Install(payload("0.4.0")); err != nil || v != "0.4.0" {
		t.Errorf("again: %q %v", v, err)
	}
	other := payload("0.4.0")
	other["bin/flatpark-spawn"] = &fstest.MapFile{Data: []byte("other"), Mode: 0o755}
	if _, err := d.Install(other); !errors.Is(err, ErrVersionConflict) {
		t.Errorf("conflict: %v", err)
	}
	broken := payload("0.4.2")
	delete(broken, "lib/libflatpark-spawn.so")
	if _, err := d.Install(broken); err == nil {
		t.Error("a payload without the library")
	}
	if _, err := os.Stat(d.PayloadDir("0.4.2")); err == nil {
		t.Error("a refused payload left its directory")
	}
	if vs, _ := d.Versions(); !reflect.DeepEqual(vs, []string{"0.4.0"}) {
		t.Errorf("versions %v", vs)
	}
	if left, _ := filepath.Glob(filepath.Join(d.Root, ".*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestSync(t *testing.T) {
	d := world(t)
	if err := d.Sync(app); !errors.Is(err, ErrNotOn) {
		t.Fatalf("not on: %v", err)
	}
	if err := enable(t, d, "0.4.0", Metadata{}, spawnconf.Fallback); err != nil {
		t.Fatal(err)
	}
	cfg := "default: listed\nshims: [nvim]\napps:\n  " + app + ":\n    forward: [git]\n    local: [python3]\n"
	if err := os.WriteFile(d.Paths().Config, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.Sync(app); err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(d.AppDir(app), names.CachePolicy)
	b, _ := os.ReadFile(policy)
	if string(b) != "format 1\ngen 0\nlevel listed\nforward git\nlocal python3\n" {
		t.Errorf("policy %q", b)
	}
	for _, n := range []string{"nvim", "flatpark-spawn", "host-spawn"} {
		if l, err := os.Readlink(filepath.Join(d.ShimDir(app, "0.4.0"), n)); err != nil || l != d.Helper("0.4.0") {
			t.Errorf("shim %s: %q %v", n, l, err)
		}
	}
	if entries, _ := os.ReadDir(d.ShimDir(app, "0.4.0")); len(entries) != 3 {
		t.Errorf("shim directory: %v", entries)
	}
	// A lookup cache made under the policy before goes with it.
	if _, err := os.Stat(filepath.Join(d.AppDir(app), "d")); err == nil {
		t.Error("lookup cache left after a new policy")
	}
	// The agent's answer (the real generation, the same policy) is kept,
	// and so is the cache made under it.
	agent := proto.Policy{Level: "listed", Forward: []string{"git"}, Local: []string{"python3"}}.
		WithGen(spawnconf.Fingerprint(d.Paths().Config)).Text()
	if err := os.MkdirAll(filepath.Join(d.AppDir(app), "d", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policy, []byte(agent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Sync(app); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(policy); string(b) != agent {
		t.Errorf("an unchanged policy was rewritten: %q", b)
	}
	if _, err := os.Stat(filepath.Join(d.AppDir(app), "d", "x")); err != nil {
		t.Error("the lookup cache of the current policy was emptied")
	}
	// config.yaml changed in what the policy does not show: generation 0.
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(d.Paths().Config, []byte(cfg+"include_path: [/opt/x]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.Sync(app); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(policy); !strings.HasPrefix(string(b), "format 1\ngen 0\n") {
		t.Errorf("a changed config.yaml kept the old generation: %q", b)
	}
	// A symlink the app put in place of the policy is replaced, not
	// written through.
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Remove(policy)
	if err := os.Symlink(target, policy); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.Paths().Config, []byte("default: off\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.Sync(app); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "x" {
		t.Errorf("written through a symlink: %q", b)
	}
	if b, _ := os.ReadFile(policy); string(b) != "format 1\ngen 0\nlevel off\n" {
		t.Errorf("policy at off %q", b)
	}
	if _, err := os.Stat(d.ShimDir(app, "0.4.0")); err == nil {
		t.Error("shims left at level off")
	}
}

// The fixed links come once, also when config.yaml lists them too.
func TestShimNames(t *testing.T) {
	got := shimNames([]string{"nvim", "host-spawn", "rg", "nvim"})
	if want := []string{"flatpark-spawn", "host-spawn", "nvim", "rg"}; !reflect.DeepEqual(got, want) {
		t.Errorf("shimNames: %v, want %v", got, want)
	}
	if got := shimNames(nil); !reflect.DeepEqual(got, []string{"flatpark-spawn", "host-spawn"}) {
		t.Errorf("shimNames(nil): %v", got)
	}
}

func TestOverrideSymlinkNotEdited(t *testing.T) {
	d := world(t)
	target := filepath.Join(t.TempDir(), "mine")
	if err := os.WriteFile(target, []byte("[Environment]\nA=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(d.UserDir, "overrides"), 0o755)
	if err := os.Symlink(target, d.OverrideFile(app)); err != nil {
		t.Fatal(err)
	}
	if err := enable(t, d, "0.4.0", Metadata{}, spawnconf.Fallback); !errors.Is(err, ErrSymlink) {
		t.Errorf("symlink: %v", err)
	}
	if b, _ := os.ReadFile(target); string(b) != "[Environment]\nA=1\n" {
		t.Errorf("changed: %q", b)
	}
}

func TestCheckAndGC(t *testing.T) {
	d := world(t)
	for _, v := range []string{"0.3.9", "0.4.1", "0.4.2"} {
		if _, err := d.Install(payload(v)); err != nil {
			t.Fatal(err)
		}
	}
	if err := enable(t, d, "0.3.9", Metadata{}, spawnconf.Fallback); err != nil {
		t.Fatal(err)
	}
	if err := d.Sync(app); err != nil {
		t.Fatal(err)
	}
	// A second app, uninstalled, pointing at a payload that is gone.
	gone := "org.example.Gone"
	es, _ := d.Entries(gone, "0.2.0", Metadata{}, spawnconf.Fallback)
	if err := d.WriteOverride(gone, es, Metadata{}); err != nil {
		t.Fatal(err)
	}
	// Overrides of another ROOT are not ours.
	other := *d
	other.Root = filepath.Join(d.Home, "other-root")
	es, _ = other.Entries("org.example.Foreign", "0.4.0", Metadata{}, spawnconf.Fallback)
	if err := other.WriteOverride("org.example.Foreign", es, Metadata{}); err != nil {
		t.Fatal(err)
	}
	problems, err := d.Check()
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, p := range problems {
		kinds[p.App+" "+p.Kind] = true
	}
	want := map[string]bool{app + " " + ProblemOutdated: true, gone + " " + ProblemPayloadMissing: true,
		gone + " " + ProblemUninstalled: true, gone + " " + ProblemNoPolicy: true}
	if !reflect.DeepEqual(kinds, want) {
		t.Errorf("problems %v, want %v", problems, want)
	}

	// Old shim dirs of a version that goes, and a stale temporary payload.
	stale := filepath.Join(d.Root, ".0.4.3.tmp-99")
	os.MkdirAll(stale, 0o755)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(stale, old, old)
	os.MkdirAll(filepath.Join(d.AppDir(app), "shims-0.4.0"), 0o755)
	os.MkdirAll(filepath.Join(d.AppDir(app), ".auto-0.4.0.12-34"), 0o755)
	removed, err := d.GC()
	if err != nil {
		t.Fatal(err)
	}
	// Kept: 0.3.9 (in use), 0.4.1 and 0.4.2 (the newest two). Removed: 0.4.0.
	if vs, _ := d.Versions(); !reflect.DeepEqual(vs, []string{"0.3.9", "0.4.1", "0.4.2"}) {
		t.Errorf("after GC: %v (removed %v)", vs, removed)
	}
	for _, p := range []string{stale, filepath.Join(d.AppDir(app), "shims-0.4.0"), filepath.Join(d.AppDir(app), ".auto-0.4.0.12-34")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s left (removed %v)", p, removed)
		}
	}
	if _, err := os.Stat(d.ShimDir(app, "0.3.9")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
}

func TestPayloadOf(t *testing.T) {
	d := world(t)
	if dir, ok := PayloadOf(d.Helper("0.4.0")); !ok || dir != d.PayloadDir("0.4.0") {
		t.Errorf("PayloadOf: %q %v", dir, ok)
	}
	if _, ok := PayloadOf("/usr/bin/flatpark-spawn"); ok {
		t.Error("/usr/bin is no payload")
	}
}
