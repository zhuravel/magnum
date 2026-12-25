package cli

// The session skill (skills/magnum-session/SKILL.md, magnum.SessionSkill):
// how a chat session a person talks to works on a PR magnum watches. `magnum
// hooks install|uninstall|status` handles it beside the agent hooks, by the
// hook script's rules: a marker, a version, a refusal of a file that is not
// magnum's, links written through. No daemon writes it, and no role of
// magnum's is handed it.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"

	"github.com/zhuravel/magnum"
	"github.com/zhuravel/magnum/internal/agenthooks"
)

const (
	// sessionSkillVersion is the version in the embedded skill's header: raise
	// both when its text changes.
	sessionSkillVersion = 1
	// sessionSkillMarker begins the line that marks a SKILL.md as magnum's.
	// It stands below the frontmatter, which has to come first.
	sessionSkillMarker = "<!-- managed by magnum: session skill"
)

var sessionSkillLine = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(sessionSkillMarker) + ` v([0-9]{1,6});`)

// sessionSkillHeader reads the version of an installed skill, and whether
// the file is magnum's own, which the install may overwrite.
func sessionSkillHeader(b []byte) (version int, managed bool) {
	m := sessionSkillLine.FindSubmatch(b)
	if m == nil {
		return 0, false
	}
	version, _ = strconv.Atoi(string(m[1]))
	return version, true
}

// sessionSkill is one place the skill goes.
type sessionSkill struct {
	agent string // agenthooks.AgentClaude or AgentCodex
	path  string // the SKILL.md
}

