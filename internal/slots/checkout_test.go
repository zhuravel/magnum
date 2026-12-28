package slots

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/steps"
	"github.com/zhuravel/magnum/internal/store"
)

func TestClaim(t *testing.T) {
	h := newHarness(t)
	repo := h.repo()
	pr := h.pr(repo.ID, 7, h.shaPR7, store.PRQueued)
	if _, err := h.m.Claim(h.ctx, pr, h.pool); !errors.Is(err, ErrNoFreeSlot) {
		t.Fatalf("Claim with no slots: err = %v, want ErrNoFreeSlot", err)
	}
	h.provisioned(1)
	h.provisioned(2)
	sl, err := h.m.Claim(h.ctx, pr, h.pool)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if sl.State != store.SlotClaimed || store.Deref(sl.PRID) != pr.ID || sl.LastUsedAt == nil {
		t.Fatalf("claimed slot = %+v", sl)
	}
	got, _ := h.st.PRByID(h.ctx, pr.ID)
	if got.State != store.PRClaiming {
		t.Fatalf("pr state = %s", got.State)
	}
	a, err := h.st.OpenAssignmentBySlot(h.ctx, sl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if a.PRID != pr.ID || !slices.Equal(a.DBNames, h.pool.DBNames(sl.Name)) || a.Path != sl.Path {
		t.Fatalf("assignment = %+v", a)
	}
	// A PR that is not claimable is refused without trying every slot.
	if _, err := h.m.Claim(h.ctx, got, h.pool); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("second Claim: err = %v, want ErrConflict", err)
	}
	// Second PR gets the other slot; a third finds none.
	pr8 := h.pr(repo.ID, 8, h.shaPR8, store.PRQueued)
	sl8, err := h.m.Claim(h.ctx, pr8, h.pool)
	if err != nil || sl8.ID == sl.ID {
		t.Fatalf("Claim pr8 = %+v, %v", sl8, err)
	}
	pr9 := h.pr(repo.ID, 9, h.shaPR8, store.PRQueued)
	if _, err := h.m.Claim(h.ctx, pr9, h.pool); !errors.Is(err, ErrNoFreeSlot) {
		t.Fatalf("Claim pr9: err = %v", err)
	}
}

func TestCheckout(t *testing.T) {
	h := newHarness(t)
	h.provisioned(1)
	pr := h.pr(h.repo().ID, 7, h.shaPR7, store.PRQueued)
	sl, err := h.m.Claim(h.ctx, pr, h.pool)
	if err != nil {
		t.Fatal(err)
	}
	provisionedLock := store.Deref(sl.LockSHA)
	h.run.reset()
	h.clearScripts()
	h.now = t0.Add(time.Hour)
	if err := h.m.Checkout(h.ctx, sl, pr, h.pool, h.shaPR7); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	got := h.slot(sl.Name)
	if got.State != store.SlotClaimed {
		t.Fatalf("state = %s, want claimed (busy is the engine's job)", got.State)
	}
	if store.Deref(got.CheckedOutSHA) != h.shaPR7 || !got.DirtySchema || got.LastError != nil {
		t.Fatalf("slot = sha %s dirty %v err %v", store.Deref(got.CheckedOutSHA), got.DirtySchema, store.Deref(got.LastError))
	}
	if got.LastUsedAt == nil || !got.LastUsedAt.Equal(h.now) {
		t.Fatalf("last_used_at = %v", got.LastUsedAt)
	}
	if head := gitT(t, sl.Path, "rev-parse", "HEAD"); head != h.shaPR7 {
		t.Fatalf("HEAD = %s", head)
	}
	if b := gitT(t, sl.Path, "branch", "--show-current"); b != "" {
		t.Fatalf("not detached: %q", b)
	}
	if ref := gitT(t, h.main, "rev-parse", gitx.PRRef(7)); ref != h.shaPR7 {
		t.Fatalf("PR ref = %s", ref)
	}
	fetch := h.run.gitCalls("fetch")
	if len(fetch) < 1 || !fetch[0].Mutates {
		t.Fatalf("fetch calls = %v", fetch)
	}
	sw := h.run.gitCalls("switch", "--quiet", "--discard-changes", "--detach", gitx.PRRef(7))
	if len(sw) != 1 || !sw[0].Mutates {
		t.Fatalf("switch calls = %v", sw)
	}
	// Gemfile.lock changed → post_checkout through mise exec (30m, Mutates) and lock_sha updated.
	deps := h.scriptCalls(h.pool.PostCheckout[0])
	if len(deps) != 1 {
		t.Fatalf("deps calls = %d", len(deps))
	}
	if c := deps[0].Cmd; c.Timeout != DepsTimeout || DepsTimeout != 30*time.Minute || !c.Mutates || deps[0].Env["WT_BRANCH"] != "review1" {
		t.Fatalf("deps cmd = %+v", c)
	}
	if got.LockSHA == nil || *got.LockSHA == provisionedLock {
		t.Fatalf("lock_sha not updated: %v (provisioned %s)", store.Deref(got.LockSHA), provisionedLock)
	}
	if !strings.Contains(readFile(t, filepath.Join(sl.Path, ".mise.local.toml")), `WT_BRANCH = "review1"`) {
		t.Fatal("mise not rendered")
	}
	// No reset_db during checkout.
	if n := len(h.scriptCalls(h.pool.ResetDB[0])); n != 0 {
		t.Fatalf("schema reset during checkout")
	}

	// Checking out the same head again (crash before the engine moved on) is safe.
	if err := h.m.Checkout(h.ctx, got, pr, h.pool, h.shaPR7); err != nil {
		t.Fatalf("repeat Checkout: %v", err)
	}
	if n := len(h.scriptCalls(h.pool.PostCheckout[0])); n != 1 {
		t.Fatalf("deps re-ran with an unchanged lock (%d)", n)
	}
}

