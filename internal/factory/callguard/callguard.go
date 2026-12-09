// Package callguard is the guard of a PR's call liaison (stdlib only): the
// check its PreToolUse hook runs before each tool call of the agent
// (`magnum factory call-guard`), which lets through the reads of its
// folder, its question dialog and, of the shell, only `magnum fix <its PR>
// --decide <thread>=<reply>`, the one command that changes anything, and
// that only after you picked "Post it" in a question that showed each of
// its replies (Record, which its PostToolUse hook runs, keeps your answer).
// It fails closed: a payload, a rule or a line it cannot read is refused.
package callguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// payload is the part of Claude's hook input the guard reads.
type payload struct {
	Event string          `json:"hook_event_name"`
	Tool  string          `json:"tool_name"`
	Input json.RawMessage `json:"tool_input"`
}

// fields are the parts of a tool's input the guard checks.
type fields struct {
	Command  string `json:"command"`   // Bash
	FilePath string `json:"file_path"` // Read
	Path     string `json:"path"`      // Glob, Grep
	Pattern  string `json:"pattern"`   // Glob
	Glob     string `json:"glob"`      // Grep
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
	var (
		p  payload
		in fields
	)
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Input) > 0 && json.Unmarshal(p.Input, &in) != nil {
		return errors.New("the guard cannot read this tool call: refused")
	}
	switch p.Tool {
	case toolAsk:
		return r.newQuestion(p.Input)
	case toolRead:
		return r.inDir("Read", in.FilePath)
	case toolGlob:
		if err := r.relative("Glob's pattern", in.Pattern); err != nil {
			return err
		}
		return r.optDir("Glob", in.Path)
	case toolGrep:
		if err := r.relative("Grep's glob", in.Glob); err != nil {
			return err
		}
		return r.optDir("Grep", in.Path)
	case toolBash:
		values, dry, err := r.parse(in.Command)
		if err != nil || dry { // a dry run posts nothing: it needs no answer
			return err
		}
		return r.approved(values)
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

// relative refuses a pattern that leaves the folder or may: absolute
// (unless in r.Dir), with a ".." element, a brace (whose alternatives may
// hold one) or a leading ~ (a home folder).
func (r Rule) relative(what, pattern string) error {
	if strings.ContainsAny(pattern, "{}") || strings.HasPrefix(pattern, "~") {
		return fmt.Errorf("%s %s: no braces and no ~ in the call liaison's patterns, which stay in its folder %s: refused",
			what, pattern, r.Dir)
	}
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

// Command returns nil when the shell line has the one shape the liaison
// may run under r: `<Bin> fix <PR> --decide <thread>=<reply>...`, the PR by
// its key or its link (any case), one --decide value or more (`--decide v`
// or `--decide=v`) and at most --dry-run besides, the words split as a
// shell splits them (Words). Decide lets a post of that shape through only
// on your answer besides (approved).
func (r Rule) Command(line string) error {
	_, _, err := r.parse(line)
	return err
}

// parse reads the shell line as Command checks it: its --decide values, in
// their order, and whether it is a dry run.
func (r Rule) parse(line string) (values []string, dry bool, err error) {
	words, err := Words(line)
	if err != nil {
		return nil, false, fmt.Errorf("%w: the call liaison's shell runs %s alone", err, r.usage())
	}
	if len(words) < 3 || words[0] != r.Bin || words[1] != "fix" {
		return nil, false, fmt.Errorf("the call liaison's shell runs %s alone: refused", r.usage())
	}
	var refs, decide []string
	for i := 2; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "--decide":
			if i+1 == len(words) {
				return nil, false, errors.New("--decide takes <thread>=<reply>: refused")
			}
			i++
			decide = append(decide, words[i])
		case strings.HasPrefix(w, "--decide="):
			decide = append(decide, strings.TrimPrefix(w, "--decide="))
		case w == "--dry-run":
			dry = true
		case strings.HasPrefix(w, "-"):
			return nil, false, fmt.Errorf("fix %s: the call liaison runs fix with --decide (and --dry-run) alone: refused", w)
		default:
			refs = append(refs, w)
		}
	}
	if len(refs) != 1 || !r.samePR(refs[0]) {
		return nil, false, fmt.Errorf("the call liaison decides on %s alone: run %s", r.PR, r.usage())
	}
	if len(decide) == 0 {
		return nil, false, fmt.Errorf("the call liaison runs fix with --decide alone: run %s", r.usage())
	}
	for _, v := range decide {
		thread, reply, ok := strings.Cut(v, "=")
		switch {
		case !ok || !threadRe.MatchString(strings.TrimSpace(thread)) || strings.TrimSpace(reply) == "":
			return nil, false, fmt.Errorf("--decide %q: it takes <thread id or link>=<your reply>, the reply not empty: refused", v)
		case hides(v, false):
			return nil, false, fmt.Errorf("--decide %q: a reply on one line, with no control character or bidi mark, "+
				"which can hide text from the operator: refused", v)
		}
	}
	return decide, dry, nil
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

// The answer the operator gives before a post: the question's options, the
// one that posts, and the file of the last answer in the liaison's folder,
// which the guard alone writes (Record) and spends (approved).
const (
	// AskedFile is the record of the last question the liaison asked and
	// the operator's answer, in its folder.
	AskedFile = ".call-asked.json"
	// PostLabel is the label of the option that posts, never the first
	// option, so a stray Enter posts nothing.
	PostLabel = "Post it"
	// WaitLabel is the label of the option that posts nothing, the first.
	WaitLabel = "Not yet"
)

// option, question and asked are a question of AskUserQuestion and the
// operator's answers, as Claude gives them and AskedFile keeps them.
type option struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type question struct {
	Question    string   `json:"question"`
	Header      string   `json:"header,omitempty"`
	Options     []option `json:"options"`
	MultiSelect bool     `json:"multiSelect"`
}

type asked struct {
	Questions []question        `json:"questions"`
	Answers   map[string]string `json:"answers"`
}

// askedPath is AskedFile in r's folder.
func (r Rule) askedPath() string { return filepath.Join(r.Dir, AskedFile) }

// noYes is the refusal of a post the operator did not say yes to: it tells
// the agent how to ask.
func (r Rule) noYes(why string) error {
	return fmt.Errorf("%s: before a post, ask with AskUserQuestion, one question alone whose text holds each --decide value "+
		"on a line of its own, exactly as it goes in the command (<thread>=<reply>), its options %q first and %q second; "+
		"post after the operator picks %q, once: refused", why, WaitLabel, PostLabel, PostLabel)
}

// newQuestion lets a question through to the operator: one whose input
// holds its questions alone (no answers or notes of the agent's own), and
// it voids the last answer, so a post waits for this one.
func (r Rule) newQuestion(input json.RawMessage) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(input, &keys); err != nil {
		return errors.New("the guard cannot read this question: refused")
	}
	for k := range keys {
		if k != "questions" {
			return fmt.Errorf("a question with %q: the operator answers the call liaison's questions, and it asks with questions alone: refused", k)
		}
	}
	if err := os.Remove(r.askedPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.New("the guard cannot void the last answer: refused")
	}
	return nil
}

