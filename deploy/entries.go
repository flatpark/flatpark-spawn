package deploy

import (
	"bufio"
	"bytes"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/flatpark/gate/gateconf"
	"github.com/flatpark/gate/internal/names"
)

// Groups of a Flatpak override (GKeyFile).
const (
	GroupContext     = "Context"
	GroupSessionBus  = "Session Bus Policy"
	GroupEnvironment = "Environment"
	// KeyFilesystems is the Context key of --filesystem (a list).
	KeyFilesystems = "filesystems"
)

// TalkName is the D-Bus name gate needs (HostCommand).
const TalkName = "org.freedesktop.Flatpak"

// The switch's own variables. FLATPARK_GATE_TALK and FLATPARK_GATE_FS
// say which entries the switch added that do not name ROOT, so that
// turning it off (or leaving full) removes those and nothing a user or
// the app's manifest gave.
var (
	envEnable = names.Env("ENABLE")
	envRoot   = names.Env("ROOT")
	envCache  = names.Env("CACHE")
	envShims  = names.Env("SHIMS")
	envTalk   = names.Env("TALK")
	// envFS lists the filesystem entries the switch added at level full,
	// separated by ',' ("home,/tmp"; 0.4 previews wrote "host,/tmp").
	envFS = names.Env("FS")
)

const (
	envPreload      = "LD_PRELOAD"
	envZypakPreload = "ZYPAK_LD_PRELOAD"
	envTmpdir       = "TMPDIR"
	envBashFunc     = "BASH_FUNC_command_not_found_handle%%"
)

// fullFilesystems are what level full adds: the home directory, where a
// host command's files mostly are (the project an IDE has open), and the
// host's /tmp, which no other grant shares.
var fullFilesystems = []string{"home", "/tmp"}

// Entry is one entry of an app's user-level override:
//
//	{Context, filesystems, ITEM}       --filesystem=ITEM (one list item)
//	{Session Bus Policy, NAME, talk}   --talk-name=NAME
//	{Environment, VAR, VALUE}          --env=VAR=VALUE
type Entry struct {
	Group, Key, Value string
}

// Flag is the entry as a `flatpak override` option.
func (e Entry) Flag() string {
	switch e.Group {
	case GroupContext:
		if e.Key == KeyFilesystems {
			return "--filesystem=" + e.Value
		}
	case GroupSessionBus:
		if e.Value == "talk" {
			return "--talk-name=" + e.Key
		}
	case GroupEnvironment:
		return "--env=" + e.Key + "=" + e.Value
	}
	return fmt.Sprintf("[%s] %s=%s", e.Group, e.Key, e.Value)
}

// Metadata is what Entries needs of an app's metadata (`flatpak info -m`,
// or <deploy>/metadata): its environment and permissions as the manifest
// gives them.
type Metadata struct {
	Env         map[string]string
	Filesystems []string
	// Talks: the app may talk to org.freedesktop.Flatpak by itself (its
	// name, a name.* above it, or the whole session bus).
	Talks bool
}

// ParseMetadata reads an app's metadata keyfile.
func ParseMetadata(b []byte) Metadata {
	m := Metadata{Env: map[string]string{}}
	kf := parseKeyfile(b)
	for _, kv := range kf.keys(GroupEnvironment) {
		m.Env[kv[0]] = kv[1]
	}
	m.Filesystems = kf.list(GroupContext, KeyFilesystems)
	m.Talks = talks(b)
	return m
}

// talks reads the session bus access to org.freedesktop.Flatpak from
// keyfile permissions: talk or own, by its name or a name.* above it, or
// the whole session bus.
func talks(perms []byte) bool {
	group := ""
	sc := bufio.NewScanner(bytes.NewReader(perms))
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(l, "[") && strings.HasSuffix(l, "]") {
			group = l[1 : len(l)-1]
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		switch group {
		case GroupContext:
			if k == "sockets" {
				for _, s := range strings.Split(v, ";") {
					if s == "session-bus" {
						return true
					}
				}
			}
		case GroupSessionBus:
			if v != "talk" && v != "own" {
				continue
			}
			if k == TalkName {
				return true
			}
			if p, ok := strings.CutSuffix(k, ".*"); ok && strings.HasPrefix(TalkName, p+".") {
				return true
			}
		}
	}
	return false
}

