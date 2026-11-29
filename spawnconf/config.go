// Package spawnconf is flatpark-spawn's host configuration,
// $XDG_CONFIG_HOME/flatpark-spawn/config.yaml, and what follows from it:
// the policy of one app (Resolve), where one command goes under that
// policy (Route), and the status file the host agent writes (ReadStatus).
// Pure Go, no cgo; besides the standard library it needs only
// gopkg.in/yaml.v3. The FlatPark manager and flatpark-spawn itself use it.
//
//	default: fallback              # the level of an app without apps.<id>
//	use_login_shell_path: true     # the login shell's PATH first
//	include_path: [/opt/tools/bin] # then these, in order
//	exclude_path: [/snap/bin]      # never searched, nor run from
//	shims: [nvim]                  # links made in the sandbox at app start
//	local: []                      # names that always stay in the sandbox
//	apps:
//	  com.visualstudio.code:
//	    level: listed              # off, explicit, listed, fallback, full
//	    forward: [git, gh]         # always to the host
//	    shims: [rg, -nvim]         # added to the global list; -name removes
//	    local: [python3]           # added to the global list; wins over forward
//
// Only the host agent acts on the file (and `flatpark-spawn check` run on
// the host): every app using flatpark-spawn shares the one file, whatever
// its own permissions. A missing file is the defaults. A file with an error
// is reported with its line; the agent then runs with the defaults
// (default: fallback, no lists), or as level explicit when the file names
// apps: or default: (it may have narrowed some app down, and a typo must
// not widen it again).
package spawnconf

import (
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// FileName is the configuration's name below $XDG_CONFIG_HOME/flatpark-spawn.
const FileName = "config.yaml"

// Keys, in the order the documentation lists them.
const (
	KeyDefault  = "default"
	KeyUseLogin = "use_login_shell_path"
	KeyInclude  = "include_path"
	KeyExclude  = "exclude_path"
	KeyShims    = "shims"
	KeyLocal    = "local"
	KeyApps     = "apps"

	// Below apps.<id>.
	KeyLevel   = "level"
	KeyForward = "forward"
)

var (
	keys    = []string{KeyDefault, KeyUseLogin, KeyInclude, KeyExclude, KeyShims, KeyLocal, KeyApps}
	appKeys = []string{KeyLevel, KeyForward, KeyLocal, KeyShims}
)

// Level is how much of an app's normal operation goes to the host; see
// DESIGN.md, 级别. Only Off versus the others is a security boundary.
type Level string

const (
	// Off: nothing; enable.sh sets nothing up and the agent denies every
	// request. The real switch is the app's talk-name permission.
	Off Level = "off"
	// Explicit: only shims and explicit calls (flatpark-spawn CMD,
	// host-spawn) run on the host.
	Explicit Level = "explicit"
	// Listed: Explicit plus the names (and paths) under forward.
	Listed Level = "listed"
	// Fallback: the sandbox's own command first; what it lacks, the host's.
	Fallback Level = "fallback"
	// Full: the host's command first (0.2).
	Full Level = "full"
)

// Levels in increasing order.
var Levels = []Level{Off, Explicit, Listed, Fallback, Full}

// DefaultLevel is the level of an app with neither apps.<id>.level nor a
// default: in the file.
const DefaultLevel = Fallback

// ParseLevel accepts the level's name.
func ParseLevel(s string) (Level, bool) {
	for _, l := range Levels {
		if string(l) == s {
			return l, true
		}
	}
	return "", false
}

// Config is a parsed configuration. The zero value is not the default; use
// Default.
type Config struct {
	Default           Level
	UseLoginShellPath bool
	IncludePath       []string // absolute, cleaned, in order, as written
	ExcludePath       []string // absolute, cleaned
	Shims             []string // valid names, duplicates removed
	Local             []string // valid names, duplicates removed
	// Apps by app id. Their lists are as written (duplicates removed):
	// "-name" entries in Shims and Local remove a global entry (Resolve).
	Apps map[string]App
	// Warnings are not errors: the file is used. Sorted by line.
	Warnings []Problem
}

// App is apps.<id>.
type App struct {
	Level   Level    // "" when not set: Config.Default
	Forward []string // command names and absolute host paths
	Local   []string // names, or -name
	Shims   []string // names, or -name
}

// Default is the configuration of a missing file.
func Default() Config { return Config{Default: DefaultLevel, UseLoginShellPath: true} }

// strict is what the agent runs with when the file has an error and names
// apps: or default:.
func strict() Config {
	c := Default()
	c.Default = Explicit
	return c
}

// Problem is one error (or warning) in the file, with its line (0: no line).
type Problem struct {
	Line int
	Msg  string
}

// Error is a configuration that cannot be used.
type Error struct {
	File     string
	Problems []Problem
	// Strict: the file names apps: or default:, so the configuration in
	// force is level explicit rather than the defaults.
	Strict bool
}

func (e *Error) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = e.Format(p)
	}
	return strings.Join(parts, "; ")
}

