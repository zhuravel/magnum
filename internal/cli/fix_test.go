package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

// fixAnswer is what the daemon answers a request that starts a loop.
const fixAnswer = "fixing talkable/talkable#5: claude-fix fixes the 2 findings of the review on abc1234 in review1, cycle 1 of 3; " +
	"`magnum abort talkable/talkable#5` stops it"

// setFixRow records the PR's fix loop as the daemon keeps it.
func (h *actHarness) setFixRow(pr store.PR, phase string, cycle int) {
	h.t.Helper()
	b, err := json.Marshal(engine.FixState{Cycle: cycle, Cap: 3, Phase: phase, Since: pr.HeadSHA, Head: pr.HeadSHA, By: "magnum fix",
		Report: "/state/reviews/talkable/talkable/5/abc1234/claude-fix.md", StartedAt: h.now, Role: "claude-fix"})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.st.SetKV(h.ctx, engine.KVPRFix(pr.ID), string(b)); err != nil {
		h.t.Fatal(err)
	}
}

// fixRunOf records the fixer's run of a cycle.
func (h *actHarness) fixRunOf(pr store.PR, round int, state string) store.Run {
	h.t.Helper()
	r, err := h.st.CreateRun(h.ctx, store.Run{PRID: pr.ID, Round: round, Role: "claude-fix", Kind: store.RunFix, TargetSHA: pr.HeadSHA, State: state})
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

// fixEvent appends an event of the loop's PR (talkable/talkable#5) at the harness clock.
func (h *actHarness) fixEvent(kind, msg string, data map[string]any) {
	h.t.Helper()
	subject := "pr:talkable/talkable#5"
	ev := store.Event{Level: "info", Subject: &subject, Kind: kind, Message: msg}
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			h.t.Fatal(err)
		}
		ev.Data = b
	}
	if _, err := h.st.AppendEvent(h.ctx, ev); err != nil {
		h.t.Fatal(err)
	}
}

// fixDaemon plays the daemon around a loop: the first poll answers the
// request and starts the loop (cycle 1, the fixer working), a few polls
// later the fixer has pushed and the re-review runs, and at step 7 end
// plays the loop's last moment.
func (h *actHarness) fixDaemon(pr store.PR, end func(h *actHarness)) {
	step := 0
	var run store.Run
	h.onSleep = func(h *actHarness) {
		step++
		switch step {
		case 1:
			h.completePending(store.RequestDone, fixAnswer)
			h.setFixRow(pr, engine.FixPhaseFixing, 1)
			run = h.fixRunOf(pr, 1, store.RunWorking)
		case 3:
			if err := h.st.TransitionRun(h.ctx, run.ID, nil, store.RunVerified, nil); err != nil {
				h.t.Errorf("verify the fix run: %v", err)
			}
			h.setFixRow(pr, engine.FixPhaseReviewing, 1)
			h.setPR(pr.ID, store.PRRereviewPending, nil)
		case 5:
			h.setPR(pr.ID, store.PRReviewing, nil)
		case 7:
			h.setPR(pr.ID, store.PRReviewed, nil)
			end(h)
		}
	}
}

// fixRunEnded records how the PR's latest fix run ended, as the settle does
// before the loop's row goes (finishFixRun): the run verified, with outcome
// "pushed", "replied" or "needs_you". It returns the run's id.
func (h *actHarness) fixRunEnded(pr store.PR, outcome string) string {
	h.t.Helper()
	runs, err := h.st.RunsByPR(h.ctx, pr.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	var id string
	for _, r := range runs {
		if r.Kind == store.RunFix {
			id = r.ID
		}
	}
	if id == "" {
		h.t.Fatal("the PR has no fix run")
	}
	if err := h.st.UpdateRun(h.ctx, id, func(u *store.RunUpdate) { u.Set("outcome", outcome) }); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// fixLoopGone is the loop's row going away, which is its end.
func (h *actHarness) fixLoopGone(pr store.PR) {
	h.t.Helper()
	if err := h.st.DeleteKV(h.ctx, engine.KVPRFix(pr.ID)); err != nil {
		h.t.Fatal(err)
	}
}

// factoryReport is the report of the factory's fixer of the shop PR.
const factoryReport = "/state/reviews/factory-fix/fix/1/c3c3c3c/fx-fixer.md"

// loopAt moves the shop PR's fix work to phase at cycle (of cap 3), as the
// factory daemon does.
func (fh *factoryHarness) loopAt(phase string, cycle int) { fh.f.work(trialRepo, 5, phase, cycle, nil) }

// factoryEvent appends an event of the shop PR's fix work to the factory's
// audit log, its key in front, at the registry's clock.
func (fh *factoryHarness) factoryEvent(kind, words string) {
	fh.t.Helper()
	if err := fh.f.reg.AppendEvent(fh.ctx, 0, kind, registry.PhaseInfo, shopRef+": "+words); err != nil {
		fh.t.Fatal(err)
	}
}

// loopEnded writes the shop PR's loop record as the factory's end writes it:
// its end, the attention it raised (why, of cause; none for ""), now, and
// what of the other reviewers' items its last fixer did not get.
func (fh *factoryHarness) loopEnded(ended, cause, why, othersUnread string) {
	fh.t.Helper()
	l := map[string]any{"started_at": time.Now().Add(-time.Hour), "by": "magnum fix", "ended": ended, "others_unread": othersUnread}
	if why != "" {
		l["attention"] = map[string]any{"why": why, "cause": cause, "at": time.Now()}
	}
	fh.f.file(trialRepo, 5, "loop.json", l)
}

// factoryLoop plays the factory daemon around a loop of the shop PR (pr):
// the first poll answers the fix and queues it (cycle 1 of 3), the next
// ones have its fixer work (atWork, when set, plays a moment then), the
// cycle's local review and its push run and magnum's re-review run on
// magnum's PR row, and at step 8 end plays the loop's last moment.
func (fh *factoryHarness) factoryLoop(pr store.PR, atWork, end func(fh *factoryHarness)) {
	fh.answerAll(registry.RequestDone, factoryFixAnswer)
	step := 0
	fh.magnum = func(h *actHarness) {
		switch step++; step {
		case 1:
			fh.loopAt(registry.PRWorkQueued, 1)
		case 2:
			fh.loopAt(registry.PRWorkFixing, 1)
			if atWork != nil {
				atWork(fh)
			}
		case 3:
			fh.loopAt(registry.PRWorkLocalReview, 1)
		case 4:
			fh.loopAt(registry.PRWorkPushing, 1)
		case 5:
			fh.loopAt(registry.PRWorkReviewing, 1)
			h.setPR(pr.ID, store.PRRereviewPending, nil)
		case 6:
			h.setPR(pr.ID, store.PRReviewing, nil)
		case 7:
			h.setPR(pr.ID, store.PRReviewed, nil)
		case 8:
			end(fh)
		}
	}
}

// fix asks y/N on a terminal before it hands the daemon the request (only y
// confirms), names the PR, and queues a request of kind fix for it; --yes
// and a script do not ask, and --json on a terminal needs --yes.
func TestFixAsksAndQueuesTheRequest(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, fixAnswer) }

	for _, in := range []string{"n\n", "\n", ""} {
		h.stdin(in)
		h.out.Reset()
		h.errb.Reset()
		if code := h.cmd("fix", "talkable#5"); code != 1 {
			t.Fatalf("exit %d after %q: %s", code, in, h.errb.String())
		}
		actContains(t, h.out.String(), "Fix the findings of talkable#5 as zhuravel? [y/N]")
		actContains(t, h.errb.String(), "nothing queued")
		if reqs := h.requests(); len(reqs) != 0 {
			t.Fatalf("queued without a y: %+v", reqs)
		}
	}

	h.stdin("y\n")
	h.out.Reset()
	if code := h.cmd("fix", "5"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	reqs := h.requests()
	if len(reqs) != 1 || reqs[0].Kind != engine.ReqFix {
		t.Fatalf("requests = %+v", reqs)
	}
	p := actDecode[engine.FixPayload](t, reqs[0].Payload)
	if p.Repo != "talkable/talkable" || p.Number != 5 || p.DryRun || p.Off || p.On {
		t.Fatalf("payload = %+v", p)
	}
	if h.kicks != 1 {
		t.Errorf("kicks = %d", h.kicks)
	}
	// The answer is the daemon's, as it came: it carries the refusals and the notes.
	actContains(t, h.out.String(), "talkable#5  Fix coupon export (@alice)", fixAnswer)

	// --yes skips the question on a terminal; so does a script.
	h.stdin("")
	h.out.Reset()
	if code := h.cmd("fix", "5", "--yes"); code != 0 || strings.Contains(h.out.String(), "[y/N]") {
		t.Fatalf("--yes: exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	h.d.StdinTTY = false
	if code := h.cmd("fix", "5"); code != 0 || strings.Contains(h.out.String(), "[y/N]") {
		t.Fatalf("script: exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	if n := len(h.requests()); n != 3 {
		t.Fatalf("requests = %d, want 3", n)
	}
}

// factoryFixAnswer is what the factory daemon answers a fix it queues.
const factoryFixAnswer = "queued a fix of magnum's review https://github.com/zhuravel/trial/pull/5#pullrequestreview-1 on zhuravel/trial#5 " +
	"at abc1234 (cycle 1 of 3): 0 of 2 fix loops at work"

// On a PR the factory fixes, fix asks the same y/N, naming the factory's
// fixer (fixer-app[bot], not magnum's), and only y sends the factory
// daemon's fix request (factory.ReqFix, the PR, cli), whose answer it
// prints; magnum's registry gets nothing. --yes and a script do not ask.
func TestFixOnAFactoryPRAsksAndQueuesTheFactorysRequest(t *testing.T) {
	fh := newFactoryHarness(t)
	withFactoryFixer(t, fh.d.Cfg)
	fh.ownPR(store.PRReviewed)
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true
	fh.answerAll(registry.RequestDone, factoryFixAnswer)
	for _, in := range []string{"n\n", ""} {
		fh.stdin(in)
		fh.out.Reset()
		if code := fh.cmd("fix", shopRef); code != 1 {
			t.Fatalf("exit %d after %q: %s", code, in, fh.errb.String())
		}
		actContains(t, fh.out.String(), "Fix the findings of zhuravel/trial#5 as fixer-app[bot]? [y/N]")
		actContains(t, fh.errb.String(), "nothing queued")
		if reqs := fh.freqs(); len(reqs) != 0 {
			t.Fatalf("queued without a y: %v", freqKinds(reqs))
		}
	}
	fh.stdin("y\n")
	fh.out.Reset()
	if code := fh.cmd("fix", shopRef); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	reqs := fh.freqs()
	if len(reqs) != 1 || reqs[0].Kind != factory.ReqFix {
		t.Fatalf("the factory's requests %v", freqKinds(reqs))
	}
	if p := actDecode[factory.FixPayload](t, reqs[0].Payload); p.Repo != trialRepo || p.Number != 5 || p.DryRun || p.Surface != "cli" {
		t.Fatalf("payload = %+v", p)
	}
	if fh.fkicks != 1 {
		t.Errorf("factory kicks = %d", fh.fkicks)
	}
	actContains(t, fh.out.String(), factoryFixAnswer)
	fh.stdin("")
	fh.d.StdinTTY = false
	fh.out.Reset()
	if code := fh.cmd("fix", shopRef); code != 0 || strings.Contains(fh.out.String(), "[y/N]") {
		t.Fatalf("script: exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	if n := len(fh.freqs()); n != 2 {
		t.Fatalf("the factory's requests = %d, want 2", n)
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// --json prints the request's outcome as one JSON document; on a terminal
// the question would land in it, so --json there needs --yes and asks and
// queues nothing without it.
func TestFixJSONOnATerminalNeedsYes(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, fixAnswer) }
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	h.stdin("y\n")
	if code := h.cmd("fix", "5", "--json"); code != 2 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.errb.String(), "--json needs --yes to apply", "nothing queued", "usage: magnum fix ")
	if reqs := h.requests(); len(reqs) != 0 || h.out.Len() != 0 {
		t.Fatalf("queued %+v, out %s", reqs, h.out.String())
	}

	if code := h.cmd("fix", "5", "--json", "--yes"); code != 0 {
		t.Fatalf("--json --yes: exit %d: %s", code, h.errb.String())
	}
	var doc fixJSON
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
	if doc.PR != "talkable#5" || doc.Request == nil || doc.Request.Kind != engine.ReqFix || doc.Request.Result != fixAnswer || doc.Error != "" {
		t.Fatalf("json = %+v", doc)
	}
}

// The daemon's refusal is the command's: its sentence on stderr, exit 1,
// and as JSON the error field.
func TestFixPrintsTheDaemonsRefusal(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestFailed, "nothing to fix: no review on abc1234") }
	if code := h.cmd("fix", "5"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, h.errb.String(), "magnum fix: nothing to fix: no review on abc1234")
	h.out.Reset()
	if code := h.cmd("fix", "5", "--json"); code != 1 {
		t.Fatalf("--json exit %d", code)
	}
	var doc fixJSON
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
	if doc.Error != "nothing to fix: no review on abc1234" || doc.Request == nil || doc.Request.State != store.RequestFailed {
		t.Fatalf("json = %+v", doc)
	}
}

// On a PR the factory fixes the factory daemon's refusal is the command's:
// its sentence on stderr, exit 1, and as JSON the error field with the
// factory's request (daemon "factory").
func TestFixOnAFactoryPRPrintsTheFactorysRefusal(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	const refusal = "zhuravel/trial#5: magnum's last review found nothing to fix, and no other reviewer waits for an answer"
	fh.answerAll(registry.RequestFailed, refusal)
	if code := fh.cmd("fix", shopRef); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, fh.errb.String(), "magnum fix: "+refusal)
	fh.out.Reset()
	if code := fh.cmd("fix", shopRef, "--json"); code != 1 {
		t.Fatalf("--json exit %d", code)
	}
	var doc fixJSON
	if err := json.Unmarshal(fh.out.Bytes(), &doc); err != nil {
		t.Fatalf("%v\n%s", err, fh.out.String())
	}
	if doc.Error != refusal || doc.Request == nil || doc.Request.State != registry.RequestFailed || doc.Request.Daemon != "factory" ||
		doc.Request.Kind != factory.ReqFix || doc.Request.DaemonPID != 4300 {
		t.Fatalf("json = %+v", doc)
	}
}

// A loop that starts must not start later, when nobody waits for it: with no
// daemon nothing is queued.
func TestFixWithoutADaemonQueuesNothing(t *testing.T) {
	h := newActHarness(t)
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	for _, args := range [][]string{{"5"}, {"5", "--off"}, {"5", "--on", "--yes"}} {
		h.errb.Reset()
		if code := h.cmd("fix", args...); code != 1 {
			t.Fatalf("fix %v: exit %d", args, code)
		}
		actContains(t, h.errb.String(), "talkable#5: nothing was queued: no daemon is running")
	}
	if reqs := h.requests(); len(reqs) != 0 {
		t.Fatalf("queued %+v", reqs)
	}
}

// On a PR the factory fixes a loop must not start later either: with no
// factory daemon running (as `magnum factory install` trusts it), a fix,
// its off and its on refuse, saying so, and nothing is queued in either
// registry, though magnum's daemon runs (ruling R1 of T7).
func TestFixOnAFactoryPRWithoutAFactoryDaemonQueuesNothing(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.fpid = 0
	for _, args := range [][]string{{shopRef}, {shopRef, "--off"}, {shopRef, "--on", "--yes"}} {
		fh.errb.Reset()
		if code := fh.cmd("fix", args...); code != 1 {
			t.Fatalf("fix %v: exit %d", args, code)
		}
		actContains(t, fh.errb.String(), "zhuravel/trial#5: the factory fixes this PR, and no factory daemon is running: nothing was queued "+
			"(`magnum factory install` loads it)")
	}
	if reqs, mreqs := fh.freqs(), fh.requests(); len(reqs) != 0 || len(mreqs) != 0 {
		t.Fatalf("queued %v in the factory's and %+v in magnum's", freqKinds(reqs), mreqs)
	}
}

// A review agent's shell cannot start a fix for the operator: the fixer
// pushes and replies as them.
func TestFixRefusesInAnAgentPane(t *testing.T) {
	for _, env := range []string{"MAGNUM_REPORT_DIR", "MAGNUM_PR_URL"} {
		t.Run(env, func(t *testing.T) {
			storetest.Serial(t)
			t.Setenv(env, "/x/reviews/talkable/talkable/5")
			h := newActHarness(t)
			h.pid = 4242
			h.seedPR("talkable/talkable", 5, store.PRReviewed)
			for _, args := range [][]string{{"5", "--yes"}, {"5", "--off", "--yes"}, {"5", "--dry-run"}} {
				h.errb.Reset()
				if code := h.cmd("fix", args...); code != 1 {
					t.Errorf("fix %v: exit %d, want 1: %s", args, code, h.errb.String())
				}
				actContains(t, h.errb.String(), "magnum fix: "+operatorOnlyRefusal)
			}
			if reqs := h.requests(); len(reqs) != 0 {
				t.Fatalf("queued %+v", reqs)
			}
		})
	}
}

// --dry-run prints the request and sends it with dry_run, so the daemon says
// what would happen; it asks nothing, even on a terminal, and changes nothing.
func TestFixDryRunPrintsTheRequest(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	h.stdin("") // a question would read nothing and decline
	dry := "dry run: would start fixing talkable/talkable#5: claude-fix fixes the 2 findings of the review on abc1234 in review1, " +
		"cycle 1 of 3, then a forced re-review of what it pushes"
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, dry) }

	if code := h.cmd("fix", "5", "--dry-run"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	reqs := h.requests()
	if len(reqs) != 1 || reqs[0].Kind != engine.ReqFix {
		t.Fatalf("requests = %+v", reqs)
	}
	if p := actDecode[engine.FixPayload](t, reqs[0].Payload); p.Repo != "talkable/talkable" || p.Number != 5 || !p.DryRun || p.Off || p.On {
		t.Fatalf("payload = %+v", p)
	}
	out := h.out.String()
	actContains(t, out, `dry run: the daemon is asked what would happen (request fix {"repo":"talkable/talkable","number":5,"dry_run":true})`, dry)
	if strings.Contains(out, "[y/N]") {
		t.Errorf("a dry run asked:\n%s", out)
	}

	h.out.Reset()
	if code := h.cmd("fix", "5", "--dry-run", "--json"); code != 0 {
		t.Fatalf("--json exit %d: %s", code, h.errb.String())
	}
	var doc fixJSON
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
	if !doc.DryRun || doc.Payload == nil || !doc.Payload.DryRun || doc.Request == nil || doc.Request.Result != dry {
		t.Fatalf("json = %+v", doc)
	}
}