// hasFilesystem: list grants item (with any suffix: host, host:rw).
func hasFilesystem(list []string, item string) bool {
	for _, f := range list {
		if f == item || strings.HasPrefix(f, item+":") {
			return true
		}
	}
	return false
}

// display is how a path goes into a filesystem entry: ~/... below $HOME.
func (d *Deploy) display(p string) string {
	if d.Home != "" && d.Home != "/" && strings.HasPrefix(p, d.Home+"/") {
		return "~/" + p[len(d.Home)+1:]
	}
	return p
}

// expand undoes display.
func (d *Deploy) expand(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok && d.Home != "" {
		return filepath.Join(d.Home, rest)
	}
	return p
}

// checkPaths: ROOT and $HOME as override entries can carry them.
func (d *Deploy) checkPaths() error {
	if !filepath.IsAbs(d.Root) {
		return fmt.Errorf("ROOT %q is not an absolute path", d.Root)
	}
	if strings.ContainsAny(d.Root, ";:,\n'\\") {
		return fmt.Errorf("ROOT %q has a character an override entry cannot carry (; : , ' \\ or a newline)", d.Root)
	}
	return nil
}

// ShellWord is path as one word for the shell: as is when it has nothing
// special, else in single quotes ("" for a path with a single quote). The
// preload library's shell_word follows the same rule.
func ShellWord(path string) string {
	plain := true
	for _, c := range path {
		if c == '\'' {
			return ""
		}
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("/._+-@%:,=", c)) {
			plain = false
		}
	}
	if plain {
		return path
	}
	return "'" + path + "'"
}

// BashHandler is the value of BASH_FUNC_command_not_found_handle%% for a
// helper: bash's fallback asks gate (--x-shell).
func BashHandler(helper string) string {
	return "() { " + ShellWord(helper) + " " + names.ModeShell + ` "${0##*/}" "$@"; }`
}

// Entries are the override entries that switch gate on for app,
// with the payload of version, at level (the app's effective level; full
// adds the home directory and /tmp). md is the app's metadata: a talk-name its
// manifest already has is not written again, and its LD_PRELOAD and
// ZYPAK_LD_PRELOAD are kept after the library (an override replaces the
// manifest's value). Nothing is written: Parkland puts them into the
// override with its own override layer, the CLI and rpak with
// WriteOverride.
func (d *Deploy) Entries(app, version string, md Metadata, level gateconf.Level) ([]Entry, error) {
	if !gateconf.ValidAppID(app) {
		return nil, fmt.Errorf("%q is not a Flatpak app id", app)
	}
	if !validVersion(version) {
		return nil, fmt.Errorf("%q is not a payload version", version)
	}
	if err := d.checkPaths(); err != nil {
		return nil, err
	}
	fsEntry := func(v string) Entry { return Entry{GroupContext, KeyFilesystems, v} }
	env := func(k, v string) Entry { return Entry{GroupEnvironment, k, v} }
	lib := d.Lib(version)
	preload := func(k string) Entry {
		v := lib
		if old := md.Env[k]; old != "" {
			v += ":" + old
		}
		return env(k, v)
	}
	out := []Entry{
		fsEntry(d.display(d.PayloadDir(version)) + ":ro"),
		fsEntry(d.display(d.AppDir(app)) + ":create"),
	}
	if level == gateconf.Full {
		var added []string
		for _, f := range fullFilesystems {
			if !hasFilesystem(md.Filesystems, f) && (f != "home" || !hasFilesystem(md.Filesystems, "host")) {
				out = append(out, fsEntry(f))
				added = append(added, f)
			}
		}
		if len(added) > 0 {
			out = append(out, env(envFS, strings.Join(added, ",")))
		}
	}
	if !md.Talks {
		out = append(out, Entry{GroupSessionBus, TalkName, "talk"}, env(envTalk, "1"))
	}
	out = append(out,
		env(envEnable, "1"),
		env(envRoot, d.Root),
		env(envCache, d.AppDir(app)),
		env(envShims, d.ShimDir(app, version)),
		preload(envPreload),
		preload(envZypakPreload),
		env(envTmpdir, fmt.Sprintf("/run/user/%d/app/%s", d.UID, app)),
	)
	if h := BashHandler(d.Helper(version)); ShellWord(d.Helper(version)) != "" {
		out = append(out, env(envBashFunc, h))
	}
	return out, nil
}

