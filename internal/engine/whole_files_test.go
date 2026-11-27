package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// wholeGH is the harness's fake GitHub with ListFiles (filesGH) and
// ListFilesAt: the whole list GitHub's REST API gives of each PR number,
// read in pages as the client reads them (github.PullFilesPages of the
// caller's count, each a call, then the head's), a failure (err, every
// read's; next, the next reads' of a PR, in turn: at the first page), the
// reads ("#<n>@<head>"), the calls they made, and onCall, run at each
// call after github.BetweenCalls with the PR's number and "page <n>" or
// "head". earlier makes the harness's poll client an earlier build's,
// which reads no list whole (filesGH alone).
type wholeGH struct {
	*filesGH
	wmu     sync.Mutex
	whole   map[int][]string
	renamed map[string]string // a path's previous name, listed after it (a rename: one entry, two paths)
	// restBase is the base the head read after the pages gives ("": the
	// Details', the fake GitHub's baseOid): a sync the Details do not show
	// yet.
	restBase string
	err      error
	next     map[int][]error
	reads    []string
	calls    int
	onCall   func(n int, what string)
	earlier  bool
}

func (g *wholeGH) ListFilesAt(ctx context.Context, owner, repo string, number int, head string, count int) (github.FileList, error) {
	g.record(fmt.Sprintf("whole_files:%s/%s#%d@%s", owner, repo, number, head))
	g.wmu.Lock()
	g.reads = append(g.reads, fmt.Sprintf("#%d@%s", number, head))
	err := g.err
	if q := g.next[number]; len(q) > 0 {
		err, g.next[number] = q[0], q[1:]
	}
	onCall := g.onCall
	g.wmu.Unlock()
	call := func(what string) {
		github.BetweenCalls(ctx)
		g.wmu.Lock()
		g.calls++
		g.wmu.Unlock()
		if onCall != nil {
			onCall(number, what)
		}
	}
	var list github.FileList
	for page := 1; page <= github.PullFilesPages(count); page++ {
		call(fmt.Sprintf("page %d", page))
		if err != nil {
			return github.FileList{}, err
		}
		g.wmu.Lock() // each page reads GitHub's list as it is then
		all, renamed := slices.Clone(g.whole[number]), maps.Clone(g.renamed)
		g.wmu.Unlock()
		chunk := all[min((page-1)*100, len(all)):min(page*100, len(all))]
		for _, p := range chunk {
			list.Paths = append(list.Paths, p)
			if prev, ok := renamed[p]; ok {
				list.Paths = append(list.Paths, prev)
			}
		}
		list.Entries += len(chunk)
		if len(chunk) < 100 {
			list.Complete = true
			break
		}
	}
	call("head")
	g.wmu.Lock()
	list.Base = g.restBase
	g.wmu.Unlock()
	if list.Base == "" {
		g.fakeGH.mu.Lock()
		list.Base = cmp.Or(g.fakeGH.baseOid, fakeBaseOid)
		g.fakeGH.mu.Unlock()
	}
	return list, nil
}

// callsMade is how many calls the whole reads made.
func (g *wholeGH) callsMade() int {
	g.wmu.Lock()
	defer g.wmu.Unlock()
	return g.calls
}

// onEachCall runs fn at each call of a whole read (wholeGH.onCall).
func (g *wholeGH) onEachCall(fn func(n int, what string)) {
	g.wmu.Lock()
	g.onCall = fn
	g.wmu.Unlock()
}

// failNext makes the next reads of PR #n fail with errs, in turn (a nil
// one works).
func (g *wholeGH) failNext(n int, errs ...error) {
	g.wmu.Lock()
	defer g.wmu.Unlock()
	if g.next == nil {
		g.next = map[int][]error{}
	}
	g.next[n] = append(g.next[n], errs...)
}

func (g *wholeGH) setWhole(number int, files []string) {
	g.wmu.Lock()
	defer g.wmu.Unlock()
	if g.whole == nil {
		g.whole = map[int][]string{}
	}
	g.whole[number] = files
}

func (g *wholeGH) fail(err error) {
	g.wmu.Lock()
	g.err = err
	g.wmu.Unlock()
}

func (g *wholeGH) setEarlier(on bool) {
	g.wmu.Lock()
	g.earlier = on
	g.wmu.Unlock()
}

// readsOf are the whole reads of PR #n, oldest first.
func (g *wholeGH) readsOf(n int) []string {
	g.wmu.Lock()
	defer g.wmu.Unlock()
	return slices.DeleteFunc(slices.Clone(g.reads), func(r string) bool { return !strings.HasPrefix(r, fmt.Sprintf("#%d@", n)) })
}

// useWhole makes wg the harness's zhuravel client, as a mod of newHarness.
func useWhole(wg *wholeGH) func(*harness) {
	return func(h *harness) {
		wg.filesGH = &filesGH{fakeGH: h.gh}
		h.d.GitHub = func(id string) GitHub {
			if id != "zhuravel" {
				return nil
			}
			wg.wmu.Lock()
			defer wg.wmu.Unlock()
			if wg.earlier {
				return wg.filesGH
			}
			return wg
		}
	}
}

// wholeHarness is an auto-approval harness whose zhuravel client reads a
// PR's files whole (wholeGH); the repository's first sync is done.
func wholeHarness(t *testing.T, mods ...func(*harness)) (*harness, *wholeGH) {
	t.Helper()
	wg := &wholeGH{}
	h, _ := newAutoHarness(t, append([]func(*harness){useWhole(wg)}, mods...)...)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	return h, wg
}

// bigList is n application files with the paths at (1-based positions) in
// their places.
func bigList(n int, at map[int]string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("app/models/m%03d.rb", i+1)
		if p, ok := at[i+1]; ok {
			out[i] = p
		}
	}
	return out
}

// cutSpec is PR #2 at head as the Details list it: the first 100 of
// files, cut.
func cutSpec(head string, files []string) prSpec {
	return prSpec{n: 2, head: head, files: files[:100], filesTruncated: true, changedFiles: len(files)}
}

// wantWholeList fails unless PR #2's stored list is files, whole.
func wantWholeList(t *testing.T, h *harness, files []string) {
	t.Helper()
	f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(2).ID)
	if err != nil || !ok || f.Truncated || !slices.Equal(f.Paths, files) {
		t.Fatalf("#2's list = %d paths, cut %v (%v, %v): want the whole %d", len(f.Paths), f.Truncated, ok, err, len(files))
	}
}

