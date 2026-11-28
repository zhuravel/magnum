package factory

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// The questions of the answerer's tests: the judge's first batch asked
// pausedFirst, which you answered "skip them"; the critic then asks
// pausedAgain, the same product question in other words, and prsAgain, a
// process question (how many PRs), each its first option recommended.
var (
	pausedFirst = fileQuestion("Does the reminder skip paused plans?", 0, "skip them", "send it anyway")
	pausedAgain = fileQuestion("Does the reminder skip merchants whose plan is paused?", 0, "skip them", "send it anyway")
	prsAgain    = fileQuestion("How many PRs should the reminder ship as?", 0, "one PR", "two PRs")
)

// otherPRs is another task's process question, in words of its own, which
// answers.md never carries into this task.
const otherPRs = "Should the export ship as one PR or several?"

// pastHarness is a harness whose answerer from your past answers is on,
// and whose lone-question pass is off: what the answerer leaves open waits
// for you, as the tests read it (that pass has its own, provisional_test.go).
func pastHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.cfg.Factory.PastAnswers = config.FactoryPastOn
	h.cfg.Factory.ProvisionalLoneAnswer = false
	return h
}

// pastGate is a feature task at its questions gate whose first batch asked
// pausedFirst, which you answered "skip them", and whose critic then wrote
// qs (pausedAgain when none).
func (h *harness) pastGate(key string, qs ...QuestionFile) registry.Task {
	h.t.Helper()
	task := h.gateTask(key, "feature", pausedFirst)
	if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, []registry.Question{toQuestion(pausedFirst, "fx-judge")}); err != nil {
		h.t.Fatal(err)
	}
	h.clock.Add(time.Minute)
	if err := h.reg.AnswerBatch(h.ctx, task.ID, 1, map[int]string{0: "skip them"}); err != nil {
		h.t.Fatal(err)
	}
	h.clock.Add(time.Minute)
	if len(qs) == 0 {
		qs = []QuestionFile{pausedAgain}
	}
	h.taskFile(task.ID, "questions-fx-critic.json", questionsJSON(h.t, qs...))
	return h.reload(task.ID)
}

// yourAnswer is a done task of key whose one question, text with labels
// (the first recommended), you answered answer: the task and the question's
// id.
func (h *harness) yourAnswer(key, text, answer string, labels ...string) (registry.Task, int64) {
	h.t.Helper()
	task, err := h.reg.CreateTask(h.ctx, registry.Task{JiraKey: key, Kind: "feature", Repo: "example/shop", Title: key + " title",
		State: registry.TaskDone})
	if err != nil {
		h.t.Fatal(err)
	}
	q := registry.Question{Text: text, Recommended: 0, RaisedBy: "fx-judge"}
	for _, l := range labels {
		q.Options = append(q.Options, registry.Option{Label: l, Means: "the change ships as " + l})
	}
	if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, []registry.Question{q}); err != nil {
		h.t.Fatal(err)
	}
	if err := h.reg.AnswerBatch(h.ctx, task.ID, 1, map[int]string{0: answer}); err != nil {
		h.t.Fatal(err)
	}
	return task, h.questionID(task.ID, text)
}

