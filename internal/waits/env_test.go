package waits

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// behind is an env that holds an older commit of the PR, one commit
// behind, its newest successful deployment holding it.
func behind() EnvFacts {
	return EnvFacts{State: StateOutdated, Holds: "1e882b6aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Behind: 1, Live: true, AfterRead: true,
		After: []string{"app/x.rb", "spec/x_spec.rb"}, AfterN: 2}
}

// Every env that is behind says why, whatever magnum's own deploy did and
// however the last deploy of the head ended, and with no record at all:
// EnvReason never answers "" for one, and its words are never empty.
func TestEveryBehindEnvSaysWhy(t *testing.T) {
	var cases []EnvFacts
	for _, auto := range []string{"", AutoDeploys, AutoLeft, AutoWaits, AutoOff, AutoHeld, AutoRetry, AutoFirst, AutoMasterCI, "a future code"} {
		for _, last := range []string{"", LastDone, LastUnconfirmed, LastFailed, LastCancelled, LastRunnerLost, LastResolverGaveUp, LastNeedsYou} {
			f := behind()
			f.Auto, f.AutoWhy, f.LastClass = auto, "", last
			cases = append(cases, f)
			f.AutoWhy, f.LastWhy = "its base is alice's branch six (#6), not yours", "ci.yml failed on the merge (failure)"
			cases = append(cases, f)
		}
	}
	none := EnvFacts{State: StateNone}
	cases = append(cases, none, EnvFacts{State: StateOutdated}, EnvFacts{State: StatePushed, Detail: "not_confirmed"})
	for _, f := range cases {
		why, words := EnvReason(f)
		if why == "" || strings.TrimSpace(words) == "" {
			t.Errorf("%s auto %q (%q) last %q: reason %q %q", f.State, f.Auto, f.AutoWhy, f.LastClass, why, words)
		}
	}
}

// The migrations an env lacks are the PR's own only when the PR changes
// them: a migration the default branch brought (merged into the PR's
// branch) that the env has not run says the env lacks the default
// branch's migrations, never that the head adds one.
func TestMasterMigrationsAreNotThePRsOwn(t *testing.T) {
	const own, master = "db/migrate/20261202000000_add_y.rb", "db/migrate/20261130000000_add_x.rb"
	f := behind()
	f.Auto, f.AutoWhy, f.AutoMigrations = AutoLeft, "its merge adds 1 migration: "+master, []string{master}
	f.PROwnMigrations, f.OwnRead = []string{own}, true
	if why, words := EnvReason(f); why != WhyLacksMaster || !strings.Contains(words, master) {
		t.Errorf("a master migration: %s %q, want %s naming it", why, words, WhyLacksMaster)
	}
	f.AutoMigrations = []string{master, own}
	if why, words := EnvReason(f); why != WhyNewMigration || !strings.Contains(words, own) || strings.Contains(words, master) {
		t.Errorf("the PR's own migration beside a master one: %s %q, want %s naming the PR's alone", why, words, WhyNewMigration)
	}
	f.AutoMigrations, f.AfterMigrations = nil, []string{master}
	if why, _ := EnvReason(f); why != WhyLacksMaster {
		t.Errorf("a master migration among the paths after the held commit: %s, want %s", why, WhyLacksMaster)
	}
}

// A deploy of the head that runs hides every reason: the cell reads
// deploying, with no "pushed after the deploy" why, whatever the env still
// holds and whatever the record says of magnum's own deploy.
func TestADeployOfTheHeadHidesTheReason(t *testing.T) {
	for _, auto := range []string{"", AutoDeploys, AutoLeft, AutoWaits, AutoOff} {
		f := behind()
		f.Auto, f.AutoWhy, f.HeadDeploying = auto, "its merge adds 1 migration: db/migrate/a.rb", true
		f.AutoMigrations = []string{"db/migrate/a.rb"}
		if why, words := EnvReason(f); why != "" || words != "" {
			t.Errorf("auto %q: %s %q, want no reason", auto, why, words)
		}
		if got := EnvWord(f, true); got != "deploying" {
			t.Errorf("auto %q: word %q, want deploying", auto, got)
		}
		if line := EnvLine("staging-a", f, time.Now()); strings.Contains(line, "not caught up") || strings.Contains(line, "after its deploy") {
			t.Errorf("auto %q: line %q", auto, line)
		}
	}
}

