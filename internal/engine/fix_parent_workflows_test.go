package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// daemonPushAs is how a push with the fixer App's daemon-only token goes
// (pushedAs): its own token as GH_TOKEN (fakeAppIdentity.DaemonPushEnv),
// never the pane's hosts.yml alone.
const daemonPushAs = "/state/gh/" + fixerAppName + "+GH_TOKEN"

// withoutWorkflows makes the fixer App's daemon push token fail as GitHub
// does while the App lacks the Workflows permission.
func withoutWorkflows(h *harness) {
	id := h.ids[fixerAppName]
	id.mu.Lock()
	id.pushErr = fmt.Errorf("identity %s: mint a push token: %w", fixerAppName, identity.ErrWorkflowsNotGranted)
	id.mu.Unlock()
}

// A merge of the parent that brings the base's own workflow changes, and
// whose workflow files are all as the base's tip has them, is pushed by
// the daemon with a token of its own that may write workflows (Workflows
// write added, in the push's env alone, never in the pane's gh config
// dir), released after the push: no merge of the base waits for the
// operator for it.
func TestAMergeThatBringsTheBasesWorkflowsIsPushedWithTheDaemonsOwnToken(t *testing.T) {
	h, mg := mergeHarness(t, withFixerApp)
	fixablePR(h, "zhuravel", nil)
	mg.behind, mg.workflows = true, []string{".github/workflows/ci.yml"}
	id := h.fix(FixPayload{Mode: FixModeMerge})
	h.handle()
	h.wantDone(id)
	_, pushes := mg.made()
	if want := fmt.Sprintf("talkable/talkable:%s:feature:%s:%s", fixParentMerge, fixHead, daemonPushAs); !slices.Equal(pushes, []string{want}) {
		t.Errorf("pushes = %q, want %q", pushes, want)
	}
	if mints, released := h.ids[fixerAppName].daemonPushes(); !slices.Equal(mints, []bool{true}) || released != 1 {
		t.Errorf("daemon push tokens %v, released %d; want one with workflows, released", mints, released)
	}
	if cur := h.pr(2); cur.HeadSHA != fixParentMerge || cur.State == store.PRNeedsAttention {
		t.Errorf("the PR = %s at %s, want the merge and no call", cur.State, cur.HeadSHA)
	}
	if ev, ok := h.fixEvent("fix.parent_merged"); !ok || !strings.Contains(ev.Message, "with Workflows") {
		t.Errorf("fix.parent_merged = %q, %v; want it to say the push took Workflows", ev.Message, ok)
	}
}

// fixSyncedBase is the base of the PR's last sync that Details names
// (BaseRefOid): an older commit of master that the head has, which GitHub
// keeps until the PR's next push.
const fixSyncedBase = "0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a"

// A merge of the parent that brings the base's workflow changes is checked
// against the base branch's tip as GitHub has it now (Details' BaseTipOid),
// never against the base of the PR's last sync (BaseRefOid), which trails
// the branch until the PR's next push: master's tip that the slot fetched
// is past that, so the old check refused every such merge ("c0c0c0c is not
// on master as GitHub has it (its tip is 0a0a0a0)") and asked the operator
// to merge it on GitHub (a live PR, 2026-11-09).
func TestAMergeThatBringsTheBasesWorkflowsIsCheckedAgainstTheBranchsTipNotTheLastSync(t *testing.T) {
	h, mg := mergeHarness(t, withFixerApp)
	fixablePR(h, "zhuravel", nil)
	h.gh.mu.Lock()
	h.gh.baseOid, h.gh.baseTip = fixSyncedBase, fixBaseTip
	h.gh.mu.Unlock()
	mg.behind, mg.workflows = true, []string{".github/workflows/ci.yml"}
	id := h.fix(FixPayload{Mode: FixModeMerge})
	h.handle()
	h.wantDone(id)
	if ev, ok := h.fixEvent("fix.parent_refused"); ok {
		t.Errorf("fix.parent_refused = %q", ev.Message)
	}
	_, pushes := mg.made()
	if want := fmt.Sprintf("talkable/talkable:%s:feature:%s:%s", fixParentMerge, fixHead, daemonPushAs); !slices.Equal(pushes, []string{want}) {
		t.Errorf("pushes = %q, want %q", pushes, want)
	}
	if cur := h.pr(2); cur.HeadSHA != fixParentMerge || cur.State == store.PRNeedsAttention {
		t.Errorf("the PR = %s at %s, want the merge and no call", cur.State, cur.HeadSHA)
	}
	if ev, ok := h.fixEvent("fix.parent_merged"); !ok || !strings.Contains(ev.Message, "with Workflows") {
		t.Errorf("fix.parent_merged = %q, %v; want it to say the push took Workflows", ev.Message, ok)
	}
}

