// Package deploy is how flatpark-spawn is switched on and off for an app
// (README, Switching it on): it puts a payload below ROOT (Install),
// says which entries of the app's user-level Flatpak override make the
// switch (Entries), writes and removes them in the override file itself
// (WriteOverride, RemoveOverride), writes the app's policy and shims for
// the sandbox (Sync), and finds what is left over (Check, GC).
//
// Parkland, rpak and `flatpark-spawn enable|disable|sync|status` all use
// it, so that "on" means the same everywhere. Pure Go, no cgo.
//
// The layout below ROOT (the Flatpak user directory's flatpark-spawn/,
// which Flatpak hides from every app):
//
//	ROOT/<version>/                 a payload: bin/, lib/, share/, VERSION
//	ROOT/apps/<app>/                the app's policy, lookup cache (d/),
//	                                shims-<version>/ and auto-<version>
//	ROOT/config.yaml                the configuration (spawnconf)
//	ROOT/status/<app>.json          the host agent's status files
//
// There is no other state: whether an app is on, and with which payload,
// is in its override file.
package deploy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// Deploy is ROOT and the Flatpak installation it belongs to.
type Deploy struct {
	// Root is ROOT.
	Root string
	// Home is $HOME: filesystem entries below it are written as ~/...
	Home string
	// UID is the user's id: TMPDIR is /run/user/<uid>/app/<app>.
	UID int
	// UserDir is the Flatpak user installation; the overrides are in its
	// overrides/.
	UserDir string
	// SystemDirs are the other installations (where an app may be
	// installed, for Check).
	SystemDirs []string
}

// Root is ROOT for this process's environment (spawnconf.RootPath): on
// the host and inside a sandbox alike.
func Root(env func(string) string) string { return spawnconf.RootPath(env) }

// New is the Deploy of this process's environment.
func New(env func(string) string) *Deploy {
	return &Deploy{
		Root:       Root(env),
		Home:       env("HOME"),
		UID:        os.Getuid(),
		UserDir:    spawnconf.FlatpakUserDir(env),
		SystemDirs: []string{"/var/lib/flatpak"},
	}
}

// Paths are the configuration and status files below ROOT.
func (d *Deploy) Paths() spawnconf.Paths { return spawnconf.PathsIn(d.Root) }

// PayloadDir is ROOT/<version>.
func (d *Deploy) PayloadDir(version string) string { return filepath.Join(d.Root, version) }

// Helper is the command of a payload.
func (d *Deploy) Helper(version string) string {
	return filepath.Join(d.PayloadDir(version), "bin", names.Name)
}

// Lib is the preload library of a payload.
func (d *Deploy) Lib(version string) string {
	return filepath.Join(d.PayloadDir(version), "lib", names.Lib)
}

// AppDir is ROOT/apps/<app>: the app's FLATPARK_SPAWN_CACHE.
func (d *Deploy) AppDir(app string) string { return filepath.Join(d.Root, names.AppsDir, app) }

// ShimDir is the app's shim directory for a payload: FLATPARK_SPAWN_SHIMS.
func (d *Deploy) ShimDir(app, version string) string {
	return filepath.Join(d.AppDir(app), names.ShimDir+"-"+version)
}

// OverrideFile is the app's user-level override.
func (d *Deploy) OverrideFile(app string) string {
	return filepath.Join(d.UserDir, "overrides", app)
}

// ---- versions ----

// CompareVersions orders payload versions: -1, 0 or 1. A version is
// MAJOR.MINOR.PATCH as `git describe` makes it, maybe followed by
// -N-gHASH (N commits after that tag: later than the tag) and -dirty;
// anything else after the numbers (0.0.0-dev) comes before the plain
// release. Equal numbers otherwise compare as strings.
func CompareVersions(a, b string) int {
	na, ca, ra := splitVersion(a)
	nb, cb, rb := splitVersion(b)
	for i := 0; i < 3; i++ {
		if na[i] != nb[i] {
			return cmp(na[i], nb[i])
		}
	}
	if ca != cb {
		return cmp(ca, cb)
	}
	return strings.Compare(ra, rb)
}