// A stale record (or one of an older head) reads unknown with its stored
// why, never the old words or an old behind.
func TestAStaleEnvReadsUnknownWithItsWhy(t *testing.T) {
	f := behind()
	f.Stale, f.Why = true, "the head moved since the last read"
	if got := EnvWord(f, true); got != "unknown" {
		t.Errorf("word %q, want unknown", got)
	}
	if got := EnvWord(f, false); got != "?" {
		t.Errorf("short word %q, want ?", got)
	}
	line := EnvLine("staging-a", f, time.Now())
	if line != "staging-a: unknown · the head moved since the last read" {
		t.Errorf("line %q", line)
	}
	if why, words := EnvReason(f); why != "" || words != "" {
		t.Errorf("reason %s %q, want none: unknown says its own why", why, words)
	}
}

// The card's line says what the env holds, what the head changed since,
// the migrations that ran there, who put it there and when, and why it is
// not current. The paths are the head's changes after the held commit,
// never files the env holds (the operator's reword of the mock,
// 2026-12-03: "holds 1e882b6 (a.rb, b_spec.rb)" read as if the env held
// them).
func TestTheCardLineSaysWhatTheEnvHolds(t *testing.T) {
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.Local)
	f := behind()
	f.PushedAt, f.By, f.Ran, f.Auto = time.Date(2026, 12, 3, 13, 22, 0, 0, time.Local), "you", 2, AutoOff
	f.DeployedAt = time.Date(2026, 12, 3, 14, 5, 0, 0, time.Local)
	want := "staging-a: 1 behind · holds 1e882b6; the head since changes app/x.rb and spec/x_spec.rb · both migrations ran here · pushed 13:22 by you · live in the deploy of 14:05 · not caught up: automatic deploys are off"
	if got := EnvLine("staging-a", f, now); got != want {
		t.Errorf("line\n %q\nwant\n %q", got, want)
	}
	f.After, f.AfterN = []string{"app/a.rb", "app/b.rb", "app/c.rb"}, 7
	f.PushedAt = f.PushedAt.AddDate(0, 0, -1)
	if got := EnvLine("staging-a", f, now); !strings.Contains(got, "holds 1e882b6; the head since changes app/a.rb, app/b.rb, app/c.rb and 4 more ·") || !strings.Contains(got, "pushed Dec 2 13:22 by you") {
		t.Errorf("line %q: want three paths and 4 more, the day before's clock", got)
	}
	for _, c := range []struct {
		after []string
		n     int
		want  string
	}{
		{[]string{"app/a.rb"}, 1, "holds 1e882b6; the head since changes app/a.rb"},
		{[]string{"app/a.rb", "app/b.rb", "app/c.rb"}, 3, "holds 1e882b6; the head since changes app/a.rb, app/b.rb and app/c.rb"},
		{[]string{"app/a.rb", "app/b.rb", "app/c.rb"}, 4, "holds 1e882b6; the head since changes app/a.rb, app/b.rb, app/c.rb and 1 more"},
		{nil, 0, "holds 1e882b6"},
	} {
		g := behind()
		g.After, g.AfterN, g.AfterRead = c.after, c.n, true
		if got := EnvParts(g, now); len(got) == 0 || got[0] != c.want {
			t.Errorf("%d paths: parts %q, want first %q", c.n, got, c.want)
		}
	}
	unread := behind()
	unread.AfterRead = false
	if got := EnvParts(unread, now); len(got) == 0 || got[0] != "holds 1e882b6" {
		t.Errorf("an unread diff: parts %q, want the held commit alone", got)
	}
	live := EnvFacts{State: StateLatest, Holds: "a1a1a1a1a1", Live: true, DeployedAt: now.Add(-time.Hour), By: "magnum", PushedAt: now.Add(-70 * time.Minute)}
	if got := EnvLine("staging-b", live, now); got != "staging-b: live · holds a1a1a1a · pushed 13:50 by magnum · in the deploy of 14:00" {
		t.Errorf("live line %q", got)
	}
	if got := EnvLine("staging-b", EnvFacts{State: StateNone}, now); !strings.HasPrefix(got, "staging-b: never deployed · magnum has not decided") {
		t.Errorf("none line %q", got)
	}
}

