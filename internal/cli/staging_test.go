package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// stagingRun runs `magnum staging args...`, wanting exit code want, and
// returns its stdout and stderr.
func (h *actHarness) stagingRun(want int, args ...string) (string, string) {
	h.t.Helper()
	h.out.Reset()
	h.errb.Reset()
	if code := h.cmd("staging", args...); code != want {
		h.t.Fatalf("staging %v: exit %d, want %d: %s%s", args, code, want, h.out.String(), h.errb.String())
	}
	return h.out.String(), h.errb.String()
}

// stagingHarness is an act harness whose talkable/talkable has the envs
// void and bart, a daemon that ticked just now, and three open PRs: #5 live
// on void, #6 on no staging, #7 an older head on bart.
func stagingHarness(t *testing.T) (*actHarness, map[int]store.PR) {
	t.Helper()
	h := newActHarness(t)
	stagingConfig(h.d.Cfg)
	if err := h.st.SetKV(h.ctx, store.KVDaemonLastTick, store.FormatTime(h.now)); err != nil {
		t.Fatal(err)
	}
	prs := map[int]store.PR{}
	for _, n := range []int{5, 6, 7} {
		prs[n] = h.seedPR("talkable/talkable", n, store.PRReviewed)
	}
	none := []engine.StagingEnv{{Env: "void", State: "none"}, {Env: "bart", State: "none"}}
	h.setStagingRecord(prs[5].ID, engine.StagingRecord{Head: prs[5].HeadSHA, Envs: []engine.StagingEnv{
		{Env: "void", State: "latest", InTip: prs[5].HeadSHA, PushedAt: h.now.Add(-time.Hour), DeployedAt: h.now.Add(-40 * time.Minute),
			RunURL: "https://github.com/talkable/talkable/actions/runs/7"},
		{Env: "bart", State: "none"},
	}})
	h.setStagingRecord(prs[6].ID, engine.StagingRecord{Head: prs[6].HeadSHA, Envs: none})
	h.setStagingRecord(prs[7].ID, engine.StagingRecord{Head: prs[7].HeadSHA, Envs: []engine.StagingEnv{
		{Env: "void", State: "none"},
		{Env: "bart", State: "outdated", InTip: "0ld0000aaaa1111", Behind: 2, PushedAt: h.now.Add(-48 * time.Hour)},
	}})
	return h, prs
}

// `magnum staging <pr>` prints where the PR stands on each of its
// repository's envs, in the config's order, as the board's card says it,
// with the CI run's page; --json prints it as an object.
func TestStagingCommandPrintsAPRsStagingsPerEnv(t *testing.T) {
	h, prs := stagingHarness(t)
	h.d.Now = func() time.Time { return h.now }
	out, _ := h.stagingRun(0, "talkable#5")
	actContains(t, out, "talkable#5 at abc1234",
		"void  live · head abc1234 · deployed 40m ago",
		"run https://github.com/talkable/talkable/actions/runs/7",
		"bart  not there")
	if strings.Index(out, "void") > strings.Index(out, "bart") {
		t.Errorf("the envs are not in the config's order:\n%s", out)
	}

	raw, _ := h.stagingRun(0, "talkable#5", "--json")
	var got stagingJSON
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	if got.Ref != "talkable/talkable#5" || got.Head != prs[5].HeadSHA || len(got.Stagings) != 2 ||
		got.Stagings[0].Env != "void" || got.Stagings[0].State != "latest" || got.Stagings[0].RunURL == "" ||
		got.Stagings[1].Env != "bart" || got.Stagings[1].State != "none" {
		t.Fatalf("--json %+v", got)
	}
	for _, key := range []string{`"ref"`, `"head"`, `"stagings"`, `"in_tip"`, `"deployed_at"`} {
		if !strings.Contains(raw, key) {
			t.Errorf("--json lacks %s:\n%s", key, raw)
		}
	}
}

