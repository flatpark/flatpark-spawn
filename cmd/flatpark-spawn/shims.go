package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/flatpark/flatpark-spawn/internal/agent"
	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/internal/proto"
	"github.com/flatpark/flatpark-spawn/internal/sandbox"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// probeTimeout bounds enable.sh's round trip at app start (it may run the
// login shell to resolve shims): past it the app starts with the policy
// and the shims it had. The same bound as every request an exec waits for.
const probeTimeout = sandbox.AnswerTimeout

// checkTimeout bounds `check` (it may run the login shell).
const checkTimeout = 30 * time.Second

// atExecFn is AT_EXECFN: the path the kernel was asked to execute.
const atExecFn = 31

// execFn is the path this program was executed by, as the kernel got it
// (AT_EXECFN). argv[0] does not tell: execvp("nvim") finds the shim in
// PATH and passes argv[0] "nvim". The string lives on our stack; it is
// read through /proc/self/mem rather than an unsafe pointer.
func execFn() string {
	auxv, err := unix.Auxv()
	if err != nil {
		return ""
	}
	var addr uintptr
	for _, kv := range auxv {
		if kv[0] == atExecFn {
			addr = kv[1]
		}
	}
	if addr == 0 {
		return ""
	}
	mem, err := os.Open("/proc/self/mem")
	if err != nil {
		return ""
	}
	defer mem.Close()
	var out []byte
	buf := make([]byte, 256)
	for len(out) < 4096 {
		n, err := mem.ReadAt(buf, int64(addr)+int64(len(out)))
		if i := strings.IndexByte(string(buf[:n]), 0); i >= 0 {
			return string(append(out, buf[:i]...))
		}
		out = append(out, buf[:n]...)
		if err != nil || n == 0 {
			break
		}
	}
	return ""
}

// shimName: this run is a shim when the file executed lies in the app's
// shim directory. Our own name and the agent's /proc/self/fd/N never are,
// which keeps the forwarding paths from looking.
func shimName() (string, bool) {
	a0 := os.Args[0]
	if filepath.Base(a0) == names.Name || strings.HasPrefix(a0, "/proc/self/fd/") {
		return "", false
	}
	dir := sandbox.ShimDir()
	if dir == "" {
		return "", false
	}
	for _, p := range []string{execFn(), a0} {
		if name, ok := sandbox.InShimDir(p, dir); ok {
			return name, true
		}
	}
	return "", false
}

// runShim runs NAME through its shim (DESIGN.md, shim): in the sandbox at
// level off, when the name is local (FLATPARK_SPAWN_LOCAL or the policy's
// local), or when the arguments or the working directory are
// sandbox-private and the sandbox has the command (the preload library's
// rule); otherwise on the host at any level, falling back to the sandbox's
// own copy when the host has none (or denies it).
func runShim(name string, args []string) int {
	argv0 := os.Args[0]
	if strings.ContainsRune(argv0, '/') {
		argv0 = name
	}
	depth := names.Env("SHIM_DEPTH")
	if os.Getenv(depth) != "" {
		errorf("shim %s: run again from its own local fallback (%s is set); stopping", name, depth)
		return 126
	}
	local := func() int {
		p, ok := sandbox.LocalPath(name)
		if !ok {
			fmt.Fprintf(os.Stderr, "%s: command not found\n", name)
			return exitNotFound
		}
		// Without the shim directory in PATH, and marked: the local
		// program cannot come back here (a wrapper script that runs its
		// own name, say).
		env := make([]string, 0, len(os.Environ())+1)
		for _, kv := range os.Environ() {
			if v, ok := strings.CutPrefix(kv, "PATH="); ok {
				kv = "PATH=" + sandbox.WithoutDir(v, sandbox.ShimDir())
			}
			env = append(env, kv)
		}
		env = append(env, depth+"=1")
		err := syscall.Exec(p, append([]string{argv0}, args...), env)
		errorf("%s: %v", p, err)
		return 126
	}
	refreshIfStale()
	eff := sandbox.CurrentPolicy()
	if eff.Level == spawnconf.Off || eff.KeepsLocal(name) || listed(os.Getenv(names.Env("LOCAL")), name) {
		return local()
	}
	if spawnconf.ArgsPrivate(cwd(), args, sandbox.TmpShared("/.flatpak-info")) {
		if _, ok := sandbox.LocalPath(name); ok {
			return local()
		}
	}
	reply, err := hostRun(name, argv0, args, agent.ViaShim)
	if err == nil && reply.Kind == proto.NoCwd {
		if _, ok := sandbox.LocalPath(name); !ok {
			errorf("working directory %s does not exist on the host", reply.Path)
			return exitNotFound
		}
	}
	return local()
}

