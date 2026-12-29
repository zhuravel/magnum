package factory

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	// parentTip is the tip of the PR's base the merge of the parent merges,
	// parentTree the tree of its clean merge and parentMerge the merge
	// commit the daemon makes of it.
	parentTipSHA = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	parentTree   = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"
	parentMerge  = "e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7"
	// fixerAppEmail is the fixer App's bot's noreply email (user id 99).
	fixerAppEmail = "99+fixer-app[bot]@users.noreply.github.com"
)

// fakeMergeGit is the git of the fix lane's merge of a PR's parent
// (MergeGit), the port of the engine's mergeGit: FetchBranch records
// "<dir>:<base>" (fetchErr fails it, gate holds it until it closes or its
// context ends, as a slow remote); origin/<base> is tip; MergeConflicts
// and MergeTree answer conflicts (mergeErr fails the check), else a clean
// merge of parentTree; the head lacks the tip while behind is set; HEAD is
// head() (the settle rig's); CommitTree records its call and makes
// parentMerge; ChangedPaths answers workflows for .github/workflows and
// schema for any other pathspec; DifferingPaths of .github/workflows
// answers own; FirstParentIdentities answers chain when set, else one
// merge by the bot of the tip into from; the push records
// "<owner>/<repo>:<sha>:<branch>:<expect>:<as>" and moves GitHub's head
// to sha (pushErr fails it; gate holds it too); Isolated and
// VerifyObjects record their dirs, and forged fails the check of the
// objects.
type fakeMergeGit struct {
	mu        sync.Mutex
	gh        *fixGitHub
	head      func() string
	tip       string
	fetchErr  error
	mergeErr  error
	conflicts []string
	behind    bool
	workflows []string
	own       []string
	schema    []string
	chain     []gitx.CommitIdentity
	keptGone  bool     // the kept commits' refs are deleted
	notOnTip  string   // a commit that is on no tip of the base (a forged origin ref's)
	withTip   []string // heads that hold the tip: a fixer's push of its merge
	pushErr   error
	forged    bool
	gates     map[string]chan struct{}
	started   chan string
	fetches   []string
	checks    []string
	commits   []string
	pushes    []string
	isolated  []string
	verified  []string
	parents   map[string][]string
	remerge   map[string]string
	lines     map[string][]gitx.FileLines
	// The merge held for your y (fix_held_merge.go): the refs UpdateRef
	// wrote ("<dir> <ref>" to the commit; refErr fails it, onRef runs in it
	// with no lock held, and a ref with a part that starts with a dot is
	// refused, as git refuses it), the refs deleted, PathsDiff's answer
	// (plain; diffErr fails RemergeDiff as an output past execx's cap),
	// refReadErr failing a read of a held ref (a cancelled context), the
	// dirs the pushes went from, and pushPanics making the push panic.
	refs       map[string]string
	deleted    []string
	plain      string
	refErr     error
	onRef      func()
	diffErr    error
	refReadErr error
	pushDirs   []string
	pushPanics bool
	// ancestors answers IsAncestor of "<ancestor>..<rev>" before any other
	// rule; forgeFrom > 0 forges the objects from that VerifyObjects call
	// on (verifies counts them): one read passes, a later one finds it.
	ancestors map[string]bool
	forgeFrom int
	verifies  int
	// The carry (fix_carry.go): chains answers FirstParentIdentities of
	// "<from>..<to>" before chain; merged are the merge commits CommitTree
	// answers in turn (parentMerge once they run out); patchIDs answers
	// ChangePatchID of "<base>..<head>" (else the range itself, so two
	// ranges differ); fetchedPRs are the fetches of the PR's head
	// ("<clone>:<ref>"), which answer GitHub's head (prFetch, when set,
	// answers instead); trees are MergeTree's dirs and its two revisions.
	chains     map[string][]gitx.CommitIdentity
	merged     []string
	patchIDs   map[string]string
	fetchedPRs []string
	prFetch    func() (string, error)
	trees      []string
	changed    []string // every file a push brings (ChangedNames)
	// writing counts the IsolatedWrite calls under way; commitsWrote says,
	// commit by commit, whether CommitTree ran inside one (its commit lands
	// in the clone's objects) or not (a repository of its own's, gone when
	// it returns).
	writing      int
	commitsWrote []bool
}

func newFakeMergeGit(gh *fixGitHub, head func() string) *fakeMergeGit {
	return &fakeMergeGit{gh: gh, head: head, tip: parentTipSHA}
}

// wait holds a call of what ("fetch", "push") while its gate is set, until
// it closes or ctx ends, saying so on started first.
func (g *fakeMergeGit) wait(ctx context.Context, what string) error {
	g.mu.Lock()
	gate, started := g.gates[what], g.started
	g.mu.Unlock()
	if gate == nil {
		return nil
	}
	if started != nil {
		started <- what
	}
	select {
	case <-gate:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("git %s: %w", what, ctx.Err())
	}
}

func (g *fakeMergeGit) FetchBranch(ctx context.Context, dir, base string) error {
	if err := g.wait(ctx, "fetch"); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fetches = append(g.fetches, dir+":"+base)
	return g.fetchErr
}

func (g *fakeMergeGit) RevParse(_ context.Context, dir, ref string) (string, error) {
	if ref == "HEAD" {
		return g.head(), nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case strings.HasPrefix(ref, "refs/remotes/origin/"):
		return g.tip, nil
	case strings.HasPrefix(ref, factoryHeldPrefix) && g.refReadErr != nil:
		return "", g.refReadErr
	case strings.HasPrefix(ref, factoryHeldPrefix):
		if sha, ok := g.refs[dir+" "+ref]; ok {
			return sha, nil
		}
		return "", fmt.Errorf("%s: %w", ref, gitx.ErrNoSuchRef)
	}
	if kept, ok := strings.CutPrefix(ref, fixKeptPrefix); ok { // refs/magnum/factory-kept/<N>/<sha>
		if g.keptGone {
			return "", fmt.Errorf("%s: %w", ref, gitx.ErrNoSuchRef)
		}
		return kept[strings.Index(kept, "/")+1:], nil
	}
	return ref, nil
}

