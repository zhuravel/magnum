package factory

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
)

// lookCallWords are the fixer's words of lookCallEntry after its place.
const lookCallWords = "not fixed. The author's call: which import to keep? (a) Keep the nightly import as the one source. It runs at two " +
	"and holds the lock. The hourly job then reads its table. (b) Move the import into the hourly job. The nightly one goes."

// lookCallOptions are the card's options of lookCallEntry: (a) and (b),
// each whole, then your words and won't fix.
var lookCallOptions = append([]tui.CardOption{
	{Label: "(a) Keep the nightly import as the one source. It runs at two and holds the lock. The hourly job then reads its table"},
	{Label: "(b) Move the import into the hourly job. The nightly one goes"}}, ownOptions...)

// lookRaisedLedger is the open ledger of example/shop#n whose look raised
// lookCallThread, with the call it recorded from report at at (none when
// report is ""), and the message magnum stores for that raise.
func lookRaisedLedger(n int, report string, at time.Time) (fixwork.Ledger, string) {
	page := "https://github.com/example/shop/pull/" + strconv.Itoa(n)
	msg := fixwork.AttentionMessage(attention.LookRaiseText(1, []string{page + "#discussion_r4302866800"}))
	l := fixwork.Ledger{Raised: []string{"rthread:4302866800"}, RaisedMsg: msg}
	if report != "" {
		l.LookCalls = []fixwork.LookCall{{Thread: lookCallThread, URL: page + "#discussion_r4302866800", Report: report, At: at,
			Dated: fixwork.LookCallRunEnd, Entry: lookCallEntry}}
	}
	return l, msg
}

// lookCallCard is the call card of the PR of id on the screen of layout l,
// failing unless it asks lookCallThread's call of example/shop#n with
// (a) and (b), by fixer, left at at, and e opens report.
func lookCallCard(t *testing.T, l paths.Layout, id int64, n int, fixer, report string, at time.Time) {
	t.Helper()
	d := callsData(t, l)
	if row := rowOf(t, d, "shop#"+strconv.Itoa(n)); row.Group != tui.GroupNeedsYou || row.Move != "enter answers its call" {
		t.Errorf("the row: %v, move %q, want NEEDS YOU with enter answers its call", row.Group, row.Move)
	}
	c := d.Cards[-id].Question
	if c == nil {
		t.Fatalf("no call card: %+v", d.Cards[-id])
	}
	want := []tui.CardQuestion{callQuestion("magnum's P2 at app/jobs/import.rb:12", "4302866800", n, "P2 app/jobs/import.rb:12",
		fixer+": "+lookCallWords, lookCallOptions)}
	if !sameQuestions(c.Questions, want) {
		t.Errorf("the card's questions\n%+v\nwant\n%+v", c.Questions, want)
	}
	if !c.Asked.Equal(at) {
		t.Errorf("the card was asked at %v, want the call's time %v", c.Asked, at)
	}
	if c.Calls == nil || *c.Calls != (tui.CardCalls{Ref: "example/shop#" + strconv.Itoa(n), Fixer: fixer}) {
		t.Errorf("the card is of %+v, want example/shop#%d's, by %s", c.Calls, n, fixer)
	}
	if got := d.Cards[-id].Task.FixReport; got != report {
		t.Errorf("e opens %q, want the call's report %q", got, report)
	}
}