// questionID is the id of the newest row of text among task id's questions.
func (h *harness) questionID(id int64, text string) int64 {
	h.t.Helper()
	qs, err := h.reg.Questions(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	var out int64
	for _, q := range qs {
		if QuestionKey(q.Text) == QuestionKey(text) {
			out = q.ID
		}
	}
	if out == 0 {
		h.t.Fatalf("task %d has no question %q", id, text)
	}
	return out
}

// answerFor is the answerer's answer of q: option, citing cite, quoting
// quote.
func answerFor(q QuestionFile, option string, cite int64, quote string) pastDecision {
	return pastDecision{Question: q.Text, Decision: "answer", Option: option, Cite: cite, Quote: quote}
}

// decides writes the answerer's past-decisions.json for task: ds.
func (h *harness) decides(task registry.Task, ds ...pastDecision) {
	h.t.Helper()
	b, err := json.Marshal(ds)
	if err != nil {
		h.t.Fatal(err)
	}
	h.clock.Add(time.Minute)
	h.taskFile(task.ID, pastOutFile, string(b))
}

// pastTurns are task id's answerer's turns.
func (h *harness) pastTurns(id int64) []pastTurn {
	h.t.Helper()
	turns, err := readPastTurns(h.layout.FactoryTaskDir(id))
	if err != nil {
		h.t.Fatal(err)
	}
	return turns
}

// pastFilesLeft are the files of an answerer's turn still in task id's
// folder: the batch, your past answers and its decisions.
func (h *harness) pastFilesLeft(id int64) []string {
	h.t.Helper()
	var left []string
	for _, name := range []string{pastInFile, pastCorpusFile, pastOutFile} {
		if _, err := os.Stat(filepath.Join(h.layout.FactoryTaskDir(id), name)); err == nil {
			left = append(left, name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			h.t.Fatal(err)
		}
	}
	return left
}

// sendOverride sends p as the screen's o does and runs the tick that
// answers it; it returns the request as the tick left it.
func (h *harness) sendOverride(p OverridePayload) registry.Request {
	h.t.Helper()
	id, err := h.reg.EnqueueRequest(h.ctx, ReqOverride, p)
	if err != nil {
		h.t.Fatal(err)
	}
	h.tick()
	q, err := h.reg.RequestByID(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return q
}

// waitsOnAnswerer reports whether task t is held at its questions gate by
// the answerer's turn: at work, no alert, waiting on the answerer.
func waitsOnAnswerer(t registry.Task, n int) bool {
	return t.State == registry.TaskActive && t.Stage == "questions" && t.WaitsWho == config.FactoryAnswererRole && t.WaitsWhat == pastWhat(n)
}

// A question your past answer decides is answered from it, with its
// citation: the gate holds while the answerer (one turn, in the task's
// folder, never the copy) reads the batch and your answers, given in a
// private file; its answers that pass the bar close their questions as its
// own, never as yours, the task never needs you and goes on to coding, a
// quiet alert says so, answers.md names each source by place (another
// task's never by its words), and coding goes on them (provisional.json).
func TestAQuestionYourAnswerDecidesIsAnsweredWithItsCitation(t *testing.T) {
	h := pastHarness(t)
	other, otherID := h.yourAnswer("PR-12810", otherPRs, "one PR", "one PR", "several PRs")
	task := h.pastGate("PR-12811", pausedAgain, prsAgain)
	h.tick()
	h.e.waitBackground()

	asks := h.rt.askCalls()
	dir := h.layout.FactoryTaskDir(task.ID)
	if len(asks) != 1 || asks[0].role != config.FactoryAnswererRole || !strings.Contains(asks[0].prompt, filepath.Join(dir, pastInFile)) ||
		!strings.Contains(asks[0].prompt, filepath.Join(dir, pastCorpusFile)) || !strings.Contains(asks[0].prompt, filepath.Join(dir, pastOutFile)) ||
		strings.Contains(asks[0].prompt, h.copies.claimed.Path) {
		t.Fatalf("asks %+v, want one of the answerer naming its two files and its own, never the copy", asks)
	}
	if got := h.reload(task.ID); !waitsOnAnswerer(got, 2) || len(h.events(task.ID, "alert")) != 0 {
		t.Fatalf("task %s at %s waits %s: %q, alerts %d; want held on the answerer, no alert", got.State, got.Stage, got.WaitsWho,
			got.WaitsWhat, len(h.events(task.ID, "alert")))
	}
	fi, err := os.Stat(filepath.Join(dir, pastCorpusFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("past-answers.json: %v, mode %v; want it private", err, fi.Mode().Perm())
	}
	var corpus []pastEntry
	if err := json.Unmarshal([]byte(h.readTaskFile(task.ID, pastCorpusFile)), &corpus); err != nil {
		t.Fatal(err)
	}
	pausedID := h.questionID(task.ID, pausedFirst.Text)
	want := []pastEntry{
		{ID: otherID, Place: "task " + strconv.FormatInt(other.ID, 10) + " (revision 1, question 1)", Topic: "pr-count", Question: otherPRs,
			Options: []string{"one PR", "several PRs"}, Answer: "one PR", Answered: "2026-11-04"},
		{ID: pausedID, Place: "this task (revision 1, question 1)", SameTask: true, Question: pausedFirst.Text,
			Options: []string{"skip them", "send it anyway"}, Answer: "skip them", Answered: "2026-11-04"},
	}
	slices.SortFunc(corpus, func(a, b pastEntry) int { return int(a.ID - b.ID) })
	if len(corpus) != 2 || !slices.EqualFunc(corpus, want, func(a, b pastEntry) bool {
		return slices.Equal(a.Options, b.Options) && a.ID == b.ID &&
			a.Place == b.Place && a.SameTask == b.SameTask && a.Topic == b.Topic && a.Question == b.Question && a.Answer == b.Answer
	}) {
		t.Fatalf("the corpus %+v, want %+v", corpus, want)
	}

	h.decides(task, answerFor(pausedAgain, "skip them", pausedID, "skip them"), answerFor(prsAgain, "one PR", otherID, "one PR"))
	h.tick()
	qs := h.newestQuestions(task.ID)
	if len(qs) != 2 || !qs[0].FromPast() || qs[0].CiteID != pausedID || !qs[1].FromPast() || qs[1].CiteID != otherID {
		t.Fatalf("the batch %+v, want both answered from your past answers, each with its cite", qs)
	}
	got := h.reload(task.ID)
	if got.Stage != "coding" || waitsOnYou(got) || len(h.events(task.ID, "alert")) != 0 {
		t.Fatalf("task %s at %s waits %q, %d alerts; want at coding, never on you", got.State, got.Stage, got.WaitsWhat,
			len(h.events(task.ID, "alert")))
	}
	if quiet := h.events(task.ID, alertQuiet); len(quiet) != 1 || !strings.Contains(quiet[0].Text, "2 questions answered from your past answers") {
		t.Fatalf("quiet alerts %+v, want one that says the batch went on without you", quiet)
	}
	answers := h.readTaskFile(task.ID, answersFile)
	for _, want := range []string{"from the operator's answer to question 1 of revision 1 of this task, not his word on this question",
		"from the operator's answer in task " + strconv.FormatInt(other.ID, 10) + " (revision 1, question 1), not his word on this question"} {
		if !strings.Contains(answers, want) {
			t.Errorf("answers.md lacks %q:\n%s", want, answers)
		}
	}
	if strings.Contains(answers, otherPRs) {
		t.Errorf("answers.md carries another task's words:\n%s", answers)
	}
	if n := len(h.answerInputs(task.ID)); n != 0 {
		t.Errorf("%d answer inputs of yours, want none: the answerer's answers are not yours", n)
	}
	recs := h.provisionals(task.ID)
	if r := recs[QuestionKey(pausedAgain.Text)]; r.Source != provisionalPast || r.Label != "skip them" || r.Gate != "questions" {
		t.Errorf("provisional.json %+v, want what coding went on, from your past answers", recs)
	}
	if ends := h.rt.endAskCalls(); !slices.Contains(ends, strconv.FormatInt(task.ID, 10)+"/"+config.FactoryAnswererRole) {
		t.Errorf("parks %q, want the answerer's session parked", ends)
	}
	if left := h.pastFilesLeft(task.ID); len(left) != 0 {
		t.Errorf("the turn's files %q are still in the task's folder, want them gone once it ended", left)
	}
}

// The gate holds the alert while the answerer's turn runs, at most its 5
// minutes; then the question asks you as before, with its alert, the turn
// ended with none, said so, and its session parked; no turn is asked again.
func TestTheGateHoldsTheAlertWhileTheAnswererRuns(t *testing.T) {
	h := pastHarness(t)
	task := h.pastGate("PR-12812")
	h.tick()
	h.e.waitBackground()
	h.clock.Add(4 * time.Minute)
	h.tick()
	if got := h.reload(task.ID); !waitsOnAnswerer(got, 1) || len(h.events(task.ID, "alert")) != 0 {
		t.Fatalf("task %s waits %s: %q, alerts %d; want held 4 minutes in, no alert", got.State, got.WaitsWho, got.WaitsWhat,
			len(h.events(task.ID, "alert")))
	}
	h.clock.Add(time.Minute + time.Second)
	h.tick()
	got := h.reload(task.ID)
	if got.State != registry.TaskNeedsYou || got.WaitsWhat != "1 question before coding" {
		t.Fatalf("task %s waits %q, want on you for the question after the bound", got.State, got.WaitsWhat)
	}
	if alerts := h.events(task.ID, "alert"); len(alerts) != 1 || alerts[0].Text != "PR-12812: you: 1 question before coding" {
		t.Fatalf("alerts %+v, want the question's", alerts)
	}
	turns := h.pastTurns(task.ID)
	if len(turns) != 1 || turns[0].Outcome != pastNone || turns[0].Why != "fx-answerer gave none within 5 minutes" || !turns[0].Parked {
		t.Fatalf("turns %+v, want one ended with none within its bound, parked", turns)
	}
	if left := h.pastFilesLeft(task.ID); len(left) != 0 {
		t.Fatalf("the turn's files %q are still in the task's folder, want them gone once it ended", left)
	}
	h.tick()
	if n := len(h.rt.askCalls()); n != 1 {
		t.Fatalf("%d asks, want one: a question gets one turn", n)
	}
}

// The never-list keeps a question from the answerer before any turn: each
// class by itself, and a batch of them at the gate asks you at once, with
// no turn.
func TestTheNeverListAsksWithoutATurn(t *testing.T) {
	h := pastHarness(t)
	task := h.kindTask("PR-12813", "feature", "questions")
	const stopText = "Skip this check for this task, run it with a longer bound or drop the task?"
	stops := stopsRecord{Asks: []stopAsk{{Text: stopText}}}
	asked := "Does the reminder skip trial plans?"
	asks := map[string]ask{QuestionKey(asked): {Text: asked, Login: "rev-ann"}}
	plain := func(text string, means ...string) registry.Question {
		q := registry.Question{Text: text, RaisedBy: "fx-critic", Options: []registry.Option{{Label: "yes"}, {Label: "no"}}}
		for i, m := range means {
			q.Options[i].Means = m
		}
		return q
	}
	repro := registry.Question{Text: "The bug did not reproduce: how does the task go on?", RaisedBy: "fx-judge"}
	for _, l := range ReproductionOptions {
		repro.Options = append(repro.Options, registry.Option{Label: l})
	}
	for _, c := range []struct {
		q    registry.Question
		want string
	}{
		{registry.Question{Text: whichIssue, RaisedBy: intakeRole}, "intake's question"},
		{repro, "the reproduction question"},
		{registry.Question{Text: "The bug did not reproduce. How does the task go on?", RaisedBy: factoryAsks}, "the factory's own question"},
		{plain(stopText), "a stop's decision"},
		{registry.Question{Text: "Does the refund change with the plan?", RaisedBy: "local_review"}, "a stop's decision"},
		{plain(asked), "asked of someone"},
		{plain("Which API token does the reminder read the plans with?"), "credentials or permissions"},
		{plain("Who may log in to the reminder's page?"), "credentials or permissions"},
		{plain("Does the job need the admin permission?"), "credentials or permissions"},
		{plain("Is the secret kept with the shop?"), "credentials or permissions"},
		{plain("Does the reminder go to production at once?"), "production"},
		{plain("Does it deploy before the export?"), "deploys, merges or releases"},
		{plain("Should the writer merge the base first?"), "deploys, merges or releases"},
		{plain("Should it wait for the next release?"), "deploys, merges or releases"},
		{plain("Does the reminder need a migration?"), "migrations or the schema"},
		{plain("Should the schema keep the old field?"), "migrations or the schema"},
		{plain("Should the reminder add a column to credits?"), "migrations or the schema"},
		{plain("Does the lookup need an index?"), "migrations or the schema"},
		{plain("Should the seeds in db/seeds.rb name it?"), "migrations or the schema"},
		{plain("Should the job delete the old reminders?"), "deletes"},
		{plain("How does the reminder treat paused plans?", "the job drops them from the batch"), "deletes"},
		{plain("Should the job purge the sent ones?"), "deletes"},
		{plain("Should the resend force a second email?"), "deletes"},
		{toQuestion(pausedAgain, "fx-critic"), ""},
	} {
		if got := h.e.pastNever(task, c.q, asks, stops); got != c.want {
			t.Errorf("%q: never %q, want %q", c.q.Text, got, c.want)
		}
	}

	gate := h.pastGate("PR-12814",
		fileQuestion("Which API token does the reminder read the plans with?", 0, "the shop's", "a new one"),
		fileQuestion("Does the reminder go to production at once?", 0, "yes", "no"),
		fileQuestion("Should it wait for the next release?", 0, "yes", "no"),
		fileQuestion("Should the reminder add a column to credits?", 0, "yes", "no"),
		fileQuestion("Should the job delete the old reminders?", 0, "yes", "no"),
		fileQuestion("The bug did not reproduce: how does the task go on?", 0, ReproductionOptions...))
	h.tick()
	h.e.waitBackground()
	got := h.reload(gate.ID)
	if n := len(h.rt.askCalls()); n != 0 || got.State != registry.TaskNeedsYou || got.WaitsWhat != "6 questions before coding" {
		t.Fatalf("%d asks, task %s waits %q; want no turn, the batch on you at once", n, got.State, got.WaitsWhat)
	}
	if turns := h.pastTurns(gate.ID); len(turns) != 0 {
		t.Fatalf("turns %+v, want none", turns)
	}
}

// pastRefusal runs the answerer's turn of task, at its gate, to decision d:
// the question stays open for you, the task needs you for it, and the turn
// left it to you, saying why (returned).
func (h *harness) pastRefusal(task registry.Task, q QuestionFile, d pastDecision) string {
	h.t.Helper()
	h.tick()
	h.e.waitBackground()
	h.decides(task, d)
	h.tick()
	qs := h.newestQuestions(task.ID)
	i := slices.IndexFunc(qs, func(x registry.Question) bool { return x.Text == q.Text })
	if i < 0 || qs[i].State != registry.QuestionOpen || qs[i].AnsweredBy != "" {
		h.t.Fatalf("the batch %+v, want %q open for you", qs, q.Text)
	}
	if got := h.reload(task.ID); got.State != registry.TaskNeedsYou || len(h.events(task.ID, "alert")) != 1 {
		h.t.Fatalf("task %s waits %q, want on you, alerted once", got.State, got.WaitsWhat)
	}
	turns := h.pastTurns(task.ID)
	if len(turns) != 1 || len(turns[0].Left) != 1 || len(turns[0].Gave) != 0 {
		h.t.Fatalf("turns %+v, want one that left the question to you", turns)
	}
	return turns[0].Left[0].Why
}

// An answer that fails the bar leaves its question with you: your own
// words, an ask, an ask of someone, a cite it was not given, a quote that is
// not your answer, and another task's answer to a product question.
func TestABadCiteQuoteOwnWordsOrAskIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		d   func(paused, other int64) pastDecision
		why string
	}{
		"your own words": {func(p, _ int64) pastDecision {
			return answerFor(pausedAgain, "skip them, and tell support", p, "skip them")
		},
			"its answer is no option of the question"},
		"an ask": {func(p, _ int64) pastDecision {
			d := answerFor(pausedAgain, "skip them", p, "skip them")
			d.Decision = "ask"
			return d
		}, "the answerer left it to you"},
		"an ask of someone": {func(p, _ int64) pastDecision { return answerFor(pausedAgain, "ask:rev-ann", p, "skip them") },
			"its answer is no option of the question"},
		"a cite it was not given": {func(_, _ int64) pastDecision { return answerFor(pausedAgain, "skip them", 99999, "skip them") },
			"its cite is no answer of yours it was given"},
		"a quote that is not your answer": {func(p, _ int64) pastDecision { return answerFor(pausedAgain, "skip them", p, "skip them all") },
			"its quote is not your answer it cites"},
		"another task's answer to a product question": {func(_, o int64) pastDecision { return answerFor(pausedAgain, "skip them", o, "one PR") },
			"another task's answer settles only the same process question"},
	} {
		t.Run(name, func(t *testing.T) {
			h := pastHarness(t)
			_, other := h.yourAnswer("PR-12815", otherPRs, "one PR", "one PR", "several PRs")
			task := h.pastGate("PR-12816")
			if why := h.pastRefusal(task, pausedAgain, c.d(h.questionID(task.ID, pausedFirst.Text), other)); why != c.why {
				t.Fatalf("left to you because %q, want %q", why, c.why)
			}
		})
	}
}

// Past answers that disagree ask you: one cited with another that says
// otherwise, and one cited alone while another answer of yours to the same
// process question says otherwise.
func TestCitedAnswersThatDisagreeAsk(t *testing.T) {
	for name, c := range map[string]struct {
		also bool
		why  string
	}{
		"cited together": {true, "the answers it cites disagree"},
		"cited alone":    {false, "your past answers to it disagree"},
	} {
		t.Run(name, func(t *testing.T) {
			h := pastHarness(t)
			_, one := h.yourAnswer("PR-12817", otherPRs, "one PR", "one PR", "several PRs")
			_, two := h.yourAnswer("PR-12818", "Should the import ship as one PR or two?", "two PRs", "one PR", "two PRs")
			task := h.pastGate("PR-12819", prsAgain)
			d := answerFor(prsAgain, "one PR", one, "one PR")
			if c.also {
				d.Also = []int64{two}
			}
			if why := h.pastRefusal(task, prsAgain, d); why != c.why {
				t.Fatalf("left to you because %q, want %q", why, c.why)
			}
		})
	}
}

// The corpus holds your newest answer to each question, redacted, within
// 90 days, your override of an answer the answerer gave among them: never
// the answerer's answer, a question you asked of someone, one you flagged
// unclear, a voided one, one of the never-list, a cite you overrode,
// another task's product question, or another task's process answer when
// that task is never for Codex (its words would reach this task's folder).
func TestTheCorpusHoldsOnlyYourNewestAnswers(t *testing.T) {
	h := pastHarness(t)
	_, stale := h.yourAnswer("PR-12820", "Should the old export ship as one PR?", "one PR", "one PR", "two PRs")
	h.clock.Add(91 * 24 * time.Hour)
	_, product := h.yourAnswer("PR-12821", "Does the export skip paused plans?", "skip them", "skip them", "send it anyway")
	_, barredID := h.yourAnswer("PR-12822", "Should the import ship as one PR?", "one PR", "one PR", "two PRs")
	_, process := h.yourAnswer("PR-12823", otherPRs, "one PR, ghp_"+strings.Repeat("a", 36), "one PR", "several PRs")
	refused, refusedID := h.yourAnswer("PR-12826", "Should the coupon export ship as one PR or two?", "one PR", "one PR", "two PRs")
	if err := h.reg.TransitionTask(h.ctx, refused.ID, nil, "", func(u *registry.TaskUpdate) { // Codex refused it: never for Codex
		u.Set("codex_never", true)
		u.Because("a Codex refusal")
	}); err != nil {
		t.Fatal(err)
	}
	overridden, err := h.reg.CreateTask(h.ctx, registry.Task{JiraKey: "PR-12824", Kind: "feature", Repo: "example/shop", Title: "t",
		State: registry.TaskDone})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.reg.ReplaceQuestions(h.ctx, overridden.ID, 1, []registry.Question{toQuestion(prsAgain, "fx-judge")}); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.AnswerFromPast(h.ctx, overridden.ID, 1, 0, "one PR", barredID); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.OverrideAnswer(h.ctx, h.questionID(overridden.ID, prsAgain.Text), "two PRs"); err != nil {
		t.Fatal(err)
	}

	task := h.kindTask("PR-12825", "feature", "questions")
	mk := func(texts ...string) []registry.Question {
		var qs []registry.Question
		for _, text := range texts {
			qs = append(qs, registry.Question{Text: text, Options: []registry.Option{{Label: "skip them"}, {Label: "send it anyway"}},
				Recommended: 0, RaisedBy: "fx-judge"})
		}
		return qs
	}
	const unclear, askedOf, voided = "Who gets the reminder?", "Does the reminder skip trial plans?", "Is the email in the shop's language?"
	if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, mk(pausedFirst.Text, unclear, askedOf, voided)); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.AnswerBatch(h.ctx, task.ID, 1, map[int]string{0: "send it anyway", 1: "skip them", 2: "skip them"}); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.FlagQuestion(h.ctx, h.questionID(task.ID, unclear), registry.FlagUnclear, "unclear"); err != nil {
		t.Fatal(err)
	}
	h.taskFile(task.ID, commentFile(1, 2), "rev-ann, a question on PR-12825: "+askedOf)
	const deploys, theirs = "Does the reminder deploy with the export?", "Who reads the reminder?"
	if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 2, mk(pausedFirst.Text, deploys, theirs)); err != nil { // the voided one goes
		t.Fatal(err)
	}
	if err := h.reg.AnswerBatch(h.ctx, task.ID, 2, map[int]string{0: "skip them", 1: "skip them"}); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.AnswerFromPast(h.ctx, task.ID, 2, 2, "skip them", product); err != nil {
		t.Fatal(err)
	}

	corpus, barred, err := h.e.pastCorpus(h.ctx, h.reload(task.ID), h.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, c := range corpus {
		ids = append(ids, c.ID)
	}
	newest, override := h.questionID(task.ID, pausedFirst.Text), h.questionID(overridden.ID, prsAgain.Text)
	if want := []int64{process, override, newest}; !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("the corpus holds %v, want only your newest answer here (%d), the other tasks' process answers (%d) and your "+
			"override (%d); stale %d, product %d, barred %d, never for Codex %d out", ids, newest, process, override, stale, product, barredID,
			refusedID)
	}
	if !barred[barredID] {
		t.Errorf("barred %v, want the cite you overrode", barred)
	}
	i := slices.IndexFunc(corpus, func(c pastEntry) bool { return c.ID == process })
	if strings.Contains(corpus[i].Answer, "ghp_") || !strings.Contains(corpus[i].Answer, "<redacted>") {
		t.Errorf("the other task's answer %q, want it redacted", corpus[i].Answer)
	}
	if j := slices.IndexFunc(corpus, func(c pastEntry) bool { return c.ID == newest }); corpus[j].Answer != "skip them" {
		t.Errorf("this task's answer %q, want the newest: skip them", corpus[j].Answer)
	}
}

