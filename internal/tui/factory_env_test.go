package tui

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/waits"
)

// envBehind is a cell of staging-a one commit behind the head, live there
// since 13:22 of the card's day, what came after it read, pushed by you,
// with magnum's own deploys off.
func envBehind() StagingCell {
	return StagingCell{Name: "staging-a", State: "outdated", Facts: &waits.EnvFacts{State: waits.StateOutdated,
		Holds: "1e882b6aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Behind: 1, Live: true, AfterRead: true, After: []string{"app/x.rb", "spec/x_spec.rb"}, AfterN: 2,
		DeployedAt: cardAt(13, 22), By: "you", Ran: 2, Auto: waits.AutoOff}}
}

// envNever is a cell of staging-b, where the PR never went: magnum takes a
// PR on no env to the first env alone, and it is on another env.
func envNever() StagingCell {
	return StagingCell{Name: "staging-b", State: "none", Facts: &waits.EnvFacts{State: waits.StateNone, OnAnother: true}}
}

// The task card draws one line per env from the review daemon's facts, as
// internal/waits words it (EnvLine): its word, what it holds and what the
// head changed since, the migrations that ran there, who pushed it and
// when, the env's newest deployment that holds it, and why it is not
// current, on a card wide enough for it. On a narrow card a part that does
// not fit goes under the line, never cut. Before, the card said
// "staging-a: outdated 1m" with no reason.
func TestTheCardDrawsOneLinePerEnvWithItsReason(t *testing.T) {
	c := fixtureStagingCard()
	c.Stagings = []StagingCell{envBehind(), envNever()}
	lines := strings.Split(plainCard(drawTask(c, 0), 240), "\n")
	at := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(strings.Trim(l, "│")), "STAGINGS") })
	if at < 0 || at+1 >= len(lines) {
		t.Fatalf("no STAGINGS lines in %q", lines)
	}
	for i, cell := range c.Stagings {
		want := waits.EnvLine(cell.Name, *cell.Facts, cardTaskNow)
		got := strings.TrimSpace(strings.Trim(lines[at+i], "│"))
		if i == 0 {
			got = strings.TrimSpace(strings.TrimPrefix(got, "STAGINGS"))
		}
		if got != want {
			t.Errorf("line %d\n %q\nwant\n %q", i, got, want)
		}
	}
	if !strings.Contains(lines[at], "not caught up: automatic deploys are off") || !strings.Contains(lines[at+1], "magnum deploys a PR to the first env alone") {
		t.Errorf("the lines do not say why:\n%s\n%s", lines[at], lines[at+1])
	}

	narrow := plainCard(drawTask(c, 0), 100)
	flat := strings.Join(strings.Fields(strings.ReplaceAll(narrow, "│", " ")), " ")
	parts := waits.EnvParts(*envBehind().Facts, cardTaskNow)
	if !strings.Contains(flat, parts[0]) { // too narrow for the whole paths: their base names
		parts = waits.EnvPartsShort(*envBehind().Facts, cardTaskNow)
	}
	for _, part := range parts {
		if !strings.Contains(flat, part) {
			t.Errorf("the narrow card cut %q:\n%s", part, narrow)
		}
	}
	for i, l := range strings.Split(narrow, "\n") {
		if w := ansi.StringWidth(l); w > 100 {
			t.Errorf("line %d is %d cells wide: %q", i, w, l)
		}
	}
}

// The head's changes since the held commit are named by their whole paths
// when the env's line holds them beside its name, and by base name on a
// card too narrow for that, so the line says it on the env's first line
// rather than wrapping it under: the operator's call on the mock,
// 2026-12-03.
func TestTheHeadsChangesAreNamedByBaseNameOnANarrowCard(t *testing.T) {
	c := fixtureStagingCard()
	env := envBehind()
	env.Facts.After = []string{"app/mailers/reminder_mailer.rb", "spec/mailers/reminder_mailer_spec.rb"}
	c.Stagings = []StagingCell{env}
	line := func(width int) string {
		lines := strings.Split(plainCard(drawTask(c, 0), width), "\n")
		at := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(strings.Trim(l, "│")), "STAGINGS") })
		if at < 0 {
			t.Fatalf("no STAGINGS line at %d: %q", width, lines)
		}
		return lines[at]
	}
	const whole = "staging-a: 1 behind · holds 1e882b6; the head since changes app/mailers/reminder_mailer.rb and spec/mailers/reminder_mailer_spec.rb"
	if got := line(200); !strings.Contains(got, whole) {
		t.Errorf("at 200 %q, want the whole paths beside the name", got)
	}
	if got := line(140); !strings.Contains(got, "staging-a: 1 behind · holds 1e882b6; the head since changes reminder_mailer.rb and reminder_mailer_spec.rb") {
		t.Errorf("at 140 %q, want the base names beside the name", got)
	}
}

