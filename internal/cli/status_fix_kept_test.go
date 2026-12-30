package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The card of a PR the factory fixes names each commit the factory kept of
// its fix checkout (the look's ledger: fixwork.Ledger.Kept), in a line after
// its off line: how many commits, the ref, since when, how long the ref
// stays and the git command that takes them, the main clone under your home
// as ~/…; --json has the records as fix.kept. A PR with no kept commit has
// no such line. Before, only an event of the checkout in the agents store
// named the ref.
func TestStatusNamesTheKeptCommitOfAPRTheFactoryFixes(t *testing.T) {
	_, st, d, now := statusFixture(t)
	withFactoryFixer(t, d.Config)
	f := newFixFactory(t, st, d.Layout)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	prs := map[int]store.PR{}
	for n := 1; n <= 3; n++ {
		_, prs[n] = inspSeedPR(t, st, trialRepo, n, store.PRReviewed, nil)
		f.own(prs[n])
	}
	offAt, keptAt := now.Add(-33*time.Minute), now.Add(-32*time.Minute)
	one, four := strings.Repeat("a", 40), strings.Repeat("b", 40)
	mine := fixwork.KeptCommit{Ref: "refs/magnum/factory-kept/1/" + one, SHA: one, Commits: 1, Clone: filepath.Join(home, "Projects", "trial"), At: keptAt}
	f.work(trialRepo, 1, registry.PRWorkIdle, 0, func(u *registry.PRWorkUpdate) {
		u.FixOff(&fixwork.FixOff{Since: offAt, By: "magnum fix --off (cli)"})
		u.Ledger(fixwork.Ledger{Kept: []fixwork.KeptCommit{mine}})
	})
	f.work(trialRepo, 2, registry.PRWorkIdle, 0, func(u *registry.PRWorkUpdate) {
		u.Ledger(fixwork.Ledger{Kept: []fixwork.KeptCommit{
			{Ref: "refs/magnum/factory-kept/2/" + four, SHA: four, Commits: 4, Clone: "/srv/clones/trial", At: keptAt}}})
	})
	f.work(trialRepo, 3, registry.PRWorkIdle, 0, nil)

	card, js := statusCard(t, d, trialRepo+"#1")
	want := "  fix:       off since " + inspClock(now, offAt) + ", by somebody (the record does not say who)\n" +
		"             kept: 1 commit on no remote as refs/magnum/factory-kept/1/" + one + " since " + inspClock(now, keptAt) +
		", for at least 14 days and until 14 days after the PR closes: `git -C ~/Projects/trial cherry-pick " + one + "` takes it\n"
	if !strings.Contains(card, want) {
		t.Errorf("the card of #1 lacks %q:\n%s", want, card)
	}
	var got struct {
		Detail struct {
			Fix struct {
				Kept []fixwork.KeptCommit `json:"kept"`
			} `json:"fix"`
		} `json:"detail"`
	}
	if err := json.Unmarshal([]byte(js), &got); err != nil || len(got.Detail.Fix.Kept) != 1 || got.Detail.Fix.Kept[0] != mine {
		t.Errorf("the JSON's detail.fix.kept = %+v, %v, want %+v:\n%s", got.Detail.Fix.Kept, err, mine, js)
	}

	card, _ = statusCard(t, d, trialRepo+"#2")
	want = "  fix:       kept: 4 commits on no remote as refs/magnum/factory-kept/2/" + four + " since " + inspClock(now, keptAt) +
		", for at least 14 days and until 14 days after the PR closes: `git -C /srv/clones/trial log --oneline " + four + " --not --remotes` lists them, " +
		"`git merge " + four + "` on the PR's branch takes them\n"
	if !strings.Contains(card, want) {
		t.Errorf("the card of #2 lacks %q:\n%s", want, card)
	}
	if card, _ := statusCard(t, d, trialRepo+"#3"); strings.Contains(card, "kept:") || strings.Contains(card, "  fix:       ") {
		t.Errorf("the card of #3, which has no kept commit, no loop and no opt-out:\n%s", card)
	}
}