func (g *fakeMergeGit) UpdateRef(_ context.Context, dir, ref, sha string) error {
	g.mu.Lock()
	hook, err := g.onRef, g.refErr
	g.mu.Unlock()
	if hook != nil {
		hook()
	}
	for part := range strings.SplitSeq(ref, "/") {
		if strings.HasPrefix(part, ".") {
			return fmt.Errorf("fatal: update_ref failed for ref '%s': refusing to update ref with bad name", ref)
		}
	}
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refs == nil {
		g.refs = map[string]string{}
	}
	g.refs[dir+" "+ref] = sha
	return nil
}

func (g *fakeMergeGit) UpdateRefDelete(_ context.Context, dir, ref string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.refs, dir+" "+ref)
	g.deleted = append(g.deleted, dir+" "+ref)
	return nil
}

// RefsUnder lists the refs under prefix that UpdateRef wrote in dir.
func (g *fakeMergeGit) RefsUnder(_ context.Context, dir, prefix string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for key := range g.refs {
		if d, ref, _ := strings.Cut(key, " "); d == dir && strings.HasPrefix(ref, prefix) {
			out = append(out, ref)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (g *fakeMergeGit) PathsDiff(_ context.Context, dir, _, _ string, _ ...string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.verified = append(g.verified, "paths:"+dir)
	return g.plain, nil
}

// heldRefs are the held refs the fake holds ("<dir> <ref>" to the commit).
func (g *fakeMergeGit) heldRefs() map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.refs)
}

func (g *fakeMergeGit) IsAncestor(_ context.Context, _, ancestor, rev string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if is, ok := g.ancestors[ancestor+".."+rev]; ok {
		return is, nil
	}
	switch {
	case ancestor == rev:
		return true, nil
	case g.notOnTip != "" && ancestor == g.notOnTip:
		return false, nil
	case ancestor == g.tip && slices.Contains(g.withTip, rev): // a push that merged the tip
		return true, nil
	case ancestor == g.tip && rev == parentMerge: // the daemon's merge holds the tip
		return true, nil
	case ancestor == g.tip:
		return !g.behind && len(g.conflicts) == 0, nil
	}
	return true, nil
}

func (g *fakeMergeGit) MergeConflicts(_ context.Context, dir, head, base string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checks = append(g.checks, dir+":"+head+":"+base)
	if g.mergeErr != nil {
		return nil, g.mergeErr
	}
	return slices.Clone(g.conflicts), nil
}

func (g *fakeMergeGit) MergeTree(_ context.Context, dir, head, base string) (string, []string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.trees = append(g.trees, dir+":"+head+":"+base)
	if len(g.conflicts) > 0 {
		return "", slices.Clone(g.conflicts), nil
	}
	return parentTree, nil, nil
}

func (g *fakeMergeGit) CommitTree(_ context.Context, dir, tree string, parents []string, message string, who gitx.Signature) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.commits = append(g.commits, fmt.Sprintf("%s:%s:%s:%s <%s>:%s", dir, tree, strings.Join(parents, ","), who.Name, who.Email, message))
	g.commitsWrote = append(g.commitsWrote, g.writing > 0)
	if len(g.merged) > 0 {
		merge := g.merged[0]
		g.merged = g.merged[1:]
		return merge, nil
	}
	return parentMerge, nil
}

func (g *fakeMergeGit) IsolatedWrite(_ context.Context, dir string, fn func(iso string) error) error {
	g.mu.Lock()
	g.isolated = append(g.isolated, "write:"+dir)
	g.writing++
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.writing--
		g.mu.Unlock()
	}()
	return fn("/iso" + dir)
}

func (g *fakeMergeGit) FetchPRInto(_ context.Context, clone string, _ int, ref string) (string, error) {
	g.mu.Lock()
	g.fetchedPRs = append(g.fetchedPRs, clone+":"+ref)
	fetch := g.prFetch
	g.mu.Unlock()
	if fetch != nil {
		return fetch()
	}
	g.gh.mu.Lock()
	defer g.gh.mu.Unlock()
	return g.gh.head, nil
}

func (g *fakeMergeGit) ChangedNames(context.Context, string, string, string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.changed), nil
}

func (g *fakeMergeGit) ChangePatchID(_ context.Context, _, base, head string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id, ok := g.patchIDs[base+".."+head]; ok {
		return id, nil
	}
	return base + ".." + head, nil
}

func (g *fakeMergeGit) ChangedPaths(_ context.Context, _, _, _ string, pathspecs ...string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if slices.Contains(pathspecs, fixwork.WorkflowsPath) {
		return slices.Clone(g.workflows), nil
	}
	return slices.Clone(g.schema), nil
}

func (g *fakeMergeGit) DifferingPaths(_ context.Context, dir, _, _ string, paths ...string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.verified = append(g.verified, "read:"+dir)
	if !slices.Contains(paths, fixwork.WorkflowsPath) {
		return nil, nil
	}
	return slices.Clone(g.own), nil
}

func (g *fakeMergeGit) FirstParentIdentities(_ context.Context, _, from, to string) ([]gitx.CommitIdentity, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if c, ok := g.chains[from+".."+to]; ok {
		return slices.Clone(c), nil
	}
	if g.chain != nil {
		return slices.Clone(g.chain), nil
	}
	return []gitx.CommitIdentity{{SHA: to, Parents: []string{from, g.tip}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail}}, nil
}