func cmp(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// splitVersion: the three numbers, the commits after the tag (-1 for a
// pre-release suffix such as -dev, 0 for none) and the rest.
func splitVersion(v string) (nums [3]int, commits int, rest string) {
	i := 0
	for k := 0; k < 3; k++ {
		n := 0
		for i < len(v) && v[i] >= '0' && v[i] <= '9' {
			n = n*10 + int(v[i]-'0')
			i++
		}
		nums[k] = n
		if i < len(v) && v[i] == '.' && k < 2 {
			i++
		} else {
			break
		}
	}
	rest = v[i:]
	if rest == "" || rest == "-dirty" {
		return nums, 0, rest
	}
	// -N-gHASH[-dirty]
	if parts := strings.SplitN(strings.TrimPrefix(rest, "-"), "-", 3); len(parts) >= 2 && strings.HasPrefix(parts[1], "g") {
		n, ok := 0, parts[0] != ""
		for _, c := range parts[0] {
			if c < '0' || c > '9' {
				ok = false
				break
			}
			n = n*10 + int(c-'0')
		}
		if ok {
			return nums, n, rest
		}
	}
	return nums, -1, rest
}

// validVersion: a version usable as a directory name below ROOT.
func validVersion(v string) bool {
	if v == "" || v == names.AppsDir || v == spawnconf.StatusDir || v == spawnconf.FileName ||
		strings.HasPrefix(v, ".") || strings.ContainsAny(v, "/\\:;, \t\n'\"") {
		return false
	}
	return v[0] >= '0' && v[0] <= '9'
}

// Versions are the payloads below ROOT, oldest first.
func (d *Deploy) Versions() ([]string, error) {
	entries, err := os.ReadDir(d.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && validVersion(e.Name()) {
			if _, err := os.Stat(d.Helper(e.Name())); err == nil {
				out = append(out, e.Name())
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return CompareVersions(out[i], out[j]) < 0 })
	return out, nil
}

// ---- Install ----

// ErrVersionConflict: ROOT/<version> exists with other files than the
// payload being installed (two different builds called the same).
var ErrVersionConflict = errors.New("a payload of this version with other content is installed")

// payloadFiles must be in a payload.
var payloadFiles = []string{"VERSION", "bin/" + names.Name, "lib/" + names.Lib}

// Install puts a payload (bin/, lib/, share/, VERSION, as the release
// tarball has it) at ROOT/<version>, the version being what its VERSION
// file says. It is written to ROOT/.<version>.tmp-<pid> first and renamed
// into place, so ROOT/<version> is complete or absent. A payload already
// there with the same files is left as it is; with other files it is
// ErrVersionConflict (a running app may be using it).
func (d *Deploy) Install(payload fs.FS) (string, error) {
	b, err := fs.ReadFile(payload, "VERSION")
	if err != nil {
		return "", fmt.Errorf("payload: %w", err)
	}
	version := strings.TrimSpace(string(b))
	if !validVersion(version) {
		return "", fmt.Errorf("payload: VERSION %q is not a version", version)
	}
	for _, f := range payloadFiles {
		if _, err := fs.Stat(payload, f); err != nil {
			return "", fmt.Errorf("payload: %w", err)
		}
	}
	dst := d.PayloadDir(version)
	if st, err := os.Lstat(dst); err == nil {
		if !st.IsDir() {
			return "", fmt.Errorf("%s exists and is not a directory", dst)
		}
		same, err := sameTree(payload, dst)
		if err != nil {
			return "", err
		}
		if !same {
			return "", fmt.Errorf("%s: %w", dst, ErrVersionConflict)
		}
		return version, nil
	}
	if err := os.MkdirAll(d.Root, 0o755); err != nil {
		return "", err
	}
	tmp := filepath.Join(d.Root, fmt.Sprintf(".%s.tmp-%d", version, os.Getpid()))
	if err := os.RemoveAll(tmp); err != nil {
		return "", err
	}
	if err := copyTree(payload, tmp); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.RemoveAll(tmp)
		// Another installer was quicker: fine if it is the same.
		if same, serr := sameTree(payload, dst); serr == nil && same {
			return version, nil
		}
		return "", err
	}
	return version, nil
}

// copyTree copies the regular files and directories of src into the new
// directory dst; executables keep their execute bits.
func copyTree(src fs.FS, dst string) error {
	return fs.WalkDir(src, ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dst, filepath.FromSlash(p))
		if e.IsDir() {
			return os.Mkdir(target, 0o755)
		}
		if !e.Type().IsRegular() {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		in, err := src.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}

// sameTree: every regular file of src is in dir with the same content.
func sameTree(src fs.FS, dir string) (bool, error) {
	same := true
	err := fs.WalkDir(src, ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !e.Type().IsRegular() {
			return nil
		}
		want, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil || !bytes.Equal(got, want) {
			same = false
			return fs.SkipAll
		}
		return nil
	})
	return same, err
}

// PayloadOf is the payload directory a flatpark-spawn executable belongs
// to (<payload>/bin/flatpark-spawn), when it looks like one: it has the
// library and a VERSION file.
func PayloadOf(exe string) (string, bool) {
	dir := filepath.Dir(filepath.Dir(exe))
	if filepath.Base(filepath.Dir(exe)) != "bin" {
		return "", false
	}
	for _, f := range payloadFiles {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(f))); err != nil {
			return "", false
		}
	}
	return dir, true
}

// ---- writing below ROOT ----

// appDir makes ROOT/apps/<app> (not following a symlink in its place).
func (d *Deploy) appDir(app string) (string, error) {
	if !spawnconf.ValidAppID(app) {
		return "", fmt.Errorf("%q is not a Flatpak app id", app)
	}
	dir := d.AppDir(app)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	return dir, nil
}

// writeFile replaces dir/name with content: a new file in dir, renamed
// over the old one (which is never opened: it may be a symlink the app
// put there).
func writeFile(dir, name string, content []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(dir, "."+name+".*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(content)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), mode)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// stale: temporary files of a run that died.
func stale(info fs.FileInfo) bool { return time.Since(info.ModTime()) > time.Minute }
