package factory

// Your word on the writer's declines at a stop of the local review (the
// operator's decision of 2026-11-30): unsafeWhy counts every finding the
// writer declined in a loop (review-reply-<n>.json) as a stop that is not
// safe, and only you can lift it without the writer's turn and a round
// more. `magnum factory retry <task> --accept-declined` (the task card's A)
// accepts every finding the writer declined in the loop that a stop at the
// round limit, or by your end at a round's end, ended, at the head that
// stop's round reviewed: review-accepted.json records them, unsafeWhy
// passes over a decline whose fingerprint you accepted at the head the
// loop's last round reviewed, and the stop decides again at once, with no
// round: with nothing else unsafe (no P0 or P1, a verdict that does not
// block, no product question open) it is a safe stop and the stage passes
// to the ready card, which, like the PR body's Known list, names each as
// declined by the writer, accepted by you, with the writer's risk, and
// whose w never sends it; any other reason still keeps the task with you,
// its line naming it, and the accept stays at that head. A decline at
// another head, or one you did not accept, stops as before. answers.md
// names what you accepted, as data the later rounds' agents read.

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

// reviewAcceptedFile is review-accepted.json in the task's directory: the
// findings the writer declined in the local review that you accepted, at
// the head a stop's round reviewed.
const reviewAcceptedFile = "review-accepted.json"

// acceptedWords start the ready card's and the PR body's line of a finding
// whose decline you accepted (knownLines).
const acceptedWords = "declined by the writer, accepted by you"

// reviewAccepted is review-accepted.json: at Head (the head the round of
// the stop you accepted them at reviewed), the declines you accepted, when
// you last accepted and where (By: the retry's surface, cli, screen or
// liaison). An accept at another head replaces it: an accept holds at its
// head alone.
type reviewAccepted struct {
	Head     string            `json:"head"`
	Findings []acceptedDecline `json:"findings"`
	At       time.Time         `json:"at"`
	By       string            `json:"by,omitempty"`
}

// acceptedDecline is a finding whose decline you accepted: the round whose
// review-<n>.json handed it to the writer (Round, the cycle's number), its
// id there, its fingerprint, title, path and line.
type acceptedDecline struct {
	Round       int    `json:"round"`
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Title       string `json:"title"`
	Path        string `json:"path,omitempty"`
	Line        int    `json:"line,omitempty"`
}

// readReviewAccepted reads review-accepted.json in dir; ok is false when
// there is none, or it does not parse.
func readReviewAccepted(dir string) (reviewAccepted, bool) {
	var acc reviewAccepted
	b, err := os.ReadFile(filepath.Join(dir, reviewAcceptedFile))
	return acc, err == nil && json.Unmarshal(b, &acc) == nil
}

