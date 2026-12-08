package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// `magnum factory codex-never <task> [why...]` sends your mark of the task
// never for Codex, by the task's id or its Jira key, with your words, and
// prints the daemon's answer; the daemon's refusal is the command's error.
// It needs a task.
func TestFactoryCodexNeverSendsYourMark(t *testing.T) {
	storetest.Serial(t)
	var got factory.CodexNeverPayload
	refuse := false
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		if q.Kind != factory.ReqCodexNever {
			t.Errorf("request kind %q", q.Kind)
		}
		if err := json.Unmarshal(q.Payload, &got); err != nil {
			t.Error(err)
		}
		if refuse {
			return registry.RequestFailed, "task 9 not found"
		}
		return registry.RequestDone, "marked PR-12395 never for Codex: its Codex roles run as their fallbacks, and magnum is asked to flag its PRs"
	})
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.CreateTask(context.Background(), registry.Task{JiraKey: "PR-12395", Kind: "bug", Repo: "talkable/talkable",
		State: registry.TaskActive, Stage: "investigate", WaitsWho: "codex refusal",
		WaitsWhat: "the Codex sessions of PR-12395 cannot be read for a refusal: permission denied"})
	reg.Close()
	if err != nil {
		t.Fatal(err)
	}

	if code := dt.run("factory", "codex-never", "PR-12395", "its", "rollouts", "cannot", "be", "read"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	if got != (factory.CodexNeverPayload{TaskID: task.ID, Why: "its rollouts cannot be read", Surface: "cli"}) ||
		!strings.Contains(dt.stdout.String(), "marked PR-12395 never for Codex") {
		t.Fatalf("payload %+v, stdout %q", got, dt.stdout)
	}

	refuse = true
	if code := dt.run("factory", "codex-never", "1"); code != 1 || !strings.Contains(dt.stderr.String(), "not found") {
		t.Fatalf("a refused mark: exit %d, stderr %s", code, dt.stderr)
	}
	if code := dt.run("factory", "codex-never"); code == 0 {
		t.Error("codex-never with no task went through")
	}
}
