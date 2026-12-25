package factory

// The push notes (DECISIONS "A pushed commit that changes the lines of a
// reviewer's comment gets a note in its thread"). The fix loop is the only
// thing that answers other reviewers, and it can wait an hour or more: for
// magnum's re-review, then for a free loop. Until then a reviewer whose
// comment a pushed commit already dealt with sees silence. The daemon can
// say what it can prove with no agent, no review, no CI and no free loop:
// which commit, pushed after their comment, changes the lines it is on.
//
// When (pushNotes, a pass on each tick; all hold):
//   - the factory owns the PR's fixes, the PR is your own, not muted, and
//     GitHub has it open (notesLook);
//   - its head is at least ten minutes old, so the session that pushed
//     answers first, and magnum's poll has read the PR since;
//   - no fixer turn runs, which would answer itself (pushNoteWorks);
//   - its watch has a fixer App (pushNoteIdentity).
//
// Neither CI, magnum's review, a free loop nor autofix matters.
//
// Which thread (pushNoteStep.words): unresolved, outdated as GitHub says,
// started by another reviewer the fix loop would answer (a GitHub App, or
// an owner, member or collaborator), in which nobody of your side or
// magnum's wrote after a reviewer's last word, and which holds no note for
// that word.
//
// Which commit (changedBy, over gitx.FileHistory in the clone the PR's fix
// works from): one of the PR's own, no merge, committed after that word,
// whose diff changes the lines the thread was started on, followed from the
// commit it was started on. A merge that changes them ends the search, as
// anything that leaves their place unsure does. The history is read off the
// loop (provePushes), with a fetch of the PR's head when the clone lacks
// it; the next tick reads the threads again and posts, so a reply that
// landed meanwhile keeps the note away. That read shows GitHub's head too:
// when it is not the one the proof is of (a push magnum's poll has not
// read), nothing is posted until magnum's row moves.
//
// The note answers nothing. Every reader of threads gets them from
// github.Client.AllReviewThreads, which gives the notes apart from the
// comments (github.Thread.PushNotes), so to the look, the fixer's file, the
// calls, the comment tools and the judge the thread is what it was: its
// item stays open under the same key, and the loop still answers it. The
// poll counts no note as activity (github.PRDetails.ActivityAt) and, as it
// is the fixer App's in a thread magnum did not start, as no reply
// (engine.repliesOf).
//
// Once for each word of a reviewer: the thread's own notes say so, and the
// record push-notes.json in the PR work's folder does too. At most
// pushNotesPerPost notes between two polls (magnum's poll reads a PR's ten
// newest reviews behind its own, and each note is one), pushNotesPerHead a
// head, and the threads of seenNoteReadsPerTick PRs read a tick.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// pushNotesFile is the push notes' record in a PR work's folder.
	pushNotesFile = "push-notes.json"
	// pushNoteHeadAge is how old a PR's head is before its threads get a note.
	pushNoteHeadAge = 10 * time.Minute
	// pushNotesPerPost caps a PR's notes between two polls of magnum's.
	pushNotesPerPost = 5
	// pushNotesPerHead caps the notes of one head.
	pushNotesPerHead = 20
	// opPushNotes labels the push notes' GitHub calls (github.WithOp).
	opPushNotes = "factory-push-notes"
)

// pushNotesRecord is push-notes.json: the head the count is of and how many
// notes went out at it; the reviewers' words, by comment id, a note was
// posted for (the newest seenNotesPostedMax), with when the last one was;
// and, as
// seenNotesRecord has them, the PR's print when a look left nothing to
// note, when the threads were last read and when a look failed.
type pushNotesRecord struct {
	Head     string    `json:"head,omitempty"`
	Notes    int       `json:"notes,omitempty"`
	Posted   []int64   `json:"posted,omitempty"`
	PostedAt time.Time `json:"posted_at,omitzero"`
	Print    string    `json:"print,omitempty"`
	Looked   time.Time `json:"looked,omitzero"`
	Tried    time.Time `json:"tried,omitzero"`
}

