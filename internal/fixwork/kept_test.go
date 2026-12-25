package fixwork

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// A kept commit says itself from its one record: one commit names the
// cherry-pick that takes it, several the log that lists them and the merge
// that takes them, and one whose count could not be read says no number and
// names the log and the merge. One commit that is a merge (a held turn's
// merge of the base, a carry's merge of the PR's new head) names `git
// merge`, never the cherry-pick, which git refuses for a merge ("is a merge
// but no -m option was given"). The whole words name the ref, the clone and
// how long the ref stays; the list's line leaves the clone to the command.
func TestAKeptCommitNamesItsRefItsCloneAndTheCommandThatTakesIt(t *testing.T) {
	sha := strings.Repeat("a1", 20)
	ref := "refs/magnum/factory-kept/7/" + sha
	for _, tc := range []struct {
		name          string
		commits       int
		merge         bool
		clone         string
		words, line   string
		shortForClone string
	}{
		{name: "one commit that is a merge", commits: 1, merge: true, clone: "/srv/clones/shop",
			words: "1 commit on no remote is kept as " + ref + " in /srv/clones/shop for at least 14 days and until 14 days after the PR closes: " +
				"`git -C /srv/clones/shop show " + sha + "` shows the merge, `git merge " + sha + "` on the PR's branch takes it",
			line: "1 commit on no remote as " + ref + ": `git -C ~/clones/shop show " + sha + "` shows the merge, `git merge " + sha +
				"` on the PR's branch takes it", shortForClone: "~/clones/shop"},
		{name: "several commits under a merge", commits: 3, merge: true, clone: "/srv/clones/shop",
			words: "3 commits on no remote are kept as " + ref + " in /srv/clones/shop for at least 14 days and until 14 days after the PR closes: " +
				"`git -C /srv/clones/shop log --oneline " + sha + " --not --remotes` lists them, `git merge " + sha + "` on the PR's branch takes them",
			line: "3 commits on no remote as " + ref + ": `git -C /srv/clones/shop log --oneline " + sha + " --not --remotes` lists them, " +
				"`git merge " + sha + "` on the PR's branch takes them"},
		{name: "one commit", commits: 1, clone: "/srv/clones/shop",
			words: "1 commit on no remote is kept as " + ref + " in /srv/clones/shop for at least 14 days and until 14 days after the PR closes: " +
				"`git -C /srv/clones/shop cherry-pick " + sha + "` takes it",
			line: "1 commit on no remote as " + ref + ": `git -C ~/clones/shop cherry-pick " + sha + "` takes it", shortForClone: "~/clones/shop"},
		{name: "several commits", commits: 4, clone: "/srv/clones/shop",
			words: "4 commits on no remote are kept as " + ref + " in /srv/clones/shop for at least 14 days and until 14 days after the PR closes: " +
				"`git -C /srv/clones/shop log --oneline " + sha + " --not --remotes` lists them, `git merge " + sha + "` on the PR's branch takes them",
			line: "4 commits on no remote as " + ref + ": `git -C /srv/clones/shop log --oneline " + sha + " --not --remotes` lists them, " +
				"`git merge " + sha + "` on the PR's branch takes them"},
		{name: "a count that could not be read", commits: 0, clone: "/srv/clones/shop",
			words: "commits on no remote are kept as " + ref + " in /srv/clones/shop for at least 14 days and until 14 days after the PR closes: " +
				"`git -C /srv/clones/shop log --oneline " + sha + " --not --remotes` lists them, `git merge " + sha + "` on the PR's branch takes them",
			line: "commits on no remote as " + ref + ": `git -C /srv/clones/shop log --oneline " + sha + " --not --remotes` lists them, " +
				"`git merge " + sha + "` on the PR's branch takes them"},
		{name: "a clone a shell would split", commits: 1, clone: "/srv/my clones/shop",
			words: "1 commit on no remote is kept as " + ref + " in /srv/my clones/shop for at least 14 days and until 14 days after the PR closes: " +
				"`git -C '/srv/my clones/shop' cherry-pick " + sha + "` takes it",
			line: "1 commit on no remote as " + ref + ": `git -C '/srv/my clones/shop' cherry-pick " + sha + "` takes it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := KeptCommit{Ref: ref, SHA: sha, Commits: tc.commits, Merge: tc.merge, Clone: tc.clone, At: time.Date(2026, 12, 24, 14, 28, 0, 0, time.UTC)}
			if got := k.Words(); got != tc.words {
				t.Errorf("words %q\nwant  %q", got, tc.words)
			}
			if got := k.Line(tc.shortForClone); got != tc.line {
				t.Errorf("line %q\nwant %q", got, tc.line)
			}
		})
	}
}

