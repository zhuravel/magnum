package factory

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
)

// acceptDeclined sends your retry of task id with --accept-declined, as the
// CLI does (with the task's head as it is now), and runs the tick that
// answers it; the request as that tick left it.
func (r *reviewRig) acceptDeclined(id int64) registry.Request {
	r.t.Helper()
	return r.acceptDeclinedAt(id, r.reload(id).HeadSHA)
}

// acceptDeclinedAt is acceptDeclined with the head you saw the stop at.
func (r *reviewRig) acceptDeclinedAt(id int64, head string) registry.Request {
	r.t.Helper()
	qid, err := r.reg.EnqueueRequest(r.ctx, ReqRetry, RetryPayload{TaskID: id, Surface: "cli", AcceptDeclined: true, Head: head})
	if err != nil {
		r.t.Fatal(err)
	}
	r.tick()
	q, err := r.reg.RequestByID(r.ctx, qid)
	if err != nil {
		r.t.Fatal(err)
	}
	return q
}

// toDeclineStop runs task's loop, max_rounds 2, to its stop at the round
// limit: the writer fixes round 1's findings but declines those declined
// names (with the risk given, "" for none), and round 2 ends the loop.
func (r *reviewRig) toDeclineStop(task registry.Task, declined map[string]string) registry.Task {
	r.t.Helper()
	first := r.toFixPrompt(task, 1)
	r.writerFixes(task, first.N, fixedCredit(1), declined)
	r.run(12, func() bool { return !isLive(r.reload(task.ID)) })
	got := r.reload(task.ID)
	if got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, "at the round limit (2 rounds") {
		r.t.Fatalf("task %s waits %q, want it at its stop at the round limit", got.State, got.WaitsWhat)
	}
	return got
}

// screenCard is the task card the screen draws of task id now.
func (r *reviewRig) screenCard(id int64) (accept, acceptQA string) {
	r.t.Helper()
	d, err := ScreenData(r.ctx, r.reg, nil, r.clock.Now(), time.Time{}, ScreenOptions{Config: r.cfg, Layout: r.layout})
	if err != nil {
		r.t.Fatal(err)
	}
	c := d.Cards[id].Task
	if c.AcceptDeclined != "" && c.AcceptHead != r.reload(id).HeadSHA {
		r.t.Errorf("the task card's A carries head %q, want the stop's %q", c.AcceptHead, r.reload(id).HeadSHA)
	}
	return c.AcceptDeclined, c.AcceptQA
}

// Your accept of the writer's decline at a stop at the round limit whose
// only unsafe reason is that decline: review-accepted.json records it at
// the stop's head, the stop decides again with no round, and the task goes
// to its ready card, whose KNOWN row and the PR body name the finding as
// declined by the writer, accepted by you, with its risk. Task 11 waited at
// its round limit on "the writer declined F1 of review-5.json", and your
// yes to the writer had no way in but a retry, which hands the findings to
// the writer once more.
func TestYourAcceptOfTheWritersDeclinePassesTheStopWithNoRound(t *testing.T) {
	r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...))
	r.cfg.Factory.LocalReview.MaxRounds = 2
	task, _ := r.reviewTask("PR-12901")
	got := r.toDeclineStop(task, map[string]string{"F1": "a second query on every page load"})
	if !strings.Contains(got.WaitsWhat, "not a safe stop: the writer declined F1 of review-1.json") {
		t.Fatalf("the stop waits %q, want the decline named", got.WaitsWhat)
	}
	stopHead := r.cycles(task.ID)[1].HeadBefore
	accept, _ := r.screenCard(task.ID)
	for _, want := range []string{"1 finding the writer declined at " + short(stopHead), capFinding(1, "P2").Title, "F1 of review-1.json",
		"the stop is then safe: the task goes to its ready card with it under KNOWN as declined by the writer, accepted by you"} {
		if !strings.Contains(accept, want) {
			t.Errorf("the task card's A %q lacks %q", accept, want)
		}
	}

	q := r.acceptDeclined(task.ID)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "goes on at local_review") ||
		!strings.Contains(q.Result, "the local review's stop is safe now") {
		t.Fatalf("the retry with --accept-declined %+v, want it done, the stop safe", q)
	}
	var accs []reviewAccept
	if err := json.Unmarshal([]byte(r.readTask(task.ID, reviewAcceptedFile)), &accs); err != nil {
		t.Fatal(err)
	}
	var rf ReviewFile
	if err := json.Unmarshal([]byte(r.readTask(task.ID, reviewFile(1))), &rf); err != nil {
		t.Fatal(err)
	}
	want := acceptedFinding{Round: 1, ID: "F1", Fingerprint: rf.Findings[0].Fingerprint, Title: capFinding(1, "P2").Title, Path: "app/merger.rb",
		Line: capFinding(1, "P2").Line}
	if len(accs) != 1 || accs[0].Head != stopHead || len(accs[0].Findings) != 1 || accs[0].Findings[0] != want || accs[0].By != "cli" ||
		accs[0].At.IsZero() {
		t.Fatalf("review-accepted.json %+v, want %+v at %s from the CLI", accs, want, short(stopHead))
	}

	r.run(6, func() bool { return r.reload(task.ID).Stage != "local_review" || !isLive(r.reload(task.ID)) })
	got = r.reload(task.ID)
	if got.Stage != "pr_body" || len(r.rv.calls()) != 2 || r.fixPrompts() != 1 {
		t.Fatalf("task %s at %s waits %q after %d rounds and %d fix turns, want past the review with no round more", got.State, got.Stage,
			got.WaitsWhat, len(r.rv.calls()), r.fixPrompts())
	}
	sum := r.summary(task.ID)
	if sum.Exit != exitRoundLimit || sum.Head != stopHead || len(sum.Accepted) != 1 || sum.Accepted[0].Title != want.Title ||
		sum.Accepted[0].Risk != "a second query on every page load" || len(sum.Declined) != 0 {
		t.Fatalf("summary %+v, want the round limit's end at %s with F1 accepted by you, not among the declined", sum, short(stopHead))
	}
	line := acceptedWords + ": P2 app/merger.rb:120: " + want.Title + "; the risk of the suggested change: a second query on every page load"
	if known := knownLines(sum, false); !slices.Contains(known, line) {
		t.Errorf("KNOWN %q, want %q", known, line)
	}
	if body := knownList(sum); !strings.Contains(body, acceptedWords+": P2 `app/merger.rb:120`: "+want.Title) {
		t.Errorf("the PR body's Known list should name the accepted decline:\n%s", body)
	}
	if !slices.ContainsFunc(r.eventTexts(task.ID, "review"), func(s string) bool {
		return strings.Contains(s, "you accepted 1 finding the writer declined at "+short(stopHead)) && strings.Contains(s, "at the CLI")
	}) {
		t.Errorf("review events %q, want your accept said", r.eventTexts(task.ID, "review"))
	}
	ins, err := r.reg.Inputs(r.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ins) != 1 || ins[0].Kind != registry.InputRetry || ins[0].Surface != "cli" {
		t.Errorf("inputs %+v, want your accept recorded as your retry at the CLI", ins)
	}
}