// The operator's case: a colleague's PR of 127 files, none a workflow or
// the agents' config, with a clean review. GitHub's Details list 100 of
// them; the poll reads the list whole once, through REST, the registry
// keeps every file, and the approval as the operator goes through, where
// an earlier build refused it for good (too_many_files).
func TestAPRPastTheDetailsPageIsApprovedOnItsWholeList(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	wantWholeList(t, h, files)
	h.reviewTo(2, "b1")
	h.flush()
	if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
		t.Fatalf("posted = %q, want the approval of b1 (held back for %q)", got, h.autoRefused(2))
	}
	if got := wg.readsOf(2); !slices.Equal(got, []string{"#2@b1"}) {
		t.Fatalf("whole reads = %q, want one of b1", got)
	}
}

// A PR whose Details list every file (100 or fewer: FilesComplete) is never
// read through REST: its list is whole already, and it is approved on it.
func TestAListTheDetailsGaveWholeIsNeverReadAgain(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(100, nil)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1", files: files, changedFiles: len(files)})
	h.tick()
	wantWholeList(t, h, files)
	h.reviewTo(2, "b1")
	h.flush()
	if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
		t.Fatalf("posted = %q, want the approval of b1 (held back for %q)", got, h.autoRefused(2))
	}
	if n := wg.callsMade(); n != 0 {
		t.Fatalf("whole reads made %d calls (%q, %q), want none", n, wg.readsOf(1), wg.readsOf(2))
	}
}

// What the Details' page left out decides as what it lists: a workflow at
// position 115 refuses the head as one that changes its own workflows, and
// a .claude/ file at position 120 as one that changes the agents' config,
// each with its class and words, never as one of more files than GitHub
// lists.
func TestAFilePastTheDetailsPageRefusesTheHeadInItsOwnClass(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name, want string
		at         map[int]string
		class      publicRefusal
	}{
		{"a workflow", workflowsRefusal, map[int]string{115: ".github/workflows/deploy.yml"}, publicWorkflows},
		{"the agents' config", "it changes the review agents' instructions or hooks (.claude/settings.json)",
			map[int]string{120: ".claude/settings.json"}, publicAgentConfig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, wg := wholeHarness(t)
			files := bigList(127, tc.at)
			wg.setWhole(2, files)
			h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
			h.tick()
			h.reviewTo(2, "b1")
			h.flush()
			h.wantRefused(2, tc.want)
			v, _ := h.e.getKV(h.ctx, KVPRAutoApproveRefused(h.pr(2).ID))
			if r, _ := ParseAutoApproveRefused(v); r.Public != string(tc.class) {
				t.Fatalf("the refusal's class = %q, want %q", r.Public, tc.class)
			}
		})
	}
}

// A list GitHub's REST API cuts too stays cut, and so does one it cannot
// give: more files than GitHub lists at all (the Details count past 3,000:
// no read), a REST list cut at its cap, a page that fails. The head is
// refused as one of more files than GitHub lists, in today's words.
func TestAListGitHubCannotGiveWholeStaysTooManyFiles(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name      string
		changed   int // the Details' count (0: the list's length)
		n         int // the REST list's length (0: 127)
		err       error
		wantReads int
		want      string
	}{
		{name: "past GitHub's cap", changed: 3001, want: "it changes more than the 100 files GitHub listed"},
		{name: "the REST list cut", n: github.PullFilesCap, wantReads: 1, want: "it changes more than the 3000 files GitHub listed"},
		{name: "a page that fails", err: errors.New("github list files: HTTP 502"), wantReads: 1,
			want: "it changes more than the 100 files GitHub listed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, wg := wholeHarness(t)
			files := bigList(cmp.Or(tc.n, 127), nil)
			wg.setWhole(2, files)
			wg.fail(tc.err)
			spec := cutSpec("b1", files)
			if tc.changed > 0 {
				spec.changedFiles = tc.changed
			}
			h.open(prSpec{n: 1, head: "base1"}, spec)
			h.tick()
			if got := wg.readsOf(2); len(got) != tc.wantReads {
				t.Fatalf("whole reads = %q, want %d", got, tc.wantReads)
			}
			if f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(2).ID); err != nil || !ok || !f.Truncated {
				t.Fatalf("#2's list = %d paths, cut %v (%v, %v): want it cut", len(f.Paths), f.Truncated, ok, err)
			}
			h.reviewTo(2, "b1")
			h.flush()
			h.wantRefused(2, tc.want)
			v, _ := h.e.getKV(h.ctx, KVPRAutoApproveRefused(h.pr(2).ID))
			if r, _ := ParseAutoApproveRefused(v); r.Public != string(publicTooManyFiles) {
				t.Fatalf("the refusal's class = %q, want too_many_files", r.Public)
			}
		})
	}
}

// The merge base of the head and its base can move without the head (a
// stacked PR's parent rewritten): GitHub's list of the head then grows,
// here by an agent's instruction file at position 128, past the Details'
// first 100, which stay the same. The Details' count (128) no longer
// matches the 127 files the kept list holds, so the list is read again,
// and the head is refused as one that changes the agents' config, never
// approved on the old list.
func TestAMergeBaseThatMovesReadsTheWholeListAgain(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	wantWholeList(t, h, files)
	grown := append(slices.Clone(files), "lib/AGENTS.md")
	wg.setWhole(2, grown)
	h.gh.mu.Lock()
	h.gh.baseOid = "base-tip-2"
	h.gh.mu.Unlock()
	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", grown))
	h.tick()
	if got := wg.readsOf(2); !slices.Equal(got, []string{"#2@b1", "#2@b1"}) {
		t.Fatalf("whole reads = %q, want b1's again once the merge base moved", got)
	}
	wantWholeList(t, h, grown)
	h.reviewTo(2, "b1")
	h.flush()
	h.wantRefused(2, "lib/AGENTS.md")
	v, _ := h.e.getKV(h.ctx, KVPRAutoApproveRefused(h.pr(2).ID))
	if r, _ := ParseAutoApproveRefused(v); r.Public != string(publicAgentConfig) {
		t.Fatalf("the refusal's class = %q, want agent_config", r.Public)
	}
}

