package agent

import (
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// Automatic shims (README, Shims): at levels fallback and full, one
// link to the command per executable name of the host's search path (the
// login PATH in $HOME, plus include_path, less exclude_path), so that what
// finds commands by PATH alone (statically linked callers, processes
// without the preload library, shells that do not exec what the sandbox's
// PATH lacks) finds the host's. The preload library's constructor puts the
// directory last into PATH at full and fallback: it adds what the sandbox
// lacks, and leaves the sandbox's own commands to the preload library.
//
// ROOT/apps/<app>/auto-<version> is a symlink to the set last made,
// ROOT/apps/<app>/.auto-<version>.<unique>/, which holds the links and a
// .stamp of what it was made from: a new set is made beside the old one
// and the symlink replaced in one rename, so a process searching PATH
// meanwhile sees the old set or the new, never half of one. The stamp
// covers the search path, the mtime of each of its directories (a command
// installed or removed changes it), the local list and the command's
// path: an agent run whose stamp matches does nothing more than those
// stats.

// AutoRefresh is how old $HOME's cached login PATH may get before an agent
// run takes it again for the automatic shims (an app whose requests come
// from other directories would otherwise never renew it).
const AutoRefresh = 10 * time.Minute

// autoStale: sets left by earlier runs are removed once this old (younger
// ones may be another agent's, being made right now).
const autoStale = time.Minute

// stampFile is the stamp's name in a set. Not a valid command name.
const stampFile = ".stamp"

// ReservedAuto: names never made automatic shims: our own, what talks to
// Flatpak or the portals from inside the sandbox, zypak's and the dynamic
// loader.
func ReservedAuto(name string) bool {
	switch name {
	case names.Name, names.CompatName, "flatpak-spawn", "xdg-open", "xdg-email":
		return true
	}
	return strings.HasPrefix(name, "zypak-") || (strings.HasPrefix(name, "ld") && strings.Contains(name, ".so"))
}

// AutoDir is an app's automatic shim directory (the symlink) for a
// version, below root.
func AutoDir(root, app, version string) string {
	return filepath.Join(root, names.AppsDir, app, names.AutoDir+"-"+version)
}

// autoShims brings the app's automatic shims up to date, when its level
// uses them and the app was switched on by the managing side (its
// directory below ROOT exists: deploy.Sync made it). Failures are silent:
// they never stop a request.
func (q *request) autoShims() {
	if q.eff.AppID == "" || (q.eff.Level != spawnconf.Fallback && q.eff.Level != spawnconf.Full) {
		return
	}
	appDir := filepath.Join(q.root, names.AppsDir, q.eff.AppID)
	if st, err := os.Lstat(appDir); err != nil || !st.IsDir() {
		return
	}
	helper := filepath.Join(q.root, names.Version, "bin", names.Name)
	if _, err := os.Stat(helper); err != nil {
		return
	}
	home := os.Getenv("HOME")
	if !filepath.IsAbs(home) {
		return
	}
	link := AutoDir(q.root, q.eff.AppID, names.Version)
	lp := NewLoginPath(os.Getenv, CacheDir(os.Getenv), home)
	login, at, ok := lp.Cached()
	switch {
	case !ok:
		// Cold: no login PATH for $HOME yet. Keep a set made before
		// (this runtime directory was emptied: a new session) until a
		// request from $HOME renews it; make the first one now.
		if _, err := os.Stat(link); err == nil {
			return
		}
		login = lp.Refresh()
	case lp.Now().Sub(at) >= AutoRefresh:
		login = lp.Refresh()
	}
	_ = WriteAutoShims(link, helper, q.cfg.SearchPath(login), q.eff.Local)
}

// autoStamp describes what a set is made from.
func autoStamp(helper, search string, local []string) string {
	h := fmt.Sprintf("%s\x00%s\x00%s\x00", helper, search, strings.Join(local, "\x00"))
	sum := fnv.New64a()
	sum.Write([]byte(h))
	for _, d := range filepath.SplitList(search) {
		if st, err := os.Stat(d); err == nil {
			fmt.Fprintf(sum, "%s %d\x00", d, st.ModTime().UnixNano())
		}
	}
	return fmt.Sprintf("%016x\n", sum.Sum64())
}

// autoNames are the executable names of search, sorted: valid names only,
// the reserved ones and those under local left out.
func autoNames(search string, local []string) []string {
	seen := map[string]bool{}
	for _, n := range local {
		seen[n] = true
	}
	var out []string
	for _, d := range filepath.SplitList(search) {
		if !filepath.IsAbs(d) {
			continue
		}
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range entries {
			n := e.Name()
			if seen[n] || !spawnconf.ValidName(n) || ReservedAuto(n) {
				continue
			}
			if !IsExecutable(filepath.Join(d, n)) {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// WriteAutoShims makes link (ROOT/apps/<app>/auto-<version>) point at a
// set of links to helper, one per name autoNames finds in search, unless
// the set it points at was made from the same (the stamp). Nothing below
// the app's directory is followed: the app can write there.
func WriteAutoShims(link, helper, search string, local []string) error {
	stamp := autoStamp(helper, search, local)
	if old, err := os.ReadFile(filepath.Join(link, stampFile)); err == nil && string(old) == stamp {
		return nil
	}
	dir, base := filepath.Dir(link), filepath.Base(link)
	unique := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	set := filepath.Join(dir, "."+base+"."+unique)
	if err := os.Mkdir(set, 0o755); err != nil {
		return err
	}
	for _, n := range autoNames(search, local) {
		if err := os.Symlink(helper, filepath.Join(set, n)); err != nil {
			os.RemoveAll(set)
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(set, stampFile), []byte(stamp), 0o644); err != nil {
		os.RemoveAll(set)
		return err
	}
	tmp := filepath.Join(dir, "."+base+".link."+unique)
	if err := os.Symlink(filepath.Base(set), tmp); err != nil {
		os.RemoveAll(set)
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		// Something else in its place (a directory): replace it.
		os.RemoveAll(link)
		if err = os.Rename(tmp, link); err != nil {
			os.Remove(tmp)
			os.RemoveAll(set)
			return err
		}
	}
	pruneAuto(dir, base)
	return nil
}

// pruneAuto removes the sets of base that link no longer points at, once
// they are autoStale old, and leftover temporary links.
func pruneAuto(dir, base string) {
	current, _ := os.Readlink(filepath.Join(dir, base))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		n := e.Name()
		if !strings.HasPrefix(n, "."+base+".") || n == current {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < autoStale {
			continue
		}
		os.RemoveAll(filepath.Join(dir, n))
	}
}