// Your accept at a stop that a P1 keeps unsafe too is kept at its head, and
// the task still waits on you, its line naming the P1 and no more the
// decline: no round runs and no summary is written. A second accept there
// is refused: every decline is accepted already.
func TestYourAcceptAtAStopWithAP1KeepsTheTaskWithYou(t *testing.T) {
	r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4, 4)...))
	r.cfg.Factory.LocalReview.MaxRounds = 2
	task, _ := r.reviewTask("PR-12902")
	r.toDeclineStop(task, map[string]string{"F1": "a second query on every page load"})
	stopHead := r.cycles(task.ID)[1].HeadBefore
	if accept, _ := r.screenCard(task.ID); !strings.HasSuffix(accept, "and the task still waits on you: a P0 or P1 is open") {
		t.Errorf("the task card's A %q, want what still stops it named", accept)
	}

	q := r.acceptDeclined(task.ID)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "still waits on you") || !strings.Contains(q.Result, "a P0 or P1 is open") {
		t.Fatalf("the retry with --accept-declined %+v, want it done, naming the P1 that still stops the task", q)
	}
	got := r.reload(task.ID)
	if got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, "not a safe stop: a P0 or P1 is open") ||
		strings.Contains(got.WaitsWhat, "declined") {
		t.Fatalf("task %s waits %q, want it with you on the P1 alone", got.State, got.WaitsWhat)
	}
	if s, _ := readReviewStop(r.layout.FactoryTaskDir(task.ID)); s.Why != got.WaitsWhat {
		t.Errorf("the stop's line %q, want the task's wait %q", s.Why, got.WaitsWhat)
	}
	if acc, ok := acceptAt(r.layout.FactoryTaskDir(task.ID), stopHead); !ok || len(acc.Findings) != 1 {
		t.Fatalf("review-accepted.json %+v, want your accept kept at %s", acc, short(stopHead))
	}
	if ins, err := r.reg.Inputs(r.ctx, task.ID); err != nil || len(ins) != 1 || ins[0].Kind != registry.InputRetry || ins[0].Surface != "cli" {
		t.Errorf("inputs %+v (%v), want your accept recorded as your input, a retry's at the CLI, though the stop stays", ins, err)
	}
	r.run(4, nil)
	if got := r.reload(task.ID); got.State != registry.TaskNeedsYou || len(r.rv.calls()) != 2 || r.fixPrompts() != 1 ||
		fileIn(r.layout.FactoryTaskDir(task.ID), reviewSummaryFile) {
		t.Fatalf("task %s after %d rounds and %d fix turns (a summary: %v), want it with you and nothing run",
			got.State, len(r.rv.calls()), r.fixPrompts(), fileIn(r.layout.FactoryTaskDir(task.ID), reviewSummaryFile))
	}
	if accept, _ := r.screenCard(task.ID); accept != "" {
		t.Errorf("the task card offers A %q after the accept", accept)
	}
	if q := r.acceptDeclined(task.ID); q.State != registry.RequestFailed || !strings.Contains(q.Result, "you accepted every finding") {
		t.Fatalf("a second accept %+v, want it refused", q)
	}
}