// Without a PR, `magnum staging` lists every open PR of the repositories
// with stagings that is on any of them (live, pushed or an older head),
// never one on none; --json prints them as a list.
func TestStagingCommandWithoutAPRListsTheOpenPRsOnAnyStaging(t *testing.T) {
	h, _ := stagingHarness(t)
	h.d.Now = func() time.Time { return h.now }
	out, _ := h.stagingRun(0)
	actContains(t, out, "talkable#5 at abc1234", "void  live", "talkable#7 at abc1234",
		"bart  an older head · 0ld0000 · 2 commits behind · pushed 2d ago")
	if strings.Contains(out, "talkable#6") {
		t.Errorf("a PR on no staging is listed:\n%s", out)
	}
	raw, _ := h.stagingRun(0, "--json")
	var got []stagingJSON
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	if len(got) != 2 || got[0].Ref != "talkable/talkable#5" || got[1].Ref != "talkable/talkable#7" {
		t.Fatalf("--json %+v", got)
	}

	// A stopped daemon's records no longer tell anything: none is listed,
	// and the command says why.
	h.now = h.now.Add(time.Hour)
	out, _ = h.stagingRun(0)
	actContains(t, out, "no open PR is on a staging", "the daemon's last tick is 1h old")
}

// With no staging envs configured the feature is off: the list says so,
// --json prints [], and a PR of a repository without envs is refused.
func TestStagingCommandWithoutStagingsSaysTheFeatureIsOff(t *testing.T) {
	h := newActHarness(t)
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	out, _ := h.stagingRun(0)
	actContains(t, out, "no watched repository has staging envs")
	if raw, _ := h.stagingRun(0, "--json"); strings.TrimSpace(raw) != "[]" {
		t.Errorf("--json without stagings: %q, want []", raw)
	}
	_, errOut := h.stagingRun(1, "talkable#5")
	actContains(t, errOut, "talkable/talkable has no staging envs")
	_, errOut = h.stagingRun(2, "talkable#5", "talkable#6")
	actContains(t, errOut, "one PR at a time", "usage: magnum staging")
}

// `magnum staging <pr>` says under each env the deploys magnum runs or ran
// there in the last day, with the step of its last event and its words;
// --json carries them. Without a PR, a PR on no staging that deploys to one
// is listed too.
func TestStagingCommandShowsEachDeploysStepAndLastEvent(t *testing.T) {
	h, prs := stagingHarness(t)
	h.d.Now = func() time.Time { return h.now }
	h.setDeployRecord(engine.StagingDeployRecord{Effect: "bart-6-20261005t100000-abcd", Repo: "talkable/talkable", Number: 6, Head: prs[6].HeadSHA,
		Env: "bart", Step: "push", Phase: "begin", State: "running", Text: "push of 6b6b6b6 to staging-bart", Seq: 4, At: h.now.Add(-3 * time.Minute)})
	out, _ := h.stagingRun(0, "talkable#6")
	actContains(t, out, "bart  not there", "deploy bart-6-20261005t100000-abcd: running · push begin · 3m ago", "push of 6b6b6b6 to staging-bart")
	if strings.Index(out, "deploy bart-6") < strings.Index(out, "bart  not there") {
		t.Errorf("the deploy is not under its env:\n%s", out)
	}
	raw, _ := h.stagingRun(0, "talkable#6", "--json")
	var got stagingJSON
	if err := json.Unmarshal([]byte(raw), &got); err != nil || len(got.Deploys) != 1 || got.Deploys[0].Effect != "bart-6-20261005t100000-abcd" ||
		got.Deploys[0].Step != "push" || !got.Deploys[0].Live {
		t.Fatalf("--json %+v (%v)\n%s", got, err, raw)
	}
	out, _ = h.stagingRun(0)
	actContains(t, out, "talkable#6 at abc1234", "deploy bart-6-20261005t100000-abcd")

	// An end's event says its why: printed once. A done no deployment
	// confirms says so, not "done".
	h.setDeployRecord(engine.StagingDeployRecord{Effect: "void-6-20261005t090000-abcd", Repo: "talkable/talkable", Number: 6, Head: prs[6].HeadSHA,
		Env: "void", Step: "confirm", Phase: "ok", State: "done", Why: "pushed, not confirmed: deployments not readable",
		Text: "pushed, not confirmed: deployments not readable", Seq: 12, At: h.now.Add(-20 * time.Second)})
	out, _ = h.stagingRun(0, "talkable#6")
	actContains(t, out, "deploy void-6-20261005t090000-abcd: not confirmed · confirm ok · just now")
	if n := strings.Count(out, "pushed, not confirmed: deployments not readable"); n != 1 {
		t.Errorf("the end's words are printed %d times:\n%s", n, out)
	}
}

