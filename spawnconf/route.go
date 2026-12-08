package spawnconf

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// The rules below are preload/route.c's, in Go: internal/routetest drives
// both with one table (TestRouteTable) and compares the private-path rule
// on random strings (TestPrivateRuleMatchesC). See README, Routing
// and What runs where.

// privatePrefixes: an exec whose arguments or working directory name one
// of these stays in the sandbox when the sandbox has the command
// (route.c's private_prefixes).
var privatePrefixes = []string{
	"/app", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/lib32",
	"/tmp", "/var/tmp", "/run/flatpak", "/run/host", "/var/run/flatpak",
	"/var/run/host", "/.flatpak-info", "/dev/fd", "/proc/self/fd",
}

// sandboxOnlyPrefixes: an explicit absolute exec target missing in the
// sandbox stays there (native ENOENT) only below these (route.c's
// sandbox_only_prefixes). A subset of privatePrefixes.
var sandboxOnlyPrefixes = []string{
	"/app", "/tmp", "/var/tmp", "/run/flatpak", "/run/host", "/var/run/flatpak",
	"/var/run/host", "/.flatpak-info", "/dev/fd", "/proc/self/fd",
}

const (
	privateBefore = " \t\n'\"=:;(`,<>|&@{"
	privateAfter  = " \t\n'\":;)`,<>|&}" // and the end, and '/'
)

func prefixAt(list []string, s string, tmpShared bool) bool {
	for _, p := range list {
		if tmpShared && p == "/tmp" {
			continue
		}
		if !strings.HasPrefix(s, p) {
			continue
		}
		if len(s) == len(p) || s[len(p)] == '/' || strings.IndexByte(privateAfter, s[len(p)]) >= 0 {
			return true
		}
	}
	return false
}

// IsPrivatePath: path itself starts with a sandbox-private prefix
// (fps_is_private_path; used for the working directory). tmpShared: the
// app was granted the host's /tmp.
func IsPrivatePath(path string, tmpShared bool) bool {
	return strings.HasPrefix(path, "/") && prefixAt(privatePrefixes, path, tmpShared)
}

// IsSandboxOnlyPath: an exec target here that the sandbox lacks is not
// tried on the host (fps_is_sandbox_only_path).
func IsSandboxOnlyPath(path string, tmpShared bool) bool {
	return strings.HasPrefix(path, "/") && prefixAt(sandboxOnlyPrefixes, path, tmpShared)
}

// MentionsPrivate: a private path appears in arg as a token of its own
// (fps_mentions_private_path): the whole argument, `--opt=/app/x`,
// `PATH=/usr/bin:...`, a word of `sh -c 'cat /app/x'`.
func MentionsPrivate(arg string, tmpShared bool) bool {
	for i := 0; i < len(arg); i++ {
		if arg[i] != '/' {
			continue
		}
		if i > 0 && strings.IndexByte(privateBefore, arg[i-1]) < 0 {
			continue
		}
		if prefixAt(privatePrefixes, arg[i:], tmpShared) {
			return true
		}
	}
	return false
}

// ArgsPrivate: the working directory or an argument (args is argv[1:]) is
// sandbox-private (args_private).
func ArgsPrivate(cwd string, args []string, tmpShared bool) bool {
	if IsPrivatePath(cwd, tmpShared) {
		return true
	}
	for _, a := range args {
		if MentionsPrivate(a, tmpShared) {
			return true
		}
	}
	return false
}

// Where a command runs.
type Where int

const (
	Sandbox Where = iota
	Host
)

func (w Where) String() string {
	if w == Host {
		return "host"
	}
	return "sandbox"
}

// Reason says why (Decision.Reason).
type Reason string

