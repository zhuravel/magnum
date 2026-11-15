package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// localSkill is the judge skill the rig's daemon reads, and the one the
// factory's local rounds ran with unless a row says otherwise.
const localSkill = "# the judge skill, as this build loaded it\n"

// localReviewerText is in the local round's reviewer report, and in no
// prompt.
const localReviewerText = "## Findings\nnone: the local reviewer read app/credit.rb"

// localRig is a harness whose PR #2 is the operator's own, reviewed at b1
// and fixed by the factory, which has pushed b2: the factory's re-review of
// the push comes with its local round (ask). The factory's registry is a
// file the daemon's reader reads (factoryCycleReader), and the judge's
// skill a file the rig wrote.
type localRig struct {
	*harness
	reg   *registry.Registry
	task  registry.Task
	reads atomic.Int32 // the reader's calls
	logs  *syncBuffer
}

// newLocalRig builds the rig, applying mods before the engine is made.
func newLocalRig(t *testing.T, mods ...func(*harness)) *localRig {
	t.Helper()
	r := &localRig{logs: &syncBuffer{}}
	h := newHarness(t, append([]func(*harness){func(h *harness) {
		read := factoryCycleReader(h.layout.FactoryDB())
		h.d.FactoryCycleOf = func(ctx context.Context, id int64) (factoryread.ReviewCycle, error) {
			r.reads.Add(1)
			return read(ctx, id)
		}
		h.d.Logger = newTeeLogger(t, r.logs)
	}}, mods...)...)
	r.harness = h
	r.writeSkill(localSkill)
	r.reg = registrytest.OpenFile(t, h.layout.FactoryDB(), registry.Options{})
	task, err := r.reg.CreateTask(h.ctx, registry.Task{Prompt: "credit points", Repo: "talkable/talkable"})
	if err != nil {
		t.Fatal(err)
	}
	r.task = task
	return r
}

// writeSkill writes the judge's skill file with text.
func (r *localRig) writeSkill(text string) {
	r.t.Helper()
	path := config.SkillPath(r.judge().Skill, r.layout)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// judge is the judge of PR #2's watch.
func (r *localRig) judge() config.Role {
	r.t.Helper()
	j := judgeAlone(r.cfg.RolesFor(r.cfg.WatchFor("talkable/talkable")))
	if len(j) == 0 {
		r.t.Fatal("no judge")
	}
	return j[0]
}

// judgePromptHash is the hash of the judge's prompt as the factory sends it.
func (r *localRig) judgePromptHash() string {
	r.t.Helper()
	p, err := r.cfg.ResolvePrompt(r.judge().Prompt)
	if err != nil {
		r.t.Fatal(err)
	}
	return p.Hash()
}

// skillSum is the SHA-256 of text, as the factory records a skill.
func skillSum(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// ownPoll polls PR #2, the operator's own, at head d after d.
func ownPoll(h *harness, d time.Duration, head string) {
	h.t.Helper()
	h.advance(d)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: head, author: "zhuravel"})
	h.tick()
}

// reviewedOnly runs PR #2 to its review of b1 and hands it to the factory,
// with no push since: the factory's re-review then asks for the head magnum
// reviewed last.
func (r *localRig) reviewedOnly() {
	r.t.Helper()
	r.open(prSpec{n: 1, head: "base1"})
	r.startup()
	r.tick()
	r.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1", author: "zhuravel"})
	r.tick()
	r.advance(5 * time.Minute)
	r.tick()
	r.wantState(2, store.PRReviewed)
	factoryOwns(r.harness)
}

// pushed runs PR #2 to its review of b1, then to its automatic re-review of
// each of rereviewed, hands it to the factory and polls the factory's push
// of head: a re-review is pending, and the factory's request comes before
// its quiet period ends, as the factory's lease would hold it.
func (r *localRig) pushed(head string, rereviewed ...string) store.PR {
	r.t.Helper()
	r.open(prSpec{n: 1, head: "base1"})
	r.startup()
	r.tick()
	r.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1", author: "zhuravel"})
	r.tick()
	r.advance(5 * time.Minute)
	r.tick()
	r.wantState(2, store.PRReviewed)
	for _, h := range rereviewed {
		ownPoll(r.harness, time.Hour, h)
		r.advance(6 * time.Minute) // past the push quiet period
		r.tick()
		if pr := r.wantState(2, store.PRReviewed); deref(pr.ReviewedSHA) != h {
			r.t.Fatalf("reviewed %q, want the re-review of %s", deref(pr.ReviewedSHA), h)
		}
	}
	factoryOwns(r.harness)
	ownPoll(r.harness, time.Hour, head)
	return r.wantState(2, store.PRRereviewPending)
}