// A card too narrow for the head's changes by their whole paths names them
// by base name (EnvPartsShort), but a base name two of them share stays
// whole, and nothing else in the line changes: the migrations a reason
// names keep their paths.
func TestANarrowCardNamesTheHeadsChangesByBaseName(t *testing.T) {
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.Local)
	f := behind()
	f.After, f.AfterN = []string{"app/mailers/reminder_mailer.rb", "spec/mailers/reminder_mailer_spec.rb"}, 2
	f.Auto, f.AutoWhy, f.AutoMigrations = AutoLeft, "", []string{"db/migrate/20261130000000_add_x.rb"}
	short, full := EnvPartsShort(f, now), EnvParts(f, now)
	if short[0] != "holds 1e882b6; the head since changes reminder_mailer.rb and reminder_mailer_spec.rb" {
		t.Errorf("short parts %q", short)
	}
	if full[0] != "holds 1e882b6; the head since changes app/mailers/reminder_mailer.rb and spec/mailers/reminder_mailer_spec.rb" {
		t.Errorf("full parts %q", full)
	}
	if !slices.Equal(short[1:], full[1:]) || !strings.Contains(short[len(short)-1], "db/migrate/20261130000000_add_x.rb") {
		t.Errorf("the rest differs or lost the migration's path:\n %q\n %q", short, full)
	}
	f.After, f.AfterN = []string{"app/models/campaign.rb", "app/serializers/campaign.rb", "app/x.rb"}, 5
	if got := EnvPartsShort(f, now)[0]; got != "holds 1e882b6; the head since changes app/models/campaign.rb, app/serializers/campaign.rb, x.rb and 2 more" {
		t.Errorf("a shared base name: %q", got)
	}
}

// The resolver's end words are said once: the reason's own words, then
// what staging said after its prefix.
func TestTheResolversWordsAreSaidOnce(t *testing.T) {
	f := behind()
	f.LastClass, f.LastWhy = LastResolverGaveUp, ResolverGaveUp+" had its 2 tries: app/models/x.rb"
	if _, w := EnvReason(f); w != "the resolver gave up on the merge's conflict: had its 2 tries: app/models/x.rb" {
		t.Errorf("words %q", w)
	}
}

// Every reason has its words, and no two reasons share them.
func TestTheWordsAreFixed(t *testing.T) {
	seen := map[string]EnvWhy{}
	for _, why := range allWhys {
		w := envWords[why]
		if strings.TrimSpace(w) == "" {
			t.Errorf("%s has no words", why)
		}
		if other, ok := seen[w]; ok {
			t.Errorf("%s and %s share %q", why, other, w)
		}
		seen[w] = why
	}
	if len(envWords) != len(allWhys) {
		t.Errorf("%d words for %d reasons", len(envWords), len(allWhys))
	}
}

// The cell's word fits the widths the painter allows: at most 19 columns
// wide, 7 short.
func TestTheCellWordsFitTheirWidths(t *testing.T) {
	for _, f := range []EnvFacts{
		{State: StateLatest, Live: true}, {State: StatePushed, Detail: "ci_running"}, {State: StatePushed, Detail: "ci_failed_ours"},
		{State: StatePushed, Detail: "ci_failed_not_ours"}, {State: StatePushed, Detail: "ci_runner_lost"}, {State: StatePushed, Detail: "not_confirmed"},
		{State: StateOutdated, Behind: 120}, {State: StateNone}, {State: StateUnknown}, {State: StateOutdated, HeadDeploying: true},
	} {
		if w := EnvWord(f, true); len([]rune(w)) > 19 || w == "" {
			t.Errorf("%s/%s wide %q", f.State, f.Detail, w)
		}
		if w := EnvWord(f, false); len([]rune(w)) > 7 || w == "" {
			t.Errorf("%s/%s short %q", f.State, f.Detail, w)
		}
	}
}