// Format is "file:line: message" (or "file: message").
func (e *Error) Format(p Problem) string { return FormatProblem(e.File, p) }

// FormatProblem is "file:line: message" (or "file: message").
func FormatProblem(file string, p Problem) string {
	if p.Line > 0 {
		return fmt.Sprintf("%s:%d: %s", file, p.Line, p.Msg)
	}
	return fmt.Sprintf("%s: %s", file, p.Msg)
}

// Path is where the configuration is read from on the host:
// FLATPARK_SPAWN_CONFIG when it is an absolute path (tests, trying a file
// out), else $XDG_CONFIG_HOME/flatpark-spawn/config.yaml, else
// ~/.config/.... Inside a sandbox use HostPaths.
func Path(env func(string) string) string {
	return configPath(env, false)
}

// Load reads file. A missing file is the defaults with exists false; a
// file that cannot be used is an *Error (or the read error) and the
// configuration to run with instead (see the package comment).
func Load(file, home string) (c Config, exists bool, err error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return Default(), false, nil
	}
	if err != nil {
		// Unreadable: what it says is unknown, so the narrow reading.
		return strict(), true, &Error{File: file, Problems: []Problem{{Msg: err.Error()}}, Strict: true}
	}
	c, err = Parse(b, file, home)
	return c, true, err
}

var (
	yamlLine = regexp.MustCompile(`^yaml: line (\d+): (.*)$`)
	// A line that starts a top-level apps: or default: key, also in a file
	// YAML cannot parse. Over-matching (an indented key of that name) only
	// errs on the narrow side.
	strictKey = regexp.MustCompile(`(?m)^[ \t]*["']?(apps|default)["']?[ \t]*:`)
)

// Parse parses the file's content; home expands a leading ~/. On an error
// it returns the configuration to run with instead and an *Error.
func Parse(data []byte, file, home string) (Config, error) {
	p := parser{c: Default(), file: file, home: home}
	p.parse(data)
	if len(p.problems) > 0 {
		sort.SliceStable(p.problems, func(i, j int) bool { return p.problems[i].Line < p.problems[j].Line })
		e := &Error{File: file, Problems: p.problems, Strict: strictKey.Match(data)}
		if e.Strict {
			return strict(), e
		}
		return Default(), e
	}
	p.warnExplicitForward()
	sort.SliceStable(p.c.Warnings, func(i, j int) bool { return p.c.Warnings[i].Line < p.c.Warnings[j].Line })
	return p.c, nil
}

type parser struct {
	c        Config
	file     string
	home     string
	problems []Problem
	// forwardLine: the line of each app's forward:, for the warning about
	// level explicit.
	forwardLine map[string]int
}

func (p *parser) add(line int, format string, a ...any) {
	p.problems = append(p.problems, Problem{line, fmt.Sprintf(format, a...)})
}

func (p *parser) parse(data []byte) {
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if !errors.Is(err, io.EOF) { // empty file: the defaults
			p.problems = append(p.problems, syntaxProblem(err))
		}
		return
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		p.add(extra.Line, "more than one YAML document")
	} else if !errors.Is(err, io.EOF) {
		p.problems = append(p.problems, syntaxProblem(err))
	}
	root := &doc
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	switch {
	case root.Kind == yaml.ScalarNode && root.Tag == "!!null":
		// only comments
	case root.Kind != yaml.MappingNode:
		p.add(root.Line, "the file must be a mapping of keys (%s)", strings.Join(keys, ", "))
	default:
		p.top(root)
	}
}

