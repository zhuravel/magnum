package factory

// The checkouts the fixes of your PRs work in (DECISIONS "The factory's fix
// copies and per-PR checkouts"). A PR's fix work, its pr_work row, claims a
// checkout at the PR's remote head, apart from the tasks' copies. A
// repository whose [[factory.repo]] sets fix_copies has that many fix
// copies, numbered past its max_copies (isFixCopy) and set up, claimed,
// repaired and released as the tasks' copies are, with the same guards: a
// task never takes one, a fix never takes a task's, and max_active never
// counts them. Any other watched repository gets a per-PR checkout: a
// detached worktree of its main clone at the PR's head, in the factory's
// checkouts folder of magnum's data directory (fixCheckoutPath), with no
// setup, no databases and no services, removed once the PR's fix work
// ends. The checkout's reservation is the fix work's
// owner row in the agents store (fixOwner), so a restart finds the claim
// and its checkout; every step that changes a checkout is a step of the
// agents store (begin, ok or fail rows), which a cut claim resumes.

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/mysqlx"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/steps"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The owner rows of the PRs' fix work in the agents store: a repository of
// their own, factory-fix/fix (no task's or liaison's), each row numbered by
// its pr_work id, its node id factory:fix:<id>. A slot release leaves the
// review's refs/magnum/pr/N alone for a row of another repository than the
// slot's, as it does for a task's row.
// The runtime knows the same rows (runtime.FixRowOwner, FixNode): the
// fixer's sessions hang on them, and no task's role is theirs.
const (
	fixOwnerRepo     = runtime.FixRowOwner
	fixOwnerName     = runtime.FixRowName
	fixOwnerIdentity = "factory"
)

// fixRefPrefix holds the PR heads a fix claim fetches (fixRef), apart from
// the review's refs/magnum/pr/N in a main clone the two daemons share: a
// fix's fetch never moves the review's ref, and its release never deletes
// it.
const fixRefPrefix = "refs/magnum/factory-fix/"

// fixRef is where a fix claim fetches PR number's head in its main clone.
func fixRef(number int) string { return fixRefPrefix + strconv.Itoa(number) }

// factoryHeldPrefix holds the merges of a PR's parent the factory holds
// for your y (fix_held_merge.go: factoryHeldRef), in the checkout's main
// clone, apart from magnum's refs/magnum/held/<PR id>: a per-PR checkout's
// main clone is shared with magnum's slots, magnum's startup sweep deletes
// every ref under refs/magnum/held/ that no row of its own names, and a
// PR id there is magnum's id space, not the factory's.
const factoryHeldPrefix = "refs/magnum/factory-held/"

// factoryHeldRef is the ref that keeps PR work id's held merge from git gc,
// by the pr_work id (no repository's name, ".github" among them, makes a
// name git refuses).
func factoryHeldRef(id int64) string { return factoryHeldPrefix + strconv.FormatInt(id, 10) }

func fixOwnerNode(id int64) string { return runtime.FixNode(id) }

// fixOwnerWork is the pr_work row an owner row's node id names (fixOwner),
// false for a row that is no fix work's.
func fixOwnerWork(nodeID string) (int64, bool) { return runtime.FixWorkOf(nodeID) }

// fixOwnerPR is the PR an owner row stands for, owner/name and its number,
// read from the URL fixOwner gives it (https://github.com/<owner>/<name>/
// pull/<N>); "" and 0 for a URL of another form.
func fixOwnerPR(owner store.PR) (string, int) {
	rest, ok := strings.CutPrefix(owner.URL, "https://github.com/")
	repo, n, cut := strings.Cut(rest, "/pull/")
	number, err := strconv.Atoi(n)
	if !ok || !cut || err != nil || number < 1 || strings.Count(repo, "/") != 1 {
		return "", 0
	}
	return repo, number
}

// workKey names PR work w as the events do: owner/name#N.
func workKey(w registry.PRWork) string { return w.Repo + "#" + strconv.Itoa(w.Number) }

// FixCheckout is the checkout a PR's fix works in: a fix copy of its
// repository (Number, the copy's, with the copy's Port and Env) or its
// per-PR checkout (Number 0, no port, no env), at Head, the PR's remote
// head the claim fetched (or the daemon's merge of the parent on it:
// MoveFix), and the main clone it shares its objects and refs with
// (MainClone: the [[factory.repo]]'s, else the one a per-PR checkout was
// added from, which magnum's slots share), where the base is fetched. Kept
// are the commits on no remote that the claim or the move kept under refs of
// the main clone before it moved the checkout's HEAD away or let a checkout
// of the other kind go (keepUnpushed); a claim or a move that failed
// answers them too, with nothing else of the checkout, since a keep is
// never made twice.
type FixCheckout struct {
	Name, Path string
	Number     int
	Head       string
	Port       int
	Env        map[string]string
	MainClone  string
	Kept       []fixwork.KeptCommit
}

// PerPR reports whether the checkout is a per-PR checkout, not a fix copy.
func (f FixCheckout) PerPR() bool { return f.Number == 0 }

// FixReservation is a checkout the fix work of a PR (its pr_work row)
// holds, from its claim until its release: the checkout's name, whether it
// is a per-PR checkout, and the PR as the checkout's owner row names it
// (Repo, owner/name, and Number), which a release of work whose row is
// gone reads.
type FixReservation struct {
	WorkID   int64
	Checkout string
	PerPR    bool
	Repo     string
	Number   int
}

// fixOwner upserts the owner row of PR work w in the agents store: number
// w's id, URL the PR's page, head the PR's remote head the claim fetched,
// base the PR's base branch (fixBase).
func (c *copySet) fixOwner(ctx context.Context, w registry.PRWork, head string) (store.PR, error) {
	repo, err := c.st.UpsertRepo(ctx, store.Repo{NodeID: fixOwnerRepo, Owner: fixOwnerRepo, Name: fixOwnerName,
		WatchOwner: fixOwnerRepo, Mode: store.RepoModePerPR})
	if err != nil {
		return store.PR{}, fmt.Errorf("the owner row of %s: %w", workKey(w), err)
	}
	title := workKey(w)
	up, err := c.st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: fixOwnerNode(w.ID), Number: int(w.ID),
		URL: "https://github.com/" + w.Repo + "/pull/" + strconv.Itoa(w.Number), HeadSHA: head, Title: &title, BaseRef: c.fixBase(ctx, w),
		GHState: store.GHOpen, InitialState: store.PRClaiming, Identity: fixOwnerIdentity})
	if err != nil {
		return store.PR{}, fmt.Errorf("the owner row of %s: %w", workKey(w), err)
	}
	return up.PR, nil
}

// fixOwnerOf is PR work id's owner row as it is (store.ErrNotFound before
// its first claim).
func (c *copySet) fixOwnerOf(ctx context.Context, id int64) (store.PR, error) {
	repo, err := c.st.RepoByFullName(ctx, fixOwnerRepo+"/"+fixOwnerName)
	if err != nil {
		return store.PR{}, err
	}
	pr, err := c.st.PRByRepoNumber(ctx, repo.ID, int(id))
	if err != nil {
		return store.PR{}, err
	}
	if pr.NodeID != fixOwnerNode(id) {
		return store.PR{}, fmt.Errorf("the owner row of pr work %d: %w", id, store.ErrNotFound)
	}
	return pr, nil
}

// fixPlace is where a PR's fix works: its repository's fix copies (copies:
// a [[factory.repo]] that sets fix_copies), else a per-PR checkout of the
// repository's main clone, clone (the [[factory.repo]]'s, else the
// [[pool]]'s, else the clone under its [[watch]]'s clone_root, which
// magnum's review or a fix claim made: fix_clone.go).
type fixPlace struct {
	repo   config.FactoryRepo
	copies bool
	clone  string
}