// A base branch deleted on GitHub has no tip (Details' BaseTipOid is
// empty, while BaseRefOid still names the PR's last sync): a merge that
// brings its workflow changes is refused as one whose tip GitHub does not
// name, nothing is pushed and no token is minted.
func TestAMergeThatBringsTheWorkflowsOfADeletedBaseIsRefused(t *testing.T) {
	h, mg := mergeHarness(t, withFixerApp)
	fixablePR(h, "zhuravel", nil)
	h.gh.mu.Lock()
	h.gh.baseGone = true
	h.gh.mu.Unlock()
	mg.behind, mg.workflows = true, []string{".github/workflows/ci.yml"}
	id := h.fix(FixPayload{Mode: FixModeMerge})
	h.handle()
	h.wantDone(id)
	if _, pushes := mg.made(); len(pushes) != 0 {
		t.Errorf("pushes = %v, want none", pushes)
	}
	if mints, _ := h.ids[fixerAppName].daemonPushes(); len(mints) != 0 {
		t.Errorf("daemon push tokens minted: %v", mints)
	}
	const why = "the merge of master at c0c0c0c brings workflow changes (1 file), and GitHub does not say where the tip of master is"
	if ev, ok := h.fixEvent("fix.parent_refused"); !ok || !strings.Contains(ev.Message, why) {
		t.Errorf("fix.parent_refused = %q, %v; want it to say %q", ev.Message, ok, why)
	}
	if pr := h.wantState(2, store.PRNeedsAttention); !strings.Contains(deref(pr.LastError), why) {
		t.Errorf("attention = %q, want it to say %q", deref(pr.LastError), why)
	}
}

// noWorkflowsRefusal is the refusal of the daemon's merge of master into
// PR #2 while the fixer App lacks Workflows, and what the operator does.
const noWorkflowsRefusal = "magnum did not merge the parent of talkable/talkable#2: the merge of master at c0c0c0c brings its workflow " +
	"changes (1 file): needs Workflows on the App (" + fixerAppLogin + " lacks it); merge it on GitHub (Update branch), " +
	"or grant Workflows on the App and run `magnum merge-parent talkable/talkable#2` again"