// pairs walks a mapping, reporting non-scalar and repeated keys.
func (p *parser) pairs(m *yaml.Node, where string, f func(k, v *yaml.Node)) {
	seen := map[string]int{}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		if k.Kind != yaml.ScalarNode {
			p.add(k.Line, "%sa key must be a plain word", where)
			continue
		}
		if first, dup := seen[k.Value]; dup {
			p.add(k.Line, "%s%q is set twice (first on line %d)", where, k.Value, first)
			continue
		}
		seen[k.Value] = k.Line
		f(k, v)
	}
}

func (p *parser) unknown(k *yaml.Node, where string, known []string) {
	msg := fmt.Sprintf("%sunknown key %q", where, k.Value)
	if s := suggest(k.Value, known); s != "" {
		msg += fmt.Sprintf(" (did you mean %s?)", s)
	} else {
		msg += " (known: " + strings.Join(known, ", ") + ")"
	}
	p.problems = append(p.problems, Problem{k.Line, msg})
}

func (p *parser) top(root *yaml.Node) {
	p.pairs(root, "", func(k, v *yaml.Node) {
		switch k.Value {
		case KeyDefault:
			if l, ok := p.level(v, KeyDefault); ok {
				p.c.Default = l
			}
		case KeyUseLogin:
			if v.Kind != yaml.ScalarNode || v.Tag != "!!bool" {
				p.add(v.Line, "%s must be true or false", KeyUseLogin)
				return
			}
			b, _ := strconv.ParseBool(strings.ToLower(v.Value))
			p.c.UseLoginShellPath = b
		case KeyInclude, KeyExclude:
			var dirs []string
			for _, it := range p.list(v, k.Value) {
				d, msg := absPath(it.Value, p.home)
				if msg != "" {
					p.add(it.Line, "%s: %q %s", k.Value, it.Value, msg)
					continue
				}
				dirs = append(dirs, d)
			}
			if k.Value == KeyInclude {
				p.c.IncludePath = dirs
			} else {
				p.c.ExcludePath = dirs
			}
		case KeyShims:
			p.c.Shims = p.names(v, KeyShims, false)
		case KeyLocal:
			p.c.Local = p.names(v, KeyLocal, false)
		case KeyApps:
			p.apps(v)
		default:
			p.unknown(k, "", keys)
		}
	})
}

func (p *parser) level(v *yaml.Node, key string) (Level, bool) {
	names := make([]string, len(Levels))
	for i, l := range Levels {
		names[i] = string(l)
	}
	// `off` is a YAML 1.1 boolean, but yaml.v3 reads YAML 1.2: a string.
	if v.Kind == yaml.ScalarNode && v.Tag == "!!str" {
		if l, ok := ParseLevel(v.Value); ok {
			return l, true
		}
		msg := fmt.Sprintf("%s: unknown level %q", key, v.Value)
		if s := suggest(v.Value, names); s != "" {
			msg += fmt.Sprintf(" (did you mean %s?)", s)
		} else {
			msg += " (one of " + strings.Join(names, ", ") + ")"
		}
		p.problems = append(p.problems, Problem{v.Line, msg})
		return "", false
	}
	p.add(v.Line, "%s must be one of %s", key, strings.Join(names, ", "))
	return "", false
}

func (p *parser) apps(v *yaml.Node) {
	if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
		return
	}
	if v.Kind != yaml.MappingNode {
		p.add(v.Line, "%s must be a mapping of app ids (com.example.App: {level: listed})", KeyApps)
		return
	}
	p.c.Apps = map[string]App{}
	p.forwardLine = map[string]int{}
	p.pairs(v, "apps: ", func(k, v *yaml.Node) {
		id := k.Value
		if !ValidAppID(id) {
			p.add(k.Line, "apps: %q is not a Flatpak app id (like com.example.App)", id)
			return
		}
		var app App
		where := "apps." + id + ": "
		switch {
		case v.Kind == yaml.ScalarNode && v.Tag == "!!null":
		case v.Kind != yaml.MappingNode:
			p.add(v.Line, "apps.%s must be a mapping (%s)", id, strings.Join(appKeys, ", "))
			return
		default:
			p.pairs(v, where, func(k, v *yaml.Node) {
				key := "apps." + id + "." + k.Value
				switch k.Value {
				case KeyLevel:
					if l, ok := p.level(v, key); ok {
						app.Level = l
					}
				case KeyForward:
					app.Forward = p.forward(v, key)
					p.forwardLine[id] = k.Line
				case KeyLocal:
					app.Local = p.names(v, key, true)
				case KeyShims:
					app.Shims = p.names(v, key, true)
				default:
					p.unknown(k, where, appKeys)
				}
			})
		}
		p.c.Apps[id] = app
	})
}