// fixPlaceOf is where PR work w's fix works (fixPlace). A watched
// repository with no clone yet is a wait (noCopy) that names where its
// clone goes: the fix claim clones it there (ClaimFix), the look and the
// others wait.
func (c *copySet) fixPlaceOf(ctx context.Context, w registry.PRWork) (fixPlace, error) {
	if repo, ok := c.cfg.FactoryRepo(w.Repo); ok {
		return fixPlace{repo: repo, copies: repo.FixCopies > 0, clone: repo.MainClone}, nil
	}
	if p := c.cfg.PoolFor(w.Repo); p != nil {
		return fixPlace{clone: p.MainClone}, nil
	}
	watch := c.cfg.WatchFor(w.Repo)
	if watch == nil {
		return fixPlace{}, fmt.Errorf("no [[watch]] covers %s", w.Repo)
	}
	clone, found, err := c.slots.MainClonePath(ctx, *watch, w.Repo)
	if err != nil {
		return fixPlace{}, err
	}
	if !found {
		return fixPlace{}, noCopy{what: fmt.Sprintf("no clone of %s under %s yet (a fix's claim clones it)", w.Repo, slots.CloneRoot(*watch)),
			clone: &cloneTarget{watch: *watch, path: clone}}
	}
	return fixPlace{clone: clone}, nil
}

// ClaimFix hands PR work w a checkout at the PR's remote head: a watched
// repository with no clone yet is cloned first (cloneFix: a clone another
// clone step makes now is a wait, and one that fails is cloneFailed), then
// it fetches the head into the main clone (fixRef: a step of subject
// fix:<repo>#<N>, a new generation each claim), then takes the checkout the
// PR holds, else a fix copy (reserve: the PR's last copy first, else a free
// one, else one added up to fix_copies; none left is ErrNoCopy, "copy: all
// 2 busy", a wait that costs the PR nothing) or its per-PR checkout
// (perPRCheckout), and runs the fix claim's protocol (prepareFix) under the
// checkout's own lock. A checkout of the other kind the PR still holds (the
// configuration changed) is released first, before the fetch: its release
// deletes the fix ref, which the per-PR checkout's worktree add then reads.
func (c *copySet) ClaimFix(ctx context.Context, w registry.PRWork) (FixCheckout, error) {
	place, err := c.fixPlaceOf(ctx, w)
	if nc, ok := errors.AsType[noCopy](err); ok && nc.clone != nil {
		place, err = c.cloneFix(ctx, w, *nc.clone)
	}
	if _, wait := errors.AsType[noCopy](err); wait {
		return FixCheckout{}, err
	}
	if _, failed := errors.AsType[cloneFailed](err); failed {
		return FixCheckout{}, err
	}
	if err != nil {
		return FixCheckout{}, fmt.Errorf("claim a fix checkout for %s: %w", workKey(w), err)
	}
	kept, err := c.dropOtherCheckout(ctx, w, place.copies)
	if err != nil {
		return FixCheckout{Kept: kept}, fmt.Errorf("claim a fix checkout for %s: %w", workKey(w), err)
	}
	head, err := c.fetchFix(ctx, w, place.clone)
	if err != nil {
		return FixCheckout{Kept: kept}, fmt.Errorf("claim a fix checkout for %s: %w", workKey(w), err)
	}
	owner, err := c.fixOwner(ctx, w, head)
	if err != nil {
		return FixCheckout{Kept: kept}, fmt.Errorf("claim a fix checkout for %s: %w", workKey(w), err)
	}
	var fc FixCheckout
	if place.copies {
		fc, err = c.claimFixCopy(ctx, w, owner, place.repo, head)
	} else {
		fc, err = c.claimPerPR(ctx, w, owner, place.clone, head)
	}
	fc.Kept = append(kept, fc.Kept...)
	return fc, err
}

// fetchFix fetches PR work w's head into its fix ref in clone and returns
// it: a step of subject fix:<repo>#<N>, a new generation each claim.
func (c *copySet) fetchFix(ctx context.Context, w registry.PRWork, clone string) (string, error) {
	subject := "fix:" + workKey(w)
	if err := steps.ResetSubject(ctx, c.st, subject); err != nil {
		return "", err
	}
	head := ""
	err := steps.Step(ctx, c.st, subject, "fetch", func(ctx context.Context) error {
		var err error
		head, err = c.git.FetchPRInto(ctx, clone, w.Number, fixRef(w.Number))
		return err
	})
	return head, err
}

