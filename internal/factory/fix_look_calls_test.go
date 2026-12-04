package factory

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The calls the look raised (fix_look_calls.go): the factory's look records
// the call the fixer left in its report when its raise names the finding,
// from magnum's reports or its own, and its decide takes it.

// lookCallThread is magnum's thread on the shop PR whose P2 the fixer left
// you as the author's call, which the look raised later.
const lookCallThread = 4302866800

// lookCallEntry is the fixer's "## Needs you" entry of lookCallThread, in
// the shape of the switch day's live trial (2026-11-18), in words of the
// test's own.
const lookCallEntry = "4302866800 P2 app/jobs/import.rb:12: not fixed. The author's call: which import to keep? (a) Keep the nightly " +
	"import as the one source. It runs at two and holds the lock. The hourly job then reads its table. (b) Move the import into the " +
	"hourly job. The nightly one goes."

// lookCallURL is lookCallThread's link.
const lookCallURL = shopPage + "#discussion_r4302866800"

// lookCallReply is your choice of (b), as the card posts it.
var lookCallReply = FixDecision{Thread: lookCallThread, Reply: "(b) Move the import into the hourly job. The nightly one goes"}

// lookCallReport writes the fixer's report of run with entry under "##
// Needs you" at path, written at written, and returns the path.
func lookCallReport(t *testing.T, path, run, entry string, written time.Time) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	text := agents.ReportMarker(run) + "\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\n- " + entry + "\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, written, written); err != nil {
		t.Fatal(err)
	}
	return path
}

// lookRaisedRig is the shop PR as the switch day left it, handed to the
// factory before this build: magnum's review at headA posted a P2 in
// lookCallThread, the imported ledger raised the finding the fixer skipped
// (rthread:<id>) with no call recorded, and magnum's row shows that raise.
// source makes the fixer's report the call comes from (magnum's, or the
// factory's own). It returns the rig after the look's first read.
func lookRaisedRig(t *testing.T, source func(r *lookRig)) *lookRig {
	t.Helper()
	replies := &fakeReplies{}
	r := newLookRig(t, func(d *Deps) { d.Replies = replies })
	replies.threads, replies.cfg, replies.now = r.threads, r.cfg, r.clock.Now
	msg := fixwork.AttentionMessage(attention.LookRaiseText(1, []string{lookCallURL}))
	r.edit(shopPR, func(l *FixLook) {
		l.Review.Counts, l.Review.Verdict = [4]int{0, 0, 1, 0}, store.VerdictBlocking
		sum := l.Review
		l.Stands = &sum
		l.PR.State, l.PR.LastError, l.Attention = store.PRNeedsAttention, new(msg), attention.KindFix
	})
	th := thread(lookCallThread, "app/jobs/import.rb", 12, r.clock.Now().Add(-3*time.Hour), []string{"talkable"}, "**[P2] the import runs twice**")
	th.Comments[0].ReviewID = 1 // magnum's review that stands at the head
	r.threads.set(7, th)
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.Ledger(fixwork.Ledger{Since: flipAt.Add(-4 * time.Hour), Reviews: []string{fixwork.ReviewKey("r-review")},
			Raised: []string{"rthread:4302866800"}, RaisedMsg: msg})
	}); err != nil {
		t.Fatal(err)
	}
	if source != nil {
		source(r)
	}
	r.w = r.work(r.w.ID)
	r.look()
	return r
}

// magnumsReport makes magnum's report of its fixer's run before the flip
// the call's source, its run ended at ended.
func magnumsReport(ended time.Time) func(r *lookRig) {
	return func(r *lookRig) {
		path := lookCallReport(r.t, filepath.Join(r.layout.ReviewDir("example", "shop", 7, headA), "claude-fix.md"), "run-fix-magnum", lookCallEntry,
			ended.Add(time.Minute))
		f, err := os.Open(path)
		if err != nil {
			r.t.Fatal(err)
		}
		defer f.Close()
		rep, ok := fixwork.ReadCallReport(f, path, "run-fix-magnum", ended)
		if !ok {
			r.t.Fatal("magnum's report does not read")
		}
		r.fixes.mu.Lock()
		defer r.fixes.mu.Unlock()
		if r.fixes.reports == nil {
			r.fixes.reports = map[PRRef][]fixwork.CallReport{}
		}
		r.fixes.reports[shopPR] = []fixwork.CallReport{rep}
	}
}