// A past answer that coding went on and you override in coding has the
// judge amend the report first, told that coding began on the answer the
// factory gave, then the writer's next turn names the change.
func TestAnOverrideInCodingAmendsThenReachesTheWriter(t *testing.T) {
	r := newCodingRig(t)
	h := r.harness
	h.cfg.Factory.PastAnswers = config.FactoryPastOn
	task := h.pastGate("PR-12830")
	r.git(r.copyDir, "switch", "--quiet", "--no-track", "-c", task.Branch, "origin/master")
	h.tick()
	h.e.waitBackground()
	h.decides(task, answerFor(pausedAgain, "skip them", h.questionID(task.ID, pausedFirst.Text), "skip them"))
	h.startStage(task)
	if ps := h.rt.promptsTo("fx-writer"); len(ps) != 1 || strings.Contains(ps[0].Text, changedLead) {
		t.Fatalf("the writer's prompts %+v, want its first, naming no change", ps)
	}
	if rec := h.provisionals(task.ID)[QuestionKey(pausedAgain.Text)]; rec.Source != provisionalPast || rec.Label != "skip them" {
		t.Fatalf("provisional.json holds %+v, want the answer from your past answers coding went on", rec)
	}

	h.clock.Add(time.Minute)
	q := h.sendOverride(OverridePayload{TaskID: task.ID, Revision: 2, Question: 0, Answer: "send it anyway", Surface: "cli"})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "the judge amends the report, then the writer follows it") {
		t.Fatalf("the override: %s %q", q.State, q.Result)
	}
	if n := len(h.rt.promptsTo("fx-judge")); n != 0 {
		t.Fatalf("the judge got %d prompts while the writer's turn runs, want none", n)
	}
	r.fix(task)
	h.ended(task, "fx-writer")
	h.tick()
	h.e.waitBackground()
	h.tick()
	h.e.waitBackground()
	h.tick()
	judge := h.rt.promptsTo("fx-judge")
	if len(judge) != 1 || !strings.Contains(judge[0].Text,
		"Coding began on the answer the factory gave from his past answers to question 1 of revision 2 (asked by fx-critic)") {
		t.Fatalf("the judge's prompts %+v, want one amend that names the answer coding began on", judge)
	}
	h.clock.Add(time.Minute)
	h.taskFile(task.ID, reportFile, goodReport)
	h.taskFile(task.ID, acceptanceFile, goodAcceptance)
	h.taskFile(task.ID, questionsFile, "[]")
	h.ended(task, "fx-judge")
	h.tick()
	ws := h.rt.promptsTo("fx-writer")
	if len(ws) != 2 || !strings.Contains(ws[1].Text, changedLead) ||
		!strings.Contains(ws[1].Text, "Coding went on the answer the factory gave from the operator's past answers, which he has overridden") {
		t.Fatalf("the writer's prompts %+v, want a second turn naming the override", ws)
	}
}