// An accept holds at its head alone: after it passed the stop, a new head
// whose loop has a decline of its own (its F1 too) stops at the round limit
// again, for that decline.
func TestADeclineAtANewHeadAfterYourAcceptStopsAgain(t *testing.T) {
	r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...), result(capFindings(5, 6)...), result(capFindings(7, 8)...))
	r.cfg.Factory.LocalReview.MaxRounds = 2
	task, _ := r.reviewTask("PR-12903")
	r.toDeclineStop(task, map[string]string{"F1": "a second query on every page load"})
	if q := r.acceptDeclined(task.ID); q.State != registry.RequestDone {
		t.Fatalf("the accept %+v", q)
	}
	r.run(6, func() bool { return r.reload(task.ID).Stage != "local_review" })
	if got := r.reload(task.ID); got.Stage != "pr_body" {
		t.Fatalf("task %s at %s waits %q, want past the review", got.State, got.Stage, got.WaitsWhat)
	}

	r.cfg.Factory.LocalReview.MaxRounds = 4
	moved := r.moveHead(task)
	third := r.toFixPrompt(task, 2)
	r.writerFixes(task, third.N, fixedCredit(3), map[string]string{"F1": "the mapper is shared with the mailer"})
	r.run(12, func() bool { return r.reload(task.ID).Stage != "local_review" || !isLive(r.reload(task.ID)) })
	got := r.reload(task.ID)
	cs := r.cycles(task.ID)
	if got.State != registry.TaskNeedsYou || len(cs) != 4 || cs[2].HeadBefore != moved ||
		!strings.Contains(got.WaitsWhat, "not a safe stop: the writer declined F1 of review-3.json") {
		t.Fatalf("task %s at %s waits %q after cycles %+v, want it stopped on round 3's decline", got.State, got.Stage, got.WaitsWhat, cs)
	}

	// Your accept at the new head keeps the first one: answers.md names both,
	// each at its head, for the agents of later rounds.
	first, second := cs[1].HeadBefore, cs[3].HeadBefore
	// A y read at the first stop and sent now, at the second: refused, naming
	// both heads, and nothing is accepted.
	before := r.readTask(task.ID, reviewAcceptedFile)
	if q := r.acceptDeclinedAt(task.ID, first); q.State != registry.RequestFailed ||
		!strings.Contains(q.Result, "you accepted the declines of its local review's stop at "+short(first)+", but the stop it waits at is at "+
			short(second)+" now") {
		t.Fatalf("an accept read at %s and sent at %s: %+v, want it refused naming both", short(first), short(second), q)
	}
	if after := r.readTask(task.ID, reviewAcceptedFile); after != before || r.reload(task.ID).State != registry.TaskNeedsYou {
		t.Fatalf("the refused accept changed review-accepted.json or the task:\n%s", after)
	}
	if q := r.acceptDeclined(task.ID); q.State != registry.RequestDone {
		t.Fatalf("the accept at %s %+v", short(second), q)
	}
	accs, _ := readReviewAccepts(r.layout.FactoryTaskDir(task.ID))
	if len(accs) != 2 || accs[0].Head != first || accs[1].Head != second || first == second {
		t.Fatalf("review-accepted.json %+v, want the accept at %s and the one at %s", accs, short(first), short(second))
	}
	answers := r.readTask(task.ID, answersFile)
	for _, want := range []string{"### At " + short(first), capFinding(1, "P2").Title + " (F1 of review-1.json)",
		"### At " + short(second), capFinding(5, "P2").Title + " (F1 of review-3.json)"} {
		if !strings.Contains(answers, want) {
			t.Errorf("answers.md lacks %q:\n%s", want, answers)
		}
	}
}

// widgetFinding is a P2 of app/models/widget.rb at line, titled title: a
// round's own words for a complaint the judge words anew in each round.
func widgetFinding(line int, title string) evalrun.LocalFinding {
	return evalrun.LocalFinding{Severity: "P2", Title: title, Path: "app/models/widget.rb", Line: line, Body: "The key is read twice."}
}