// pushState is the push notes' work off the loop, guarded by mu, by PR work
// id: the PRs whose files' history is read now (running), and what was
// read (proofs).
type pushState struct {
	mu      sync.Mutex
	running map[int64]bool
	proofs  map[int64]pushProof
}

// pushProof is what git says of a PR at head: the commits that change the
// lines of each word asked, by its comment id (none: an empty list), or
// why it could not be read. print is the PR's print when its words were
// read, all of them when whole.
type pushProof struct {
	head, print string
	whole       bool
	commits     map[int64][]string
	err         error
}

// errNoPushClone is a proof with no clone to read the history in.
var errNoPushClone = errors.New("the PR's fix has no clone yet")

// pushWord is a reviewer's last word that may get a note: its comment's id
// and time, its thread's first comment (thread), and the lines the thread
// was started on: from first to last of path at commit.
type pushWord struct {
	id, thread  int64
	at          time.Time
	commit      string
	path        string
	first, last int
}

// pushNoteStep is the pass's step on one PR: its work, its watch, the
// fixer App the note goes out as, its record and the pass's time; and the
// facts of magnum's registry (pushNoteFacts).
type pushNoteStep struct {
	w     registry.PRWork
	watch *config.Watch
	id    *config.Identity
	rec   pushNotesRecord
	now   time.Time

	head, print   string
	author        string
	own           []string
	polled, shown time.Time
}

// pushNoteWorks reports whether a fixer's turn of PR work w runs or its
// push goes out: it answers the threads itself.
func pushNoteWorks(w registry.PRWork) bool {
	return w.Phase == registry.PRWorkFixing || w.Phase == registry.PRWorkLocalReview || w.Phase == registry.PRWorkPushing
}

// pushNoteIdentity is the identity watch's push notes go out as, the
// fixer's own App whose tokens reach repo; nil for none. The readers tell
// the App's comments by the same login (config.Config.FixerLogins).
func (e *Engine) pushNoteIdentity(watch *config.Watch, repo string) *config.Identity {
	r, ok := e.cfg.FixRoleFor(watch)
	if !ok || !e.cfg.DedicatedFixApp(r.Identity) {
		return nil
	}
	id := e.cfg.IdentityByName(r.Identity)
	_, name, _ := strings.Cut(repo, "/")
	if id == nil || id.Login == "" || !slices.ContainsFunc(id.TokenRepositories, func(r string) bool { return strings.EqualFold(r, name) }) {
		return nil
	}
	return id
}

func (e *Engine) pushNotesPath(w registry.PRWork) string {
	return filepath.Join(e.workDir(w), pushNotesFile)
}

// keepPushNotes writes the step's record, its folder made when it is not
// there (a PR no look or loop touched has none), and logs a write that
// fails; it reports whether the record is on disk.
func (e *Engine) keepPushNotes(s *pushNoteStep) bool {
	err := os.MkdirAll(e.workDir(s.w), 0o700)
	if err == nil {
		err = writeNotes(e.pushNotesPath(s.w), s.rec)
	}
	if err != nil {
		e.log.Warn("push notes: write the PR's record", "work", s.w.ID, "err", err)
	}
	return err == nil
}

// pushNotes is the tick's pass of the push notes (this file's doc). It
// starts no agent and needs no pane. The PR read longest ago comes first.
func (e *Engine) pushNotes(ctx context.Context) {
	if e.notesOff() || e.d.Copies == nil || e.d.Git == nil {
		return
	}
	rows, err := e.reg.PRWorkIn(ctx, allPRWorkPhases...)
	if err != nil {
		e.log.Warn("push notes: read the PRs' work", "err", err)
		return
	}
	now := e.now()
	var cands []*pushNoteStep
	owners := map[string]bool{}
	for _, w := range rows {
		if s := e.pushNoteCand(w, now); s != nil {
			cands = append(cands, s)
			owners[s.watch.Owner] = true
		}
	}
	if len(cands) == 0 {
		return
	}
	slices.SortStableFunc(cands, func(a, b *pushNoteStep) int { return a.rec.Looked.Compare(b.rec.Looked) })
	polls, err := e.d.Fixes.LookPass(ctx, slices.Sorted(maps.Keys(owners)), now)
	if err != nil {
		e.log.Warn("push notes: magnum's polls", "err", err)
		return // no poll known: every watch's is behind
	}
	pass := lookPass{polls: polls.Polls}
	for reads := 0; len(cands) > 0 && reads < seenNoteReadsPerTick && ctx.Err() == nil; cands = cands[1:] {
		e.pushNotesPR(ctx, cands[0], pass, &reads)
	}
}

