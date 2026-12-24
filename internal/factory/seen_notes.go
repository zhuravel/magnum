package factory

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The seen notes (DECISIONS "A finding nobody works on gets a seen note").
// On your own PRs every finding of magnum's gets an answer in its thread,
// also when no fixer turn follows: a thread of magnum's that is unresolved
// and holds no reply at all, on a PR whose loop is not at work, gets one
// note that says the loop saw it and why nobody works on it now. The daemon
// posts it, with no agent, as the PR's reviewing identity, through
// postreview.RunReplies with the kind ack, the run id "seen-<review id>" and
// no fix marker.
//
// When (seenNotes, a pass on each tick; all four hold): the factory owns
// the PR's fixes, the PR is your own and GitHub has it open; magnum's last
// review stands at the head and is at least ten minutes old; the phase is
// idle or held, or queued under a pause of fifteen minutes or more (a
// thread the loop's record names as a call needs no such phase); the thread
// is magnum's, unresolved, and holds its first comment alone.
//
// Once: with the note there the last condition fails; RunReplies reads the
// threads again and skips a thread that holds the run's marker; and the
// record seen-notes.json in the PR work's folder (the review and the
// threads, written before the call) saves the read on the later ticks. At
// most ten notes a tick and twenty a review; never a second note in a
// thread, never an edit.
//
// The note starts nothing: no fix cycle, no reply round, no re-review (the
// loop of 2026-12-21, whose fixes and re-reviews fed each other cycle after
// cycle, must not come back through a reply). It is by the reviewing
// identity, whose own replies magnum's poll counts as no reply
// (engine.repliesOf: the fixer's App's reply, or yours, starts a reply
// round, whose review the factory reads as a new one); it carries no fix
// marker, so it answers no finding (fixwork.MagnumThreadsOf) and closes no
// call (fixwork.CallOpen); and its kind is ack, which is no rebuttal
// (pipeline's rebuttals) and which a re-review's threads file marks as
// magnum's own (pipeline's ownThreads). A PR reviewed as its author's own
// account gets none: there the note would read as the author's answer.
//
// Its words are fixed: a lead by the finding's kind, read from its heading
// through blocking.go's parsers, and a sentence by the loop's state. No PR
// text, no clock.

// seenNotesFile is the seen notes' record in a PR work's folder.
const seenNotesFile = "seen-notes.json"

const (
	// seenNoteReviewAge is how old magnum's review is before its threads get
	// a note: the look starts the loop that answers them within it.
	seenNoteReviewAge = 10 * time.Minute
	// seenNotePauseAge is how long the factory's pause lasts before a queued
	// fix under it counts as not at work.
	seenNotePauseAge = 15 * time.Minute
	// seenNotesPerTick and seenNotesPerReview cap the notes of one tick, over
	// every PR, and of one review.
	seenNotesPerTick   = 10
	seenNotesPerReview = 20
	// seenNoteRetry is the wait after a read or a post that failed, or a list
	// of threads GitHub cut short, before the PR is looked at again.
	seenNoteRetry = 10 * time.Minute
)

// opSeenNotes labels the seen notes' GitHub calls (github.WithOp).
const opSeenNotes = "factory-seen-notes"

// The client the fix lane reads a PR's threads with (ThreadClients.Reader)
// is the posting tool's GitHub too: the pass posts with the reviewing
// identity's.
var _ postreview.GitHub = (*github.Client)(nil)

// The notes' leads, by the finding's kind (seenNoteLead).
const (
	seenNoteOptional     = "**Fix loop:** seen. This one is optional: no reply is owed and it does not block the merge."
	seenNoteOpen         = "**Fix loop:** seen, not fixed yet."
	seenNoteCall         = "**Fix loop:** seen. The review leaves this choice to the author, so the fixer changed nothing. Reply here with the choice."
	seenNoteOptionalCall = "**Fix loop:** seen. This one is optional and the choice is the author's, so the fixer changed nothing."
)