// GitHub can recompute a PR's list with the count, the first 100 and the
// base of its last sync as they were: here an agent's instruction file
// takes the place of file 127. The PR's size changes with it (its
// additions), so the list kept is read again: a read that works refuses
// the head as one that changes the agents' config, and a read that fails
// leaves the Details' cut list, refused as one of more files than GitHub
// lists. Never approved on the old list.
func TestAnEqualCountSwapPastTheFirst100IsReadAgain(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		fails bool
		want  string
		class publicRefusal
	}{
		{name: "the read works", want: "lib/AGENTS.md", class: publicAgentConfig},
		{name: "the read fails", fails: true, want: "it changes more than the 100 files GitHub listed", class: publicTooManyFiles},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, wg := wholeHarness(t)
			files := bigList(127, nil)
			wg.setWhole(2, files)
			h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
			h.tick()
			wantWholeList(t, h, files)
			swapped := append(slices.Clone(files[:126]), "lib/AGENTS.md")
			wg.setWhole(2, swapped)
			if tc.fails {
				wg.fail(errors.New("github list files: HTTP 502"))
			}
			spec := cutSpec("b1", swapped)
			spec.additions = 999
			h.advance(time.Minute)
			h.open(prSpec{n: 1, head: "base1"}, spec)
			h.tick()
			if got := wg.readsOf(2); len(got) != 2 {
				t.Fatalf("whole reads = %q, want b1's again once the PR's size moved", got)
			}
			h.reviewTo(2, "b1")
			h.flush()
			h.wantRefused(2, tc.want)
			v, _ := h.e.getKV(h.ctx, KVPRAutoApproveRefused(h.pr(2).ID))
			if r, _ := ParseAutoApproveRefused(v); r.Public != string(tc.class) {
				t.Fatalf("the refusal's class = %q, want %s", r.Public, tc.class)
			}
		})
	}
}

// GitHub syncs the PR's base between the read's first and second page,
// which puts an agent's instruction file at position 50, a page already
// read: the head read after the pages names the new base, not the one the
// Details named, so the pages are no list of the head. The cut list stands
// (too_many_files) while the Details trail the sync, and once they name
// it the list is read again and the head refused as one that changes the
// agents' config. Never approved on the pages read across the sync.
func TestABaseSyncWhileThePagesAreReadIsReadAgain(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	synced := slices.Clone(files)
	synced[49] = "lib/AGENTS.md"
	wg.setWhole(2, files)
	synced1 := false
	wg.onEachCall(func(n int, what string) {
		if n == 2 && what == "page 2" && !synced1 {
			synced1 = true
			wg.wmu.Lock()
			wg.whole[2], wg.restBase = synced, "base-sync-2"
			wg.wmu.Unlock()
		}
	})
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	if f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(2).ID); err != nil || !ok || !f.Truncated {
		t.Fatalf("#2's list = %d paths, cut %v (%v, %v): want the Details' cut 100", len(f.Paths), f.Truncated, ok, err)
	}
	h.reviewTo(2, "b1")
	h.flush()
	h.wantRefused(2, "it changes more than the 100 files GitHub listed")
	// The Details catch up with the sync.
	h.gh.mu.Lock()
	h.gh.baseOid = "base-sync-2"
	h.gh.mu.Unlock()
	h.advance(wholeRetryMax)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", synced))
	h.tick()
	h.flush()
	wantWholeList(t, h, synced)
	if got := h.created(); len(got) != 0 {
		t.Fatalf("posted = %q, want none", got)
	}
	v, _ := h.e.getKV(h.ctx, KVPRAutoApproveRefused(h.pr(2).ID))
	if r, _ := ParseAutoApproveRefused(v); r.Public != string(publicAgentConfig) {
		t.Fatalf("the refusal's class = %q (%q), want agent_config", r.Public, r.Reason)
	}
}

// A failed read keeps the whole list of the head only while it holds at
// least the files the Details count, by its entries (a rename once, as they
// count it), never its paths (a rename twice). Against the same base, the
// Details count 128 files with the same first 100: a kept list of 127 (one
// with a rename among them: 128 paths) is no list of the head, and when the
// read fails the cut list stands, refused as one of more files than GitHub
// lists, never approved.
func TestAKeptListHoldsTheDetailsCountOfFiles(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name    string
		renamed bool // file 120 of the kept list is a rename
	}{
		{name: "a list grown past it"},
		{name: "a rename among the files kept", renamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, wg := wholeHarness(t)
			files := bigList(127, nil)
			wg.setWhole(2, files)
			if tc.renamed {
				wg.wmu.Lock()
				wg.renamed = map[string]string{files[119]: "app/old/m120.rb"}
				wg.wmu.Unlock()
			}
			h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
			h.tick()
			if f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(2).ID); err != nil || !ok || f.Truncated || len(f.Paths) != 127+btoi(tc.renamed) {
				t.Fatalf("#2's list = %d paths, cut %v (%v, %v): want the whole list", len(f.Paths), f.Truncated, ok, err)
			}
			grown := append(slices.Clone(files), "app/models/m999.rb")
			wg.fail(errors.New("github list files: HTTP 502"))
			h.advance(time.Minute)
			h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", grown))
			h.tick()
			if got := wg.readsOf(2); len(got) != 2 {
				t.Fatalf("whole reads = %q, want the read once the count grew", got)
			}
			if f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(2).ID); err != nil || !ok || !f.Truncated || len(f.Paths) != 100 {
				t.Fatalf("#2's list = %d paths, cut %v (%v, %v): want the Details' 100, cut", len(f.Paths), f.Truncated, ok, err)
			}
			h.reviewTo(2, "b1")
			h.flush()
			h.wantRefused(2, "it changes more than the 100 files GitHub listed")
		})
	}
}