// dropOtherCheckout releases the checkout PR work w's owner row holds when
// it is of the other kind than the claim's (copies: a per-PR checkout, else
// a fix copy): the repository's fix_copies changed since the PR claimed it.
// Work with no owner row yet holds none. It returns the commits the release
// kept (releaseFixSlot), with an error too.
func (c *copySet) dropOtherCheckout(ctx context.Context, w registry.PRWork, copies bool) ([]fixwork.KeptCommit, error) {
	owner, err := c.fixOwnerOf(ctx, w.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sl, err := c.st.SlotByPR(ctx, owner.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	case (sl.Kind == store.SlotKindPerPR) != copies:
		return nil, nil
	}
	unlock := c.lockCopy(sl.Name)
	defer unlock()
	return c.releaseFixSlot(ctx, w, sl, "its repository's fix_copies changed")
}

// claimFixCopy is ClaimFix in a fix copy of repo.
func (c *copySet) claimFixCopy(ctx context.Context, w registry.PRWork, owner store.PR, repo config.FactoryRepo, head string) (FixCheckout, error) {
	sl, err := c.reserve(ctx, repo, owner, true)
	if _, wait := errors.AsType[noCopy](err); wait {
		return FixCheckout{}, err
	}
	if err != nil {
		return FixCheckout{}, fmt.Errorf("claim a fix copy for %s: %w", workKey(w), err)
	}
	n, ok := copyNumber(repo, sl.Name)
	if !ok {
		return FixCheckout{}, fmt.Errorf("claim a fix copy for %s: %s is no copy of %s (copy_name %q)", workKey(w), sl.Name, repo.Repo, repo.CopyName)
	}
	cp := copyOf(repo, sl, n)
	unlock := c.lockCopy(cp.Name)
	defer unlock()
	data := func(step claimStep) error {
		if w.Ledger.Recreate.For(head) { // you asked at this head (`magnum fix --recreate-dbs`, D): fix_recreate.go
			if err := c.recreateStep(repo, sl, cp, step); err != nil {
				return err
			}
		}
		return c.readyData(ctx, repo, sl, cp, step)
	}
	kept, err := c.prepareFix(ctx, w, owner, sl, head, "", data, nil)
	if err != nil {
		return FixCheckout{Kept: kept}, fmt.Errorf("claim %s for %s: %w", cp.Name, workKey(w), err)
	}
	return FixCheckout{Name: cp.Name, Path: cp.Path, Number: n, Head: head, Port: cp.Port, Env: cp.Env, MainClone: repo.MainClone, Kept: kept}, nil
}

// recreateAskedStep is the claim step that recreates a fix copy's databases
// you asked for (recreateStep), and recreateAskedWhy why its events say it
// runs.
const (
	recreateAskedStep = "recreate_dbs_asked"
	recreateAskedWhy  = "you asked to recreate the copy's databases"
)

// recreateStep is a fix claim's step (step, after the copy's guard) that
// recreates fix copy cp's databases, which you asked for
// (fixwork.Ledger.Recreate): the copy's own list alone, through its pool's
// drop guard (slots.Manager.RecreateDatabasesFor), then reset_db's load on
// the empty databases (runResetDB). Done once in the claim's steps: a claim
// cut short after it runs the rest, never it again.
func (c *copySet) recreateStep(repo config.FactoryRepo, sl store.Slot, cp Copy, step claimStep) error {
	return step.run(recreateAskedStep, func(ctx context.Context) error {
		c.event(ctx, cp.Name, "info", kindCopyResetDB, recreateAskedWhy+": recreate_dbs, then reset_db")
		if err := c.slots.RecreateDatabasesFor(ctx, sl, repo.Pool(), recreateAskedWhy, "then reset_db"); err != nil {
			return err
		}
		return c.runResetDB(ctx, repo, sl, cp)
	})
}

// claimPerPR is ClaimFix in PR work w's per-PR checkout of clone.
func (c *copySet) claimPerPR(ctx context.Context, w registry.PRWork, owner store.PR, clone, head string) (FixCheckout, error) {
	name := fixCheckoutName(w)
	unlock := c.lockCopy(name)
	defer unlock()
	sl, kept, err := c.perPRCheckout(ctx, w, owner, clone)
	if err != nil {
		return FixCheckout{Kept: kept}, fmt.Errorf("claim %s for %s: %w", name, workKey(w), err)
	}
	more, err := c.prepareFix(ctx, w, owner, sl, head, "", nil, nil)
	kept = append(kept, more...)
	if err != nil {
		return FixCheckout{Kept: kept}, fmt.Errorf("claim %s for %s: %w", name, workKey(w), err)
	}
	return FixCheckout{Name: sl.Name, Path: sl.Path, Head: head, MainClone: sl.MainClone, Kept: kept}, nil
}

// FixClone is the main clone a fix of repo's PR number works from (its
// fix copies' [[factory.repo]] main_clone, else the clone its per-PR
// checkout is added from, which magnum's slots share): where the request
// of a merge of the parent, and the ask of a fix whose only work is a
// conflict, look at the PR's merge with its base before any claim. A
// watched repository with no clone yet is a wait (noCopy): it never clones,
// only a fix's claim does (ClaimFix).
func (c *copySet) FixClone(ctx context.Context, w registry.PRWork) (string, error) {
	place, err := c.fixPlaceOf(ctx, w)
	if err != nil {
		return "", err
	}
	return place.clone, nil
}

// MoveFix moves the checkout PR work w holds to head, a commit the factory
// made on top of the PR's head its claim fetched (the daemon's merge of
// the PR's parent, which it pushed), as a claim at head would: its owner
// row's head, then the claim's protocol at head (prepareFix: the switch
// after its guard, and in a fix copy the data steps, readyData, after
// theirs). A fix copy whose databases lack a migration the merged code
// brings (mergedSchema: the base's migrations, newer than the development
// database's newest) runs reset_db first, which loads the merged schema,
// so the fixer's specs run on it; a per-PR checkout has no databases and
// loads nothing. A live fixer that reloads the checkout's project config is
// parked before the switch (parkReloading), and the cycle's next turn
// resumes it.
func (c *copySet) MoveFix(ctx context.Context, w registry.PRWork, head string) (FixCheckout, error) {
	return c.moveFix(ctx, w, head, "")
}

// SwitchFix is MoveFix for a head the checkout may have been at before and
// left since (fix_late.go: to a kept merge, and back to the PR's head): its
// steps are its own, so none is passed over as done by an earlier move or
// the claim, and the checkout is at head when it returns no error.
func (c *copySet) SwitchFix(ctx context.Context, w registry.PRWork, head string) (FixCheckout, error) {
	return c.moveFix(ctx, w, head, ":"+rand.Text()[:8])
}

// moveFix is MoveFix, its steps' subject ending in again ("" for MoveFix's).
func (c *copySet) moveFix(ctx context.Context, w registry.PRWork, head, again string) (FixCheckout, error) {
	place, err := c.fixPlaceOf(ctx, w)
	if err != nil {
		return FixCheckout{}, fmt.Errorf("move the fix checkout of %s: %w", workKey(w), err)
	}
	held, err := c.fixOwnerOf(ctx, w.ID)
	if err != nil {
		return FixCheckout{}, fmt.Errorf("move the fix checkout of %s: %w", workKey(w), err)
	}
	sl, err := c.st.SlotByPR(ctx, held.ID)
	if err != nil {
		return FixCheckout{}, fmt.Errorf("move the fix checkout of %s: %w", workKey(w), err)
	}
	owner, err := c.fixOwner(ctx, w, head)
	if err != nil {
		return FixCheckout{}, fmt.Errorf("move the fix checkout of %s: %w", workKey(w), err)
	}
	if !place.copies {
		unlock := c.lockCopy(sl.Name)
		defer unlock()
		kept, err := c.prepareFix(ctx, w, owner, sl, head, again, nil, c.fixAtWork(w))
		if err != nil {
			return FixCheckout{Kept: kept}, fmt.Errorf("move %s for %s to %s: %w", sl.Name, workKey(w), textx.ShortSHA(head), err)
		}
		return FixCheckout{Name: sl.Name, Path: sl.Path, Head: head, MainClone: sl.MainClone, Kept: kept}, nil
	}
	repo := place.repo
	n, ok := copyNumber(repo, sl.Name)
	if !ok {
		return FixCheckout{}, fmt.Errorf("move the fix checkout of %s: %s is no copy of %s (copy_name %q)", workKey(w), sl.Name, repo.Repo, repo.CopyName)
	}
	cp := copyOf(repo, sl, n)
	unlock := c.lockCopy(cp.Name)
	defer unlock()
	data := func(step claimStep) error {
		why, err := c.mergedSchema(ctx, repo, sl, cp)
		if err != nil {
			return err
		}
		if why != "" {
			if err := c.resetStep(repo, sl, cp, step, why); err != nil {
				return err
			}
		}
		return c.readyData(ctx, repo, sl, cp, step)
	}
	kept, err := c.prepareFix(ctx, w, owner, sl, head, again, data, c.fixAtWork(w))
	if err != nil {
		return FixCheckout{Kept: kept}, fmt.Errorf("move %s for %s to %s: %w", cp.Name, workKey(w), textx.ShortSHA(head), err)
	}
	return FixCheckout{Name: cp.Name, Path: cp.Path, Number: n, Head: head, Port: cp.Port, Env: cp.Env, MainClone: repo.MainClone, Kept: kept}, nil
}

// fixAtWork is who of PR work w's own fix sessions works in its checkout
// as a move of it reads them (MoveFix: paneInPath's atWork), as the
// runtime says (FixAtWork, as a task's guard reads AtWork): the role whose
// run is in flight (its agent may be changing the checkout), or the role
// whose pane you are in (you may be talking to the fixer there, and a move
// would switch HEAD under you), else nobody, its fixer waiting between the
// turns of a held cycle for the factory's next prompt, which the move comes
// before (fix_carry.go: the merge of a push someone else made while the
// factory held the fixer's commits). Copies with no runtime to ask (nil)
// let none of them pass, as at a claim.
func (c *copySet) fixAtWork(w registry.PRWork) ownAtWork {
	if c.atWork == nil {
		return nil
	}
	return func(ctx context.Context) (string, bool, error) { return c.atWork.FixAtWork(ctx, w.ID) }
}

// mergedSchema says why fix copy cp's databases need reset_db after a merge
// of the PR's parent moved it ("" when they do not): the merged code has a
// migration newer than the development database's newest
// (MAX(schema_migrations.version)), which the base brought. A database with
// no schema_migrations loads nothing here (readyData's check, which runs
// after it, does), nor does a repository with no reset_db.
func (c *copySet) mergedSchema(ctx context.Context, repo config.FactoryRepo, sl store.Slot, cp Copy) (string, error) {
	db := devDatabase(repo.Pool().DBNames(slots.SlotDBSlug(sl)))
	if c.my == nil || db == "" || len(repo.ResetDB) == 0 {
		return "", nil
	}
	have, err := c.my.SchemaMigrationsMax(ctx, db)
	switch {
	case errors.Is(err, mysqlx.ErrNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("the schema version of %s: %w", db, err)
	}
	known, err := codeVersions(cp.Path)
	if err != nil {
		return "", err
	}
	newest := ""
	for v := range known {
		if len(v) == len(have) && v > have && v > newest || have == "" && v > newest {
			newest = v
		}
	}
	if newest == "" {
		return "", nil
	}
	return fmt.Sprintf("the merge of the parent brings migration %s, newer than %s's %s", newest, db, cmp.Or(have, "empty schema")), nil
}

// fixCheckoutName is the slot name of PR work w's per-PR checkout:
// fix-<owner>/<name>#<N>.
func fixCheckoutName(w registry.PRWork) string { return "fix-" + workKey(w) }

// fixCheckoutPath is where PR work w's per-PR checkout goes: the factory's
// own folder of magnum's data directory, factory/checkouts/<owner>/<name>/
// pr-<N> (paths.Layout.FactoryCheckout), never the copies' folder of
// another repository. It holds no database, so the internal disk does.
func (c *copySet) fixCheckoutPath(w registry.PRWork) string {
	return c.cfg.Layout.FactoryCheckout(w.Repo, w.Number)
}

// perPRCheckout is PR work w's per-PR checkout of clone, reserved for owner
// (its row's pr_id from its creation on, so a removal finds even one a
// crash left half made): its row created, or revived after a removal, and
// its worktree added when it has none, as steps of subject slot:<name>:
// worktree_add (detached at the fix ref; a worktree an earlier try added
// stays) and claim (claimed, its HEAD recorded as its checkout, its
// assignment opened). A removal a crash cut short ends first. A directory
// at its path that no row of the factory's names is never taken. The
// caller holds the checkout's lock. It returns the commits a removal it
// ended kept (removePerPR), with an error too.
func (c *copySet) perPRCheckout(ctx context.Context, w registry.PRWork, owner store.PR, clone string) (store.Slot, []fixwork.KeptCommit, error) {
	name, path := fixCheckoutName(w), c.fixCheckoutPath(w)
	sl, err := c.st.SlotByName(ctx, name)
	fresh := false
	switch {
	case errors.Is(err, store.ErrNotFound):
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return store.Slot{}, nil, fmt.Errorf("%s already exists, and no fix checkout of the factory's is there: move it away", path)
		}
		id := owner.ID
		if sl, err = c.st.CreateSlot(ctx, store.Slot{Name: name, RepoFullName: w.Repo, Kind: store.SlotKindPerPR, Path: path,
			MainClone: clone, State: store.SlotProvisioning, PRID: &id}); err != nil {
			return store.Slot{}, nil, err
		}
		fresh = true
	case err != nil:
		return store.Slot{}, nil, err
	}
	var kept []fixwork.KeptCommit
	if sl.State == store.SlotRemoving {
		if kept, err = c.removePerPR(ctx, w, sl, "its fix work came back"); err != nil {
			return store.Slot{}, kept, err
		}
		if sl, err = c.st.SlotByID(ctx, sl.ID); err != nil {
			return store.Slot{}, kept, err
		}
	}
	switch {
	case sl.State == store.SlotRemoved:
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return store.Slot{}, kept, fmt.Errorf("%s already exists, and no fix checkout of the factory's is there: move it away", path)
		}
		if err := c.st.TransitionSlot(ctx, sl.ID, []string{store.SlotRemoved}, store.SlotProvisioning, func(u *store.SlotUpdate) {
			u.Set("pr_id", owner.ID)
			u.Set("path", path)
			u.Set("main_clone", clone)
			u.Set("last_error", nil)
		}); err != nil {
			return store.Slot{}, kept, err
		}
		if sl, err = c.st.SlotByID(ctx, sl.ID); err != nil {
			return store.Slot{}, kept, err
		}
		fresh = true
	case sl.PRID == nil || *sl.PRID != owner.ID:
		return store.Slot{}, kept, fmt.Errorf("%s is %s and not this PR's: %w", name, sl.State, store.ErrConflict)
	case sl.State != store.SlotProvisioning:
		return sl, kept, nil // the PR's, made before
	}
	sl, err = c.makePerPR(ctx, w, owner, sl, fresh)
	return sl, kept, err
}