// The notes' reasons, by the loop's state (seenNoteReason); seenNoteWhyCap
// takes the loop's cap ("5 cycles").
const (
	seenNoteWhyDecision = "Not worked on now: the loop waits for the author's decision on another finding of this PR."
	seenNoteWhyCap      = "Not worked on now: the loop stopped at its limit of %s."
	seenNoteWhyAborted  = "Not worked on now: the author stopped the loop."
	seenNoteWhyOff      = "Not worked on now: automatic fixes are off for this PR."
	seenNoteWhyFailed   = "Not worked on now: the loop stopped on an error and waits for the author."
	seenNoteWhyPaused   = "Not worked on now: the factory's fixes are paused."
	seenNoteWhyFallout  = "Not worked on: the loop ended, and a finding in the code of the loop's own fix starts no new fix cycle. " +
		"It stays open for the author."
	seenNoteWhyEnded = "Not worked on now: the loop ended. It stays open for the author."
)

// seenNoteState is why nobody works on a PR's findings now, as the fixed
// fields of its work and its loop's record say (seenNoteStateOf).
type seenNoteState int

const (
	// seenNoteAtWork: the loop works, or nothing fixed says it stopped. Only
	// a thread its record names as a call gets a note.
	seenNoteAtWork seenNoteState = iota
	// seenNoteNoLoop: idle with no loop's end recorded. The lead alone.
	seenNoteNoLoop
	seenNoteDecision // held for you (needs_you)
	seenNoteCapped   // held at its cap
	seenNoteFailed   // held on a failure
	seenNoteAborted  // you stopped it
	seenNoteOff      // your opt-out of the PR
	seenNotePaused   // queued under the factory's pause
	seenNoteEnded    // ended with nothing left to you
)

// seenNoteStateOf is the state of PR work w with its loop's record l under
// the factory's pause that holds its queued fix (seenNotePause; nil: none)
// at now. A phase at work is at work, whatever the record says; a queued
// fix is too, until the pause it waits under is seenNotePauseAge old. Idle or held, your opt-out comes first,
// then the record's end; a held work whose record names no end (a held
// merge or push the lane still tends) counts as at work.
func seenNoteStateOf(w registry.PRWork, l fixLoop, pause *Pause, now time.Time) seenNoteState {
	switch w.Phase {
	case registry.PRWorkIdle, registry.PRWorkHeld:
	case registry.PRWorkQueued:
		if pause != nil && now.Sub(pause.Since) >= seenNotePauseAge {
			return seenNotePaused
		}
		return seenNoteAtWork
	default:
		return seenNoteAtWork
	}
	if w.FixOff != nil {
		return seenNoteOff
	}
	switch l.Ended {
	case causeNeedsYou:
		return seenNoteDecision
	case causeCapped:
		return seenNoteCapped
	case causeFailed:
		return seenNoteFailed
	case "stopped":
		return seenNoteAborted
	case "done", "ended":
		return seenNoteEnded
	}
	if w.Phase == registry.PRWorkHeld {
		return seenNoteAtWork
	}
	return seenNoteNoLoop
}

// seenNotePause is the factory's pause while it holds PR work w's queued
// fix (nil: none): a loop's next cycle, or a first cycle autofix queued. It
// holds no fix you asked, which starts under it (launchHold's rule).
func (e *Engine) seenNotePause(w registry.PRWork) *Pause {
	p := e.ctl.pause.Load()
	if p == nil || w.Phase != registry.PRWorkQueued || (w.Cycle <= 1 && !e.autofixQueued(w)) {
		return nil
	}
	return p
}

// seenNoteKind is a finding's kind as its heading says it: optional (a P3
// or a simplification) and fallout (a P3 in the code of an earlier fix).
type seenNoteKind struct{ optional, fallout bool }

// seenNoteKindOf reads the kind of the finding whose comment is body from
// its heading, the body's first line, as normTitle reads a title: a
// simplification by its word, a finding by its priority (titlePriority), a
// P3's fallout by the judge's mark, as the loop reads it
// (store.FindingOrigin), and a heading with neither by the optional suffix
// alone (optionalSuffix). ok is false for a heading that names no kind:
// the thread gets no note.
func seenNoteKindOf(body string) (kind seenNoteKind, ok bool) {
	head := strings.ToLower(strings.ReplaceAll(textx.FirstLine(body), "*", ""))
	head = strings.Join(strings.Fields(head), " ")
	if strings.HasPrefix(head, "simplification") {
		return seenNoteKind{optional: true}, true
	}
	prio := titlePriority.FindString(head)
	switch {
	case prio == "":
		return seenNoteKind{optional: true}, optionalSuffix.MatchString(head)
	case !strings.Contains(prio, "p3"):
		return seenNoteKind{}, true
	}
	return seenNoteKind{optional: true, fallout: store.FindingOrigin(head) == store.OriginFallout}, true
}

