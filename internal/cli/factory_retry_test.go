package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// `magnum factory retry <task>` sends your retry of a task that waits on
// you, by its id or its Jira key, and prints the daemon's answer; the
// daemon's refusal is the command's error. It takes exactly one task.
func TestFactoryRetrySendsYourRetry(t *testing.T) {
	storetest.Serial(t)
	var got factory.RetryPayload
	refuse := false
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		if q.Kind != factory.ReqRetry {
			t.Errorf("request kind %q", q.Kind)
		}
		if err := json.Unmarshal(q.Payload, &got); err != nil {
			t.Error(err)
		}
		if refuse {
			return registry.RequestFailed, "PR-12360 is active, not waiting on you: there is nothing to retry"
		}
		return registry.RequestDone, "PR-12360 goes on at investigate"
	})
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.CreateTask(context.Background(), registry.Task{JiraKey: "PR-12360", Kind: "bug", Repo: "talkable/talkable",
		State: registry.TaskNeedsYou, Stage: "investigate", WaitsWho: "you", WaitsWhat: "the fx-cause agent wrote no valid findings-fx-cause.md"})
	reg.Close()
	if err != nil {
		t.Fatal(err)
	}

	if code := dt.run("factory", "retry", "PR-12360"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	if got != (factory.RetryPayload{TaskID: task.ID, Surface: "cli"}) || !strings.Contains(dt.stdout.String(), "PR-12360 goes on at investigate") {
		t.Fatalf("payload %+v, stdout %q", got, dt.stdout)
	}

	refuse = true
	if code := dt.run("factory", "retry", "1"); code != 1 || !strings.Contains(dt.stderr.String(), "nothing to retry") {
		t.Fatalf("a refused retry: exit %d, stderr %s", code, dt.stderr)
	}
	for _, bad := range [][]string{{}, {"PR-12360", "PR-12361"}} {
		if code := dt.run("factory", append([]string{"retry"}, bad...)...); code == 0 {
			t.Errorf("retry %q went through", bad)
		}
	}
}

// `magnum factory retry <task> --accept-qa` sends your retry with your
// acceptance of the QA defects the writer declined, which only the daemon
// can check; a plain retry sends none.
func TestFactoryRetryAcceptQASendsYourAcceptance(t *testing.T) {
	storetest.Serial(t)
	var got factory.RetryPayload
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		if err := json.Unmarshal(q.Payload, &got); err != nil {
			t.Error(err)
		}
		return registry.RequestDone, "PR-12370 goes on at qa; QA accepts 1 defect the writer declined, accepted by you"
	})
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.CreateTask(context.Background(), registry.Task{JiraKey: "PR-12370", Kind: "bug", Repo: "example/shop", HeadSHA: "abc1234def5678",
		State: registry.TaskNeedsYou, Stage: "qa", WaitsWho: "you", WaitsWhat: "the writer declined 1 defect that blocks"})
	reg.Close()
	if err != nil {
		t.Fatal(err)
	}
	if code := dt.run("factory", "retry", "PR-12370", "--accept-qa"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	if got != (factory.RetryPayload{TaskID: task.ID, Surface: "cli", AcceptQA: true, Head: "abc1234def5678"}) || !strings.Contains(dt.stdout.String(), "accepted by you") {
		t.Fatalf("payload %+v, stdout %q", got, dt.stdout)
	}
	if code := dt.run("factory", "retry", "PR-12370"); code != 0 || got.AcceptQA {
		t.Fatalf("a plain retry: exit %d, payload %+v", code, got)
	}
}