// Your override of an answer coding went on, past coding, sends the task
// back to coding once its review cycle ended, naming the answer from your
// past answers; once its PR is out an override is recorded only.
func TestAnOverridePastCodingGoesBackToCoding(t *testing.T) {
	r := newCodingRig(t)
	h := r.harness
	h.cfg.Factory.PastAnswers = config.FactoryPastOn
	task := h.pastGate("PR-12831")
	r.git(r.copyDir, "switch", "--quiet", "--no-track", "-c", task.Branch, "origin/master")
	h.tick()
	h.e.waitBackground()
	h.decides(task, answerFor(pausedAgain, "skip them", h.questionID(task.ID, pausedFirst.Text), "skip them"))
	h.startStage(task)
	head := r.fix(task)
	h.ended(task, "fx-writer")
	h.tick()
	h.e.waitBackground()
	h.tick()
	if got := h.reload(task.ID); got.Stage != "local_review" {
		t.Fatalf("task %s at %s waits %q, want at its local review", got.State, got.Stage, got.WaitsWhat)
	}
	cy, err := h.reg.BeginCycle(h.ctx, task.ID, head, "")
	if err != nil {
		t.Fatal(err)
	}
	h.clock.Add(time.Minute)
	if q := h.sendOverride(OverridePayload{TaskID: task.ID, Revision: 2, Question: 0, Answer: "send it anyway"}); q.State != registry.RequestDone ||
		!strings.Contains(q.Result, "the task goes back to coding") {
		t.Fatalf("the override: %s %q", q.State, q.Result)
	}
	if got := h.reload(task.ID); got.Stage != "local_review" {
		t.Fatalf("task at %s while its review cycle is open, want local_review", got.Stage)
	}
	if err := h.reg.EndCycle(h.ctx, cy.ID, head, "", "", 0); err != nil {
		t.Fatal(err)
	}
	h.tick()
	got := h.reload(task.ID)
	if got.Stage != "coding" || got.State != registry.TaskActive {
		t.Fatalf("task %s at %s, want back at coding", got.State, got.Stage)
	}
	if rw, ok := readRework(h.layout.FactoryTaskDir(task.ID)); !ok || rw.Kind != reworkAnswer || rw.Head != head {
		t.Fatalf("rework.json %+v (%v), want kind %s at %s", rw, ok, reworkAnswer, head)
	}
	evs := h.events(task.ID, "ready")
	if len(evs) == 0 || !strings.Contains(evs[len(evs)-1].Text, "question 1 of revision 2 (asked by fx-critic) otherwise than the answer from his past answers") {
		t.Fatalf("events %+v, want the move back naming the answer from your past answers", evs)
	}

	out, outID := h.yourAnswer("PR-12832", prsAgain.Text, "one PR", "one PR", "two PRs")
	if err := h.reg.TransitionTask(h.ctx, out.ID, []string{registry.TaskDone}, registry.TaskPublished, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.ReplaceQuestions(h.ctx, out.ID, 2, []registry.Question{toQuestion(pausedAgain, "fx-critic")}); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.AnswerFromPast(h.ctx, out.ID, 2, 0, "skip them", outID); err != nil {
		t.Fatal(err)
	}
	q := h.sendOverride(OverridePayload{TaskID: out.ID, Revision: 2, Question: 0, Answer: "send it anyway"})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "recorded only: the PR does not change by itself") {
		t.Fatalf("the override of a published task: %s %q", q.State, q.Result)
	}
	if got := h.reload(out.ID); got.State != registry.TaskPublished {
		t.Fatalf("the published task is %s, want it published still", got.State)
	}
}

