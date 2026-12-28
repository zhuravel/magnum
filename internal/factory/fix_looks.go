package factory

// The settle's looks at the PR's threads on GitHub (DECISIONS "The
// factory's fix loop reads the PR's threads"; T4a.2's P3-5 port debt, the
// ports of the engine's dropFixerAnswered, nameUnmarkedReplies and
// decisionsLeft). Each reads the threads through the settle's one read
// (threadsOnce) and the external file beside the turn's report
// (fix_external.go); a read that fails names nothing and keeps every entry.
//
//   - Your replies without the fix marker: a reply in a review thread or
//     on the conversation made since the fixer's turn started, by you
//     under a gh fixer (which posts as you) or by one of magnum's logins,
//     with no magnum marker, is one magnum reads as your own word (the
//     retro learns from it, it answers a thread of the external file, and
//     on the conversation it moves your last own word); fix.unmarked names
//     each by its link, never its text. Your decisions the external file
//     handed the fixer are your own word, not the fixer's.
//   - The fixer's answers in other reviewers' threads: a fix the fixer
//     listed under Needs you as unanswered in a thread of the external
//     file that GitHub shows its reply in, made since the turn started,
//     asks nothing of you (the reply took though the fixer saw it fail).
//   - Your decisions: a decision the external file marked that GitHub
//     shows no reply of the fixer's in goes back under Needs you
//     (fixwork.DecisionsLeft), and fix.decisions says what it built.

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/textx"
)

// sinceTurn reports whether a comment (its author's login and __typename,
// and when it was made) is one the fixer of turn t could have posted: made
// since the turn started, by one of magnum's logins, or by you, whom a gh
// fixer posts as (the engine's sinceFixStart). A fixer App never posts as
// you, so under one your own replies during the turn are yours.
func (e *Engine) sinceTurn(w registry.PRWork, pr FixPR, t fixerTurn) func(login, typ string, at time.Time) bool {
	own := e.magnumLogins(w, pr)
	author := github.Account(pr.Author, pr.AuthorType)
	app := e.appFixer(w)
	started := t.Started
	return func(login, typ string, at time.Time) bool {
		a := github.Account(login, typ)
		return !at.Before(started) &&
			((!app && github.SameAccount(a, author)) || slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, a) }))
	}
}

// turnPR is the PR PR work w's loop runs on, as magnum's registry read it
// (zero when it cannot be read: the looks then know no author).
func (e *Engine) turnPR(ctx context.Context, w registry.PRWork) FixPR {
	if run, _ := e.fixRunOf(ctx, w); run != nil {
		return run.pr
	}
	return FixPR{}
}

// nameUnmarkedReplies names, in a fix.unmarked event, each reply of the
// fixer's turn t on PR work w without a magnum marker (the file's doc): in
// a review thread (read, the settle's one read) and on the conversation
// (one read back to the turn's start, under the read's bound). A read that
// fails names nothing of its part.
func (e *Engine) nameUnmarkedReplies(ctx context.Context, w registry.PRWork, t fixerTurn, read func() ([]github.Thread, error)) {
	if t.Started.IsZero() {
		return
	}
	pr := e.turnPR(ctx, w)
	decisions := map[string]bool{}
	if x, ok := fixwork.ReadExternalFile(filepath.Dir(t.Report)); ok {
		for _, d := range x.AllDecisions() {
			decisions[d.DecisionURL] = true
		}
	}
	asFixer := e.sinceTurn(w, pr, t)
	var urls []string
	if list, err := read(); err == nil {
		for _, th := range list {
			all := th.AllComments()
			for _, c := range all[min(1, len(all)):] { // replies only: the fixer starts no thread
				if asFixer(c.AuthorLogin, c.AuthorType, c.CreatedAt) && fixwork.OwnWord(c.Body) && (c.URL == "" || !decisions[c.URL]) {
					urls = append(urls, cmp.Or(c.URL, fmt.Sprintf("review comment %d", c.ID)))
				}
			}
		}
	}
	if rd, _, err := e.threadReader(w); err == nil {
		rctx, cancel := context.WithTimeout(github.WithOp(ctx, opFixThreads), e.fixReadFor())
		owner, name, _ := strings.Cut(w.Repo, "/")
		comments, _, err := rd.IssueComments(rctx, owner, name, w.Number, func(c github.PRComment) bool { return c.CreatedAt.Before(t.Started) })
		cancel()
		if err != nil {
			e.log.Warn("fix lane: the PR's conversation, for your replies without the fix marker", "work", w.ID, "err", err)
		}
		for _, c := range comments {
			if asFixer(c.AuthorLogin, c.AuthorType, c.CreatedAt) && fixwork.OwnWord(c.Body) {
				urls = append(urls, cmp.Or(c.URL, fmt.Sprintf("comment %d", c.ID)))
			}
		}
	}
	if n := len(urls); n > 0 {
		e.event(ctx, w.TaskID, "fix.unmarked", registry.PhaseInfo, fmt.Sprintf("%s: %s by the PR's author since the fixer started %s no fix "+
			"marker, so magnum reads %s as the author's own: %s", workKey(w), textx.Count(n, "reply", "replies"), textx.Plural(n, "carries", "carry"),
			textx.Plural(n, "it", "them"), strings.Join(urls, ", ")))
	}
}