// A kept commit that is a merge is named with `git merge`, never the
// cherry-pick git refuses for a merge, and one the factory found in the
// clone with no record (no time: nothing says when its ref was made) says
// no "since"; --json leaves its time out.
func TestStatusNamesAKeptMergeAndAKeptCommitWithNoTime(t *testing.T) {
	_, st, d, now := statusFixture(t)
	withFactoryFixer(t, d.Config)
	f := newFixFactory(t, st, d.Layout)
	_, pr := inspSeedPR(t, st, trialRepo, 1, store.PRReviewed, nil)
	f.own(pr)
	keptAt := now.Add(-32 * time.Minute)
	merge, found := strings.Repeat("c", 40), strings.Repeat("d", 40)
	f.work(trialRepo, 1, registry.PRWorkIdle, 0, func(u *registry.PRWorkUpdate) {
		u.Ledger(fixwork.Ledger{Kept: []fixwork.KeptCommit{
			{Ref: "refs/magnum/factory-kept/1/" + merge, SHA: merge, Commits: 1, Merge: true, Clone: "/srv/clones/trial", At: keptAt},
			{Ref: "refs/magnum/factory-kept/1/" + found, SHA: found, Commits: 2, Clone: "/srv/clones/trial"}}})
	})
	card, js := statusCard(t, d, trialRepo+"#1")
	want := "  fix:       kept: 1 commit on no remote as refs/magnum/factory-kept/1/" + merge + " since " + inspClock(now, keptAt) +
		", for at least 14 days and until 14 days after the PR closes: `git -C /srv/clones/trial show " + merge + "` shows the merge, `git merge " + merge +
		"` on the PR's branch takes it\n" +
		"             kept: 2 commits on no remote as refs/magnum/factory-kept/1/" + found +
		", for at least 14 days and until 14 days after the PR closes: `git -C /srv/clones/trial log --oneline " + found + " --not --remotes` lists them, " +
		"`git merge " + found + "` on the PR's branch takes them\n"
	if !strings.Contains(card, want) || strings.Contains(card, "cherry-pick") {
		t.Errorf("the card lacks %q, or names a cherry-pick:\n%s", want, card)
	}
	var got struct {
		Detail struct {
			Fix struct {
				Kept []map[string]any `json:"kept"`
			} `json:"fix"`
		} `json:"detail"`
	}
	if err := json.Unmarshal([]byte(js), &got); err != nil || len(got.Detail.Fix.Kept) != 2 {
		t.Fatalf("the JSON's detail.fix.kept = %+v, %v, want the two records:\n%s", got.Detail.Fix.Kept, err, js)
	}
	if kept := got.Detail.Fix.Kept; kept[0]["merge"] != true || kept[0]["at"] == nil || kept[1]["merge"] != nil || kept[1]["at"] != nil {
		t.Errorf("the JSON's detail.fix.kept = %+v, want the merge with its time, and the found commit with no merge key and no time", kept)
	}
}