// Who pushed the commit an env holds is said with the push's own time, the
// merge's (PushedAt), and the env's newest successful deployment that holds
// it apart, with no name: the deploy of 14:05 may be another PR's, which
// still holds yours (the review's F5: the card said "deployed 14:05 by
// you" for alice's deploy). The end of the deploy that pushed it (ByAt) is
// not the push: when your own deploy is the env's newest, the push of 13:00
// comes before the deploy of 13:09 it is live in, never "pushed 13:15"
// after it (the re-review's R3). No push time says who alone; a push
// nobody is named for says no name.
func TestWhoPushedIsNotPairedWithTheEnvsNewestDeployment(t *testing.T) {
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.Local)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 3, h, m, 0, 0, time.Local) }
	f := behind()
	f.By, f.PushedAt, f.ByAt, f.DeployedAt = "you", at(13, 22), at(13, 40), at(14, 5)
	parts := EnvParts(f, now)
	if !slices.Contains(parts, "pushed 13:22 by you") || !slices.Contains(parts, "live in the deploy of 14:05") {
		t.Errorf("parts %q: want who pushed at 13:22 and the deploy of 14:05 apart", parts)
	}
	for _, p := range parts {
		if strings.Contains(p, "14:05") && strings.Contains(p, "you") {
			t.Errorf("part %q pairs the env's newest deployment with who pushed the PR's commit", p)
		}
	}
	f.PushedAt, f.DeployedAt, f.ByAt = at(13, 0), at(13, 9), at(13, 15) // your own deploy is the env's newest
	if parts := EnvParts(f, now); !slices.Contains(parts, "pushed 13:00 by you") || !slices.Contains(parts, "live in the deploy of 13:09") ||
		slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(p, "13:15") }) {
		t.Errorf("your own deploy the newest: parts %q, want the push of 13:00 and the deploy of 13:09, not the deploy's end", parts)
	}
	f.PushedAt = time.Time{}
	if parts := EnvParts(f, now); !slices.Contains(parts, "pushed by you") {
		t.Errorf("no push time: parts %q, want who alone", parts)
	}
	f.By, f.ByAt, f.PushedAt, f.Live = "", time.Time{}, at(13, 20), false
	if parts := EnvParts(f, now); !slices.Contains(parts, "pushed 13:20") || slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(p, "deploy of") }) {
		t.Errorf("no one named, not live: parts %q, want the push alone", parts)
	}
}

// The class of the last deploy of the head speaks only where the read has
// no live detail of its own (the review's F3): a lost runner only over a
// failed CI the read does not lay on the PR, an unconfirmed deploy only
// over Jenkins's wait or no confirmation. A re-run after a lost runner
// reads as its CI does (deploying), never red for the whole re-run; an env
// that does not hold the head takes the class as it is.
func TestALastClassSpeaksOnlyOverAReadWithoutALiveDetail(t *testing.T) {
	pushed := func(detail, last string) EnvFacts {
		return EnvFacts{State: StatePushed, Detail: detail, Holds: "a1b2c3d", LastClass: last}
	}
	behindLost := behind()
	behindLost.LastClass = LastRunnerLost
	for _, c := range []struct {
		name string
		f    EnvFacts
		kind EnvKind
		why  EnvWhy
	}{
		{"a re-run after a lost runner", pushed(DetailCIRunning, LastRunnerLost), KindDeploying, ""},
		{"Jenkins waits after a lost runner", pushed(DetailWaitingJenkins, LastRunnerLost), KindDeploying, ""},
		{"a lost runner over a CI failure on the env", pushed(DetailCIFailedNotOurs, LastRunnerLost), KindEnvCIFailed, WhyRunnerLost},
		{"a lost runner under a CI failure on the PR", pushed(DetailCIFailedOurs, LastRunnerLost), KindPRCIFailed, WhyPRCIFailed},
		{"CI runs again after an unconfirmed deploy", pushed(DetailCIRunning, LastUnconfirmed), KindDeploying, ""},
		{"Jenkins waits after an unconfirmed deploy", pushed(DetailWaitingJenkins, LastUnconfirmed), KindUnconfirmed, WhyUnconfirmed},
		{"no confirmation after a failed deploy", pushed(DetailNotConfirmed, LastFailed), KindUnconfirmed, WhyUnconfirmed},
		{"a pushed read of an older build, no detail", pushed("", LastRunnerLost), KindEnvCIFailed, WhyRunnerLost},
		{"an env behind after a lost runner", behindLost, KindBehind, WhyRunnerLost},
	} {
		if got := KindOf(c.f); got != c.kind {
			t.Errorf("%s: kind %s, want %s", c.name, got, c.kind)
		}
		if why, _ := EnvReason(c.f); why != c.why {
			t.Errorf("%s: reason %s, want %s", c.name, why, c.why)
		}
	}
}

