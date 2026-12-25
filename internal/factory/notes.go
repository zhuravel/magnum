package factory

// What the factory's notes in the threads of your own PRs share: the seen
// notes (seen_notes.go) and the push notes (push_notes.go). Each is a pass
// of the tick over the PRs' work, reads magnum's registry before GitHub,
// posts on what magnum's poll has read, and keeps a record in the PR
// work's folder.

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// notesOff reports whether no note goes out in this tick: a daemon that
// reads no threads, [factory] fix off, or a drain.
func (e *Engine) notesOff() bool {
	return e.d.Fixes == nil || e.d.Threads == nil || !e.cfg.Factory.Fixes() || e.drainsHeld()
}

// readNotes is the notes' record at path; the zero record for none, and for
// one that cannot be read: the threads themselves say which hold a note.
func readNotes[T any](path string) T {
	var rec T
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &rec) != nil {
		var none T
		return none
	}
	return rec
}

// writeNotes writes the notes' record rec to path, whose folder is there.
func writeNotes[T any](path string, rec T) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, b, 0o600)
}

// notesPolled is up to when magnum's poll of watch has read GitHub, as the
// tick's pass has it: a poll that began after a whole interval before the
// last good one's answer has ended, so GitHub up to then is in the
// registry. ok is false while the poll is behind (pollBehind, the look's
// own check: with the review daemon down or its polls failing, magnum's row
// of a PR may not show what happened on GitHub).
func (e *Engine) notesPolled(watch *config.Watch, pass lookPass, now time.Time) (polled time.Time, ok bool) {
	if e.pollBehind(pass, *watch, now) {
		return time.Time{}, false
	}
	return pass.polls[strings.ToLower(watch.Owner)].LastOK.Add(-e.cfg.Daemon.PollInterval.Duration), true
}

// notesLook reads what magnum's registry holds of PR work w's PR for the
// pass called what, and its author (Account form); ok says that its threads
// may get notes at all: the factory fixes it under the flip its work
// imported, GitHub has it open, and it is your own and not muted. A read
// that fails gives the PR no notes in this tick.
func (e *Engine) notesLook(ctx context.Context, what string, w registry.PRWork) (look FixLook, author string, ok bool) {
	look, err := e.d.Fixes.FixLook(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	if err != nil {
		e.log.Info(what+": no look at the PR in this tick", "work", w.ID, "err", err)
		return FixLook{}, "", false
	}
	pr := look.PR
	if !look.Found || !look.HasOwner || !look.Owner.Factory() || !w.FlippedAt.Equal(look.Owner.At) || pr.GHState != store.GHOpen || pr.Muted {
		return look, "", false
	}
	login := store.Deref(pr.AuthorLogin)
	return look, github.Account(login, store.Deref(pr.AuthorType)), login != "" && e.cfg.SelfMatch()(login)
}

// notesThreads reads PR work w's review threads for the pass called what
// (op labels the call) as its watch's poll identity, under the fix lane's
// bound, whether GitHub listed them all, and the PR's head as that answer
// shows it ("" when it moved meanwhile). A read that fails is logged,
// and one that shows a comment magnum's poll has not read yet (a reply its
// row of the PR does not show) gives no threads either (ok false): the
// caller waits seenNoteRetry. A comment is unread when it is newer than
// what the watch's last good poll covers (polled), or newer than GitHub's
// updatedAt in the row (shown). The second holds where the first does not:
// the poll record is the radar's, which GitHub can answer while the read of
// the PRs' details fails, and then the row stays as it was; its updatedAt
// moves only with a details read, and is GitHub's clock, as a comment's
// time is. A row with no such time shows nothing.
func (e *Engine) notesThreads(ctx context.Context, what, op string, w registry.PRWork, polled, shown time.Time) (threads []github.Thread,
	head string, complete, ok bool) {
	owner, name, _ := strings.Cut(w.Repo, "/")
	rd, _, err := e.threadReader(w)
	if err == nil {
		rctx, cancel := context.WithTimeout(github.WithOp(ctx, op), e.fixReadFor())
		defer cancel()
		threads, head, complete, err = rd.ReviewThreadsAtHead(rctx, owner, name, w.Number)
	}
	if err != nil {
		e.log.Warn(what+": read the PR's review threads", "work", w.ID, "err", textx.Clip(oneLine(err.Error()), 300))
		return nil, "", false, false
	}
	unread := func(c github.ThreadComment) bool { return c.CreatedAt.After(polled) || c.CreatedAt.After(shown) }
	if slices.ContainsFunc(threads, func(t github.Thread) bool { return slices.ContainsFunc(t.AllComments(), unread) }) {
		return nil, "", false, false
	}
	return threads, head, complete, true
}
