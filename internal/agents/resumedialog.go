package agents

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// EventResumeDialogAnswered is the event kind recorded (subject
// "pr:<owner>/<name>#<N>") each time Claude Code's question at the resume of
// a long session is answered (answerResume).
const EventResumeDialogAnswered = "agents.resume_dialog_answered"

// Claude Code's question at the resume of an old, large session that has a
// summary ready (2026-12-28): its first line, and its options in order.
//
//	This session is 1h 48m old and 329.1k tokens.
//
//	Resuming the full session uses a lot of your usage limits. Resuming from a summary uses less.
//
//	❯ 1. Resume from summary (instant, recommended)
//	  2. Resume full session as-is
//	  3. Don't ask again
//
//	Enter to confirm · Esc to cancel
//
// The words are matched as one line (detectResumeDialog): a narrow pane
// wraps each of them.
var resumeQuestion = regexp.MustCompile(`^This session is \S.{0,40} old and \S+ tokens\. ` +
	`(?:Resuming .{0,300}\. )?` +
	`([❯›>] )?1\. Resume from summary(?: \([^()]*\))? ` +
	`([❯›>] )?2\. Resume full session as-is ` +
	`([❯›>] )?3\. Don['’]t ask again ` +
	`Enter to confirm\b.{0,40}\bEsc to cancel$`)

// resumeOption is a line that begins one of its options.
var resumeOption = regexp.MustCompile(`^\s*(?:[❯›>] )?[123]\. `)

// resumeTitle is how the question's first line begins; a narrow pane can
// break it right after.
const resumeTitle = "This session is "

// resumeFull is the option magnum takes, counted from 0: the reviewer or
// fixer keeps what it read, as a resume without the question does. The
// summary would drop it, and "Don't ask again" changes the CLI's config.
const resumeFull = 1

// resumeRereads bounds each wait for the screen to follow a key (6 s): a
// session of hundreds of thousands of tokens redraws slowly.
const resumeRereads = 20

// detectResumeDialog finds the resume question in a pane's visible text and
// returns the option the cursor is on. Only the whole dialog counts, as for
// a trust dialog: from a line that begins its title to the last line of the
// screen nothing but its own words, with the cursor on exactly one option.
func detectResumeDialog(text string) (cursor int, ok bool) {
	lines := screenLines(text)
	title := -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l)+" ", resumeTitle) {
			title = i
		}
	}
	if title < 0 {
		return 0, false
	}
	m := resumeQuestion.FindStringSubmatch(strings.Join(strings.Fields(strings.Join(lines[title:], " ")), " "))
	if m == nil {
		return 0, false
	}
	rows := 0
	for _, l := range lines[title:] {
		if resumeOption.MatchString(l) {
			rows++
		}
	}
	if rows != len(m)-1 { // the words as prose: a menu has each option on a line of its own
		return 0, false
	}
	cursor = -1
	for i, mark := range m[1:] {
		switch {
		case mark == "":
		case cursor >= 0:
			return 0, false
		default:
			cursor = i
		}
	}
	return cursor, cursor >= 0
}

// answerResume answers the resume question on ref's screen with "Resume full
// session as-is": the cursor moves to it, the screen is read again, and
// Enter goes only to the same question with the cursor on that option.
// Anything else on screen is left alone (false, nil). It returns once the
// question has left the screen: a pane can report idle while it is still
// painted, and a second Enter would go to whatever comes next. It has no time gate,
// unlike a trust dialog: the option grants nothing and loses nothing, and
// the question may wait since a round that ended. It records
// EventResumeDialogAnswered.
func (m *Manager) answerResume(ctx context.Context, prID int64, role Role, ref paneRef) (bool, error) {
	text, err := m.readVisible(ctx, ref)
	if err != nil {
		return false, err
	}
	cursor, ok := detectResumeDialog(text)
	if !ok {
		return false, nil
	}
	var keys []string
	if cursor != resumeFull {
		move := "down"
		if cursor > resumeFull {
			move = "up"
		}
		if err := m.sendKeys(ctx, ref, move); err != nil {
			return false, fmt.Errorf("agents: resume question in %s: %w", ref, err)
		}
		keys = append(keys, move)
		if !m.resumeScreen(ctx, ref, func(cursor int, asked bool) bool { return asked && cursor == resumeFull }) {
			return false, fmt.Errorf("agents: resume question in %s: the cursor did not reach \"Resume full session as-is\"; not confirming", ref)
		}
	}
	if err := m.sendKeys(ctx, ref, "enter"); err != nil {
		return false, fmt.Errorf("agents: resume question in %s: %w", ref, err)
	}
	keys = append(keys, "enter")
	m.event(ctx, m.prSubject(ctx, prID), "info", EventResumeDialogAnswered,
		fmt.Sprintf("answered Claude Code's question at the resume of %s in %s with \"Resume full session as-is\" (%s)", role, ref, strings.Join(keys, ", ")),
		map[string]any{"role": string(role), "agent": ref.name, "pane": ref.pane, "keys": keys})
	if !m.resumeScreen(ctx, ref, func(_ int, asked bool) bool { return !asked }) {
		return false, fmt.Errorf("agents: resume question in %s: still on screen after the answer", ref)
	}
	return true, nil
}

// resumeScreen re-reads ref's screen, for up to resumeRereads times
// trustKeyDelay, until want holds of the option the resume question's cursor
// is on and of whether the question is asked at all.
func (m *Manager) resumeScreen(ctx context.Context, ref paneRef, want func(cursor int, asked bool) bool) bool {
	for range resumeRereads {
		if m.sleep(ctx, trustKeyDelay) != nil {
			return false
		}
		text, err := m.readVisible(ctx, ref)
		if err != nil {
			continue
		}
		if want(detectResumeDialog(text)) {
			return true
		}
	}
	return false
}