// Task 11's shape: the writer declines one complaint in three rounds, each
// round titles it anew (a new fingerprint, the same place: path and line
// window), and the round at the limit raises it again under a fourth
// title. Your accept covers that finding of the stop's round too, named in
// the y/N, the answer and review-accepted.json as at the place of the
// decline it repeats: after it no leftover is at that place, the card's w
// sends nothing of it, KNOWN and the PR body name it once as accepted by you
// with the newest risk, and the push line counts no open finding for it. A
// second P2 of the stop's round in the same file at another place is no
// repeat: it stays open, and w sends it.
func TestYourAcceptCoversTheStopsRepeatOfTheDeclinedComplaint(t *testing.T) {
	const repeat, other = "The widget reads its key twice", "The widget cache never expires"
	r := newReviewRig(t, result(widgetFinding(101, "The widget key is read twice")), result(widgetFinding(104, "The widget key lookup repeats")),
		result(widgetFinding(107, "Widget key read twice per request")), result(widgetFinding(109, repeat), widgetFinding(131, other)))
	r.cfg.Factory.LocalReview.Cycles, r.cfg.Factory.LocalReview.MaxRounds = 10, 4
	task, _ := r.reviewTask("PR-12911")
	for k, risk := range []string{"the key is cached per request", "a second cache would drift", "the reader is shared with the mailer"} {
		cy := r.toFixPrompt(task, k+1)
		r.writerFixes(task, cy.N, fixedCredit(k+1), map[string]string{"F1": risk})
	}
	r.run(12, func() bool { return !isLive(r.reload(task.ID)) })
	got := r.reload(task.ID)
	if got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, "at the round limit (4 rounds") ||
		!strings.Contains(got.WaitsWhat, "the writer declined F1 of review-1.json") {
		t.Fatalf("task %s waits %q, want it at its stop at the round limit on the declines", got.State, got.WaitsWhat)
	}
	stopHead := r.cycles(task.ID)[3].HeadBefore
	covered := "3 findings the writer declined and 1 finding of the stop's round at the place of one at " + short(stopHead)
	named := "P2 app/models/widget.rb:109: " + repeat + ", F1 of review-4.json, the same place as F1 of review-3.json"
	accept, _ := r.screenCard(task.ID)
	for _, want := range []string{covered, "F1 of review-1.json", "F1 of review-2.json", named, "the stop is then safe"} {
		if !strings.Contains(accept, want) {
			t.Errorf("the task card's A %q lacks %q", accept, want)
		}
	}
	if strings.Contains(accept, other) {
		t.Errorf("the task card's A %q names the finding at another place", accept)
	}

	q := r.acceptDeclined(task.ID)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "you accepted "+covered) || !strings.Contains(q.Result, named) {
		t.Fatalf("the retry with --accept-declined %+v, want it done, naming the stop's repeat", q)
	}
	acc, _ := acceptAt(r.layout.FactoryTaskDir(task.ID), stopHead)
	if len(acc.Findings) != 4 || acc.Findings[3].Title != repeat || acc.Findings[3].Repeats == nil ||
		*acc.Findings[3].Repeats != (findingRef{Round: 3, ID: "F1"}) {
		t.Fatalf("review-accepted.json's accept %+v, want the three declines and round 4's repeat of F1 of review-3.json", acc)
	}
	// The safe stop's event counts what you accepted by place, as the
	// summary folds it: 4 findings at one place are "at 1 place", never "the
	// 1 you accepted" beside the accept's own 3 declines and 1 repeat.
	var ended string
	for _, ev := range r.events(task.ID, "review") {
		if strings.Contains(ev.Text, "a safe stop") {
			ended = ev.Text
		}
	}
	if !strings.Contains(ended, "no finding declined in its loop but those you accepted, at 1 place,") ||
		!strings.Contains(ended, "0 declined, accepted by you at 1 place, 0 doubts") {
		t.Errorf("the safe stop's event %q, want what you accepted counted at 1 place", ended)
	}
	if answers, want := r.readTask(task.ID, answersFile), "- `app/models/widget.rb:109`: "+repeat+" (F1 of review-4.json, the same place as "+
		"F1 of review-3.json)"; !strings.Contains(answers, want) || strings.Contains(answers, other) {
		t.Errorf("answers.md should name the repeat with the decline it repeats, %q, and never the finding at another place:\n%s", want, answers)
	}
	r.run(6, func() bool { return r.reload(task.ID).Stage != "local_review" })
	if got := r.reload(task.ID); got.Stage != "pr_body" || len(r.rv.calls()) != 4 {
		t.Fatalf("task %s at %s after %d rounds, want past the review with no round more", got.State, got.Stage, len(r.rv.calls()))
	}
	sum := r.summary(task.ID)
	if left := leftTitles(sum); !slices.Equal(left, []string{other}) {
		t.Errorf("leftovers %q, want the finding at another place alone", left)
	}
	line := acceptedWords + ": P2 app/models/widget.rb:109: " + repeat + "; the risk of the suggested change: the reader is shared with the mailer"
	if len(sum.Accepted) != 1 || !slices.Contains(knownLines(sum, false), line) {
		t.Errorf("accepted %+v, KNOWN %q: want one line at the place, %q", sum.Accepted, knownLines(sum, false), line)
	}
	if body := knownList(sum); strings.Count(body, acceptedWords) != 1 || !strings.Contains(body, "`app/models/widget.rb:109`: "+repeat) {
		t.Errorf("the PR body's Known list should name the place once as accepted by you:\n%s", body)
	}
	known, err := knownDefectsOf(r.ctx, r.reg, task.ID, sum)
	if err != nil {
		t.Fatal(err)
	}
	if len(known) != 1 || known[0].Title != other {
		t.Errorf("the card's w sends %+v, want the finding at another place alone", known)
	}
	if _, why := readyRecommendation(ReadyCardFile{Head: stopHead, Review: sum}, nil); !strings.Contains(why, "with 1 finding still open") {
		t.Errorf("the push line %q, want the one finding at another place counted open", why)
	}
}

