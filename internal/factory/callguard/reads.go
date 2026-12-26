package callguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// Reads is what an agent that only reads may read (the operator agent,
// whose PreToolUse hook runs DecideReads).
type Reads struct {
	Own string // its evidence folder, absolute: all it reads, lists and searches
}

// readKeys are the inputs of the tools a reader may call, by tool: a call
// with any other is refused, so a key the guard does not check is never one
// the tool reads.
var readKeys = map[string][]string{
	toolRead: {"file_path", "offset", "limit", "pages"},
	toolGlob: {"pattern", "path"},
	toolGrep: {"pattern", "path", "glob", "output_mode", "type", "-A", "-B", "-C", "context", "-n", "-i", "-o", "head_limit", "offset", "multiline"},
}

// DecideReads reads raw, Claude's PreToolUse hook input, and returns nil
// when the tool call may run under r, else why not, in words the agent
// reads. A path is judged by where it leads, its symlinks followed; what
// the guard cannot read or find is refused.
func DecideReads(raw []byte, r Reads) error {
	if err := r.valid(); err != nil {
		return err
	}
	var p, in map[string]json.RawMessage // exact keys: a struct would take file_path in any case
	if json.Unmarshal(raw, &p) != nil || json.Unmarshal(p["tool_input"], &in) != nil || in == nil {
		return errors.New("the guard cannot read this tool call: refused")
	}
	tool, err := text(p, "tool_name")
	if err != nil {
		return err
	}
	keys, ok := readKeys[tool]
	if !ok {
		return fmt.Errorf("%q is no tool of yours: you have Read, Glob and Grep alone: refused", tool)
	}
	for k := range in {
		if !slices.Contains(keys, k) {
			return fmt.Errorf("%s with %q, which the guard does not know: refused", tool, k)
		}
	}
	switch tool {
	case toolRead:
		err = r.file(in)
	case toolGlob:
		err = r.glob(in)
	case toolGrep:
		err = r.grep(in)
	}
	return err
}

// text is the string in holds at key, "" when it holds none.
func text(in map[string]json.RawMessage, key string) (string, error) {
	raw, ok := in[key]
	if !ok {
		return "", nil
	}
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil {
		return "", fmt.Errorf("%s is no text: refused", key)
	}
	return *s, nil
}

// valid refuses a rule that does not say what it guards.
func (r Reads) valid() error {
	if !filepath.IsAbs(r.Own) || filepath.Clean(r.Own) == "/" {
		return errors.New("the read guard has a folder that is no absolute path below /: refused")
	}
	return nil
}

// file checks a Read: a regular file of the folder.
func (r Reads) file(in map[string]json.RawMessage) error {
	path, err := text(in, "file_path")
	if err != nil {
		return err
	}
	info, err := r.resolve(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is no file: refused", path)
	}
	return nil
}

// glob checks a Glob: its folder or one in it, and a pattern that stays there.
func (r Reads) glob(in map[string]json.RawMessage) error {
	path, err := text(in, "path")
	if err != nil {
		return err
	}
	pattern, err := text(in, "pattern")
	if err != nil {
		return err
	}
	if err := stays("Glob's pattern", pattern); err != nil {
		return err
	}
	if _, err := r.resolve(path); err != nil {
		return err
	}
	// The pattern's fixed first elements may name a symlink out.
	base := path
	for el := range strings.SplitSeq(pattern, "/") {
		if strings.ContainsAny(el, `*?[\`) {
			break
		}
		base = filepath.Join(base, el)
	}
	if _, err := os.Lstat(base); base == path || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_, err = r.resolve(base)
	return err
}

// grep checks a Grep: its folder or something in it.
func (r Reads) grep(in map[string]json.RawMessage) error {
	path, err := text(in, "path")
	if err != nil {
		return err
	}
	glob, err := text(in, "glob")
	if err != nil {
		return err
	}
	if err := stays("Grep's glob", glob); err != nil {
		return err
	}
	_, err = r.resolve(path)
	return err
}

// stays refuses a pattern that leaves its folder or may: absolute, with a
// ".." element, a brace (whose alternatives may hold one) or a leading ~.
func stays(what, pattern string) error {
	if strings.ContainsAny(pattern, "{}") || strings.HasPrefix(pattern, "~") || strings.HasPrefix(pattern, "/") ||
		slices.Contains(strings.Split(pattern, "/"), "..") {
		return fmt.Errorf("%s %q: a pattern below its path, with no braces, no ~ and no ..: refused", what, pattern)
	}
	return nil
}

// resolve follows path's symlinks and refuses it unless it leads into the
// evidence folder.
func (r Reads) resolve(path string) (os.FileInfo, error) {
	switch {
	case !filepath.IsAbs(path) || strings.TrimSpace(path) != path || strings.ContainsFunc(path, unicode.IsControl):
		return nil, fmt.Errorf("%q: give an absolute path: refused", path)
	case slices.Contains(strings.Split(path, "/"), ".."):
		return nil, fmt.Errorf("%s: a path with no ..: refused", path)
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("%s: no such file for you: refused", path)
	}
	own, err := filepath.EvalSymlinks(r.Own)
	if err != nil || target != own && !strings.HasPrefix(target, own+"/") {
		return nil, fmt.Errorf("%s: you read your evidence folder %s alone: refused", path, r.Own)
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil, fmt.Errorf("%s: no such file for you: refused", path)
	}
	return info, nil
}

// KeepAnswer reads raw, Claude's Stop hook input, and writes the turn's
// last message to path, an absolute path outside what the agent reads: an
// agent with no tool that writes answers through it.
func KeepAnswer(raw []byte, path string) error {
	var in struct {
		Event string  `json:"hook_event_name"`
		Text  *string `json:"last_assistant_message"`
	}
	if !filepath.IsAbs(path) || json.Unmarshal(raw, &in) != nil || in.Event != "Stop" || in.Text == nil {
		return errors.New("the guard cannot read this turn's answer")
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(*in.Text), 0o600); err != nil {
		return errors.New("the guard cannot keep this turn's answer")
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.New("the guard cannot keep this turn's answer")
	}
	return nil
}