func (g *fakeMergeGit) PushLeaseGitHubAs(ctx context.Context, dir, owner, repo, sha, branch, expect string, env map[string]string) error {
	if err := g.wait(ctx, "push"); err != nil {
		return err
	}
	g.mu.Lock()
	if g.pushPanics {
		g.mu.Unlock()
		panic("git push: the fake panics")
	}
	g.pushDirs = append(g.pushDirs, dir)
	as := env["GH_CONFIG_DIR"]
	if env["GH_TOKEN"] != "" {
		as += "+GH_TOKEN"
	}
	g.pushes = append(g.pushes, fmt.Sprintf("%s/%s:%s:%s:%s:%s", owner, repo, sha, branch, expect, as))
	err := g.pushErr
	g.mu.Unlock()
	if err == nil && g.gh != nil {
		g.gh.mu.Lock()
		g.gh.head = sha
		g.gh.mu.Unlock()
	}
	return err
}

func (g *fakeMergeGit) Isolated(_ context.Context, dir string, fn func(iso string) error) error {
	g.mu.Lock()
	g.isolated = append(g.isolated, dir)
	g.mu.Unlock()
	return fn("/iso" + dir)
}

func (g *fakeMergeGit) VerifyObjects(_ context.Context, dir, _ string, _ ...string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.verified = append(g.verified, "verify:"+dir)
	g.verifies++
	if g.forged || g.forgeFrom > 0 && g.verifies >= g.forgeFrom {
		return fmt.Errorf("object 1a2b3c4 is d4d4d4d: %w", gitx.ErrObjectMismatch)
	}
	return nil
}

func (g *fakeMergeGit) Parents(_ context.Context, dir, rev string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if strings.HasPrefix(dir, "/iso") {
		g.verified = append(g.verified, "parents:"+dir)
	}
	if p, ok := g.parents[rev]; ok {
		return slices.Clone(p), nil
	}
	return nil, fmt.Errorf("git: bad revision %s", rev)
}

func (g *fakeMergeGit) RemergeFiles(_ context.Context, _, merge string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if d, ok := g.remerge[merge]; ok && d != "" {
		return []string{"app/models/offer.rb"}, nil
	}
	return nil, nil
}

func (g *fakeMergeGit) RemergeDiff(_ context.Context, dir, merge string, _ ...string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.diffErr != nil {
		return "", g.diffErr
	}
	if strings.HasPrefix(dir, "/iso") {
		g.verified = append(g.verified, "remerge:"+dir)
	}
	if d, ok := g.remerge[merge]; ok {
		return d, nil
	}
	return "", fmt.Errorf("git: no remerge diff of %s", merge)
}

func (g *fakeMergeGit) DiffLines(_ context.Context, _, base, head string, _ ...string) ([]gitx.FileLines, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.lines[base+".."+head]), nil
}

// made are the merge commits and the pushes the daemon made so far.
func (g *fakeMergeGit) made() (commits, pushes []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.commits), slices.Clone(g.pushes)
}

// fetched are the fetches of the base so far ("<dir>:<base>").
func (g *fakeMergeGit) fetched() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.fetches)
}

// set changes the fake under its lock.
func (g *fakeMergeGit) set(fn func(g *fakeMergeGit)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fn(g)
}

// fakeDetails is GitHub's details of the PRs as the poll identity reads
// them (PRDetails): base names the PR's base (none: no answer of the PR),
// tip its branch's tip, err fails every read; reads are "<as>:<repo>#<n>".
type fakeDetails struct {
	mu     sync.Mutex
	base   string
	tip    string
	refOid string
	head   string // the PR's head on GitHub (HeadRefOid; "": the answer names none)
	err    error
	reads  []string
}

func (d *fakeDetails) Details(_ context.Context, name, owner, repo string, number int) (github.PRDetails, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads = append(d.reads, fmt.Sprintf("%s:%s/%s#%d", name, owner, repo, number))
	if d.err != nil {
		return github.PRDetails{}, false, d.err
	}
	if d.base == "" {
		return github.PRDetails{}, false, nil
	}
	return github.PRDetails{BaseRefName: d.base, BaseTipOid: d.tip, BaseRefOid: d.refOid, HeadRefOid: d.head}, true, nil
}

// set changes the fake under its lock.
func (d *fakeDetails) set(fn func(d *fakeDetails)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	fn(d)
}

// fakePushes is the fixer App's push envs (FixPushes): its gh config dir,
// and with workflows the daemon's own token beside it, unless workflowsErr
// says the App lacks the permission; released counts the releases.
type fakePushes struct {
	mu           sync.Mutex
	workflowsErr error
	released     int
}

func (p *fakePushes) PushEnv(_ context.Context, name string) (map[string]string, error) {
	return map[string]string{"GH_CONFIG_DIR": "/state/gh/" + name}, nil
}

func (p *fakePushes) WorkflowsEnv(_ context.Context, name string) (map[string]string, func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.workflowsErr != nil {
		return nil, nil, p.workflowsErr
	}
	return map[string]string{"GH_CONFIG_DIR": "/state/gh/" + name, "GH_TOKEN": "ghs_workflows"}, func() {
		p.mu.Lock()
		p.released++
		p.mu.Unlock()
	}, nil
}

// parentRig is the settle rig with the merge of the parent wired: its git
// (fakeMergeGit), GitHub's details of the PR (fakeDetails: the base
// master, its tip parentTipSHA) and the fixer App's pushes; the claim's
// checkout shares the main clone /clones/shop.
type parentRig struct {
	*settleRig
	git     *fakeMergeGit
	details *fakeDetails
	pushes  *fakePushes
}

