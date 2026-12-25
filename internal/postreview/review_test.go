package postreview

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
)

// Every rule of the review file, each case named: the judge gets status
// invalid (exit 2) naming the field, and nothing reaches GitHub.
func TestParseRefusesEachInvalidReview(t *testing.T) {
	long := strings.Repeat("x", MaxBody+1)
	nearLimit := strings.Repeat("x", MaxBody-10) // the marker pushes it over
	cases := []struct {
		name, file, want string
	}{
		{"not JSON", `event: COMMENT`, "not a review object"},
		{"two JSON values", review("COMMENT", "Fix 1 problem.") + `{}`, "more than one JSON value"},
		{"unknown field", `{"event":"COMMENT","body":"x","commit_id":"abc"}`, `unknown field "commit_id"`},
		{"unknown comment field", review("COMMENT", "x", `{"path":"app/x.rb","position":3,"body":"x"}`), `unknown field "position"`},
		{"unknown event", review("LGTM", "x"), `event "LGTM" is not COMMENT, REQUEST_CHANGES or APPROVE`},
		{"lowercase event", review("comment", "x"), `event "comment"`},
		{"empty body", review("COMMENT", "  \n"), "body is empty"},
		{"footer in body", review("COMMENT", "No problems found.\n\n<!-- magnum:footer -->\nAbout"), "magnum appends the footer"},
		{"approval line in body", review("COMMENT", "No problems found.\n\n<!-- magnum:approval -->\nNot approved."),
			"body carries <!-- magnum:approval -->: magnum writes why a clean review brings no approval"},
		{"body too long", review("COMMENT", long), "GitHub takes at most 65536"},
		{"body too long with the marker", review("COMMENT", nearLimit), "the run marker included"},
		{"comment without path", review("COMMENT", "x", comment("", 3, "")), "comments[0]: path is empty"},
		{"comment without line", review("COMMENT", "x", `{"path":"app/x.rb","body":"x"}`), "comments[0]: line 0 is not a line number"},
		{"comment with empty body", review("COMMENT", "x", `{"path":"app/x.rb","line":3,"body":""}`), "comments[0]: body is empty"},
		{"comment body too long", review("COMMENT", "x", `{"path":"app/x.rb","line":3,"body":"`+long+`"}`), "comments[0]: body is 65537 characters"},
		{"unknown side", review("COMMENT", "x", comment("app/x.rb", 3, `"side":"BOTH"`)), `comments[0]: side "BOTH" is not RIGHT or LEFT`},
		{"start_side alone", review("COMMENT", "x", comment("app/x.rb", 3, `"start_side":"RIGHT"`)), "comments[0]: start_side without start_line"},
		{"start_line after line", review("COMMENT", "x", comment("app/x.rb", 3, `"start_line":5`)), "comments[0]: start_line 5 is not before line 3"},
		{"start_line equal to line", review("COMMENT", "x", comment("app/x.rb", 3, `"start_line":3`)), "start_line 3 is not before line 3"},
		{"negative start_line", review("COMMENT", "x", comment("app/x.rb", 3, `"start_line":-1`)), "start_line -1 is not a line number"},
		{"sides differ", review("COMMENT", "x", comment("app/x.rb", 14, `"side":"LEFT","start_line":12,"start_side":"RIGHT"`)),
			`comments[0]: start_side "RIGHT" differs from side "LEFT"`},
		{"second comment named", review("COMMENT", "x", comment("app/x.rb", 3, ""), comment("app/x.rb", 0, "")), "comments[1]: line 0"},
		// Paths on the judge's machine (a /tmp path: TestParseRefusesATmpPathOnlyWhenItIsHere).
		{"home path in a comment", review("COMMENT", "x", `{"path":"app/x.rb","line":3,"body":"Fails at /Users/alice/talkable.review3/app/x.rb:3."}`),
			`comments[0]: body names the local path "/Users/alice/talkable.review3/app/x.rb:3"`},
		{"tilde path", review("COMMENT", "See (~/.config/magnum/notes.md)."), `body names the local path "~/.config/magnum/notes.md"`},
		{"temp dir path", review("COMMENT", "x", comment("app/x.rb", 3, ""), `{"path":"app/x.rb","line":4,"body":"Output: /var/folders/c7/T/x.log"}`),
			`comments[1]: body names the local path "/var/folders/c7/T/x.log"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, problems := Parse([]byte(tc.file), opts())
			if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Errorf("problems = %q, want one containing %q", problems, tc.want)
			}
			w := newWorld(t)
			out := w.run(opts(), tc.file)
			if out.Status != StatusInvalid || out.ExitCode() != 2 || len(w.fake.Calls) != 0 {
				t.Errorf("Run: status %s exit %d after %d calls, want invalid, 2, none", out.Status, out.ExitCode(), len(w.fake.Calls))
			}
		})
	}
}

// A path that only looks like a local one is no local path: a repository
// path with such a directory inside it, a URL, a word before the slash; and
// a path the PR's code names (a Dockerfile's /home/app, a /tmp file that is
// not on this machine) is a quote, in a review and in a reply alike.
func TestParseKeepsPathsThatAreNotLocal(t *testing.T) {
	for _, text := range []string{
		"`app/private/keys.rb` and `spec/fixtures/home/index.html` are repository paths.",
		"See https://example.com/tmp/report and https://example.com/Users/x.",
		"The job writes to /tmp without a name, and `Rails.root.join(\"tmp/cache\")` stays.",
		"lib/tasks/~/x is odd, a.b/home/x too.",
		"`WORKDIR /home/app` runs as root, and the job writes `/tmp/magnum-no-such-dir/cache/x.csv`.",
	} {
		if _, _, problems := Parse([]byte(review("COMMENT", text, `{"path":"app/x.rb","line":3,"body":`+strconv.Quote(text)+`}`)), opts()); len(problems) > 0 {
			t.Errorf("%q: problems %q", text, problems)
		}
		if _, problems := parseReplies([]byte(repliesFile(rep(1, "rebuttal", text))), opts()); len(problems) > 0 {
			t.Errorf("reply %q: problems %q", text, problems)
		}
	}
}

// 1 of 31 posted reviews named a scratch file of the judge's machine
// (/tmp/magnum11483/…): a /tmp path is refused when it is there at check
// time (as written, or without a :line suffix), in a review body, an inline
// comment and a reply; another path under the same directory passes.
func TestParseRefusesATmpPathOnlyWhenItIsHere(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "magnum-post-review-")
	if err != nil {
		t.Skipf("no /tmp here: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	file := filepath.Join(dir, "out.txt")
	if err := os.WriteFile(file, []byte("1 failure\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, text, path string }{
		{"the scratch file", "The run in `" + file + "` fails.", file},
		{"with a line", "It fails at " + file + ":12.", file + ":12"},
		{"the scratch directory", "Logs are in " + dir + "/.", dir + "/"},
	} {
		want := "body names the local path " + strconv.Quote(tc.path)
		if _, _, problems := Parse([]byte(review("COMMENT", tc.text)), opts()); !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, want) }) {
			t.Errorf("%s: body problems %q, want %q", tc.name, problems, want)
		}
		if _, _, problems := Parse([]byte(review("COMMENT", "x", `{"path":"app/x.rb","line":3,"body":`+strconv.Quote(tc.text)+`}`)), opts()); !slices.Contains(problems, "comments[0]: "+localPathProblem(tc.text)) || !strings.Contains(strings.Join(problems, ""), want) {
			t.Errorf("%s: comment problems %q", tc.name, problems)
		}
		if _, problems := parseReplies([]byte(repliesFile(rep(1, "rebuttal", tc.text))), opts()); !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, "replies[0]: "+want) }) {
			t.Errorf("%s: reply problems %q", tc.name, problems)
		}
	}
	gone := "It writes " + filepath.Join(dir, "gone", "x.csv") + " and " + dir + "-gone/y."
	if _, _, problems := Parse([]byte(review("COMMENT", gone)), opts()); len(problems) > 0 {
		t.Errorf("a /tmp path not on this machine: problems %q", problems)
	}
}

