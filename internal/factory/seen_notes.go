package factory

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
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
// and holds no reply at all, on a PR whose loop is at rest and on which the
// look starts nothing, gets one note that says the loop saw it and why
// nobody works on it now. The daemon posts it, with no agent, as the PR's
// reviewing identity, through postreview.RunReplies with the kind ack, the
// run id "seen-<review id>" and no fix marker.
//
// When (seenNotes, a pass on each tick; all hold):
//   - the factory owns the PR's fixes, the PR is your own, not muted, and
//     GitHub has it open; magnum's last review stands at the head and is at
//     least ten minutes old;
//   - the PR's work is at rest (seenNoteRest: idle, or held with an end
//     recorded) and the pass before saw it at that rest, so no note goes
//     out in the tick in which the lane settled a turn;
//   - the look has decided on this review and starts nothing: its verdict
//     (open.json) is of this head, not older than the review nor than
//     magnum's row of the PR, and says needs_you, idle or off. One that
//     waits or fixes means a loop will answer the threads. A watch whose
//     autofix is not "open" has no look, so its PRs get no note;
//   - magnum's poll of the watch is not behind (the look's pollBehind) and
//     answered a whole interval after the PR last changed in magnum's row,
//     after its fixer last worked and after the pass's last note on it, and
//     no thread of the PR holds a comment newer than that, nor one newer
//     than GitHub's updatedAt in the row (seenNoteThreads: the poll's radar
//     can answer while its read of the PR's details fails);
//   - the thread is magnum's, unresolved, and holds its first comment
//     alone.
//
// One a PR between two polls. The review daemon's poll reads a PR's two
// newest reviews, and a reply in a thread is a review of its own. Two notes
// posted after a person's reply, before the poll reads the PR, would push
// that reply out of the poll's sight, and no reply round would answer it.
// So a pass posts one note on a PR, and the next one only once magnum
// polled a whole interval past it: a reply that lands beside a note stays
// one of the two.
//
// Once: with the note there the last condition fails; RunReplies reads the
// threads again and skips a thread that holds the run's marker; and the
// record seen-notes.json in the PR work's folder holds the threads a note
// was planned in (written before the call) and those it was posted in
// (written after it), which never get another, whatever a read shows. At
// most twenty notes a review, also after a lost record (the threads that
// hold the review's note count), and the threads of four PRs read a tick
// (the look's bound); never an edit.
//
// The note starts nothing: no fix cycle, no reply round, no re-review (the
// loop of 2026-12-21, whose fixes and re-reviews fed each other cycle after
// cycle, must not come back through a reply), and it is no activity on the
// PR: magnum's poll leaves it out of the PR's last activity
// (github.PRDetails.ActivityAt), so the look's settle does not begin again
// and an idle PR stays idle through its notes. It is by the reviewing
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
// through blocking.go's parsers, and a sentence by the state of the loop
// that saw this review (seenNoteLoopSaw). No PR text, no clock.

// seenNotesFile is the seen notes' record in a PR work's folder.
const seenNotesFile = "seen-notes.json"

const (
	// seenNoteReviewAge is how old magnum's review is before its threads get
	// a note.
	seenNoteReviewAge = 10 * time.Minute
	// seenNotesPerReview caps the notes of one review.
	seenNotesPerReview = 20
	// seenNoteReadsPerTick caps the PRs whose threads one tick reads, a read
	// that fails or plans nothing included (the look's bound): each read
	// posts one note at most, so a tick posts no more notes than this.
	seenNoteReadsPerTick = openReadsPerTick
	// seenNoteRetry is the wait after a read or a post that failed, a list
	// of threads GitHub cut short, or a comment magnum's poll has not read,
	// before the PR is looked at again.
	seenNoteRetry = 10 * time.Minute
	// seenNotesPostedMax is how many of a PR's noted threads the record
	// keeps, the newest.
	seenNotesPostedMax = 200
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
	seenNoteWhyFallout  = "Not worked on: the loop ended, and a finding in the code of the loop's own fix starts no new fix cycle. " +
		"It stays open for the author."
	seenNoteWhyEnded = "Not worked on now: the loop ended. It stays open for the author."
)