func newParentRig(t *testing.T) *parentRig {
	t.Helper()
	r := &parentRig{details: &fakeDetails{base: "master", tip: parentTipSHA}, pushes: &fakePushes{}}
	r.settleRig = newSettleRig(t)
	r.git = newFakeMergeGit(r.gh, func() string {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.head
	})
	r.wire()
	r.copies.fix.claimed.MainClone = "/clones/shop"
	r.fixes.setCI(func(c *FixCIPR) {
		*c = FixCIPR{Found: true, Repo: store.Repo{Owner: "example", Name: "shop", DefaultBranch: "master"},
			PR: store.PR{Number: 7, URL: "https://github.com/example/shop/pull/7", HeadSHA: headA, HeadRef: new("fix-totals"), BaseRef: new("master"),
				GHState: store.GHOpen, State: store.PRReviewed}}
	})
	return r
}

// wire gives the engine the rig's merge of the parent (again after a
// restart).
func (r *parentRig) wire() {
	r.e.d.MergeGit, r.e.d.Details, r.e.d.Pushes = r.git, r.details, r.pushes
	r.deps.MergeGit, r.deps.Details, r.deps.Pushes = r.git, r.details, r.pushes
}

// restart is the settle rig's restart, the merge of the parent wired.
func (r *parentRig) restart() {
	r.t.Helper()
	r.settleRig.restart()
	r.wire()
}

// start hands the shop PR over, queues its fix at headA and runs the ticks
// until its fixer's turn started (the claim, the step off the loop).
func (r *parentRig) start() registry.PRWork {
	r.t.Helper()
	r.fixes.handOver(shopPR)
	w := r.queueFix(shopPR, headA)
	for range 4 {
		r.fixTick()
		if t, ok, _ := r.e.readTurn(r.work(w.ID)); ok && t.Run != "" {
			break
		}
	}
	return r.work(w.ID)
}

// input is the fix prompt's input of the fixer's last turn.
func (r *parentRig) input() agents.FixPromptInput {
	r.t.Helper()
	turns := r.rt.fixer.turns
	if len(turns) == 0 {
		r.t.Fatalf("no fixer turn went out")
	}
	return turns[len(turns)-1].Input
}

// The parent of a PR is its base branch, never the repository's default
// branch: a stacked PR's parent is the branch below it, and merging master
// into it would put master's commits into its own diff. A PR whose base
// neither GitHub nor magnum's registry names gets no merge step at all:
// the step fetches nothing and checks no merge, the prompt names no merge
// and no fix-sync line, and the ask's answer says that no parent is merged
// and why.
func TestAFixOnAPRWithNoKnownBaseMergesNoParent(t *testing.T) {
	r := newParentRig(t)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.BaseRef = "" })
	r.details.base = ""
	r.git.set(func(g *fakeMergeGit) { g.conflicts = []string{"app/models/offer.rb"} })
	r.fixes.handOver(shopPR)
	r.tick()
	q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "no parent merge: the PR's base branch is not known yet") {
		t.Fatalf("magnum fix: %s %q, want it to say no parent is merged", q.State, q.Result)
	}
	for range 3 {
		r.fixTick()
	}
	if fetches, checks := r.git.fetched(), r.git.checks; len(fetches)+len(checks) != 0 {
		t.Errorf("fetches %v, merge checks %v: the step looked at a base the PR does not name", fetches, checks)
	}
	in := r.input()
	if in.ConflictSHA != "" || in.ConflictBase != "" || in.MergedSHA != "" || in.FixSyncCommand != "" {
		t.Errorf("the prompt merges %q at %q (merged %q), fix-sync %q; want no merge and no fix-sync line", in.ConflictBase, in.ConflictSHA,
			in.MergedSHA, in.FixSyncCommand)
	}
}

// A PR retargeted on GitHub after magnum's last poll (its base merged, or
// its author moved it onto another branch) is merged with the base GitHub
// names when the job starts, not the one magnum's registry still holds:
// the step reads the PR's details as the poll identity, fetches that base
// into the checkout's main clone and checks the merge with its tip, and
// the prompt's merge, its push line and its fix-sync line name it.
func TestAFixMergesTheBaseGitHubNamesWhenItsJobStarts(t *testing.T) {
	r := newParentRig(t)
	r.details.base = "release"
	r.git.set(func(g *fakeMergeGit) { g.conflicts = []string{"app/models/offer.rb"} })
	r.start()
	if f := r.git.fetched(); len(f) != 1 || f[0] != "/clones/shop:release" {
		t.Errorf("fetches = %v, want release into the main clone alone", f)
	}
	if reads := r.details.reads; len(reads) == 0 || reads[0] != "talkable-app:example/shop#7" {
		t.Errorf("details reads = %v, want the PR as its poll identity", reads)
	}
	in := r.input()
	if in.ConflictBase != "release" || in.ConflictSHA != parentTipSHA || !slices.Equal(in.ConflictPaths, []string{"app/models/offer.rb"}) {
		t.Errorf("the prompt merges %q at %q %v, want release at %s", in.ConflictBase, in.ConflictSHA, in.ConflictPaths, parentTipSHA)
	}
	fc := r.copies.fix.claimed
	if want := agents.FixSyncLine(r.layout.Binary(), fc.Path, headA, "fix-totals", "release"); in.FixSyncCommand != want {
		t.Errorf("fix-sync line = %q, want %q", in.FixSyncCommand, want)
	}
	if want := agents.PushLine(r.layout.Binary(), fc.Path, "release"); in.PushCommand != want {
		t.Errorf("push line = %q, want %q", in.PushCommand, want)
	}
	if env := r.rt.fixerStarts()[0].Env; env["MAGNUM_BASE_BRANCH"] != "release" {
		t.Errorf("the fixer's pane names the base %q, want release", env["MAGNUM_BASE_BRANCH"])
	}
	if commits, pushes := r.git.made(); len(commits)+len(pushes) != 0 {
		t.Errorf("a conflict was merged by the daemon: %v %v", commits, pushes)
	}
}

