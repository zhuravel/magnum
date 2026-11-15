package factory

// The other reviewers' open items a fixer's turn is handed (DECISIONS "The
// factory's fix loop reads the PR's threads"; the port of the engine's
// fix_external.go, whose file and writer moved into internal/fixwork with
// this, their first factory reader). As each cycle's prompt goes out (in
// the run's record, which the runtime calls once the start's holds passed,
// so a start that waits reads nothing), the lane reads the PR's review
// threads, its reviews and its conversation on GitHub as the PR's watch's
// poll identity, under the floor (checked before the runtime is called)
// and the read's bound (fix_threads.go), and writes fixwork.ExternalFile
// beside the turn's report (fixwork.ExternalOf: every unresolved thread
// another reviewer started, the review bodies and comments of others since
// your last word, only the repository's owners, members and collaborators
// and GitHub Apps counting as reviewers), which the fix prompt names. The
// file marks the items the loop leaves alone (fixwork.ExternalItems.
// Waiting: the loop's Waits, the change requests of a reviewer who pushed
// back and the threads of a call that waits for you, rule 9's items
// included), the threads that hold your decision on a call the fixer left
// you (fixerCalls), and the login the fixer posts as (Fixer: a fixer App's,
// else yours). A read that fails, or a file that cannot be written, leaves
// the file out (an earlier one there removed): the fixer works on magnum's
// findings alone, and fix.external says so, as the engine's job does; a
// read below the floor waits instead (threadsWait).

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/textx"
)

// externalRead is the lane's read of PR work w's other reviewers' items
// for a cycle (readExternal): the file's content, the comments outsiders
// wrote that it left out, the lists GitHub cut short (cut), the read's
// error (err: no file is written), and the look's part of the same lists
// (look, fixwork.LookReadOf: magnum's threads, the quiet markers, the
// threads a fixer resolved; fix_open_read.go).
type externalRead struct {
	items   fixwork.ExternalItems
	outside int
	cut     []string
	err     error
	look    fixwork.LookRead
}

// magnumLogins are the logins whose threads and replies on PR pr are
// magnum's (Account form; the engine's fixLogins): the login of the PR's
// identity (else its watch's), every watch's identity's, the PR's former
// logins, and the watch's fixer App's (config.Config.FixerLogins), whose
// fix-marked replies answer an item as a gh fixer's do.
func (e *Engine) magnumLogins(w registry.PRWork, pr FixPR) []string {
	var out []string
	add := func(l string) {
		if l != "" && !slices.ContainsFunc(out, func(x string) bool { return github.SameAccount(x, l) }) {
			out = append(out, l)
		}
	}
	login := func(name string) string {
		if id := e.cfg.IdentityByName(name); id != nil {
			return id.Login
		}
		return name
	}
	watch := e.cfg.WatchFor(w.Repo)
	name := pr.Identity
	if name == "" && watch != nil {
		name = watch.Identity
	}
	add(login(name))
	for _, x := range e.cfg.Watches {
		add(login(x.Identity))
	}
	for _, l := range e.formerLogins(pr) {
		add(l)
	}
	if watch != nil {
		for _, l := range e.cfg.FixerLogins(watch) {
			add(l)
		}
	}
	return out
}

// appFixer reports whether PR work w's fixer acts as a dedicated App of its
// own (the watch's fixer logins: config.Config.FixerLogins).
func (e *Engine) appFixer(w registry.PRWork) bool {
	watch := e.cfg.WatchFor(w.Repo)
	return watch != nil && len(e.cfg.FixerLogins(watch)) > 0
}