// Off macOS the judge's checkouts and scratch files live under the user's
// home (/home/<user>, or wherever its passwd entry puts it), which
// localPathRe's /Users does not name: a path under it, or the home itself,
// is refused there; another user's home and a path that only starts alike
// pass, and on macOS the home is left to /Users.
func TestParseRefusesThePathOfTheUsersHomeOffMacOS(t *testing.T) {
	t.Setenv("HOME", "/srv/alice")
	for _, text := range []string{"/srv/alice/src/app/x.rb", "/srv/alice"} {
		if got := localPath("It fails in " + text + "."); got != "" {
			t.Errorf("on macOS %q names the local path %q", text, got)
		}
	}
	t.Cleanup(execx.SetHostOS("linux"))
	for _, tc := range []struct{ text, path string }{
		{"It fails at /srv/alice/src/app/x.rb:3.", "/srv/alice/src/app/x.rb:3"},
		{"The checkout `/srv/alice/work/example.review3/`", "/srv/alice/work/example.review3/"},
		{"Everything is under /srv/alice.", "/srv/alice"},
	} {
		want := "body names the local path " + strconv.Quote(tc.path)
		if _, _, problems := Parse([]byte(review("COMMENT", tc.text)), opts()); !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, want) }) {
			t.Errorf("%q: problems %q, want %q", tc.text, problems, want)
		}
		if _, problems := parseReplies([]byte(repliesFile(rep(1, "rebuttal", tc.text))), opts()); !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, "replies[0]: "+want) }) {
			t.Errorf("%q in a reply: problems %q", tc.text, problems)
		}
	}
	for _, text := range []string{"The image runs as /srv/app/bin/rails.", "It copies /srv/alicex/y.", "See lib/srv/alice/x.rb."} {
		if got := localPath(text); got != "" {
			t.Errorf("%q names the local path %q", text, got)
		}
	}
}

