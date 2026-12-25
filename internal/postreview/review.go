// Package postreview is `magnum post-review`, the judge's posting tool. The
// judge writes its review (event, body, inline comments) to a file; Run
// checks it (the fields, then every inline anchor against the pull
// request's diff), posts it once as the judge's identity (never twice: a
// review carrying the run's marker counts as posted) and reads it back.
// RunReplies is its replies-only mode: when authors answered the judge's
// threads and the head is unchanged, the judge answers in the threads
// instead, each reply carrying a hidden marker the daemon verifies and
// counts rebuttals by.
// It works from its Options, gh and git in the checkout alone: it loads no
// config, opens no registry, never contacts the daemon and writes no file.
package postreview

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/textx"
)

// Outcome statuses (Outcome.Status).
const (
	StatusPosted           = "posted"            // posted and read back
	StatusAlreadyPosted    = "already_posted"    // a review carrying the run's marker exists; nothing posted
	StatusDryRun           = "dry_run"           // checked; nothing posted (Outcome.PlannedReview)
	StatusHeld             = "held"              // checked; nothing posted, kept for the operator (Outcome.HeldReview)
	StatusInvalid          = "invalid"           // the review file is wrong (Outcome.Problems)
	StatusInvalidAnchors   = "invalid_anchors"   // inline comments off the diff (Outcome.InvalidAnchors)
	StatusRejected         = "rejected"          // GitHub refused the review and none was created
	StatusError            = "error"             // anything else; Outcome.Message says what
	StatusReadbackMismatch = "readback_mismatch" // posted, but the review reads back differently
)

// Review events the judge may post.
const (
	EventComment        = "COMMENT"
	EventRequestChanges = "REQUEST_CHANGES"
	EventApprove        = "APPROVE"
)

// Sides of an inline comment.
const (
	SideRight = "RIGHT" // the head's lines: added or context
	SideLeft  = "LEFT"  // the base's lines: deleted or context
)

// MaxBody is GitHub's limit for a review body and for a comment body, in
// characters.
const MaxBody = 65536

// FooterMarker starts the footer magnum appends to a verified review
// (pipeline's footerMarker); a judge never writes it.
const FooterMarker = "<!-- magnum:footer -->"

// ApprovalMarker starts the line magnum writes under a verified review's
// verdict line on why it brings no approval (pipeline's approvalMarker); a
// judge never writes it: magnum's edit would take the line after a judge's
// marker for its own and replace it.
const ApprovalMarker = "<!-- magnum:approval -->"

// Review is the file the judge writes: the review to post. Comments use
// GitHub's fields (path, line, side, start_line, start_side, body).
type Review struct {
	Event    string                `json:"event"`
	Body     string                `json:"body"`
	Comments []github.DraftComment `json:"comments"`
}

// RunMarker is the line every review of run carries, on head:
// `<!-- magnum:run=<run id> head=<first 7 of head> -->`.
func RunMarker(runID, head string) string {
	return fmt.Sprintf("<!-- magnum:run=%s head=%s -->", runID, textx.ShortSHA(head))
}

// markerRe matches run's marker exactly (r-…-1 must not match r-…-10), as
// the pipeline looks for it.
func markerRe(runID string) *regexp.Regexp {
	return regexp.MustCompile(`magnum:run=` + regexp.QuoteMeta(runID) + `(?:[^A-Za-z0-9._-]|$)`)
}

// Parse decodes and checks the judge's review file for the run o names. It
// returns the review to post, with each comment's side (RIGHT unless
// given) and a multi-line comment's start side filled in, the head of each
// Fix on a line of its own (fixOnItsOwnLine), each comment's bold title
// closed (closeTitle) and the run's marker appended as the body's last line
// when the body lacks it (appended reports that), or the problems found,
// each naming its field.
// An APPROVE in a round whose no-findings event is COMMENT
// (Options.NoFindingsEvent) is one of them.
func Parse(data []byte, o Options) (r Review, appended bool, problems []string) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Review{}, false, []string{"the file is not a review object (event, body, comments): " + err.Error()}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Review{}, false, []string{"the file holds more than one JSON value"}
	}
	r.Body = fixOnItsOwnLine(r.Body)
	for i := range r.Comments {
		r.Comments[i].Body = closeTitle(fixOnItsOwnLine(r.Comments[i].Body))
	}
	switch r.Event {
	case EventApprove:
		if o.NoFindingsEvent == EventComment {
			problems = append(problems, "event APPROVE: this round cannot approve, its no-findings event is COMMENT (no_findings_event, "+
				"--no-findings-event COMMENT): post a clean verdict as COMMENT")
		}
	case EventComment, EventRequestChanges:
	default:
		problems = append(problems, fmt.Sprintf("event %q is not COMMENT, REQUEST_CHANGES or APPROVE", r.Event))
	}
	switch {
	case strings.TrimSpace(r.Body) == "":
		problems = append(problems, "body is empty")
	case strings.Contains(r.Body, FooterMarker):
		problems = append(problems, "body carries "+FooterMarker+": magnum appends the footer, leave it out")
	case strings.Contains(r.Body, ApprovalMarker):
		problems = append(problems, "body carries "+ApprovalMarker+": magnum writes why a clean review brings no approval, leave it out")
	case localPath(r.Body) != "":
		problems = append(problems, localPathProblem(r.Body))
	}
	if len(problems) == 0 && !markerRe(o.RunID).MatchString(r.Body) {
		r.Body = strings.TrimRight(r.Body, " \t\r\n") + "\n\n" + RunMarker(o.RunID, o.HeadSHA)
		appended = true
	}
	if n := utf8.RuneCountInString(r.Body); n > MaxBody {
		problems = append(problems, fmt.Sprintf("body is %d characters (the run marker included); GitHub takes at most %d", n, MaxBody))
	}
	for i := range r.Comments {
		problems = append(problems, checkComment(i, &r.Comments[i])...)
	}
	if len(problems) > 0 {
		return Review{}, false, problems
	}
	if r.Comments == nil {
		r.Comments = []github.DraftComment{}
	}
	return r, appended, nil
}

