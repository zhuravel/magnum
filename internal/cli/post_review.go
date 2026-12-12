package cli

// `magnum post-review`: the judge's posting tool (internal/postreview). The
// judge runs the line its <magnum> block names (post_review); the command
// needs nothing but its flags, gh and git in the checkout.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/postreview"
)

const postReviewUsage = "post-review --repo OWNER/NAME --pr N --head SHA --run-id ID --login LOGIN [--former-login LOGIN]... " +
	"[--gh-config-dir DIR] [--dry-run | --hold] [--local-base SHA] [--no-findings-event APPROVE|COMMENT] (--review FILE | --replies FILE)"

// postReviewRunner runs gh and git for post-review; tests replace it.
var postReviewRunner = func() execx.Runner { return &execx.Real{} }

type postReviewOpts struct {
	repo, head, runID, login, ghDir, localBase, review, replies, noFindings string
	number                                                                  int
	former                                                                  []string
	dryRun, hold                                                            bool
}

func newPostReviewCmd(c *Context) *cobra.Command {
	var o postReviewOpts
	cmd := newCommand(groupAct, postReviewUsage, "post the judge's review, or its replies in the review threads: check, post once, read back (for the judge)",
		"For the judge's pane: magnum's judge runs the post_review line of its <magnum> block, with every flag filled in, "+
			"after writing its review to the --review file as JSON: {\"event\":\"COMMENT|REQUEST_CHANGES|APPROVE\",\"body\":\"…\","+
			"\"comments\":[{\"path\":\"app/x.rb\",\"line\":42,\"side\":\"RIGHT\",\"start_line\":40,\"start_side\":\"RIGHT\",\"body\":\"…\"}]}. "+
			"Give exactly one of --review and --replies.\n\n"+
			"It checks the file (the event, the bodies and their length, sides, start_line before line; no magnum footer) and appends "+
			"the run's marker to the body when it lacks it; checks every inline comment's lines against the pull request's diff "+
			"as GitHub shows it (a file without a patch against git diff in the current directory; a line nothing can check is "+
			"kept); looks for a review by --login (or a --former-login) that already carries the marker and then posts nothing; "+
			"else posts the review once on --head (JSON on gh's stdin), retrying a refused self-verdict as COMMENT, and reads it "+
			"back. --dry-run posts nothing and prints the planned review; --local-base (a blind replay, with --dry-run) checks the "+
			"lines against git diff <SHA> <head> and reads nothing from GitHub. --hold (a strict round whose review asks for a split, "+
			"a new start or a product decision) checks the review as a post does, then keeps the planned review for the operator in "+
			postreview.HeldReviewFile+" beside the --review file and posts nothing (status held, the file's path in held_review); "+
			"the daemon posts it on the operator's key (the board's P) with this line without --hold and "+postreview.PostHeldEnv+
			" naming the run, and the line without --hold refuses, exit 1, to post a review held for its run anywhere else. --gh-config-dir is the identity's gh config "+
			"(empty: your own gh login). --no-findings-event is the round's no_findings_event: with COMMENT the round cannot "+
			"approve, so a review whose event is APPROVE is refused (exit 2) and REQUEST_CHANGES and COMMENT go out as usual; "+
			"without it any event goes.\n\n"+
			"--replies is the replies-only mode, for a round whose head is unchanged since magnum's review and where the authors "+
			"answered its threads: instead of a new review the judge answers in the threads, writing the --replies file as JSON: "+
			"{\"replies\":[{\"comment_id\":123,\"kind\":\"ack|rebuttal|answer\",\"body\":\"…\"}]} (an empty list is valid). "+
			"comment_id is the thread's first comment (threads_file's comment_id); the kind is ack (a reason the judge accepts), "+
			"rebuttal (it keeps the finding) or answer (to a question); one reply per thread. It checks the file (the kinds, "+
			"non-empty bodies within GitHub's limit, one reply per comment_id, no magnum marker of your own), reads the review "+
			"threads once and checks that each comment_id starts a thread on the pull request and that magnum has "+
			"not already rebutted twice there (a rebuttal carrying the marker counts, and so does an own reply with no marker "+
			"at all; after two it stops arguing in the thread and the operator takes over, so any new reply there is refused); "+
			"a reply to a thread another reviewer or the author started is skipped, since only threads of --login (or a "+
			"--former-login) are magnum's to answer, and the rest still go out. "+
			"Then it posts each reply on its thread as --login, in the file's order, its text followed by a blank line and the "+
			"hidden marker <!-- magnum:reply run=<run id> kind=<kind> -->, which the daemon verifies; a thread that already "+
			"holds a reply carrying this run's marker gets nothing more, so after an error run it again unchanged and only the "+
			"replies still missing go out. --dry-run posts nothing and prints the plan; --local-base is for a review's dry run "+
			"only and refused with --replies.\n\n"+
			"It prints one JSON object on stdout (status: posted, already_posted, replied, dry_run, held, invalid, invalid_anchors, "+
			"rejected, error or readback_mismatch, and its details; replies lists each reply posted, already posted or planned, "+
			"skipped lists each reply not posted because someone else started its thread, with the reason) "+
			"and one line on stderr. Exit 0: posted, already posted, replied (even with every reply skipped), a dry run or a hold; 2: fix the review or replies file "+
			"(the comments off the diff list the file's valid line ranges) and run it again; 1: anything else. It reads no "+
			"config and no registry, never talks to the daemon and writes no file but a hold's.",
		func(pos []string) int { return runPostReview(c, o, pos) })
	// The command needs no magnum layout: it runs wherever the judge's pane is.
	cmd.PersistentPreRunE = func(*cobra.Command, []string) error { return nil }
	// A flag error is magnum's line, not the judge's file: status error, exit 1.
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return exitCode(postReviewPrint(c, postreview.Outcome{Status: postreview.StatusError, Message: err.Error()}))
	})
	fs := cmd.Flags()
	fs.StringVar(&o.repo, "repo", "", "the pull request's repository, owner/name")
	fs.IntVar(&o.number, "pr", 0, "the pull request number")
	fs.StringVar(&o.head, "head", "", "the reviewed commit (head_sha): the review's commit")
	fs.StringVar(&o.runID, "run-id", "", "the round's run id (run_id): the marker the review carries")
	fs.StringVar(&o.login, "login", "", "the login the review must appear under (reviewer_login)")
	fs.StringArrayVar(&o.former, "former-login", nil, "a login this PR's reviews were posted as before (repeatable)")
	fs.StringVar(&o.ghDir, "gh-config-dir", "", "the identity's gh config directory (gh_config_dir; empty: your gh login)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "check everything, post nothing, print the planned review")
	fs.BoolVar(&o.hold, "hold", false, "check everything, post nothing, keep the planned review for the operator ("+postreview.HeldReviewFile+")")
	fs.StringVar(&o.localBase, "local-base", "", "with --dry-run: check the lines against git diff <SHA> <head>; read nothing from GitHub")
	fs.StringVar(&o.noFindings, "no-findings-event", "", "the round's no_findings_event (APPROVE or COMMENT): COMMENT refuses a review whose event is APPROVE")
	fs.StringVar(&o.review, "review", "", "the review file the judge wrote (JSON)")
	fs.StringVar(&o.replies, "replies", "", "the replies file the judge wrote (JSON): answer in the review threads instead of posting a review")
	_ = cmd.MarkFlagFilename("review", "json")
	_ = cmd.MarkFlagFilename("replies", "json")
	_ = cmd.MarkFlagDirname("gh-config-dir")
	return cmd
}