// On a PR the factory fixes --dry-run prints the factory's request and
// sends it with DryRun, asking nothing; the factory's plan comes back as
// its words (never its JSON line), and --json gives the payload and the
// plan.
func TestFixDryRunOnAFactoryPRPrintsTheFactorysPlan(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true
	fh.stdin("")
	const plan = "would queue a fix of magnum's review https://github.com/zhuravel/trial/pull/5#pullrequestreview-1 on zhuravel/trial#5 at " +
		"abc1234 (cycle 1 of 3): 0 of 2 fix loops at work"
	fh.answerAll(registry.RequestDone, planResult(t, factory.ReqFix, factory.FixAsked{Head: "abc1234def5678", At: fh.now}, plan))
	if code := fh.cmd("fix", shopRef, "--dry-run"); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	reqs := fh.freqs()
	if len(reqs) != 1 || reqs[0].Kind != factory.ReqFix {
		t.Fatalf("the factory's requests %v", freqKinds(reqs))
	}
	if p := actDecode[factory.FixPayload](t, reqs[0].Payload); p.Repo != trialRepo || p.Number != 5 || !p.DryRun {
		t.Fatalf("payload = %+v", p)
	}
	out := fh.out.String()
	actContains(t, out, `dry run: the factory daemon is asked what would happen (request fix {"Repo":"zhuravel/trial","Number":5,"DryRun":true,`+
		`"Surface":"cli"}); nothing is changed`, plan)
	if strings.Contains(out, "[y/N]") || strings.Contains(out, `{"ref"`) {
		t.Errorf("a dry run asked, or printed the plan's JSON line:\n%s", out)
	}
	fh.out.Reset()
	if code := fh.cmd("fix", shopRef, "--dry-run", "--json"); code != 0 {
		t.Fatalf("--json exit %d: %s", code, fh.errb.String())
	}
	var doc fixJSON
	if err := json.Unmarshal(fh.out.Bytes(), &doc); err != nil {
		t.Fatalf("%v\n%s", err, fh.out.String())
	}
	if !doc.DryRun || doc.FactoryPayload == nil || doc.FactoryPlan == nil || doc.FactoryPlan.Text != plan || doc.Request == nil ||
		doc.Request.Result != plan || doc.Payload != nil {
		t.Fatalf("json = %+v", doc)
	}
}

// A pinned PR (magnum open, magnum pin) is unpinned by the fix, as by a
// review: the command says so before it asks or sends anything.
func TestFixSaysItUnpinsAPinnedPR(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("pinned", true) }); err != nil {
		t.Fatal(err)
	}
	h.onSleep = func(h *actHarness) {
		h.completePending(store.RequestDone, "dry run: would start fixing talkable/talkable#5")
	}
	if code := h.cmd("fix", "5", "--dry-run"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "talkable#5 is pinned: this fix unpins it")
}

// On a PR the factory fixes a pinned PR stays pinned: the factory's fix
// works in a checkout of its own and unpins no slot of magnum's, so the
// command says nothing of unpinning (the negative twin of
// TestFixSaysItUnpinsAPinnedPR).
func TestFixOnAFactoryPRSaysNothingOfUnpinning(t *testing.T) {
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRReviewed)
	if err := fh.st.UpdatePR(fh.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("pinned", true) }); err != nil {
		t.Fatal(err)
	}
	fh.answerAll(registry.RequestDone, factoryFixAnswer)
	if code := fh.cmd("fix", shopRef, "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	if out := fh.out.String() + fh.errb.String(); strings.Contains(out, "unpins") {
		t.Errorf("a factory's fix said it unpins the PR:\n%s", out)
	}
}

// --off and --on ask their own y/N, send the payload's Off or On, and exclude
// --wait (they start no loop to follow) and each other; --off's question
// says that a loop at work still finishes its cycle and pushes, and names
// the abort that stops it now.
func TestFixOffAndOnQueueTheirRequests(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	h.onSleep = func(h *actHarness) {
		h.completePending(store.RequestDone, "fix is off for PR #5: autofix leaves it to you; `magnum fix --on` lifts it")
	}

	h.stdin("n\n")
	if code := h.cmd("fix", "5", "--off"); code != 1 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "Leave the findings of talkable#5 to you (no autofix; a fix loop at work still finishes its cycle and pushes: `magnum abort` stops it now)? [y/N]")
	actContains(t, h.errb.String(), "nothing changed")
	h.stdin("\n")
	h.out.Reset()
	if code := h.cmd("fix", "5", "--on"); code != 1 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "Autofix talkable#5 again? [y/N]")
	if reqs := h.requests(); len(reqs) != 0 {
		t.Fatalf("queued without a y: %+v", reqs)
	}

	h.stdin("y\ny\n")
	h.out.Reset()
	if code := h.cmd("fix", "5", "--off"); code != 0 {
		t.Fatalf("--off exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "fix is off for PR #5")
	if code := h.cmd("fix", "5", "--on"); code != 0 {
		t.Fatalf("--on exit %d: %s", code, h.errb.String())
	}
	reqs := h.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %+v", reqs)
	}
	off, on := actDecode[engine.FixPayload](t, reqs[0].Payload), actDecode[engine.FixPayload](t, reqs[1].Payload)
	if !off.Off || off.On || off.Number != 5 || on.Off || !on.On || on.Number != 5 {
		t.Fatalf("payloads %+v / %+v", off, on)
	}

	// --yes and a dry run are as for the loop; --off with --dry-run asks nothing.
	h.stdin("")
	h.d.StdinTTY = false
	if code := h.cmd("fix", "5", "--off", "--dry-run"); code != 0 {
		t.Fatalf("--off --dry-run exit %d: %s", code, h.errb.String())
	}
	if p := actDecode[engine.FixPayload](t, h.requests()[2].Payload); !p.Off || !p.DryRun {
		t.Fatalf("payload %+v", p)
	}

	n := len(h.requests())
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"5", "--off", "--wait"}, "--off and --on start no loop, so there is nothing for --wait to follow"},
		{[]string{"5", "--on", "--wait"}, "--off and --on start no loop, so there is nothing for --wait to follow"},
		{[]string{"5", "--off", "--on"}, "--off and --on exclude each other"},
	} {
		h.errb.Reset()
		if code := h.cmd("fix", tc.args...); code != 2 {
			t.Errorf("fix %v: exit %d, want 2", tc.args, code)
		}
		actContains(t, h.errb.String(), "magnum fix: "+tc.want, "usage: magnum fix ")
	}
	if got := len(h.requests()); got != n {
		t.Errorf("a usage error queued %d requests", got-n)
	}
}

