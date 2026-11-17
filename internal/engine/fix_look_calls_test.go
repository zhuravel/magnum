package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// lookCallThread is magnum's thread on PR #2 whose P2 the fixer left you as
// the author's call, which the look raised later.
const lookCallThread = 4302866800

// lookCallEntry is the fixer's "## Needs you" entry of lookCallThread, in
// the shape of the switch day's live trial (2026-11-18), in words of the
// test's own: the question, then each option over sentences of its own.
const lookCallEntry = "4302866800 P2 app/jobs/import.rb:12: not fixed. The author's call: which import to keep? (a) Keep the nightly " +
	"import as the one source. It runs at two and holds the lock. The hourly job then reads its table. (b) Move the import into the " +
	"hourly job. The nightly one goes."

// lookCallURL is lookCallThread's link.
const lookCallURL = prPage + "#discussion_r4302866800"

// lookCallReply is your choice of (b), as the card posts it.
const lookCallReply = "(b) Move the import into the hourly job. The nightly one goes"

// lookRaised is PR #2 as the switch day left it: magnum's review posted a
// P2 in lookCallThread (extra threads beside it), a fix run an hour ago
// whose report left the thread under Needs you as entry, with no word in
// the thread and no call recorded (no pr.<id>.fix_calls), and the look's
// raise of the finding the fixer skipped (rthread:<id>) on the PR, which
// is autofix = "open". It returns the harness after the look's next read,
// and the fix run's end.
func lookRaised(t *testing.T, entry string, extra ...github.Thread) (*harness, time.Time) {
	t.Helper()
	h, _ := fixHarness(t)
	h.gh.clock = h.clock.Now // a reply --decide posts is made now
	pr := fixablePR(h, "zhuravel", map[string]int{"P2": 1})
	th := magnumsThread(lookCallThread, "app/jobs/import.rb", 12, h.clock.Now().Add(-3*time.Hour), false)
	th.Comments[0].ReviewID = 101 // magnum's review of the head (recordReviewResult)
	h.setThreads(append([]github.Thread{th}, extra...)...)
	ended := h.clock.Now().Add(-time.Hour).UTC()
	report := filepath.Join(h.d.Layout.ReviewDir("talkable", "talkable", 2, fixHead), "claude-fix.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte(fixReport("run-fix-call", "nothing", noReplies, "- "+entry)), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFixReviewFiles(t, report, []int64{lookCallThread}, nil)
	if _, err := h.st.CreateRun(h.ctx, store.Run{ID: "run-fix-call", PRID: pr.ID, Round: 2, Role: "claude-fix", Kind: store.RunFix, TargetSHA: fixHead,
		Identity: "zhuravel", ReviewerLogin: "zhuravel", State: store.RunEnded, ReportPath: &report, CreatedAt: ended.Add(-10 * time.Minute),
		EndedAt: &ended}); err != nil {
		t.Fatal(err)
	}
	msg := attention.LookRaiseText(1, []string{lookCallURL})
	if err := h.st.TransitionPR(h.ctx, pr.ID, []string{store.PRReviewed}, store.PRNeedsAttention, func(u *store.PRUpdate) {
		u.Set("last_error", msg)
	}); err != nil {
		t.Fatal(err)
	}
	h.e.setKV(h.ctx, KVPRAttention(pr.ID), attention.KindFix)
	seen(t, h, openLedger{Since: h.clock.Now().Add(-4 * time.Hour), Reviews: []string{reviewKey("run-review-2")},
		Raised: []string{"rthread:4302866800"}, RaisedMsg: msg})
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	if err := h.e.autofixOpen(h.ctx); err != nil {
		t.Fatal(err)
	}
	if cur := h.wantState(2, store.PRNeedsAttention); deref(cur.LastError) != msg {
		t.Fatalf("last_error = %q after the look, want its raise", deref(cur.LastError))
	}
	return h, ended
}

// seen writes l as PR #2's ledger.
func seen(t *testing.T, h *harness, l openLedger) {
	t.Helper()
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetKV(h.ctx, kvPRFixSeen(h.pr(2).ID), string(raw)); err != nil {
		t.Fatal(err)
	}
}

// decideDry asks the dry run of `magnum fix --decide` of reply in thread on
// PR #2, and returns the request.
func decideDry(h *harness, thread int64, reply string) store.Request {
	h.t.Helper()
	id := h.fix(FixPayload{Decide: []FixDecision{{Thread: thread, Text: reply}}, DryRun: true})
	h.handle()
	return h.request(id)
}

// On the switch day the fixer left a P2 of magnum's as the author's call,
// (a) or (b) over a few sentences each, in its report alone; the loop's end
// recorded no call, and the look raised the finding later as an item the
// fixer left. `magnum fix --decide` refused your choice ("the fixer left
// you no call in thread …"): in.Calls knew only the calls a loop's end
// recorded. The look now records the call in its ledger at its read, from
// the fix run's report, dated by the run's end, and --decide's dry run
// plans your reply in that thread and the loop that builds it.
func TestADecideTakesTheCallTheLookRaisedFromTheFixersReport(t *testing.T) {
	h, ended := lookRaised(t, lookCallEntry)
	l := h.ledgerOf(2)
	if len(l.LookCalls) != 1 {
		t.Fatalf("the ledger's look calls = %+v, want the raised thread's", l.LookCalls)
	}
	c := l.LookCalls[0]
	report := filepath.Join(h.d.Layout.ReviewDir("talkable", "talkable", 2, fixHead), "claude-fix.md")
	if c.Thread != lookCallThread || c.URL != lookCallURL || c.Report != report || !c.At.Equal(ended) || c.Dated != fixwork.LookCallRunEnd ||
		c.Entry != lookCallEntry {
		t.Errorf("the look call = %+v, want the thread, its link, the report, the run's end and the entry", c)
	}
	r := decideDry(h, lookCallThread, lookCallReply)
	if res := deref(r.Result); r.State != store.RequestDone || !strings.HasPrefix(res, "dry run: would reply in 1 thread as zhuravel, then start fixing talkable/talkable#2") {
		t.Errorf("the dry run = %s %q, want your reply planned", r.State, res)
	}
	if n := h.gh.count("reply:"); n != 0 {
		t.Errorf("the dry run posted %d replies", n)
	}
}

// An item the fixer left with no options is no call: the look records
// none, and --decide still refuses the thread. A comment in the thread is
// never a source of a call, whoever wrote it: rev-ann's (a)/(b) there is
// none, nor is the fixer's report that declined the finding.
func TestALookRaiseWithoutTheFixersOptionsIsNoCall(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		entry string
		extra func(at time.Time) github.Thread
	}{
		{name: "no options", entry: "4302866800 P2 app/jobs/import.rb:12: not fixed. The author's call: keep the import or move it?"},
		{name: "another reviewer's options in the thread", entry: "4302866800 P2 app/jobs/import.rb:12: not fixed. declined: it costs a query"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := lookRaised(t, tc.entry)
			if tc.name == "another reviewer's options in the thread" {
				h.gh.mu.Lock()
				th := h.gh.threads[2][0]
				th.Comments = append(th.Comments, github.ThreadComment{ID: 4302866900, AuthorLogin: "rev-ann", AuthorType: "User",
					AuthorAssociation: "MEMBER", Body: "Which one? (a) Keep the nightly import. (b) Move it into the hourly job.",
					URL: prPage + "#discussion_r4302866900", CreatedAt: h.clock.Now()})
				h.gh.threads[2][0] = th
				h.gh.mu.Unlock()
				h.advance(time.Minute)
				h.touch(fixHead)
				if err := h.e.autofixOpen(h.ctx); err != nil {
					t.Fatal(err)
				}
			}
			if l := h.ledgerOf(2); len(l.LookCalls) != 0 || len(l.Raised) != 1 {
				t.Errorf("the ledger raised %v with look calls %+v, want the raise and no call", l.Raised, l.LookCalls)
			}
			r := decideDry(h, lookCallThread, lookCallReply)
			if res := deref(r.Result); r.State != store.RequestFailed || !strings.Contains(res, "the fixer left you no call in thread 4302866800") {
				t.Errorf("the dry run = %s %q, want it refused", r.State, res)
			}
		})
	}
}