// A cell's age is drawn from the frame's clock at paint time: the same
// facts at two clocks give two ages, and nothing in the facts holds one. A
// live env's age is since its deployment; one behind has none (when it
// fell behind is not recorded), and neither has an env never deployed.
func TestTheAgeIsDrawnFromThePaintClock(t *testing.T) {
	deployed := factoryNow.Add(-3 * time.Minute)
	live := StagingCell{Name: "staging-a", State: "latest", Facts: &waits.EnvFacts{State: waits.StateLatest, Holds: "a1b2c3d", Live: true,
		DeployedAt: deployed}}
	text := func(now time.Time, c StagingCell) string {
		p := newCardPainter(200, newStyles(true), newGlyphs(IconsUnicode), now)
		var b strings.Builder
		for _, s := range p.stageCell(c, formLong) {
			b.WriteString(s.text)
		}
		return b.String()
	}
	if got := text(factoryNow, live); got != "live 3m" {
		t.Errorf("at the frame's clock: %q, want live 3m", got)
	}
	if got := text(factoryNow.Add(2*time.Hour), live); got != "live 2h" {
		t.Errorf("two hours on: %q, want live 2h", got)
	}
	if got := text(factoryNow, envBehind()); got != "1 behind" {
		t.Errorf("an env behind: %q, want its word alone", got)
	}
	if got := text(factoryNow, envNever()); got != "–" {
		t.Errorf("an env never deployed: %q, want a dash", got)
	}
	short := newCardPainter(100, newStyles(true), newGlyphs(IconsASCII), factoryNow)
	if got := short.stageCell(envNever(), formShort); len(got) != 1 || got[0].text != "-" {
		t.Errorf("ascii, short: %+v, want -", got)
	}
}

// The factory's staging QA of the live head is drawn over the env's facts:
// a cell whose state is a QA state says the QA's word on the row, never
// the env's, and E's chooser lists the env with what its facts hold (the
// cell keeps the facts it came with; before, the chooser said unknown).
func TestAQAOverlayIsDrawnOverTheFacts(t *testing.T) {
	c := StagingCell{Name: "staging-a", State: "qa-fail", Count: "2", Facts: &waits.EnvFacts{State: waits.StateLatest, Holds: "a1b2c3d", Live: true,
		DeployedAt: factoryNow.Add(-time.Hour)}}
	p := newCardPainter(200, newStyles(true), newGlyphs(IconsUnicode), factoryNow)
	var b strings.Builder
	for _, s := range p.stageCell(c, formLong) {
		b.WriteString(s.text)
	}
	if got := b.String(); !strings.HasPrefix(got, "QA ✗ 2") {
		t.Errorf("the row's cell %q, want the QA's word", got)
	}
	if got := stagingInfosOf([]StagingCell{c}); len(got) != 1 || got[0].State != "latest" || got[0].InTip != "a1b2c3d" {
		t.Errorf("the chooser's env %+v, want latest at a1b2c3d, as the facts hold", got)
	}
}

// E's chooser says each env's word from the facts, as the row and the card
// say it ("1 behind", "never deployed", "pushed, unconfirmed", "unknown"),
// and lists each env with the facts' state, the commit it holds and how
// far behind: GO review of the deploy-first fix, where the chooser said
// only "outdated".
func TestTheEChooserSaysTheEnvsWords(t *testing.T) {
	unconfirmed := StagingCell{Name: "staging-c", State: "deploying", Facts: &waits.EnvFacts{State: waits.StatePushed,
		Detail: waits.DetailWaitingJenkins, LastClass: waits.LastUnconfirmed}}
	unknown := StagingCell{Name: "staging-d", State: "unknown", Facts: &waits.EnvFacts{State: waits.StateUnknown, Why: "the head moved since the last read"}}
	cells := []StagingCell{envBehind(), envNever(), unconfirmed, unknown}
	h := testStaged(t, 200, 40)
	h.src.change(func(d *FactoryData) {
		for i, r := range d.Rows {
			if r.Key == "PR-12320" {
				d.Rows[i].Stagings = cells
			}
		}
	})
	h.press("ctrl+r", "g")
	h.selectRow("PR-12320")
	h.press("E")
	mustContain(t, h.view(), "1 [ ] staging-a 1 behind · 2 [ ] staging-b never deployed · 3 [ ] staging-c pushed, unconfirmed · 4 [ ] staging-d unknown")
	got := stagingInfosOf(cells)
	if got[0].State != waits.StateOutdated || got[0].InTip != envBehind().Facts.Holds || got[0].Behind != 1 || got[0].Auto != waits.AutoOff {
		t.Errorf("the chooser's first env %+v, want the facts' state, commit and mark", got[0])
	}
	if got[3].State != waits.StateUnknown || got[3].Why != "the head moved since the last read" {
		t.Errorf("the chooser's unknown env %+v, want its why", got[3])
	}
}

// The facts' words are cleaned before any surface draws them.
func TestTheFactsAreCleaned(t *testing.T) {
	c := envBehind()
	c.Facts.AutoWhy, c.Facts.By, c.Facts.After = "off\x1b[31m now", "al\x07ice", []string{"app/\x1b[2Jx.rb"}
	got := cleanStagingCells([]StagingCell{c})[0].Facts
	for _, s := range append([]string{got.AutoWhy, got.By}, got.After...) {
		if strings.ContainsAny(s, "\x1b\x07") {
			t.Errorf("not cleaned: %q", s)
		}
	}
	if c.Facts.By != "al\x07ice" || c.Facts.After[0] != "app/\x1b[2Jx.rb" {
		t.Error("the cleaning changed the data's facts in place")
	}
}

// Every string of a cell and of its facts is cleaned, the words of who
// pushed, of magnum's own deploy, of the last deploy and of what came after
// among them, so a field added later is covered without a list to keep.
func TestEveryStringOfACellIsCleaned(t *testing.T) {
	var c StagingCell
	fillStrings(reflect.ValueOf(&c).Elem(), 0)
	if c.Facts == nil || c.Facts.LastWhy != escPayload || len(c.Facts.After) == 0 {
		t.Fatal("the payload did not reach the facts")
	}
	var bad []string
	unsafeStrings(reflect.ValueOf(cleanStagingCells([]StagingCell{c})), "StagingCell", &bad)
	for _, p := range bad {
		t.Errorf("%s keeps an escape or a control character", p)
	}
}
