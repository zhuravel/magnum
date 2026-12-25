package app

import (
	"cmp"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/textx"
)

// IdentityEnvError is what agents.Deps.IdentityEnv answers for the declared
// identity called name whose env (identity.Source.Env) failed with err: the
// error itself, redacted, for a credential no later try makes good
// (identity.Refused), else agents.ErrIdentityUnavailable with the identity
// and the cause in a few words.
func IdentityEnvError(name string, err error) error {
	words := execx.Redact(err.Error())
	if identity.Refused(err) {
		return errors.New(words)
	}
	return fmt.Errorf("identity %s: %w: %s", name, agents.ErrIdentityUnavailable,
		cmp.Or(github.ConnectionCause(words), textx.Clip(textx.FirstLine(words), 200)))
}