// makePerPR runs the steps of per-PR checkout sl's making (perPRCheckout);
// fresh starts them over.
func (c *copySet) makePerPR(ctx context.Context, w registry.PRWork, owner store.PR, sl store.Slot, fresh bool) (store.Slot, error) {
	subject := "slot:" + sl.Name
	if fresh {
		if err := steps.ResetSubject(ctx, c.st, subject); err != nil {
			return store.Slot{}, err
		}
	}
	if err := steps.Step(ctx, c.st, subject, "worktree_add", func(ctx context.Context) error {
		list, err := c.git.WorktreeList(ctx, sl.MainClone)
		if err != nil {
			return err
		}
		if wt, ok := gitx.FindWorktree(list, sl.Path); ok && !gitx.AddInterrupted(wt) {
			if !wt.Prunable {
				return nil // an earlier try added it
			}
			if err := c.git.WorktreePrune(ctx, sl.MainClone); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(filepath.Dir(sl.Path), 0o750); err != nil {
			return err
		}
		if err := c.clearAddLeftover(ctx, w, sl); err != nil {
			return err
		}
		return c.git.WorktreeAdd(ctx, sl.MainClone, sl.Path, fixRef(w.Number), true, "")
	}); err != nil {
		return store.Slot{}, err
	}
	if err := steps.Step(ctx, c.st, subject, "claim", func(ctx context.Context) error {
		return c.claimMade(ctx, owner, sl)
	}); err != nil {
		return store.Slot{}, err
	}
	return c.st.SlotByID(ctx, sl.ID)
}

// clearAddLeftover clears what an add of per-PR checkout sl that was cut
// short left at its path, before the step adds it again
// (gitx.ClearInterruptedAdd): only below the factory's checkouts folder
// (paths.Layout.FactoryCheckouts), once no session or pane works in it
// (paneInPath, as its removal's guard reads it) and the checkout is
// neither pinned nor held nor in a person's pane (slots.GuardLive), with
// slots.EventLeftoverRemove events of the checkout. A worktree git lists
// and can use is the step's (an earlier try added it).
func (c *copySet) clearAddLeftover(ctx context.Context, w registry.PRWork, sl store.Slot) error {
	return c.git.ClearInterruptedAdd(ctx, sl.MainClone, sl.Path, gitx.LeftoverOptions{
		Within: c.cfg.Layout.FactoryCheckouts(),
		Live: func(ctx context.Context) error {
			if err := c.paneInPath(ctx, sl.Path, store.PR{}, nil, workKey(w)); err != nil {
				return err
			}
			return c.slots.GuardLive(ctx, sl)
		},
		Event: func(phase, level, msg string) {
			c.phaseAt(ctx, sl.Name, slots.EventLeftoverRemove, phase, level, msg)
		},
	})
}

// claimMade claims per-PR checkout sl, made for owner: its HEAD recorded
// as its checkout, then its assignment opened, each once (a crash between
// the two runs the step again).
func (c *copySet) claimMade(ctx context.Context, owner store.PR, sl store.Slot) error {
	cur, err := c.st.SlotByID(ctx, sl.ID)
	if err != nil {
		return err
	}
	head, err := c.git.RevParse(ctx, sl.Path, "HEAD")
	if err != nil {
		return err
	}
	if cur.State == store.SlotProvisioning {
		if err := c.st.TransitionSlot(ctx, sl.ID, []string{store.SlotProvisioning}, store.SlotClaimed, func(u *store.SlotUpdate) {
			u.Set("checked_out_sha", head)
			u.Set("last_used_at", c.now())
			u.Set("last_error", nil)
		}); err != nil {
			return err
		}
	}
	switch a, err := c.st.OpenAssignmentBySlot(ctx, sl.ID); {
	case err == nil && a.PRID == owner.ID:
		return nil
	case err == nil:
		return fmt.Errorf("%s has an open assignment of another row: %w", sl.Name, store.ErrConflict)
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	_, err = c.st.OpenAssignment(ctx, store.Assignment{PRID: owner.ID, SlotID: sl.ID, Path: sl.Path, HeadSHA: &head})
	return err
}

// prepareFix is the fix claim's protocol in checkout sl, in order: the
// switch to head, the PR's remote head the claim fetched (slots.Resync:
// detached, an operation left in progress aborted, its checkout recorded;
// nothing to do when the checkout is there already), then data's steps (a
// fix copy's readyData: reset_db, installs, the Redis flush; none for a
// per-PR checkout, which has no databases). Each is a step of subject
// slot:<name>:fix:<assignment>:<head> (and again: SwitchFix's), with begin and ok or fail rows, and
// runs the checkout's guard first: the switch's fixGuard, which keeps
// HEAD's commits on no remote before the switch moves HEAD away, and the
// data steps' fixDataGuard, which leaves HEAD alone, as they do. A claim
// cut short runs again the steps not done for that head, each after its
// guard, and never one that is done: a later claim at the same head keeps
// what the fixer did in the checkout, and one at a newer head switches to
// it. atWork is who of the PR's own fix sessions works in the checkout
// (paneInPath's; nil: every one of them holds the checkout, as at a claim).
// It returns the commits the switch's guard kept (fixGuard), with an error
// too.
func (c *copySet) prepareFix(ctx context.Context, w registry.PRWork, owner store.PR, sl store.Slot, head, again string,
	data func(step claimStep) error, atWork ownAtWork) ([]fixwork.KeptCommit, error) {
	a, err := c.st.OpenAssignmentBySlot(ctx, sl.ID)
	if err != nil {
		return nil, err
	}
	subject := fmt.Sprintf("slot:%s:fix:%d:%s", sl.Name, a.ID, textx.ShortSHA(head)) + again
	loads := subject
	if again != "" { // one record of the loads of all of them: a load an earlier one began and did not end runs again
		loads = fmt.Sprintf("slot:%s:fix:%d:switches", sl.Name, a.ID)
		if cut, err := steps.Unfinished(ctx, c.st, loads, resetLoadStep); err != nil {
			return nil, err
		} else if !cut {
			if err := steps.ResetSubject(ctx, c.st, loads); err != nil {
				return nil, err
			}
		}
	}
	guarded := func(guard func(ctx context.Context) error) claimStep {
		return claimStep{subject: loads, run: func(name string, fn func(ctx context.Context) error) error {
			return steps.Step(ctx, c.st, subject, name, func(ctx context.Context) error {
				if err := guard(ctx); err != nil {
					return err
				}
				return fn(ctx)
			})
		}}
	}
	var kept []fixwork.KeptCommit // what the switch's guard kept, also when the guard or the switch failed after it
	moves := guarded(func(ctx context.Context) error {
		k, err := c.fixGuard(ctx, w, owner, sl, head, atWork)
		kept = append(kept, k...)
		return err
	})
	if err := moves.run("switch", func(ctx context.Context) error { return c.switchFix(ctx, sl, a, head) }); err != nil {
		return kept, err
	}
	if data == nil {
		return kept, nil
	}
	return kept, data(guarded(func(ctx context.Context) error { return c.fixDataGuard(ctx, w, owner, sl, atWork) }))
}

// switchFix records head as the head of the claim's assignment a, the head
// it had first among the heads its claims switched to (claimedHeads), then
// switches checkout sl to it (slots.Resync) and records the time, which a
// person's typing in the PR's fix panes is read against (the guard). The
// release counts the assignment's heads as pushed (unpushedPastClaim), so a
// switch cut before the checkout moved (HEAD at the older head) or after it
// (HEAD at the assignment's) leaves no head of the PR's own to count as
// commits on no remote. The commits on no remote that HEAD carries were
// kept by the step's guard (fixOwnHead).
func (c *copySet) switchFix(ctx context.Context, sl store.Slot, a store.Assignment, head string) error {
	if was := store.Deref(a.HeadSHA); was != head {
		if err := c.addClaimedHead(ctx, a.ID, was); err != nil {
			return err
		}
		if err := c.st.UpdateAssignmentHead(ctx, a.ID, head); err != nil {
			return err
		}
	}
	if err := c.slots.Resync(ctx, sl, head); err != nil {
		return err
	}
	return c.st.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("last_used_at", c.now()) })
}