// pushNoteCand is the pass's step on PR work w when its own files let it
// through: its records are imported, no fixer turn runs, its watch has a
// fixer App, no history of its files is read now, and no wait after a
// failed look runs.
func (e *Engine) pushNoteCand(w registry.PRWork, now time.Time) *pushNoteStep {
	watch := e.cfg.WatchFor(w.Repo)
	if w.ImportedAt.IsZero() || watch == nil || pushNoteWorks(w) {
		return nil
	}
	id := e.pushNoteIdentity(watch, w.Repo)
	if id == nil {
		return nil
	}
	e.pushed.mu.Lock()
	running := e.pushed.running[w.ID]
	e.pushed.mu.Unlock()
	rec := readNotes[pushNotesRecord](e.pushNotesPath(w))
	if running || !rec.Tried.IsZero() && now.Sub(rec.Tried) < seenNoteRetry {
		return nil
	}
	return &pushNoteStep{w: w, watch: watch, id: id, rec: rec, now: now}
}

// pushNoteFacts reads what magnum's registry holds of the step's PR and
// reports whether its threads may get push notes now: what every note asks
// (notesLook), a head pushNoteHeadAge old that magnum's poll has read, and
// the last notes too, and an App that is not the PR's author.
func (e *Engine) pushNoteFacts(ctx context.Context, s *pushNoteStep, pass lookPass) bool {
	polled, ok := e.notesPolled(s.watch, pass, s.now)
	if !ok || polled.Before(s.rec.PostedAt) {
		return false
	}
	look, author, ok := e.notesLook(ctx, "push notes", s.w)
	pr := look.PR
	if !ok || github.SameAccount(s.id.Login, author) || pr.HeadSHA == "" || pr.HeadChangedAt.IsZero() ||
		s.now.Sub(pr.HeadChangedAt) < pushNoteHeadAge || polled.Before(pr.HeadChangedAt) {
		return false
	}
	s.head, s.print, s.author, s.own = pr.HeadSHA, openPrint(pr), author, e.magnumLogins(s.w, look.fixPR())
	s.polled, s.shown = polled, store.Deref(pr.GHUpdatedAt)
	if s.rec.Head != s.head {
		s.rec.Head, s.rec.Notes = s.head, 0
	}
	return true
}

// pushNotesPR is the pass's step on one PR, its reads cheapest first:
// magnum's registry (a PR whose row is what it was when a look left nothing
// to note ends here), what git already said of it, the budget floor, then
// GitHub. The words git has not been asked about are asked off the loop;
// with none left, the notes go out.
func (e *Engine) pushNotesPR(ctx context.Context, s *pushNoteStep, pass lookPass, reads *int) {
	if !e.pushNoteFacts(ctx, s, pass) || s.rec.Print == s.print || s.rec.Notes >= pushNotesPerHead {
		return
	}
	proof := e.pushProofOf(s.w.ID, s.head)
	switch {
	case errors.Is(proof.err, errNoPushClone):
		e.pushNotesLater(s)
		return
	case proof.err != nil:
		e.log.Info("push notes: the history of the commented files", "work", s.w.ID, "err", textx.Clip(oneLine(proof.err.Error()), 300))
		e.pushNotesLater(s)
		return
	case proof.whole && proof.print == s.print && !proof.any():
		e.pushNotesDone(s)
		return
	}
	if _, low := e.threadsLow(ctx, s.w); low {
		return
	}
	*reads++
	s.rec.Looked = s.now
	threads, head, complete, ok := e.notesThreads(ctx, "push notes", opPushNotes, s.w, s.polled, s.shown)
	if !ok {
		e.pushNotesLater(s)
		return
	}
	if head != s.head { // the proof is of another head than GitHub's
		e.pushNotesDone(s)
		return
	}
	words := s.words(threads)
	if slices.ContainsFunc(words, func(w pushWord) bool { _, asked := proof.commits[w.id]; return !asked }) {
		e.provePushes(s, words, complete)
		return
	}
	words = slices.DeleteFunc(words, func(w pushWord) bool { return len(proof.commits[w.id]) == 0 })
	n := min(len(words), pushNotesPerPost, pushNotesPerHead-s.rec.Notes)
	if n > 0 && !e.pushNotesPost(ctx, s, words[:n], proof) {
		return
	}
	switch {
	case !complete:
		e.pushNotesLater(s)
	case n == len(words):
		e.pushNotesDone(s)
	default:
		e.keepPushNotes(s)
	}
}