// cycle records a local round of the task in the factory's registry: begun
// on before with skill's hash, ended at after with exit (ended false: it
// runs), and its files in the task's folder as the factory keeps them: the
// result and a report directory with the reviewers' reports and the
// judge's result.
func (r *localRig) cycle(before, after, exit, skill string, ended bool) registry.Cycle {
	r.t.Helper()
	c, err := r.reg.BeginCycle(r.ctx, r.task.ID, before, skill)
	if err != nil {
		r.t.Fatal(err)
	}
	if ended {
		if err := r.reg.EndCycle(r.ctx, c.ID, after, "", exit, 0); err != nil {
			r.t.Fatal(err)
		}
	}
	r.roundFiles(c.N, map[string]string{"claude-review.md": localReviewerText, "codex-judge.json": `{"verdict":"clean"}`})
	return c
}

// workCycle records a fix cycle's local round of PR #2's fix work in the
// factory's registry, begun and ended clean on head with the daemon's
// judge skill, and its files in the PR work's folder as the factory keeps
// them.
func (r *localRig) workCycle(head string) registry.Cycle {
	r.t.Helper()
	w, err := r.reg.EnsurePRWork(r.ctx, "talkable/talkable", 2)
	if err != nil {
		r.t.Fatal(err)
	}
	c, err := r.reg.BeginWorkCycle(r.ctx, w.ID, head, skillSum(localSkill))
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.reg.EndCycle(r.ctx, c.ID, head, "", registry.ExitClean, 0); err != nil {
		r.t.Fatal(err)
	}
	r.roundFilesIn(r.layout.FactoryPRWork("talkable/talkable", 2), c.N, map[string]string{"claude-review.md": localReviewerText,
		"codex-judge.json": `{"verdict":"clean"}`})
	return c
}

// roundFiles writes the files of the task's cycle n in its folder.
func (r *localRig) roundFiles(n int, files map[string]string) {
	r.t.Helper()
	r.roundFilesIn(r.layout.FactoryTaskDir(r.task.ID), n, files)
}

// roundFilesIn writes the files of cycle n in folder dir.
func (r *localRig) roundFilesIn(dir string, n int, files map[string]string) {
	r.t.Helper()
	reports := filepath.Join(dir, "local-review", strconv.Itoa(n)+"-tag", "reviews", "talkable", "talkable", "9000071", "b2")
	if err := os.MkdirAll(reports, 0o700); err != nil {
		r.t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(reports, name), []byte(text), 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	b, err := json.Marshal(map[string]any{"Outcome": "dry_run", "ReportDir": reports, "ResultFile": filepath.Join(reports, "codex-judge.json"),
		"Verdict": "clean", "Counts": []int{0, 0, 0, 0}})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "local-review-"+strconv.Itoa(n)+".json"), b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// localFix is the factory's fix of PR #2 the rig's requests name.
func localFix(head string) fixwork.FixRef { return fixwork.FixRef{Work: 7, Cycle: 1, Head: head} }

// ask sends the factory's re-review of fix with its local round lr (nil:
// none, as an older factory asks) and runs the next tick; it returns the
// request and the round's input.
func (r *localRig) ask(fix fixwork.FixRef, lr *fixwork.LocalRound) (store.Request, pipeline.RoundInput) {
	r.t.Helper()
	before := len(r.rd.all())
	id := r.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}, FixRef: &fix, LocalRound: lr})
	r.handle()
	req := r.request(id)
	if req.State != store.RequestDone {
		r.t.Fatalf("the factory's re-review: %s %q", req.State, deref(req.Result))
	}
	r.tick()
	ins := r.rd.all()
	if len(ins) != before+1 {
		r.t.Fatalf("rounds = %d, want %d: the factory's re-review runs", len(ins), before+1)
	}
	return req, ins[before]
}

// localRound is the request's local round of cycle c at its head, with the
// judge prompt's hash the factory sends.
func (r *localRig) localRound(c registry.Cycle) *fixwork.LocalRound {
	return &fixwork.LocalRound{Cycle: c.ID, SHA: c.HeadBefore, PromptHash: r.judgePromptHash()}
}