// On a PR the factory fixes, --off and --on ask the same y/N and send the
// factory's switches (ReqFixOff, ReqFixOn), and their dry runs the
// factory's dry runs (FixSwitchPayload.DryRun), asking nothing.
func TestFixOffAndOnOnAFactoryPRQueueTheFactorysSwitches(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true
	fh.answer = func(q registry.Request) (string, string) {
		if dryRun(t, q) {
			return registry.RequestDone, "dry run: would switch fix off for " + shopRef
		}
		return registry.RequestDone, "the factory no longer fixes " + shopRef
	}
	fh.stdin("n\n")
	if code := fh.cmd("fix", shopRef, "--off"); code != 1 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), "Leave the findings of zhuravel/trial#5 to you (no autofix; a fix loop at work still finishes its cycle and pushes: `magnum abort` stops it now)? [y/N]")
	actContains(t, fh.errb.String(), "nothing changed")
	fh.stdin("\n")
	if code := fh.cmd("fix", shopRef, "--on"); code != 1 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), "Autofix zhuravel/trial#5 again? [y/N]")
	if reqs := fh.freqs(); len(reqs) != 0 {
		t.Fatalf("queued without a y: %v", freqKinds(reqs))
	}
	fh.stdin("y\ny\n")
	fh.out.Reset()
	if code := fh.cmd("fix", shopRef, "--off"); code != 0 {
		t.Fatalf("--off exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), "the factory no longer fixes "+shopRef)
	if code := fh.cmd("fix", shopRef, "--on"); code != 0 {
		t.Fatalf("--on exit %d: %s", code, fh.errb.String())
	}
	fh.stdin("")
	fh.d.StdinTTY = false
	fh.out.Reset()
	if code := fh.cmd("fix", shopRef, "--off", "--dry-run"); code != 0 {
		t.Fatalf("--off --dry-run exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), "dry run: would switch fix off for "+shopRef)
	reqs := fh.freqs()
	if got := strings.Join(freqKinds(reqs), ","); got != "fix_off,fix_on,fix_off" {
		t.Fatalf("the factory's requests %s, want off, on and off's dry run", got)
	}
	for i, dry := range []bool{false, false, true} {
		if p := actDecode[factory.FixSwitchPayload](t, reqs[i].Payload); p.DryRun != dry || p.Number != 5 || p.Repo != trialRepo {
			t.Errorf("request %d: payload %+v", i, p)
		}
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// --done says you did what a fix loop left you: it shows the attention you
// mark done, asks its own y/N (only y confirms), sends the payload's Done
// with that attention as Seen (the daemon refuses a PR whose attention
// changed since), follows nothing, and goes alone: with --off, --on or
// --wait it is a usage error that queues nothing.
func TestFixDoneShowsAsksAndSendsTheAttentionYouSaw(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	pr := h.seedPR("talkable/talkable", 5, store.PRNeedsAttention)
	const msg = "fix: 1 finding needs your call (5808905525 description): /state/reviews/talkable/talkable/5/abc1234def56/claude-fix.md"
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("last_error", msg) }); err != nil {
		t.Fatal(err)
	}
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	const answer = "PR #5 is back to reviewed at abc1234: you did what the fixer left; no review runs"
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, answer) }

	h.stdin("n\n")
	if code := h.cmd("fix", "5", "--done"); code != 1 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "  needs you: "+msg, "Mark what the fixer left on talkable#5 done (back to reviewed, no review)? [y/N]")
	actContains(t, h.errb.String(), "nothing changed")
	if reqs := h.requests(); len(reqs) != 0 {
		t.Fatalf("queued without a y: %+v", reqs)
	}

	h.stdin("y\n")
	h.out.Reset()
	if code := h.cmd("fix", "5", "--done"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), answer)
	reqs := h.requests()
	if len(reqs) != 1 || reqs[0].Kind != engine.ReqFix {
		t.Fatalf("requests = %+v", reqs)
	}
	if p := actDecode[engine.FixPayload](t, reqs[0].Payload); !p.Done || p.Seen != msg || p.Off || p.On || p.DryRun || p.Number != 5 {
		t.Fatalf("payload = %+v", p)
	}

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"5", "--done", "--off"}, "--done goes alone, without --off or --on"},
		{[]string{"5", "--done", "--on"}, "--done goes alone, without --off or --on"},
		{[]string{"5", "--done", "--wait"}, "--done starts no loop, so there is nothing for --wait to follow"},
	} {
		h.errb.Reset()
		if code := h.cmd("fix", tc.args...); code != 2 {
			t.Errorf("fix %v: exit %d, want 2", tc.args, code)
		}
		actContains(t, h.errb.String(), "magnum fix: "+tc.want, "usage: magnum fix ")
	}
	if got := len(h.requests()); got != 1 {
		t.Errorf("a usage error queued %d requests", got-1)
	}
}

// On a PR the factory fixes, --done on the attention the factory's loop
// raised shows that attention and asks the same y/N, and only y sends the
// factory's ReqFixDone, Seen the attention as magnum stores it; its dry run
// sends the factory's dry run (FixDonePayload.DryRun), asking nothing.
func TestFixDoneOnAFactoryPRShowsAsksAndSendsTheAttentionYouSaw(t *testing.T) {
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRNeedsAttention)
	const msg = "fix: 1 finding needs your call (5808905525 description): /state/reviews/factory-fix/fix/1/c3c3c3c/fx-fixer.md"
	fh.setPR(pr.ID, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", msg) })
	fh.f.work(trialRepo, 5, registry.PRWorkHeld, 1, nil)
	fh.loopRecord(msg)
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true
	const answer = "the factory lifted the attention of zhuravel/trial#5: you did what the fixer left"
	fh.answer = func(q registry.Request) (string, string) {
		if dryRun(t, q) {
			return registry.RequestDone, "dry run: would have magnum lift the attention of " + shopRef
		}
		return registry.RequestDone, answer
	}
	fh.stdin("n\n")
	if code := fh.cmd("fix", shopRef, "--done"); code != 1 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), "  needs you: "+msg, "Mark what the fixer left on zhuravel/trial#5 done (back to reviewed, no review)? [y/N]")
	actContains(t, fh.errb.String(), "nothing changed")
	if reqs := fh.freqs(); len(reqs) != 0 {
		t.Fatalf("queued without a y: %v", freqKinds(reqs))
	}
	fh.stdin("y\n")
	fh.out.Reset()
	if code := fh.cmd("fix", shopRef, "--done"); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), answer)
	fh.out.Reset()
	if code := fh.cmd("fix", shopRef, "--done", "--dry-run"); code != 0 {
		t.Fatalf("--dry-run exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), "dry run: would have magnum lift the attention of "+shopRef)
	reqs := fh.freqs()
	if got := strings.Join(freqKinds(reqs), ","); got != "fix_done,fix_done" {
		t.Fatalf("the factory's requests %s, want the done and its dry run", got)
	}
	for i, dry := range []bool{false, true} {
		if p := actDecode[factory.FixDonePayload](t, reqs[i].Payload); p.Seen != msg || p.DryRun != dry || p.Number != 5 {
			t.Errorf("request %d: payload %+v", i, p)
		}
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// --decide <thread>="<text>" (repeatable) shows each reply it would post
// as you, asks its own y/N (only y confirms; --yes does not ask), and sends
// the replies as the payload's Decide, the thread given by its id or its
// link; the text keeps its commas and equals signs. It goes without --done,
// --off and --on, and a malformed value is a usage error: none queues
// anything.
func TestFixDecideShowsAsksAndSendsYourReplies(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRNeedsAttention)
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	const answer = "fixing talkable/talkable#5: claude-fix answers ...; replied in 2 threads as zhuravel"
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, answer) }
	args := []string{"5", "--decide", "4322458360=Keep stderr, fix the drop: a=b", "--decide",
		"https://github.com/talkable/talkable/pull/5#discussion_r4322458400=Won't fix."}

	h.stdin("n\n")
	if code := h.cmd("fix", args...); code != 1 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "  reply in thread 4322458360: Keep stderr, fix the drop: a=b", "  reply in thread 4322458400: Won't fix.",
		"Post these 2 replies as you in talkable#5 and fix it? [y/N]")
	actContains(t, h.errb.String(), "nothing queued")
	if reqs := h.requests(); len(reqs) != 0 {
		t.Fatalf("queued without a y: %+v", reqs)
	}

	h.stdin("y\n")
	h.out.Reset()
	if code := h.cmd("fix", args...); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), answer)
	reqs := h.requests()
	if len(reqs) != 1 || reqs[0].Kind != engine.ReqFix {
		t.Fatalf("requests = %+v", reqs)
	}
	want := []engine.FixDecision{{Thread: 4322458360, Text: "Keep stderr, fix the drop: a=b"}, {Thread: 4322458400, Text: "Won't fix."}}
	if p := actDecode[engine.FixPayload](t, reqs[0].Payload); !slices.Equal(p.Decide, want) || p.Done || p.Off || p.On || p.Number != 5 {
		t.Fatalf("payload = %+v", p)
	}

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"5", "--decide", "4322458360=Keep it.", "--done"}, "--decide goes without --done, --off and --on"},
		{[]string{"5", "--decide", "4322458360=Keep it.", "--off"}, "--decide goes without --done, --off and --on"},
		{[]string{"5", "--decide", "Keep it."}, `--decide takes <thread id or link>="<your reply>", not "Keep it."`},
		{[]string{"5", "--decide", "abc=Keep it."}, `--decide takes <thread id or link>="<your reply>", not "abc=Keep it."`},
		{[]string{"5", "--decide", "4322458360=  "}, "--decide 4322458360: the reply is empty"},
	} {
		h.errb.Reset()
		if code := h.cmd("fix", tc.args...); code != 2 {
			t.Errorf("fix %v: exit %d, want 2", tc.args, code)
		}
		actContains(t, h.errb.String(), "magnum fix: "+tc.want, "usage: magnum fix ")
	}
	if got := len(h.requests()); got != 1 {
		t.Errorf("a usage error queued %d requests", got-1)
	}
}

