package staging

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// runnerLostAnswers are gh's answers for ci.yml's failed run 9 at shaA
// whose jobs failed so: each job's annotation messages by its name.
func runnerLostAnswers(jobs map[string][]string) map[string]string {
	answers := map[string]string{
		"repos/acme/app/actions/workflows/ci.yml/runs?head_sha=" + shaA: `{"workflow_runs": [
			{"id": 9, "head_sha": "` + shaA + `", "status": "completed", "conclusion": "failure",
			 "html_url": "https://github.com/acme/app/actions/runs/9", "created_at": "2026-11-08T15:00:00Z"}]}`,
	}
	list := ""
	id := 100
	for _, name := range []string{"rspec (3)", "jest", "rubocop"} {
		messages, ok := jobs[name]
		if !ok {
			continue
		}
		id++
		if list != "" {
			list += ","
		}
		list += `{"id": ` + strconv.Itoa(id) + `, "name": "` + name + `", "status": "completed", "conclusion": "failure"}`
		body := "["
		for i, m := range messages {
			if i > 0 {
				body += ","
			}
			body += `{"path": ".github", "message": "` + m + `"}`
		}
		answers["repos/acme/app/check-runs/"+strconv.Itoa(id)+"/annotations?per_page=50"] = body + "]"
	}
	answers["repos/acme/app/actions/runs/9/jobs"] = `{"jobs": [` + list + `]}`
	return answers
}

// The two messages GitHub's annotations give a job whose runner went away.
const (
	shutdownSignal = "The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled."
	lostServer     = "The self-hosted runner: spot-7 lost communication with the server. Verify the machine is running and has a healthy network connection."
)

// A failing job one of whose annotations says its runner received a
// shutdown signal, or lost communication with the server, failed on a lost
// runner (a spot interruption), not on the code: the adapter says so of
// the job, reading its annotations once, as it reads their paths.
func TestAJobWhoseRunnerShutDownReadsRunnerLost(t *testing.T) {
	t.Parallel()
	for name, message := range map[string]string{"shutdown": shutdownSignal, "lost communication": lostServer} {
		f := ghAnswers(runnerLostAnswers(map[string][]string{"rspec (3)": {"Process completed with exit code 1.", message}}))
		runs, err := adapterOn(f).RunsOf(context.Background(), "acme/app", Workflow, shaA)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 1 || len(runs[0].Failed) != 1 || !runs[0].Failed[0].RunnerLost || !RunnerLostRun(&runs[0]) {
			t.Errorf("%s: %+v, want rspec (3) failed on a lost runner", name, runs)
		}
		if n := len(f.CallsWithPrefix("gh", "api", "repos/acme/app/check-runs/101/annotations?per_page=50")); n != 1 {
			t.Errorf("%s: the job's annotations read %d times, want once", name, n)
		}
	}
}

// A job that failed on its own (its annotations name a test, or nothing of
// a runner) is no lost runner.
func TestAJobThatFailedOnItsOwnIsNotRunnerLost(t *testing.T) {
	t.Parallel()
	f := ghAnswers(runnerLostAnswers(map[string][]string{"rspec (3)": {"Process completed with exit code 1."}}))
	runs, err := adapterOn(f).RunsOf(context.Background(), "acme/app", Workflow, shaA)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || len(runs[0].Failed) != 1 || runs[0].Failed[0].RunnerLost || RunnerLostRun(&runs[0]) {
		t.Errorf("%+v, want rspec (3) failed on its own", runs)
	}
}

// A run is runner lost only when every failing job is: one red job beside
// a lost runner is a failure the PR's code may have made.
func TestARunWithOneLostAndOneRedJobIsNotRunnerLost(t *testing.T) {
	t.Parallel()
	f := ghAnswers(runnerLostAnswers(map[string][]string{"rspec (3)": {shutdownSignal}, "jest": {"Process completed with exit code 1."}}))
	runs, err := adapterOn(f).RunsOf(context.Background(), "acme/app", Workflow, shaA)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || len(runs[0].Failed) != 2 || !runs[0].Failed[0].RunnerLost || runs[0].Failed[1].RunnerLost || RunnerLostRun(&runs[0]) {
		t.Errorf("%+v, want one lost runner and one red job: not runner lost", runs)
	}
	if RunnerLostRun(&Run{Status: "completed", Conclusion: "failure"}) || RunnerLostRun(&Run{Status: "completed", Conclusion: "failure", Failed: []Job{}}) {
		t.Error("a run whose jobs were not read, or that lists none, reads runner lost")
	}
}

// The staging read of a pushed PR whose ci.yml failed on lost runners
// alone says so (DetailCIRunnerLost), naming the jobs, never as the PR's
// failure though a job names a path the PR changes, and with the rule that
// the env takes the merge only with the next push. Many jobs name three
// and count the rest.
func TestAPushedPRWhoseCIRunnerWasLostSaysSo(t *testing.T) {
	t.Parallel()
	s := newSceneOn(t, envA)
	m := s.push(10*time.Minute, s.p2)
	s.gh.runs[m] = []Run{run("completed", "failure", Job{Name: "rspec (3)", Paths: []string{"app/models/a.rb"}, RunnerLost: true})}
	s.git.paths[s.p2] = []string{"app/models/a.rb"}
	got := statusOn(t, s)
	want := RunnerLost + " (rspec (3)); " + nextPushWords(envA)
	if got.State != StatePushed || got.Detail != DetailCIRunnerLost || got.Why != want {
		t.Errorf("a: %s, %s, %q; want pushed, %s, %q", got.State, got.Detail, got.Why, DetailCIRunnerLost, want)
	}
	many := Run{Failed: []Job{{Name: "a", RunnerLost: true}, {Name: "b", RunnerLost: true}, {Name: "c\nd", RunnerLost: true},
		{Name: "e", RunnerLost: true}, {Name: "f", RunnerLost: true}}}
	if got, want := runnerLostWhy(&many), RunnerLost+" (a, b, c, +2)"; got != want {
		t.Errorf("five lost jobs: %q, want %q", got, want)
	}
}

// A deploy whose ci.yml failed on lost runners alone ends failed at watch,
// its Why saying so with the jobs: "ci.yml failed on the merge: the runner
// was lost (<job>)". Before, it read like any red CI.
func TestADeployWhoseCIRunnerWasLostSaysSo(t *testing.T) {
	t.Parallel()
	w := newDeployWorld(t)
	c := w.client()
	defer c.Close()
	id := w.deploy(c, 1)
	e := w.drive(c, id, at(StepWatch))
	w.gh.mu.Lock()
	w.gh.runs[e.Merge] = []Run{{ID: 8, URL: runURL, Status: "completed", Conclusion: "failure",
		Failed: []Job{{Name: "rspec (3)", RunnerLost: true}, {Name: "jest", RunnerLost: true}}}}
	w.gh.mu.Unlock()
	e = w.drive(c, id, ended)
	if want := "ci.yml failed on the merge: " + RunnerLost + " (rspec (3), jest)"; e.State != EffectFailed || e.Why != want {
		t.Errorf("CI failed on lost runners: %s, %q; want failed, %q", e.State, e.Why, want)
	}
}
