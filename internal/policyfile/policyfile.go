// Package policyfile is an app's policy file, ROOT/apps/<app>/policy
// (proto.Policy's text): written on the host by the agent after every
// request (Store) and by deploy.Sync, read in the sandbox by the preload
// library and the command (Read). The host's path is the sandbox's.
package policyfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/internal/proto"
)

// Refresh: a policy file older than this is refreshed (names.ModePolicy)
// by the preload library before the next exec it routes, at the levels
// that route (listed and up), and at any level when its format is not
// one this version knows; an answer that brings the same policy again
// makes it new (Store). So a wider configuration reaches a running app
// within this long even where its old policy would never ask the host.
// As preload/route.h's FPS_POLICY_REFRESH (internal/routetest checks it).
const Refresh = 30 * time.Second

// File is the policy file of an app's directory (the cache directory).
func File(dir string) string { return filepath.Join(dir, names.CachePolicy) }

// Read reads the policy file of dir. ok is false without one, and for a
// file of a format this version does not know (proto.PolicyFormat): that
// is read as no policy, level explicit (Stale tells it apart).
func Read(dir string) (p proto.Policy, ok bool) {
	if !filepath.IsAbs(dir) {
		return proto.Policy{}, false
	}
	b, err := os.ReadFile(File(dir))
	if err != nil || len(b) >= proto.MaxPolicy {
		return proto.Policy{}, false
	}
	p = proto.ParsePolicy(string(b))
	if !p.KnownFormat() {
		return proto.Policy{}, false
	}
	return p, true
}

// UnknownFormat: dir has a policy file, of a format this version does not
// know (another version's agent wrote it). It is refreshed like an old
// one.
func UnknownFormat(dir string) bool {
	b, err := os.ReadFile(File(dir))
	if err != nil || len(b) >= proto.MaxPolicy {
		return false
	}
	return !proto.ParsePolicy(string(b)).KnownFormat()
}

// Store writes the policy file of dir, unless it says that already. A new
// generation (the configuration file changed) empties the lookup cache of
// every working directory (<dir>/d), so that no answer made under the old
// policy is used again: neither by the preload library nor for a direct
// start (which checks the generation as well, sandbox.Cache.Lookup).
//
// The same text again only renews the file's mtime, and only once it is
// half Refresh old: the mtime says when the policy was last known to be
// current, and the preload library refreshes an older one itself. Not at
// every answer: each new mtime makes every process read the file again.
//
// The file is replaced by a rename of a new file (os.CreateTemp, O_EXCL),
// never written through what is there: the app can write in dir.
func Store(dir, text string) error {
	if text == "" || !filepath.IsAbs(dir) {
		return errors.New("no policy or no directory")
	}
	file := File(dir)
	old, err := os.ReadFile(file)
	if err == nil && string(old) == text {
		if st, err := os.Lstat(file); err == nil && st.Mode().IsRegular() && time.Since(st.ModTime()) >= Refresh/2 {
			now := time.Now()
			_ = os.Chtimes(file, now, now)
		}
		return nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		old = nil
	}
	if proto.ParsePolicy(string(old)).Gen != proto.ParsePolicy(text).Gen {
		EmptyLookups(dir)
	}
	tmp, err := os.CreateTemp(dir, "."+names.CachePolicy+".*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.WriteString(text)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o600)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), file)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// EmptyLookups removes dir's lookup cache (<dir>/d): moved aside first, so
// that a process writing an entry meanwhile writes into the old one.
func EmptyLookups(dir string) {
	d := filepath.Join(dir, names.CacheCwd)
	aside := fmt.Sprintf("%s.old-%d", d, os.Getpid())
	if os.Rename(d, aside) == nil {
		_ = os.RemoveAll(aside)
	}
}