// The engine reads the head a round checks out before the checkout (whether
// it changes the project config a running Claude session reloads), so it
// fetches first and checks out what it fetched: Fetch runs the checkout's
// fetch (the PR's head and, for a pool slot, the base branch) and
// CheckoutFetched does not fetch again. A ref that moved since (another
// fetch) fails the checkout instead of checking out a head nobody read.
func TestCheckoutFetchedReusesTheFetch(t *testing.T) {
	h := newHarness(t)
	h.provisioned(1)
	pr := h.pr(h.repo().ID, 7, h.shaPR7, store.PRQueued)
	sl, err := h.m.Claim(h.ctx, pr, h.pool)
	if err != nil {
		t.Fatal(err)
	}
	h.run.reset()
	head, err := h.m.Fetch(h.ctx, sl, pr, h.pool)
	if err != nil || head != h.shaPR7 {
		t.Fatalf("Fetch = %q, %v; want %s", head, err, h.shaPR7)
	}
	if n := len(h.run.gitCalls("fetch")); n != 2 {
		t.Fatalf("Fetch ran %d fetches, want the PR's head and the base branch", n)
	}
	h.run.reset()
	if err := h.m.CheckoutFetched(h.ctx, sl, pr, h.pool, h.shaPR7, head); err != nil {
		t.Fatalf("CheckoutFetched: %v", err)
	}
	if calls := h.run.gitCalls("fetch"); len(calls) != 0 {
		t.Fatalf("CheckoutFetched fetched again: %v", calls)
	}
	if got := h.slot(sl.Name); store.Deref(got.CheckedOutSHA) != h.shaPR7 || gitT(t, sl.Path, "rev-parse", "HEAD") != h.shaPR7 {
		t.Fatalf("checked out %s", store.Deref(got.CheckedOutSHA))
	}

	gitT(t, h.main, "update-ref", gitx.PRRef(7), h.shaPR8)
	err = h.m.CheckoutFetched(h.ctx, h.slot(sl.Name), pr, h.pool, h.shaPR7, head)
	if err == nil || !strings.Contains(err.Error(), "moved") {
		t.Fatalf("CheckoutFetched after the ref moved: %v, want a refusal", err)
	}
	if got := gitT(t, sl.Path, "rev-parse", "HEAD"); got != h.shaPR7 {
		t.Fatalf("HEAD = %s, want the fetched head kept", got)
	}

	other := h.pr(h.repo().ID, 8, h.shaPR8, store.PRQueued)
	if _, err := h.m.Fetch(h.ctx, sl, other, h.pool); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("Fetch into another PR's slot: %v, want ErrConflict", err)
	}
}

func TestCheckoutWithoutSchemaOrLockChanges(t *testing.T) {
	h := newHarness(t)
	h.provisioned(1)
	h.clearScripts() // the provisioning's own post_checkout run
	sl, _ := h.claimedCheckout(8, h.shaPR8)
	if sl.DirtySchema {
		t.Fatal("dirty_schema set for a README-only PR")
	}
	if n := len(h.scriptCalls(h.pool.PostCheckout[0])); n != 0 {
		t.Fatalf("deps ran %d times with unchanged lockfiles", n)
	}
}

