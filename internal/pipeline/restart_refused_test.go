package pipeline

import (
	"errors"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// A restart refused for a session of the round's own registry names that
// role's run of this round (the judge's own run for the judge); one
// refused for a session of another registry (the factory's agents store)
// names no run of this round's, even of a role of the same name: the
// refused session never ran in it.
func TestARestartsRefusalOfAnotherRegistryNamesNoRunOfTheRound(t *testing.T) {
	rd := &round{judge: config.Role{Name: "codex-judge"}}
	runs := map[string]*store.Run{"codex-review": {ID: "r-review"}}
	judge := &store.Run{ID: "r-judge"}
	for _, c := range []struct{ registry, role, want string }{
		{"", "codex-review", "r-review"},
		{"", "codex-judge", "r-judge"},
		{"the factory's agents store", "codex-review", ""},
		{"the factory's agents store", "codex-judge", ""},
	} {
		err := rd.restartRefused(&agents.RefusedError{Session: 3, Role: c.role, Registry: c.registry}, runs, judge)
		re, ok := errors.AsType[*refusedError](err)
		if !ok || re.r.Role != c.role || re.r.RunID != c.want {
			t.Errorf("%q in %q: %v, want refused naming run %q", c.role, c.registry, err, c.want)
		}
	}
}

// The T6 fix-5 review's P3-1: a refusal the agents manager's gate found in
// a session that is not one of the PR's own rows names where it is, in the
// round's error and in the words the flag keeps: the PR a stack links to
// the PR, or the other registry and the session's id there. A refusal of
// the PR's own row reads as before.
func TestARefusalOfASessionNotThePRsOwnNamesWhereItIs(t *testing.T) {
	end := agents.TurnError{Info: "cyber_policy", Message: "This content was flagged for possible cybersecurity risk."}
	for _, c := range []struct {
		name                  string
		rerr                  *agents.RefusedError
		where, sentence, word string
	}{
		{"a session of a PR a stack links to it",
			&agents.RefusedError{Session: 12, Role: "codex-judge", End: end, Registry: "magnum's registry", Linked: "talkable/talkable#7"},
			"of talkable/talkable#7, which a stack links to it",
			"Codex refused the review: content flagged as a cybersecurity risk (codex-judge of talkable/talkable#7, which a stack links to it)",
			"codex-judge of talkable/talkable#7, which a stack links to it: This content was flagged for possible cybersecurity risk."},
		{"a session of the factory's agents store",
			&agents.RefusedError{Session: 3, Role: "fx-cause", End: end, Registry: "the factory's agents store"},
			"(session 3 in the factory's agents store)",
			"Codex refused the review: content flagged as a cybersecurity risk (fx-cause (session 3 in the factory's agents store))",
			"fx-cause (session 3 in the factory's agents store): This content was flagged for possible cybersecurity risk."},
		{"a session of the PR's own", &agents.RefusedError{Session: 4, Role: "codex-judge", End: end}, "",
			"Codex refused the review: content flagged as a cybersecurity risk (codex-judge)",
			"This content was flagged for possible cybersecurity risk."},
	} {
		t.Run(c.name, func(t *testing.T) {
			ref, ok := RefusalOf(c.rerr, "")
			if !ok || ref.Where != c.where {
				t.Fatalf("RefusalOf = %+v, %v; want Where %q", ref, ok, c.where)
			}
			if got := ref.Sentence(); got != c.sentence {
				t.Fatalf("Sentence() = %q, want %q", got, c.sentence)
			}
			if got := ref.DetailWhere(); got != c.word {
				t.Fatalf("DetailWhere() = %q, want %q", got, c.word)
			}
		})
	}
}
