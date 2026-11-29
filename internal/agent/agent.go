package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/internal/proto"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// Host fds set up by the sandbox side through HostCommand's fd map.
const (
	ControlFD = 3 // SOCK_SEQPACKET, one proto.Reply (or SCM_RIGHTS for sockets)
	SelfFD    = 4 // this executable, which HostCommand runs as /proc/self/fd/4
	// CttyFD, when present, is a PTY slave to become the command's
	// controlling terminal: the sandbox passes it when the caller is on a
	// terminal but stdin is not (`ls | fzf`), where the session helper
	// does not set one up.
	CttyFD  = 5
	CttyArg = "--ctty" // internal argv marker: CttyFD was intentionally mapped
	// ConfigArg=PATH: read this configuration file instead of the default
	// (the sandbox's FLATPARK_SPAWN_CONFIG; tests and trying a file out).
	ConfigArg = "--config="
	// StateArg=DIR: the state directory for the status files instead of
	// the default (the sandbox's FLATPARK_SPAWN_STATE; tests).
	StateArg = "--state="
	// AppArg=ID: the app the request comes from, as the sandbox's
	// FLATPAK_ID says (checked: AppID).
	AppArg = "--app="
	// ViaArg=KIND: what kind of request this is (Via*), for the app's level.
	ViaArg = "--via="
)

// Request kinds (ViaArg), spawnconf.Request on the wire.
const (
	ViaAuto     = "auto"     // the preload library, bash's command_not_found_handle
	ViaShim     = "shim"     // a shim
	ViaExplicit = "explicit" // flatpark-spawn CMD, host-spawn, the login shell
)

// Agent modes (the word after names.ModeAgent).
const (
	ModeExec   = "exec"   // CWD TARGET ARGV0 ARGS...
	ModeLookup = "lookup" // CWD NAME
	ModeLogin  = "login"  // CWD: the user's login shell
	ModeSocket = "socket" // DOMAIN TYPE PROTOCOL COUNT
	ModeProbe  = "probe"  // CWD: an app's start: its level and shims (Report)
	ModeCheck  = "check"  // CWD: the configuration report (Report)
	// ModePolicy: CWD: nothing but the app's policy (None, with the policy
	// as every answer has it): the preload library's refresh of a policy
	// file that no other request brought up to date for a while. Nothing
	// is looked up, no login shell runs.
	ModePolicy = "policy"
)

