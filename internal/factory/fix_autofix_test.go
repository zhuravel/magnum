package factory

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// autofix = "own" in the factory (fix_autofix.go): the ports of the
// engine's fix_loop_test.go autofix tests, under their names or the
// replacements DECISIONS "The look's starts" names, fix_parent_test.go's
// and fix_merge_test.go's autofix rows, and its own rows.

// ownShop is a settle rig whose watch's autofix is "own", the shop PR
// handed over (its import is the first tick's) with magnum's review of
// aaaaaaa, run r-review, two findings, requesting changes.
func ownShop(t *testing.T, edit ...func(d *Deps)) *settleRig {
	t.Helper()
	r := newSettleRig(t, edit...)
	r.cfg.Pipeline.Autofix = config.AutofixOwn
	r.fixes.handOver(shopPR)
	return r
}

// loopBy is who asked the shop PR's loop, as its record says ("" for no
// record).
func (r *settleRig) loopBy() string {
	r.t.Helper()
	b, err := os.ReadFile(r.e.loopPath(r.shopWork()))
	if err != nil {
		return ""
	}
	var l struct {
		By string `json:"by"`
	}
	if err := json.Unmarshal(b, &l); err != nil {
		r.t.Fatal(err)
	}
	return l.By
}

// shopWork is the shop PR's work.
func (r *settleRig) shopWork() registry.PRWork {
	r.t.Helper()
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	return w
}

// wantNoAutofix fails if a fix was queued or a fixer started on the shop
// PR.
func (r *settleRig) wantNoAutofix() {
	r.t.Helper()
	if w := r.shopWork(); w.Phase != registry.PRWorkIdle {
		r.t.Errorf("the PR's work is %s, want idle: autofix queues nothing", w.Phase)
	}
	if n := len(r.rt.fixerStarts()); n != 0 {
		r.t.Errorf("%d fixers started, want none", n)
	}
	if evs := r.eventsWith("fix.queued", "autofix queues"); len(evs) != 0 {
		r.t.Errorf("fix.queued %+v, want autofix to queue nothing", evs)
	}
}

// With autofix = "own", a review that posts findings on your PR starts the
// fix loop by itself, as `magnum fix` would, counted as autofix's.
func TestAutofixOwnStartsALoopAfterFindings(t *testing.T) {
	r := ownShop(t)
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers, want the loop autofix started", n)
	}
	if by := r.loopBy(); by != engine.AutofixBy {
		t.Errorf("the loop was started by %q, want autofix", by)
	}
	if evs := r.eventsWith("fix.queued", "autofix queues a fix of magnum's review at aaaaaaa, which found 2 findings"); len(evs) != 1 {
		t.Errorf("fix.queued %+v", r.events(0, "fix.queued"))
	}
}

// Autofix fixes the head the review saw: a push magnum's poll recorded
// after its review makes it start nothing, with no alert.
func TestAutofixSkipsAHeadThatMovedSinceTheReview(t *testing.T) {
	r := ownShop(t)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = headB })
	r.fixTick()
	r.wantNoAutofix()
	if evs := r.events(0, "alert"); len(evs) != 0 {
		t.Errorf("alerts %+v, want none", evs)
	}
}

// Autofix fixes only the PRs the factory fixes: a PR is handed over only
// when it is yours, and magnum's owner row, read again at the queue,
// refuses a PR that went back to magnum since its import (the engine's
// TestAutofixIgnoresAnotherAuthorsPR, whose ownPR check is the handover's).
func TestAutofixLeavesAPRTheFactoryDoesNotFixAlone(t *testing.T) {
	r := ownShop(t)
	r.cfg.Pipeline.Autofix = config.AutofixNever
	r.tick() // the import
	r.fixes.mu.Lock()
	r.fixes.owners[shopPR] = fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: flipAt, Flipped: flipAt}
	r.fixes.mu.Unlock()
	r.cfg.Pipeline.Autofix = config.AutofixOwn
	r.fixTick()
	r.wantNoAutofix()
}

// A PR you took out of the factory's fixes (`magnum fix --off`) is left to
// you, however many findings its review has.
func TestAutofixLeavesAFixOffPRAlone(t *testing.T) {
	r := ownShop(t)
	r.fixes.mu.Lock()
	r.fixes.imports[shopPR] = FixImport{Off: &fixwork.FixOff{Since: r.clock.Now(), By: "magnum fix --off"}} // your opt-out, as magnum kept it
	r.fixes.mu.Unlock()
	r.fixTick()
	r.wantNoAutofix()
}

