package main

// `flatpark-spawn set` and `flatpark-spawn check APP-ID`: the host's
// config.yaml from the command line (DESIGN.md, 级别 / CLI). Both act on
// the host; run inside an app (flatpak run --command=flatpark-spawn APP
// ...), they run there through HostCommand (viaHost), for any app id.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flatpark/flatpark-spawn/internal/agent"
	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/internal/sandbox"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// talkName is the permission flatpark-spawn needs.
const talkName = "org.freedesktop.Flatpak"

// flatpakInfo tells a sandbox (tests point it elsewhere).
var flatpakInfo = "/.flatpak-info"

func sandboxed() bool {
	_, err := os.Stat(flatpakInfo)
	return err == nil
}

var setUsage = strings.ReplaceAll(`Usage: NAME set APP-ID KEY=VALUE... | --reset
       NAME set --default KEY=VALUE...

Change the host's config.yaml for one app, or for every app (--default),
keeping the file's comments and layout. On the host, or in any app with
the extension, where it runs on the host for you (the app needs
--talk-name=org.freedesktop.Flatpak; without it, set says what to do):
  flatpak run --command=NAME com.visualstudio.code set ...

  level=LEVEL     off, explicit, listed, fallback or full
  level=default   (an app) no level of its own: follow default: again
  level=unset     (--default) remove default: itself (level fallback)
  --reset         (an app) remove apps.APP-ID: the app follows the global
                  settings, with no lists of its own
  forward+=NAME   (an app) always run NAME on the host; forward-=NAME
                  NAME may also be an absolute host path or ~/...
  local+=NAME     always keep NAME in the sandbox; local-=NAME
  shims+=NAME     a shim for NAME in the app; shims-=NAME

For an app, local and shims add to the global lists: removing a name it
inherits writes -NAME in its own list, adding it back removes the -NAME.

Setting an app's level sets its permission too: level off removes
--talk-name=org.freedesktop.Flatpak, any other level grants it, with
"flatpak override --user". --reset, and level=default when nothing is
left of the app's entry, keep the permission as it is. --default changes
no permission; it lists the apps whose permission no longer matches their
level.

Examples:
  NAME set com.visualstudio.code level=listed forward+=git forward+=gh
  NAME set com.visualstudio.code shims-=nvim local+=python3
  NAME set com.visualstudio.code level=default
  NAME set com.visualstudio.code --reset
  NAME set --default level=explicit
`, "NAME", names.Name)

// forwardedEnv: the variables of ours the host side gets, when they are
// absolute paths: the configuration file and state directory to use
// instead of the defaults (the e2e test apps carry them), and the flatpak
// to call (tests). Nothing else of the sandbox's environment: the host
// side runs in the host session's, with the host's XDG directories.
var forwardedEnv = []string{names.Env("CONFIG"), names.Env("STATE"), names.Env("FLATPAK")}

// viaHost runs `flatpark-spawn ARGS` (set, check APP-ID) on the host, from
// inside an app: this same binary, started through HostCommand like the
// agent, with our stdio; its exit status is ours. Without the app's
// talk-name (or a session bus) it cannot: exit 2 with what to do.
func viaHost(args []string, stderr io.Writer) int {
	env := map[string]string{}
	for _, k := range forwardedEnv {
		if v := os.Getenv(k); filepath.IsAbs(v) {
			env[k] = v
		}
	}
	r, err := sandbox.StartCLI(args, env)
	if err != nil {
		noHost(args, err, stderr)
		return 2
	}
	ws := r.Wait(nil)
	r.Close()
	sandbox.ExitWith(ws)
	return 125 // not reached
}