// names reads a list of command names; with minus, "-name" too.
func (p *parser) names(v *yaml.Node, key string, minus bool) []string {
	var out []string
	have := map[string]bool{}
	for _, it := range p.list(v, key) {
		if msg := nameEntry(it.Value, minus); msg != "" {
			p.add(it.Line, "%s: %q%s", key, it.Value, msg)
			continue
		}
		if !have[it.Value] {
			have[it.Value] = true
			out = append(out, it.Value)
		}
	}
	return out
}

// nameEntry checks one entry of shims or local: "" when it is fine, else
// the rest of the message after the quoted entry. With minus, "-name"
// (apps.<id>) is fine too.
func nameEntry(e string, minus bool) string {
	name := e
	if minus {
		name = strings.TrimPrefix(name, "-")
	} else if strings.HasPrefix(name, "-") && ValidName(name[1:]) {
		return ": -name removes a global entry, only below apps.<id>"
	}
	if !ValidName(name) || !plain(name) {
		return " is not a command name (no '/', not . or .., no spaces)"
	}
	return ""
}

// forwardEntry checks one entry of apps.<id>.forward and returns it as
// Config has it (a path expanded and cleaned), or "" and the rest of the
// message after the quoted entry.
func forwardEntry(e, home string) (string, string) {
	switch {
	case strings.HasPrefix(e, "-"):
		return "", ": there is no global forward list to remove from"
	case strings.HasPrefix(e, "/") || strings.HasPrefix(e, "~"):
		d, msg := absPath(e, home)
		if msg != "" {
			return "", " " + msg
		}
		if d == "/app" || strings.HasPrefix(d, "/app/") {
			return "", ": running /app programs on the host is not supported in this version"
		}
		if !plain(d) || d == "/" {
			return "", " is not a usable path"
		}
		return d, ""
	case !ValidName(e) || !plain(e):
		return "", " is not a command name or an absolute path"
	}
	return e, ""
}

// forward reads apps.<id>.forward: names and absolute host paths.
func (p *parser) forward(v *yaml.Node, key string) []string {
	var out []string
	have := map[string]bool{}
	for _, it := range p.list(v, key) {
		e, msg := forwardEntry(it.Value, p.home)
		if msg != "" {
			p.add(it.Line, "%s: %q%s", key, it.Value, msg)
			continue
		}
		if !have[e] {
			have[e] = true
			out = append(out, e)
		}
	}
	return out
}

func (p *parser) warnExplicitForward() {
	for id, app := range p.c.Apps {
		level := app.Level
		if level == "" {
			level = p.c.Default
		}
		if level == Explicit && len(app.Forward) > 0 {
			p.c.Warnings = append(p.c.Warnings, Problem{p.forwardLine[id],
				fmt.Sprintf("apps.%s.forward is ignored: level explicit forwards nothing by name (use listed)", id)})
		}
	}
}

func syntaxProblem(err error) Problem {
	msg := err.Error()
	if m := yamlLine.FindStringSubmatch(msg); m != nil {
		n, _ := strconv.Atoi(m[1])
		return Problem{n, "YAML syntax: " + m[2]}
	}
	return Problem{0, "YAML syntax: " + strings.TrimPrefix(msg, "yaml: ")}
}

