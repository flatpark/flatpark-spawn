package deploy

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Running is what the running sandboxes were started with: the info
// files of flatpak's live instances ($XDG_RUNTIME_DIR/.flatpak/<id>/info).
// An instance keeps the environment and the filesystem entries of its
// start, so an app started before its override moved to a newer payload
// names the older one there until it restarts. GC keeps every payload
// one of them names.
//
// A nil *Running is not known: inside a sandbox the host's instance
// directories cannot be seen, and GC falls back to keeping the newest
// two payloads.
type Running struct {
	infos [][]byte
}

// NewRunning is the Running of info files read elsewhere.
func NewRunning(infos ...[]byte) *Running { return &Running{infos: infos} }

// ReadRunning reads the info files of the live instances below
// runtimeDir/.flatpak, as flatpak_instance_iterate_all_and_gc decides
// what is live, without removing anything. Inside a sandbox (/.flatpak-info
// exists) the directory holds the sandbox's own instance only, and it
// returns nil: not known.
func ReadRunning(runtimeDir string) (*Running, error) {
	if _, err := os.Stat("/.flatpak-info"); err == nil {
		return nil, nil
	}
	dir := filepath.Join(runtimeDir, ".flatpak")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return &Running{}, nil
		}
		return nil, err
	}
	r := &Running{}
	for _, e := range entries {
		if _, err := strconv.ParseUint(e.Name(), 10, 64); err != nil || !e.IsDir() {
			continue
		}
		idir := filepath.Join(dir, e.Name())
		if deadInstance(filepath.Join(idir, ".ref")) {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(idir, "info")); err == nil {
			r.infos = append(r.infos, b)
		}
	}
	return r, nil
}

// deadInstance: flatpak would garbage-collect the instance. The .ref
// file is older than three seconds and no process holds a lock on it (a
// running sandbox holds a read lock).
func deadInstance(ref string) bool {
	f, err := os.Open(ref)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !(fi.ModTime().Unix()+3 < time.Now().Unix()) {
		return false
	}
	lk := syscall.Flock_t{Type: syscall.F_WRLCK}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil {
		return false
	}
	return lk.Type == syscall.F_UNLCK
}

// RunningScript is a POSIX sh script that prints, on the host, the info
// files of the live instances one after the other, for a sandboxed
// manager to run through `flatpak-spawn --host sh -c` and give the
// output to ParseRunning. `flatpak ps` decides what is live. It exits
// non-zero when flatpak ps fails: the output is then not known.
const RunningScript = `ids=$(flatpak ps --columns=instance) || exit 1
d="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/.flatpak"
for i in $ids; do
  [ -r "$d/$i/info" ] && cat "$d/$i/info" && echo
done
exit 0`

// ParseRunning is the Running of RunningScript's output.
func ParseRunning(out []byte) *Running { return &Running{infos: [][]byte{out}} }

// Names reports whether a running sandbox names the payload of version v:
// its directory in an environment variable (absolute) or a filesystem
// entry (~/... when below HOME).
func (r *Running) Names(d *Deploy, v string) bool {
	if r == nil {
		return false
	}
	dir := d.PayloadDir(v)
	paths := []string{dir}
	if d.Home != "" {
		if rel, err := filepath.Rel(d.Home, dir); err == nil && !strings.HasPrefix(rel, "..") {
			paths = append(paths, "~/"+rel)
		}
	}
	for _, info := range r.infos {
		for _, p := range paths {
			if containsPath(info, p) {
				return true
			}
		}
	}
	return false
}

// containsPath: p occurs in b, not as the start of a longer name
// (0.1.1 in 0.1.10 or 0.1.1-dev).
func containsPath(b []byte, p string) bool {
	pb := []byte(p)
	for i := 0; ; {
		j := bytes.Index(b[i:], pb)
		if j < 0 {
			return false
		}
		end := i + j + len(pb)
		if end == len(b) || !versionByte(b[end]) {
			return true
		}
		i = i + j + 1
	}
}

func versionByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '-' || c == '_' || c == '+'
}
