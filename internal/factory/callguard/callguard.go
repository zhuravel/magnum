// Package callguard is the guard of a PR's call liaison (stdlib only): the
// check its PreToolUse hook runs before each tool call of the agent
// (`magnum factory call-guard`), which lets through the reads of its
// folder, its question dialog and, of the shell, only `magnum fix <its PR>
// --decide <thread>=<reply>`, the one command that changes anything. It
// fails closed: a payload, a rule or a line it cannot read is refused.
package callguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Rule is what one call liaison may do.
type Rule struct {
	// Bin is the magnum binary its shell runs --decide with, an absolute
	// path: the factory daemon's own build.
	Bin string
	// PR is the PR whose calls it talks about, owner/name#N.
	PR string
	// Dir is its folder, an absolute path: its reads stay in it.
	Dir string
}

// The tools a call liaison may call.
const (
	toolRead = "Read"
	toolGlob = "Glob"
	toolGrep = "Grep"
	toolBash = "Bash"
	toolAsk  = "AskUserQuestion"
)

// payload is the part of Claude's PreToolUse hook input the guard reads.
type payload struct {
	Tool  string `json:"tool_name"`
	Input struct {
		Command  string `json:"command"`   // Bash
		FilePath string `json:"file_path"` // Read
		Path     string `json:"path"`      // Glob, Grep
		Pattern  string `json:"pattern"`   // Glob
		Glob     string `json:"glob"`      // Grep
	} `json:"tool_input"`
}

// keyRe reads a PR's key: owner/name#N.
var keyRe = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([1-9][0-9]{0,9})$`)

// urlRe reads a PR's link: https://github.com/owner/name/pull/N.
var urlRe = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]{0,9})/?$`)

// threadRe reads the thread of a --decide value: its first comment's id,
// or its link (…#discussion_r<id>), as `magnum fix` does.
var threadRe = regexp.MustCompile(`^(?:[1-9][0-9]{0,19}|https://github\.com/\S+#discussion_r[1-9][0-9]{0,19})$`)

// Decide reads raw, Claude's PreToolUse hook input, and returns nil when the
// tool call may run under r, else why not, in words the agent reads.
func Decide(raw []byte, r Rule) error {
	if err := r.valid(); err != nil {
		return err
	}
	var p payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return errors.New("the guard cannot read this tool call: refused")
	}
	switch p.Tool {
	case toolAsk:
		return nil
	case toolRead:
		return r.inDir("Read", p.Input.FilePath)
	case toolGlob:
		if err := r.relative("Glob's pattern", p.Input.Pattern); err != nil {
			return err
		}
		return r.optDir("Glob", p.Input.Path)
	case toolGrep:
		if err := r.relative("Grep's glob", p.Input.Glob); err != nil {
			return err
		}
		return r.optDir("Grep", p.Input.Path)
	case toolBash:
		return r.Command(p.Input.Command)
	}
	return fmt.Errorf("%q is no tool of the call liaison's: it reads its folder (Read, Glob, Grep), asks you (AskUserQuestion) "+
		"and runs %s alone", p.Tool, r.usage())
}

// valid refuses a rule that does not say what it guards.
func (r Rule) valid() error {
	if !filepath.IsAbs(r.Bin) || !filepath.IsAbs(r.Dir) || keyRe.FindStringSubmatch(r.PR) == nil {
		return errors.New("the call guard has no binary, PR or folder to guard: refused")
	}
	return nil
}

// usage is the one command the liaison's shell may run.
func (r Rule) usage() string {
	return r.Bin + " fix '" + r.PR + "' --decide '<thread>=<reply>'"
}

// inDir refuses path unless it is an absolute path in r.Dir.
func (r Rule) inDir(what, path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%s takes an absolute path in %s: refused", what, r.Dir)
	}
	rel, err := filepath.Rel(filepath.Clean(r.Dir), filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("%s of %s: the call liaison reads its folder %s alone: refused", what, path, r.Dir)
	}
	return nil
}

// optDir is inDir for a path a tool may leave out ("" is the folder, where
// the liaison runs).
func (r Rule) optDir(what, path string) error {
	if path == "" {
		return nil
	}
	return r.inDir(what, path)
}

// relative refuses a pattern that leaves the folder: absolute (unless in
// r.Dir) or with a ".." element.
func (r Rule) relative(what, pattern string) error {
	if filepath.IsAbs(pattern) {
		return r.inDir(what, pattern)
	}
	for el := range strings.SplitSeq(filepath.ToSlash(pattern), "/") {
		if el == ".." {
			return fmt.Errorf("%s %s leaves the folder %s: refused", what, pattern, r.Dir)
		}
	}
	return nil
}