// inRoot: p (an absolute path, or ~/...) is ROOT or below it.
func (d *Deploy) inRoot(p string) bool {
	p = filepath.Clean(d.expand(p))
	return p == d.Root || strings.HasPrefix(p, d.Root+"/")
}

var tmpdirRe = regexp.MustCompile(`^/run/user/[0-9]+/app/[^/]+$`)

// Owned tells whether an override entry is one the switch writes, by the
// entry alone: a filesystem below ROOT, a FLATPARK_GATE_* variable, a
// preload list or bash handler naming ROOT, TMPDIR of the app's runtime
// directory. The talk-name and level full's host and /tmp are the
// switch's only when FLATPARK_GATE_TALK and FLATPARK_GATE_FS say so in
// the same file (OwnedIn).
func (d *Deploy) Owned(group, key, value string) bool {
	switch group {
	case GroupContext:
		if key == KeyFilesystems {
			path, _, _ := strings.Cut(value, ":")
			return d.inRoot(path)
		}
	case GroupEnvironment:
		switch {
		case strings.HasPrefix(key, names.EnvPrefix+"_"):
			return true
		case key == envPreload || key == envZypakPreload:
			for _, p := range strings.Split(value, ":") {
				if p != "" && d.inRoot(p) {
					return true
				}
			}
		case key == envBashFunc:
			return strings.Contains(value, d.Root+"/")
		case key == envTmpdir:
			return tmpdirRe.MatchString(value)
		}
	}
	return false
}

// OwnedIn lists the switch's entries in an override file's content (those
// of the old name as today's, rename.go).
func (d *Deploy) OwnedIn(override []byte) []Entry {
	kf := parseKeyfile(override)
	d.renameOld(kf)
	on := d.switchedOn(kf)
	var out []Entry
	marked := map[string]bool{}
	if v, ok := kf.get(GroupEnvironment, envFS); ok {
		for _, f := range strings.Split(v, ",") {
			marked[f] = true
		}
	}
	for _, f := range kf.list(GroupContext, KeyFilesystems) {
		if d.Owned(GroupContext, KeyFilesystems, f) || marked[f] {
			out = append(out, Entry{GroupContext, KeyFilesystems, f})
		}
	}
	if v, ok := kf.get(GroupSessionBus, TalkName); ok {
		if t, _ := kf.get(GroupEnvironment, envTalk); t == "1" {
			out = append(out, Entry{GroupSessionBus, TalkName, v})
		}
	}
	for _, kv := range kf.keys(GroupEnvironment) {
		if kv[0] == envTmpdir && !on {
			continue
		}
		if d.Owned(GroupEnvironment, kv[0], kv[1]) {
			out = append(out, Entry{GroupEnvironment, kv[0], kv[1]})
		}
	}
	return out
}

// switchedOn: the file has the switch (FLATPARK_GATE_ENABLE=1 and
// FLATPARK_GATE_ROOT naming this ROOT).
func (d *Deploy) switchedOn(kf *keyfile) bool {
	e, _ := kf.get(GroupEnvironment, envEnable)
	r, _ := kf.get(GroupEnvironment, envRoot)
	return e == "1" && filepath.Clean(r) == d.Root
}

// versionIn is the payload version the file's switch points at ("" none).
func (d *Deploy) versionIn(kf *keyfile) string {
	for _, f := range kf.list(GroupContext, KeyFilesystems) {
		path, mode, _ := strings.Cut(f, ":")
		p := filepath.Clean(d.expand(path))
		if mode == "ro" && filepath.Dir(p) == d.Root && validVersion(filepath.Base(p)) {
			return filepath.Base(p)
		}
	}
	return ""
}