// acceptedFingerprints are the fingerprints of the findings you accepted
// the writer's decline of at the head the last round of loop reviewed
// (review-accepted.json in dir); nil for none.
func acceptedFingerprints(dir string, loop []registry.Cycle) map[string]bool {
	if len(loop) == 0 {
		return nil
	}
	acc, ok := readReviewAccepted(dir)
	if !ok || acc.Head == "" || acc.Head != loop[len(loop)-1].HeadBefore {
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

// loopDecline is a finding the writer declined in a loop: the round whose
// review-<n>.json handed it on, and the finding as that file has it, with
// the risk the writer named (Risk, "" for none).
type loopDecline struct {
	Round int
	Item  ReviewItem
}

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

// withAccepted is sum, the end of loop (in task directory dir), with the
// findings the writer declined in it that you accepted at the head its last
// round reviewed (acceptedFingerprints) as its Accepted, each with the risk
// the writer named, and taken out of its leftovers and its declined ones:
// the ready card and the PR body name them once, as declined by the
// writer, accepted by you.
func withAccepted(dir string, loop []registry.Cycle, sum ReviewSummary) ReviewSummary {
	acc := acceptedFingerprints(dir, loop)
	if len(acc) == 0 {
		return sum
	}
	ds, why := loopDeclines(dir, loop)
	if why != "" {
		return sum
	}
	byFP := map[string]int{}
	for _, d := range ds {
		fp := d.Item.Fingerprint
		if !acc[fp] {
			continue
		}
		if i, ok := byFP[fp]; ok { // declined again in a later round: its newest risk, when it named one
			sum.Accepted[i].Risk = cmp.Or(d.Item.Risk, sum.Accepted[i].Risk)
			continue
		}
		byFP[fp] = len(sum.Accepted)
		sum.Accepted = append(sum.Accepted, d.Item)
	}
	if len(sum.Accepted) == 0 {
		return sum
	}
	accepted := func(i ReviewItem) bool { _, ok := byFP[i.Fingerprint]; return ok && i.Fingerprint != "" }
	sum.Leftovers = slices.DeleteFunc(slices.Clone(sum.Leftovers), accepted)
	sum.Declined = slices.DeleteFunc(slices.Clone(sum.Declined), accepted)
	return sum
}

// declinedStop is a stop of the local review that --accept-declined takes
// (declinedAcceptable): its cycle (last, the newest), the loop it ended,
// its round's result (res) and end (review-end.json), its stop
// (review-stop.json), every finding the writer declined in the loop
// (declines) and those you did not accept at its head yet (fresh).
type declinedStop struct {
	last     registry.Cycle
	loop     []registry.Cycle
	res      evalrun.LocalResult
	end      loopEnd
	stop     reviewStop
	declines []loopDecline
	fresh    []loopDecline
}

// declinedAcceptable is what --accept-declined accepts of task t (its task
// directory dir, its cycles in reg): the findings the writer declined in
// the loop that a stop for you at the round limit, or by your end at a
// round's end, ended, at the head that stop's round reviewed, which the
// task still has. An error says why it accepts nothing: the task does not
// wait on you at such a stop (it is at work or waits for another cause, its
// stop is the cap's, or one your end made between rounds, or the writer's
// fix of it began), the stop's round or a decline cannot be read (a decline
// read nowhere is never accepted), the writer declined nothing in the loop,
// or you accepted every decline at that head already. The screen's A
// offers the accept exactly when it holds. It writes nothing.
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
	acc := acceptedFingerprints(dir, ds.loop)
	ds.fresh = slices.DeleteFunc(slices.Clone(ds.declines), func(d loopDecline) bool { return acc[d.Item.Fingerprint] })
	if len(ds.fresh) == 0 {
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

// declinesLine is ds on one line: each finding's priority, place and title
// (clipped) and its id in its round's file, the first capItemsShown, then
// how many more.
func declinesLine(ds []loopDecline) string {
	var parts []string
	for _, d := range ds[:min(len(ds), capItemsShown)] {
		item := d.Item
		item.Title = textx.Clip(oneLine(item.Title), 100)
		parts = append(parts, fmt.Sprintf("%s, %s of %s", knownItem(item, false), d.Item.ID, reviewFile(d.Round)))
	}
	if n := len(ds) - capItemsShown; n > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", n))
	}
	return strings.Join(parts, "; ")
}

// acceptDeclinedWhat is what the task card's A accepts at the local
// review's stop task t waits on (declinedAcceptable, read from reg and the
// task's directory in dir), and what follows: "1 finding the writer
// declined at abc1234 (P2 app/merger.rb:120: The merger maps winner 1 to
// the wrong arm, F1 of review-1.json), and the stop is then safe: the task
// goes to its ready card with it under KNOWN as declined by the writer,
// accepted by you", or "..., and the task still waits on you: a P0 or P1 is
// open"; ok is false when A accepts nothing there.
func acceptDeclinedWhat(ctx context.Context, reg *registry.Registry, dir string, t registry.Task) (string, bool) {
	if reg == nil || t.State != registry.TaskNeedsYou {
		return "", false
	}
	ds, err := declinedAcceptable(ctx, reg, dir, t)
	if err != nil {
		return "", false
	}
	n := len(ds.fresh)
	s := fmt.Sprintf("%s the writer declined at %s (%s)", plural(n, "finding"), short(ds.last.HeadBefore), declinesLine(ds.fresh))
	if why := unsafeWhyAccepting(dir, ds.loop, ds.res, fingerprints(ds.fresh, acceptedFingerprints(dir, ds.loop))); why != "" {
		return s + ", and the task still waits on you: " + why, true
	}
	return s + fmt.Sprintf(", and the stop is then safe: the task goes to its ready card with %s under KNOWN as declined by the writer, "+
		"accepted by you", map[bool]string{true: "it", false: "them"}[n == 1]), true
}

// acceptDeclined records your acceptance, through surface (the retry's:
// cli, screen or liaison), of the findings the writer declined in the loop
// a stop of task t's local review ended (declinedAcceptable), at the head
// its round reviewed: review-accepted.json with those accepted at that head
// before, answers.md naming them (writeAnswers), and the stop decided again
// at once, with no round. A safe stop now (unsafeWhy passes over the
// declines you accepted, no product question is open) passes as one at its
// end does (passAtEnd: the summary with them as accepted by you, the end
// recorded safe), and goOn is true: the retry lets the task go on, and the
// stage's next pass passes it. Any other keeps the task with you (goOn
// false), its stop's line naming the reason that is left (restop), and
// your accept stays at that head. what is the retry's answer, its event the
// review's; undo puts every file back as it was (the retry's move failed).
func (e *Engine) acceptDeclined(ctx context.Context, t registry.Task, surface string) (what string, goOn bool, undo func(), err error) {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	ds, err := declinedAcceptable(ctx, e.reg, dir, t)
	if err != nil {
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
	acc, _ := readReviewAccepted(dir)
	if acc.Head != head {
		acc = reviewAccepted{Head: head}
	}
	for _, d := range ds.fresh {
		if !slices.ContainsFunc(acc.Findings, func(f acceptedDecline) bool { return f.Fingerprint == d.Item.Fingerprint }) {
			acc.Findings = append(acc.Findings, acceptedDecline{Round: d.Round, ID: d.Item.ID, Fingerprint: d.Item.Fingerprint,
				Title: d.Item.Title, Path: d.Item.Path, Line: d.Item.Line})
		}
	}
	acc.At, acc.By = e.now(), cmp.Or(surface, "cli")
	if err = writeJSON(filepath.Join(dir, reviewAcceptedFile), acc); err != nil {
		return "", false, nil, err
	}
	if err = e.writeAnswers(ctx, t); err != nil {
		return "", false, nil, err
	}
	n := len(ds.fresh)
	them := map[bool]string{true: "it", false: "them"}[n == 1]
	accepted := fmt.Sprintf("you accepted %s the writer declined at %s (%s)", plural(n, "finding"), short(head), declinesLine(ds.fresh))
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
// local review whose decline by the writer you accepted (review-accepted.json
// in dir), "" for none: the agents of later rounds read your word as data.
func acceptedMarkdown(dir string) string {
	acc, ok := readReviewAccepted(dir)
	if !ok || len(acc.Findings) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n## The writer's declines the operator accepted\n\nAt %s, the operator accepted the writer's decline of these "+
		"findings of the local review: each stays as it is, and the ready card and the PR body name it as declined by the writer, "+
		"accepted by the operator.\n\n", short(acc.Head))
	for _, f := range acc.Findings {
		item := ReviewItem{Title: oneLine(f.Title), Path: oneLine(f.Path), Line: f.Line}
		fmt.Fprintf(&b, "- %s (%s of %s)\n", knownItem(item, true), f.ID, reviewFile(f.Round))
	}
	return b.String()
}