// readExternal reads PR pr's other reviewers' items for PR work w's cycle
// (the file's doc): the threads, the reviews and the conversation back to
// your last own word, one read of each as the poll identity under the
// read's bound, then fixwork.ExternalOf with the loop's calls (fixerCalls)
// and its cycles' spans with the handover (fixBusy, read under a gh fixer
// alone). It fills no Waits: writeExternal marks them.
func (e *Engine) readExternal(ctx context.Context, w registry.PRWork, pr FixPR, l fixLoop) externalRead {
	rd, _, err := e.threadReader(w)
	if err != nil {
		return externalRead{err: err}
	}
	rctx, cancel := context.WithTimeout(github.WithOp(ctx, opFixThreads), e.fixReadFor())
	defer cancel()
	owner, name, _ := strings.Cut(w.Repo, "/")
	threads, threadsComplete, err := rd.AllReviewThreads(rctx, owner, name, w.Number)
	if err != nil {
		return externalRead{err: err}
	}
	reviews, reviewsComplete, err := rd.AllReviews(rctx, owner, name, w.Number)
	if err != nil {
		return externalRead{err: err}
	}
	author := github.Account(pr.Author, pr.AuthorType)
	comments, complete, err := rd.IssueComments(rctx, owner, name, w.Number, func(c github.PRComment) bool {
		return github.SameAccount(github.Account(c.AuthorLogin, c.AuthorType), author) && fixwork.OwnWord(c.Body) // back to your last own word
	})
	if err != nil {
		return externalRead{err: err}
	}
	own := e.magnumLogins(w, pr)
	calls := e.fixerCalls(w, l)
	var busy func(time.Time) bool
	if len(calls) > 0 {
		busy = e.fixBusy(w, l)
	}
	look := fixwork.LookReadOf(fixwork.ExternalInput{Threads: threads, Reviews: reviews, Comments: comments, CommentsComplete: complete,
		Author: author, Own: own, Markers: e.cfg.Pipeline.QuietMarkers, Resolvers: own, AppFixer: e.appFixer(w), Calls: calls, Busy: busy})
	out := externalRead{items: look.Items, outside: look.Outside, look: look}
	if !threadsComplete {
		out.cut = append(out.cut, fmt.Sprintf("over %d review threads", github.MaxReviewThreads))
	}
	if !reviewsComplete {
		out.cut = append(out.cut, fmt.Sprintf("over %d reviews", github.MaxReviews))
	}
	if !complete {
		out.cut = append(out.cut, fmt.Sprintf("over %d comments since the author's last", github.MaxIssueComments))
	}
	return out
}

// writeExternal writes read, the other reviewers' items of PR work w's
// cycle, to fixwork.ExternalFile in dir, the turn's report's directory,
// with the loop's waiting marks (fixwork.ExternalItems.Waiting of l.Waits)
// and the login the fixer posts as (Fixer), and says so (fix.external, the
// counts and never a word of PR text): its path, and unread, what the fixer
// does not get of them ("not read (HTTP 502)", "not all read (over 1000
// review threads)", "" when it gets all). A read that failed, or a file
// that cannot be written, writes none and removes one an earlier run left
// there, with a fix.external warning.
func (e *Engine) writeExternal(ctx context.Context, w registry.PRWork, run *fixRun, l fixLoop, read externalRead, dir string) (path,
	unread string) {
	x := read.items.Waiting(l.Waits)
	x.Fixer = x.Author // a gh fixer posts as you
	if watch := e.cfg.WatchFor(w.Repo); watch != nil {
		if logins := e.cfg.FixerLogins(watch); len(logins) > 0 {
			x.Fixer = logins[0]
		}
	}
	path = filepath.Join(dir, fixwork.ExternalFile)
	err, cause := read.err, ""
	if err != nil {
		cause = fixwork.UnreadCause(err)
	} else if err = fixwork.WriteExternalFile(path, x); err != nil {
		cause = "their file could not be written"
	}
	key := workKey(w)
	if err != nil {
		if rerr := os.Remove(path); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			e.log.Warn("fix lane: remove an earlier external file", "work", w.ID, "err", rerr)
		}
		e.event(ctx, w.TaskID, "fix.external", registry.PhaseInfo, fmt.Sprintf("%s: could not list the other reviewers' open threads and comments; "+
			"%s answers magnum's findings alone: %s", key, run.role.Name, cause))
		return "", "not read (" + cause + ")"
	}
	if len(read.cut) > 0 {
		unread = "not all read (" + strings.Join(read.cut, ", ") + ")"
	}
	threads, conversation := x.Unanswered()
	msg := fmt.Sprintf("%s: %s: %s of other reviewers (%d unanswered), %s since the author's last (%d unanswered)", key,
		fixwork.ExternalFile, textx.Count(len(x.Threads), "open thread", "open threads"), threads,
		textx.Count(len(x.Conversation), "review body or comment", "review bodies and comments"), conversation)
	if read.outside > 0 {
		msg += fmt.Sprintf("; %s by people outside the repository left out", textx.Count(read.outside, "comment", "comments"))
	}
	if len(read.cut) > 0 {
		msg += "; not all read: " + strings.Join(read.cut, ", ")
	}
	e.event(ctx, w.TaskID, "fix.external", registry.PhaseInfo, msg)
	return path, unread
}

