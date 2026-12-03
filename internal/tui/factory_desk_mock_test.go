package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/waits"
)

// The desk's staging cells (Part A of slice 1): home's rows and a task's
// card drawn from the review daemon's facts of each env, in internal/waits'
// words. The fixture is fixtureHome's rows with your own PRs of
// fixtureYours, each PR on two envs (staging-a, staging-b) in every kind a
// cell draws: behind with a reason, deploying, pushed and unconfirmed, CI
// that lost its runner, CI that failed on the PR or on the env, live, never
// deployed, unknown. The card under the cursor, and a card with one env per
// reason, say each env's line.

// deskSHA is an older commit of the PR an env holds; deskHead its head.
const (
	deskSHA  = "1e882b6aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	deskHead = "a1b2c3dbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	deskMig  = "db/migrate/20261202000000_add_reminder_sent_at.rb"
	deskMain = "db/migrate/20261130000000_add_campaign_archived.rb"
)

// deskBehind is an env one commit behind the head, live there, what came
// after it read, pushed by you an hour before the frame's clock, with edit
// applied (its reason).
func deskBehind(edit func(f *waits.EnvFacts)) *waits.EnvFacts {
	f := &waits.EnvFacts{State: waits.StateOutdated, Holds: deskSHA, Behind: 1, Live: true, AfterRead: true,
		After: []string{"app/mailers/reminder_mailer.rb", "spec/mailers/reminder_mailer_spec.rb"}, AfterN: 2,
		DeployedAt: factoryNow.Add(-time.Hour), PushedAt: factoryNow.Add(-70 * time.Minute), By: "you", ByAt: factoryNow.Add(-70 * time.Minute)}
	if edit != nil {
		edit(f)
	}
	return f
}

// deskKinds are an env's facts in each kind a cell draws but behind.
func deskKinds() map[string]*waits.EnvFacts {
	pushed := func(detail, last string) *waits.EnvFacts {
		return &waits.EnvFacts{State: waits.StatePushed, Detail: detail, Holds: deskHead, PushedAt: factoryNow.Add(-25 * time.Minute), By: "magnum",
			ByAt: factoryNow.Add(-25 * time.Minute), LastClass: last}
	}
	return map[string]*waits.EnvFacts{
		"live": {State: waits.StateLatest, Holds: deskHead, Live: true, DeployedAt: factoryNow.Add(-2 * time.Hour),
			PushedAt: factoryNow.Add(-130 * time.Minute), By: "magnum", ByAt: factoryNow.Add(-130 * time.Minute)},
		"deploying":   deskBehind(func(f *waits.EnvFacts) { f.HeadDeploying, f.Auto = true, waits.AutoDeploys }),
		"unconfirmed": pushed(waits.DetailWaitingJenkins, waits.LastUnconfirmed),
		"runner lost": pushed(waits.DetailCIRunnerLost, ""),
		"PR CI":       pushed(waits.DetailCIFailedOurs, ""),
		"env CI":      pushed(waits.DetailCIFailedNotOurs, ""),
		"never":       {State: waits.StateNone, Auto: waits.AutoFirst, AutoWhy: "staging-a"},
		"unknown":     {State: waits.StateUnknown, Why: "the head moved since the last read"},
	}
}

// deskReasons are an env behind for each reason EnvReason gives, in its
// order, by the reason.
func deskReasons() []*waits.EnvFacts {
	left := func(why string, migs ...string) *waits.EnvFacts {
		return deskBehind(func(f *waits.EnvFacts) {
			f.Auto, f.AutoWhy, f.AutoMigrations, f.PROwnMigrations, f.OwnRead = waits.AutoLeft, why, migs, []string{deskMig}, true
		})
	}
	auto := func(code, why string) *waits.EnvFacts {
		return deskBehind(func(f *waits.EnvFacts) { f.Auto, f.AutoWhy = code, why })
	}
	last := func(class, why string) *waits.EnvFacts {
		return deskBehind(func(f *waits.EnvFacts) { f.Auto, f.LastClass, f.LastWhy = waits.AutoLeft, class, why })
	}
	return []*waits.EnvFacts{
		last(waits.LastRunnerLost, ""),
		last(waits.LastResolverGaveUp, waits.ResolverGaveUp+" had its 2 tries: app/models/campaign.rb"),
		deskKinds()["env CI"],
		deskKinds()["PR CI"],
		deskKinds()["unconfirmed"],
		left("its merge adds 1 migration: "+deskMig, deskMig),
		left("its merge adds 1 migration: "+deskMain, deskMain),
		auto(waits.AutoOff, ""),
		auto(waits.AutoHeld, "a restart drain since 13:40"),
		auto(waits.AutoMasterCI, "the default branch's CI runs on 9f8e7d6"),
		auto(waits.AutoWaits, "CI has not passed at a1b2c3d (2 checks run)"),
		auto(waits.AutoRetry, waits.RetryWords(1, 4, "14:20", "ci.yml failed on the merge (failure)")),
		last(waits.LastFailed, "ci.yml failed on the merge (failure)"),
		last(waits.LastCancelled, ""),
		last(waits.LastNeedsYou, "the resolver asks you about app/models/campaign.rb"),
		{State: waits.StateNone, Auto: waits.AutoFirst, AutoWhy: "staging-a"},
		left("its base is alice's branch six (#6), not yours"),
		left("its merge changes .github/workflows"),
		auto(waits.AutoDeploys, ""),
		deskBehind(nil),
	}
}

// deskCells are the cells of staging-a and staging-b.
func deskCells(a, b *waits.EnvFacts) []StagingCell {
	return []StagingCell{{Name: "staging-a", State: a.State, Facts: a}, {Name: "staging-b", State: b.State, Facts: b}}
}

