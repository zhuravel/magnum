package slots

// The Ruby a checkout pins, and whether its login shell runs it: a check of
// every round's readiness (internal/pipeline) and of a tool trial.

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/zhuravel/magnum/internal/execx"
)

// RubyCheckCommand is the Ruby check's command.
const RubyCheckCommand = "ruby -v"

// pinFileMax bounds the read of .ruby-version or a mise config file.
const pinFileMax = 64 << 10

// RubyPinned is the Ruby version a checkout pins.
type RubyPinned struct {
	Source  string // the file: .mise.local.toml, mise.local.toml, .mise.toml, mise.toml or .ruby-version
	Version string // digits and dots ("3.3.4", "3.3"); "" when the pin names no version this check can compare ("latest", a path)
}

// Label names the version in a message.
func (p RubyPinned) Label() string {
	if p.Version == "" {
		return "(a version this check cannot compare)"
	}
	return p.Version
}

var (
	// rubyPinRe accepts what version files put first: an optional
	// "ruby-" prefix and a dotted version, possibly followed by a suffix.
	rubyPinRe = regexp.MustCompile(`^(?:ruby-)?(\d+(?:\.\d+){0,2})(?:[-.+][0-9A-Za-z.]*)?$`)
	// rubyVersionRe finds the version in `ruby -v` output ("ruby 3.3.4p94 (...)").
	rubyVersionRe = regexp.MustCompile(`^ruby (\d+\.\d+\.\d+)`)
)

// RubyPin reads the Ruby version the checkout pins: the [tools] ruby of the
// first of .mise.local.toml, mise.local.toml, .mise.toml and mise.toml that
// has one, else .ruby-version. That is mise's own order ("Every local file
// overrides every shared file in the same directory", and each dotted file
// its undotted one: https://mise.jdx.dev/configuration.html), so a ruby that
// the rendered local mise file sets (a pool's mise_tools) is the pin over the
// one an old commit's mise.toml has. These files belong to the PR, so they
// are read through an os.Root confined to the checkout, size-limited, and
// only a dotted version ever leaves this function.
func RubyPin(checkout string) (RubyPinned, bool) {
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return RubyPinned{}, false
	}
	defer root.Close()
	read := func(name string) ([]byte, bool) {
		f, err := root.Open(name)
		if err != nil {
			return nil, false
		}
		defer f.Close()
		if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
			return nil, false
		}
		b, err := io.ReadAll(io.LimitReader(f, pinFileMax))
		return b, err == nil
	}
	for _, name := range []string{".mise.local.toml", "mise.local.toml", ".mise.toml", "mise.toml"} {
		if b, ok := read(name); ok {
			if v, ok := miseToolVersions(b)["ruby"]; ok {
				return RubyPinned{Source: name, Version: pinVersion(v)}, true
			}
		}
	}
	if b, ok := read(".ruby-version"); ok {
		line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
		return RubyPinned{Source: ".ruby-version", Version: pinVersion(strings.TrimSpace(line))}, true
	}
	return RubyPinned{}, false
}

// pinVersion is the dotted version of a pin ("ruby-3.3.4" → "3.3.4"); ""
// when it names none.
func pinVersion(s string) string {
	if m := rubyPinRe.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
		return m[1]
	}
	return ""
}

// Verdict judges a `ruby -v` that ran and whose last line is line: the
// version it printed must match the pin (a pin of "3.3" accepts any 3.3.x).
func (p RubyPinned) Verdict(line string) (detail string, ok bool) {
	m := rubyVersionRe.FindStringSubmatch(line)
	switch {
	case m == nil:
		return fmt.Sprintf("the checkout pins Ruby %s (%s) but `%s` printed no Ruby version", p.Label(), p.Source, RubyCheckCommand), false
	case p.Version == "":
		return fmt.Sprintf("runs Ruby %s; the pin in %s is not a version this check compares", m[1], p.Source), true
	case m[1] == p.Version || strings.HasPrefix(m[1], p.Version+"."):
		return "runs Ruby " + m[1], true
	}
	return fmt.Sprintf("the checkout pins Ruby %s (%s) but `%s -lc '%s'` in it runs %s", p.Version, p.Source, execx.LoginShell(), RubyCheckCommand, m[1]), false
}