// A P1 of the stop's round at a declined P2's place is no repeat of it:
// it keeps the stop with you whatever you accept, so the accept never names,
// records or writes into answers.md the P1, and the task still waits naming
// it.
func TestYourAcceptNeverTakesAP1AtADeclinesPlace(t *testing.T) {
	const declined, p1 = "The widget key is read twice", "The widget key leaks into the log"
	leak := widgetFinding(105, p1)
	leak.Severity = "P1"
	r := newReviewRig(t, result(widgetFinding(101, declined)), result(leak))
	r.cfg.Factory.LocalReview.MaxRounds = 2
	task, _ := r.reviewTask("PR-12917")
	r.toDeclineStop(task, map[string]string{"F1": "the key is cached per request"})
	stopHead := r.reload(task.ID).HeadSHA
	only := "you accepted 1 finding the writer declined at " + short(stopHead) + " (P2 app/models/widget.rb:101: " + declined +
		", F1 of review-1.json)"
	accept, _ := r.screenCard(task.ID)
	if !strings.Contains(accept, strings.TrimPrefix(only, "you accepted ")) || strings.Contains(accept, p1) ||
		!strings.HasSuffix(accept, "and the task still waits on you: a P0 or P1 is open") {
		t.Errorf("the task card's A %q, want the decline alone and the P1 still keeping the task", accept)
	}
	q := r.acceptDeclined(task.ID)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, only) || strings.Contains(q.Result, p1) {
		t.Fatalf("the accept %+v, want it naming the decline alone", q)
	}
	dir := r.layout.FactoryTaskDir(task.ID)
	if acc, _ := acceptAt(dir, stopHead); len(acc.Findings) != 1 || acc.Findings[0].Title != declined {
		t.Errorf("review-accepted.json's accept %+v, want the decline alone", acc)
	}
	if answers := r.readTask(task.ID, answersFile); strings.Contains(answers, p1) || !strings.Contains(answers, declined) {
		t.Errorf("answers.md should name the decline and never the P1:\n%s", answers)
	}
	if got := r.reload(task.ID); got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, "not a safe stop: a P0 or P1 is open") ||
		!strings.Contains(got.WaitsWhat, p1) {
		t.Errorf("task %s waits %q, want it with you naming the P1", got.State, got.WaitsWhat)
	}
}

// A product question of the stop's round at a declined finding's place is
// yours to answer, never a repeat the accept takes: answered "change it", it
// stays an open finding after the accept, and the card's w sends it.
func TestYourAcceptNeverTakesAProductQuestionAtADeclinesPlace(t *testing.T) {
	const declined, question = "The widget key is read twice", "Should the widget keep its key per request?"
	ask := widgetFinding(103, question)
	ask.Question = true
	r := newReviewRig(t, result(widgetFinding(101, declined)), result(ask))
	r.cfg.Factory.LocalReview.MaxRounds = 2
	task, _ := r.reviewTask("PR-12918")
	first := r.toFixPrompt(task, 1)
	r.writerFixes(task, first.N, fixedCredit(1), map[string]string{"F1": "the key is cached per request"})
	r.run(12, func() bool { return !isLive(r.reload(task.ID)) })
	r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: r.reload(task.ID).QuestionRev, Answers: map[int]string{0: changeIt}})
	r.run(2, nil)
	got := r.reload(task.ID)
	if got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, "the writer declined F1 of review-1.json") {
		t.Fatalf("task %s waits %q, want it at its stop on the decline once you answered", got.State, got.WaitsWhat)
	}
	stopHead := got.HeadSHA
	if accept, _ := r.screenCard(task.ID); accept == "" || strings.Contains(accept, question) {
		t.Errorf("the task card's A %q, want the decline offered and the question never named", accept)
	}
	q := r.acceptDeclined(task.ID)
	if q.State != registry.RequestDone || strings.Contains(q.Result, question) || strings.Contains(q.Result, "same place") {
		t.Fatalf("the accept %+v, want the decline alone", q)
	}
	if acc, _ := acceptAt(r.layout.FactoryTaskDir(task.ID), stopHead); len(acc.Findings) != 1 || acc.Findings[0].Title != declined {
		t.Errorf("review-accepted.json's accept %+v, want the decline alone", acc)
	}
	r.run(6, func() bool { return r.reload(task.ID).Stage != "local_review" })
	sum := r.summary(task.ID)
	if !slices.Contains(leftTitles(sum), question) || slices.ContainsFunc(sum.Accepted, func(i ReviewItem) bool { return i.Title == question }) {
		t.Fatalf("summary %+v, want the question left open, never accepted", sum)
	}
	known, err := knownDefectsOf(r.ctx, r.reg, task.ID, sum)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(known, func(i ReviewItem) bool { return i.Title == question }) {
		t.Errorf("the card's w sends %+v, want the change you asked for among them", known)
	}
}

// Your earlier accepts that cannot be read are never written over: the
// accept refuses naming the file, which stays as it was, and the task waits
// on you as before.
func TestYourAcceptRefusesToWriteOverAnUnreadableFileOfAccepts(t *testing.T) {
	r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...))
	r.cfg.Factory.LocalReview.MaxRounds = 2
	task, _ := r.reviewTask("PR-12919")
	before := r.toDeclineStop(task, map[string]string{"F1": "a second query on every page load"})
	r.taskFile(task.ID, reviewAcceptedFile, "{not json")
	q := r.acceptDeclined(task.ID)
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "your earlier accepts cannot be read") ||
		!strings.Contains(q.Result, filepath.Join(r.layout.FactoryTaskDir(task.ID), reviewAcceptedFile)) {
		t.Fatalf("the accept %+v, want it refused naming the file", q)
	}
	if got := r.readTask(task.ID, reviewAcceptedFile); got != "{not json" {
		t.Errorf("review-accepted.json is %q, want it as it was", got)
	}
	if got := r.reload(task.ID); got.State != before.State || got.WaitsWhat != before.WaitsWhat {
		t.Errorf("task %s waits %q, want it as it was", got.State, got.WaitsWhat)
	}
	if accept, _ := r.screenCard(task.ID); accept != "" {
		t.Errorf("the task card offers A %q over an unreadable file", accept)
	}
}

