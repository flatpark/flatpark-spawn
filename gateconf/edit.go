package gateconf

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// Edit changes config.yaml the way a user would by hand: in place, keeping
// the comments, the order of the keys and the layout of everything it does
// not change, for `gate set` and Parkland.
//
// The operations: set or clear default: (SetLevel, ClearLevel with app
// ""), set or clear apps.<id>.level (clearing: the app follows default:
// again), add a name to or remove one from forward, local or shims, global
// (app "") or of one app (Add, Remove), add a directory to or remove one
// from include_path or exclude_path (Add, Remove with app ""), set
// use_login_shell_path (UseLogin), and remove apps.<id> as a whole
// (DeleteApp). For an app:
//   - Remove of a name the app inherits from the global list writes
//     "-name" in the app's list; of a name the app lists itself, deletes
//     it (both, when both apply).
//   - Add of a name the app's "-name" removes deletes the "-name" (and
//     lists the name only when the global list does not have it).
//   - A list of the app that becomes empty is deleted, and so is the app
//     when nothing is left in it (an empty apps.<id> would still count as
//     configured, Effective.Configured). A global list that becomes empty
//     stays, as [], with its comments.
//
// New keys go after the last key of their mapping, indented like their
// siblings (or by the file's indentation step, 2 when it has none); new
// lists are written as [a, b]. A file that does not exist is made, with a
// comment pointing to the documentation.

// OpKind is what an Op does.
type OpKind int

const (
	OpSetLevel OpKind = iota + 1
	OpClearLevel
	OpAdd
	OpRemove
	OpDeleteApp
	OpUseLogin
)

// Op is one change. App "" is the global settings (default: for the
// level); List is KeyForward, KeyLocal, KeyShims or, global only,
// KeyInclude or KeyExclude, whose Name is a directory. On is UseLogin's.
type Op struct {
	Kind  OpKind
	App   string
	Level Level
	List  string
	Name  string
	On    bool
}

// SetLevel sets apps.<app>.level, or default: when app is "".
func SetLevel(app string, l Level) Op { return Op{Kind: OpSetLevel, App: app, Level: l} }

// ClearLevel removes apps.<app>.level (the app follows default: again), or
// default: itself when app is "" (level fallback).
func ClearLevel(app string) Op { return Op{Kind: OpClearLevel, App: app} }

// UseLogin sets use_login_shell_path.
func UseLogin(on bool) Op { return Op{Kind: OpUseLogin, On: on} }

// Add adds name to a list (KeyForward, KeyLocal, KeyShims) of app, or to a
// global list when app is "" (local, shims, include_path, exclude_path).
func Add(app, list, name string) Op { return Op{Kind: OpAdd, App: app, List: list, Name: name} }

// Remove takes name out of a list of app, or of a global list.
func Remove(app, list, name string) Op { return Op{Kind: OpRemove, App: app, List: list, Name: name} }

// DeleteApp removes apps.<app> with everything in it.
func DeleteApp(app string) Op { return Op{Kind: OpDeleteApp, App: app} }

// where is "default"/"apps.<id>.level" and the like, for messages.
func (o Op) where() string {
	key := o.List
	if o.Kind == OpUseLogin {
		return KeyUseLogin
	}
	if o.Kind == OpSetLevel || o.Kind == OpClearLevel {
		key = KeyLevel
		if o.App == "" {
			return KeyDefault
		}
	}
	if o.App == "" {
		return key
	}
	if o.Kind == OpDeleteApp {
		return "apps." + o.App
	}
	return "apps." + o.App + "." + key
}

func (o Op) String() string {
	switch o.Kind {
	case OpSetLevel:
		return o.where() + "=" + string(o.Level)
	case OpClearLevel:
		return "clear " + o.where()
	case OpAdd:
		return o.where() + "+=" + o.Name
	case OpRemove:
		return o.where() + "-=" + o.Name
	case OpDeleteApp:
		return "delete " + o.where()
	case OpUseLogin:
		return fmt.Sprintf("%s=%t", o.where(), o.On)
	}
	return fmt.Sprintf("op %d", int(o.Kind))
}

