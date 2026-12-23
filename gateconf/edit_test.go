package gateconf

import (
	"errors"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A file with comments everywhere, two-space indentation, block lists and
// one flow list.
const fileA = `# my config
default: fallback   # all apps

shims:
  - nvim   # editor
  - rg

# per app
apps:
  com.visualstudio.code:
    level: listed  # git via host
    forward:
      - git
    shims: [-nvim]

  com.example.Term:
    level: explicit
`

// Four-space indentation, a flow mapping.
const fileB = `apps:
    com.example.Flow: {level: listed, forward: [git], shims: [rg]}   # flow
    com.example.Block:
        level: full
`

// Lists without indentation, quoted items.
const fileC = `shims:
- 'nvim'
- "rg"
local: ["python3"]
`

const (
	appTerm  = "com.example.Term"
	appNew   = "com.example.New"
	appFlow  = "com.example.Flow"
	appBlock = "com.example.Block"
	appX     = "com.example.App"
)

type repl struct{ old, new string }

// want is in with each replacement made once; old must occur exactly once,
// so every byte outside the replacements is asserted unchanged.
func want(t *testing.T, in string, rs ...repl) string {
	t.Helper()
	for _, r := range rs {
		if n := strings.Count(in, r.old); n != 1 {
			t.Fatalf("test bug: %q occurs %d times", r.old, n)
		}
		in = strings.Replace(in, r.old, r.new, 1)
	}
	return in
}

func editOK(t *testing.T, in string, exists bool, ops ...Op) (string, Result) {
	t.Helper()
	out, res, err := EditBytes("config.yaml", []byte(in), exists, home, ops...)
	if err != nil {
		t.Fatalf("%v: %v", ops, err)
	}
	return string(out), res
}

func TestEditGolden(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		ops  []Op
		want []repl
	}{
		// default:
		{"set default", fileA, []Op{SetLevel("", Listed)},
			[]repl{{"default: fallback ", "default: listed "}}},
		{"clear default", fileA, []Op{ClearLevel("")},
			[]repl{{"default: fallback   # all apps\n", ""}}},
		{"add default", fileB, []Op{SetLevel("", Explicit)},
			[]repl{{"        level: full\n", "        level: full\ndefault: explicit\n"}}},

		// apps.<id>.level
		{"set app level", fileA, []Op{SetLevel(appVS, Full)},
			[]repl{{"level: listed  #", "level: full  #"}}},
		{"clear app level", fileA, []Op{ClearLevel(appVS)},
			[]repl{{"    level: listed  # git via host\n", ""}}},
		{"clear the last key of an app removes it", fileA, []Op{ClearLevel(appTerm)},
			[]repl{{"  com.example.Term:\n    level: explicit\n", ""}}},
		{"new app", fileA, []Op{SetLevel(appNew, Off)},
			[]repl{{"    level: explicit\n", "    level: explicit\n  com.example.New:\n    level: off\n"}}},
		{"level into an app with lists only", "apps:\n  com.example.App:\n    shims: [rg]\n",
			[]Op{SetLevel(appX, Listed)},
			[]repl{{"    shims: [rg]\n", "    shims: [rg]\n    level: listed\n"}}},
		{"flow app level", fileB, []Op{SetLevel(appFlow, Fallback)},
			[]repl{{"{level: listed,", "{level: fallback,"}}},
		{"flow app clear level", fileB, []Op{ClearLevel(appFlow)},
			[]repl{{"{level: listed, forward", "{forward"}}},
		{"four spaces new app", fileB, []Op{SetLevel(appNew, Listed)},
			[]repl{{"        level: full\n", "        level: full\n    com.example.New:\n        level: listed\n"}}},
		{"delete app", fileA, []Op{DeleteApp(appVS)},
			[]repl{{"  com.visualstudio.code:\n    level: listed  # git via host\n    forward:\n      - git\n    shims: [-nvim]\n", ""}}},
		{"delete flow app", fileB, []Op{DeleteApp(appFlow)},
			[]repl{{"    com.example.Flow: {level: listed, forward: [git], shims: [rg]}   # flow\n", ""}}},

		// forward
		{"forward add, block list", fileA, []Op{Add(appVS, KeyForward, "gh")},
			[]repl{{"      - git\n", "      - git\n      - gh\n"}}},
		{"forward remove the last removes the key", fileA, []Op{Remove(appVS, KeyForward, "git")},
			[]repl{{"    forward:\n      - git\n", ""}}},
		{"forward add, flow list", fileB, []Op{Add(appFlow, KeyForward, "gh")},
			[]repl{{"[git]", "[git, gh]"}}},
		{"forward remove, flow mapping", fileB, []Op{Remove(appFlow, KeyForward, "git")},
			[]repl{{"listed, forward: [git], shims", "listed, shims"}}},
		{"forward new key", fileA, []Op{Add(appTerm, KeyForward, "~/bin/x")},
			[]repl{{"    level: explicit\n", "    level: explicit\n    forward: [~/bin/x]\n"}}},
		{"forward remove by the expanded path", "apps:\n  com.example.App:\n    forward: [git, ~/bin/../bin/x]\n",
			[]Op{Remove(appX, KeyForward, home+"/bin/x")},
			[]repl{{"[git, ~/bin/../bin/x]", "[git]"}}},

		// an app's local and shims against the global lists
		{"add back an inherited name: -name goes", fileA, []Op{Add(appVS, KeyShims, "nvim")},
			[]repl{{"    shims: [-nvim]\n", ""}}},
		{"remove an inherited name: -name", fileA, []Op{Remove(appVS, KeyShims, "rg")},
			[]repl{{"[-nvim]", "[-nvim, -rg]"}}},
		{"add an own name", fileA, []Op{Add(appVS, KeyShims, "fd")},
			[]repl{{"[-nvim]", "[-nvim, fd]"}}},
		{"remove an inherited name the app also lists", "shims: [rg]\napps:\n  com.example.App: {shims: [rg, fd]}\n",
			[]Op{Remove(appX, KeyShims, "rg")},
			[]repl{{"{shims: [rg, fd]}", "{shims: [fd, -rg]}"}}},
		{"remove an own name", "apps:\n  com.example.App:\n    level: full\n    local:\n      - sed\n      - awk\n",
			[]Op{Remove(appX, KeyLocal, "sed")},
			[]repl{{"      - sed\n", ""}}},
		{"remove inherited, new app", fileA, []Op{Remove(appNew, KeyShims, "nvim")},
			[]repl{{"    level: explicit\n", "    level: explicit\n  com.example.New:\n    shims: [-nvim]\n"}}},
		{"local into a block app", fileB, []Op{Add(appBlock, KeyLocal, "x")},
			[]repl{{"        level: full\n", "        level: full\n        local: [x]\n"}}},
		{"local into a flow app", fileB, []Op{Add(appFlow, KeyLocal, "sed")},
			[]repl{{"shims: [rg]}", "shims: [rg], local: [sed]}"}}},
		{"emptied flow list", fileB, []Op{Remove(appFlow, KeyShims, "rg")},
			[]repl{{", shims: [rg]}", "}"}}},
		{"emptied flow app", fileB, []Op{Remove(appFlow, KeyShims, "rg"), Remove(appFlow, KeyForward, "git"), ClearLevel(appFlow)},
			[]repl{{"    com.example.Flow: {level: listed, forward: [git], shims: [rg]}   # flow\n", ""}}},

		// global lists
		{"global add, block", fileA, []Op{Add("", KeyShims, "fd")},
			[]repl{{"  - rg\n", "  - rg\n  - fd\n"}}},
		{"global remove, block", fileA, []Op{Remove("", KeyShims, "nvim")},
			[]repl{{"  - nvim   # editor\n", ""}}},
		{"global emptied keeps the key as []", fileA, []Op{Remove("", KeyShims, "nvim"), Remove("", KeyShims, "rg")},
			[]repl{{"shims:\n  - nvim   # editor\n  - rg\n", "shims: []\n"}}},
		{"global new key after the last one", fileA, []Op{Add("", KeyLocal, "python3")},
			[]repl{{"    level: explicit\n", "    level: explicit\nlocal: [python3]\n"}}},
		{"indentless add", fileC, []Op{Add("", KeyShims, "fd")},
			[]repl{{"- \"rg\"\n", "- \"rg\"\n- fd\n"}}},
		{"indentless remove a quoted item", fileC, []Op{Remove("", KeyShims, "rg")},
			[]repl{{"- \"rg\"\n", ""}}},
		{"flow emptied", fileC, []Op{Remove("", KeyLocal, "python3")},
			[]repl{{`["python3"]`, "[]"}}},
		{"items that need quotes", fileC, []Op{Add("", KeyShims, "true"), Add("", KeyLocal, "#x"), Add("", KeyLocal, "it's")},
			[]repl{{"- \"rg\"\n", "- \"rg\"\n- 'true'\n"}, {`["python3"]`, `["python3", '#x', it's]`}}},
		{"flow list keeps its comment", "shims: [nvim]  # 编辑器\n", []Op{Add("", KeyShims, "rg")},
			[]repl{{"[nvim]", "[nvim, rg]"}}},
		{"CRLF", "default: full\r\nshims:\r\n  - nvim\r\n", []Op{Add("", KeyShims, "rg"), SetLevel(appX, Off)},
			[]repl{{"  - nvim\r\n", "  - nvim\r\n  - rg\r\napps:\r\n  com.example.App:\r\n    level: off\r\n"}}},

		// several at once
		{"several", fileA, []Op{SetLevel(appVS, Fallback), Add(appVS, KeyForward, "gh"), Remove(appVS, KeyShims, "rg"), Add("", KeyShims, "fd")},
			[]repl{{"level: listed  #", "level: fallback  #"}, {"      - git\n", "      - git\n      - gh\n"},
				{"[-nvim]", "[-nvim, -rg]"}, {"  - rg\n", "  - rg\n  - fd\n"}}},

		// little or nothing there yet
		{"empty file", "", []Op{SetLevel(appX, Listed)},
			[]repl{{"", "apps:\n  com.example.App:\n    level: listed\n"}}},
		{"only comments, no final newline", "# only\n# comments", []Op{SetLevel("", Full)},
			[]repl{{"# comments", "# comments\ndefault: full\n"}}},
		{"document marker", "---\n", []Op{Add("", KeyShims, "nvim")},
			[]repl{{"---\n", "---\nshims: [nvim]\n"}}},
		{"apps: with nothing", "apps:\n", []Op{SetLevel(appX, Explicit)},
			[]repl{{"apps:\n", "apps:\n  com.example.App:\n    level: explicit\n"}}},
		{"apps: with a comment", "apps:  # none yet\n", []Op{SetLevel(appX, Explicit)},
			[]repl{{"apps:  # none yet\n", "apps:  # none yet\n  com.example.App:\n    level: explicit\n"}}},
		{"apps: {}", "apps: {}\n", []Op{SetLevel(appX, Explicit)},
			[]repl{{"{}", "{com.example.App: {level: explicit}}"}}},
		{"empty app", "apps:\n  com.example.App:\n", []Op{Add(appX, KeyForward, "git")},
			[]repl{{"  com.example.App:\n", "  com.example.App:\n    forward: [git]\n"}}},
		{"app: ~", "apps:\n  com.example.App: ~\n", []Op{SetLevel(appX, Listed)},
			[]repl{{"~", "{level: listed}"}}},
		{"list with nothing", "shims:\n", []Op{Add("", KeyShims, "nvim")},
			[]repl{{"shims:\n", "shims: [nvim]\n"}}},
		{"list: ~", "shims: ~  # later\n", []Op{Add("", KeyShims, "nvim")},
			[]repl{{"~", "[nvim]"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, res := editOK(t, tc.in, true, tc.ops...)
			if w := want(t, tc.in, tc.want...); got != w {
				t.Fatalf("got:\n%s\nwant:\n%s", got, w)
			}
			if !res.Changed || res.Created {
				t.Errorf("Changed %v Created %v", res.Changed, res.Created)
			}
			if after, err := Parse([]byte(got), "config.yaml", home); err != nil || !sameConfig(after, res.After) {
				t.Errorf("After does not match the file: %v", err)
			}
		})
	}
}

func TestEditNewFile(t *testing.T) {
	got, res := editOK(t, "", false, Add(appX, KeyForward, "git"))
	if w := newFileHeader + "apps:\n  com.example.App:\n    forward: [git]\n"; got != w {
		t.Fatalf("got:\n%s\nwant:\n%s", got, w)
	}
	if !res.Created || !res.Changed {
		t.Errorf("%+v", res)
	}
	// Nothing to do: no file.
	out, res, err := EditBytes("config.yaml", nil, false, home, ClearLevel(appX))
	if err != nil || res.Changed || out != nil {
		t.Fatalf("%q %+v %v", out, res, err)
	}
}

func TestEditNoOp(t *testing.T) {
	for _, op := range []Op{
		Add(appVS, KeyForward, "git"), Remove(appVS, KeyForward, "gh"), Remove(appVS, KeyShims, "nvim"),
		Add(appVS, KeyShims, "rg"), Remove(appVS, KeyLocal, "x"), Add("", KeyShims, "nvim"), Remove("", KeyLocal, "x"),
		SetLevel(appVS, Listed), SetLevel("", Fallback), ClearLevel(appNew), DeleteApp(appNew),
	} {
		out, res, err := EditBytes("config.yaml", []byte(fileA), true, home, op)
		if err != nil || res.Changed || string(out) != fileA || !res.Changes[0].NoOp || res.Changes[0].Text == "" {
			t.Errorf("%v: %v %+v", op, err, res.Changes)
		}
	}
	// default: fallback is the built-in default, but writing it down is a
	// change of the file.
	got, res := editOK(t, "shims: []\n", true, SetLevel("", Fallback))
	if got != "shims: []\ndefault: fallback\n" || !res.Changed || res.Effect(appX).Changed {
		t.Errorf("%q %+v", got, res.Effect(appX))
	}
}

func TestEditChanges(t *testing.T) {
	_, res := editOK(t, fileA, true, SetLevel(appVS, Full), Remove(appVS, KeyShims, "rg"), Add(appVS, KeyShims, "nvim"),
		ClearLevel(appTerm), SetLevel("", Explicit), Add(appVS, KeyForward, "gh"))
	var got []string
	for _, c := range res.Changes {
		got = append(got, c.Text)
	}
	w := []string{
		"apps.com.visualstudio.code.level: listed → full",
		"apps.com.visualstudio.code.shims: + -rg (drops the global rg)",
		"apps.com.visualstudio.code.shims: - -nvim (inherits the global nvim again)",
		"apps.com.example.Term.level: removed (explicit → the default: fallback); apps.com.example.Term is empty now and removed",
		"default: fallback → explicit",
		"apps.com.visualstudio.code.forward: + gh",
	}
	if !reflect.DeepEqual(got, w) {
		t.Fatalf("got  %q\nwant %q", got, w)
	}
	if a := res.Apps(); !reflect.DeepEqual(a, []string{appVS, appTerm}) {
		t.Errorf("Apps %v", a)
	}
}

func TestEditRefuses(t *testing.T) {
	// A file Parse rejects is not touched.
	_, _, err := EditBytes("config.yaml", []byte("shimz: []\n"), true, home, Add("", KeyShims, "x"))
	var ce *Error
	if !errors.Is(err, ErrInvalidFile) || !errors.As(err, &ce) || ce.Problems[0].Line != 1 {
		t.Errorf("invalid file: %v", err)
	}
	// So is a file with ~ when there is no home.
	if _, _, err := EditBytes("config.yaml", []byte("include_path: [~/bin]\n"), true, "", SetLevel("", Full)); !errors.Is(err, ErrInvalidFile) {
		t.Errorf("no home: %v", err)
	}
	for _, op := range []Op{
		SetLevel(appX, "max"), SetLevel("not-an-id", Full), Add("", KeyForward, "git"), Add(appX, KeyShims, "-nvim"),
		Add(appX, "nope", "x"), Add(appX, KeyForward, "/app/bin/x"), Add(appX, KeyShims, "a/b"), Add(appX, KeyLocal, "a b"),
		DeleteApp(""), {Kind: 99},
	} {
		if _, _, err := EditBytes("config.yaml", []byte(fileA), true, home, op); !errors.Is(err, ErrBadOp) {
			t.Errorf("%v: %v", op, err)
		}
	}
	// Forms that are valid but not edited in place.
	for _, tc := range []struct {
		in string
		op Op
	}{
		{"apps:\n  com.example.App:\n    level: >-\n      listed\n", SetLevel(appX, Full)},
		{"default: !!str full\n", SetLevel("", Off)},
		{"default: &d full\n", SetLevel("", Off)},
	} {
		if _, _, err := EditBytes("config.yaml", []byte(tc.in), true, home, tc.op); !errors.Is(err, ErrLayout) {
			t.Errorf("%q: %v", tc.in, err)
		}
	}
}

func TestTextOffsetCountsCharacters(t *testing.T) {
	src := "ñé: [ñ, git]\n"
	tx, err := parseText([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	git := tx.root.Content[1].Content[1]
	if s := tx.start(git); src[s:s+3] != "git" {
		t.Fatalf("offset %d", s)
	}
}

// Random sequences of operations on the files above: every one either
// applies (and reads back as meant, which Edit checks itself) or changes
// nothing, and the comment lines stay, in order.
func TestEditRandom(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	apps := []string{appVS, appTerm, appNew, appFlow, appBlock}
	names := []string{"nvim", "rg", "git", "gh", "fd", "python3", "~/bin/x"}
	lists := []string{KeyForward, KeyLocal, KeyShims}
	op := func() Op {
		app := apps[r.Intn(len(apps))]
		if r.Intn(4) == 0 {
			app = ""
		}
		list, name := lists[r.Intn(3)], names[r.Intn(len(names))]
		if app == "" && list == KeyForward {
			list = KeyShims
		}
		if list != KeyForward && strings.HasPrefix(name, "~") {
			name = "sed"
		}
		switch r.Intn(9) {
		case 0:
			return SetLevel(app, Levels[r.Intn(len(Levels))])
		case 1:
			return ClearLevel(app)
		case 2:
			if app != "" {
				return DeleteApp(app)
			}
		case 3, 4, 5:
			return Add(app, list, name)
		}
		return Remove(app, list, name)
	}
	comments := func(s string) []string {
		var out []string
		for _, l := range strings.Split(s, "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "#") {
				out = append(out, l)
			}
		}
		return out
	}
	for _, file := range []string{fileA, fileB, fileC, "", "# only a comment\n"} {
		for i := 0; i < 300; i++ {
			src := file
			for j := 0; j < 1+r.Intn(8); j++ {
				o := op()
				out, _, err := EditBytes("config.yaml", []byte(src), true, home, o)
				if err != nil {
					t.Fatalf("%v on\n%s\n: %v", o, src, err)
				}
				src = string(out)
			}
			if !reflect.DeepEqual(comments(src), comments(file)) {
				t.Fatalf("comments changed:\n%s\nfrom\n%s", src, file)
			}
		}
	}
}

func TestEditFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "sub", "gate", FileName)
	res, err := Edit(file, EditOptions{Home: home}, SetLevel(appX, Listed))
	if err != nil || !res.Written || !res.Created {
		t.Fatalf("%+v %v", res, err)
	}
	st, err := os.Stat(file)
	if err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("new file: %v %v", st.Mode(), err)
	}
	c, exists, stamp, err := LoadStamp(file, home)
	if err != nil || !exists || stamp != res.Stamp || Resolve(c, appX).Level != Listed {
		t.Fatalf("%+v %v %q %q %v", c, exists, stamp, res.Stamp, err)
	}

	// Permission bits are kept.
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err = Edit(file, EditOptions{Home: home, Expect: stamp}, Add(appX, KeyForward, "git")); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(file); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}

	// A stale stamp is a conflict; nothing is written.
	before, _ := os.ReadFile(file)
	_, err = Edit(file, EditOptions{Home: home, Expect: stamp}, Add(appX, KeyForward, "gh"))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("stale: %v", err)
	}
	if _, err = Edit(file, EditOptions{Home: home, Expect: StampMissing}, Add(appX, KeyForward, "gh")); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected no file: %v", err)
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) {
		t.Fatal("written despite the conflict")
	}
	// The stamp of the last edit is current.
	if _, err = Edit(file, EditOptions{Home: home, Expect: res.Stamp}, Add(appX, KeyForward, "gh")); err != nil {
		t.Fatal(err)
	}

	// Dry run.
	before, _ = os.ReadFile(file)
	res, err = Edit(file, EditOptions{Home: home, DryRun: true}, SetLevel(appX, Off))
	if err != nil || res.Written || !res.Changed || res.Effect(appX).SwitchedOff != true {
		t.Fatalf("%+v %v", res, err)
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) {
		t.Fatal("dry run wrote")
	}

	// An invalid file is left alone.
	bad := []byte("# mine\nshimz: [nvim]\n")
	if err := os.WriteFile(file, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Edit(file, EditOptions{Home: home}, Add("", KeyShims, "rg")); !errors.Is(err, ErrInvalidFile) {
		t.Fatalf("invalid: %v", err)
	}
	if after, _ := os.ReadFile(file); string(after) != string(bad) {
		t.Fatal("invalid file written")
	}

	// All or nothing: the second operation cannot be done in place.
	good := []byte("shims: [nvim]\ndefault: !!str full\n")
	if err := os.WriteFile(file, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Edit(file, EditOptions{Home: home}, Add("", KeyShims, "rg"), SetLevel("", Off)); !errors.Is(err, ErrLayout) {
		t.Fatalf("layout: %v", err)
	}
	if after, _ := os.ReadFile(file); string(after) != string(good) {
		t.Fatal("half an edit written")
	}

	ents, _ := os.ReadDir(filepath.Dir(file))
	if len(ents) != 1 {
		t.Errorf("left behind: %v", ents)
	}
}

func TestEditThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles", "config.yaml")
	link := filepath.Join(dir, "config", FileName)
	for _, d := range []string{filepath.Dir(real), filepath.Dir(link)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../dotfiles/config.yaml", link); err != nil {
		t.Fatal(err)
	}
	// The target does not exist yet: it is made there.
	for _, op := range []Op{Add("", KeyShims, "nvim"), Add("", KeyShims, "rg")} {
		if _, err := Edit(link, EditOptions{}, op); err != nil {
			t.Fatal(err)
		}
	}
	st, err := os.Lstat(link)
	if err != nil || st.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", st, err)
	}
	if b, _ := os.ReadFile(real); !strings.HasSuffix(string(b), "shims: [nvim, rg]\n") {
		t.Fatalf("%s", b)
	}
}