// A fix-marked reply of the fixer's after the call closes it: the record
// stands until the look reads again, but --decide reads the thread now and
// finds no open call.
func TestAFixReplyAfterTheLookCallClosesIt(t *testing.T) {
	h, _ := lookRaised(t, lookCallEntry)
	if l := h.ledgerOf(2); len(l.LookCalls) != 1 {
		t.Fatalf("the ledger's look calls = %+v, want the raised thread's", l.LookCalls)
	}
	h.gh.mu.Lock()
	h.gh.threads[2][0] = fixerSays(h.gh.threads[2][0], 4302866950, "Won't fix: the nightly import stays.", h.clock.Now())
	h.gh.mu.Unlock()
	r := decideDry(h, lookCallThread, lookCallReply)
	if res := deref(r.Result); r.State != store.RequestFailed || !strings.Contains(res, "the fixer left you no call in thread 4302866800") {
		t.Errorf("the dry run = %s %q, want it refused", r.State, res)
	}
}

// The raise's lift removes the record: you answered the finding on GitHub,
// the look's next read finds it answered and lifts its raise, and the
// ledger keeps no look call.
func TestTheLooksLiftRemovesItsCalls(t *testing.T) {
	h, _ := lookRaised(t, lookCallEntry)
	if l := h.ledgerOf(2); len(l.LookCalls) != 1 {
		t.Fatalf("the ledger's look calls = %+v, want the raised thread's", l.LookCalls)
	}
	h.gh.mu.Lock()
	h.gh.threads[2][0] = authorSays(h.gh.threads[2][0], 4302866960, "Keep the nightly import.", h.clock.Now())
	h.gh.mu.Unlock()
	h.advance(time.Minute)
	h.touch(fixHead)
	if err := h.e.autofixOpen(h.ctx); err != nil {
		t.Fatal(err)
	}
	if cur := h.pr(2); cur.State != store.PRReviewed {
		t.Fatalf("the PR is %s %q, want the raise lifted", cur.State, deref(cur.LastError))
	}
	if l := h.ledgerOf(2); len(l.Raised) != 0 || l.LookCalls != nil {
		t.Errorf("after the lift the ledger raised %v with look calls %+v, want none", l.Raised, l.LookCalls)
	}
}