// fixKeptPrefix holds the commits on no remote a fix checkout's HEAD
// carries when a claim's switch or a release would leave them on no ref
// (keepUnpushed): fixKeptRef, apart from the fix refs
// (refs/magnum/factory-fix/<N>, which a release deletes) and the review's
// refs/magnum/pr/<N>. They are yours to look at until both their keep and
// their PR's close or merge are 14 days old, when they go (pruneKept).
const fixKeptPrefix = "refs/magnum/factory-kept/"

// fixKeptRef is where commit sha of PR number's fix checkout is kept.
func fixKeptRef(number int, sha string) string {
	return fixKeptPrefix + strconv.Itoa(number) + "/" + sha
}

// keepUnpushed keeps commit sha of checkout sl, what (HEAD, or the start
// of an operation in progress, which its abort puts HEAD back on), under
// fixKeptRef in its main clone, with a factory.fix_kept event that names
// the ref and what comes next (before), when it carries commits on no
// remote or magnum ref past the head the PR's last claim switched to
// (unpushedPastClaim): a claim's switch or a release leaves them on no ref,
// and the removal of a per-PR checkout deletes the reflog and the
// operation's state that still name them. A commit with no such commit
// (the PR's own old head after a force-push among them) keeps nothing.
// Once kept, the commits count as pushed, so a step run again keeps
// nothing twice: the caller gets what was kept this once (the ref, the
// commit, how many commits it carries, whether it is a merge, the main
// clone and the time; nil for nothing) and passes it up to the claim's or
// the release's answer, which the factory records on the PR's work. The
// commit's parents are read before the keep, as its count is: a merge (a
// held turn's merge of the base, a carry's merge of the PR's new head) is
// taken with `git merge`, never the cherry-pick git refuses for it.
func (c *copySet) keepUnpushed(ctx context.Context, w registry.PRWork, sl store.Slot, what, sha, before string) ([]fixwork.KeptCommit, error) {
	n, err := c.unpushedPastClaim(ctx, sl, sha)
	if err != nil || n == 0 {
		return nil, err
	}
	parents, err := c.git.Parents(ctx, sl.Path, sha)
	if err != nil {
		return nil, err
	}
	ref := fixKeptRef(w.Number, sha)
	if err := c.git.KeepCommit(ctx, sl.Path, ref, sha); err != nil {
		return nil, err
	}
	c.event(ctx, sl.Name, "info", "factory.fix_kept", fmt.Sprintf("%s %s of %s carries %d commit(s) on no remote: kept as %s before %s",
		what, textx.ShortSHA(sha), sl.Name, n, ref, before))
	return []fixwork.KeptCommit{{Ref: ref, SHA: sha, Commits: n, Merge: len(parents) > 1, Clone: sl.MainClone, At: c.now().UTC()}}, nil
}