// roleNamesOf names in's roles.
func roleNamesOf(in pipeline.RoundInput) []string { return roleNames(in.Roles) }

// wantJudgeAlone fails unless in is the local check: a re-review of the
// judge alone, with the local round as its file's content.
func (r *localRig) wantJudgeAlone(in pipeline.RoundInput, c registry.Cycle) {
	r.t.Helper()
	if in.Kind != pipeline.KindRereview || len(in.Roles) != 1 || !in.Roles[0].Judge {
		r.t.Fatalf("round %s with %v: want a re-review of the judge alone", in.Kind, roleNamesOf(in))
	}
	fr := in.FactoryRound
	if fr == nil || !fr.Check || fr.Why != "" || fr.Cycle != c.ID || fr.SHA != c.HeadBefore || fr.Exit != registry.ExitClean {
		r.t.Fatalf("factory round %+v: want the local check of cycle %d", fr, c.ID)
	}
	if len(fr.Reports) != 2 || fr.Reports[0].Name != "claude-review.md" || string(fr.Reports[0].Data) != localReviewerText ||
		!fr.Reports[1].Judge {
		r.t.Fatalf("factory round's reports %+v: want the reviewer's, then the judge's result", fr.Reports)
	}
	if in.MaxRestarts != 0 || slices.Contains(in.Requested, "claude-review") {
		r.t.Errorf("a local check restarts %d times, reruns %v: want neither", in.MaxRestarts, in.Requested)
	}
}

// wantFullRound fails unless in is a full re-review whose prior round is
// the factory round (why contains why; gone: the registry no longer holds
// it), or, with why "", a plain re-review without one.
func wantFullRound(t *testing.T, in pipeline.RoundInput, why string, gone bool) {
	t.Helper()
	if in.Kind != pipeline.KindRereview || len(in.Roles) < 2 {
		t.Fatalf("round %s with %v: want a full re-review", in.Kind, roleNamesOf(in))
	}
	fr := in.FactoryRound
	switch {
	case why == "" && fr != nil:
		t.Fatalf("factory round %+v: want a plain re-review without one", fr)
	case why == "":
	case fr == nil || fr.Check || !strings.Contains(fr.Why, why) || fr.Gone != gone:
		t.Fatalf("factory round %+v: want the prior round of a full re-review because %q (gone %v)", fr, why, gone)
	case !gone && len(fr.Reports) != 2:
		t.Fatalf("factory round's reports %+v: want the local round's", fr.Reports)
	}
}

// localStart is the data of PR #2's latest round start.
func (r *localRig) localStart() (store.Event, map[string]any) {
	r.t.Helper()
	evs := approvalEvents(r.t, r.harness, 2, "engine.round_start")
	if len(evs) == 0 {
		r.t.Fatal("no round start")
	}
	ev := evs[len(evs)-1]
	return ev, eventData(r.t, ev)
}

// unreadLines counts the log lines that say the factory's local round
// cannot be read.
func (r *localRig) unreadLines() int {
	return strings.Count(r.logs.String(), "the factory's local round cannot be read")
}

// The local check is for the operator's own PRs, which the factory fixes:
// on a colleague's PR the factory's re-review of a push runs as a plain
// forced re-review, as it did before, and reads nothing of the factory's
// local round.
func TestTheLocalCheckRunsOnlyOnOwnPRs(t *testing.T) {
	r := newLocalRig(t)
	r.reviewedPR(2, "b1") // alice's
	factoryOwns(r.harness)
	pollPR(r.harness, time.Hour, 2, "b2")
	r.wantState(2, store.PRRereviewPending)
	c := r.cycle("b2", "b2", registry.ExitClean, skillSum(localSkill), true)
	_, in := r.ask(localFix("b2"), r.localRound(c))
	wantFullRound(t, in, "", false)
	if n := r.reads.Load(); n != 0 {
		t.Errorf("the factory's registry was read %d times for a colleague's PR", n)
	}
	if _, data := r.localStart(); data["local_round"] != nil || data["local_check"] != nil {
		t.Errorf("round start %v names a local round", data)
	}

	own := newLocalRig(t)
	own.pushed("b2")
	oc := own.cycle("b2", "b2", registry.ExitClean, skillSum(localSkill), true)
	_, in = own.ask(localFix("b2"), own.localRound(oc))
	own.wantJudgeAlone(in, oc)
}