// `magnum factory retry <task> --accept-declined` sends your retry with
// your accept of the findings the writer declined at the local review's
// stop, which only the daemon can check, with the task's head as the command
// reads it (the daemon refuses it at a stop at another head), through the
// liaison as well; with --accept-qa or --staging it is refused before any
// request.
func TestFactoryRetryAcceptDeclinedSendsYourAccept(t *testing.T) {
	storetest.Serial(t)
	var got factory.RetryPayload
	sent := 0
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		sent++
		got = factory.RetryPayload{}
		if err := json.Unmarshal(q.Payload, &got); err != nil {
			t.Error(err)
		}
		return registry.RequestDone, "PR-12908 goes on at local_review; you accepted 1 finding the writer declined"
	})
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.CreateTask(context.Background(), registry.Task{JiraKey: "PR-12908", Kind: "bug", Repo: "example/shop",
		State: registry.TaskNeedsYou, Stage: "local_review", HeadSHA: strings.Repeat("a", 40), WaitsWho: "you",
		WaitsWhat: "4 blocking findings at the round limit (8 rounds; …)"})
	reg.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want factory.RetryPayload
	}{
		{[]string{"--accept-declined"}, factory.RetryPayload{TaskID: task.ID, Surface: "cli", AcceptDeclined: true, Head: task.HeadSHA}},
		{[]string{"--accept-declined", "--surface", "liaison"}, factory.RetryPayload{TaskID: task.ID, Surface: "liaison", AcceptDeclined: true,
			Head: task.HeadSHA}},
	} {
		if code := dt.run("factory", append([]string{"retry", "PR-12908"}, tc.args...)...); code != 0 || got != tc.want ||
			!strings.Contains(dt.stdout.String(), "you accepted 1 finding the writer declined") {
			t.Fatalf("%v: exit %d, payload %+v, stdout %q, stderr %s", tc.args, code, got, dt.stdout, dt.stderr)
		}
	}
	for _, bad := range [][]string{{"--accept-declined", "--accept-qa"}, {"--accept-declined", "--staging", "void"}} {
		if code := dt.run("factory", append([]string{"retry", "PR-12908"}, bad...)...); code == 0 || sent != 2 {
			t.Fatalf("%v: exit %d, %d requests; want it refused before any", bad, code, sent)
		}
	}
}

// `magnum factory retry <task> --staging <env>` sends your word on a
// published task's staging QA there: a walk again, with --accept-qa its
// bugs accepted at the head, with --skip the env skipped; --skip without
// --staging, and --skip with --accept-qa, are refused before any request.
func TestFactoryRetryStagingSendsYourWordOnTheEnvsQA(t *testing.T) {
	storetest.Serial(t)
	var got factory.RetryPayload
	sent := 0
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		sent++
		if err := json.Unmarshal(q.Payload, &got); err != nil {
			t.Error(err)
		}
		return registry.RequestDone, "PR-12374: QA on void is skipped"
	})
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.CreateTask(context.Background(), registry.Task{JiraKey: "PR-12374", Kind: "bug", Repo: "example/shop", State: registry.TaskPublished})
	reg.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want factory.RetryPayload
	}{
		{[]string{"--staging", "void"}, factory.RetryPayload{TaskID: task.ID, Surface: "cli", Staging: "void"}},
		{[]string{"--staging", "void", "--accept-qa"}, factory.RetryPayload{TaskID: task.ID, Surface: "cli", Staging: "void", AcceptQA: true}},
		{[]string{"--staging", "void", "--skip"}, factory.RetryPayload{TaskID: task.ID, Surface: "cli", Staging: "void", Skip: true}},
	} {
		if code := dt.run("factory", append([]string{"retry", "PR-12374"}, tc.args...)...); code != 0 || got != tc.want {
			t.Fatalf("%v: exit %d, payload %+v, stderr %s", tc.args, code, got, dt.stderr)
		}
	}
	for _, bad := range [][]string{{"--skip"}, {"--staging", "void", "--skip", "--accept-qa"}} {
		if code := dt.run("factory", append([]string{"retry", "PR-12374"}, bad...)...); code == 0 || sent != 3 {
			t.Fatalf("%v: exit %d, %d requests; want it refused before any", bad, code, sent)
		}
	}
}

