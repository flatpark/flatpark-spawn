package main

// The switch from the command line (README, Switching it on): `gate
// enable|disable APP-ID`, `sync [APP-ID...]` and `status`, on the host,
// with the deploy package Parkland and rpak use, so that "on" means the
// same in all three. enable deploys the payload this command belongs to
// (<payload>/bin/gate) below ROOT.

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/flatpark/gate/deploy"
	"github.com/flatpark/gate/gateconf"
	"github.com/flatpark/gate/internal/names"
)

var manageUsage = strings.ReplaceAll(`Usage: NAME enable APP-ID
       NAME disable APP-ID
       NAME sync [APP-ID...]
       NAME status

Switch gate on or off for an app, on the host (Parkland's
switch does the same). Restart the app afterwards.

  enable    put this payload (the directory above NAME's bin/) below
            ROOT (~/.local/share/flatpak/flatpark-gate), and write the
            app's user-level Flatpak override: the payload, LD_PRELOAD,
            the talk-name it needs, at level full also home and /tmp.
            An app at level off (default: off) gets level fallback.
            A newer payload the app already uses is kept.
  disable   remove those entries from the override (everything else in it
            stays) and the app's directory below ROOT; config.yaml keeps
            the app's level and lists for the next enable.
  sync      bring the apps that are on (or those named) up to date with
            config.yaml: policy, shims, and the override where the level
            moved to or from full. After editing config.yaml by hand.
  status    the apps that are on, and what is left over (a payload or an
            app that is gone, an old payload, a missing policy); exit 1
            when there is any.
`, "NAME", names.Name)

func newDeploy() *deploy.Deploy { return deploy.New(os.Getenv) }

// appMetadata is the app's metadata (`flatpak info -m`); installed is
// false when flatpak does not know the app.
func appMetadata(app string) (deploy.Metadata, bool) {
	out, err := flatpak("info", "-m", app).Output()
	if err != nil {
		return deploy.Metadata{Env: map[string]string{}}, false
	}
	return deploy.ParseMetadata(out), true
}

// migrate brings an older config.yaml into ROOT, 0.4's (flatpark-spawn's
// ROOT) or 0.3's, and says so.
func migrate(stdout, stderr io.Writer) {
	d := newDeploy()
	switch adopted, err := d.AdoptOldRoot(); {
	case err != nil:
		fmt.Fprintf(stderr, "%s: taking over %s: %v\n", names.Name, names.OldName, err)
	case adopted:
		fmt.Fprintf(stdout, "copied the config.yaml of %s to %s\n", names.OldName, shortHome(d.Paths().Config))
	}
	moved, err := gateconf.MigrateConfig(os.Getenv)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "%s: moving config.yaml into ROOT: %v\n", names.Name, err)
	case moved:
		old := gateconf.LegacyConfigPath(os.Getenv)
		fmt.Fprintf(stdout, "moved %s to %s (the old file is now %s.moved)\n",
			shortHome(old), shortHome(gateconf.Path(os.Getenv)), shortHome(old))
	}
}

func runManage(cmd string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "-help") {
		fmt.Fprint(stdout, manageUsage)
		return 0
	}
	if sandboxed() {
		return hostOnly(cmd, stderr)
	}
	usage := func(msg string) int {
		fmt.Fprintf(stderr, "%s: %s: %s\n\n%s", names.Name, cmd, msg, manageUsage)
		return 2
	}
	for _, a := range args {
		if !gateconf.ValidAppID(a) {
			return usage(fmt.Sprintf("%q is not a Flatpak app id (like com.example.App)", a))
		}
	}
	switch cmd {
	case "enable", "disable":
		if len(args) != 1 {
			return usage("needs one app id")
		}
	case "status":
		if len(args) != 0 {
			return usage("takes no arguments")
		}
	}
	migrate(stdout, stderr)
	d := newDeploy()
	switch cmd {
	case "enable":
		return enable(d, args[0], stdout, stderr)
	case "disable":
		return disable(d, args[0], stdout, stderr)
	case "sync":
		if len(args) == 0 {
			return syncAll(d, stdout, stderr)
		}
		rc := 0
		for _, a := range args {
			rc = max(rc, syncOne(d, a, false, stdout, stderr))
		}
		return rc
	}
	return status(d, stdout, stderr)
}