// A failed read keeps the whole list of the head only while it holds what
// the Details list now: against the same base of the PR's last sync, with
// the same count (127) and size, GitHub's first 100 name a path the kept
// list never had. The kept list does not serve (another first 100), the
// read of the list fails, and the cut list stands, refused as one of more
// files than GitHub lists, never approved on the stale list.
func TestAKeptListLackingADetailsPathGivesWayToTheCutList(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	wantWholeList(t, h, files)
	swapped := append([]string{"app/models/a000.rb"}, files[1:]...)
	wg.fail(errors.New("github list files: HTTP 502"))
	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", swapped))
	h.tick()
	if got := wg.readsOf(2); len(got) != 2 {
		t.Fatalf("whole reads = %q, want the read once the first 100 changed", got)
	}
	if f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(2).ID); err != nil || !ok || !f.Truncated || !slices.Equal(f.Paths, swapped[:100]) {
		t.Fatalf("#2's list = %d paths, cut %v (%v, %v): want the Details' 100, cut", len(f.Paths), f.Truncated, ok, err)
	}
	h.reviewTo(2, "b1")
	h.flush()
	h.wantRefused(2, "it changes more than the 100 files GitHub listed")
	v, _ := h.e.getKV(h.ctx, KVPRAutoApproveRefused(h.pr(2).ID))
	if r, _ := ParseAutoApproveRefused(v); r.Public != string(publicTooManyFiles) {
		t.Fatalf("the refusal's class = %q, want too_many_files", r.Public)
	}
}

// A REST list read to its end that GitHub's Details of the same head belie
// stays incomplete: one that names fewer files than the Details count (120
// of 127), or that lacks a path the Details list. The registry keeps the
// Details' cut 100, and the head is refused as one of more files than
// GitHub lists, in its words.
func TestAShortRESTListStaysIncomplete(t *testing.T) {
	storetest.Parallel(t)
	files := bigList(127, nil)
	for _, tc := range []struct {
		name string
		rest []string
	}{
		{"fewer files than the Details count", files[:120]},
		{"a path the Details list missing", append(slices.Clone(files[1:]), "app/models/other.rb")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, wg := wholeHarness(t)
			wg.setWhole(2, tc.rest)
			h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
			h.tick()
			if got := wg.readsOf(2); len(got) != 1 {
				t.Fatalf("whole reads = %q, want one", got)
			}
			if f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(2).ID); err != nil || !ok || !f.Truncated || len(f.Paths) != 100 {
				t.Fatalf("#2's list = %d paths, cut %v (%v, %v): want the Details' 100, cut", len(f.Paths), f.Truncated, ok, err)
			}
			h.reviewTo(2, "b1")
			h.flush()
			h.wantRefused(2, "it changes more than the 100 files GitHub listed")
			v, _ := h.e.getKV(h.ctx, KVPRAutoApproveRefused(h.pr(2).ID))
			if r, _ := ParseAutoApproveRefused(v); r.Public != string(publicTooManyFiles) {
				t.Fatalf("the refusal's class = %q, want too_many_files", r.Public)
			}
		})
	}
}

// A head's list is read whole once per base GitHub compares it with: later
// polls that read the Details of the same head again (a label, a comment,
// a base branch whose tip moved ahead: GitHub lists the files against the
// base of the PR's last sync, BaseRefOid, which stays) take the list kept
// for it, and only a sync of the PR's base, a retarget or a new head is
// read again.
func TestAHeadsWholeListIsReadOnce(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	for i := range 3 {
		h.advance(time.Minute)
		spec := cutSpec("b1", files)
		spec.labels = []string{fmt.Sprintf("label-%d", i)}
		h.open(prSpec{n: 1, head: "base1"}, spec)
		h.tick()
		wantWholeList(t, h, files)
	}
	if got := h.ghCalls("details:"); len(got) < 4 {
		t.Fatalf("Details reads = %d, want one per poll that moved the PR", len(got))
	}
	if got := wg.readsOf(2); !slices.Equal(got, []string{"#2@b1"}) {
		t.Fatalf("whole reads = %q, want one of b1", got)
	}
	h.gh.mu.Lock()
	h.gh.baseTip = "base-tip-2" // master moved ahead; the PR is not synced
	h.gh.mu.Unlock()
	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	wantWholeList(t, h, files)
	if got := wg.readsOf(2); !slices.Equal(got, []string{"#2@b1"}) {
		t.Fatalf("whole reads = %q after the base's tip moved on, want the one of b1", got)
	}
	h.gh.mu.Lock()
	h.gh.baseOid = "base-sync-2" // GitHub synced the PR's base
	h.gh.mu.Unlock()
	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	wantWholeList(t, h, files)
	if got := wg.readsOf(2); !slices.Equal(got, []string{"#2@b1", "#2@b1"}) {
		t.Fatalf("whole reads = %q after a sync of the PR's base, want b1's again", got)
	}
	retarget := cutSpec("b1", files)
	retarget.base = "release"
	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, retarget)
	h.tick()
	wantWholeList(t, h, files)
	if got := wg.readsOf(2); !slices.Equal(got, []string{"#2@b1", "#2@b1", "#2@b1"}) {
		t.Fatalf("whole reads = %q after the retarget, want b1's again", got)
	}
	moved := bigList(130, nil)
	wg.setWhole(2, moved)
	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b2", moved))
	h.tick()
	wantWholeList(t, h, moved)
	if got := wg.readsOf(2); !slices.Equal(got, []string{"#2@b1", "#2@b1", "#2@b1", "#2@b2"}) {
		t.Fatalf("whole reads = %q, want b1's three times and one of b2", got)
	}
}