// seenNoteCalls are the threads the loop's record l names as calls, by the
// id of each one's first comment: the calls it asks you to decide (Calls,
// CallsAt), its fixers' "## Needs you" entries that name a comment (its own
// and the ones it carries; a CI job's is none) and its optional calls. The
// value says whether the record itself leaves the choice to the author: an
// optional call, or an entry in the fix skill's words "The author's call".
func seenNoteCalls(l fixLoop) map[int64]bool {
	out := map[int64]bool{}
	add := func(id string, authors bool) {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
			out[n] = out[n] || authors
		}
	}
	for id := range l.Calls {
		add(id, false)
	}
	for id := range l.CallsAt {
		add(id, false)
	}
	entries := slices.Clone(l.NeedsYou)
	for _, c := range l.Carried {
		entries = append(entries, c.NeedsYou...)
	}
	for _, entry := range entries {
		if n, ok := fixwork.ReadNeedsYouEntry(entry); ok && n.ID != "" && n.FixedIn == "" && n.Place != fixwork.CIPlace {
			add(n.ID, n.AuthorsCall)
		}
	}
	for _, c := range l.Optional {
		out[c.Thread] = true
	}
	return out
}

// seenNoteLead is the note's first sentence for a finding of kind k; call:
// the loop's record names its thread as a call and the choice is the
// author's.
func seenNoteLead(k seenNoteKind, call bool) string {
	switch {
	case call && k.optional:
		return seenNoteOptionalCall
	case call:
		return seenNoteCall
	case k.optional:
		return seenNoteOptional
	}
	return seenNoteOpen
}

// seenNoteReason is the sentence that says why nobody works on a finding of
// kind k of PR work w in state s; "" when no fixed field says it: a loop at
// work, no loop, a cap the row does not hold, and a loop held for you that
// names no call in another thread (others).
func seenNoteReason(s seenNoteState, w registry.PRWork, k seenNoteKind, others bool) string {
	switch s {
	case seenNoteDecision:
		if others {
			return seenNoteWhyDecision
		}
	case seenNoteCapped:
		if w.Cap > 0 {
			return fmt.Sprintf(seenNoteWhyCap, textx.Count(w.Cap, "cycle", "cycles"))
		}
	case seenNoteFailed:
		return seenNoteWhyFailed
	case seenNoteAborted:
		return seenNoteWhyAborted
	case seenNoteOff:
		return seenNoteWhyOff
	case seenNotePaused:
		return seenNoteWhyPaused
	case seenNoteEnded:
		if k.fallout {
			return seenNoteWhyFallout
		}
		return seenNoteWhyEnded
	}
	return ""
}

// seenNotesRecord is seen-notes.json: magnum's review the record is of, the
// threads a note was planned in (by their first comment's id, written
// before the call: the review's cap counts them), the calls of the loop's
// record a whole look covered (a loop at work is looked at again only for
// a call that is not among them), whether a pass on a stopped loop left no
// thread that can get a note (Whole: nothing is read again until magnum's
// next review), and when a look failed or was cut short (Tried: the next
// one waits seenNoteRetry).
type seenNotesRecord struct {
	Review  int64     `json:"review"`
	Threads []int64   `json:"threads,omitempty"`
	Calls   []int64   `json:"calls,omitempty"`
	Whole   bool      `json:"whole,omitempty"`
	Tried   time.Time `json:"tried,omitzero"`
}

// owes reports whether calls holds a call no whole look of the record's
// passes covered (Calls): one whose note a failed post left unposted is
// still owed.
func (r seenNotesRecord) owes(calls map[int64]bool) bool {
	for id := range calls {
		if !slices.Contains(r.Calls, id) {
			return true
		}
	}
	return false
}