// list reads a list of scalars; an empty value is an empty list.
func (p *parser) list(v *yaml.Node, key string) []*yaml.Node {
	if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
		return nil
	}
	if v.Kind != yaml.SequenceNode {
		p.add(v.Line, "%s must be a list (one \"- item\" per line, or [a, b])", key)
		return nil
	}
	var out []*yaml.Node
	for _, it := range v.Content {
		switch {
		case it.Kind != yaml.ScalarNode:
			p.add(it.Line, "%s: each item must be a single string", key)
		case it.Tag == "!!null" || it.Tag == "!!bool":
			p.add(it.Line, "%s: %q is not a string (quote it if you mean it)", key, it.Value)
		default:
			out = append(out, it)
		}
	}
	return out
}

// absPath expands ~/ and checks that the result is absolute; it is cleaned
// but symlinks are not resolved (an exclude_path names that literal
// directory).
func absPath(s, home string) (string, string) {
	switch {
	case s == "~" || strings.HasPrefix(s, "~/"):
		if !filepath.IsAbs(home) {
			return "", "uses ~ but HOME is not set"
		}
		s = home + s[1:]
	case strings.HasPrefix(s, "~"):
		return "", "is not supported (only ~/ for your own home)"
	case !filepath.IsAbs(s):
		return "", "is not an absolute path (start with / or ~/)"
	}
	return filepath.Clean(s), ""
}

// ValidName is a command name: what preload/route.c's fps_valid_name
// accepts.
func ValidName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsRune(name, '/') && len(name) < 200
}

// plain: no spaces or control characters. Names in the lists also end up
// one per line in the sandbox's policy file.
func plain(s string) bool {
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

// ValidAppID is a Flatpak application id as flatpak accepts it: at most
// 255 bytes, at least three dot-separated elements of [A-Za-z0-9_-] that do
// not start with a digit, '-' only in the last element.
func ValidAppID(id string) bool {
	if id == "" || len(id) > 255 {
		return false
	}
	elems := strings.Split(id, ".")
	if len(elems) < 3 {
		return false
	}
	for i, e := range elems {
		if e == "" || (e[0] >= '0' && e[0] <= '9') {
			return false
		}
		for _, c := range e {
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_':
			case c == '-' && i == len(elems)-1:
			default:
				return false
			}
		}
	}
	return true
}

func suggest(k string, known []string) string {
	best, bestD := "", 4
	for _, kn := range known {
		if d := distance(strings.ToLower(k), kn); d < bestD {
			best, bestD = kn, d
		}
	}
	return best
}

// distance is the Levenshtein distance.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// SearchPath is where the agent looks for bare names, as a PATH value:
//
//	dedupe((use_login_shell_path ? loginPath : []) ++ include_path) − exclude_path
//
// Duplicates keep their first place. Entries of the login PATH are kept as
// written (an empty or relative one too: the host command may rely on it;
// the agent's own lookup skips them) and compared in their cleaned form.
// With nothing configured it is the login PATH itself, unchanged, as in
// 0.1.
func (c Config) SearchPath(loginPath string) string {
	if c.UseLoginShellPath && len(c.IncludePath) == 0 && len(c.ExcludePath) == 0 {
		return loginPath
	}
	var in []string
	if c.UseLoginShellPath && loginPath != "" {
		in = append(in, filepath.SplitList(loginPath)...)
	}
	in = append(in, c.IncludePath...)
	excluded := map[string]bool{}
	for _, d := range c.ExcludePath {
		excluded[d] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range in {
		key := d
		if d != "" {
			key = filepath.Clean(d)
		}
		if seen[key] || excluded[key] {
			continue
		}
		seen[key] = true
		out = append(out, d)
	}
	return strings.Join(out, string(filepath.ListSeparator))
}

// Excluded reports whether an absolute target lies in a directory of
// exclude_path or below one (no symlinks resolved).
func (c Config) Excluded(target string) bool {
	if !filepath.IsAbs(target) {
		return false
	}
	t := filepath.Clean(target)
	for _, d := range c.ExcludePath {
		if d == "/" || strings.HasPrefix(t, d+"/") {
			return true
		}
	}
	return false
}

// Fingerprint identifies the file's state for the sandbox's caches: its
// modification time and size, "" when there is no file.
func Fingerprint(file string) string {
	st, err := os.Stat(file)
	if err != nil {
		return ""
	}
	h := fnv.New64a()
	fmt.Fprintf(h, "%s %d %d", file, st.ModTime().UnixNano(), st.Size())
	return strconv.FormatUint(h.Sum64(), 16)
}