// Every other head gets a full re-review whose prior round is the local
// round (local-round.json says why it does not stand in): a round that was
// not clean, one at another head than the factory's push, a judge prompt
// that is not the daemon's (an edit after the build), a skill that is not,
// and a round the registry no longer holds. An older factory, which names
// no local round, gets a plain re-review without the file (L4). Quiet hours
// hold none of them: the factory's re-review is forced (L5).
func TestAnyOtherHeadGetsAFullReReviewWithTheLocalRound(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name   string
		quiet  string // [daemon] quiet_hours from the factory's push on
		head   string // the factory's push
		before string // the head the local round reviewed
		exit   string
		skill  string
		edit   func(r *localRig)
		local  func(r *localRig, c registry.Cycle) *fixwork.LocalRound
		why    string
		gone   bool
		// running: the local round has not ended; moved: the PR's head the
		// checkout finds, past the factory's push; dropped: the local check
		// planned at dispatch is dropped at the checkout.
		running bool
		moved   string
		dropped bool
		// after: the head the local round left ("": the one it reviewed);
		// flow: in place of the review and the factory's push (pushed);
		// setup: after them, before the request; want: in place of the
		// full round's checks.
		after string
		flow  func(r *localRig)
		setup func(r *localRig)
		want  func(t *testing.T, r *localRig, in pipeline.RoundInput)
	}{
		// The local check's guards, a row each (the reviewer's P3-2 on T5b:
		// each mutant named in its row survived the rows above).
		{name: "a clean round that left another head", head: "b2", before: "b2", after: "b9", exit: registry.ExitClean, // lc-headafter
			why: "the local round left b9, not the head it reviewed"},
		{name: "the head magnum reviewed last", head: "b1", before: "b1", exit: registry.ExitClean, // lc-samehead
			flow: func(r *localRig) { r.reviewedOnly() }, dropped: true,
			want: func(t *testing.T, _ *localRig, in pipeline.RoundInput) {
				t.Helper()
				fr := in.FactoryRound
				if !in.SameHead || fr == nil || fr.Check || !strings.Contains(fr.Why, "the head is the one magnum reviewed last") {
					t.Fatalf("same head %v, factory round %+v: want the judge to re-decide its review, the local round its prior round", in.SameHead, fr)
				}
			}},
		{name: "a due full pass", head: "b2", before: "b2", exit: registry.ExitClean, // lc-fullpass
			setup: func(r *localRig) { r.e.setKV(r.ctx, store.KVPRFresh(r.pr(2).ID), store.FreshFullPass) },
			want: func(t *testing.T, _ *localRig, in pipeline.RoundInput) {
				t.Helper()
				fr := in.FactoryRound
				if !in.FullPass || len(in.Roles) < 2 || fr == nil || fr.Check || !strings.Contains(fr.Why, "a full pass of the whole PR is due") || len(fr.Reports) != 2 {
					t.Fatalf("full pass %v with %v, factory round %+v: want the full pass, the local round its prior round", in.FullPass, roleNamesOf(in), fr)
				}
			}},
		{name: "a fresh judge with no review on record", head: "b2", before: "b2", exit: registry.ExitClean, // lc-fresh
			setup: func(r *localRig) {
				pr := r.pr(2) // its review was posted as another login (magnum review --as): none of its identities' to build on
				migRun(r.harness, pr, "run-z", 1, "zhuravel", "zhuravel", deref(pr.LastReviewID), "COMMENTED")
				parkSessions(r.harness, 2)
			}, dropped: true,
			want: func(t *testing.T, _ *localRig, in pipeline.RoundInput) {
				t.Helper()
				fr := in.FactoryRound
				if len(in.Roles) < 2 || fr == nil || fr.Check || !strings.Contains(fr.Why, "its judge starts in a fresh session") {
					t.Fatalf("round %s with %v, factory round %+v: want a full round whose file says why", in.Kind, roleNamesOf(in), fr)
				}
			}},
		{name: "a post-merge review", head: "b2", before: "b2", exit: registry.ExitClean, // lc-postmerge
			setup: func(r *localRig) { r.closeOnGitHub(2, "MERGED", prSpec{n: 1, head: "base1"}) },
			want: func(t *testing.T, r *localRig, in pipeline.RoundInput) {
				t.Helper()
				if !in.PostMerge || in.FactoryRound != nil || len(in.Roles) < 2 {
					t.Fatalf("post-merge %v, factory round %+v, roles %v: want a post-merge review in full, no local round", in.PostMerge, in.FactoryRound,
						roleNamesOf(in))
				}
				if n := r.reads.Load(); n != 0 {
					t.Errorf("the factory's registry was read %d times for a post-merge review", n)
				}
			}},
		// The local round's file is written at the setup, before the roles
		// are trimmed to the judge: a write that fails there runs the round
		// in full (the reviewer's P3-1 on T5b), never the judge alone without it.
		{name: "a file the setup cannot write", head: "b2", before: "b2", exit: registry.ExitClean,
			setup: func(r *localRig) {
				dir := filepath.Join(r.layout.ReviewDir("talkable", "talkable", 2, "b2"), pipeline.FactoryRoundFile, "taken")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					r.t.Fatal(err)
				}
			}, why: "the factory's local round could not be written for its judge", dropped: true},
		{name: "not clean", head: "b2", before: "b2", exit: "", why: "the local round was not clean (the local review went on after it)"},
		{name: "not clean at the cap", head: "b2", before: "b2", exit: registry.ExitCap, why: "the local round was not clean (it ended cap)"},
		{name: "another SHA", head: "b3", before: "b2", exit: registry.ExitClean, why: "the local round reviewed b2, and the factory pushed b3"},
		{name: "another prompt hash", head: "b2", before: "b2", exit: registry.ExitClean,
			edit: func(r *localRig) {
				dir := r.cfg.Pipeline.PromptsDir
				if err := os.MkdirAll(dir, 0o700); err != nil {
					r.t.Fatal(err)
				}
				p, err := r.cfg.ResolvePrompt(r.judge().Prompt)
				if err != nil {
					r.t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, r.judge().Prompt), []byte(p.Text+"\nAn edit after the build.\n"), 0o600); err != nil {
					r.t.Fatal(err)
				}
			}, why: "the local round's judge prompt"},
		{name: "another skill hash", head: "b2", before: "b2", exit: registry.ExitClean, skill: "# an older judge skill\n",
			why: "the local round's judge skill"},
		{name: "a round the registry no longer holds", head: "b2", before: "b2", exit: registry.ExitClean,
			local: func(r *localRig, c registry.Cycle) *fixwork.LocalRound {
				lr := r.localRound(c)
				lr.Cycle = c.ID + 100
				return lr
			}, why: "the factory's registry no longer holds the round", gone: true},
		{name: "an older factory", head: "b2", before: "b2", exit: registry.ExitClean,
			local: func(*localRig, registry.Cycle) *fixwork.LocalRound { return nil }},
		{name: "not clean, in quiet hours", quiet: "09:00-12:00", head: "b2", before: "b2", exit: "", why: "the local round was not clean"},
		{name: "a round that has not ended", head: "b2", before: "b2", running: true, why: "the local round had not ended"},
		{name: "a head the checkout finds past the push", head: "b2", before: "b2", exit: registry.ExitClean, moved: "b3",
			why: "the checkout found b3, which the local round did not review", dropped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLocalRig(t)
			if tc.flow != nil {
				tc.flow(r)
			} else {
				r.pushed(tc.head)
			}
			if tc.moved != "" { // your push on top of the factory's, before its re-review starts
				ownPoll(r.harness, time.Minute, tc.moved)
			}
			r.cfg.Daemon.QuietHours = tc.quiet
			skill := skillSum(localSkill)
			if tc.skill != "" {
				skill = skillSum(tc.skill)
			}
			lr := func(c registry.Cycle) *fixwork.LocalRound { return r.localRound(c) }
			if tc.local != nil {
				lr = func(c registry.Cycle) *fixwork.LocalRound { return tc.local(r, c) }
			}
			c := r.cycle(tc.before, cmp.Or(tc.after, tc.before), tc.exit, skill, !tc.running)
			ask := lr(c) // the factory's hash of its judge prompt, before an edit on magnum's side
			if tc.edit != nil {
				tc.edit(r)
			}
			if tc.setup != nil {
				tc.setup(r)
			}
			_, in := r.ask(localFix(tc.head), ask)
			if tc.want != nil {
				tc.want(t, r, in)
				if got := len(approvalEvents(t, r.harness, 2, "round.local_check_dropped")); got != map[bool]int{true: 1}[tc.dropped] {
					t.Errorf("round.local_check_dropped events = %d, want the drop %v", got, tc.dropped)
				}
				return
			}
			wantFullRound(t, in, tc.why, tc.gone)
			_, data := r.localStart()
			if tc.why != "" && (data["local_check"] != false || !strings.Contains(data["local_full"].(string), tc.why)) {
				t.Errorf("round start %v: want the local round named, in full because %q", data, tc.why)
			}
			if tc.why == "" && data["local_round"] != nil {
				t.Errorf("round start %v names a local round for an older factory's request", data)
			}
			if n := r.unreadLines(); n != 0 {
				t.Errorf("%d unread lines: the round reads", n)
			}
			if got := len(approvalEvents(t, r.harness, 2, "round.local_check_dropped")); got != map[bool]int{true: 1}[tc.dropped] {
				t.Errorf("round.local_check_dropped events = %d, want the drop %v", got, tc.dropped)
			}
		})
	}
}

