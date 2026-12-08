package main

// `flatpark-spawn set` and `flatpark-spawn check APP-ID`: the host's
// config.yaml from the command line (README, Changing levels). Both work on
// the host only; inside an app they say so (hostOnly).

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/flatpark/flatpark-spawn/deploy"
	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/internal/sandbox"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// talkName is the permission flatpark-spawn needs.
const talkName = deploy.TalkName

// flatpakInfo tells a sandbox (tests point it elsewhere).
var flatpakInfo = "/.flatpak-info"

func sandboxed() bool {
	_, err := os.Stat(flatpakInfo)
	return err == nil
}

var setUsage = strings.ReplaceAll(`Usage: NAME set APP-ID KEY=VALUE... | --reset
       NAME set --default KEY=VALUE...

Change the host's config.yaml (ROOT/config.yaml) for one app, or for
every app (--default), keeping the file's comments and layout. On the
host (Parkland does the same in its window).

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

set changes no permission. For an app NAME is switched on for (NAME
enable APP-ID, or Parkland) it brings the app's policy and shims up to
date, and its override where the level moves to or from full (which
gives the app home and /tmp); --default does that for every app that
is on. The level applies to a running app at its next request to the
host, a wider one within about 30 s.

Examples:
  NAME set com.visualstudio.code level=listed forward+=git forward+=gh
  NAME set com.visualstudio.code shims-=nvim local+=python3
  NAME set com.visualstudio.code level=default
  NAME set com.visualstudio.code --reset
  NAME set --default level=explicit
`, "NAME", names.Name)

// hostOnly says, in a sandbox, that cmd works on the host: run this same
// file there (the payload has the same path on the host), or use Parkland.
// Exit 2.
func hostOnly(cmd string, stderr io.Writer) int {
	exe, err := sandbox.HostExecutable()
	if err != nil {
		exe = names.Name
	}
	fmt.Fprintf(stderr, "%s: %s works on the host: run `%s %s ...` there, or use Parkland\n", names.Name, cmd, exe, cmd)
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
		return hostOnly("set", stderr)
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
		for _, n := range res.Effect("").Notes() {
			fmt.Fprintf(stdout, "apps that follow the global settings: %s\n", n)
		}
		return syncAll(newDeploy(), stdout, stderr)
	}
	eff := res.Effect(app)
	for _, n := range eff.Notes() {
		fmt.Fprintf(stdout, "%s: %s\n", app, n)
	}
	return syncOne(newDeploy(), app, true, stdout, stderr)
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
	return deploy.ParseMetadata(out).Talks, true
}

// checkApp is `flatpark-spawn check APP-ID` on the host: the app's level
// and where it comes from, its lists with what is inherited, whether
// flatpark-spawn is switched on for it (and can reach the host), and the
// host agent's status file. Exit 1 for anything marked ✗.
func checkApp(app string, w io.Writer, stderr io.Writer) int {
	if sandboxed() {
		return hostOnly("check", stderr)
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
	d := newDeploy()
	sw, swErr := d.State(app)
	has, known := hasTalkName(app)
	switch {
	case swErr != nil:
		fmt.Fprintf(w, "  %-10s ✗ %v\n", "switch", swErr)
		status = 1
	case !sw.On:
		fmt.Fprintf(w, "  %-10s off: %s does nothing for this app (%s enable %s, or Parkland)\n", "switch", names.Name, names.Name, app)
	default:
		how := "the manifest's or the user's talk-name"
		if sw.Talk {
			how = "talk-name added by the switch"
		}
		extra := ""
		if len(sw.FS) > 0 {
			extra = ", " + strings.Join(sw.FS, " and ") + " added for level full"
		}
		fmt.Fprintf(w, "  %-10s on (payload %s, %s%s)\n", "switch", sw.Version, how, extra)
		if _, err := os.Stat(d.Lib(sw.Version)); err != nil {
			fmt.Fprintf(w, "  %-10s ✗ the payload %s is not there: %s sync, or %s disable %s\n", "", d.PayloadDir(sw.Version), names.Name, names.Name, app)
			status = 1
		}
		if known && !has {
			fmt.Fprintf(w, "  %-10s ✗ no --talk-name=%s after the overrides (revoked by a user or global override): nothing reaches the host\n", "", talkName)
			status = 1
		}
	}
	if !known {
		fmt.Fprintf(w, "  %-10s ? flatpak info %s failed: not installed?\n", "", app)
	}

	file := paths.StatusFile(app)
	st, err := paths.ReadStatus(app)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		fmt.Fprintf(w, "\nstatus: %s: none yet (the host side writes it at the app's first request)\n", shortHome(file))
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
