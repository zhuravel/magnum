package pipeline

import (
	"context"
	"errors"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
)

// A push that cut the stages before a reviewer's turn ended with its
// session's refusals unread leaves the push as the context's cause; the
// stages' end is still the unknown refusal its report records, so a
// restart on the new head never prompts Codex again (cutCause). A report
// that records a refusal is named first.
func TestAPushThatCutAnUnknownTurnEndsTheRoundUnknown(t *testing.T) {
	review := config.Role{Name: "codex-review", Kind: agents.KindCodex}
	other := config.Role{Name: "claude-review"}
	push := errors.New("a push moved the head")
	for _, c := range []struct {
		name    string
		reports map[agents.Role]RoleReport
		want    func(error) bool
	}{
		{"unknown", map[agents.Role]RoleReport{"codex-review": {Role: "codex-review", Status: ReportRefusalUnknown, Detail: "permission denied"}},
			func(err error) bool {
				u, ok := errors.AsType[*refusalUnknownError](err)
				return ok && u.role == "codex-review"
			}},
		{"refused first", map[agents.Role]RoleReport{
			"codex-review":  {Role: "codex-review", Status: ReportRefusalUnknown},
			"claude-review": {Role: "claude-review", Status: string(agents.HealthRefused)}},
			func(err error) bool {
				r, ok := errors.AsType[*refusedError](err)
				return ok && r.r.Role == "claude-review"
			}},
		{"none", map[agents.Role]RoleReport{"codex-review": {Role: "codex-review", Status: "ok"}},
			func(err error) bool { return errors.Is(err, push) }},
	} {
		rd := &round{stages: [][]config.Role{{review, other}}, res: RoundResult{Reports: c.reports}}
		sctx, cancel := context.WithCancelCause(context.Background())
		cancel(push)
		if err := rd.cutCause(sctx, nil); !c.want(err) {
			t.Errorf("%s: cutCause = %v", c.name, err)
		}
	}
}
