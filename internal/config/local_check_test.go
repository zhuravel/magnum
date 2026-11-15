package config

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"testing"

	"github.com/zhuravel/magnum"
)

// A prompt's hash is the factory runtime's hash of a role's prompt
// (registry.RoleRun.PromptHash): the first 12 hex digits of the SHA-256 of
// the shared blocks, a NUL and the text. The judge's prompt hashes with
// judge-shared.md, so an edit of either changes it.
func TestAPromptsHashIsItsSharedBlocksANulAndItsText(t *testing.T) {
	sum := sha256.Sum256([]byte("shared\x00text"))
	if got, want := (Prompt{Shared: "shared", Text: "text"}).Hash(), hex.EncodeToString(sum[:])[:12]; got != want {
		t.Fatalf("Hash = %q, want %q", got, want)
	}
	cfg, home := snapLoad(t, map[string]string{"prompts/judge-initial.md": "judge v1", "prompts/judge-shared.md": "shared v1"})
	p, err := cfg.ResolvePrompt("judge-initial.md")
	if err != nil {
		t.Fatal(err)
	}
	before := p.Hash()
	snapWrite(t, filepath.Join(home, "prompts", "judge-shared.md"), "shared v2")
	if p, err = cfg.ResolvePrompt("judge-initial.md"); err != nil {
		t.Fatal(err)
	}
	if p.Hash() == before {
		t.Fatalf("the judge prompt's hash %s stayed with its shared blocks changed", before)
	}
}

// A skill's sum is the SHA-256 of the bytes the daemon's judges read: the
// copy its snapshot took at startup, whatever the file holds now; without a
// snapshot, the file as it is, and the binary's own copy for the embedded
// skill. A file that cannot be read is an error.
func TestASkillsSumIsTheCopyTheDaemonLoaded(t *testing.T) {
	hexSum := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	cfg, home := snapLoad(t, map[string]string{"mine/SKILL.md": "skill v1"})
	src := filepath.Join(home, "mine", "SKILL.md")
	snapSetSkill(cfg, src)
	if got, err := cfg.SkillSum(src); err != nil || got != hexSum("skill v1") {
		t.Fatalf("SkillSum without a snapshot = %q, %v, want the file's", got, err)
	}
	if got, err := cfg.SkillSum(EmbeddedSkill); err != nil || got != hexSum(string(magnum.Skill)) {
		t.Fatalf("SkillSum of the embedded skill = %q, %v", got, err)
	}
	if _, err := cfg.SnapshotPrompts(filepath.Join(t.TempDir(), "copies"), snapNow); err != nil {
		t.Fatal(err)
	}
	snapWrite(t, src, "skill v2, edited after the start")
	if got, err := cfg.SkillSum(src); err != nil || got != hexSum("skill v1") {
		t.Fatalf("SkillSum after an edit = %q, %v, want the copy the daemon loaded", got, err)
	}
	if got, err := cfg.SkillSum(filepath.Join(home, "gone", "SKILL.md")); err == nil {
		t.Fatalf("SkillSum of a missing file = %q, want an error", got)
	}
}
