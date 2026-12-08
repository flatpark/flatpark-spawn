package policyfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flatpark/flatpark-spawn/internal/proto"
)

func TestStoreAndRead(t *testing.T) {
	dir := t.TempDir()
	if _, ok := Read(dir); ok {
		t.Fatal("no file yet")
	}
	p := proto.Policy{Level: "listed", Forward: []string{"git"}}.WithGen("fp")
	if err := Store(dir, p.Text()); err != nil {
		t.Fatal(err)
	}
	got, ok := Read(dir)
	if !ok || got.Gen != p.Gen || got.Level != "listed" || got.Format != proto.PolicyFormat {
		t.Fatalf("%+v %v", got, ok)
	}
	if st, _ := os.Stat(File(dir)); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	// Unchanged: not rewritten; half Refresh old: the mtime renewed.
	st1, _ := os.Stat(File(dir))
	if err := Store(dir, p.Text()); err != nil {
		t.Fatal(err)
	}
	if st2, _ := os.Stat(File(dir)); !st2.ModTime().Equal(st1.ModTime()) {
		t.Error("an unchanged policy was rewritten")
	}
	aged := time.Now().Add(-Refresh / 2)
	os.Chtimes(File(dir), aged, aged)
	Store(dir, p.Text())
	if st3, _ := os.Stat(File(dir)); time.Since(st3.ModTime()) > 5*time.Second {
		t.Error("an aged, unchanged policy kept its mtime")
	}
	// A new generation empties the lookup cache.
	if err := os.MkdirAll(filepath.Join(dir, "d", "k", "host"), 0o700); err != nil {
		t.Fatal(err)
	}
	q := proto.Policy{Level: "full"}.WithGen("fp2")
	if err := Store(dir, q.Text()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "d")); err == nil {
		t.Error("lookup cache kept across a new generation")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// A symlink in the policy's place (the app can write in its directory) is
// replaced, not written through.
func TestStoreDoesNotFollowSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, File(dir)); err != nil {
		t.Fatal(err)
	}
	if err := Store(dir, proto.Policy{Level: "full"}.WithGen("x").Text()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "mine" {
		t.Errorf("written through the symlink: %q", b)
	}
	if st, _ := os.Lstat(File(dir)); !st.Mode().IsRegular() {
		t.Error("the symlink is still there")
	}
}

func TestUnknownFormat(t *testing.T) {
	dir := t.TempDir()
	if UnknownFormat(dir) {
		t.Error("no file is no unknown format")
	}
	os.WriteFile(File(dir), []byte("gen 1\nlevel full\n"), 0o600)
	if _, ok := Read(dir); !ok || UnknownFormat(dir) {
		t.Error("no format line is format 1")
	}
	os.WriteFile(File(dir), []byte("format 2\ngen 1\nlevel full\n"), 0o600)
	if _, ok := Read(dir); ok || !UnknownFormat(dir) {
		t.Error("format 2 is read as no policy")
	}
	os.WriteFile(File(dir), []byte("gen 1\nlevel full\n"+strings.Repeat("local x\n", proto.MaxPolicy/8)), 0o600)
	if _, ok := Read(dir); ok {
		t.Error("a policy beyond MaxPolicy reads as none")
	}
}