// askReport runs the agent in mode (probe or check) for the current
// directory and returns its answer, within timeout; a Report's JSON is
// decoded. The host side's stdin and stdout are /dev/null; its stderr is
// ours. started tells whether HostCommand ran the agent at all (false: no
// permission, or no session bus).
func askReport(mode string, timeout time.Duration) (rep spawnconf.Report, reply proto.Reply, started bool, err error) {
	type result struct {
		reply proto.Reply
		err   error
	}
	done := make(chan result, 1)
	running := make(chan *sandbox.Running, 1)
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return rep, reply, false, err
	}
	defer null.Close()
	n := int(null.Fd())
	r, err := sandbox.Start(sandbox.Call{Mode: mode, Args: []string{cwd()}, Stdio: [3]int{n, n, 2}})
	if err != nil {
		return rep, reply, false, err
	}
	running <- r
	go func() {
		reply, err := r.Reply()
		r.Done()
		done <- result{reply, err}
	}()
	select {
	case res := <-done:
		reply, err = res.reply, res.err
	case <-time.After(timeout):
		(<-running).Close() // HostCommand ends the host side with the connection
		return rep, reply, true, fmt.Errorf("no answer from the host within %v", timeout)
	}
	switch {
	case err != nil:
	case reply.Kind == proto.Report:
		rep, err = spawnconf.DecodeReport(reply.Msg)
	case reply.Kind == proto.Fail:
		err = errors.New(reply.Msg)
	default:
		err = fmt.Errorf("unexpected agent reply %q", reply.Kind)
	}
	return rep, reply, true, err
}

// probe is enable.sh's --x-probe [CACHE], the one round trip at app start:
// may this app use HostCommand, at which level, and with which shims. It
// writes the policy file and makes CACHE/shims: one link per configured
// shim the host has, pointing at the command as enable.sh ran it
// (os.Args[0], the extension's path). Exit 0: set flatpark-spawn up;
// 1: do nothing, silently (no permission, or level off).
//
// When the agent ran but did not answer in time, or failed, the app starts
// with the policy and the shims it had. A configuration error keeps the
// old shims too: one typo should not make them vanish.
func probe(args []string) int {
	cacheDir := ""
	if len(args) == 1 && filepath.IsAbs(args[0]) {
		cacheDir = filepath.Clean(args[0])
	}
	cache := sandbox.Cache{Dir: cacheDir}
	shims := ""
	if cacheDir != "" {
		shims = filepath.Join(cacheDir, names.ShimDir)
	}
	rep, reply, started, err := askReport(agent.ModeProbe, probeTimeout)
	if !started {
		return 1
	}
	if err != nil {
		if p, ok := sandbox.ReadPolicy(cacheDir); ok && p.Level == string(spawnconf.Off) {
			return 1
		}
		errorf("%v; starting with the previous settings", err)
		return 0
	}
	cache.StorePolicy(reply.Policy)
	target := os.Args[0]
	if !filepath.IsAbs(target) {
		target = filepath.Join(names.Mount, "bin", names.Name)
	}
	if rep.Level == spawnconf.Off {
		if shims != "" {
			_ = sandbox.WriteShims(shims, target, nil)
		}
		return 1
	}
	if len(rep.Errors) > 0 {
		for _, e := range rep.Errors {
			errorf("%s", e)
		}
		errorf("configuration not used (level %s meanwhile), shims not updated (see %s check)", rep.Level, names.Name)
		return 0
	}
	for _, s := range rep.Shims {
		if s.Path == "" {
			errorf("shim %s: not found in the host path (checked: %s); not created", s.Name, strings.Join(s.Checked, ":"))
		}
	}
	if shims != "" {
		if err := sandbox.WriteShims(shims, target, rep.Found()); err != nil {
			errorf("shims not updated: %v", err)
		}
	}
	return 0
}

// check is `flatpark-spawn check`: in an app, through the agent on the host
// plus the app's shim directory; on the host, right here.
func check() int {
	home := os.Getenv("HOME")
	if _, err := os.Stat("/.flatpak-info"); err == nil {
		rep, reply, _, err := askReport(agent.ModeCheck, checkTimeout)
		if err != nil {
			errorf("check: %v", err)
			return 1
		}
		sandbox.CacheFromEnv().RecordReply("", reply)
		sb := &spawnconf.AppShims{Dir: sandbox.ShimDir()}
		sb.Names, sb.Missing = sandbox.ShimNames(sb.Dir)
		sb.Missing = !sb.Missing
		return spawnconf.Render(os.Stdout, rep, home, sb)
	}
	file := spawnconf.Path(os.Getenv)
	cfg, exists, loadErr := spawnconf.Load(file, home)
	dir := cwd()
	s := &agent.Search{LP: agent.NewLoginPath(os.Getenv, agent.CacheDir(os.Getenv), dir), Cfg: cfg}
	return spawnconf.Render(os.Stdout, s.Report(file, exists, loadErr, cfg.Shims), home, nil)
}
