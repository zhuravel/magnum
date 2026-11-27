package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// `magnum factory override <task>` lists the task's answers the factory gave
// from your past answers; with a question and --option or --text it sends
// your override of one, by <revision>.<question> or by its number in the
// newest revision that holds one, and prints the daemon's answer. A
// question not answered from your past answers, an option it does not
// have, or no answer at all is refused before anything is sent.
func TestFactoryOverrideSendsYourOverride(t *testing.T) {
	storetest.Serial(t)
	var got []factory.OverridePayload
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		var p factory.OverridePayload
		if q.Kind != factory.ReqOverride || json.Unmarshal(q.Payload, &p) != nil {
			t.Errorf("request %s %s", q.Kind, q.Payload)
		}
		got = append(got, p)
		return registry.RequestDone, "PR-12850: you overrode the answer to question 1 of revision 2; the judge amends the report, then the writer follows it"
	})
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	prs := func(text string) registry.Question {
		return registry.Question{Text: text, Options: []registry.Option{{Label: "one PR"}, {Label: "two PRs"}}, Recommended: 0, RaisedBy: "fx-judge"}
	}
	old, err := reg.CreateTask(ctx, registry.Task{JiraKey: "PR-12849", Kind: "feature", Repo: "example/shop", State: registry.TaskDone})
	if err == nil {
		err = reg.ReplaceQuestions(ctx, old.ID, 1, []registry.Question{prs("Should the export ship as one PR or several?")})
	}
	if err == nil {
		err = reg.AnswerBatch(ctx, old.ID, 1, map[int]string{0: "one PR"})
	}
	task, err2 := reg.CreateTask(ctx, registry.Task{JiraKey: "PR-12850", Kind: "feature", Repo: "example/shop", State: registry.TaskActive,
		Stage: "coding"})
	if err == nil {
		err = err2
	}
	if err == nil {
		err = reg.ReplaceQuestions(ctx, task.ID, 1, []registry.Question{prs("Does the reminder skip paused plans?")})
	}
	if err == nil {
		err = reg.AnswerBatch(ctx, task.ID, 1, map[int]string{0: "one PR"})
	}
	if err == nil {
		err = reg.ReplaceQuestions(ctx, task.ID, 2, []registry.Question{prs("How many PRs should the reminder ship as?")})
	}
	var cite int64
	if qs, qerr := reg.Questions(ctx, old.ID); qerr == nil && len(qs) == 1 {
		cite = qs[0].ID
	}
	if err == nil {
		err = reg.AnswerFromPast(ctx, task.ID, 2, 0, "one PR", cite)
	}
	reg.Close()
	if err != nil {
		t.Fatal(err)
	}

	if code := dt.run("factory", "override", "PR-12850"); code != 0 || !strings.Contains(dt.stdout.String(),
		"2.1 How many PRs should the reminder ship as?\n   answered from your past answers: one PR\n   1. one PR\n   2. two PRs") {
		t.Fatalf("the list: exit %d, stdout %q, stderr %s", code, dt.stdout, dt.stderr)
	}
	if code := dt.run("factory", "override", "PR-12850", "2.1", "--option", "2"); code != 0 || !strings.Contains(dt.stdout.String(), "you overrode") {
		t.Fatalf("exit %d, stdout %q, stderr %s", code, dt.stdout, dt.stderr)
	}
	text := filepath.Join(t.TempDir(), "answer.txt")
	if err := os.WriteFile(text, []byte("two PRs: the export first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := dt.run("factory", "override", "PR-12850", "1", "--text", text); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	want := []factory.OverridePayload{
		{TaskID: task.ID, Revision: 2, Question: 0, Answer: "two PRs", Surface: "cli"},
		{TaskID: task.ID, Revision: 2, Question: 0, Answer: "two PRs: the export first", Surface: "cli"},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("payloads %+v, want %+v", got, want)
	}
	for _, bad := range [][]string{{"PR-12850", "1.1", "--option", "2"}, {"PR-12850", "2.1", "--option", "3"}, {"PR-12850", "2.1"},
		{"PR-12850", "2.x", "--option", "1"}, {"PR-12850", "2.1", "--option", "1", "--text", text}} {
		if code := dt.run("factory", append([]string{"override"}, bad...)...); code == 0 {
			t.Errorf("override %q went through", bad)
		}
	}
	if len(got) != 2 {
		t.Fatalf("%d requests, want no more for the refusals", len(got))
	}
}
