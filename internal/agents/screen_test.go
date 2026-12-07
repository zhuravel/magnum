package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
)

// rawComposerScreen is the bottom of a real Claude Code screen read from
// herdr-core while the agent worked (the hc-1 trial, 2026-12-07; sanitized,
// its bytes kept): the composer line is "❯" and a no-break space (U+00A0),
// which herdr's read gives as a plain space and a raw screen (Rex,
// herdr-core) keeps.
func rawComposerScreen(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "claude_composer_nbsp_hc.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\n❯\u00a0\n") {
		t.Fatal("the screen's composer line is no longer the mark and a no-break space")
	}
	return string(b)
}

// otherSpaces are Unicode space separators (category Zs) other than
// ASCII's: the no-break space Claude Code draws, and others a screen may
// carry.
var otherSpaces = []rune{'\u00a0', '\u1680', '\u2002', '\u2007', '\u2009', '\u202f', '\u205f', '\u3000'}

// Claude Code draws its composer as "❯" and a no-break space: on Rex and
// herdr-core every Claude start waited the composer gate's 30 s for a
// composer the parsers never saw (Go's \s takes only ASCII). The screen's
// text is read with every Unicode space separator a space, so the real
// screen shows an empty composer, and one holding text after the no-break
// space (or any other such space) holds that text.
func TestClaudesComposerAfterANoBreakSpaceIsItsComposer(t *testing.T) {
	screen := rawComposerScreen(t)
	want := slices.IndexFunc(strings.Split(screen, "\n"), func(l string) bool { return strings.HasPrefix(l, "❯") })
	if at, rest := composerLineOf(screenLines(screen)); at != want || rest != "" {
		t.Fatalf("composerLineOf = %d, %q; want the composer's line %d, empty", at, rest, want)
	}
	if !composerShown(screen) || !composerEmpty(screen) || !codexComposer(screen) {
		t.Fatalf("composerShown %v, composerEmpty %v, codexComposer %v; want the empty composer shown",
			composerShown(screen), composerEmpty(screen), codexComposer(screen))
	}
	if dialogShown(screen) || !bareComposer(screen) {
		t.Fatalf("dialogShown %v, bareComposer %v; want no dialog and a bare composer", dialogShown(screen), bareComposer(screen))
	}
	for _, r := range otherSpaces {
		sp := string(r)
		typed := strings.Replace(screen, "\n❯\u00a0\n", "\n❯"+sp+"fix the flaky"+sp+"spec\n", 1)
		if at, rest := composerLineOf(screenLines(typed)); at != want || rest != "fix the flaky spec" {
			t.Fatalf("%U: composerLineOf = %d, %q; want line %d holding the text", r, at, rest, want)
		}
		if composerEmpty(typed) || bareComposer(typed) {
			t.Fatalf("%U: a composer holding text reads empty", r)
		}
	}
}

// The real screen lets a Claude start over the shim go at once: the
// composer gate sees the composer with no dialog on its first read, sleeps
// nothing and goes into no trust fallback.
func TestAClaudeStartWhoseScreenShowsTheComposerAfterANoBreakSpaceGoesAtOnce(t *testing.T) {
	e, b := newShimEnv(t)
	script(b, map[string]shimStart{KindClaude: {status: terminal.StatusIdle, screen: rawComposerScreen(t)}}, nil, nil)
	ws := e.workspace()
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), ws.Panes[RoleClaude], ""); err != nil {
		t.Fatal(err)
	}
	if len(e.slept) != 0 {
		t.Fatalf("slept %v, want no wait", e.slept)
	}
	for _, l := range e.logs.all() {
		if strings.Contains(l, "showed no composer") {
			t.Fatalf("logged %q, want no trust fallback", l)
		}
	}
}

// A pane that says blocked while its screen shows the composer after a
// no-break space and no dialog is not blocked by the screen.
func TestAScreenWithTheComposerAfterANoBreakSpaceIsNotBlocked(t *testing.T) {
	e, b := newShimEnv(t)
	ws := e.workspace()
	pane := ws.Panes[RoleClaude]
	show(b, pane, rawComposerScreen(t))
	if blocked, by := e.m.blockedLook(e.ctx, paneRef{pane: pane}, true); blocked || by != decidedByScreen {
		t.Fatalf("blockedLook = %v by %s, want not blocked, by the screen", blocked, by)
	}
}

// nbspAfterCursor puts a no-break space, not a space, after each cursor
// mark of a dialog's screen.
func nbspAfterCursor(screen string) string {
	return strings.NewReplacer("❯ ", "❯\u00a0", "› ", "›\u00a0").Replace(screen)
}