func TestEffect(t *testing.T) {
	base, _ := parse(t, "default: listed\nshims: [nvim]\napps:\n  com.example.App: {forward: [git, gh], local: [sed]}\n")
	cases := []struct {
		name string
		ops  []Op
		app  string
		want Effect
	}{
		{"wider level", []Op{SetLevel(appX, Fallback)}, appX, Effect{Changed: true, Wider: true}},
		{"narrower level", []Op{SetLevel(appX, Explicit)}, appX, Effect{Changed: true, Narrower: true}},
		{"off", []Op{SetLevel(appX, Off)}, appX, Effect{Changed: true, Narrower: true, SwitchedOff: true, ShimsChanged: true}},
		{"forward removed", []Op{Remove(appX, KeyForward, "gh")}, appX, Effect{Changed: true, Narrower: true}},
		{"forward added", []Op{Add(appX, KeyForward, "node")}, appX, Effect{Changed: true, Wider: true}},
		{"local added", []Op{Add(appX, KeyLocal, "git")}, appX, Effect{Changed: true, Narrower: true}},
		{"local removed", []Op{Remove(appX, KeyLocal, "sed")}, appX, Effect{Changed: true, Wider: true}},
		{"shim", []Op{Add(appX, KeyShims, "rg")}, appX, Effect{Changed: true, ShimsChanged: true}},
		{"default for an app without apps.<id>", []Op{SetLevel("", Full)}, appNew, Effect{Changed: true, Wider: true}},
		{"default does not reach a level of its own", []Op{SetLevel(appX, Listed), SetLevel("", Off)}, appX, Effect{}},
		{"default off", []Op{SetLevel("", Off)}, appNew, Effect{Changed: true, Narrower: true, SwitchedOff: true, ShimsChanged: true}},
	}
	for _, tc := range cases {
		src := "default: listed\nshims: [nvim]\napps:\n  com.example.App: {forward: [git, gh], local: [sed]}\n"
		_, res := editOK(t, src, true, tc.ops...)
		if !sameConfig(res.Before, base) {
			t.Fatal("Before")
		}
		e := res.Effect(tc.app)
		flags := func(e Effect) [7]bool {
			return [7]bool{e.Changed, e.Wider, e.Narrower, e.SwitchedOn, e.SwitchedOff, e.ShimsChanged, e.FromExplicit}
		}
		if got := flags(e); got != flags(tc.want) {
			t.Errorf("%s: got %v want %v (changed wider narrower on off shims explicit)", tc.name, got, flags(tc.want))
		}
		if len(e.Notes()) == 0 {
			t.Errorf("%s: no notes", tc.name)
		}
	}
	// From explicit: Restart, and the note says why.
	e := Compare(Config{Default: Explicit}, Config{Default: Listed}, appX)
	if !e.Restart() || !e.Wider || !strings.Contains(e.Notes()[0], "from explicit") || !strings.Contains(e.Notes()[0], "restart") {
		t.Errorf("from explicit: %+v %v", e, e.Notes())
	}
	// Explicit to off is not FromExplicit; listed to full is not either.
	if Compare(Config{Default: Explicit}, Config{Default: Off}, appX).FromExplicit ||
		Compare(Config{Default: Listed}, Config{Default: Full}, appX).Restart() {
		t.Error("FromExplicit too wide")
	}
	e = Compare(Config{Default: Off}, Default(), appX)
	if !e.SwitchedOn || !e.Restart() || !strings.Contains(e.Notes()[0], "restart") {
		t.Errorf("on: %+v %v", e, e.Notes())
	}
	// Wider while staying at explicit (a name out of local): nothing at
	// explicit refreshes the policy either.
	e = Compare(Config{Default: Explicit, Local: []string{"git"}}, Config{Default: Explicit}, appX)
	if !e.Wider || !e.FromExplicit || !e.Restart() {
		t.Errorf("explicit, local shrinks: %+v", e)
	}
	// From listed with nothing under forward: the old policy never asks the
	// host, the refresh brings it within about 30 s, no restart needed
	// (REVIEW-0.3, important).
	for _, after := range []Config{{Default: Fallback}, {Default: Listed, Apps: map[string]App{appX: {Forward: []string{"node"}}}}} {
		e = Compare(Config{Default: Listed}, after, appX)
		if !e.Wider || e.Restart() || !strings.Contains(e.Notes()[0], "within about 30 s") {
			t.Errorf("from listed to %+v: %+v %v", after, e, e.Notes())
		}
	}
}