// The ledger keeps the kept commits oldest first, one record per ref, in a
// list of its own that another copy of the ledger never shares, and writes
// them under "kept"; a ledger with none writes no key. AddKept answers the
// ones the list did not have, which are the ones an event says: a ref the
// list has keeps its record (the same keep said twice, by a move's guard and
// by the end of its carry, is one record and one event), but a record read
// from the clone with no time (an adopted ref) takes the keep's, which says
// when and how many. Dropping the refs that are gone leaves the rest and
// says whether anything went.
func TestTheLedgerKeepsOneRecordPerKeptRefAndDropsTheOnesThatAreGone(t *testing.T) {
	at := time.Date(2026, 12, 24, 14, 28, 0, 0, time.UTC)
	a := KeptCommit{Ref: "refs/magnum/factory-kept/7/aa", SHA: "aa", Commits: 1, Clone: "/srv/clones/shop", At: at}
	b := KeptCommit{Ref: "refs/magnum/factory-kept/7/bb", SHA: "bb", Commits: 2, Clone: "/srv/clones/shop", At: at.Add(time.Minute)}
	var l Ledger
	if raw, err := json.Marshal(l); err != nil || strings.Contains(string(raw), "kept") {
		t.Fatalf("an empty ledger writes %s, %v; want no kept key", raw, err)
	}
	if added, changed := l.AddKept(a); !changed || !slices.Equal(added, []KeptCommit{a}) {
		t.Fatalf("the first keep added %+v, changed %v; want it added", added, changed)
	}
	shared := l // a copy of the struct shares the list's backing until one of them adds
	again := a
	again.Commits, again.At = 5, at.Add(time.Hour) // the same ref said again, with another count
	if added, changed := l.AddKept(b, again); !changed || !slices.Equal(added, []KeptCommit{b}) {
		t.Fatalf("a new ref and one the list has added %+v, changed %v; want the new one alone", added, changed)
	}
	if want := []KeptCommit{a, b}; !slices.Equal(l.Kept, want) {
		t.Fatalf("kept %+v, want %+v: a ref the list has keeps its record", l.Kept, want)
	}
	if added, changed := l.AddKept(again); changed || len(added) != 0 {
		t.Fatalf("a ref the list has added %+v, changed %v; want nothing", added, changed)
	}
	if !slices.Equal(shared.Kept, []KeptCommit{a}) {
		t.Fatalf("the copy's list changed with the ledger's: %+v", shared.Kept)
	}
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var back Ledger
	if err := json.Unmarshal(raw, &back); err != nil || !slices.Equal(back.Kept, l.Kept) {
		t.Fatalf("read back %+v, %v from %s", back.Kept, err, raw)
	}
	if strings.Contains(string(raw), `"merge"`) {
		t.Fatalf("a commit that is no merge writes a merge key: %s", raw)
	}
	if l.DropKept([]string{"refs/magnum/factory-kept/7/zz"}) || len(l.Kept) != 2 {
		t.Fatalf("a ref the list does not have dropped something: %+v", l.Kept)
	}
	if !l.DropKept([]string{a.Ref}) || !slices.Equal(l.Kept, []KeptCommit{b}) {
		t.Fatalf("after the drop of %s: %+v", a.Ref, l.Kept)
	}
	if !l.DropKept([]string{b.Ref}) || l.Kept != nil {
		t.Fatalf("after the last drop: %+v, want no list", l.Kept)
	}
}

// A ref the factory found in the clone with no record (kept by a build that
// recorded none, or by a keep whose daemon stopped before its note) is
// listed with no time, which its JSON leaves out, and with the merge it is;
// the keep's own note, when it comes after, takes the record's place with
// its time and count and is no new commit to say.
func TestAnAdoptedKeptCommitHasNoTimeAndTakesTheKeepsRecord(t *testing.T) {
	at := time.Date(2026, 12, 24, 14, 28, 0, 0, time.UTC)
	found := KeptCommit{Ref: "refs/magnum/factory-kept/7/cc", SHA: "cc", Commits: 3, Merge: true, Clone: "/srv/clones/shop"}
	var l Ledger
	if added, changed := l.AddKept(found); !changed || !slices.Equal(added, []KeptCommit{found}) {
		t.Fatalf("the found ref added %+v, changed %v; want it added", added, changed)
	}
	raw, err := json.Marshal(l)
	if err != nil || strings.Contains(string(raw), `"at"`) || !strings.Contains(string(raw), `"merge":true`) {
		t.Fatalf("the found ref writes %s, %v; want no time and the merge", raw, err)
	}
	var back Ledger
	if err := json.Unmarshal(raw, &back); err != nil || !slices.Equal(back.Kept, []KeptCommit{found}) {
		t.Fatalf("read back %+v, %v from %s", back.Kept, err, raw)
	}
	kept := found
	kept.Commits, kept.At = 1, at
	if added, changed := l.AddKept(kept); !changed || len(added) != 0 || !slices.Equal(l.Kept, []KeptCommit{kept}) {
		t.Fatalf("the keep's note after the adoption added %+v, changed %v, list %+v; want its record in place and nothing new to say",
			added, changed, l.Kept)
	}
}