// The dialogs' parsers read the screens they always read as before (their
// prompts' keys pinned), and a dialog whose cursor mark a no-break space
// follows exactly as the one a space follows: the permission prompts, the
// trust dialogs, Codex's hooks review and Claude Code's model switch.
func TestADialogWhoseCursorANoBreakSpaceFollowsReadsAsWithASpace(t *testing.T) {
	prompts := []struct {
		name, screen, key string
	}{
		{"claude rm check", claudeRmPrompt, "c8d3332a8309f8e0"},
		{"claude three options wrapped", claudeEditPrompt, "75cedbc389b11dd1"},
		{"codex command", codexCommandPrompt, "5f94bb8446d3e23a"},
		{"codex edits", codexEditsPrompt, "06cb2a3031a6c9a4"},
		{"claude scrolled", claudeScrolledPrompt, "8e13d61e63b0fd79"},
		{"claude's countdown, wide", fmt.Sprintf(claudeCountdownWide, "0:19"), "eec0f1f4a892e3fb"},
		{"claude's countdown, narrow", fmt.Sprintf(claudeCountdownNarrow, "0:19"), "4fbb9a22d011c8d5"},
	}
	for _, c := range prompts {
		t.Run(c.name, func(t *testing.T) {
			want, ok := detectPermissionPrompt(c.screen)
			if !ok || want.key != c.key {
				t.Fatalf("detect = %+v, %v; want the prompt of key %s, as before", want, ok, c.key)
			}
			raw := nbspAfterCursor(c.screen)
			if raw == c.screen {
				t.Fatal("no cursor mark to put a no-break space after")
			}
			if got, ok := detectPermissionPrompt(raw); !ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("with a no-break space: %+v, %v; want %+v", got, ok, want)
			}
			if !dialogShown(raw) {
				t.Fatal("with a no-break space: no dialog shown")
			}
		})
	}
	t.Run("the trust dialogs", func(t *testing.T) {
		for _, screen := range []string{claudeTrustScreen, claudeYesSelected, codexTrustScreen} {
			want, ok := detectTrustDialog(screen)
			if got, gok := detectTrustDialog(nbspAfterCursor(screen)); !ok || !gok || got != want {
				t.Fatalf("with a no-break space: %+v, %v; want %+v, %v", got, gok, want, ok)
			}
		}
	})
	t.Run("the hooks review", func(t *testing.T) {
		for n := range hooksOptions {
			screen := hooksCursorAt(n)
			want, ok := detectHooksDialog(screen)
			if got, gok := detectHooksDialog(nbspAfterCursor(screen)); !ok || !gok || got != want {
				t.Fatalf("cursor on %d with a no-break space: %+v, %v; want %+v, %v", n, got, gok, want, ok)
			}
		}
		if d, _ := detectHooksDialog(codexHooksScreen); d.key != "1b8bc1a7948b59b2" {
			t.Fatalf("the hooks review's key %s, want it as before", d.key)
		}
	})
	t.Run("the model switch", func(t *testing.T) {
		onYes, ok := detectSwitchDialog(nbspAfterCursor(switchDialogScreen))
		if !ok || !onYes {
			t.Fatalf("with a no-break space: onYes %v, ok %v; want the dialog, its cursor on Yes", onYes, ok)
		}
	})
}

// The parsers that read a pane's text whole or by its last lines read it
// the same way: the health classifier's patterns and the context figure's
// match across a no-break space as across a space.
func TestTheHealthAndContextParsersReadANoBreakSpaceAsASpace(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	if h := ClassifyAt("  Allow?\u00a0(y/n)\n", now); h.Kind != HealthBlocked || h.Detail != "Allow? (y/n)" {
		t.Fatalf("classify = %+v, want blocked on the line, its space plain", h)
	}
	re := regexp.MustCompile(`Context left until auto-compact: (?P<left>\d{1,3})%`)
	if n, ok := contextFigure(re, lastLines("› \n\n  Context left until\u00a0auto-compact: 12%\n", contextStatusLines)); !ok || n != 88 {
		t.Fatalf("contextFigure = %d, %v; want 88 used", n, ok)
	}
}

// screenText makes each Unicode space separator a space and leaves every
// other byte as it is: tabs, line ends and a byte that is no UTF-8 too; a
// text with no such space comes back unchanged.
func TestScreenTextMakesEachUnicodeSpaceASpace(t *testing.T) {
	for in, want := range map[string]string{
		"❯\u00a0":                           "❯ ",
		"\xff❯\u00a0x\u3000y\u2009z\t\r\n":  "\xff❯ x y z\t\r\n",
		"a\u200bb\u2028c\u0085d  ":          "a\u200bb\u2028c\u0085d  ", // a zero-width space (Cf), a line separator (Zl), NEL (Cc): no Zs
		"\xff no space of another kind\r\n": "\xff no space of another kind\r\n",
	} {
		if got := screenText(in); got != want {
			t.Errorf("screenText(%q) = %q, want %q", in, got, want)
		}
	}
}

