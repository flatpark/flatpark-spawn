package proto

import (
	"hash/fnv"
	"strconv"
	"strings"
)

// Policy is an app's policy: the policy file in the app's directory
// (ROOT/apps/<app>/policy, names.CachePolicy), which the agent writes on
// the host (internal/policyfile) and the preload library (preload/route.h,
// fps_policy_*) and the command read in the sandbox. One field per line:
//
//	format <n>                        (PolicyFormat; none means 1)
//	gen <generation>
//	level <off|explicit|listed|fallback|full>
//	forward <name or absolute path>   (any number)
//	local <name>                      (any number)
type Policy struct {
	// Format is the file's format version ("" read as "1").
	Format  string
	Gen     string
	Level   string
	Forward []string
	Local   []string
}

// PolicyFormat is the policy file's format this version writes and
// reads. A file of another format (another version's agent wrote it) is
// read as no policy, level explicit, and refreshed: this version's agent
// then writes it again. The preload library checks the same
// (route.h's FPS_POLICY_FORMAT; internal/routetest compares them). A
// change the old readers would misread takes a new number; new lines
// they skip do not.
const PolicyFormat = "1"

// KnownFormat: the file is of PolicyFormat (no format line counts as 1).
func (p Policy) KnownFormat() bool { return p.Format == "" || p.Format == PolicyFormat }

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

// Text is the policy file's content, of PolicyFormat.
func (p Policy) Text() string {
	return "format " + PolicyFormat + "\ngen " + p.Gen + "\n" + p.body()
}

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
		case "format":
			if p.Format == "" {
				p.Format = v
			}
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
