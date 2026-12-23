package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/flatpark/gate/gateconf"
	"github.com/flatpark/gate/internal/names"
)

// The status file (gateconf.Status) of the app a request comes from:
// written by the first request that finds none, or one made under another
// policy generation (the configuration changed), with what that request
// knows without running the login shell. Failing to write it never stops a request.

// statusGeneration is the generation the app's status file was made with
// ("" when there is none).
func statusGeneration(paths gateconf.Paths, appID string) string {
	st, err := paths.ReadStatus(appID)
	if err != nil {
		return ""
	}
	return st.Generation
}

// writeStatus replaces the app's status file atomically (a temporary file
// in the same directory, then rename).
func writeStatus(paths gateconf.Paths, appID string, st gateconf.Status) error {
	file := paths.StatusFile(appID)
	if file == "" {
		return fmt.Errorf("no status file for %q", appID)
	}
	st.Version = names.Version
	st.Updated = time.Now().UTC().Format(time.RFC3339)
	if st.Shims == nil {
		st.Shims = []gateconf.Lookup{}
	}
	if st.Forward == nil {
		st.Forward = []gateconf.Lookup{}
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
func (s *Search) Lookups(list []string, shell bool) (out []gateconf.Lookup, ok bool) {
	var path string
	if !shell {
		login, _, cached := s.LP.Cached()
		if s.Cfg.UseLoginShellPath && !cached {
			return nil, false
		}
		path = s.Cfg.SearchPath(login)
	}
	for _, n := range list {
		l := gateconf.Lookup{Name: n}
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