// A pool on yarn reruns post_checkout when the PR adds or changes yarn.lock
// (from 2026-10-12 a pool's yarn install never ran: only Gemfile.lock and
// pnpm-lock.yaml were hashed); a checkout of the same head again keeps the
// hash and installs nothing.
func TestAChangedYarnLockRerunsPostCheckout(t *testing.T) {
	h := newHarness(t)
	h.provisioned(1)
	h.clearScripts() // the provisioning's own post_checkout run
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	deps := h.pool.PostCheckout[0]
	if n := len(h.scriptCalls(deps)); n != 0 {
		t.Fatalf("post_checkout ran %d times for a README-only head", n)
	}
	work := h.ownOrigin(t)
	before, head := store.Deref(sl.LockSHA), h.shaPR8
	for i, content := range []string{"yarn v1\n", "yarn v2\n"} {
		head = pushPR(t, work, 8, head, "yarn.lock", content)
		if err := h.m.Checkout(h.ctx, h.slot(sl.Name), pr, h.pool, head); err != nil {
			t.Fatalf("Checkout of yarn.lock %q: %v", content, err)
		}
		if n := len(h.scriptCalls(deps)); n != i+1 {
			t.Fatalf("yarn.lock %q: post_checkout ran %d times, want %d", content, n, i+1)
		}
		got := store.Deref(h.slot(sl.Name).LockSHA)
		if got == before {
			t.Fatalf("yarn.lock %q: lock_sha stayed %s", content, got)
		}
		before = got
	}
	if err := h.m.Checkout(h.ctx, h.slot(sl.Name), pr, h.pool, head); err != nil {
		t.Fatal(err)
	}
	if n := len(h.scriptCalls(deps)); n != 2 {
		t.Fatalf("post_checkout ran again for an unchanged checkout (%d)", n)
	}
	if got := store.Deref(h.slot(sl.Name).LockSHA); got != before {
		t.Fatalf("lock_sha of an unchanged checkout moved: %s, was %s", got, before)
	}
}

// A head whose files under the pool's post_checkout_paths differ from the
// last run's reruns post_checkout (a build whose output the checkout's code
// reads, such as a manifest of webpack's entry points, which goes stale when
// the base adds an entry); a head that changes a file outside them runs
// nothing, and neither does the same head again.
func TestAChangeUnderPostCheckoutPathsRerunsPostCheckout(t *testing.T) {
	h := newHarness(t)
	h.pool.PostCheckoutPaths = []string{"app/packs/"}
	h.provisioned(1)
	h.clearScripts() // the provisioning's own post_checkout run
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	deps := h.pool.PostCheckout[0]
	if n := len(h.scriptCalls(deps)); n != 0 {
		t.Fatalf("post_checkout ran %d times for a README-only head", n)
	}
	work := h.ownOrigin(t)
	before, head := store.Deref(sl.LockSHA), h.shaPR8
	for i, step := range []struct{ file, content string }{
		{"app/packs/application.js", "import './a'\n"},
		{"app/packs/stylesheets/bundle_new.scss", "body {}\n"},
		{"app/packs/application.js", "import './b'\n"},
	} {
		head = pushPR(t, work, 8, head, step.file, step.content)
		if err := h.m.Checkout(h.ctx, h.slot(sl.Name), pr, h.pool, head); err != nil {
			t.Fatalf("Checkout of %s: %v", step.file, err)
		}
		if n := len(h.scriptCalls(deps)); n != i+1 {
			t.Fatalf("%s %q: post_checkout ran %d times, want %d", step.file, step.content, n, i+1)
		}
		got := store.Deref(h.slot(sl.Name).LockSHA)
		if got == before {
			t.Fatalf("%s %q: lock_sha stayed %s", step.file, step.content, got)
		}
		before = got
	}
	for _, again := range []string{head, pushPR(t, work, 8, head, "app/other.js", "x\n")} {
		if err := h.m.Checkout(h.ctx, h.slot(sl.Name), pr, h.pool, again); err != nil {
			t.Fatal(err)
		}
		if n := len(h.scriptCalls(deps)); n != 3 {
			t.Fatalf("post_checkout ran again (%d) for a head with the same files under post_checkout_paths", n)
		}
		if got := store.Deref(h.slot(sl.Name).LockSHA); got != before {
			t.Fatalf("lock_sha moved to %s with no change under post_checkout_paths, was %s", got, before)
		}
	}
}

// An edit to the pool's post_checkout commands reruns them at the slot's
// next checkout, of the same head too; the checkout after that, with the
// commands as they are now, installs nothing.
func TestChangedPostCheckoutCommandsRerunIt(t *testing.T) {
	h := newHarness(t)
	h.provisioned(1)
	h.clearScripts() // the provisioning's own post_checkout run
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	if n := len(h.scriptCalls(h.pool.PostCheckout[0])); n != 0 {
		t.Fatalf("post_checkout ran %d times before the edit", n)
	}
	before := store.Deref(sl.LockSHA)
	h.pool.PostCheckout = append(slices.Clone(h.pool.PostCheckout), "yarn install --frozen-lockfile")
	for range 2 {
		if err := h.m.Checkout(h.ctx, h.slot(sl.Name), pr, h.pool, h.shaPR8); err != nil {
			t.Fatalf("Checkout: %v", err)
		}
	}
	for _, cmd := range h.pool.PostCheckout {
		if n := len(h.scriptCalls(cmd)); n != 1 {
			t.Errorf("%q ran %d times, want once after the edit", cmd, n)
		}
	}
	if got := store.Deref(h.slot(sl.Name).LockSHA); got == before {
		t.Fatalf("lock_sha stayed %s after the commands changed", got)
	}
}