// pushNotesLater records a look that failed or was cut short: the PR waits
// seenNoteRetry, and git is asked again then.
func (e *Engine) pushNotesLater(s *pushNoteStep) {
	s.rec.Tried = s.now
	e.dropPushProof(s.w.ID)
	e.keepPushNotes(s)
}

// pushNotesDone records a look that left nothing to note: nothing is read
// again until magnum's row of the PR changes.
func (e *Engine) pushNotesDone(s *pushNoteStep) {
	s.rec.Print, s.rec.Tried = s.print, time.Time{}
	e.dropPushProof(s.w.ID)
	e.keepPushNotes(s)
}

// words are the last words of other reviewers in threads that may get a
// note (this file's doc), in GitHub's order. A thread on deleted lines, on
// a whole file (GitHub gives it line 1) or whose first comment's commit
// GitHub does not name has no lines git can follow.
func (s *pushNoteStep) words(threads []github.Thread) []pushWord {
	is := func(c github.ThreadComment, logins ...string) bool {
		a := github.Account(c.AuthorLogin, c.AuthorType)
		return slices.ContainsFunc(logins, func(l string) bool { return github.SameAccount(a, l) })
	}
	ours := func(c github.ThreadComment) bool { return is(c, s.author) || is(c, s.own...) }
	reviewer := func(c github.ThreadComment) bool {
		return !ours(c) && (github.IsBot(c.AuthorType, c.AuthorLogin) || fixwork.TrustedReplier(c.AuthorAssociation))
	}
	var out []pushWord
	for _, t := range threads {
		all := t.AllComments()
		if t.Resolved || !t.Outdated || len(all) == 0 || !reviewer(all[0]) || all[0].OriginalCommitOid == "" ||
			t.SubjectType != "LINE" || t.DiffSide != "RIGHT" || t.StartDiffSide == "LEFT" || t.OriginalLine <= 0 {
			continue
		}
		last := all[0]
		for _, c := range all[1:] { // an outsider's comment is no word of either side
			if ours(c) || reviewer(c) {
				last = c
			}
		}
		noted := slices.Contains(s.rec.Posted, last.ID) ||
			slices.ContainsFunc(t.PushNotes, func(n github.ThreadComment) bool { return !n.CreatedAt.Before(last.CreatedAt) })
		if ours(last) || noted {
			continue
		}
		w := pushWord{id: last.ID, thread: all[0].ID, at: last.CreatedAt, commit: all[0].OriginalCommitOid, path: t.Path,
			first: t.OriginalLine, last: t.OriginalLine}
		if t.OriginalStartLine > 0 {
			w.first = min(t.OriginalStartLine, t.OriginalLine)
		}
		out = append(out, w)
	}
	return out
}

