package agents

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
)

// A fix role whose identity's env was not made gets no pane, whatever the
// reason, and the error tells them apart: an outage can be waited out
// (ErrIdentityUnavailable), a refusal names its cause, and an identity that
// is not declared keeps its words.
func TestAFixRolesRefusedPaneSaysWhyItsIdentityHasNoEnv(t *testing.T) {
	const notResolved = "fix role claude-fix: identity me does not resolve, so its pane would act as the posting identity"
	cases := map[string]struct {
		err    error
		waits  bool
		suffix string
	}{
		"not declared": {ErrNoIdentity, false, notResolved},
		"refused":      {errors.New("identity me: mint installation token: 401 Bad credentials"), false, notResolved + ": identity me: mint installation token: 401 Bad credentials"},
		"no answer now": {fmt.Errorf("identity me: %w: timed out", ErrIdentityUnavailable), true,
			"fix role claude-fix: identity me: its GitHub env cannot be made now: timed out"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.m.d.IdentityEnv = func(string) (map[string]string, error) { return nil, tc.err }
			fix := e.spec(config.RoleClaudeFix)
			fix.Identity = "me"
			_, err := e.m.EnsureWorkspace(e.ctx, e.pr, "/Users/x/Projects/talkable.review1", appBaseEnv(e.pr.URL), "talkable#11920", []config.Role{fix})
			if err == nil || !strings.HasSuffix(err.Error(), tc.suffix) || errors.Is(err, ErrIdentityUnavailable) != tc.waits {
				t.Errorf("EnsureWorkspace = %v (waits %v), want it to end %q", err, errors.Is(err, ErrIdentityUnavailable), tc.suffix)
			}
			if len(e.h.creates) != 0 {
				t.Errorf("a pane was made without its identity's env: %+v", e.h.creates)
			}
		})
	}
}