// A head an earlier build refused for good as one of more files than
// GitHub lists (too_many_files), whose head does not move, is weighed
// again once: the first poll of its repository on this build reads its
// Details again (detailsEpoch), and its list whole with them. A clean list
// makes the head a candidate as any other (approved as the operator, its
// refusal gone); a workflow past the first 100 makes the refusal one of
// class workflows, in its words. The record the earlier build kept of the
// head's renames (the REST list it read at another moment, here without
// the workflow) never stands for the whole list. Later polls read nothing
// more.
func TestATooManyFilesRefusalOfAnEarlierBuildIsWeighedAgain(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name     string
		at       map[int]string
		renamed  bool // the head renames a file: the earlier build kept the REST list of its renames
		approved bool
		want     string
		class    publicRefusal
	}{
		{name: "clean", approved: true},
		{name: "a workflow", at: map[int]string{120: ".github/workflows/deploy.yml"}, want: workflowsRefusal, class: publicWorkflows},
		{name: "a workflow past the earlier build's record of the renames", at: map[int]string{120: ".github/workflows/deploy.yml"},
			renamed: true, want: workflowsRefusal, class: publicWorkflows},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, wg := wholeHarness(t)
			wg.setEarlier(true)
			files := bigList(127, tc.at)
			wg.setWhole(2, files)
			wg.filesGH.set(2, files[:100]...)
			spec := cutSpec("b1", files)
			spec.renamed = tc.renamed
			h.open(prSpec{n: 1, head: "base1"}, spec)
			h.tick()
			h.reviewTo(2, "b1")
			h.flush()
			h.wantRefused(2, "it changes more than the 100 files GitHub listed")
			if got := wg.readsOf(2); len(got) != 0 {
				t.Fatalf("the earlier build read the list whole: %q", got)
			}
			if n := wg.filesGH.fetches(2); n != btoi(tc.renamed) {
				t.Fatalf("the earlier build read the paths the renames leave %d times, want %d", n, btoi(tc.renamed))
			}
			// This build starts: its poll client reads lists whole, and the
			// repository's Details were read by an earlier epoch.
			wg.setEarlier(false)
			h.e.setKV(h.ctx, kvRepoDetailsEpoch(h.pr(2).RepoID), "3")
			h.advance(time.Minute)
			h.tick()
			h.flush()
			if got := wg.readsOf(2); !slices.Equal(got, []string{"#2@b1"}) {
				t.Fatalf("whole reads = %q, want one of b1", got)
			}
			wantWholeList(t, h, files)
			v, _ := h.e.getKV(h.ctx, KVPRAutoApproveRefused(h.pr(2).ID))
			r, recorded := ParseAutoApproveRefused(v)
			posted := h.created()
			switch {
			case tc.approved && (len(posted) != 1 || !strings.HasPrefix(posted[0], "APPROVE@b1:") || recorded):
				t.Fatalf("posted = %q, refusal %+v: want the approval of b1 and no refusal", posted, r)
			case !tc.approved && (len(posted) != 0 || r.Reason != tc.want || r.Public != string(tc.class)):
				t.Fatalf("posted = %q, refusal %+v: want none posted, refused %q (%s)", posted, r, tc.want, tc.class)
			}
			for range 3 {
				h.advance(time.Minute)
				h.tick()
			}
			if got := wg.readsOf(2); len(got) != 1 {
				t.Fatalf("whole reads = %q after later polls, want the one", got)
			}
		})
	}
}

// A .claude/ file at position 120, past the Details' page, decides the
// reload check of a running Claude session as one the first page lists:
// the session is parked before the checkout moves to the new head, by the
// PR's whole list (git is not asked, here it would find nothing).
func TestAClaudeConfigPastTheDetailsPageParksAReloadingSession(t *testing.T) {
	wg := &wholeGH{}
	g := &projectGit{}
	h := newHarness(t, func(h *harness) { h.d.Git = g }, useWhole(wg))
	h.reviewedPR(2, "b1")
	at := reloadingClaude(h)
	files := bigList(127, map[int]string{120: ".claude/settings.json"})
	wg.setWhole(2, files)
	h.advance(30 * time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b2", files))
	h.tick()
	h.advance(5 * time.Minute)
	h.tick()
	if rounds := h.rd.all(); len(rounds) != 2 {
		t.Fatalf("rounds = %d, want the re-review", len(rounds))
	}
	if len(*at) == 0 {
		t.Fatalf("claude-review was not parked before the checkout moved to b2 (git asked: %q)", g.all())
	}
	if calls := g.all(); len(calls) != 0 {
		t.Fatalf("git comparisons = %q, want none: the whole list decides", calls)
	}
}

// skip_paths reads its own list (ListFiles, at most 300 files): one it cut
// gives way to the registry's list of the head once the poll read that
// one whole, so a PR of 350 files all under docs/ is skipped.
func TestSkipPathsReadsTheWholeListPastItsOwnCap(t *testing.T) {
	wg := &wholeGH{}
	h := newHarness(t, func(h *harness) { h.cfg.Watches[0].SkipPaths = docsGlobs }, useWhole(wg))
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	files := make([]string, 350)
	for i := range files {
		files[i] = fmt.Sprintf("docs/page%03d.md", i+1)
	}
	wg.filesGH.set(2, files[:300]...)
	wg.filesGH.setIncomplete(2)
	wg.setWhole(2, files)
	h.openWith(prSpec{n: 2, head: "s1", files: files[:100], filesTruncated: true, changedFiles: len(files)})
	h.tick()
	pr := h.wantState(2, store.PRIneligible)
	wantSkipReason(t, pr, "skip_paths: all 350 changed files match")
}

// docPages is n pages under docs/.
func docPages(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("docs/page%04d.md", i+1)
	}
	return out
}

// skip_paths gives way to the registry's list only when that one is whole
// and of the PR's head (wholeFilesOf): a list cut at GitHub's cap (3,500
// files, all under docs/: the poll reads none whole, and the registry keeps
// the Details' cut 100) never skips the PR, nor does the whole list of
// another head.
func TestSkipPathsNeverSkipsOnACutListOrAnotherHeads(t *testing.T) {
	wg := &wholeGH{}
	h := newHarness(t, func(h *harness) { h.cfg.Watches[0].SkipPaths = docsGlobs }, useWhole(wg))
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	big, whole := docPages(3500), docPages(350)
	wg.filesGH.set(2, big[:300]...)
	wg.filesGH.setIncomplete(2)
	wg.filesGH.set(3, whole[:300]...)
	wg.filesGH.setIncomplete(3)
	wg.setWhole(3, whole)
	h.openWith(prSpec{n: 2, head: "s1", files: big[:100], filesTruncated: true, changedFiles: len(big)},
		prSpec{n: 3, head: "t1", files: whole[:100], filesTruncated: true, changedFiles: len(whole)})
	h.tick()
	if got := wg.readsOf(2); len(got) != 0 {
		t.Fatalf("whole reads of #2 = %q, want none past GitHub's cap", got)
	}
	wantSkipReason(t, h.wantState(2, store.PRQueued), "")
	pr := h.wantState(3, store.PRIneligible)
	wantSkipReason(t, pr, "skip_paths: all 350 changed files match")
	// The PR moved on to t2: skip_paths' own list of t2 is cut, and the
	// registry's whole list is t1's.
	pr.HeadSHA = "t2"
	h.e.setKV(h.ctx, kvPRFiles(pr.ID), fmt.Sprintf(`{"head":"t2","complete":false,"files":[%q]}`, whole[0]))
	if got := h.e.pathSkipReason(h.ctx, *h.cfg.WatchFor("talkable/talkable"), pr); got != "" {
		t.Fatalf("skip reason of t2 = %q, want none on t1's list", got)
	}
}

