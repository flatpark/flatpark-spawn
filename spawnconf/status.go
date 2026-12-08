package spawnconf

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// StatusDir is the directory of the status files below the state
// directory: <state>/status/<app-id>.json.
const StatusDir = "status"

// Status is what the host agent last found for one app, written to
// <state>/status/<app-id>.json (atomically) for `flatpark-spawn check` and
// Parkland, which runs sandboxed and cannot look on the host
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

// Paths are flatpark-spawn's files on the host, all below ROOT
// (README, The switch and the payload): the Flatpak user directory's flatpark-spawn/,
// which Flatpak hides from every app.
type Paths struct {
	// Root is ROOT.
	Root string
	// Config is ROOT/config.yaml.
	Config string
	// State is the directory the status files are below: ROOT, with
	// ROOT/status/<app-id>.json.
	State string
}

// PathsIn are the paths below root.
func PathsIn(root string) Paths {
	return Paths{Root: root, Config: filepath.Join(root, FileName), State: root}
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
// app (or not since 0.4).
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

// HostPaths locates ROOT and the files below it from this process's
// environment, on the host and inside a sandbox (Parkland) alike
// (RootPath).
func HostPaths(env func(string) string) Paths { return PathsIn(RootPath(env)) }

// RootPath is ROOT: FLATPARK_SPAWN_ROOT when it is an absolute path
// (tests, and the apps flatpark-spawn is switched on for, whose override
// names it), else FlatpakUserDir/flatpark-spawn.
func RootPath(env func(string) string) string {
	if p := env(envName("ROOT")); filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(FlatpakUserDir(env), projectName)
}

// FlatpakUserDir is the user's Flatpak installation as flatpak on the host
// finds it: FLATPAK_USER_DIR, else $XDG_DATA_HOME/flatpak, else
// ~/.local/share/flatpak. Inside a sandbox (FLATPAK_ID set) the host's
// XDG_DATA_HOME is HOST_XDG_DATA_HOME (Flatpak sets it when the host has
// one); $HOME is the same path inside and out.
func FlatpakUserDir(env func(string) string) string {
	if d := env("FLATPAK_USER_DIR"); filepath.IsAbs(d) {
		return filepath.Clean(d)
	}
	key := "XDG_DATA_HOME"
	if env("FLATPAK_ID") != "" {
		key = "HOST_XDG_DATA_HOME"
	}
	if d := env(key); filepath.IsAbs(d) {
		return filepath.Join(d, "flatpak")
	}
	return filepath.Join(env("HOME"), ".local/share/flatpak")
}

// LegacyConfigPath is where 0.2 and 0.3 kept config.yaml on the host:
// $XDG_CONFIG_HOME/flatpark-spawn/config.yaml, else ~/.config/....
func LegacyConfigPath(env func(string) string) string {
	dir := env("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(env("HOME"), ".config")
	}
	return filepath.Join(dir, projectName, FileName)
}

// MigrateConfig moves a config.yaml of 0.3 into ROOT, on the host: when
// ROOT/config.yaml does not exist and the old file does, the old file is
// copied (a temporary file, then rename) and renamed to config.yaml.moved.
// It does nothing inside a sandbox, and nothing when FLATPARK_SPAWN_ROOT
// names another ROOT (a test's must never take the user's file). moved
// tells whether it moved one.
func MigrateConfig(env func(string) string) (moved bool, err error) {
	if env("FLATPAK_ID") != "" || env(envName("ROOT")) != "" {
		return false, nil
	}
	dst := HostPaths(env).Config
	if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	src := LegacyConfigPath(env)
	b, err := os.ReadFile(src)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+FileName+".*.tmp")
	if err != nil {
		return false, err
	}
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		// Not over a file another process has made meanwhile.
		err = os.Link(tmp.Name(), dst)
	}
	os.Remove(tmp.Name())
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, os.Rename(src, src+".moved")
}
