package pipeline

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// setCI stores ci as the PR's checks, as a Details fetch does, after the
// round's input was taken (e.pr has none).
func (e *env) setCI(ci store.CIStatus) {
	e.t.Helper()
	ci.Tally()
	if _, err := e.st.UpsertPRFromGitHub(e.ctx, store.GitHubPR{RepoID: e.repo.ID, NodeID: "PR_11920", Number: 11920,
		URL: e.pr.URL, HeadSHA: target, CI: &ci}); err != nil {
		e.t.Fatalf("UpsertPRFromGitHub: %v", err)
	}
}

// A PR got LGTM and the operator's auto-approval while its RSpec check had
// failed on that head 25 minutes earlier, and the review's Checks did not
// mention it. The judge's prompt names failing-checks.json as
// `failing_checks` when the registry's checks are the head's and one
// failed: the failed ones only, read when the prompt goes out (not when the
// round started). Checks of another commit, a head whose checks all passed
// and a blind replay get none. No event carries a check's name: the PR's
// workflows name the checks.
func TestTheJudgeGetsTheHeadsFailingChecks(t *testing.T) {
	at := t0.Add(-25 * time.Minute)
	failed := store.CheckResult{Name: "RSpec", State: store.CheckFailed, Workflow: "CI", At: at}
	checks := []store.CheckResult{
		failed,
		{Name: "Lint", State: store.CheckPassed, Workflow: "CI", At: at},
		{Name: "deploy/preview", State: store.CheckPending},
	}

	e := newEnv(t)
	e.setCI(store.CIStatus{SHA: target, State: "FAILURE", Total: 3, Complete: true, Checks: checks})
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(821, "COMMENTED", "COMMENT").behavior(t)}
	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("RunRound = %+v, %v", res, err)
	}
	path := filepath.Join(res.ReportDir, FailingChecksFile)
	mustContain(t, "judge prompt", e.ag.submitsFor(agents.RoleJudge)[0].Text, "\nfailing_checks: "+path+"\n")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got FailingChecks
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, b)
	}
	want := FailingChecks{PR: "talkable/talkable#11920", HeadSHA: target, Complete: true, Checks: []store.CheckResult{failed}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %+v\nwant %+v", FailingChecksFile, got, want)
	}
	if evs := e.eventsOf("round.failing_checks"); len(evs) != 1 || evs[0].Level != "info" || !strings.Contains(evs[0].Message, "1 failing check") {
		t.Errorf("round.failing_checks events = %+v", evs)
	}
	for _, ev := range e.events() {
		if strings.Contains(ev.Message+string(ev.Data), "RSpec") {
			t.Errorf("event %s carries a check's name: %s %s", ev.Kind, ev.Message, ev.Data)
		}
	}

	// A recovery's judge (a lost session, or a cold cache, is common) gets
	// the field as well.
	rec := newEnv(t)
	rec.setCI(store.CIStatus{SHA: target, State: "FAILURE", Total: 3, Complete: true, Checks: checks})
	rec.ag.behaviors[agents.RoleJudge] = []behavior{rec.judgePosts(823, "COMMENTED", "COMMENT").behavior(t)}
	recIn := rec.input(KindRecovery)
	recIn.Previous = &PreviousReview{ID: 901, Event: "COMMENTED", SHA: prevSHA, SubmittedAt: t0.Add(-time.Hour)}
	if res, err := rec.r.RunRound(rec.ctx, recIn); err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("recovery: RunRound = %+v, %v", res, err)
	} else {
		mustContain(t, "recovery judge prompt", rec.ag.submitsFor(agents.RoleJudge)[0].Text, "mode: recovery",
			"\nfailing_checks: "+filepath.Join(res.ReportDir, FailingChecksFile)+"\n")
	}

	none := func(name string, ci store.CIStatus, blind bool) {
		t.Helper()
		e := newEnv(t)
		e.setCI(ci)
		in := e.input(KindInitial)
		if blind {
			p := e.judgePosts(0, "", "COMMENT")
			p.gh, p.status = nil, "dry_run"
			e.ag.behaviors[agents.RoleJudge] = []behavior{p.behavior(t)}
			in.Blind, in.DryRun = true, true
		} else {
			e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(822, "COMMENTED", "COMMENT").behavior(t)}
		}
		res, err := e.r.RunRound(e.ctx, in)
		if err != nil || (res.Outcome != OutcomePosted && res.Outcome != OutcomeDryRun) {
			t.Fatalf("%s: RunRound = %+v, %v", name, res, err)
		}
		if p := e.ag.submitsFor(agents.RoleJudge)[0].Text; strings.Contains(p, "failing_checks") {
			t.Errorf("%s: the judge prompt names failing checks:\n%s", name, p)
		}
		if _, err := os.Stat(filepath.Join(res.ReportDir, FailingChecksFile)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %s: %v, want none", name, FailingChecksFile, err)
		}
	}
	none("another commit's checks", store.CIStatus{SHA: head2, State: "FAILURE", Total: 3, Complete: true, Checks: checks}, false)
	none("the head's checks all passed", store.CIStatus{SHA: target, State: "SUCCESS", Total: 1, Complete: true, Checks: checks[1:2]}, false)
	none("a blind replay", store.CIStatus{SHA: target, State: "FAILURE", Total: 3, Complete: true, Checks: checks}, true)
}