// handOthers writes the other reviewers' items of PR work w's cycle
// (readExternal's read) beside report, the turn's report, from the turn's
// record of the run before its prompt (writeExternal), and keeps what the
// fixer does not get of them in the loop's record (OthersUnread), for the
// cycle's fix.replied.
func (e *Engine) handOthers(ctx context.Context, w registry.PRWork, run *fixRun, l fixLoop, read externalRead, report string) string {
	path, unread := e.writeExternal(ctx, w, run, l, read, filepath.Dir(report))
	if cur, ok, err := e.readLoop(w); err == nil && ok && cur.OthersUnread != unread {
		cur.OthersUnread = unread
		if err := e.writeLoop(w, cur); err != nil {
			e.log.Warn("fix lane: record what the fixer did not get of the other reviewers' items", "work", w.ID, "err", err)
		}
	}
	return path
}

// othersWait is the wait of a cycle's start or prompt (what: "its start",
// "its prompt") whose read of the other reviewers' items failed while PR
// work w's poll identity now reads below the floor (threadsLow: GitHub
// refused the read for the rate limit, and the answer showed the budget
// spent, in magnum's record or the factory's own client's rate), said once
// (threadsWait): the run's record refuses it with the wait, so the runtime
// abandons the run with nothing sent and the start or prompt is tried
// again, its floor checked at each tick before the runtime is called, as
// the engine holds a fix whose read was rate limited (the port of
// fix_read_hold_test): the fixer is never prompted without the items a
// read at a budget that recovered would give it. A read that failed
// otherwise, or with the floor off, waits for nothing: the fixer answers
// magnum's findings alone (writeExternal says so).
func (e *Engine) othersWait(ctx context.Context, w registry.PRWork, read externalRead, what string) error {
	if read.err == nil || !e.threadsWait(ctx, w, what) {
		return nil
	}
	why, _ := e.threadsLow(ctx, w)
	return &runtime.WaitError{Who: "github budget", What: why}
}

// carryExternal copies the external file beside from, a paused run's
// report, beside to, the report of the run that goes on after the pause:
// the first prompt named the file, and the settle reads it beside the
// report it settles (dropFixerAnswered, the decisions, the carry's
// HeldOpen). No file there copies nothing.
func (e *Engine) carryExternal(w registry.PRWork, from, to string) {
	if from == "" || to == "" {
		return
	}
	x, ok := fixwork.ReadExternalFile(filepath.Dir(from))
	if !ok {
		return
	}
	if err := fixwork.WriteExternalFile(filepath.Join(filepath.Dir(to), fixwork.ExternalFile), x); err != nil {
		e.log.Warn("fix lane: carry the external file to the run after a pause", "work", w.ID, "err", err)
	}
}