// An override to the recommended option is a change for the writer too:
// coding went on the answer from your past answers, not the recommendation.
func TestAnOverrideToTheRecommendedOptionIsAChange(t *testing.T) {
	h := newHarness(t)
	_, cite := h.yourAnswer("PR-12833", "Does the export skip paused plans?", "send it anyway", "skip them", "send it anyway")
	task := h.kindTask("PR-12834", "feature", "coding")
	if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, []registry.Question{toQuestion(pausedAgain, "fx-critic")}); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.AnswerFromPast(h.ctx, task.ID, 1, 0, "send it anyway", cite); err != nil {
		t.Fatal(err)
	}
	dir := h.layout.FactoryTaskDir(task.ID)
	if err := writeProvisional(dir, map[string]provisional{QuestionKey(pausedAgain.Text): {Text: pausedAgain.Text, RaisedBy: "fx-critic",
		Revision: 1, Label: "send it anyway", Gate: "questions", At: h.clock.Now(), Source: provisionalPast}}); err != nil {
		t.Fatal(err)
	}
	h.clock.Add(time.Minute)
	if q := h.sendOverride(OverridePayload{TaskID: task.ID, Revision: 1, Question: 0, Answer: "skip them"}); q.State != registry.RequestDone {
		t.Fatalf("the override: %s %q", q.State, q.Result)
	}
	cs, err := h.e.pendingChanges(h.ctx, h.reload(task.ID))
	if err != nil || len(cs) != 1 || cs[0].q.Answer != "skip them" || cs[0].rec.Label != "send it anyway" {
		t.Fatalf("changes %+v (%v), want your override to the recommended option", cs, err)
	}
}

// An override bars the answer it overrode the cite of: later tasks' corpus
// leaves it out, and an answer that cites it is refused.
func TestAnOverrideBarsItsCite(t *testing.T) {
	h := pastHarness(t)
	_, other := h.yourAnswer("PR-12835", otherPRs, "one PR", "one PR", "several PRs")
	first := h.pastGate("PR-12836", prsAgain)
	h.tick()
	h.e.waitBackground()
	h.decides(first, answerFor(prsAgain, "one PR", other, "one PR"))
	h.tick()
	if q := h.sendOverride(OverridePayload{TaskID: first.ID, Revision: 2, Question: 0, Answer: "two PRs"}); q.State != registry.RequestDone {
		t.Fatalf("the override: %s %q", q.State, q.Result)
	}
	if evs := h.events(first.ID, "questions"); !strings.Contains(evs[len(evs)-1].Text, "that answer is barred from later answers") {
		t.Fatalf("events %+v, want the override's naming the bar", evs)
	}
	again := fileQuestion("How many PRs should the reminder's email ship as?", 0, "one PR", "two PRs")
	second := h.pastGate("PR-12837", again)
	h.tick()
	h.e.waitBackground()
	var corpus []pastEntry
	if err := json.Unmarshal([]byte(h.readTaskFile(second.ID, pastCorpusFile)), &corpus); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(corpus, func(c pastEntry) bool { return c.ID == other }) {
		t.Fatalf("the corpus %+v holds the barred answer %d", corpus, other)
	}
	h.decides(second, answerFor(again, "one PR", other, "one PR"))
	h.tick()
	turns := h.pastTurns(second.ID)
	if len(turns) != 1 || len(turns[0].Left) != 1 || turns[0].Left[0].Why != "it cites an answer you overrode" {
		t.Fatalf("turns %+v, want the answer citing the barred one left to you", turns)
	}
}

// The ready card lists the answers given for you with their sources, and
// the card of them behind o; an override takes the answer off both.
func TestTheReadyCardListsAnswersGivenForYou(t *testing.T) {
	r := newReadyRig(t)
	other, cite := r.yourAnswer("PR-12838", otherPRs, "one PR", "one PR", "several PRs")
	task := r.codingTask("PR-12839", "feature")
	if err := r.reg.ReplaceQuestions(r.ctx, task.ID, 1, []registry.Question{toQuestion(prsAgain, "fx-judge")}); err != nil {
		t.Fatal(err)
	}
	if err := r.reg.AnswerFromPast(r.ctx, task.ID, 1, 0, "one PR", cite); err != nil {
		t.Fatal(err)
	}
	got, _ := r.cardOf(r.reload(task.ID))
	_, cards := r.screenRow(got)
	cited, err := r.reg.QuestionsByID(r.ctx, []int64{cite})
	if err != nil {
		t.Fatal(err)
	}
	source := "from your answer in task " + strconv.FormatInt(other.ID, 10) + " (revision 1, question 1), " +
		cited[cite].Answered.Local().Format("Jan 2") // the card's day is local, as the code shows it

	if cards.Ready == nil || !slices.Equal(cards.Ready.PastAnswers, []string{"question 1 of revision 1, fx-judge: one PR, " + source}) {
		t.Fatalf("the ready card %+v, want its ANSWERED FOR YOU line", cards.Ready)
	}
	if cards.Past == nil || !cards.Past.Override || len(cards.Past.Questions) != 1 || cards.Past.Questions[0].Past != source ||
		cards.Past.Questions[0].Revision != 1 || cards.Past.Questions[0].Index != 0 {
		t.Fatalf("the card of the answers %+v, want the one, with its source and place", cards.Past)
	}
	if q := r.sendOverride(OverridePayload{TaskID: task.ID, Revision: 1, Question: 0, Answer: "two PRs"}); q.State != registry.RequestDone {
		t.Fatalf("the override: %s %q", q.State, q.Result)
	}
	if _, cards := r.screenRow(r.reload(task.ID)); cards.Past != nil || (cards.Ready != nil && len(cards.Ready.PastAnswers) != 0) {
		t.Fatalf("after the override: ready %+v, past %+v; want neither listing it", cards.Ready, cards.Past)
	}
}

// In shadow the answerer's turn runs beside your alert and answers nothing:
// what it would have answered is recorded, and your answer settles it.
func TestShadowRecordsAndAnswersNothing(t *testing.T) {
	h := pastHarness(t)
	h.cfg.Factory.PastAnswers = config.FactoryPastShadow
	task := h.pastGate("PR-12840")
	h.tick()
	h.e.waitBackground()
	got := h.reload(task.ID)
	if n := len(h.rt.askCalls()); n != 1 || got.State != registry.TaskNeedsYou || len(h.events(task.ID, "alert")) != 1 {
		t.Fatalf("%d asks, task %s waits %q; want the turn beside the question on you, alerted at once", n, got.State, got.WaitsWhat)
	}
	h.decides(task, answerFor(pausedAgain, "skip them", h.questionID(task.ID, pausedFirst.Text), "skip them"))
	h.tick()
	if qs := h.newestQuestions(task.ID); qs[0].State != registry.QuestionOpen {
		t.Fatalf("the question %+v, want open: shadow answers nothing", qs[0])
	}
	if turns := h.pastTurns(task.ID); len(turns) != 1 || turns[0].Mode != config.FactoryPastShadow || len(turns[0].Gave) != 1 {
		t.Fatalf("turns %+v, want one shadow turn that would have answered", turns)
	}
	if strings.Contains(h.readTaskFile(task.ID, answersFile), "from the operator's answer") {
		t.Fatal("answers.md names an answer from your past answers in shadow")
	}
	h.clock.Add(time.Minute)
	h.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: 2, Answers: map[int]string{0: "send it anyway"}})
	out, err := h.reg.PastOutcomes(h.ctx)
	if err != nil || len(out) != 1 || !out[0].Shadow || !out[0].Missed {
		t.Fatalf("outcomes %+v (%v), want the shadow answer settled by yours, missed", out, err)
	}
}

// Off, the gate runs no turn: the batch asks you at once.
func TestOffRunsNoTurn(t *testing.T) {
	h := pastHarness(t)
	h.cfg.Factory.PastAnswers = config.FactoryPastOff
	task := h.pastGate("PR-12841")
	h.tick()
	h.e.waitBackground()
	got := h.reload(task.ID)
	if n := len(h.rt.askCalls()); n != 0 || got.State != registry.TaskNeedsYou || len(h.pastTurns(task.ID)) != 0 {
		t.Fatalf("%d asks, task %s; want no turn and the question on you", n, got.State)
	}
}

// pastOutcomes gives a done task n questions answered from your past
// answers, one a minute, citing cite; the first overridden of them are
// overridden.
func (h *harness) pastOutcomes(key string, n, overridden int, cite int64) {
	h.t.Helper()
	task, err := h.reg.CreateTask(h.ctx, registry.Task{JiraKey: key, Kind: "feature", Repo: "example/shop", Title: "t", State: registry.TaskDone})
	if err != nil {
		h.t.Fatal(err)
	}
	var qs []registry.Question
	for i := range n {
		qs = append(qs, registry.Question{Text: "Question " + strconv.Itoa(i) + " of " + key + "?", Options: []registry.Option{{Label: "one PR"},
			{Label: "two PRs"}}, Recommended: 0, RaisedBy: "fx-judge"})
	}
	if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, qs); err != nil {
		h.t.Fatal(err)
	}
	for i := range n {
		h.clock.Add(time.Minute)
		if err := h.reg.AnswerFromPast(h.ctx, task.ID, 1, i, "one PR", cite); err != nil {
			h.t.Fatal(err)
		}
		if i < overridden {
			if err := h.reg.OverrideAnswer(h.ctx, h.questionID(task.ID, qs[i].Text), "two PRs"); err != nil {
				h.t.Fatal(err)
			}
		}
	}
}

