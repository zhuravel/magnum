package factory

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// The push notes (push_notes.go; DECISIONS "A pushed commit that changes
// the lines of a reviewer's comment gets a note in its thread"), over a real
// git repository.

// pushFile is the file the reviewers comment on, twenty lines long.
const pushFile = "app/total.rb"

// pushNoteRig is the seen notes' rig with a repository of the PR example/app#7:
// master with pushFile, and the PR's branch with one commit (first), which
// changes line 10 and which the reviewers commented on an hour ago. Its
// work is queued behind [daemon] fix_max_active, no look decided on it, and
// magnum's review is of an older head.
type pushNoteRig struct {
	*seenRig
	run   *execx.Real
	dir   string
	first string
}

func newPushNoteRig(t *testing.T) *pushNoteRig {
	t.Helper()
	r := &pushNoteRig{seenRig: newSeenRig(t), run: rigGit(t.TempDir()), dir: t.TempDir()}
	r.git("init", "--quiet", "-b", "master")
	r.commit("base", t0.Add(-5*time.Hour), pushLines(nil))
	r.git("checkout", "--quiet", "-b", "fix-totals")
	r.first = r.commit("the PR", t0.Add(-2*time.Hour), pushLines(map[int]string{10: "ten"}))
	r.gitIn(r.dir)
	r.copies.mu.Lock()
	r.copies.fix.clone = r.dir
	r.copies.mu.Unlock()
	r.phase(registry.PRWorkQueued)
	return r
}

// gitIn makes the engine's git the real one.
func (r *pushNoteRig) gitIn(clone string) {
	r.deps.Git = gitx.New(r.run)
	r.e.d.Git = r.deps.Git
	r.copies.mu.Lock()
	r.copies.fix.clone = clone
	r.copies.mu.Unlock()
}

func (r *pushNoteRig) git(args ...string) string { return r.gitAt(time.Time{}, args...) }

func (r *pushNoteRig) gitAt(at time.Time, args ...string) string {
	r.t.Helper()
	cmd := execx.Cmd{Name: "git", Args: append([]string{"-C", r.dir}, args...)}
	if !at.IsZero() {
		d := at.Format(time.RFC3339)
		cmd.Env = map[string]string{"GIT_AUTHOR_DATE": d, "GIT_COMMITTER_DATE": d}
	}
	res, err := r.run.Run(r.ctx, cmd)
	if err != nil {
		r.t.Fatalf("git %v: %v", args, err)
	}
	return res.Out()
}

// pushLines is pushFile: line n says "line n", or what edit says.
func pushLines(edit map[int]string) string {
	var b strings.Builder
	for n := 1; n <= 20; n++ {
		if s, ok := edit[n]; ok {
			b.WriteString(s + "\n")
			continue
		}
		fmt.Fprintf(&b, "line %d\n", n)
	}
	return b.String()
}

// commit commits pushFile as body at at, on the branch checked out.
func (r *pushNoteRig) commit(msg string, at time.Time, body string) string {
	r.t.Helper()
	path := filepath.Join(r.dir, pushFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.git("add", ".")
	r.gitAt(at, "commit", "--quiet", "-m", msg)
	return r.git("rev-parse", "HEAD")
}

// merge merges master into the PR's branch at at.
func (r *pushNoteRig) merge(at time.Time) string {
	r.t.Helper()
	r.gitAt(at, "merge", "--quiet", "--no-ff", "--no-edit", "master")
	return r.git("rev-parse", "HEAD")
}

// pushed makes sha the PR's head, on GitHub too, which magnum's poll saw at at.
func (r *pushNoteRig) pushed(sha string, at time.Time) {
	r.edit(appPR, func(l *FixLook) {
		l.PR.HeadSHA, l.PR.HeadChangedAt, l.PR.ActivityAt, l.PR.GHUpdatedAt = sha, at, new(at), new(at)
	})
	r.githubHead(sha)
}

// githubHead makes sha the PR's head on GitHub alone.
func (r *pushNoteRig) githubHead(sha string) {
	r.gh.mu.Lock()
	defer r.gh.mu.Unlock()
	r.gh.heads[7] = sha
}

func (r *pushNoteRig) phase(phase string) {
	r.t.Helper()
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, phase, func(u *registry.PRWorkUpdate) { u.Set("cycle", 1) }); err != nil {
		r.t.Fatal(err)
	}
	r.w = r.work(r.w.ID)
}