const (
	ReasonEmpty       Reason = "nothing to run"
	ReasonOff         Reason = "level off: nothing runs on the host"
	ReasonRelative    Reason = "a relative path: it depends on the sandbox's directory"
	ReasonBadName     Reason = "not a command name"
	ReasonLocal       Reason = "listed under local"
	ReasonExplicit    Reason = "level explicit: only shims and explicit calls run on the host"
	ReasonNotListed   Reason = "level listed: not under forward"
	ReasonSandboxHas  Reason = "level fallback: the sandbox has it"
	ReasonPrivate     Reason = "the sandbox has it, and an argument or the directory is a sandbox-private path"
	ReasonHostHas     Reason = "the host has it"
	ReasonHostLacks   Reason = "the host does not have it"
	ReasonExists      Reason = "the file exists in the sandbox"
	ReasonSandboxOnly Reason = "missing, below a sandbox-only location"
	ReasonMissing     Reason = "missing in the sandbox: the host's file"
	ReasonCommand     Reason = "flatpark-spawn's own link (its command line, host-spawn's): run as it is"
)

// Decision is Route's answer.
type Decision struct {
	Where Where
	// Target is what runs on the host: a bare name or an absolute path.
	Target string
	Reason Reason
	// AskedHost: the decision needed Facts.HostHas (the preload library
	// asks the host, or its cache, at this point).
	AskedHost bool
}

// Facts are what Route needs to know about the sandbox and the host; it
// does no I/O itself beyond the defaults noted here.
type Facts struct {
	// File is what was passed to exec: a bare name, or a path. "" means
	// argv[0].
	File string
	// PathSearch: the caller searches PATH itself (execvp, posix_spawnp).
	PathSearch bool
	// Path is the sandbox's PATH, ShimDir the app's shim directory
	// (FLATPARK_SPAWN_SHIMS).
	Path, ShimDir string
	// TmpShared: the app was granted the host's /tmp.
	TmpShared bool
	// SandboxHas: the sandbox has an executable of this name in Path (the
	// shim directory left out). nil: looked up in Path.
	SandboxHas func(name string) bool
	// Missing: this absolute path does not exist in the sandbox (ENOENT or
	// ENOTDIR; any other error counts as existing). nil: os.Stat.
	Missing func(path string) bool
	// HostHas: the host has this name (in the agent's search path). nil:
	// it has nothing.
	HostHas func(name string) bool
}

func (f Facts) sandboxHas(name string) bool {
	if f.SandboxHas != nil {
		return f.SandboxHas(name)
	}
	for _, d := range filepath.SplitList(f.Path) {
		if !strings.HasPrefix(d, "/") || sameDir(d, f.ShimDir) {
			continue
		}
		p := d + "/" + name
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && syscall.Access(p, 1) == nil {
			return true
		}
	}
	return false
}