// seenNoteState is why nobody works on a PR's findings now, as the fixed
// fields of its work at rest and its loop's record say (seenNoteStateOf).
type seenNoteState int

const (
	// seenNoteNoLoop: no loop saw magnum's standing review (none ran, or
	// the record is of an older head). The lead alone.
	seenNoteNoLoop   seenNoteState = iota
	seenNoteDecision               // held for you (needs_you)
	seenNoteCapped                 // held at its cap
	seenNoteFailed                 // held on a failure
	seenNoteAborted                // you stopped it
	seenNoteOff                    // your opt-out of the PR
	seenNoteEnded                  // ended with nothing left to you
)

// seenNoteRest reads PR work w at rest with its loop's record l. ok is
// false while its loop is at work: any phase but idle and held, a held work
// whose record names no end and that you did not switch off (a held merge
// or push the lane still tends), and a record with a cycle's span still
// open. at is when the PR's fixer last worked (the latest end of a span;
// zero: never): its replies in the threads are no newer. key tells one rest
// from another, by what a turn's settle changes.
func seenNoteRest(w registry.PRWork, l fixLoop) (key string, at time.Time, ok bool) {
	switch {
	case w.Phase != registry.PRWorkIdle && w.Phase != registry.PRWorkHeld:
		return "", time.Time{}, false
	case w.Phase == registry.PRWorkHeld && l.Ended == "" && w.FixOff == nil:
		return "", time.Time{}, false
	}
	for _, sp := range l.Spans {
		if sp.To.IsZero() {
			return "", time.Time{}, false
		}
		if sp.To.After(at) {
			at = sp.To
		}
	}
	return fmt.Sprintf("%s|%d|%s|%t|%s", w.Phase, w.Cycle, l.Ended, w.FixOff != nil, at.UTC().Format(time.RFC3339Nano)), at, true
}

// seenNoteStateOf is the state of PR work w at rest with its loop's record
// l; saw says the record is of magnum's standing review (seenNoteLoopSaw).
// Your opt-out comes first, as the row says it; an end is read only from a
// record that saw the review.
func seenNoteStateOf(w registry.PRWork, l fixLoop, saw bool) seenNoteState {
	switch {
	case w.FixOff != nil:
		return seenNoteOff
	case !saw:
		return seenNoteNoLoop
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
	return seenNoteNoLoop
}

// seenNoteLoopSaw reports whether loop record l of PR work w is of magnum's
// review of run that stands at head: one of the loop's cycles fixed that
// review (the lane's record of its cycles), or the loop pushed the head it
// stands at (the review is its re-review). A record of an older head (the
// loop ended there, then you pushed and magnum reviewed the new head) is
// not, nor is a merge of the parent alone, which looked at no finding.
func (e *Engine) seenNoteLoopSaw(w registry.PRWork, l fixLoop, run, head string) bool {
	if l.StartedAt.IsZero() || l.Mode == FixModeMerge {
		return false
	}
	if slices.ContainsFunc(w.Pushed, func(p fixwork.CIPush) bool { return p.Head == head && !p.At.Before(l.StartedAt) }) {
		return true
	}
	rec, err := readCycles(e.cyclesPath(w))
	if err != nil || run == "" {
		return false
	}
	return slices.ContainsFunc(rec.Cycles, func(c lookCycle) bool { return c.Review == run && !c.At.Before(l.StartedAt) })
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
// kind k of PR work w in state s; "" when no fixed field says it: no loop
// that saw the review, a cap the row does not hold, and a loop held for you
// that names no call in another thread (others).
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
	case seenNoteEnded:
		if k.fallout {
			return seenNoteWhyFallout
		}
		return seenNoteWhyEnded
	}
	return ""
}