func runPostReview(c *Context, o postReviewOpts, pos []string) int {
	fail := func(format string, args ...any) int {
		return postReviewPrint(c, postreview.Outcome{Status: postreview.StatusError, Message: fmt.Sprintf(format, args...)})
	}
	if len(pos) > 0 {
		return fail("unexpected arguments: %s", strings.Join(pos, " "))
	}
	switch {
	case o.review != "" && o.replies != "":
		return fail("--review and --replies are exclusive: give exactly one")
	case o.review == "" && o.replies == "":
		return fail("give exactly one of --review (the review file) and --replies (the replies file)")
	case o.replies != "" && o.localBase != "":
		return fail("--local-base is for a review's dry run (--review) only")
	case o.replies != "" && o.hold:
		return fail("--hold is for a review (--review) only")
	}
	owner, name, ok := strings.Cut(o.repo, "/")
	if !ok {
		return fail("--repo %q is not owner/name", o.repo)
	}
	opts := postreview.Options{Owner: owner, Repo: name, Number: o.number, HeadSHA: o.head, RunID: o.runID,
		Login: o.login, FormerLogins: o.former, DryRun: o.dryRun, Hold: o.hold, LocalBase: o.localBase, NoFindingsEvent: o.noFindings}
	if err := opts.Check(); err != nil {
		return fail("%v", err)
	}
	if heldRefused(o) {
		return fail("this review waits for the operator: nothing was posted. Tell the operator that P on magnum's board posts it " +
			"(T there has you edit it); post nothing yourself")
	}
	file, what := o.review, "review"
	if o.replies != "" {
		file, what = o.replies, "replies"
	}
	data, err := os.ReadFile(file)
	if err != nil {
		// The judge did not write its file (or wrote it elsewhere): its input to fix.
		if errors.Is(err, os.ErrNotExist) {
			err = fmt.Errorf("no %s file at %s", what, file)
		}
		return postReviewPrint(c, postreview.Outcome{Status: postreview.StatusInvalid, Problems: []string{err.Error()}})
	}
	run := postReviewRunner()
	gh := &github.Client{Run: run}
	if o.ghDir != "" {
		gh.Env = map[string]string{"GH_CONFIG_DIR": o.ghDir}
	}
	ctx, stop := signalContext()
	defer stop()
	deps := postreview.Deps{GitHub: gh, Git: gitx.New(run), Dir: "."}
	if o.replies != "" {
		return postReviewPrint(c, postreview.RunReplies(ctx, deps, opts, data))
	}
	out := postreview.Run(ctx, deps, opts, data)
	if out.Status == postreview.StatusHeld {
		path, err := postreview.WriteHeld(filepath.Dir(o.review), opts, *out.PlannedReview)
		if err != nil {
			return fail("keep the held review: %v", err)
		}
		out.HeldReview = path
	}
	return postReviewPrint(c, out)
}

// heldRefused reports whether o, a review's post, would post the review a
// hold kept for its run (postreview.HeldFor): only the daemon posts it, on
// the operator's P, naming the run in postreview.PostHeldEnv; a hold
// again, a dry run and another run's line still run.
func heldRefused(o postReviewOpts) bool {
	return o.review != "" && !o.dryRun && !o.hold && os.Getenv(postreview.PostHeldEnv) != o.runID &&
		postreview.HeldFor(filepath.Dir(o.review), o.runID)
}

// postReviewPrint prints out as JSON on stdout and its summary on stderr,
// and returns its exit code.
func postReviewPrint(c *Context, out postreview.Outcome) int {
	out.Message = execx.Redact(out.Message)
	_ = writeJSON(c.Stdout, out)
	fmt.Fprintln(c.Stderr, "magnum post-review:", execx.Redact(out.Summary()))
	return out.ExitCode()
}
