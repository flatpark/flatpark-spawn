package spawnconf

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// StatusDir is the directory of the status files below the state
// directory: <state>/status/<app-id>.json.
const StatusDir = "status"

// Status is what the host agent last found for one app, written to
// <state>/status/<app-id>.json (atomically) for `flatpark-spawn check` and
// the FlatPark manager, which runs sandboxed and cannot look on the host
// itself. It records lookups and the configuration's state, never the
// commands that ran. Fields are only ever added.
type Status struct {
	Version string `json:"version"`
	// Updated: when the agent wrote it, RFC 3339 in UTC.
	Updated string `json:"updated"`
	Level   Level  `json:"level"`
	// ConfigError: why the file is not used ("" when it is).
	ConfigError string `json:"config_error"`
	// Shims and Forward: where each name of the app's lists resolves on
	// the host.
	Shims   []Lookup `json:"shims"`
	Forward []Lookup `json:"forward"`
	// Generation of the policy the status was made with; it changes with
	// the configuration file.
	Generation string `json:"generation,omitempty"`
}

// Lookup is one name (or absolute path) and where the host has it.
type Lookup struct {
	Name    string `json:"name"`
	Path    string `json:"path,omitempty"`
	Missing bool   `json:"missing,omitempty"`
}

// Paths are flatpark-spawn's files on the host.
type Paths struct {
	// Config is config.yaml.
	Config string
	// State is the state directory; the status files are below it.
	State string
}

// StatusFile is the status file of an app ("" for an invalid id).
func (p Paths) StatusFile(appID string) string {
	if !ValidAppID(appID) || p.State == "" {
		return ""
	}
	return filepath.Join(p.State, StatusDir, appID+".json")
}

// ReadStatus reads an app's status file. A missing file is an error
// satisfying errors.Is(err, fs.ErrNotExist): the agent has not run for the
// app (or not since 0.3).
func (p Paths) ReadStatus(appID string) (Status, error) {
	file := p.StatusFile(appID)
	if file == "" {
		return Status{}, errors.New("not a Flatpak app id: " + appID)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return Status{}, err
	}
	var s Status
	if err := json.Unmarshal(b, &s); err != nil {
		return Status{}, errors.New(file + ": " + err.Error())
	}
	return s, nil
}

// ReadStatus reads an app's status file where HostPaths(os.Getenv) puts it.
func ReadStatus(appID string) (Status, error) { return HostPaths(os.Getenv).ReadStatus(appID) }

// HostPaths locates config.yaml and the state directory on the host, from
// this process's environment, inside a sandbox as well (the FlatPark
// manager): there the host's XDG directories are HOST_XDG_CONFIG_HOME and
// HOST_XDG_STATE_HOME (Flatpak sets them when the host has them), else the
// defaults below $HOME, which is the same path inside and out.
// FLATPARK_SPAWN_CONFIG (a file) and FLATPARK_SPAWN_STATE (a directory),
// when absolute, take precedence (tests).
func HostPaths(env func(string) string) Paths {
	sandboxed := env("FLATPAK_ID") != ""
	return Paths{Config: configPath(env, sandboxed), State: statePath(env, sandboxed)}
}

// StatePath is the state directory as the agent on the host uses it:
// FLATPARK_SPAWN_STATE, else $XDG_STATE_HOME/flatpark-spawn, else
// ~/.local/state/flatpark-spawn.
func StatePath(env func(string) string) string { return statePath(env, false) }

func xdgDir(env func(string) string, name, fallback string, sandboxed bool) string {
	key := name
	if sandboxed {
		key = "HOST_" + name
	}
	if d := env(key); filepath.IsAbs(d) {
		return filepath.Clean(d)
	}
	return filepath.Join(env("HOME"), fallback)
}

func configPath(env func(string) string, sandboxed bool) string {
	if p := env(envName("CONFIG")); filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(xdgDir(env, "XDG_CONFIG_HOME", ".config", sandboxed), projectName, FileName)
}

func statePath(env func(string) string, sandboxed bool) string {
	if p := env(envName("STATE")); filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(xdgDir(env, "XDG_STATE_HOME", ".local/state", sandboxed), projectName)
}