func TestCheckoutUsesFetchedHeadWhenTargetMoved(t *testing.T) {
	h := newHarness(t)
	h.provisioned(1)
	stale := strings.Repeat("a", 40)
	pr := h.pr(h.repo().ID, 8, stale, store.PRQueued)
	sl, err := h.m.Claim(h.ctx, pr, h.pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.m.Checkout(h.ctx, sl, pr, h.pool, stale); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if got := h.slot(sl.Name); store.Deref(got.CheckedOutSHA) != h.shaPR8 {
		t.Fatalf("checked_out_sha = %s, want fetched %s", store.Deref(got.CheckedOutSHA), h.shaPR8)
	}
	evs, err := h.st.EventsBySubject(h.ctx, "slot:review1:pr:8:aaaaaaa", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs {
		if e.Kind == "slot.head_moved" && strings.Contains(e.Message, h.shaPR8[:7]) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no head_moved event in %+v", evs)
	}
}

func TestCheckoutRefusals(t *testing.T) {
	h := newHarness(t)
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	other := h.pr(h.repo().ID, 7, h.shaPR7, store.PRQueued)
	if err := h.m.Checkout(h.ctx, sl, other, h.pool, h.shaPR7); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("Checkout for another PR: err = %v, want ErrConflict", err)
	}
	// Re-review in a held slot after someone committed there → head_drift hold, HEAD untouched.
	if err := h.st.TransitionSlot(h.ctx, sl.ID, []string{store.SlotClaimed}, store.SlotHeld, nil); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(sl.Path, "README"), "human\n")
	gitT(t, sl.Path, "commit", "--quiet", "-am", "human")
	human := gitT(t, sl.Path, "rev-parse", "HEAD")
	wantHold(t, h.m.Checkout(h.ctx, h.slot(sl.Name), pr, h.pool, h.shaPR8), HoldHeadDrift)
	if head := gitT(t, sl.Path, "rev-parse", "HEAD"); head != human {
		t.Fatalf("HEAD moved to %s despite the hold", head)
	}
	got := h.slot(sl.Name)
	if store.Deref(got.HoldReason) != HoldHeadDrift || got.State != store.SlotHeld {
		t.Fatalf("slot = hold %v state %s", store.Deref(got.HoldReason), got.State)
	}
	// busy slots are never switched under a running round.
	if err := h.st.UpdateSlotFields(h.ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("hold_reason", nil) }); err != nil {
		t.Fatal(err)
	}
	if err := h.st.TransitionSlot(h.ctx, sl.ID, nil, store.SlotBusy, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Checkout(h.ctx, h.slot(sl.Name), pr, h.pool, h.shaPR8); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("Checkout of a busy slot: err = %v", err)
	}
}