// A fix cycle's local round is a cycle of the PR's fix work, its files in
// the PR work's folder (B2 of T5a's brief): the local check reads it by its
// id as a task's round, takes its reports from the folder the cycle names,
// and local-round.json names the work.
func TestALocalCheckReadsAPRWorksRoundFromItsFolder(t *testing.T) {
	r := newLocalRig(t)
	r.pushed("b2")
	c := r.workCycle("b2")
	_, in := r.ask(localFix("b2"), r.localRound(c))
	r.wantJudgeAlone(in, c)
	if fr := in.FactoryRound; fr.Work != c.WorkID || fr.Task != 0 || fr.N != c.N {
		t.Fatalf("factory round %+v: want round %d of PR work %d", fr, c.N, c.WorkID)
	}
	if n := r.unreadLines(); n != 0 {
		t.Errorf("%d unread lines for a PR work's round that reads", n)
	}
}

// A local check whose judge paused on a usage limit, and whose turn goes on
// once the pause lifts, is still the local check at its end (the mark half
// of the reviewer's P3-3 on T5b): the one fix.factory_round, written by the
// continue, says local_check, as the round's start said it.
func TestAPausedLocalCheckThatGoesOnKeepsItsMark(t *testing.T) {
	r := newLocalRig(t)
	r.pushed("b2")
	c := r.cycle("b2", "b2", registry.ExitClean, skillSum(localSkill), true)
	r.rd.mu.Lock()
	r.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) { return r.rd.posted(r.ctx, in, 0) }
	r.rd.mu.Unlock()
	pausedReReview(r.harness, pipeline.OutcomeUsageLimit, true)
	_, in := r.ask(localFix("b2"), r.localRound(c))
	r.wantJudgeAlone(in, c)
	r.wantState(2, store.PRPaused)
	if evs := r.fixEvents("fix.factory_round"); len(evs) != 0 {
		t.Fatalf("fix.factory_round at the pause: %+v", evs)
	}
	r.advance(2 * time.Hour) // the pause lifts: the turn continues and posts
	r.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2", author: "zhuravel"})
	r.tick()
	if ins := r.rd.all(); ins[len(ins)-1].Kind != pipeline.KindContinue {
		t.Fatalf("the round after the pause is a %s round, want the continue", ins[len(ins)-1].Kind)
	}
	evs := r.fixEvents("fix.factory_round")
	if len(evs) != 1 {
		t.Fatalf("fix.factory_round events = %d, want the continue's alone", len(evs))
	}
	var data struct {
		Outcome    string `json:"outcome"`
		LocalCheck bool   `json:"local_check"`
	}
	if err := json.Unmarshal(evs[0].Data, &data); err != nil || data.Outcome != pipeline.OutcomePosted || !data.LocalCheck {
		t.Fatalf("fix.factory_round %s (%v): want the local check's posted end, marked local_check", evs[0].Data, err)
	}
}