// noHost says why `set`/`check APP-ID` could not reach the host, and how to
// make it: the app running it needs the talk-name, first for this one run
// (flatpak run --talk-name), else for good (an override, which also
// switches flatpark-spawn on for that app).
func noHost(args []string, err error, stderr io.Writer) {
	self := os.Getenv("FLATPAK_ID")
	if self == "" {
		self = "<app-id>"
	}
	fmt.Fprintf(stderr, "%s: %s: cannot reach the host from %s: %v\n", names.Name, args[0], self, err)
	fmt.Fprintf(stderr, "It runs on the host, which needs this app to have --talk-name=%s. Give it that for this one run:\n", talkName)
	fmt.Fprintf(stderr, "  flatpak run --talk-name=%s --command=%s %s %s\n", talkName, names.Name, self, shellJoin(args))
	fmt.Fprintf(stderr, "or for good, on the host, and run this again:\n")
	fmt.Fprintf(stderr, "  flatpak override --user --talk-name=%s %s\n", talkName, self)
	fmt.Fprintf(stderr, "(that also switches flatpark-spawn on for %s from then on, at its level: default: unless it has its own)\n", self)
	fmt.Fprintf(stderr, "(The FlatPark manager does the same without a terminal.)\n")
}

// shellJoin quotes args for a POSIX shell.
func shellJoin(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = a
		if a == "" || strings.Trim(a, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./=+:,@%-") != "" {
			out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(out, " ")
}

// hostCLI is the host end of viaHost: `--x-cli set ...` or `--x-cli check
// APP-ID`, run as /proc/self/fd/N by HostCommand.
func hostCLI(args []string) int {
	// fd SelfFD is this executable: not for flatpak and other children.
	unix.CloseOnExec(agent.SelfFD)
	switch {
	case len(args) >= 1 && args[0] == "set":
		return runSet(args[1:], os.Stdout, os.Stderr)
	case len(args) == 2 && args[0] == "check" && spawnconf.ValidAppID(args[1]):
		return checkApp(args[1], os.Stdout, os.Stderr)
	}
	fmt.Fprintf(os.Stderr, "%s: %s: expected set ... or check APP-ID\n", names.Name, names.ModeCLI)
	return 2
}

// parseSet reads set's arguments: the app ("" for --default) and the
// operations.
func parseSet(args []string) (string, []spawnconf.Op, error) {
	if len(args) < 2 {
		return "", nil, errors.New("set needs an app id (or --default) and at least one KEY=VALUE")
	}
	app := args[0]
	if app == "--default" {
		app = ""
	} else if !spawnconf.ValidAppID(app) {
		return "", nil, fmt.Errorf("%q is not a Flatpak app id (like com.example.App)", app)
	}
	var ops []spawnconf.Op
	for _, a := range args[1:] {
		if a == "--reset" {
			if app == "" {
				return "", nil, errors.New("--reset is for an app (it removes apps.APP-ID)")
			}
			ops = append(ops, spawnconf.DeleteApp(app))
			continue
		}
		i := strings.IndexByte(a, '=')
		if i <= 0 {
			return "", nil, fmt.Errorf("%q: expected KEY=VALUE, KEY+=VALUE or KEY-=VALUE", a)
		}
		key, op, val := a[:i], "=", a[i+1:]
		if c := key[len(key)-1]; c == '+' || c == '-' {
			key, op = key[:len(key)-1], string(c)+"="
		}
		switch key {
		case spawnconf.KeyLevel:
			if op != "=" {
				return "", nil, fmt.Errorf("%q: level takes level=LEVEL", a)
			}
			switch {
			case val == "default" && app == "":
				return "", nil, fmt.Errorf("%q: level=default is for an app; give --default a level, or level=unset", a)
			case val == "unset" && app != "":
				return "", nil, fmt.Errorf("%q: level=unset is for --default; an app takes level=default", a)
			case val == "default" || val == "unset":
				ops = append(ops, spawnconf.ClearLevel(app))
				continue
			}
			l, ok := spawnconf.ParseLevel(val)
			if !ok {
				return "", nil, fmt.Errorf("%q: unknown level (off, explicit, listed, fallback, full; default for an app, unset for --default)", a)
			}
			ops = append(ops, spawnconf.SetLevel(app, l))
		case spawnconf.KeyForward, spawnconf.KeyLocal, spawnconf.KeyShims:
			if val == "" {
				return "", nil, fmt.Errorf("%q: no name", a)
			}
			switch op {
			case "+=":
				ops = append(ops, spawnconf.Add(app, key, val))
			case "-=":
				ops = append(ops, spawnconf.Remove(app, key, val))
			default:
				return "", nil, fmt.Errorf("%q: use %s+=NAME or %s-=NAME", a, key, key)
			}
		default:
			return "", nil, fmt.Errorf("%q: unknown key %q (level, forward, local, shims)", a, key)
		}
	}
	return app, ops, nil
}

func shortHome(p string) string {
	home := os.Getenv("HOME")
	if home != "" && home != "/" && (p == home || strings.HasPrefix(p, home+"/")) {
		return "~" + p[len(home):]
	}
	return p
}

// runSet is `flatpark-spawn set ARGS`.
func runSet(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "-help") {
		fmt.Fprint(stdout, setUsage)
		return 0
	}
	if sandboxed() {
		return viaHost(append([]string{"set"}, args...), stderr)
	}
	app, ops, err := parseSet(args)
	if err != nil {
		fmt.Fprintf(stderr, "%s: set: %v\n\n%s", names.Name, err, setUsage)
		return 2
	}
	file := spawnconf.Path(os.Getenv)
	res, err := spawnconf.Edit(file, spawnconf.EditOptions{Home: os.Getenv("HOME")}, ops...)
	if err != nil {
		var ce *spawnconf.Error
		switch {
		case errors.As(err, &ce):
			for _, p := range ce.Problems {
				fmt.Fprintf(stderr, "✗ %s\n", ce.Format(p))
			}
			fmt.Fprintf(stderr, "%s: set: %s is not changed while it has errors; fix it first (%s check)\n", names.Name, shortHome(file), names.Name)
		case errors.Is(err, spawnconf.ErrConflict):
			fmt.Fprintf(stderr, "%s: set: %s changed while being edited; nothing written, run it again\n", names.Name, shortHome(file))
		case errors.Is(err, spawnconf.ErrBadOp):
			fmt.Fprintf(stderr, "%s: set: %v\n", names.Name, err)
			return 2
		default:
			fmt.Fprintf(stderr, "%s: set: %v\n", names.Name, err)
		}
		return 1
	}
	fmt.Fprintf(stdout, "%s", shortHome(file))
	switch {
	case res.Created:
		fmt.Fprintln(stdout, " (made)")
	case !res.Changed:
		fmt.Fprintln(stdout, ": nothing to change")
	default:
		fmt.Fprintln(stdout)
	}
	for _, c := range res.Changes {
		mark := " "
		if c.NoOp {
			mark = "="
		}
		fmt.Fprintf(stdout, "  %s %s\n", mark, c.Text)
	}
	for _, w := range res.After.Warnings {
		fmt.Fprintf(stdout, "! %s\n", spawnconf.FormatProblem(shortHome(file), w))
	}
	if !res.Changed {
		return 0
	}
	if app == "" {
		return setDefaultReport(res, stdout, stderr)
	}
	eff := res.Effect(app)
	for _, n := range eff.Notes() {
		fmt.Fprintf(stdout, "%s: %s\n", app, n)
	}
	return syncPermission(app, res, ops, stdout, stderr)
}

