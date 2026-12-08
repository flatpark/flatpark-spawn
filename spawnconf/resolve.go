package spawnconf

import (
	"strings"
)

// Effective is the policy of one app: its level and the lists that apply
// to it, the global ones and its own merged.
type Effective struct {
	AppID string
	Level Level
	// Configured: the file has apps.<AppID>.
	Configured bool
	// Forward: names and absolute host paths that always go to the host
	// (when it has them). Empty at Explicit and Off; without the entries
	// Local names (local wins).
	Forward []string
	// Local: names that always stay in the sandbox (the only local list:
	// 0.4's cleanup took out the environment variable).
	Local []string
	// Shims: the names the app gets shims for. Empty at Off.
	Shims []string
}

// Resolve merges the global settings with apps.<appID>: the level
// (apps.<id>.level, else default:), local and shims as the union of the
// global list and the app's ("-name" in the app's list drops a global
// entry), and forward without what local names.
func Resolve(c Config, appID string) Effective {
	e := Effective{AppID: appID, Level: c.Default}
	if e.Level == "" {
		e.Level = DefaultLevel
	}
	app, ok := c.Apps[appID]
	if ok {
		e.Configured = true
		if app.Level != "" {
			e.Level = app.Level
		}
	}
	if e.Level == Off {
		return e
	}
	e.Local = merge(c.Local, app.Local)
	e.Shims = merge(c.Shims, app.Shims)
	if e.Level == Explicit {
		return e
	}
	local := set(e.Local)
	for _, f := range app.Forward {
		if !local[baseName(f)] {
			e.Forward = append(e.Forward, f)
		}
	}
	return e
}

// merge is global ∪ own, in order, where "-name" in own removes name.
func merge(global, own []string) []string {
	drop := map[string]bool{}
	for _, n := range own {
		if strings.HasPrefix(n, "-") {
			drop[n[1:]] = true
		}
	}
	var out []string
	have := map[string]bool{}
	for _, list := range [][]string{global, own} {
		for _, n := range list {
			if strings.HasPrefix(n, "-") || drop[n] || have[n] {
				continue
			}
			have[n] = true
			out = append(out, n)
		}
	}
	return out
}

func set(list []string) map[string]bool {
	m := make(map[string]bool, len(list))
	for _, n := range list {
		m[n] = true
	}
	return m
}

func contains(list []string, s string) bool {
	for _, n := range list {
		if n == s {
			return true
		}
	}
	return false
}

// Forwards reports whether target is listed under forward: a bare name
// when the list has that name; an absolute path when the list has that
// path (literally: entries are cleaned when parsed, targets are not), or
// its basename as a name.
func (e Effective) Forwards(target string) bool {
	if target == "" {
		return false
	}
	if contains(e.Forward, target) {
		return true
	}
	return strings.HasPrefix(target, "/") && contains(e.Forward, baseName(target))
}

// baseName is what follows the last '/' (preload/route.c's fps_base_name;
// unlike filepath.Base, "" for a trailing slash).
func baseName(path string) string { return path[strings.LastIndexByte(path, '/')+1:] }

// KeepsLocal reports whether name is listed under local (the global list
// or the app's).
func (e Effective) KeepsLocal(name string) bool { return contains(e.Local, name) }

// HasShim reports whether name is one of the app's shims.
func (e Effective) HasShim(name string) bool { return contains(e.Shims, name) }

// Intercepts: the preload library routes ordinary execs at this level
// (Listed and up). Below it only shims and explicit calls reach the host.
func (l Level) Intercepts() bool { return l == Listed || l == Fallback || l == Full }

// Request is the kind of request the host agent gets (Allows).
type Request int

const (
	// ReqAuto: the preload library's lookup or exec, or bash's
	// command_not_found_handle.
	ReqAuto Request = iota
	// ReqShim: a shim, run where the preload library is not loaded.
	ReqShim
	// ReqExplicit: flatpark-spawn CMD, host-spawn, the login shell.
	ReqExplicit
)

// Allows reports whether the host agent may run target for a request of
// this kind; Route is the sandbox's side of the same rules. Explicit calls
// are allowed from Explicit up, a shim's unless its name is local.
// Automatic ones depend on the level: at Explicit only the app's shims
// (the preload library forwards a shim it meets by its path), at Listed
// the forward list as well, at Fallback and Full anything; a bare name
// under local never, an absolute path only at Listed by the forward list.
// Nothing at Off.
func (e Effective) Allows(kind Request, target string) bool {
	if e.Level == Off || e.Level == "" {
		return false
	}
	abs := strings.HasPrefix(target, "/")
	name := target
	if abs {
		name = baseName(target)
	}
	switch kind {
	case ReqExplicit:
		return true
	case ReqShim:
		return !e.KeepsLocal(name)
	}
	if abs {
		switch e.Level {
		case Explicit:
			return false
		case Listed:
			return e.Forwards(target) && !e.KeepsLocal(name)
		}
		return true
	}
	if e.KeepsLocal(name) {
		return false
	}
	switch e.Level {
	case Explicit:
		return e.HasShim(name)
	case Listed:
		return e.Forwards(name) || e.HasShim(name)
	}
	return true
}