// A deploy that failed and that a later deploy of the same env and head
// followed is one line in `magnum staging <pr>` ("an earlier try failed",
// with its effect), as on the cards: its long words and its run page are not
// printed, the later deploy's are. --json keeps both records, and a failed
// deploy of another head is printed in full.
func TestStagingCommandFoldsAnEarlierFailedDeployOfTheSameEnvAndHead(t *testing.T) {
	h, prs := stagingHarness(t)
	h.d.Now = func() time.Time { return h.now }
	head := prs[6].HeadSHA
	h.setDeployRecord(engine.StagingDeployRecord{Effect: "bart-6-20261005t100000-aaaa", Repo: "talkable/talkable", Number: 6, Head: head,
		Env: "bart", Step: "merge", Phase: "fail", State: "failed", Why: "conflict: the resolver did not start: no pane to run it in",
		Text: "conflict: the resolver did not start: no pane to run it in", RunURL: "https://github.com/talkable/talkable/actions/runs/71", Seq: 6,
		At: h.now.Add(-2 * time.Hour)})
	h.setDeployRecord(engine.StagingDeployRecord{Effect: "bart-6-20261005t110000-bbbb", Repo: "talkable/talkable", Number: 6, Head: head,
		Env: "bart", Step: "confirm", Phase: "ok", State: "done", Seq: 12, At: h.now.Add(-time.Hour)})
	h.setDeployRecord(engine.StagingDeployRecord{Effect: "void-6-20261005t090000-cccc", Repo: "talkable/talkable", Number: 6, Head: "0ld0000",
		Env: "void", Step: "watch", Phase: "fail", State: "failed", Why: "ci.yml failed on the merge", Seq: 9, At: h.now.Add(-3 * time.Hour)})
	out, _ := h.stagingRun(0, "talkable#6")
	actContains(t, out, "deploy bart-6-20261005t110000-bbbb: done · confirm ok · 1h ago",
		"deploy bart-6-20261005t100000-aaaa: an earlier try failed",
		"deploy void-6-20261005t090000-cccc: failed · watch fail · 3h ago", "ci.yml failed on the merge")
	for _, gone := range []string{"the resolver did not start", "actions/runs/71", "merge fail"} {
		if strings.Contains(out, gone) {
			t.Errorf("the folded deploy still prints %q:\n%s", gone, out)
		}
	}
	raw, _ := h.stagingRun(0, "talkable#6", "--json")
	var got stagingJSON
	if err := json.Unmarshal([]byte(raw), &got); err != nil || len(got.Deploys) != 3 {
		t.Fatalf("--json %+v (%v), want all three records\n%s", got, err, raw)
	}
	by := map[string]prsJSONStagingDeploy{}
	for _, d := range got.Deploys {
		by[d.Effect] = d
	}
	if d := by["bart-6-20261005t100000-aaaa"]; d.State != "failed" || d.Step != "merge" || d.Head != head ||
		d.Why != "conflict: the resolver did not start: no pane to run it in" || d.RunURL == "" {
		t.Errorf("--json lost the folded record: %+v", d)
	}
}

