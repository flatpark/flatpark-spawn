package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/internal/proto"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// The app's policy as the host agent last sent it: <cache>/policy
// (proto.Policy's text). The preload library reads it, rereading when its
// mtime changes; so do the command's modes that decide by level (bash's
// fallback, shims, direct starts). Without the file (no answer from the
// agent yet, or no cache directory) the level is explicit. Only this side
// writes it, after every answer (Cache.RecordReply, StorePolicy).

// PolicyFile is the policy file of a cache directory.
func PolicyFile(cacheDir string) string { return filepath.Join(cacheDir, names.CachePolicy) }

// ReadPolicy reads the policy file of a cache directory; ok is false
// without one.
func ReadPolicy(cacheDir string) (p proto.Policy, ok bool) {
	if !filepath.IsAbs(cacheDir) {
		return proto.Policy{}, false
	}
	b, err := os.ReadFile(PolicyFile(cacheDir))
	if err != nil || len(b) >= proto.MaxPolicy {
		return proto.Policy{}, false
	}
	return proto.ParsePolicy(string(b)), true
}

// CurrentPolicy is the policy in force for this process: the policy file
// of FLATPARK_SPAWN_CACHE, as an Effective (level explicit without one, or
// for a level this version does not know, as the preload library reads
// it). FLATPARK_SPAWN_LOCAL is not in it: callers add it.
func CurrentPolicy() spawnconf.Effective { return CurrentPolicyIn(os.Getenv(names.Env("CACHE"))) }

// CurrentPolicyIn is CurrentPolicy for a cache directory.
func CurrentPolicyIn(cacheDir string) spawnconf.Effective {
	p, _ := ReadPolicy(cacheDir)
	return PolicyEffective(p)
}

// PolicyEffective converts a policy file's content.
func PolicyEffective(p proto.Policy) spawnconf.Effective {
	l, ok := spawnconf.ParseLevel(p.Level)
	if !ok {
		l = spawnconf.Explicit
	}
	e := spawnconf.Effective{Level: l, Local: p.Local}
	if l != spawnconf.Explicit && l != spawnconf.Off {
		e.Forward = p.Forward
	}
	return e
}

// PolicyStale: the policy file is at a level that routes (listed and up)
// and older than PolicyRefresh (or dated in the future): what the preload
// library refreshes before an exec, and the command before bash's fallback
// or a shim decides by it.
func (c Cache) PolicyStale() bool {
	st, err := os.Stat(PolicyFile(c.Dir))
	if err != nil || !filepath.IsAbs(c.Dir) {
		return false
	}
	if age := time.Since(st.ModTime()); age < PolicyRefresh && age > -time.Second {
		return false
	}
	return PolicyEffective(mustPolicy(c.Dir)).Level.Intercepts()
}

func mustPolicy(dir string) proto.Policy {
	p, _ := ReadPolicy(dir)
	return p
}

// ClaimRefresh sets the policy file's mtime to now, before a refresh: every
// other process of the app then finds it fresh. False when it cannot be
// touched (then nobody refreshes: else every decision would try).
func (c Cache) ClaimRefresh() bool {
	now := time.Now()
	return os.Chtimes(PolicyFile(c.Dir), now, now) == nil
}

// StorePolicy writes the policy file, unless it says that already. A new
// generation (the configuration file changed) empties the lookup cache of
// every working directory first, so that no answer made under the old
// policy is used again: neither by the preload library nor for a direct
// start (which checks the generation as well, Cache.Lookup).
//
// The same text again only renews the file's mtime, and only once it is
// half PolicyRefresh old: the mtime says when the policy was last known to
// be current, and the preload library refreshes an older one itself. Not
// at every answer: each new mtime makes every process read the file again.
func (c Cache) StorePolicy(text string) {
	if text == "" || !filepath.IsAbs(c.Dir) {
		return
	}
	file := PolicyFile(c.Dir)
	old, err := os.ReadFile(file)
	if err == nil && string(old) == text {
		if st, err := os.Stat(file); err == nil && time.Since(st.ModTime()) >= PolicyRefresh/2 {
			now := time.Now()
			_ = os.Chtimes(file, now, now)
		}
		return
	}
	if proto.ParsePolicy(string(old)).Gen != proto.ParsePolicy(text).Gen {
		d := filepath.Join(c.Dir, names.CacheCwd)
		aside := fmt.Sprintf("%s.old-%d", d, os.Getpid())
		if os.Rename(d, aside) == nil {
			_ = os.RemoveAll(aside)
		}
	}
	c.store(file, text)
}
