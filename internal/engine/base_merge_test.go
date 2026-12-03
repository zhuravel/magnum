package engine

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The PR's own diff against master as it was reviewed: a changed method and
// an added class.
var ownBefore = []github.FileDelta{
	{Path: "app/models/coupon.rb", Status: "modified",
		Patch: "@@ -10,4 +10,5 @@ class Coupon\n   def limit\n-    LIMIT\n+    LIMIT * 2\n+    # doubled for the holidays\n   end"},
	{Path: "app/services/redeem.rb", Status: "added", Patch: "@@ -0,0 +1,2 @@\n+class Redeem\n+end"},
}

// ownAfterMerge is the same own diff after master was merged in: master
// added lines above the change (the hunk header moved) and edited a context
// line, but the PR's added and removed lines are the same.
var ownAfterMerge = []github.FileDelta{
	{Path: "app/models/coupon.rb", Status: "modified",
		Patch: "@@ -14,4 +14,5 @@ class Coupon < ApplicationRecord\n   def limit # the cap\n-    LIMIT\n+    LIMIT * 2\n+    # doubled for the holidays\n   end"},
	{Path: "app/services/redeem.rb", Status: "added", Patch: "@@ -0,0 +1,2 @@\n+class Redeem\n+end"},
}

// ownAfterConflict is the own diff after a merge whose conflict resolution
// changed one of the PR's lines.
var ownAfterConflict = []github.FileDelta{
	{Path: "app/models/coupon.rb", Status: "modified",
		Patch: "@@ -14,4 +14,5 @@ class Coupon < ApplicationRecord\n   def limit # the cap\n-    LIMIT\n+    LIMIT * 3\n+    # doubled for the holidays\n   end"},
	ownAfterMerge[1],
}

// masterFiles is what reviewed...head lists after the merge: master's own
// work, 46 changed code lines in three files the PR never touched.
func masterFiles() []github.FileDelta {
	var out []github.FileDelta
	for i, n := range []int{20, 2, 1} {
		var b strings.Builder
		fmt.Fprintf(&b, "@@ -1,%d +1,%d @@", n, n)
		for j := range n {
			fmt.Fprintf(&b, "\n-old_%d = %d\n+new_%d = %d", j, j, j, j+1)
		}
		out = append(out, github.FileDelta{Path: fmt.Sprintf("lib/master_%d.rb", i), Status: "modified", Patch: b.String()})
	}
	return out
}

const (
	reviewedTip = "2cb4d7c000000000000000000000000000000000"
	mergedHead  = "2017f29000000000000000000000000000000000"
)

// baseMergePush reviews PR #2 at reviewedTip, then pushes mergedHead: a push
// of 13 commits that lists master's files, with merge (a merge commit) or
// status ("diverged" for a rebase), and the PR's own diff before and after
// (nil = GitHub does not answer).
func baseMergePush(t *testing.T, h *harness, merge bool, status string, before, after []github.FileDelta) store.PR {
	t.Helper()
	h.reviewedPR(2, reviewedTip)
	setPushFiles(h, merge, status, before, after)
	pollPR(h, time.Minute, 2, mergedHead)
	return h.pr(2)
}

func setPushFiles(h *harness, merge bool, status string, before, after []github.FileDelta) {
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	key := reviewedTip + "..." + mergedHead
	if h.gh.files == nil {
		h.gh.files = map[string][]github.FileDelta{}
	}
	h.gh.files[key] = masterFiles()
	h.gh.compare[key] = github.CompareStats{Commits: 13}
	h.gh.merges = map[string]bool{key: merge}
	h.gh.statuses = map[string]string{key: status}
	if before != nil {
		h.gh.files["master..."+reviewedTip] = before
	}
	if after != nil {
		h.gh.files["master..."+mergedHead] = after
	}
}

func ownDiffCalls(h *harness) []string {
	return callsWith(h.gh, "compare_files:talkable/talkable:master...")
}