// refs/magnum/pr/N in a slot's main clone is PR #N of the slot's own
// repository. A slot lent to a row of another repository (the factory's
// copies hold its tasks' owner rows, repository factory/<name>, numbered by
// task) keeps that ref at its release: the review daemon's slots of the same
// main clone still read it.
func TestReleaseKeepsThePRRefOfTheSlotsRepositoryForAnotherRepositorysRow(t *testing.T) {
	h := newHarness(t)
	sl := h.provisioned(1)
	gitT(t, h.main, "update-ref", gitx.PRRef(7), h.shaPR7) // PR #7 of talkable/talkable, fetched for its review
	other, err := h.st.UpsertRepo(h.ctx, store.Repo{NodeID: "factory:talkable", Owner: "factory", Name: "talkable",
		WatchOwner: "factory", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	owner := h.pr(other.ID, 7, "attempt-1", store.PRClaiming)
	got, err := h.m.Reserve(h.ctx, owner, h.pool)
	if err != nil || got.Name != sl.Name {
		t.Fatalf("Reserve = %s, %v", got.Name, err)
	}
	if err := h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "released"); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if got := h.slot(sl.Name); got.State != store.SlotFree || got.PRID != nil {
		t.Fatalf("released slot = %s, pr %v", got.State, got.PRID)
	}
	if ref := gitT(t, h.main, "rev-parse", gitx.PRRef(7)); ref != h.shaPR7 {
		t.Fatalf("refs/magnum/pr/7 = %s after the release, want PR #7's head %s", ref, h.shaPR7)
	}
}

func TestRelease(t *testing.T) {
	h := newHarness(t)
	sl, pr := h.claimedCheckout(7, h.shaPR7)
	if !sl.DirtySchema {
		t.Fatal("precondition: dirty_schema")
	}
	if err := h.st.TransitionSlot(h.ctx, sl.ID, []string{store.SlotClaimed}, store.SlotHeld, nil); err != nil {
		t.Fatal(err)
	}
	h.run.reset()
	h.clearScripts()
	if err := h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "pr_closed"); err != nil {
		t.Fatalf("Release: %v", err)
	}
	got := h.slot(sl.Name)
	if got.State != store.SlotFree || got.PRID != nil || got.CheckedOutSHA != nil || got.DirtySchema || got.LastError != nil {
		t.Fatalf("released slot = %+v", got)
	}
	if b := gitT(t, sl.Path, "branch", "--show-current"); b != "review1" {
		t.Fatalf("branch = %q", b)
	}
	if head := gitT(t, sl.Path, "rev-parse", "HEAD"); head != h.shaMaster {
		t.Fatalf("HEAD = %s, want master", head)
	}
	if _, err := gitx.New(h.run).RevParse(h.ctx, h.main, gitx.PRRef(7)); !errors.Is(err, gitx.ErrNoSuchRef) {
		t.Fatalf("PR ref still present: %v", err)
	}
	reset := h.run.gitCalls("switch", "--quiet", "--discard-changes", "--no-track", "-C", "review1", "origin/master")
	if len(reset) != 1 || !reset[0].Mutates {
		t.Fatalf("placeholder reset = %v", reset)
	}
	// Lock went back to master's → deps again. The databases keep the schema
	// they carry (LazySchema): no reset_db at release.
	var scripts []string
	for _, c := range h.scriptCalls("") {
		scripts = append(scripts, c.Script)
	}
	if want := []string{h.pool.PostCheckout[0]}; !slices.Equal(scripts, want) {
		t.Fatalf("scripts = %q, want %q", scripts, want)
	}
	if store.Deref(got.SchemaFP) != store.Deref(sl.SchemaFP) || got.SchemaFP == nil {
		t.Fatalf("schema fp = %v, want the one recorded before the release %v", got.SchemaFP, sl.SchemaFP)
	}
	if !h.hasEvent("slot.schema_kept") {
		t.Fatal("no slot.schema_kept event")
	}
	as, err := h.st.AssignmentsByPR(h.ctx, pr.ID)
	if err != nil || len(as) != 1 || as[0].EndedAt == nil || store.Deref(as[0].EndReason) != "pr_closed" {
		t.Fatalf("assignments = %+v, %v", as, err)
	}

	// Release of a free slot is refused.
	if err := h.m.Release(h.ctx, got, h.pool, "again"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("Release of a free slot: err = %v", err)
	}
}

func TestReleaseSchemaVersionMismatch(t *testing.T) {
	h := newHarness(t)
	sl, _ := h.claimedCheckout(8, h.shaPR8)
	// Someone migrated the slot's dev database by hand.
	h.my.add("20991231000000", "talkable_development__review1")
	h.clearScripts()
	if err := h.m.Release(h.ctx, sl, h.pool, "evicted"); err != nil {
		t.Fatal(err)
	}
	if n := len(h.scriptCalls(h.pool.ResetDB[0])); n != 1 {
		t.Fatalf("schema reset ran %d times, want 1", n)
	}
	if got := h.slot(sl.Name); got.State != store.SlotFree {
		t.Fatalf("state = %s", got.State)
	}

	// Matching version and clean flag → no reset.
	sl2, _ := h.claimAgain(t, 8, h.shaPR8)
	h.clearScripts()
	if err := h.m.Release(h.ctx, sl2, h.pool, "evicted"); err != nil {
		t.Fatal(err)
	}
	if n := len(h.scriptCalls(h.pool.ResetDB[0])); n != 0 {
		t.Fatalf("schema reset ran with a matching version")
	}
}