// syncPermission makes the app's talk-name follow a level set by this run:
// off takes it away, a level of the app's own (not off) grants it. Only
// a level=... or --reset does that; a list alone does not touch
// permissions. When the app is left without apps.<id> (--reset, or
// level=default with nothing else in it) it follows default:, and its
// permission stays as the user gave it: said so, with a warning when the
// two no longer match.
func syncPermission(app string, res spawnconf.Result, ops []spawnconf.Op, stdout, stderr io.Writer) int {
	levelSet := false
	for _, o := range ops {
		levelSet = levelSet || o.Kind == spawnconf.OpSetLevel || o.Kind == spawnconf.OpClearLevel || o.Kind == spawnconf.OpDeleteApp
	}
	eff := spawnconf.Resolve(res.After, app)
	has, known := hasTalkName(app)
	var want bool
	switch {
	case !levelSet:
		if known && !has && eff.Configured && eff.Level != spawnconf.Off {
			fmt.Fprintf(stdout, "%s: has no --talk-name=%s, so flatpark-spawn does nothing for it; %s set %s level=%s grants it\n",
				app, talkName, names.Name, app, eff.Level)
		}
		return 0
	case eff.Configured && eff.Level == spawnconf.Off:
		want = false
	case eff.Configured:
		want = true
	default: // no apps.<id> left, also when default: is off
		perm := "unknown: flatpak info " + app + " failed"
		if known {
			perm = permText(has)
		}
		fmt.Fprintf(stdout, "permission: left as it is (%s); %s now follows default: %s\n", perm, app, eff.Level)
		if known && mismatch(eff, has) {
			fmt.Fprintf(stdout, "! %s is at level off but can still reach the host itself; %s set %s level=off removes the permission\n",
				app, names.Name, app)
		}
		return 0
	}
	if known && has == want {
		state := "has"
		if !has {
			state = "has no"
		}
		fmt.Fprintf(stdout, "permission: %s %s already\n", state, talkName)
		return 0
	}
	flag := "--talk-name=" + talkName
	if !want {
		flag = "--no-talk-name=" + talkName
	}
	argv := []string{"override", "--user", flag, app}
	if out, err := flatpak(argv...).CombinedOutput(); err != nil {
		fmt.Fprintf(stderr, "%s: set: %s was changed, but the permission was not: flatpak %s: %v\n%s",
			names.Name, shortHome(res.File), strings.Join(argv, " "), err, out)
		fmt.Fprintf(stderr, "%s: set: run it yourself: flatpak %s\n", names.Name, strings.Join(argv, " "))
		return 1
	}
	fmt.Fprintf(stdout, "permission: flatpak %s\n", strings.Join(argv, " "))
	if !want {
		if has, known := hasTalkName(app); known && has {
			fmt.Fprintf(stdout, "! %s still reaches %s (the whole session bus, or a wildcard name): it can still run commands on the host\n", app, talkName)
		}
	}
	return 0
}