// The live case: the author merged master into a reviewed PR; the PR's own
// changes are what they were, so the review stands.
func TestBaseMergePushIsNotReReviewed(t *testing.T) {
	h := newHarness(t)
	pr := baseMergePush(t, h, true, "ahead", ownBefore, ownAfterMerge)
	if pr.State != store.PRReviewed || deref(pr.ReviewedSHA) != mergedHead {
		t.Fatalf("state %s reviewed_sha %q, want reviewed at the merge", pr.State, deref(pr.ReviewedSHA))
	}
	evs := trivialEvents(t, h)
	want := "reviewed → reviewed: the push to 2017f29 only merges master (13 commits, the PR's own changes unchanged) since the review of 2cb4d7c; no re-review, the review stands"
	if len(evs) != 1 || evs[0].Message != want {
		t.Fatalf("pr.trivial_delta events: %+v\nwant %q", evs, want)
	}
	var data struct{ Classes []string }
	if err := json.Unmarshal(evs[0].Data, &data); err != nil || !slices.Equal(data.Classes, []string{DeltaBase}) {
		t.Fatalf("event data %s (%v)", evs[0].Data, err)
	}
	v, _ := kvValue(h, KVPRTrivial(pr.ID))
	if skip, ok := ParseTrivialSkip(v); !ok || skip.Note() != "base-merge push skipped (2cb4d7c → 2017f29)" {
		t.Fatalf("%s = %q", KVPRTrivial(pr.ID), v)
	}
	if got := ownDiffCalls(h); len(got) != 2 {
		t.Fatalf("own diff compares = %q, want before and after", got)
	}
	h.advance(time.Hour)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: mergedHead})
	h.tick()
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("rounds = %d, want only the first", n)
	}
}

// A merge whose resolution changed the PR's own code is re-reviewed, and
// the re-review threshold measures that change, not master's.
func TestBaseMergeThatChangesAPRFileIsReReviewed(t *testing.T) {
	h := newHarness(t)
	pr := baseMergePush(t, h, true, "ahead", ownBefore, ownAfterConflict)
	if pr.State != store.PRRereviewPending || deref(pr.ReviewedSHA) != reviewedTip || len(trivialEvents(t, h)) != 0 {
		t.Fatalf("state %s reviewed_sha %q, want a re-review", pr.State, deref(pr.ReviewedSHA))
	}
	rec, ok := h.e.deltaRecord(h.ctx, pr.ID)
	if !ok || rec.Lines != 2 || rec.AddedFiles != 0 || !rec.Complete || rec.Version != deltaRecordVersion || rec.To != mergedHead {
		t.Fatalf("delta record %+v, want the 2 lines of the PR's own change", rec)
	}
}

// A rebase onto master (GitHub: diverged) that leaves the PR's own changes
// alone settles like a merge.
func TestRebaseWithTheSameOwnChangesIsNotReReviewed(t *testing.T) {
	h := newHarness(t)
	pr := baseMergePush(t, h, false, "diverged", ownBefore, ownAfterMerge)
	if pr.State != store.PRReviewed || deref(pr.ReviewedSHA) != mergedHead {
		t.Fatalf("state %s reviewed_sha %q", pr.State, deref(pr.ReviewedSHA))
	}
	if evs := trivialEvents(t, h); len(evs) != 1 || !strings.Contains(evs[0].Message, "the push to 2017f29 only rebases onto master (13 commits, the PR's own changes unchanged)") {
		t.Fatalf("pr.trivial_delta events: %+v", evs)
	}
}

// When the PR's own diff cannot be compared in full, the push is measured
// as before: reviewed...head, master's lines included.
func TestIncompleteOwnDiffFallsBack(t *testing.T) {
	storetest.Parallel(t)
	truncatedAfter := slices.Clone(ownAfterMerge)
	truncatedAfter[1].Truncated = true
	capped := make([]github.FileDelta, len(ownAfterMerge))
	for i, f := range ownAfterMerge {
		f.Truncated = true // a listing at GitHub's file cap marks every file
		capped[i] = f
	}
	for _, tc := range []struct {
		name  string
		after []github.FileDelta
	}{
		{"a truncated patch", truncatedAfter},
		{"the file cap", capped},
		{"the compare fails", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			pr := baseMergePush(t, h, true, "ahead", ownBefore, tc.after)
			if pr.State != store.PRRereviewPending || len(trivialEvents(t, h)) != 0 {
				t.Fatalf("state %s, want today's re-review", pr.State)
			}
			rec, ok := h.e.deltaRecord(h.ctx, pr.ID)
			if want := MeasureDelta(masterFiles()); !ok || !reflect.DeepEqual(rec.DeltaSize, want) {
				t.Fatalf("delta record %+v, want reviewed...head's %+v", rec, want)
			}
		})
	}
}