// sessionSkills are the places of the skill for targets, each once: Claude's
// is skills/ in its config directory. Codex's is .agents/skills in the
// user's home, which every Codex home reads: Codex 0.180.0 documents it and
// calls $CODEX_HOME/skills deprecated (codex-rs/ext/skills/src/host_roots.rs).
// A target whose home cannot be used (hookHomeProblem) gets none.
func sessionSkills(targets []hookTarget, home string) []sessionSkill {
	var out []sessionSkill
	for _, t := range targets {
		if hookHomeProblem(t) != "" {
			continue
		}
		root := filepath.Join(t.dir, "skills")
		if t.agent == agenthooks.AgentCodex {
			root = filepath.Join(home, ".agents", "skills")
		}
		s := sessionSkill{agent: t.agent, path: filepath.Join(root, "magnum-session", "SKILL.md")}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// label is the skill as a line begins with it: "claude session skill".
func (s sessionSkill) label() string { return s.agent + " session skill" }

// installCmd is the command that writes the skill.
func (s sessionSkill) installCmd() string { return "magnum hooks install " + s.agent }

// danglingLink says that the SKILL.md or one of the folders above it, up to
// the one that holds skills/, is a link to nothing ("" when none is).
func (s sessionSkill) danglingLink() string {
	path := s.path
	for range 4 {
		if link := danglingLink(path); link != "" {
			return link
		}
		path = filepath.Dir(path)
	}
	return ""
}

// sessionSkillStatus is what stands at a skill's place, in the hooks' states
// (hookCurrent, hookOutdated, hookMissing, hookModified, hookRefused).
type sessionSkillStatus struct {
	s       sessionSkill
	state   string
	version int    // the installed skill's
	why     string // what is wrong, for modified and refused
	fix     string // what to do about it; "" when current
	blocked bool   // the install refuses the place: fix comes first
}

// line is the status as one line, in the hooks' form (hookStatus.line).
func (st sessionSkillStatus) line() string {
	out := st.s.label() + ": " + st.state
	switch {
	case st.state == hookOutdated:
		out += fmt.Sprintf(" (v%d < v%d)", st.version, sessionSkillVersion)
	case st.version > 0:
		out += fmt.Sprintf(" (v%d)", st.version)
	}
	out += " (" + inspTilde(st.s.path) + ")"
	if st.why != "" {
		out += ": " + st.why
	}
	return out
}

// readSessionSkill reads the state of the skill at s.
func readSessionSkill(s sessionSkill) sessionSkillStatus {
	st := sessionSkillStatus{s: s, fix: s.installCmd()}
	set := func(state, why string) sessionSkillStatus { st.state, st.why = state, why; return st }
	blocked := func(state, why, fix string) sessionSkillStatus {
		st.blocked, st.fix = true, fix
		return set(state, why)
	}
	if !filepath.IsAbs(s.path) {
		return blocked(hookRefused, "your home directory is not an absolute path", "set HOME in this shell to an absolute path, then "+s.installCmd())
	}
	if link := s.danglingLink(); link != "" {
		return blocked(hookModified, link, "restore the link's target or remove the link, then "+s.installCmd())
	}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return set(hookMissing, "")
	}
	if err != nil {
		return blocked(hookModified, "cannot read it: "+unwrapPathErr(err).Error(), "make "+inspTilde(s.path)+" readable, then "+s.installCmd())
	}
	version, managed := sessionSkillHeader(b)
	st.version = version
	switch {
	case !managed:
		return blocked(hookModified, "the file there is not magnum's (no `"+sessionSkillMarker+"` line)",
			"move "+inspTilde(s.path)+" away (it is not magnum's), then "+s.installCmd())
	case version > sessionSkillVersion:
		return blocked(hookModified, fmt.Sprintf("the skill is a newer magnum's (v%d > v%d)", version, sessionSkillVersion),
			"run the newer magnum's `"+s.installCmd()+"`")
	case version < sessionSkillVersion:
		return set(hookOutdated, "")
	case !bytes.Equal(b, magnum.SessionSkill):
		return set(hookModified, fmt.Sprintf("the skill differs from this build's (v%d)", sessionSkillVersion))
	}
	st.fix = ""
	return set(hookCurrent, "")
}

// planSkillInstalls reads each skill's place; the errors are the places the
// install refuses.
func planSkillInstalls(skills []sessionSkill) (plans []sessionSkillStatus, refused []error) {
	for _, s := range skills {
		st := readSessionSkill(s)
		if st.blocked {
			refused = append(refused, fmt.Errorf("%s: %s: %s; nothing changed\nfix: %s", s.label(), s.path, st.why, st.fix))
			continue
		}
		plans = append(plans, st)
	}
	return plans, refused
}

// installSkills writes the skills of plans that are not this build's, and
// reports whether each write went well.
func installSkills(out, errOut io.Writer, plans []sessionSkillStatus, dry bool) bool {
	ok := true
	for _, st := range plans {
		s := st.s
		w := hookWrite{path: resolvedPath(s.path), data: magnum.SessionSkill, mode: 0o644}
		switch {
		case st.state == hookCurrent:
			fmt.Fprintln(out, st.line())
		case dry:
			fmt.Fprintf(out, "dry-run: %s: would write %s (v%d)\n", s.label(), inspTilde(w.path), sessionSkillVersion)
		default:
			if err := w.apply(); err != nil {
				fmt.Fprintf(errOut, "magnum hooks install: %s: write %s: %v\n", s.label(), w.path, err)
				ok = false
				continue
			}
			fmt.Fprintf(out, "%s: wrote %s (v%d)\n", s.label(), inspTilde(w.path), sessionSkillVersion)
		}
	}
	return ok
}

// sessionSkillRemoval is the uninstall's plan for one skill.
type sessionSkillRemoval struct {
	s       sessionSkill
	foreign bool // the file there is not magnum's: it is left alone
}

// planSkillRemovals reads each skill's place; one with no file has no plan,
// and the errors are the files that cannot be read.
func planSkillRemovals(skills []sessionSkill) (plans []sessionSkillRemoval, refused []error) {
	for _, s := range skills {
		b, err := os.ReadFile(s.path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			refused = append(refused, fmt.Errorf("%s: cannot read %s: %w; nothing changed", s.label(), s.path, unwrapPathErr(err)))
		default:
			_, managed := sessionSkillHeader(b)
			plans = append(plans, sessionSkillRemoval{s: s, foreign: !managed})
		}
	}
	return plans, refused
}

// uninstallSkills removes the skills of plans that are magnum's, each with
// its folder when that is left empty, and reports whether each removal went
// well.
func uninstallSkills(out, errOut io.Writer, plans []sessionSkillRemoval, dry bool) bool {
	ok := true
	for _, p := range plans {
		label, shown := p.s.label(), inspTilde(p.s.path)
		switch {
		case p.foreign:
			fmt.Fprintf(out, "%s: %s is not magnum's; left alone\n", label, shown)
		case dry:
			fmt.Fprintf(out, "dry-run: %s: would remove %s\n", label, shown)
		default:
			if err := (hookWrite{path: p.s.path}).apply(); err != nil {
				fmt.Fprintf(errOut, "magnum hooks uninstall: %s: remove %s: %v\n", label, p.s.path, err)
				ok = false
				continue
			}
			dir := filepath.Dir(p.s.path)
			if fi, err := os.Lstat(dir); err == nil && fi.IsDir() { // never a link to a folder
				_ = os.Remove(dir) // fails while the folder holds another file, which stays
			}
			fmt.Fprintf(out, "%s: removed %s\n", label, shown)
		}
	}
	return ok
}
