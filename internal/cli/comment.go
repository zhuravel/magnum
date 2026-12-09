package cli

// `magnum comment`: what a chat session writes on a pull request goes out
// as the watch's fixer GitHub App (postreview.RunComment), never as the
// operator's login: a comment, a reply in a review thread, a new title,
// review requests. It mints the App's token as the daemon does
// (app.NewIdentity, identity.App.Env) and records each post in the
// registry (comment.posted).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// commentUsage names no stdin redirect: the comment comes on stdin, as the
// help says (a "<" would read as a required argument).
const commentUsage = "comment <owner/repo#N|PR URL> [--reply-to ID] [--request-review LOGIN]... [--title TEXT] [--dry-run]"

// commentPostedKind is the event of each post (store.Event.Kind).
const commentPostedKind = "comment.posted"

// commentPaneEnv are the variables of the panes magnum comment refuses to
// run in: the review agents' and the staging resolver's (agentPaneEnv), the
// factory's agents' (MAGNUM_FACTORY_TASK, factory/runtime's paneEnv) and a
// PR's call liaison's (callPaneEnv). Their agents read a PR's or a ticket's
// text, which may steer them; the fixer posts with fix-reply and the judge
// with post-review.
var commentPaneEnv = append(append([]string{}, agentPaneEnv...), "MAGNUM_FACTORY_TASK", callPaneEnv)

// commentRunner runs gh for magnum comment, commentStdin is where it reads
// the comment, commentStdinTTY says whether that is a terminal, and
// commentOpenStore opens the registry (nil: there is none yet); tests
// replace them.
var (
	commentRunner    = func() execx.Runner { return &execx.Real{} }
	commentStdin     = func() io.Reader { return os.Stdin }
	commentStdinTTY  = func() bool { return app.Interactive(os.Stdin) }
	commentOpenStore = func(c *Context) (*store.Store, error) {
		if !fsx.Exists(c.Layout.DB()) {
			return nil, nil
		}
		return store.OpenWith(c.Layout.DB(), store.Options{BeforeMigrate: migrateGuard(c.Layout)})
	}
)