// Command returns nil when the shell line may run under r: `<Bin> fix <PR>
// --decide <thread>=<reply>...`, the PR by its key or its link (any case),
// one --decide value or more (`--decide v` or `--decide=v`) and at most
// --dry-run besides, the words split as a shell splits them (Words).
func (r Rule) Command(line string) error {
	words, err := Words(line)
	if err != nil {
		return fmt.Errorf("%w: the call liaison's shell runs %s alone", err, r.usage())
	}
	if len(words) < 3 || words[0] != r.Bin || words[1] != "fix" {
		return fmt.Errorf("the call liaison's shell runs %s alone: refused", r.usage())
	}
	var refs, decide []string
	for i := 2; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "--decide":
			if i+1 == len(words) {
				return errors.New("--decide takes <thread>=<reply>: refused")
			}
			i++
			decide = append(decide, words[i])
		case strings.HasPrefix(w, "--decide="):
			decide = append(decide, strings.TrimPrefix(w, "--decide="))
		case w == "--dry-run":
		case strings.HasPrefix(w, "-"):
			return fmt.Errorf("fix %s: the call liaison runs fix with --decide (and --dry-run) alone: refused", w)
		default:
			refs = append(refs, w)
		}
	}
	if len(refs) != 1 || !r.samePR(refs[0]) {
		return fmt.Errorf("the call liaison decides on %s alone: run %s", r.PR, r.usage())
	}
	if len(decide) == 0 {
		return fmt.Errorf("the call liaison runs fix with --decide alone: run %s", r.usage())
	}
	for _, v := range decide {
		thread, reply, ok := strings.Cut(v, "=")
		if !ok || !threadRe.MatchString(strings.TrimSpace(thread)) || strings.TrimSpace(reply) == "" {
			return fmt.Errorf("--decide %q: it takes <thread id or link>=<your reply>, the reply not empty: refused", v)
		}
	}
	return nil
}

// samePR reports whether ref names r.PR: its key or its link, any case.
func (r Rule) samePR(ref string) bool {
	m := keyRe.FindStringSubmatch(ref)
	if m == nil {
		m = urlRe.FindStringSubmatch(ref)
	}
	if m == nil {
		return false
	}
	n, _ := strconv.Atoi(m[2])
	want := keyRe.FindStringSubmatch(r.PR)
	w, _ := strconv.Atoi(want[2])
	return strings.EqualFold(m[1], want[1]) && n == w
}

// Words splits line as a POSIX shell (and zsh) splits a simple command, and
// refuses any line a shell would make more of: words split on blanks;
// single quotes keep everything; double quotes keep everything but $, `,
// \ and !, which they refuse; a backslash outside quotes keeps the next
// character (not a newline); unquoted, only letters, digits and
// -_./:@+,%= stand, = and # not first in a word. So no list, pipe,
// substitution, expansion, redirection, glob, comment or subshell gets
// through.
func Words(line string) ([]string, error) {
	var (
		words []string
		cur   strings.Builder
		in    bool // in a word
	)
	end := func() {
		if in {
			words = append(words, cur.String())
			cur.Reset()
			in = false
		}
	}
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == ' ' || c == '\t':
			end()
		case c == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			if j == len(rs) {
				return nil, errors.New("an unclosed single quote")
			}
			cur.WriteString(string(rs[i+1 : j]))
			in, i = true, j
		case c == '"':
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				if strings.ContainsRune("$`\\!", rs[j]) {
					return nil, fmt.Errorf("a %q in double quotes (use single quotes)", rs[j])
				}
				j++
			}
			if j == len(rs) {
				return nil, errors.New("an unclosed double quote")
			}
			cur.WriteString(string(rs[i+1 : j]))
			in, i = true, j
		case c == '\\':
			if i+1 == len(rs) || rs[i+1] == '\n' || rs[i+1] == '\r' {
				return nil, errors.New("a backslash at a line's end")
			}
			cur.WriteRune(rs[i+1])
			in, i = true, i+1
		case bare(c):
			if !in && (c == '=' || c == '#') {
				return nil, fmt.Errorf("a word that starts with %q", c)
			}
			cur.WriteRune(c)
			in = true
		default:
			return nil, fmt.Errorf("a %q outside quotes", c)
		}
	}
	end()
	if len(words) == 0 {
		return nil, errors.New("no command")
	}
	return words, nil
}

// bare reports whether c may stand unquoted in a word.
func bare(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_./:@+,%=#", c)
}