// More than 1 override among the answerer's last 10 answers switch it to
// shadow by itself, with one event and a line on the screen: its turn then
// runs beside your alert. Once its shadow answers would have matched yours,
// it is on again, with an event.
func TestTooManyOverridesFallBackToShadow(t *testing.T) {
	h := pastHarness(t)
	_, cite := h.yourAnswer("PR-12842", otherPRs, "one PR", "one PR", "several PRs")
	h.pastOutcomes("PR-12843", 10, 2, cite)
	task := h.pastGate("PR-12844")
	h.tick()
	h.e.waitBackground()
	evs := h.events(0, pastEventKind)
	if len(evs) != 1 || !strings.HasPrefix(evs[0].Text, pastFellWords) || !strings.Contains(evs[0].Text, "you overrode 2 of its last 10 answers") {
		t.Fatalf("events %+v, want the fall back said once", evs)
	}
	got := h.reload(task.ID)
	if turns := h.pastTurns(task.ID); len(turns) != 1 || turns[0].Mode != config.FactoryPastShadow || got.State != registry.TaskNeedsYou {
		t.Fatalf("turns %+v, task %s; want a shadow turn beside the question on you", turns, got.State)
	}
	d, err := ScreenData(h.ctx, h.reg, nil, h.clock.Now(), time.Time{}, ScreenOptions{Config: h.cfg, Layout: h.layout})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(d.Blocking, "past answers: shadow") {
		t.Fatalf("blocking %q, want the fall back's line", d.Blocking)
	}
	h.tick()
	if n := len(h.events(0, pastEventKind)); n != 1 {
		t.Fatalf("%d events, want the fall back said once", n)
	}

	// Its shadow answers match yours: on again.
	matched, err := h.reg.CreateTask(h.ctx, registry.Task{JiraKey: "PR-12845", Kind: "feature", Repo: "example/shop", Title: "t",
		State: registry.TaskDone})
	if err != nil {
		t.Fatal(err)
	}
	var qs []registry.Question
	for i := range 9 {
		qs = append(qs, registry.Question{Text: "Matched " + strconv.Itoa(i) + "?", Options: []registry.Option{{Label: "one PR"}, {Label: "two PRs"}},
			Recommended: 0, RaisedBy: "fx-judge"})
	}
	if err := h.reg.ReplaceQuestions(h.ctx, matched.ID, 1, qs); err != nil {
		t.Fatal(err)
	}
	answers := map[int]string{}
	for i, q := range qs {
		h.clock.Add(time.Minute)
		if err := h.reg.RecordShadow(h.ctx, h.questionID(matched.ID, q.Text), "one PR", cite); err != nil {
			t.Fatal(err)
		}
		answers[i] = "one PR"
	}
	if err := h.reg.AnswerBatch(h.ctx, matched.ID, 1, answers); err != nil {
		t.Fatal(err)
	}
	h.e.pastMode(h.ctx)
	if evs := h.events(0, pastEventKind); len(evs) != 2 || !strings.HasPrefix(evs[len(evs)-1].Text, pastBackWords) {
		t.Fatalf("events %+v, want it on again, said", evs)
	}
}

// The answerer is never Codex: a config that makes it a Codex role runs no
// turn, and the question asks you.
func TestTheAnswererIsNeverCodexAndAnswersMdNamesOtherTasksByPlace(t *testing.T) {
	h := pastHarness(t)
	for i := range h.cfg.Factory.Roles {
		if h.cfg.Factory.Roles[i].Name == config.FactoryAnswererRole {
			h.cfg.Factory.Roles[i].Kind = config.KindCodex
		}
	}
	task := h.pastGate("PR-12846")
	h.tick()
	h.e.waitBackground()
	turns := h.pastTurns(task.ID)
	if n := len(h.rt.askCalls()); n != 0 || len(turns) != 1 || turns[0].Outcome != pastFailed || !strings.Contains(turns[0].Why, "of the claude kind") {
		t.Fatalf("%d asks, turns %+v; want no ask and a turn that says the answerer must be Claude", n, turns)
	}
	if got := h.reload(task.ID); got.State != registry.TaskNeedsYou {
		t.Fatalf("task %s, want the question on you", got.State)
	}

	g := pastHarness(t)
	other, cite := g.yourAnswer("PR-12847", otherPRs, "one PR", "one PR", "several PRs")
	next := g.pastGate("PR-12848", prsAgain)
	g.tick()
	g.e.waitBackground()
	g.decides(next, answerFor(prsAgain, "one PR", cite, "one PR"))
	g.tick()
	answers := g.readTaskFile(next.ID, answersFile)
	if !strings.Contains(answers, "in task "+strconv.FormatInt(other.ID, 10)+" (revision 1, question 1)") || strings.Contains(answers, otherPRs) {
		t.Fatalf("answers.md:\n%s\nwant the other task named by its place, never by its words", answers)
	}
}

// A restart asks nothing twice: a turn whose ask went out is not asked
// again, its answers are still taken, and no second turn begins.
func TestARestartAsksNothingTwice(t *testing.T) {
	h := pastHarness(t)
	task := h.pastGate("PR-12849")
	h.tick()
	h.e.waitBackground()
	h.restart()
	h.tick()
	h.e.waitBackground()
	if n := len(h.rt.askCalls()); n != 1 || !waitsOnAnswerer(h.reload(task.ID), 1) {
		t.Fatalf("%d asks after a restart, want the one, the gate still held", n)
	}
	h.decides(task, answerFor(pausedAgain, "skip them", h.questionID(task.ID, pausedFirst.Text), "skip them"))
	h.restart()
	h.tick()
	h.e.waitBackground()
	if qs := h.newestQuestions(task.ID); !qs[0].FromPast() {
		t.Fatalf("the question %+v, want answered from your past answers after the restart", qs[0])
	}
	h.tick()
	if n, turns := len(h.rt.askCalls()), h.pastTurns(task.ID); n != 1 || len(turns) != 1 {
		t.Fatalf("%d asks, %d turns; want one of each", n, len(turns))
	}
}

// What the answerer leaves open goes on as before: the lone question it
// left to you passes the gate on its recommended option (the lone-question
// pass), coding starts, and the question stays open for you.
func TestWhatTheAnswererLeavesOpenGoesOnAsBefore(t *testing.T) {
	h := newHarness(t)
	h.cfg.Factory.PastAnswers = config.FactoryPastOn // the lone-question pass on, as by default
	task := h.pastGate("PR-12852")
	h.tick()
	h.e.waitBackground()
	h.decides(task, pastDecision{Question: pausedAgain.Text, Decision: "ask"})
	h.tick()
	got := h.reload(task.ID)
	if got.Stage != "coding" || h.newestQuestions(task.ID)[0].State != registry.QuestionOpen {
		t.Fatalf("task %s at %s, want at coding on the recommendation, the question open for you", got.State, got.Stage)
	}
	if rec, ok := h.provisionals(task.ID)[QuestionKey(pausedAgain.Text)]; !ok || rec.Source != "" || rec.Label != "skip them" {
		t.Fatalf("provisional.json %+v, want the lone pass's record", h.provisionals(task.ID))
	}
}