// Review slots can live on a mounted volume (/Volumes/<disk>/…), so a
// path there that is on this machine is a checkout path of the judge's and
// is refused, in a review and in a reply; a /Volumes path the PR's code
// names and this machine lacks is a quote.
func TestParseRefusesAVolumesPathOnlyWhenItIsHere(t *testing.T) {
	slot := "/Volumes/Work/Projects/example.review3"
	was := exists
	exists = func(path string) bool { return path == slot || strings.HasPrefix(path, slot+"/") }
	t.Cleanup(func() { exists = was })
	text := "It fails at " + slot + "/app/x.rb:3."
	want := "body names the local path " + strconv.Quote(slot+"/app/x.rb:3")
	if _, _, problems := Parse([]byte(review("COMMENT", text)), opts()); !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, want) }) {
		t.Errorf("a slot path on a volume: problems %q, want %q", problems, want)
	}
	if _, problems := parseReplies([]byte(repliesFile(rep(1, "rebuttal", text))), opts()); !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, "replies[0]: "+want) }) {
		t.Errorf("a slot path on a volume in a reply: problems %q", problems)
	}
	quote := "The script copies to /Volumes/Backup/app/x.rb when the disk is mounted."
	if _, _, problems := Parse([]byte(review("COMMENT", quote)), opts()); len(problems) > 0 {
		t.Errorf("a /Volumes path not on this machine: problems %q", problems)
	}
}

// The run marker is appended as the body's last line when the body lacks
// it, and only then: a rerun with the marker in place leaves the body as is.
func TestParseAppendsTheRunMarkerOnce(t *testing.T) {
	marker := "<!-- magnum:run=" + runID + " head=d4e5f6a -->"
	r, appended, problems := Parse([]byte(review("COMMENT", "Fix 1 problem before merging.\n")), opts())
	if len(problems) > 0 || !appended || r.Body != "Fix 1 problem before merging.\n\n"+marker {
		t.Fatalf("body %q appended %v problems %q", r.Body, appended, problems)
	}
	again, appended, _ := Parse([]byte(review("COMMENT", r.Body)), opts())
	if appended || again.Body != r.Body || strings.Count(again.Body, "magnum:run=") != 1 {
		t.Fatalf("second pass: body %q appended %v", again.Body, appended)
	}
	// Another run's id that merely starts with this one's is not the marker.
	longer := review("COMMENT", "x\n<!-- magnum:run="+runID+"0 head=d4e5f6a -->")
	if _, appended, _ := Parse([]byte(longer), opts()); !appended {
		t.Error("the marker of run …70 was taken for run …7")
	}
}

// Sides default to RIGHT and a multi-line comment's start side to its side,
// so the request names both.
func TestParseFillsInSides(t *testing.T) {
	r, _, problems := Parse([]byte(review("COMMENT", "x", comment("app/x.rb", 14, `"start_line":12`), comment("app/x.rb", 14, `"side":"LEFT"`))), opts())
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if c := r.Comments[0]; c.Side != SideRight || c.StartSide != SideRight {
		t.Errorf("first comment sides = %q, %q", c.Side, c.StartSide)
	}
	if c := r.Comments[1]; c.Side != SideLeft || c.StartSide != "" {
		t.Errorf("second comment sides = %q, %q", c.Side, c.StartSide)
	}
}

