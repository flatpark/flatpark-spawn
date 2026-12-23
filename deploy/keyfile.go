package deploy

import (
	"strings"
)

// keyfile is a GKeyFile (a Flatpak override) edited line by line: every
// line the switch does not touch is written back as it was read, so that
// writing the switch's entries and removing them again gives the file
// back byte for byte (for files as flatpak writes them: groups separated
// by one blank line, lists ending in ';').
type keyfile struct {
	head   []string // lines before the first group
	groups []*kfGroup
	// noFinalNewline: the file did not end in a newline.
	noFinalNewline bool
}

type kfGroup struct {
	name   string
	header string
	lines  []string // raw, blank and comment lines included
	// added: made by this edit (removed again when it ends up empty).
	added bool
}

func parseKeyfile(b []byte) *keyfile {
	kf := &keyfile{}
	s := string(b)
	if s == "" {
		return kf
	}
	if !strings.HasSuffix(s, "\n") {
		kf.noFinalNewline = true
	} else {
		s = s[:len(s)-1]
	}
	var cur *kfGroup
	for _, l := range strings.Split(s, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			cur = &kfGroup{name: t[1 : len(t)-1], header: l}
			kf.groups = append(kf.groups, cur)
			continue
		}
		if cur == nil {
			kf.head = append(kf.head, l)
		} else {
			cur.lines = append(cur.lines, l)
		}
	}
	return kf
}

func (kf *keyfile) bytes() []byte {
	var lines []string
	lines = append(lines, kf.head...)
	for _, g := range kf.groups {
		lines = append(lines, g.header)
		lines = append(lines, g.lines...)
	}
	if len(lines) == 0 {
		return nil
	}
	s := strings.Join(lines, "\n")
	if !kf.noFinalNewline {
		s += "\n"
	}
	return []byte(s)
}

// empty: nothing but blank lines and comments left.
func (kf *keyfile) empty() bool {
	for _, l := range kf.head {
		if strings.TrimSpace(l) != "" {
			return false
		}
	}
	return len(kf.groups) == 0
}

func (kf *keyfile) group(name string) *kfGroup {
	for _, g := range kf.groups {
		if g.name == name {
			return g
		}
	}
	return nil
}

// addGroup appends a group, after one blank line (as flatpak separates
// them). The blank line goes with the group before, and is taken back
// when the new group is removed (dropGroup).
func (kf *keyfile) addGroup(name string) *kfGroup {
	if g := kf.group(name); g != nil {
		return g
	}
	if n := len(kf.groups); n > 0 {
		last := kf.groups[n-1]
		if len(last.lines) == 0 || strings.TrimSpace(last.lines[len(last.lines)-1]) != "" {
			last.lines = append(last.lines, "")
		}
	} else if len(kf.head) > 0 && strings.TrimSpace(kf.head[len(kf.head)-1]) != "" {
		kf.head = append(kf.head, "")
	}
	g := &kfGroup{name: name, header: "[" + name + "]", added: true}
	kf.groups = append(kf.groups, g)
	return g
}

// dropEmptyGroups removes the groups without a key left, and the blank
// line before what is then the end of the file.
func (kf *keyfile) dropEmptyGroups() {
	var keep []*kfGroup
	for _, g := range kf.groups {
		hasKey := false
		for _, l := range g.lines {
			if _, _, ok := splitKV(l); ok {
				hasKey = true
			}
		}
		if hasKey {
			keep = append(keep, g)
		}
	}
	if len(keep) == len(kf.groups) {
		return
	}
	kf.groups = keep
	// The blank line that separated the dropped (last) group.
	if n := len(kf.groups); n > 0 {
		last := kf.groups[n-1]
		for len(last.lines) > 0 && strings.TrimSpace(last.lines[len(last.lines)-1]) == "" {
			last.lines = last.lines[:len(last.lines)-1]
		}
	} else {
		for len(kf.head) > 0 && strings.TrimSpace(kf.head[len(kf.head)-1]) == "" {
			kf.head = kf.head[:len(kf.head)-1]
		}
	}
}

// splitKV reads "key=value" (not a comment).
func splitKV(l string) (key, value string, ok bool) {
	t := strings.TrimLeft(l, " \t")
	if t == "" || t[0] == '#' || t[0] == '[' {
		return "", "", false
	}
	k, v, ok := strings.Cut(t, "=")
	if !ok {
		return "", "", false
	}
	return strings.TrimRight(k, " \t"), strings.TrimLeft(v, " \t"), true
}

// get returns the unescaped value of key in group.
func (kf *keyfile) get(group, key string) (string, bool) {
	g := kf.group(group)
	if g == nil {
		return "", false
	}
	for _, l := range g.lines {
		if k, v, ok := splitKV(l); ok && k == key {
			return unescape(v), true
		}
	}
	return "", false
}

// keys lists the keys of group with their unescaped values, in order.
func (kf *keyfile) keys(group string) [][2]string {
	g := kf.group(group)
	if g == nil {
		return nil
	}
	var out [][2]string
	for _, l := range g.lines {
		if k, v, ok := splitKV(l); ok {
			out = append(out, [2]string{k, unescape(v)})
		}
	}
	return out
}

// set writes key in group: in place when it is there, else after the
// group's last key.
func (kf *keyfile) set(group, key, value string) {
	line := key + "=" + escape(value)
	g := kf.addGroup(group)
	last := -1
	for i, l := range g.lines {
		if k, _, ok := splitKV(l); ok {
			if k == key {
				g.lines[i] = line
				return
			}
			last = i
		}
	}
	g.lines = append(g.lines[:last+1], append([]string{line}, g.lines[last+1:]...)...)
}

// del removes key from group.
func (kf *keyfile) del(group, key string) {
	g := kf.group(group)
	if g == nil {
		return
	}
	for i, l := range g.lines {
		if k, _, ok := splitKV(l); ok && k == key {
			g.lines = append(g.lines[:i], g.lines[i+1:]...)
			return
		}
	}
}

// list reads a ';'-separated list value.
func (kf *keyfile) list(group, key string) []string {
	v, ok := kf.get(group, key)
	if !ok {
		return nil
	}
	var out []string
	for _, it := range strings.Split(v, ";") {
		if it != "" {
			out = append(out, it)
		}
	}
	return out
}

// setList writes a list as flatpak does (every item followed by ';'), or
// removes the key when it is empty.
func (kf *keyfile) setList(group, key string, items []string) {
	if len(items) == 0 {
		kf.del(group, key)
		return
	}
	kf.set(group, key, strings.Join(items, ";")+";")
}

// GKeyFile's escapes in values: \s (a leading space), \n, \t, \r, \\.
func escape(v string) string {
	var b strings.Builder
	for i, r := range v {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == ' ' && i == 0:
			b.WriteString(`\s`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func unescape(v string) string {
	if !strings.Contains(v, `\`) {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] != '\\' || i+1 == len(v) {
			b.WriteByte(v[i])
			continue
		}
		i++
		switch v[i] {
		case 's':
			b.WriteByte(' ')
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		default:
			b.WriteByte(v[i])
		}
	}
	return b.String()
}