// fixGuard is what the switch step of PR work w's claim runs before it
// moves checkout sl's HEAD away: no factory pane works in it (paneInPath:
// at a claim the PR's own fix sessions too; at a move, MoveFix, those of
// them atWork names), its HEAD is made the checkout's own, its commits on
// no remote kept (fixOwnHead, with head the PR's remote head), and magnum's
// slot guard lets it go (a person's agent or process in it, their changes).
// At a move, the live fixer that reloads the checkout's project config is
// parked last (parkReloading): the switch comes right after. It returns the
// commits it kept (fixOwnHead), also when the slot's guard or that park then
// holds the checkout.
func (c *copySet) fixGuard(ctx context.Context, w registry.PRWork, owner store.PR, sl store.Slot, head string, atWork ownAtWork) ([]fixwork.KeptCommit, error) {
	if err := c.paneInPath(ctx, sl.Path, owner, atWork, workKey(w)); err != nil {
		return nil, err
	}
	kept, err := c.fixOwnHead(ctx, w, sl, head, "the claim at the PR's head "+textx.ShortSHA(head))
	if err != nil {
		return kept, err
	}
	if err := c.slots.Guard(ctx, sl); err != nil || atWork == nil { // at a claim no session of the PR's lives (paneInPath)
		return kept, err
	}
	return kept, c.parkReloading(ctx, w, sl, head)
}

// fixDataGuard is what each step of PR work w's claim that moves no HEAD
// runs before it (a fix copy's readyData: reset_db, the installs, the Redis
// flush): no factory pane works in checkout sl (paneInPath), and magnum's
// slot guard without its look at HEAD lets it go (slots.GuardChanges: a
// person's agent or process in it, their changes). HEAD keeps its commits,
// which the next step that moves it (a claim's switch to a newer head, the
// release) keeps; a keep here would say something moved while nothing did,
// and a HEAD recorded here unkept would count as pushed (unpushedPastClaim).
// atWork is fixGuard's.
func (c *copySet) fixDataGuard(ctx context.Context, w registry.PRWork, owner store.PR, sl store.Slot, atWork ownAtWork) error {
	if err := c.paneInPath(ctx, sl.Path, owner, atWork, workKey(w)); err != nil {
		return err
	}
	return c.slots.GuardChanges(ctx, sl)
}

// fixOwnHead makes checkout sl's HEAD the checkout's own before a step of
// PR work w's claim or its release (before, which the event names) changes
// it, with head the PR's remote head the claim or the release fetched just
// now ("" when the release could not): the commits of HEAD on no remote or
// magnum ref past the PR's last claimed head are kept first (keepUnpushed;
// a HEAD at head has none), then those of the start of a rebase or a
// sequence of picks left in progress (gitx.InProgressStart: `magnum
// fix-sync` killed mid-replay leaves HEAD on a replayed commit and the
// fixer's own tip in the rebase's state alone), which the abort of the
// switch or the release puts HEAD back on before it moves HEAD away (a
// start HEAD descends from was kept with HEAD), and those of the newest
// commit marked bad and the start of a bisect left in progress
// (gitx.BisectHeads: HEAD waits at a midpoint older than both, which only
// the bisect's state names, and a per-PR checkout's removal deletes it), so
// none is left on no ref. Then a HEAD that moved off the recorded checkout
// is recorded as it (checked_out_sha), with a factory.fix_head event,
// whatever you typed into the PR's fix panes since the checkout. So no
// commit, whoever made it, is lost or holds the checkout (head_drift,
// unpushed_commits); only changes in its tree do, which magnum's slot guard
// and removeWorktree hold over your typing (dirty_worktree). It returns the
// commits it kept, with an error too (a keep made before a later step of it
// failed).
func (c *copySet) fixOwnHead(ctx context.Context, w registry.PRWork, sl store.Slot, head, before string) ([]fixwork.KeptCommit, error) {
	cur, err := c.st.SlotByID(ctx, sl.ID)
	if err != nil || !fsx.Exists(cur.Path) {
		return nil, err
	}
	got, err := c.git.RevParse(ctx, cur.Path, "HEAD")
	if err != nil {
		return nil, err
	}
	var kept []fixwork.KeptCommit
	if got != head {
		if kept, err = c.keepUnpushed(ctx, w, cur, "HEAD", got, before); err != nil {
			return kept, err
		}
	}
	more, err := c.keepInProgress(ctx, w, cur, got, before)
	kept = append(kept, more...)
	if err != nil {
		return kept, err
	}
	want := store.Deref(cur.CheckedOutSHA)
	if want == "" || got == want {
		return kept, nil
	}
	if err := c.st.UpdateSlotFields(ctx, cur.ID, func(u *store.SlotUpdate) { u.Set("checked_out_sha", got) }); err != nil {
		return kept, err
	}
	c.event(ctx, cur.Name, "info", "factory.fix_head", fmt.Sprintf("HEAD %s, past the checkout %s, has no commit on no ref: recorded as %s's checkout",
		textx.ShortSHA(got), textx.ShortSHA(want), cur.Name))
	return kept, nil
}

// keepInProgress keeps (keepUnpushed) the commits an operation left in
// progress in checkout sl holds apart from HEAD, got, before a step of PR
// work w's claim or release (before) moves HEAD away or removes the
// checkout: the start of a rebase or a sequence of picks
// (gitx.InProgressStart) and the newest commit marked bad and the start of
// a bisect (gitx.BisectHeads), each that is not HEAD. It returns what it
// kept, with an error too.
func (c *copySet) keepInProgress(ctx context.Context, w registry.PRWork, sl store.Slot, got, before string) ([]fixwork.KeptCommit, error) {
	op, start, err := c.git.InProgressStart(ctx, sl.Path)
	if err != nil {
		return nil, err
	}
	bad, from, err := c.git.BisectHeads(ctx, sl.Path)
	if err != nil {
		return nil, err
	}
	var kept []fixwork.KeptCommit
	for _, k := range []struct{ what, sha string }{
		{"the start of the " + op + " in progress,", start},
		{"the commit marked bad of the bisect in progress,", bad},
		{"the start of the bisect in progress,", from},
	} {
		if k.sha == "" || k.sha == got {
			continue
		}
		one, err := c.keepUnpushed(ctx, w, sl, k.what, k.sha, before)
		kept = append(kept, one...)
		if err != nil {
			return kept, err
		}
	}
	return kept, nil
}

// unpushedPastClaim counts the commits of commit sha of checkout sl on no
// remote or magnum ref and past the heads its claims switched to: its open
// assignment's, the PR's remote head the last claim fetched, so a force-push
// of the PR, which moves the fix ref off it at the release's fetch, leaves
// it pushed, and the heads the assignment had before (claimedHeads): a
// switch cut between the assignment's head and the checkout's move leaves
// HEAD at the older head, which the PR's force-push takes off every ref.
// The checkout's recorded head (checked_out_sha) is never taken as pushed:
// `magnum slots unpin` writes the HEAD of a head_drift or unpushed_commits
// hold there with no keep (C2 of T3b's third check).
func (c *copySet) unpushedPastClaim(ctx context.Context, sl store.Slot, sha string) (int, error) {
	var claimed []string
	switch a, err := c.st.OpenAssignmentBySlot(ctx, sl.ID); {
	case err == nil:
		if claimed, err = c.claimedHeads(ctx, a.ID); err != nil {
			return 0, err
		}
		if head := store.Deref(a.HeadSHA); head != "" && !slices.Contains(claimed, head) {
			claimed = append(claimed, head)
		}
	case !errors.Is(err, store.ErrNotFound):
		return 0, err
	}
	return c.git.UnpushedPast(ctx, sl.Path, sha, claimed...)
}