// comment is the outdated thread rev-ann, a member, started on line 10 of
// pushFile at the PR's first commit, an hour ago.
func (r *pushNoteRig) comment(id int64) github.Thread {
	return github.Thread{ID: fmt.Sprintf("PRRT_%d", id), Path: pushFile, OriginalLine: 10, DiffSide: "RIGHT", SubjectType: "LINE", Outdated: true,
		CommentCount: 1,
		Comments: []github.ThreadComment{{ID: id, AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER",
			Body: "Ten is wrong here.", URL: fmt.Sprintf("%s#discussion_r%d", appPage, id), CreatedAt: t0.Add(-time.Hour), OriginalCommitOid: r.first}}}
}

// look runs the pass until git has nothing more to say, each after a poll.
func (r *pushNoteRig) look() {
	r.t.Helper()
	for range 3 {
		r.polled()
		r.e.pushNotes(r.ctx)
		r.e.waitBackground()
	}
}

// wantPushNotes fails unless the notes posted so far are want, by thread,
// each as the fixer App and once.
func (r *pushNoteRig) wantPushNotes(want map[int64]string) {
	r.t.Helper()
	got := map[int64]string{}
	for _, p := range r.gh.posted() {
		if p.identity != "fixer-app" || got[p.thread] != "" {
			r.t.Errorf("the note in thread %d went out as %q (one before: %q), want one as fixer-app", p.thread, p.identity, got[p.thread])
		}
		got[p.thread] = p.body
	}
	if !maps.Equal(got, want) {
		r.t.Errorf("the notes are %v, want %v", got, want)
	}
}

// pushNote is the note that names one commit.
func pushNote(sha string) string {
	return sha[:7] + ", pushed after this comment, changes these lines.\n\n<!-- magnum:push-note -->"
}

// fixPushed is the live case: a chat session pushed a fix of rev-ann's
// comment 30 minutes ago, and nobody answered the thread.
func (r *pushNoteRig) fixPushed() string {
	r.t.Helper()
	sha := r.commit("fix ten", t0.Add(-31*time.Minute), pushLines(map[int]string{10: "TEN"}))
	r.pushed(sha, t0.Add(-30*time.Minute))
	return sha
}

// The live case (2026-12-25): the fix of a person's blocking comment was
// pushed at 10:31, and the thread said nothing until 12:00, since the loop
// that answers it was queued behind the cap. The thread gets one note, with
// no review of the head and no CI, once, also after a restart and over a
// lost record; and to the fix loop the thread is what it was: unanswered,
// under the same key, with nothing started.
func TestAPushThatChangesACommentsLinesGetsOneNote(t *testing.T) {
	r := newPushNoteRig(t)
	sha := r.fixPushed()
	r.edit(appPR, func(l *FixLook) { l.Stands, l.PR.CIState = nil, new("") })
	r.gh.set(7, r.comment(701))
	external := func() fixwork.ExternalThread {
		t.Helper()
		read := r.e.readExternal(r.ctx, r.w, r.fixes.prs[appPR], fixLoop{})
		if read.err != nil || len(read.items.Threads) != 1 {
			t.Fatalf("the fixer's read of the threads: %+v, %v", read.items.Threads, read.err)
		}
		return read.items.Threads[0]
	}
	before := external()
	activity := r.details(appPR, r.fixes.looks[appPR]).ActivityAt
	r.look()
	want := map[int64]string{701: pushNote(sha)}
	r.wantPushNotes(want)
	if n := len(r.gh.thread(t, 7, 701).Comments); n != 2 {
		t.Fatalf("GitHub shows %d comments in the thread, want the comment and the note", n)
	}
	if after := external(); fmt.Sprint(after) != fmt.Sprint(before) || after.Answered || len(after.Comments) != 1 {
		t.Errorf("the thread after the note reads %+v, want it as before: %+v", after, before)
	}
	d := r.details(appPR, r.fixes.looks[appPR])
	if !d.ActivityAt.Equal(activity) {
		t.Errorf("the PR's activity moved from %s to %s: a note is none", activity, d.ActivityAt)
	}

	r.clock.Add(time.Hour)
	r.look()
	r.restart()
	r.look()
	if err := os.Remove(r.e.pushNotesPath(r.w)); err != nil {
		t.Fatal(err)
	}
	r.look()
	r.wantPushNotes(want)
	r.wantNoFix(registry.PRWorkQueued)
	if evs := r.events(0, "fix.push_notes"); len(evs) != 1 {
		t.Errorf("%d fix.push_notes events, want one", len(evs))
	}
}

