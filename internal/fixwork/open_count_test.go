package fixwork

import (
	"testing"
	"time"
)

// Every look that read the whole PR says in its verdict what it counted
// open, whatever the verdict is: the items of other reviewers with the first
// one's link, magnum's own that are not optional, and a conflict. One that
// did not read it whole says nothing, never zero.
func TestAVerdictCountsWhatIsOpen(t *testing.T) {
	bot := Item{Key: "thread:4200@4200", Class: ClassBot, Kind: ItemThread, URL: prPage + "#discussion_r4200"}
	conflict := Item{Key: "conflict:" + fixHead, Kind: ItemConflict, URL: prPage}
	reply := Item{Key: "thread:4300@4301", Class: ClassMagnum, Kind: ItemMagnum, URL: prPage + "#discussion_r4300"}
	first := personThread(4100)
	for _, c := range []struct {
		name   string
		change func(*Facts)
		want   *OpenCount
	}{
		{"nothing open", func(*Facts) {}, &OpenCount{}},
		{"threads of a person and a bot", func(f *Facts) { f.Items = []Item{first, bot} }, &OpenCount{Others: 2, URL: first.URL}},
		{"the same, on a PR the look leaves alone", func(f *Facts) { f.Items, f.Off = []Item{first, bot}, OpenOffFixOff },
			&OpenCount{Others: 2, URL: first.URL}},
		{"the same, under a pause", func(f *Facts) { f.Items, f.Pause = []Item{first, bot}, "paused by you" }, &OpenCount{Others: 2, URL: first.URL}},
		{"a thread a loop was handed", func(f *Facts) {
			f.Items, f.Ledger.Handed = []Item{first}, map[string]time.Time{first.Key: openNow.Add(-time.Minute)}
		}, &OpenCount{Others: 1, URL: first.URL}},
		{"magnum's P2, new and still open, and its P3s", func(f *Facts) {
			f.Sum.Counts, f.Sum.OpenCounts = [4]int{0, 0, 1, 5}, &[4]int{0, 1, 0, 3}
		}, &OpenCount{Magnum: 2}},
		{"a reply in magnum's thread, which stopped arguing in it", func(f *Facts) {
			f.Items, f.Stalemate = []Item{reply}, []string{reply.URL}
		}, &OpenCount{Magnum: 1}},
		{"a conflict", func(f *Facts) { f.Items = []Item{conflict} }, &OpenCount{Conflict: true}},
		{"comments of people outside the repository", func(f *Facts) { f.Ledger.Read.Outside = 2 }, &OpenCount{Outside: 2}},
		{"no whole read", func(f *Facts) { f.Whole = false }, nil},
		{"a read that failed", func(f *Facts) { f.Failed = true }, nil},
		{"a poll that is behind", func(f *Facts) { f.PollStale = true }, nil},
		{"a cut read", func(f *Facts) { f.Cut = []string{"100 of 130 threads"} }, nil},
	} {
		f := idleFacts()
		f.Sum.Counts = [4]int{}
		c.change(&f)
		v, _, _ := DecideOpen(f)
		switch {
		case (v.Counted == nil) != (c.want == nil):
			t.Errorf("%s: counted %+v, want %+v (%s: %s)", c.name, v.Counted, c.want, v.Verdict, v.Why)
		case c.want != nil && *v.Counted != *c.want:
			t.Errorf("%s: counted %+v, want %+v (%s: %s)", c.name, *v.Counted, *c.want, v.Verdict, v.Why)
		}
	}
}

// A start only you can free stays one while a wait of the look's own holds
// the work: quiet hours, the settle and the hands off after your push ask
// nobody again, so the last refusal stands.
func TestAWaitKeepsThatNoFixerCanStart(t *testing.T) {
	for _, c := range []struct {
		name, why string
		change    func(*Facts)
	}{
		{"quiet hours", "quiet hours", func(f *Facts) {
			now := f.Now.Local()
			f.Settle.QuietHours = now.Add(-time.Hour).Format("15:04") + "-" + now.Add(time.Hour).Format("15:04")
		}},
		{"the settle", "settling", func(f *Facts) {
			f.PR.HeadChangedAt, f.PR.ActivityAt = f.Now.Add(-10*time.Minute), new(f.Now.Add(-time.Minute))
		}},
		{"your push", "hands off", func(f *Facts) { f.Ledger.FixerHeads, f.PR.HeadChangedAt = nil, f.Now.Add(-10*time.Minute) }},
	} {
		for _, refused := range []bool{true, false} {
			f := idleFacts()
			f.Items = []Item{personThread(4100)}
			f.Ledger.WaitNoFixer = refused
			c.change(&f)
			v, _, _ := DecideOpen(f)
			wantVerdict(t, v, OpenWaits, c.why)
			if v.NoFixer != refused {
				t.Errorf("%s: no fixer %v, want %v as the last refusal says", c.name, v.NoFixer, refused)
			}
		}
	}
	f := idleFacts()
	f.Ledger.WaitNoFixer = true
	if v, _, _ := DecideOpen(f); v.Verdict != OpenIdle || v.NoFixer {
		t.Errorf("nothing to fix: %s with no fixer %v, want idle without it", v.Verdict, v.NoFixer)
	}
}