// claimedKey is the kv key of the agents store that holds the heads
// assignment id had before its claims switched it to a newer head of the
// PR (switchFix), oldest first, separated by spaces.
func claimedKey(id int64) string {
	return "factory.fix.assignment." + strconv.FormatInt(id, 10) + ".claimed"
}

// claimedHeads are the heads assignment id had before its head
// (claimedKey), nil for none.
func (c *copySet) claimedHeads(ctx context.Context, id int64) ([]string, error) {
	v, ok, err := c.st.GetKV(ctx, claimedKey(id))
	if err != nil || !ok {
		return nil, err
	}
	return strings.Fields(v), nil
}

// addClaimedHead adds head, the head assignment id had before a claim
// switches it to a newer one, to its claimedHeads ("" adds nothing). It is
// written before the assignment's new head, so a claim cut in between
// still counts both.
func (c *copySet) addClaimedHead(ctx context.Context, id int64, head string) error {
	heads, err := c.claimedHeads(ctx, id)
	if err != nil || head == "" || slices.Contains(heads, head) {
		return err
	}
	return c.st.SetKV(ctx, claimedKey(id), strings.Join(append(heads, head), " "))
}

// ReleaseFix hands PR work w's checkout back: a fix copy goes back to its
// pool clean, on its placeholder at origin/<base>, as a task's copy does
// (releaseFixSlot); a per-PR checkout is removed (removePerPR). Either is
// refused while one of the factory's sessions works in it (ErrPaneInCopy)
// or its guard holds it, and resumes where a crash cut it. PR work that
// holds no checkout has nothing to release. It takes only the checkout's
// own lock. It returns the commits on no remote the release kept under refs
// of the main clone (keepUnpushed), with an error too: a release refused
// after its keep is tried again, and keeps nothing twice.
func (c *copySet) ReleaseFix(ctx context.Context, w registry.PRWork, reason string) ([]fixwork.KeptCommit, error) {
	owner, err := c.fixOwnerOf(ctx, w.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("release the fix checkout of %s: %w", workKey(w), err)
	}
	sl, err := c.st.SlotByPR(ctx, owner.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("release the fix checkout of %s: %w", workKey(w), err)
	}
	unlock := c.lockCopy(sl.Name)
	defer unlock()
	return c.releaseFixSlot(ctx, w, sl, reason)
}

// releaseFixSlot is ReleaseFix of checkout sl, which PR work w holds; the
// caller holds the checkout's lock. Once it is done, the heads its claims
// switched to are forgotten (claimedKey): the release closed its
// assignment. It returns the commits the release kept (ReleaseFix's).
func (c *copySet) releaseFixSlot(ctx context.Context, w registry.PRWork, sl store.Slot, reason string) ([]fixwork.KeptCommit, error) {
	a, err := c.st.OpenAssignmentBySlot(ctx, sl.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("release %s of %s: %w", sl.Name, workKey(w), err)
	}
	kept, err := c.releaseFixKind(ctx, w, sl, reason)
	if err != nil {
		return kept, err
	}
	if a.ID == 0 {
		return kept, nil
	}
	return kept, c.st.DeleteKV(ctx, claimedKey(a.ID))
}

// releaseFixKind is releaseFixSlot by the checkout's kind: a per-PR
// checkout is removed, a fix copy released.
func (c *copySet) releaseFixKind(ctx context.Context, w registry.PRWork, sl store.Slot, reason string) ([]fixwork.KeptCommit, error) {
	if sl.Kind == store.SlotKindPerPR {
		kept, err := c.removePerPR(ctx, w, sl, reason)
		if err != nil {
			return kept, fmt.Errorf("remove %s of %s: %w", sl.Name, workKey(w), err)
		}
		return kept, nil
	}
	repo, n, ok := c.repoOf(sl.Name)
	if !ok {
		return nil, fmt.Errorf("release %s of %s: no [[factory.repo]] has that copy", sl.Name, workKey(w))
	}
	cp := copyOf(repo, sl, n)
	if err := c.paneInPath(ctx, cp.Path, store.PR{}, nil, workKey(w)); err != nil {
		return nil, err
	}
	if _, err := c.stopForRelease(ctx, cp); err != nil {
		return nil, fmt.Errorf("release %s of %s: %w", cp.Name, workKey(w), err)
	}
	kept, err := c.releaseHead(ctx, w, sl, repo.MainClone)
	if err != nil {
		return kept, fmt.Errorf("release %s of %s: %w", cp.Name, workKey(w), err)
	}
	more, err := c.endBisect(ctx, w, sl)
	kept = append(kept, more...)
	if err != nil {
		return kept, fmt.Errorf("release %s of %s: %w", cp.Name, workKey(w), err)
	}
	if err := c.slots.Release(ctx, sl, c.pool(repo, n), reason); err != nil {
		return kept, fmt.Errorf("release %s of %s: %w", cp.Name, workKey(w), err)
	}
	return kept, c.dropFixRef(ctx, w, repo.MainClone)
}

// releaseHead is a release's look at checkout sl's HEAD (fixOwnHead): it
// fetches PR work w's head into its fix ref in clone first, so the commits
// pushed since the claim count as pushed and only those on no remote are
// kept, then takes HEAD as the checkout's own whatever you typed in the
// fix's panes. A release never holds on a commit. It returns the commits it
// kept.
func (c *copySet) releaseHead(ctx context.Context, w registry.PRWork, sl store.Slot, clone string) ([]fixwork.KeptCommit, error) {
	head := ""
	if w.Number > 0 && fsx.Exists(clone) && fsx.Exists(sl.Path) {
		var err error
		if head, err = c.git.FetchPRInto(ctx, clone, w.Number, fixRef(w.Number)); err != nil {
			return nil, err
		}
	}
	return c.fixOwnHead(ctx, w, sl, head, "its release")
}

// endBisect ends a bisect left in progress in fix copy sl once its release
// kept the bisect's commits (releaseHead: keepInProgress), so the copy's
// next claim does not inherit it: `git bisect reset` to the bisect's start
// (gitx.BisectHeads), kept or pushed now, else where HEAD is (no start
// known, or the tree's changes refuse that checkout; the release's save
// and reset come next). A HEAD that moved to the start is then the
// checkout's own (fixOwnHead), so the release's guard finds it recorded;
// the release's reset moves it to origin/<base>. A per-PR checkout's
// removal deletes the bisect with the worktree. It returns what that last
// look kept (nothing, unless a keep before it was cut).
func (c *copySet) endBisect(ctx context.Context, w registry.PRWork, sl store.Slot) ([]fixwork.KeptCommit, error) {
	cur, err := c.st.SlotByID(ctx, sl.ID)
	if err != nil || !fsx.Exists(cur.Path) {
		return nil, err
	}
	head, err := c.git.RevParse(ctx, cur.Path, "HEAD")
	if err != nil {
		return nil, err
	}
	_, start, err := c.git.BisectHeads(ctx, cur.Path)
	if err != nil {
		return nil, err
	}
	at := cmp.Or(start, head)
	ended, err := c.git.BisectReset(ctx, cur.Path, at)
	if err != nil && at != head {
		at = head
		ended, err = c.git.BisectReset(ctx, cur.Path, head)
	}
	if err != nil || !ended {
		return nil, err
	}
	c.event(ctx, cur.Name, "info", "factory.fix_bisect_ended", fmt.Sprintf("%s: the bisect left in progress, its commits kept, ended at %s before its release",
		cur.Name, textx.ShortSHA(at)))
	if at == head {
		return nil, nil
	}
	return c.fixOwnHead(ctx, w, cur, "", "its release")
}