// wantParentMerged checks the daemon's merge of the PR's parent at head:
// the merge-tree of the head and the base's tip, a commit of it with both
// as parents by the fixer App's bot, a push with a lease on the head as
// the App (as, its env in words), and the checkout moved to the merge.
func (r *parentRig) wantParentMerged(head, as string) {
	r.t.Helper()
	commits, pushes := r.git.made()
	fc := r.copies.fix.claimed
	wantCommit := fmt.Sprintf("%s:%s:%s,%s:fixer-app[bot] <%s>:Merge branch 'master' into fix-totals", fc.Path, parentTree, head, parentTipSHA,
		fixerAppEmail)
	if len(commits) != 1 || commits[0] != wantCommit {
		r.t.Errorf("merge commits = %q, want %q", commits, wantCommit)
	}
	wantPush := fmt.Sprintf("example/shop:%s:fix-totals:%s:%s", parentMerge, head, as)
	if len(pushes) != 1 || pushes[0] != wantPush {
		r.t.Errorf("pushes = %q, want %q", pushes, wantPush)
	}
	if moves := r.copies.fixMoves(); !slices.Equal(moves, []string{parentMerge}) {
		r.t.Errorf("the checkout's moves = %v, want the merge", moves)
	}
}

// A first cycle whose head lacks the base's tip and merges it cleanly
// merges it first: the daemon's merge (merge-tree, commit-tree with the
// head first and the tip second by the fixer App's bot, a push with a
// lease on the head as the App), the checkout moved to the merge, the push
// noted for its CI (pushed.json) and in the PR work's pushed heads, then
// fix.parent_merged; the fixer starts from the merge, and its prompt says
// magnum merged it. After the merge every head the cycle compares is the
// merge (S3): the work's head, the turn's HeadBefore, the prompt's fix-sync
// line, and the merge is no push of yours.
func TestAFixRunMergesABehindParentFirstAndTheFixerStartsFromTheMerge(t *testing.T) {
	r := newParentRig(t)
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	w := r.start()
	r.wantParentMerged(headA, "/state/gh/fixer-app")
	in := r.input()
	if in.MergedBase != "master" || in.MergedSHA != parentTipSHA || in.ConflictSHA != "" {
		t.Errorf("the prompt: merged %q at %q, conflict %q; want magnum's merge of master at the tip", in.MergedBase, in.MergedSHA, in.ConflictSHA)
	}
	fc := r.copies.fix.claimed
	if want := agents.FixSyncLine(r.layout.Binary(), fc.Path, parentMerge, "fix-totals", "master"); in.FixSyncCommand != want {
		t.Errorf("fix-sync line = %q, want the merge's %q", in.FixSyncCommand, want)
	}
	turn, _, _ := r.e.readTurn(w)
	if turn.HeadBefore != parentMerge {
		t.Errorf("the turn starts from %s, want the merge", turn.HeadBefore)
	}
	if w.Head != parentMerge || !slices.ContainsFunc(w.Pushed, func(p fixwork.CIPush) bool { return p.Head == parentMerge }) {
		t.Errorf("the work is at %s with pushed heads %+v, want the merge in both (W1)", w.Head, w.Pushed)
	}
	if evs := r.eventsWith("fix.parent_merged", "magnum merged master at c0c0c0c into example/shop#7 as fixer-app[bot]: the head is e7e7e7e"); len(evs) != 1 {
		t.Errorf("fix.parent_merged %+v", r.events(0, "fix.parent_merged"))
	}
	b, err := os.ReadFile(filepath.Join(r.layout.FactoryPRWork("example/shop", 7), ciPushedFile))
	if err != nil || !strings.Contains(string(b), parentMerge) || !strings.Contains(string(b), `"from":"`+headA+`"`) {
		t.Errorf("pushed.json = %s, %v; want the merge from the head", b, err)
	}
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Errorf("%d fixer starts, want one from the merge", n)
	}
}

// A gh fixer (no dedicated fixer App) gets no merge of the parent: the
// daemon pushes a merge as a fixer App alone, so the step says it skipped
// (fix.parent_skipped) and the fixer starts from the head, its prompt
// naming no merge.
func TestAGhFixerGetsNoMergeOfTheParent(t *testing.T) {
	r := newParentRig(t)
	r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "zhuravel"
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	r.start()
	if commits, pushes := r.git.made(); len(commits)+len(pushes) != 0 {
		t.Errorf("a gh fixer's loop merged: %v %v", commits, pushes)
	}
	if evs := r.eventsWith("fix.parent_skipped", "lacks the tip c0c0c0c of master: magnum merges a parent as a fixer App"); len(evs) != 1 {
		t.Errorf("fix.parent_skipped %+v", r.events(0, "fix.parent_skipped"))
	}
	if in := r.input(); in.MergedSHA != "" || in.ConflictSHA != "" {
		t.Errorf("the prompt names a merge: %+v", in)
	}
}

// onBranch makes the shop PR's head branch head and its repository's
// default branch def in magnum's registry.
func (r *parentRig) onBranch(head, def string) {
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.HeadRef, pr.DefaultBranch = head, def })
	r.fixes.setCI(func(c *FixCIPR) {
		c.PR.HeadRef, c.Repo.DefaultBranch = new(head), def
	})
}