// readSeenNotes is PR work w's record; the zero record for none, and for
// one that cannot be read: the threads themselves say which hold a reply.
func (e *Engine) readSeenNotes(w registry.PRWork) seenNotesRecord {
	var rec seenNotesRecord
	b, err := os.ReadFile(filepath.Join(e.workDir(w), seenNotesFile))
	if err != nil || json.Unmarshal(b, &rec) != nil {
		return seenNotesRecord{}
	}
	return rec
}

// writeSeenNotes writes PR work w's record.
func (e *Engine) writeSeenNotes(w registry.PRWork, rec seenNotesRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(e.workDir(w), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(e.workDir(w), seenNotesFile), b, 0o600)
}

// keepSeenNotes writes PR work w's record and logs a write that fails; it
// reports whether the record is on disk.
func (e *Engine) keepSeenNotes(w registry.PRWork, rec seenNotesRecord) bool {
	if err := e.writeSeenNotes(w, rec); err != nil {
		e.log.Warn("seen notes: write the PR's record", "work", w.ID, "err", err)
		return false
	}
	return true
}

// seenNotes is the tick's pass of the seen notes (this file's doc), over
// every PR work, the oldest phase first, until the tick's cap is used. It
// starts no agent and needs no pane, so it runs while herdr is down; a
// daemon that reads no threads, [factory] fix off and a drain post none.
func (e *Engine) seenNotes(ctx context.Context) {
	if e.d.Fixes == nil || e.d.Threads == nil || !e.cfg.Factory.Fixes() || e.drainsHeld() {
		return
	}
	rows, err := e.reg.PRWorkIn(ctx, allPRWorkPhases...)
	if err != nil {
		e.log.Warn("seen notes: read the PRs' work", "err", err)
		return
	}
	left := seenNotesPerTick
	for _, w := range rows {
		if left <= 0 || ctx.Err() != nil {
			return
		}
		left -= e.seenNotesPR(ctx, w, left)
	}
}

// seenNotesPR is the pass's step on PR work w, which may plan at most left
// notes; it returns how many it planned. The reads come cheapest first: the
// work's row and its loop's record, the seen notes' record (a loop at work
// with no call it has not looked at ends here), magnum's registry (the
// step's facts, and a stopped loop whose review is whole ends here), then
// GitHub, as the watch's poll identity and never below its budget floor.
func (e *Engine) seenNotesPR(ctx context.Context, w registry.PRWork, left int) int {
	watch := e.cfg.WatchFor(w.Repo)
	if w.ImportedAt.IsZero() || watch == nil {
		return 0
	}
	l, _, err := e.readLoop(w)
	if err != nil {
		return 0 // a record that cannot be read says nothing fixed of the loop
	}
	now := e.now()
	s := seenNotesStep{w: w, state: seenNoteStateOf(w, l, e.seenNotePause(w), now), calls: seenNoteCalls(l), rec: e.readSeenNotes(w), left: left}
	if s.state == seenNoteAtWork && !s.rec.owes(s.calls) {
		return 0
	}
	if !e.seenNoteFacts(ctx, &s, watch) {
		return 0
	}
	if s.rec.Review != s.review {
		s.rec = seenNotesRecord{Review: s.review} // magnum's next review: its threads, its cap
	}
	switch {
	case s.state != seenNoteAtWork && s.rec.Whole, s.state == seenNoteAtWork && !s.rec.owes(s.calls):
		return 0
	case !s.rec.Tried.IsZero() && now.Sub(s.rec.Tried) < seenNoteRetry:
		return 0
	}
	if _, low := e.threadsLow(ctx, w); low {
		return 0
	}
	threads, complete, ok := e.seenNoteThreads(ctx, &s)
	if !ok {
		return 0
	}
	replies, more := s.plan(threads)
	if len(replies) > 0 && !e.seenNotesPost(ctx, &s, replies) {
		return len(replies)
	}
	s.looked(complete, more, now)
	e.keepSeenNotes(w, s.rec)
	return len(replies)
}

// seenNotesStep is the pass's step on one PR: its work, the loop's state
// and calls, the record, how many notes the tick still allows, and the
// facts of magnum's registry (seenNoteFacts): the review that stands at the
// head, the head, the reviewing identity's name and login, the PR's former
// logins, and the identity's client for the post.
type seenNotesStep struct {
	w     registry.PRWork
	state seenNoteState
	calls map[int64]bool
	rec   seenNotesRecord
	left  int

	review   int64
	opts     postreview.Options
	identity string
	gh       postreview.GitHub
}