// The switch day's PR, handed to the factory before this build: the look's
// raise of the finding the fixer left came with the import, with no call,
// and `magnum fix --decide` refused your choice. The factory's look now
// records the call at its first read, from magnum's report, dated by the
// end of magnum's fix run, and the decide's dry run plans your reply in
// that thread and the fix it queues.
func TestTheFactorysDecideTakesTheCallItsLookRaisedFromMagnumsReport(t *testing.T) {
	ended := flipAt.Add(-time.Hour).UTC()
	r := lookRaisedRig(t, magnumsReport(ended))
	l := r.ledger()
	if len(l.LookCalls) != 1 {
		t.Fatalf("the ledger's look calls = %+v, want the raised thread's", l.LookCalls)
	}
	want := fixwork.LookCall{Thread: lookCallThread, URL: lookCallURL, Report: filepath.Join(r.layout.ReviewDir("example", "shop", 7, headA), "claude-fix.md"),
		At: ended, Dated: fixwork.LookCallRunEnd, Entry: lookCallEntry, Options: fixwork.EntryOptions(lookCallEntry)}
	if got := l.LookCalls[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("the look call = %+v, want %+v", got, want)
	}
	if w := r.work(r.w.ID); !w.WorkedAt.IsZero() {
		t.Errorf("the record marked the PR worked at %v: it could not go back to magnum", w.WorkedAt)
	}
	dry := r.ask(ReqFixDecide, FixDecidePayload{PRRef: shopPR, Decide: []FixDecision{lookCallReply}, DryRun: true})
	plan, ok := ParseFixPlan(dry.Result)
	if dry.State != registry.RequestDone || !ok || !strings.HasPrefix(plan.Text, "would reply in 1 thread as zhuravel, then queue a fix of ") ||
		!slices.Equal(plan.Asked.Threads, []int64{lookCallThread}) {
		t.Fatalf("the dry run %s %q, want your reply planned", dry.State, dry.Result)
	}
	r.look() // a look that reads nothing keeps the record as it is
	if got := r.ledger().LookCalls; !reflect.DeepEqual(got, []fixwork.LookCall{want}) {
		t.Errorf("the next look's record = %+v, want it kept", got)
	}
}

// A call the factory's own fixer left in its cycle's report is recorded
// from that report, dated by the end of its turn.
func TestTheFactorysLookRecordsTheCallOfItsOwnCycle(t *testing.T) {
	var report string
	ended := flipAt.Add(time.Hour).UTC()
	r := lookRaisedRig(t, func(r *lookRig) {
		report = lookCallReport(r.t, r.cycleWith("run-f1", "r-review", flipAt.Add(30*time.Minute), nil), "run-f1", lookCallEntry, ended.Add(time.Minute))
		if err := r.e.writeTurn(r.w, fixerTurn{Work: r.w.ID, Cycle: 1, Run: "run-f1", Report: report, Ended: ended, State: turnSettled}); err != nil {
			r.t.Fatal(err)
		}
	})
	want := []fixwork.LookCall{{Thread: lookCallThread, URL: lookCallURL, Report: report, At: ended, Dated: fixwork.LookCallRunEnd, Entry: lookCallEntry,
		Options: fixwork.EntryOptions(lookCallEntry)}}
	if got := r.ledger().LookCalls; !reflect.DeepEqual(got, want) {
		t.Errorf("the look calls = %+v, want %+v", got, want)
	}
}

// The raise's lift removes the record: you answered the finding on
// GitHub, the look asks magnum to lift its raise, and once magnum lifted
// it the ledger keeps no look call.
func TestTheFactorysLiftRemovesItsLookCalls(t *testing.T) {
	r := lookRaisedRig(t, magnumsReport(flipAt.Add(-time.Hour)))
	if len(r.ledger().LookCalls) != 1 {
		t.Fatalf("the ledger's look calls = %+v, want the raised thread's", r.ledger().LookCalls)
	}
	r.magnumTakesAttention()
	r.threads.mu.Lock()
	r.threads.threads[7][0] = youSay(r.threads.threads[7][0], 4302866960, "Keep the nightly import.", r.clock.Now())
	r.threads.mu.Unlock()
	r.clock.Add(time.Minute)
	r.touch(shopPR)
	r.look() // the lift, asked
	r.tick() // magnum lifts
	r.clock.Add(time.Minute)
	r.look() // magnum's answer
	if l := r.ledger(); len(l.Raised) != 0 || l.LookCalls != nil {
		t.Errorf("after the lift the ledger raised %v with look calls %+v, want none", l.Raised, l.LookCalls)
	}
}