// A third-party app's check that fails on every PR ("Entire Gates" on
// talkable/talkable, 2026-10-26) made every clean review end "CI is red:
// ... failed, unrelated": the judge reads CI only through
// failing-checks.json. A check ignore_checks names is left out of the file
// (here a [[repo]] block's glob): a failed ignored check beside a failed
// RSpec gives RSpec alone, and a head whose only failed check is ignored
// gets no file and no `failing_checks` line.
func TestFailingChecksLeaveOutAnIgnoredCheck(t *testing.T) {
	at := t0.Add(-25 * time.Minute)
	vendor := store.CheckResult{Name: "Vendor Gates", State: store.CheckFailed, At: at}
	rspec := store.CheckResult{Name: "RSpec", State: store.CheckFailed, Workflow: "CI", WorkflowFile: "ci.yml", At: at}
	lint := store.CheckResult{Name: "Lint", State: store.CheckPassed, Workflow: "CI", WorkflowFile: "ci.yml", At: at}
	ignoring := func(t *testing.T) *env {
		t.Helper()
		e := newEnv(t)
		e.cfg.Repos = append(e.cfg.Repos, config.Repo{Repo: "talkable/talkable", IgnoreChecks: []string{"Vendor *"}})
		return e
	}

	e := ignoring(t)
	e.setCI(store.CIStatus{SHA: target, State: "FAILURE", Total: 3, Complete: true, Checks: []store.CheckResult{vendor, rspec, lint}})
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(821, "COMMENTED", "COMMENT").behavior(t)}
	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("RunRound = %+v, %v", res, err)
	}
	path := filepath.Join(res.ReportDir, FailingChecksFile)
	mustContain(t, "judge prompt", e.ag.submitsFor(agents.RoleJudge)[0].Text, "\nfailing_checks: "+path+"\n")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got FailingChecks
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, b)
	}
	want := FailingChecks{PR: "talkable/talkable#11920", HeadSHA: target, Complete: true, Checks: []store.CheckResult{rspec}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %+v\nwant %+v", FailingChecksFile, got, want)
	}

	alone := ignoring(t)
	alone.setCI(store.CIStatus{SHA: target, State: "FAILURE", Total: 2, Complete: true, Checks: []store.CheckResult{vendor, lint}})
	alone.ag.behaviors[agents.RoleJudge] = []behavior{alone.judgePosts(822, "COMMENTED", "COMMENT").behavior(t)}
	res, err = alone.r.RunRound(alone.ctx, alone.input(KindInitial))
	if err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("an ignored check alone: RunRound = %+v, %v", res, err)
	}
	if p := alone.ag.submitsFor(agents.RoleJudge)[0].Text; strings.Contains(p, "failing_checks") {
		t.Errorf("an ignored check alone: the judge prompt names failing checks:\n%s", p)
	}
	if _, err := os.Stat(filepath.Join(res.ReportDir, FailingChecksFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an ignored check alone: %s: %v, want none", FailingChecksFile, err)
	}
	if evs := alone.eventsOf("round.failing_checks"); len(evs) != 0 {
		t.Errorf("an ignored check alone: round.failing_checks events = %+v", evs)
	}
}