// approved lets the post of values through when the last question the
// liaison asked (AskedFile) showed each of them on a line of its own, byte
// for byte, and the operator picked PostLabel, and spends that answer: one
// answer, one post. A post it refuses leaves the answer for the post it
// showed.
func (r Rule) approved(values []string) error {
	raw, err := os.ReadFile(r.askedPath())
	if err != nil {
		return r.noYes("no answer of the operator's to post on")
	}
	var a asked
	if err := json.Unmarshal(raw, &a); err != nil {
		return r.noYes("the last answer cannot be read")
	}
	if why := a.yesTo(values); why != "" {
		return r.noYes(why)
	}
	if err := os.Remove(r.askedPath()); err != nil { // another post spent it first
		return r.noYes("that answer is spent")
	}
	return nil
}

// yesTo says why a is no yes to the post of values, "" when it is one: one
// question, single select, with nothing in it that can hide text
// (hidesText), PostLabel an option but not its first, picked, and each
// value a whole line of its text.
func (a asked) yesTo(values []string) string {
	if len(a.Questions) != 1 {
		return "the last question was not one question alone"
	}
	q := a.Questions[0]
	at := slices.IndexFunc(q.Options, func(o option) bool { return o.Label == PostLabel })
	switch {
	case q.hidesText():
		return "the last question held a control character or a bidi mark, which can hide text from the operator"
	case q.MultiSelect:
		return "the last question let the operator pick more than one option"
	case at < 0:
		return fmt.Sprintf("the last question had no option %q", PostLabel)
	case at == 0:
		return fmt.Sprintf("the last question had %q as its first option, which a stray Enter picks", PostLabel)
	case a.Answers[q.Question] != PostLabel:
		return fmt.Sprintf("the operator did not pick %q", PostLabel)
	}
	lines := strings.Split(q.Question, "\n")
	for _, v := range values {
		if !slices.Contains(lines, v) {
			return fmt.Sprintf("the last question did not show --decide %q on a line of its own", v)
		}
	}
	return ""
}