// Autofix starts nothing after a review that approves, one that found
// nothing, or on a watch whose autofix is "never" (the default); nor under
// "open", which is the look's.
func TestAutofixLeavesAnApprovedOrCleanReviewAlone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		counts [4]int
		event  string
		mode   string
	}{
		{name: "approved", counts: [4]int{0, 0, 0, 1}, event: "APPROVE", mode: config.AutofixOwn},
		{name: "clean", event: "COMMENT", mode: config.AutofixOwn},
		{name: "never", counts: [4]int{0, 1, 0, 0}, event: "REQUEST_CHANGES", mode: config.AutofixNever},
		{name: "open", counts: [4]int{0, 1, 0, 0}, event: "REQUEST_CHANGES", mode: config.AutofixOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ownShop(t)
			r.cfg.Pipeline.Autofix = tc.mode
			r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Review.Counts, pr.Review.Event = tc.counts, tc.event })
			r.fixTick()
			if evs := r.eventsWith("fix.queued", "autofix queues"); len(evs) != 0 {
				t.Errorf("fix.queued %+v, want autofix = \"own\" to queue nothing", evs)
			}
			if tc.mode != config.AutofixOpen { // under "open" the look decides, on its own read
				r.wantNoAutofix()
			}
		})
	}
}

// A watch whose fixer cannot start (no fixer role) starts nothing and says
// so in the log once per PR, not at every review.
func TestAutofixWithoutAFixRoleLogsOncePerPR(t *testing.T) {
	var logs bytes.Buffer
	var mu sync.Mutex
	r := ownShop(t, func(d *Deps) { d.Log = slog.New(slog.NewTextHandler(&lockedWriter{w: &logs, mu: &mu}, nil)) })
	r.cfg.Factory.Roles = slices.DeleteFunc(slices.Clone(r.cfg.Factory.Roles), func(role config.Role) bool {
		return role.Name == config.FactoryFixerRole
	})
	r.fixTick()
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { // a push, and magnum's review of it
		pr.Head, pr.Review.SHA, pr.Review.RunID = headB, headB, "r-review-2"
	})
	r.clock.Add(time.Hour)
	r.fixTick()
	mu.Lock()
	said := strings.Count(logs.String(), "fix lane: autofix: no fixer for example/shop")
	mu.Unlock()
	if said != 1 {
		t.Errorf("logged %d times, want once", said)
	}
	r.wantNoAutofix()
}

// A loop record that does not read is never taken for no loop: autofix
// starts nothing over it, and the record is kept as it is.
func TestAnUnreadableFixRowStartsNoAutofix(t *testing.T) {
	r := ownShop(t)
	w, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(r.layout.FactoryPRWork(w.Repo, w.Number), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.e.loopPath(w), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	r.wantNoAutofix()
	if b, err := os.ReadFile(r.e.loopPath(w)); err != nil || string(b) != "not json" {
		t.Errorf("the unreadable record became %q (%v)", b, err)
	}
}

// A branch that is only behind its base starts no autofix loop, nor does
// a conflict alone: autofix = "own" starts on magnum's findings, and the
// parent is merged first within the loop it starts. Nothing looks at the
// base for it.
func TestAutofixDoesNotStartForABranchThatIsOnlyBehind(t *testing.T) {
	r := ownShop(t)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Review.Counts, pr.Review.Event = [4]int{}, "COMMENT" })
	r.fixTick()
	r.wantNoAutofix()
}

// A review that found nothing on a PR that conflicts with its base starts
// no autofix loop, and nothing fetches its base.
func TestAutofixDoesNotStartForAConflictAlone(t *testing.T) {
	r := conflicting(t)
	r.cfg.Pipeline.Autofix = config.AutofixOwn
	r.fixTick()
	if w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number); err == nil && w.Phase != registry.PRWorkIdle {
		t.Errorf("the PR's work is %s, want idle", w.Phase)
	}
	if f := r.git.fetched(); len(f) != 0 {
		t.Errorf("fetches = %v, want none: autofix looked at the base", f)
	}
}

// Autofix = "own" queues once per review of magnum's: a loop you stopped
// is not started again on the same review, nor is a review a loop of the
// factory's fixed, a loop's own re-review (of a head the factory pushed),
// or a review while the PR's loop is held for you; a new review of a new
// head queues again.
func TestAutofixOwnStartsOncePerReview(t *testing.T) {
	r := ownShop(t)
	block := make(chan struct{}) // the claim waits: no turn of the loop goes out, so no cycle names the review
	r.copies.mu.Lock()
	r.copies.fix.block = block
	r.copies.mu.Unlock()
	r.tick()
	r.tick()
	queued := func(t *testing.T) int {
		t.Helper()
		return len(r.eventsWith("fix.queued", "autofix queues"))
	}
	if n := queued(t); n != 1 {
		t.Fatalf("fix.queued by autofix %d, want one", n)
	}
	if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	close(block)
	for range 3 {
		r.clock.Add(10 * time.Minute)
		r.fixTick()
	}
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Fatalf("%d fixers, want none on the review autofix took before", n)
	}
	before := queued(t)
	if before != 1 {
		t.Fatalf("fix.queued by autofix %d after the stop, want the one", before)
	}

	// A loop's own re-review: a review of a head the factory pushed.
	w := r.shopWork()
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.Pushed([]fixwork.CIPush{{Head: headB, At: r.clock.Now()}})
	}); err != nil {
		t.Fatal(err)
	}
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head, pr.Review.SHA, pr.Review.RunID = headB, headB, "r-rereview" })
	r.fixTick()
	if n := queued(t); n != before {
		t.Errorf("autofix queued on a loop's own re-review")
	}

	// A review a cycle of the factory's fixed.
	head := strings.Repeat("c", 40)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head, pr.Review.SHA, pr.Review.RunID = head, head, "r-fixed" })
	(&lookRig{harness: r.harness, fixes: r.fixes, threads: r.threads, w: w}).cycleWith("run-x", "r-fixed", r.clock.Now(), nil)
	r.fixTick()
	if n := queued(t); n != before {
		t.Errorf("autofix queued on a review a loop fixed")
	}

	// A loop held for you.
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, registry.PRWorkHeld, nil); err != nil {
		t.Fatal(err)
	}
	head = strings.Repeat("e", 40)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head, pr.Review.SHA, pr.Review.RunID = head, head, "r-held" })
	r.fixTick()
	if n := queued(t); n != before {
		t.Errorf("autofix queued while the loop was held for you")
	}

	// A new review of a new head.
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, registry.PRWorkIdle, nil); err != nil {
		t.Fatal(err)
	}
	head = strings.Repeat("f", 40)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head, pr.Review.SHA, pr.Review.RunID = head, head, "r-new" })
	r.fixTick()
	if n := queued(t); n != before+1 {
		t.Errorf("fix.queued by autofix %d, want one more on the new review", n-before)
	}
}