const commentLong = "Post on a pull request of a watched repository as the watch's fixer GitHub App (its fix_identity, " +
	"for example fixer-app[bot]), never as your own login or whatever gh is logged in as: for chat sessions and " +
	"scripts that write on GitHub for you. The comment comes on standard input (a pipe or a heredoc). Without flags " +
	"it is a comment on the pull request's conversation; --reply-to ID replies in the review thread of that review " +
	"comment (any comment of the thread), after checking that it is one of this pull request's; --title TEXT changes " +
	"the pull request's title; --request-review LOGIN (repeatable) asks that person for a review, again if they " +
	"reviewed already. With only --title or --request-review the comment may be left out. The pull request is " +
	"owner/repo#N or its URL.\n\n" +
	"magnum mints the App's installation token as it does for the fixer's panes, narrowed to the identity's " +
	"token_repositories, and writes it only to the App's own gh config (hosts.yml, mode 0600, in gh/<identity>, a " +
	"directory of mode 0700 under magnum's state dir, the one the fixer's panes read), even on --dry-run: it never " +
	"reaches the command line, stdout, stderr, the events or the registry. Before the first write it reads the App " +
	"(GET /app) and refuses a login of the identity that is not the App's <slug>[bot], the login GitHub shows its " +
	"posts by, naming the login to set. It refuses a repository magnum does not watch, a " +
	"watch without fix_identity, a fix_identity that is your gh identity or the App magnum reviews as, and a " +
	"repository outside the App's token_repositories, each naming the key to set; a comment that is empty, carries " +
	"a <!-- magnum: marker, names a local path or is longer than GitHub takes; a reply to a comment that is not this " +
	"pull request's; a title that " +
	"is empty, more than one line or longer than 256 characters; a login that is no person's (an App, a team, an @) " +
	"or the pull request's author; and a review agent's pane or a factory agent's.\n\n" +
	"A reply in a thread magnum's review started (by a watch's posting identity, any App, the pull request's own " +
	"identity or a former one, or its last reviewer) on a pull request you opened (its author is one of your logins: " +
	"your gh identities and every watch's posting identity) is your answer to magnum's finding: it goes out as the App " +
	"with a blank line and the fix marker <!-- magnum:fix --> appended, as the fixer's replies are, so magnum takes it " +
	"as the author's answer: its next poll starts a reply round, whose judge reads it and acks or rebuts. In a thread " +
	"where the fixer left you a call to decide, the reply is your decision: it closes the fixer's choice, and the dry " +
	"run and the post say \"this reply answers the fixer's open choice in this thread (<the call>): no fixer builds a " +
	"choice after it, so the change it names must be on the branch already\"; a declined call's won't fix or not a bug " +
	"is the very answer it asks for and says nothing. There it refuses, with nothing posted (on --dry-run too), a " +
	"reply while a fix runs on the pull request (magnum's fixer at work, or the factory's fix loop fixing, in local " +
	"review, pushing or holding its lease: the fixer's pane answers those threads itself; run the same line again once " +
	"it waits for its re-review or ends) and a registry of magnum's or the factory's it cannot read to tell. On a " +
	"colleague's pull request (its author is none of your logins) such a reply is refused: magnum would take the App's " +
	"reply there as that author's answer, so answer it on GitHub yourself. The same fix reply already there, the App's " +
	"or the one fix-reply posted as the pull request's author with the same words, gets nothing more.\n\n" +
	"Anywhere else it appends a blank line and <!-- magnum:comment -->, by which magnum knows the comment as its own: never your " +
	"word, never a reply that starts a review round or a fix loop; a reviewer's answer after it counts as usual. To " +
	"answer a review body or a comment on the conversation, start with a quote of its first line (\"> …\"), put the " +
	"remark's own link alone on the next line (its URL, ending in #pullrequestreview-N or #issuecomment-N, and " +
	"nothing else on that line), then a blank line and the answer: magnum then counts it answered. The same comment " +
	"already there with the marker and nobody else's comment after it (on the conversation, nobody else's review " +
	"either) gets nothing more, a title already so is not sent again and a login already asked is skipped, so after " +
	"an unclear failure run the same line with the same text again; the same comment there by another account than " +
	"the App is refused (delete it), so no run posts a second copy. Each post is recorded in magnum's registry " +
	"(comment.posted: the pull request, the App, the kind of post and its link, never the text). --dry-run checks " +
	"everything as the App, prints what it would post and as whom, and posts nothing.\n\n" +
	"It prints one JSON object on stdout (status: posted, already_posted, dry_run, invalid or error, with each part " +
	"and the problems) and one line on stderr. Exit 0: done (or, dry run, checked); 2: fix what the problems name " +
	"(the comment, the line or the config) and run it again, and when GitHub shows the comment by another account " +
	"than the App, do what the problem says; 1: anything else, it could not confirm everything went out: run the " +
	"same line with the same text again."

func newCommentCmd(c *Context) *cobra.Command {
	var replyTo int64
	var reviewers []string
	var title string
	var dryRun bool
	var cmd *cobra.Command
	cmd = newCommand(groupAct, commentUsage,
		"post a comment, a reply, a title or review requests on a PR as the watch's fixer GitHub App, never as you (for chat sessions)",
		commentLong,
		func(pos []string) int {
			o := commentFlags{replyTo: replyTo, reviewers: reviewers, dryRun: dryRun}
			if cmd.Flags().Changed("title") {
				o.title = &title
			}
			return runComment(c, o, pos)
		})
	cmd.ValidArgsFunction = completeFirst(c.completePRs)
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		// A wrong line: exit 2, never 1, which asks to run the same line again.
		problem := err.Error()
		if strings.Contains(problem, `"--reply-to" flag`) {
			problem += "; --reply-to takes the number id of a review comment (its databaseId), not a thread's node id"
		}
		return exitCode(commentInvalid(c, postreview.CommentOutcome{}, problem))
	})
	fs := cmd.Flags()
	fs.Int64Var(&replyTo, "reply-to", 0, "reply in the review thread of this review comment (any comment of the thread)")
	fs.StringArrayVar(&reviewers, "request-review", nil, "ask this person (a GitHub login) for a review; repeatable")
	fs.StringVar(&title, "title", "", "change the pull request's title to this")
	fs.BoolVar(&dryRun, "dry-run", false, "check everything as the App and print what it would do; post nothing")
	return cmd
}

// commentFlags are magnum comment's flags (title nil: not given).
type commentFlags struct {
	replyTo   int64
	reviewers []string
	title     *string
	dryRun    bool
}

// needsBody reports whether the line posts a comment whatever else it
// does: no flag, or --reply-to.
func (o commentFlags) needsBody() bool {
	return o.replyTo != 0 || (o.title == nil && len(o.reviewers) == 0)
}