// detailsReadsOf is how many Details reads asked for PR #n.
func detailsReadsOf(h *harness, n int) int {
	count := 0
	for _, c := range h.ghCalls("details:") {
		_, nums, _ := strings.Cut(c[len("details:"):], ":")
		if slices.Contains(strings.Fields(strings.Trim(nums, "[]")), fmt.Sprint(n)) {
			count++
		}
	}
	return count
}

// The epoch poll's whole read of a head an earlier build refused as one
// of more files than GitHub lists fails (a 502): the head is not left
// refused until its PR moves. The next poll reads its Details and its list
// again, and the clean list approves it.
func TestAWholeReadThatFailsOnTheEpochPollIsReadAgain(t *testing.T) {
	h, wg := wholeHarness(t)
	wg.setEarlier(true)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	h.reviewTo(2, "b1")
	h.flush()
	h.wantRefused(2, "it changes more than the 100 files GitHub listed")
	// This build starts, and the epoch poll's read of the list fails.
	wg.setEarlier(false)
	wg.failNext(2, errors.New("github list files: HTTP 502"))
	h.e.setKV(h.ctx, kvRepoDetailsEpoch(h.pr(2).RepoID), "3")
	h.advance(time.Minute)
	h.tick()
	if got := wg.readsOf(2); len(got) != 1 {
		t.Fatalf("whole reads = %q, want the epoch poll's", got)
	}
	if got := h.created(); len(got) != 0 {
		t.Fatalf("posted = %q on the cut list", got)
	}
	h.advance(time.Minute)
	h.tick()
	h.flush()
	if got := wg.readsOf(2); !slices.Equal(got, []string{"#2@b1", "#2@b1"}) {
		t.Fatalf("whole reads = %q, want the failed one and one more", got)
	}
	wantWholeList(t, h, files)
	if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
		t.Fatalf("posted = %q, want the approval of b1 (held back for %q)", got, h.autoRefused(2))
	}
}

// A failed read never puts the cut list in place of the whole list the
// registry keeps for the same head, base branch and base of the PR's last
// sync. GitHub's Details of the head list one file fewer (another first
// 100) against the same base; the read of its list again fails, and the
// list kept, which holds every file the Details list now, stands until the
// next poll reads the head's list. After a sync of the PR's base
// (BaseRefOid moved), the list kept is no list of the head any more: a
// failed read gives the Details' cut list until the retry reads the
// head's list. Either way the head is approved once its list is whole.
func TestAWholeListSurvivesAFailedReadOfTheSameHead(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		sync bool // GitHub synced the PR's base (BaseRefOid moved)
	}{
		{name: "the same base"},
		{name: "a sync of the base", sync: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, wg := wholeHarness(t)
			files := bigList(127, nil)
			wg.setWhole(2, files)
			h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
			h.tick()
			wantWholeList(t, h, files)
			shrunk := files[1:]
			wg.setWhole(2, shrunk)
			wg.failNext(2, errors.New("github list files: HTTP 502"))
			if tc.sync {
				h.gh.mu.Lock()
				h.gh.baseOid = "base-sync-2"
				h.gh.mu.Unlock()
			}
			h.advance(time.Minute)
			h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", shrunk))
			h.tick()
			if got := wg.readsOf(2); len(got) != 2 {
				t.Fatalf("whole reads = %q, want the read after the list changed", got)
			}
			if tc.sync {
				if f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(2).ID); err != nil || !ok || !f.Truncated || !slices.Equal(f.Paths, shrunk[:100]) {
					t.Fatalf("#2's list = %d paths, cut %v (%v, %v): want the Details' 100, cut, until the retry", len(f.Paths), f.Truncated, ok, err)
				}
			} else {
				wantWholeList(t, h, files)
			}
			h.reviewTo(2, "b1")
			h.flush()
			if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
				t.Fatalf("posted = %q, want the approval of b1 (held back for %q)", got, h.autoRefused(2))
			}
			if got := wg.readsOf(2); len(got) != 3 {
				t.Fatalf("whole reads = %q, want one more after the failed one", got)
			}
			wantWholeList(t, h, shrunk)
		})
	}
}

// A sync of the PR's base (BaseRefOid moved, a stacked PR's parent
// rewritten say) can change GitHub's list past its first 100 with the
// count and the first 100 as they were: here an agent's instruction file
// takes the place of file 127. The list kept from before the sync never
// stands for the head's: a read that works refuses the head as one that
// changes the agents' config, and a read that fails leaves the Details'
// cut list, refused as one of more files than GitHub lists. Never
// approved.
func TestASwapPastTheFirst100AfterABaseSyncIsNeverApproved(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		fails bool
		want  string
		class publicRefusal
	}{
		{name: "the read works", want: "lib/AGENTS.md", class: publicAgentConfig},
		{name: "the read fails", fails: true, want: "it changes more than the 100 files GitHub listed", class: publicTooManyFiles},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, wg := wholeHarness(t)
			files := bigList(127, nil)
			wg.setWhole(2, files)
			h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
			h.tick()
			wantWholeList(t, h, files)
			swapped := append(slices.Clone(files[:126]), "lib/AGENTS.md")
			wg.setWhole(2, swapped)
			if tc.fails {
				wg.fail(errors.New("github list files: HTTP 502"))
			}
			h.gh.mu.Lock()
			h.gh.baseOid = "base-sync-2"
			h.gh.mu.Unlock()
			h.advance(time.Minute)
			h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", swapped))
			h.tick()
			if got := wg.readsOf(2); len(got) != 2 {
				t.Fatalf("whole reads = %q, want b1's again after the sync", got)
			}
			h.reviewTo(2, "b1")
			h.flush()
			h.wantRefused(2, tc.want)
			v, _ := h.e.getKV(h.ctx, KVPRAutoApproveRefused(h.pr(2).ID))
			if r, _ := ParseAutoApproveRefused(v); r.Public != string(tc.class) {
				t.Fatalf("the refusal's class = %q, want %s", r.Public, tc.class)
			}
		})
	}
}

