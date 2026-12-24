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
// names the log and the merge. The whole words name the ref, the clone and
// how long the ref stays; the list's line leaves the clone to the command.
func TestAKeptCommitNamesItsRefItsCloneAndTheCommandThatTakesIt(t *testing.T) {
	sha := strings.Repeat("a1", 20)
	ref := "refs/magnum/factory-kept/7/" + sha
	for _, tc := range []struct {
		name          string
		commits       int
		clone         string
		words, line   string
		shortForClone string
	}{
		{name: "one commit", commits: 1, clone: "/srv/clones/shop",
			words: "1 commit on no remote is kept as " + ref + " in /srv/clones/shop until 14 days after the PR closes: " +
				"`git -C /srv/clones/shop cherry-pick " + sha + "` takes it",
			line: "1 commit on no remote as " + ref + ": `git -C ~/clones/shop cherry-pick " + sha + "` takes it", shortForClone: "~/clones/shop"},
		{name: "several commits", commits: 4, clone: "/srv/clones/shop",
			words: "4 commits on no remote are kept as " + ref + " in /srv/clones/shop until 14 days after the PR closes: " +
				"`git -C /srv/clones/shop log --oneline " + sha + " --not --remotes` lists them, `git merge " + sha + "` on the PR's branch takes them",
			line: "4 commits on no remote as " + ref + ": `git -C /srv/clones/shop log --oneline " + sha + " --not --remotes` lists them, " +
				"`git merge " + sha + "` on the PR's branch takes them"},
		{name: "a count that could not be read", commits: 0, clone: "/srv/clones/shop",
			words: "commits on no remote are kept as " + ref + " in /srv/clones/shop until 14 days after the PR closes: " +
				"`git -C /srv/clones/shop log --oneline " + sha + " --not --remotes` lists them, `git merge " + sha + "` on the PR's branch takes them",
			line: "commits on no remote as " + ref + ": `git -C /srv/clones/shop log --oneline " + sha + " --not --remotes` lists them, " +
				"`git merge " + sha + "` on the PR's branch takes them"},
		{name: "a clone a shell would split", commits: 1, clone: "/srv/my clones/shop",
			words: "1 commit on no remote is kept as " + ref + " in /srv/my clones/shop until 14 days after the PR closes: " +
				"`git -C '/srv/my clones/shop' cherry-pick " + sha + "` takes it",
			line: "1 commit on no remote as " + ref + ": `git -C '/srv/my clones/shop' cherry-pick " + sha + "` takes it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := KeptCommit{Ref: ref, SHA: sha, Commits: tc.commits, Clone: tc.clone, At: time.Date(2026, 12, 24, 14, 28, 0, 0, time.UTC)}
			if got := k.Words(); got != tc.words {
				t.Errorf("words %q\nwant  %q", got, tc.words)
			}
			if got := k.Line(tc.shortForClone); got != tc.line {
				t.Errorf("line %q\nwant %q", got, tc.line)
			}
		})
	}
}

// The ledger keeps the kept commits oldest first, one record per ref (a ref
// kept again takes its record's place), in a list of its own that another
// copy of the ledger never shares, and writes them under "kept"; a ledger
// with none writes no key. Dropping the refs that are gone leaves the rest
// and says whether anything went.
func TestTheLedgerKeepsOneRecordPerKeptRefAndDropsTheOnesThatAreGone(t *testing.T) {
	at := time.Date(2026, 12, 24, 14, 28, 0, 0, time.UTC)
	a := KeptCommit{Ref: "refs/magnum/factory-kept/7/aa", SHA: "aa", Commits: 1, Clone: "/srv/clones/shop", At: at}
	b := KeptCommit{Ref: "refs/magnum/factory-kept/7/bb", SHA: "bb", Commits: 2, Clone: "/srv/clones/shop", At: at.Add(time.Minute)}
	var l Ledger
	if raw, err := json.Marshal(l); err != nil || strings.Contains(string(raw), "kept") {
		t.Fatalf("an empty ledger writes %s, %v; want no kept key", raw, err)
	}
	l.AddKept(a)
	shared := l // a copy of the struct shares the list's backing until one of them adds
	again := a
	again.At = at.Add(time.Hour)
	l.AddKept(b, again)
	if want := []KeptCommit{again, b}; !slices.Equal(l.Kept, want) {
		t.Fatalf("kept %+v, want %+v", l.Kept, want)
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