// `magnum staging` without a PR lists, per repository, magnum's cleanups
// of stale resolutions of the last day: what each is, its env, the merge
// it cleans, its state, step and when, and its words; they are no PR's
// deploys.
func TestStagingCommandListsTheCleanupsOfStaleResolutions(t *testing.T) {
	h, _ := stagingHarness(t)
	h.d.Now = func() time.Time { return h.now }
	merge := "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	h.setDeployRecord(engine.StagingDeployRecord{Effect: "void-6-20261118t100000-c1c1", Kind: "cleanup", Repo: "talkable/talkable", Number: 6,
		Env: "void", Step: "confirm", Phase: "ok", State: "done", Why: "live: the deployment of c1c1c1c1c1c1 holds the merge",
		Text: "live: the deployment of c1c1c1c1c1c1 holds the merge", Seq: 14, At: h.now.Add(-2 * time.Minute),
		Cleans: merge, Paths: []string{"app/models/credit.rb"}, CI: "passed"})
	h.setDeployRecord(engine.StagingDeployRecord{Effect: "void-6-20261118t110000-c2c2", Kind: "cleanup", Repo: "talkable/talkable", Number: 6,
		Env: "void", Step: "plan", Phase: "fail", State: "needs you", Await: true, Seq: 1, At: h.now.Add(-time.Minute), Cleans: merge,
		Why: "waits for your word (`magnum staging --clean void-6-20261118t110000-c2c2`): it removes the stale resolution"})
	out, _ := h.stagingRun(0)
	actContains(t, out, "stale resolutions on talkable/talkable's staging branches:",
		"cleanup void-6-20261118t100000-c1c1 on staging-void of 5e5e5e5: done · confirm ok · 2m ago",
		"live: the deployment of c1c1c1c1c1c1 holds the merge",
		"cleanup waiting for your word (`magnum staging --clean void-6-20261118t110000-c2c2`) void-6-20261118t110000-c2c2 on staging-void of 5e5e5e5")
	if pr6, _ := h.stagingRun(0, "talkable#6"); strings.Contains(pr6, "c1c1") {
		t.Errorf("PR #6's deploys show the cleanup:\n%s", pr6)
	}
}