// setDefaultReport: after a change of the global settings, which apps'
// permission no longer matches their level, by the FlatPark manager's rule
// (level off with the permission, or a level of the app's own without
// it). Only a change between off and another level can make one.
func setDefaultReport(res spawnconf.Result, stdout, stderr io.Writer) int {
	for _, n := range res.Effect("").Notes() {
		fmt.Fprintf(stdout, "apps that follow the global settings: %s\n", n)
	}
	if (res.Before.Default == spawnconf.Off) == (res.After.Default == spawnconf.Off) {
		return 0
	}
	apps, err := spawnApps()
	if err != nil {
		fmt.Fprintf(stderr, "%s: set: cannot list the installed apps: %v\n", names.Name, err)
		return 1
	}
	var bad []string
	for _, id := range apps {
		has, known := hasTalkName(id)
		if !known {
			continue
		}
		before, after := spawnconf.Resolve(res.Before, id), spawnconf.Resolve(res.After, id)
		if !mismatch(before, has) && mismatch(after, has) {
			bad = append(bad, fmt.Sprintf("  %s: level %s, %s", id, after.Level, permText(has)))
		}
	}
	if len(bad) > 0 {
		fmt.Fprintln(stdout, "Permission and level no longer match (set a level for each, which also sets its permission):")
		for _, b := range bad {
			fmt.Fprintln(stdout, b)
		}
	}
	return 0
}

func permText(has bool) string {
	if has {
		return "has --talk-name=" + talkName
	}
	return "no --talk-name=" + talkName
}

// mismatch is the FlatPark manager's rule: level off while the app has the
// permission (it can still reach the host itself), or a level set for the
// app without the permission (flatpark-spawn then does nothing). An app
// that only follows default: without the permission is simply off.
func mismatch(eff spawnconf.Effective, has bool) bool {
	if eff.Level == spawnconf.Off {
		return has
	}
	return !has && eff.Configured
}

// flatpak runs the host's flatpak: FLATPARK_SPAWN_FLATPAK when it is an
// absolute path (tests), else flatpak from PATH (rpak's wrapper passes
// these commands through).
func flatpak(args ...string) *exec.Cmd {
	bin := os.Getenv(names.Env("FLATPAK"))
	if !filepath.IsAbs(bin) {
		bin = "flatpak"
	}
	return exec.Command(bin, args...)
}

