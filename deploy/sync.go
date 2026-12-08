package deploy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/internal/policyfile"
	"github.com/flatpark/flatpark-spawn/internal/proto"
	"github.com/flatpark/flatpark-spawn/internal/sandbox"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// ErrNotOn: the app's override does not have the switch (for this ROOT).
var ErrNotOn = errors.New("flatpark-spawn is not switched on for the app")

// Effective is the app's policy as config.yaml gives it now (the defaults
// without the file; a broken file as spawnconf runs it).
func (d *Deploy) Effective(app string) spawnconf.Effective {
	cfg, _, _ := spawnconf.Load(d.Paths().Config, d.Home)
	return spawnconf.Resolve(cfg, app)
}

// Sync writes what the sandbox reads, for an app the switch is on for:
// its policy file (ROOT/apps/<app>/policy) and its shims
// (shims-<version>/<name>, links to the payload's command), from
// config.yaml (and the fixed flatpark-spawn and host-spawn, shimNames).
// The policy is written with generation 0 when it is not
// what the agent would answer now: the agent's first answer replaces it
// with the real generation.
// Nothing in the directory is followed (the app writes there too).
//
// When: switching on, a changed level or list (Parkland, set), Parkland's
// start and `flatpark-spawn sync` (after config.yaml was edited by hand),
// for every app that is on after a change of default: or the global lists.
func (d *Deploy) Sync(app string) error {
	st, err := d.State(app)
	if err != nil {
		return err
	}
	if !st.On || st.Version == "" {
		return fmt.Errorf("%s: %w", app, ErrNotOn)
	}
	dir, err := d.appDir(app)
	if err != nil {
		return err
	}
	eff := d.Effective(app)
	// What the agent would answer now (agent.Run): when the policy file
	// says anything else (another level or list, or a config.yaml changed
	// in what the policy does not show, include_path say), it is written
	// with generation 0 (of this version's format) and the lookup cache,
	// made under the old one, is emptied, as the agent does when its answer
	// brings a new generation (policyfile.Store).
	cfg := d.Paths().Config
	want := proto.Policy{Level: string(eff.Level), Forward: eff.Forward, Local: eff.Local}.WithGen(spawnconf.Fingerprint(cfg))
	old, err := os.ReadFile(filepath.Join(dir, names.CachePolicy))
	if cur := proto.ParsePolicy(string(old)); err != nil || !cur.KnownFormat() || cur.Gen != want.Gen || !samePolicy(cur, want) {
		p := want
		p.Gen = "0"
		if err := writeFile(dir, names.CachePolicy, []byte(p.Text()), 0o600); err != nil {
			return err
		}
		policyfile.EmptyLookups(dir)
	}
	var shims []string
	if eff.Level != spawnconf.Off {
		shims = shimNames(eff.Shims)
	}
	return sandbox.WriteShims(d.ShimDir(app, st.Version), d.Helper(st.Version), shims)
}

// fixedShims are in every app's shim directory (below level off): the
// command's own names, so that flatpark-spawn and host-spawn can be typed
// in the app. Run through these links the command is its command line, or
// host-spawn's, not a shim (spawnconf.IsCommandName); the automatic shims
// leave the two names out (agent.ReservedAuto).
var fixedShims = []string{names.Name, names.CompatName}

// shimNames are the links Sync makes in an app's shim directory: the fixed
// two, then the configured ones, each once.
func shimNames(configured []string) []string {
	out := append([]string(nil), fixedShims...)
	seen := map[string]bool{}
	for _, n := range out {
		seen[n] = true
	}
	for _, n := range configured {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// samePolicy compares everything but the generation.
func samePolicy(a, b proto.Policy) bool {
	return a.Level == b.Level && strings.Join(a.Forward, "\n") == strings.Join(b.Forward, "\n") &&
		strings.Join(a.Local, "\n") == strings.Join(b.Local, "\n")
}

// RemoveAppDir removes ROOT/apps/<app> (switching off).
func (d *Deploy) RemoveAppDir(app string) error {
	if !spawnconf.ValidAppID(app) {
		return fmt.Errorf("%q is not a Flatpak app id", app)
	}
	err := os.RemoveAll(d.AppDir(app))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
