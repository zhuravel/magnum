package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
)

// factoryHarness is the joint harness of a fix action on a PR the factory
// fixes: magnum's registry and daemon (the act harness: its Kick, Running
// and onSleep) beside the factory's registry at the layout's path
// (fixFactory: the owner rows, the PR work rows and their folders) and a
// fake factory daemon, running as `magnum factory install` trusts it (its
// pidfile's pid in controlSys, work.json naming it), which answers each
// pending request of the factory's between polls with answer, as onSleep
// plays magnum's daemon (magnum, when set, answers magnum's too).
type factoryHarness struct {
	*actHarness
	f      *fixFactory
	fpid   int // the factory daemon's pid (0: none runs)
	fkicks int
	// answer is the factory daemon's answer to request q (nil: none, the
	// request stays pending); magnum plays magnum's daemon at each poll.
	answer func(q registry.Request) (state, result string)
	magnum func(h *actHarness)
}

// shopRef is the PR the factory fixes in these tests, as its requests
// name it.
const shopRef = trialRepo + "#5"

// newFactoryHarness is a factory harness whose factory daemon runs as pid
// 4300, and magnum's as 4242.
func newFactoryHarness(t *testing.T) *factoryHarness {
	t.Helper()
	h := newActHarness(t)
	h.pid = 4242
	fh := &factoryHarness{actHarness: h, f: newFixFactory(t, h.st, h.c.Layout), fpid: 4300}
	controlSys.FactoryPID = func(context.Context, paths.Layout) (int, error) { return fh.fpid, nil }
	controlSys.FactoryKick = func(paths.Layout) (int, error) { fh.fkicks++; return fh.fpid, nil }
	h.factoryRecord(&fakeFactoryDaemon{pid: fh.fpid}, nil)
	h.onSleep = func(*actHarness) { fh.play() }
	return fh
}

// ownPR records PR 5 of trialRepo in state and has the factory fix it.
func (fh *factoryHarness) ownPR(state string) store.PR {
	fh.t.Helper()
	pr := fh.seedPR(trialRepo, 5, state)
	fh.f.own(pr)
	return pr
}

// play answers the requests pending now: the factory's with answer, then
// magnum's with magnum.
func (fh *factoryHarness) play() {
	if fh.answer != nil {
		for _, q := range fh.freqs() {
			if q.State != registry.RequestPending {
				continue
			}
			state, res := fh.answer(q)
			if state == "" {
				continue
			}
			if err := fh.f.reg.CompleteRequest(fh.ctx, q.ID, state, res); err != nil {
				fh.t.Fatal(err)
			}
		}
	}
	if fh.magnum != nil {
		fh.magnum(fh.actHarness)
	}
}

// answerAll has the factory daemon answer every request done with result.
func (fh *factoryHarness) answerAll(state, result string) {
	fh.answer = func(registry.Request) (string, string) { return state, result }
}

// freqs lists every request of the factory's registry, oldest first.
func (fh *factoryHarness) freqs() []registry.Request {
	fh.t.Helper()
	var out []registry.Request
	for id := int64(1); ; id++ {
		q, err := fh.f.reg.RequestByID(fh.ctx, id)
		if errors.Is(err, registry.ErrNotFound) {
			return out
		}
		if err != nil {
			fh.t.Fatal(err)
		}
		out = append(out, q)
	}
}

// kinds are the kinds of reqs, in order.
func freqKinds(reqs []registry.Request) []string {
	out := make([]string, 0, len(reqs))
	for _, q := range reqs {
		out = append(out, q.Kind)
	}
	return out
}