// fixInlineRe is the head of a finding's Fix with the Fix's text on the same
// line: "**Fix** Check the session first.", "**Fix**: …" or "**Fix:** …".
var fixInlineRe = regexp.MustCompile(`^\*\*Fix:?\*\*:?[ \t]+(\S.*)$`)

// fixOnItsOwnLine is text with the head of each Fix on a line of its own
// and a blank line before the Fix's text, as the skill's example comment
// has it: the skill's rule names the other form too, so a judge writes
// either, and posted reviews differed. A line in a fenced block (a
// reproduction, a suggestion) stays as the judge wrote it.
func fixOnItsOwnLine(text string) string {
	if !strings.Contains(text, "**Fix") {
		return text
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines)+2)
	fence := ""
	for _, line := range lines {
		t := strings.TrimSpace(line)
		switch {
		case fence != "":
			if strings.HasPrefix(t, fence) && strings.Trim(t, fence[:1]) == "" {
				fence = ""
			}
		case fenceRun(t) != "":
			fence = fenceRun(t)
		default:
			if m := fixInlineRe.FindStringSubmatch(line); m != nil {
				out = append(out, "**Fix**", "", m[1])
				continue
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// closeTitle is text, a comment's body, with the bold of its title closed at
// the end of the first line when that line starts as a finding's title does
// ("**[P2] …") and nothing closes it: a judge that forgets the mark posts
// the stars as they are. A mark in the title's code closes nothing, and a
// title that runs on into the lines below it and is closed there stays.
func closeTitle(text string) string {
	first, rest, _ := strings.Cut(text, "\n")
	title, ok := strings.CutPrefix(first, "**")
	if !ok || !strings.HasPrefix(title, "[P") || strings.Contains(withoutCode(title), "**") {
		return text
	}
	var para []string
	for line := range strings.Lines(rest) {
		if strings.TrimSpace(line) == "" {
			break
		}
		para = append(para, line)
	}
	if strings.Count(withoutCode(strings.Join(para, "")), "**")%2 == 1 {
		return text // one mark more than its own bold text needs: the title's
	}
	end := len(strings.TrimRight(first, " \t\r"))
	return text[:end] + "**" + text[end:]
}

// withoutCode is text without its inline code: each run of backticks up to
// the next run as long. A run nothing closes is text.
func withoutCode(text string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(text, '`')
		if i < 0 {
			return b.String() + text
		}
		b.WriteString(text[:i])
		n := leadingTicks(text[i:])
		run, after := text[i:i+n], text[i+n:]
		if end := codeEnd(after, n); end >= 0 {
			text = after[end:]
			continue
		}
		b.WriteString(run)
		text = after
	}
}

// codeEnd is where in text the code that a run of n backticks opened ends,
// after its closing run; -1 when none closes it.
func codeEnd(text string, n int) int {
	for i := 0; i < len(text); {
		run := leadingTicks(text[i:])
		if run == n {
			return i + n
		}
		i += max(run, 1)
	}
	return -1
}

// leadingTicks counts the backticks text starts with.
func leadingTicks(text string) int { return len(text) - len(strings.TrimLeft(text, "`")) }

// fenceRun is the run of three or more backticks or tildes that line, a
// fenced block's first line, starts with; "" for any other line.
func fenceRun(line string) string {
	for _, mark := range []string{"`", "~"} {
		if run := line[:len(line)-len(strings.TrimLeft(line, mark))]; len(run) >= 3 {
			return run
		}
	}
	return ""
}

// localPathRe finds a path that may be on the judge's machine (no local path
// in posted text; the skill leaves the rule to localPathProblem's words):
// under a home directory or macOS's temp directories, /tmp, or a mounted
// volume (/Volumes, where review slots can live), at a word's start (not
// inside a repository path, a URL or a word; a `~/` not after a slash
// either), up to a blank, quote, backtick or bracket. /home is left out: a
// PR's Dockerfile or CI config names /home/app, and macOS keeps no one's
// home there; off macOS the running user's own home is refused instead
// (homePath).
var localPathRe = regexp.MustCompile("(?:^|[^A-Za-z0-9_.~/-])(~/[^\\s`'\"()<>\\[\\]{}]*)" +
	"|(?:^|[^A-Za-z0-9_.~-])((?:/tmp|/private|/var/folders|/Users|/Volumes)/[^\\s`'\"()<>\\[\\]{}]*)")

// lineSuffix is a `:12` or `:12:5` after a file's path.
var lineSuffix = regexp.MustCompile(`(?::\d+){1,2}$`)

// localPath is the first local path text names (localPathRe), without
// trailing punctuation; "" when it names none. A /tmp or /Volumes path
// counts only when it is there on this machine now (as written, or without
// a line suffix): the judge's own scratch files and checkouts are, a path
// the PR's code names usually is not.
func localPath(text string) string {
	for _, m := range localPathRe.FindAllStringSubmatch(text, -1) {
		p := strings.TrimRight(m[1]+m[2], ".,;:!?")
		if !mustExist(p) || exists(p) || exists(lineSuffix.ReplaceAllString(p, "")) {
			return p
		}
	}
	return homePath(text)
}

// homePath is the first path under the running user's home directory, or
// the home itself, that text names off macOS (where the judge's checkouts
// and scratch files live under it, at no /Users path), at a word's start
// and ending where localPathRe's paths end: never a longer name that only
// starts alike (/home/alicex for /home/alice). "" on macOS, with no home or
// a home of /, and when text names none.
func homePath(text string) string {
	if execx.OnMac() {
		return ""
	}
	home, err := os.UserHomeDir()
	if home = filepath.Clean(home); err != nil || !filepath.IsAbs(home) || home == "/" {
		return ""
	}
	re := regexp.MustCompile("(?:^|[^A-Za-z0-9_.~-])(" + regexp.QuoteMeta(home) + "(?:/[^\\s`'\"()<>\\[\\]{}]*)?)(?:$|[^A-Za-z0-9_-])")
	if m := re.FindStringSubmatch(text); m != nil {
		return strings.TrimRight(m[1], ".,;:!?")
	}
	return ""
}

// mustExist reports whether a path localPathRe found counts only when it is
// on this machine: one under /tmp or a mounted volume, which a PR's code
// can name too.
func mustExist(p string) bool {
	return strings.HasPrefix(p, "/tmp/") || strings.HasPrefix(p, "/Volumes/")
}

// exists reports whether path is there on this machine (a variable for the
// tests of paths on a mounted volume).
var exists = func(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// localPathProblem says which local path a body names (at most 80
// characters of it), for a body localPath finds one in.
func localPathProblem(body string) string {
	return fmt.Sprintf("body names the local path %q: name files by their repository path and describe output instead",
		textx.Clip(localPath(body), 80))
}

// checkComment checks comment i and fills in its sides.
func checkComment(i int, c *github.DraftComment) []string {
	var out []string
	bad := func(format string, args ...any) {
		out = append(out, fmt.Sprintf("comments[%d]: ", i)+fmt.Sprintf(format, args...))
	}
	if strings.TrimSpace(c.Path) == "" {
		bad("path is empty")
	}
	if c.Line < 1 {
		bad("line %d is not a line number (1 or more)", c.Line)
	}
	switch {
	case strings.TrimSpace(c.Body) == "":
		bad("body is empty")
	case utf8.RuneCountInString(c.Body) > MaxBody:
		bad("body is %d characters; GitHub takes at most %d", utf8.RuneCountInString(c.Body), MaxBody)
	case localPath(c.Body) != "":
		bad("%s", localPathProblem(c.Body))
	}
	if c.Side == "" {
		c.Side = SideRight
	}
	if c.Side != SideRight && c.Side != SideLeft {
		bad("side %q is not RIGHT or LEFT", c.Side)
	}
	switch {
	case c.StartLine == 0 && c.StartSide != "":
		bad("start_side without start_line")
	case c.StartLine < 0:
		bad("start_line %d is not a line number (1 or more)", c.StartLine)
	case c.StartLine > 0:
		if c.StartLine >= c.Line {
			bad("start_line %d is not before line %d", c.StartLine, c.Line)
		}
		if c.StartSide == "" {
			c.StartSide = c.Side
		}
		if c.StartSide != c.Side {
			bad("start_side %q differs from side %q: both lines of a comment are on one side", c.StartSide, c.Side)
		}
	}
	return out
}
