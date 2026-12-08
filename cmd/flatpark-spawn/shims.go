package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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
// shim directory, or in its automatic shim directory (auto true). Our own
// name never is (the agent and the forwarding modes run under it), which
// keeps the forwarding paths from looking; nor is a link named flatpark-spawn or
// host-spawn in the shim directory (deploy.Sync puts both there): that is
// our command line, or host-spawn's.
func shimName() (name string, auto, ok bool) {
	a0 := os.Args[0]
	if filepath.Base(a0) == names.Name {
		return "", false, false
	}
	dir, autoDir := sandbox.ShimDir(), sandbox.AutoShimDir()
	if dir == "" && autoDir == "" {
		return "", false, false
	}
	for _, p := range []string{execFn(), a0} {
		if name, ok := sandbox.InShimDir(p, dir); ok {
			if spawnconf.IsCommandName(name) {
				return "", false, false
			}
			return name, false, true
		}
		if name, ok := sandbox.InShimDir(p, autoDir); ok {
			return name, true, true
		}
	}
	return "", false, false
}

// runShim runs NAME through its shim (README, Shims): in the sandbox at
// level off, when the name is under the policy's local, or when the arguments or the working directory are
// sandbox-private and the sandbox has the command (the preload library's
// rule); otherwise on the host at any level, falling back to the sandbox's
// own copy when the host has none (or denies it).
//
// An automatic shim (auto, README, Shims) follows the level as an
// exec the preload library routes would: at fallback the sandbox's own
// copy first (the directory is last in PATH, but a program may look it up
// on disk itself), below fallback only a name under forward at listed;
// the agent judges it as such a request (agent.ViaAuto).
// maxShimDepth: how many shims in a row may run below a local fallback.
const maxShimDepth = 8

func runShim(name string, args []string, auto bool) int {
	argv0 := os.Args[0]
	if strings.ContainsRune(argv0, '/') {
		argv0 = name
	}
	// Below a local fallback (depth set) the sandbox's programs run
	// without shims (README, Shims): a shim reached anyway, with
	// PATH put back by hand (VS Code's `exec env PATH="${PATH}:..." x`),
	// runs the sandbox's copy at once. The count stops a program that runs
	// its own name again and again.
	depth := names.Env("SHIM_DEPTH")
	level := 0
	if v := os.Getenv(depth); v != "" {
		level = 1
		if n, err := strconv.Atoi(v); err == nil && n > 1 {
			level = n
		}
	}
	if level >= maxShimDepth {
		errorf("shim %s: run %d times below its own local fallback (%s); stopping", name, level, depth)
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
				kv = "PATH=" + sandbox.WithoutShims(v)
			}
			if strings.HasPrefix(kv, depth+"=") {
				continue
			}
			env = append(env, kv)
		}
		env = append(env, depth+"="+strconv.Itoa(level+1))
		err := syscall.Exec(p, append([]string{argv0}, args...), env)
		errorf("%s: %v", p, err)
		return 126
	}
	if level > 0 {
		return local()
	}
	refreshIfStale()
	eff := sandbox.CurrentPolicy()
	if eff.Level == spawnconf.Off || eff.KeepsLocal(name) {
		return local()
	}
	if spawnconf.ArgsPrivate(cwd(), args, sandbox.TmpShared("/.flatpak-info")) {
		if _, ok := sandbox.LocalPath(name); ok {
			return local()
		}
	}
	via := agent.ViaShim
	if auto {
		via = agent.ViaAuto
		_, has := sandbox.LocalPath(name)
		switch eff.Level {
		case spawnconf.Full:
		case spawnconf.Fallback:
			if has {
				return local()
			}
		case spawnconf.Listed:
			if !eff.Forwards(name) {
				return local()
			}
		default:
			return local()
		}
	}
	reply, err := hostRun(name, argv0, args, via)
	if err == nil && reply.Kind == proto.NoCwd {
		if _, ok := sandbox.LocalPath(name); !ok {
			errorf("working directory %s does not exist on the host", reply.Path)
			return exitNotFound
		}
	}
	return local()
}

// askReport runs the agent in mode (check) for the current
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
