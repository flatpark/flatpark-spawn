//go:build cgo

package routetest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flatpark/flatpark-spawn/internal/proto"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// levelScenario is one row of the route table, decided at every level.
// want has one letter per level, off to full: S (sandbox) or H (host).
type levelScenario struct {
	name string
	file string // "" means argv[0]
	argv []string
	// search: the caller searches PATH itself (execvp); for bare names.
	search bool
	cwd    string // "" means testCwd
	tmp    bool   // --filesystem=/tmp
	// shell: bash's command_not_found_handle; bash searched the sandbox's
	// PATH already and did not find the name.
	shell bool
	want  string
	// target on the host for an H: "" means the bare name (the basename
	// for a PATH candidate or a shim), "=" the file itself.
	target string
}

var levelOrder = []spawnconf.Level{spawnconf.Off, spawnconf.Explicit, spawnconf.Listed, spawnconf.Fallback, spawnconf.Full}

// TestRouteTable drives preload/route.c (fps_route_exec, through cgo) and
// spawnconf.Route with one table: five levels times every column of
// README's What runs where table (a bare name the sandbox has, one it lacks, an
// absolute path missing in the sandbox, bash's fallback, a shim), the
// private-path rules, and the local and forward lists. Each row states the
// expected answer; both implementations must give it, the same target,
// and agree on whether the host had to be asked. The policy reaches the C
// side as the policy file's text, from the same encoder the agent uses
// (proto.Policy), so that reading it is tested too.
func TestRouteTable(t *testing.T) {
	fs := newFS(t, []string{"apptool"}, []string{"cat", "sh", "sed"})
	shims := filepath.Join(filepath.Dir(fs.appBin), "shims")
	if err := os.MkdirAll(shims, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"nvim", "sed", "sh", "flatpark-spawn", "host-spawn"} {
		if err := os.WriteFile(filepath.Join(shims, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The host has the command's own names too: their links in the shim
	// directory still run as they are.
	hostHas := "cat:sh:sed:git:nvim:hostonly:apptool-not:flatpark-spawn:host-spawn"
	exact := "/usr/bin/fps-exact-" + missingName // forward names this path
	missing := "/usr/bin/" + missingName
	usrCat := filepath.Join(fs.usrBin, "cat")
	usrSh := filepath.Join(fs.usrBin, "sh")
	cfg := spawnconf.Config{
		Local: []string{"sed"},
		Apps: map[string]spawnconf.App{"com.example.App": {
			Forward: []string{"git", "cat", exact, "sed"},
		}},
	}

	rows := []levelScenario{
		// bare names
		{name: "same name, not under forward", argv: []string{"sh", "-c", "echo"}, search: true, want: "SSSSH"},
		{name: "same name, under forward", argv: []string{"cat", "/etc/os-release"}, search: true, want: "SSHHH"},
		{name: "same name under forward, private argument", argv: []string{"cat", "/app/share/x"}, search: true, want: "SSSSS"},
		{name: "same name, private cwd", argv: []string{"sh", "x"}, search: true, cwd: "/app/share", want: "SSSSS"},
		{name: "same name under forward, private cwd", argv: []string{"cat", "x"}, search: true, cwd: "/usr/share", want: "SSSSS"},
		{name: "same name under forward, --filesystem=/tmp cwd", argv: []string{"cat", "x"}, search: true, cwd: "/tmp", tmp: true, want: "SSHHH"},
		{name: "sandbox lacks it, not under forward", argv: []string{"hostonly"}, search: true, want: "SSSHH"},
		{name: "sandbox lacks it, private argument", argv: []string{"hostonly", "/app/x"}, search: true, want: "SSSHH"},
		{name: "sandbox lacks it, under forward", argv: []string{"git", "status"}, search: true, want: "SSHHH"},
		{name: "nobody has it", argv: []string{"nosuch"}, search: true, want: "SSSSS"},
		{name: "sandbox only", argv: []string{"apptool"}, search: true, want: "SSSSS"},
		{name: "local beats forward and full", argv: []string{"sed", "x"}, search: true, want: "SSSSS"},
		{name: "not a command name", argv: []string{".."}, search: true, want: "SSSSS"},
		{name: "nothing", file: "", argv: []string{""}, want: "SSSSS"},
		// PATH candidates (Python's subprocess, bash): routed as the name
		{name: "PATH candidate under forward", file: usrCat, argv: []string{"cat", "/etc/x"}, want: "SSHHH"},
		{name: "PATH candidate not under forward", file: usrSh, argv: []string{"sh"}, want: "SSSSH"},
		{name: "PATH candidate, local", file: filepath.Join(fs.usrBin, "sed"), argv: []string{"sed"}, want: "SSSSS"},
		// absolute paths
		{name: "absolute, missing in the sandbox", file: missing, argv: []string{missing, "--version"}, want: "SSSHH", target: "="},
		{name: "absolute, missing, private argument", file: missing, argv: []string{missing, "/app/x"}, want: "SSSHH", target: "="},
		{name: "absolute, missing, named under forward", file: exact, argv: []string{exact}, want: "SSHHH", target: "="},
		{name: "absolute, missing, basename under forward", file: "/home/fps-nobody/.local/bin/git",
			argv: []string{"/home/fps-nobody/.local/bin/git"}, want: "SSHHH", target: "="},
		{name: "absolute, missing, basename local", file: "/home/fps-nobody/bin/sed",
			argv: []string{"/home/fps-nobody/bin/sed"}, want: "SSSHH", target: "="},
		{name: "absolute, exists in the sandbox", file: usrCat, argv: []string{usrCat, "/etc/os-release"}, want: "SSSSS"},
		{name: "absolute, missing, sandbox-only location", file: "/app/bin/git", argv: []string{"/app/bin/git"}, want: "SSSSS"},
		{name: "absolute, missing below a private /tmp", file: "/tmp/" + missingName, argv: []string{"/tmp/x"}, want: "SSSSS"},
		{name: "absolute, missing below a shared /tmp", file: "/tmp/" + missingName, argv: []string{"/tmp/x"}, tmp: true, want: "SSSHH", target: "="},
		{name: "relative path", file: "./tool", argv: []string{"./tool"}, want: "SSSSS"},
		// shims: the user's own list, as at full from explicit up
		{name: "shim by its path, sandbox lacks it", file: filepath.Join(shims, "nvim"), argv: []string{filepath.Join(shims, "nvim")}, want: "SHHHH"},
		{name: "shim as a PATH candidate", file: filepath.Join(shims, "nvim"), argv: []string{"nvim"}, want: "SHHHH"},
		{name: "shim's name by execvp", argv: []string{"nvim"}, search: true, want: "SSSHH"},
		{name: "shim, local", file: filepath.Join(shims, "sed"), argv: []string{"sed"}, want: "SSSSS"},
		{name: "shim, sandbox has it", file: filepath.Join(shims, "sh"), argv: []string{"sh", "x"}, want: "SHHHH"},
		{name: "shim, sandbox has it, private argument", file: filepath.Join(shims, "sh"), argv: []string{"sh", "/app/x"}, want: "SSSSS"},
		// the command's own links (deploy.Sync makes them): never routed
		{name: "flatpark-spawn's link by execvp's search", file: filepath.Join(shims, "flatpark-spawn"), argv: []string{"flatpark-spawn", "--version"}, want: "SSSSS"},
		{name: "flatpark-spawn's link by its path", file: filepath.Join(shims, "flatpark-spawn"), argv: []string{filepath.Join(shims, "flatpark-spawn"), "check"}, want: "SSSSS"},
		{name: "host-spawn's link", file: filepath.Join(shims, "host-spawn"), argv: []string{"host-spawn", "true"}, want: "SSSSS"},
		{name: "flatpark-spawn by execvp, the host has it too", argv: []string{"flatpark-spawn", "check"}, search: true, want: "SSSSS"},
		{name: "host-spawn by posix_spawnp", argv: []string{"host-spawn"}, search: true, want: "SSSSS"},
		// bash's command_not_found_handle
		{name: "bash fallback, not under forward", argv: []string{"hostonly"}, shell: true, want: "SSSHH"},
		{name: "bash fallback, under forward", argv: []string{"git"}, shell: true, want: "SSHHH"},
		{name: "bash fallback, private argument", argv: []string{"git", "/app/x"}, shell: true, want: "SSHHH"},
		{name: "bash fallback, nobody has it", argv: []string{"nosuch"}, shell: true, want: "SSSSS"},
		{name: "bash fallback, local", argv: []string{"sed"}, shell: true, want: "SSSSS"},
	}

	hosts := map[string]bool{}
	for _, n := range strings.Split(hostHas, ":") {
		hosts[n] = true
	}
	checked := 0
	for _, row := range rows {
		file := row.file
		if file == "" && len(row.argv) > 0 && !strings.ContainsRune(row.argv[0], '/') {
			file = row.argv[0]
		}
		cwd := row.cwd
		if cwd == "" {
			cwd = testCwd
		}
		path := shims + ":" + fs.appBin + ":" + fs.usrBin
		if row.shell {
			path = shims // the sandbox has none of these
		}
		for i, level := range levelOrder {
			cfg.Default = level
			eff := spawnconf.Resolve(cfg, "com.example.App")
			pol := proto.Policy{Level: string(eff.Level), Forward: eff.Forward, Local: eff.Local}.WithGen("fp").Text()
			want := spawnconf.Sandbox
			if row.want[i] == 'H' {
				want = spawnconf.Host
			}
			wantTarget := ""
			if want == spawnconf.Host {
				switch {
				case row.target == "=":
					wantTarget = file
				case file != "":
					wantTarget = file[strings.LastIndexByte(file, '/')+1:]
				}
			}
			label := row.name + " @" + string(level)

			facts := spawnconf.Facts{File: file, PathSearch: row.search, Path: path, ShimDir: shims,
				TmpShared: row.tmp, HostHas: func(n string) bool { return hosts[n] }}
			if row.shell {
				facts.SandboxHas = func(string) bool { return false }
			}
			g := spawnconf.Route(eff, row.argv, cwd, facts)

			c := Ctx{Path: path, Cwd: cwd, TmpShared: row.tmp, HostHas: hostHas, ShimDir: shims, Policy: pol}
			cr, ctarget, lookups := Route(c, file, row.argv, row.search)

			if g.Where != want || g.Target != wantTarget {
				t.Errorf("%s: Go %s %q (%s), want %s %q", label, g.Where, g.Target, g.Reason, want, wantTarget)
			}
			if (cr == Host) != (want == spawnconf.Host) || ctarget != wantTarget {
				t.Errorf("%s: C %d %q, want %s %q", label, cr, ctarget, want, wantTarget)
			}
			if (lookups > 0) != g.AskedHost {
				t.Errorf("%s: C asked the host %d times, Go AskedHost %v (%s)", label, lookups, g.AskedHost, g.Reason)
			}
			checked++
		}
	}
	t.Logf("%d scenarios x %d levels = %d decisions, each by Go and C", len(rows), len(levelOrder), checked)
}

// TestPolicyLevelMatchesGo: the C side reads every level the Go side
// writes, and takes a missing or unknown one as explicit.
func TestPolicyLevelMatchesGo(t *testing.T) {
	for i, l := range levelOrder {
		text := proto.Policy{Level: string(l), Forward: []string{"level full"}}.WithGen("x").Text()
		if got := PolicyLevel(text); got != i {
			t.Errorf("%s: C reads %d", l, got)
		}
	}
	for _, text := range []string{"", "gen 1\n", "level everything\n", "levelfull\n", "level full \n", "  level full\n"} {
		if got := PolicyLevel(text); got != LevelExplicit {
			t.Errorf("%q: %d, want explicit", text, got)
		}
	}
	if PolicyLevel("gen 1\nlevel listed") != LevelListed {
		t.Error("no final newline")
	}
	// The format line: C and Go agree on which files they know; one they
	// do not is level explicit.
	if PolicyFormat() != proto.PolicyFormat {
		t.Errorf("FPS_POLICY_FORMAT %q, proto.PolicyFormat %q", PolicyFormat(), proto.PolicyFormat)
	}
	for _, text := range []string{"gen 1\nlevel full\n", "format 1\nlevel full\n", "format 2\nlevel full\n",
		"format 1x\nlevel full\n", "format x\nformat 1\nlevel full\n", "level full\nformat 2", "formats 2\nlevel full\n"} {
		known := proto.ParsePolicy(text).KnownFormat()
		if PolicyFormatKnown(text) != known {
			t.Errorf("%q: C known %v, Go %v", text, PolicyFormatKnown(text), known)
		}
		if want := map[bool]int{true: LevelFull, false: LevelExplicit}[known]; PolicyLevel(text) != want {
			t.Errorf("%q: C level %d, want %d", text, PolicyLevel(text), want)
		}
	}
	if PolicyMax != proto.MaxPolicy {
		t.Errorf("FPS_POLICY_MAX %d, proto.MaxPolicy %d", PolicyMax, proto.MaxPolicy)
	}
}
