package factory

import (
	"path/filepath"
	"strconv"
	"testing"
)

// mergeOnPR makes, in the author's clone of origin, a merge of origin's
// master (moved on to a schema at version) into PR number's branch, and
// fetches it into the main clone mainClone, as the daemon's merge of the
// parent puts its commit in the objects a checkout shares; it returns the
// merge.
func (r *copiesRig) mergeOnPR(origin, mainClone string, number int, version string) string {
	r.t.Helper()
	work := filepath.Join(r.root, "author-"+filepath.Base(origin))
	branch := "pr" + strconv.Itoa(number)
	r.gitIn(work, "switch", "--quiet", "-C", "base-"+branch, "origin/master")
	r.write(filepath.Join(work, "db", "schema.rb"), schemaRB(version))
	r.gitIn(work, "add", "-A")
	r.gitIn(work, "commit", "--quiet", "-m", "the base moves on")
	r.gitIn(work, "switch", "--quiet", branch)
	r.gitIn(work, "merge", "--quiet", "--no-edit", "base-"+branch)
	merge := r.gitIn(work, "rev-parse", "HEAD")
	r.gitIn(work, "push", "--quiet", "--force", "origin", "HEAD:refs/heads/merged-"+branch)
	r.gitIn(mainClone, "fetch", "--quiet", "origin", "refs/heads/merged-"+branch)
	return merge
}

// A merge of the parent that changes the schema loads it before the
// fixer starts: the move of a fix copy to the daemon's merge runs the
// claim's protocol at the merge, and its databases, which lack the
// migration the base brought, get reset_db, which loads the merged
// schema; a per-PR checkout has no databases and loads nothing. Either is
// at the merge, detached, its owner row's head the merge.
func TestAParentMergeThatChangesTheSchemaLoadsItBeforeTheFixer(t *testing.T) {
	t.Run("a fix copy", func(t *testing.T) {
		r := newFixRig(t, 2, 1)
		r.pushPR(r.origin, 7, "fix.txt", "v1\n")
		w := r.prWork("talkable/talkable", 7)
		fc := r.claimFix(w)
		dev := "talkable_development__factory3"
		if v := r.dbs.get(dev); v != baseMigration {
			t.Fatalf("precondition: %s at %q, want the base %s", dev, v, baseMigration)
		}
		merge := r.mergeOnPR(r.origin, r.main, 7, "2026_11_14_000000")
		moved, err := r.c.MoveFix(r.ctx, w, merge)
		if err != nil || moved.Head != merge || moved.Name != fc.Name {
			t.Fatalf("MoveFix = %+v, %v; want %s at the merge", moved, err, fc.Name)
		}
		if got, branch := r.head(fc.Path); got != merge || branch != "" {
			t.Fatalf("the fix copy is at %s on %q, want the merge, detached", got, branch)
		}
		if resets := r.calls("bin/rails db:schema:load", fc.Path); len(resets) != 1 {
			t.Fatalf("reset_db ran %d times, want once for the merged schema", len(resets))
		}
		if v := r.dbs.get(dev); v != "20261114000000" {
			t.Fatalf("%s at %q after the move, want the merged schema", dev, v)
		}
		if owner, err := r.c.fixOwnerOf(r.ctx, w.ID); err != nil || owner.HeadSHA != merge {
			t.Fatalf("the owner row = %+v, %v; want it at the merge", owner, err)
		}
	})
	t.Run("a per-PR checkout", func(t *testing.T) {
		r := newFixRig(t, 2, 0)
		shop := r.addShop()
		r.pushPR(shop, 5, "fix.txt", "v1\n")
		w := r.prWork("example/shop", 5)
		fc := r.claimFix(w)
		merge := r.mergeOnPR(shop, filepath.Join(r.root, "shop"), 5, "2026_11_14_000000")
		moved, err := r.c.MoveFix(r.ctx, w, merge)
		if err != nil || moved.Head != merge || !moved.PerPR() {
			t.Fatalf("MoveFix = %+v, %v; want the per-PR checkout at the merge", moved, err)
		}
		if got, _ := r.head(fc.Path); got != merge {
			t.Fatalf("the checkout is at %s, want the merge", got)
		}
		if resets := r.calls("bin/rails db:schema:load", ""); len(resets) != 0 {
			t.Fatalf("reset_db ran %+v in a checkout with no databases", resets)
		}
	})
}

// A move of a fix copy whose reset_db for the merged schema failed halfway
// (its load began and never ended ok) loads again at the next move, though
// the development database then reads at the code's versions: a load cut
// short can leave a database the check does not read, the test database,
// behind. The move of a fix copy runs its reset_db as a claim's does
// (resetStep).
func TestAMoveRunsAResetThatBeganAndNeverEndedOkAgain(t *testing.T) {
	r := newFixRig(t, 2, 1)
	r.pushPR(r.origin, 7, "fix.txt", "v1\n")
	w := r.prWork("talkable/talkable", 7)
	fc := r.claimFix(w)
	merge := r.mergeOnPR(r.origin, r.main, 7, "2026_11_14_000000")
	r.failResets(fc.Name, connRefused)
	if _, err := r.c.MoveFix(r.ctx, w, merge); err == nil {
		t.Fatal("MoveFix = nil, want reset_db's failure")
	}
	dev := "talkable_development__" + fc.Name
	r.dbs.load(fc.Path, dev) // the merged schema in the development database alone
	if _, err := r.c.MoveFix(r.ctx, w, merge); err != nil {
		t.Fatalf("the next MoveFix = %v", err)
	}
	if resets := r.calls("bin/rails db:schema:load", fc.Path); len(resets) != 2 {
		t.Fatalf("reset_db ran %d times, want the failed load and one more", len(resets))
	}
}

// A switch back after a switch whose load was cut short loads again, though
// it goes to another head and the development database reads at that head's
// versions: the load may have left the test database half made. Once a load
// ended, the next switch loads for its own reasons alone.
func TestASwitchBackLoadsAfterALoadThatNeverEnded(t *testing.T) {
	r := newFixRig(t, 2, 1)
	r.pushPR(r.origin, 7, "fix.txt", "v1\n")
	w := r.prWork("talkable/talkable", 7)
	fc := r.claimFix(w)
	merge := r.mergeOnPR(r.origin, r.main, 7, "2026_11_14_000000")
	r.failResets(fc.Name, connRefused)
	if _, err := r.c.SwitchFix(r.ctx, w, merge); err == nil {
		t.Fatal("SwitchFix = nil, want reset_db's failure")
	}
	for i, want := range []int{2, 2, 3} { // back, back again with nothing to load, and to the merge's schema
		head := fc.Head
		if i == 2 {
			head = merge
		}
		if _, err := r.c.SwitchFix(r.ctx, w, head); err != nil {
			t.Fatalf("switch %d = %v", i, err)
		}
		if resets := r.calls("bin/rails db:schema:load", fc.Path); len(resets) != want {
			t.Fatalf("switch %d: reset_db ran %d times in all, want %d", i, len(resets), want)
		}
	}
}
