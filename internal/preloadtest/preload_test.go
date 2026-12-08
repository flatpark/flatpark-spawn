//go:build linux

package preloadtest

import (
	"bufio"
	"bytes"
	"debug/elf"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// world is a built library with its fixtures: mount stands in for a
// payload directory (mount/bin/flatpark-spawn is the fake command below,
// which the library finds by its own path), lib is
// mount/lib/libflatpark-spawn.so, launch the fixture that
// starts a program through one exec entry point, shims a shim directory
// and sbin a directory standing in for the sandbox's own /usr/bin.
type world struct {
	dir, mount, lib, launch, helper, shims, sbin, cache string
}

var (
	built    world
	buildErr error
	once     sync.Once
)

// repo is the repository root, from this package's directory.
const repo = "../.."

func readNames(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repo, "names.mk"))
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{}
	line := regexp.MustCompile(`^([A-Z_]+)\s*:=\s*(.*?)\s*$`)
	ref := regexp.MustCompile(`\$\(([A-Z_]+)\)`)
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		if m := line.FindStringSubmatch(sc.Text()); m != nil {
			vars[m[1]] = ref.ReplaceAllStringFunc(m[2], func(r string) string { return vars[r[2:len(r)-1]] })
		}
	}
	return vars
}

func run(dir string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %v: %v\n%s", name, args, err, out)
	}
	return nil
}

// copySources reads the library's sources through Go, so that a change to
// them invalidates go test's cache (a file read only by cc is not seen).
func copySources(dst string) error {
	for _, f := range []string{"../../preload/preload.c", "../../preload/route.c", "../../preload/route.h", "testdata/launch.c"} {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, filepath.Base(f)), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// fakeHost is the flatpark-spawn command for these tests. The "host" has
// fps-hostonly and fps-both; a forwarded exec prints what it got. Run
// under any other name (a shim), it says so: that is the shim mode taking
// over, which these tests only need to tell apart from a forward.
const fakeHost = `#!/bin/sh
case ${0##*/} in
flatpark-spawn) ;;
*) echo "shim: ${0##*/} $*"; exit 0 ;;
esac
case $1 in
--x-lookup)
	[ -n "${FPS_TEST_LOG-}" ] && echo "lookup $2" >>"$FPS_TEST_LOG"
	case $2 in
	fps-hostonly|fps-both|flatpark-spawn|host-spawn) exit 0 ;;
	# A command that hangs and does not give up itself (its pid first).
	fps-hang) echo $$ >"$FPS_TEST_LOG.pid"; exec sleep 60 ;;
	esac
	exit 1 ;;
--x-policy)
	# The agent's answer: the policy FPS_TEST_NEXT_POLICY names, renamed
	# over the old one as the command writes it.
	[ -n "${FPS_TEST_LOG-}" ] && echo "policy" >>"$FPS_TEST_LOG"
	[ -n "${FPS_TEST_NEXT_POLICY-}" ] || exit 2
	cp "$FPS_TEST_NEXT_POLICY" "$FLATPARK_SPAWN_CACHE/policy.new" &&
		mv "$FLATPARK_SPAWN_CACHE/policy.new" "$FLATPARK_SPAWN_CACHE/policy"
	exit 0 ;;
--x-exec) t=$2; shift 3; echo "host: $t argc=$#"; exit 0 ;;
esac
exit 2
`

func setup(t *testing.T) world {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no cc")
	}
	vars := readNames(t)
	once.Do(func() {
		dir, err := os.MkdirTemp("", "fps-preloadtest-")
		if err != nil {
			buildErr = err
			return
		}
		w := world{dir: dir, mount: filepath.Join(dir, "mnt")}
		w.lib = filepath.Join(w.mount, "lib", vars["LIB"])
		w.helper = filepath.Join(w.mount, "bin", vars["NAME"])
		w.launch = filepath.Join(dir, "launch")
		w.shims = filepath.Join(dir, "shims")
		w.sbin = filepath.Join(dir, "sbin")
		w.cache = filepath.Join(dir, "cache")
		src, gen := filepath.Join(dir, "src"), filepath.Join(dir, "gen")
		for _, d := range []string{src, gen, filepath.Join(w.mount, "lib"), filepath.Join(w.mount, "bin"), w.shims, w.sbin, w.cache} {
			if buildErr = os.MkdirAll(d, 0o755); buildErr != nil {
				return
			}
		}
		if buildErr = copySources(src); buildErr != nil {
			return
		}
		if buildErr = buildLib(cc, vars, src, gen, w.lib); buildErr != nil {
			return
		}
		if buildErr = run(dir, cc, "-O2", "-pthread", "-o", w.launch, filepath.Join(src, "launch.c")); buildErr != nil {
			return
		}
		if buildErr = os.WriteFile(w.helper, []byte(fakeHost), 0o755); buildErr != nil {
			return
		}
		// Shims point at the command, as --x-shims makes them. fps-both
		// also exists in the "sandbox" (sbin).
		// flatpark-spawn and host-spawn: the command's own links, as
		// deploy.Sync puts them in every shim directory.
		for _, n := range []string{"fps-hostonly", "fps-both", "flatpark-spawn", "host-spawn"} {
			if buildErr = os.Symlink(w.helper, filepath.Join(w.shims, n)); buildErr != nil {
				return
			}
		}
		if buildErr = os.WriteFile(filepath.Join(w.sbin, "fps-both"), []byte("#!/bin/sh\necho \"local: fps-both $*\"\n"), 0o755); buildErr != nil {
			return
		}
		// The tests written before 0.3 run at level full (0.2).
		buildErr = os.WriteFile(filepath.Join(w.cache, "policy"), []byte("gen 1\nlevel full\n"), 0o600)
		built = w
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return built
}

// buildLib generates names.h into gen and builds the library from src
// into lib, with the Makefile's flags. The library finds the command by
// its own path: lib's directory's sibling bin/.
func buildLib(cc string, vars map[string]string, src, gen, lib string) error {
	env := os.Environ()
	for k, v := range vars {
		env = append(env, k+"="+v)
	}
	cmd := exec.Command("sh", filepath.Join(repo, "scripts", "gen-names.sh"), "c")
	cmd.Env = env
	h, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("gen-names.sh: %v", err)
	}
	if err := os.MkdirAll(gen, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(gen, "names.h"), h, 0o644); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(lib), 0o755); err != nil {
		return err
	}
	return run(gen, cc, "-std=c11", "-O2", "-fPIC", "-Wall", "-Wextra", "-Werror", "-fvisibility=hidden",
		"-D_FORTIFY_SOURCE=2", "-I"+gen, "-I"+src, "-shared", "-Wl,-z,relro,-z,now", "-Wl,--as-needed",
		"-o", lib, filepath.Join(src, "preload.c"), filepath.Join(src, "route.c"))
}