// On a PR the factory fixes, --decide shows each reply and asks the same
// y/N after the factory's plan of the decide (a dry run, which posts
// nothing), and only y sends the factory's ReqFixDecide: magnum's
// {Thread, Text} as the factory's {Thread, Reply}, bound to the plan's
// threads and head (Asked, naming the PR and the kind as the plan does).
// --yes asks nothing and binds nothing; a refused plan sends nothing.
func TestFixDecideOnAFactoryPRBindsTheYToTheFactorysPlan(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRNeedsAttention)
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true
	asked := factory.FixAsked{Head: "abc1234def5678", Threads: []int64{4322458360, 4322458400}, At: fh.now}
	const answer = "replied in 2 threads as zhuravel; queued a fix of zhuravel/trial#5"
	fh.answer = func(q registry.Request) (string, string) {
		if dryRun(t, q) {
			return registry.RequestDone, planResult(t, factory.ReqFixDecide, asked, "would reply in 2 threads as zhuravel, then queue a fix")
		}
		return registry.RequestDone, answer
	}
	args := []string{shopRef, "--decide", "4322458360=Keep stderr, fix the drop: a=b", "--decide",
		"https://github.com/zhuravel/trial/pull/5#discussion_r4322458400=Won't fix."}
	fh.stdin("n\n")
	if code := fh.cmd("fix", args...); code != 1 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), "  reply in thread 4322458360: Keep stderr, fix the drop: a=b", "  reply in thread 4322458400: Won't fix.",
		"Post these 2 replies as you in zhuravel/trial#5 and fix it? [y/N]")
	if reqs := fh.freqs(); len(reqs) != 1 || !dryRun(t, reqs[0]) {
		t.Fatalf("the factory's requests %+v, want the plan alone", reqs)
	}
	fh.stdin("y\n")
	fh.out.Reset()
	if code := fh.cmd("fix", args...); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), answer)
	reqs := fh.freqs()
	if len(reqs) != 3 || reqs[2].Kind != factory.ReqFixDecide || dryRun(t, reqs[2]) {
		t.Fatalf("the factory's requests %v, want a plan and the decide more", freqKinds(reqs))
	}
	want := []factory.FixDecision{{Thread: 4322458360, Reply: "Keep stderr, fix the drop: a=b"}, {Thread: 4322458400, Reply: "Won't fix."}}
	p := actDecode[factory.FixDecidePayload](t, reqs[2].Payload)
	if !slices.Equal(p.Decide, want) || p.Asked == nil || p.Asked.Ref != shopRef || p.Asked.Kind != factory.ReqFixDecide ||
		!slices.Equal(p.Asked.Threads, asked.Threads) || p.Asked.Head != asked.Head {
		t.Fatalf("the decide's payload %+v (asked %+v), want the replies bound to the plan", p, p.Asked)
	}
	if code := fh.cmd("fix", append(args, "--yes")...); code != 0 {
		t.Fatalf("--yes exit %d: %s", code, fh.errb.String())
	}
	if reqs := fh.freqs(); len(reqs) != 4 || actDecode[factory.FixDecidePayload](t, reqs[3].Payload).Asked != nil {
		t.Fatalf("--yes sent %v, want the decide alone, bound to nothing", freqKinds(reqs))
	}
	fh.answerAll(registry.RequestFailed, "zhuravel/trial#5: the fixer made no call in thread 4322458360; nothing was posted")
	fh.stdin("y\n")
	fh.errb.Reset()
	if code := fh.cmd("fix", args...); code != 1 {
		t.Fatalf("a refused plan: exit %d", code)
	}
	actContains(t, fh.errb.String(), "the fixer made no call in thread 4322458360; nothing was posted")
	if n := len(fh.freqs()); n != 5 {
		t.Errorf("the factory's requests = %d, want the refused plan alone more", n)
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// A PR argument is required, and only one.
func TestFixNeedsOnePR(t *testing.T) {
	h := newActHarness(t)
	for _, tc := range []struct {
		args []string
		want string
	}{{nil, "which PR?"}, {[]string{"5", "6"}, "one PR at a time"}} {
		h.errb.Reset()
		if code := h.cmd("fix", tc.args...); code != 2 {
			t.Errorf("fix %v: exit %d, want 2", tc.args, code)
		}
		actContains(t, h.errb.String(), "magnum fix: "+tc.want, "usage: magnum fix <")
	}
}

// --wait follows the loop the request started until its row is gone, printing
// the PR's states and the fixer's and the re-review's runs, and then says how
// the loop ended. A clean end exits 0 and counts the cycles from the event.
func TestFixWaitFollowsToTheLoopsEnd(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	// An earlier loop's end must not be taken for this one's.
	h.now = h.now.Add(-time.Hour)
	h.fixEvent("fix.failed", "fix run failed: an earlier loop", nil)
	h.now = h.now.Add(time.Hour)
	h.fixDaemon(pr, func(h *actHarness) {
		h.fixLoopGone(pr)
		h.fixEvent("fix.pushed", "claude-fix pushed 1 commit", map[string]any{"cycle": 1})
		h.fixEvent("fix.replied", "claude-fix replied in 2 threads", map[string]any{"cycle": 1})
		h.fixEvent("fix.done", "the fix loop ends clean after 2 fix cycles: the re-review of def5678 found nothing", map[string]any{"cycle": 2, "cap": 3})
	})
	if code := h.cmd("fix", "5", "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	out := h.out.String()
	actContains(t, out, fixAnswer, "state reviewed", "claude-fix fix round 1: working", "claude-fix fix round 1: verified",
		"reviewed → rereview_pending", "rereview_pending → reviewing", "reviewing → reviewed", "talkable#5: clean after 2 fix cycles")
	if strings.Contains(out, "an earlier loop") || strings.Contains(h.errb.String(), "an earlier loop") {
		t.Errorf("an earlier loop's end was read:\n%s%s", out, h.errb.String())
	}
}

// The twin for a PR the factory fixes: --wait follows the factory's loop
// from the factory's records until its work rests with an end after it,
// printing where the loop is in the factory's words ("fx-fixer fix cycle
// 1 of 3: local review") and magnum's PR states (its re-review is magnum's
// round), then says how the loop ended in magnum's words: a clean end exits
// 0 and counts the loop's cycles. An end of an earlier loop, written before
// the request, is not this one's, and magnum's loop row and fix events of
// the PR, from before the flip, are never read.
func TestFixWaitOnAFactoryPRFollowsToTheLoopsEnd(t *testing.T) {
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRReviewed)
	fh.loopAt(registry.PRWorkIdle, 1)
	fh.factoryEvent("fix.done", "the fix loop ends clean after 1 fix cycle: an earlier loop")
	fh.setFixRow(pr, engine.FixPhaseFixing, 1)
	subject := "pr:" + shopRef
	if _, err := fh.st.AppendEvent(fh.ctx, store.Event{Level: "info", Subject: &subject, Kind: "fix.done",
		Message: "the fix loop ends clean after 9 fix cycles: magnum's from before the flip"}); err != nil {
		t.Fatal(err)
	}
	fh.factoryLoop(pr, nil, func(fh *factoryHarness) {
		fh.loopAt(registry.PRWorkIdle, 2)
		fh.loopEnded("done", "", "", "")
		fh.factoryEvent("fix.done", "the fix loop ends clean after 2 fix cycles: the re-review of b2b2b2b found nothing")
	})
	if code := fh.cmd("fix", shopRef, "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	out := fh.out.String()
	actContains(t, out, factoryFixAnswer, "state reviewed", "fx-fixer fix cycle 1 of 3: in line", "fx-fixer fix cycle 1 of 3: fixing",
		"fx-fixer fix cycle 1 of 3: local review", "fx-fixer fix cycle 1 of 3: pushing", "fx-fixer fix cycle 1 of 3: magnum's re-review",
		"reviewed → rereview_pending", "rereview_pending → reviewing", "reviewing → reviewed", "zhuravel/trial#5: clean after 2 fix cycles")
	all := out + fh.errb.String()
	if strings.Contains(all, "an earlier loop") || strings.Contains(all, "9 fix cycles") || strings.Contains(all, "claude-fix") {
		t.Errorf("an earlier loop's end or magnum's records were read:\n%s", all)
	}
}

// Amendment N6 of T7d: the follower reads the factory's events by an id
// cursor, the newest before its request went out, and each poll reads only
// those after the last it read: the work's events from before the request
// are never read, and no poll reads one twice.
func TestFixWaitOnAFactoryPRReadsTheWorksEventsAfterItsRequestOnce(t *testing.T) {
	storetest.Serial(t) // swaps readFactoryEvents
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRReviewed)
	for range 3 {
		fh.factoryEvent("fix.waits", "the fix waits for a free loop: an earlier loop's")
	}
	var reads []int64
	seen := map[int64]int{}
	prev := readFactoryEvents
	readFactoryEvents = func(ctx context.Context, l paths.Layout, p factoryread.PR, after int64) ([]factoryread.FixEvent, error) {
		evs, err := prev(ctx, l, p, after)
		reads = append(reads, after)
		for _, ev := range evs {
			seen[ev.ID]++
		}
		return evs, err
	}
	t.Cleanup(func() { readFactoryEvents = prev })
	fh.factoryLoop(pr, func(fh *factoryHarness) {
		fh.factoryEvent("fix.waits", "the fix waits out its fixer's pause: claude is paused until 13:00")
	}, func(fh *factoryHarness) {
		fh.loopAt(registry.PRWorkIdle, 1)
		fh.factoryEvent("fix.done", "the fix loop ends clean after 1 fix cycle: the re-review of b2b2b2b found nothing")
	})
	if code := fh.cmd("fix", shopRef, "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	actContains(t, fh.out.String(), "waiting: the fix waits out its fixer's pause: claude is paused until 13:00", "zhuravel/trial#5: clean after 1 fix cycle")
	if len(reads) == 0 || reads[0] != 3 {
		t.Fatalf("the reads started after %v, want after event 3, the newest before the request", reads)
	}
	for id, n := range seen {
		if id <= 3 || n > 1 {
			t.Errorf("event %d was read %d times; want only the events after the request, each once", id, n)
		}
	}
	if strings.Contains(fh.out.String(), "an earlier loop's") {
		t.Errorf("an event from before the request was said:\n%s", fh.out.String())
	}
}

// A loop whose last fixer did not get the other reviewers' items ends clean
// for magnum's findings only, and --wait says so with what reads them again
// (talkable#12054 ended "clean" with a colleague's thread never read).
func TestFixWaitSaysACleanLoopDidNotReadTheOtherReviewers(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.fixDaemon(pr, func(h *actHarness) {
		h.fixLoopGone(pr)
		h.fixEvent("fix.pushed", "claude-fix pushed 1 commit", map[string]any{"cycle": 1})
		h.fixEvent("fix.done", "the fix loop ends clean after 1 fix cycle: the re-review of def5678 found nothing", map[string]any{"cycle": 1, "others_unread": "not read (HTTP 502)"})
	})
	if code := h.cmd("fix", "5", "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String()+h.errb.String(), "talkable#5: clean after 1 fix cycle for magnum's findings; the other reviewers' threads and comments "+
		"were not read (HTTP 502): `magnum fix talkable/talkable#5` reads them again")
}

// The twin for a PR the factory fixes: what its loop's last fixer did not
// get of the other reviewers' items is in its loop record, and the clean
// end says it in magnum's words.
func TestFixWaitOnAFactoryPRSaysACleanLoopDidNotReadTheOtherReviewers(t *testing.T) {
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRReviewed)
	fh.factoryLoop(pr, nil, func(fh *factoryHarness) {
		fh.loopAt(registry.PRWorkIdle, 1)
		fh.loopEnded("done", "", "", "not read (HTTP 502)")
		fh.factoryEvent("fix.done", "the fix loop ends clean after 1 fix cycle: the re-review of b2b2b2b found nothing; the other reviewers' "+
			"threads and comments were not read (HTTP 502): `magnum fix zhuravel/trial#5` reads them again")
	})
	if code := fh.cmd("fix", shopRef, "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String()+fh.errb.String(), "zhuravel/trial#5: clean after 1 fix cycle for magnum's findings; the other reviewers' "+
		"threads and comments were not read (HTTP 502): `magnum fix zhuravel/trial#5` reads them again")
}

// How a loop ended is read from the registry once its row is gone: the latest
// end event of the loop, with the PR's attention. Clean and nothing pushed
// exit 0; everything else exits 1 with the sentence the daemon recorded.
func TestFixWaitSaysHowTheLoopEnded(t *testing.T) {
	report := "/state/reviews/talkable/talkable/5/abc1234/claude-fix.md"
	needsAttention := func(h *actHarness, pr store.PR, msg string) {
		h.setPR(pr.ID, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", msg) })
		if err := h.st.SetKV(h.ctx, engine.KVPRAttention(pr.ID), "fix"); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		end  func(h *actHarness, pr store.PR)
		code int
		out  []string // on stdout
		err  []string // on stderr
		// stale seeds the end event of an earlier loop, an hour before the request.
		stale bool
	}{
		{name: "clean", code: 0, out: []string{"talkable#5: clean after 3 fix cycles"}, end: func(h *actHarness, pr store.PR) {
			h.fixEvent("fix.done", "the fix loop ends clean after 3 fix cycles: the re-review of def5678 found nothing", map[string]any{"cycle": 3, "cap": 3})
		}},
		{name: "a clean end whose event carries no cycle", code: 0, out: []string{"talkable#5: clean"}, end: func(h *actHarness, pr store.PR) {
			h.fixEvent("fix.done", "the fix loop ends clean", nil)
		}},
		{name: "pushed nothing", code: 0, out: []string{"talkable#5: pushed nothing: claude-fix replied in 2 threads"}, end: func(h *actHarness, pr store.PR) {
			run := h.fixRunEnded(pr, "replied")
			h.fixEvent("fix.replied", "claude-fix replied in 2 threads", map[string]any{"cycle": 1, "run": run})
		}},
		// settle records fix.replied, then the run's outcome, then the row goes, then fix.needs_you:
		// a loop whose fixer left findings to the author is no success while that last event is missing.
		{name: "replies and findings left to the author, the needs-you event not written yet", code: 1,
			err: []string{"talkable#5: the fix loop is gone, but magnum recorded no end for it"}, end: func(h *actHarness, pr store.PR) {
				run := h.fixRunEnded(pr, "needs_you")
				h.fixEvent("fix.replied", "claude-fix replied in 2 threads", map[string]any{"cycle": 1, "run": run})
			}},
		{name: "replies of a run that recorded no outcome are no success", code: 1,
			err: []string{"talkable#5: the fix loop is gone, but magnum recorded no end for it"}, end: func(h *actHarness, pr store.PR) {
				run := h.fixRunEnded(pr, "")
				h.fixEvent("fix.replied", "claude-fix replied in 2 threads", map[string]any{"cycle": 1, "run": run})
			}},
		{name: "replies that name no run are no success", code: 1,
			err: []string{"talkable#5: the fix loop is gone, but magnum recorded no end for it"}, end: func(h *actHarness, pr store.PR) {
				h.fixRunEnded(pr, "replied")
				h.fixEvent("fix.replied", "claude-fix replied in 2 threads", map[string]any{"cycle": 1})
			}},
		{name: "the fixer left findings to the author", code: 1,
			err: []string{"talkable#5: needs you: 2 findings need your call (2101 P1 app/models/offer.rb:42): " + report, "fix: read claude-fix's report " + report}, end: func(h *actHarness, pr store.PR) {
				msg := "fix: 2 findings need your call (2101 P1 app/models/offer.rb:42): " + report
				h.fixEvent("fix.needs_you", msg, map[string]any{"cycle": 1})
				needsAttention(h, pr, msg)
			}},
		// A call per finding: the counts on the end's line, then each call and the report on a line of its own.
		{name: "the fixer said what each finding left to the author asks", code: 1,
			err: []string{"talkable#5: needs you: reply in 1 thread\nfix: reply fixed in b2b2b2b in another reviewer's thread: " +
				"https://github.com/talkable/talkable/pull/5#discussion_r2101\n     details: " + report + "\n"},
			end: func(h *actHarness, pr store.PR) {
				msg := "fix: " + attention.FixCallsText([]attention.FixCall{
					attention.FixedCall("2101", "https://github.com/talkable/talkable/pull/5#discussion_r2101", "b2b2b2b", false)}, "", report)
				h.fixEvent("fix.needs_you", msg, map[string]any{"cycle": 1})
				needsAttention(h, pr, msg)
			}},
		{name: "the cap", code: 1, err: []string{"talkable#5: needs you: 3 fix cycles, 2 findings left: " + report}, end: func(h *actHarness, pr store.PR) {
			msg := "3 fix cycles, 2 findings left: " + report
			h.fixEvent("fix.capped", msg, map[string]any{"cycle": 3})
			needsAttention(h, pr, msg)
		}},
		{name: "a failed run", code: 1, err: []string{"talkable#5: ended: fix run failed: claude-fix wrote no report at " + report}, end: func(h *actHarness, pr store.PR) {
			msg := "fix run failed: claude-fix wrote no report at " + report
			h.fixEvent("fix.failed", msg, map[string]any{"cycle": 1})
			needsAttention(h, pr, msg)
		}},
		{name: "a re-review that did not post", code: 1, err: []string{"talkable#5: ended: the re-review did not post (error)"}, end: func(h *actHarness, pr store.PR) {
			h.fixEvent("fix.failed", "fix loop ended: the re-review did not post (error)", map[string]any{"cycle": 1})
		}},
		{name: "a PR that closed", code: 1, err: []string{"talkable#5: ended: the PR is closed on GitHub"}, end: func(h *actHarness, pr store.PR) {
			h.fixEvent("fix.ended", "the fix loop ends: the PR is closed on GitHub", map[string]any{"cycle": 1})
		}},
		{name: "an abort", code: 1, err: []string{"talkable#5: aborted"}, end: func(h *actHarness, pr store.PR) {
			h.fixEvent("fix.stopped", "fix loop ended (cycle 1 of 3, reviewing) by magnum abort", map[string]any{"by": "magnum abort"})
		}},
		{name: "a pushed cycle's replies are not an end", code: 1,
			err: []string{"talkable#5: the fix loop is gone, but magnum recorded no end for it (`magnum logs pr:talkable#5` has its events)"},
			end: func(h *actHarness, pr store.PR) {
				h.fixEvent("fix.pushed", "claude-fix pushed 1 commit", map[string]any{"cycle": 1})
				h.fixEvent("fix.replied", "claude-fix replied in 2 threads", map[string]any{"cycle": 1})
			}},
		{name: "no event at all", code: 1,
			err: []string{"talkable#5: the fix loop is gone, but magnum recorded no end for it"}, end: func(h *actHarness, pr store.PR) {}},
		{name: "an earlier loop's end is not this loop's", code: 1, stale: true,
			err: []string{"talkable#5: the fix loop is gone, but magnum recorded no end for it"}, end: func(h *actHarness, pr store.PR) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newActHarness(t)
			h.pid = 1
			pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
			if tc.stale {
				h.now = h.now.Add(-time.Hour)
				h.fixEvent("fix.done", "the fix loop ends clean after 1 fix cycle", map[string]any{"cycle": 1})
				h.now = h.now.Add(time.Hour)
			}
			h.fixDaemon(pr, func(h *actHarness) {
				h.fixLoopGone(pr)
				tc.end(h, pr)
			})
			code := h.cmd("fix", "5", "--wait", "--yes")
			if code != tc.code {
				t.Fatalf("exit %d, want %d: %s%s", code, tc.code, h.out.String(), h.errb.String())
			}
			actContains(t, h.out.String(), tc.out...)
			actContains(t, h.errb.String(), tc.err...)
		})
	}
}

// The twin for a PR the factory fixes: how its loop ended is read from the
// factory's records once its work rests: the latest of the work's end
// events since it rested, with the attention its loop record says the end
// raised. Clean and pushed nothing exit 0; everything else exits 1, in
// magnum's words where the end is the same. The factory's own: an end
// event before the rest (a cycle's needs-you after a push, its replies
// alone) is no end, so a rest with none says the factory recorded no end;
// pushed nothing is the factory's end in PushedNothingEnd's words, with
// the cycle's replies; and a queued fix dropped or refused at its start
// never started.
func TestFixWaitOnAFactoryPRSaysHowTheLoopEnded(t *testing.T) {
	const gone = "zhuravel/trial#5: the fix loop ended, but the factory recorded no end for it (`magnum status zhuravel/trial#5` shows what it left)"
	ended := func(phase string, cycle int, end, cause, why string, events ...[2]string) func(fh *factoryHarness) {
		return func(fh *factoryHarness) {
			fh.loopAt(phase, cycle)
			fh.loopEnded(end, cause, why, "")
			for _, ev := range events {
				fh.factoryEvent(ev[0], ev[1])
			}
		}
	}
	for _, tc := range []struct {
		name   string
		atWork func(fh *factoryHarness)
		end    func(fh *factoryHarness)
		code   int
		out    []string // on stdout
		err    []string // on stderr
		not    string   // not on stderr
		stale  bool     // an earlier loop's end, before the request
	}{
		{name: "clean", code: 0, out: []string{"zhuravel/trial#5: clean after 3 fix cycles"}, end: ended(registry.PRWorkIdle, 3, "done", "", "",
			[2]string{"fix.done", "the fix loop ends clean after 3 fix cycles: the re-review of b2b2b2b found nothing"})},
		{name: "a clean end of a row that carries no cycle", code: 0, out: []string{"zhuravel/trial#5: clean\n"},
			end: ended(registry.PRWorkIdle, 0, "done", "", "", [2]string{"fix.done", "the fix loop ends clean"})},
		{name: "pushed nothing", code: 0, out: []string{"zhuravel/trial#5: pushed nothing: the fixer replied in 2 threads"},
			end: ended(registry.PRWorkIdle, 1, "ended", "", "", [2]string{"fix.replied", "the fixer replied in 2 threads"},
				[2]string{"fix.ended", factory.PushedNothingEnd})},
		{name: "a cycle's needs-you before the loop rests is no end", code: 1, err: []string{gone},
			atWork: func(fh *factoryHarness) {
				fh.factoryEvent("fix.replied", "the fixer replied in 2 threads")
				fh.factoryEvent("fix.needs_you", "fix: 2 findings need your call: "+factoryReport+"; the re-review of b2b2b2b runs first")
			}, end: ended(registry.PRWorkHeld, 1, "", "", "")},
		{name: "replies alone are no end", code: 1, err: []string{gone},
			end: ended(registry.PRWorkIdle, 1, "", "", "", [2]string{"fix.replied", "the fixer replied in 2 threads"})},
		{name: "the fixer left findings to the author", code: 1,
			err: []string{"zhuravel/trial#5: needs you: 2 findings need your call (2101 P1 app/models/offer.rb:42): " + factoryReport,
				"fix: read fx-fixer's report " + factoryReport},
			end: ended(registry.PRWorkHeld, 1, "needs_you", "needs_you", "fix: 2 findings need your call (2101 P1 app/models/offer.rb:42): "+factoryReport,
				[2]string{"fix.needs_you", "fix: 2 findings need your call (2101 P1 app/models/offer.rb:42): " + factoryReport})},
		{name: "the fixer said what each finding left to the author asks", code: 1,
			err: []string{"zhuravel/trial#5: needs you: reply in 1 thread\nfix: reply fixed in b2b2b2b in another reviewer's thread: " +
				"https://github.com/zhuravel/trial/pull/5#discussion_r2101\n     details: " + factoryReport + "\n"},
			end: func(fh *factoryHarness) {
				msg := "fix: " + attention.FixCallsText([]attention.FixCall{
					attention.FixedCall("2101", "https://github.com/zhuravel/trial/pull/5#discussion_r2101", "b2b2b2b", false)}, "", factoryReport)
				ended(registry.PRWorkHeld, 1, "needs_you", "needs_you", msg, [2]string{"fix.needs_you", msg})(fh)
			}},
		{name: "the cap", code: 1, err: []string{"zhuravel/trial#5: needs you: 3 fix cycles, 2 findings left: " + factoryReport},
			end: ended(registry.PRWorkHeld, 3, "capped", "capped", "3 fix cycles, 2 findings left: "+factoryReport,
				[2]string{"fix.capped", "3 fix cycles, 2 findings left: " + factoryReport})},
		{name: "a failed run", code: 1, err: []string{"zhuravel/trial#5: ended: fix run failed: fx-fixer wrote no report at " + factoryReport},
			end: ended(registry.PRWorkHeld, 1, "failed", "failed", "fix run failed: fx-fixer wrote no report at "+factoryReport,
				[2]string{"fix.failed", "fix run failed: fx-fixer wrote no report at " + factoryReport})},
		{name: "a re-review that did not post", code: 1, err: []string{"zhuravel/trial#5: ended: the re-review did not post (error)"},
			end: ended(registry.PRWorkHeld, 1, "failed", "failed", "fix loop ended: the re-review did not post (error)",
				[2]string{"fix.failed", "fix loop ended: the re-review did not post (error)"})},
		{name: "a PR that closed", code: 1, err: []string{"zhuravel/trial#5: ended: the PR closed during the re-review of b2b2b2b"},
			end: ended(registry.PRWorkIdle, 1, "ended", "", "", [2]string{"fix.ended", "the fix loop ends: the PR closed during the re-review of b2b2b2b"})},
		{name: "an abort", code: 1, err: []string{"zhuravel/trial#5: aborted"},
			end: ended(registry.PRWorkIdle, 1, "stopped", "", "", [2]string{"fix.stopped", "you stopped its fix loop (reviewing, cycle 1)"})},
		// a queued fix stopped before its start writes no loop record: the
		// one there is the loop's before, with the attention its end raised
		{name: "an earlier loop's attention is not this end's", code: 1, err: []string{"zhuravel/trial#5: aborted\n"}, not: "fix: ",
			end: func(fh *factoryHarness) {
				fh.loopAt(registry.PRWorkIdle, 1)
				fh.factoryEvent("fix.stopped", "you stopped its fix loop (queued, cycle 1): the queued fix is dropped")
			}},
		{name: "a pushed cycle's replies are not an end", code: 1, err: []string{gone},
			atWork: func(fh *factoryHarness) {
				fh.factoryEvent("fix.pushed", "the fixer pushed 1 commit: the head is b2b2b2b (cycle 1 of 3)")
				fh.factoryEvent("fix.replied", "the fixer replied in 2 threads")
			}, end: ended(registry.PRWorkIdle, 1, "", "", "")},
		{name: "no event at all", code: 1, err: []string{gone}, end: ended(registry.PRWorkIdle, 1, "", "", "")},
		{name: "an earlier loop's end is not this loop's", code: 1, stale: true, err: []string{gone}, end: ended(registry.PRWorkIdle, 1, "", "", "")},
		{name: "a fix dropped at its start", code: 1, err: []string{"zhuravel/trial#5: not started: the PR moved to d4d4d4d since the fix was asked at abc1234"},
			end: ended(registry.PRWorkIdle, 1, "", "", "", [2]string{"fix.dropped", "the PR moved to d4d4d4d since the fix was asked at abc1234"})},
		{name: "a fix refused at its start", code: 1, err: []string{"zhuravel/trial#5: not started: no fixer starts: no [[watch]] covers zhuravel/trial"},
			end: ended(registry.PRWorkIdle, 1, "", "", "", [2]string{"fix.refused", "no fixer starts: no [[watch]] covers zhuravel/trial"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t)
			pr := fh.ownPR(store.PRReviewed)
			fh.loopAt(registry.PRWorkHeld, 1) // an earlier loop's end, which raised its attention
			fh.loopEnded("needs_you", "needs_you", "fix: 1 finding needs your call (2100 P2 app/a.rb:1): "+factoryReport, "")
			if tc.stale {
				fh.factoryEvent("fix.done", "the fix loop ends clean after 1 fix cycle")
			}
			fh.factoryLoop(pr, tc.atWork, tc.end)
			code := fh.cmd("fix", shopRef, "--wait", "--yes")
			if code != tc.code {
				t.Fatalf("exit %d, want %d: %s%s", code, tc.code, fh.out.String(), fh.errb.String())
			}
			actContains(t, fh.out.String(), tc.out...)
			actContains(t, fh.errb.String(), tc.err...)
			if tc.not != "" && strings.Contains(fh.errb.String(), tc.not) {
				t.Errorf("stderr says %q:\n%s", tc.not, fh.errb.String())
			}
		})
	}
}

// The fix job's abort while the fixer works (stopFix) records pr.aborted, or
// pr.ignored for an ignore, with fix: true, and no fix.stopped (that one is
// the reviewing phase's): both are the loop's abort. The abort of a review
// round is no end of the loop.
func TestFixWaitSeesAnAbortWhileTheFixerWorks(t *testing.T) {
	for _, tc := range []struct {
		name, kind, msg string
		data            map[string]any
		code            int
		kindOut, text   string
	}{
		{name: "abort", kind: "pr.aborted", msg: "aborted the fix of talkable/talkable#5: fixer interrupted, slot review1 back at abc1234",
			data: map[string]any{"fix": true, "cycle": 1}, code: 1, kindOut: "aborted", text: "aborted"},
		{name: "ignore", kind: "pr.ignored", msg: "ignored the fix of talkable/talkable#5: fixer interrupted; muted until `magnum unmute talkable#5`",
			data: map[string]any{"fix": true, "cycle": 1}, code: 1, kindOut: "aborted", text: "aborted: the PR was ignored"},
		{name: "the abort of a review round", kind: "pr.aborted", msg: "aborted talkable/talkable#5: round abandoned",
			data: map[string]any{"queued": true}, code: 1, kindOut: "gone", text: "the fix loop is gone, but magnum recorded no end for it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newActHarness(t)
			h.pid = 1
			pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
			step := 0
			h.onSleep = func(h *actHarness) {
				step++
				switch step {
				case 1:
					h.completePending(store.RequestDone, fixAnswer)
					h.setFixRow(pr, engine.FixPhaseFixing, 1)
					h.fixRunOf(pr, 1, store.RunWorking)
				case 3: // the fixer still works when the abort ends the loop
					h.fixLoopGone(pr)
					h.fixEvent(tc.kind, tc.msg, tc.data)
				}
			}
			if code := h.cmd("fix", "5", "--wait", "--yes", "--json"); code != tc.code {
				t.Fatalf("exit %d, want %d: %s%s", code, tc.code, h.out.String(), h.errb.String())
			}
			var doc fixJSON
			if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil {
				t.Fatalf("%v\n%s", err, h.out.String())
			}
			if doc.End == nil || doc.End.Kind != tc.kindOut || !strings.Contains(doc.End.Text, tc.text) || doc.Error == "" {
				t.Fatalf("json = %+v end %+v", doc, doc.End)
			}
		})
	}
}