// stagingShowFiles writes a stale resolution's report beside the mirror
// of talkable/talkable under mirrors, as the review daemon's staging
// client leaves it: its journal (effect id, its words naming where the
// line sits) and its record, whose own line at line 3 of the merge is
// code.
func stagingShowFiles(t *testing.T, mirrors, id, merge, why, code string) {
	t.Helper()
	deploys := filepath.Join(mirrors, "talkable", "talkable.deploys")
	if err := os.MkdirAll(filepath.Join(deploys, "resolutions"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"Name": "void", "Branch": "staging-void"}
	write := func(path string, v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err == nil {
			err = os.WriteFile(path, b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(deploys, id+".json"), map[string]any{"v": 1, "id": id, "kind": "cleanup", "repo": "talkable/talkable", "env": env,
		"by": "magnum", "step": "plan", "phase": "fail", "state": "needs you", "why": why, "resolution": "void-" + merge + ".json",
		"cleans": merge, "prs": []int{6, 4}, "stale": []string{"app/models/credit.rb"}})
	write(filepath.Join(deploys, "resolutions", "void-"+merge+".json"), map[string]any{"v": 1, "repo": "talkable/talkable", "env": env,
		"merge": merge, "pr": 6, "state": "needs you", "at": time.Now().UTC(), "checked_at": time.Now().UTC(),
		"paths": []map[string]any{{"path": "app/models/credit.rb", "hunks": []map[string]any{{"line": 3, "lines": []string{code + "\n"}}}}}})
}

// SF1: `magnum staging --show <effect>` prints a stale resolution's own
// lines, the repository's code, with each line quoted: an escape sequence
// and a control character in it print as their escapes and act on
// nothing. Its --json carries the line in repository_code alone. The list
// (`magnum staging`, and its --json) never carries a line: it names the
// report and where the line sits.
func TestStagingShowPrintsAResolutionsLinesInertAndTheListHoldsNone(t *testing.T) {
	h, _ := stagingHarness(t)
	h.d.Now = func() time.Time { return h.now }
	mirrors := t.TempDir()
	h.d.Cfg.Staging.MirrorDir = mirrors
	id, merge := "void-6-20261118t110000-c2c2", "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	code := "    warn \"\x1b[31mArgumentError\x07\" if x.nil?\r"
	why := "the stale resolution of 5e5e5e5 on staging-void (#6 and #4): stale; [staging] stale_cleanup is \"off\": magnum reports it " +
		"and pushes nothing: app/models/credit.rb: 1 line of the resolution's own, line 3 of the merge (`magnum staging --show " + id + "` shows the lines)"
	stagingShowFiles(t, mirrors, id, merge, why, code)
	h.setDeployRecord(engine.StagingDeployRecord{Effect: id, Kind: "cleanup", Repo: "talkable/talkable", Number: 6, Env: "void", Step: "plan",
		Phase: "fail", State: "needs you", Why: why, Text: why, Seq: 1, At: h.now.Add(-time.Minute), Cleans: merge})

	out, _ := h.stagingRun(0, "--show", id)
	actContains(t, out, "cleanup "+id+" of the stale resolution of 5e5e5e5 on staging-void (PRs #6, #4): needs you",
		"app/models/credit.rb (yours: magnum's cleanup leaves these lines to you)",
		"the resolution's own lines, the repository's code as the merge 5e5e5e5 holds it, each line quoted:",
		"      3  "+strconv.Quote(code))
	if strings.ContainsAny(out, "\x1b\x07\r") {
		t.Errorf("--show printed a control character:\n%q", out)
	}

	raw, _ := h.stagingRun(0, "--show", id, "--json")
	var shown map[string]any
	if err := json.Unmarshal([]byte(raw), &shown); err != nil {
		t.Fatalf("--show --json: %v\n%s", err, raw)
	}
	var holders []string
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				walk(k, x)
			}
		case []any:
			for _, x := range v {
				walk(key, x)
			}
		case string:
			if strings.Contains(v, "ArgumentError") {
				holders = append(holders, key)
				if key == "repository_code" && v != code {
					t.Errorf("repository_code %q, want the line as the merge holds it", v)
				}
			}
		}
	}
	walk("", shown)
	if !slices.Equal(holders, []string{"repository_code"}) {
		t.Errorf("--show --json holds the line in %q, want repository_code alone:\n%s", holders, raw)
	}

	for _, args := range [][]string{nil, {"--json"}} {
		if list, _ := h.stagingRun(0, args...); strings.Contains(list, "ArgumentError") || strings.ContainsAny(list, "\x1b\x07") {
			t.Errorf("staging %v holds the line:\n%s", args, list)
		}
	}
	if list, _ := h.stagingRun(0); !strings.Contains(list, "report "+id+" on staging-void of 5e5e5e5") {
		t.Errorf("the list does not name the report:\n%s", list)
	}
}

// --show names a cleanup's effect alone, and one beside no mirror is not
// found.
func TestStagingShowRefusesAnythingButAnEffect(t *testing.T) {
	h, _ := stagingHarness(t)
	h.d.Cfg.Staging.MirrorDir = t.TempDir()
	for _, args := range [][]string{{"5", "--show", "void-5-x"}, {"--show", "void-5-x", "--yes"}, {"--show", "void-5-x", "--clean", "void-5-y"}} {
		_, errOut := h.stagingRun(2, args...)
		actContains(t, errOut, "--show names a cleanup's effect, alone (--json aside)")
	}
	_, errOut := h.stagingRun(1, "--show", "void-5-20261118t110000-c2c2")
	actContains(t, errOut, "no cleanup effect void-5-20261118t110000-c2c2 beside the staging mirrors")
}