// The parsers that read the screen their own way read it through the same
// text: an approval question whose words a no-break space parts still keeps
// a trust dialog under it from being answered, a prompt line indented by a
// no-break space is a bare composer as one indented by a space is, a
// switch's confirmation whose words no-break spaces part confirms it, and a
// CLI's error line comes back with its spaces plain.
func TestTheOtherScreenParsersReadANoBreakSpaceAsASpace(t *testing.T) {
	set := "  ⎿ \u00a0Set\u00a0model\u00a0to Opus 5.5\n⏺ Done.\n⏺ Next.\n❯\u00a0\n  ? for shortcuts"
	if !modelShown(set, "/model opus", []string{"opus"}) {
		t.Fatal("a switch's confirmation whose words no-break spaces part is not shown")
	}
	if _, ok := detectTrustDialog("Do you want to\u00a0proceed?\n" + claudeTrustScreen); ok {
		t.Fatal("found a trust dialog under an approval question whose words a no-break space parts")
	}
	screen := rawComposerScreen(t)
	if !bareComposer(strings.Replace(screen, "\n❯\u00a0\n", "\n\u00a0❯\u00a0\n", 1)) {
		t.Fatal("a prompt line indented by a no-break space is not bare")
	}
	e := newEnv(t)
	ws := e.started()
	pane := ws.Panes[RoleJudge]
	e.h.reads[pane] = "error: the argument\u00a0'--search' cannot be used multiple times\n$ "
	if got := e.m.paneError(e.ctx, pane); got != "error: the argument '--search' cannot be used multiple times" {
		t.Fatalf("paneError = %q, want the line with a plain space", got)
	}
}

// A first-prompt warning's tail of a raw screen (Rex, herdr-core: the
// composer's mark and a no-break space, CRLF line ends) leaves out the
// composer and the prompt typed into it, as it does on herdr's read (the
// T3 review's P3-3).
func TestScreenTailOfARawScreenLeavesTheComposerOut(t *testing.T) {
	screen := "\u2022 Explored the repo.\n\u2022 Ran bin/rspec spec/models/user_spec.rb\n\n\u203a\u00a0fix the spec on line 3\n\n  100% context left \u00b7 ? for shortcuts\n"
	want := []string{"\u2022 Explored the repo.", "\u2022 Ran bin/rspec spec/models/user_spec.rb"}
	for name, text := range map[string]string{"LF": screen, "CRLF": strings.ReplaceAll(screen, "\n", "\r\n")} {
		t.Run(name, func(t *testing.T) {
			if got := screenTail(text); !reflect.DeepEqual(got, want) {
				t.Fatalf("screenTail = %q, want %q", got, want)
			}
		})
	}
}

// Every dialog parser reads a screen with CRLF line ends (a raw read) as it
// reads the same screen with LF ones: the permission prompts with their
// keys, the trust dialogs, the hooks review and the model switch (the T3
// review's P3-3).
func TestADialogOnACRLFScreenReadsAsOnLF(t *testing.T) {
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	for _, screen := range []string{claudeRmPrompt, claudeEditPrompt, codexCommandPrompt, codexEditsPrompt, claudeScrolledPrompt,
		fmt.Sprintf(claudeCountdownWide, "0:19"), fmt.Sprintf(claudeCountdownNarrow, "0:19")} {
		want, ok := detectPermissionPrompt(screen)
		if got, gok := detectPermissionPrompt(crlf(screen)); !ok || !gok || !reflect.DeepEqual(got, want) {
			t.Fatalf("a permission prompt on CRLF: %+v, %v; want %+v, %v", got, gok, want, ok)
		}
		if !dialogShown(crlf(screen)) {
			t.Fatalf("no dialog shown on CRLF: %q", screen)
		}
	}
	for _, screen := range []string{claudeTrustScreen, claudeYesSelected, codexTrustScreen} {
		want, ok := detectTrustDialog(screen)
		if got, gok := detectTrustDialog(crlf(screen)); !ok || !gok || got != want {
			t.Fatalf("a trust dialog on CRLF: %+v, %v; want %+v, %v", got, gok, want, ok)
		}
	}
	for n := range hooksOptions {
		want, ok := detectHooksDialog(hooksCursorAt(n))
		if got, gok := detectHooksDialog(crlf(hooksCursorAt(n))); !ok || !gok || got != want {
			t.Fatalf("the hooks review, cursor on %d, on CRLF: %+v, %v; want %+v, %v", n, got, gok, want, ok)
		}
	}
	if onYes, ok := detectSwitchDialog(crlf(switchDialogScreen)); !ok || !onYes {
		t.Fatalf("the model switch on CRLF: onYes %v, ok %v; want the dialog, its cursor on Yes", onYes, ok)
	}
}