func TestParsePatchReadsHunksOnBothSides(t *testing.T) {
	fd, ok := parsePatch(appPatch + "\n@@ -80 +81,0 @@\n-gone")
	if !ok {
		t.Fatal("no hunk")
	}
	if got := strings.Join(fd.valid(SideRight), " "); got != "10-16 40-45" {
		t.Errorf("RIGHT = %s", got)
	}
	if got := strings.Join(fd.valid(SideLeft), " "); got != "10-15 39-43 80" {
		t.Errorf("LEFT = %s", got)
	}
	if _, ok := parsePatch("Binary files a/logo.png and b/logo.png differ"); ok {
		t.Error("a binary diff has hunks")
	}
}

// A round that cannot approve (the judge gates of spec 09: its prompt's
// no_findings_event is COMMENT, which post_review passes as
// --no-findings-event COMMENT) refuses a review file whose event is
// APPROVE with status invalid, exit 2 and nothing sent to GitHub, so the
// judge rewrites it; COMMENT and REQUEST_CHANGES go on to the post. A round
// whose event is APPROVE, and a line without the flag, take every event.
func TestARoundThatCannotApproveRefusesAnApproveOnly(t *testing.T) {
	commentOnly := opts()
	commentOnly.NoFindingsEvent = EventComment
	_, _, problems := Parse([]byte(review(EventApprove, "No problems found. LGTM :shipit:")), commentOnly)
	if len(problems) != 1 || !strings.Contains(problems[0], "this round cannot approve, its no-findings event is COMMENT") ||
		!strings.Contains(problems[0], "post a clean verdict as COMMENT") {
		t.Fatalf("problems = %q, want the refused APPROVE naming the round's event", problems)
	}
	w := newWorld(t)
	out := w.run(commentOnly, review(EventApprove, "No problems found. LGTM :shipit:"))
	if out.Status != StatusInvalid || out.ExitCode() != 2 || len(w.fake.Calls) != 0 {
		t.Fatalf("Run: status %s exit %d after %d calls, want invalid, 2, none", out.Status, out.ExitCode(), len(w.fake.Calls))
	}
	for _, ev := range []string{EventComment, EventRequestChanges} {
		if _, _, problems := Parse([]byte(review(ev, "Blocking: 1 problem must be fixed before merging.")), commentOnly); len(problems) > 0 {
			t.Errorf("%s with --no-findings-event COMMENT: problems %q", ev, problems)
		}
	}
	approves := opts()
	approves.NoFindingsEvent = EventApprove
	for _, o := range []Options{approves, opts()} {
		if _, _, problems := Parse([]byte(review(EventApprove, "No problems found. LGTM :shipit:")), o); len(problems) > 0 {
			t.Errorf("APPROVE with no-findings event %q: problems %q", o.NoFindingsEvent, problems)
		}
	}
	odd := opts()
	odd.NoFindingsEvent = "REQUEST_CHANGES"
	if err := odd.Check(); err == nil || !strings.Contains(err.Error(), `the no-findings event "REQUEST_CHANGES" is not APPROVE or COMMENT`) {
		t.Fatalf("Check of no-findings event REQUEST_CHANGES: %v", err)
	}
}

// The judge writes a finding's Fix in either form the skill shows: its text
// on the head's line, or under it. Posted, the head is always on a line of
// its own, so every review reads the same.
func TestParsePutsTheHeadOfAFixOnALineOfItsOwn(t *testing.T) {
	const want = "**[P2] wrong total**\n\nThe sum skips the tax.\n\n**Fix**\n\nAdd the tax before the discount."
	for name, body := range map[string]string{
		"text on the head's line": "**[P2] wrong total**\n\nThe sum skips the tax.\n\n**Fix** Add the tax before the discount.",
		"a colon after the head":  "**[P2] wrong total**\n\nThe sum skips the tax.\n\n**Fix**: Add the tax before the discount.",
		"a colon in the head":     "**[P2] wrong total**\n\nThe sum skips the tax.\n\n**Fix:** Add the tax before the discount.",
		"already on its own line": want,
	} {
		t.Run(name, func(t *testing.T) {
			r, _, problems := Parse([]byte(review("COMMENT", body, comment("app/x.rb", 14, fmt.Sprintf(`"body":%q`, body)))), opts())
			if len(problems) > 0 {
				t.Fatal(problems)
			}
			if got := r.Comments[0].Body; got != want {
				t.Errorf("comment body = %q, want %q", got, want)
			}
			if !strings.HasPrefix(r.Body, want+"\n\n") {
				t.Errorf("review body = %q, want it to start with %q", r.Body, want)
			}
		})
	}
}