// `magnum factory retry owner/name#N --staging <env>` (or the PR's URL)
// sends your word on the staging QA of your own PR that no task carries,
// naming the PR and no task: a walk again, with --accept-qa its bugs
// accepted, with --skip the env skipped. A PR without --staging, or with
// --accept-declined, is refused before any request.
func TestFactoryRetryStagingOfYourOwnPRSendsThePR(t *testing.T) {
	storetest.Serial(t)
	var got factory.RetryPayload
	sent := 0
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		sent++
		got = factory.RetryPayload{}
		if err := json.Unmarshal(q.Payload, &got); err != nil {
			t.Error(err)
		}
		return registry.RequestDone, "example/shop#77: QA on void is skipped"
	})
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	reg.Close()
	pr := factory.RetryPayload{Surface: "cli", Staging: "void", Repo: "example/shop", Number: 77}
	for _, tc := range []struct {
		args []string
		want func(p factory.RetryPayload) factory.RetryPayload
	}{
		{[]string{"example/shop#77", "--staging", "void"}, func(p factory.RetryPayload) factory.RetryPayload { return p }},
		{[]string{"https://github.com/example/shop/pull/77", "--staging", "void"}, func(p factory.RetryPayload) factory.RetryPayload { return p }},
		{[]string{"example/shop#77", "--staging", "void", "--accept-qa"}, func(p factory.RetryPayload) factory.RetryPayload { p.AcceptQA = true; return p }},
		{[]string{"example/shop#77", "--staging", "void", "--skip"}, func(p factory.RetryPayload) factory.RetryPayload { p.Skip = true; return p }},
	} {
		if code := dt.run("factory", append([]string{"retry"}, tc.args...)...); code != 0 || got != tc.want(pr) {
			t.Fatalf("%v: exit %d, payload %+v, stderr %s", tc.args, code, got, dt.stderr)
		}
		if !strings.Contains(dt.stdout.String(), "example/shop#77: QA on void is skipped") {
			t.Fatalf("%v: stdout %q", tc.args, dt.stdout)
		}
	}
	for _, bad := range [][]string{{"example/shop#77"}, {"example/shop#77", "--staging", "void", "--accept-declined"}, {"shop#77", "--staging", "void"}} {
		if code := dt.run("factory", append([]string{"retry"}, bad...)...); code == 0 || sent != 4 {
			t.Fatalf("%v: exit %d, %d requests; want it refused before any", bad, code, sent)
		}
	}
}

// `magnum factory retry --surface liaison` records the retry, and an accept
// it carries, as the liaison's, as answer and decide do: an accept the
// liaison runs on your word in its chat is never your input at the CLI. A
// surface that is neither is refused before any request.
func TestFactoryRetryRecordsTheLiaisonsSurface(t *testing.T) {
	storetest.Serial(t)
	var got factory.RetryPayload
	sent := 0
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		sent++
		if err := json.Unmarshal(q.Payload, &got); err != nil {
			t.Error(err)
		}
		return registry.RequestDone, "PR-12373 goes on at qa"
	})
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.CreateTask(context.Background(), registry.Task{JiraKey: "PR-12373", Kind: "bug", Repo: "example/shop", HeadSHA: "abc1234def5678",
		State: registry.TaskNeedsYou, Stage: "qa", WaitsWho: "you", WaitsWhat: "the writer declined 1 defect that blocks"})
	reg.Close()
	if err != nil {
		t.Fatal(err)
	}
	if code := dt.run("factory", "retry", "PR-12373", "--accept-qa", "--surface", "liaison"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	if got != (factory.RetryPayload{TaskID: task.ID, Surface: "liaison", AcceptQA: true, Head: "abc1234def5678"}) {
		t.Fatalf("payload %+v, want the liaison's accept", got)
	}
	if code := dt.run("factory", "retry", "PR-12373", "--surface", "board"); code == 0 || sent != 1 {
		t.Fatalf("--surface board: exit %d, %d requests sent", code, sent)
	}
}