// planResult is the factory daemon's answer to a dry run of kind on the
// shop PR: its plan as JSON on the first line, then its words, the binding
// naming the PR and the kind as boundRequest has it.
func planResult(t *testing.T, kind string, asked factory.FixAsked, text string) string {
	t.Helper()
	asked.Ref, asked.Kind = shopRef, kind
	b, err := json.Marshal(factory.FixPlan{Ref: shopRef, Kind: kind, Asked: asked, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n" + text
}

// dryRun reports whether request q of the factory's asks a dry run.
func dryRun(t *testing.T, q registry.Request) bool {
	t.Helper()
	var p struct{ DryRun bool }
	if err := json.Unmarshal(q.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p.DryRun
}

// loopRecord writes the factory's loop.json of the shop PR with the
// attention its loop's end raised (why, standing; nil: none).
func (fh *factoryHarness) loopRecord(why string) {
	fh.t.Helper()
	l := map[string]any{"started_at": time.Now().Add(-time.Hour), "by": "magnum fix", "ended": "needs_you"}
	if why != "" {
		l["attention"] = map[string]any{"why": why, "cause": "needs_you", "at": time.Now().Add(-time.Minute)}
	}
	fh.f.file(trialRepo, 5, "loop.json", l)
}

// Ruling R1 of T7, amendment C3 of T7c: a fix action on a PR the factory
// fixes needs a factory daemon running as `magnum factory install` trusts
// it (its pidfile's process, and its work record naming that pid). With
// none, or one whose record names another pid (a stale pidfile) or is
// missing, each action refuses saying so and queues nothing: the factory's
// requests table and magnum's stay empty.
func TestAFixActionOnAFactoryPRWithoutAFactoryDaemonQueuesNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(fh *factoryHarness)
	}{
		{"no pidfile", func(fh *factoryHarness) { fh.fpid = 0 }},
		{"a record of another pid", func(fh *factoryHarness) { fh.factoryRecord(&fakeFactoryDaemon{pid: 4299}, nil) }},
		{"no record", func(fh *factoryHarness) {
			if err := os.Remove(fh.c.Layout.FactoryWork()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t)
			fh.ownPR(store.PRReviewed)
			fh.f.work(trialRepo, 5, registry.PRWorkFixing, 1, nil)
			fh.answerAll(registry.RequestDone, "ok")
			tc.setup(fh)
			for _, args := range [][]string{{"fix", shopRef}, {"fix", shopRef, "--off"}, {"fix", shopRef, "--on", "--yes"},
				{"fix", shopRef, "--dry-run"}, {"fix", shopRef, "--ci", "--yes"}, {"fix", shopRef, "--decide", "4322458360=Keep it.", "--yes"},
				{"merge-parent", shopRef, "--yes"}, {"merge-parent", shopRef, "--drop", "--yes"}, {"abort", shopRef}, {"ignore", shopRef}} {
				fh.errb.Reset()
				if code := fh.cmd(args[0], args[1:]...); code != 1 {
					t.Errorf("%v: exit %d, want 1: %s", args, code, fh.errb.String())
				}
				actContains(t, fh.errb.String(), "the factory fixes this PR, and no factory daemon is running: nothing was queued")
			}
			if reqs := fh.freqs(); len(reqs) != 0 {
				t.Errorf("the factory's requests %v, want none queued", freqKinds(reqs))
			}
			if reqs := fh.requests(); len(reqs) != 0 {
				t.Errorf("magnum's requests %+v, want none", reqs)
			}
		})
	}
}

// Ruling R3 of T7: a reader takes an owner row that does not parse as
// magnum's, but an action cannot tell which daemon to ask, so each refuses
// saying that the owner row cannot be read, and sends nothing to either.
func TestAFixActionOnAPRWhoseOwnerRowDoesNotParseRefuses(t *testing.T) {
	fh := newFactoryHarness(t)
	pr := fh.seedPR(trialRepo, 5, store.PRReviewing)
	fh.f.kv(fixwork.KVPRFixOwner(pr.ID), `{"owner":"factory"`)
	fh.answerAll(registry.RequestDone, "ok")
	fh.magnum = func(h *actHarness) { h.completePending(store.RequestDone, "ok") }
	for _, args := range [][]string{{"fix", shopRef, "--yes"}, {"fix", shopRef, "--off", "--yes"}, {"fix", shopRef, "--done", "--yes"},
		{"fix", shopRef, "--ci", "--yes"}, {"merge-parent", shopRef, "--yes"}, {"abort", shopRef}, {"ignore", shopRef}} {
		fh.errb.Reset()
		if code := fh.cmd(args[0], args[1:]...); code != 1 {
			t.Errorf("%v: exit %d, want 1: %s", args, code, fh.errb.String())
		}
		actContains(t, fh.errb.String(), shopRef+": who fixes this PR cannot be read: its owner row does not parse",
			"nothing was sent to either daemon")
	}
	if reqs := fh.freqs(); len(reqs) != 0 {
		t.Errorf("the factory's requests %v, want none", freqKinds(reqs))
	}
	if reqs := fh.requests(); len(reqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", reqs)
	}
}

// A request the factory daemon has not answered within the sender's wait
// stays queued (amendment C4 of T7c): the command says so, that it runs
// when the factory takes it and expires at the factory's TTL, and that
// `magnum status` shows what it did; nothing is withdrawn, nothing is said
// to be done.
func TestAFactoryRequestNotAnsweredInTimeStaysQueuedAndSaysSo(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	if code := fh.cmd("fix", shopRef, "--off", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	actContains(t, fh.out.String(), "the factory daemon (pid 4300) has not answered request 1 (fix_off) within 10s: it stays queued and runs when "+
		"the factory takes it, unless it expires 30 minutes after it was queued (`magnum status zhuravel/trial#5` shows what it did)")
	if reqs := fh.freqs(); len(reqs) != 1 || reqs[0].State != registry.RequestPending {
		t.Fatalf("the factory's requests %+v, want the switch still pending", reqs)
	}
	if strings.Contains(fh.out.String(), "no longer fixes") {
		t.Errorf("an unanswered switch was said to be done:\n%s", fh.out.String())
	}
}

// A factory daemon that stopped between the check and the kick answers no
// kick: the request is withdrawn (failed, saying why) and the action
// refuses as with no daemon, as magnum's NeedDaemon send withdraws its own.
func TestAFactoryDaemonThatStoppedSinceTheCheckGetsItsRequestWithdrawn(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.d.FactoryRunning = func(context.Context) (int, error) { return 4300, nil }
	fh.fpid = 0
	if code := fh.cmd("fix", shopRef, "--yes"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	actContains(t, fh.errb.String(), "no factory daemon is running: nothing was queued")
	if reqs := fh.freqs(); len(reqs) != 1 || reqs[0].State != registry.RequestFailed || reqs[0].Result != "no factory daemon answered, so nothing runs it" {
		t.Fatalf("the factory's requests %+v, want the fix withdrawn", reqs)
	}
}

// `magnum fix --done` on a PR the factory fixes goes to who raised the
// attention it lifts: the attention the factory's loop raised and that
// still stands (its loop.json names it) goes to the factory's ReqFixDone,
// Seen the attention as magnum stores it; magnum's own attention from
// before the flip stays magnum's (its fix request, which engine/fix.go
// lifts on such a PR), and so does a raise of the factory's that magnum
// refused (it kept its own) or that you lifted, and no attention at all
// (magnum says the PR needs nothing of you).
func TestFixDoneOnAFactoryPRGoesToWhoRaisedTheAttention(t *testing.T) {
	const factoryRaise = "fix: 1 finding needs your call (5808905525 description): /state/reviews/factory-fix/fix/1/c3c3c3c/fx-fixer.md"
	const magnumRaise = "fix: 1 finding needs your call (5808905000 description): /state/reviews/zhuravel/trial/5/abc1234/claude-fix.md"
	for _, tc := range []struct {
		name, attention, raised string
		edit                    func(l map[string]any)
		factory                 bool
		record                  string // loop.json as written, when set
	}{
		{"the factory's raise", factoryRaise, factoryRaise, nil, true, ""},
		{"magnum's own from before the flip", magnumRaise, factoryRaise, nil, false, ""},
		{"a raise magnum refused", factoryRaise, factoryRaise, func(l map[string]any) { l["refused"] = "PR #5 needs you for something else" }, false, ""},
		{"a raise you lifted", factoryRaise, factoryRaise, func(l map[string]any) { l["lifted"] = time.Now() }, false, ""},
		{"no attention", "", factoryRaise, nil, false, ""},
		{"a loop record that does not read", factoryRaise, factoryRaise, nil, false, "{not json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t)
			pr := fh.ownPR(store.PRNeedsAttention)
			fh.setPR(pr.ID, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", tc.attention) })
			fh.f.work(trialRepo, 5, registry.PRWorkHeld, 1, nil)
			a := map[string]any{"why": tc.raised, "cause": "needs_you", "at": time.Now().Add(-time.Minute)}
			if tc.edit != nil {
				tc.edit(a)
			}
			var record any = map[string]any{"started_at": time.Now().Add(-time.Hour), "ended": "needs_you", "attention": a}
			if tc.record != "" {
				record = tc.record
			}
			fh.f.file(trialRepo, 5, "loop.json", record)
			fh.answerAll(registry.RequestDone, "the factory lifted the attention of "+shopRef)
			fh.magnum = func(h *actHarness) { h.completePending(store.RequestDone, "PR #5 is back to reviewed") }
			if code := fh.cmd("fix", shopRef, "--done", "--yes"); code != 0 {
				t.Fatalf("exit %d: %s", code, fh.errb.String())
			}
			freqs, mreqs := fh.freqs(), fh.requests()
			if !tc.factory {
				if len(freqs) != 0 || len(mreqs) != 1 || mreqs[0].Kind != engine.ReqFix {
					t.Fatalf("the factory's %v and magnum's %+v, want magnum's fix request alone", freqKinds(freqs), mreqs)
				}
				if p := actDecode[engine.FixPayload](t, mreqs[0].Payload); !p.Done || p.Seen != tc.attention {
					t.Errorf("magnum's payload %+v", p)
				}
				return
			}
			if len(mreqs) != 0 || len(freqs) != 1 || freqs[0].Kind != factory.ReqFixDone {
				t.Fatalf("the factory's %v and magnum's %+v, want the factory's done alone", freqKinds(freqs), mreqs)
			}
			if p := actDecode[factory.FixDonePayload](t, freqs[0].Payload); p.Seen != tc.attention || p.PRRef != (factory.PRRef{Repo: trialRepo, Number: 5}) ||
				p.DryRun || p.Surface != "cli" {
				t.Errorf("the factory's payload %+v", p)
			}
		})
	}
}

// `magnum fix --done` and the screens' d on a PR the factory fixes that
// needs you for the look's raise (attention.LookRaiseText: items fix loops
// left open on GitHub) say how the look lifts it (attention.LookLift), in
// the CLI, with nothing sent to either daemon: whoever's look raised it
// (the factory's, which magnum marked as the factory's, or magnum's own
// before the flip), a dry run alike, and with no factory daemon running.
// The refusal is the factory's PRs' alone, and only while the PR needs
// you: a PR magnum fixes keeps magnum's path, whose daemon refuses it in
// its own words, and so does one that needs you no longer.
func TestFixDoneOnTheLooksRaiseOfAFactoryPRSaysHowTheLookLiftsIt(t *testing.T) {
	raise := attention.LookRaiseText(2, []string{"https://github.com/zhuravel/trial/pull/5#discussion_r101",
		"https://github.com/zhuravel/trial/pull/5#discussion_r102"})
	const lifted = "PR #5 is back to reviewed"
	setup := func(t *testing.T, state string, own bool) (*factoryHarness, store.PR) {
		t.Helper()
		fh := newFactoryHarness(t)
		pr := fh.seedPR(trialRepo, 5, state)
		if own {
			fh.f.own(pr)
			fh.f.work(trialRepo, 5, registry.PRWorkIdle, 1, nil)
			fh.loopRecord("")
		}
		fh.setPR(pr.ID, state, func(u *store.PRUpdate) { u.Set("last_error", raise) })
		fh.answerAll(registry.RequestDone, "the factory lifted the attention of "+shopRef)
		fh.magnum = func(h *actHarness) { h.completePending(store.RequestDone, lifted) }
		return fh, pr
	}
	for _, tc := range []struct {
		name string
		edit func(fh *factoryHarness, pr store.PR)
	}{
		{"the factory's look", func(fh *factoryHarness, pr store.PR) {
			fh.f.kv(fmt.Sprintf("pr.%d.attention_by", pr.ID), map[string]any{"by": "factory", "message": raise, "at": time.Now()})
		}},
		{"magnum's own look from before the flip", nil},
		{"no factory daemon", func(fh *factoryHarness, _ store.PR) { fh.fpid = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh, pr := setup(t, store.PRNeedsAttention, true)
			if tc.edit != nil {
				tc.edit(fh, pr)
			}
			for _, args := range [][]string{{"--done", "--yes"}, {"--done", "--dry-run"}} {
				fh.out.Reset()
				fh.errb.Reset()
				if code := fh.cmd("fix", append([]string{shopRef}, args...)...); code != 1 {
					t.Errorf("%v: exit %d, want 1: %s%s", args, code, fh.out.String(), fh.errb.String())
				}
				actContains(t, fh.errb.String(), shopRef+": it needs you for items fix loops left open on GitHub, which `magnum fix --done` does "+
					"not take: "+attention.LookLift+"; nothing was sent to either daemon")
			}
			acts := newScreenActions(fh.c)
			defer acts.Close()
			if _, err := acts.FixDone(context.Background(), shopRef, attentionSum(raise)); err == nil || !strings.Contains(err.Error(), attention.LookLift) {
				t.Errorf("d returned %v, want the look's way to lift it", err)
			}
			if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 0 || len(mreqs) != 0 {
				t.Errorf("the factory's requests %v and magnum's %+v, want none", freqKinds(freqs), mreqs)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		state string
		own   bool
	}{
		{"a PR magnum fixes", store.PRNeedsAttention, false},
		{"a PR that needs you no longer", store.PRReviewed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh, _ := setup(t, tc.state, tc.own)
			if code := fh.cmd("fix", shopRef, "--done", "--yes"); code != 0 || strings.Contains(fh.errb.String(), attention.LookLift) {
				t.Fatalf("exit %d: %s", code, fh.errb.String())
			}
			if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 0 || len(mreqs) != 1 || mreqs[0].Kind != engine.ReqFix {
				t.Fatalf("the factory's requests %v and magnum's %+v, want magnum's fix request alone", freqKinds(freqs), mreqs)
			}
		})
	}
}

// Ruling R4 of T7: `magnum ignore` on a PR the factory fixes whose loop is
// a target sends the factory's stop of its loop first, then magnum's
// ignore; never a silent half. Both done: exit 0 with both answers. The
// factory refusing its stop: exit 1, saying the loop was not stopped and
// magnum's ignore not sent, with nothing queued in magnum's registry. The
// factory's stop done and magnum's ignore refused: exit 1, saying the loop
// is stopped and the PR not ignored, and how to finish it. A loop that is
// idle (its record readable) needs no stop: the ignore is magnum's alone.
func TestIgnoreOnAFactoryPRStopsItsLoopAndNeverLeavesASilentHalf(t *testing.T) {
	const stopped = "stopped the fix loop on zhuravel/trial#5"
	setup := func(t *testing.T, phase string) *factoryHarness {
		t.Helper()
		fh := newFactoryHarness(t)
		fh.ownPR(store.PRReviewed)
		fh.f.work(trialRepo, 5, phase, 1, nil)
		return fh
	}
	t.Run("both halves", func(t *testing.T) {
		fh := setup(t, registry.PRWorkFixing)
		fh.answerAll(registry.RequestDone, stopped)
		fh.magnum = func(h *actHarness) {
			h.completePending(store.RequestDone, "ignored talkable/talkable#5: sessions parked, PR ineligible")
		}
		if code := fh.cmd("ignore", shopRef); code != 0 {
			t.Fatalf("exit %d: %s", code, fh.errb.String())
		}
		actContains(t, fh.out.String(), stopped, "PR ineligible")
		actContains(t, fh.errb.String(), "asked the factory daemon (pid 4300) to stop the fix loop of zhuravel/trial#5 (request 1)")
		if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 1 || freqs[0].Kind != factory.ReqFixStop || len(mreqs) != 1 ||
			mreqs[0].Kind != engine.ReqIgnore {
			t.Fatalf("the factory's %v and magnum's %+v, want the stop, then the ignore", freqKinds(freqs), mreqs)
		}
		if p := actDecode[factory.FixStopPayload](t, fh.freqs()[0].Payload); p.Repo != trialRepo || p.Number != 5 || p.Surface != "cli" {
			t.Errorf("the stop's payload %+v", p)
		}
	})
	t.Run("the factory refuses its stop", func(t *testing.T) {
		fh := setup(t, registry.PRWorkFixing)
		fh.answerAll(registry.RequestFailed, "the fixer of zhuravel/trial#5 could not be parked (herdr: no answer): its loop runs on")
		if code := fh.cmd("ignore", shopRef); code != 1 {
			t.Fatalf("exit %d, want 1", code)
		}
		actContains(t, fh.errb.String(), "magnum ignore: the factory did not stop the fix loop of zhuravel/trial#5: the fixer of "+
			"zhuravel/trial#5 could not be parked (herdr: no answer): its loop runs on; magnum's ignore of zhuravel/trial#5 was not sent")
		if mreqs := fh.requests(); len(mreqs) != 0 {
			t.Fatalf("magnum's requests %+v, want no ignore after the factory's refusal", mreqs)
		}
	})
	t.Run("no factory daemon", func(t *testing.T) {
		fh := setup(t, registry.PRWorkReviewing)
		fh.fpid = 0
		if code := fh.cmd("ignore", shopRef); code != 1 {
			t.Fatalf("exit %d, want 1", code)
		}
		actContains(t, fh.errb.String(), "the factory's fix loop of zhuravel/trial#5 was not stopped: the factory fixes this PR, and no factory "+
			"daemon is running: nothing was queued (`magnum factory install` loads it); magnum's ignore of zhuravel/trial#5 was not sent")
		if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 0 || len(mreqs) != 0 {
			t.Fatalf("the factory's %v and magnum's %+v, want nothing queued", freqKinds(freqs), mreqs)
		}
	})
	t.Run("magnum refuses its ignore", func(t *testing.T) {
		fh := setup(t, registry.PRWorkFixing)
		fh.answerAll(registry.RequestDone, stopped)
		fh.magnum = func(h *actHarness) {
			h.completePending(store.RequestFailed, "PR #5 cannot be muted: the registry is busy")
		}
		if code := fh.cmd("ignore", shopRef); code != 1 {
			t.Fatalf("exit %d, want 1", code)
		}
		actContains(t, fh.out.String(), stopped)
		actContains(t, fh.errb.String(), "magnum ignore: the factory's fix loop of zhuravel/trial#5 is stopped, but magnum's ignore of it did not "+
			"happen (PR #5 cannot be muted: the registry is busy): `magnum ignore zhuravel/trial#5` again finishes it")
	})
	t.Run("an idle loop", func(t *testing.T) {
		fh := setup(t, registry.PRWorkIdle)
		fh.loopRecord("")
		fh.fpid = 0 // no factory daemon is needed for magnum's half alone
		fh.magnum = func(h *actHarness) { h.completePending(store.RequestDone, "ignored zhuravel/trial#5") }
		if code := fh.cmd("ignore", shopRef); code != 0 {
			t.Fatalf("exit %d: %s", code, fh.errb.String())
		}
		if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 0 || len(mreqs) != 1 || mreqs[0].Kind != engine.ReqIgnore {
			t.Fatalf("the factory's %v and magnum's %+v, want magnum's ignore alone", freqKinds(freqs), mreqs)
		}
	})
	t.Run("as JSON", func(t *testing.T) {
		fh := setup(t, registry.PRWorkFixing)
		fh.answerAll(registry.RequestDone, stopped)
		fh.magnum = func(h *actHarness) { h.completePending(store.RequestDone, "ignored zhuravel/trial#5") }
		if code := fh.cmd("ignore", shopRef, "--json"); code != 0 {
			t.Fatalf("exit %d: %s", code, fh.errb.String())
		}
		var doc stopFactoryJSON
		if err := json.Unmarshal(fh.out.Bytes(), &doc); err != nil {
			t.Fatalf("%v: %s", err, fh.out.String())
		}
		if len(doc.Requests) != 2 || doc.Requests[0].Daemon != "factory" || doc.Requests[0].Kind != factory.ReqFixStop ||
			doc.Requests[1].Daemon != "" || doc.Requests[1].Kind != engine.ReqIgnore || doc.Error != "" {
			t.Errorf("json %+v, want the factory's stop, then magnum's ignore", doc)
		}
	})
}

// P3-3 of T7c's review, amendment N3 of T7d: with [factory] fix = "off" the
// factory refuses every PR request, its stop of a loop that rests (held,
// queued, reviewing) among them (factory.FixOffRefusal). `magnum ignore`
// and `magnum abort` of such a loop keep T7c's whole refusal: exit 1, and
// nothing of magnum's is sent, since magnum's ignore alone would leave the
// factory's queued fix or next cycle to start on the ignored PR once fix
// is on, and a loop in reviewing to wait on its re-review; the refusal
// names the way out: `magnum mute` stops magnum's reviews now, and ignore
// or abort works once fix is on. A refusal of another kind, the words of a
// factory of another build among them, carries no such words.
func TestIgnoreAndAbortOfAFactoryLoopWhileFixIsOffNameTheWayOut(t *testing.T) {
	const wayOut = "; `magnum mute zhuravel/trial#5` stops magnum's reviews now; `magnum ignore zhuravel/trial#5` (or abort) works once " +
		"[factory] fix is on"
	for _, tc := range []struct {
		name, cmd, phase, answer string
		round                    bool // magnum's own round in flight, which abort would abort too
		wayOut                   bool
	}{
		{name: "ignore of a held loop", cmd: "ignore", phase: registry.PRWorkHeld, answer: factory.FixOffRefusal, wayOut: true},
		{name: "abort of a held loop", cmd: "abort", phase: registry.PRWorkHeld, answer: factory.FixOffRefusal, round: true, wayOut: true},
		{name: "abort of a queued fix", cmd: "abort", phase: registry.PRWorkQueued, answer: factory.FixOffRefusal, wayOut: true},
		{name: "ignore of a loop in reviewing", cmd: "ignore", phase: registry.PRWorkReviewing, answer: factory.FixOffRefusal, wayOut: true},
		{name: "another refusal", cmd: "ignore", phase: registry.PRWorkHeld,
			answer: "the fixer of zhuravel/trial#5 could not be parked (herdr: no answer): its loop runs on"},
		{name: "a factory of another build", cmd: "ignore", phase: registry.PRWorkHeld,
			answer: `the factory does not fix PRs yet: [factory] fix is "off", so nothing was done`}, // a build before the lift
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t)
			state := store.PRReviewed
			if tc.round {
				state = store.PRReviewing
			}
			fh.ownPR(state)
			fh.f.work(trialRepo, 5, tc.phase, 1, nil)
			fh.answerAll(registry.RequestFailed, tc.answer)
			fh.magnum = func(h *actHarness) { h.completePending(store.RequestDone, "done") }
			if code := fh.cmd(tc.cmd, shopRef); code != 1 {
				t.Fatalf("exit %d, want 1: %s%s", code, fh.out.String(), fh.errb.String())
			}
			actContains(t, fh.errb.String(), "magnum "+tc.cmd+": the factory did not stop the fix loop of zhuravel/trial#5: "+tc.answer)
			if got := strings.Contains(fh.errb.String(), wayOut); got != tc.wayOut {
				t.Errorf("the way out named %v, want %v:\n%s", got, tc.wayOut, fh.errb.String())
			}
			if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 1 || freqs[0].Kind != factory.ReqFixStop || len(mreqs) != 0 {
				t.Fatalf("the factory's %v and magnum's %+v, want the factory's stop alone, nothing of magnum's", freqKinds(freqs), mreqs)
			}
		})
	}
}

// Amendment C1 of T7c (carry-over 4, the CLI half): `magnum abort` takes a
// PR the factory fixes as a target when its loop's record does not read,
// though its work is idle and magnum's PR is reviewed, so FixBad's
// "`magnum abort` clears it" holds: the factory's stop goes out, and the
// stop, which moves the record aside (T7b, its daemon half: the factory
// package's TestTheStopClearsAnUnreadableLoopRecordOfAnIdleWork), leaves a
// loop the readers no longer call unreadable.
func TestAbortReachesAFactoryLoopWhoseRecordDoesNotRead(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.f.work(trialRepo, 5, registry.PRWorkIdle, 1, nil)
	record := fh.f.file(trialRepo, 5, "loop.json", "{not json")
	if loop := readShopLoop(t, fh); loop.Unread == "" {
		t.Fatal("the loop record reads before the stop")
	}
	aside := record + ".unread-20261003T120000Z"
	fh.answer = func(q registry.Request) (string, string) {
		if q.Kind != factory.ReqFixStop {
			return registry.RequestFailed, "unexpected " + q.Kind
		}
		if err := os.Rename(record, aside); err != nil { // the factory's stopIdle: loopAside
			t.Error(err)
		}
		return registry.RequestDone, "no fix loop runs on " + shopRef + "; the fix loop's unreadable record is cleared: moved aside to " + aside
	}
	if code := fh.cmd("abort", shopRef); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 1 || freqs[0].Kind != factory.ReqFixStop || len(mreqs) != 0 {
		t.Fatalf("the factory's %v and magnum's %+v, want the factory's stop alone", freqKinds(freqs), mreqs)
	}
	actContains(t, fh.out.String(), "the fix loop's unreadable record is cleared: moved aside to "+aside)
	if _, err := os.Stat(filepath.Join(filepath.Dir(record), filepath.Base(aside))); err != nil {
		t.Errorf("the record was not moved aside: %v", err)
	}
	if loop := readShopLoop(t, fh); loop.Unread != "" {
		t.Errorf("after the stop the loop says %q, want it readable", loop.Unread)
	}
}

// readShopLoop is the factory's loop of the shop PR as the readers read it.
func readShopLoop(t *testing.T, fh *factoryHarness) factoryread.FixLoop {
	t.Helper()
	loops, err := factoryread.ReadFixLoops(fh.ctx, fh.c.Layout, []factoryread.PR{{Repo: trialRepo, Number: 5}})
	if err != nil {
		t.Fatal(err)
	}
	loop, _ := loops.Of(trialRepo, 5)
	return loop
}

// `magnum abort` on a PR the factory fixes stops its loop in any phase but
// idle with the factory's stop, which takes back the re-review it forced
// itself; magnum's abort goes too only for a round of magnum's that is not
// that re-review (an automatic review in flight beside a fix held in line);
// with the factory's loop idle, a round of magnum's is aborted as on any
// PR, and with neither, nothing is sent.
func TestAbortOnAFactoryPRStopsItsLoopAndAbortsOnlyMagnumsOwnRound(t *testing.T) {
	for _, tc := range []struct {
		name, phase, state string
		want               []string
	}{
		{"its fixer at work", registry.PRWorkFixing, store.PRReviewed, []string{factory.ReqFixStop}},
		{"its local review", registry.PRWorkLocalReview, store.PRReviewed, []string{factory.ReqFixStop}},
		{"its push", registry.PRWorkPushing, store.PRReviewed, []string{factory.ReqFixStop}},
		{"its re-review", registry.PRWorkReviewing, store.PRRereviewPending, []string{factory.ReqFixStop}},
		{"held for you", registry.PRWorkHeld, store.PRNeedsAttention, []string{factory.ReqFixStop}},
		{"a fix in line beside magnum's round", registry.PRWorkQueued, store.PRReviewing, []string{factory.ReqFixStop, engine.ReqAbort}},
		{"idle beside magnum's round", registry.PRWorkIdle, store.PRReviewing, []string{engine.ReqAbort}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t)
			fh.ownPR(tc.state)
			fh.f.work(trialRepo, 5, tc.phase, 1, nil)
			fh.loopRecord("")
			fh.answerAll(registry.RequestDone, "stopped the fix loop on "+shopRef)
			fh.magnum = func(h *actHarness) { h.completePending(store.RequestDone, "aborted zhuravel/trial#5") }
			if code := fh.cmd("abort", shopRef); code != 0 {
				t.Fatalf("exit %d: %s", code, fh.errb.String())
			}
			got := freqKinds(fh.freqs())
			for _, q := range fh.requests() {
				got = append(got, q.Kind)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("requests %v, want %v", got, tc.want)
			}
		})
	}
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.f.work(trialRepo, 5, registry.PRWorkIdle, 1, nil)
	fh.loopRecord("")
	if code := fh.cmd("abort", shopRef); code != 1 {
		t.Fatalf("an idle loop and no round: exit %d", code)
	}
	actContains(t, fh.errb.String(), "no review of zhuravel/trial#5 is running or queued (state reviewed)")
	if len(fh.freqs()) != 0 || len(fh.requests()) != 0 {
		t.Error("asked a daemon although nothing runs")
	}
}

