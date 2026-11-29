package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/flatpark/flatpark-spawn/internal/names"
	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// The status file (spawnconf.Status) of the app a request comes from:
// written in full at the app's start (probe), and again by any later
// request that finds it made under another policy generation (the
// configuration changed), with what that request knows without running
// the login shell. Failing to write it never stops a request.

// statusGeneration is the generation the app's status file was made with
// ("" when there is none).
func statusGeneration(paths spawnconf.Paths, appID string) string {
	st, err := paths.ReadStatus(appID)
	if err != nil {
		return ""
	}
	return st.Generation
}

// writeStatus replaces the app's status file atomically (a temporary file
// in the same directory, then rename).
func writeStatus(paths spawnconf.Paths, appID string, st spawnconf.Status) error {
	file := paths.StatusFile(appID)
	if file == "" {
		return fmt.Errorf("no status file for %q", appID)
	}
	st.Version = names.Version
	st.Updated = time.Now().UTC().Format(time.RFC3339)
	if st.Shims == nil {
		st.Shims = []spawnconf.Lookup{}
	}
	if st.Forward == nil {
		st.Forward = []spawnconf.Lookup{}
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), "."+appID+".*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(append(b, '\n'))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), file)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// Lookups is where each name (or absolute path) resolves on the host, for
// the status file. With shell false it runs no login shell: it uses the
// cached login PATH, and reports ok false when there is none to use.
func (s *Search) Lookups(list []string, shell bool) (out []spawnconf.Lookup, ok bool) {
	var path string
	if !shell {
		login, _, cached := s.LP.Cached()
		if s.Cfg.UseLoginShellPath && !cached {
			return nil, false
		}
		path = s.Cfg.SearchPath(login)
	}
	for _, n := range list {
		l := spawnconf.Lookup{Name: n}
		var full string
		var found bool
		switch {
		case filepath.IsAbs(n):
			full, found = n, IsExecutable(n) && !s.Cfg.Excluded(n)
		case shell:
			full, _, found = s.Resolve(n)
		default:
			full, found = LookPath(n, path)
		}
		if found {
			l.Path = full
		} else {
			l.Missing = true
		}
		out = append(out, l)
	}
	return out, true
}