// seenNotesRecord is seen-notes.json: magnum's review the record is of and
// the threads a note of that review was planned in (by their first
// comment's id, written before the call: the review's cap counts them); the
// threads a note was posted in, of any review (written after the call:
// none gets another), and when the last one went out (the next waits for
// magnum's poll past it); the rest the last pass saw the PR's work at
// (seenNoteRest's key; "" while it works); the PR as magnum's row showed it
// when a look left no thread that can get a note (Whole, Print: nothing is
// read again until the row changes); when the pass last read the threads
// (the PRs read longest ago come first); and when a look failed or was cut
// short (Tried: the next one waits seenNoteRetry).
type seenNotesRecord struct {
	Review   int64     `json:"review"`
	Threads  []int64   `json:"threads,omitempty"`
	Posted   []int64   `json:"posted,omitempty"`
	PostedAt time.Time `json:"posted_at,omitzero"`
	Rest     string    `json:"rest,omitempty"`
	Whole    bool      `json:"whole,omitempty"`
	Print    string    `json:"print,omitempty"`
	Looked   time.Time `json:"looked,omitzero"`
	Tried    time.Time `json:"tried,omitzero"`
}

// of is the record for magnum's review id: r when it is of that review,
// else a new one with the review's own threads and cap, which keeps what
// outlives a review (the noted threads, the last note's time, the rest and
// the last read).
func (r seenNotesRecord) of(review int64) seenNotesRecord {
	if r.Review == review {
		return r
	}
	return seenNotesRecord{Review: review, Posted: r.Posted, PostedAt: r.PostedAt, Rest: r.Rest, Looked: r.Looked}
}

// readSeenNotes is PR work w's record; the zero record for none, and for
// one that cannot be read: the threads themselves say which hold a note.
func (e *Engine) readSeenNotes(w registry.PRWork) seenNotesRecord {
	var rec seenNotesRecord
	b, err := os.ReadFile(filepath.Join(e.workDir(w), seenNotesFile))
	if err != nil || json.Unmarshal(b, &rec) != nil {
		return seenNotesRecord{}
	}
	return rec
}

