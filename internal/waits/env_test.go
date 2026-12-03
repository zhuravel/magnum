package waits

import (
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

// The card's line says what the env holds, what came after it, who put it
// there and when, the migrations that ran, and why it is not current.
func TestTheCardLineSaysWhatTheEnvHolds(t *testing.T) {
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.Local)
	f := behind()
	f.DeployedAt, f.By, f.Ran, f.Auto = time.Date(2026, 12, 3, 13, 22, 0, 0, time.Local), "you", 2, AutoOff
	want := "staging-a: 1 behind · holds 1e882b6 (app/x.rb, spec/x_spec.rb) · deployed 13:22 by you · both migrations ran here · not caught up: automatic deploys are off"
	if got := EnvLine("staging-a", f, now); got != want {
		t.Errorf("line\n %q\nwant\n %q", got, want)
	}
	f.After, f.AfterN = []string{"app/a.rb", "app/b.rb", "app/c.rb"}, 7
	f.DeployedAt = f.DeployedAt.AddDate(0, 0, -1)
	if got := EnvLine("staging-a", f, now); !strings.Contains(got, "(app/a.rb, app/b.rb, app/c.rb, +4)") || !strings.Contains(got, "deployed Dec 2 13:22 by you") {
		t.Errorf("line %q: want three paths and +4, the day before's clock", got)
	}
	live := EnvFacts{State: StateLatest, Holds: "a1a1a1a1a1", Live: true, DeployedAt: now.Add(-time.Hour), By: "magnum"}
	if got := EnvLine("staging-b", live, now); got != "staging-b: live · holds a1a1a1a · deployed 14:00 by magnum" {
		t.Errorf("live line %q", got)
	}
	if got := EnvLine("staging-b", EnvFacts{State: StateNone}, now); !strings.HasPrefix(got, "staging-b: never deployed · magnum has not decided") {
		t.Errorf("none line %q", got)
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