// The review side fails open: a factory registry that cannot be read (a
// file that is no database), and a single round that cannot be read (its
// result gone from its folder, or no report there), get a full round
// without the local round's file, with one log line each, never a hold or
// a failed round.
func TestAnUnreadableFactoryRegistryGetsAFullRound(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		setup func(r *localRig, c registry.Cycle)
	}{
		{"a registry that is no database", func(r *localRig, _ registry.Cycle) {
			r.reg.Close()
			for _, suffix := range []string{"", "-wal", "-shm"} {
				_ = os.Remove(r.layout.FactoryDB() + suffix)
			}
			if err := os.WriteFile(r.layout.FactoryDB(), []byte("not a database"), 0o600); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"a round whose result is gone", func(r *localRig, c registry.Cycle) {
			if err := os.Remove(filepath.Join(r.layout.FactoryTaskDir(r.task.ID), "local-review-"+strconv.Itoa(c.N)+".json")); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"a round without a reviewer's report", func(r *localRig, c registry.Cycle) {
			dir := r.layout.FactoryTaskDir(r.task.ID)
			if err := os.RemoveAll(filepath.Join(dir, "local-review")); err != nil {
				r.t.Fatal(err)
			}
			r.roundFiles(c.N, map[string]string{"codex-judge.json": "{}"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLocalRig(t)
			r.pushed("b2")
			c := r.cycle("b2", "b2", registry.ExitClean, skillSum(localSkill), true)
			lr := r.localRound(c)
			tc.setup(r, c)
			_, in := r.ask(localFix("b2"), lr)
			wantFullRound(t, in, "", false)
			if n := r.unreadLines(); n != 1 {
				t.Errorf("%d log lines say the local round cannot be read, want one:\n%s", n, r.logs.String())
			}
			if end, ok := r.fixEvent("fix.factory_round"); !ok || !strings.Contains(string(end.Data), `"outcome":"posted"`) {
				t.Errorf("fix.factory_round %+v, %v: want the full round's posted end", end, ok)
			}
		})
	}
}

// A local check follows the delta check's approval rules: it is a
// re-review of the judge alone, so approve_after_full_pass holds its
// approval once the PR had that many re-reviews since it was read whole,
// and its clean verdict then posts as a comment with the full pass of the
// whole PR forced after it, which carries no fix of the factory's; below
// the count it may approve. On the operator's own PR, as for every round
// of it, the approval's gates decide nothing (the judge comments anyway).
func TestTheLocalCheckFollowsTheDeltaChecksApprovalRules(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		after int
		held  bool
	}{{"the count reached", 1, true}, {"below the count", 2, false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLocalRig(t, func(h *harness) {
				h.cfg.IdentityByName("talkable-app").NoFindingsEvent = "APPROVE"
				h.cfg.Pipeline.ApproveAfterFullPass = tc.after
				h.rd.judgeLogin = "talkable[bot]"
			})
			planVerdicts(r.harness, store.VerdictBlocking, store.VerdictBlocking, store.VerdictClean)
			r.pushed("b3", "b2") // one re-review since the first review, then the factory's push
			c := r.cycle("b3", "b3", registry.ExitClean, skillSum(localSkill), true)
			_, in := r.ask(localFix("b3"), r.localRound(c))
			r.wantJudgeAlone(in, c)
			if in.HoldApproval != tc.held || in.NoApproval != "" || in.CIGate != nil {
				t.Fatalf("hold %v, no approval %q, CI gate %v: want hold %v and no gate on the operator's own PR",
					in.HoldApproval, in.NoApproval, in.CIGate != nil, tc.held)
			}
			if got := len(approvalEvents(t, r.harness, 2, "round.approval_hold")); got != map[bool]int{true: 1, false: 0}[tc.held] {
				t.Fatalf("round.approval_hold events = %d, want held %v", got, tc.held)
			}
			if end, ok := r.fixEvent("fix.factory_round"); !ok || !strings.Contains(string(end.Data), `"outcome":"posted"`) {
				t.Fatalf("fix.factory_round %+v, %v: the local check's end comes before any full pass", end, ok)
			}
			queued := approvalEvents(t, r.harness, 2, "pr.approval_full_pass")
			if !tc.held {
				if len(queued) != 0 {
					t.Fatalf("pr.approval_full_pass %+v below the count", queued)
				}
				return
			}
			if len(queued) != 1 {
				t.Fatalf("pr.approval_full_pass events %+v: want the full pass after the held local check", queued)
			}
			before := len(r.rd.all())
			r.advance(time.Minute)
			r.tick()
			ins := r.rd.all()
			if len(ins) != before+1 {
				t.Fatalf("rounds = %d, want the full pass", len(ins))
			}
			full := ins[before]
			if !full.FullPass || full.FactoryRound != nil || len(full.Roles) < 2 {
				t.Fatalf("the round after the held local check: full pass %v, factory round %+v, roles %v: want a full pass of every role, no fix",
					full.FullPass, full.FactoryRound, roleNamesOf(full))
			}
			if evs := r.fixEvents("fix.factory_round"); len(evs) != 1 {
				t.Errorf("fix.factory_round events = %d, want the local check's alone", len(evs))
			}
		})
	}
}