// CacheDir is the host-side cache directory, shared by every app.
func CacheDir(env func(string) string) string {
	dir := env("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	return filepath.Join(dir, names.Name)
}

// send delivers the reply. A reply that cannot be delivered (too large
// even without the session fingerprint) becomes a Fail reply, and the
// caller must not exec: the sandbox would not know the command started.
func send(r proto.Reply) error {
	b, err := r.Fit()
	if err == nil {
		err = proto.Send(ControlFD, "the agent's reply", b)
	}
	if err != nil {
		_ = proto.Send(ControlFD, "an error reply", proto.Reply{Kind: proto.Fail, Msg: err.Error()}.Encode())
	}
	return err
}

func fail(format string, a ...any) int {
	msg := fmt.Sprintf(format, a...)
	_ = send(proto.Reply{Kind: proto.Fail, Msg: msg})
	fmt.Fprintf(os.Stderr, "%s: %s\n", names.Name, msg)
	return 125
}

// flags are the agent's options, before the mode's arguments.
type flags struct {
	ctty          bool
	config, state string
	app, via      string
}

// request is one agent run: the configuration, the app's policy and how
// to answer.
type request struct {
	flags
	mode    string
	cfg     spawnconf.Config
	exists  bool
	loadErr error
	eff     spawnconf.Effective
	policy  proto.Policy
	paths   spawnconf.Paths
	session string
}

func (q *request) kind() spawnconf.Request {
	switch q.via {
	case ViaShim:
		return spawnconf.ReqShim
	case ViaExplicit:
		return spawnconf.ReqExplicit
	}
	return spawnconf.ReqAuto
}

// reply sends r with the app's policy.
func (q *request) reply(r proto.Reply) error {
	r.Policy = q.policy.Text()
	return send(r)
}

// denied answers a request the app's level does not allow.
func (q *request) denied(target string) {
	why := fmt.Sprintf("level %s", q.eff.Level)
	if q.eff.Level == spawnconf.Off {
		why += ": nothing runs on the host for this app"
	} else {
		why += fmt.Sprintf(": %s is not run on the host for this kind of request", target)
	}
	_ = q.reply(proto.Reply{Kind: proto.Denied, Msg: why})
}

// Run is the agent's entry point; args follow names.ModeAgent.
func Run(args []string) int {
	if len(args) == 0 {
		return fail("agent: no mode")
	}
	q := &request{mode: args[0]}
	q.config = spawnconf.Path(os.Getenv)
	q.state = spawnconf.StatePath(os.Getenv)
	args = args[1:]
	for len(args) > 0 {
		a := args[0]
		if a == CttyArg {
			q.ctty = true
		} else if p, ok := strings.CutPrefix(a, ConfigArg); ok {
			if filepath.IsAbs(p) {
				q.config = filepath.Clean(p)
			}
		} else if p, ok := strings.CutPrefix(a, StateArg); ok {
			if filepath.IsAbs(p) {
				q.state = filepath.Clean(p)
			}
		} else if p, ok := strings.CutPrefix(a, AppArg); ok {
			q.app = p
		} else if p, ok := strings.CutPrefix(a, ViaArg); ok {
			q.via = p
		} else {
			break
		}
		args = args[1:]
	}
	q.paths = spawnconf.Paths{Config: q.config, State: q.state}
	q.cfg, q.exists, q.loadErr = spawnconf.Load(q.config, os.Getenv("HOME"))
	q.eff = spawnconf.Resolve(q.cfg, AppID(ControlFD, q.app, "/proc"))
	q.policy = proto.Policy{Level: string(q.eff.Level), Forward: q.eff.Forward, Local: q.eff.Local}.
		WithGen(spawnconf.Fingerprint(q.config))
	if q.mode == ModeSocket {
		// The preload library delegates sockets where it routes execs.
		if !q.eff.Level.Intercepts() {
			return 1
		}
		return socketMode(args)
	}
	overlay, err := readOverlay()
	if err != nil {
		return fail("agent: %v", err)
	}
	q.session = proto.EnvHashes(os.Environ())
	if len(args) == 0 {
		return fail("agent: %s needs a working directory", q.mode)
	}
	cwd := args[0]
	if q.mode == ModeProbe || q.mode == ModeCheck || q.mode == ModePolicy {
		// The report carries the errors (a refresh: the status file, and
		// the app's next request); no warning of our own.
		if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
			cwd = os.Getenv("HOME")
		}
	} else if q.loadErr != nil {
		// Once per agent run; forwarding goes on as without the file (or
		// as level explicit, see spawnconf).
		fmt.Fprintf(os.Stderr, "%s: %v; ignoring the configuration (see %s check)\n", names.Name, q.loadErr, names.Name)
	}
	lp := NewLoginPath(os.Getenv, CacheDir(os.Getenv), cwd)
	s := &Search{LP: lp, Cfg: q.cfg, Policy: q.policy.Gen}
	switch q.mode {
	case ModeProbe, ModeCheck:
		if len(args) != 1 {
			return fail("agent: %s needs cwd", q.mode)
		}
		var r spawnconf.Report
		if q.mode == ModeProbe {
			r = q.probe(s, cwd)
		} else {
			r = s.Report(q.config, q.exists, q.loadErr, q.eff.Shims)
		}
		r.AppID, r.Level, r.Configured = q.eff.AppID, q.eff.Level, q.eff.Configured
		if q.reply(proto.Reply{Kind: proto.Report, Msg: r.Encode()}) != nil {
			return 125
		}
		return 0
	case ModePolicy:
		if len(args) != 1 {
			return fail("agent: policy needs cwd")
		}
		q.status(s)
		if q.reply(proto.Reply{Kind: proto.None}) != nil {
			return 125
		}
		return 0
	case ModeLookup:
		if len(args) != 2 {
			return fail("agent: lookup needs cwd and a name")
		}
		if !q.eff.Allows(q.kind(), args[1]) {
			q.denied(args[1])
			q.status(s)
			return 0
		}
		if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
			_ = q.reply(proto.Reply{Kind: proto.NoCwd, Path: cwd})
			return 0
		}
		full, path, ok := s.Resolve(args[1])
		q.status(s)
		if !ok {
			_ = q.reply(proto.Reply{Kind: proto.None, Gen: s.Gen(path), Session: q.session})
			return 0
		}
		if q.reply(proto.Reply{Kind: proto.Found, Gen: s.Gen(path), Path: full, LoginPath: path, Shell: lp.Shell, Session: q.session}) != nil {
			return 125
		}
		return 0
	case ModeExec:
		if len(args) < 3 {
			return fail("agent: exec needs cwd, target and argv0")
		}
		if !q.eff.Allows(q.kind(), args[1]) {
			q.denied(args[1])
			q.status(s)
			return 127
		}
		return q.execMode(s, overlay, args[0], args[1], append([]string{args[2]}, args[3:]...))
	case ModeLogin:
		if len(args) != 1 {
			return fail("agent: login needs cwd")
		}
		if !q.eff.Allows(spawnconf.ReqExplicit, lp.Shell) {
			q.denied("the login shell")
			return 127
		}
		return q.execMode(s, overlay, args[0], lp.Shell, []string{lp.Shell, "-l"})
	}
	return fail("agent: unknown mode %q", q.mode)
}

