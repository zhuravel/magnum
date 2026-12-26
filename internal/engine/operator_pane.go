package engine

// The operator agent's pane (operator_agent.go): a pane agent as the notes
// critic is, held to reads. Its launch args give it Read, Glob and Grep and
// no one's settings (config.OperatorRole); the settings file written here
// adds magnum's own hooks, the only ones it runs: the guard that decides
// each read (callguard.DecideReads), the one that keeps a turn's last
// message as the answer, since it can write no file, and the one that proves
// the hooks run before the first text is sent (paneAgent.proof).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/callguard"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/pipeline"
)

// operatorPane is the operator agent's pane agent.
var operatorPane = paneSpec{what: "operator agent", workspace: "learn operator", owner: learnRepoOwner, name: config.OperatorRoleName,
	role: (*config.Config).OperatorRole, closeBusy: true}

// The files of a run's folder beside its evidence.
const (
	operatorGuardFile  = "guard.json"
	operatorAnswerFile = "answer.json"
	operatorReadyFile  = "ready"
)

// paneOperators is Deps.operatorAgents for the pane agent: one per run.
func paneOperators(d paneDeps) func(operatorJob) (operatorAnswerer, error) {
	d = d.withDefaults()
	return func(job operatorJob) (operatorAnswerer, error) {
		guard, err := writeOperatorGuard(cmp.Or(d.Layout.Binary(), "magnum"), job)
		if err != nil {
			return nil, err
		}
		spec := operatorPane
		spec.role = func(c *config.Config) config.Role {
			r := c.OperatorRole()
			r.Args = append(r.Args, "--settings", guard)
			return r
		}
		return &paneOperator{answer: filepath.Join(job.Dir, operatorAnswerFile), evidence: job.Evidence, paneAgent: &paneAgent{d: d, spec: spec, dir: job.Dir, id: job.ID,
			cwd: job.Desk, title: "shared setup failure", proof: filepath.Join(job.Dir, operatorReadyFile)}}, nil
	}
}

// writeOperatorGuard writes the settings of job's agent and returns their
// path. The guard blocks when it fails; the other two hooks tell magnum
// something and stop nothing: a turn without its answer has none, and a
// session without its proof gets no text.
func writeOperatorGuard(bin string, job operatorJob) (string, error) {
	line := func(args ...string) string {
		out := []string{execx.ShellQuote(bin), "operator-guard"}
		for _, a := range args {
			out = append(out, execx.ShellQuote(a))
		}
		return strings.Join(out, " ")
	}
	// Auto memory would load notes of other sessions, and Claude Code reads
	// those without a hook. Its git status would tell of the repository that
	// MAGNUM_HOME lies in.
	b, err := callguard.Settings(map[string]any{"skipDangerousModePermissionPrompt": true, "autoMemoryEnabled": false, "includeGitInstructions": false},
		callguard.Hook{Event: "PreToolUse", Matcher: "*", Command: line("--own", job.Evidence) + " || exit 2"},
		callguard.Hook{Event: "Stop", Command: line("--answer", filepath.Join(job.Dir, operatorAnswerFile)) + " || true", Soft: true},
		callguard.Hook{Event: "SessionStart", Command: line("--ready", filepath.Join(job.Dir, operatorReadyFile)) + " || true", Soft: true})
	if err != nil {
		return "", err
	}
	path := filepath.Join(job.Dir, operatorGuardFile)
	return path, fsx.WriteFileAtomic(path, b, 0o600)
}

// paneOperator is one run's agent.
type paneOperator struct {
	*paneAgent
	answer   string // where the Stop hook keeps the turn's last message
	evidence string // the path the first text names, after which its screen is read
	first    string // the first text, which a fresh session gets again
}

// Ask sends text and returns the message the agent ended its turn with,
// empty for a turn that ended without one. A model limit starts it again on
// a fallback with the first prompt and, after it, text.
func (o *paneOperator) Ask(ctx context.Context, text string, within time.Duration) ([]byte, *pipeline.Pause, error) {
	if err := o.setup(ctx); err != nil {
		return nil, nil, fmt.Errorf("the agent cannot be set up: %w", err)
	}
	end := o.d.Now().Add(within)
	_, err := o.st.LiveSessionByPRRole(ctx, o.pr.ID, o.role.Name)
	fresh := err != nil
	if pause, err := o.ensureAgent(ctx); err != nil {
		return nil, pause, fmt.Errorf("the agent did not start: %w", err)
	}
	o.first = cmp.Or(o.first, text)
	again := func() {
		if text != o.first {
			text = o.first + "\n\n" + text
		}
	}
	if fresh {
		again()
	}
	for {
		o.role.Timeout = config.Duration{Duration: end.Sub(o.d.Now())}
		if err := os.Remove(o.answer); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err // an old answer must not pass for the new one
		}
		t := o.turn(ctx, o.turns, text)
		if b, err := os.ReadFile(o.answer); err == nil && t.err == nil {
			return b, nil, nil
		}
		restarted, pause, err := o.afterTurn(ctx, t, o.evidence)
		switch {
		case pause != nil || err != nil:
			return nil, pause, err
		case restarted:
			again()
			continue
		}
		return nil, nil, t.err
	}
}
