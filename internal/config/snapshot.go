package config

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
)

// PromptSnapshot is the prompt text and judge skills a daemon loaded once, at
// startup (Config.SnapshotPrompts), right after it checked that this build
// renders them. While a Config holds one, ResolvePrompt answers from it and
// SkillFile names the skill's copy, so a file edited on disk reaches rounds
// at the next restart, the one that checks it again (DECISIONS "Prompts are
// loaded once, at startup"). Changed tells which files differ on disk since.
// The CLI never takes one: `magnum config` and doctor read the files on disk.
// A snapshot is immutable once installed.
type PromptSnapshot struct {
	LoadedAt time.Time
	// Warnings name the skills that could not be copied (a missing or
	// unreadable file): their judges keep the configured path.
	Warnings []string

	dir     string                // pipeline.prompts_dir when loaded
	prompts map[string]snapPrompt // by prompt name
	skills  map[string]snapSkill  // by the configured skill path (RoleSkillPath)
}

type snapPrompt struct {
	p     Prompt
	stamp fileStamp // the file read; zero for an embedded default
}

type snapSkill struct {
	copy  string    // <skill dir>/<hash>/SkillCopyName
	stamp fileStamp // the configured file when it was copied
}

// fileStamp identifies a file's content cheaply: same size and modification
// time means unchanged without reading it; otherwise the hash decides.
type fileStamp struct {
	size     int64
	mod      time.Time
	sum      [sha256.Size]byte
	embedded bool // the binary's own copy: never changes under a running daemon
}

// readStamped reads the file at path and stamps it.
func readStamped(path string) ([]byte, fileStamp, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fileStamp{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fileStamp{}, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, fileStamp{}, err
	}
	return b, fileStamp{size: fi.Size(), mod: fi.ModTime(), sum: sha256.Sum256(b)}, nil
}

// same reports whether path still holds the content st stamped.
func (st fileStamp) same(path string) bool {
	if st.embedded {
		return true
	}
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	if fi.Size() == st.size && fi.ModTime().Equal(st.mod) {
		return true
	}
	b, err := os.ReadFile(path)
	return err == nil && sha256.Sum256(b) == st.sum
}

// SkillCopyName is the file name of a judge skill's startup copy
// (<skill dir>/<first 12 hex of its SHA-256>/SKILL.md).
const SkillCopyName = "SKILL.md"

// skillCopyKeep is how long a copy no current judge uses is kept: a judge
// abandoned by the restart may still be reading the one it was given.
const skillCopyKeep = 7 * 24 * time.Hour

var skillCopyDirRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

// EmbeddedSkill names the binary's own copy of the judge skill
// (magnum.Skill) as a skill source: what a judge gets without a checkout.
const EmbeddedSkill = "builtin:skills/magnum-review/SKILL.md"

// EmbeddedFixSkill names the binary's own copy of the fix skill
// (magnum.FixSkill): what a fix role gets without a checkout.
const EmbeddedFixSkill = "builtin:skills/magnum-fix/SKILL.md"

// embeddedSkills holds the binary's own skill copies by the name a skill
// source gives them (EmbeddedSkill, EmbeddedFixSkill).
var embeddedSkills = map[string][]byte{EmbeddedSkill: magnum.Skill, EmbeddedFixSkill: magnum.FixSkill}

// RoleSkillPath is the skill of r, a judge or a fix role, as SkillPath
// names a judge's. A fix role's falls back to the fix skill instead: the
// checkout's DefaultFixSkill when its skill is "" (Load leaves "" for a
// {{repo}} path without a checkout), and EmbeddedFixSkill where a judge
// gets EmbeddedSkill.
func RoleSkillPath(r Role, layout paths.Layout) string {
	if !r.Fix {
		return SkillPath(r.Skill, layout)
	}
	if src := SkillPath(cmp.Or(r.Skill, DefaultFixSkill), layout); src != EmbeddedSkill {
		return src
	}
	return EmbeddedFixSkill
}

// SkillPath is a judge's skill as a round names it: skill with {{repo}}
// replaced by layout's checkout, or layout.Skill() when skill is ""; the
// embedded skill (EmbeddedSkill) when either needs a checkout the layout
// lacks (Load expands {{repo}} and ~ already; Defaults keeps them).
func SkillPath(skill string, layout paths.Layout) string {
	switch {
	case skill == "" && layout.Skill() != "":
		return layout.Skill()
	case skill == "":
		return EmbeddedSkill
	case strings.Contains(skill, "{{repo}}") && layout.Home == "":
		return EmbeddedSkill
	case strings.Contains(skill, "{{repo}}"):
		return strings.ReplaceAll(skill, "{{repo}}", layout.Home)
	}
	return skill
}