// While the App lacks the Workflows permission, GitHub mints no such
// token: the merge is refused with "needs Workflows on the App", nothing
// is pushed, and the merge goes to the operator under Needs you: a merge
// of the parent the operator asked for at once, a fix run's when its loop
// ends, since its first cycle goes on to the findings without it.
func TestAMergeThatBringsTheBasesWorkflowsNeedsWorkflowsOnTheApp(t *testing.T) {
	storetest.Parallel(t)
	t.Run("a merge of the parent", func(t *testing.T) {
		h, mg := mergeHarness(t, withFixerApp, withoutWorkflows)
		fixablePR(h, "zhuravel", nil)
		mg.behind, mg.workflows = true, []string{".github/workflows/ci.yml"}
		id := h.fix(FixPayload{Mode: FixModeMerge})
		h.handle()
		h.wantDone(id)
		if _, pushes := mg.made(); len(pushes) != 0 {
			t.Errorf("pushes = %v, want none", pushes)
		}
		pr := h.wantState(2, store.PRNeedsAttention)
		if got, want := deref(pr.LastError), "fix: "+noWorkflowsRefusal; got != want {
			t.Errorf("attention = %q, want %q", got, want)
		}
		if _, ok := h.fixStateOf(2); ok {
			t.Error("the merge's loop row stayed")
		}
	})
	t.Run("a fix run that pushes nothing", func(t *testing.T) {
		h, mg := mergeHarness(t, withFixerApp, withoutWorkflows)
		fixablePR(h, "zhuravel", map[string]int{"P2": 1})
		mg.behind, mg.workflows = true, []string{".github/workflows/ci.yml"}
		fixer(h, mg.fixGit, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixOneFixed, "none") })
		id := h.fix(FixPayload{})
		h.handle()
		h.wantDone(id)
		pr := h.wantState(2, store.PRNeedsAttention)
		if got := deref(pr.LastError); !strings.Contains(got, noWorkflowsRefusal) {
			t.Errorf("attention = %q, want it to say %q", got, noWorkflowsRefusal)
		}
		if _, ok := h.fixStateOf(2); ok {
			t.Error("the loop goes on")
		}
	})
	t.Run("a fix loop whose re-review is clean", func(t *testing.T) {
		h, mg := mergeHarness(t, withFixerApp, withoutWorkflows)
		mg.behind, mg.workflows = true, []string{".github/workflows/ci.yml"}
		loopToReReview(t, h, mg.fixGit, findings(map[string]int{}, "COMMENTED"))
		if st, _ := h.fixStateOf(2); !strings.Contains(st.ParentRefused, "needs Workflows on the App") {
			t.Errorf("the loop's row keeps %q, want the refusal", st.ParentRefused)
		}
		reqPoll(h, prSpec{n: 2, head: fixPushed, author: "zhuravel"})
		if _, ok := h.fixEvent("fix.done"); !ok {
			t.Error("no fix.done")
		}
		pr := h.wantState(2, store.PRNeedsAttention)
		if got := deref(pr.LastError); !strings.Contains(got, noWorkflowsRefusal) {
			t.Errorf("attention = %q, want it to say %q", got, noWorkflowsRefusal)
		}
	})
	t.Run("a fix run", func(t *testing.T) {
		h, mg := mergeHarness(t, withFixerApp, withoutWorkflows)
		pr := fixablePR(h, "zhuravel", map[string]int{"P2": 1})
		mg.behind, mg.workflows = true, []string{".github/workflows/ci.yml"}
		fixer(h, mg.fixGit, fixPushed, func(run store.Run) string {
			return fixReport(run.ID, "b2b2b2b Fix the total (review comment 4100000001)", fixOneFixed, "none")
		})
		id := h.fix(FixPayload{})
		h.handle()
		h.wantDone(id)
		if _, pushes := mg.made(); len(pushes) != 0 {
			t.Errorf("pushes = %v, want none of the daemon's", pushes)
		}
		if ev, ok := h.fixEvent("fix.parent_refused"); !ok || !strings.Contains(ev.Message, "needs Workflows on the App") {
			t.Errorf("fix.parent_refused = %q, %v", ev.Message, ok)
		}
		if runs := h.fixRuns(pr.ID); len(runs) != 1 || runs[0].TargetSHA != fixHead {
			t.Errorf("fix runs = %+v, want one on the PR's own head", runs)
		}
	})
}

// A merge whose workflow files are not all the base's (the PR changed
// its own) is never pushed by the bot, whatever the App may write: the
// daemon mints no token, and the operator merges it.
func TestAMergeThatKeepsThePRsOwnWorkflowChangesIsNeverPushedByTheBot(t *testing.T) {
	h, mg := mergeHarness(t, withFixerApp)
	fixablePR(h, "zhuravel", nil)
	mg.behind, mg.workflows, mg.own = true, []string{".github/workflows/ci.yml"}, []string{".github/workflows/own.yml"}
	id := h.fix(FixPayload{Mode: FixModeMerge})
	h.handle()
	h.wantDone(id)
	if _, pushes := mg.made(); len(pushes) != 0 {
		t.Errorf("pushes = %v, want none", pushes)
	}
	if mints, _ := h.ids[fixerAppName].daemonPushes(); len(mints) != 0 {
		t.Errorf("daemon push tokens minted: %v", mints)
	}
	pr := h.wantState(2, store.PRNeedsAttention)
	if got := deref(pr.LastError); !strings.Contains(got, "keeps the PR's own workflow changes (.github/workflows/own.yml)") {
		t.Errorf("attention = %q", got)
	}
}

// handedMerge sets up a merge of the parent that conflicts and whose
// fixer's merge carries the base's workflow files: magnum push hands it
// to magnum (exit 4), so GitHub never sees it from the pane.
func handedMerge(t *testing.T, mods ...func(*harness)) (*harness, *mergeGit) {
	t.Helper()
	h, mg := mergeHarness(t, append([]func(*harness){withFixerApp}, mods...)...)
	fixablePR(h, "zhuravel", nil)
	mg.conflict("app/models/offer.rb")
	mg.behind, mg.workflows = true, []string{".github/workflows/ci.yml"}
	mg.lostPush = true
	fixer(h, mg.fixGit, fixMergeHead, func(run store.Run) string {
		return fixReport(run.ID, "d3d3d3d Merge c0c0c0c: not run: environment", "0 threads (0 fixed, 0 already fixed, 0 not a bug, 0 won't fix)", "none")
	})
	return h, mg
}