// The twin for a PR the factory fixes: the factory's stop of its loop
// while the fixer works (`magnum abort`, and `magnum ignore`, whose first
// half it is) rests the work idle with fix.stopped: the loop's abort. The
// factory's stop is the same for both, so an ignore says "aborted" alone:
// the factory holds no ignore of its own, and magnum's pr.ignored, which
// says it, is magnum's event, not the factory's. Magnum's abort of a
// review round is no end of the factory's loop: a rest with no end of the
// factory's after it says the factory recorded none.
func TestFixWaitOnAFactoryPRSeesAStopWhileTheFixerWorks(t *testing.T) {
	for _, tc := range []struct {
		name, kind, msg string
		magnum          string // an event of magnum's on the PR as the loop rests
		kindOut, text   string
	}{
		{name: "abort", kind: "fix.stopped", msg: "you stopped its fix loop (fixing, cycle 1)", kindOut: "aborted", text: "aborted"},
		{name: "ignore", kind: "fix.stopped", msg: "you stopped its fix loop (fixing, cycle 1)", magnum: "pr.ignored", kindOut: "aborted",
			text: "aborted"},
		{name: "magnum's abort of a review round", magnum: "pr.aborted", kindOut: "gone",
			text: "the fix loop ended, but the factory recorded no end for it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t)
			fh.ownPR(store.PRReviewed)
			fh.answerAll(registry.RequestDone, factoryFixAnswer)
			step := 0
			fh.magnum = func(h *actHarness) {
				switch step++; step {
				case 1:
					fh.loopAt(registry.PRWorkFixing, 1)
				case 3: // the fixer still works when the stop ends the loop
					fh.loopAt(registry.PRWorkIdle, 1)
					if tc.kind != "" {
						fh.factoryEvent(tc.kind, tc.msg)
					}
					if tc.magnum != "" {
						subject := "pr:" + shopRef
						if _, err := h.st.AppendEvent(h.ctx, store.Event{Level: "info", Subject: &subject, Kind: tc.magnum, Message: "magnum's",
							Data: []byte(`{"queued":true}`)}); err != nil {
							t.Error(err)
						}
					}
				}
			}
			if code := fh.cmd("fix", shopRef, "--wait", "--yes", "--json"); code != 1 {
				t.Fatalf("exit %d, want 1: %s%s", code, fh.out.String(), fh.errb.String())
			}
			var doc fixJSON
			if err := json.Unmarshal(fh.out.Bytes(), &doc); err != nil {
				t.Fatalf("%v\n%s", err, fh.out.String())
			}
			if doc.End == nil || doc.End.Kind != tc.kindOut || !strings.HasPrefix(doc.End.Text, tc.text) || doc.Error == "" {
				t.Fatalf("json = %+v end %+v", doc, doc.End)
			}
			if strings.Contains(doc.End.Text, "ignored") {
				t.Errorf("the factory's stop said the PR was ignored: %q", doc.End.Text)
			}
		})
	}
}