// SnapshotPrompts loads every prompt file the roles name (each prompt kind),
// the extra names (model-fallback.md) and the partials file of each prompt
// among them (PartialsOf: SharedPrompt with a judge prompt,
// FactorySharedPrompt with a factory prompt), copies each judge's and each fix
// role's skill file (RoleSkillPath) to skillDir/<hash>/SKILL.md ("" = no copies; the roles
// keep their configured skill paths), removes copies older than a week that
// no role uses, and installs the result: from now on ResolvePrompt answers
// from it and SkillFile names the copies. A prompt that does not resolve is an
// error and nothing is installed; a skill that cannot be copied is a
// warning (PromptSnapshot.Warnings). Call it once, before the goroutines
// that resolve prompts start.
func (c *Config) SnapshotPrompts(skillDir string, now time.Time, extra ...string) (*PromptSnapshot, error) {
	return c.snapshotPrompts(skillDir, c.Roles, now, extra...)
}

// SnapshotFactoryPrompts is SnapshotPrompts for the factory daemon: the
// prompts the roles name and extra (the factory's, factory.PromptNames),
// and a copy of the skill of each factory fix role (the fixer,
// FactoryFixerRole: the fix skill, as magnum's daemon copies its fix
// role's) in skillDir, the factory's own directory, never the review
// daemon's: each prunes the copies its own roles do not use.
func (c *Config) SnapshotFactoryPrompts(skillDir string, now time.Time, extra ...string) (*PromptSnapshot, error) {
	return c.snapshotPrompts(skillDir, c.Factory.Roles, now, extra...)
}