// probe is an app's start: the level, where the shims resolve, and the
// status file in full. Nothing to look up (level off, no shims and no
// forward, or a broken file) runs no login shell.
func (q *request) probe(s *Search, cwd string) spawnconf.Report {
	r := spawnconf.Report{File: q.config, Exists: q.exists, Cwd: cwd, UseLogin: q.cfg.UseLoginShellPath, Default: q.cfg.Default}
	st := spawnconf.Status{Level: q.eff.Level, Generation: q.policy.Gen}
	switch {
	case q.loadErr != nil:
		r = s.Report(q.config, q.exists, q.loadErr, nil)
		st.ConfigError = q.loadErr.Error()
	case q.eff.Level == spawnconf.Off:
	case len(q.eff.Shims) > 0 || len(q.eff.Forward) > 0:
		r = s.Report(q.config, q.exists, nil, q.eff.Shims)
		for _, sh := range r.Shims {
			st.Shims = append(st.Shims, spawnconf.Lookup{Name: sh.Name, Path: sh.Path, Missing: sh.Path == ""})
		}
		st.Forward, _ = s.Lookups(q.eff.Forward, true)
	}
	if q.eff.AppID != "" {
		_ = writeStatus(q.paths, q.eff.AppID, st)
	}
	return r
}

// status brings the app's status file up to date after the configuration
// changed, with the login PATH as cached (or with nothing to look up).
func (q *request) status(s *Search) {
	if q.eff.AppID == "" || statusGeneration(q.paths, q.eff.AppID) == q.policy.Gen {
		return
	}
	st := spawnconf.Status{Level: q.eff.Level, Generation: q.policy.Gen}
	if q.loadErr != nil {
		st.ConfigError = q.loadErr.Error()
	} else if q.eff.Level != spawnconf.Off {
		var ok bool
		if st.Shims, ok = s.Lookups(q.eff.Shims, false); !ok {
			return
		}
		st.Forward, _ = s.Lookups(q.eff.Forward, false)
	}
	_ = writeStatus(q.paths, q.eff.AppID, st)
}

// readOverlay reads the first control datagram: the caller's environment
// (proto.EncodeEnv). An empty environment is an empty datagram.
func readOverlay() (map[string]string, error) {
	b, err := proto.Recv(ControlFD)
	if errors.Is(err, io.EOF) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the caller's environment: %w", err)
	}
	return proto.DecodeEnv(b), nil
}