// --drop-push stays magnum's on a PR the factory fixes (the arbiter's
// record of a fixer's push before the flip, which the morning list names):
// its request goes to magnum's daemon, and the factory's registry gets
// nothing.
func TestDropPushOnAFactoryPRStaysMagnums(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.answerAll(registry.RequestDone, "ok")
	fh.magnum = func(h *actHarness) {
		h.completePending(store.RequestDone, "dropped the record of the fixer's push on zhuravel/trial#5")
	}
	if code := fh.cmd("fix", shopRef, "--drop-push", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 0 || len(mreqs) != 1 || !actDecode[engine.FixPayload](t, mreqs[0].Payload).DropPush {
		t.Fatalf("the factory's %v and magnum's %+v, want magnum's drop-push alone", freqKinds(freqs), mreqs)
	}
}

// --done on a PR the factory fixes that needs nothing of you in magnum's
// registry, whose factory loop kept no attention either, goes to magnum's
// daemon, which says the PR needs nothing of you: the factory's loop is
// read once, for an attention it kept (factoryKept), and nothing of it is
// the factory's raise.
func TestFixDoneWithNoAttentionAndNoneTheFactoryKeptGoesToMagnum(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.f.work(trialRepo, 5, registry.PRWorkHeld, 1, nil)
	fh.loopRecord("")
	reads := countLoopReads(t)
	fh.magnum = func(h *actHarness) { h.completePending(store.RequestFailed, "PR #5 needs nothing of you (reviewed)") }
	if code := fh.cmd("fix", shopRef, "--done", "--yes"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if len(*reads) != 1 {
		t.Errorf("--done with no attention read the factory's loops %d times, want once, for an attention it kept", len(*reads))
	}
	if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 0 || len(mreqs) != 1 {
		t.Fatalf("the factory's %v and magnum's %+v, want magnum's done alone", freqKinds(freqs), mreqs)
	}
}

// keptRaise is the attention the factory kept itself at the end of a loop
// on the trial PR (a failed run), as its loop.json has it.
const keptRaise = "the fixer of the loop on zhuravel/trial#5 failed (its run ended with no report): `magnum fix zhuravel/trial#5` " +
	"starts a new loop"

// keptLoop writes the trial PR's loop record held for you with keptRaise,
// kept by the factory at its head (edit changes the attention).
func (fh *factoryHarness) keptLoop(edit func(a map[string]any)) {
	fh.t.Helper()
	a := map[string]any{"why": keptRaise, "cause": "failed", "at": time.Now().Add(-time.Minute), "kept": "abc1234def5678"}
	if edit != nil {
		edit(a)
	}
	fh.f.file(trialRepo, 5, "loop.json", map[string]any{"started_at": time.Now().Add(-time.Hour), "ended": "failed", "attention": a})
}

// `magnum fix --done` on a PR the factory fixes whose row in magnum's
// registry holds no attention (an ineligible PR of a manual repository,
// whose row takes none of the factory's) goes to the factory when its loop
// kept an attention that stands (held for you, not lifted), whatever its
// cause, with that attention as magnum would store it as the one you saw,
// and says it before the y/N; magnum's daemon, which would answer that the
// PR needs nothing of you, is asked nothing. A kept attention you lifted,
// one of a loop that is no longer held for you, and any while magnum's row
// needs you (that attention is the one --done lifts) stay magnum's. Mutant:
// today's route by magnum's row (factoryRaised alone).
func TestFixDoneOnAnAttentionTheFactoryKeptGoesToTheFactory(t *testing.T) {
	seen := fixwork.AttentionMessage(keptRaise)
	for _, tc := range []struct {
		name, state, phase string
		edit               func(a map[string]any)
		factory            bool
	}{
		{"kept, held for you", store.PRIneligible, registry.PRWorkHeld, nil, true},
		{"kept, magnum's row reviewed since", store.PRReviewed, registry.PRWorkHeld, nil, true},
		{"kept and lifted", store.PRIneligible, registry.PRWorkHeld, func(a map[string]any) { a["lifted"] = time.Now() }, false},
		{"kept, a fix of yours in line", store.PRIneligible, registry.PRWorkQueued, nil, false},
		{"kept, magnum's row needs you", store.PRNeedsAttention, registry.PRWorkHeld, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFactoryHarness(t)
			pr := fh.ownPR(tc.state)
			mine := "fix: 1 finding needs your call (5808905000 description): /state/reviews/zhuravel/trial/5/abc1234/claude-fix.md"
			if tc.state == store.PRNeedsAttention {
				fh.setPR(pr.ID, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", mine) })
			}
			fh.f.work(trialRepo, 5, tc.phase, 1, nil)
			fh.keptLoop(tc.edit)
			fh.answerAll(registry.RequestDone, "you did what the fixer's loop left on "+shopRef+": the factory lifts the attention it kept, "+
				"with no new round")
			fh.magnum = func(h *actHarness) { h.completePending(store.RequestFailed, "PR #5 needs nothing of you (ineligible)") }
			code := fh.cmd("fix", shopRef, "--done", "--yes")
			freqs, mreqs := fh.freqs(), fh.requests()
			if !tc.factory {
				if len(freqs) != 0 || len(mreqs) != 1 || mreqs[0].Kind != engine.ReqFix {
					t.Fatalf("exit %d: the factory's %v and magnum's %+v, want magnum's fix request alone", code, freqKinds(freqs), mreqs)
				}
				return
			}
			if code != 0 || len(mreqs) != 0 || len(freqs) != 1 || freqs[0].Kind != factory.ReqFixDone {
				t.Fatalf("exit %d (%s): the factory's %v and magnum's %+v, want the factory's done alone", code, fh.errb.String(),
					freqKinds(freqs), mreqs)
			}
			if p := actDecode[factory.FixDonePayload](t, freqs[0].Payload); p.Seen != seen || p.PRRef != (factory.PRRef{Repo: trialRepo, Number: 5}) ||
				p.DryRun {
				t.Errorf("the factory's payload %+v, want the kept attention as the one you saw", p)
			}
			if out := fh.out.String(); !strings.Contains(out, "  needs you: "+seen) || !strings.Contains(out, "the factory lifts the attention it kept") {
				t.Errorf("stdout %q, want the kept attention, then the factory's answer", out)
			}
		})
	}
}

// A factory registry the readers cannot read leaves the factory's loop of a
// PR it fixes unknown: `magnum abort` takes it as a target and asks the
// factory's stop, since only the factory can tell, and its stop of no loop
// changes nothing.
func TestAbortOnAFactoryPRWhoseLoopsCannotBeReadAsksTheFactorysStop(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	prev := readFactoryLoops
	readFactoryLoops = func(context.Context, paths.Layout, []factoryread.PR) (*factoryread.FixLoops, error) {
		return nil, errors.New("database is locked")
	}
	t.Cleanup(func() { readFactoryLoops = prev })
	fh.answerAll(registry.RequestDone, "no fix loop runs on "+shopRef)
	if code := fh.cmd("abort", shopRef); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 1 || freqs[0].Kind != factory.ReqFixStop || len(mreqs) != 0 {
		t.Fatalf("the factory's %v and magnum's %+v, want the factory's stop alone", freqKinds(freqs), mreqs)
	}
}

// A stop the factory daemon has not answered within the command's timeout
// is no half done: `magnum ignore` and `magnum abort` say that it stays
// queued (and expires at the factory's TTL), send nothing of magnum's, and
// exit 1.
func TestAStopTheFactoryHasNotAnsweredSendsNothingOfMagnums(t *testing.T) {
	for _, verb := range []string{"ignore", "abort"} {
		fh := newFactoryHarness(t)
		fh.ownPR(store.PRReviewing)
		fh.f.work(trialRepo, 5, registry.PRWorkQueued, 1, nil)
		fh.magnum = func(h *actHarness) { h.completePending(store.RequestDone, "ok") }
		if code := fh.cmd(verb, shopRef, "--timeout", "5s"); code != 1 {
			t.Fatalf("%s: exit %d, want 1", verb, code)
		}
		actContains(t, fh.errb.String(), "the factory daemon (pid 4300) has not answered request 1 (fix_stop) within 5s: it stays queued and "+
			"runs when the factory takes it, unless it expires 30 minutes after it was queued", "; magnum's "+verb+" of zhuravel/trial#5 was not sent")
		if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 1 || freqs[0].State != registry.RequestPending || len(mreqs) != 0 {
			t.Fatalf("%s: the factory's %+v and magnum's %+v, want the stop pending alone", verb, freqs, mreqs)
		}
	}
}