// snapshotPrompts is SnapshotPrompts with the roles whose judges' and fix
// roles' skills it copies (skillRoles).
func (c *Config) snapshotPrompts(skillDir string, skillRoles []Role, now time.Time, extra ...string) (*PromptSnapshot, error) {
	s := &PromptSnapshot{LoadedAt: now, dir: c.Pipeline.PromptsDir, prompts: map[string]snapPrompt{}, skills: map[string]snapSkill{}}
	var names []string
	add := func(n string) {
		if n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	for _, r := range c.Roles {
		for _, kind := range PromptKinds {
			add(r.PromptFile(kind))
		}
	}
	for _, n := range extra {
		add(n)
	}
	var errs []error
	for _, n := range names {
		if isPartials(n) {
			errs = append(errs, fmt.Errorf("prompt %s: %w", n, ErrSharedPrompt))
		}
	}
	if len(errs) == 0 {
		for _, n := range slices.Clone(names) {
			add(PartialsOf(n)) // every judge and factory prompt is parsed with its partials file (ResolvePrompt)
		}
	}
	for _, name := range names {
		if err := validPromptName(name); err != nil {
			errs = append(errs, err)
			continue
		}
		p, st, err := c.readPrompt(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		s.prompts[name] = snapPrompt{p: p, stamp: st}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("config: load prompts: %w", err)
	}
	if skillDir != "" {
		warned := map[string]bool{} // one warning per skill path, whatever the roles that share it
		for _, r := range skillRoles {
			src := RoleSkillPath(r, c.Layout)
			if _, done := s.skills[src]; !(r.Judge || r.Fix) || done || warned[src] {
				continue
			}
			sk, err := copySkill(src, skillDir)
			if err != nil {
				label := "judge"
				if r.Fix {
					label = "fix role"
				}
				s.Warnings = append(s.Warnings, fmt.Sprintf("%s %s: skill %s: %v", label, r.Name, src, err))
				warned[src] = true
				continue
			}
			s.skills[src] = sk
		}
		pruneSkillCopies(skillDir, s.skills, now)
	}
	c.snapshot = s
	return s, nil
}

// copySkill copies the skill file src (EmbeddedSkill or EmbeddedFixSkill:
// the binary's copy) to
// dir/<hash>/SkillCopyName (kept as is when that copy already holds the
// same text).
func copySkill(src, dir string) (snapSkill, error) {
	var b []byte
	var st fileStamp
	var err error
	if text, ok := embeddedSkills[src]; ok {
		b, st = text, fileStamp{embedded: true, sum: sha256.Sum256(text)}
	} else if b, st, err = readStamped(src); err != nil {
		return snapSkill{}, err
	}
	sum := hex.EncodeToString(st.sum[:])[:12]
	dst := filepath.Join(dir, sum, SkillCopyName)
	if cur, err := os.ReadFile(dst); err == nil && bytes.Equal(cur, b) {
		return snapSkill{copy: dst, stamp: st}, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return snapSkill{}, err
	}
	if err := fsx.WriteFileAtomic(dst, b, 0o600); err != nil {
		return snapSkill{}, err
	}
	return snapSkill{copy: dst, stamp: st}, nil
}

// pruneSkillCopies removes the copies under dir that no current judge uses
// and that are older than skillCopyKeep; best effort.
func pruneSkillCopies(dir string, keep map[string]snapSkill, now time.Time) {
	used := map[string]bool{}
	for _, sk := range keep {
		used[filepath.Base(filepath.Dir(sk.copy))] = true
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !e.IsDir() || used[e.Name()] || !skillCopyDirRe.MatchString(e.Name()) {
			continue
		}
		fi, err := os.Stat(filepath.Join(dir, e.Name(), SkillCopyName))
		if err == nil && now.Sub(fi.ModTime()) < skillCopyKeep {
			continue
		}
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}

// PromptSnapshot returns the snapshot SnapshotPrompts installed; nil when
// prompts are read from disk (every CLI command).
func (c *Config) PromptSnapshot() *PromptSnapshot { return c.snapshot }

// WithoutSnapshot is a copy of c that reads its prompts and judge skills
// from disk, as the CLI does, whatever the daemon loaded at startup (a
// candidate replay reads another directory's), with its own Roles slice
// (every normalized role, AllRoles) for the caller to change.
func (c *Config) WithoutSnapshot() *Config {
	cp := *c
	cp.snapshot = nil
	cp.Roles = c.AllRoles() // every role, the judges in reserve and the fix roles included
	return &cp
}

// SkillFile is the file a judge or fix prompt names for the skill at src
// (SkillPath, RoleSkillPath): its startup copy when the daemon's snapshot
// holds one, else src itself.
func (c *Config) SkillFile(src string) string {
	if s := c.snapshot; s != nil {
		if sk, ok := s.skills[src]; ok {
			return sk.copy
		}
	}
	return src
}

// SkillSum is the SHA-256 (hex) of the skill at src (SkillPath,
// RoleSkillPath) as a judge or fix role reads it: in the daemon the copy its
// snapshot took at startup (SkillFile), whatever the file holds now;
// without a snapshot, or for a skill it could not copy, the binary's own
// copy for EmbeddedSkill and EmbeddedFixSkill, else the file as it is. It is
// what the factory records of a local round's judge skill
// (registry.Cycle.SkillHash, the SHA-256 of the skill file it wrote), so
// the two compare (DECISIONS "Magnum's re-review of a factory fix builds on
// its local round"). A file that cannot be read is an error.
func (c *Config) SkillSum(src string) (string, error) {
	if s := c.snapshot; s != nil {
		if sk, ok := s.skills[src]; ok {
			return hex.EncodeToString(sk.stamp.sum[:]), nil
		}
	}
	b, ok := embeddedSkills[src]
	if !ok {
		var err error
		if b, err = os.ReadFile(src); err != nil {
			return "", fmt.Errorf("skill %s: %w", src, err)
		}
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// prompt returns the snapshot's prompt name; ok is false on a nil snapshot
// or a name it does not hold.
func (s *PromptSnapshot) prompt(name string) (Prompt, bool) {
	if s == nil {
		return Prompt{}, false
	}
	sp, ok := s.prompts[name]
	return sp.p, ok
}

// Files counts the files the snapshot holds: prompts (embedded defaults and
// the judge prompts' partials file included) and skill copies.
func (s *PromptSnapshot) Files() int {
	if s == nil {
		return 0
	}
	return len(s.prompts) + len(s.skills)
}

// Sum identifies what the snapshot holds: the SHA-256 of every prompt's name
// and text and every skill's path and content, in name order, as 12 hex
// digits; "" for a nil snapshot. Two starts that loaded the same prompts and
// skills have the same Sum (a daemon records it with a PR a failed round
// parks, DECISIONS "A restart on a new build, config or prompts retries the
// PRs a failed round parked").
func (s *PromptSnapshot) Sum() string {
	if s == nil {
		return ""
	}
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(s.prompts)) {
		text := s.prompts[name].p.Text
		fmt.Fprintf(h, "prompt %d:%s %d:%s\n", len(name), name, len(text), text)
	}
	for _, src := range slices.Sorted(maps.Keys(s.skills)) {
		fmt.Fprintf(h, "skill %d:%s %x\n", len(src), src, s.skills[src].stamp.sum)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// Changed lists what differs on disk from the snapshot, sorted: the names
// of prompts whose file changed or disappeared, or (an embedded default)
// that a file in prompts_dir would now override, and the paths of skills
// whose file changed or disappeared. The next restart loads them.
func (s *PromptSnapshot) Changed() []string {
	if s == nil {
		return nil
	}
	var out []string
	for name, sp := range s.prompts {
		if !sp.p.Embedded {
			if !sp.stamp.same(sp.p.Path) {
				out = append(out, name)
			}
			continue
		}
		if s.dir != "" && filepath.IsAbs(s.dir) {
			if _, err := os.Stat(filepath.Join(s.dir, name)); err == nil {
				out = append(out, name)
			}
		}
	}
	for src, sk := range s.skills {
		if !sk.stamp.same(src) {
			out = append(out, src)
		}
	}
	slices.Sort(out)
	return out
}