// pushNotesPost posts the notes of words as the fixer App, and records each
// after it went out; a record that cannot be written stops them before the
// first. A note whose record a crash lost is seen in its thread. A post that fails is logged and waits
// seenNoteRetry; a note it left all the same is seen in its thread then.
func (e *Engine) pushNotesPost(ctx context.Context, s *pushNoteStep, words []pushWord, proof pushProof) bool {
	rd, ok := e.d.Threads.Reader(s.id.Name)
	if !ok {
		e.pushNotesLater(s)
		return false
	}
	gh, ok := rd.(ThreadReplier)
	if !ok {
		e.pushNotesLater(s)
		return false
	}
	if !e.keepPushNotes(s) {
		return false
	}
	owner, name, _ := strings.Cut(s.w.Repo, "/")
	for _, w := range words {
		commits := proof.commits[w.id]
		pctx, cancel := context.WithTimeout(github.WithOp(ctx, opPushNotes), e.fixReadFor())
		_, err := gh.ReplyToReviewComment(pctx, owner, name, s.w.Number, w.thread, github.PushNote(commits))
		cancel()
		if err != nil {
			e.log.Warn("push notes: post the note", "work", s.w.ID, "err", textx.Clip(oneLine(err.Error()), 300))
			e.pushNotesLater(s)
			return false
		}
		s.rec.Posted = append(s.rec.Posted, w.id)
		s.rec.Posted = slices.Clone(s.rec.Posted[max(0, len(s.rec.Posted)-seenNotesPostedMax):])
		s.rec.PostedAt, s.rec.Notes = e.now(), s.rec.Notes+1
		e.keepPushNotes(s)
		e.event(ctx, s.w.TaskID, "fix.push_notes", registry.PhaseInfo, fmt.Sprintf("%s: the push note posted in another reviewer's thread "+
			"(comment %d), as %s: %s; it answers nothing and starts no fix", workKey(s.w), w.thread, s.id.Name,
			textx.Count(len(commits), "commit changes its lines", "commits change its lines")))
	}
	return true
}

// any reports whether a commit changes the lines of any word asked.
func (p pushProof) any() bool {
	for _, c := range p.commits {
		if len(c) > 0 {
			return true
		}
	}
	return false
}

// pushProofOf is what git said of PR work id at head; the zero proof for
// nothing.
func (e *Engine) pushProofOf(id int64, head string) pushProof {
	e.pushed.mu.Lock()
	defer e.pushed.mu.Unlock()
	if p := e.pushed.proofs[id]; p.head == head {
		return p
	}
	return pushProof{}
}

func (e *Engine) dropPushProof(id int64) {
	e.pushed.mu.Lock()
	defer e.pushed.mu.Unlock()
	delete(e.pushed.proofs, id)
}

// provePushes asks git, off the loop, which commits up to the step's head
// change the lines of words, all the PR's when whole, in the clone the PR's
// fix works from; the next tick reads the answer. Where that clone is, is
// asked off the loop too: a stat of it can hang with its volume. A PR with
// no clone yet waits seenNoteRetry (errNoPushClone): only a fix's claim
// makes one.
func (e *Engine) provePushes(s *pushNoteStep, words []pushWord, whole bool) {
	w, proof := s.w, pushProof{head: s.head, print: s.print, whole: whole}
	e.pushed.mu.Lock()
	if e.pushed.running == nil {
		e.pushed.running, e.pushed.proofs = map[int64]bool{}, map[int64]pushProof{}
	}
	e.pushed.running[w.ID] = true
	e.pushed.mu.Unlock()
	e.goBackground("the push notes' history", func(ctx context.Context) {
		proof.err = errors.New("the read did not end") // a panic
		defer func() {
			e.pushed.mu.Lock()
			delete(e.pushed.running, w.ID)
			e.pushed.proofs[w.ID] = proof
			e.pushed.mu.Unlock()
			e.Kick()
		}()
		ctx, cancel := context.WithTimeout(ctx, e.lookFetchBound())
		defer cancel()
		clone, err := e.d.Copies.FixClone(ctx, w)
		if err != nil || clone == "" {
			proof.err = errNoPushClone
			return
		}
		proof.commits, proof.err = pushedChanges(ctx, e.d.Git, clone, w.Number, proof.head, words)
	})
}

