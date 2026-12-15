package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// testdataScreen is the screen testdata/file holds, its bytes kept.
func testdataScreen(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// claudeIdle37 is testdata/claude_idle_37.txt, the bottom of a real idle
// screen of Claude Code 2.1.346 in a 37-column review pane (2026-12-12, its
// label made generic): the composer's top rule is the session's label from
// column 1, after a space, cut with an ellipsis, and one rule character
// after it, with no rule character before it; then the prompt mark and a
// no-break space, the bottom rule the pane's width and two status lines.
func claudeIdle37(t *testing.T) string {
	t.Helper()
	s := testdataScreen(t, "claude_idle_37.txt")
	if !strings.Contains(s, "\n❯\u00a0\n") {
		t.Fatal("claude_idle_37.txt's prompt line is no longer the mark and a no-break space")
	}
	return s
}

// narrowLabel is the generic session label of claudeIdle37, whole.
const narrowLabel = "PR #12345 claude-simplify - example"

// claudeIdle38 is testdata/claude_idle_38.txt, the bottom of a real idle
// screen of Claude Code in a 38-column review pane (2026-12-15, its names
// made generic), as claudeIdle37 draws it, with a line of notices right
// above the composer's top rule (a hint and "Update installed", cut at the
// width) and a plain space after the prompt mark.
func claudeIdle38(t *testing.T) string {
	t.Helper()
	s := testdataScreen(t, "claude_idle_38.txt")
	if !strings.Contains(s, "\n  new task? /cl… · ✔ Update install…\n PR #17 ") {
		t.Fatal("claude_idle_38.txt no longer shows its notice line right above the composer's top rule")
	}
	return s
}

// claudeTopRule is the top rule of Claude Code's composer, labelled with the
// session's name, as a pane width columns wide shows it, in the shape the
// real panes show: the label and one rule character after it at the right
// edge, after a space, and rule characters before it to the left edge, as
// many as the width leaves (74 of them in a 113-column pane, 16 in a
// 53-column one, so 1 or 2 where the pane is 4 or 5 columns wider than the
// label, and none where it is 3), or, where the label does not fit, the
// label cut with an ellipsis from column 1, after a space (a 37-column
// pane).
func claudeTopRule(width int, label string) string {
	n := utf8.RuneCountInString(label)
	if lead := width - n - 3; lead >= 0 {
		return strings.Repeat("─", lead) + " " + label + " ─"
	}
	return " " + string([]rune(label)[:width-4]) + "… ─"
}

// claudeIdleAt is Claude Code's idle screen in a pane width columns wide
// under a turn's last line, its composer holding typed (none: bare).
func claudeIdleAt(width int, typed string) string {
	return "⏺ Review written.\n\n" + claudeTopRule(width, narrowLabel) + "\n❯ " + typed + "\n" +
		strings.Repeat("─", width) + "\n  ? for shortcuts\n"
}

// The shape claudeTopRule draws is the real panes' at the four widths
// they were read at (testdata): 113 and 53 columns (Claude Code 2.1.303),
// whose whole labels show, 37 (2.1.346) and 38 (2026-12-15), whose labels
// are cut; the narrow panes' lines are no wider than the pane.
func TestClaudesTopRuleIsDrawnAsTheRealPanesShowIt(t *testing.T) {
	line := func(screen string, i int) string { return strings.Split(screen, "\n")[i] }
	whole := func(rule string) string { return strings.TrimSuffix(strings.TrimLeft(rule, "─ "), " ─") }
	wide, narrow := line(testdataScreen(t, "claude_idle_wide.txt"), 2), line(testdataScreen(t, "claude_idle_narrow.txt"), 1)
	for _, c := range []struct {
		name, label, real string
		width             int
	}{
		{"113 columns", whole(wide), wide, 113},
		{"53 columns", whole(narrow), narrow, 53},
		{"37 columns", narrowLabel, line(claudeIdle37(t), 1), 37},
		{"38 columns", "PR #17 claude-review - acme-shop-site", line(claudeIdle38(t), 9), 38},
	} {
		if got := claudeTopRule(c.width, c.label); got != c.real {
			t.Errorf("%s: claudeTopRule = %q, want the real pane's %q", c.name, got, c.real)
		}
	}
	for name, s := range map[string]struct {
		screen string
		width  int
	}{"claudeIdle37": {claudeIdle37(t), 37}, "claudeIdle38": {claudeIdle38(t), 38}} {
		for l := range strings.SplitSeq(screenText(s.screen), "\n") {
			if n := utf8.RuneCountInString(l); n > s.width {
				t.Errorf("%s's line %q is %d runes, wider than its pane", name, l, n)
			}
		}
	}
}

// In a narrow pane Claude Code draws its composer's top rule as the
// session's label from column 1, after a space, with a run of rule
// characters after it and none before it (Claude Code 2.1.346 in a
// 37-column review pane, 2026-12-12, and in a 38-column one under a line
// of notices, 2026-12-15). That rule frames the composer as a wider
// pane's does: its bare prompt is a bare composer, with a digest to
// compare, so a quit's look goes on; text typed after the mark is not
// bare, and its digest is its own. Before, the rule was read only from 3
// rule characters at column 0: the screen showed no composer, so the look
// refused it with no digest, and the round's checkout could never move.
func TestANarrowPanesTopRuleThatStartsWithItsLabelFramesTheComposer(t *testing.T) {
	screen := "⏺ Review written.\n" + claudeIdle37(t)
	for _, c := range []struct{ name, screen, prompt string }{
		{"37 columns", screen, "❯\u00a0"},
		{"38 columns, under a line of notices", claudeIdle38(t), "❯ "},
	} {
		if !bareComposer(c.screen) {
			t.Fatalf("%s: bareComposer = false, want the pane's bare composer", c.name)
		}
		bare := composerDigest(c.screen)
		if bare == "" {
			t.Fatalf("%s: composerDigest = \"\", want the pane's composer read", c.name)
		}
		typed := strings.Replace(c.screen, "\n"+c.prompt+"\n", "\n"+c.prompt+"say banana\n", 1)
		if typed == c.screen {
			t.Fatalf("%s: the fixture's prompt line is not where the test types", c.name)
		}
		if bareComposer(typed) {
			t.Fatalf("%s: bareComposer = true for text typed after the mark", c.name)
		}
		if d := composerDigest(typed); d == "" || d == bare {
			t.Fatalf("%s: the typed composer's digest = %q, want one of its own (the bare one's is %q)", c.name, d, bare)
		}
	}
	// Only a label at column 1, after a single space, whose first
	// character is no rule character, and the line at least
	// composerRuleMin runes long, is that top rule: a label further in, a
	// short line (a short labelled rule too) or an indented rule is
	// content, so no composer shows.
	top := " PR #12345 claude-simplify - examp… ─"
	for name, other := range map[string]string{
		"a label from column 2":         "  PR #12345 claude-simplify - exam… ─",
		"a short label":                 " note ─",
		"a short labelled rule":         "─ note ─",
		"a rule after one space":        " " + strings.Repeat("─", 36),
		"a labelled rule after a space": " ── PR #12345 claude-simplify - … ─",
	} {
		if s := strings.Replace(screen, top, other, 1); s == screen || bareComposer(s) || composerDigest(s) != "" {
			t.Errorf("%s (%q): bareComposer %v, digest %q; want no composer read", name, other, bareComposer(s), composerDigest(s))
		}
	}
}

// At each pane width a review layout gives an agent, Claude Code's top
// rule frames its composer, whether it starts with rule characters (the
// label fits; 1 or 2 of them where the pane is only 4 or 5 columns wider
// than the label), with the label at column 1 (it fits exactly, or it is
// cut): the bare prompt is a bare composer with a digest, typed text is
// neither bare nor the bare digest, and the turn's last output is its own
// line, never the labelled rule over the composer.
func TestClaudesComposerIsFramedAtEachPaneWidth(t *testing.T) {
	n := utf8.RuneCountInString(narrowLabel)
	for _, width := range []int{30, 37, n + 3, n + 4, n + 5, 45, 53, 76} {
		for backend, screen := range endScreens(claudeIdleAt(width, "")) {
			typed := endScreens(claudeIdleAt(width, "say banana"))[backend]
			if !bareComposer(screen) || composerDigest(screen) == "" {
				t.Errorf("%d columns, %s: bareComposer %v, digest %q; want a bare composer read",
					width, backend, bareComposer(screen), composerDigest(screen))
			}
			if d := composerDigest(typed); bareComposer(typed) || d == "" || d == composerDigest(screen) {
				t.Errorf("%d columns, %s: typed text reads bare %v, digest %q; want not bare, a digest of its own",
					width, backend, bareComposer(typed), d)
			}
			if got := strings.TrimRight(TurnOutput(screen, endPrompt), " "); got != "⏺ Review written." {
				t.Errorf("%d columns, %s: TurnOutput = %q, want the turn's last line alone", width, backend, got)
			}
		}
	}
}

// Codex draws a full-width separator over a turn's final message ("─
// Worked for 2m 05s ───…": one rule character, the time, a run to the
// edge), which composerRuleLine reads as a labelled rule since a single
// rule character may lead a narrow Claude pane's top rule. So the turn-end
// read takes it for no output, as it takes Claude Code's turn-duration
// line: the turn's last block under it is read alone, the separator left
// out even with no blank line between them, and a limit, a logout or an
// overload Codex ends the turn on is still read, whether its prompt shows
// or has scrolled off.
func TestCodexsWorkedForSeparatorLeavesItsTurnsEndRead(t *testing.T) {
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	work := "• Ran bundle exec rspec spec/models/user_spec.rb\n  └ 12 examples, 1 failure\n\n"
	for name, sep := range map[string]string{"a blank line under it": codexWorkedFor + "\n\n", "no blank line": codexWorkedFor + "\n"} {
		for backend, s := range endScreens(work + sep + "• Reproduced: the spec fails on master.\n" + endCodexRest) {
			t.Run("the final message, "+name+", "+backend, func(t *testing.T) {
				out := TurnOutput(s, endPrompt)
				if got := strings.TrimRight(out, " "); got != "• Reproduced: the spec fails on master." {
					t.Fatalf("TurnOutput = %q, want the final message alone", got)
				}
				if h := ClassifyAt(out, at); h.Kind != HealthOK {
					t.Fatalf("its health %+v, want ok", h)
				}
			})
		}
	}
	codexWhole := "›" + strings.TrimPrefix(endWhole, ">")
	for _, end := range []struct {
		name, line string
		want       HealthKind
	}{
		{"a usage limit", "■ You've hit your usage limit. Upgrade to Pro or try again at 4:05 PM.", HealthUsageLimit},
		{"a logout", "■ Your access token could not be refreshed because your refresh token was already used. " +
			"Please log out and sign in again.", HealthLoginRequired},
		{"an overload", "■ We're currently experiencing high demand, which may cause temporary errors.", HealthOverloaded},
	} {
		for form, above := range map[string]string{"its prompt shown": codexWhole + "\n", "its prompt scrolled off": ""} {
			for backend, s := range endScreens(above + work + codexWorkedFor + "\n\n" + end.line + "\n" + endCodexRest) {
				t.Run(end.name+", "+form+", "+backend, func(t *testing.T) {
					if out := TurnOutput(s, endPrompt); ClassifyAt(out, at).Kind != end.want {
						t.Fatalf("TurnOutput = %q, its health %+v, want %s", out, ClassifyAt(out, at), end.want)
					}
				})
			}
		}
	}
}
