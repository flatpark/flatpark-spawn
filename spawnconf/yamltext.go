package spawnconf

// The text side of Edit: splices on the file's bytes, placed by the line
// and column yaml.v3 gives each node. Nothing is re-encoded, so every byte
// an edit does not touch stays as the user wrote it (comments, blank
// lines, indentation, quoting, flow or block lists). Each splice works on
// a fresh parse of the current text; Edit checks the result after every
// operation (it must parse back to the configuration the operation
// means), so a layout this code does not understand is refused, never
// written half right.

import (
	"bytes"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type text struct {
	src   []byte
	lines []int      // byte offset of each line's start; lines[0] is line 1
	root  *yaml.Node // the top-level mapping; nil for an empty document
	nl    string
}

func parseText(src []byte) (*text, error) {
	t := &text{src: src, nl: "\n", lines: []int{0}}
	if bytes.Contains(src, []byte("\r\n")) {
		t.nl = "\r\n"
	}
	for i, b := range src {
		if b == '\n' {
			t.lines = append(t.lines, i+1)
		}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 {
		switch r := doc.Content[0]; {
		case r.Kind == yaml.MappingNode:
			t.root = r
		case isNull(r):
		default:
			return nil, ErrLayout
		}
	}
	return t, nil
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == "!!null" }

// emptyNull: a key with nothing after it (not ~ or null).
func emptyNull(n *yaml.Node) bool { return isNull(n) && n.Value == "" }

func isFlow(n *yaml.Node) bool { return n.Style&yaml.FlowStyle != 0 }

// offset is the byte offset of a node's line and column (columns count
// characters).
func (t *text) offset(line, col int) int {
	if line < 1 || line > len(t.lines) {
		return len(t.src)
	}
	o := t.lines[line-1]
	for i := 1; i < col && o < len(t.src) && t.src[o] != '\n'; i++ {
		_, n := utf8.DecodeRune(t.src[o:])
		o += n
	}
	return o
}

func (t *text) start(n *yaml.Node) int { return t.offset(n.Line, n.Column) }

// lineOf is the 1-based line of a byte offset.
func (t *text) lineOf(off int) int {
	return sort.Search(len(t.lines), func(i int) bool { return t.lines[i] > off })
}

// lineStart and nextLine: where the line of off begins, and where the
// line after it begins (len(src) on the last line).
func (t *text) lineStart(off int) int { return t.lines[t.lineOf(off)-1] }

func (t *text) nextLine(off int) int {
	if i := bytes.IndexByte(t.src[off:], '\n'); i >= 0 {
		return off + i + 1
	}
	return len(t.src)
}

// indent is what precedes a node on its line; it must be spaces.
func (t *text) indent(n *yaml.Node) (string, error) {
	s := t.start(n)
	pre := string(t.src[t.lineStart(s):s])
	if strings.Trim(pre, " ") != "" {
		return "", ErrLayout
	}
	return pre, nil
}

// scalarEnd is where a scalar written on one line ends.
func (t *text) scalarEnd(n *yaml.Node) (int, error) {
	s := t.start(n)
	if n.Kind != yaml.ScalarNode || s >= len(t.src) || n.Anchor != "" {
		return 0, ErrLayout
	}
	switch {
	case n.Style&yaml.DoubleQuotedStyle != 0:
		if t.src[s] != '"' {
			return 0, ErrLayout
		}
		for i := s + 1; i < len(t.src) && t.src[i] != '\n'; i++ {
			switch t.src[i] {
			case '\\':
				i++
			case '"':
				return i + 1, nil
			}
		}
	case n.Style&yaml.SingleQuotedStyle != 0:
		if t.src[s] != '\'' {
			return 0, ErrLayout
		}
		for i := s + 1; i < len(t.src) && t.src[i] != '\n'; i++ {
			if t.src[i] == '\'' {
				if i+1 < len(t.src) && t.src[i+1] == '\'' {
					i++
					continue
				}
				return i + 1, nil
			}
		}
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
	default:
		// A plain scalar on one line is its value, character for
		// character; anything else (a tag, a continuation line) is not.
		if n.Value != "" && bytes.HasPrefix(t.src[s:], []byte(n.Value)) {
			return s + len(n.Value), nil
		}
	}
	return 0, ErrLayout
}

// end is where a node's text ends. A key's empty value ends with its key:
// use pairEnd for mapping values.
func (t *text) end(n *yaml.Node) (int, error) {
	switch {
	case n.Kind == yaml.ScalarNode:
		return t.scalarEnd(n)
	case n.Kind != yaml.MappingNode && n.Kind != yaml.SequenceNode || n.Anchor != "":
		return 0, ErrLayout
	case isFlow(n):
		return t.flowEnd(t.start(n))
	case n.Kind == yaml.SequenceNode && len(n.Content) > 0:
		return t.end(n.Content[len(n.Content)-1])
	case n.Kind == yaml.MappingNode && len(n.Content) > 1:
		return t.pairEnd(n.Content[len(n.Content)-2], n.Content[len(n.Content)-1])
	}
	return 0, ErrLayout
}

func (t *text) pairEnd(k, v *yaml.Node) (int, error) {
	if emptyNull(v) {
		return t.colon(k)
	}
	return t.end(v)
}

// flowEnd: from the [ or { at s to just after the bracket that closes it.
func (t *text) flowEnd(s int) (int, error) {
	if s >= len(t.src) || (t.src[s] != '[' && t.src[s] != '{') {
		return 0, ErrLayout
	}
	depth := 0
	for i := s; i < len(t.src); i++ {
		switch c := t.src[i]; c {
		case '[', '{':
			depth++
		case ']', '}':
			if depth--; depth == 0 {
				return i + 1, nil
			}
		case '"', '\'':
			j := i + 1
			for ; j < len(t.src); j++ {
				if c == '"' && t.src[j] == '\\' {
					j++
				} else if t.src[j] == c {
					if c == '\'' && j+1 < len(t.src) && t.src[j+1] == '\'' {
						j++
						continue
					}
					break
				}
			}
			i = j
		case '#':
			if i > 0 && (t.src[i-1] == ' ' || t.src[i-1] == '\t' || t.src[i-1] == '\n') {
				i = t.nextLine(i) - 1
			}
		}
	}
	return 0, ErrLayout
}

// colon is just after the ':' that follows key k.
func (t *text) colon(k *yaml.Node) (int, error) {
	e, err := t.scalarEnd(k)
	if err != nil {
		return 0, err
	}
	for e < len(t.src) && (t.src[e] == ' ' || t.src[e] == '\t') {
		e++
	}
	if e >= len(t.src) || t.src[e] != ':' {
		return 0, ErrLayout
	}
	return e + 1, nil
}

// splice replaces src[from:to] with s.
func (t *text) splice(from, to int, s string) []byte {
	out := make([]byte, 0, len(t.src)-(to-from)+len(s))
	out = append(out, t.src[:from]...)
	out = append(out, s...)
	return append(out, t.src[to:]...)
}

// insertLines puts whole lines (s ends with the newline) after the line
// that holds off-1.
func (t *text) insertLines(off int, s string) []byte {
	at := t.nextLine(off - 1)
	if at == len(t.src) && len(t.src) > 0 && t.src[len(t.src)-1] != '\n' {
		s = t.nl + s
	}
	return t.splice(at, at, s)
}

// unit is the file's indentation step: from the first nested block
// mapping, else from an indented block list, else 2.
func (t *text) unit() int {
	unit := 0
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if unit > 0 || n.Kind != yaml.MappingNode || isFlow(n) {
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if v.Kind == yaml.MappingNode && !isFlow(v) && len(v.Content) > 0 && v.Column > k.Column {
				unit = v.Column - k.Column
				return
			}
			walk(v)
		}
	}
	if t.root != nil {
		walk(t.root)
		if unit == 0 {
			for i := 0; i+1 < len(t.root.Content); i += 2 {
				k, v := t.root.Content[i], t.root.Content[i+1]
				if v.Kind == yaml.SequenceNode && !isFlow(v) && v.Column > k.Column {
					return v.Column - k.Column
				}
			}
		}
	}
	if unit == 0 {
		unit = 2
	}
	return unit
}

// lookup follows path from the top-level mapping. It returns the pair
// found at the end (k, v), or, when part of the path is missing, the
// deepest node it reached: parent (a mapping, or nil for an empty
// document) or, when that is an empty key, its key nk and value nv; rest
// is what is missing.
type place struct {
	k, v   *yaml.Node // the pair, when the whole path exists
	parent *yaml.Node // the mapping to add rest to
	pk     *yaml.Node // the key whose value is parent (nil at the top)
	nk, nv *yaml.Node // a key with a null value, to put rest below
	rest   []string
}

func (t *text) lookup(path []string) (place, error) {
	m := t.root
	var mk *yaml.Node
	for i, key := range path {
		if m == nil {
			return place{rest: path[i:]}, nil
		}
		k, v := pair(m, key)
		if k == nil {
			return place{parent: m, pk: mk, rest: path[i:]}, nil
		}
		if i == len(path)-1 {
			return place{k: k, v: v, parent: m, pk: mk}, nil
		}
		switch {
		case isNull(v):
			return place{nk: k, nv: v, parent: m, pk: mk, rest: path[i+1:]}, nil
		case v.Kind != yaml.MappingNode:
			return place{}, ErrLayout
		}
		m, mk = v, k
	}
	return place{}, ErrLayout
}

func pair(m *yaml.Node, key string) (k, v *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Kind == yaml.ScalarNode && m.Content[i].Value == key {
			return m.Content[i], m.Content[i+1]
		}
	}
	return nil, nil
}

