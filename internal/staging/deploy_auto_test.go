package staging

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// editedMigration is the migration PR 3's older head adds and its newer
// head edits, in the tests of the merges that change a migration.
const editedMigration = "db/migrate/20261201090000_add_flag_to_coupons.rb"

// olderAndNewerHead makes PR 3: its older head adds editedMigration, its
// newer head, on top, edits it; PR 3's pull ref is the newer head. It
// returns both.
func (w *deployWorld) olderAndNewerHead() (older, newer string) {
	w.t.Helper()
	older = w.pr(3, "pr3", map[string]string{editedMigration: "add_column :coupons, :flag, :boolean\n", "app/c.rb": "c\n"})
	newer = w.prOn(3, "pr3-edit", older, map[string]string{editedMigration: "add_column :coupons, :flag, :boolean, default: false\n"})
	return older, newer
}

// mergeIntoStaging merges commit sha into origin's staging-void as a
// coworker's merge would (the staging then holds sha's migrations, which
// Jenkins ran there) and returns the new tip.
func (w *deployWorld) mergeIntoStaging(sha string) string {
	w.t.Helper()
	git := func(args ...string) string { w.t.Helper(); return gitIn(w.t, w.r, w.work, args...) }
	git("fetch", "-q", "origin", "staging-void")
	git("checkout", "-q", "--detach", "FETCH_HEAD")
	git("merge", "-q", "--no-edit", sha)
	tip := git("rev-parse", "HEAD")
	git("push", "-q", "origin", "HEAD:refs/heads/staging-void")
	git("checkout", "-q", "master")
	return tip
}

// A merge that changes a migration it does not add, an edit of one the
// env's tip already has, is named apart in the plan (MigrationEdits): an
// older head of the PR added it, so it ran on the env, and a migration that
// ran never runs again, so the env's database would silently keep the old
// version. It is no added migration (Migrations stays empty). Where the tip
// lacks the older head, the same newer head adds the migration, and there
// is no edit.
func TestThePlanNamesAMigrationTheMergeEditsApart(t *testing.T) {
	t.Parallel()
	w := newDeployWorld(t)
	older, _ := w.olderAndNewerHead()
	c := w.client()
	defer c.Close()
	before := w.plan(c, 3)
	if got := before.Envs[0]; !slices.Equal(got.Migrations, []string{editedMigration}) || len(got.MigrationEdits) != 0 {
		t.Fatalf("plan on a tip without the older head: %+v, want the migration added and no edit", got)
	}
	tip := w.mergeIntoStaging(older)
	p := w.plan(c, 3)
	got := p.Envs[0]
	if got.Tip != tip || !got.Clean || got.Why != "" {
		t.Fatalf("plan: %+v, want a clean merge on %s", got, short(tip))
	}
	if len(got.Migrations) != 0 {
		t.Errorf("migrations added: %q, want none (the older head added it, and it ran there)", got.Migrations)
	}
	if !slices.Equal(got.MigrationEdits, []string{editedMigration}) {
		t.Errorf("migration edits: %q, want %q", got.MigrationEdits, editedMigration)
	}
}

// The tip moves after the plan, and the merge on the new tip now edits a
// migration the plan did not show (its tip lacked the older head, which
// added it, so the plan named it as a migration Jenkins runs; a coworker
// merged that head since, and the edit would now never run): the effect
// stops, needs you, naming it, before anything is pushed, as it does for
// an added migration the plan did not show.
func TestAMergeThatNowEditsAMigrationThePlanDidNotShowNeedsYou(t *testing.T) {
	t.Parallel()
	w := newDeployWorld(t)
	older, _ := w.olderAndNewerHead()
	c := w.client()
	defer c.Close()
	p := w.plan(c, 3)
	if got := p.Envs[0]; len(got.MigrationEdits) != 0 {
		t.Fatalf("plan: %+v, want no edit", got)
	}
	moved := w.mergeIntoStaging(older)
	ids, err := c.Deploy(context.Background(), p, ByAuto)
	if err != nil {
		t.Fatal(err)
	}
	e := w.drive(c, ids[0], ended)
	if want := "the merge now changes migrations you did not see: " + editedMigration; e.State != EffectNeedsYou || !strings.Contains(e.Why, want) {
		t.Errorf("ended: %+v, want needs you, %q", e, want)
	}
	w.noPushSince(0, moved)
	if e.By != ByAuto {
		t.Errorf("by %q, want %q", e.By, ByAuto)
	}
}