// The fixer's resolved base merge that magnum push handed to magnum (its
// workflow files are the base's, which the pane's token may not push) is
// pushed by the daemon when the run ends, with its own Workflows token and
// a lease on the head the fixer started from: the merge is on GitHub and
// the loop ends as for any pushed merge.
func TestTheFixersMergeThatMagnumPushHandedOverIsPushedByTheDaemon(t *testing.T) {
	h, mg := handedMerge(t)
	var before []string // the fetches until the fixer ran
	fixer(h, mg.fixGit, fixMergeHead, func(run store.Run) string {
		before, _ = mg.calls()
		return fixReport(run.ID, "d3d3d3d Merge c0c0c0c: not run: environment", "0 threads (0 fixed, 0 already fixed, 0 not a bug, 0 won't fix)", "none")
	})
	id := h.fix(FixPayload{Mode: FixModeMerge})
	h.handle()
	h.wantDone(id)
	if fetches, _ := mg.calls(); len(fetches) != len(before)+1 || fetches[len(fetches)-1] != h.slot("review1").MainClone+":master" {
		t.Errorf("fetches = %v after the fixer's %v, want the settle's fetch of master", fetches, before)
	}
	_, pushes := mg.made()
	if want := fmt.Sprintf("talkable/talkable:%s:feature:%s:%s", fixMergeHead, fixHead, daemonPushAs); !slices.Equal(pushes, []string{want}) {
		t.Errorf("pushes = %q, want %q", pushes, want)
	}
	if mints, released := h.ids[fixerAppName].daemonPushes(); !slices.Equal(mints, []bool{true}) || released != 1 {
		t.Errorf("daemon push tokens %v, released %d", mints, released)
	}
	if cur := h.pr(2); cur.HeadSHA != fixMergeHead {
		t.Errorf("the PR's head = %s, want the fixer's merge", cur.HeadSHA)
	}
	if ev, ok := h.fixEvent("fix.parent_pushed"); !ok || !strings.Contains(ev.Message, "magnum pushed claude-fix's merge of master") {
		t.Errorf("fix.parent_pushed = %q, %v", ev.Message, ok)
	}
	if _, ok := h.fixStateOf(2); ok {
		t.Error("the merge's loop row stayed")
	}
}

// Without Workflows on the App, the handed merge is not pushed: the slot
// goes back to the PR's head and the operator merges the base by hand,
// since GitHub offers no Update branch on a PR that conflicts with it, or
// grants Workflows and asks for the merge again.
func TestTheFixersHandedMergeNeedsWorkflowsOnTheApp(t *testing.T) {
	h, mg := handedMerge(t, withoutWorkflows)
	id := h.fix(FixPayload{Mode: FixModeMerge})
	h.handle()
	h.wantDone(id)
	if _, pushes := mg.made(); len(pushes) != 0 {
		t.Errorf("pushes = %v, want none", pushes)
	}
	pr := h.wantState(2, store.PRNeedsAttention)
	const want = "fix: magnum did not push claude-fix's merge of the parent of talkable/talkable#2: the merge of master at c0c0c0c brings its " +
		"workflow changes (1 file): needs Workflows on the App (" + fixerAppLogin + " lacks it); merge master into feature by hand and resolve " +
		"app/models/offer.rb (GitHub offers no Update branch on a conflict), or grant Workflows on the App and run `magnum merge-parent talkable/talkable#2` again"
	if got := deref(pr.LastError); got != want {
		t.Errorf("attention = %q, want %q", got, want)
	}
	if cur := h.slot("review1"); deref(cur.CheckedOutSHA) != fixHead {
		t.Errorf("slot review1 holds %s, want the PR's head back", deref(cur.CheckedOutSHA))
	}
}