// A process topic is a phrase of the question's own words, never a lone
// word: a product question that only uses the words (a toggle, a ticket's
// mockup, a PR page) is a product question, "", which only an answer of its
// own task settles; so is one of two topics. The process questions the
// factory's tasks repeat keep their topic.
func TestThePastTopicIsAProcessPhraseNotALoneWord(t *testing.T) {
	for text, want := range map[string]string{
		// Process questions.
		"How many PRs should the reminder ship as?":                          "pr-count",
		"Should the export ship as one PR or several?":                       "pr-count",
		"Should the old export ship as one PR?":                              "pr-count",
		"Should the change be split into two PRs?":                           "pr-count",
		"Should the export's spec go in a separate PR?":                      "pr-count",
		"Should the change ship behind a feature flag first?":                "flag-first",
		"Does the change need a feature flag?":                               "flag-first",
		"Should the new page be flagged first?":                              "flag-first",
		"Does the change need an ADR?":                                       "adr",
		"Should the plan write an ADR for this?":                             "adr",
		"Should the coupon fix go in a separate ticket?":                     "ticket-scope",
		"Should the old export be fixed in this ticket, or a follow-up one?": "ticket-scope",
		"Is the export in the scope of this ticket?":                         "ticket-scope",
		"How many PRs should the change split into?":                         "pr-count",
		"Should the change ship with a feature flag?":                        "flag-first",
		"Should the change go behind a flag?":                                "flag-first",
		"Should the plan add an ADR?":                                        "adr",
		"Should the export fix go in another ticket?":                        "ticket-scope",
		"Should the coupon part be filed as a new Jira ticket?":              "ticket-scope",
		"Is the coupon part out of this ticket's scope?":                     "ticket-scope",
		// Product questions that only use the words (the review of pastp3's
		// first: toggles, tickets, flags and ADRs of the product itself).
		"Should the advanced settings sit behind a toggle?":                       "",
		"Should the advanced settings be hidden under a toggle, or always shown?": "",
		"Should the checkout page hide the promo under a toggle?":                 "",
		"Should staff be able to create a feature flag?":                          "",
		"Should the API return a feature flag or null when none is set?":          "",
		"Should a failed sync open a new ticket?":                                 "",
		"Should the customer's reply stay in the same ticket?":                    "",
		"Does each referral earn the advocate a new ticket?":                      "",
		"Does the merchant see the scope of the ticket?":                          "",
		"Should the hotel report show the ADR?":                                   "",
		"How many PRs should the widget be able to show?":                         "",
		"How many PRs can the list take before it pages?":                         "",
		// Product questions (the review of past answers' three first).
		"Should the toggle on the settings page default to on?":        "",
		"Does the new banner follow the ticket mockup or the old one?": "",
		"Should the reminder link to one PR page for every merchant?":  "",
		"Does the dashboard show how many PRs each merchant opened?":   "",
		"Should the bot post one PR comment or two?":                   "",
		"Does the feature flag page list archived flags?":              "",
		"Should the banner hide behind a flag icon?":                   "",
		"Should the new ticket form ask for an email?":                 "",
		"Should the report show the ADR by month?":                     "",
		"Should the export flag first-time buyers?":                    "",
		"Should the summary go in a separate PR comment?":              "",
		"Does the reminder skip merchants whose plan is paused?":       "",
		// Two topics at once.
		"Should the change ship behind a feature flag, in one PR or two?": "",
	} {
		if got := pastTopic(text); got != want {
			t.Errorf("%q: topic %q, want %q", text, got, want)
		}
	}
}

// The never-list reads the question again after the turn: one you asked of
// someone while the answerer read it stays with whom you asked, whatever
// the answerer decided.
func TestAnAskGivenDuringTheTurnKeepsItsQuestionFromTheAnswerer(t *testing.T) {
	h := pastHarness(t)
	task := h.pastGate("PR-12853")
	h.tick()
	h.e.waitBackground()
	if got := h.reload(task.ID); !waitsOnAnswerer(got, 1) {
		t.Fatalf("task %s waits %s: %q, want held on the answerer", got.State, got.WaitsWho, got.WaitsWhat)
	}
	h.clock.Add(time.Minute)
	h.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: 2, Answers: map[int]string{0: "ask:rev-ann"}})
	h.decides(task, answerFor(pausedAgain, "skip them", h.questionID(task.ID, pausedFirst.Text), "skip them"))
	h.tick()
	if q := h.newestQuestions(task.ID)[0]; q.State != registry.QuestionOpen || q.FromPast() {
		t.Fatalf("the question %+v, want open, asked of rev-ann, never answered from your past answers", q)
	}
	turns := h.pastTurns(task.ID)
	if len(turns) != 1 || len(turns[0].Gave) != 0 || len(turns[0].Left) != 1 || turns[0].Left[0].Why != "asked of someone" {
		t.Fatalf("turns %+v, want the question left to you: asked of someone", turns)
	}
	if got := h.reload(task.ID); got.State != registry.TaskWaiting || got.WaitsWho != "rev-ann" {
		t.Fatalf("task %s waits %s: %q, want waiting on rev-ann", got.State, got.WaitsWho, got.WaitsWhat)
	}
}

// An override at the gate has the judge amend the report again, even when
// it takes the recommended option: the answerer's other option made the
// first amend, whose new question then asked you, and the report says that
// option until the judge amends it once more.
func TestAnOverrideAtTheGateAmendsTheReportAgain(t *testing.T) {
	h := pastHarness(t)
	again := fileQuestion(pausedAgain.Text, 1, "skip them", "send it anyway") // "send it anyway" recommended
	task := h.pastGate("PR-12854", again)
	h.tick()
	h.e.waitBackground()
	h.decides(task, answerFor(again, "skip them", h.questionID(task.ID, pausedFirst.Text), "skip them"))
	h.startStage(task)
	if q := h.newestQuestions(task.ID)[0]; !q.FromPast() || q.TookRecommendation {
		t.Fatalf("the question %+v, want answered from your past answers with the option not recommended", q)
	}
	if ps := h.rt.promptsTo("fx-judge"); len(ps) != 1 || !strings.Contains(ps[0].Text, "amend") {
		t.Fatalf("the judge's prompts %+v, want one amend", ps)
	}
	h.clock.Add(time.Minute) // the amend asks a question of its own, one the answerer never reads (the never-list's)
	h.taskFile(task.ID, reportFile, goodReport)
	h.taskFile(task.ID, acceptanceFile, goodAcceptance)
	h.taskFile(task.ID, questionsFile, questionsJSON(t, fileQuestion("Should the reminder add a column to credits?", 0, "yes", "no")))
	h.ended(task, "fx-judge")
	h.tick()
	if got := h.reload(task.ID); got.State != registry.TaskNeedsYou || got.WaitsWhat != "1 question before coding" {
		t.Fatalf("task %s waits %q, want on you for the amend's question", got.State, got.WaitsWhat)
	}

	h.clock.Add(time.Minute)
	if q := h.sendOverride(OverridePayload{TaskID: task.ID, Revision: 2, Question: 0, Answer: "send it anyway"}); q.State != registry.RequestDone ||
		!strings.Contains(q.Result, "the judge's amend of the report follows it before coding starts") {
		t.Fatalf("the override: %s %q", q.State, q.Result)
	}
	h.clock.Add(time.Minute)
	h.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: 3, Answers: map[int]string{0: "yes"}}) // the recommended option: no change by itself
	h.e.waitBackground()
	h.tick()
	if ps := h.rt.promptsTo("fx-judge"); len(ps) != 2 || !strings.Contains(ps[1].Text, "amend") {
		t.Fatalf("the judge's prompts %+v, want a second amend after your override", ps)
	}
	if got := h.reload(task.ID); got.Stage != "questions" {
		t.Fatalf("task %s at %s, want at questions until the report is amended again", got.State, got.Stage)
	}
}

// The batch reaches the answerer redacted: a token in a question's context
// and in what an option means is not in past-questions.json.
func TestTheAnswerersQuestionsAreRedacted(t *testing.T) {
	h := pastHarness(t)
	token := "ghp_" + strings.Repeat("b", 36)
	q := fileQuestion(pausedAgain.Text, 0, "skip them", "send it anyway")
	q.Context = "the plans endpoint answers with " + token
	q.Options[1].Means = "the job sends it with " + token
	task := h.pastGate("PR-12855", q)
	h.tick()
	h.e.waitBackground()
	var in []pastQuestion
	if err := json.Unmarshal([]byte(h.readTaskFile(task.ID, pastInFile)), &in); err != nil {
		t.Fatal(err)
	}
	if len(in) != 1 || len(in[0].Options) != 2 {
		t.Fatalf("past-questions.json %+v, want the one question", in)
	}
	for _, s := range []string{in[0].Context, in[0].Options[1].Means} {
		if strings.Contains(s, "ghp_") || !strings.Contains(s, "<redacted>") {
			t.Errorf("past-questions.json carries %q, want the token redacted", s)
		}
	}
}