// The review daemon's own decision is a by of its own (ByAuto): Deploy
// takes it, the journal and every event record it, as they do the
// operator's; any other word is still refused.
func TestDeployTakesTheDaemonsOwnDecisionAsBy(t *testing.T) {
	t.Parallel()
	w := newDeployWorld(t)
	c := w.client()
	defer c.Close()
	ids, err := c.Deploy(context.Background(), w.plan(c, 1), ByAuto)
	if err != nil || len(ids) != 1 {
		t.Fatalf("Deploy by %q: %v, %v", ByAuto, ids, err)
	}
	if e := w.effect(c, ids[0]); e.By != ByAuto {
		t.Errorf("effect by %q, want %q", e.By, ByAuto)
	}
	if j := w.journalAt(ids[0]); j == nil || j.By != ByAuto {
		t.Errorf("journal %+v, want by %q", j, ByAuto)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.delivered) == 0 {
		t.Fatal("no event delivered")
	}
	for _, d := range w.delivered {
		if !strings.Contains(d, "By:"+ByAuto+" ") {
			t.Errorf("event %q, want by %s", d, ByAuto)
		}
	}
}

// The plan showed the edit of a migration the env already has, the tip
// moved since (a coworker's push), and the merge on the new tip brings the
// same edit: the journal keeps the plan's edits (PlanEdits), so the edit is
// one you saw and the effect goes on to push the merge on the new tip, as
// it does for an added migration the plan showed.
func TestAMergeThatStillEditsTheMigrationThePlanShowedGoesOn(t *testing.T) {
	t.Parallel()
	w := newDeployWorld(t)
	older, _ := w.olderAndNewerHead()
	w.mergeIntoStaging(older)
	c := w.client()
	defer c.Close()
	p := w.plan(c, 3)
	if got := p.Envs[0]; !slices.Equal(got.MigrationEdits, []string{editedMigration}) {
		t.Fatalf("plan: %+v, want the edit of %s", got, editedMigration)
	}
	moved := w.coworker(nil)
	ids, err := c.Deploy(context.Background(), p, ByCLI)
	if err != nil || len(ids) != 1 {
		t.Fatalf("Deploy: %v, %v", ids, err)
	}
	if j := w.journalAt(ids[0]); j == nil || !slices.Equal(j.PlanEdits, []string{editedMigration}) {
		t.Fatalf("journal %+v, want the plan's edits", j)
	}
	e := w.finish(c, ids[0])
	if e.State != EffectDone {
		t.Fatalf("ended: %+v, want done", e)
	}
	if parents, _, _, _ := w.commitOf(e.Merge); len(parents) != 2 || parents[0] != moved {
		t.Errorf("the merge's parents are %q, want the moved tip %s first", parents, short(moved))
	}
}

// deliveredOf are the events delivered of effect id, whole.
func (w *deployWorld) deliveredOf(id EffectID) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, d := range w.delivered {
		if strings.HasPrefix(d, "{ID:"+string(id)+" ") {
			out = append(out, d)
		}
	}
	return out
}

// A deploy queued behind another one on its env says so in one event when
// Deploy writes it, its state queued, so the review daemon records it and
// every view shows it deploying the PR's head before its claim; a deploy
// that claims its env at once says nothing of a queue.
func TestADeployQueuedBehindAnotherSaysSoWhenItIsQueued(t *testing.T) {
	t.Parallel()
	w := newDeployWorld(t)
	c := w.client()
	defer c.Close()
	first := w.deploy(c, 1)
	ids, err := c.Deploy(context.Background(), w.plan(c, 9), ByAuto)
	if err != nil || len(ids) != 1 {
		t.Fatalf("Deploy: %v, %v", ids, err)
	}
	if e := w.effect(c, ids[0]); e.State != EffectQueued {
		t.Fatalf("the second deploy: %+v, want queued behind %s", e, first)
	}
	got := w.deliveredOf(ids[0])
	if len(got) != 1 || !strings.Contains(got[0], " State:queued ") || !strings.HasSuffix(got[0], " claim begin queued: waiting for void") {
		t.Fatalf("the queued deploy's events %q, want one that says it waits for void", got)
	}
	for _, d := range w.deliveredOf(first) {
		if strings.Contains(d, "queued:") {
			t.Errorf("the deploy that claimed void at once: %q", d)
		}
	}
}