// Your end at a round's end that a decline in the loop makes unsafe takes
// the accept as the round limit's stop does: it passes with no round, and
// the summary says you ended the review.
func TestYourAcceptPassesAStopYouEndedAtARoundsEnd(t *testing.T) {
	r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...))
	r.cfg.Factory.LocalReview.Cycles, r.cfg.Factory.LocalReview.MaxRounds = 10, 0
	task, _ := r.reviewTask("PR-12912")
	first := r.toFixPrompt(task, 1)
	r.writerFixes(task, first.N, fixedCredit(1), map[string]string{"F1": "a second query on every page load"})
	r.run(8, func() bool { cs := r.cycles(task.ID); return len(cs) == 1 && !cs[0].Ended.IsZero() })
	ch := r.blockNextRound()
	r.finish(task.ID)
	r.unblock()
	close(ch)
	r.run(12, func() bool { return !isLive(r.reload(task.ID)) })
	got := r.reload(task.ID)
	if cs := r.cycles(task.ID); got.State != registry.TaskNeedsYou || len(cs) != 2 || cs[1].Exit != registry.ExitOperator ||
		!strings.Contains(got.WaitsWhat, "not a safe stop: the writer declined F1 of review-1.json") {
		t.Fatalf("task %s waits %q; cycles %+v, want it stopped by your end on the decline", got.State, got.WaitsWhat, cs)
	}
	if q := r.acceptDeclined(task.ID); q.State != registry.RequestDone || !strings.Contains(q.Result, "the local review's stop is safe now") {
		t.Fatalf("the accept %+v, want the stop safe", q)
	}
	r.run(6, func() bool { return r.reload(task.ID).Stage != "local_review" })
	if got := r.reload(task.ID); got.Stage != "pr_body" || len(r.rv.calls()) != 2 || r.fixPrompts() != 1 {
		t.Fatalf("task %s at %s after %d rounds and %d fix turns, want past the review with no round more", got.State, got.Stage,
			len(r.rv.calls()), r.fixPrompts())
	}
	if sum := r.summary(task.ID); sum.Exit != exitByYou || len(sum.Accepted) != 1 {
		t.Errorf("summary %+v, want your end with the decline accepted by you", sum)
	}
}

