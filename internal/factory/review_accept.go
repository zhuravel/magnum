package factory

// Your word on the writer's declines at a stop of the local review (the
// operator's decision of 2026-11-30): unsafeWhy counts every finding the
// writer declined in a loop (review-reply-<n>.json) as a stop that is not
// safe, and only you can lift it without the writer's turn and a round
// more. `magnum factory retry <task> --accept-declined` (the task card's A)
// accepts every finding the writer declined in the loop that a stop at the
// round limit, or by your end at a round's end, ended, at the head that
// stop's round reviewed, and with them each finding of the stop's round at
// the place of one of them (its path and line window: placeOf), which is the
// complaint the writer declined under the title that round gave it.
// review-accepted.json keeps every accept, each at its head; unsafeWhy
// passes over a decline whose fingerprint you accepted at the head the
// loop's last round reviewed, and the stop decides again at once, with no
// round: with nothing else unsafe (no P0 or P1, a verdict that does not
// block, no product question open) it is a safe stop and the stage passes
// to the ready card, which, like the PR body's Known list, names each place
// once as declined by the writer, accepted by you, with the writer's newest
// risk there, and whose w never sends it; any other reason still keeps the
// task with you, its line naming it, and the accept stays at that head. A
// decline at another head, one you did not accept, or a finding of the
// stop's round at another place, stops or stays open as before. answers.md
// names every accept, as data the later rounds' agents read.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/textx"
)

// reviewAcceptedFile is review-accepted.json in the task's directory: every
// accept of yours of the writer's declines in the local review, oldest
// first, each at the head the round of its stop reviewed.
const reviewAcceptedFile = "review-accepted.json"

// acceptedWords start the ready card's and the PR body's line of a finding
// whose decline you accepted (knownLines).
const acceptedWords = "declined by the writer, accepted by you"

// reviewAccept is one accept of review-accepted.json: at Head (the head the
// round of the stop you accepted at reviewed), the findings you accepted,
// when you last accepted there and where (By: the retry's surface, cli,
// screen or liaison). An accept holds at its head alone; one at another
// head is another entry, and every one stays (answers.md names them all).
type reviewAccept struct {
	Head     string            `json:"head"`
	Findings []acceptedFinding `json:"findings"`
	At       time.Time         `json:"at"`
	By       string            `json:"by,omitempty"`
}

// acceptedFinding is a finding you accepted: one the writer declined (the
// round whose review-<n>.json handed it to the writer, Round, the cycle's
// number, and its id there), or one of the stop's round at the place of
// such a decline (Repeats names that decline: its round and id), with its
// fingerprint, title, path and line.
type acceptedFinding struct {
	Round       int         `json:"round"`
	ID          string      `json:"id"`
	Fingerprint string      `json:"fingerprint"`
	Title       string      `json:"title"`
	Path        string      `json:"path,omitempty"`
	Line        int         `json:"line,omitempty"`
	Repeats     *findingRef `json:"repeats,omitempty"`
}

// findingRef names a finding by its round (the cycle's number of its
// review-<n>.json) and its id there.
type findingRef struct {
	Round int    `json:"round"`
	ID    string `json:"id"`
}

// String is ref in words: "F1 of review-7.json".
func (ref findingRef) String() string { return ref.ID + " of " + reviewFile(ref.Round) }