// The off line of a PR whose loop at work runs on to its cycle boundary
// says so, with the stop that ends it now: `magnum fix --off` does not stop
// the cycle at work (DECISIONS "`magnum fix --off` ends a fix loop at work
// at its next cycle boundary"), and the card said only "off since …" beside
// a loop that went on to push. Before the push the cycle still finishes and
// pushes; after it, its re-review still finishes. A loop that started after
// the opt-out keeps its cycles, and a PR with no loop at work has nothing to
// run on: neither adds the words.
func TestStatusSaysTheLoopAtWorkRunsOnWhileFixIsOff(t *testing.T) {
	_, st, d, now := statusFixture(t)
	withFactoryFixer(t, d.Config)
	f := newFixFactory(t, st, d.Layout)
	started, offAt := now.Add(-30*time.Minute), now.Add(-10*time.Minute)
	off := func(u *registry.PRWorkUpdate) { u.FixOff(&fixwork.FixOff{Since: offAt, By: "magnum fix --off (cli)"}) }
	for n, phase := range map[int]string{1: registry.PRWorkFixing, 2: registry.PRWorkLocalReview, 3: registry.PRWorkPushing,
		4: registry.PRWorkReviewing, 5: registry.PRWorkHeld, 6: registry.PRWorkIdle} {
		_, pr := inspSeedPR(t, st, trialRepo, n, store.PRReviewed, nil)
		f.own(pr)
		f.work(trialRepo, n, phase, 1, off)
		f.file(trialRepo, n, "loop.json", map[string]any{"work": n, "started_at": started, "by": "autofix"})
	}
	line := "             off since " + inspClock(now, offAt) + ", by somebody (the record does not say who)"
	pushes := ": the loop at work still finishes this cycle and pushes; `magnum abort " + trialRepo + "#%d` stops it now\n"
	for n, want := range map[int]string{
		1: line + strings.Replace(pushes, "%d", "1", 1),
		2: line + strings.Replace(pushes, "%d", "2", 1),
		3: line + strings.Replace(pushes, "%d", "3", 1),
		4: line + ": the loop at work still finishes this cycle's re-review; `magnum abort " + trialRepo + "#4` stops it now\n",
	} {
		if card, _ := statusCard(t, d, trialRepo+"#"+string(rune('0'+n))); !strings.Contains(card, want) {
			t.Errorf("the card of #%d lacks %q:\n%s", n, want, card)
		}
	}
	for _, n := range []int{5, 6} { // held for you, and no loop: nothing runs on
		card, _ := statusCard(t, d, trialRepo+"#"+string(rune('0'+n)))
		if !strings.Contains(card, "off since "+inspClock(now, offAt)+", by somebody (the record does not say who)\n") || strings.Contains(card, "magnum abort") {
			t.Errorf("the card of #%d, whose loop is not at work:\n%s", n, card)
		}
	}
	_, js := statusCard(t, d, trialRepo+"#2")
	if !strings.Contains(js, `"off_runs": "the loop at work still finishes this cycle and pushes; `) {
		t.Errorf("the JSON of #2 lacks fix.off_runs:\n%s", js)
	}

	// magnum's own loop says the same; one you asked for while the PR was
	// already off keeps its cycles, and its off line stays as it was.
	ctx := context.Background()
	repo, err := st.RepoByFullName(ctx, "talkable/talkable")
	if err != nil {
		t.Fatal(err)
	}
	own := func(n int, st0 engine.FixState, o engine.FixOff) {
		pr, err := st.PRByRepoNumber(ctx, repo.ID, n)
		if err != nil {
			t.Fatal(err)
		}
		f.kv(engine.KVPRFix(pr.ID), st0)
		f.kv(engine.KVPRFixOff(pr.ID), o)
	}
	own(11920, engine.FixState{Cycle: 1, Cap: 3, Phase: engine.FixPhaseFixing, By: "autofix", StartedAt: started, Role: "claude-fix"},
		engine.FixOff{Since: offAt, By: "magnum fix --off"})
	own(11931, engine.FixState{Cycle: 1, Cap: 3, Phase: engine.FixPhaseFixing, By: "magnum fix", StartedAt: started, Role: "claude-fix"},
		engine.FixOff{Since: started.Add(-time.Hour), By: "magnum fix --off"})
	want := "             off since " + inspClock(now, offAt) + ", by somebody (the record does not say who): the loop at work still finishes this cycle and pushes; " +
		"`magnum abort talkable/talkable#11920` stops it now\n"
	if card, _ := statusCard(t, d, "11920"); !strings.Contains(card, want) {
		t.Errorf("the card of magnum's own loop lacks %q:\n%s", want, card)
	}
	if card, _ := statusCard(t, d, "11931"); !strings.Contains(card, "off since "+inspClock(now, started.Add(-time.Hour))+", by somebody (the record does not say who)\n") ||
		strings.Contains(card, "magnum abort") {
		t.Errorf("the card of a loop asked for while the PR was off:\n%s", card)
	}
}