// A deploy of the head that runs reads deploying before anything a record
// of an older head, or no record, could say (the review's F4: you push and
// press E at once, and the cell said unknown while the row said
// deploying). The line says the record's why alone, nothing of the old
// head.
func TestADeployOfTheHeadReadsDeployingOverAnOlderHeadsRecord(t *testing.T) {
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.Local)
	f := behind()
	f.Stale, f.Why, f.HeadDeploying, f.By, f.ByAt = true, "the head moved since the last read", true, "you", now.Add(-time.Hour)
	if got := EnvWord(f, true); got != "deploying" {
		t.Errorf("word %q, want deploying", got)
	}
	if got := EnvParts(f, now); !slices.Equal(got, []string{"the head moved since the last read"}) {
		t.Errorf("parts %q, want the record's why alone", got)
	}
	if got := EnvWord(EnvFacts{State: StateUnknown, Why: "not read yet", HeadDeploying: true}, false); got != "deploy" {
		t.Errorf("an unknown env with a deploy of the head: short word %q, want deploy", got)
	}
}

// A deploy of the head that ended without the env says how it ended: it
// failed, it was cancelled, or it stopped for you (the review's F10: a
// cancelled deploy read "a deploy of the head failed").
func TestHowTheLastDeployEndedIsSaid(t *testing.T) {
	for _, c := range []struct {
		last  string
		why   EnvWhy
		words string
	}{
		{LastFailed, WhyTriedOnce, "a deploy of the head failed: ci.yml failed"},
		{LastCancelled, WhyCancelled, "a deploy of the head was cancelled: ci.yml failed"},
		{LastNeedsYou, WhyNeedsYou, "a deploy of the head stopped for you: ci.yml failed"},
	} {
		f := behind()
		f.Auto, f.LastClass, f.LastWhy = AutoLeft, c.last, "ci.yml failed"
		if why, words := EnvReason(f); why != c.why || words != c.words {
			t.Errorf("%s: %s %q, want %s %q", c.last, why, words, c.why, c.words)
		}
	}
}

