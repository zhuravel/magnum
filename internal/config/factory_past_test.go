package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// [factory] past_answers is on by default and takes on, shadow or off; any
// other value is refused, naming the key. Unless it is off, the answerer
// (fx-answerer) runs on Claude alone, with Read and Write and its prompt: a
// role of another kind, or a codex_fallback entry for it, is refused.
func TestPastAnswersTakesOnShadowOrOff(t *testing.T) {
	builtin := mustLoadDefaults(t)
	if builtin.Factory.PastAnswers != FactoryPastOn {
		t.Errorf("past_answers = %q by default, want %q", builtin.Factory.PastAnswers, FactoryPastOn)
	}
	r, ok := builtin.FactoryRole(FactoryAnswererRole)
	if !ok || r.Kind != KindClaude || r.Prompt != "factory-answer.md" || r.Timeout.Duration != 5*time.Minute ||
		!slices.Equal(r.Args, []string{"--tools", "Read,Write"}) || builtin.Factory.CodexFallback[FactoryAnswererRole] != "" {
		t.Errorf("the answerer %+v (found %v), want a Claude role with Read and Write alone, its prompt, 5 minutes, no fallback", r, ok)
	}
	for _, v := range []string{FactoryPastOn, FactoryPastShadow, FactoryPastOff} {
		cfg, _, err := loadUser(t, minimalConfig+"[factory]\npast_answers = \""+v+"\"\n")
		if err != nil || cfg.Factory.PastAnswers != v {
			t.Errorf("past_answers = %q: %v (got %q)", v, err, cfgPast(cfg))
		}
	}
	for name, c := range map[string]struct{ body, want string }{
		"an unknown value": {"[factory]\npast_answers = \"sometimes\"\n", "factory.past_answers must be"},
		"a Codex answerer": {"[[factory.role]]\nname = \"fx-answerer\"\nkind = \"codex\"\n", "factory role fx-answerer must be of the claude kind"},
		"a fallback for it": {"[factory]\ncodex_fallback = { fx-answerer = \"fx-judge\" }\n",
			"factory.codex_fallback names fx-answerer"},
	} {
		if _, _, err := loadUser(t, minimalConfig+c.body); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	off := "[factory]\npast_answers = \"off\"\n\n[[factory.role]]\nname = \"fx-answerer\"\nkind = \"codex\"\n"
	if _, _, err := loadUser(t, minimalConfig+off); err != nil {
		t.Errorf("a Codex answerer with past_answers off: %v, want it loaded (nothing runs it)", err)
	}
}

// cfgPast is cfg's past_answers, "" for no config.
func cfgPast(cfg *Config) string {
	if cfg == nil {
		return ""
	}
	return cfg.Factory.PastAnswers
}