func (t *text) has(path []string) bool {
	p, err := t.lookup(path)
	return err == nil && p.k != nil
}

// block renders the missing keys of rest, one per line, the last with
// leaf, starting at indent ind.
func block(rest []string, leaf string, ind, unit int, nl string) string {
	var b strings.Builder
	for i, k := range rest {
		b.WriteString(strings.Repeat(" ", ind+i*unit))
		b.WriteString(quote(k))
		b.WriteString(":")
		if i == len(rest)-1 {
			b.WriteString(" " + leaf)
		}
		b.WriteString(nl)
	}
	return b.String()
}

// flow renders the same as "k1: {k2: leaf}".
func flow(rest []string, leaf string) string {
	s := leaf
	for i := len(rest) - 1; i >= 0; i-- {
		if i < len(rest)-1 {
			s = "{" + s + "}"
		}
		s = quote(rest[i]) + ": " + s
	}
	return s
}

// add puts path (missing in part or whole) into the file with value leaf
// (a scalar or a flow list, already quoted).
func (t *text) add(p place, leaf string) ([]byte, error) {
	unit := t.unit()
	switch {
	case p.nk != nil && emptyNull(p.nv):
		at, err := t.colon(p.nk)
		if err != nil {
			return nil, err
		}
		if isFlow(p.parent) {
			return t.splice(at, at, " {"+flow(p.rest, leaf)+"}"), nil
		}
		ind, err := t.indent(p.nk)
		if err != nil {
			return nil, err
		}
		return t.insertLines(at, block(p.rest, leaf, len(ind)+unit, unit, t.nl)), nil
	case p.nk != nil: // ~ or null
		s := t.start(p.nv)
		e, err := t.scalarEnd(p.nv)
		if err != nil {
			return nil, err
		}
		return t.splice(s, e, "{"+flow(p.rest, leaf)+"}"), nil
	case p.parent == nil:
		// An empty document (a new file, or only comments): at its end.
		s := block(p.rest, leaf, 0, unit, t.nl)
		if n := len(t.src); n > 0 && t.src[n-1] != '\n' {
			s = t.nl + s
		}
		return append(append([]byte(nil), t.src...), s...), nil
	case isFlow(p.parent):
		if len(p.parent.Content) == 0 {
			s := t.start(p.parent) + 1
			return t.splice(s, s, flow(p.rest, leaf)), nil
		}
		n := len(p.parent.Content)
		e, err := t.pairEnd(p.parent.Content[n-2], p.parent.Content[n-1])
		if err != nil {
			return nil, err
		}
		return t.splice(e, e, ", "+flow(p.rest, leaf)), nil
	}
	ind, err := t.indent(p.parent.Content[0])
	if err != nil {
		return nil, err
	}
	e, err := t.end(p.parent)
	if err != nil {
		return nil, err
	}
	return t.insertLines(e, block(p.rest, leaf, len(ind), unit, t.nl)), nil
}