var (
	// ErrConflict: the file is no longer what the caller read
	// (EditOptions.Expect), or changed while Edit was writing it. Nothing
	// was written; read it again.
	ErrConflict = errors.New("the configuration changed since it was read")
	// ErrInvalidFile: the file has an error (Parse fails; errors.As finds
	// the *Error). Edit does not change a file it cannot fully read.
	ErrInvalidFile = errors.New("the configuration has errors and was not changed")
	// ErrBadOp: an Op that cannot be applied (an invalid app id, level,
	// list or name).
	ErrBadOp = errors.New("invalid change")
	// ErrLayout: the file is valid but the part to change is written in a
	// form Edit does not change in place (a block scalar, a tag, an
	// anchor), or the result would not read back as meant. Nothing was
	// written.
	ErrLayout = errors.New("cannot be changed in place; edit the file by hand")
)

// StampMissing is the Stamp of a file that does not exist.
const StampMissing = "none"

// Stamp identifies a version of the file for Edit's check against
// concurrent changes: the SHA-256 of its content. (Fingerprint, the
// modification time and size, is for the sandbox's caches; it can miss a
// change of the same size within the file system's time resolution.)
func Stamp(data []byte, exists bool) string {
	if !exists {
		return StampMissing
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// LoadStamp is Load plus the Stamp of the very content it parsed: pass it
// to Edit as EditOptions.Expect. On a read error other than a missing file
// the stamp is "".
func LoadStamp(file, home string) (c Config, exists bool, stamp string, err error) {
	data, exists, err := readFile(file)
	if err != nil {
		return strict(), true, "", &Error{File: file, Problems: []Problem{{Msg: err.Error()}}, Strict: true}
	}
	stamp = Stamp(data, exists)
	if !exists {
		return Default(), false, stamp, nil
	}
	c, err = Parse(data, file, home)
	return c, true, stamp, err
}

func readFile(file string) ([]byte, bool, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return b, err == nil, err
}

// EditOptions are Edit's.
type EditOptions struct {
	// Home expands a leading ~/ (as for Load).
	Home string
	// Expect, when not "", is the Stamp of the file as the caller read it
	// (LoadStamp, or Result.Stamp of the previous Edit): when the file no
	// longer has it, Edit returns ErrConflict and writes nothing.
	Expect string
	// DryRun computes the Result without writing.
	DryRun bool
}

// Change is what one Op did.
type Change struct {
	Op Op
	// Text: what changed ("apps.com.example.App.level: explicit → listed"),
	// or, with NoOp, why nothing did.
	Text string
	NoOp bool
}

// Result is what Edit did.
type Result struct {
	File    string
	Changes []Change
	// Changed: the content changed. Created: the file was made. Written:
	// it is on disk (not with DryRun, nor when nothing changed).
	Changed, Created, Written bool
	// Stamp of the file as it is now on disk.
	Stamp string
	// The configuration before and after.
	Before, After Config
}

// Effect is what the edit means for one app (any app id, configured in the
// file or not: one without apps.<id> follows default:).
func (r Result) Effect(appID string) Effect { return Compare(r.Before, r.After, appID) }

// Apps are the app ids the operations name, once each, in order.
func (r Result) Apps() []string {
	var out []string
	for _, c := range r.Changes {
		if c.Op.App != "" && !contains(out, c.Op.App) {
			out = append(out, c.Op.App)
		}
	}
	return out
}

const newFileHeader = `# gate: which commands apps run on the host (levels, lists, shims).
# https://github.com/flatpark/gate#configuration-and-shims

`

// Edit applies ops to file, all or none: it reads the file, refuses one
// that does not parse (ErrInvalidFile) or has changed since the caller read
// it (ErrConflict, see EditOptions.Expect), applies the operations in
// order, checks that the result reads back as exactly the configuration
// they mean, and replaces the file atomically (a temporary file in the
// same directory, renamed over it; the file's permission bits are kept, a
// new file is 0644 and its directory is made). A symlinked file is written
// where the link points. Nothing is written when nothing changes.
func Edit(file string, o EditOptions, ops ...Op) (Result, error) {
	target := resolveLinks(file)
	data, exists, err := readFile(target)
	if err != nil {
		return Result{File: file}, err
	}
	stamp := Stamp(data, exists)
	if o.Expect != "" && o.Expect != stamp {
		return Result{File: file, Stamp: stamp}, fmt.Errorf("%s: %w", file, ErrConflict)
	}
	out, res, err := EditBytes(file, data, exists, o.Home, ops...)
	res.File, res.Stamp = file, stamp
	if err != nil || !res.Changed || o.DryRun {
		return res, err
	}
	if err := writeAtomic(target, out, stamp); err != nil {
		return res, err
	}
	res.Written, res.Stamp = true, Stamp(out, true)
	return res, nil
}

// resolveLinks follows symlinks to the file they name, which need not
// exist (a dotfile manager's link to a file not made yet).
func resolveLinks(file string) string {
	for range 40 {
		st, err := os.Lstat(file)
		if err != nil || st.Mode()&fs.ModeSymlink == 0 {
			return file
		}
		to, err := os.Readlink(file)
		if err != nil {
			return file
		}
		if !filepath.IsAbs(to) {
			to = filepath.Join(filepath.Dir(file), to)
		}
		file = to
	}
	return file
}

func writeAtomic(file string, data []byte, stamp string) error {
	mode := fs.FileMode(0o644)
	if st, err := os.Stat(file); err == nil {
		mode = st.Mode().Perm()
	}
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(file)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			os.Remove(tmp)
		}
	}()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// Someone else (an editor, Parkland, another set) may have written
	// it meanwhile: theirs wins. The window left is the rename itself.
	cur, exists, err := readFile(file)
	if err != nil {
		return err
	}
	if Stamp(cur, exists) != stamp {
		return fmt.Errorf("%s: %w", file, ErrConflict)
	}
	if err := os.Rename(tmp, file); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// EditBytes is Edit on a file's content (exists false: no file yet), without
// reading or writing anything: the new content and the Result (without
// Stamp). file only names the file in messages.
func EditBytes(file string, data []byte, exists bool, home string, ops ...Op) ([]byte, Result, error) {
	res := Result{File: file, Before: Default()}
	if exists {
		c, err := Parse(data, file, home)
		if err != nil {
			return nil, res, fmt.Errorf("%w: %w", ErrInvalidFile, err)
		}
		res.Before = c
	}
	for _, op := range ops {
		if err := op.check(home); err != nil {
			return nil, res, fmt.Errorf("%w: %s: %s", ErrBadOp, op, err)
		}
	}
	e := &editor{src: data, cfg: clone(res.Before), file: file, home: home}
	if !exists {
		e.src = []byte(newFileHeader)
	}
	for _, op := range ops {
		ch, err := e.apply(op)
		if err != nil {
			return nil, res, err
		}
		res.Changes = append(res.Changes, ch)
		res.Changed = res.Changed || !ch.NoOp
	}
	if !res.Changed {
		res.After = res.Before
		return data, res, nil
	}
	after, err := Parse(e.src, file, home)
	if err != nil { // verified after each op; cannot happen
		return nil, res, fmt.Errorf("%s: %w (%v)", file, ErrLayout, err)
	}
	res.After, res.Created = after, !exists
	return e.src, res, nil
}

func (o Op) check(home string) error {
	if o.App != "" && !ValidAppID(o.App) {
		return fmt.Errorf("%q is not a Flatpak app id (like com.example.App)", o.App)
	}
	switch o.Kind {
	case OpSetLevel:
		if _, ok := ParseLevel(string(o.Level)); !ok {
			return fmt.Errorf("unknown level %q", o.Level)
		}
	case OpClearLevel:
	case OpUseLogin:
		if o.App != "" {
			return errors.New("use_login_shell_path is global")
		}
	case OpDeleteApp:
		if o.App == "" {
			return errors.New("no app id")
		}
	case OpAdd, OpRemove:
		switch o.List {
		case KeyForward:
			if o.App == "" {
				return errors.New("forward is set per app (apps.<id>.forward); there is no global forward list")
			}
			if _, msg := forwardEntry(o.Name, home); msg != "" {
				return fmt.Errorf("%q%s", o.Name, msg)
			}
		case KeyLocal, KeyShims:
			if strings.HasPrefix(o.Name, "-") && ValidName(o.Name[1:]) {
				return fmt.Errorf("%q: remove %s instead; -name is written for you", o.Name, o.Name[1:])
			}
			if msg := nameEntry(o.Name, false); msg != "" {
				return fmt.Errorf("%q%s", o.Name, msg)
			}
		case KeyInclude, KeyExclude:
			if o.App != "" {
				return fmt.Errorf("%s is global", o.List)
			}
			if _, msg := absPath(o.Name, home); msg != "" {
				return fmt.Errorf("%q %s", o.Name, msg)
			}
		default:
			return fmt.Errorf("unknown list %q (forward, local, shims, include_path, exclude_path)", o.List)
		}
	default:
		return errors.New("unknown operation")
	}
	return nil
}

type step func(*text) ([]byte, error)

type editor struct {
	src  []byte
	cfg  Config // what src means, kept up to date by apply
	file string
	home string
}

func (e *editor) text() (*text, error) {
	t, err := parseText(e.src)
	if err != nil {
		return nil, fmt.Errorf("%s: %w (%v)", e.file, ErrLayout, err)
	}
	return t, nil
}

// apply plans op against the configuration so far, updates e.cfg to what
// it means, splices the text and checks that the text reads back as e.cfg.
func (e *editor) apply(op Op) (Change, error) {
	t, err := e.text()
	if err != nil {
		return Change{}, err
	}
	ch, steps := e.plan(op, t)
	if ch.NoOp {
		return ch, nil
	}
	for _, s := range steps {
		if t, err = e.text(); err != nil {
			return ch, err
		}
		out, err := s(t)
		if err != nil {
			if errors.Is(err, ErrLayout) {
				return ch, fmt.Errorf("%s: %s: %w", e.file, op.where(), err)
			}
			return ch, err
		}
		e.src = out
	}
	got, err := Parse(e.src, e.file, e.home)
	if err != nil || !sameConfig(got, e.cfg) {
		return ch, fmt.Errorf("%s: %s: %w", e.file, op.where(), ErrLayout)
	}
	return ch, nil
}

func noop(op Op, format string, a ...any) (Change, []step) {
	return Change{Op: op, NoOp: true, Text: fmt.Sprintf(format, a...)}, nil
}

func (e *editor) plan(op Op, t *text) (Change, []step) {
	ch := Change{Op: op}
	w := op.where()
	id := op.App
	app, configured := e.cfg.Apps[id]
	switch {
	case op.Kind == OpSetLevel && id == "":
		path := []string{KeyDefault}
		had := t.has(path)
		if had && e.cfg.Default == op.Level {
			return noop(op, "%s is %s already", w, op.Level)
		}
		if had {
			ch.Text = fmt.Sprintf("%s: %s → %s", w, e.cfg.Default, op.Level)
		} else {
			ch.Text = fmt.Sprintf("%s: %s (was not set: %s)", w, op.Level, e.cfg.Default)
		}
		e.cfg.Default = op.Level
		return ch, []step{setScalar(path, quote(string(op.Level)))}
	case op.Kind == OpClearLevel && id == "":
		path := []string{KeyDefault}
		if !t.has(path) {
			return noop(op, "%s is not set", w)
		}
		ch.Text = fmt.Sprintf("%s: removed (%s → %s, the built-in default)", w, e.cfg.Default, DefaultLevel)
		e.cfg.Default = DefaultLevel
		return ch, []step{deleteKey(path)}
	case op.Kind == OpSetLevel:
		if configured && app.Level == op.Level {
			return noop(op, "%s is %s already", w, op.Level)
		}
		if app.Level != "" {
			ch.Text = fmt.Sprintf("%s: %s → %s", w, app.Level, op.Level)
		} else {
			ch.Text = fmt.Sprintf("%s: %s (was the default: %s)", w, op.Level, e.cfg.Default)
		}
		app.Level = op.Level
		e.setApp(id, app)
		return ch, []step{setScalar([]string{KeyApps, id, KeyLevel}, quote(string(op.Level)))}
	case op.Kind == OpClearLevel:
		if app.Level == "" {
			return noop(op, "apps.%s has no level of its own", id)
		}
		ch.Text = fmt.Sprintf("%s: removed (%s → the default: %s)", w, app.Level, e.cfg.Default)
		app.Level = ""
		e.setApp(id, app)
		return e.tidy(ch, id, "", []step{deleteKey([]string{KeyApps, id, KeyLevel})})
	case op.Kind == OpDeleteApp:
		if !configured {
			return noop(op, "apps.%s is not in the file", id)
		}
		delete(e.cfg.Apps, id)
		ch.Text = fmt.Sprintf("apps.%s: removed", id)
		return ch, []step{deleteKey([]string{KeyApps, id})}
	case op.Kind == OpUseLogin:
		if e.cfg.UseLoginShellPath == op.On {
			return noop(op, "%s is %t already", w, op.On)
		}
		e.cfg.UseLoginShellPath = op.On
		ch.Text = fmt.Sprintf("%s: %t → %t", w, !op.On, op.On)
		return ch, []step{setScalar([]string{KeyUseLogin}, fmt.Sprint(op.On))}
	case op.List == KeyInclude || op.List == KeyExclude:
		return e.planDirs(op, ch)
	case id == "":
		return e.planGlobalList(op, ch)
	case op.List == KeyForward:
		return e.planForward(op, ch, app)
	}
	return e.planAppList(op, ch, app)
}

func (e *editor) setApp(id string, app App) {
	if e.cfg.Apps == nil {
		e.cfg.Apps = map[string]App{}
	}
	e.cfg.Apps[id] = app
}

// tidy deletes the list the operation emptied (list "": none) and the app
// itself when nothing is left of it.
func (e *editor) tidy(ch Change, id, list string, steps []step) (Change, []step) {
	app := e.cfg.Apps[id]
	if app.Level == "" && len(app.Forward) == 0 && len(app.Local) == 0 && len(app.Shims) == 0 {
		delete(e.cfg.Apps, id)
		ch.Text += fmt.Sprintf("; apps.%s is empty now and removed", id)
		return ch, append(steps, deleteKey([]string{KeyApps, id}))
	}
	if list != "" && len(*appList(&app, list)) == 0 {
		steps = append(steps, deleteKey([]string{KeyApps, id, list}))
	}
	return ch, steps
}

func (e *editor) globalList(list string) *[]string {
	if list == KeyLocal {
		return &e.cfg.Local
	}
	return &e.cfg.Shims
}

func appList(app *App, list string) *[]string {
	switch list {
	case KeyForward:
		return &app.Forward
	case KeyLocal:
		return &app.Local
	}
	return &app.Shims
}

func without(list []string, s string) []string {
	var out []string
	for _, n := range list {
		if n != s {
			out = append(out, n)
		}
	}
	return out
}

func equals(s string) func(string) bool { return func(v string) bool { return v == s } }

func (e *editor) planGlobalList(op Op, ch Change) (Change, []step) {
	l := e.globalList(op.List)
	path := []string{op.List}
	if op.Kind == OpAdd {
		if contains(*l, op.Name) {
			return noop(op, "%s has %s already", op.List, op.Name)
		}
		*l = append(*l, op.Name)
		ch.Text = fmt.Sprintf("%s: + %s", op.List, op.Name)
		return ch, []step{listAdd(path, quote(op.Name))}
	}
	if !contains(*l, op.Name) {
		return noop(op, "%s has no %s", op.List, op.Name)
	}
	*l = without(*l, op.Name)
	ch.Text = fmt.Sprintf("%s: - %s", op.List, op.Name)
	return ch, []step{listRemove(path, equals(op.Name))}
}

// planDirs: include_path and exclude_path, whose entries are compared as
// absolute, cleaned paths and written as given (~/bin stays so). Parse
// keeps repeated ones: removing takes them all.
func (e *editor) planDirs(op Op, ch Change) (Change, []step) {
	l := &e.cfg.IncludePath
	if op.List == KeyExclude {
		l = &e.cfg.ExcludePath
	}
	dir, _ := absPath(op.Name, e.home)
	path := []string{op.List}
	if op.Kind == OpAdd {
		if contains(*l, dir) {
			return noop(op, "%s has %s already", op.List, op.Name)
		}
		*l = append(*l, dir)
		ch.Text = fmt.Sprintf("%s: + %s", op.List, op.Name)
		return ch, []step{listAdd(path, quote(op.Name))}
	}
	var steps []step
	match := func(raw string) bool { d, msg := absPath(raw, e.home); return msg == "" && d == dir }
	for _, d := range *l {
		if d == dir {
			steps = append(steps, listRemove(path, match))
		}
	}
	if len(steps) == 0 {
		return noop(op, "%s has no %s", op.List, op.Name)
	}
	*l = without(*l, dir)
	ch.Text = fmt.Sprintf("%s: - %s", op.List, op.Name)
	return ch, steps
}

func (e *editor) planForward(op Op, ch Change, app App) (Change, []step) {
	w := op.where()
	n, _ := forwardEntry(op.Name, e.home)
	path := []string{KeyApps, op.App, KeyForward}
	if op.Kind == OpAdd {
		if contains(app.Forward, n) {
			return noop(op, "%s has %s already", w, op.Name)
		}
		app.Forward = append(app.Forward, n)
		e.setApp(op.App, app)
		ch.Text = fmt.Sprintf("%s: + %s", w, op.Name)
		return ch, []step{listAdd(path, quote(op.Name))}
	}
	if !contains(app.Forward, n) {
		return noop(op, "%s has no %s", w, op.Name)
	}
	app.Forward = without(app.Forward, n)
	e.setApp(op.App, app)
	ch.Text = fmt.Sprintf("%s: - %s", w, op.Name)
	match := func(raw string) bool { m, msg := forwardEntry(raw, e.home); return msg == "" && m == n }
	return e.tidy(ch, op.App, KeyForward, []step{listRemove(path, match)})
}

// planAppList: local and shims of an app, with "-name" for what it
// inherits from the global list.
func (e *editor) planAppList(op Op, ch Change, app App) (Change, []step) {
	w := op.where()
	global := *e.globalList(op.List)
	own := appList(&app, op.List)
	path := []string{KeyApps, op.App, op.List}
	minus := "-" + op.Name
	var steps []step
	var did []string
	if op.Kind == OpAdd {
		if contains(*own, minus) {
			*own = without(*own, minus)
			steps = append(steps, listRemove(path, equals(minus)))
			did = append(did, "- "+minus)
		}
		if !contains(global, op.Name) && !contains(*own, op.Name) {
			*own = append(*own, op.Name)
			steps = append(steps, listAdd(path, quote(op.Name)))
			did = append(did, "+ "+op.Name)
		}
		if len(did) == 0 {
			if contains(*own, op.Name) {
				return noop(op, "%s has %s already", w, op.Name)
			}
			return noop(op, "%s: the app has %s from the global %s already", w, op.Name, op.List)
		}
	} else {
		if contains(*own, op.Name) {
			*own = without(*own, op.Name)
			steps = append(steps, listRemove(path, equals(op.Name)))
			did = append(did, "- "+op.Name)
		}
		if contains(global, op.Name) && !contains(*own, minus) {
			*own = append(*own, minus)
			steps = append(steps, listAdd(path, quote(minus)))
			did = append(did, "+ "+minus+" (drops the global "+op.Name+")")
		}
		if len(did) == 0 {
			if contains(*own, minus) {
				return noop(op, "%s has %s already", w, minus)
			}
			return noop(op, "%s has no %s, nor the global %s", w, op.Name, op.List)
		}
	}
	e.setApp(op.App, app)
	ch.Text = w + ": " + strings.Join(did, ", ")
	if op.Kind == OpAdd && len(did) == 1 && strings.HasPrefix(did[0], "- ") {
		ch.Text += " (inherits the global " + op.Name + " again)"
	}
	return e.tidy(ch, op.App, op.List, steps)
}

func setScalar(path []string, s string) step {
	return func(t *text) ([]byte, error) { return t.setScalar(path, s) }
}

func deleteKey(path []string) step {
	return func(t *text) ([]byte, error) { return t.deleteKey(path) }
}

func listAdd(path []string, s string) step {
	return func(t *text) ([]byte, error) { return t.listAdd(path, s) }
}

func listRemove(path []string, match func(string) bool) step {
	return func(t *text) ([]byte, error) {
		out, ok, err := t.listRemove(path, match)
		if err == nil && !ok {
			err = ErrLayout
		}
		return out, err
	}
}

func clone(c Config) Config {
	cp := func(l []string) []string { return append([]string(nil), l...) }
	c.IncludePath, c.ExcludePath, c.Shims, c.Local = cp(c.IncludePath), cp(c.ExcludePath), cp(c.Shims), cp(c.Local)
	c.Warnings = append([]Problem(nil), c.Warnings...)
	if c.Apps != nil {
		apps := make(map[string]App, len(c.Apps))
		for id, a := range c.Apps {
			apps[id] = App{Level: a.Level, Forward: cp(a.Forward), Local: cp(a.Local), Shims: cp(a.Shims)}
		}
		c.Apps = apps
	}
	return c
}

// sameConfig compares two configurations' meaning: empty and nil lists
// alike, warnings aside.
func sameConfig(a, b Config) bool {
	norm := func(c Config) Config {
		c = clone(c)
		c.Warnings = nil
		nz := func(l []string) []string {
			if len(l) == 0 {
				return nil
			}
			return l
		}
		c.IncludePath, c.ExcludePath, c.Shims, c.Local = nz(c.IncludePath), nz(c.ExcludePath), nz(c.Shims), nz(c.Local)
		if len(c.Apps) == 0 {
			c.Apps = nil
		}
		for id, a := range c.Apps {
			c.Apps[id] = App{Level: a.Level, Forward: nz(a.Forward), Local: nz(a.Local), Shims: nz(a.Shims)}
		}
		return c
	}
	return reflect.DeepEqual(norm(a), norm(b))
}