// A fixer that left findings to the author without a push is no success while
// its needs-you event is still to come: the follower waits for it, and the end
// it reports is the needs-you one.
func TestFixWaitDoesNotCallUnpushedRepliesASuccessWhenFindingsAreLeftToYou(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	msg := "fix: 2 findings need your call (2101 P1 app/models/offer.rb:42): /state/claude-fix.md"
	late := false
	h.fixDaemon(pr, func(h *actHarness) {
		h.fixLoopGone(pr)
		run := h.fixRunEnded(pr, "needs_you")
		h.fixEvent("fix.replied", "claude-fix replied in 2 threads", map[string]any{"cycle": 1, "run": run})
		late = true
	})
	daemon := h.onSleep
	h.onSleep = func(h *actHarness) {
		daemon(h)
		if late && !h.hasEvent("fix.needs_you") && h.sleeps > 8 { // a poll later
			h.fixEvent("fix.needs_you", msg, map[string]any{"cycle": 1})
		}
	}
	if code := h.cmd("fix", "5", "--wait", "--yes"); code != 1 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	actContains(t, h.errb.String(), "talkable#5: needs you: 2 findings need your call")
	if strings.Contains(h.out.String(), "pushed nothing") {
		t.Errorf("a loop that needs you was called a success:\n%s", h.out.String())
	}
}

// The row goes before the event that says why, so a follower that finds the
// row gone and no end yet looks again before it calls the end unrecorded.
func TestFixWaitGivesTheDaemonAMomentToRecordTheEnd(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	gone, recorded := false, false
	h.fixDaemon(pr, func(h *actHarness) {
		h.fixLoopGone(pr)
		gone = true
	})
	daemon := h.onSleep
	h.onSleep = func(h *actHarness) {
		daemon(h)
		if gone && !recorded {
			recorded = true
			return // the poll that found the row gone saw no event yet
		}
		if recorded && !h.hasEvent("fix.done") {
			h.fixEvent("fix.done", "the fix loop ends clean after 1 fix cycle", map[string]any{"cycle": 1})
		}
	}
	if code := h.cmd("fix", "5", "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	actContains(t, h.out.String(), "talkable#5: clean after 1 fix cycle")
}

// The twins for a PR the factory fixes of the two above: the factory's
// end rests the work first, then writes its end, so a follower that finds
// the work at rest with no end after it looks again before it says the
// factory recorded none. A turn that pushed nothing and left you its calls
// rests held with its replies before the needs-you end comes: the end said
// is that needs you, never "pushed nothing" from the replies.
func TestFixWaitOnAFactoryPRGivesTheFactoryAMomentToRecordTheEnd(t *testing.T) {
	const needs = "fix: 2 findings need your call (2101 P1 app/models/offer.rb:42): " + factoryReport
	for _, tc := range []struct {
		name     string
		rest     func(fh *factoryHarness)
		late     func(fh *factoryHarness)
		code     int
		want     string
		notWords string
	}{
		{name: "the end comes a poll after the rest", code: 0, want: "zhuravel/trial#5: clean after 1 fix cycle",
			rest: func(fh *factoryHarness) { fh.loopAt(registry.PRWorkIdle, 1) },
			late: func(fh *factoryHarness) {
				fh.factoryEvent("fix.done", "the fix loop ends clean after 1 fix cycle: the re-review of b2b2b2b found nothing")
			}},
		{name: "replies before a needs-you end are no success", code: 1, want: "zhuravel/trial#5: needs you: 2 findings need your call",
			notWords: "pushed nothing",
			rest: func(fh *factoryHarness) {
				fh.factoryEvent("fix.replied", "the fixer replied in 2 threads")
				fh.loopAt(registry.PRWorkHeld, 1)
			},
			late: func(fh *factoryHarness) {
				fh.loopEnded("needs_you", "needs_you", needs, "")
				fh.factoryEvent("fix.needs_you", needs)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t)
			pr := fh.ownPR(store.PRReviewed)
			rested := false
			fh.factoryLoop(pr, nil, func(fh *factoryHarness) { tc.rest(fh); rested = true })
			daemon := fh.magnum
			late := false
			fh.magnum = func(h *actHarness) {
				daemon(h)
				switch {
				case rested && !late:
					late = true // the poll that found the work at rest saw no end yet
				case late:
					tc.late(fh)
					fh.magnum = daemon
				}
			}
			if code := fh.cmd("fix", shopRef, "--wait", "--yes"); code != tc.code {
				t.Fatalf("exit %d, want %d: %s%s", code, tc.code, fh.out.String(), fh.errb.String())
			}
			all := fh.out.String() + fh.errb.String()
			actContains(t, all, tc.want)
			if tc.notWords != "" && strings.Contains(all, tc.notWords) {
				t.Errorf("it says %q:\n%s", tc.notWords, all)
			}
		})
	}
}

// endWaitWords is what the follower says once while it waits for the end
// the factory records after its rest.
const endWaitWords = "the fix loop rests, and the factory records its end after it parks the fixer and releases the checkout"

// factoryRestsWithNoEnd plays the factory's loop of the shop PR (pr) to its
// rest, idle with no end yet (at, when set, plays that moment too), and
// returns when on the harness's clock the work rested; late, when set, is
// called at each poll after the rest with how many polls ago it was.
func (fh *factoryHarness) factoryRestsWithNoEnd(pr store.PR, at func(fh *factoryHarness), late func(fh *factoryHarness, polls int)) *time.Time {
	restedAt := new(time.Time)
	rested := false
	fh.factoryLoop(pr, nil, func(fh *factoryHarness) {
		fh.loopAt(registry.PRWorkIdle, 1)
		if at != nil {
			at(fh)
		}
		rested, *restedAt = true, fh.now
	})
	daemon := fh.magnum
	polls := 0
	fh.magnum = func(h *actHarness) {
		daemon(h)
		if !rested {
			return
		}
		if polls++; late != nil {
			late(fh, polls)
		}
	}
	return restedAt
}

// The factory rests the work first and writes its end last, after it parks
// the fixer and releases the checkout (endFixLoop and stopFix: the read of
// the PR's threads for a failed or capped end's words, the park, a fetch of
// the PR and a reset or a worktree's removal), which can take minutes, well
// past magnum's three polls of grace. So while a factory daemon runs, the
// follower waits for that end, and an end that comes 4, 5 or 10 polls after
// the rest is read as that end, as the end says (clean: exit 0); so is one
// that comes while whether a factory daemon runs cannot be read (a work
// record that does not read), which never ends the wait early. The wait is
// said once.
func TestFixWaitOnAFactoryPRReadsAnEndThatComesAfterTheParkAndTheRelease(t *testing.T) {
	for _, tc := range []struct {
		name     string
		polls    int  // the end comes this many polls after the rest
		unread   bool // the factory daemon's work record does not read from the rest on
		waitSaid bool
	}{
		{name: "4 polls after the rest", polls: 4, waitSaid: true},
		{name: "5 polls after the rest", polls: 5, waitSaid: true},
		{name: "10 polls after the rest", polls: 10, waitSaid: true},
		{name: "a poll after the rest", polls: 2},
		{name: "whether a factory daemon runs does not read", polls: 5, unread: true, waitSaid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t)
			pr := fh.ownPR(store.PRReviewed)
			fh.factoryRestsWithNoEnd(pr, func(fh *factoryHarness) {
				if tc.unread {
					if err := os.WriteFile(fh.c.Layout.FactoryWork(), []byte("{not json"), 0o600); err != nil {
						t.Error(err)
					}
				}
			}, func(fh *factoryHarness, polls int) {
				if polls == tc.polls {
					fh.factoryEvent("fix.done", "the fix loop ends clean after 1 fix cycle: the re-review of b2b2b2b found nothing")
				}
			})
			code := fh.cmd("fix", shopRef, "--wait", "--yes")
			all := fh.out.String() + fh.errb.String()
			if code != 0 {
				t.Fatalf("exit %d, want 0 (clean): %s", code, all)
			}
			actContains(t, fh.out.String(), "zhuravel/trial#5: clean after 1 fix cycle")
			if n, want := strings.Count(all, endWaitWords), map[bool]int{true: 1}[tc.waitSaid]; n != want {
				t.Errorf("the wait for the end said %d times, want %d:\n%s", n, want, all)
			}
		})
	}
}

// An end the factory never records ends the follower's wait for it in the
// factory's words, exit 1: while a factory daemon runs, once factoryEndWait
// has run out since the follower found the work at rest (the park, the
// threads' read, the fetch and the release, each at its bound), the wait
// said once; with no factory daemon running none can come, so after
// magnum's three polls, saying so; a --timeout shorter than that bound
// stops following first, in magnum's words.
func TestFixWaitOnAFactoryPRGivesUpOnAnEndThatNeverComes(t *testing.T) {
	const gone = "zhuravel/trial#5: the fix loop ended, but the factory recorded no end for it"
	const status = "(`magnum status zhuravel/trial#5` shows what it left)"
	for _, tc := range []struct {
		name     string
		args     []string
		stopped  bool          // the factory daemon stops as the loop rests
		after    time.Duration // the follower ends this long after the rest (0: before the --timeout runs out)
		want     []string      // on stderr
		not      string
		waitSaid int
	}{
		{name: "while a factory daemon runs", after: factoryEndWait, want: []string{gone + " " + status}, not: "no factory daemon",
			waitSaid: 1},
		{name: "with no factory daemon running", stopped: true, after: 2 * 2 * time.Second,
			want: []string{gone + ", and no factory daemon runs to record one " + status}},
		{name: "a --timeout shorter than the wait", args: []string{"--timeout", "5m"},
			want: []string{"zhuravel/trial#5: stopped following after 5m0s; the fix loop goes on (`magnum status zhuravel/trial#5` shows it, " +
				"`magnum abort zhuravel/trial#5` stops it)"}, not: "recorded no end", waitSaid: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t)
			pr := fh.ownPR(store.PRReviewed)
			restedAt := fh.factoryRestsWithNoEnd(pr, func(fh *factoryHarness) {
				if tc.stopped {
					fh.fpid = 0
				}
			}, nil)
			code := fh.cmd("fix", append([]string{shopRef, "--wait", "--yes"}, tc.args...)...)
			all := fh.out.String() + fh.errb.String()
			if code != 1 {
				t.Fatalf("exit %d, want 1: %s", code, all)
			}
			actContains(t, fh.errb.String(), tc.want...)
			if tc.not != "" && strings.Contains(all, tc.not) {
				t.Errorf("it says %q:\n%s", tc.not, all)
			}
			switch got := fh.now.Sub(*restedAt); {
			case tc.after != 0 && got != tc.after:
				t.Errorf("it ended %s after the rest, want %s", got, tc.after)
			case tc.after == 0 && got >= 5*time.Minute:
				t.Errorf("it ended %s after the rest, want it stopped by the --timeout of 5m before", got)
			}
			if n := strings.Count(all, endWaitWords); n != tc.waitSaid {
				t.Errorf("the wait for the end said %d times, want %d:\n%s", n, tc.waitSaid, all)
			}
		})
	}
}