// The note goes out from the daemon's own tick, with herdr down too: it
// needs no pane.
func TestTheTickPostsThePushNote(t *testing.T) {
	r := newPushNoteRig(t)
	r.phase(registry.PRWorkIdle)
	r.cfg.Pipeline.Autofix = config.AutofixNever // the loop off: the note needs none
	sha := r.fixPushed()
	r.gh.set(7, r.comment(701))
	for range 3 {
		r.tickAndWait()
	}
	r.wantPushNotes(map[int64]string{701: pushNote(sha)})
	r.wantNoFix(registry.PRWorkIdle)
}

// Every resting phase takes a note, and none does while a fixer's turn
// runs or its push goes out: it answers the threads itself.
func TestAPushNoteWaitsForAFixerAtWork(t *testing.T) {
	for phase, noted := range map[string]bool{registry.PRWorkIdle: true, registry.PRWorkQueued: true, registry.PRWorkHeld: true,
		registry.PRWorkReviewing: true, registry.PRWorkFixing: false, registry.PRWorkLocalReview: false, registry.PRWorkPushing: false} {
		t.Run(phase, func(t *testing.T) {
			r := newPushNoteRig(t)
			sha := r.fixPushed()
			r.gh.set(7, r.comment(701))
			r.phase(phase)
			r.look()
			want := map[int64]string{}
			if noted {
				want[701] = pushNote(sha)
			}
			r.wantPushNotes(want)
		})
	}
}

// A note says a commit of the PR's own changes the commented lines, so it
// goes out only when git proves that.
func TestOnlyACommitOfThePRThatChangesTheLinesGetsANote(t *testing.T) {
	later := t0.Add(-40 * time.Minute)
	for _, tc := range []struct {
		name string
		push func(r *pushNoteRig) (head string, named []string)
	}{
		{"a commit elsewhere in the file", func(r *pushNoteRig) (string, []string) {
			return r.commit("other", later, pushLines(map[int]string{10: "ten", 15: "x"})), nil
		}},
		{"lines added right before it", func(r *pushNoteRig) (string, []string) {
			return r.commit("above", later, strings.Replace(pushLines(map[int]string{10: "ten"}), "ten\n", "new\nten\n", 1)), nil
		}},
		{"a commit older than the comment", func(r *pushNoteRig) (string, []string) {
			return r.commit("early", t0.Add(-90*time.Minute), pushLines(map[int]string{10: "TEN"})), nil
		}},
		{"a merge of the base that changes them", func(r *pushNoteRig) (string, []string) {
			r.git("checkout", "--quiet", "master")
			r.commit("base's", later, pushLines(map[int]string{10: "base ten"}))
			r.git("checkout", "--quiet", "fix-totals")
			r.gitAt(later, "merge", "--quiet", "--no-edit", "-X", "theirs", "master")
			return r.git("rev-parse", "HEAD"), nil
		}},
		{"a merge of the base that moves them, then a commit where they were", func(r *pushNoteRig) (string, []string) {
			r.git("checkout", "--quiet", "master")
			r.commit("base's", later, "a\nb\nc\n"+pushLines(nil))
			r.git("checkout", "--quiet", "fix-totals")
			r.merge(later)
			return r.commit("line 7", later, "a\nb\nc\n"+pushLines(map[int]string{10: "ten", 7: "seven"})), nil
		}},
		{"a merge of the base that moves them, then a commit where they are", func(r *pushNoteRig) (string, []string) {
			r.git("checkout", "--quiet", "master")
			r.commit("base's", later, "a\nb\nc\n"+pushLines(nil))
			r.git("checkout", "--quiet", "fix-totals")
			r.merge(later)
			sha := r.commit("line 10", later, "a\nb\nc\n"+pushLines(map[int]string{10: "TEN"}))
			return sha, []string{sha}
		}},
		{"two commits", func(r *pushNoteRig) (string, []string) {
			one := r.commit("one", later, pushLines(map[int]string{10: "TEN"}))
			two := r.commit("two", later.Add(time.Minute), pushLines(map[int]string{10: "Ten"}))
			return two, []string{one, two}
		}},
		{"a force push that took the commented commit away", func(r *pushNoteRig) (string, []string) {
			r.git("reset", "--quiet", "--hard", "master")
			return r.commit("again", later, pushLines(map[int]string{10: "TEN"})), nil
		}},
		{"a file that was renamed", func(r *pushNoteRig) (string, []string) {
			r.git("mv", pushFile, "app/sum.rb")
			r.gitAt(later, "commit", "--quiet", "-m", "rename")
			return r.git("rev-parse", "HEAD"), nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPushNoteRig(t)
			head, named := tc.push(r)
			r.pushed(head, t0.Add(-30*time.Minute))
			r.gh.set(7, r.comment(701))
			r.look()
			want := map[int64]string{}
			switch len(named) {
			case 1:
				want[701] = pushNote(named[0])
			case 2:
				want[701] = named[0][:7] + " and " + named[1][:7] + ", pushed after this comment, change these lines.\n\n<!-- magnum:push-note -->"
			}
			r.wantPushNotes(want)
			if len(want) == 0 {
				n := r.gh.threadReads()
				r.look()
				if got := r.gh.threadReads(); got != n || n != 1 {
					t.Errorf("the threads were read %d times, then %d: a PR with nothing to note is read once until its row changes", n, got)
				}
			}
		})
	}
}