// A reproduction or a suggestion may quote a Fix line: code in a fenced
// block is posted as the judge wrote it, as is a Fix inside a sentence.
func TestParseLeavesAFixLineInAFencedBlockAsItIs(t *testing.T) {
	for _, body := range []string{
		"**Reproduce**\n\n```md\n**Fix** inline in the sample\n```\n\n**Fix**\n\nKeep the sample.",
		"**Reproduce**\n\n~~~md\n**Fix**: inline in the sample\n~~~\n\n**Fix**\n\nKeep the sample.",
		"The comment's **Fix** names no line.",
	} {
		r, _, problems := Parse([]byte(review("COMMENT", "x", comment("app/x.rb", 14, fmt.Sprintf(`"body":%q`, body)))), opts())
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		if got := r.Comments[0].Body; got != body {
			t.Errorf("comment body = %q, want it unchanged: %q", got, body)
		}
	}
}

// A judge can forget the closing mark of a finding's bold title (all four
// findings of one review of 2026-12-22), and GitHub then shows the stars.
// The title is closed at the end of its line; its words stay the same, so
// what reads a title without its marks reads what it read before.
func TestAnUnclosedFindingTitleIsClosed(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"with text below":              {"**[P2] A pipe drops the cell\n\nThe row splits.", "**[P2] A pipe drops the cell**\n\nThe row splits."},
		"the title alone":              {"**[P2] A pipe drops the cell", "**[P2] A pipe drops the cell**"},
		"blanks at the line's end":     {"**[P2] A pipe drops the cell  \r\n\r\nThe row splits.", "**[P2] A pipe drops the cell**  \r\n\r\nThe row splits."},
		"bold text right below":        {"**[P3] A pipe drops the cell\n**Fix** the split.", "**[P3] A pipe drops the cell**\n**Fix**\n\nthe split."},
		"a mark in the title's code":   {"**[P2] The `**Fix**` head is dropped\n\nx", "**[P2] The `**Fix**` head is dropped**\n\nx"},
		"code of two backticks":        {"**[P2] The ``a ` **`` head is dropped\n\nx", "**[P2] The ``a ` **`` head is dropped**\n\nx"},
		"emphasis at the title's end":  {"**[P2] The cell is *lost*\n\nx", "**[P2] The cell is *lost***\n\nx"},
		"bold text in a later section": {"**[P2] A pipe drops the cell\n\nThe row splits.\n\n**Fix**\n\nEscape it.", "**[P2] A pipe drops the cell**\n\nThe row splits.\n\n**Fix**\n\nEscape it."},
	} {
		if got := parsedComment(t, tc.body); got != tc.want {
			t.Errorf("%s: posted %q, want %q", name, got, tc.want)
		}
	}
}

// A title that is closed, in its line or in the next, and a first line that
// is no finding's title are posted byte for byte.
func TestAClosedFindingTitleStaysAsItIs(t *testing.T) {
	for _, body := range []string{
		"**[P2] A pipe drops the cell**\n\nThe row splits.",
		"**[P2] A pipe drops the cell**  \n\nThe row splits.",
		"**[P2]** A pipe drops the cell\n\nThe row splits.",
		"**[P2] A pipe drops the cell** (optional, no reply needed)\n\nThe row splits.",
		"**[P2] A pipe\ndrops the cell**\n\nThe row splits.",
		"**[P2] A stray ` before the close**\n\nThe row splits.",
		"**Simplification** (keeps behavior: apply it, or reply with the risk)\n\nInline it.",
		"**Simplification (keeps behavior\n\nInline it.",
		"The row splits.\n\n**[P2] quoted from the last review\n\nx",
		"[P2] A pipe drops the cell\n\nThe row splits.",
	} {
		if got := parsedComment(t, body); got != body {
			t.Errorf("posted %q, want it unchanged: %q", got, body)
		}
	}
}

// parsedComment is the body Parse gives a review's one comment of body.
func parsedComment(t *testing.T, body string) string {
	t.Helper()
	r, _, problems := Parse([]byte(review("COMMENT", "x", comment("app/x.rb", 14, fmt.Sprintf(`"body":%q`, body)))), opts())
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	return r.Comments[0].Body
}
