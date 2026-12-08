package sandbox

import (
	"os"
	"path/filepath"
	"time"

	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/internal/policyfile"
	"github.com/flatpark/flatpark-spawn/internal/proto"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// The app's policy as the host agent last wrote it: <cache>/policy
// (internal/policyfile). The preload library reads it, rereading when its
// mtime changes; so do the command's modes that decide by level (bash's
// fallback, shims, direct starts). Without the file (no answer from the
// agent yet, no cache directory, a format this version does not know) the
// level is explicit. The agent (and deploy.Sync) write it, on the host.

// PolicyFile is the policy file of a cache directory.
func PolicyFile(cacheDir string) string { return policyfile.File(cacheDir) }

// ReadPolicy reads the policy file of a cache directory; ok is false
// without one (or with one of a format this version does not know).
func ReadPolicy(cacheDir string) (proto.Policy, bool) { return policyfile.Read(cacheDir) }

// CurrentPolicy is the policy in force for this process: the policy file
// of FLATPARK_SPAWN_CACHE, as an Effective (level explicit without one, or
// for a level this version does not know, as the preload library reads
// it).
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

// PolicyStale: the policy file is older than PolicyRefresh (or dated in
// the future) and is at a level that routes (listed and up), or of a
// format this version does not know: what the preload library refreshes
// before an exec, and the command before bash's fallback or a shim decides
// by it.
func (c Cache) PolicyStale() bool {
	st, err := os.Stat(PolicyFile(c.Dir))
	if err != nil || !filepath.IsAbs(c.Dir) {
		return false
	}
	if age := time.Since(st.ModTime()); age < PolicyRefresh && age > -time.Second {
		return false
	}
	return policyfile.UnknownFormat(c.Dir) || PolicyEffective(mustPolicy(c.Dir)).Level.Intercepts()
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

// StorePolicy writes the policy file (policyfile.Store): what the agent
// does on the host; the sandbox side itself only in tests.
func (c Cache) StorePolicy(text string) {
	if filepath.IsAbs(c.Dir) && os.MkdirAll(c.Dir, 0o700) == nil {
		_ = policyfile.Store(c.Dir, text)
	}
}