func (f Facts) missing(path string) bool {
	if f.Missing != nil {
		return f.Missing(path)
	}
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

func (f Facts) hostHas(name string) bool { return f.HostHas != nil && f.HostHas(name) }

// sameDir: the same directory, trailing slashes aside, no symlinks
// resolved (is_shim_dir).
func sameDir(dir, shim string) bool {
	if !strings.HasPrefix(shim, "/") {
		return false
	}
	trim := func(s string) string {
		for len(s) > 1 && s[len(s)-1] == '/' {
			s = s[:len(s)-1]
		}
		return s
	}
	return trim(dir) == trim(shim)
}

// IsCommandName: a link of this name in the shim directory is
// flatpark-spawn itself, its command line or host-spawn's (any name
// starting with host-spawn), not a shim (route.h's FPS_CMD_NAME,
// FPS_CMD_COMPAT); nor is such a bare name routed: the host's copy is
// another program. deploy.Sync puts flatpark-spawn and host-spawn in every
// app's shim directory.
func IsCommandName(name string) bool {
	return name == projectName || strings.HasPrefix(name, compatName)
}

// InShimDir: path is <shim>/<valid name> (fps_in_shim_dir).
func InShimDir(path, shim string) (string, bool) {
	if !strings.HasPrefix(path, "/") {
		return "", false
	}
	i := strings.LastIndexByte(path, '/')
	base := path[i+1:]
	// "/x" is never in it (route.c compares an empty directory part).
	if i == 0 || !ValidName(base) || !sameDir(path[:i], shim) {
		return "", false
	}
	return base, true
}

// pathCandidate: Python's subprocess and bash search PATH themselves and
// execve each candidate with argv[0] still the bare name
// (fps_is_path_candidate).
func (f Facts) pathCandidate(file string, argv []string) bool {
	if !strings.HasPrefix(file, "/") || len(argv) == 0 || argv[0] == "" || strings.ContainsRune(argv[0], '/') {
		return false
	}
	i := strings.LastIndexByte(file, '/')
	if file[i+1:] != argv[0] || i == 0 || f.Path == "" {
		return false
	}
	for _, d := range strings.Split(f.Path, ":") {
		if d == file[:i] {
			return true
		}
	}
	return false
}

// Route decides where an exec goes under the app's policy: argv as passed
// to exec, cwd the caller's working directory. It is the sandbox side of
// the rules the agent applies with Allows, and decides as the preload
// library does (preload/route.c, fps_route_exec), the cache aside: what the
// library's cache and lookup tell, Facts.HostHas answers.
func Route(eff Effective, argv []string, cwd string, f Facts) Decision {
	file := f.File
	if file == "" && len(argv) > 0 {
		file = argv[0]
	}
	switch {
	case file == "":
		return Decision{Reason: ReasonEmpty}
	case eff.Level == Off || eff.Level == "":
		return Decision{Reason: ReasonOff}
	case !strings.ContainsRune(file, '/'):
		return routeName(eff, file, argv, cwd, f)
	case !strings.HasPrefix(file, "/"):
		return Decision{Reason: ReasonRelative}
	}
	if name, ok := InShimDir(file, f.ShimDir); ok {
		return routeShim(eff, name, argv, cwd, f)
	}
	if !f.PathSearch && f.pathCandidate(file, argv) {
		return routeName(eff, baseName(file), argv, cwd, f)
	}
	if eff.Level == Explicit {
		return Decision{Reason: ReasonExplicit}
	}
	if !f.missing(file) {
		return Decision{Reason: ReasonExists}
	}
	if IsSandboxOnlyPath(file, f.TmpShared) {
		return Decision{Reason: ReasonSandboxOnly}
	}
	if eff.Level == Listed && (!eff.Forwards(file) || local(eff, f, baseName(file))) {
		return Decision{Reason: ReasonNotListed}
	}
	return Decision{Where: Host, Target: file, Reason: ReasonMissing}
}

func local(eff Effective, f Facts, name string) bool {
	return eff.KeepsLocal(name)
}

// routeName: a bare name (route_name).
func routeName(eff Effective, name string, argv []string, cwd string, f Facts) Decision {
	if !ValidName(name) {
		return Decision{Reason: ReasonBadName}
	}
	if IsCommandName(name) {
		return Decision{Reason: ReasonCommand}
	}
	if local(eff, f, name) {
		return Decision{Reason: ReasonLocal}
	}
	switch eff.Level {
	case Explicit:
		return Decision{Reason: ReasonExplicit}
	case Listed:
		if !eff.Forwards(name) {
			return Decision{Reason: ReasonNotListed}
		}
	case Fallback:
		if !eff.Forwards(name) && f.sandboxHas(name) {
			return Decision{Reason: ReasonSandboxHas}
		}
	}
	return hostFirst(name, argv, cwd, f)
}

// routeShim: a file in the shim directory, at any level but Off: the
// shims are the user's own list, routed as at Full.
func routeShim(eff Effective, name string, argv []string, cwd string, f Facts) Decision {
	if IsCommandName(name) {
		return Decision{Reason: ReasonCommand}
	}
	if local(eff, f, name) {
		return Decision{Reason: ReasonLocal}
	}
	return hostFirst(name, argv, cwd, f)
}

// hostFirst is 0.2's rule for a bare name: the host's, unless the sandbox
// has it and the arguments or the directory are sandbox-private, or the
// host lacks it.
func hostFirst(name string, argv []string, cwd string, f Facts) Decision {
	var args []string
	if len(argv) > 1 {
		args = argv[1:]
	}
	if f.sandboxHas(name) && ArgsPrivate(cwd, args, f.TmpShared) {
		return Decision{Reason: ReasonPrivate}
	}
	if f.hostHas(name) {
		return Decision{Where: Host, Target: name, Reason: ReasonHostHas, AskedHost: true}
	}
	return Decision{Reason: ReasonHostLacks, AskedHost: true}
}