func runComment(c *Context, f commentFlags, pos []string) int {
	if len(pos) != 1 {
		return commentInvalid(c, postreview.CommentOutcome{}, "give one pull request: owner/repo#N or its URL (usage: magnum "+commentUsage+")")
	}
	for _, k := range commentPaneEnv {
		if os.Getenv(k) != "" {
			return commentInvalid(c, postreview.CommentOutcome{}, fmt.Sprintf("run magnum comment from a chat session or your own terminal: "+
				"a review or factory agent's pane cannot post as the fixer App (%s is set); the fixer posts with magnum fix-reply", k))
		}
	}
	owner, repo, number, err := github.ParseRef(pos[0], "")
	if err != nil {
		return commentInvalid(c, postreview.CommentOutcome{}, fmt.Sprintf("%q names no pull request: give it as owner/repo#N or its URL", pos[0]))
	}
	named := postreview.CommentOutcome{PR: fmt.Sprintf("%s/%s#%d", owner, repo, number)}
	if err := c.LoadConfig(); err != nil {
		named.Status, named.Message = postreview.StatusError, "load the config: "+err.Error()
		return commentPrint(c, named)
	}
	full := owner + "/" + repo
	_, id, err := c.Config.CommentIdentity(full)
	if err != nil {
		return commentInvalid(c, named, err.Error())
	}
	login := id.Login
	o := postreview.CommentOptions{Owner: owner, Repo: repo, Number: number, ReplyTo: f.replyTo, RequestReviews: f.reviewers, Title: f.title,
		Login: login, Identity: id.Name, MagnumLogins: c.Config.MagnumThreadLogins(), Self: c.Config.SelfMatch(), DryRun: f.dryRun}
	base, ok := o.Check()
	if !ok {
		return commentPrint(c, base)
	}
	fail := func(format string, args ...any) int {
		out := base
		out.Status, out.Message = postreview.StatusError, fmt.Sprintf(format, args...)
		return commentPrint(c, out)
	}

	var text []byte
	if f.needsBody() || !commentStdinTTY() {
		if commentStdinTTY() {
			return commentInvalid(c, base, "pass the comment on standard input (a pipe or a heredoc)")
		}
		if text, err = io.ReadAll(io.LimitReader(commentStdin(), maxFixReplyRead)); err != nil {
			return fail("read the comment from standard input: %v", err)
		}
	}
	if out, ok := o.CheckText(text); !ok {
		return commentPrint(c, out)
	}

	st, err := commentOpenStore(c)
	if err != nil {
		return fail("open magnum's registry: %v", err)
	}
	if st != nil {
		defer st.Close()
	}
	ctx, stop := signalContext()
	defer stop()
	subject := "pr:" + full + fmt.Sprintf("#%d", number)
	var prID int64 // magnum's row of the PR, for the hold of a fix reply (0: none)
	if st != nil {
		r, err := st.RepoByFullName(ctx, full)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return fail("read magnum's registry: %v", err)
		default:
			// The registry's casing, as the PR's other events carry it.
			o.Owner, o.Repo, full = r.Owner, r.Name, r.FullName()
			base.PR = fmt.Sprintf("%s#%d", full, number)
			subject = fmt.Sprintf("pr:%s#%d", full, number)
			p, err := st.PRByRepoNumber(ctx, r.ID, number)
			switch {
			case errors.Is(err, store.ErrNotFound):
			case err != nil:
				return fail("read magnum's registry: %v", err)
			default:
				// The PR's own logins, as the poll and the threads file
				// take them for magnum's: its identity, its former ones,
				// its last reviewer.
				former, _, err := st.GetKV(ctx, engine.KVPRFormerIdentities(p.ID))
				if err != nil {
					return fail("read magnum's registry: %v", err)
				}
				o.MagnumLogins = c.Config.PRThreadLogins(p.Identity, engine.FormerIdentities(former))
				if p.LastReviewLogin != nil && *p.LastReviewLogin != "" {
					o.MagnumLogins = append(o.MagnumLogins, *p.LastReviewLogin)
				}
				prID = p.ID
			}
		}
	}
	o.Hold = commentHold(st, prID, c.Layout, full, number)

	src, gh := app.NewIdentity(c.Config, c.Layout, commentRunner(), *id)
	env, err := src.Env(ctx)
	if err != nil {
		return fail("mint a token of the App %s (identity %s); nothing posted: %v", login, id.Name, err)
	}
	gh.Env = env
	// The login GitHub shows the App's posts by, before the first write: a
	// wrong login (a typo, a block copied from another App) would let every
	// run post the comment again, since only the login's comments count as
	// already there.
	ap, ok := src.(*identity.App)
	if !ok {
		return fail("identity %s is no App; nothing posted", id.Name)
	}
	postsAs, err := ap.PostsAs(ctx)
	if err != nil {
		return fail("read the App of identity %s (GET /app); nothing posted: %v", id.Name, err)
	}
	if !github.SameAccount(postsAs, login) {
		return commentInvalid(c, base, fmt.Sprintf("the App's token posts as %s (GET /app), not as login %q of [[identity]] %s: "+
			"set login = %q for identity %s in config.toml and run the same line again; nothing posted", postsAs, login, id.Name, postsAs, id.Name))
	}

	rec := commentRecorder{st: st, subject: subject, full: full, number: number, identity: id.Name, login: login}
	out := postreview.RunComment(ctx, gh, o, text, func(p postreview.Posted) { rec.record(ctx, p) })
	out.Event = rec.note()
	return commentPrint(c, out)
}