// hasTalkName: may the app talk to org.freedesktop.Flatpak, after its
// manifest and the overrides (`flatpak info --show-permissions`)? known is
// false when flatpak cannot say (the app is not installed).
func hasTalkName(app string) (has, known bool) {
	out, err := flatpak("info", "--show-permissions", app).Output()
	if err != nil {
		return false, false
	}
	return talkIn(out), true
}

// talkIn reads the session bus access to org.freedesktop.Flatpak from
// keyfile permissions: talk or own, by its name or a name.* above it, or
// the whole session bus.
func talkIn(perms []byte) bool {
	group := ""
	sc := bufio.NewScanner(bytes.NewReader(perms))
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(l, "[") && strings.HasSuffix(l, "]") {
			group = l[1 : len(l)-1]
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		switch group {
		case "Context":
			if k == "sockets" {
				for _, s := range strings.Split(v, ";") {
					if s == "session-bus" {
						return true
					}
				}
			}
		case "Session Bus Policy":
			if v != "talk" && v != "own" {
				continue
			}
			if k == talkName {
				return true
			}
			if p, ok := strings.CutSuffix(k, ".*"); ok && strings.HasPrefix(talkName, p+".") {
				return true
			}
		}
	}
	return false
}

// spawnApps are the installed apps (user and system installations) whose
// metadata names the extension.
func spawnApps() ([]string, error) {
	dirs := []string{userInstallation()}
	if out, err := flatpak("--installations").Output(); err == nil {
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if filepath.IsAbs(l) {
				dirs = append(dirs, l)
			}
		}
	} else {
		dirs = append(dirs, "/var/lib/flatpak")
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		ents, err := os.ReadDir(filepath.Join(d, "app"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, e := range ents {
			id := e.Name()
			b, err := os.ReadFile(filepath.Join(d, "app", id, "current", "active", "metadata"))
			if err != nil || seen[id] || !bytes.Contains(b, []byte("[Extension "+names.ExtID+"]")) {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

func userInstallation() string {
	if d := os.Getenv("FLATPAK_USER_DIR"); filepath.IsAbs(d) {
		return d
	}
	if d := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "flatpak")
	}
	return filepath.Join(os.Getenv("HOME"), ".local/share/flatpak")
}

// checkApp is `flatpark-spawn check APP-ID` on the host: the app's level
// and where it comes from, its lists with what is inherited, its
// permission, and the host agent's status file. Exit 1 for anything
// marked ✗.
func checkApp(app string, w io.Writer, stderr io.Writer) int {
	if sandboxed() {
		return viaHost([]string{"check", app}, stderr)
	}
	status := 0
	paths := spawnconf.HostPaths(os.Getenv)
	cfg, exists, err := spawnconf.Load(paths.Config, os.Getenv("HOME"))
	state := "found"
	if !exists {
		state = "not found, using the defaults"
	}
	fmt.Fprintf(w, "config: %s (%s)\n", shortHome(paths.Config), state)
	var ce *spawnconf.Error
	if errors.As(err, &ce) {
		for _, p := range ce.Problems {
			fmt.Fprintf(w, "✗ %s\n", ce.Format(p))
		}
		fmt.Fprintf(w, "The file is ignored until this is fixed; meanwhile every app runs as below.\n")
		status = 1
	} else if err != nil {
		fmt.Fprintf(w, "✗ %v\n", err)
		status = 1
	}
	for _, p := range cfg.Warnings {
		if strings.Contains(p.Msg, "apps."+app+".") {
			fmt.Fprintf(w, "! %s\n", spawnconf.FormatProblem(shortHome(paths.Config), p))
		}
	}
	eff := spawnconf.Resolve(cfg, app)
	own := cfg.Apps[app]
	from := "default:"
	if own.Level != "" {
		from = "apps." + app + ".level"
	}
	fmt.Fprintf(w, "\n%s\n", app)
	if !eff.Configured {
		fmt.Fprintf(w, "  (no apps.%s in the file)\n", app)
	}
	fmt.Fprintf(w, "  %-10s %s (from %s)\n", "level", eff.Level, from)
	if eff.Level != spawnconf.Off {
		list := func(key string, global, mine, merged []string) {
			var parts []string
			for _, n := range merged {
				if contains(mine, n) {
					parts = append(parts, n)
				} else {
					parts = append(parts, n+" (global)")
				}
			}
			for _, n := range mine {
				if strings.HasPrefix(n, "-") && contains(global, n[1:]) {
					parts = append(parts, n+" (drops the global "+n[1:]+")")
				}
			}
			if len(parts) == 0 {
				parts = []string{"(none)"}
			}
			fmt.Fprintf(w, "  %-10s %s\n", key, strings.Join(parts, ", "))
		}
		if eff.Level != spawnconf.Explicit {
			list(spawnconf.KeyForward, nil, eff.Forward, eff.Forward)
		}
		list(spawnconf.KeyLocal, cfg.Local, own.Local, eff.Local)
		list(spawnconf.KeyShims, cfg.Shims, own.Shims, eff.Shims)
	}
	has, known := hasTalkName(app)
	switch {
	case !known:
		fmt.Fprintf(w, "  permission ? (flatpak info %s failed: not installed?)\n", app)
	case eff.Level == spawnconf.Off && has:
		fmt.Fprintf(w, "  permission ✗ the level is off, but the app has --talk-name=%s and can still reach the host itself\n", talkName)
		fmt.Fprintf(w, "             flatpak override --user --no-talk-name=%s %s\n", talkName, app)
		status = 1
	case mismatch(eff, has):
		fmt.Fprintf(w, "  permission ✗ no --talk-name=%s: flatpark-spawn does nothing for this app (%s set %s level=%s grants it)\n",
			talkName, names.Name, app, eff.Level)
		status = 1
	case has:
		fmt.Fprintf(w, "  permission ✓ --talk-name=%s\n", talkName)
	default:
		fmt.Fprintf(w, "  permission - no --talk-name=%s: flatpark-spawn is off for this app\n", talkName)
	}

	file := paths.StatusFile(app)
	st, err := paths.ReadStatus(app)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		fmt.Fprintf(w, "\nstatus: %s: none yet (the host side writes it when the app starts)\n", shortHome(file))
		return status
	case err != nil:
		fmt.Fprintf(w, "\nstatus: ✗ %v\n", err)
		return 1
	}
	fmt.Fprintf(w, "\nstatus: %s (%s, flatpark-spawn %s)\n", shortHome(file), st.Updated, st.Version)
	if st.ConfigError != "" {
		fmt.Fprintf(w, "  ✗ the configuration had an error: %s\n", st.ConfigError)
		status = 1
	}
	if st.Level != eff.Level {
		fmt.Fprintf(w, "  ! written at level %s: the app follows the file at its next request to the host\n", st.Level)
	}
	lookups := func(key string, ls []spawnconf.Lookup, want []string) {
		if len(ls) == 0 && len(want) == 0 {
			return
		}
		fmt.Fprintf(w, "  %s\n", key)
		width := 0
		for _, l := range ls {
			width = max(width, len(l.Name))
		}
		for _, l := range ls {
			switch {
			case l.Path != "":
				fmt.Fprintf(w, "    ✓ %-*s → %s\n", width, l.Name, shortHome(l.Path))
			default:
				fmt.Fprintf(w, "    ✗ %-*s not found on the host\n", width, l.Name)
				status = 1
			}
		}
		for _, n := range want {
			found := false
			for _, l := range ls {
				found = found || l.Name == n
			}
			if !found {
				fmt.Fprintf(w, "    ? %s not looked up yet\n", n)
			}
		}
	}
	lookups(spawnconf.KeyForward, st.Forward, eff.Forward)
	lookups(spawnconf.KeyShims, st.Shims, eff.Shims)
	return status
}

func contains(list []string, s string) bool {
	for _, n := range list {
		if n == s {
			return true
		}
	}
	return false
}