// selfPayload is the payload this executable belongs to.
func selfPayload() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir, ok := deploy.PayloadOf(exe)
	if !ok {
		return "", fmt.Errorf("%s is not in a payload directory (bin/%s, lib/%s, VERSION: the release tarball, unpacked)", exe, names.Name, names.Lib)
	}
	return dir, nil
}

// installSelf puts this executable's payload below ROOT.
func installSelf(d *deploy.Deploy) (string, error) {
	dir, err := selfPayload()
	if err != nil {
		return "", err
	}
	return d.Install(os.DirFS(dir))
}

func enable(d *deploy.Deploy, app string, stdout, stderr io.Writer) int {
	md, installed := appMetadata(app)
	if !installed {
		fmt.Fprintf(stderr, "%s: enable: %s is not installed (flatpak info %s failed)\n", names.Name, app, app)
		return 1
	}
	version, err := installSelf(d)
	if err != nil {
		fmt.Fprintf(stderr, "%s: enable: %v\n", names.Name, err)
		return 1
	}
	st, err := d.State(app)
	if err != nil {
		fmt.Fprintf(stderr, "%s: enable: %v\n", names.Name, err)
		return 1
	}
	// Only up: an app already on with a newer payload keeps it.
	if st.On && !st.Old && deploy.CompareVersions(st.Version, version) > 0 {
		if _, err := os.Stat(d.Lib(st.Version)); err == nil {
			fmt.Fprintf(stdout, "%s already uses payload %s, newer than this one (%s): kept\n", app, st.Version, version)
			version = st.Version
		}
	}
	eff := d.Effective(app)
	if eff.Level == gateconf.Off {
		file := d.Paths().Config
		if _, err := gateconf.Edit(file, gateconf.EditOptions{Home: os.Getenv("HOME")},
			gateconf.SetLevel(app, gateconf.Fallback)); err != nil {
			fmt.Fprintf(stderr, "%s: enable: %s is at level off, and setting fallback failed: %v\n", names.Name, app, err)
			return 1
		}
		fmt.Fprintf(stdout, "%s: apps.%s.level: fallback (it was at level off)\n", shortHome(file), app)
		eff = d.Effective(app)
	}
	es, err := d.Entries(app, version, md, eff.Level)
	if err == nil {
		err = d.WriteOverride(app, es, md)
	}
	if err == nil {
		err = d.Sync(app)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: enable: %v\n", names.Name, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s on for %s: payload %s, level %s\n", names.Name, app, version, eff.Level)
	fmt.Fprintf(stdout, "override %s:\n", shortHome(d.OverrideFile(app)))
	for _, e := range es {
		fmt.Fprintf(stdout, "  %s\n", e.Flag())
	}
	if eff.Level == gateconf.Full {
		fmt.Fprintf(stdout, "level full: the app sees your home directory and /tmp, and runs what the host has first\n")
	}
	fmt.Fprintf(stdout, "Restart %s for it to apply.\n", app)
	return 0
}

func disable(d *deploy.Deploy, app string, stdout, stderr io.Writer) int {
	st, err := d.State(app)
	if err != nil {
		fmt.Fprintf(stderr, "%s: disable: %v\n", names.Name, err)
		return 1
	}
	md, _ := appMetadata(app)
	if err := d.RemoveOverride(app, md); err != nil {
		fmt.Fprintf(stderr, "%s: disable: %v\n", names.Name, err)
		return 1
	}
	if err := d.RemoveAppDir(app); err != nil {
		fmt.Fprintf(stderr, "%s: disable: %v\n", names.Name, err)
		return 1
	}
	if !st.On {
		fmt.Fprintf(stdout, "%s was not on for %s; nothing of it is left\n", names.Name, app)
		return 0
	}
	fmt.Fprintf(stdout, "%s off for %s (its level and lists stay in %s). Restart %s for it to apply.\n",
		names.Name, app, shortHome(d.Paths().Config), app)
	return 0
}