// autofixDecision is what autofix = "own" last decided on the shop PR, as
// the review side reads it (factoryread.Autofix, by the names of
// autofix.json); zero for no record.
func (r *settleRig) autofixDecision() factoryread.Autofix {
	r.t.Helper()
	var a factoryread.Autofix
	b, err := os.ReadFile(filepath.Join(r.layout.FactoryPRWork(shopPR.Repo, shopPR.Number), factoryread.AutofixFile))
	if err != nil {
		return a
	}
	if err := json.Unmarshal(b, &a); err != nil {
		r.t.Fatal(err)
	}
	return a
}

// A review autofix = "own" refuses for good is recorded with its reason
// (autofix.json), once, so that the review side's merge line stops saying
// that the fixer waits in line: a review of a head the loop itself pushed,
// one a cycle of the factory's fixed, and a PR no fixer can start on. The
// record keeps the review it queued on, and a queue on a later review ends
// the refusal.
func TestAutofixOwnRecordsTheReviewItRefuses(t *testing.T) {
	r := ownShop(t)
	r.fixTick()
	queued := r.autofixDecision()
	if queued.Review != "r-review" || queued.Refused != "" || queued.At.IsZero() {
		t.Fatalf("after the queue: %+v, want the review it queued on, when, and no refusal", queued)
	}
	w := r.shopWork()
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, registry.PRWorkIdle, func(u *registry.PRWorkUpdate) {
		u.Pushed([]fixwork.CIPush{{Head: headB, At: r.clock.Now()}})
	}); err != nil {
		t.Fatal(err)
	}
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head, pr.Review.SHA, pr.Review.RunID = headB, headB, "r-rereview" })
	r.fixTick()
	want := factoryread.Autofix{Review: "r-review", At: queued.At, Refused: "r-rereview", Why: factoryread.AutofixOwnPush}
	if got := r.autofixDecision(); got != want {
		t.Fatalf("a review of the loop's own push: %+v, want %+v", got, want)
	}
	info, err := os.Stat(r.e.autofixPath(w))
	if err != nil {
		t.Fatal(err)
	}
	r.clock.Add(time.Minute)
	r.fixTick()
	if again, err := os.Stat(r.e.autofixPath(w)); err != nil || !again.ModTime().Equal(info.ModTime()) {
		t.Errorf("the same refusal was written again (%v)", err)
	}

	head := strings.Repeat("c", 40)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head, pr.Review.SHA, pr.Review.RunID = head, head, "r-fixed" })
	(&lookRig{harness: r.harness, fixes: r.fixes, threads: r.threads, w: w}).cycleWith("run-x", "r-fixed", r.clock.Now(), nil)
	r.fixTick()
	want.Refused = "r-fixed"
	if got := r.autofixDecision(); got != want {
		t.Fatalf("a review a cycle fixed: %+v, want %+v", got, want)
	}

	roles := r.cfg.Factory.Roles
	r.cfg.Factory.Roles = slices.DeleteFunc(slices.Clone(roles), func(role config.Role) bool { return role.Name == config.FactoryFixerRole })
	head = strings.Repeat("d", 40)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head, pr.Review.SHA, pr.Review.RunID = head, head, "r-no-fixer" })
	r.fixTick()
	want.Refused, want.Why = "r-no-fixer", factoryread.AutofixNoFixer
	if got := r.autofixDecision(); got != want {
		t.Fatalf("no fixer for the PR: %+v, want %+v", got, want)
	}

	r.cfg.Factory.Roles = roles
	head = strings.Repeat("f", 40)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head, pr.Review.SHA, pr.Review.RunID = head, head, "r-new" })
	r.fixTick()
	if got := r.autofixDecision(); got.Review != "r-new" || got.Refused != "" {
		t.Fatalf("a queue on a later review: %+v, want that review and no refusal", got)
	}
}
