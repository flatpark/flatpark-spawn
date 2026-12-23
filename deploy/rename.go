package deploy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flatpark/gate/gateconf"
	"github.com/flatpark/gate/internal/names"
)

// Up to 0.4 the project was called flatpark-spawn: its ROOT was the Flatpak
// user directory's flatpark-spawn/, its variables FLATPARK_SPAWN_*. An
// override it wrote is read as if it had the names of today (renameOld),
// with AppState.Old set: writing the switch's entries again, or removing
// them, then takes the old ones out. Its payload is not below ROOT, so an
// app that is Old needs one of today's (its version is no use here).

// oldRootDays: how long the old ROOT stays once no override names it. An
// app started before its override was rewritten runs from it until it
// restarts.
const oldRootDays = 14

// oldRootMark is the file in the old ROOT whose time starts that wait.
const oldRootMark = ".renamed-to-" + names.DirName

// oldRoot is the ROOT of the old name next to this one, "" for a ROOT that
// is not called by the project's name (a test's, FLATPARK_GATE_ROOT).
func (d *Deploy) oldRoot() string {
	if filepath.Base(d.Root) != names.DirName {
		return ""
	}
	return filepath.Join(filepath.Dir(d.Root), names.OldName)
}

// renameOld turns the entries of an override the old name's switch wrote
// into today's names, in memory. It reports whether there were any.
func (d *Deploy) renameOld(kf *keyfile) bool {
	old := d.oldRoot()
	r, _ := kf.get(GroupEnvironment, names.OldEnvPrefix+"_ROOT")
	if old == "" || r == "" || filepath.Clean(r) != old {
		return false
	}
	// path is p with ROOT for the old one.
	path := func(p string) string {
		full := filepath.Clean(d.expand(p))
		if full != old && !strings.HasPrefix(full, old+"/") {
			return p
		}
		return d.Root + full[len(old):]
	}
	if fss := kf.list(GroupContext, KeyFilesystems); fss != nil {
		for i, f := range fss {
			p, mode, has := strings.Cut(f, ":")
			if n := path(p); n != p {
				fss[i] = d.display(n)
				if has {
					fss[i] += ":" + mode
				}
			}
		}
		kf.setList(GroupContext, KeyFilesystems, fss)
	}
	for _, kv := range kf.keys(GroupEnvironment) {
		k, v := kv[0], kv[1]
		switch {
		case strings.HasPrefix(k, names.OldEnvPrefix+"_"):
			kf.del(GroupEnvironment, k)
			k = names.EnvPrefix + strings.TrimPrefix(k, names.OldEnvPrefix)
			if _, has := kf.get(GroupEnvironment, k); !has {
				if filepath.IsAbs(v) {
					v = path(v)
				}
				kf.set(GroupEnvironment, k, v)
			}
		case k == envPreload || k == envZypakPreload:
			ps := strings.Split(v, ":")
			for i, p := range ps {
				if p != "" {
					ps[i] = path(p)
				}
			}
			kf.set(GroupEnvironment, k, strings.Join(ps, ":"))
		case k == envBashFunc:
			kf.set(GroupEnvironment, k, strings.ReplaceAll(v, old+"/", d.Root+"/"))
		}
	}
	return true
}

// AdoptOldRoot takes over what the old name's ROOT has: config.yaml is
// copied when ROOT has none (the old file stays, for the apps still running
// from there), and the whole old ROOT is removed once no override has named
// it for oldRootDays. Call it before anything reads or writes config.yaml;
// it works on the host and in Parkland's sandbox. adopted tells whether the
// configuration was copied.
func (d *Deploy) AdoptOldRoot() (adopted bool, err error) {
	old := d.oldRoot()
	if old == "" {
		return false, nil
	}
	if st, err := os.Lstat(old); err != nil || !st.IsDir() {
		return false, nil
	}
	mark := filepath.Join(old, oldRootMark)
	info, err := os.Lstat(mark)
	if errors.Is(err, fs.ErrNotExist) {
		// Not yet adopted: only now is its config.yaml the user's current one.
		if adopted, err = d.copyOldConfig(old); err != nil {
			return false, err
		}
		return adopted, os.WriteFile(mark, nil, 0o644)
	}
	if err != nil {
		return false, err
	}
	apps, err := d.Enabled()
	if err != nil {
		return false, err
	}
	for _, a := range apps {
		if a.Old {
			// The wait starts when the last one is rewritten.
			now := time.Now()
			return false, os.Chtimes(mark, now, now)
		}
	}
	if time.Since(info.ModTime()) > oldRootDays*24*time.Hour {
		return false, os.RemoveAll(old)
	}
	return false, nil
}

// copyOldConfig copies the old ROOT's config.yaml, never over one of ROOT.
func (d *Deploy) copyOldConfig(old string) (bool, error) {
	b, err := os.ReadFile(gateconf.PathsIn(old).Config)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dst := d.Paths().Config
	if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(d.Root, 0o755); err != nil {
		return false, err
	}
	return true, writeFile(d.Root, filepath.Base(dst), b, 0o644)
}