// commentRecorder writes each post of magnum comment as an event of the
// PR in the registry; err is the first write that failed.
type commentRecorder struct {
	st              *store.Store
	subject, full   string
	number          int
	identity, login string
	err             error
	missing         bool // no registry: nothing recorded
}

// record writes p's event: the post's kind and link (a fix reply's with
// fix), never its text. A comment's goes out once (store.AppendEventOnce,
// by its id), so a retry that finds the comment records it if the first
// run could not.
func (r *commentRecorder) record(ctx context.Context, p postreview.Posted) {
	if r.st == nil {
		r.missing = true
		return
	}
	data := map[string]any{"repo": r.full, "number": r.number, "identity": r.identity, "login": r.login, "post": p.Kind, "url": p.URL}
	if p.CommentID != 0 {
		data["comment_id"] = p.CommentID
	}
	if p.Thread != 0 {
		data["thread"] = p.Thread
	}
	if len(p.Reviewers) > 0 {
		data["reviewers"] = p.Reviewers
	}
	if p.Fix {
		data["fix"] = true
	}
	level, as := "info", "as "+r.login
	if p.Author != "" {
		// GitHub shows the comment by someone else: the warning names whom.
		data["author"] = p.Author
		level, as = "warn", fmt.Sprintf("as %s, but GitHub shows it by %s", r.login, p.Author)
	}
	b, err := json.Marshal(data)
	if err != nil {
		r.err = cmp.Or(r.err, err)
		return
	}
	what := map[string]string{postreview.PostConversation: "a comment on the conversation", postreview.PostReply: "a reply in a review thread",
		postreview.PostTitle: "a new title", postreview.PostReviewRequest: "a review request of " + strings.Join(p.Reviewers, ", ")}[p.Kind]
	if p.Fix {
		what = "a fix reply in a thread magnum's review started"
	}
	ev := store.Event{Level: level, Subject: &r.subject, Kind: commentPostedKind, Message: fmt.Sprintf("magnum comment posted %s %s: %s", what, as, p.URL), Data: b}
	if p.CommentID != 0 {
		_, err = r.st.AppendEventOnce(ctx, ev, fmt.Sprintf("comment:%d", p.CommentID))
	} else {
		_, err = r.st.AppendEvent(ctx, ev)
	}
	if err != nil {
		r.err = cmp.Or(r.err, err)
	}
}

// note is the outcome's event note: "" when every post was recorded.
func (r *commentRecorder) note() string {
	switch {
	case r.err != nil:
		return "not recorded: " + execx.Redact(r.err.Error()) + ": run it again to record it"
	case r.missing:
		return "not recorded: magnum has no registry yet"
	}
	return ""
}

// commentPrint prints out as JSON on stdout and its summary on stderr, and
// returns its exit code.
func commentPrint(c *Context, out postreview.CommentOutcome) int {
	out.Message = execx.Redact(out.Message)
	_ = writeJSON(c.Stdout, out)
	line := out.Summary()
	if out.Event != "" {
		line += "; the registry: " + out.Event
	}
	fmt.Fprintln(c.Stderr, "magnum comment:", execx.Redact(line))
	return out.ExitCode()
}

// commentInvalid prints the refusal of a line the caller got wrong as
// invalid, exit 2: exit 1 would ask to run the same line once more.
func commentInvalid(c *Context, out postreview.CommentOutcome, problem string) int {
	out.Status, out.Problems = postreview.StatusInvalid, []string{execx.Redact(problem)}
	return commentPrint(c, out)
}