// setScalar sets path to the scalar s (quoted already).
func (t *text) setScalar(path []string, s string) ([]byte, error) {
	p, err := t.lookup(path)
	if err != nil {
		return nil, err
	}
	if p.k == nil {
		return t.add(p, s)
	}
	if emptyNull(p.v) {
		at, err := t.colon(p.k)
		if err != nil {
			return nil, err
		}
		return t.splice(at, at, " "+s), nil
	}
	if p.v.Kind != yaml.ScalarNode {
		return nil, ErrLayout
	}
	e, err := t.scalarEnd(p.v)
	if err != nil {
		return nil, err
	}
	return t.splice(t.start(p.v), e, s), nil
}

// deleteKey removes path's key and value; nothing when it is missing.
// Comments on the lines above the key stay.
func (t *text) deleteKey(path []string) ([]byte, error) {
	p, err := t.lookup(path)
	if err != nil {
		return nil, err
	}
	if p.k == nil {
		return t.src, nil
	}
	e, err := t.pairEnd(p.k, p.v)
	if err != nil {
		return nil, err
	}
	if isFlow(p.parent) {
		return t.removeFlow(t.start(p.k), e)
	}
	if _, err := t.indent(p.k); err != nil {
		return nil, err
	}
	return t.splice(t.lineStart(t.start(p.k)), t.nextLine(e-1), ""), nil
}

