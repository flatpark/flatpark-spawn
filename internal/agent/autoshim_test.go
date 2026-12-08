package agent

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/internal/proto"
)

func listLinks(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Name() != stampFile {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func TestWriteAutoShims(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	writeExe(t, a, "git", "#!/bin/sh\n")
	writeExe(t, a, "python3", "#!/bin/sh\n")
	writeExe(t, b, "git", "#!/bin/sh\n") // a's comes first; one link
	writeExe(t, b, "rg", "#!/bin/sh\n")
	for _, n := range []string{"flatpark-spawn", "host-spawn", "flatpak-spawn", "xdg-open", "zypak-wrapper", "ld-linux-x86-64.so.2"} {
		writeExe(t, b, n, "#!/bin/sh\n")
	}
	if err := os.WriteFile(filepath.Join(b, "README"), []byte("not executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(t.TempDir(), "apps", "org.example.App")
	if err := os.MkdirAll(app, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(app, "auto-0.4.0")
	helper := "/root/0.4.0/bin/flatpark-spawn"
	search := a + ":" + b + ":relative:/nonexistent"
	if err := WriteAutoShims(link, helper, search, []string{"python3"}); err != nil {
		t.Fatal(err)
	}
	if got := listLinks(t, link); !reflect.DeepEqual(got, []string{"git", "rg"}) {
		t.Errorf("links %v", got)
	}
	if l, err := os.Readlink(filepath.Join(link, "git")); err != nil || l != helper {
		t.Errorf("git -> %q %v", l, err)
	}
	if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("auto-<v> is not a symlink: %v", err)
	}
	first, _ := os.Readlink(link)

	// Nothing changed: the same set.
	if err := WriteAutoShims(link, helper, search, []string{"python3"}); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.Readlink(link); again != first {
		t.Errorf("rewritten without a change: %s -> %s", first, again)
	}
	// A command installed (the directory's mtime changes): a new set,
	// swapped in; the old one stays until it is a minute old.
	writeExe(t, b, "fd", "#!/bin/sh\n")
	future := time.Now().Add(2 * time.Second)
	os.Chtimes(b, future, future)
	if err := WriteAutoShims(link, helper, search, []string{"python3"}); err != nil {
		t.Fatal(err)
	}
	second, _ := os.Readlink(link)
	if second == first || !reflect.DeepEqual(listLinks(t, link), []string{"fd", "git", "rg"}) {
		t.Errorf("after an install: %s %v", second, listLinks(t, link))
	}
	if _, err := os.Stat(filepath.Join(app, first)); err != nil {
		t.Error("the old set went at once (a process may be searching it)")
	}
	old := time.Now().Add(-2 * autoStale)
	os.Chtimes(filepath.Join(app, first), old, old)
	// Another local list: another set; the old one is pruned now.
	if err := WriteAutoShims(link, helper, search, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(listLinks(t, link), []string{"fd", "git", "python3", "rg"}) {
		t.Errorf("without local: %v", listLinks(t, link))
	}
	if _, err := os.Stat(filepath.Join(app, first)); err == nil {
		t.Error("a stale set was not pruned")
	}
	// A directory the app put in place of the link is replaced.
	os.Remove(link)
	if err := os.Mkdir(link, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteAutoShims(link, helper, search, nil); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Lstat(link); st.Mode()&os.ModeSymlink == 0 {
		t.Error("the directory in its place stayed")
	}
}

// The agent makes them for an app that is on (ROOT/apps/<app> exists) at
// fallback and full, from $HOME's login PATH; not at listed, not for an
// app without its directory.
func TestAgentAutoShims(t *testing.T) {
	login := t.TempDir()
	writeExe(t, login, "fps-host-tool", "#!/bin/sh\necho ran\n")
	home := t.TempDir()
	root := t.TempDir()
	helper := filepath.Join(root, names.Version, "bin", names.Name)
	writeExe(t, filepath.Dir(helper), names.Name, "#!/bin/sh\n")
	appDir := filepath.Join(root, names.AppsDir, testApp)
	if err := os.MkdirAll(appDir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := AutoDir(root, testApp, names.Version)
	for _, tc := range []struct {
		level string
		want  bool
	}{{"listed", false}, {"fallback", true}, {"full", true}} {
		os.RemoveAll(appDir)
		os.MkdirAll(appDir, 0o700)
		cfg := filepath.Join(root, "config.yaml")
		if err := os.WriteFile(cfg, []byte("apps:\n  "+testApp+": {level: "+tc.level+"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r := runAgentWith(t, agentRun{args: []string{ModePolicy, home}, loginPath: login, seedCwd: home, home: home,
			root: root, flags: []string{AppArg + testApp}})
		if r.reply.Kind != proto.None {
			t.Fatalf("%s: %+v", tc.level, r)
		}
		_, err := os.Stat(filepath.Join(link, "fps-host-tool"))
		if got := err == nil; got != tc.want {
			t.Errorf("%s: auto shim made: %v, want %v", tc.level, got, tc.want)
		}
	}
	// Without the app's directory (not switched on by deploy): none.
	os.RemoveAll(appDir)
	runAgentWith(t, agentRun{args: []string{ModePolicy, home}, loginPath: login, seedCwd: home, home: home,
		root: root, flags: []string{AppArg + testApp}, noAppDir: true})
	if _, err := os.Lstat(appDir); err == nil {
		t.Error("made the app's directory")
	}
	if !strings.HasPrefix(link, root) {
		t.Fatal(link)
	}
}