// dropFixRef deletes PR work w's fix ref in clone once its checkout is
// released: a step of subject fix:<repo>#<N>, once per claim.
func (c *copySet) dropFixRef(ctx context.Context, w registry.PRWork, clone string) error {
	if !fsx.Exists(clone) {
		return nil
	}
	return steps.Step(ctx, c.st, "fix:"+workKey(w), "delete_ref", func(ctx context.Context) error {
		return c.git.UpdateRefDelete(ctx, clone, fixRef(w.Number))
	})
}

// removePerPR removes per-PR checkout sl of PR work w: steps of subject
// slot:<name>:remove, guard (no factory pane in it, HEAD's commits on no
// remote kept and HEAD taken as the checkout's own: releaseHead, magnum's
// slot guard), then the checkout moves to removing, worktree_remove (the
// tracked and untracked changes a person's typing in the PR's fix panes
// since the checkout explains are held, dirty_worktree; others are the
// fixer's residue, named in a slot.discarded event and removed), delete_ref
// (its fix ref), worktree_prune and mark_removed (its PR and assignment
// let go). A removing checkout resumes after its guard ran again; a
// removed one is done. No teardown and no database: it has none. It
// returns the commits its guard kept, with an error too.
func (c *copySet) removePerPR(ctx context.Context, w registry.PRWork, sl store.Slot, reason string) ([]fixwork.KeptCommit, error) {
	subject := "slot:" + sl.Name + ":remove"
	var kept []fixwork.KeptCommit // what the guard kept, also when it or a later step then failed
	guard := func(ctx context.Context) error {
		if err := c.paneInPath(ctx, sl.Path, store.PR{}, nil, workKey(w)); err != nil {
			return err
		}
		k, err := c.releaseHead(ctx, w, sl, sl.MainClone)
		kept = append(kept, k...)
		if err != nil {
			return err
		}
		return c.slots.Guard(ctx, sl)
	}
	switch sl.State {
	case store.SlotRemoved:
		return nil, nil
	case store.SlotRemoving:
		if err := guard(ctx); err != nil {
			return kept, err
		}
	default:
		if err := steps.ResetSubject(ctx, c.st, subject); err != nil {
			return nil, err
		}
		if err := steps.Step(ctx, c.st, subject, "guard", guard); err != nil {
			return kept, err
		}
		if err := c.st.TransitionSlot(ctx, sl.ID, []string{sl.State}, store.SlotRemoving, nil); err != nil {
			return kept, err
		}
	}
	for _, s := range []struct {
		name string
		fn   func(ctx context.Context) error
	}{
		{"worktree_remove", func(ctx context.Context) error { return c.removeWorktree(ctx, sl) }},
		{"delete_ref", func(ctx context.Context) error {
			if !fsx.Exists(sl.MainClone) {
				return nil
			}
			return c.git.UpdateRefDelete(ctx, sl.MainClone, fixRef(w.Number))
		}},
		{"worktree_prune", func(ctx context.Context) error {
			if !fsx.Exists(sl.MainClone) {
				return nil
			}
			return c.git.WorktreePrune(ctx, sl.MainClone)
		}},
		{"mark_removed", func(ctx context.Context) error {
			if err := c.st.UpdateSlotFields(ctx, sl.ID, func(u *store.SlotUpdate) {
				u.Set("checked_out_sha", nil)
				u.Set("last_error", nil)
			}); err != nil {
				return err
			}
			return c.st.ReleaseSlot(ctx, sl.ID, []string{store.SlotRemoving}, store.SlotRemoved, reason)
		}},
	} {
		if err := steps.Step(ctx, c.st, subject, s.name, s.fn); err != nil {
			return kept, err
		}
	}
	c.dropEmptyFolders(sl.Path)
	return kept, nil
}

// dropEmptyFolders removes the folders of per-PR checkout path's repository
// and owner under the factory's checkouts folder (Layout.FactoryCheckouts)
// once its removal left them empty, from the innermost out, and stops at the
// first that holds anything; the checkouts folder itself stays, and a path
// outside it is left alone.
func (c *copySet) dropEmptyFolders(path string) {
	root := filepath.Clean(c.cfg.Layout.FactoryCheckouts())
	for dir := filepath.Dir(filepath.Clean(path)); dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if err := os.Remove(dir); err != nil {
			return // not empty, or gone: the folders above it are not empty either
		}
	}
}

// removeWorktree removes per-PR checkout sl's worktree (removePerPR): none
// listed is gone already, a listed one whose directory is gone is pruned.
// Changes in it that a person's typing explains (slots.HumanEvidence) hold
// it, as dirty_worktree; any others are saved in the PR work's folder
// first (slots.Manager.NoteDiscard: the patch of the tracked changes and
// the untracked files git does not ignore), with a slot.discarded event
// that names them and the save, and go with it (worktree remove --force).
// A save that fails removes nothing.
func (c *copySet) removeWorktree(ctx context.Context, sl store.Slot) error {
	if !fsx.Exists(sl.MainClone) {
		return nil
	}
	list, err := c.git.WorktreeList(ctx, sl.MainClone)
	if err != nil {
		return err
	}
	wt, ok := gitx.FindWorktree(list, sl.Path)
	switch {
	case !ok:
		return nil
	case wt.Prunable:
		return c.git.WorktreePrune(ctx, sl.MainClone)
	}
	entries, err := c.git.StatusPaths(ctx, sl.Path)
	if err != nil {
		return err
	}
	var changed []string
	for _, e := range entries {
		if !e.Ignored() {
			changed = append(changed, e.Path)
		}
	}
	if len(changed) > 0 {
		why, err := c.slots.HumanEvidence(ctx, sl)
		if err != nil {
			return err
		}
		listed := strings.Join(changed[:min(len(changed), handoffListed)], ", ")
		if why != "" {
			return slots.ErrHold{Reason: slots.HoldDirtyWorktree, Detail: fmt.Sprintf("%s holds %d change(s) (%s), and %s", sl.Path, len(changed), listed, why)}
		}
	}
	dirty, err := c.slots.NoteDiscard(ctx, sl, true, "the removal of the fix checkout")
	if err != nil {
		return err
	}
	return c.git.WorktreeRemove(ctx, sl.MainClone, sl.Path, dirty || len(changed) > 0)
}

// FixReserved lists the checkouts the PRs' fix work holds (FixReservation),
// from the agents store: a claim reserves one (one that got it, waits on a
// guard or failed, a per-PR checkout from its making on) and the release
// lets it go.
func (c *copySet) FixReserved(ctx context.Context) ([]FixReservation, error) {
	var out []FixReservation
	err := c.eachReserved(ctx, func(sl store.Slot, owner store.PR) {
		if id, ok := fixOwnerWork(owner.NodeID); ok {
			repo, number := fixOwnerPR(owner)
			out = append(out, FixReservation{WorkID: id, Checkout: sl.Name, PerPR: sl.Kind == store.SlotKindPerPR, Repo: repo, Number: number})
		}
	})
	if err != nil {
		return nil, fmt.Errorf("the fix checkouts reserved: %w", err)
	}
	return out, nil
}