// `magnum factory retry <task> --same-reason` retries the task and every
// other task of its repository that waits on you for the same reason (the
// words of the because that moved it to you), oldest first, one request
// each, and prints each answer. A task of another repository, one that
// waits on you for another reason and one that does not wait on you are
// left. A task that waits on you for no reason this build declares, or
// that does not wait on you, is refused before anything is sent, and the
// flag takes no accept, no --staging and no PR.
func TestFactoryRetrySameReasonRetriesTheReposTasksThatWaitForIt(t *testing.T) {
	storetest.Serial(t)
	var sent []int64
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		var p factory.RetryPayload
		if err := json.Unmarshal(q.Payload, &p); err != nil {
			t.Error(err)
		}
		sent = append(sent, p.TaskID)
		if p.TaskID == 0 || p.Surface != "cli" || p.AcceptQA || p.AcceptDeclined || p.Staging != "" {
			t.Errorf("payload %+v", p)
		}
		return registry.RequestDone, fmt.Sprintf("task %d goes on at code", p.TaskID)
	})
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const gh, failing = "GitHub does not answer", "a stage that keeps failing"
	task := func(key, repo, state, because string) int64 {
		t.Helper()
		tk, err := reg.CreateTask(ctx, registry.Task{JiraKey: key, Kind: "bug", Repo: repo, State: registry.TaskActive, Stage: "code"})
		if err != nil {
			t.Fatal(err)
		}
		if because != "" {
			if err := reg.TransitionTask(ctx, tk.ID, []string{registry.TaskActive}, state, func(u *registry.TaskUpdate) {
				u.Set("waits_who", "you")
				u.Set("waits_what", "the push did not get an answer")
				u.Because(because)
			}); err != nil {
				t.Fatal(err)
			}
		}
		return tk.ID
	}
	first := task("PR-1", "acme/app", registry.TaskNeedsYou, gh)
	task("PR-2", "acme/app", registry.TaskNeedsYou, failing)
	task("PR-3", "acme/other", registry.TaskNeedsYou, gh)
	task("PR-4", "acme/app", registry.TaskWaiting, gh)
	second := task("PR-5", "acme/app", registry.TaskNeedsYou, gh)
	task("PR-6", "acme/app", registry.TaskNeedsYou, "an older build's words")
	task("PR-7", "acme/app", registry.TaskActive, "")
	reg.Close()

	if code := dt.run("factory", "retry", "PR-5", "--same-reason"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	out := dt.stdout.String()
	if len(sent) != 2 || sent[0] != first || sent[1] != second ||
		!strings.Contains(out, "Retry 2 tasks of acme/app that wait on you because "+gh+": PR-1, PR-5") ||
		!strings.Contains(out, fmt.Sprintf("task %d goes on at code", first)) || !strings.Contains(out, fmt.Sprintf("task %d goes on at code", second)) {
		t.Fatalf("sent %v, stdout %q", sent, out)
	}

	sent = nil
	for key, says := range map[string]string{"PR-6": "a reason this build does not declare", "PR-7": "PR-7 is active, not waiting on you"} {
		dt.stderr.Reset()
		if code := dt.run("factory", "retry", "--same-reason", key); code != 1 || len(sent) != 0 || !strings.Contains(dt.stderr.String(), says) {
			t.Errorf("retry --same-reason %s: exit %d, sent %v, stderr %s", key, code, sent, dt.stderr)
		}
	}
	for _, bad := range [][]string{{"PR-1", "--accept-qa"}, {"PR-1", "--accept-declined"}, {"PR-1", "--staging", "void"}, {"acme/app#5", "--staging", "void"}} {
		if code := dt.run("factory", append([]string{"retry", "--same-reason"}, bad...)...); code != 2 || len(sent) != 0 {
			t.Errorf("retry --same-reason %v: exit %d, sent %v", bad, code, sent)
		}
	}
}