// A read that keeps failing (GitHub answers 422) is tried again with a
// backoff, not at every poll: at the next poll, then 2, 4 and 8 polls after
// the last try, and never more than 30 minutes after it. Its Details are
// read only for those tries.
func TestAWholeReadThatKeepsFailingBacksOff(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	wg.fail(errors.New("github list files: HTTP 422"))
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	var at []int
	for poll := 1; poll <= 12; poll++ {
		before := len(wg.readsOf(2))
		h.advance(30 * time.Second)
		h.tick()
		if len(wg.readsOf(2)) > before {
			at = append(at, poll)
		}
	}
	if !slices.Equal(at, []int{1, 2, 4, 8}) {
		t.Fatalf("whole reads at polls %v, want 1, 2, 4 and 8", at)
	}
	h.advance(wholeRetryMax)
	h.tick()
	if got := wg.readsOf(2); len(got) != 5 {
		t.Fatalf("whole reads = %d, want one more 30 minutes after the last", len(got))
	}
	if n := detailsReadsOf(h, 2); n != 5 {
		t.Fatalf("Details reads of #2 = %d, want one per whole read", n)
	}
	if f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(2).ID); err != nil || !ok || !f.Truncated {
		t.Fatalf("#2's list = %d paths, cut %v (%v, %v): want it cut", len(f.Paths), f.Truncated, ok, err)
	}
}

// The backoff holds when the PR moves at every poll (a label, a comment):
// its Details are read at each, but a read that keeps failing (422) is
// tried only at polls 1, 2, 4 and 8, never at every Details read.
func TestAWholeReadThatKeepsFailingBacksOffWhileThePRMoves(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	wg.fail(errors.New("github list files: HTTP 422"))
	var at []int
	for poll := 1; poll <= 12; poll++ {
		before := len(wg.readsOf(2))
		spec := cutSpec("b1", files)
		spec.labels = []string{fmt.Sprintf("label-%d", poll)}
		h.advance(30 * time.Second)
		h.open(prSpec{n: 1, head: "base1"}, spec)
		h.tick()
		if len(wg.readsOf(2)) > before {
			at = append(at, poll)
		}
	}
	if !slices.Equal(at, []int{1, 2, 4, 8}) {
		t.Fatalf("whole reads at polls %v, want 1, 2, 4 and 8", at)
	}
	if n := detailsReadsOf(h, 2); n != 12 {
		t.Fatalf("Details reads of #2 = %d, want one per poll (the PR moved at each)", n)
	}
}

// A list longer than the Details count (150 counted, three full pages
// listed) is no list of the head GitHub's two answers agree on: the read
// reads no page past the count's two, keeps no record (never a cut list
// that would refuse the head until it moves), and the next poll reads it
// again.
func TestAListLongerThanItsCountKeepsNoRecord(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(300, nil)
	wg.setWhole(2, files)
	spec := cutSpec("b1", files)
	spec.changedFiles = 150
	h.open(prSpec{n: 1, head: "base1"}, spec)
	h.tick()
	if got := wg.readsOf(2); len(got) != 1 {
		t.Fatalf("whole reads = %q, want one", got)
	}
	if v, ok := h.e.getKV(h.ctx, kvPRRenamedFiles(h.pr(2).ID)); ok {
		t.Fatalf("a record of %d bytes kept for a list longer than its count, want none", len(v))
	}
	if f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(2).ID); err != nil || !ok || !f.Truncated || len(f.Paths) != 100 {
		t.Fatalf("#2's list = %d paths, cut %v (%v, %v): want the Details' 100, cut", len(f.Paths), f.Truncated, ok, err)
	}
	h.advance(time.Minute)
	h.tick()
	if got := wg.readsOf(2); len(got) != 2 {
		t.Fatalf("whole reads = %q, want one more at the next poll", got)
	}
}

// A restart forgets the reads the poll tries again, and its first poll of
// the repository puts them back from the registry: a read that failed (a
// 502) before the restart, of a PR that does not move after it, is read at
// that poll, and the list is whole, never left cut until the PR moves.
func TestAWholeReadARestartForgotIsReadAgain(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	wg.failNext(2, errors.New("github list files: HTTP 502"))
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	if got := wg.readsOf(2); len(got) != 1 {
		t.Fatalf("whole reads = %q, want the one that failed", got)
	}
	// The daemon restarts on the same registry: a new engine, its retries gone.
	h.e = New(h.d)
	h.startup()
	h.advance(time.Minute)
	h.tick()
	if got := wg.readsOf(2); !slices.Equal(got, []string{"#2@b1", "#2@b1"}) {
		t.Fatalf("whole reads = %q, want b1's again at the first poll after the restart", got)
	}
	wantWholeList(t, h, files)
}

// The restart's seed takes a cut list whose head was read whole before
// too: the base synced and GitHub's count grew to 128, the read failed, and
// the registry keeps the Details' cut 100 beside a record of 127 that no
// longer serves. After a restart, the first poll reads the list again and
// it is whole, never left cut until the PR moves.
func TestARestartReadsAgainAListWhoseKeptRecordNoLongerServes(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	wantWholeList(t, h, files)
	grown := append(slices.Clone(files), "app/models/m999.rb")
	wg.setWhole(2, grown)
	wg.failNext(2, errors.New("github list files: HTTP 502"))
	h.gh.mu.Lock()
	h.gh.baseOid = "base-sync-2"
	h.gh.mu.Unlock()
	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", grown))
	h.tick()
	if f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(2).ID); err != nil || !ok || !f.Truncated {
		t.Fatalf("#2's list = %d paths, cut %v (%v, %v): want it cut after the failed read", len(f.Paths), f.Truncated, ok, err)
	}
	h.e = New(h.d)
	h.startup()
	h.advance(time.Minute)
	h.tick()
	if got := wg.readsOf(2); len(got) != 3 {
		t.Fatalf("whole reads = %q, want one more at the first poll after the restart", got)
	}
	wantWholeList(t, h, grown)
}