// The reasons' order, one row per adjacent pair of reasons that one
// record can hold together (spec 5.3, the review's F11): with both, the
// first in EnvReason's order wins, and without the winner's fact the other
// is said. Pairs whose facts share one field cannot meet, so they have no
// row: the CI reasons among themselves (one Detail, or a LastClass the
// read's detail overrules), off, held, the default branch's CI, waits and
// retry (one Auto), failed, cancelled and stopped for you (one LastClass),
// not the first target, a base not yours, left and magnum deploys it (one
// Auto), and not decided (no Auto at all). Off before the migrations is no
// pair either: the migrations are said only of an env magnum left to you.
func TestTheReasonsComeInTheirOrder(t *testing.T) {
	const mig = "db/migrate/20261202000000_add_y.rb"
	migLeft := func(f *EnvFacts) {
		f.Auto, f.AutoWhy, f.AutoMigrations, f.PROwnMigrations, f.OwnRead = AutoLeft, "its merge adds 1 migration: "+mig, []string{mig}, []string{mig}, true
	}
	auto := func(code, why string) func(f *EnvFacts) { return func(f *EnvFacts) { f.Auto, f.AutoWhy = code, why } }
	last := func(class string) func(f *EnvFacts) {
		return func(f *EnvFacts) { f.LastClass, f.LastWhy = class, "ci.yml failed on the merge (failure)" }
	}
	pushed := func(detail string) func(f *EnvFacts) {
		return func(f *EnvFacts) { f.State, f.Detail, f.Behind = StatePushed, detail, 0 }
	}
	outdated := func(f *EnvFacts) { f.State, f.Detail, f.Behind = StateOutdated, "", 1 }
	noLast := func(f *EnvFacts) { f.LastClass, f.LastWhy = "", "" }
	for _, c := range []struct {
		winner, loser EnvWhy
		facts         []func(f *EnvFacts)
		drop          func(f *EnvFacts) // takes the winner's fact away
	}{
		{WhyRunnerLost, WhyNewMigration, []func(*EnvFacts){migLeft, last(LastRunnerLost)}, noLast},
		{WhyResolverGaveUp, WhyNewMigration, []func(*EnvFacts){migLeft, last(LastResolverGaveUp)}, noLast},
		{WhyEnvCIFailed, WhyNewMigration, []func(*EnvFacts){migLeft, pushed(DetailCIFailedNotOurs)}, outdated},
		{WhyPRCIFailed, WhyNewMigration, []func(*EnvFacts){migLeft, pushed(DetailCIFailedOurs)}, outdated},
		{WhyUnconfirmed, WhyNewMigration, []func(*EnvFacts){migLeft, pushed(DetailNotConfirmed)}, outdated},
		// a CI fact over each of magnum's own deploy states, which can meet
		// it (the migration reasons between them need the env left to you)
		{WhyUnconfirmed, WhyAutoOff, []func(*EnvFacts){auto(AutoOff, ""), pushed(DetailNotConfirmed)}, outdated},
		{WhyRunnerLost, WhyHeld, []func(*EnvFacts){auto(AutoHeld, "a restart drain"), last(LastRunnerLost)}, noLast},
		{WhyPRCIFailed, WhyMasterCI, []func(*EnvFacts){auto(AutoMasterCI, "CI runs on 9f8e7d6"), pushed(DetailCIFailedOurs)}, outdated},
		{WhyResolverGaveUp, WhyWaits, []func(*EnvFacts){auto(AutoWaits, "it is a draft"), last(LastResolverGaveUp)}, noLast},
		{WhyEnvCIFailed, WhyRetry, []func(*EnvFacts){auto(AutoRetry, RetryWords(1, 4, "14:20", "exit 1")), pushed(DetailCIFailedNotOurs)}, outdated},
		{WhyNewMigration, WhyLacksMaster, []func(*EnvFacts){migLeft, func(f *EnvFacts) {
			f.AutoMigrations = []string{"db/migrate/20261130000000_add_x.rb", mig}
		}}, func(f *EnvFacts) { f.PROwnMigrations = []string{"db/migrate/20261203000000_other.rb"} }},
		{WhyAutoOff, WhyTriedOnce, []func(*EnvFacts){auto(AutoOff, ""), last(LastFailed)}, auto("", "")},
		{WhyHeld, WhyTriedOnce, []func(*EnvFacts){auto(AutoHeld, "a restart drain"), last(LastFailed)}, auto("", "")},
		{WhyMasterCI, WhyTriedOnce, []func(*EnvFacts){auto(AutoMasterCI, "CI runs on 9f8e7d6"), last(LastFailed)}, auto("", "")},
		{WhyWaits, WhyTriedOnce, []func(*EnvFacts){auto(AutoWaits, "it is a draft"), last(LastFailed)}, auto("", "")},
		{WhyRetry, WhyTriedOnce, []func(*EnvFacts){auto(AutoRetry, RetryWords(1, 4, "14:20", "exit 1")), last(LastFailed)}, auto("", "")},
		{WhyNeedsYou, WhyNotTarget, []func(*EnvFacts){auto(AutoFirst, "staging-a"), last(LastNeedsYou)}, noLast},
		{WhyCancelled, WhyBaseNotYours, []func(*EnvFacts){auto(AutoLeft, LeftForBase+" is alice's branch six (#6), not yours"), last(LastCancelled)}, noLast},
		{WhyTriedOnce, WhyLeft, []func(*EnvFacts){auto(AutoLeft, "its merge changes .github/workflows"), last(LastFailed)}, noLast},
		{WhyTriedOnce, WhyPushedAfter, []func(*EnvFacts){auto(AutoDeploys, ""), last(LastFailed)}, noLast},
		{WhyTriedOnce, WhyNotTarget, []func(*EnvFacts){func(f *EnvFacts) { f.State, f.Holds, f.Behind, f.OnAnother = StateNone, "", 0, true }, last(LastFailed)}, noLast},
	} {
		f := behind()
		for _, set := range c.facts {
			set(&f)
		}
		if why, _ := EnvReason(f); why != c.winner {
			t.Errorf("%s over %s: %s", c.winner, c.loser, why)
		}
		c.drop(&f)
		if why, _ := EnvReason(f); why != c.loser {
			t.Errorf("%s over %s, without the first: %s (the row does not hold both)", c.winner, c.loser, why)
		}
	}
}