// hidesText reports whether any text of q the operator reads holds a
// character that can hide or reorder text (hides), line breaks aside.
func (q question) hidesText() bool {
	if hides(q.Question, true) || hides(q.Header, true) {
		return true
	}
	return slices.ContainsFunc(q.Options, func(o option) bool { return hides(o.Label, true) || hides(o.Description, true) })
}

// hides reports whether s holds a character that can hide or reorder text
// in the terminal where the operator reads it: a C0 control (a line break
// aside when lines is true), DEL, a C1 control, a bidi embedding or
// override (U+202A to U+202E) or a bidi isolate (U+2066 to U+2069).
func hides(s string, lines bool) bool {
	for _, c := range s {
		switch {
		case c == '\n' && lines:
		case c < 0x20, c >= 0x7f && c <= 0x9f, c >= 0x202a && c <= 0x202e, c >= 0x2066 && c <= 0x2069:
			return true
		}
	}
	return false
}

// Record reads raw, Claude's PostToolUse hook input, and keeps the
// operator's answer to the liaison's question in its folder (AskedFile),
// for its post (approved). A tool call of another tool keeps nothing. An
// input that is no answered question, a failed or cancelled one included,
// keeps nothing and is the error, which Claude shows its agent: its post
// waits for a question the operator answers.
func Record(raw []byte, r Rule) error {
	if err := r.valid(); err != nil {
		return err
	}
	var p struct {
		payload
		Response json.RawMessage `json:"tool_response"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return errors.New("the guard cannot read this answer: nothing is kept, and a post waits for a question the operator answers")
	}
	if p.Tool != toolAsk {
		return nil
	}
	var (
		in struct {
			Questions []question `json:"questions"`
		}
		resp struct {
			Answers map[string]string `json:"answers"`
		}
	)
	if p.Event != "PostToolUse" || json.Unmarshal(p.Input, &in) != nil || json.Unmarshal(p.Response, &resp) != nil ||
		len(in.Questions) == 0 || len(resp.Answers) == 0 {
		return errors.New("no answer of the operator's to this question: nothing is kept, and a post waits for a question the operator answers")
	}
	b, err := json.MarshalIndent(asked{Questions: in.Questions, Answers: resp.Answers}, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(r.askedPath(), append(b, '\n'))
}

// writeAtomic writes b to path, mode 0600 (os.CreateTemp's), through a
// file beside it renamed over it: a reader sees the old record or the new
// one, whole.
func writeAtomic(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".call-asked-*.tmp")
	if err != nil {
		return fmt.Errorf("the answer cannot be kept: %w", err)
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("the answer cannot be kept: %w", err)
	}
	return nil
}