// removeFlow removes the element src[s:e] of a flow collection with one
// of the commas beside it.
func (t *text) removeFlow(s, e int) ([]byte, error) {
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }
	j := e
	for j < len(t.src) && space(t.src[j]) {
		j++
	}
	if j < len(t.src) && t.src[j] == ',' {
		j++
		for j < len(t.src) && (t.src[j] == ' ' || t.src[j] == '\t') {
			j++
		}
		return t.splice(s, j, ""), nil
	}
	i := s - 1
	for i >= 0 && space(t.src[i]) {
		i--
	}
	switch {
	case i >= 0 && t.src[i] == ',':
		return t.splice(i, e, ""), nil
	case i >= 0 && (t.src[i] == '[' || t.src[i] == '{'):
		return t.splice(s, e, ""), nil
	}
	return nil, ErrLayout
}

// listAdd appends the item s (quoted already) to the list at path, making
// the key (as [s]) when it is missing.
func (t *text) listAdd(path []string, s string) ([]byte, error) {
	p, err := t.lookup(path)
	if err != nil {
		return nil, err
	}
	switch {
	case p.k == nil:
		return t.add(p, "["+s+"]")
	case emptyNull(p.v):
		at, err := t.colon(p.k)
		if err != nil {
			return nil, err
		}
		return t.splice(at, at, " ["+s+"]"), nil
	case isNull(p.v):
		e, err := t.scalarEnd(p.v)
		if err != nil {
			return nil, err
		}
		return t.splice(t.start(p.v), e, "["+s+"]"), nil
	case p.v.Kind != yaml.SequenceNode:
		return nil, ErrLayout
	case isFlow(p.v) && len(p.v.Content) == 0:
		at := t.start(p.v) + 1
		return t.splice(at, at, s), nil
	}
	last := p.v.Content[len(p.v.Content)-1]
	e, err := t.end(last)
	if err != nil {
		return nil, err
	}
	if isFlow(p.v) {
		return t.splice(e, e, ", "+s), nil
	}
	ls, is := t.lineStart(t.start(last)), t.start(last)
	prefix := string(t.src[ls:is])
	if strings.TrimLeft(prefix, " ") == "" || strings.TrimSpace(prefix) != "-" {
		return nil, ErrLayout
	}
	return t.insertLines(e, prefix+s+t.nl), nil
}

// listRemove removes the first item of the list at path that match
// accepts; ok false when none does. A block list it empties becomes [].
func (t *text) listRemove(path []string, match func(string) bool) (out []byte, ok bool, err error) {
	p, err := t.lookup(path)
	if err != nil || p.k == nil || p.v.Kind != yaml.SequenceNode {
		return t.src, false, err
	}
	for _, it := range p.v.Content {
		if it.Kind != yaml.ScalarNode || !match(it.Value) {
			continue
		}
		e, err := t.scalarEnd(it)
		if err != nil {
			return nil, false, err
		}
		if isFlow(p.v) {
			out, err := t.removeFlow(t.start(it), e)
			return out, err == nil, err
		}
		ls, is := t.lineStart(t.start(it)), t.start(it)
		if strings.TrimSpace(string(t.src[ls:is])) != "-" {
			return nil, false, ErrLayout
		}
		if rest := strings.TrimSpace(string(t.src[e:t.nextLine(e)])); rest != "" && !strings.HasPrefix(rest, "#") {
			return nil, false, ErrLayout
		}
		out := t.splice(ls, t.nextLine(e), "")
		if len(p.v.Content) == 1 {
			// The key now has nothing after it: write [] there.
			at, err := t.colon(p.k)
			if err != nil {
				return nil, false, err
			}
			out = append(append(append([]byte(nil), out[:at]...), " []"...), out[at:]...)
		}
		return out, true, nil
	}
	return t.src, false, nil
}

// quote writes s as a YAML scalar that reads back as the string s, in a
// block or a flow context: plain when it can be, else single-quoted.
func quote(s string) string {
	if s != "" && plainOK(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func plainOK(s string) bool {
	for _, doc := range []string{"[" + s + "]", "k: " + s + "\n", "- " + s + "\n"} {
		var n yaml.Node
		if yaml.Unmarshal([]byte(doc), &n) != nil || len(n.Content) != 1 {
			return false
		}
		c := n.Content[0]
		var v *yaml.Node
		switch {
		case c.Kind == yaml.SequenceNode && len(c.Content) == 1:
			v = c.Content[0]
		case c.Kind == yaml.MappingNode && len(c.Content) == 2:
			v = c.Content[1]
		default:
			return false
		}
		if v.Kind != yaml.ScalarNode || v.Tag != "!!str" || v.Value != s || v.Style != 0 {
			return false
		}
	}
	return true
}