// The search path's keys: directories are compared cleaned and with ~/
// expanded, written as given; the comments stay.
func TestEditSearchPath(t *testing.T) {
	src := "# mine\ninclude_path:\n  - ~/bin # tools\n  - /opt/a/\n  - /home/u/bin\nshims: [git]\n"
	edit := func(src string, ops ...Op) (string, Result) {
		t.Helper()
		out, res, err := EditBytes("c", []byte(src), true, "/home/u", ops...)
		if err != nil {
			t.Fatalf("%v: %v", ops, err)
		}
		return string(out), res
	}
	out, res := edit(src, Add("", KeyInclude, "~/go/bin"), Add("", KeyExclude, "/snap/bin"), UseLogin(false))
	if want := "# mine\ninclude_path:\n  - ~/bin # tools\n  - /opt/a/\n  - /home/u/bin\n  - ~/go/bin\nshims: [git]\nexclude_path: [/snap/bin]\nuse_login_shell_path: false\n"; out != want {
		t.Errorf("add:\n%s\nwant\n%s", out, want)
	}
	if a := res.After; a.UseLoginShellPath || !reflect.DeepEqual(a.IncludePath, []string{"/home/u/bin", "/opt/a", "/home/u/bin", "/home/u/go/bin"}) {
		t.Errorf("after: %+v", a)
	}
	// Both entries of the same directory go.
	out, _ = edit(src, Remove("", KeyInclude, "/home/u/bin"), UseLogin(true), Add("", KeyInclude, "/opt/a"))
	if want := "# mine\ninclude_path:\n  - /opt/a/\nshims: [git]\n"; out != want {
		t.Errorf("remove:\n%s\nwant\n%s", out, want)
	}
	out, _ = edit(out, Remove("", KeyInclude, "/opt/a"), Add("", KeyInclude, "/opt/b"))
	if want := "# mine\ninclude_path: [/opt/b]\nshims: [git]\n"; out != want {
		t.Errorf("empty and add:\n%s\nwant\n%s", out, want)
	}
	for _, op := range []Op{Add("", KeyInclude, "bin"), Add("", KeyExclude, "~x/bin"), Add("org.example.App", KeyInclude, "/opt"), {Kind: OpUseLogin, App: "org.example.App"}} {
		if _, _, err := EditBytes("c", []byte(src), true, "/home/u", op); !errors.Is(err, ErrBadOp) {
			t.Errorf("%v: %v", op, err)
		}
	}
}