// endsQuietTurn ends the fixer's turn of PR work w with a report that
// pushed nothing and left nothing, and settles it.
func (r *parentRig) endsQuietTurn(w registry.PRWork) {
	r.t.Helper()
	_, run := r.turnOf(w.ID)
	r.report(run, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
}

// The daemon never pushes a merge of the parent to master, main, the
// repository's default branch or the PR's base (fixwork.RefusedHeadBranch,
// as `magnum push` refuses them): the fixer starts without the merge, the
// refusal is fix.parent_refused, and the loop's end, which would have been
// quiet, needs you for the parent with the merge by hand.
func TestTheDaemonNeverPushesAParentMergeToMasterMainOrTheDefaultBranch(t *testing.T) {
	for _, tc := range []struct{ head, def string }{{"master", "main"}, {"main", "main"}, {"develop", "develop"}} {
		t.Run("a fix run from "+tc.head, func(t *testing.T) {
			r := newParentRig(t)
			r.onBranch(tc.head, tc.def)
			r.git.set(func(g *fakeMergeGit) { g.behind = true })
			w := r.start()
			if commits, pushes := r.git.made(); len(pushes) != 0 {
				t.Fatalf("merged %v, pushed %v; want no push", commits, pushes)
			}
			refused := "magnum never pushes to " + tc.head + " (master, main, the default branch or the PR's base)"
			if evs := r.eventsWith("fix.parent_refused", refused); len(evs) != 1 {
				t.Fatalf("fix.parent_refused %+v, want %q", r.events(0, "fix.parent_refused"), refused)
			}
			if n := len(r.rt.fixerStarts()); n != 1 {
				t.Fatalf("%d fixer starts: a refused merge does not stop the fixer", n)
			}
			r.endsQuietTurn(w)
			note := "magnum did not merge the parent of example/shop#7: " + refused + "; merge it on GitHub (Update branch)"
			if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
				t.Errorf("the loop ended %s, want held for you", got.Phase)
			}
			if evs := r.eventsWith("fix.needs_you", note); len(evs) != 1 {
				t.Errorf("fix.needs_you %+v, want the parent named", r.events(0, "fix.needs_you"))
			}
			if a := r.reqs.attentions(t); len(a) != 1 || !strings.Contains(a[0].Why, note) {
				t.Errorf("attention %+v, want the parent named", a)
			}
			if evs := r.eventsWith("fix.ended", "the fixer pushed nothing"); len(evs) != 1 {
				t.Errorf("fix.ended %+v, want the quiet end said before the parent's needs you", r.events(0, "fix.ended"))
			}
		})
	}
}

// A PR retargeted after magnum's last poll keeps the base GitHub names past
// the daemon's merge of it: the merge is of that base, and the fixer that
// starts from the merge is told that base (its fix-sync and push lines,
// its pane's MAGNUM_BASE_BRANCH), not the registry's older one, after a
// restart too.
func TestTheDaemonsMergeOfARetargetedPRKeepsTheBaseGitHubNames(t *testing.T) {
	r := newParentRig(t)
	r.details.base = "release"
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	w := r.start()
	if f := r.git.fetched(); len(f) != 1 || f[0] != "/clones/shop:release" {
		t.Errorf("fetches = %v, want release", f)
	}
	if commits, _ := r.git.made(); len(commits) != 1 || !strings.HasSuffix(commits[0], "Merge branch 'release' into fix-totals") {
		t.Errorf("merge commits = %v, want release's", commits)
	}
	in := r.input()
	fc := r.copies.fix.claimed
	if want := agents.FixSyncLine(r.layout.Binary(), fc.Path, parentMerge, "fix-totals", "release"); in.FixSyncCommand != want {
		t.Errorf("fix-sync line = %q, want %q", in.FixSyncCommand, want)
	}
	if want := agents.PushLine(r.layout.Binary(), fc.Path, "release"); in.PushCommand != want {
		t.Errorf("push line = %q, want %q", in.PushCommand, want)
	}
	if env := r.rt.fixerStarts()[0].Env; env["MAGNUM_BASE_BRANCH"] != "release" {
		t.Errorf("MAGNUM_BASE_BRANCH = %q, want release", env["MAGNUM_BASE_BRANCH"])
	}
	r.restart()
	run, why := r.e.fixRunOf(r.ctx, r.work(w.ID))
	if why != "" || run.pr.BaseRef != "release" {
		t.Errorf("after a restart the loop runs on base %q (%s), want release", run.pr.BaseRef, why)
	}
}

// A later cycle merges the parent again only on a conflict, which is the
// fixer's: a head that only lacks the base's tip gets no daemon's merge in
// cycle 2, and one that conflicts names the conflict in cycle 2's prompt.
func TestALaterCycleMergesTheParentOnlyOnAConflict(t *testing.T) {
	r := newParentRig(t)
	w := r.start()
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	r.toNextCycle(w, 1, headB)
	for range 3 {
		r.fixTick()
	}
	if commits, pushes := r.git.made(); len(commits)+len(pushes) != 0 {
		t.Fatalf("cycle 2 merged a parent the head only lacks: %v %v", commits, pushes)
	}
	if in := r.input(); in.MergedSHA != "" || in.ConflictSHA != "" {
		t.Fatalf("cycle 2's prompt names a merge: %+v", in)
	}

	r = newParentRig(t)
	w = r.start()
	r.git.set(func(g *fakeMergeGit) { g.conflicts = []string{"app/models/offer.rb"} })
	r.toNextCycle(w, 1, headB)
	for range 3 {
		r.fixTick()
	}
	if in := r.input(); in.ConflictSHA != parentTipSHA || in.ConflictBase != "master" {
		t.Fatalf("cycle 2's prompt merges %q at %q, want its conflict with master", in.ConflictBase, in.ConflictSHA)
	}
	if commits, pushes := r.git.made(); len(commits)+len(pushes) != 0 {
		t.Fatalf("the daemon merged a conflict: %v %v", commits, pushes)
	}
}