// Which threads: a reviewer's own, still waiting for a word of your side.
func TestAPushNoteGoesOnlyWhereAReviewerWaits(t *testing.T) {
	reply := func(login, typ, association, body string, at time.Time) func(th github.Thread) github.Thread {
		return func(th github.Thread) github.Thread {
			th.Comments = append(slices.Clone(th.Comments), github.ThreadComment{ID: th.Comments[0].ID + 50, AuthorLogin: login, AuthorType: typ,
				AuthorAssociation: association, Body: body, CreatedAt: at})
			th.CommentCount = len(th.Comments)
			return th
		}
	}
	root := func(login, typ, association string) func(th github.Thread) github.Thread {
		return func(th github.Thread) github.Thread {
			th.Comments[0].AuthorLogin, th.Comments[0].AuthorType, th.Comments[0].AuthorAssociation = login, typ, association
			return th
		}
	}
	early, late := t0.Add(-50*time.Minute), t0.Add(-29*time.Minute)
	for _, tc := range []struct {
		name  string
		edit  func(th github.Thread) github.Thread
		noted bool
	}{
		{"a bot reviewer's", root("coderabbitai", "Bot", "NONE"), true},
		{"the session answered it as the author", reply("zhuravel", "User", "OWNER", "Fixed.", early), false},
		{"the session answered it as the App", reply("fixer-app", "Bot", "NONE", "Fixed.\n\n<!-- magnum:comment -->", early), false},
		{"the reviewer answered back before the push", func(th github.Thread) github.Thread {
			th = reply("zhuravel", "User", "OWNER", "Why?", early)(th)
			return reply("rev-ann", "User", "MEMBER", "Because.", early.Add(time.Minute))(th)
		}, true},
		{"the reviewer wrote after the push", reply("rev-ann", "User", "MEMBER", "Still wrong.", t0.Add(-30*time.Minute)), false},
		{"an outsider wrote after it", reply("mallory", "User", "NONE", "+1", early), true},
		{"resolved", func(th github.Thread) github.Thread { th.Resolved = true; return th }, false},
		{"not outdated", func(th github.Thread) github.Thread { th.Outdated = false; return th }, false},
		{"an outsider's thread", root("mallory", "User", "NONE"), false},
		{"magnum's own thread", root("rev-ann", "Bot", "NONE"), false},
		{"the author's thread", root("zhuravel", "User", "OWNER"), false},
		{"on deleted lines", func(th github.Thread) github.Thread { th.DiffSide = "LEFT"; return th }, false},
		{"from a deleted line", func(th github.Thread) github.Thread { th.StartDiffSide, th.OriginalStartLine = "LEFT", 9; return th }, false},
		{"of a kind GitHub does not name", func(th github.Thread) github.Thread { th.SubjectType = ""; return th }, false},
		{"on a commit GitHub no longer names", func(th github.Thread) github.Thread { th.Comments[0].OriginalCommitOid = ""; return th }, false},
		{"on a commit the clone does not have", func(th github.Thread) github.Thread {
			th.Comments[0].OriginalCommitOid = strings.Repeat("d", 40)
			return th
		}, false},
		{"noted already, the record lost", reply("fixer-app", "Bot", "NONE", github.PushNote([]string{"abcdef1234"}), late), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPushNoteRig(t)
			sha := r.fixPushed()
			r.gh.set(7, tc.edit(r.comment(701)))
			r.look()
			want := map[int64]string{}
			if tc.noted {
				want[701] = pushNote(sha)
			}
			r.wantPushNotes(want)
		})
	}
}

