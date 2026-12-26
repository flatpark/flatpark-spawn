package deploy

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/flatpark/gate/gateconf"
)

// What runs is known: the newest payload, the one an override names and
// the one a running sandbox was started with stay; the rest goes.
func TestGCRunning(t *testing.T) {
	d := world(t)
	for _, v := range []string{"0.3.9", "0.4.1", "0.4.10", "0.4.2"} {
		if _, err := d.Install(payload(v)); err != nil {
			t.Fatal(err)
		}
	}
	if err := enable(t, d, "0.3.9", Metadata{}, gateconf.Fallback); err != nil {
		t.Fatal(err)
	}
	// A sandbox started on 0.4.1: env absolute, the filesystem entry ~/...
	info := []byte("[Context]\nfilesystems=~/.local/share/flatpak/flatpark-gate/0.4.1:ro;\n[Environment]\nLD_PRELOAD=" +
		d.PayloadDir("0.4.1") + "/lib/libgate.so\n")
	if _, err := d.GC(NewRunning(info)); err != nil {
		t.Fatal(err)
	}
	if vs, _ := d.Versions(); !reflect.DeepEqual(vs, []string{"0.3.9", "0.4.1", "0.4.10"}) {
		t.Errorf("after GC: %v", vs)
	}
	// Nothing runs: 0.4.1 goes as well.
	if _, err := d.GC(NewRunning()); err != nil {
		t.Fatal(err)
	}
	if vs, _ := d.Versions(); !reflect.DeepEqual(vs, []string{"0.3.9", "0.4.10"}) {
		t.Errorf("after GC: %v", vs)
	}
}

func TestRunningNames(t *testing.T) {
	d := world(t)
	tilde := "~/.local/share/flatpak/flatpark-gate/"
	for _, c := range []struct {
		info string
		v    string
		want bool
	}{
		{"filesystems=" + tilde + "0.1.1:ro;", "0.1.1", true},
		{"filesystems=" + tilde + "0.1.10:ro;", "0.1.1", false},
		{"filesystems=" + tilde + "0.1.1-dev:ro;", "0.1.1", false},
		{"LD_PRELOAD=" + d.PayloadDir("0.1.1") + "/lib/libgate.so", "0.1.1", true},
		{"FLATPARK_GATE_SHIMS=" + d.AppDir(app) + "/shims-0.1.1", "0.1.1", false},
		{"x=" + d.PayloadDir("0.1.1"), "0.1.1", true},
	} {
		if got := NewRunning([]byte(c.info)).Names(d, c.v); got != c.want {
			t.Errorf("%q names %s: %v, want %v", c.info, c.v, got, c.want)
		}
	}
	var unknown *Running
	if unknown.Names(d, "0.1.1") {
		t.Error("nil Running names a version")
	}
}

// ReadRunning skips what flatpak would collect: a .ref nobody locks.
func TestReadRunning(t *testing.T) {
	if _, err := os.Stat("/.flatpak-info"); err == nil {
		t.Skip("inside a sandbox ReadRunning is not known")
	}
	rt := t.TempDir()
	for _, id := range []string{"1", "2", "x"} {
		dir := filepath.Join(rt, ".flatpak", id)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "info"), []byte("info "+id), 0o644)
		os.WriteFile(filepath.Join(dir, ".ref"), nil, 0o644)
	}
	// 1 is old and unlocked: dead. 2 was just made: live (flatpak's grace).
	old := filepath.Join(rt, ".flatpak", "1", ".ref")
	os.Chtimes(old, timeAgo(), timeAgo())
	r, err := ReadRunning(rt)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.infos) != 1 || string(r.infos[0]) != "info 2" {
		t.Errorf("infos %q", r.infos)
	}
	if r, err := ReadRunning(filepath.Join(rt, "none")); err != nil || r == nil || len(r.infos) != 0 {
		t.Errorf("no directory: %v %v", r, err)
	}
}

func timeAgo() time.Time { return time.Now().Add(-time.Hour) }
