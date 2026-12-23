package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flatpark/gate/gateconf"
)

// oldOverride is what flatpark-spawn 0.4.0 wrote at level full over a file
// with entries of the user's.
const oldOverride = `[Context]
filesystems=~/mine;~/.local/share/flatpak/flatpark-spawn/0.4.0:ro;~/.local/share/flatpak/flatpark-spawn/apps/org.example.App:create;home;/tmp;

[Session Bus Policy]
org.freedesktop.Flatpak=talk

[Environment]
MINE=1
FLATPARK_SPAWN_FS=home,/tmp
FLATPARK_SPAWN_TALK=1
FLATPARK_SPAWN_ENABLE=1
FLATPARK_SPAWN_ROOT=HOME/.local/share/flatpak/flatpark-spawn
FLATPARK_SPAWN_CACHE=HOME/.local/share/flatpak/flatpark-spawn/apps/org.example.App
FLATPARK_SPAWN_SHIMS=HOME/.local/share/flatpak/flatpark-spawn/apps/org.example.App/shims-0.4.0
LD_PRELOAD=HOME/.local/share/flatpak/flatpark-spawn/0.4.0/lib/libflatpark-spawn.so:/app/lib/user.so
ZYPAK_LD_PRELOAD=HOME/.local/share/flatpak/flatpark-spawn/0.4.0/lib/libflatpark-spawn.so
TMPDIR=/run/user/1000/app/org.example.App
BASH_FUNC_command_not_found_handle%%=() { HOME/.local/share/flatpak/flatpark-spawn/0.4.0/bin/flatpark-spawn --x-shell "${0##*/}" "$@"; }
`

func oldWorld(t *testing.T) *Deploy {
	d := world(t)
	writeOverride(t, d, strings.ReplaceAll(oldOverride, "HOME", d.Home))
	return d
}

func TestOldNameState(t *testing.T) {
	d := oldWorld(t)
	st, err := d.State(app)
	if err != nil || !st.On || !st.Old || st.Version != "0.4.0" || !st.Talk || len(st.FS) != 2 {
		t.Fatalf("%+v %v", st, err)
	}
	ps, err := d.Check()
	if err != nil || len(ps) != 1 || ps[0].Kind != ProblemOldName {
		t.Errorf("Check: %v %v", ps, err)
	}
}

func TestOldNameRewritten(t *testing.T) {
	d := oldWorld(t)
	// Also with a payload that sorts before the old one: they do not compare.
	if _, err := d.Install(payload("0.1.0")); err != nil {
		t.Fatal(err)
	}
	if err := enable(t, d, "0.1.0", Metadata{}, gateconf.Full); err != nil {
		t.Fatal(err)
	}
	got, _ := readOverride(t, d)
	for _, bad := range []string{"flatpark-spawn", "FLATPARK_SPAWN"} {
		if strings.Contains(got, bad) {
			t.Errorf("%s is left in\n%s", bad, got)
		}
	}
	for _, want := range []string{"~/mine;", "MINE=1", "FLATPARK_GATE_FS=home,/tmp", "FLATPARK_GATE_TALK=1",
		"LD_PRELOAD=" + d.Lib("0.1.0") + ":/app/lib/user.so\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in\n%s", want, got)
		}
	}
	if st, _ := d.State(app); !st.On || st.Old || st.Version != "0.1.0" {
		t.Errorf("%+v", st)
	}
}

func TestOldNameRemoved(t *testing.T) {
	d := oldWorld(t)
	if err := d.RemoveOverride(app, Metadata{}); err != nil {
		t.Fatal(err)
	}
	got, _ := readOverride(t, d)
	want := "[Context]\nfilesystems=~/mine;\n\n[Environment]\nMINE=1\nLD_PRELOAD=/app/lib/user.so\n"
	if strings.TrimSpace(got) != strings.TrimSpace(want) {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestOldNameElsewhere(t *testing.T) {
	// Another ROOT's switch (FLATPARK_SPAWN_ROOT) is not this one's.
	d := world(t)
	content := "[Environment]\nFLATPARK_SPAWN_ENABLE=1\nFLATPARK_SPAWN_ROOT=/elsewhere\n"
	writeOverride(t, d, content)
	if err := d.RemoveOverride(app, Metadata{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := readOverride(t, d); got != content {
		t.Errorf("got\n%s", got)
	}
}

func TestAdoptOldRoot(t *testing.T) {
	d := oldWorld(t)
	old := filepath.Join(d.UserDir, "flatpark-spawn")
	if adopted, err := d.AdoptOldRoot(); adopted || err != nil {
		t.Fatalf("without an old ROOT: %v %v", adopted, err)
	}
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := []byte("default: explicit\n")
	if err := os.WriteFile(filepath.Join(old, "config.yaml"), conf, 0o644); err != nil {
		t.Fatal(err)
	}
	if adopted, err := d.AdoptOldRoot(); !adopted || err != nil {
		t.Fatalf("adopt: %v %v", adopted, err)
	}
	if b, _ := os.ReadFile(d.Paths().Config); string(b) != string(conf) {
		t.Errorf("config.yaml: %q", b)
	}
	// Once: a config.yaml deleted afterwards does not come back.
	if err := os.Remove(d.Paths().Config); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-(oldRootDays + 1) * 24 * time.Hour)
	aged := func() {
		if err := os.Chtimes(filepath.Join(old, oldRootMark), past, past); err != nil {
			t.Fatal(err)
		}
	}
	exists := func() bool { _, err := os.Stat(old); return err == nil }
	// An override that names it keeps it, and starts the wait again.
	aged()
	for range 2 {
		if adopted, err := d.AdoptOldRoot(); adopted || err != nil || !exists() {
			t.Fatalf("still named: %v %v %v", adopted, err, exists())
		}
	}
	if err := d.RemoveOverride(app, Metadata{}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AdoptOldRoot(); err != nil || !exists() {
		t.Fatalf("removed before the wait was over (%v)", err)
	}
	aged()
	if _, err := d.AdoptOldRoot(); err != nil || exists() {
		t.Errorf("not removed after the wait (%v)", err)
	}
	if _, err := os.Stat(d.Paths().Config); err == nil {
		t.Error("config.yaml came back")
	}
}