// claimAgain re-queues PR number and claims/checks out the free slot again.
func (h *harness) claimAgain(t *testing.T, number int, sha string) (store.Slot, store.PR) {
	t.Helper()
	pr := h.pr(h.repo().ID, number, sha, store.PRQueued)
	if err := h.st.TransitionPR(h.ctx, pr.ID, nil, store.PRQueued, nil); err != nil {
		t.Fatal(err)
	}
	pr, _ = h.st.PRByID(h.ctx, pr.ID)
	sl, err := h.m.Claim(h.ctx, pr, h.pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.m.Checkout(h.ctx, sl, pr, h.pool, sha); err != nil {
		t.Fatal(err)
	}
	return h.slot(sl.Name), pr
}

// eager makes the pool reload the base schema at release
// (reset_db_on_schema_change = false), the reload the tests below exercise.
func (h *harness) eager() {
	off := false
	h.pool.ResetDBOnSchemaChange = &off
}

func TestReleaseSchemaResetFailsTwiceBreaksSlot(t *testing.T) {
	h := newHarness(t)
	h.eager()
	sl, _ := h.claimedCheckout(7, h.shaPR7)
	h.failScript[h.pool.ResetDB[0]] = 2
	h.clearScripts()
	err := h.m.Release(h.ctx, sl, h.pool, "pr_closed")
	if !errors.Is(err, ErrBroken) {
		t.Fatalf("err = %v, want ErrBroken", err)
	}
	if n := len(h.scriptCalls(h.pool.ResetDB[0])); n != 2 {
		t.Fatalf("reset attempts = %d, want 2", n)
	}
	got := h.slot(sl.Name)
	if got.State != store.SlotBroken || got.LastError == nil || strings.Contains(*got.LastError, "ghp_") {
		t.Fatalf("slot = %s %v", got.State, store.Deref(got.LastError))
	}
}

// A release whose schema reset fails twice lets the slot's PR go with the
// slot: on 2026-10-14 two broken slots kept their PRs, whose next pushes
// waited for `magnum slots repair` while other slots were free. The PR's
// assignment closes and it claims another slot; the slot keeps the reset's
// error and a repair takes it back. A slot pinned while the reset ran
// keeps its PR, which waits for its own slot.
func TestAReleaseThatBreaksAnUnpinnedSlotFreesItsPR(t *testing.T) {
	t.Run("unpinned", func(t *testing.T) {
		h := newHarness(t)
		h.eager()
		sl, pr := h.claimedCheckout(7, h.shaPR7)
		h.failScript[h.pool.ResetDB[0]] = 2
		if err := h.m.Release(h.ctx, sl, h.pool, "evicted"); !errors.Is(err, ErrBroken) {
			t.Fatalf("err = %v, want ErrBroken", err)
		}
		got := h.slot(sl.Name)
		if got.State != store.SlotBroken || got.PRID != nil || !strings.Contains(store.Deref(got.LastError), "schema reset failed twice") {
			t.Fatalf("slot = %s pr %v last_error %q; want broken without its PR, the reset's error kept",
				got.State, got.PRID, store.Deref(got.LastError))
		}
		if _, err := h.openAssignment(pr.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("open assignment of the PR: %v, want none", err)
		}
		if _, err := h.st.SlotByPR(h.ctx, pr.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("SlotByPR = %v, want the PR without a slot", err)
		}
		h.provisioned(2)
		if err := h.st.TransitionPR(h.ctx, pr.ID, nil, store.PRQueued, nil); err != nil {
			t.Fatal(err)
		}
		pr, _ = h.st.PRByID(h.ctx, pr.ID)
		if other, err := h.m.Claim(h.ctx, pr, h.pool); err != nil || other.Name != h.pool.Slot(2) {
			t.Fatalf("Claim after the break = %s, %v; want %s", other.Name, err, h.pool.Slot(2))
		}
		if err := h.m.Repair(h.ctx, h.slot(sl.Name), h.pool); err != nil {
			t.Fatalf("Repair: %v", err)
		}
		if got := h.slot(sl.Name); got.State != store.SlotFree || got.PRID != nil {
			t.Fatalf("after the repair: %s pr %v", got.State, got.PRID)
		}
	})
	t.Run("pinned", func(t *testing.T) {
		h := newHarness(t)
		h.eager()
		sl, pr := h.claimedCheckout(7, h.shaPR7)
		h.failScript[h.pool.ResetDB[0]] = 2
		ctx := steps.WithFailpoint(h.ctx, func(subject, name string, at steps.Point) error {
			if name == "schema_check" && at == steps.BeforeRun {
				if err := h.m.Pin(h.ctx, sl); err != nil {
					t.Errorf("Pin: %v", err)
				}
			}
			return nil
		})
		if err := h.m.Release(ctx, sl, h.pool, "evicted"); !errors.Is(err, ErrBroken) {
			t.Fatalf("err = %v, want ErrBroken", err)
		}
		got := h.slot(sl.Name)
		if got.State != store.SlotBroken || !got.Pinned || store.Deref(got.PRID) != pr.ID {
			t.Fatalf("slot = %s pinned %v pr %v; want broken with its PR", got.State, got.Pinned, got.PRID)
		}
		if a, err := h.openAssignment(pr.ID); err != nil || a.SlotID != sl.ID {
			t.Fatalf("open assignment = %+v, %v; want the pinned slot's", a, err)
		}
	})
}

func TestReleaseSchemaResetRetriesOnce(t *testing.T) {
	h := newHarness(t)
	h.eager()
	sl, _ := h.claimedCheckout(7, h.shaPR7)
	h.failScript[h.pool.ResetDB[1]] = 1
	if err := h.m.Release(h.ctx, sl, h.pool, "pr_closed"); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if got := h.slot(sl.Name); got.State != store.SlotFree || got.DirtySchema {
		t.Fatalf("slot = %s dirty=%v", got.State, got.DirtySchema)
	}
}

func TestReleaseResumesAfterCrash(t *testing.T) {
	h := newHarness(t)
	sl, _ := h.claimedCheckout(7, h.shaPR7)
	crash := errors.New("crash")
	ctx := steps.WithFailpoint(h.ctx, func(subject, name string, at steps.Point) error {
		if name == "deps" && at == steps.BeforeRun {
			return crash
		}
		return nil
	})
	if err := h.m.Release(ctx, sl, h.pool, "pr_closed"); !errors.Is(err, crash) {
		t.Fatalf("err = %v, want crash", err)
	}
	if got := h.slot(sl.Name); got.State != store.SlotReleasing {
		t.Fatalf("state after crash = %s", got.State)
	}
	h.run.reset()
	if err := h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "pr_closed"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if n := len(h.run.gitCalls("switch")); n != 0 {
		t.Fatalf("resume repeated the placeholder reset (%d)", n)
	}
	if n := len(h.run.gitCalls("fetch")); n != 1 {
		t.Fatalf("resume fetched %d times, want once: its look whether the base moved", n)
	}
	if got := h.slot(sl.Name); got.State != store.SlotFree {
		t.Fatalf("state = %s", got.State)
	}
}

func TestReleaseRefusesPinned(t *testing.T) {
	h := newHarness(t)
	sl, _ := h.claimedCheckout(8, h.shaPR8)
	if err := h.m.Pin(h.ctx, sl); err != nil {
		t.Fatal(err)
	}
	wantHold(t, h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "evict"), HoldPinned)
	if got := h.slot(sl.Name); got.State != store.SlotClaimed {
		t.Fatalf("state = %s", got.State)
	}
}