// A plain push (no merge commit, not diverged) costs the one comparison it
// always did.
func TestPlainPushMakesNoOwnDiffCalls(t *testing.T) {
	h := newHarness(t)
	pr := reviewedThenPushed(t, h, "", rubyMixed)
	if pr.State != store.PRRereviewPending {
		t.Fatalf("state %s", pr.State)
	}
	if got := callsWith(h.gh, "compare_files:"); len(got) != 1 || len(ownDiffCalls(h)) != 0 {
		t.Fatalf("compare calls = %q, want only b1...b2", got)
	}
}

func TestCompareOwnDiffs(t *testing.T) {
	coupon := func(header, context, line string) github.FileDelta {
		return github.FileDelta{Path: "app/models/coupon.rb", Status: "modified",
			Patch: header + "\n " + context + "\n-    LIMIT\n" + line + "\n   end"}
	}
	same := coupon("@@ -10,3 +10,3 @@", "def limit", "+    LIMIT * 2")
	for _, tc := range []struct {
		name          string
		before, after []github.FileDelta
		changed       []string
		lines         int
		ok            bool
	}{
		{"identical", []github.FileDelta{same}, []github.FileDelta{same}, nil, 0, true},
		{"the hunk header moved", []github.FileDelta{same}, []github.FileDelta{coupon("@@ -40,3 +40,3 @@ class Coupon", "def limit", "+    LIMIT * 2")}, nil, 0, true},
		{"a context line changed", []github.FileDelta{same}, []github.FileDelta{coupon("@@ -10,3 +10,3 @@", "def limit # master's note", "+    LIMIT * 2")}, nil, 0, true},
		{"an added line changed", []github.FileDelta{same}, []github.FileDelta{coupon("@@ -10,3 +10,3 @@", "def limit", "+    LIMIT * 3")}, []string{"app/models/coupon.rb"}, 2, true},
		{"only re-indented", []github.FileDelta{same}, []github.FileDelta{coupon("@@ -10,3 +10,3 @@", "def limit", "+      LIMIT * 2")}, []string{"app/models/coupon.rb"}, 0, true},
		{"a comment changed", []github.FileDelta{same}, []github.FileDelta{coupon("@@ -10,3 +10,3 @@", "def limit", "+    LIMIT * 2\n+    # why")}, []string{"app/models/coupon.rb"}, 0, true},
		{"a file the PR no longer changes", []github.FileDelta{same, ownBefore[1]}, []github.FileDelta{same}, []string{"app/services/redeem.rb"}, 2, true},
		{"a file the PR now adds", []github.FileDelta{same}, []github.FileDelta{same, ownBefore[1]}, []string{"app/services/redeem.rb"}, 0, true},
		{"in neither", nil, nil, nil, 0, true},
		{"a truncated patch", []github.FileDelta{same}, []github.FileDelta{{Path: same.Path, Status: "modified", Patch: same.Patch, Truncated: true}}, nil, 0, false},
		{"a patch too large to send", []github.FileDelta{{Path: "db/structure.sql", Status: "added", Truncated: true}}, []github.FileDelta{{Path: "db/structure.sql", Status: "added", Truncated: true}}, nil, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, ok := compareOwnDiffs(tc.before, tc.after)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if !ok {
				return
			}
			if !slices.Equal(d.changed, tc.changed) || d.size.Lines != tc.lines || !d.size.Complete {
				t.Fatalf("changed %q lines %d complete %v, want %q %d", d.changed, d.size.Lines, d.size.Complete, tc.changed, tc.lines)
			}
		})
	}
	if d, _ := compareOwnDiffs([]github.FileDelta{same}, []github.FileDelta{same, ownBefore[1]}); d.size.AddedFiles != 1 {
		t.Fatalf("added files = %d, want the file the PR now adds", d.size.AddedFiles)
	}
}