// A reviewer's new word after a note, and a commit after that word, get a
// note of their own.
func TestEachWordOfAReviewerGetsItsOwnNote(t *testing.T) {
	r := newPushNoteRig(t)
	r.fixPushed()
	r.gh.set(7, r.comment(701))
	r.look()
	th := r.gh.thread(t, 7, 701)
	r.clock.Add(time.Hour)
	word := r.clock.Now().Add(-40 * time.Minute)
	th.Comments = append(slices.Clone(th.Comments), github.ThreadComment{ID: 99001, AuthorLogin: "rev-ann", AuthorType: "User",
		AuthorAssociation: "MEMBER", Body: "Still wrong.", CreatedAt: word})
	r.gh.set(7, th)
	r.look()
	if n := len(r.gh.posted()); n != 1 {
		t.Fatalf("%d notes after the new word with no push, want the first alone", n)
	}
	two := r.commit("again", word.Add(5*time.Minute), pushLines(map[int]string{10: "10"}))
	r.pushed(two, word.Add(6*time.Minute))
	r.look()
	posts := r.gh.posted()
	if len(posts) != 2 || posts[1].body != pushNote(two) {
		t.Fatalf("the notes are %+v, want a second that names the second commit alone", posts)
	}
}

// Which PRs and when.
func TestNoPushNoteOnAPRThatIsNotReadyForOne(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *pushNoteRig)
	}{
		{"a head younger than ten minutes", func(r *pushNoteRig) {
			r.edit(appPR, func(l *FixLook) { l.PR.HeadChangedAt = t0.Add(-9 * time.Minute) })
		}},
		{"a colleague's PR", func(r *pushNoteRig) { r.edit(appPR, func(l *FixLook) { l.PR.AuthorLogin = new("alice") }) }},
		{"a muted PR", func(r *pushNoteRig) { r.edit(appPR, func(l *FixLook) { l.PR.Muted = true }) }},
		{"a closed PR", func(r *pushNoteRig) { r.edit(appPR, func(l *FixLook) { l.PR.GHState = store.GHClosed }) }},
		{"a PR magnum fixes", func(r *pushNoteRig) {
			r.fixes.mu.Lock()
			delete(r.fixes.owners, appPR)
			r.fixes.mu.Unlock()
		}},
		{"a watch with no fixer App", func(r *pushNoteRig) {
			for i := range r.cfg.Watches {
				r.cfg.Watches[i].FixIdentity = "zhuravel"
			}
		}},
		{"an App that does not reach the repository", func(r *pushNoteRig) {
			r.cfg.IdentityByName("fixer-app").TokenRepositories = []string{"shop"}
		}},
		{"magnum's poll behind", func(r *pushNoteRig) {
			r.fixes.mu.Lock()
			r.fixes.passErr = errors.New("locked")
			r.fixes.mu.Unlock()
		}},
		{"[factory] fix off", func(r *pushNoteRig) { r.cfg.Factory.Fix = config.FactoryFixOff }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPushNoteRig(t)
			r.fixPushed()
			r.gh.set(7, r.comment(701))
			tc.edit(r)
			r.look()
			r.wantPushNotes(map[int64]string{})
			if n := r.gh.threadReads(); n != 0 {
				t.Errorf("the threads were read %d times, want none", n)
			}
		})
	}
}