func TestReserveLeavesThePRStateAlone(t *testing.T) {
	h := newHarness(t)
	sl := h.provisioned(1)
	pr := h.pr(h.repo().ID, 7, h.shaPR7, store.PRReviewed)
	got, err := h.m.Reserve(h.ctx, pr, h.pool)
	if err != nil || got.ID != sl.ID || got.State != store.SlotClaimed || store.Deref(got.PRID) != pr.ID {
		t.Fatalf("Reserve = %+v, %v", got, err)
	}
	if cur, _ := h.st.PRByID(h.ctx, pr.ID); cur.State != store.PRReviewed {
		t.Fatalf("PR state = %s, want reviewed", cur.State)
	}
	a, err := h.openAssignment(pr.ID)
	if err != nil || a.SlotID != sl.ID || len(a.DBNames) != 2 {
		t.Fatalf("assignment = %+v, %v", a, err)
	}
	// The PR's own slot is returned again; Checkout then works on it.
	again, err := h.m.Reserve(h.ctx, pr, h.pool)
	if err != nil || again.ID != sl.ID {
		t.Fatalf("second Reserve = %+v, %v", again, err)
	}
	if err := h.m.Checkout(h.ctx, again, pr, h.pool, h.shaPR7); err != nil {
		t.Fatalf("Checkout of a reserved slot: %v", err)
	}
	other := h.pr(h.repo().ID, 8, h.shaPR8, store.PRReviewed)
	if _, err := h.m.Reserve(h.ctx, other, h.pool); !errors.Is(err, ErrNoFreeSlot) {
		t.Fatalf("no free slot: err = %v", err)
	}
}

func TestDropGuardDerivation(t *testing.T) {
	g := DropGuard(config.Pool{SlotName: "review{n}",
		Databases: []string{"talkable_development__{slug}", "talkable_test__{slug}", "talkable_test_shard_1__{slug}"}})
	if g.Prefix != "talkable_" {
		t.Fatalf("prefix = %q, want the common start talkable_", g.Prefix)
	}
	for _, n := range []string{"talkable_test__review3", "talkable_development__review12", "talkable_test_shard_1__review1"} {
		if err := g.Check(n); err != nil {
			t.Errorf("%s refused: %v", n, err)
		}
	}
	for _, n := range []string{"talkable_test__repo1", "other_test__review1", "talkable_test__review", "talkable_test__review1x"} {
		if err := g.Check(n); err == nil {
			t.Errorf("%s allowed", n)
		}
	}
	dashed := DropGuard(config.Pool{SlotName: "example-review{n}", Databases: []string{"talkable_test__{slug}"}})
	if err := dashed.Check("talkable_test__example_review3"); err != nil {
		t.Errorf("a dashed slot name's sanitized slug refused: %v", err)
	}
	for _, n := range []string{"talkable_test__example-review3", "talkable_test__exampleXreview3", "talkable_test__review3"} {
		if dashed.Check(n) == nil {
			t.Errorf("%s allowed by the example-review{n} guard", n)
		}
	}
	one := DropGuard(config.Pool{SlotName: "review{n}", Databases: []string{"app_dev__{slug}"}})
	if one.Prefix != "app_dev__" || one.Check("app_dev__review4") != nil || one.Check("app_test__review4") == nil {
		t.Fatalf("single template guard = %+v", one)
	}
	for _, p := range []config.Pool{
		{SlotName: "review", Databases: []string{"talkable_test__{slug}"}}, // no {n}
		{SlotName: "review{n}"}, // no databases
		{SlotName: "review{n}", Databases: []string{"a__{slug}", "b__{slug}"}}, // no common prefix
	} {
		if g := DropGuard(p); g.AllowRegexp != nil || g.Check("talkable_test__review1") == nil {
			t.Errorf("DropGuard(%+v) = %+v, want the zero guard", p, g)
		}
	}
}