// A factory registry that does not read while the loop is followed is no
// end of it: the follower says so once and reads again at the next poll,
// as magnum's follower takes a registry that cannot say for no end.
func TestFixWaitOnAFactoryPRReadsAgainARegistryThatDidNotRead(t *testing.T) {
	storetest.Serial(t) // swaps readFactoryLoops
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRReviewed)
	fails := 0
	prev := readFactoryLoops
	readFactoryLoops = func(ctx context.Context, l paths.Layout, prs []factoryread.PR) (*factoryread.FixLoops, error) {
		if fh.sleeps >= 3 && fails < 3 { // three polls of the follower
			fails++
			return nil, errors.New("database is locked")
		}
		return prev(ctx, l, prs)
	}
	t.Cleanup(func() { readFactoryLoops = prev })
	fh.factoryLoop(pr, nil, func(fh *factoryHarness) {
		fh.loopAt(registry.PRWorkIdle, 1)
		fh.factoryEvent("fix.done", "the fix loop ends clean after 1 fix cycle: the re-review of b2b2b2b found nothing")
	})
	if code := fh.cmd("fix", shopRef, "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	out := fh.out.String()
	actContains(t, out, "the factory fixes this PR, and its fix loop cannot be read (database is locked)", "zhuravel/trial#5: clean after 1 fix cycle")
	if n := strings.Count(out, "cannot be read"); fails != 3 || n != 1 {
		t.Errorf("%d reads failed and it said so %d times, want 3 and once:\n%s", fails, n, out)
	}
}

// hasEvent reports whether the loop's PR has an event of kind.
func (h *actHarness) hasEvent(kind string) bool {
	h.t.Helper()
	evs, err := h.st.EventsBySubject(h.ctx, "pr:talkable/talkable#5", 0)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Kind == kind {
			return true
		}
	}
	return false
}

// The loop is over when its row is gone, not when the PR is reviewed again:
// the forced re-review ends with the row still there, so the follower goes on
// until --timeout, then says the loop goes on and where to look.
func TestFixWaitStopsFollowingAfterTheTimeout(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.fixDaemon(pr, func(h *actHarness) {}) // the re-review ends, the row stays
	code := h.cmd("fix", "5", "--wait", "--yes", "--timeout", "1m")
	if code != 1 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	actContains(t, h.errb.String(), "stopped following after 1m0s; the fix loop goes on (`magnum status talkable#5` shows it, `magnum abort talkable#5` stops it)")
	if _, ok, _ := h.st.GetKV(h.ctx, engine.KVPRFix(pr.ID)); !ok {
		t.Error("the loop's row was removed")
	}
}

// The twin for a PR the factory fixes (amendment N6 of T7d): the follower
// of the factory's loop honors --timeout as magnum's does, with the same
// words when the time runs out: a loop that waits for magnum's re-review
// goes on, and its work is left as it was.
func TestFixWaitOnAFactoryPRStopsFollowingAfterTheTimeout(t *testing.T) {
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRReviewed)
	fh.factoryLoop(pr, nil, func(*factoryHarness) {}) // the re-review ends, the loop still waits in reviewing
	if code := fh.cmd("fix", shopRef, "--wait", "--yes", "--timeout", "1m"); code != 1 {
		t.Fatalf("exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	actContains(t, fh.errb.String(), "zhuravel/trial#5: stopped following after 1m0s; the fix loop goes on (`magnum status zhuravel/trial#5` "+
		"shows it, `magnum abort zhuravel/trial#5` stops it)")
	if loop := readShopLoop(t, fh); loop.Phase != registry.PRWorkReviewing {
		t.Errorf("the loop is %s after the timeout, want it left in reviewing", loop.Phase)
	}
	if freqs := fh.freqs(); len(freqs) != 1 {
		t.Errorf("the factory's requests %v, want the fix alone", freqKinds(freqs))
	}
}

// --wait on a request the daemon refuses ends with its sentence at once.
func TestFixWaitOnARefusedRequestEndsAtOnce(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.onSleep = func(h *actHarness) {
		h.completePending(store.RequestFailed, "PR #5 is alice's, not yours; the fixer pushes and replies as zhuravel")
	}
	if code := h.cmd("fix", "5", "--wait", "--yes"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, h.errb.String(), "magnum fix: PR #5 is alice's, not yours")
	if h.sleeps > 3 {
		t.Errorf("slept %d times: it followed a refused request", h.sleeps)
	}
}

// The twin for a PR the factory fixes: --wait on a fix the factory daemon
// refuses ends with its words at once, following nothing.
func TestFixWaitOnAFactoryPRsRefusedRequestEndsAtOnce(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.loopAt(registry.PRWorkFixing, 1)
	fh.answerAll(registry.RequestFailed, "a fix loop is at work on zhuravel/trial#5 (fixing, cycle 1): ask again after it ends")
	if code := fh.cmd("fix", shopRef, "--wait", "--yes"); code != 1 {
		t.Fatalf("exit %d: %s%s", code, fh.out.String(), fh.errb.String())
	}
	actContains(t, fh.errb.String(), "magnum fix: a fix loop is at work on zhuravel/trial#5 (fixing, cycle 1)")
	if fh.sleeps > 3 || strings.Contains(fh.out.String(), "fx-fixer fix cycle") {
		t.Errorf("slept %d times: it followed a refused request:\n%s", fh.sleeps, fh.out.String())
	}
}

// --wait --json prints one JSON document at the end, with how the loop ended;
// the progress goes to stderr.
func TestFixWaitJSONCarriesTheEnding(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.fixDaemon(pr, func(h *actHarness) {
		h.fixLoopGone(pr)
		h.fixEvent("fix.done", "the fix loop ends clean after 2 fix cycles", map[string]any{"cycle": 2})
	})
	if code := h.cmd("fix", "5", "--wait", "--yes", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	var doc fixJSON
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, h.out.String())
	}
	if doc.End == nil || doc.End.Kind != "clean" || doc.End.Text != "clean after 2 fix cycles" || doc.State != store.PRReviewed || doc.Error != "" {
		t.Fatalf("json = %+v end %+v", doc, doc.End)
	}
	actContains(t, h.errb.String(), "claude-fix fix round 1: working")
	if strings.Contains(h.out.String(), "claude-fix fix round") {
		t.Errorf("progress on stdout:\n%s", h.out.String())
	}
}

// The twin for a PR the factory fixes: one JSON document at the end, with
// the factory's request (its daemon named) and how its loop ended; the
// loop's lines go to stderr.
func TestFixWaitJSONOnAFactoryPRCarriesTheEnding(t *testing.T) {
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRReviewed)
	fh.factoryLoop(pr, nil, func(fh *factoryHarness) {
		fh.loopAt(registry.PRWorkIdle, 2)
		fh.factoryEvent("fix.done", "the fix loop ends clean after 2 fix cycles: the re-review of b2b2b2b found nothing")
	})
	if code := fh.cmd("fix", shopRef, "--wait", "--yes", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	var doc fixJSON
	if err := json.Unmarshal(fh.out.Bytes(), &doc); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, fh.out.String())
	}
	if doc.End == nil || doc.End.Kind != "clean" || doc.End.Text != "clean after 2 fix cycles" || doc.State != store.PRReviewed || doc.Error != "" ||
		doc.Request == nil || doc.Request.Daemon != daemonFactoryWord || doc.Request.Kind != factory.ReqFix {
		t.Fatalf("json = %+v end %+v request %+v", doc, doc.End, doc.Request)
	}
	actContains(t, fh.errb.String(), "fx-fixer fix cycle 1 of 3: fixing")
	if strings.Contains(fh.out.String(), "fx-fixer fix cycle") {
		t.Errorf("progress on stdout:\n%s", fh.out.String())
	}
}

// A fix the daemon held through a drain starts no loop until the restart,
// so --wait says there is nothing to follow yet and exits 0, rather than
// reading the missing loop as one gone without an end.
func TestFixWaitOnAFixHeldForTheRestartDoesNotFollow(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	const held = "held; the fix of talkable/talkable#5 starts after the restart if the review on abc1234 still stands (the daemon is draining)"
	h.onSleep = func(h *actHarness) {
		if err := h.st.SetKV(h.ctx, engine.KVPRFixHeld(pr.ID), `{"at":"2026-10-17T18:00:00Z","head":"abc1234","by":"magnum fix"}`); err != nil {
			h.t.Error(err)
		}
		h.completePending(store.RequestDone, held)
	}
	if code := h.cmd("fix", "5", "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), held)
	actContains(t, h.out.String()+h.errb.String(), "talkable#5: nothing to follow yet: the fix starts after the restart (`magnum status talkable#5` shows it then)")
	if h.sleeps > 3 {
		t.Errorf("slept %d times: it followed a held fix", h.sleeps)
	}
}

// A fix the GitHub floor held waits for the budget, not for a restart, and
// --wait says which: the sentence a drain's hold gets would send the operator
// to restart a daemon that is only waiting for the budget's reset.
func TestFixWaitOnAFixHeldForTheGitHubBudgetSaysItWaitsForTheBudget(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	const held = "held; the fix of talkable/talkable#5 starts once the GitHub budget of zhuravel recovers if the review on abc1234 still stands"
	h.onSleep = func(h *actHarness) {
		if err := h.st.SetKV(h.ctx, engine.KVPRFixHeld(pr.ID), `{"at":"2026-10-17T18:00:00Z","head":"abc1234","by":"magnum fix","why":"github_budget"}`); err != nil {
			h.t.Error(err)
		}
		h.completePending(store.RequestDone, held)
	}
	if code := h.cmd("fix", "5", "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	out := h.out.String() + h.errb.String()
	actContains(t, out, "talkable#5: nothing to follow yet: the fix starts when the GitHub budget recovers (`magnum status talkable#5` shows it then)")
	if strings.Contains(out, "after the restart (`magnum status") {
		t.Errorf("a budget hold is said to wait for the restart:\n%s", out)
	}
	if h.sleeps > 3 {
		t.Errorf("slept %d times: it followed a held fix", h.sleeps)
	}
}

// A held fix whose fixer's kind was paused when it would start waits for
// the pause's end, and --wait names the kind.
func TestFixWaitOnAFixHeldForTheFixersPauseSaysWhenItEnds(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	const held = "held; the fix of talkable/talkable#5 starts after the restart if the review on abc1234 still stands (the daemon is draining)"
	h.onSleep = func(h *actHarness) {
		if err := h.st.SetKV(h.ctx, engine.KVPRFixHeld(pr.ID), `{"at":"2026-10-17T18:00:00Z","head":"abc1234","by":"magnum fix","why":"kind_pause","kind":"claude"}`); err != nil {
			h.t.Error(err)
		}
		h.completePending(store.RequestDone, held)
	}
	if code := h.cmd("fix", "5", "--wait", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String()+h.errb.String(), "talkable#5: nothing to follow yet: the fix starts when claude's pause ends (`magnum status talkable#5` shows it then)")
	if h.sleeps > 3 {
		t.Errorf("slept %d times: it followed a held fix", h.sleeps)
	}
}

// The twin of the held fixes above for a PR the factory fixes: the
// factory's held fix is its first cycle in line (pr_work queued) whose
// verdict reads what holds it ("a fix is queued: it starts when one of 2
// fix loops is free (…)"), and --wait says when it starts in those words;
// magnum's held fix row of the PR from before the flip is not read, and a
// next cycle in line is a loop, not a held fix. A first cycle in line that
// nothing names held (no verdict, or one that says it starts at the
// factory's next tick) is no held fix: --wait follows the loop from it to
// its end (T7d; before the follower it said that the fix starts at the
// factory's next tick, and followed nothing).
func TestFixWaitOnAFixTheFactoryHoldsInLineSaysWhenItStarts(t *testing.T) {
	when := "when one of 2 fix loops is free (2 of [factory] fix_max_active = 2 are at work)"
	for _, tc := range []struct {
		name, verdict, want string
		follows             bool
	}{
		{name: "its verdict says what holds it", verdict: fixwork.QueuedFixWords + when, want: when},
		{name: "no verdict", follows: true},
		{name: "a verdict that says it starts at the factory's next tick", verdict: fixwork.QueuedFixWords + fixwork.QueuedFixNextTick, follows: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t) // the fix goes to the factory daemon (fix_route.go)
			h, f := fh.actHarness, fh.f
			pr := fh.ownPR(store.PRReviewed)
			f.kv(engine.KVPRFixHeld(pr.ID), `{"at":"2026-10-17T18:00:00Z","head":"abc1234","by":"magnum fix","why":"github_budget"}`)
			f.work(trialRepo, 5, registry.PRWorkQueued, 1, nil)
			if tc.verdict != "" {
				f.file(trialRepo, 5, "open.json", fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: tc.verdict, Head: "abc1234", At: time.Now()})
			}
			fh.answerAll(registry.RequestDone, "queued a fix of zhuravel/trial#5")
			step := 0
			fh.magnum = func(*actHarness) { // the factory's next ticks start the fix, then its loop ends clean
				switch step++; step {
				case 3:
					fh.loopAt(registry.PRWorkFixing, 1)
				case 5:
					fh.loopAt(registry.PRWorkIdle, 1)
					fh.factoryEvent("fix.done", "the fix loop ends clean after 1 fix cycle: the re-review of b2b2b2b found nothing")
				}
			}
			if code := h.cmd("fix", trialRepo+"#5", "--wait", "--yes"); code != 0 {
				t.Fatalf("exit %d: %s", code, h.errb.String())
			}
			out := h.out.String() + h.errb.String()
			if strings.Contains(out, "GitHub budget") {
				t.Errorf("magnum's held fix row of a PR the factory fixes was read:\n%s", out)
			}
			if tc.follows {
				actContains(t, out, "fx-fixer fix cycle 1 of 3: in line", "fx-fixer fix cycle 1 of 3: fixing", "zhuravel/trial#5: clean after 1 fix cycle")
				if strings.Contains(out, "nothing to follow yet") {
					t.Errorf("a fix nothing holds was not followed:\n%s", out)
				}
				return
			}
			actContains(t, out, "zhuravel/trial#5: nothing to follow yet: the fix starts "+tc.want+" (`magnum status zhuravel/trial#5` shows it then)")
			if h.sleeps > 3 {
				t.Errorf("slept %d times: it followed a held fix", h.sleeps)
			}
		})
	}
}