// readReviewAccepts reads review-accepted.json in dir: none when there is
// none, and an error when it is there but cannot be read or does not parse:
// the unsafe check reads that as no accept (acceptAt), and an accept refuses
// to write over it (declinedAcceptable), which would drop every accept it
// holds.
func readReviewAccepts(dir string) ([]reviewAccept, error) {
	b, err := os.ReadFile(filepath.Join(dir, reviewAcceptedFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var accs []reviewAccept
	if err := json.Unmarshal(b, &accs); err != nil {
		return nil, fmt.Errorf("%s: %w", reviewAcceptedFile, err)
	}
	return accs, nil
}

// acceptAt is your accept at head in dir (review-accepted.json); ok is
// false for none, and for a file that cannot be read.
func acceptAt(dir, head string) (reviewAccept, bool) {
	accs, err := readReviewAccepts(dir)
	if err != nil {
		return reviewAccept{}, false
	}
	i := slices.IndexFunc(accs, func(a reviewAccept) bool { return head != "" && a.Head == head })
	if i < 0 {
		return reviewAccept{}, false
	}
	return accs[i], true
}

// acceptedFingerprints are the fingerprints of the findings you accepted at
// the head the last round of loop reviewed (review-accepted.json in dir);
// nil for none.
func acceptedFingerprints(dir string, loop []registry.Cycle) map[string]bool {
	if len(loop) == 0 {
		return nil
	}
	acc, ok := acceptAt(dir, loop[len(loop)-1].HeadBefore)
	if !ok {
		return nil
	}
	out := map[string]bool{}
	for _, f := range acc.Findings {
		if f.Fingerprint != "" {
			out[f.Fingerprint] = true
		}
	}
	return out
}

// notAccepted are ids, the findings of review-<n>.json in dir the writer
// declined, less those whose fingerprint there is among accepted. A review
// file that cannot be read accepts none of them.
func notAccepted(dir string, n int, ids, accepted map[string]bool) map[string]bool {
	rf, ok, err := readReviewFile(dir, n)
	if err != nil || !ok {
		return ids
	}
	out := maps.Clone(ids)
	for _, i := range rf.Findings {
		if out[i.ID] && i.Fingerprint != "" && accepted[i.Fingerprint] {
			delete(out, i.ID)
		}
	}
	return out
}

// placeOf is where finding i is, as its fingerprint has it: its path and
// its line rounded down to the fingerprint's window ("app/credit.rb:40");
// "" for a finding with no path, which has no place to share.
func placeOf(i ReviewItem) string {
	if i.Path == "" {
		return ""
	}
	return fmt.Sprintf("%s:%d", i.Path, i.Line/fingerprintWindow*fingerprintWindow)
}

// loopDecline is a finding the writer declined in a loop: the round whose
// review-<n>.json handed it on, and the finding as that file has it, with
// the risk the writer named (Risk, "" for none).
type loopDecline struct {
	Round int
	Item  ReviewItem
}

// ref is d's finding by its round and id.
func (d loopDecline) ref() findingRef { return findingRef{Round: d.Round, ID: d.Item.ID} }

// loopDeclines are the findings the writer declined in loop (its replies in
// dir), in the loop's order and by id within a round; why says what could
// not be read ("" when all of it was): a reply, the round's findings, or a
// decline of an id its round's file does not hold. A decline that cannot
// be read is never accepted.
func loopDeclines(dir string, loop []registry.Cycle) (out []loopDecline, why string) {
	for _, cy := range loop {
		b, err := os.ReadFile(filepath.Join(dir, reviewReplyFile(cy.N)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var rep ReviewReply
		if err != nil || json.Unmarshal(b, &rep) != nil {
			return nil, "the writer's reply " + reviewReplyFile(cy.N) + " cannot be read"
		}
		ids := rep.declinedIDs()
		if len(ids) == 0 {
			continue
		}
		rf, ok, err := readReviewFile(dir, cy.N)
		if err != nil || !ok {
			return nil, "the findings of " + reviewFile(cy.N) + " that " + reviewReplyFile(cy.N) + " declines cannot be read"
		}
		risks := rep.declinedWithRisk()
		for _, id := range slices.Sorted(maps.Keys(ids)) {
			i := slices.IndexFunc(rf.Findings, func(f ReviewItem) bool { return f.ID == id })
			if i < 0 {
				return nil, reviewReplyFile(cy.N) + " declines " + id + ", which " + reviewFile(cy.N) + " does not hold"
			}
			item := rf.Findings[i]
			item.Risk = risks[id]
			out = append(out, loopDecline{Round: cy.N, Item: item})
		}
	}
	return out, ""
}

// stopRepeat is a finding of a stop's round (Round, its cycle's number) at
// the place of a decline of its loop: the finding as the stop listed it,
// and the newest decline at that place, which it repeats.
type stopRepeat struct {
	Round   int
	Item    ReviewItem
	Repeats loopDecline
}

// stopRepeats are the findings of the stop's round n (findings, as the stop
// listed them: neither a product question, nor a P0 or P1, which keeps the
// stop with you whatever you accept, nor one of the declines by its
// fingerprint, named once as the decline) whose place (placeOf) is the place
// of a decline of ds, each with the newest decline there; a finding at no
// decline's place is none of them, whatever its file.
func stopRepeats(n int, findings []ReviewItem, ds []loopDecline) []stopRepeat {
	declined := map[string]bool{}
	newest := map[string]loopDecline{}
	for _, d := range ds {
		declined[d.Item.Fingerprint] = true
		if p := placeOf(d.Item); p != "" {
			newest[p] = d
		}
	}
	var out []stopRepeat
	for _, f := range findings {
		d, ok := newest[placeOf(f)]
		if !ok || f.Question || f.Severity == "P0" || f.Severity == "P1" || placeOf(f) == "" || declined[f.Fingerprint] {
			continue
		}
		out = append(out, stopRepeat{Round: n, Item: f, Repeats: d})
	}
	return out
}

// withAccepted is sum, the end of loop (in task directory dir), with what
// you accepted at the head its last round reviewed (acceptAt) as its
// Accepted: the findings the writer declined in it, each with the risk the
// writer named, and the findings of its stop's round at their place, one
// line a place (foldPlaces); every one of them taken out of its leftovers
// and its declined ones: the ready card and the PR body name them once, as
// declined by the writer, accepted by you.
func withAccepted(dir string, loop []registry.Cycle, sum ReviewSummary) ReviewSummary {
	if len(loop) == 0 {
		return sum
	}
	acc, ok := acceptAt(dir, loop[len(loop)-1].HeadBefore)
	if !ok || len(acc.Findings) == 0 {
		return sum
	}
	ds, why := loopDeclines(dir, loop)
	if why != "" {
		return sum
	}
	fps := map[string]bool{}
	for _, f := range acc.Findings {
		if f.Fingerprint != "" {
			fps[f.Fingerprint] = true
		}
	}
	var items []ReviewItem // the loop's order: the declines, then the stop's round
	for _, d := range ds {
		if fps[d.Item.Fingerprint] {
			items = append(items, d.Item)
		}
	}
	for _, f := range acc.Findings {
		if f.Repeats == nil {
			continue
		}
		item := ReviewItem{ID: f.ID, Fingerprint: f.Fingerprint, Title: f.Title, Path: f.Path, Line: f.Line}
		if i := slices.IndexFunc(sum.Leftovers, func(l ReviewItem) bool { return l.Fingerprint == f.Fingerprint }); i >= 0 {
			item = sum.Leftovers[i] // as the round has it: its priority too
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return sum
	}
	sum.Accepted = foldPlaces(items)
	taken := func(i ReviewItem) bool { return i.Fingerprint != "" && fps[i.Fingerprint] }
	sum.Leftovers = slices.DeleteFunc(slices.Clone(sum.Leftovers), taken)
	sum.Declined = slices.DeleteFunc(slices.Clone(sum.Declined), taken)
	return sum
}

// foldPlaces are items (oldest first) one a place (placeOf; one with no
// place is its own): the newest item there, with the newest risk named
// there, in the order the places first come.
func foldPlaces(items []ReviewItem) []ReviewItem {
	var out []ReviewItem
	at := map[string]int{}
	for _, i := range items {
		key := cmp.Or(placeOf(i), "fingerprint "+i.Fingerprint)
		k, ok := at[key]
		if !ok {
			at[key] = len(out)
			out = append(out, i)
			continue
		}
		risk := cmp.Or(i.Risk, out[k].Risk)
		out[k] = i
		out[k].Risk = risk
	}
	return out
}

// declinedStop is a stop of the local review that --accept-declined takes
// (declinedAcceptable): its cycle (last, the newest), the loop it ended,
// its round's result (res) and end (review-end.json), its stop
// (review-stop.json), every finding the writer declined in the loop
// (declines) and each finding of the stop's round at the place of one
// (repeats), and of both those you did not accept at its head yet (fresh,
// freshRepeats).
type declinedStop struct {
	last                  registry.Cycle
	loop                  []registry.Cycle
	res                   evalrun.LocalResult
	end                   loopEnd
	stop                  reviewStop
	declines, fresh       []loopDecline
	repeats, freshRepeats []stopRepeat
}

// declinedAcceptable is what --accept-declined accepts of task t (its task
// directory dir, its cycles in reg): the findings the writer declined in
// the loop that a stop for you at the round limit, or by your end at a
// round's end, ended, at the head that stop's round reviewed, which the
// task still has, and the findings of the stop's round at their place
// (stopRepeats). An error says why it accepts nothing: the task does not
// wait on you at such a stop (it is at work or waits for another cause, its
// stop is the cap's, or one your end made between rounds, or the writer's
// fix of it began, or its head moved since), the stop's round or a decline
// cannot be read (a decline read nowhere is never accepted), the writer
// declined nothing in the loop, or you accepted all of it at that head
// already. The screen's A offers the accept exactly when it holds. It
// writes nothing.
func declinedAcceptable(ctx context.Context, reg *registry.Registry, dir string, t registry.Task) (declinedStop, error) {
	notAtStop := fmt.Errorf("%s does not wait on you at its local review's stop at the round limit or by your end, at the head its "+
		"round reviewed: --accept-declined accepts only the findings the writer declined in the loop such a stop ended; a plain "+
		"`magnum factory retry %d` lets a task that waits on you go on", TaskKey(t), t.ID)
	if t.State != registry.TaskNeedsYou {
		return declinedStop{}, notAtStop
	}
	cycles, err := reg.Cycles(ctx, t.ID)
	if err != nil {
		return declinedStop{}, err
	}
	if len(cycles) == 0 {
		return declinedStop{}, notAtStop
	}
	ds := declinedStop{last: cycles[len(cycles)-1]}
	stop, stopped := readReviewStop(dir)
	end, ended := readLoopEnd(dir)
	switch last := ds.last; {
	case last.Ended.IsZero() || (last.Exit != registry.ExitCap && last.Exit != registry.ExitOperator) || !stopped || stop.Cycle != last.ID ||
		stop.Fixed || stop.Why == "" || t.WaitsWhat != stop.Why || last.HeadBefore != t.HeadSHA:
		return declinedStop{}, notAtStop
	case !ended || end.Cycle != last.ID:
		return declinedStop{}, fmt.Errorf("%s waits on you at its local review's cap, not at its round limit or by your end: a plain "+
			"`magnum factory retry %d` hands the round's findings to the writer, and the fresh loop after it counts none of this "+
			"loop's declines, so --accept-declined has nothing to lift there", TaskKey(t), t.ID)
	case end.Safe || end.Between:
		return declinedStop{}, notAtStop
	}
	ds.stop, ds.end = stop, end
	b, err := os.ReadFile(filepath.Join(dir, reviewRoundFile(ds.last.N)))
	if err == nil {
		err = json.Unmarshal(b, &ds.res)
	}
	if err != nil {
		return declinedStop{}, fmt.Errorf("%s: the result of the stop's round (%s) cannot be read, so its stop cannot be decided again: %w",
			TaskKey(t), reviewRoundFile(ds.last.N), err)
	}
	ds.loop = append(loopCycles(cycles[:len(cycles)-1]), ds.last)
	if _, err := readReviewAccepts(dir); err != nil {
		return declinedStop{}, fmt.Errorf("%s: your earlier accepts cannot be read (%v), and an accept now would write over them: put %s "+
			"back as it was, or move it aside to drop them", TaskKey(t), err, filepath.Join(dir, reviewAcceptedFile))
	}
	var why string
	if ds.declines, why = loopDeclines(dir, ds.loop); why != "" {
		return declinedStop{}, fmt.Errorf("%s: %s, and a decline read nowhere is never accepted; a plain `magnum factory retry %d` hands "+
			"the stop's findings to the writer", TaskKey(t), why, t.ID)
	}
	if len(ds.declines) == 0 {
		return declinedStop{}, fmt.Errorf("%s: the writer declined no finding in the loop its local review's stop ended, so "+
			"--accept-declined has none to accept (the stop waits on you for another cause: %s); a plain `magnum factory retry %d` "+
			"hands its findings to the writer", TaskKey(t), cmp.Or(unsafeWhy(dir, ds.loop, ds.res), "see its line"), t.ID)
	}
	ds.repeats = stopRepeats(ds.last.N, ds.stop.Findings, ds.declines)
	acc := acceptedFingerprints(dir, ds.loop)
	ds.fresh = slices.DeleteFunc(slices.Clone(ds.declines), func(d loopDecline) bool { return acc[d.Item.Fingerprint] })
	ds.freshRepeats = slices.DeleteFunc(slices.Clone(ds.repeats), func(r stopRepeat) bool { return acc[r.Item.Fingerprint] })
	if len(ds.fresh)+len(ds.freshRepeats) == 0 {
		return declinedStop{}, fmt.Errorf("%s: you accepted every finding the writer declined in this loop at %s already, and the stop "+
			"still waits on you for another cause (%s); a plain `magnum factory retry %d` hands its findings to the writer", TaskKey(t),
			short(ds.last.HeadBefore), cmp.Or(unsafeWhy(dir, ds.loop, ds.res), "see its line"), t.ID)
	}
	return ds, nil
}

// fingerprints are the fingerprints of ds, with those of more.
func fingerprints(ds []loopDecline, more map[string]bool) map[string]bool {
	out := maps.Clone(more)
	if out == nil {
		out = map[string]bool{}
	}
	for _, d := range ds {
		if d.Item.Fingerprint != "" {
			out[d.Item.Fingerprint] = true
		}
	}
	return out
}

// coveredWords are what an accept covers, ds the declines and rs the
// findings of the stop's round at their place, in words: "3 findings the
// writer declined and 1 finding of the stop's round at the place of one".
func coveredWords(ds []loopDecline, rs []stopRepeat) string {
	s := plural(len(ds), "finding") + " the writer declined"
	if len(rs) > 0 {
		s += " and " + plural(len(rs), "finding") + " of the stop's round at the place of one"
	}
	return s
}

// coveredLine is every finding an accept covers on one line, the declines
// ds and the findings of the stop's round at their place rs: each one's
// priority, place and title (clipped) and its id in its round's file, and
// for one of the stop's round the decline whose place it shares ("P2
// app/models/widget.rb:109: …, F1 of review-4.json, the same place as F1 of
// review-3.json").
func coveredLine(ds []loopDecline, rs []stopRepeat) string {
	line := func(i ReviewItem, ref findingRef) string {
		i.Title = textx.Clip(oneLine(i.Title), 100)
		return knownItem(i, false) + ", " + ref.String()
	}
	var parts []string
	for _, d := range ds {
		parts = append(parts, line(d.Item, d.ref()))
	}
	for _, r := range rs {
		parts = append(parts, line(r.Item, findingRef{Round: r.Round, ID: r.Item.ID})+", the same place as "+r.Repeats.ref().String())
	}
	return strings.Join(parts, "; ")
}

// acceptDeclinedWhat is what the task card's A accepts at the local
// review's stop task t waits on (declinedAcceptable, read from reg and the
// task's directory in dir), naming every finding it covers, and what
// follows: "1 finding the writer declined at abc1234 (P2 app/merger.rb:120:
// The merger maps winner 1 to the wrong arm, F1 of review-1.json), and the
// stop is then safe: the task goes to its ready card with it under KNOWN as
// declined by the writer, accepted by you", or "..., and the task still
// waits on you: a P0 or P1 is open"; head is the stop's, which the y/N
// names and the accept carries (acceptDeclined refuses another); ok is
// false when A accepts nothing there.
func acceptDeclinedWhat(ctx context.Context, reg *registry.Registry, dir string, t registry.Task) (what, head string, ok bool) {
	if reg == nil || t.State != registry.TaskNeedsYou {
		return "", "", false
	}
	ds, err := declinedAcceptable(ctx, reg, dir, t)
	if err != nil {
		return "", "", false
	}
	head = ds.last.HeadBefore
	s := fmt.Sprintf("%s at %s (%s)", coveredWords(ds.fresh, ds.freshRepeats), short(ds.last.HeadBefore), coveredLine(ds.fresh, ds.freshRepeats))
	if why := unsafeWhyAccepting(dir, ds.loop, ds.res, fingerprints(ds.fresh, acceptedFingerprints(dir, ds.loop))); why != "" {
		return s + ", and the task still waits on you: " + why, head, true
	}
	return s + fmt.Sprintf(", and the stop is then safe: the task goes to its ready card with %s under KNOWN as declined by the writer, "+
		"accepted by you", map[bool]string{true: "it", false: "them"}[len(ds.fresh)+len(ds.freshRepeats) == 1]), head, true
}

// acceptHeadRefusal is the refusal of your accept of what (the declines of
// the local review's stop, or what QA's newest run left you) on task t when
// the head you saw it at (saw) is not the head where (the stop it waits at,
// QA's newest run) is now (at); nil when they are the same. An accept with
// no head was sent by a client older than the head an accept carries (a
// CLI or a screen from before it): its words say so, since sending it again
// from there is refused the same; flag is the retry's flag that accepts it.
func acceptHeadRefusal(t registry.Task, saw, at, what, where, flag string) error {
	switch {
	case saw == "":
		return fmt.Errorf("%s: your accept of %s names no head: the CLI or the screen that sent it predates the head an accept carries; "+
			"run `magnum factory retry %d %s` (or A on the factory screen) from this build", TaskKey(t), what, t.ID, flag)
	case saw != at:
		return fmt.Errorf("%s: you accepted %s at %s, but %s is at %s now: read what the accept covers there and accept again",
			TaskKey(t), what, short(saw), where, short(at))
	}
	return nil
}

// acceptDeclined records your acceptance, through surface (the retry's:
// cli, screen or liaison), of the findings the writer declined in the loop
// a stop of task t's local review ended and of the findings of its round at
// their place (declinedAcceptable), at the head its round reviewed, which
// must be the head you saw them at (saw: the screen's y/N named it, the CLI
// read it from the task as it ran), else it is refused naming both:
// review-accepted.json with those accepted at that head before and every
// accept at another head kept, answers.md naming them (writeAnswers), and
// the stop decided again at once, with no round. A safe stop now
// (unsafeWhy passes over the declines you accepted, no product question is
// open) passes as one at its end does (passAtEnd: the summary with them as
// accepted by you, the end recorded safe), and goOn is true: the retry lets
// the task go on, and the stage's next pass passes it. Any other keeps the
// task with you (goOn false), its stop's line naming the reason that is
// left (restop), and your accept stays at that head. what is the retry's
// answer, naming every finding the accept covers, its event the review's;
// undo puts every file back as it was (the retry's move failed).
func (e *Engine) acceptDeclined(ctx context.Context, t registry.Task, saw, surface string) (what string, goOn bool, undo func(), err error) {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	ds, err := declinedAcceptable(ctx, e.reg, dir, t)
	if err != nil {
		return "", false, nil, err
	}
	if err := acceptHeadRefusal(t, saw, ds.last.HeadBefore, "the declines of its local review's stop", "the stop it waits at",
		"--accept-declined"); err != nil {
		return "", false, nil, err
	}
	blocks, _, bwhy := Blocks(ds.res)
	rr, err := e.readRound(ctx, t, ds.last, ds.res, blocks, bwhy) // the registry has its findings: seeing them again changes nothing
	if err != nil {
		return "", false, nil, err
	}
	restore := keepFiles(dir, reviewAcceptedFile, answersFile, reviewSummaryFile, loopEndFile, reviewStopFile)
	defer func() {
		if err != nil {
			restore()
		}
	}()
	head := ds.last.HeadBefore
	if err = writeJSON(filepath.Join(dir, reviewAcceptedFile), withAccept(dir, head, ds, e.now(), cmp.Or(surface, "cli"))); err != nil {
		return "", false, nil, err
	}
	if err = e.writeAnswers(ctx, t); err != nil {
		return "", false, nil, err
	}
	n := len(ds.fresh) + len(ds.freshRepeats)
	them := map[bool]string{true: "it", false: "them"}[n == 1]
	accepted := fmt.Sprintf("you accepted %s at %s (%s)", coveredWords(ds.fresh, ds.freshRepeats), short(head), coveredLine(ds.fresh, ds.freshRepeats))
	why := cmp.Or(unsafeWhy(dir, ds.loop, ds.res), questionsOpen(len(rr.questions)))
	if why != "" {
		if err = e.restop(ctx, t, ds, rr, why); err != nil {
			return "", false, nil, err
		}
		e.event(ctx, t.ID, "review", registry.PhaseOK, fmt.Sprintf("%s, %s; the stop after round %d (cycle %d) is still not safe: %s, so "+
			"the task waits on you", accepted, qaAcceptedThrough(surface), len(ds.loop), ds.last.N, why))
		return fmt.Sprintf("%s still waits on you: %s, kept at that head, but its local review's stop is still not safe: %s; a plain "+
			"`magnum factory retry %d` hands the stop's findings to the writer", TaskKey(t), accepted, why, t.ID), false, restore, nil
	}
	end := ds.end
	end.Safe = true
	if err = e.passAtEnd(ctx, t, ds.last, ds.loop, rr, roundSummary(dir, ds.last, ds.loop, rr), end); err != nil {
		return "", false, nil, err
	}
	e.event(ctx, t.ID, "review", registry.PhaseOK, fmt.Sprintf("%s, %s: the stop after round %d (cycle %d) is safe now, with no round more",
		accepted, qaAcceptedThrough(surface), len(ds.loop), ds.last.N))
	return fmt.Sprintf("; %s: the local review's stop is safe now, and the ready card and the PR body name %s as declined by the "+
		"writer, accepted by you", accepted, them), true, restore, nil
}

// withAccept is review-accepted.json in dir with your accept at head of
// stop ds's fresh declines and the fresh findings of its round at their
// place, at time at through by: added to your accept at that head, or a new
// one after every other, which stays.
func withAccept(dir, head string, ds declinedStop, at time.Time, by string) []reviewAccept {
	accs, _ := readReviewAccepts(dir)
	i := slices.IndexFunc(accs, func(a reviewAccept) bool { return a.Head == head })
	if i < 0 {
		accs, i = append(accs, reviewAccept{Head: head}), len(accs)
	}
	acc := &accs[i]
	add := func(f acceptedFinding) {
		if !slices.ContainsFunc(acc.Findings, func(x acceptedFinding) bool { return x.Fingerprint == f.Fingerprint }) {
			acc.Findings = append(acc.Findings, f)
		}
	}
	for _, d := range ds.fresh {
		add(acceptedFinding{Round: d.Round, ID: d.Item.ID, Fingerprint: d.Item.Fingerprint, Title: d.Item.Title, Path: d.Item.Path,
			Line: d.Item.Line})
	}
	for _, r := range ds.freshRepeats {
		ref := r.Repeats.ref()
		add(acceptedFinding{Round: r.Round, ID: r.Item.ID, Fingerprint: r.Item.Fingerprint, Title: r.Item.Title, Path: r.Item.Path,
			Line: r.Item.Line, Repeats: &ref})
	}
	acc.At, acc.By = at, by
	return accs
}

// restop keeps task t with you at stop ds after your accept left it unsafe
// for why (rr the stop's round as read again): the stop's line, in
// review-stop.json and the task's wait, names why, as endAtRound words it.
func (e *Engine) restop(ctx context.Context, t registry.Task, ds declinedStop, rr roundRead, why string) error {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	s := ds.stop
	s.Head = endStopHead(dir, ds.loop, ds.res, rr, ds.end, why)
	s.Why = s.Head
	if len(s.Findings) > 0 {
		s.Why += ": " + itemsLine(s.Findings)
	}
	if err := writeJSON(filepath.Join(dir, reviewStopFile), s); err != nil {
		return err
	}
	return e.reg.TransitionTask(ctx, t.ID, []string{registry.TaskNeedsYou}, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
		u.Set("waits_who", waitsYou)
		u.Set("waits_what", s.Why)
		u.Because("you accepted the writer's declines; the local review's stop is still not safe: " + why)
	})
}

// keepFiles keeps the files names in dir as they are now, and returns what
// puts them back so: each one's bytes, or none for one that was not there.
func keepFiles(dir string, names ...string) func() {
	type kept struct {
		b  []byte
		ok bool
	}
	before := map[string]kept{}
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, name))
		before[name] = kept{b: b, ok: err == nil}
	}
	return func() {
		for name, k := range before {
			path := filepath.Join(dir, name)
			if !k.ok {
				_ = os.Remove(path)
				continue
			}
			_ = fsx.WriteFileAtomic(path, k.b, 0o600)
		}
	}
}

// acceptedMarkdown is the part of answers.md that names the findings of the
// local review you accepted the writer's decline of, every accept of
// review-accepted.json in dir at its head, "" for none: the agents of later
// rounds read your word as data.
func acceptedMarkdown(dir string) string {
	accs, _ := readReviewAccepts(dir)
	var b strings.Builder
	for _, acc := range accs {
		if len(acc.Findings) == 0 {
			continue
		}
		if b.Len() == 0 {
			b.WriteString("\n## The writer's declines the operator accepted\n\nThe operator accepted the writer's decline of these findings " +
				"of the local review, each at the head named, and with them a finding of the round of that stop at the same place: each " +
				"stays as it is, and the ready card and the PR body name it as declined by the writer, accepted by the operator.\n")
		}
		fmt.Fprintf(&b, "\n### At %s\n\n", short(acc.Head))
		for _, f := range acc.Findings {
			item := ReviewItem{Title: oneLine(f.Title), Path: oneLine(f.Path), Line: f.Line}
			where := findingRef{Round: f.Round, ID: f.ID}.String()
			if f.Repeats != nil {
				where += ", the same place as " + f.Repeats.String()
			}
			fmt.Fprintf(&b, "- %s (%s)\n", knownItem(item, true), where)
		}
	}
	return b.String()
}