// A comment on a whole file reads as one on line 1 of the right side, and as
// outdated, whatever changed: a commit that changes line 1 says nothing of
// it. The same thread on the line itself gets the note.
func TestACommentOnAWholeFileGetsNoPushNote(t *testing.T) {
	for kind, noted := range map[string]bool{"FILE": false, "LINE": true} {
		t.Run(kind, func(t *testing.T) {
			r := newPushNoteRig(t)
			sha := r.commit("line 1", t0.Add(-31*time.Minute), pushLines(map[int]string{1: "one", 10: "ten"}))
			r.pushed(sha, t0.Add(-30*time.Minute))
			th := r.comment(701)
			th.Line, th.OriginalLine, th.SubjectType = 1, 1, kind
			r.gh.set(7, th)
			r.look()
			want := map[int64]string{}
			if noted {
				want[701] = pushNote(sha)
			}
			r.wantPushNotes(want)
		})
	}
}

// A push that magnum's poll has not read yet: the threads GitHub shows are
// of another head than the one the proof is of, whose commit may be gone. The
// note waits for the row to move, with no more reads until then, and then
// names what the new head holds.
func TestNoPushNoteOfAHeadGitHubNoLongerShows(t *testing.T) {
	r := newPushNoteRig(t)
	r.fixPushed()
	r.gh.set(7, r.comment(701))
	r.git("reset", "--quiet", "--hard", r.first)
	next := r.commit("fix ten again", t0.Add(-20*time.Minute), pushLines(map[int]string{10: "10"}))
	r.githubHead(next)
	r.look()
	r.wantPushNotes(map[int64]string{})
	n := r.gh.threadReads()
	r.look()
	if got := r.gh.threadReads(); got != n || n != 1 {
		t.Errorf("the threads were read %d times, then %d: want one read until the row moves", n, got)
	}
	r.pushed(next, t0.Add(-15*time.Minute))
	r.look()
	r.wantPushNotes(map[int64]string{701: pushNote(next)})
}

// The head moves on GitHub between the proof and the post.
func TestNoPushNoteWhenTheHeadMovesAfterTheProof(t *testing.T) {
	r := newPushNoteRig(t)
	r.fixPushed()
	r.gh.set(7, r.comment(701))
	r.polled()
	r.e.pushNotes(r.ctx)
	r.e.waitBackground()
	r.githubHead(strings.Repeat("e", 40))
	r.look()
	r.wantPushNotes(map[int64]string{})
}

// Where the clone is can take a stat of a volume that hangs, so the tick
// never waits for it.
func TestThePushNotesCloneIsLookedUpOffTheLoop(t *testing.T) {
	r := newPushNoteRig(t)
	sha := r.fixPushed()
	r.gh.set(7, r.comment(701))
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	defer release()
	r.copies.mu.Lock()
	r.copies.fix.onClone = func() { <-held }
	r.copies.mu.Unlock()
	r.polled()
	passed := make(chan struct{})
	go func() { defer close(passed); r.e.pushNotes(r.ctx) }()
	select {
	case <-passed:
	case <-time.After(10 * time.Second):
		t.Error("the pass waits for the clone's volume")
	}
	release()
	<-passed
	r.e.waitBackground()
	r.look()
	r.wantPushNotes(map[int64]string{701: pushNote(sha)})
}

// A PR with no clone yet waits ten minutes a time and says nothing in the
// log: only a fix's claim makes the clone.
func TestAPushNoteWaitsForTheCloneQuietly(t *testing.T) {
	r := newPushNoteRig(t)
	var logs bytes.Buffer
	r.e.log = slog.New(slog.NewTextHandler(&logs, nil))
	sha := r.fixPushed()
	r.gh.set(7, r.comment(701))
	cloneErr := func(err error) {
		r.copies.mu.Lock()
		defer r.copies.mu.Unlock()
		r.copies.fix.cloneErr = err
	}
	cloneErr(errors.New("no clone of example/app yet"))
	r.look()
	r.look()
	if n := r.gh.threadReads(); n != 1 {
		t.Errorf("the threads were read %d times within ten minutes, want once", n)
	}
	if strings.Contains(logs.String(), "push notes") {
		t.Errorf("a clone that is not there yet is logged: %s", logs.String())
	}
	cloneErr(nil)
	r.clock.Add(seenNoteRetry)
	r.look()
	r.wantPushNotes(map[int64]string{701: pushNote(sha)})
}