// A look at the base that fails never blocks a fix with findings: a fetch
// that fails, and a conflict check that fails after the fetch, each say why
// (fix.conflict_unchecked) and the fixer starts without the merge step.
func TestAFailedBaseFetchRunsTheFixWithoutTheMergeStep(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(g *fakeMergeGit)
		want string
	}{
		{"the fetch", func(g *fakeMergeGit) { g.fetchErr = errors.New("fatal: unable to access the remote") }, "unable to access the remote"},
		{"the conflict check after the fetch", func(g *fakeMergeGit) { g.mergeErr = errors.New("fatal: bad object") }, "bad object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newParentRig(t)
			r.git.set(tc.edit)
			r.start()
			if evs := r.eventsWith("fix.conflict_unchecked", "could not check example/shop#7 for a conflict with its base master: "); len(evs) != 1 ||
				!strings.Contains(evs[0].Text, tc.want) || !strings.HasSuffix(evs[0].Text, "fx-fixer starts without the merge step") {
				t.Fatalf("fix.conflict_unchecked %+v, want why and that the fixer starts without the merge", r.events(0, "fix.conflict_unchecked"))
			}
			if n := len(r.rt.fixerStarts()); n != 1 {
				t.Fatalf("%d fixer starts, want one", n)
			}
			if in := r.input(); in.ConflictSHA != "" || in.MergedSHA != "" {
				t.Fatalf("the prompt names a merge: %+v", in)
			}
		})
	}
}

// TestAFailedConflictCheckAfterTheFetchRunsTheFixWithoutTheMergeStep is the
// engine's, a row of TestAFailedBaseFetchRunsTheFixWithoutTheMergeStep.
func TestAFailedConflictCheckAfterTheFetchRunsTheFixWithoutTheMergeStep(t *testing.T) {
	r := newParentRig(t)
	r.git.set(func(g *fakeMergeGit) { g.mergeErr = errors.New("fatal: bad object") })
	r.start()
	if evs := r.eventsWith("fix.conflict_unchecked", "fatal: bad object; fx-fixer starts without the merge step"); len(evs) != 1 {
		t.Fatalf("fix.conflict_unchecked %+v", r.events(0, "fix.conflict_unchecked"))
	}
}

// ciYML is a workflow file the base's tip changed.
var ciYML = []string{".github/workflows/ci.yml"}

// A merge of the parent that brings the base's own workflow changes, and
// whose workflow files are all as the base's tip on GitHub has them, is
// pushed by the daemon with a token of its own that may write workflows
// (in the push's env alone, never in the pane's gh config dir), released
// after the push.
func TestAMergeThatBringsTheBasesWorkflowsIsPushedWithTheDaemonsOwnToken(t *testing.T) {
	r := newParentRig(t)
	r.git.set(func(g *fakeMergeGit) { g.behind, g.workflows = true, ciYML })
	r.start()
	r.wantParentMerged(headA, "/state/gh/fixer-app+GH_TOKEN")
	if r.pushes.released != 1 {
		t.Errorf("the Workflows token was released %d times, want once after the push", r.pushes.released)
	}
	if evs := r.eventsWith("fix.parent_merged", "as fixer-app[bot] with Workflows: the head is e7e7e7e"); len(evs) != 1 {
		t.Errorf("fix.parent_merged %+v", r.events(0, "fix.parent_merged"))
	}
}

// The merge is checked against the base branch's tip as GitHub has it now
// (Details' BaseTipOid), never against the base of the PR's last sync
// (BaseRefOid), which trails the branch until the PR's next push.
func TestAMergeThatBringsTheBasesWorkflowsIsCheckedAgainstTheBranchsTipNotTheLastSync(t *testing.T) {
	r := newParentRig(t)
	r.details.refOid = "0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a"
	r.git.set(func(g *fakeMergeGit) { g.behind, g.workflows = true, ciYML })
	r.start()
	r.wantParentMerged(headA, "/state/gh/fixer-app+GH_TOKEN")
}

// A base branch deleted on GitHub has no tip (BaseTipOid empty): a merge
// that brings its workflow changes is refused, nothing is pushed and no
// token is minted.
func TestAMergeThatBringsTheWorkflowsOfADeletedBaseIsRefused(t *testing.T) {
	r := newParentRig(t)
	r.details.tip = ""
	r.git.set(func(g *fakeMergeGit) { g.behind, g.workflows = true, ciYML })
	r.start()
	if _, pushes := r.git.made(); len(pushes) != 0 || r.pushes.released != 0 {
		t.Fatalf("pushes %v, tokens released %d; want none", pushes, r.pushes.released)
	}
	if evs := r.eventsWith("fix.parent_refused", "brings workflow changes (1 file), and GitHub does not say where the tip of master is"); len(evs) != 1 {
		t.Fatalf("fix.parent_refused %+v", r.events(0, "fix.parent_refused"))
	}
}

// While the App lacks the Workflows permission, GitHub mints no such
// token: the merge is refused with "needs Workflows on the App", nothing is
// pushed, the fixer goes on to the findings without it, and the loop's end
// puts the merge under needs you, with the grant and `magnum
// merge-parent`.
func TestAMergeThatBringsTheBasesWorkflowsNeedsWorkflowsOnTheApp(t *testing.T) {
	r := newParentRig(t)
	r.pushes.workflowsErr = identity.ErrWorkflowsNotGranted
	r.git.set(func(g *fakeMergeGit) { g.behind, g.workflows = true, ciYML })
	w := r.start()
	if _, pushes := r.git.made(); len(pushes) != 0 {
		t.Fatalf("pushes = %v, want none", pushes)
	}
	refusal := "the merge of master at c0c0c0c brings its workflow changes (1 file): needs Workflows on the App (fixer-app[bot] lacks it)"
	if evs := r.eventsWith("fix.parent_refused", refusal); len(evs) != 1 {
		t.Fatalf("fix.parent_refused %+v, want %q", r.events(0, "fix.parent_refused"), refusal)
	}
	if l := r.loop(w.ID); l.ParentRefused != refusal {
		t.Fatalf("the loop keeps %q, want the refusal", l.ParentRefused)
	}
	r.endsQuietTurn(w)
	want := "magnum did not merge the parent of example/shop#7: " + refusal + "; merge it on GitHub (Update branch), or grant Workflows on the " +
		"App and run `magnum merge-parent example/shop#7` again"
	if a := r.reqs.attentions(t); len(a) != 1 || !strings.Contains(a[0].Why, want) {
		t.Fatalf("attention %+v, want %q", a, want)
	}
}