// The comparison says when every file of the PR's own diff kept its added
// and removed lines across a push, in any order and wherever its hunks
// sit (samePatch: a base merge whose conflict resolution kept the PR's
// change keeps its review): a line more or fewer on either side, the
// end-of-file marker on another line, a file gained or lost, a rename from
// another path, another status, a patchless file (of the same blob too),
// an earlier file changed beside a later one whose lines only moved, and an
// incomplete comparison never are.
func TestCompareOwnDiffsSaysWhenEveryFileKeptItsLines(t *testing.T) {
	coupon := func(lines ...string) github.FileDelta {
		return github.FileDelta{Path: "app/models/coupon.rb", Status: "modified",
			Patch: "@@ -10,4 +10,5 @@ class Coupon\n   def limit\n" + strings.Join(lines, "\n") + "\n   end"}
	}
	same := coupon("-    LIMIT", "+    LIMIT * 2", "+    # doubled")
	moved := same // master's lines above it and in its context
	moved.Patch = strings.Replace(same.Patch, "@@ -10,4 +10,5 @@ class Coupon\n   def limit", "@@ -40,4 +40,5 @@ class Coupon < Base\n   def limit # the cap", 1)
	renamed := func(from string) github.FileDelta {
		return github.FileDelta{Path: "app/models/offer.rb", PreviousPath: from, Status: "renamed", Patch: "@@ -1,2 +1,2 @@\n-class Coupon\n+class Offer"}
	}
	added := github.FileDelta{Path: same.Path, Status: "added", Patch: same.Patch}
	logo := func(blob string) github.FileDelta {
		return github.FileDelta{Path: "public/logo.png", Status: "modified", BlobSHA: blob}
	}
	account := func(line string) github.FileDelta {
		return github.FileDelta{Path: "app/models/account.rb", Status: "modified", Patch: "@@ -3,2 +3,3 @@ class Account\n   def plan\n" + line}
	}
	files := func(fs ...github.FileDelta) []github.FileDelta { return fs }
	for _, tc := range []struct {
		name          string
		before, after []github.FileDelta
		want          bool
	}{
		{"identical", files(same), files(same), true},
		{"the hunk moved", files(same), files(moved), true},
		{"the same lines in another order", files(same), files(coupon("+    # doubled", "-    LIMIT", "+    LIMIT * 2")), true},
		{"a renamed file as it was", files(renamed("app/models/coupon.rb")), files(renamed("app/models/coupon.rb")), true},
		{"an added line changed", files(same), files(coupon("-    LIMIT", "+    LIMIT * 3", "+    # doubled")), false},
		{"an added line more", files(same), files(coupon("-    LIMIT", "+    LIMIT * 2", "+    # doubled", "+    log")), false},
		{"an added line fewer", files(same), files(coupon("-    LIMIT", "+    LIMIT * 2")), false},
		{"a removed line more", files(same), files(coupon("-    LIMIT", "-    log", "+    LIMIT * 2", "+    # doubled")), false},
		{"the end-of-file marker on the other line", files(coupon("-    LIMIT", `\ No newline at end of file`, "+    LIMIT")),
			files(coupon("-    LIMIT", "+    LIMIT", `\ No newline at end of file`)), false},
		{"a file the PR no longer changes", files(same, ownBefore[1]), files(same), false},
		{"a file the PR now changes", files(same), files(same, ownBefore[1]), false},
		{"a rename from another path", files(renamed("app/models/coupon.rb")), files(renamed("app/models/deal.rb")), false},
		{"another status", files(same), files(added), false},
		{"a patchless file of another blob", files(same, logo("b1")), files(same, logo("b2")), false},
		// No line to compare: a binary conflict resolved with the PR's
		// blob reverts master's change to it (fix round 1, P2-1).
		{"a patchless file, even of the same blob", files(same, logo("b1")), files(same, logo("b1")), false},
		// Every changed file counts, not the last alone (fix round 1, P3-2).
		{"an earlier file changed, a later one reordered", files(account("+    plan"), same),
			files(account("+    tier"), coupon("+    # doubled", "-    LIMIT", "+    LIMIT * 2")), false},
		{"a truncated patch", files(same), files(github.FileDelta{Path: same.Path, Status: "modified", Patch: same.Patch, Truncated: true}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if d, _ := compareOwnDiffs(tc.before, tc.after); d.samePatch != tc.want {
				t.Fatalf("same patch = %v, want %v (changed %q)", d.samePatch, tc.want, d.changed)
			}
		})
	}
}

