package pipeline

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
)

// A round whose agent's login is gone waits for the login (DECISIONS "A
// lost login is a wait: no dialog, no failed round"). The judge's pane says
// so in most cases, and judgeVerdict reads it there. The rest is here: an
// agent that refuses its prompt because it sits on the login error, and any
// other failure of an agent whose kind is paused for a login at that
// moment. Neither is a dialog, a broken session or a judge without a
// result, which end a round blocked or failed and leave its PR to a person.

// loginGone reports whether role's turn t failed for a lost login: its
// agent refused the prompt for it (agents.ErrLoginRequired), or its kind is
// paused for one now (Runner.LoginPaused).
func (rd *round) loginGone(ctx context.Context, role config.Role, t turn) bool {
	return errors.Is(t.err, agents.ErrLoginRequired) || rd.loginPaused(ctx, role)
}

// loginPaused reports whether role's kind is paused now for a login.
func (rd *round) loginPaused(ctx context.Context, role config.Role) bool {
	return rd.r.LoginPaused != nil && rd.r.LoginPaused(context.WithoutCancel(ctx), role.AgentKind())
}

// loginVerdict is v, what the judge's turn t came to, as the wait for a
// login it is when its agent failed for one (loginGone): blocked, timed
// out, an error or a turn that left nothing (which a nudge would only
// repeat). A review found on GitHub, a result the judge wrote, a refusal, a
// stop, a pause the pane named and a check GitHub did not answer stay as
// they are. The pause is a proven one only when the agent took the prompt
// and then said its login is gone; a refused prompt, or another run's
// pause, proves no failed call of this turn. Its words name no account and
// quote no screen.
func (rd *round) loginVerdict(ctx context.Context, t turn, v verdict) verdict {
	switch {
	case ctx.Err() != nil, v.result != nil, v.review != nil, v.refusal != nil, v.pause != nil, errors.Is(v.err, errUnverified):
		return v
	case v.final && v.outcome != OutcomeBlocked && v.outcome != OutcomeTimeout && v.outcome != OutcomeError:
		return v
	case !rd.loginGone(ctx, rd.judge, t):
		return v
	}
	kind := rd.judge.AgentKind()
	p := &Pause{Kind: string(agents.HealthLoginRequired), Tool: kind, Detail: rd.judge.Name + " waits for the login of " + kind}
	if errors.Is(t.err, agents.ErrLoginRequired) && !t.unsent {
		p.Proven, p.ProvenAt, p.RunID = true, rd.stoppedAt(t), t.run.ID
	}
	why := v.err
	if why == nil {
		why = errors.New("it stopped without a result")
	}
	return verdict{final: true, outcome: OutcomeLoginRequired, pause: p, err: fmt.Errorf("%s: %w", p.Detail, why)}
}