// writeSeenNotes writes PR work w's record into its folder, which holds the
// look's verdict (seenNoteCand); a folder that is gone is not made again.
func (e *Engine) writeSeenNotes(w registry.PRWork, rec seenNotesRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if _, err := os.Stat(e.workDir(w)); err != nil {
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

// seenNotes is the tick's pass of the seen notes (this file's doc). It
// starts no agent and needs no pane, so it runs while herdr is down; a
// daemon that reads no threads, [factory] fix off and a drain post none.
// The PRs whose files let them through (seenNoteCand) are looked at the one
// read longest ago first, under magnum's poll records read once, until the
// tick's reads are used.
func (e *Engine) seenNotes(ctx context.Context) {
	if e.d.Fixes == nil || e.d.Threads == nil || !e.cfg.Factory.Fixes() || e.drainsHeld() {
		return
	}
	rows, err := e.reg.PRWorkIn(ctx, allPRWorkPhases...)
	if err != nil {
		e.log.Warn("seen notes: read the PRs' work", "err", err)
		return
	}
	now := e.now()
	var cands []*seenNotesStep
	owners := map[string]bool{}
	for _, w := range rows {
		if s := e.seenNoteCand(w, now); s != nil {
			cands = append(cands, s)
			owners[s.watch.Owner] = true
		}
	}
	if len(cands) == 0 {
		return
	}
	slices.SortStableFunc(cands, func(a, b *seenNotesStep) int { return a.rec.Looked.Compare(b.rec.Looked) })
	polls, err := e.d.Fixes.LookPass(ctx, slices.Sorted(maps.Keys(owners)), now)
	if err != nil {
		e.log.Warn("seen notes: magnum's polls", "err", err)
		return // no poll known: every watch's is behind
	}
	pass := lookPass{polls: polls.Polls}
	for reads := 0; len(cands) > 0 && reads < seenNoteReadsPerTick && ctx.Err() == nil; cands = cands[1:] {
		e.seenNotesPR(ctx, cands[0], pass, &reads)
	}
}

// seenNoteCand is the pass's step on PR work w when its own files let it
// through, with no read of magnum's registry or of GitHub: its records are
// imported and its watch's autofix is "open"; the look left a verdict of it
// (it removes the verdict of a PR it no longer covers: merged, closed, handed
// back), which says needs_you, idle or off; it is at rest, and the pass
// before saw it at that rest (a rest first seen is written and waits a tick:
// the lane settled a turn in this one); and no wait after a failed look
// runs. The record forgets the rest of a work that is at work again. A PR
// with no verdict gets no record: the pass never writes into a folder the
// look left.
func (e *Engine) seenNoteCand(w registry.PRWork, now time.Time) *seenNotesStep {
	watch := e.cfg.WatchFor(w.Repo)
	if w.ImportedAt.IsZero() || watch == nil || e.cfg.AutofixFor(watch) != config.AutofixOpen {
		return nil
	}
	v, ok := readOpenFile(e.openPath(w))
	if !ok {
		return nil
	}
	l, _, err := e.readLoop(w)
	if err != nil {
		return nil // a record that cannot be read says nothing fixed of the loop
	}
	rec := e.readSeenNotes(w)
	rest, rested, atRest := seenNoteRest(w, l)
	if rec.Rest != rest {
		rec.Rest, rec.Whole = rest, false
		e.keepSeenNotes(w, rec)
		return nil
	}
	if !atRest || (v.Verdict != fixwork.OpenNeedsYou && v.Verdict != fixwork.OpenIdle && v.Verdict != fixwork.OpenOff) {
		return nil
	}
	if !rec.Tried.IsZero() && now.Sub(rec.Tried) < seenNoteRetry {
		return nil
	}
	return &seenNotesStep{w: w, watch: watch, loop: l, rested: rested, verdict: v, rec: rec, now: now}
}

// seenNotesStep is the pass's step on one PR: its work, its watch, its
// loop's record and when its fixer last worked, the look's verdict, the
// seen notes' record and the pass's time; what magnum's last poll has read
// (polled: seenNotePolled); and the facts of magnum's registry
// (seenNoteFacts): GitHub's updatedAt of the PR as the row holds it (shown:
// the poll's last read of the PR's details), the review that stands at the
// head, the loop's state for that review, the PR's fingerprint, the
// reviewing identity's name and the posting tool's options and client as
// that identity.
type seenNotesStep struct {
	w       registry.PRWork
	watch   *config.Watch
	loop    fixLoop
	rested  time.Time
	verdict fixwork.OpenVerdict
	rec     seenNotesRecord
	now     time.Time

	polled time.Time

	shown    time.Time
	review   int64
	state    seenNoteState
	print    string
	opts     postreview.Options
	identity string
	gh       postreview.GitHub
}

// seenNotesPR is the pass's step on one PR, its reads cheapest first:
// magnum's poll record, magnum's registry (the facts, and a PR whose row is
// what it was when a look found nothing to note ends here), the budget
// floor, then GitHub as the watch's poll identity, which counts toward the
// tick's reads whatever it gives. It posts one note at most.
func (e *Engine) seenNotesPR(ctx context.Context, s *seenNotesStep, pass lookPass, reads *int) {
	if !e.seenNotePolled(s, pass) || !e.seenNoteFacts(ctx, s) {
		return
	}
	s.rec = s.rec.of(s.review)
	if s.rec.Whole && s.rec.Print == s.print {
		return
	}
	if _, low := e.threadsLow(ctx, s.w); low {
		return
	}
	*reads++
	threads, complete, ok := e.seenNoteThreads(ctx, s)
	if !ok {
		return
	}
	reply, more := s.plan(threads)
	if reply != nil && !e.seenNotesPost(ctx, s, *reply) {
		return
	}
	s.looked(complete, more)
	e.keepSeenNotes(s.w, s.rec)
}

// seenNotePolled reports whether magnum's poll of the step's watch, as the
// tick's pass has it, is not behind (pollBehind, the look's own check: with
// the review daemon down or its polls failing, magnum's row of the PR may
// not show what happened on GitHub) and has read the PR since its fixer
// last worked and since the pass's last note on it. It sets what the poll
// has read (polled): a poll that began after a whole interval before the
// last good one's answer has ended, so GitHub up to then is in the
// registry.
func (e *Engine) seenNotePolled(s *seenNotesStep, pass lookPass) bool {
	if e.pollBehind(pass, *s.watch, s.now) {
		return false
	}
	s.polled = pass.polls[strings.ToLower(s.watch.Owner)].LastOK.Add(-e.cfg.Daemon.PollInterval.Duration)
	return !s.polled.Before(s.rested) && !s.polled.Before(s.rec.PostedAt)
}

// seenNoteFacts reads what magnum's registry holds of the step's PR and
// reports whether its threads may get notes: the factory fixes it under
// the flip its work imported, GitHub has it open, it is your own and not
// muted, magnum's last review stands at its head, has an id and is
// seenNoteReviewAge old, the look's verdict is of that head and not older
// than the review nor than magnum's row (the look decided on what the row
// shows now), magnum's poll has read the PR since its row last changed, and
// the daemon can post as the PR's reviewing identity (the PR's, else its
// watch's), which is not the author's own account. A read that fails gives
// the PR no notes in this tick.
func (e *Engine) seenNoteFacts(ctx context.Context, s *seenNotesStep) bool {
	w, v := s.w, s.verdict
	look, err := e.d.Fixes.FixLook(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	if err != nil {
		e.log.Info("seen notes: no look at the PR in this tick", "work", w.ID, "err", err)
		return false
	}
	pr, sum := look.PR, look.Stands
	switch {
	case !look.Found, !look.HasOwner, !look.Owner.Factory(), !w.FlippedAt.Equal(look.Owner.At), pr.GHState != store.GHOpen, pr.Muted:
		return false
	case sum == nil, sum.ReviewID <= 0, s.now.Sub(sum.At) < seenNoteReviewAge:
		return false
	case v.Head != pr.HeadSHA, v.At.Before(sum.At), v.At.Before(pr.UpdatedAt):
		return false
	case s.polled.Before(pr.HeadChangedAt), s.polled.Before(store.Deref(pr.ActivityAt)), s.polled.Before(store.Deref(pr.GHUpdatedAt)):
		return false
	}
	author := store.Deref(pr.AuthorLogin)
	id := e.cfg.IdentityByName(cmp.Or(pr.Identity, s.watch.Identity))
	if author == "" || !e.cfg.SelfMatch()(author) || id == nil || id.Login == "" ||
		github.SameAccount(id.Login, github.Account(author, store.Deref(pr.AuthorType))) {
		return false
	}
	owner, name, _ := strings.Cut(w.Repo, "/")
	s.review, s.identity, s.print, s.shown = sum.ReviewID, id.Name, openPrint(pr), store.Deref(pr.GHUpdatedAt)
	s.state = seenNoteStateOf(w, s.loop, e.seenNoteLoopSaw(w, s.loop, sum.RunID, pr.HeadSHA))
	s.opts = postreview.Options{Owner: owner, Repo: name, Number: w.Number, HeadSHA: pr.HeadSHA, RunID: postreview.SeenNoteRun(sum.ReviewID),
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
// A read that fails is logged, and one that shows a comment magnum's poll
// has not read yet (a reply its row of the PR does not show) gives no
// threads either: the PR waits seenNoteRetry. A comment is unread when it is
// newer than what the watch's last good poll covers (polled), or newer than
// GitHub's updatedAt in the row (shown). The second holds where the first
// does not: the poll record is the radar's, which GitHub can answer while
// the read of the PRs' details fails, and then the row stays as it was;
// its updatedAt moves only with a details read, and is GitHub's clock, as a
// comment's time is. A row with no such time shows nothing.
func (e *Engine) seenNoteThreads(ctx context.Context, s *seenNotesStep) (threads []github.Thread, complete, ok bool) {
	s.rec.Looked = s.now
	rd, _, err := e.threadReader(s.w)
	if err == nil {
		rctx, cancel := context.WithTimeout(github.WithOp(ctx, opSeenNotes), e.fixReadFor())
		defer cancel()
		threads, complete, err = rd.AllReviewThreads(rctx, s.opts.Owner, s.opts.Repo, s.w.Number)
	}
	unread := func(t github.Thread) bool {
		return slices.ContainsFunc(t.AllComments(), func(c github.ThreadComment) bool {
			return c.CreatedAt.After(s.polled) || c.CreatedAt.After(s.shown)
		})
	}
	switch {
	case err != nil:
		e.log.Warn("seen notes: read the PR's review threads", "work", s.w.ID, "err", textx.Clip(oneLine(err.Error()), 300))
	case !slices.ContainsFunc(threads, unread):
		return threads, complete, true
	}
	s.rec.Tried = s.now
	e.keepSeenNotes(s.w, s.rec)
	return nil, false, false
}

// own reports whether c is by the step's reviewing identity or one of the
// PR's former logins, as the posting tool tells its own threads.
func (s *seenNotesStep) own(c github.ThreadComment) bool {
	a := github.Account(c.AuthorLogin, c.AuthorType)
	return github.SameAccount(a, s.opts.Login) || slices.ContainsFunc(s.opts.FormerLogins, func(f string) bool { return github.SameAccount(a, f) })
}

// noted reports whether replies, a thread's comments after its first, hold
// a seen note of magnum's (some), and one of the step's review (mine).
func (s *seenNotesStep) noted(replies []github.ThreadComment) (some, mine bool) {
	for _, c := range replies {
		if postreview.IsSeenNote(c.Body) && s.own(c) {
			run, _, _ := postreview.ParseReplyMarker(c.Body)
			some, mine = true, mine || run == s.opts.RunID
		}
	}
	return some, mine
}

// plan is the one note the step posts in threads, in GitHub's order: in the
// first thread of magnum's that is unresolved and holds its first comment
// alone, whose heading names a kind, and that the record does not say was
// noted. A thread past the review's cap gets none; more says another thread
// can get one at a later pass. The planned thread joins the record, and so
// does each thread that holds a note the record lost: the threads that
// hold the review's count toward its cap.
func (s *seenNotesStep) plan(threads []github.Thread) (reply *postreview.Reply, more bool) {
	var open []github.ThreadComment
	for _, t := range threads {
		all := t.AllComments()
		if len(all) == 0 || !s.own(all[0]) {
			continue
		}
		root := all[0]
		if some, mine := s.noted(all[1:]); some {
			s.notePosted(root.ID)
			if mine && !slices.Contains(s.rec.Threads, root.ID) {
				s.rec.Threads = append(s.rec.Threads, root.ID)
			}
		}
		if !t.Resolved && len(all) == 1 && t.CommentCount <= 1 && !slices.Contains(s.rec.Posted, root.ID) {
			open = append(open, root)
		}
	}
	for _, root := range open {
		kind, ok := seenNoteKindOf(root.Body)
		planned := slices.Contains(s.rec.Threads, root.ID)
		switch {
		case !ok, !planned && len(s.rec.Threads) >= seenNotesPerReview:
			continue
		case reply != nil:
			return reply, true
		}
		reply = &postreview.Reply{CommentID: root.ID, Kind: postreview.ReplyAck, Body: s.note(root, kind)}
		if !planned {
			s.rec.Threads = append(s.rec.Threads, root.ID)
		}
	}
	return reply, false
}

// notePosted records that the thread comment id starts holds a note.
func (s *seenNotesStep) notePosted(id int64) {
	if slices.Contains(s.rec.Posted, id) {
		return
	}
	s.rec.Posted = append(s.rec.Posted, id)
	if n := len(s.rec.Posted); n > seenNotesPostedMax {
		s.rec.Posted = slices.Clone(s.rec.Posted[n-seenNotesPostedMax:])
	}
}

// note is the words of the note under root, a finding of kind k: its lead
// and, unless it is the author's call, the loop's state. A call is a thread
// the loop's record names as one whose choice is the author's: the record
// says so, or the review's own comment does ("This is the author's call.").
func (s *seenNotesStep) note(root github.ThreadComment, k seenNoteKind) string {
	calls := seenNoteCalls(s.loop)
	authors, called := calls[root.ID]
	call := called && (authors || fixwork.HasAuthorsCall(root.Body))
	lead := seenNoteLead(k, call)
	if call {
		return lead
	}
	others := false // the loop's record names a call in another thread
	for id := range calls {
		others = others || id != root.ID
	}
	if why := seenNoteReason(s.state, s.w, k, others); why != "" {
		return lead + " " + why
	}
	return lead
}

// looked records what the step's look leaves, once its note is posted: a
// list GitHub cut short is looked at again after seenNoteRetry, a PR with
// another thread to note at a later pass, and one with none is whole until
// magnum's row of it changes.
func (s *seenNotesStep) looked(complete, more bool) {
	s.rec.Tried, s.rec.Whole, s.rec.Print = time.Time{}, false, ""
	switch {
	case !complete:
		s.rec.Tried = s.now
	case !more:
		s.rec.Whole, s.rec.Print = true, s.print
	}
}

// seenNotesPost posts reply, the step's note, as the PR's reviewing
// identity through the judge's posting tool (postreview.RunReplies: it gets
// the run's ack marker, and a thread that holds it already gets nothing),
// the record written first, under the fix lane's bound. A note that is
// there afterwards, posted now or found, is recorded as posted, with the
// time the next one waits from, and a new one is said in an event
// (fix.seen_notes). A record that cannot be written posts nothing; a post
// that fails, or that the tool refuses, is logged and waits seenNoteRetry.
func (e *Engine) seenNotesPost(ctx context.Context, s *seenNotesStep, reply postreview.Reply) bool {
	w := s.w
	if !e.keepSeenNotes(w, s.rec) {
		return false
	}
	data, err := json.Marshal(postreview.RepliesFile{Replies: []postreview.Reply{reply}})
	if err != nil {
		return false
	}
	pctx, cancel := context.WithTimeout(github.WithOp(ctx, opSeenNotes), e.fixReadFor())
	defer cancel()
	out := postreview.RunReplies(pctx, postreview.Deps{GitHub: s.gh}, s.opts, data)
	if out.Status != postreview.StatusReplied {
		e.log.Warn("seen notes: post the note", "work", w.ID, "status", out.Status, "err", textx.Clip(oneLine(out.Message), 300),
			"problems", len(out.Problems))
		s.rec.Tried = e.now()
		e.keepSeenNotes(w, s.rec)
		return false
	}
	s.notePosted(reply.CommentID)
	s.rec.PostedAt = e.now()
	if slices.ContainsFunc(out.Replies, func(r postreview.PostedReply) bool { return !r.Already }) {
		e.event(ctx, w.TaskID, "fix.seen_notes", registry.PhaseInfo, fmt.Sprintf("%s: the seen note posted in a thread of magnum's that nobody "+
			"works on now (comment %d), as %s (review %d): it answers no finding and starts no fix", workKey(w), reply.CommentID,
			s.identity, s.review))
	}
	return true
}