// A dry run starts no loop, so --wait has nothing to follow.
func TestFixDryRunDoesNotFollow(t *testing.T) {
	h := newActHarness(t)
	h.pid = 1
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, "dry run: would start fixing") }
	if code := h.cmd("fix", "5", "--dry-run", "--wait"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if h.sleeps > 3 {
		t.Errorf("slept %d times: a dry run was followed", h.sleeps)
	}
}

// The twin for a PR the factory fixes: its dry run starts no loop either,
// so --wait follows nothing, however the factory's work stands.
func TestFixDryRunOnAFactoryPRDoesNotFollow(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.loopAt(registry.PRWorkReviewing, 1)
	fh.answerAll(registry.RequestDone, "dry run: would queue a fix of zhuravel/trial#5")
	if code := fh.cmd("fix", shopRef, "--dry-run", "--wait"); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	if fh.sleeps > 3 || strings.Contains(fh.out.String()+fh.errb.String(), "fx-fixer fix cycle") {
		t.Errorf("slept %d times: a dry run was followed:\n%s", fh.sleeps, fh.out.String())
	}
}

// fixOpts has the flags the screens set.
func TestFixMainTakesTheScreensOptions(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	h.stdin("")
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, fixAnswer) }
	for i, o := range []fixOpts{{yes: true}, {yes: true, off: true}, {yes: true, on: true}, {yes: true, done: true}} {
		if code := fixMain(h.ctx, h.c, h.d, "talkable#5", o); code != 0 {
			t.Fatalf("%+v: exit %d: %s", o, code, h.errb.String())
		}
		p := actDecode[engine.FixPayload](t, h.requests()[i].Payload)
		if p.Off != o.off || p.On != o.on || p.Done != o.done || p.Number != 5 {
			t.Errorf("%+v: payload %+v", o, p)
		}
	}
}

// fixOpts has the flags the screens set, and on a PR the factory fixes each
// goes to the factory's request of its kind, with the screen as its
// surface when a screen sets it.
func TestFixMainTakesTheScreensOptionsForAFactoryPR(t *testing.T) {
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRNeedsAttention)
	const msg = "fix: 1 finding needs your call: /state/reviews/factory-fix/fix/1/c3c3c3c/fx-fixer.md"
	fh.setPR(pr.ID, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", msg) })
	fh.f.work(trialRepo, 5, registry.PRWorkHeld, 1, nil)
	fh.loopRecord(msg)
	fh.d.StdinTTY, fh.d.StdoutTTY = true, true
	fh.stdin("")
	fh.answerAll(registry.RequestDone, "ok")
	for _, tc := range []struct {
		o    fixOpts
		kind string
	}{
		{fixOpts{yes: true, surface: screenSurface}, factory.ReqFix},
		{fixOpts{yes: true, off: true, surface: screenSurface}, factory.ReqFixOff},
		{fixOpts{yes: true, on: true}, factory.ReqFixOn},
		{fixOpts{yes: true, done: true, surface: screenSurface}, factory.ReqFixDone},
	} {
		n := len(fh.freqs())
		if code := fixMain(fh.ctx, fh.c, fh.d, shopRef, tc.o); code != 0 {
			t.Fatalf("%+v: exit %d: %s", tc.o, code, fh.errb.String())
		}
		reqs := fh.freqs()
		if len(reqs) != n+1 || reqs[n].Kind != tc.kind {
			t.Fatalf("%+v: the factory's requests %v, want %s more", tc.o, freqKinds(reqs), tc.kind)
		}
		var p struct{ Surface string }
		if err := json.Unmarshal(reqs[n].Payload, &p); err != nil || p.Surface != cmp.Or(tc.o.surface, "cli") {
			t.Errorf("%s: surface %q, %v", tc.kind, p.Surface, err)
		}
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// The board's f asks the daemon for a fix loop as the command does, without
// asking again and without waiting for the loop: the answer and the queued
// request go back to the screen, and F sends the opt-out or its undoing, the
// daemon's refusal coming back as the error, without the command's prefix.
func TestScreenFixAndFixOff(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, fixAnswer) }
	acts := newScreenActions(h.c)
	defer acts.Close()
	ctx := context.Background()

	res, err := acts.Fix(ctx, "talkable#5")
	if err != nil {
		t.Fatalf("fix: %v (%s)", err, h.errb.String())
	}
	if !strings.Contains(res.Text, fixAnswer) || len(res.Requests) != 1 || res.Requests[0].Kind != "fix" {
		t.Errorf("fix returned %q with requests %+v, want the daemon's answer and the fix request", res.Text, res.Requests)
	}
	if _, err := acts.FixOff(ctx, "talkable#5", true); err != nil {
		t.Fatalf("fix off: %v", err)
	}
	if _, err := acts.FixOff(ctx, "talkable#5", false); err != nil {
		t.Fatalf("fix on: %v", err)
	}
	reqs := h.requests()
	if len(reqs) != 3 {
		t.Fatalf("%d requests queued, want 3: %+v", len(reqs), reqs)
	}
	for i, want := range []engine.FixPayload{{}, {Off: true}, {On: true}} {
		p := actDecode[engine.FixPayload](t, reqs[i].Payload)
		if reqs[i].Kind != engine.ReqFix || p.Off != want.Off || p.On != want.On || p.DryRun || p.Number != 5 {
			t.Errorf("request %d: %s %+v, want the fix request with off=%v on=%v", i, reqs[i].Kind, p, want.Off, want.On)
		}
	}

	h.onSleep = func(h *actHarness) { h.completePending(store.RequestFailed, "nothing to fix: no review on abc1234") }
	res, err = acts.Fix(ctx, "talkable#5")
	if err == nil || err.Error() != "nothing to fix: no review on abc1234" {
		t.Fatalf("a refused fix returned %v, want the daemon's sentence", err)
	}
	if len(res.Requests) != 1 || res.Requests[0].State != tui.RequestFailed {
		t.Errorf("a refused fix reported %+v, want the failed request", res.Requests)
	}
}

// On a PR the factory fixes the board's f and F go to the factory daemon as
// the command does, as the screen: the factory's fix, then its off and on,
// each answered before the action returns, so no request is left for the
// screen to follow in magnum's registry; the factory's refusal comes back
// as the error, without the command's prefix.
func TestScreenFixAndFixOffOnAFactoryPR(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.answerAll(registry.RequestDone, factoryFixAnswer)
	acts := newScreenActions(fh.c)
	defer acts.Close()
	ctx := context.Background()
	res, err := acts.Fix(ctx, shopRef)
	if err != nil {
		t.Fatalf("fix: %v (%s)", err, fh.errb.String())
	}
	if !strings.Contains(res.Text, factoryFixAnswer) || len(res.Requests) != 0 {
		t.Errorf("fix returned %q with requests %+v, want the factory's answer and nothing to follow", res.Text, res.Requests)
	}
	if _, err := acts.FixOff(ctx, shopRef, true); err != nil {
		t.Fatalf("fix off: %v", err)
	}
	if _, err := acts.FixOff(ctx, shopRef, false); err != nil {
		t.Fatalf("fix on: %v", err)
	}
	reqs := fh.freqs()
	if got := strings.Join(freqKinds(reqs), ","); got != "fix,fix_off,fix_on" {
		t.Fatalf("the factory's requests %s, want fix, fix_off and fix_on", got)
	}
	for i, q := range reqs {
		var p struct {
			factory.PRRef
			DryRun  bool
			Surface string
		}
		if err := json.Unmarshal(q.Payload, &p); err != nil || p.Repo != trialRepo || p.Number != 5 || p.DryRun || p.Surface != screenSurface {
			t.Errorf("request %d: %+v, %v", i, p, err)
		}
	}
	fh.answerAll(registry.RequestFailed, "zhuravel/trial#5: a fix loop is at work already (fixing, cycle 1)")
	if _, err = acts.Fix(ctx, shopRef); err == nil || err.Error() != "zhuravel/trial#5: a fix loop is at work already (fixing, cycle 1)" {
		t.Fatalf("a refused fix returned %v, want the factory's sentence", err)
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// The board's d sends `magnum fix --done` as the command does, without
// asking again (the screen asked): the payload's Done with the attention
// the row showed as Seen (the digest the row carries matches the PR's
// attention), and the daemon's answer goes back to the screen. When the
// PR's attention is no longer the one the row showed (a loop that ended
// while the question was up left new calls you never saw), d is refused and
// nothing is queued.
func TestScreenFixDone(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	pr := h.seedPR("talkable/talkable", 5, store.PRNeedsAttention)
	const msg = "fix: 2 findings need your call: /state/reviews/talkable/talkable/5/abc1234def56/claude-fix.md"
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("last_error", msg) }); err != nil {
		t.Fatal(err)
	}
	const answer = "PR #5 is back to reviewed at abc1234: you did what the fixer left; no review runs"
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, answer) }
	acts := newScreenActions(h.c)
	defer acts.Close()
	const older = "fix: 1 finding needs your call: /state/reviews/talkable/talkable/5/abc1234def56/claude-fix.md"
	_, err := acts.FixDone(context.Background(), "talkable#5", attentionSum(older))
	if err == nil || err.Error() != "PR #5 needs you for something else since you looked: `magnum status talkable#5` says what; nothing changed" {
		t.Errorf("d on a row read before the attention changed returned %v", err)
	}
	if reqs := h.requests(); len(reqs) != 0 {
		t.Fatalf("a changed attention queued %+v", reqs)
	}
	rows := boardRowsOf(t, h)
	res, err := acts.FixDone(context.Background(), "talkable#5", rows[5].AttentionSum)
	if err != nil || !strings.Contains(res.Text, answer) {
		t.Fatalf("fix --done returned %q, %v (%s)", res.Text, err, h.errb.String())
	}
	reqs := h.requests()
	if len(reqs) != 1 || reqs[0].Kind != engine.ReqFix {
		t.Fatalf("requests = %+v", reqs)
	}
	if p := actDecode[engine.FixPayload](t, reqs[0].Payload); !p.Done || p.Seen != msg || p.Off || p.On || p.Number != 5 {
		t.Errorf("payload = %+v, want Seen the attention the row showed", p)
	}
}

// On a PR the factory fixes the board's d sends the factory's --done as the
// command does, without asking again: Seen the attention the row showed
// (the factory's raise, which its loop record names), and the factory's
// answer goes back to the screen. A row read before the attention changed
// is refused before anything is sent, as for magnum's.
func TestScreenFixDoneOnAFactoryPR(t *testing.T) {
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRNeedsAttention)
	const msg = "fix: 2 findings need your call: /state/reviews/factory-fix/fix/1/c3c3c3c/fx-fixer.md"
	fh.setPR(pr.ID, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", msg) })
	fh.f.work(trialRepo, 5, registry.PRWorkHeld, 1, nil)
	fh.loopRecord(msg)
	const answer = "the factory lifted the attention of zhuravel/trial#5: you did what the fixer left"
	fh.answerAll(registry.RequestDone, answer)
	acts := newScreenActions(fh.c)
	defer acts.Close()
	const older = "fix: 1 finding needs your call: /state/reviews/factory-fix/fix/1/c3c3c3c/fx-fixer.md"
	_, err := acts.FixDone(context.Background(), shopRef, attentionSum(older))
	if err == nil || err.Error() != "PR #5 needs you for something else since you looked: `magnum status zhuravel/trial#5` says what; nothing changed" {
		t.Errorf("d on a row read before the attention changed returned %v", err)
	}
	if reqs := fh.freqs(); len(reqs) != 0 {
		t.Fatalf("a changed attention queued %v", freqKinds(reqs))
	}
	res, err := acts.FixDone(context.Background(), shopRef, attentionSum(msg))
	if err != nil || !strings.Contains(res.Text, answer) {
		t.Fatalf("fix --done returned %q, %v (%s)", res.Text, err, fh.errb.String())
	}
	reqs := fh.freqs()
	if len(reqs) != 1 || reqs[0].Kind != factory.ReqFixDone {
		t.Fatalf("the factory's requests %v", freqKinds(reqs))
	}
	if p := actDecode[factory.FixDonePayload](t, reqs[0].Payload); p.Seen != msg || p.DryRun || p.Surface != screenSurface {
		t.Errorf("payload = %+v, want Seen the attention the row showed", p)
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}