func TestMain(m *testing.M) {
	code := m.Run()
	if os.Getenv("FPS_KEEP") != "" {
		fmt.Println("kept", built.dir)
		os.Exit(code)
	}
	if built.dir != "" {
		os.RemoveAll(built.dir)
	}
	os.Exit(code)
}

// env: our library preloaded and enabled, PATH as given, the cache (and
// its policy file, level full) in w.cache.
func (w world) env(path string, extra ...string) []string {
	e := []string{"PATH=" + path, "HOME=" + w.dir, "LC_ALL=C", "LD_PRELOAD=" + w.lib, "FLATPARK_SPAWN_ENABLE=1",
		"FLATPARK_SPAWN_CACHE=" + w.cache}
	return append(e, extra...)
}

// policyDir is a cache directory of its own with a policy file of text
// ("" for no file).
func policyDir(t *testing.T, text string) string {
	t.Helper()
	dir := t.TempDir()
	if text != "" {
		if err := os.WriteFile(filepath.Join(dir, "policy"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestPolicyLevels: the library decides by the policy file's level and
// lists (README, Levels): at explicit and off, and without a policy file,
// it routes nothing (a shim aside); listed only what forward names;
// fallback the sandbox's own command first.
func TestPolicyLevels(t *testing.T) {
	w := setup(t)
	// Without the shim directory in PATH: a name not routed would find
	// the shim (and the shim mode decide), which TestShims covers.
	path := w.sbin + ":/usr/bin:/bin"
	const enoent = "ENOENT"
	for _, tc := range []struct {
		name, policy string
		mode, prog   string
		args         []string
		want         string
	}{
		{"no policy file: explicit", "", "spawnp", "fps-hostonly", nil, enoent},
		{"off", "level off\n", "execvp", "fps-hostonly", nil, enoent},
		{"off: not even a shim", "level off\n", "execve", filepath.Join(w.shims, "fps-hostonly"), nil, "shim: fps-hostonly "},
		{"explicit", "level explicit\nforward fps-hostonly\n", "spawnp", "fps-hostonly", nil, enoent},
		{"explicit: a shim by its path", "level explicit\n", "execve", filepath.Join(w.shims, "fps-hostonly"), nil, "host: fps-hostonly argc=0"},
		{"listed, not under forward", "level listed\nforward git\n", "spawnp", "fps-hostonly", nil, enoent},
		{"listed, under forward (fork, then execve of the name)", "level listed\nforward fps-hostonly\n", "fork", "fps-hostonly", nil, "host: fps-hostonly argc=0"},
		{"listed, under forward (execvp)", "level listed\nforward fps-hostonly\n", "execvp", "fps-hostonly", []string{"x"}, "host: fps-hostonly argc=1"},
		{"listed, local wins", "level listed\nforward fps-hostonly\nlocal fps-hostonly\n", "execvp", "fps-hostonly", nil, enoent},
		{"fallback: the sandbox has it", "level fallback\n", "spawnp", "fps-both", nil, "local: fps-both "},
		{"fallback: the sandbox lacks it", "level fallback\n", "spawnp", "fps-hostonly", nil, "host: fps-hostonly argc=0"},
		{"fallback: under forward", "level fallback\nforward fps-both\n", "spawnp", "fps-both", nil, "host: fps-both argc=0"},
		{"full", "level full\n", "spawnp", "fps-both", nil, "host: fps-both argc=0"},
		{"full, local", "level full\nlocal fps-both\n", "spawnp", "fps-both", nil, "local: fps-both "},
		{"an unknown level: explicit", "level everything\n", "spawnp", "fps-hostonly", nil, enoent},
		{"too large: explicit", "level full\n" + strings.Repeat("local x\n", 2100), "spawnp", "fps-hostonly", nil, enoent},
		// Longer than the library's cached copy (1 KiB), within the limit:
		// read from the file each time, the same decisions.
		{"a long policy", "level listed\n" + strings.Repeat("forward fps-other\n", 300) + "forward fps-hostonly\n",
			"spawnp", "fps-hostonly", nil, "host: fps-hostonly argc=0"},
		{"a long policy, not under forward", "level listed\n" + strings.Repeat("forward fps-other\n", 300),
			"spawnp", "fps-hostonly", nil, enoent},
	} {
		// The shim directory only for the cases that name a shim by its
		// path: the constructor puts an existing one first in PATH.
		shims := filepath.Join(w.dir, "no-shims")
		if strings.HasPrefix(tc.prog, w.shims+"/") {
			shims = w.shims
		}
		env := w.env(path, "FLATPARK_SPAWN_SHIMS="+shims)
		env[len(env)-2] = "FLATPARK_SPAWN_CACHE=" + policyDir(t, tc.policy)
		out, errs, code := w.start(t, env, tc.mode, append([]string{tc.prog}, tc.args...)...)
		if tc.want == enoent {
			// fork: exec-probe's child exits 111 without a message.
			if code != 111 || out != "" || (tc.mode != "fork" && !strings.Contains(errs, "No such file or directory")) {
				t.Errorf("%s: want ENOENT, got exit %d %q %q", tc.name, code, out, errs)
			}
			continue
		}
		if out != tc.want+"\n" || code != 0 {
			t.Errorf("%s: got exit %d %q (stderr %q), want %q", tc.name, code, out, errs, tc.want)
		}
	}
}

// TestPolicyReread: a new policy file (renamed over the old one, as the
// command writes it) takes effect at the next exec of the same process; the
// one before it came from the library's copy (or, for a policy longer than
// that copy, from the file again).
func TestPolicyReread(t *testing.T) {
	w := setup(t)
	pad := strings.Repeat("local fps-other\n", 100) // beyond the cached 1 KiB
	for _, tc := range []struct{ name, first, next string }{
		{"short", "gen 1\nlevel full\n", "gen 2\nlevel fallback\n"},
		{"long to short", "gen 1\nlevel full\n" + pad, "gen 2\nlevel fallback\n"},
		{"short to long", "gen 1\nlevel full\n", "gen 2\nlevel fallback\n" + pad},
	} {
		dir := policyDir(t, tc.first)
		next := filepath.Join(dir, "next")
		if err := os.WriteFile(next, []byte(tc.next), 0o600); err != nil {
			t.Fatal(err)
		}
		env := w.env(w.sbin + ":/usr/bin:/bin")
		env[len(env)-1] = "FLATPARK_SPAWN_CACHE=" + dir
		out, errs, code := w.start(t, env, "repolicy", next, "fps-both")
		if want := "host: fps-both argc=0\nhost: fps-both argc=0\nlocal: fps-both \n"; out != want || code != 0 {
			t.Errorf("%s: got exit %d %q (stderr %q), want %q", tc.name, code, out, errs, want)
		}
	}
}

// TestShimDirCommandNames: the links flatpark-spawn and host-spawn in the
// shim directory are run as they are, also where the host has those
// names: the command's command line, never forwarded as a shim.
func TestShimDirCommandNames(t *testing.T) {
	w := setup(t)
	env := w.env(w.shims+":"+w.sbin+":/usr/bin:/bin", "FLATPARK_SPAWN_SHIMS="+w.shims)
	for _, mode := range []string{"execvp", "spawnp"} {
		// The fake command, run as flatpark-spawn with --version, exits 2
		// without a word; forwarded it would print "host: ...".
		out, errs, code := w.start(t, env, mode, "flatpark-spawn", "--version")
		if out != "" || code != 2 {
			t.Errorf("%s flatpark-spawn: exit %d %q (stderr %q), want the link run as it is (exit 2, no output)", mode, code, out, errs)
		}
		out, errs, code = w.start(t, env, mode, "host-spawn", "true")
		if out != "shim: host-spawn true\n" || code != 0 {
			t.Errorf("%s host-spawn: exit %d %q (stderr %q), want the link run as it is", mode, code, out, errs)
		}
	}
}

// constructorEnv runs env(1) with the library preloaded and env, and
// returns the environment it printed (what the constructor left).
func (w world) constructorEnv(t *testing.T, env []string) map[string]string {
	t.Helper()
	cmd := exec.Command("/usr/bin/env")
	cmd.Env = append([]string{"LD_PRELOAD=" + w.lib}, env...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, l := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			m[k] = v
		}
	}
	return m
}

// TestConstructor: what the constructor sets up (README, Shims and
// Shells): the shim directory first in PATH, the automatic shims by
// level, <payload>/share in XDG_DATA_DIRS,
// bash's handler naming the command by the library's own path; only with
// FLATPARK_SPAWN_ENABLE=1, and each only once.
func TestConstructor(t *testing.T) {
	w := setup(t)
	const bashFunc = "BASH_FUNC_command_not_found_handle%%"
	share := w.mount + "/share"
	handler := "() { " + w.helper + ` --x-shell "${0##*/}" "$@"; }`
	cache := func(level string) string {
		dir := policyDir(t, "gen 1\nlevel "+level+"\n")
		if err := os.Mkdir(filepath.Join(dir, "auto-"+filepath.Base(w.mount)), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	auto := func(dir string) string { return filepath.Join(dir, "auto-"+filepath.Base(w.mount)) }
	full, fallback, listed := cache("full"), cache("fallback"), cache("listed")
	for _, tc := range []struct {
		name string
		env  []string
		want map[string]string // "" for absent
	}{
		{"enabled", []string{"FLATPARK_SPAWN_ENABLE=1", "PATH=/usr/bin:/bin", "FLATPARK_SPAWN_SHIMS=" + w.shims, "XDG_DATA_DIRS=/app/share:/usr/share"},
			map[string]string{"PATH": w.shims + ":/usr/bin:/bin", "XDG_DATA_DIRS": "/app/share:/usr/share:" + share, bashFunc: handler}},
		{"already done (a child)", []string{"FLATPARK_SPAWN_ENABLE=1", "PATH=/x:" + w.shims + ":/bin", "FLATPARK_SPAWN_SHIMS=" + w.shims,
			"XDG_DATA_DIRS=" + share + ":/usr/share", bashFunc + "=() { mine; }"},
			map[string]string{"PATH": "/x:" + w.shims + ":/bin", "XDG_DATA_DIRS": share + ":/usr/share", bashFunc: "() { mine; }"}},
		{"no shim directory on disk, no XDG_DATA_DIRS", []string{"FLATPARK_SPAWN_ENABLE=1", "PATH=/bin", "FLATPARK_SPAWN_SHIMS=" + w.dir + "/none"},
			map[string]string{"PATH": "/bin", "XDG_DATA_DIRS": "/usr/local/share:/usr/share:" + share, bashFunc: handler}},
		{"not enabled", []string{"PATH=/bin", "FLATPARK_SPAWN_SHIMS=" + w.shims, "XDG_DATA_DIRS=/usr/share"},
			map[string]string{"PATH": "/bin", "XDG_DATA_DIRS": "/usr/share", bashFunc: ""}},
		{"full: automatic shims last, the app's shims first", []string{"FLATPARK_SPAWN_ENABLE=1", "PATH=/usr/bin", "FLATPARK_SPAWN_SHIMS=" + w.shims,
			"FLATPARK_SPAWN_CACHE=" + full},
			map[string]string{"PATH": w.shims + ":/usr/bin:" + auto(full)}},
		{"full, no shim directory: automatic shims last", []string{"FLATPARK_SPAWN_ENABLE=1", "PATH=/usr/bin", "FLATPARK_SPAWN_CACHE=" + full},
			map[string]string{"PATH": "/usr/bin:" + auto(full)}},
		{"fallback: automatic shims last", []string{"FLATPARK_SPAWN_ENABLE=1", "PATH=/usr/bin:/bin", "FLATPARK_SPAWN_SHIMS=" + w.shims,
			"FLATPARK_SPAWN_CACHE=" + fallback},
			map[string]string{"PATH": w.shims + ":/usr/bin:/bin:" + auto(fallback)}},
		{"listed: no automatic shims", []string{"FLATPARK_SPAWN_ENABLE=1", "PATH=/usr/bin", "FLATPARK_SPAWN_CACHE=" + listed},
			map[string]string{"PATH": "/usr/bin"}},
		{"fallback, already in PATH", []string{"FLATPARK_SPAWN_ENABLE=1", "PATH=" + auto(fallback) + ":/usr/bin", "FLATPARK_SPAWN_CACHE=" + fallback},
			map[string]string{"PATH": auto(fallback) + ":/usr/bin"}},
		{"below a shim's local fallback: no shims back in PATH", []string{"FLATPARK_SPAWN_ENABLE=1", "PATH=/usr/bin", "FLATPARK_SPAWN_SHIMS=" + w.shims,
			"FLATPARK_SPAWN_CACHE=" + full, "FLATPARK_SPAWN_SHIM_DEPTH=1", "XDG_DATA_DIRS=/usr/share"},
			map[string]string{"PATH": "/usr/bin", "XDG_DATA_DIRS": "/usr/share:" + share}},
	} {
		got := w.constructorEnv(t, tc.env)
		for k, want := range tc.want {
			if got[k] != want {
				t.Errorf("%s: %s=%q, want %q", tc.name, k, got[k], want)
			}
		}
	}
}

// TestConstructorBash: bash builds its variables from main's environment
// array, not from environ: the constructor's changes reach it (and what it
// runs) only through update_original.
func TestConstructorBash(t *testing.T) {
	w := setup(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := policyDir(t, "gen 1\nlevel full\n")
	auto := filepath.Join(dir, "auto-"+filepath.Base(w.mount))
	if err := os.Mkdir(auto, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "-c", `echo "$PATH|$XDG_DATA_DIRS"; /usr/bin/env | grep ^PATH=`)
	cmd.Env = []string{"LD_PRELOAD=" + w.lib, "FLATPARK_SPAWN_ENABLE=1", "FLATPARK_SPAWN_SHIMS=" + w.shims,
		"FLATPARK_SPAWN_CACHE=" + dir, "PATH=/usr/bin:/bin", "XDG_DATA_DIRS=/usr/share"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	path := w.shims + ":/usr/bin:/bin:" + auto
	want := path + "|/usr/share:" + w.mount + "/share\nPATH=" + path + "\n"
	if string(out) != want {
		t.Errorf("bash sees\n%s\nwant\n%s", out, want)
	}
}

// TestRelocated: the library finds the command next to wherever it was
// loaded from: a copy in another payload directory forwards to that
// payload's command.
func TestRelocated(t *testing.T) {
	w := setup(t)
	other := filepath.Join(t.TempDir(), "0.9.9")
	for _, d := range []string{"lib", "bin"} {
		if err := os.MkdirAll(filepath.Join(other, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	lib, err := os.ReadFile(w.lib)
	if err != nil {
		t.Fatal(err)
	}
	otherLib := filepath.Join(other, "lib", filepath.Base(w.lib))
	if err := os.WriteFile(otherLib, lib, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := strings.Replace(fakeHost, `echo "host: $t argc=$#"`, `echo "relocated: $t argc=$#"`, 1)
	if err := os.WriteFile(filepath.Join(other, "bin", "flatpark-spawn"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	env := w.env("/usr/bin:/bin")
	env[3] = "LD_PRELOAD=" + otherLib
	out, errs, code := w.start(t, env, "spawnp", "fps-hostonly")
	if out != "relocated: fps-hostonly argc=0\n" || code != 0 {
		t.Errorf("got exit %d %q (stderr %q)", code, out, errs)
	}
	// A payload path too long for the library's buffer: nothing routed.
	long := filepath.Join(t.TempDir(), strings.Repeat("x", 250), strings.Repeat("y", 250), strings.Repeat("z", 250), strings.Repeat("w", 250))
	if err := os.MkdirAll(filepath.Join(long, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	longLib := filepath.Join(long, "lib", filepath.Base(w.lib))
	if err := os.WriteFile(longLib, lib, 0o755); err != nil {
		t.Fatal(err)
	}
	env[3] = "LD_PRELOAD=" + longLib
	out, errs, code = w.start(t, env, "spawnp", "fps-hostonly")
	if code != 111 || out != "" || !strings.Contains(errs, "No such file or directory") {
		t.Errorf("too long: exit %d %q %q, want ENOENT", code, out, errs)
	}
}

// TestNoBssOnlyPages: the library's zero-initialised data fits in the page
// its initialised data ends in. A page of .bss alone makes the dynamic
// loader map an anonymous region in every process the library is loaded in
// (one more mmap, and its teardown at exit): with a 16 KiB static policy
// copy that measured 10-20 us more per exec inside the sandbox.
func TestNoBssOnlyPages(t *testing.T) {
	w := setup(t)
	f, err := elf.Open(w.lib)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type != elf.PT_LOAD || p.Flags&elf.PF_W == 0 {
			continue
		}
		page := uint64(os.Getpagesize())
		fileEnd := (p.Vaddr + p.Filesz + page - 1) / page
		memEnd := (p.Vaddr + p.Memsz + page - 1) / page
		t.Logf("RW segment: vaddr %#x, file %#x, memory %#x bytes", p.Vaddr, p.Filesz, p.Memsz)
		if memEnd > fileEnd {
			t.Errorf(".bss needs %d page(s) of its own (file part ends at %#x, memory at %#x)",
				memEnd-fileEnd, p.Vaddr+p.Filesz, p.Vaddr+p.Memsz)
		}
	}
}

func (w world) start(t *testing.T, env []string, mode string, child ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(w.launch, append([]string{mode}, child...)...)
	cmd.Env = env
	// Not w.dir: a working directory under /tmp is sandbox-private and
	// would keep a command the sandbox has local.
	cmd.Dir = "/"
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

var modes = []string{"execve", "execv", "execvp", "execvpe", "execl", "execle", "execlp", "spawn", "spawnp", "fork"}

// TestForwardsEveryEntry: a name only the host has is forwarded from every
// hooked entry point, including the child of a fork taken while another
// thread holds the allocator busy (the allocator-free exec path).
func TestForwardsEveryEntry(t *testing.T) {
	w := setup(t)
	for _, mode := range modes {
		out, errs, code := w.start(t, w.env("/usr/bin:/bin"), mode, "fps-hostonly")
		if want := "host: fps-hostonly argc=0\n"; out != want || code != 0 {
			t.Errorf("%s: got exit %d %q (stderr: %s), want %q", mode, code, out, errs, want)
		}
	}
}

// TestLargeArgsAndEnvironment: beyond the stack budget the forwarding
// arrays come from mmap; the result is the same.
func TestLargeArgsAndEnvironment(t *testing.T) {
	w := setup(t)
	extra := make([]string, 10000)
	for i := range extra {
		extra[i] = fmt.Sprintf("FPS_FILL_%d=%s", i, strings.Repeat("x", 20))
	}
	args := make([]string, 9000)
	for i := range args {
		args[i] = "a"
	}
	for _, mode := range []string{"execve", "spawn", "fork"} {
		out, errs, code := w.start(t, w.env("/usr/bin:/bin", extra...), mode, append([]string{"fps-hostonly"}, args...)...)
		if want := fmt.Sprintf("host: fps-hostonly argc=%d\n", len(args)); out != want || code != 0 {
			t.Errorf("%s: got exit %d %.300q (stderr: %.300s), want %q", mode, code, out, errs, want)
		}
	}
}

// TestShims: an exec of a file in the shim directory (FLATPARK_SPAWN_SHIMS)
// is routed as the bare name, without running the shim; a shim does not
// count as the sandbox having the command. Where the route is local, the
// shim runs (its shim mode finds the sandbox's copy).
func TestShims(t *testing.T) {
	w := setup(t)
	path := w.shims + ":" + w.sbin + ":/usr/bin:/bin"
	env := w.env(path, "FLATPARK_SPAWN_SHIMS="+w.shims)
	shim := filepath.Join(w.shims, "fps-hostonly")
	localEnv := append([]string(nil), env...)
	for k, e := range localEnv {
		if strings.HasPrefix(e, "FLATPARK_SPAWN_CACHE=") {
			localEnv[k] = "FLATPARK_SPAWN_CACHE=" + policyDir(t, "gen 1\nlevel full\nlocal fps-hostonly\n")
		}
	}
	for _, tc := range []struct {
		name  string
		env   []string
		mode  string
		child []string
		want  string
	}{
		{"execvp finds the shim first", env, "execvp", []string{"fps-hostonly"}, "host: fps-hostonly argc=0"},
		{"explicit path into the shim directory (findNvim)", env, "execve", []string{shim, "--version"}, "host: fps-hostonly argc=1"},
		{"explicit path, posix_spawn", env, "spawn", []string{shim}, "host: fps-hostonly argc=0"},
		{"explicit path, fork in a threaded process", env, "fork", []string{shim}, "host: fps-hostonly argc=0"},
		{"a shim is not the sandbox's own copy: private argument, host only", env, "execvp",
			[]string{"fps-hostonly", "/app/x"}, "host: fps-hostonly argc=1"},
		{"private argument, the sandbox has it: local, through the shim", env, "execvp",
			[]string{"fps-both", "/app/x"}, "shim: fps-both /app/x"},
		{"the policy's local: local, through the shim", localEnv,
			"execvp", []string{"fps-hostonly"}, "shim: fps-hostonly "},
		{"without FLATPARK_SPAWN_SHIMS a shim is an ordinary file", w.env(path), "execve", []string{shim, "x"}, "shim: fps-hostonly x"},
	} {
		out, errs, code := w.start(t, tc.env, tc.mode, tc.child...)
		if out != tc.want+"\n" || code != 0 {
			t.Errorf("%s: got exit %d %q (stderr: %s), want %q", tc.name, code, out, errs, tc.want)
		}
	}
}

// TestNoHeapOrStdioImports guards the async-signal-safety of the exec path
// (README, The exec path): the library must not import the allocator, stdio, getenv or
// the file actions that copy paths. What is left and not async-signal-safe
// is listed with where it runs.
func TestNoHeapOrStdioImports(t *testing.T) {
	w := setup(t)
	f, err := elf.Open(w.lib)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	syms, err := f.ImportedSymbols()
	if err != nil {
		t.Fatal(err)
	}
	forbidden := regexp.MustCompile(`^(malloc|calloc|realloc|reallocarray|free|strdup|strndup|asprintf|` +
		`.*printf.*|getenv|secure_getenv|opendir|getcwd|posix_spawn_file_actions_addopen|qsort|` +
		`fopen|fclose|fgets|fputs|fwrite|perror|strerror)$`)
	allowed := map[string]string{
		"dlsym":                            "constructor (resolve); afterwards only when a pointer is still NULL",
		"setenv":                           "constructor only",
		"dladdr":                           "constructor only (find_helper: the library's own path)",
		"realpath":                         "constructor only, for a relative LD_PRELOAD entry",
		"__register_atfork":                "constructor only (pthread_atfork: the scratch block's claim after fork)",
		"posix_spawn_file_actions_init":    "socket delegation, not on the exec path",
		"posix_spawn_file_actions_adddup2": "socket delegation, not on the exec path",
		"posix_spawn_file_actions_destroy": "socket delegation, not on the exec path",
	}
	for _, s := range syms {
		if forbidden.MatchString(s.Name) {
			t.Errorf("imports %s", s.Name)
		} else if why, ok := allowed[s.Name]; ok {
			t.Logf("imports %s: %s", s.Name, why)
		}
	}
}

// levelPolicies: no policy file, and a policy at every level.
var levelPolicies = []struct{ name, text string }{
	{"no policy file", ""},
	{"off", "level off\n"},
	{"explicit", "level explicit\n"},
	{"listed", "level listed\nforward fps-hostonly\n"},
	{"fallback", "level fallback\n"},
	{"full", "level full\n"},
}

// smallStackCases: what TestSmallStacks runs on each small stack. execve0
// is execve(FILE, [ARGV0, ...]): with the bare name as argv[0] the file is
// a PATH candidate, routed as the name (looked up where the level says so).
var smallStackCases = []struct {
	how, size string
	args      []string
}{
	{"sig", "16384", []string{"execve", "/bin/true"}},
	{"sig", "16384", []string{"execve0", "/bin/true", "true"}},
	{"sig", "16384", []string{"execvp", "true"}},
	{"sig", "16384", []string{"execl", "/bin/true"}},
	{"sigfork", "16384", []string{"execve0", "/bin/true", "true"}},
	{"thread", "32768", []string{"execve0", "/bin/true", "true"}},
	{"thread", "32768", []string{"execvp", "true"}},
	{"thread", "32768", []string{"spawnp", "true"}},
}

// TestSmallStacks: an exec in a signal handler on a small sigaltstack (a
// crash handler: Crashpad, Breakpad), from a fork of that handler, and in
// a thread with a small stack, each with inaccessible memory right below
// the stack, at every level. Before 0.3.1 every enabled hook took some 45
// KiB of stack first and died with SIGSEGV here (REVIEW-0.3, critical 1).
// Where pthread takes no stack that small (aarch64: PTHREAD_STACK_MIN is
// 128 KiB), the thread's stack is that minimum with all but its top SIZE
// bytes inaccessible (launch.c), so the exec still has SIZE bytes.
func TestSmallStacks(t *testing.T) {
	w := setup(t)
	for _, lv := range levelPolicies {
		env := w.env("/usr/bin:/bin", "FLATPARK_SPAWN_SHIMS="+w.shims)
		env[5] = "FLATPARK_SPAWN_CACHE=" + policyDir(t, lv.text)
		for _, tc := range smallStackCases {
			out, errs, code := w.start(t, env, tc.how, append([]string{tc.size}, tc.args...)...)
			if code != 0 || out != "" {
				t.Errorf("%s: %s %s %v: exit %d %q (stderr %q)", lv.name, tc.how, tc.size, tc.args, code, out, errs)
			}
		}
		// A name nobody has: the exec fails and the handler returns, which
		// shows how much of the stack the whole call wrote (the kernel's
		// signal frame and libc included).
		for _, how := range []string{"sig", "thread"} {
			_, errs, code := w.start(t, env, how, "16384", "execvp", "fps-nowhere")
			if code != 111 || !strings.HasPrefix(errs, "stack used: ") {
				t.Errorf("%s: %s, a failing exec: exit %d %q", lv.name, how, code, errs)
			}
			t.Logf("%s, %s: execvp of a name nobody has: %s", lv.name, how, strings.TrimSpace(errs))
		}
	}
}

// stackLimit bounds the stack the library's own code may use on any path
// from an exported hook (or the constructor): the frames of the deepest
// call chain added up, as gcc's -fstack-usage counts them (return address
// included). What libc's functions take below that (stat, posix_spawn's
// parent side) is not in it; TestSmallStacks runs the whole on a 16 KiB
// sigaltstack, kernel signal frame included. README, The exec path.
const stackLimit = 2048

// ciNode is a function in gcc's -fcallgraph-info output.
type ciNode struct {
	title, name, file string
	bytes             int
	defined, dynamic  bool
}

var (
	ciNodeRe = regexp.MustCompile(`^node: \{ title: "([^"]*)" label: "([^"]*)"`)
	ciEdgeRe = regexp.MustCompile(`^edge: \{ sourcename: "([^"]*)" targetname: "([^"]*)"`)
	ciSizeRe = regexp.MustCompile(`^(\d+) bytes \((static|dynamic[^)]*)\)$`)
)

// readCallGraph adds a .ci file (VCG) to nodes and edges.
func readCallGraph(file string, nodes map[string]*ciNode, edges map[string][]string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if m := ciNodeRe.FindStringSubmatch(line); m != nil {
			lines := strings.Split(m[2], `\n`)
			n := &ciNode{title: m[1], name: lines[0]}
			if len(lines) > 1 {
				n.file = filepath.Base(strings.SplitN(lines[1], ":", 2)[0])
			}
			for _, l := range lines {
				if s := ciSizeRe.FindStringSubmatch(l); s != nil {
					n.defined = true
					fmt.Sscan(s[1], &n.bytes)
					// "dynamic,bounded": arguments pushed for a call
					// (spawn_routed's eight); gcc's figure is the bound.
					n.dynamic = s[2] == "dynamic"
				}
			}
			if old, ok := nodes[n.title]; !ok || !old.defined {
				nodes[n.title] = n
			}
		} else if m := ciEdgeRe.FindStringSubmatch(line); m != nil {
			edges[m[1]] = append(edges[m[1]], m[2])
		}
	}
	return nil
}

// TestStackBound: the library's code keeps under stackLimit bytes of stack
// on every path, with no variable-length array or alloca (gcc cannot size
// those). Indirect calls: route.c's go to the two callbacks preload.c puts
// in the context (local_exists, host_lookup); preload.c's only to libc
// through the real_* pointers (launch calls its two ways directly so that
// this holds).
func TestStackBound(t *testing.T) {
	w := setup(t)
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no cc")
	}
	src, gen, out := filepath.Join(w.dir, "src"), filepath.Join(w.dir, "gen"), t.TempDir()
	nodes, edges := map[string]*ciNode{}, map[string][]string{}
	for _, f := range []string{"preload.c", "route.c"} {
		obj := filepath.Join(out, strings.TrimSuffix(f, ".c")+".o")
		args := []string{"-std=c11", "-O2", "-fPIC", "-Wall", "-Wextra", "-Werror", "-fvisibility=hidden",
			"-D_FORTIFY_SOURCE=2", "-I" + gen, "-I" + src, "-fstack-usage", "-fcallgraph-info=su",
			"-c", "-o", obj, filepath.Join(src, f)}
		if err := run(out, cc, args...); err != nil {
			t.Fatal(err)
		}
		if err := readCallGraph(strings.TrimSuffix(obj, ".o")+".ci", nodes, edges); err != nil {
			t.Fatal(err)
		}
	}
	// The targets of route.c's indirect calls, by name (gcc may have made
	// clones: lookup_on_host.part.0).
	var callbacks []string
	for title, n := range nodes {
		base := strings.SplitN(n.name, ".", 2)[0]
		if n.defined && (base == "fps_path_has" || base == "lookup_on_host") {
			callbacks = append(callbacks, title)
		}
	}
	if len(callbacks) < 2 {
		t.Fatalf("callbacks not found in the call graph: %v", callbacks)
	}
	const (
		unvisited = iota
		visiting
		done
	)
	state, depth, next := map[string]int{}, map[string]int{}, map[string]string{}
	var visit func(string) int
	visit = func(title string) int {
		n := nodes[title]
		if n == nil || !n.defined {
			return 0 // libc, or the indirect-call placeholder (resolved below)
		}
		switch state[title] {
		case visiting:
			t.Errorf("recursion through %s: its stack has no bound", title)
			return 0
		case done:
			return depth[title]
		}
		state[title] = visiting
		if n.dynamic {
			t.Errorf("%s (%s) has a variable-size frame (a VLA or alloca)", n.name, n.file)
		}
		best, via := 0, ""
		for _, to := range edges[title] {
			targets := []string{to}
			if to == "__indirect_call" {
				targets = nil
				if n.file == "route.c" {
					targets = callbacks
				}
			}
			for _, c := range targets {
				if d := visit(c); d > best {
					best, via = d, c
				}
			}
		}
		state[title], depth[title], next[title] = done, n.bytes+best, via
		return n.bytes + best
	}
	// The constructor and what only it calls run once per process, on
	// the main thread's stack, before main: bounded by constructorLimit
	// instead, and never reached from a hook.
	ctorOnly := func(title string) bool {
		return constructorOnly[strings.SplitN(nodes[title].name, ".", 2)[0]]
	}
	worst, from := 0, ""
	for title, n := range nodes {
		if !n.defined {
			continue
		}
		if ctorOnly(title) {
			if d := visit(title); d > constructorLimit {
				t.Errorf("the constructor's %s may use %d bytes of stack, more than %d", n.name, d, constructorLimit)
			}
			continue
		}
		for _, to := range edges[title] {
			if m := nodes[to]; m != nil && m.defined && ctorOnly(to) {
				t.Errorf("%s calls %s, which is meant for the constructor only", n.name, m.name)
			}
		}
		if d := visit(title); d > worst {
			worst, from = d, title
		}
	}
	var chain []string
	for c := from; c != ""; c = next[c] {
		chain = append(chain, fmt.Sprintf("%s %d", nodes[c].name, nodes[c].bytes))
	}
	t.Logf("deepest chain: %d bytes: %s", worst, strings.Join(chain, " -> "))
	for _, hook := range []string{"execve", "execvp", "execl", "posix_spawnp", "socket"} {
		t.Logf("from %s: %d bytes", hook, depth[hook])
	}
	if worst > stackLimit {
		t.Errorf("the library's code may use %d bytes of stack, more than %d: %s", worst, stackLimit, strings.Join(chain, " -> "))
	}
}

// constructorOnly are the functions only the constructor calls (TestStackBound).
var constructorOnly = map[string]bool{
	"init": true, "find_helper": true, "set_up_environment": true, "set_joined": true,
	"constructor_level": true, "auto_dir": true, "shell_word": true, "list_has": true, "is_dir": true,
	"update_original": true,
}

// constructorLimit bounds the constructor's stack: the main thread's, at
// process start (8 MiB by default; 64 KiB leaves room for any ulimit -s).
const constructorLimit = 64 << 10

var (
	realOnce sync.Once
	realLib  string
	realBin  string
	realErr  error
)

// realCommand: the library next to the real flatpark-spawn command
// (go build ./cmd/flatpark-spawn), in a payload directory of their own.
func realCommand(t *testing.T, w world) (lib, bin string) {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no cc")
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go")
	}
	vars := readNames(t)
	realOnce.Do(func() {
		mount := filepath.Join(w.dir, "real-mnt")
		realBin = filepath.Join(mount, "bin", vars["NAME"])
		realLib = filepath.Join(mount, "lib", vars["LIB"])
		cmd := exec.Command(goTool, "build", "-o", realBin, "./cmd/"+vars["NAME"])
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			realErr = fmt.Errorf("go build: %v\n%s", err, out)
			return
		}
		realErr = buildLib(cc, vars, filepath.Join(w.dir, "src"), filepath.Join(w.dir, "real-gen"), realLib)
	})
	if realErr != nil {
		t.Fatal(realErr)
	}
	return realLib, realBin
}

// silentBus is a session bus that accepts connections and never answers
// (a hung xdg-dbus-proxy or session helper); the variable pointing at it.
func silentBus(t *testing.T) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "bus")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	})
	return "DBUS_SESSION_BUS_ADDRESS=unix:path=" + sock
}

// running lists the processes whose executable is exe.
func running(exe string) []string {
	var pids []string
	dirs, _ := os.ReadDir("/proc")
	for _, d := range dirs {
		if l, err := os.Readlink(filepath.Join("/proc", d.Name(), "exe")); err == nil && l == exe {
			pids = append(pids, d.Name())
		}
	}
	return pids
}

// TestHostDoesNotAnswer: an exec whose name has to be looked up returns
// within a bound and runs locally (here: ENOENT) when the host does not
// answer, and leaves no command behind (REVIEW-0.3, critical 2). Before
// 0.3.1 it waited forever.
func TestHostDoesNotAnswer(t *testing.T) {
	w := setup(t)
	answer := time.Duration(answerTimeoutMS(t)) * time.Millisecond
	helperWait := time.Duration(helperWaitMS(t)) * time.Millisecond
	t.Run("a bus that never answers: the command gives up", func(t *testing.T) {
		t.Parallel()
		lib, bin := realCommand(t, w)
		env := []string{"PATH=/usr/bin:/bin", "HOME=" + w.dir, "LC_ALL=C", "LD_PRELOAD=" + lib,
			"FLATPARK_SPAWN_ENABLE=1", "FLATPARK_SPAWN_CACHE=" + policyDir(t, "level fallback\n"), silentBus(t)}
		start := time.Now()
		out, errs, code := w.start(t, env, "execvp", "fps-nowhere")
		took := time.Since(start)
		if code != 111 || out != "" || !strings.Contains(errs, "No such file or directory") {
			t.Errorf("exit %d %q %q, want ENOENT", code, out, errs)
		}
		if took < answer-time.Second || took > answer+2*time.Second {
			t.Errorf("took %v, want about %v", took, answer)
		}
		if left := running(bin); len(left) > 0 {
			t.Errorf("the command is still running: %v", left)
		}
	})
	t.Run("a command that does not give up: killed", func(t *testing.T) {
		t.Parallel()
		log := filepath.Join(t.TempDir(), "log")
		env := w.env("/usr/bin:/bin", "FPS_TEST_LOG="+log)
		env[5] = "FLATPARK_SPAWN_CACHE=" + policyDir(t, "level fallback\n")
		start := time.Now()
		out, errs, code := w.start(t, env, "execvp", "fps-hang")
		took := time.Since(start)
		if code != 111 || out != "" || !strings.Contains(errs, "No such file or directory") {
			t.Errorf("exit %d %q %q, want ENOENT", code, out, errs)
		}
		if took < helperWait-time.Second || took > helperWait+2*time.Second {
			t.Errorf("took %v, want about %v", took, helperWait)
		}
		pid, err := os.ReadFile(log + ".pid")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join("/proc", strings.TrimSpace(string(pid)))); err == nil {
			t.Errorf("the command (pid %s) is still there", strings.TrimSpace(string(pid)))
		}
	})
}

// TestNoLookupInSignalHandler: in a signal handler a name is not looked up
// on the host (posix_spawn and a wait of seconds have no place there): it
// runs as if the host did not answer. A vfork child does look it up
// (Python's subprocess execs there). README, The exec path.
func TestNoLookupInSignalHandler(t *testing.T) {
	w := setup(t)
	log := filepath.Join(t.TempDir(), "log")
	env := w.env("/usr/bin:/bin", "FPS_TEST_LOG="+log)
	env[5] = "FLATPARK_SPAWN_CACHE=" + policyDir(t, "level full\n")
	asked := func() bool {
		b, err := os.ReadFile(log)
		os.Remove(log)
		return err == nil && strings.Contains(string(b), "lookup fps-hostonly")
	}
	for _, mode := range []string{"execvp", "vfork"} {
		out, errs, code := w.start(t, env, mode, "fps-hostonly")
		if out != "host: fps-hostonly argc=0\n" || code != 0 || !asked() {
			t.Errorf("%s: exit %d %q %q, want it looked up and forwarded", mode, code, out, errs)
		}
	}
	for _, how := range []string{"sig", "sigfork"} {
		out, errs, code := w.start(t, env, how, "16384", "execvp", "fps-hostonly")
		if code != 111 || out != "" || asked() {
			t.Errorf("%s: exit %d %q %q, want it not looked up (ENOENT)", how, code, out, errs)
		}
	}
}

var defineRe = regexp.MustCompile(`(?m)^#define (FPS_[A-Z_]+) \(?([A-Z_0-9]+)(?: \+ (\d+))?\)?$`)

// routeDefine is a number #defined in preload/route.h: a literal, or
// another define plus a literal.
func routeDefine(t *testing.T, name string) int64 {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repo, "preload", "route.h"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range defineRe.FindAllStringSubmatch(string(b), -1) {
		if m[1] != name {
			continue
		}
		var v, add int64
		if _, err := fmt.Sscan(m[2], &v); err != nil {
			v = routeDefine(t, m[2])
		}
		if m[3] != "" {
			fmt.Sscan(m[3], &add)
		}
		return v + add
	}
	t.Fatalf("%s not in route.h", name)
	return 0
}

func answerTimeoutMS(t *testing.T) int64 { return routeDefine(t, "FPS_ANSWER_TIMEOUT_MS") }
func helperWaitMS(t *testing.T) int64    { return routeDefine(t, "FPS_HELPER_WAIT_MS") }

// TestPolicyRefresh: at the levels that route, a policy file older than
// FPS_POLICY_REFRESH is refreshed (the command's policy mode) before the
// exec is decided, so that a wider configuration arrives even where the
// old policy would not ask the host (REVIEW-0.3, important). Once for all
// processes (the first sets the mtime to now); not at explicit, not in a
// signal handler or a vfork child; a failed refresh is not retried at
// every exec.
func TestPolicyRefresh(t *testing.T) {
	w := setup(t)
	refresh := time.Duration(routeDefine(t, "FPS_POLICY_REFRESH")) * time.Second
	const host, enoent = "host: fps-hostonly argc=0\n", ""
	for _, tc := range []struct {
		name, policy, next string
		age                time.Duration
		start              []string
		want               string
		refreshed          bool
	}{
		{"listed, forward empty -> fallback", "level listed\n", "level fallback\n",
			refresh + time.Second, []string{"execvp", "fps-hostonly"}, host, true},
		{"listed -> forward fps-hostonly", "level listed\nforward git\n", "level listed\nforward git\nforward fps-hostonly\n",
			refresh + time.Second, []string{"spawnp", "fps-hostonly"}, host, true},
		{"fallback -> full (a name the sandbox has)", "level fallback\n", "level full\n",
			refresh + time.Second, []string{"spawnp", "fps-both"}, "host: fps-both argc=0\n", true},
		{"full, local -> not local", "level full\nlocal fps-both\n", "level full\n",
			refresh + time.Second, []string{"spawnp", "fps-both"}, "host: fps-both argc=0\n", true},
		{"a fresh policy: not refreshed", "level listed\n", "level fallback\n",
			refresh / 2, []string{"execvp", "fps-hostonly"}, enoent, false},
		{"explicit: not refreshed", "level explicit\n", "level fallback\n",
			refresh + time.Second, []string{"execvp", "fps-hostonly"}, enoent, false},
		{"in a signal handler: not refreshed", "level listed\n", "level fallback\n",
			refresh + time.Second, []string{"sig", "16384", "execvp", "fps-hostonly"}, enoent, false},
		{"in a vfork child: not refreshed", "level listed\n", "level fallback\n",
			refresh + time.Second, []string{"vfork", "fps-hostonly"}, enoent, false},
		{"the host does not answer: as it was", "level listed\n", "",
			refresh + time.Second, []string{"execvp", "fps-hostonly"}, enoent, true},
		// Another version's format: no policy (explicit, its level not
		// read), refreshed at any level; this version's answer then routes.
		{"a format this version does not know: refreshed, then routed", "format 9\nlevel full\n", "format 1\nlevel fallback\n",
			refresh + time.Second, []string{"execvp", "fps-hostonly"}, host, true},
		{"a format this version does not know, the host does not answer: explicit", "format 9\nlevel full\n", "",
			refresh + time.Second, []string{"spawnp", "fps-both"}, "local: fps-both \n", true},
	} {
		text := "gen 1\n" + tc.policy
		if strings.HasPrefix(tc.policy, "format ") {
			text = tc.policy[:strings.IndexByte(tc.policy, '\n')+1] + "gen 1\n" + tc.policy[strings.IndexByte(tc.policy, '\n')+1:]
		}
		dir := policyDir(t, text)
		old := time.Now().Add(-tc.age)
		if err := os.Chtimes(filepath.Join(dir, "policy"), old, old); err != nil {
			t.Fatal(err)
		}
		log := filepath.Join(t.TempDir(), "log")
		env := w.env(w.sbin+":/usr/bin:/bin", "FPS_TEST_LOG="+log)
		env[5] = "FLATPARK_SPAWN_CACHE=" + dir
		if tc.next != "" {
			next := filepath.Join(t.TempDir(), "next")
			if err := os.WriteFile(next, []byte("gen 2\n"+tc.next), 0o600); err != nil {
				t.Fatal(err)
			}
			env = append(env, "FPS_TEST_NEXT_POLICY="+next)
		}
		refreshes := func() int {
			b, _ := os.ReadFile(log)
			return strings.Count(string(b), "policy\n")
		}
		out, errs, code := w.start(t, env, tc.start[0], tc.start[1:]...)
		if tc.want == enoent {
			if code != 111 || out != "" {
				t.Errorf("%s: exit %d %q %q, want ENOENT", tc.name, code, out, errs)
			}
		} else if out != tc.want || code != 0 {
			t.Errorf("%s: exit %d %q %q, want %q", tc.name, code, out, errs, tc.want)
		}
		if got := refreshes(); got != b2i(tc.refreshed) {
			t.Errorf("%s: %d refreshes, want %v", tc.name, got, tc.refreshed)
		}
		if !tc.refreshed {
			continue
		}
		// The next exec (another process) finds the policy fresh, also
		// when the refresh failed.
		w.start(t, env, "execvp", "fps-hostonly")
		if got := refreshes(); got != 1 {
			t.Errorf("%s: a second process refreshed too (%d)", tc.name, got)
		}
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