// seenNoteFacts reads what magnum's registry holds of the step's PR and
// reports whether its threads may get notes: the factory fixes it under
// the flip its work imported, GitHub has it open, it is your own, magnum's
// last review stands at its head, has an id and is seenNoteReviewAge old,
// and the daemon can post as the PR's reviewing identity (the PR's, else
// its watch's), which is not the author's own account. A read that fails
// gives the PR no notes in this tick.
func (e *Engine) seenNoteFacts(ctx context.Context, s *seenNotesStep, watch *config.Watch) bool {
	w := s.w
	look, err := e.d.Fixes.FixLook(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	if err != nil {
		e.log.Info("seen notes: no look at the PR in this tick", "work", w.ID, "err", err)
		return false
	}
	pr, sum := look.PR, look.Stands
	switch {
	case !look.Found, !look.HasOwner, !look.Owner.Factory(), !w.FlippedAt.Equal(look.Owner.At), pr.GHState != store.GHOpen:
		return false
	case sum == nil, sum.ReviewID <= 0, e.now().Sub(sum.At) < seenNoteReviewAge:
		return false
	}
	author := store.Deref(pr.AuthorLogin)
	id := e.cfg.IdentityByName(cmp.Or(pr.Identity, watch.Identity))
	if author == "" || !e.cfg.SelfMatch()(author) || id == nil || id.Login == "" ||
		github.SameAccount(id.Login, github.Account(author, store.Deref(pr.AuthorType))) {
		return false
	}
	owner, name, _ := strings.Cut(w.Repo, "/")
	s.review, s.identity = sum.ReviewID, id.Name
	s.opts = postreview.Options{Owner: owner, Repo: name, Number: w.Number, HeadSHA: pr.HeadSHA, RunID: "seen-" + strconv.FormatInt(sum.ReviewID, 10),
		Login: id.Login, FormerLogins: e.formerLogins(look.fixPR())}
	if s.opts.Check() != nil {
		return false // a head or a name the posting tool refuses: nothing is read for it
	}
	rd, ok := e.d.Threads.Reader(id.Name)
	if !ok {
		return false
	}
	s.gh, ok = rd.(postreview.GitHub)
	return ok
}

// seenNoteThreads reads the step's PR's review threads as its watch's poll
// identity, under the fix lane's bound, and whether GitHub listed them all.
// A read that fails is logged, and the PR waits seenNoteRetry.
func (e *Engine) seenNoteThreads(ctx context.Context, s *seenNotesStep) (threads []github.Thread, complete, ok bool) {
	rd, _, err := e.threadReader(s.w)
	if err != nil {
		return nil, false, false
	}
	rctx, cancel := context.WithTimeout(github.WithOp(ctx, opSeenNotes), e.fixReadFor())
	defer cancel()
	threads, complete, err = rd.AllReviewThreads(rctx, s.opts.Owner, s.opts.Repo, s.w.Number)
	if err != nil {
		e.log.Warn("seen notes: read the PR's review threads", "work", s.w.ID, "err", textx.Clip(oneLine(err.Error()), 300))
		s.rec.Tried = e.now()
		e.keepSeenNotes(s.w, s.rec)
		return nil, false, false
	}
	return threads, complete, true
}

// own reports whether c is by the step's reviewing identity or one of the
// PR's former logins, as the posting tool tells its own threads.
func (s *seenNotesStep) own(c github.ThreadComment) bool {
	a := github.Account(c.AuthorLogin, c.AuthorType)
	return github.SameAccount(a, s.opts.Login) || slices.ContainsFunc(s.opts.FormerLogins, func(f string) bool { return github.SameAccount(a, f) })
}

// plan is the notes the step posts in threads, in GitHub's order: one in
// each thread of magnum's that is unresolved and holds its first comment
// alone, whose heading names a kind, and, under a loop at work, that the
// loop's record names as a call. A thread past the review's cap gets none;
// one past the tick's is left for the next tick (more). Each planned
// thread joins the record.
func (s *seenNotesStep) plan(threads []github.Thread) (replies []postreview.Reply, more bool) {
	for _, t := range threads {
		all := t.AllComments()
		if t.Resolved || len(all) != 1 || t.CommentCount > 1 || !s.own(all[0]) {
			continue
		}
		root := all[0]
		authors, called := s.calls[root.ID]
		kind, ok := seenNoteKindOf(root.Body)
		planned := slices.Contains(s.rec.Threads, root.ID)
		switch {
		case !ok, s.state == seenNoteAtWork && !called, !planned && len(s.rec.Threads) >= seenNotesPerReview:
			continue
		case len(replies) >= s.left:
			more = true
			continue
		}
		replies = append(replies, postreview.Reply{CommentID: root.ID, Kind: postreview.ReplyAck, Body: s.note(root, kind, called, authors)})
		if !planned {
			s.rec.Threads = append(s.rec.Threads, root.ID)
		}
	}
	return replies, more
}

// note is the words of the note under root, a finding of kind k: its lead
// and, unless it is the author's call, the loop's state. called: the loop's
// record names the thread as a call; the choice is the author's when the
// record says so (authors) or the review's own comment does ("This is the
// author's call.").
func (s *seenNotesStep) note(root github.ThreadComment, k seenNoteKind, called, authors bool) string {
	call := called && (authors || fixwork.HasAuthorsCall(root.Body))
	lead := seenNoteLead(k, call)
	if call {
		return lead
	}
	others := false // the loop's record names a call in another thread
	for id := range s.calls {
		others = others || id != root.ID
	}
	if why := seenNoteReason(s.state, s.w, k, others); why != "" {
		return lead + " " + why
	}
	return lead
}

// looked records what the step's look leaves, once its notes are posted: a
// list GitHub cut short is looked at again after seenNoteRetry, and one
// the tick's cap left threads of (more) at the next tick; a whole look
// marks the loop's calls looked at and, under a stopped loop, the review
// whole.
func (s *seenNotesStep) looked(complete, more bool, now time.Time) {
	s.rec.Tried = time.Time{}
	switch {
	case !complete:
		s.rec.Tried = now
		return
	case more:
		return
	}
	for id := range s.calls {
		if !slices.Contains(s.rec.Calls, id) {
			s.rec.Calls = append(s.rec.Calls, id)
		}
	}
	slices.Sort(s.rec.Calls)
	s.rec.Whole = s.state != seenNoteAtWork
}

// seenNotesPost posts replies, the step's notes, as the PR's reviewing
// identity through the judge's posting tool (postreview.RunReplies: each
// gets the run's ack marker, and a thread that holds it already gets
// nothing), the record written first, under the fix lane's bound. It says
// what it posted in an event (fix.seen_notes). A record that cannot be
// written posts nothing; a post that fails, or that the tool refuses, is
// logged and waits seenNoteRetry: the threads still without a note get it
// then.
func (e *Engine) seenNotesPost(ctx context.Context, s *seenNotesStep, replies []postreview.Reply) bool {
	w := s.w
	if !e.keepSeenNotes(w, s.rec) {
		return false
	}
	data, err := json.Marshal(postreview.RepliesFile{Replies: replies})
	if err != nil {
		return false
	}
	pctx, cancel := context.WithTimeout(github.WithOp(ctx, opSeenNotes), e.fixReadFor())
	defer cancel()
	out := postreview.RunReplies(pctx, postreview.Deps{GitHub: s.gh}, s.opts, data)
	posted := 0
	for _, r := range out.Replies {
		if !r.Already {
			posted++
		}
	}
	if posted > 0 {
		e.event(ctx, w.TaskID, "fix.seen_notes", registry.PhaseInfo, fmt.Sprintf("%s: the seen note posted in %s of magnum's that nobody "+
			"works on now, as %s (review %d): it answers no finding and starts no fix", workKey(w), textx.Count(posted, "thread", "threads"),
			s.identity, s.review))
	}
	if out.Status == postreview.StatusReplied {
		return true
	}
	e.log.Warn("seen notes: post the notes", "work", w.ID, "status", out.Status, "err", textx.Clip(oneLine(out.Message), 300),
		"problems", len(out.Problems))
	s.rec.Tried = e.now()
	e.keepSeenNotes(w, s.rec)
	return false
}