// The switch day's raise named the item the fixer left and no report, so
// the screen drew no card: you could not pick (a) or (b). A PR whose
// attention is the look's raise now has a card per call the look recorded,
// with the fixer's words and options, asked at the call's time, for
// magnum's PR (magnum's open ledger) and for one the factory fixes (the
// factory's, as factoryread reads it). A look raise with no call recorded
// has no card.
func TestALookRaisedCallIsACardWithItsOptions(t *testing.T) {
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	t.Run("magnum's PR", func(t *testing.T) {
		l, st := magnumLayout(t)
		report := reportOf(l, 9)
		ledger, msg := lookRaisedLedger(9, report, at)
		fixAttention(t, st, 9, attention.KindFix, msg)
		pr := magnumPR(t, st, 9, strings.Repeat("ab", 20), nil)
		setKV(t, st, fixRecordKey(pr.ID, "fix_seen"), ledger)
		lookCallCard(t, l, pr.ID, 9, "claude-fix", report, at)
	})
	t.Run("a PR the factory fixes", func(t *testing.T) {
		l, st := magnumLayout(t)
		reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
		pr := magnumPR(t, st, 10, strings.Repeat("ab", 20), nil)
		setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-2 * time.Hour)})
		report := filepath.Join(l.ReviewDir("example", "shop", 10, strings.Repeat("ab", 20)), "claude-fix.md")
		ledger, msg := lookRaisedLedger(10, report, at)
		factoryWork(t, reg, 10, registry.PRWorkIdle, 1, func(u *registry.PRWorkUpdate) { u.Ledger(ledger) })
		fixAttention(t, st, 10, attention.KindFix, msg)
		lookCallCard(t, l, pr.ID, 10, "claude-fix", report, at)
	})
	t.Run("no call recorded", func(t *testing.T) {
		l, st := magnumLayout(t)
		ledger, msg := lookRaisedLedger(11, "", at)
		fixAttention(t, st, 11, attention.KindFix, msg)
		pr := magnumPR(t, st, 11, strings.Repeat("ab", 20), nil)
		setKV(t, st, fixRecordKey(pr.ID, "fix_seen"), ledger)
		if c := callsData(t, l).Cards[-pr.ID].Question; c != nil {
			t.Errorf("a look raise with no call recorded has a card %+v", c)
		}
	})
	t.Run("a call outside magnum's reviews directory", func(t *testing.T) {
		l, st := magnumLayout(t)
		ledger, msg := lookRaisedLedger(12, filepath.Join(t.TempDir(), "claude-fix.md"), at)
		fixAttention(t, st, 12, attention.KindFix, msg)
		pr := magnumPR(t, st, 12, strings.Repeat("ab", 20), nil)
		setKV(t, st, fixRecordKey(pr.ID, "fix_seen"), ledger)
		if v := callsData(t, l).Cards[-pr.ID]; v.Question != nil || v.Task.FixReport != "" {
			t.Errorf("a call whose report lies outside magnum's reviews directory has a card %+v, e opens %q", v.Question, v.Task.FixReport)
		}
	})
}

// A look call's card offers the options its record keeps, read from its
// whole entry before the cut (fixwork.LookCall.Offers; the review of
// 05fdddab, P2-2): a call whose entry the record cut offers them whole,
// and one recorded before they were kept, its entry cut, offers your own
// words alone, never an option the cut reached.
func TestALookCallsCardOffersTheOptionsItsRecordKeeps(t *testing.T) {
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name    string
		options []string
		want    []tui.CardOption
	}{
		{"options kept", fixwork.EntryOptions(lookCallEntry), lookCallOptions},
		{"none kept", nil, ownOptions},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, st := magnumLayout(t)
			report := reportOf(l, 9)
			ledger, msg := lookRaisedLedger(9, report, at)
			ledger.LookCalls[0].Entry = textx.Clip(lookCallEntry, len([]rune(lookCallEntry))-10)
			ledger.LookCalls[0].Options = tc.options
			fixAttention(t, st, 9, attention.KindFix, msg)
			pr := magnumPR(t, st, 9, strings.Repeat("ab", 20), nil)
			setKV(t, st, fixRecordKey(pr.ID, "fix_seen"), ledger)
			c := callsData(t, l).Cards[-pr.ID].Question
			if c == nil || len(c.Questions) != 1 {
				t.Fatalf("the card: %+v", c)
			}
			if got := c.Questions[0].Options; !slices.Equal(got, tc.want) {
				t.Errorf("the options %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A look call recorded from its block alone (its entry's words name no
// options the parse can read: fixwork.LookCallOf) draws in parts on its
// card: each option labelled by its title and replying its title and its
// effect.
func TestALookCallFromItsBlockAloneDrawsInParts(t *testing.T) {
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	l, st := magnumLayout(t)
	report := reportOf(l, 9)
	ledger, msg := lookRaisedLedger(9, report, at)
	d := authorsDetail(t)
	ledger.LookCalls[0].Entry = "4302866800 P2 app/jobs/import.rb:12: not fixed. The author's call: option one decides a renamed " +
		"record as a whole. Option two keeps the field choices."
	ledger.LookCalls[0].Detail = &d
	fixAttention(t, st, 9, attention.KindFix, msg)
	pr := magnumPR(t, st, 9, strings.Repeat("ab", 20), nil)
	setKV(t, st, fixRecordKey(pr.ID, "fix_seen"), ledger)
	c := callsData(t, l).Cards[-pr.ID].Question
	if c == nil || len(c.Questions) != 1 || c.Questions[0].Detail == nil {
		t.Fatalf("the card: %+v, want the call in parts", c)
	}
	want := []tui.CardOption{{Label: d.Options[0].Title, Send: d.Options[0].Reply()}, {Label: d.Options[1].Title, Send: d.Options[1].Reply()}}
	if got := c.Questions[0].Options; !slices.Equal(got[:2], want) || !slices.Equal(got[2:], ownOptions) {
		t.Errorf("the options %+v, want each title replying its title and its effect, then yours", got)
	}
}