// fixerRepliedIn are the threads, by their first comment's id, that read
// shows a fix-marked reply of the fixer's turn t in (sinceTurn), among the
// threads look keeps (nil: every thread); nil when the read fails.
func (e *Engine) fixerRepliedIn(w registry.PRWork, pr FixPR, t fixerTurn, read func() ([]github.Thread, error), look func(int64) bool) (map[int64]bool,
	bool) {
	threads, err := read()
	if err != nil {
		return nil, false
	}
	asFixer := e.sinceTurn(w, pr, t)
	return fixwork.FixerReplied(threads, look, func(c github.ThreadComment) bool {
		return postreview.IsFixReply(c.Body) && asFixer(c.AuthorLogin, c.AuthorType, c.CreatedAt)
	}), true
}

// dropFixerAnswered is entries, the fixer's "## Needs you" of turn t,
// without the fixes it says it did not answer in a thread of the external
// file that GitHub shows its reply in, made since the turn started (the
// file's doc), with a fix.external event that counts them.
func (e *Engine) dropFixerAnswered(ctx context.Context, w registry.PRWork, t fixerTurn, entries []string, read func() ([]github.Thread, error)) []string {
	x, ok := fixwork.ReadExternalFile(filepath.Dir(t.Report))
	if !ok {
		return entries
	}
	look := map[int64]bool{}
	for _, entry := range entries {
		if id, ok := fixwork.FixedInExternal(entry, x); ok {
			look[id] = true
		}
	}
	if len(look) == 0 {
		return entries
	}
	replied, ok := e.fixerRepliedIn(w, e.turnPR(ctx, w), t, read, func(root int64) bool { return look[root] })
	if !ok || len(replied) == 0 {
		return entries
	}
	kept := slices.DeleteFunc(slices.Clone(entries), func(entry string) bool {
		id, ok := fixwork.FixedInExternal(entry, x)
		return ok && replied[id]
	})
	n := len(entries) - len(kept)
	e.event(ctx, w.TaskID, "fix.external", registry.PhaseInfo, fmt.Sprintf("%s: the fixer left %s to you as fixed but unanswered in another "+
		"reviewer's thread; GitHub shows its reply there, so %s nothing", workKey(w), textx.Count(n, "finding", "findings"),
		textx.Plural(n, "it asks", "they ask")))
	return kept
}

// decisionsLeft is entries, the fixer's "## Needs you" of turn t, with each
// decision of yours that the external file beside its report handed the
// fixer and GitHub shows no reply of the fixer's in, made since the turn
// started, back under it (fixwork.DecisionsLeft), and the threads whose
// decisions it built; fix.decisions says so.
func (e *Engine) decisionsLeft(ctx context.Context, w registry.PRWork, t fixerTurn, entries []string, read func() ([]github.Thread, error)) ([]string,
	map[int64]bool) {
	x, ok := fixwork.ReadExternalFile(filepath.Dir(t.Report))
	if !ok {
		return entries, nil
	}
	decided := x.Decided() // a decision in a twin thread is to be built, or asked again, in both
	if len(decided) == 0 {
		return entries, nil
	}
	replied, _ := e.fixerRepliedIn(w, e.turnPR(ctx, w), t, read, nil)
	ds := make([]fixwork.Decision, 0, len(decided))
	for _, d := range decided {
		ds = append(ds, fixwork.Decision{CommentID: d.CommentID, Path: d.Path, Line: d.Line})
	}
	out, built, back := fixwork.DecisionsLeft(entries, ds, replied)
	said := "built none of your decisions"
	if n := len(built); n > 0 {
		said = "built your " + textx.Plural(n, "decision", "decisions") + " in " + textx.Count(n, "thread", "threads")
	}
	if back > 0 {
		said += "; " + textx.Count(back, "decision", "decisions") + " " + textx.Plural(back, "goes", "go") + " back to you"
	}
	e.event(ctx, w.TaskID, "fix.decisions", registry.PhaseInfo, fmt.Sprintf("%s: the fixer %s", workKey(w), said))
	return out, built
}
