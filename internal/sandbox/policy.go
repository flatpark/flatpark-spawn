package sandbox

import (
	"fmt"
	"os"
	"path/filepath"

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

// StorePolicy writes the policy file, unless it says that already. A new
// generation (the configuration file changed) empties the lookup cache of
// every working directory first, so that no answer made under the old
// policy is used again: neither by the preload library nor for a direct
// start (which checks the generation as well, Cache.Lookup).
func (c Cache) StorePolicy(text string) {
	if text == "" || !filepath.IsAbs(c.Dir) {
		return
	}
	file := PolicyFile(c.Dir)
	old, err := os.ReadFile(file)
	if err == nil && string(old) == text {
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