// On the key broker, which never mints Workflows, the merge is refused in
// the broker's words, and the needs-you says to merge it by hand, never to
// grant Workflows on the App, which would change nothing.
func TestAMergeThatBringsTheBasesWorkflowsOnTheKeyBrokerSaysToMergeItByHand(t *testing.T) {
	r := newParentRig(t)
	r.pushes.workflowsErr = fmt.Errorf("identity fixer-app: mint a push token: %w", identity.ErrBrokerWorkflows)
	r.git.set(func(g *fakeMergeGit) { g.behind, g.workflows = true, ciYML })
	w := r.start()
	if _, pushes := r.git.made(); len(pushes) != 0 {
		t.Fatalf("pushes = %v, want none", pushes)
	}
	refusal := "the merge of master at c0c0c0c brings its workflow changes (1 file): " + identity.BrokerWorkflowsWords + " (fixer-app)"
	if evs := r.eventsWith("fix.parent_refused", refusal); len(evs) != 1 {
		t.Fatalf("fix.parent_refused %+v, want %q", r.events(0, "fix.parent_refused"), refusal)
	}
	r.endsQuietTurn(w)
	want := "magnum did not merge the parent of example/shop#7: " + refusal + "; merge it on GitHub (Update branch)"
	if a := r.reqs.attentions(t); len(a) != 1 || !strings.Contains(a[0].Why, want) || strings.Contains(a[0].Why, "grant Workflows") {
		t.Fatalf("attention %+v, want %q", a, want)
	}
}

// A merge whose workflow files are not all the base's (the PR changed its
// own) is never pushed by the bot, whatever the App may write: no token is
// minted, and in this build it needs you with the merge by hand (the held
// merge comes later).
func TestAMergeThatKeepsThePRsOwnWorkflowChangesIsNeverPushedByTheBot(t *testing.T) {
	r := newParentRig(t)
	r.git.set(func(g *fakeMergeGit) {
		g.behind, g.workflows, g.own = true, ciYML, []string{".github/workflows/ci.yml"}
	})
	r.start()
	if _, pushes := r.git.made(); len(pushes) != 0 || r.pushes.released != 0 {
		t.Fatalf("pushes %v, tokens %d; want none", pushes, r.pushes.released)
	}
	if evs := r.eventsWith("fix.parent_refused", "keeps the PR's own workflow changes (.github/workflows/ci.yml), which fixer-app[bot] never pushes"); len(evs) != 1 {
		t.Fatalf("fix.parent_refused %+v", r.events(0, "fix.parent_refused"))
	}
}

// The reads of a merge's workflow files that decide its push run in a
// repository of the factory's own (Isolated), after every object they go
// through is hashed again (VerifyObjects): a forged object pushes nothing,
// in words that say so (fixwork.ForgedWords).
func TestTheWorkflowReadsOfAMergeRunIsolatedOnObjectsHashedAgain(t *testing.T) {
	r := newParentRig(t)
	r.git.set(func(g *fakeMergeGit) { g.behind, g.workflows = true, ciYML })
	r.start()
	fc := r.copies.fix.claimed
	if want := []string{"verify:/iso" + fc.Path, "read:/iso" + fc.Path}; !slices.Equal(r.git.verified, want) {
		t.Errorf("the workflow reads = %v, want %v: verified, then read, in the factory's own repository", r.git.verified, want)
	}
	if !slices.Contains(r.git.isolated, fc.Path) {
		t.Errorf("isolated = %v, want the checkout's objects", r.git.isolated)
	}

	// The held halves (T4c.2): the hold's diff reads the main clone's objects
	// in a repository of the factory's own after they are hashed again, and
	// so does the push after the y, of the merge's parents.
	r = holdMerged(t)
	iso := "/iso/clones/shop"
	if got, want := r.git.verified[2:], []string{"verify:" + iso, "remerge:" + iso, "paths:" + iso}; !slices.Equal(got, want) {
		t.Errorf("the hold's reads = %v, want %v after the push's checks", got, want)
	}
	n := len(r.git.verified)
	if q := r.heldY(r.heldPlan().Asked); q.State != registry.RequestDone {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	if got, want := r.git.verified[n:], []string{"verify:" + iso, "parents:" + iso}; !slices.Equal(got, want) {
		t.Errorf("the held push's reads = %v, want %v", got, want)
	}
}

// A merge whose workflow objects are forged is never pushed, and never held
// either: the handed merge's own check passes and the hold's finds the
// forged object, so the PR needs you to merge by hand, in words that say
// why, and no "merge ready".
func TestAMergeWhoseWorkflowObjectsAreForgedIsNeitherPushedNorHeld(t *testing.T) {
	r := newParentRig(t)
	r.git.set(func(g *fakeMergeGit) { g.behind, g.workflows, g.forged = true, ciYML, true })
	r.start()
	if _, pushes := r.git.made(); len(pushes) != 0 || r.pushes.released != 0 {
		t.Fatalf("pushes %v, tokens %d; want none", pushes, r.pushes.released)
	}
	if evs := r.eventsWith("fix.parent_refused", "is not what its name says"); len(evs) != 1 {
		t.Fatalf("fix.parent_refused %+v", r.events(0, "fix.parent_refused"))
	}

	r = merging(t)
	r.heldConflicts()
	r.git.set(func(g *fakeMergeGit) { g.forgeFrom = 2 }) // the push's check passes, and the hold's finds the forged object
	r.handHeld(nil)
	r.fixTick()
	r.fixTick()
	r.wantNoPush()
	r.wantNoHeld()
	if got := r.lastAttention().Why; !strings.Contains(got, "is not what its name says") || !strings.Contains(got, "by hand") || attention.MergeReady(got) {
		t.Errorf("the hold's attention = %q, want the forged object, the merge by hand and no merge ready", got)
	}
}