// The settle pushes the merge a fixer handed over with the daemon's
// Workflows token, and the fixer's pane can write the slot's git: its refs
// (the slot's origin/<base> among them), its commits and who they say they
// are by. So the merge is checked against GitHub, never against a ref of
// the slot: one merge, by the bot, into the head GitHub still has, of a
// commit the head lacks that is on the base as GitHub has it now, after a
// fetch of the base, and every workflow file of it is as the base's tip on
// GitHub has it. Any other merge is not pushed, and no token is minted
// for it.
func TestAHandedMergeIsCheckedAgainstTheBaseAsGitHubHasIt(t *testing.T) {
	storetest.Parallel(t)
	const (
		forged = "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0" // a commit of the pane's, which a ref it wrote puts on the slot's origin/master
		older  = "0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b" // an older commit of master that the head has already
		other  = "a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9" // a commit that is not the PR's head
	)
	ci := []string{".github/workflows/ci.yml"}
	bot := func(parents ...string) gitx.CommitIdentity {
		return gitx.CommitIdentity{SHA: fixMergeHead, Parents: parents, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail}
	}
	foreign := bot(fixHead, fixBaseTip)
	foreign.AuthorEmail = "alice@example.com"
	committer := bot(fixHead, fixBaseTip)
	committer.CommitterEmail = "alice@example.com"
	for _, tc := range []struct {
		name      string
		commit    gitx.CommitIdentity
		ancestors map[string]bool
		differ    map[string][]string
		moved     bool // someone pushed to the branch while the fixer ran
	}{
		{name: "a branch that moved on GitHub", commit: bot(fixHead, fixBaseTip), moved: true},
		{name: "another author", commit: foreign},
		{name: "another committer", commit: committer},
		{name: "a merge into another commit", commit: bot(other, fixBaseTip)},
		{name: "a commit off the base on a forged origin ref", commit: bot(fixHead, forged),
			ancestors: map[string]bool{forged + "..refs/remotes/origin/master": true},
			differ:    map[string][]string{forged: nil, fixBaseTip: ci}},
		{name: "an older commit of the base the head has", commit: bot(fixHead, older),
			ancestors: map[string]bool{older + "..refs/remotes/origin/master": true, older + ".." + fixBaseTip: true, older + ".." + fixHead: true},
			differ:    map[string][]string{older: nil, fixBaseTip: ci}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, mg := handedMerge(t)
			mg.mu.Lock()
			mg.handed, mg.ancestors, mg.differ = &tc.commit, tc.ancestors, tc.differ
			mg.mu.Unlock()
			head := fixHead
			if tc.moved {
				head = other
				fixer(h, mg.fixGit, fixMergeHead, func(run store.Run) string {
					h.gh.setHead("talkable/talkable", 2, other)
					return fixReport(run.ID, "d3d3d3d Merge c0c0c0c: not run: environment", "0 threads (0 fixed, 0 already fixed, 0 not a bug, 0 won't fix)", "none")
				})
			}
			id := h.fix(FixPayload{Mode: FixModeMerge})
			h.handle()
			h.wantDone(id)
			if _, pushes := mg.made(); len(pushes) != 0 {
				t.Errorf("pushes = %v, want none", pushes)
			}
			if mints, _ := h.ids[fixerAppName].daemonPushes(); len(mints) != 0 {
				t.Errorf("daemon push tokens minted: %v", mints)
			}
			if got, _ := h.gh.headOf(2); got != head {
				t.Errorf("GitHub's head = %s, want %s", got, head)
			}
		})
	}
}

// onTheKeyBroker makes the fixer App's daemon push token fail as an App on
// the key broker does: the broker never mints Workflows
// (identity.ErrBrokerWorkflows, an ErrWorkflowsNotGranted).
func onTheKeyBroker(h *harness) {
	id := h.ids[fixerAppName]
	id.mu.Lock()
	id.pushErr = fmt.Errorf("identity %s: mint a push token: %w", fixerAppName, identity.ErrBrokerWorkflows)
	id.mu.Unlock()
}

// On the key broker, which never mints Workflows, a merge of the parent
// that brings the base's workflow changes is refused in the broker's
// words, and the attention says to merge it by hand, never to grant
// Workflows on the App, which would change nothing.
func TestAMergeThatBringsTheBasesWorkflowsOnTheKeyBrokerSaysToMergeItByHand(t *testing.T) {
	h, mg := mergeHarness(t, withFixerApp, onTheKeyBroker)
	fixablePR(h, "zhuravel", nil)
	mg.behind, mg.workflows = true, []string{".github/workflows/ci.yml"}
	id := h.fix(FixPayload{Mode: FixModeMerge})
	h.handle()
	h.wantDone(id)
	if _, pushes := mg.made(); len(pushes) != 0 {
		t.Errorf("pushes = %v, want none", pushes)
	}
	pr := h.wantState(2, store.PRNeedsAttention)
	want := "fix: magnum did not merge the parent of talkable/talkable#2: the merge of master at c0c0c0c brings its workflow changes (1 file): " +
		identity.BrokerWorkflowsWords + " (" + fixerAppName + "); merge it on GitHub (Update branch)"
	if got := deref(pr.LastError); got != want {
		t.Errorf("attention = %q, want %q", got, want)
	}
}