// syncOne brings one app that is on up to date (entries for its level,
// policy, shims). quiet: an app that is off is only mentioned (set).
func syncOne(d *deploy.Deploy, app string, fromSet bool, stdout, stderr io.Writer) int {
	st, err := d.State(app)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", names.Name, err)
		return 1
	}
	if !st.On {
		if fromSet {
			fmt.Fprintf(stdout, "%s: %s is off for it (%s enable %s, or Parkland)\n", app, names.Name, names.Name, app)
			return 0
		}
		fmt.Fprintf(stderr, "%s: sync: %s: %v\n", names.Name, app, deploy.ErrNotOn)
		return 1
	}
	md, _ := appMetadata(app)
	eff := d.Effective(app)
	version := st.Version
	if st.Old {
		// Its payload is flatpark-spawn's: this command's takes its place.
		version, err = installSelf(d)
	}
	var es []deploy.Entry
	if err == nil {
		es, err = d.Entries(app, version, md, eff.Level)
	}
	if err == nil {
		err = d.WriteOverride(app, es, md)
	}
	if err == nil {
		err = d.Sync(app)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", names.Name, app, err)
		return 1
	}
	after, _ := d.State(app)
	note := ""
	switch {
	case st.Old:
		note = "; was on as " + names.OldName + ": restart it"
	case len(after.FS) > 0 && len(st.FS) == 0:
		note = "; now sees " + strings.Join(after.FS, ", ") + ": restart it"
	case len(after.FS) == 0 && len(st.FS) > 0:
		note = "; no longer sees " + strings.Join(st.FS, ", ") + ": restart it"
	}
	fmt.Fprintf(stdout, "%s: synced (level %s, payload %s)%s\n", app, eff.Level, version, note)
	return 0
}

// syncAll is syncOne for every app that is on.
func syncAll(d *deploy.Deploy, stdout, stderr io.Writer) int {
	apps, err := d.Enabled()
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", names.Name, err)
		return 1
	}
	rc := 0
	for _, a := range apps {
		rc = max(rc, syncOne(d, a.App, false, stdout, stderr))
	}
	return rc
}

func status(d *deploy.Deploy, stdout, stderr io.Writer) int {
	apps, err := d.Enabled()
	if err != nil {
		fmt.Fprintf(stderr, "%s: status: %v\n", names.Name, err)
		return 1
	}
	fmt.Fprintf(stdout, "ROOT: %s\n", shortHome(d.Root))
	versions, _ := d.Versions()
	fmt.Fprintf(stdout, "payloads: %s\n", orNone(strings.Join(versions, ", ")))
	if len(apps) == 0 {
		fmt.Fprintf(stdout, "apps: none (%s enable APP-ID, or Parkland)\n", names.Name)
	} else {
		fmt.Fprintln(stdout, "apps:")
		width := 0
		for _, a := range apps {
			width = max(width, len(a.App))
		}
		for _, a := range apps {
			eff := d.Effective(a.App)
			fmt.Fprintf(stdout, "  %-*s  %-8s  payload %s\n", width, a.App, eff.Level, a.Version)
		}
	}
	problems, err := d.Check()
	if err != nil {
		fmt.Fprintf(stderr, "%s: status: %v\n", names.Name, err)
		return 1
	}
	if len(problems) == 0 {
		return 0
	}
	fmt.Fprintln(stdout, "left over:")
	for _, p := range problems {
		fmt.Fprintf(stdout, "  ✗ %s\n", p)
		switch p.Kind {
		case deploy.ProblemPayloadMissing, deploy.ProblemUninstalled:
			fmt.Fprintf(stdout, "      %s disable %s removes its entries\n", names.Name, p.App)
		case deploy.ProblemOutdated, deploy.ProblemNoPolicy, deploy.ProblemOldName:
			fmt.Fprintf(stdout, "      %s enable %s brings it up to date\n", names.Name, p.App)
		}
	}
	return 1
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