// execMode runs target: a bare name is searched in the search path (the
// login PATH and the configuration); an absolute path is run as given,
// unless it lies in a directory of exclude_path, which is "the host has no
// such file". Either way the command's PATH is the search path.
func (q *request) execMode(s *Search, overlay map[string]string, cwd, target string, argv []string) int {
	lp := s.LP
	if err := os.Chdir(cwd); err != nil {
		_ = q.reply(proto.Reply{Kind: proto.NoCwd, Path: cwd})
		return 127
	}
	var full, path string
	var ok bool
	if strings.ContainsRune(target, '/') {
		path = s.Path()
		full, ok = target, IsExecutable(target) && !s.Cfg.Excluded(target)
	} else {
		full, path, ok = s.Resolve(target)
	}
	gen := s.Gen(path)
	q.status(s)
	if !ok {
		_ = q.reply(proto.Reply{Kind: proto.None, Gen: gen, Session: q.session})
		return 127
	}
	if q.ctty {
		if err := takeTerminal(); err != nil {
			return fail("agent: setting the controlling terminal: %v", err)
		}
	}
	if err := q.reply(proto.Reply{Kind: proto.Found, Gen: gen, Path: full, LoginPath: path, Shell: lp.Shell, Session: q.session}); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %s: %v\n", names.Name, target, err)
		return 125
	}
	unix.CloseOnExec(ControlFD)
	unix.CloseOnExec(SelfFD)
	env := ExecEnv(os.Environ(), overlay, path, lp.Shell)
	err := syscall.Exec(full, argv, env)
	if errors.Is(err, syscall.ENOEXEC) {
		// No #! line: run it with sh, as execvp and shells do.
		err = syscall.Exec("/bin/sh", append([]string{"sh", full}, argv[1:]...), env)
	}
	fmt.Fprintf(os.Stderr, "%s: %s: %v\n", names.Name, target, err)
	if errors.Is(err, syscall.ENOENT) {
		return 127
	}
	return 126
}

// takeTerminal makes CttyFD our controlling terminal: a new session if we
// do not lead one yet (setsid fails harmlessly when we do), then TIOCSCTTY.
// Its process group becomes the terminal's foreground group.
func takeTerminal() error {
	// Only called when the sandbox passed CttyArg, i.e. mapped CttyFD: a
	// missing or non-terminal fd is an error, not a reason to run without.
	if _, err := unix.IoctlGetTermios(CttyFD, unix.TCGETS); err != nil {
		return err
	}
	if _, err := unix.Setsid(); err != nil && err != unix.EPERM {
		return err
	}
	var ioctlErr error
	runtime.LockOSThread()
	var set, old unix.Sigset_t
	set.Val[(unix.SIGTTOU-1)/64] |= 1 << ((uint(unix.SIGTTOU) - 1) % 64)
	if err := unix.PthreadSigmask(unix.SIG_BLOCK, &set, &old); err != nil {
		runtime.UnlockOSThread()
		return err
	}
	ioctlErr = unix.IoctlSetInt(CttyFD, unix.TIOCSCTTY, 0)
	_ = unix.PthreadSigmask(unix.SIG_SETMASK, &old, nil)
	runtime.UnlockOSThread()
	if ioctlErr != nil {
		return ioctlErr
	}
	return unix.Close(CttyFD)
}

// ExecEnv is the host environment for the command: the session helper's
// environment, with the caller's (overlay) on top, the login PATH, and
// SHELL when neither has one.
func ExecEnv(environ []string, overlay map[string]string, path, shell string) []string {
	out := make([]string, 0, len(environ)+len(overlay)+2)
	hasShell := overlay["SHELL"] != ""
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if k == "PATH" {
			continue
		}
		if _, over := overlay[k]; over {
			continue
		}
		if k == "SHELL" {
			hasShell = true
		}
		out = append(out, kv)
	}
	for k, v := range overlay {
		if k != "PATH" {
			out = append(out, k+"="+v)
		}
	}
	out = append(out, "PATH="+path)
	if !hasShell && shell != "" {
		out = append(out, "SHELL="+shell)
	}
	return out
}

func socketMode(args []string) int {
	if len(args) != 4 {
		return 2
	}
	var v [4]int
	for i, a := range args {
		n, err := strconv.Atoi(a)
		if err != nil {
			return 2
		}
		v[i] = n
	}
	var fds []int
	switch v[3] {
	case 1:
		fd, err := unix.Socket(v[0], v[1], v[2])
		if err != nil {
			return 1
		}
		fds = []int{fd}
	case 2:
		pair, err := unix.Socketpair(v[0], v[1], v[2])
		if err != nil {
			return 1
		}
		fds = pair[:]
	default:
		return 2
	}
	if err := unix.Sendmsg(ControlFD, []byte{'s'}, unix.UnixRights(fds...), nil, 0); err != nil {
		return 1
	}
	return 0
}