// A clone that lacks the PR's head gets it by a fetch, off the loop.
func TestThePushNoteFetchesAHeadTheCloneLacks(t *testing.T) {
	r := newPushNoteRig(t)
	clone := filepath.Join(t.TempDir(), "clone")
	r.git("clone", "--quiet", r.dir, clone)
	sha := r.fixPushed()
	r.git("update-ref", "refs/pull/7/head", sha)
	r.gitIn(clone)
	r.gh.set(7, r.comment(701))
	r.look()
	r.wantPushNotes(map[int64]string{701: pushNote(sha)})
}

// A post that fails is tried again ten minutes later, never sooner, and a
// burst of notes goes out five at a time, each after magnum's poll read the
// last: a poll reads a PR's ten newest reviews, and each note is one.
func TestPushNotesRetryAndGoOutInSmallGroups(t *testing.T) {
	r := newPushNoteRig(t)
	r.fixPushed()
	var threads []github.Thread
	for id := int64(701); id <= 707; id++ {
		threads = append(threads, r.comment(id))
	}
	r.gh.set(7, threads...)
	r.gh.postErr = errors.New("HTTP 502")
	r.look()
	r.gh.postErr = nil
	r.look()
	if n := len(r.gh.posted()); n != 0 {
		t.Fatalf("%d notes right after a post that failed, want a wait", n)
	}
	r.clock.Add(seenNoteRetry)
	r.look()
	if n := len(r.gh.posted()); n != pushNotesPerPost {
		t.Fatalf("%d notes at once, want %d", n, pushNotesPerPost)
	}
	r.clock.Add(2 * r.poll())
	r.look()
	if n := len(r.gh.posted()); n != len(threads) {
		t.Errorf("%d notes after the next poll, want all %d", n, len(threads))
	}
}

// The words of a range are followed line by line.
func TestLinesAreFollowedThroughChanges(t *testing.T) {
	hunk := func(old, oldN, now, nowN int) gitx.LineChange {
		return gitx.LineChange{Old: gitx.Hunk{Start: old, Count: oldN}, New: gitx.Hunk{Start: now, Count: nowN}}
	}
	for _, tc := range []struct {
		name          string
		changes       []gitx.LineChange
		first, last   int
		changed, sure bool
	}{
		{"nothing", nil, 10, 12, false, true},
		{"lines added above", []gitx.LineChange{hunk(3, 0, 4, 2)}, 12, 14, false, true},
		{"lines added right above", []gitx.LineChange{hunk(9, 0, 10, 2)}, 12, 14, false, true},
		{"lines added right below", []gitx.LineChange{hunk(12, 0, 13, 2)}, 10, 12, false, true},
		{"lines added between them", []gitx.LineChange{hunk(10, 0, 11, 2)}, 10, 14, true, true},
		{"the last one replaced by two", []gitx.LineChange{hunk(12, 1, 12, 2)}, 10, 13, true, true},
		{"one above removed, one of them replaced", []gitx.LineChange{hunk(2, 1, 1, 0), hunk(11, 1, 10, 1)}, 9, 11, true, true},
		{"a change that reaches above them", []gitx.LineChange{hunk(9, 2, 9, 2)}, 10, 12, true, false},
		{"all of them removed", []gitx.LineChange{hunk(10, 3, 9, 0)}, 10, 9, true, false},
	} {
		first, last, changed, sure := followLines(tc.changes, 10, 12)
		if first != tc.first || last != tc.last || changed != tc.changed || sure != tc.sure {
			t.Errorf("%s: lines %d to %d, changed %v, sure %v; want %d to %d, %v, %v", tc.name, first, last, changed, sure, tc.first, tc.last,
				tc.changed, tc.sure)
		}
	}
}

var _ ThreadReplier = seenClient{}