// The PR's own migrations, not read, say nothing of whose a migration is:
// one the plan's merge brings is the head's (your word is needed either
// way), never the default branch's on the strength of a list that was not
// read (the review's F11: a mutant that took unread files as read called a
// migration of the PR's the default branch's).
func TestUnreadOwnMigrationsAreTheHeads(t *testing.T) {
	const master = "db/migrate/20261130000000_add_x.rb"
	f := behind()
	f.Auto, f.AutoWhy, f.AutoMigrations, f.PROwnMigrations, f.OwnRead = AutoLeft, "its merge adds 1 migration: "+master, []string{master}, nil, false
	if why, words := EnvReason(f); why != WhyNewMigration || !strings.Contains(words, master) {
		t.Errorf("unread: %s %q, want %s naming it", why, words, WhyNewMigration)
	}
	f.OwnRead = true
	if why, _ := EnvReason(f); why != WhyLacksMaster {
		t.Errorf("read, none of the PR's own: %s, want %s", why, WhyLacksMaster)
	}
}

// A retry of magnum's own deploy says that magnum tries again, when, and
// which try of how many, the count of failures once (the review's F6 and
// F9: the board said "magnum's own deploy failed once: try 2 failed"). The
// board's words for the codes this part added are the factory's: the same
// table (AutoWords).
func TestARetrySaysItsTryOnce(t *testing.T) {
	for _, c := range []struct {
		fails int
		want  string
	}{
		{1, "magnum's deploy failed once; it tries again at 14:20 (try 2 of 4): ci.yml failed on the merge (failure)"},
		{2, "magnum's deploy failed twice; it tries again at 14:20 (try 3 of 4): ci.yml failed on the merge (failure)"},
		{3, "magnum's deploy failed 3 times; it tries again at 14:20 (try 4 of 4): ci.yml failed on the merge (failure)"},
	} {
		w := RetryWords(c.fails, 4, "14:20", "ci.yml failed on the merge (failure)")
		if w != c.want {
			t.Errorf("%d fails: %q, want %q", c.fails, w, c.want)
		}
		f := behind()
		f.Auto, f.AutoWhy = AutoRetry, w
		if why, words := EnvReason(f); why != WhyRetry || words != w {
			t.Errorf("%d fails: reason %s %q, want %s %q", c.fails, why, words, WhyRetry, w)
		}
		if got := RetryShort(w); got != strings.TrimSuffix(c.want, ": ci.yml failed on the merge (failure)") {
			t.Errorf("%d fails: short %q", c.fails, got)
		}
	}
	old := behind()
	old.Auto, old.AutoWhy = AutoRetry, "try 1 failed: exit 1; magnum tries again at 14:20" // an older build's words
	if _, words := EnvReason(old); words != "magnum's deploy failed, and it tries again: try 1 failed: exit 1; magnum tries again at 14:20" {
		t.Errorf("an older build's retry: %q", words)
	}
	for _, code := range []string{AutoOff, AutoHeld, AutoRetry, AutoFirst, AutoMasterCI} {
		f := behind()
		f.Auto, f.AutoWhy = code, "staging-a"
		if code == AutoRetry {
			f.AutoWhy = RetryWords(1, 4, "14:20", "exit 1")
		}
		if _, words := EnvReason(f); AutoWords(code, f.AutoWhy) != words || words == "" {
			t.Errorf("%s: the board's %q, the factory's %q", code, AutoWords(code, f.AutoWhy), words)
		}
	}
	for _, code := range []string{"", AutoDeploys, AutoWaits, AutoLeft, "a future code"} {
		if got := AutoWords(code, "why"); got != "" {
			t.Errorf("%q: %q, want none (the board keeps its own words)", code, got)
		}
	}
}

