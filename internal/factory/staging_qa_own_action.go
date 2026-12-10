package factory

// Your word on the staging QA of your own PR that no task carries
// (`magnum factory retry owner/name#N --staging <env> [--accept-qa |
// --skip]`), as stagingQAAction takes it for a published task's PR: walk the
// env again once the PR's head is settled and live there, accept its bugs
// at the head its record is at (a new head blocks them again), or skip it.
// It acts on the PR's record (staging-qa.json in its work folder), which
// the factory made at the PR's first tick on an env with QA on; a PR QA
// never walked, an env without QA, and a PR a task carries (carriesPR, a
// failed task too: the task's word, by its key) are refused. Its event is the factory's own
// (task 0), after the PR's key, as the walks' events of the PR are.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/textx"
)

// stagingQAOwnAction is your word p on env p.Staging's staging QA of your
// own PR p.Repo#p.Number (see the file's comment).
func (e *Engine) stagingQAOwnAction(ctx context.Context, p RetryPayload) (string, error) {
	pr := PRRef{Repo: strings.TrimSpace(p.Repo), Number: p.Number}
	if err := prCheck(pr); err != nil {
		return "", err
	}
	key := prLabel(pr)
	switch {
	case p.TaskID != 0:
		return "", fmt.Errorf("the word names both task %d and %s: a task's by its key, your own PR's by its owner/name#N", p.TaskID, key)
	case p.Staging == "":
		return "", fmt.Errorf("a word on %s is a word on its staging QA: name the env with --staging", key)
	case p.AcceptQA && p.Skip:
		return "", errors.New("accept or skip, not both")
	}
	if t, ok, err := e.taskOfPR(ctx, pr); err != nil {
		return "", err
	} else if ok {
		return "", taskPRWord(t, key, p.Staging)
	}
	if _, ok := e.stagingEnvOf(pr.Repo, p.Staging); !ok {
		return "", fmt.Errorf("%s's repository has no staging env %q with QA on (qa, url and sign_in)", key, p.Staging)
	}
	dir := e.d.Layout.FactoryPRWork(pr.Repo, pr.Number)
	if _, err := os.Stat(filepath.Join(dir, stagingQAFile)); err != nil {
		return "", fmt.Errorf("QA never walked %s: it has no staging QA record", key)
	}
	f := readStagingQA(dir)
	if f.find(p.Staging) == nil {
		return "", fmt.Errorf("QA never walked %s on %s", key, p.Staging)
	}
	rec := f.env(p.Staging)
	now := e.now()
	var words string
	switch {
	case p.AcceptQA:
		last, _ := rec.lastAt(rec.Head)
		if rec.Head == "" || last == nil || last.Outcome == walkPassed {
			return "", fmt.Errorf("QA on %s left nothing to accept at %s", p.Staging, cmp.Or(textx.ShortSHA(rec.Head), "the PR's head"))
		}
		rec.Accepted = rec.Head
		rec.set(StagingQAAccepted, rec.Head, "accepted by you at "+textx.ShortSHA(rec.Head), "", now)
		words = fmt.Sprintf("QA on %s is accepted at %s; a new head is walked again", p.Staging, textx.ShortSHA(rec.Head))
	case p.Skip:
		rec.Skipped = true
		rec.set(StagingQASkipped, rec.Head, "skipped by you", "", now)
		words = fmt.Sprintf("QA on %s is skipped", p.Staging)
	default:
		if rec.inFlight() != nil {
			return "", fmt.Errorf("QA on %s walks now", p.Staging)
		}
		rec.Skipped, rec.WalkAsked = false, now
		words = fmt.Sprintf("QA walks %s again once its head is settled and live there", p.Staging)
	}
	if err := writeStagingQA(dir, f); err != nil {
		return "", err
	}
	e.event(ctx, 0, "staging_qa", registry.PhaseInfo, key+": "+words+" (your word)")
	e.Kick()
	return key + ": " + words, nil
}

// taskPRWord is the refusal of your word on env's staging QA of PR key,
// which task t carries: a published task's word is the task's own
// (`magnum factory retry <task> --staging <env>`); a task that is not
// published has no staging QA (stagingQAAction refuses that word too), so
// the PR is not walked while it is failed (`magnum factory retry <task>`
// retries the task) or until it is published.
func taskPRWord(t registry.Task, key, env string) error {
	tk := TaskKey(t)
	switch t.State {
	case registry.TaskPublished:
		return fmt.Errorf("%s is %s's PR: its staging QA is the task's (`magnum factory retry %s --staging %s`)", key, tk, tk, env)
	case registry.TaskFailed:
		return fmt.Errorf("%s is %s's PR, and it is not walked while %s is failed: `magnum factory retry %s` retries the task, "+
			"whose staging QA walks it once the task is published", key, tk, tk, tk)
	}
	return fmt.Errorf("%s is %s's PR, and it is not walked until %s is published: its staging QA is the task's then", key, tk, tk)
}

// taskOfPR is the task that carries PR pr (carriesPR: neither done nor
// stopped, a failed one too, as the screen's row of the task shows the PR:
// its PR is its own, never yours alone), false for none.
func (e *Engine) taskOfPR(ctx context.Context, pr PRRef) (registry.Task, bool, error) {
	tasks, err := e.reg.Tasks(ctx)
	if err != nil {
		return registry.Task{}, false, err
	}
	i := slices.IndexFunc(tasks, func(t registry.Task) bool {
		ref := PRRef{Repo: t.Repo, Number: t.PRNumber}
		return carriesPR(t, ref) && prKey(ref) == prKey(pr)
	})
	if i < 0 {
		return registry.Task{}, false, nil
	}
	return tasks[i], true, nil
}