// pushedChanges are the commits up to head that change the lines of each of
// words (changedBy), by its id. It fetches PR number's head into the look's
// ref (lookRef) when clone lacks it. A word whose own commit the clone
// lacks then was started on a commit a force push took away, and one whose
// file git gives no history of gets none.
func pushedChanges(ctx context.Context, git *gitx.Client, clone string, number int, head string, words []pushWord) (map[int64][]string, error) {
	if err := ensureHead(ctx, git, clone, number, head); err != nil {
		return nil, err
	}
	type file struct{ commit, path string }
	files := map[file][]gitx.FileCommit{}
	out := map[int64][]string{}
	for _, w := range words {
		f := file{w.commit, w.path}
		history, read := files[f]
		if !read {
			there, err := hasCommit(ctx, git, clone, w.commit)
			if err != nil {
				return nil, err
			}
			if there {
				var linked bool
				if history, linked, err = git.FileHistory(ctx, clone, w.commit, head, w.path); ctx.Err() != nil {
					return nil, ctx.Err()
				} else if err != nil || !linked {
					history = nil // unsure: no note
				}
			}
			files[f] = history
		}
		out[w.id] = changedBy(history, w)
	}
	return out, nil
}

// hasCommit reports whether clone has the commit sha.
func hasCommit(ctx context.Context, git *gitx.Client, clone, sha string) (bool, error) {
	_, err := git.RevParse(ctx, clone, sha)
	if errors.Is(err, gitx.ErrNoSuchRef) {
		return false, nil
	}
	return err == nil, err
}

// ensureHead makes sure that clone has head, PR number's: it fetches the
// PR's head into the look's ref (lookRef) when clone lacks it.
func ensureHead(ctx context.Context, git *gitx.Client, clone string, number int, head string) error {
	there, err := hasCommit(ctx, git, clone, head)
	if err == nil && !there {
		if _, err = git.FetchPRInto(ctx, clone, number, lookRef(number)); err == nil {
			there, err = hasCommit(ctx, git, clone, head)
		}
	}
	if err == nil && !there {
		err = fmt.Errorf("the clone has no commit %s after a fetch of the PR's head", textx.ShortSHA(head))
	}
	return err
}

// changedBy are the commits of history, a file's from the commit word w's
// thread was started on, that change the thread's lines: no merge, and
// committed after the word. The lines are followed through every commit.
// The search ends where their place is unsure: a merge that changes them, a
// commit that deletes, renames or adds the file or whose change git shows
// no hunks of, one that removes them, and one whose change of them reaches
// beyond them (what became of them there nobody can say).
func changedBy(history []gitx.FileCommit, w pushWord) []string {
	var out []string
	first, last := w.first, w.last
	for _, c := range history {
		if c.Status == 0 {
			continue
		}
		if c.Status != 'M' || len(c.Changes) == 0 {
			return out
		}
		var changed, sure bool
		first, last, changed, sure = followLines(c.Changes, first, last)
		if changed && c.Merge {
			return out
		}
		if changed && c.At.After(w.at) {
			out = append(out, c.SHA)
		}
		if !sure {
			return out
		}
	}
	return out
}

// followLines is where the lines first to last of a file are after changes
// (nfirst to nlast), and whether changes touch them: a hunk that removes or
// replaces one of them, or adds lines between two of them. Lines added
// right before or after them do not. sure is false when a hunk that touches
// them reaches beyond them, or nothing is left of them.
func followLines(changes []gitx.LineChange, first, last int) (nfirst, nlast int, changed, sure bool) {
	nfirst, nlast, sure = first, last, true
	for _, ch := range changes {
		grew, end := ch.New.Count-ch.Old.Count, ch.Old.Start+ch.Old.Count-1
		if ch.Old.Count == 0 { // lines added after line Start: between end and the next
			end = ch.Old.Start
		}
		switch {
		case end < first: // before them
			nfirst, nlast = nfirst+grew, nlast+grew
		case ch.Old.Count == 0 && ch.Old.Start >= last, ch.Old.Start > last: // after them
		default:
			changed, nlast = true, nlast+grew
			sure = sure && (ch.Old.Count == 0 || ch.Old.Start >= first && end <= last)
		}
	}
	return nfirst, nlast, changed, sure && nlast >= nfirst
}