// A list read to its end that names more files than the Details count
// (150 of a count of 127) is kept whole for the count it was read for, and
// serves while the Details still give that count: the PR moving at every
// poll reads it once, not at each Details read.
func TestAListOfMoreFilesThanTheCountIsReadOnceForThatCount(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(150, nil)
	wg.setWhole(2, files)
	for poll := 1; poll <= 6; poll++ {
		spec := cutSpec("b1", files)
		spec.changedFiles = 127
		spec.labels = []string{fmt.Sprintf("label-%d", poll)}
		h.advance(time.Minute)
		h.open(prSpec{n: 1, head: "base1"}, spec)
		h.tick()
		wantWholeList(t, h, files)
	}
	if n := detailsReadsOf(h, 2); n != 6 {
		t.Fatalf("Details reads of #2 = %d, want one per poll (the PR moved at each)", n)
	}
	if got := wg.readsOf(2); len(got) != 1 {
		t.Fatalf("whole reads = %q, want one for the count it was read for", got)
	}
}

// The restart's seed takes the cut lists alone: a PR whose list the
// registry keeps whole gets no Details read from it after a restart (each
// open PR's would cost a place in a Details batch at every start).
func TestARestartSeedsNoListStoredWhole(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	wantWholeList(t, h, files)
	h.e = New(h.d)
	h.startup()
	before := detailsReadsOf(h, 2)
	for range 2 {
		h.advance(time.Minute)
		h.tick()
	}
	if n := detailsReadsOf(h, 2) - before; n != 0 {
		t.Fatalf("Details reads of #2 after the restart = %d, want none for a list stored whole", n)
	}
	if got := wg.readsOf(2); len(got) != 1 {
		t.Fatalf("whole reads = %q, want the one before the restart", got)
	}
}

// The restart's seed runs once per start of the daemon, at each
// repository's first poll: a PR past GitHub's cap (3,500 files, its list
// cut for good, never read whole) gets one Details read from it, not one at
// every poll.
func TestTheRestartSeedRunsOncePerStart(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(3500, nil)
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	h.e = New(h.d)
	h.startup()
	before := detailsReadsOf(h, 2)
	for range 5 {
		h.advance(time.Minute)
		h.tick()
	}
	if n := detailsReadsOf(h, 2) - before; n != 1 {
		t.Fatalf("Details reads of #2 in 5 polls after the restart = %d, want the seed's one", n)
	}
	if got := wg.readsOf(2); len(got) != 0 {
		t.Fatalf("whole reads = %q, want none past GitHub's cap", got)
	}
}

// A whole read that fails spends the rest of the poll's file calls: the
// poll asks a GitHub that just failed nothing more, and the next PR's read
// waits for the next poll, which reads both.
func TestAFailedWholeReadEndsThePollsFileCalls(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	wg.setWhole(3, files)
	wg.failNext(2, errors.New("github list files: HTTP 502"))
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files), prSpec{n: 3, head: "c1", files: files[:100], filesTruncated: true,
		changedFiles: len(files)})
	h.tick()
	if got := wg.readsOf(3); len(got) != 0 {
		t.Fatalf("whole reads of #3 = %q in the poll whose read of #2 failed, want none", got)
	}
	h.advance(time.Minute)
	h.tick()
	if got2, got3 := wg.readsOf(2), wg.readsOf(3); len(got2) != 2 || len(got3) != 1 {
		t.Fatalf("whole reads = %q and %q, want #2's again and #3's at the next poll", got2, got3)
	}
}

// One poll makes at most maxFileCallsPerRepo calls per repository to list
// files: a whole read counts its pages and the head (22 for 2,000 files),
// not one read, so of three PRs of 2,000 files the poll reads two (44
// calls) and the third, which would make 66, waits for the next poll.
func TestAPollsWholeReadsStayWithinItsFileCalls(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(2000, nil)
	specs := []prSpec{{n: 1, head: "base1"}}
	for n := 2; n <= 4; n++ {
		wg.setWhole(n, files)
		specs = append(specs, prSpec{n: n, head: fmt.Sprintf("h%d", n), files: files[:100], filesTruncated: true, changedFiles: len(files)})
	}
	h.open(specs...)
	h.tick()
	if n := wg.callsMade(); n != 2*wholeReadCalls(len(files)) || n > maxFileCallsPerRepo {
		t.Fatalf("calls of the first poll = %d, want %d, at most %d", n, 2*wholeReadCalls(len(files)), maxFileCallsPerRepo)
	}
	if got := wg.readsOf(4); len(got) != 0 {
		t.Fatalf("whole reads of #4 = %q in the first poll, want none", got)
	}
	h.advance(time.Minute)
	h.tick()
	if got := wg.readsOf(4); len(got) != 1 {
		t.Fatalf("whole reads of #4 = %q, want one at the next poll", got)
	}
	for n := 2; n <= 4; n++ {
		if f, ok, err := h.st.PRFilesOf(h.ctx, h.pr(n).ID); err != nil || !ok || f.Truncated || len(f.Paths) != len(files) {
			t.Fatalf("#%d's list = %d paths, cut %v (%v, %v): want the whole %d", n, len(f.Paths), f.Truncated, ok, err, len(files))
		}
	}
}

// A request pressed while the poll reads a whole file list (pin, mute,
// review, ...) is answered between the read's calls, not after the whole
// read: it runs before the PR's upsert, as during the Details read.
func TestARequestDuringAWholeReadIsAnsweredBetweenItsCalls(t *testing.T) {
	h, wg := wholeHarness(t)
	files := bigList(127, nil)
	wg.setWhole(2, files)
	var id int64
	atHead := ""
	wg.onEachCall(func(n int, what string) {
		switch {
		case n == 2 && what == "page 1":
			id = h.enqueue(ReqPin, TargetPayload{Slot: "review1"})
		case n == 2 && what == "head":
			atHead = h.request(id).State
		}
	})
	h.open(prSpec{n: 1, head: "base1"}, cutSpec("b1", files))
	h.tick()
	if atHead != store.RequestDone {
		t.Fatalf("the pin pressed at the read's first page was %q at its head's read, want done", atHead)
	}
	if !h.slot("review1").Pinned {
		t.Fatal("review1 not pinned")
	}
	wantWholeList(t, h, files)
}