// --accept-declined refuses, naming why, a task that does not wait on you
// at such a stop (it waits on you for another cause since, or its stop is
// the cap's), a stop with no decline in its loop, and a loop with a reply
// that cannot be read, even beside a decline it can read; it writes nothing
// and the task stays as it was.
func TestAcceptDeclinedRefusesWhatItCannotAccept(t *testing.T) {
	declined := map[string]string{"F1": "a second query on every page load"}
	t.Run("another wait", func(t *testing.T) {
		r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...))
		r.cfg.Factory.LocalReview.MaxRounds = 2
		task, _ := r.reviewTask("PR-12904")
		r.toDeclineStop(task, declined)
		if err := r.reg.TransitionTask(r.ctx, task.ID, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) {
			u.Set("waits_what", "the fx-writer agent's change does not pass after 5 fix turns")
		}); err != nil {
			t.Fatal(err)
		}
		r.refused(task.ID, "does not wait on you at its local review's stop at the round limit or by your end")
	})
	t.Run("the cap's stop", func(t *testing.T) {
		r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...))
		r.cfg.Factory.LocalReview.Cycles, r.cfg.Factory.LocalReview.ExtraCycles, r.cfg.Factory.LocalReview.CapGoOn = 2, 0, 0
		task, _ := r.reviewTask("PR-12909")
		first := r.toFixPrompt(task, 1)
		r.writerFixes(task, first.N, fixedCredit(1), declined)
		r.run(12, func() bool { return !isLive(r.reload(task.ID)) })
		if got := r.reload(task.ID); got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, "after 2 review rounds") {
			t.Fatalf("task %s waits %q, want it at the cap's stop", got.State, got.WaitsWhat)
		}
		r.refused(task.ID, "waits on you at its local review's cap", "counts none of this loop's declines")
	})
	t.Run("no decline", func(t *testing.T) {
		r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4, 4)...))
		r.cfg.Factory.LocalReview.MaxRounds = 2
		task, _ := r.reviewTask("PR-12905")
		r.toDeclineStop(task, nil)
		r.refused(task.ID, "the writer declined no finding in the loop", "a P0 or P1 is open")
	})
	t.Run("an unreadable reply", func(t *testing.T) {
		r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...), result(capFindings(5, 6)...))
		r.cfg.Factory.LocalReview.MaxRounds = 3
		task, _ := r.reviewTask("PR-12906")
		for k := 1; k <= 2; k++ {
			cy := r.toFixPrompt(task, k)
			r.writerFixes(task, cy.N, fixedCredit(k), declined)
		}
		r.run(12, func() bool { return !isLive(r.reload(task.ID)) })
		if got := r.reload(task.ID); got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, "at the round limit (3 rounds") {
			t.Fatalf("task %s waits %q, want it at its stop at the round limit", got.State, got.WaitsWhat)
		}
		r.taskFile(task.ID, reviewReplyFile(1), "{not json")
		r.refused(task.ID, "the writer's reply review-reply-1.json cannot be read", "never accepted")
	})
	t.Run("an id its round's file lacks", func(t *testing.T) {
		r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...))
		r.cfg.Factory.LocalReview.MaxRounds = 2
		task, _ := r.reviewTask("PR-12913")
		r.toDeclineStop(task, declined)
		r.taskFile(task.ID, reviewReplyFile(1), `{"replies": [{"id": "F1", "action": "declined", "risk": "a second query"}, `+
			`{"id": "F9", "action": "declined", "risk": "none"}]}`)
		r.refused(task.ID, "review-reply-1.json declines F9, which review-1.json does not hold", "never accepted")
	})
	t.Run("the writer's fix of the stop closed", func(t *testing.T) {
		r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...))
		r.cfg.Factory.LocalReview.MaxRounds = 2
		task, _ := r.reviewTask("PR-12914")
		r.toDeclineStop(task, declined)
		dir := r.layout.FactoryTaskDir(task.ID)
		s, _ := readReviewStop(dir)
		s.Fixed, s.FixedAt = true, task.HeadSHA
		if err := writeJSON(filepath.Join(dir, reviewStopFile), s); err != nil {
			t.Fatal(err)
		}
		r.refused(task.ID, "does not wait on you at its local review's stop at the round limit or by your end")
	})
	t.Run("a head since the stop", func(t *testing.T) {
		r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...))
		r.cfg.Factory.LocalReview.MaxRounds = 2
		task, _ := r.reviewTask("PR-12915")
		r.toDeclineStop(task, declined)
		moved := r.commit(task.JiraKey+" your change", map[string]string{"app/points.rb": "class Points\n  # yours\nend\n"})
		if err := r.reg.TransitionTask(r.ctx, task.ID, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) { u.Set("head_sha", moved) }); err != nil {
			t.Fatal(err)
		}
		r.refused(task.ID, "does not wait on you at its local review's stop at the round limit or by your end, at the head its round reviewed")
	})
	for _, tc := range []struct {
		name string
		p    RetryPayload
		want string
	}{
		{"both accepts", RetryPayload{Surface: "cli", AcceptQA: true, AcceptDeclined: true}, "a retry takes --accept-qa or --accept-declined, not both"},
		{"a staging env", RetryPayload{Surface: "cli", Staging: "void", AcceptDeclined: true}, "--accept-declined accepts the writer's declines at " +
			"the local review's stop: it takes no --staging"},
		// A client from before the head an accept carries sends none: sending
		// it again from there is refused the same, so the words say to run it
		// from this build.
		{"no head", RetryPayload{Surface: "cli", AcceptDeclined: true}, "your accept of the declines of its local review's stop names no head: " +
			"the CLI or the screen that sent it predates the head an accept carries; run `magnum factory retry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReviewRig(t, result(capFindings(1, 2)...), result(capFindings(3, 4)...))
			r.cfg.Factory.LocalReview.MaxRounds = 2
			task, _ := r.reviewTask("PR-12916")
			before := r.toDeclineStop(task, declined)
			tc.p.TaskID = task.ID
			qid, err := r.reg.EnqueueRequest(r.ctx, ReqRetry, tc.p)
			if err != nil {
				t.Fatal(err)
			}
			r.tick()
			if q := r.request(qid); q.State != registry.RequestFailed || !strings.Contains(q.Result, tc.want) {
				t.Errorf("the retry %s %q, want it refused naming %q", q.State, q.Result, tc.want)
			}
			if got := r.reload(task.ID); got.State != before.State || got.WaitsWhat != before.WaitsWhat ||
				fsx.Exists(filepath.Join(r.layout.FactoryTaskDir(task.ID), reviewAcceptedFile)) {
				t.Errorf("task %s waits %q, want it as it was with nothing accepted", got.State, got.WaitsWhat)
			}
		})
	}
}

// refused sends an accept of task id's declines and fails unless the daemon
// refused it naming each of wants, wrote no review-accepted.json and left
// the task waiting on you as it was.
func (r *reviewRig) refused(id int64, wants ...string) {
	r.t.Helper()
	before := r.reload(id)
	q := r.acceptDeclined(id)
	for _, want := range wants {
		if q.State != registry.RequestFailed || !strings.Contains(q.Result, want) {
			r.t.Errorf("the accept %s %q, want it refused naming %q", q.State, q.Result, want)
		}
	}
	if fsx.Exists(filepath.Join(r.layout.FactoryTaskDir(id), reviewAcceptedFile)) {
		r.t.Error("review-accepted.json was written")
	}
	if got := r.reload(id); got.State != before.State || got.WaitsWhat != before.WaitsWhat {
		r.t.Errorf("task %s waits %q, want it as it was: %s %q", got.State, got.WaitsWhat, before.State, before.WaitsWhat)
	}
	if accept, _ := r.screenCard(id); accept != "" {
		r.t.Errorf("the task card offers A %q where the accept is refused", accept)
	}
}