// Reserve takes only "the PR has no slot" for a missing row: a registry
// failure reading the PR's slot is the error, never a second slot for the PR
// or "no free slot".
func TestReserveReportsAFailedReadOfThePRsSlot(t *testing.T) {
	h := newHarness(t)
	h.provisioned(1)
	h.provisioned(2)
	pr := h.pr(h.repo().ID, 7, h.shaPR7, store.PRReviewed)
	sl, err := h.m.Reserve(h.ctx, pr, h.pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.DB().ExecContext(h.ctx, "UPDATE slots SET last_used_at = 'garbage' WHERE id = ?", sl.ID); err != nil {
		t.Fatal(err)
	}
	_, err = h.m.Reserve(h.ctx, pr, h.pool)
	if err == nil || errors.Is(err, ErrNoFreeSlot) || errors.Is(err, store.ErrNotFound) || !strings.Contains(err.Error(), "PR #7") {
		t.Fatalf("Reserve after a failed read = %v, want the read's error naming the PR", err)
	}
	if other := h.slot(h.pool.Slot(2)); other.State != store.SlotFree || other.PRID != nil {
		t.Fatalf("the other slot = %s for %v, want free", other.State, other.PRID)
	}
}

// The checkout's verify step takes only "no open assignment" for a missing
// row: a registry failure reading the assignment fails the step, so the
// assignment never silently keeps an older head.
func TestCheckoutVerifyReportsAFailedReadOfTheAssignment(t *testing.T) {
	h := newHarness(t)
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	a, err := h.openAssignment(pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.DB().ExecContext(h.ctx, "UPDATE assignments SET db_names_json = '{' WHERE id = ?", a.ID); err != nil {
		t.Fatal(err)
	}
	err = h.m.Checkout(h.ctx, h.slot(sl.Name), pr, h.pool, h.shaPR8)
	if err == nil || errors.Is(err, store.ErrNotFound) || !strings.Contains(err.Error(), "assignment") {
		t.Fatalf("Checkout with an unreadable assignment = %v, want the read's error", err)
	}
}

// The staging resolver installs the gems of a staging branch in a PR's slot.
// Bundler only adds, so the slot still holds the packages of its own commit:
// no other command runs, and the next checkout of that commit installs
// nothing.
func TestInstallGemsLeavesTheSlotsOwnPackages(t *testing.T) {
	h := newHarness(t)
	const gems, node = "bundle check >/dev/null || bundle install --jobs 4", "yarn install --frozen-lockfile"
	h.pool.PostCheckout = []string{gems, node, "yarn bundle"}
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	ran := func() [3]int {
		return [3]int{len(h.scriptCalls(gems)), len(h.scriptCalls(node)), len(h.scriptCalls("yarn bundle"))}
	}
	before := ran()
	if err := h.m.InstallGems(h.ctx, sl, h.pool); err != nil {
		t.Fatal(err)
	}
	want := [3]int{before[0] + 1, before[1], before[2]}
	if got := ran(); got != want {
		t.Fatalf("the commands ran %v times, want %v: the gems' once more alone", got, want)
	}
	if err := h.m.Checkout(h.ctx, h.slot(sl.Name), pr, h.pool, h.shaPR8); err != nil {
		t.Fatal(err)
	}
	if got := ran(); got != want {
		t.Errorf("after the next checkout the commands ran %v times, want %v still", got, want)
	}
}

// A line that runs another installer beside Bundler would replace what the
// slot's next user counts on, so it is left out whole.
func TestGemCommandsAreTheLinesThatRunBundlerAlone(t *testing.T) {
	want := []string{"bundle check >/dev/null 2>&1 || bundle install --jobs 4", "bundle  install", "bundle check &>/dev/null || bundle install"}
	pool := config.Pool{PostCheckout: append(slices.Clone(want), "bundle install && npm ci", "yarn bundle install", "bundle install & npm ci", "bundle install --jobs 4& npm ci",
		"bundle exec rake assets", "bundle", "")}
	if got := GemCommands(pool); !slices.Equal(got, want) {
		t.Errorf("GemCommands = %q, want %q", got, want)
	}
}
