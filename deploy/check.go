package deploy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flatpark/gate/internal/names"
)

// Problem kinds (Check).
const (
	// ProblemPayloadMissing: the override points at a payload that is not
	// below ROOT: every process of the app prints one ld.so error line.
	ProblemPayloadMissing = "payload-missing"
	// ProblemUninstalled: the app is not installed, its override is left.
	ProblemUninstalled = "uninstalled"
	// ProblemOutdated: a newer payload is deployed than the app uses.
	ProblemOutdated = "outdated"
	// ProblemNoPolicy: the app's policy file is missing (Sync writes it):
	// it runs at level explicit until the agent answers once.
	ProblemNoPolicy = "no-policy"
	// ProblemOldName: the switch was written by flatpark-spawn, as gate was
	// called up to 0.4. It works until it is written again.
	ProblemOldName = "old-name"
)

// Problem is one leftover Check finds.
type Problem struct {
	App  string
	Kind string
	Msg  string
}

func (p Problem) String() string { return p.App + ": " + p.Msg }

// Installed tells whether app is installed in the user installation or
// one of SystemDirs.
func (d *Deploy) Installed(app string) bool {
	for _, dir := range append([]string{d.UserDir}, d.SystemDirs...) {
		if _, err := os.Stat(filepath.Join(dir, "app", app, "current")); err == nil {
			return true
		}
	}
	return false
}

// Check finds what is left over: for every app whose override has the
// switch, a payload that is gone, an app that is gone, a payload older
// than the newest deployed, a missing policy.
func (d *Deploy) Check() ([]Problem, error) {
	apps, err := d.Enabled()
	if err != nil {
		return nil, err
	}
	versions, err := d.Versions()
	if err != nil {
		return nil, err
	}
	latest := ""
	if len(versions) > 0 {
		latest = versions[len(versions)-1]
	}
	var out []Problem
	for _, a := range apps {
		if a.Old {
			out = append(out, Problem{a.App, ProblemOldName, "still switched on under the old name, " + names.OldName})
			if !d.Installed(a.App) {
				out = append(out, Problem{a.App, ProblemUninstalled, "not installed, but its override still switches gate on"})
			}
			continue
		}
		if _, err := os.Stat(d.Lib(a.Version)); err != nil {
			out = append(out, Problem{a.App, ProblemPayloadMissing,
				fmt.Sprintf("its override points at %s, which is not there (every process prints an ld.so error)", d.PayloadDir(a.Version))})
		} else if latest != "" && CompareVersions(a.Version, latest) < 0 {
			out = append(out, Problem{a.App, ProblemOutdated, fmt.Sprintf("uses %s, %s is deployed", a.Version, latest)})
		}
		if !d.Installed(a.App) {
			out = append(out, Problem{a.App, ProblemUninstalled, "not installed, but its override still switches gate on"})
		}
		if _, err := os.Stat(filepath.Join(d.AppDir(a.App), names.CachePolicy)); err != nil {
			out = append(out, Problem{a.App, ProblemNoPolicy, "no policy file (runs at level explicit until the host answers once)"})
		}
	}
	return out, nil
}

// keepVersions: when what the running sandboxes use is not known (a nil
// *Running), GC keeps this many of the newest payloads even when no
// override names them: an app started before an upgrade may still use
// the one before.
const keepVersions = 2

// GC removes the payloads no override points at and no running sandbox
// names (running; nil when not known: then the newest two stay), except
// the newest, with the apps' shims and automatic shims of those
// versions, and temporary directories left by runs that died. It
// returns what it removed.
func (d *Deploy) GC(running *Running) ([]string, error) {
	apps, err := d.Enabled()
	if err != nil {
		return nil, err
	}
	versions, err := d.Versions()
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, a := range apps {
		used[a.Version] = true
	}
	newest := 1
	if running == nil {
		newest = keepVersions
	}
	keep := map[string]bool{}
	for i, v := range versions {
		if used[v] || i >= len(versions)-newest || running.Names(d, v) {
			keep[v] = true
		}
	}
	var removed []string
	rm := func(p string) {
		if os.RemoveAll(p) == nil {
			removed = append(removed, p)
		}
	}
	for _, v := range versions {
		if !keep[v] {
			rm(d.PayloadDir(v))
		}
	}
	if entries, err := os.ReadDir(d.Root); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") && strings.Contains(e.Name(), ".tmp-") {
				if info, err := e.Info(); err == nil && stale(info) {
					rm(filepath.Join(d.Root, e.Name()))
				}
			}
		}
	}
	// Per app: shims-<v>, auto-<v> and its sets .auto-<v>.* of versions
	// no longer kept.
	appsDir := filepath.Join(d.Root, names.AppsDir)
	appEntries, _ := os.ReadDir(appsDir)
	for _, ae := range appEntries {
		if !ae.IsDir() {
			continue
		}
		dir := filepath.Join(appsDir, ae.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			n := strings.TrimPrefix(e.Name(), ".")
			var v string
			switch {
			case strings.HasPrefix(n, names.ShimDir+"-"):
				v = strings.TrimPrefix(n, names.ShimDir+"-")
			case strings.HasPrefix(n, names.AutoDir+"-"):
				v = strings.TrimPrefix(n, names.AutoDir+"-")
				if strings.HasPrefix(e.Name(), ".") {
					// .auto-<v>.<unique>: the version is up to the last '.'
					// that starts the unique part.
					if i := strings.LastIndex(v, "."); i > 0 {
						v = v[:i]
					}
					if i := strings.LastIndex(v, ".link"); i > 0 && strings.HasSuffix(v, ".link") {
						v = v[:i]
					}
				}
			default:
				continue
			}
			if v != "" && !keep[v] && validVersion(v) {
				rm(filepath.Join(dir, e.Name()))
			}
		}
	}
	return removed, nil
}
