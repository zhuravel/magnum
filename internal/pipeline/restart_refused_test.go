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