// fixtureDesk is home with the desk's staging cells, the cursor on
// #4512, behind on staging-a for automatic deploys that are off.
func fixtureDesk() factoryFrame {
	f := fixtureHome()
	for _, r := range fixtureYours().Rows {
		if r.ID < 0 {
			f.Rows = append(f.Rows, r)
		}
	}
	k, why := deskKinds(), deskReasons()
	cells := map[string][]StagingCell{
		"#4512": deskCells(why[7], k["live"]),
		"#4527": deskCells(k["deploying"], why[10]),
		"#4519": deskCells(k["live"], k["live"]),
		"#4602": deskCells(k["unconfirmed"], why[8]),
		"#4603": deskCells(k["runner lost"], why[5]),
		"#4612": deskCells(k["PR CI"], why[6]),
		"#4611": deskCells(k["env CI"], why[1]),
		"#4606": deskCells(k["unknown"], k["never"]),
	}
	for i, r := range f.Rows {
		r.Stagings = nil
		if c, ok := cells[r.GitHub]; ok {
			r.Stagings = c
		}
		r.WaitsOn = slices.Clone(r.WaitsOn)
		for j, w := range r.WaitsOn {
			r.WaitsOn[j].What, r.WaitsOn[j].Short, r.WaitsOn[j].Long = deskEnv(w.What), deskEnv(w.Short), deskEnv(w.Long)
		}
		r.Help, r.HelpShort, r.HelpLong = deskEnv(r.Help), deskEnv(r.HelpShort), deskEnv(r.HelpLong)
		f.Rows[i] = r
	}
	f.Flash = deskEnv(f.Flash)
	f.Hints = slices.Clone(f.Hints)
	for i, h := range f.Hints {
		f.Hints[i].desc = deskEnv(h.desc)
	}
	f.Cursor = 0
	return f
}

// deskEnv is s with the shared fixtures' env names (stagingCells', in
// their order) as the desk's placeholders: staging-a, staging-b and
// staging-c.
func deskEnv(s string) string {
	var pairs []string
	for i, c := range stagingCells("", "", "") {
		pairs = append(pairs, c.Name, fmt.Sprintf("staging-%c", 'a'+i))
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// fixtureDeskCard is #4512's card: its two envs, one a line.
func fixtureDeskCard() TaskCard {
	c := fixturePublishedCard(0)
	c.Key, c.Title, c.PR = "#4512", "Deploy list on campaigns", "#4512"
	c.WaitingFor = "you: reply to alice"
	c.Stagings = fixtureDesk().Rows[0].Stagings
	if f := c.Stagings[0].Facts; f != nil { // the head's two migrations ran at the held commit: its words follow what the head changed
		ran := *f
		ran.Ran = 2
		c.Stagings[0].Facts = &ran
	}
	return c
}

// fixtureDeskReasons is a card with one env per reason, in EnvReason's
// order, and an env in each other kind after them.
func fixtureDeskReasons() TaskCard {
	c := fixtureDeskCard()
	c.Stagings = nil
	for i, f := range deskReasons() {
		c.Stagings = append(c.Stagings, StagingCell{Name: fmt.Sprintf("staging-%c", 'a'+i), State: f.State, Facts: f})
	}
	for _, k := range []string{"live", "deploying", "runner lost", "unknown"} {
		f := deskKinds()[k]
		c.Stagings = append(c.Stagings, StagingCell{Name: "staging-" + strings.ReplaceAll(k, " ", "-"), State: f.State, Facts: f})
	}
	return c
}

// Home's rows say each env's word from its facts, short on a narrow
// screen, with its age from the frame's clock on a wide one; the card
// says one line per env; and nothing is cut past the screen.
func TestFactoryFramesOfTheDesksStagingCells(t *testing.T) {
	for _, w := range []int{100, 140, 200} {
		frame, _ := factoryFrameOf(fixtureDesk(), w, factoryHomeHeight, true, IconsUnicode, factoryNow)
		checkFactoryFrame(t, fmt.Sprintf("desk-stagings-%d.txt", w), ansi.Strip(frame), w)
	}
	ascii, _ := factoryFrameOf(fixtureDesk(), 120, factoryHomeHeight, true, IconsASCII, factoryNow)
	checkFactoryFrame(t, "desk-stagings-120-ascii.txt", ansi.Strip(ascii), 120)
	frame, _ := factoryFrameOf(fixtureDesk(), 140, factoryHomeHeight, true, IconsUnicode, factoryNow)
	checkFactoryFrame(t, "desk-stagings-140-dark.ansi", frame, 140)
	checkCardGolden(t, "task-desk-stagings", drawTask(fixtureDeskCard(), 0))
	checkCardGolden(t, "task-desk-reasons", drawTask(fixtureDeskReasons(), 0))
}

// TestFactoryDeskMock writes the desk's frames for the operator to look
// at, into the directory MAGNUM_DESK_MOCK names (skipped without it):
// home at 200 and 140 columns, 24 lines, the cursor on a row behind, its
// card at 200, and the card of every reason.
func TestFactoryDeskMock(t *testing.T) {
	dir := os.Getenv("MAGNUM_DESK_MOCK")
	if dir == "" {
		t.Skip("MAGNUM_DESK_MOCK names no directory")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, frame string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(ansi.Strip(frame)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range []int{200, 140} {
		frame, _ := factoryFrameOf(fixtureDesk(), w, 24, true, IconsUnicode, factoryNow)
		write(fmt.Sprintf("home-%d.txt", w), frame)
	}
	write("card-200.txt", drawTask(fixtureDeskCard(), 0)(200, 0, true, IconsUnicode))
	write("card-reasons-200.txt", drawTask(fixtureDeskReasons(), 0)(200, 0, true, IconsUnicode))
}