// An override is an option or your own words, never an ask of someone: the
// factory refuses ask:<login>, which the CLI's --text can send, and the
// answer from your past answers stands, asked of no one.
func TestAnOverrideIsNeverAnAsk(t *testing.T) {
	h := newHarness(t)
	_, cite := h.yourAnswer("PR-12859", "Does the export skip paused plans?", "skip them", "skip them", "send it anyway")
	task := h.kindTask("PR-12860", "feature", "coding")
	if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, []registry.Question{toQuestion(pausedAgain, "fx-critic")}); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.AnswerFromPast(h.ctx, task.ID, 1, 0, "skip them", cite); err != nil {
		t.Fatal(err)
	}
	q := h.sendOverride(OverridePayload{TaskID: task.ID, Revision: 1, Question: 0, Answer: "ask:rev-ann", Surface: "cli"})
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "never ask:<login>") {
		t.Fatalf("the override: %s %q, want it refused: never an ask", q.State, q.Result)
	}
	if got := h.newestQuestions(task.ID)[0]; !got.FromPast() || got.Answer != "skip them" {
		t.Fatalf("the question %+v, want the answer from your past answers standing", got)
	}
	if asks, err := readAsksIn(h.layout.FactoryTaskDir(task.ID)); err != nil || len(asks) != 0 {
		t.Fatalf("asks %+v (%v), want none", asks, err)
	}
}

// questionsGate is the questions gate of the feature kind, as the tick runs
// it.
func (h *harness) questionsGate() config.FactoryStage {
	h.t.Helper()
	k := h.cfg.Factory.Kinds["feature"]
	i := stageIndex(k, "questions")
	if i < 0 {
		h.t.Fatal("the feature kind has no questions stage")
	}
	return k.Stages[i]
}

// strayPastFiles writes the answerer's two files into task id's folder, as
// a crash or a failed write leaves them, with no turn that knows of them.
func (h *harness) strayPastFiles(id int64) {
	h.t.Helper()
	h.taskFile(id, pastInFile, `[{"question":"Does the reminder skip merchants whose plan is paused?"}]`)
	h.taskFile(id, pastCorpusFile, `[{"id":1,"question":"Does the reminder skip paused plans?","answer":"skip them"}]`)
}

// The answerer's files never outlive the turns: two a crash or a failed
// write left in a task's folder with no turn in flight (none, or the newest
// ended and parked) go at the next tick, even with past_answers off, so no
// later role there reads another task's words.
func TestPastFilesNoTurnHoldsGoAtTheNextTick(t *testing.T) {
	for name, turns := range map[string][]pastTurn{
		"no turn": nil,
		"the newest ended and parked": {{Keys: []string{QuestionKey(pausedAgain.Text)}, Mode: config.FactoryPastOn, Gate: "questions",
			Role: config.FactoryAnswererRole, Started: time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC),
			Ended: time.Date(2026, 11, 4, 9, 1, 0, 0, time.UTC), Outcome: pastNone, Parked: true}},
	} {
		t.Run(name, func(t *testing.T) {
			h := pastHarness(t)
			h.cfg.Factory.PastAnswers = config.FactoryPastOff // no turn begins
			task := h.pastGate("PR-12861")
			if turns != nil {
				if err := writeJSON(filepath.Join(h.layout.FactoryTaskDir(task.ID), pastFile), turns); err != nil {
					t.Fatal(err)
				}
			}
			h.strayPastFiles(task.ID)
			h.tick()
			if left := h.pastFilesLeft(task.ID); len(left) != 0 {
				t.Fatalf("the files %q are still in the task's folder with no turn in flight, want them gone", left)
			}
			if n := len(h.rt.askCalls()); n != 0 {
				t.Fatalf("%d asks, want none", n)
			}
		})
	}
}

// The gate sweeps them too before it reads on, when no turn is in flight
// and none begins (every question had its turn), so a stage that starts in
// the same tick never finds them.
func TestTheGateSweepsPastFilesNoTurnHolds(t *testing.T) {
	h := pastHarness(t)
	task := h.pastGate("PR-12862")
	if _, err := h.e.askQuestions(h.ctx, task, true); err != nil {
		t.Fatal(err)
	}
	dir := h.layout.FactoryTaskDir(task.ID)
	if err := writeJSON(filepath.Join(dir, pastFile), []pastTurn{{Keys: []string{QuestionKey(pausedAgain.Text)}, Mode: config.FactoryPastOn,
		Gate: "questions", Role: config.FactoryAnswererRole, Started: h.clock.Now(), Ended: h.clock.Now(), Outcome: pastNone, Parked: true}}); err != nil {
		t.Fatal(err)
	}
	h.strayPastFiles(task.ID)
	open, err := h.e.openQuestions(h.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if held, err := h.e.answerFromPast(h.ctx, h.reload(task.ID), h.questionsGate(), open); err != nil || held {
		t.Fatalf("held %v (%v), want no hold: the question had its turn", held, err)
	}
	if left := h.pastFilesLeft(task.ID); len(left) != 0 {
		t.Fatalf("the files %q are still in the task's folder after the gate's pass, want them gone", left)
	}
}

// A turn is recorded before its files are written: a restart between the
// two leaves a turn that knows of them, never files that no turn removes.
func TestTheAnswerersTurnIsRecordedBeforeItsFiles(t *testing.T) {
	h := pastHarness(t)
	task := h.pastGate("PR-12863")
	dir := h.layout.FactoryTaskDir(task.ID)
	seen := false
	h.e.pastRecorded = func() {
		seen = true
		turns, err := readPastTurns(dir)
		if err != nil || len(turns) != 1 || !turns[0].Ended.IsZero() {
			t.Errorf("turns %+v (%v) as the files are written, want the turn recorded in flight", turns, err)
		}
		if left := h.pastFilesLeft(task.ID); len(left) != 0 {
			t.Errorf("the files %q are written before the turn is recorded", left)
		}
	}
	h.tick()
	h.e.waitBackground()
	if !seen {
		t.Fatal("no turn was recorded")
	}
	if left := h.pastFilesLeft(task.ID); len(left) != 2 {
		t.Fatalf("the files %q once the turn began, want the batch and your past answers", left)
	}
}

// A turn recorded whose files were never written (a restart came between
// the two) ends at the next tick unasked, saying so, and its question asks
// you: the answerer never reads files that are not there.
func TestATurnWhoseFilesWereNeverWrittenEndsUnasked(t *testing.T) {
	h := pastHarness(t)
	task := h.pastGate("PR-12864")
	if err := writeJSON(filepath.Join(h.layout.FactoryTaskDir(task.ID), pastFile), []pastTurn{{Keys: []string{QuestionKey(pausedAgain.Text)},
		Mode: config.FactoryPastOn, Gate: "questions", Role: config.FactoryAnswererRole, Started: h.clock.Now()}}); err != nil {
		t.Fatal(err)
	}
	h.tick()
	h.e.waitBackground()
	if n := len(h.rt.askCalls()); n != 0 {
		t.Fatalf("%d asks, want none: the turn's files were never written", n)
	}
	turns := h.pastTurns(task.ID)
	if len(turns) != 1 || turns[0].Ended.IsZero() || turns[0].Outcome != pastFailed ||
		turns[0].Why != "fx-answerer was never asked: the factory had not written its files" {
		t.Fatalf("turns %+v, want the one ended unasked, saying why", turns)
	}
	if got := h.reload(task.ID); got.State != registry.TaskNeedsYou || got.WaitsWhat != "1 question before coding" {
		t.Fatalf("task %s waits %q, want the question on you", got.State, got.WaitsWhat)
	}
}

// A turn that cannot begin once its files are written removes them: here
// the earlier decisions it clears (past-decisions.json) are a folder that
// cannot be removed. beginPast is called alone, as the gate calls it: the
// tick's sweep after the gate would hide a turn that left them.
func TestATurnThatCannotBeginRemovesWhatItWrote(t *testing.T) {
	h := pastHarness(t)
	task := h.pastGate("PR-12865")
	dir := h.layout.FactoryTaskDir(task.ID)
	if err := os.MkdirAll(filepath.Join(dir, pastOutFile, "kept"), 0o700); err != nil {
		t.Fatal(err)
	}
	turn, err := h.e.beginPast(h.ctx, task, h.questionsGate(), dir, nil, []registry.Question{toQuestion(pausedAgain, "fx-critic")}, nil,
		config.FactoryPastOn)
	if err != nil || turn.Outcome != pastFailed || turn.Ended.IsZero() || !turn.Parked {
		t.Fatalf("turn %+v (%v), want one that failed to begin", turn, err)
	}
	if turns := h.pastTurns(task.ID); len(turns) != 1 || turns[0].Outcome != pastFailed {
		t.Fatalf("answerer.json %+v, want the failed turn", turns)
	}
	for _, name := range []string{pastInFile, pastCorpusFile} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v, want it removed", name, err)
		}
	}
	if n := len(h.rt.askCalls()); n != 0 {
		t.Fatalf("%d asks, want none", n)
	}
}