// emptyBlob is git's blob SHA of the empty file, which GitHub lists for an
// empty file (a .keep).
const emptyBlob = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"

// A file GitHub lists without a patch and without a line (an empty or
// binary file) is compared by its blob: the same status, previous path and
// blob on both sides is unchanged, another blob (or a patch on one side
// only) is a change. A changed one counts as such a file of a push does
// (MeasureDelta): one the PR now adds as an added file; a modified binary
// at no line, which leaves the size incomplete for the threshold but
// readable for a delta check; any other as unread. So the threshold never
// holds back a change it cannot count.
func TestCompareOwnDiffsComparesPatchlessFilesByBlob(t *testing.T) {
	const logoPath, toolPath = "public/logo.png", "vendor/bin/tool"
	logo := func(blob string) github.FileDelta {
		return github.FileDelta{Path: logoPath, Status: "modified", BlobSHA: blob}
	}
	tool := func(blob string) github.FileDelta {
		return github.FileDelta{Path: toolPath, Status: "modified", BlobSHA: blob}
	}
	moved := github.FileDelta{Path: "public/brand.png", PreviousPath: logoPath, Status: "renamed", BlobSHA: "b1"}
	keep := github.FileDelta{Path: "app/views/partials/.keep", Status: "added", BlobSHA: emptyBlob}
	code := ownBefore[0]
	noPatch := github.FileDelta{Path: code.Path, Status: "modified", BlobSHA: "b3"}
	files := func(fs ...github.FileDelta) []github.FileDelta { return fs }
	complete := DeltaSize{Complete: true}
	binary := DeltaSize{Binaries: []string{logoPath}}
	for _, tc := range []struct {
		name          string
		before, after []github.FileDelta
		changed       []string
		size          DeltaSize
	}{
		{"the same blob", files(code, logo("b1")), files(code, logo("b1")), nil, complete},
		{"the same empty file", files(code, keep), files(code, keep), nil, complete},
		{"a file renamed as it was", files(moved), files(moved), nil, complete},
		{"another blob", files(code, logo("b1")), files(code, logo("b2")), []string{logoPath}, binary},
		{"a binary the PR now changes", files(code), files(code, logo("b2")), []string{logoPath}, binary},
		{"a binary the PR no longer changes", files(code, logo("b1")), files(code), []string{logoPath}, binary},
		{"an empty file the PR now adds", files(code), files(code, keep), []string{keep.Path}, DeltaSize{AddedFiles: 1, Complete: true}},
		{"a file of no binary type", files(tool("b1")), files(tool("b2")), []string{toolPath}, DeltaSize{Unread: 1}},
		{"a patch on one side only", files(code), files(noPatch), []string{code.Path}, DeltaSize{Lines: 2, Unread: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, ok := compareOwnDiffs(tc.before, tc.after)
			if !ok {
				t.Fatal("a file without a patch or a line made the comparison incomplete")
			}
			if !slices.Equal(d.changed, tc.changed) || !reflect.DeepEqual(d.size, tc.size) {
				t.Fatalf("changed %q size %+v, want %q %+v", d.changed, d.size, tc.changed, tc.size)
			}
		})
	}
}

func TestOwnChange(t *testing.T) {
	patch := "@@ -1,3 +1,3 @@ module A\n context\n-old\n+new\n\\ No newline at end of file\n@@ -9 +9 @@\n tail\n\\ No newline at end of file"
	want := []string{"-old", "+new", `\ No newline at end of file`}
	if got := ownChange(patch); !slices.Equal(got, want) {
		t.Fatalf("own change = %q, want %q", got, want)
	}
}

func TestBaseMergeLabels(t *testing.T) {
	if got := DeltaLabel([]string{DeltaBase}); got != "base merge only" {
		t.Errorf("label = %q", got)
	}
	if !slices.Contains(DeltaClasses, DeltaBase) {
		t.Errorf("classes %q lack %q", DeltaClasses, DeltaBase)
	}
}