// A stale read's age is drawn at paint time from the read time the record
// keeps (the review's F12), so it grows with the screen's clock between
// the daemon's writes; a record of an older build, with no read time,
// keeps the words the daemon wrote, and a why that is not a stale read is
// said as it is.
func TestAStaleReadsAgeIsDrawnAtPaintTime(t *testing.T) {
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.Local)
	f := EnvFacts{State: StateUnknown, Why: StaleWords(12 * time.Minute), ReadAt: now.Add(-12 * time.Minute)}
	if got := EnvParts(f, now.Add(30*time.Minute)); !slices.Equal(got, []string{"stale: the last good read is 42m0s old"}) {
		t.Errorf("parts %q, want the age at the paint's clock", got)
	}
	f.ReadAt = time.Time{}
	if got := EnvParts(f, now.Add(30*time.Minute)); !slices.Equal(got, []string{"stale: the last good read is 12m0s old"}) {
		t.Errorf("no read time: parts %q, want the stored words", got)
	}
	g := EnvFacts{State: StateUnknown, Why: "the head moved since the last read", ReadAt: now.Add(-time.Hour)}
	if got := EnvParts(g, now); !slices.Equal(got, []string{"the head moved since the last read"}) {
		t.Errorf("another why: parts %q", got)
	}
	if got := ShownWhy(f.Why, now.Add(-time.Hour), now); got != "stale: the last good read is 1h0m0s old" {
		t.Errorf("ShownWhy %q", got)
	}
}

// The name comes from the PR's last deploy that pushed the env's commit
// (matched by the head), the time from the merge that brought the commit in
// (PushedAt). A deploy cannot have made a merge newer than its own end
// (ByAt): when the env got the commit back by a push outside magnum, at
// 15:00 after a deploy that ended at 13:15, the words say the push alone,
// never your name with another's push (the re-review's P3-2). A deploy that
// ended with the merge, or after it, or whose end is not known, keeps the
// name.
func TestWhoPushedIsNotNamedForAPushNewerThanTheDeploy(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.Local)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 3, h, m, 0, 0, time.Local) }
	for _, c := range []struct {
		name         string
		pushed, byAt time.Time
		want         string
	}{
		{"the deploy ended before the merge", at(15, 0), at(13, 15), "pushed 15:00"},
		{"the deploy ended with the merge", at(13, 22), at(13, 22), "pushed 13:22 by you"},
		{"the deploy ended after the merge", at(13, 22), at(13, 40), "pushed 13:22 by you"},
		{"the deploy's end is not known", at(13, 22), time.Time{}, "pushed 13:22 by you"},
		{"the merge's time is not known", time.Time{}, at(13, 15), "pushed by you"},
	} {
		f := behind()
		f.By, f.PushedAt, f.ByAt = "you", c.pushed, c.byAt
		if parts := EnvParts(f, now); !slices.Contains(parts, c.want) || slices.ContainsFunc(parts, func(p string) bool {
			return strings.HasPrefix(p, "pushed") && p != c.want
		}) {
			t.Errorf("%s: parts %q, want %q", c.name, parts, c.want)
		}
	}
}