// `magnum staging <pr>` says under each env what magnum's own deploy does
// with the head there (it deploys it by itself, or why it leaves the env to
// you), and a deploy magnum started by itself says "by magnum"; --json
// carries who started each deploy.
func TestStagingCommandSaysWhatMagnumsOwnDeployDoes(t *testing.T) {
	h, prs := stagingHarness(t)
	h.d.Now = func() time.Time { return h.now }
	h.setStagingRecord(prs[7].ID, engine.StagingRecord{Head: prs[7].HeadSHA, Envs: []engine.StagingEnv{
		{Env: "void", State: "none", Auto: engine.StagingAutoLeft, AutoWhy: "its merge adds 1 migration: db/migrate/20261105_add_coupons.rb"},
		{Env: "bart", State: "outdated", InTip: "0ld0000aaaa1111", Behind: 2, Auto: engine.StagingAutoDeploys},
	}})
	h.setDeployRecord(engine.StagingDeployRecord{Effect: "bart-7-20261005t100000-abcd", Repo: "talkable/talkable", Number: 7, Head: prs[7].HeadSHA,
		Env: "bart", By: "auto", Step: "claim", Phase: "begin", State: "queued", Seq: 1, At: h.now.Add(-time.Minute)})
	out, _ := h.stagingRun(0, "talkable#7")
	actContains(t, out, "magnum leaves it to you: its merge adds 1 migration: db/migrate/20261105_add_coupons.rb",
		"magnum deploys the head here by itself", "deploy bart-7-20261005t100000-abcd: queued · by magnum · claim begin · 1m ago")
	if strings.Index(out, "magnum deploys the head") < strings.Index(out, "bart  an older head") {
		t.Errorf("bart's words are not under bart:\n%s", out)
	}
	raw, _ := h.stagingRun(0, "talkable#7", "--json")
	var got stagingJSON
	if err := json.Unmarshal([]byte(raw), &got); err != nil || len(got.Deploys) != 1 || got.Deploys[0].By != "auto" || got.Stagings[1].Auto != "deploys" {
		t.Fatalf("--json %+v (%v)\n%s", got, err, raw)
	}
}

// A deploy queued behind another PR's on its env has its record from the
// moment it is queued (the library's "queued: waiting for <env>" event,
// for every by): `magnum staging <pr>` prints it queued, --json carries it
// live, and the board reads the PR's head as deploying, its
// deploy-before-merge line left out, as it does once the deploy claims the
// env.
func TestADeployQueuedBehindAnotherPRsIsReadAsDeployingTheHead(t *testing.T) {
	h, prs := stagingHarness(t)
	h.d.Now = func() time.Time { return h.now }
	h.setDeployRecord(engine.StagingDeployRecord{Effect: "void-5-20261005t095000-abcd", Repo: "talkable/talkable", Number: 5, Head: prs[5].HeadSHA,
		Env: "void", By: "cli", Step: "merge", Phase: "begin", State: "running", Seq: 3, At: h.now.Add(-2 * time.Minute)})
	for _, by := range []string{"cli", "liaison", "factory", "auto"} {
		h.setDeployRecord(engine.StagingDeployRecord{Effect: "void-7-20261005t100000-abcd", Repo: "talkable/talkable", Number: 7, Head: prs[7].HeadSHA,
			Env: "void", By: by, Step: "claim", Phase: "begin", State: "queued", Why: "waiting for the env", Text: "queued: waiting for void",
			Seq: 1, At: h.now.Add(-time.Minute)})
		out, _ := h.stagingRun(0, "talkable#7")
		actContains(t, out, "deploy void-7-20261005t100000-abcd: queued")
		raw, _ := h.stagingRun(0, "talkable#7", "--json")
		var got stagingJSON
		if err := json.Unmarshal([]byte(raw), &got); err != nil || len(got.Deploys) != 1 || got.Deploys[0].State != "queued" || got.Deploys[0].By != by {
			t.Fatalf("by %s: --json %+v (%v)\n%s", by, got, err, raw)
		}
		rows, err := prsSource(h.st, h.d.Cfg, store.BoardFilter{}, []string{"zhuravel"}, h.d.Layout)(h.ctx)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(rows, func(r tui.PRBoardRow) bool { return r.Number == 7 })
		if i < 0 || !rows[i].Deploying || len(rows[i].StagingDeploys) != 1 || !rows[i].StagingDeploys[0].Live {
			t.Fatalf("by %s: the board's #7 %+v, want its head deploying", by, rows)
		}
	}
}
