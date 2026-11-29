package proto

import (
	"hash/fnv"
	"strconv"
	"strings"
)

// Policy is an app's policy as the sandbox caches it: the policy file
// below the cache directory (names.CachePolicy), which the preload library
// reads (preload/route.h, fps_policy_*) and the command too. The agent
// sends it with every answer; one field per line:
//
//	gen <generation>
//	level <off|explicit|listed|fallback|full>
//	forward <name or absolute path>   (any number)
//	local <name>                      (any number)
type Policy struct {
	Gen     string
	Level   string
	Forward []string
	Local   []string
}

// MaxPolicy bounds the policy file: the preload library reads it into a
// buffer of this size, and treats a longer file as level explicit.
const MaxPolicy = 16 << 10

// body is the text without the gen line.
func (p Policy) body() string {
	var b strings.Builder
	b.WriteString("level " + p.Level + "\n")
	for _, f := range p.Forward {
		b.WriteString("forward " + f + "\n")
	}
	for _, l := range p.Local {
		b.WriteString("local " + l + "\n")
	}
	return b.String()
}

// Text is the policy file's content.
func (p Policy) Text() string { return "gen " + p.Gen + "\n" + p.body() }

// WithGen sets Gen from the configuration file's fingerprint and the
// policy itself: it changes with the file, so that the sandbox drops what
// it cached under the old one.
func (p Policy) WithGen(fingerprint string) Policy {
	h := fnv.New64a()
	h.Write([]byte(fingerprint + "\x00" + p.body()))
	p.Gen = strconv.FormatUint(h.Sum64(), 16)
	return p
}

// ParsePolicy reads a policy file; lines it does not know are skipped.
// Without a level line, Level is "".
func ParsePolicy(text string) Policy {
	var p Policy
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(line, " ")
		if !ok || v == "" {
			continue
		}
		switch k {
		case "gen":
			p.Gen = v
		case "level":
			if p.Level == "" {
				p.Level = v
			}
		case "forward":
			p.Forward = append(p.Forward, v)
		case "local":
			p.Local = append(p.Local, v)
		}
	}
	return p
}