// The import carries the look's calls as magnum's look wrote them (they are
// part of its open ledger, fix_seen), and magnum's registry gives the
// reports of its fix runs read only: a run's own report dated by its end,
// none for a report another run rewrote or one outside its reviews
// directory.
func TestTheImportCarriesTheLooksCallsAndMagnumsReportsReadOnly(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	call := fixwork.LookCall{Thread: lookCallThread, URL: lookCallURL, Report: "/reviews/claude-fix.md", At: flipAt.Add(-time.Hour).UTC(),
		Dated: fixwork.LookCallRunEnd, Entry: lookCallEntry}
	fixes.imports[shopPR] = FixImport{Ledger: &fixwork.Ledger{Raised: []string{"rthread:4302866800"}, RaisedMsg: "fix: 1 item the fixer left needs you",
		LookCalls: []fixwork.LookCall{call}}}
	h.tick()
	w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	if w.ImportedAt.IsZero() || !reflect.DeepEqual(w.Ledger.LookCalls, []fixwork.LookCall{call}) {
		t.Fatalf("the imported ledger's look calls = %+v, want magnum's", w.Ledger.LookCalls)
	}

	l, st := magnumLayout(t)
	ctx := t.Context()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_shop", Owner: "example", Name: "shop", DefaultBranch: "master", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_7", Number: 7, URL: shopPage, HeadSHA: headA,
		GHState: store.GHOpen, InitialState: store.PRReviewed, Identity: "talkable-app"})
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"raised":["rthread:4302866800"],"look_calls":[{"thread":4302866800,"report":"/r/claude-fix.md","at":"2026-11-04T07:00:00Z",` +
		`"dated":"run_end","entry":"x"}],"read":{},"conflict":{}}`
	if err := st.SetKV(ctx, fixRecordKey(up.PR.ID, "fix_seen"), raw); err != nil {
		t.Fatal(err)
	}
	ended := flipAt.Add(-time.Hour).UTC()
	dir := l.ReviewDir("example", "shop", 7, headA)
	own := lookCallReport(t, filepath.Join(dir, "claude-fix.md"), "run-fix-1", lookCallEntry, ended)
	rewritten := lookCallReport(t, filepath.Join(dir, "claude-fix-2.md"), "run-fix-3", lookCallEntry, ended)
	outside := lookCallReport(t, filepath.Join(t.TempDir(), "claude-fix.md"), "run-fix-4", lookCallEntry, ended)
	for _, run := range []store.Run{
		{ID: "run-fix-1", ReportPath: &own, EndedAt: &ended},
		{ID: "run-fix-2", ReportPath: &rewritten, EndedAt: &ended},
		{ID: "run-fix-4", ReportPath: &outside, EndedAt: &ended},
		{ID: "run-review-1", Kind: store.RunInitial, ReportPath: &own, EndedAt: &ended},
	} {
		run.PRID, run.Round, run.Role, run.TargetSHA, run.Identity, run.ReviewerLogin, run.State = up.PR.ID, 2, "claude-fix", headA, "zhuravel",
			"zhuravel", store.RunEnded
		if run.Kind == "" {
			run.Kind = store.RunFix
		}
		if _, err := st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	m := NewMagnum(l, config.Defaults()).(MagnumFixes)
	in, err := m.FixImport(ctx, shopPR)
	if err != nil || in.Ledger == nil || len(in.Ledger.LookCalls) != 1 || in.Ledger.LookCalls[0].Thread != lookCallThread {
		t.Fatalf("FixImport's ledger = %+v, %v; want magnum's look call", in.Ledger, err)
	}
	reports, err := m.FixReports(ctx, shopPR)
	if err != nil || len(reports) != 1 || reports[0].Path != own || !reports[0].Ended.Equal(ended) ||
		!slices.Equal(reports[0].NeedsYou, []string{lookCallEntry}) {
		t.Fatalf("FixReports = %+v, %v; want run-fix-1's own report alone", reports, err)
	}
}