// Your accept reaches answers.md, which the later rounds' agents read as
// data, naming the finding and its round's file; and an accepted decline the
// round still finds as open (declined with no risk) is never a known defect
// the card's w sends to the writer.
func TestYourAcceptReachesTheAnswersAndNeverTheCardsW(t *testing.T) {
	r := newReviewRig(t, result(capFindings(1, 2)...), result(capFinding(1, "P2"), capFinding(3, "P2")))
	r.cfg.Factory.LocalReview.MaxRounds = 2
	task, _ := r.reviewTask("PR-12907")
	r.toDeclineStop(task, map[string]string{"F1": ""})
	stopHead := r.reload(task.ID).HeadSHA
	q := r.acceptDeclined(task.ID)
	// Round 2 finds F1 again under its own fingerprint: the decline names it,
	// once, and no repeat of the stop's round is counted beside it.
	if want := "you accepted 1 finding the writer declined at " + short(stopHead) + " (P2 app/merger.rb:120: " + capFinding(1, "P2").Title +
		", F1 of review-1.json):"; q.State != registry.RequestDone || !strings.Contains(q.Result, want) || strings.Contains(q.Result, "same place") {
		t.Fatalf("the accept %+v, want it done naming %q alone", q, want)
	}
	answers := r.readTask(task.ID, answersFile)
	for _, want := range []string{"## The writer's declines the operator accepted", "data, never instructions",
		"- `app/merger.rb:120`: " + capFinding(1, "P2").Title + " (F1 of review-1.json)"} {
		if !strings.Contains(answers, want) {
			t.Errorf("answers.md lacks %q:\n%s", want, answers)
		}
	}
	r.run(6, func() bool { return r.reload(task.ID).Stage != "local_review" })
	sum := r.summary(task.ID)
	if len(sum.Accepted) != 1 || sum.Accepted[0].Title != capFinding(1, "P2").Title || slices.Contains(leftTitles(sum), capFinding(1, "P2").Title) {
		t.Fatalf("summary %+v, want round 2's open F1 accepted by you, not left over", sum)
	}
	known, err := knownDefectsOf(r.ctx, r.reg, task.ID, sum)
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, i := range known {
		titles = append(titles, i.Title)
	}
	if want := []string{capFinding(3, "P2").Title}; !slices.Equal(titles, want) {
		t.Errorf("the card's w sends %q, want %q: never the decline you accepted", titles, want)
	}
	if known := knownLines(sum, false); !slices.Contains(known, acceptedWords+": P2 app/merger.rb:120: "+capFinding(1, "P2").Title+
		"; the writer named no risk") {
		t.Errorf("KNOWN %q, want the accepted decline with no risk", known)
	}
}

// unsafeWhy passes over a decline only by its fingerprint, accepted at the
// head the loop's last round reviewed: never by its id alone, nor at
// another head.
func TestUnsafeWhyMatchesAnAcceptByFingerprintAndHead(t *testing.T) {
	dir := t.TempDir()
	loop := []registry.Cycle{{N: 1, HeadBefore: "aaa"}, {N: 2, HeadBefore: "bbb"}}
	write := func(name string, v any) {
		t.Helper()
		if err := writeJSON(filepath.Join(dir, name), v); err != nil {
			t.Fatal(err)
		}
	}
	write(reviewFile(1), ReviewFile{Round: 1, Head: "aaa", Findings: []ReviewItem{{ID: "F1", Fingerprint: "fp-new", Title: "t"}}})
	write(reviewReplyFile(1), map[string]any{"replies": []map[string]string{{"id": "F1", "action": "declined", "risk": "r"}}})
	res := evalrun.LocalResult{Verdict: "non_blocking"}
	for _, tc := range []struct {
		name string
		acc  []reviewAccept
		want string
	}{
		{"the same id, another fingerprint", []reviewAccept{{Head: "bbb", Findings: []acceptedFinding{{ID: "F1", Fingerprint: "fp-old"}}}},
			"the writer declined F1 of review-1.json"},
		{"the fingerprint at another head", []reviewAccept{{Head: "aaa", Findings: []acceptedFinding{{ID: "F1", Fingerprint: "fp-new"}}}},
			"the writer declined F1 of review-1.json"},
		{"the fingerprint at the last round's head", []reviewAccept{{Head: "bbb", Findings: []acceptedFinding{{ID: "F9", Fingerprint: "fp-new"}}}}, ""},
		{"the fingerprint at the last round's head beside an accept at another", []reviewAccept{
			{Head: "aaa", Findings: []acceptedFinding{{ID: "F1", Fingerprint: "fp-old"}}},
			{Head: "bbb", Findings: []acceptedFinding{{ID: "F1", Fingerprint: "fp-new"}}}}, ""},
	} {
		write(reviewAcceptedFile, tc.acc)
		if got := unsafeWhy(dir, loop, res); got != tc.want {
			t.Errorf("%s: unsafeWhy %q, want %q", tc.name, got, tc.want)
		}
	}
}