// failing-checks.json names a failed check without its page: whoever posts
// a check sets its link, and the judge's files carry what it did before
// the screens read the links (the job's name, state, workflow and time).
func TestFailingChecksLeaveOutACheckPage(t *testing.T) {
	failed := store.CheckResult{Name: "RSpec", State: store.CheckFailed, Workflow: "CI", At: t0,
		URL: "https://github.com/example/widget/actions/runs/7001/job/9001"}
	rd := &round{owner: "example", name: "widget", in: RoundInput{PR: store.PR{Number: 7}, TargetSHA: target}}
	got := rd.failingChecks(&store.CIStatus{SHA: target, Complete: true, Checks: []store.CheckResult{failed}})
	want := failed
	want.URL = ""
	if len(got.Checks) != 1 || got.Checks[0] != want {
		t.Fatalf("failing checks = %+v, want %+v", got.Checks, want)
	}
}

// A required check that failed in a run GitHub's rollup leaves out (a run
// of the CI workflow started by hand on the PR's branch) is in the record
// the engine keeps of the head (store.KVPRHeadChecks), which the
// approval's CI gate holds on (P3-3 of the cisight review): the judge's
// failing-checks.json takes the same view of the head, from that record
// (store.WithHeadChecks), and reads nothing of GitHub for it. The job's
// page stays out, and a record of another head adds nothing. A check that
// failed by its run (skipped in a run that failed: CheckResult.ByRun)
// keeps the run's page, GitHub's own, where the judge reads the failed
// jobs' logs (the live case of 2026-12-03).
func TestFailingChecksTakeTheRequiredCheckReadOutsideTheRollup(t *testing.T) {
	at := t0.Add(-10 * time.Minute)
	lint := store.CheckResult{Name: "Lint", State: store.CheckPassed, Workflow: "CI", WorkflowFile: "ci.yml", At: at}
	completion := store.CheckResult{Name: "Completion", State: store.CheckFailed, Workflow: "CI", WorkflowFile: "ci.yml", At: at,
		URL: "https://github.com/talkable/talkable/actions/runs/71/job/1"}
	byRun := completion
	byRun.URL, byRun.ByRun = "https://github.com/talkable/talkable/actions/runs/71", "failure"
	for _, tc := range []struct {
		name  string
		head  string
		check store.CheckResult
		want  bool
	}{
		{name: "the head's record", head: target, check: completion, want: true},
		{name: "another head's record", head: head2, check: completion},
		{name: "a check its run failed", head: target, check: byRun, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.setCI(store.CIStatus{SHA: target, State: "SUCCESS", Total: 1, Complete: true, Checks: []store.CheckResult{lint}})
			h := store.HeadChecks{Head: tc.head, Reads: []store.HeadCheckRead{{Entry: "Completion", At: at, Runs: []store.CheckResult{tc.check}}}}
			if err := e.st.SetKV(e.ctx, store.KVPRHeadChecks(e.pr.ID), h.Value()); err != nil {
				t.Fatal(err)
			}
			e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(821, "COMMENTED", "COMMENT").behavior(t)}
			res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
			if err != nil || res.Outcome != OutcomePosted {
				t.Fatalf("RunRound = %+v, %v", res, err)
			}
			path := filepath.Join(res.ReportDir, FailingChecksFile)
			b, err := os.ReadFile(path)
			if !tc.want {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("%s: %v (%s), want none for another head's record", FailingChecksFile, err, b)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got FailingChecks
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatalf("%s: %v\n%s", path, err, b)
			}
			want := tc.check
			if want.ByRun == "" {
				want.URL = ""
			}
			if !reflect.DeepEqual(got.Checks, []store.CheckResult{want}) || got.HeadSHA != target || !got.Complete {
				t.Fatalf("%s = %+v, want the failed Completion read outside the rollup", FailingChecksFile, got)
			}
			mustContain(t, "judge prompt", e.ag.submitsFor(agents.RoleJudge)[0].Text, "\nfailing_checks: "+path+"\n")
		})
	}
}
