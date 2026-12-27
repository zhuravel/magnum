package factory

// Your answers to a task's questions (spec 6.3, 6.8 and 9.C): a batch binds
// to the revision of the questions it answers, so an answer to questions
// that newer evidence replaced is refused and nothing of it is kept. The
// answers are stored in the registry first, then written to answers.md in
// the task's directory, which the agents read as data (no prompt carries an
// answer's words), and each is recorded as an answer input. An answer
// "ask:<login>" asks someone else instead: its question stays open, the
// comment drafted for that person is written to the task's directory, and
// the task waits on them until you give their answer. A question you call
// needless keeps your reason, for the learning loop.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/jira"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/tui"
)

// AnswerPayload is a ReqAnswer: your answers to the questions of revision
// Revision of task TaskID, by question index (from 0): an option's label,
// your own words, or "ask:<login>" (then, optionally, the comment for that
// person in your words) to ask someone else; Needless are the questions you
// call needless, by index, with the key of your reason. Surface is where
// you answered (the screen, the CLI, the liaison), for the record of your
// input. Shown is when the questions of Revision were shown to you, when the
// surface knows it (the liaison notes it before it asks): the stats count your
// time on the batch from it. It is left out of the request when zero, so a
// daemon that predates it still takes an answer that names no time.
type AnswerPayload struct {
	TaskID   int64
	Revision int
	Answers  map[int]string
	Needless map[int]string
	Surface  string
	Shown    time.Time `json:",omitzero"`
	// Receipt, By and Expect are an answer from Slack's (SurfaceSlack), which
	// needs all three: the click's id, who clicked and what the button was
	// made for. An answer of any other surface that names one is refused.
	Receipt string        `json:",omitempty"`
	By      *AnswerBy     `json:",omitempty"`
	Expect  *AnswerExpect `json:",omitempty"`
}

// askPrefix starts an answer that asks someone else (AnswerPayload).
const askPrefix = "ask:"

// answerSurface is where an answer without one came from, and the surface
// of what an answer does (a drop).
const answerSurface = "cli"

// asksFile keeps the questions you asked someone else, in the task's
// directory.
const asksFile = "asks.json"

// ask is a question you asked someone else: the role that raised it and its
// text (its QuestionKey), whom you asked, the file of the drafted comment and
// when.
type ask struct {
	RaisedBy string    `json:"raised_by"`
	Text     string    `json:"text"`
	Login    string    `json:"login"`
	Comment  string    `json:"comment"`
	At       time.Time `json:"at"`
}

// questionsChanged is the refusal of answers to a revision that is not the
// task's newest: the questions changed at At, and nothing was kept.
type questionsChanged struct{ at time.Time }

func (q questionsChanged) Error() string {
	return "the questions changed at " + q.at.Local().Format("15:04") + ", nothing was sent"
}

// pendingAsk is an ask of a batch: the question, whom and the comment in
// your words ("" = the one the factory drafts).
type pendingAsk struct {
	q              registry.Question
	login, comment string
}

// answer takes your answers p: it stores the batch (registry.AnswerBatch,
// all or none) when p's revision is the task's newest, else refuses it with
// questionsChanged; flags the needless questions; records each ask (asks.json
// and the drafted comment); writes answers.md; records when the batch was
// shown, if p says; records each answer and ask as an answer input; and moves
// a task that waited for these answers: to work when none is open any more,
// to whom you asked when only theirs are, else it keeps waiting on you for
// the rest. A batch the daemon took before a restart, sent again, stores
// nothing twice.
func (e *Engine) answer(ctx context.Context, p AnswerPayload) error {
	t, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return err
	}
	if t.State == registry.TaskDone || t.State == registry.TaskStopped {
		return fmt.Errorf("%s is %s: its questions are closed", TaskKey(t), t.State)
	}
	if len(p.Answers) == 0 && len(p.Needless) == 0 {
		return errors.New("no answer and no flag: nothing to send")
	}
	all, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return err
	}
	if t.QuestionRev == 0 {
		return fmt.Errorf("%s has asked no question", TaskKey(t))
	}
	if p.Revision != t.QuestionRev {
		return changedAt(t, all)
	}
	byIndex := questionsOfRev(all, t.QuestionRev)
	question := func(idx int) (registry.Question, error) {
		q, ok := byIndex[idx]
		if !ok {
			return q, fmt.Errorf("revision %d of %s has no question %d", t.QuestionRev, TaskKey(t), idx+1)
		}
		return q, nil
	}
	asked, err := e.readAsks(t.ID)
	if err != nil {
		return err
	}
	take := map[int]string{}
	var asks []pendingAsk
	link, linkQ := "", "" // the key your answer to which issue the task is names, and that question's text
	reporter := readReporter(e.d.Layout.FactoryTaskDir(t.ID))
	for _, idx := range slices.Sorted(maps.Keys(p.Answers)) {
		q, err := question(idx)
		if err != nil {
			return err
		}
		a := p.Answers[idx]
		if strings.TrimSpace(a) == "" {
			return fmt.Errorf("the answer to question %d is blank", idx+1)
		}
		if login, comment, ok := parseAskOf(a, reporter); ok {
			if !(github.ValidLogin(login) || (reporter != "" && login == reporter)) || strings.EqualFold(login, waitsYou) {
				return fmt.Errorf("question %d: ask whom? %s<login> takes the GitHub login of someone else, without the @ (got %q)",
					idx+1, askPrefix, login)
			}
			if q.State != registry.QuestionOpen {
				return fmt.Errorf("question %d is %s: it cannot be asked of %s", idx+1, q.State, login)
			}
			if asked[QuestionKey(q.Text)].Login != login { // else asked before a restart: the batch came again
				asks = append(asks, pendingAsk{q: q, login: login, comment: comment})
			}
			continue
		}
		switch {
		case q.State == registry.QuestionOpen:
			take[idx] = a
		case q.State == registry.QuestionAnswered && q.Answer == a && q.AnsweredVia != registry.AnsweredViaSlack:
			// taken before a restart: the batch came again (a click's answer is never this batch's)
		default:
			return fmt.Errorf("question %d is %s already: %q", idx+1, q.State, q.Answer)
		}
		key, err := e.namedIssue(t, q, a)
		if err != nil {
			return fmt.Errorf("question %d: %w; your answer is not taken, and the question stays open", idx+1, err)
		}
		if key != "" {
			if err := e.mayLink(ctx, t, key, idx); err != nil {
				return err
			}
			link, linkQ = key, q.Text
		}
	}
	for _, idx := range slices.Sorted(maps.Keys(p.Needless)) {
		if _, err := question(idx); err != nil {
			return err
		}
		if strings.TrimSpace(p.Needless[idx]) == "" {
			return fmt.Errorf("question %d: a needless question takes the key of its reason", idx+1)
		}
	}

	if link != "" && t.JiraKey == "" {
		// Before the answer: a link a race refuses keeps the question open.
		// A batch the next step refuses as stale leaves the key you named
		// linked, and your answer to the carried question links it again.
		if err := e.reg.LinkKey(ctx, t.ID, link); err != nil {
			if active, ok := errors.AsType[registry.ErrActiveKey](err); ok {
				return keyHeld(active.Key, active.TaskID)
			}
			return err
		}
		e.event(ctx, t.ID, "intake", registry.PhaseOK, "linked to "+link+" by your answer to "+strconv.Quote(linkQ)+e.linkNext(t.Repo, link))
	}
	if len(take) > 0 {
		if err := e.reg.AnswerBatch(ctx, t.ID, t.QuestionRev, take); errors.Is(err, registry.ErrStaleRevision) {
			if cur, err := e.reg.TaskByID(ctx, t.ID); err == nil {
				t = cur
			}
			if all, err := e.reg.Questions(ctx, t.ID); err == nil {
				return changedAt(t, all)
			}
			return questionsChanged{at: e.now()}
		} else if err != nil {
			return err
		}
	}
	for _, idx := range slices.Sorted(maps.Keys(p.Needless)) {
		if err := e.reg.FlagQuestion(ctx, byIndex[idx].ID, registry.FlagNeedless, strings.TrimSpace(p.Needless[idx])); err != nil {
			return err
		}
	}
	return e.taken(ctx, t, p, byIndex, take, asks)
}

// questionsOfRev are the questions of all in revision rev, by index.
func questionsOfRev(all []registry.Question, rev int) map[int]registry.Question {
	byIndex := map[int]registry.Question{}
	for _, q := range all {
		if q.Revision == rev {
			byIndex[q.Index] = q
		}
	}
	return byIndex
}

// taken does what follows the answers take (stored) and the asks of batch p
// of task t, whose questions are byIndex: it records the asks, writes
// answers.md, records when the batch was shown and each input, and moves the
// task (afterAnswers). A batch that came again after a restart takes none.
func (e *Engine) taken(ctx context.Context, t registry.Task, p AnswerPayload, byIndex map[int]registry.Question, take map[int]string,
	asks []pendingAsk) error {
	surface := cmp.Or(p.Surface, answerSurface)
	if surface != SurfaceSlack { // a click answers a question asked of no one, and asks none of anyone
		if err := e.recordAsks(ctx, t, asks, take); err != nil {
			return err
		}
	}
	write := e.writeAnswers
	if surface == SurfaceSlack { // what fails after a click is tried again (tryClickAgain)
		write = e.putAnswers
	}
	if err := write(ctx, t); err != nil {
		return err
	}
	if !p.Shown.IsZero() {
		// Best effort, like the inputs below: a restart sends the batch again.
		if err := e.reg.ShowQuestionsAt(ctx, t.ID, p.Revision, p.Shown); err != nil {
			e.log.Warn("record when the questions were shown", "task", t.ID, "err", err)
		}
	}
	for _, idx := range slices.Sorted(maps.Keys(take)) {
		if surface == SurfaceSlack {
			break // TakeOffer recorded it with the answer
		}
		e.recordAnswer(ctx, t, byIndex[idx], take[idx], surface)
	}
	for _, a := range asks {
		e.recordAnswer(ctx, t, a.q, askPrefix+a.login, surface)
	}
	return e.afterAnswers(ctx, t)
}

// linkNext says, in the event of a link your answer made, what comes of key
// in repo: its ticket is read next (a Jira key), its issue is read from
// Linear next (a Linear key with [linear] on), or the factory reads no ticket
// of its tracker.
func (e *Engine) linkNext(repo, key string) string {
	switch r, ok := e.readerOf(repo, key); {
	case ok && r.name == waitLinear && r.read != nil:
		return "; its issue is read from Linear next"
	case trackerOf(key, e.otherTrackers(repo)):
		return "; the factory reads no ticket of its tracker"
	}
	return "; its ticket is read next"
}

// parseAskOf is parseAsk for a task whose ticket's reporter is reporter
// (readReporter; "" for none): "ask:<reporter>", as the question card
// offers it, takes their whole display name, spaces included, then the
// comment, if any.
func parseAskOf(answer, reporter string) (login, comment string, ok bool) {
	if rest, ok := strings.CutPrefix(strings.TrimSpace(answer), askPrefix); ok && reporter != "" {
		if after, ok := strings.CutPrefix(strings.TrimSpace(rest), reporter); ok && (after == "" || startsWithSpace(after)) {
			return reporter, strings.TrimSpace(after), true
		}
	}
	return parseAsk(answer)
}

// startsWithSpace reports whether s starts with a space character.
func startsWithSpace(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsSpace(r)
}

// parseAsk reads an answer that asks someone else: "ask:<login>", then the
// comment in your words, if any; ok is false for any other answer.
func parseAsk(answer string) (login, comment string, ok bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(answer), askPrefix)
	if !ok {
		return "", "", false
	}
	rest = strings.TrimSpace(rest)
	if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
		return rest[:i], strings.TrimSpace(rest[i:]), true
	}
	return rest, "", true
}

// namedIssue is the key answer names when it answers intake's question q,
// which issue task t is. For the Jira question that is a key or a Jira link
// at its start (an option's label starts with its key), as a start reads
// one. For the Linear question it is the first key of the repository's
// Linear trackers anywhere in the answer, in any case ("EX-12", "ex-12", a
// pasted branch name "alice/ex-12-export-fails", "it is EX-12"), spelled as
// the tracker's prefix spells it (linearKeyIn); nothing is read from Linear.
// "" for any other answer ("no issue", your own words) and any other
// question. For the Linear question, an answer with no such key whose first
// word is shaped like a key (any case) is an error: the prefix is mistyped,
// and the PR would go out with no key.
func (e *Engine) namedIssue(t registry.Task, q registry.Question, answer string) (string, error) {
	switch {
	case !isWhichIssue(q):
		return "", nil
	case q.Text == whichIssue:
		return ParseStart(answer, e.trackers(t.Repo)).Key, nil
	}
	var linear []config.Tracker
	for _, tr := range e.cfg.TrackersFor(t.Repo) {
		if isLinear(tr) {
			linear = append(linear, tr)
		}
	}
	if key := linearKeyIn(answer, linear); key != "" {
		return key, nil
	}
	if word, _ := splitStart(strings.TrimSpace(answer)); len(linear) > 0 && keyShape.MatchString(word) {
		prefixes := make([]string, len(linear))
		for i, tr := range linear {
			prefixes[i] = tr.Prefix + "\u2026"
		}
		return "", fmt.Errorf("%s is not a key of this repository's Linear tracker (%s): type the key again or answer %s", word,
			strings.Join(prefixes, ", "), noIssue)
	}
	return "", nil
}

// keyShape is the shape of an issue key in any case: "EXP-12", "exp-12".
var keyShape = regexp.MustCompile(`(?i)^[a-z][a-z0-9_]*-[0-9]+$`)

// linearKeyIn is the first key of one of trackers in text, in any case, as
// the tracker spells it ("EX-12" for "ex-12" of the prefix "EX-"); "" when
// the text holds none. A key counts when no letter, digit or underscore
// touches it ("apex-12" and "EX-12a" hold none), as at a start.
func linearKeyIn(text string, trackers []config.Tracker) string {
	at, key := -1, ""
	for _, tr := range trackers {
		re := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(tr.Prefix) + `([0-9]+)\b`)
		if loc := re.FindStringSubmatchIndex(text); loc != nil && (at < 0 || loc[0] < at) {
			at, key = loc[0], tr.Prefix+text[loc[2]:loc[3]]
		}
	}
	return key
}

// mayLink checks that task t may take key, which your answer to question
// idx names: no other task that is not done or stopped holds it, and t holds
// no other key.
func (e *Engine) mayLink(ctx context.Context, t registry.Task, key string, idx int) error {
	if t.JiraKey != "" && t.JiraKey != key {
		return fmt.Errorf("%s holds %s already: your answer to question %d is not taken, and the question stays open", TaskKey(t),
			t.JiraKey, idx+1)
	}
	holder, err := e.reg.TaskByKey(ctx, key)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return nil
	case err != nil:
		return err
	case holder.ID != t.ID:
		return keyHeld(key, holder.ID)
	}
	return nil
}

// linkedTicket reads the ticket of task *t into ticket.md before its stage
// runs, when your answer linked the task of a free prompt to a key the
// factory reads (a Jira key, or a key of a Linear tracker with [linear] on,
// readerOf) and it has no ticket.md yet (a task of a key has its ticket from
// its start, which intake's own wait for its tracker holds back until it is
// read). ready is false while the read waits:
//   - the tracker does not answer: the task waits "Jira: read <key> when
//     Jira answers" ("Linear: … when Linear answers") at no cost and tries
//     again after 2, 4, 8, 16, then every 30 minutes, and needs you 6 hours
//     after your answer, as a start's wait does (tryOf, didNotAnswer);
//   - the tracker cannot show the issue (no such issue, or one the token may
//     not see: a typo): the link is undone and you are asked again
//     (askIssueAgain);
//   - the tracker refuses otherwise (a token file gone, a wrong token),
//     [jira] is off, or ticket.md cannot be written: the task needs you, the
//     link kept.
//
// ticket.md takes the clock's time (the amend of a report written before it
// is due, amendDue); then the link ends (endLink). A restart reads no ticket
// twice: ticket.md is the record, and a link it holds ends from it. A task of
// a key of another tracker (startOther), and one of a Linear key while
// [linear] is off, has your words and no ticket: nothing is read. Nor is a
// Linear key a start gave the task (startOther, before [linear] was on: its
// JiraKey is the key and its prompt your words): only a key your answer to
// intake's question linked is read (linkedByAnswer).
func (e *Engine) linkedTicket(ctx context.Context, t *registry.Task) (ready bool, err error) {
	if t.JiraKey == "" || t.Prompt == "" {
		return true, nil
	}
	r, ok := e.readerOf(t.Repo, t.JiraKey)
	if !ok {
		return true, nil
	}
	path := filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), ticketFile)
	if b, err := os.ReadFile(path); err == nil {
		return true, e.endLink(ctx, t, parseReport(string(b)).sections["summary"])
	}
	if r.name == waitLinear {
		if r.read == nil { // [linear] off: your words and no ticket, and a wait for the read that began while it was on ends
			return true, e.endLink(ctx, t, "")
		}
		if linked, err := e.linkedByAnswer(ctx, *t); err != nil || !linked {
			return err == nil, err
		}
	}
	if r.read == nil {
		e.toOperator(ctx, *t, r.off+", so the factory cannot read "+t.JiraKey, becauseTrackerOff)
		return false, nil
	}
	since, err := e.linkedAt(ctx, *t)
	if err != nil {
		return false, err
	}
	w, due := e.tryOf(*t, since, r)
	if !due {
		return false, nil
	}
	tk, err := r.read(ctx, t.JiraKey)
	switch {
	case err != nil && ctx.Err() != nil:
		return false, ctx.Err()
	case err != nil && jiraDown(err):
		e.waitOn(ctx, *t, r.name, linkReadWhat(t.JiraKey, r.name))
		e.didNotAnswer(ctx, *t, w, since, err, r)
		return false, nil
	case err != nil && jiraRefusesKey(err):
		delete(e.jiraTries, t.ID)
		return false, e.askIssueAgain(ctx, *t, keyCause(r, t.JiraKey, err), r)
	case err != nil:
		delete(e.jiraTries, t.ID)
		e.toOperator(ctx, *t, keyCause(r, t.JiraKey, err).Error(), becauseTrackerRefused)
		return false, nil
	}
	delete(e.jiraTries, t.ID)
	if wrote := e.writeTicket(ctx, *t, tk) == nil; !wrote {
		return false, nil // writeData sent the task to you with the cause
	}
	now := e.now()
	if err := os.Chtimes(path, now, now); err != nil {
		return false, err
	}
	e.event(ctx, t.ID, "intake", registry.PhaseOK, "read the ticket of "+t.JiraKey+" into "+ticketFile)
	return true, e.endLink(ctx, t, tk.Summary)
}

// linkedByAnswer reports whether task t's key came from your answer to
// intake's question which issue it is: an answered question, whose answer
// names the key (namedIssue). A key a start gave the task has none.
func (e *Engine) linkedByAnswer(ctx context.Context, t registry.Task) (bool, error) {
	qs, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(qs, func(q registry.Question) bool {
		if !isWhichIssue(q) || q.State != registry.QuestionAnswered || !q.Decides(registry.QuestionIntake) {
			return false
		}
		key, err := e.namedIssue(t, q, q.Answer)
		return err == nil && key == t.JiraKey
	}), nil
}

// linkReadWhat is the wait of a linked task's read while its tracker (who:
// Jira, Linear) does not answer.
func linkReadWhat(key, who string) string { return "read " + key + " when " + who + " answers" }

// endLink ends the link of task *t, whose ticket.md holds the ticket of
// summary: the summary becomes its title and its wait for the read ends.
// After a restart between the write of ticket.md and this, it ends the link
// then; once ended, it changes nothing.
func (e *Engine) endLink(ctx context.Context, t *registry.Task, summary string) error {
	title, who, what := cmp.Or(strings.TrimSpace(summary), t.Title), t.WaitsWho, t.WaitsWhat
	if waitsForTracker(who) && what == linkReadWhat(t.JiraKey, who) {
		who, what = "", ""
	}
	if title == t.Title && who == t.WaitsWho && what == t.WaitsWhat {
		return nil
	}
	if err := e.reg.TransitionTask(ctx, t.ID, []string{t.State}, "", func(u *registry.TaskUpdate) {
		u.Set("title", title)
		u.Set("waits_who", who)
		u.Set("waits_what", what)
	}); err != nil {
		return err
	}
	t.Title, t.WaitsWho, t.WaitsWhat = title, who, what
	return nil
}

// linkedAt is when your answer linked task t to its key: the time of the
// newest answer to intake's question which Jira issue it is (the task's last
// change when there is none). A wait for Jira's read counts from it.
func (e *Engine) linkedAt(ctx context.Context, t registry.Task) (time.Time, error) {
	qs, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return time.Time{}, err
	}
	for _, q := range slices.Backward(qs) {
		if isWhichIssue(q) && q.State == registry.QuestionAnswered && q.Decides(registry.QuestionIntake) {
			return q.Answered, nil
		}
	}
	return t.Updated, nil
}

// jiraRefusesKey reports whether Jira's refusal err says it cannot show the
// issue (no such issue, or one the token may not see): the key you named is
// wrong, not the setup.
func jiraRefusesKey(err error) bool {
	je, ok := errors.AsType[*jira.Error](err)
	return ok && (je.Class == jira.ClassNotFound || je.Class == jira.ClassForbidden)
}

// askIssueAgain undoes the link of task t to a key r's tracker cannot show (cause
// says why) and asks you again which issue the task is: intake's
// question, its options kept (a recommended option that names the refused
// key gives way to "no issue"), in a new revision whose context gives the
// cause, unless the newest one asks it already. The task waits for your
// answer. Each step is safe to run again: a restart in between asks once
// and undoes the link once.
func (e *Engine) askIssueAgain(ctx context.Context, t registry.Task, cause error, r keyReader) error {
	qs, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return err
	}
	var last registry.Question
	for _, q := range slices.Backward(qs) {
		if isWhichIssue(q) {
			last = q
			break
		}
	}
	if last.ID == 0 { // linked with no question asked: nothing to ask again
		e.toOperator(ctx, t, cause.Error(), becauseTrackerRefused)
		return nil
	}
	if last.State != registry.QuestionOpen || last.Revision != t.QuestionRev {
		q := registry.Question{Text: last.Text, Context: cause.Error() + ": type the key again or answer " + noIssue,
			Example: last.Example, Options: last.Options, Recommended: last.Recommended, Why: last.Why, RaisedBy: intakeRole,
			Evidence: last.Evidence, Kind: registry.QuestionIntake}
		if q.Recommended >= 0 && q.Recommended < len(q.Options) && ParseStart(q.Options[q.Recommended].Label, e.trackers(t.Repo)).Key == t.JiraKey {
			q.Recommended = slices.IndexFunc(q.Options, func(o registry.Option) bool { return o.Label == noIssue })
			q.Why = r.name + " cannot show the issue it named"
		}
		if err := e.storeBatch(ctx, t, []registry.Question{withKind(q, registry.QuestionIntake)}, cause.Error()); err != nil {
			return err
		}
	}
	if err := e.reg.UnlinkKey(ctx, t.ID, t.JiraKey); err != nil {
		return err
	}
	e.event(ctx, t.ID, "intake", registry.PhaseFail, cause.Error()+": the link to "+t.JiraKey+" is undone, and you are asked again")
	t.JiraKey = ""
	open, err := e.openQuestions(ctx, t.ID)
	if err != nil {
		return err
	}
	return e.waitForAnswers(ctx, t, e.holding(t, open))
}

// keyHeld refuses the link of a key that task holder holds.
func keyHeld(key string, holder int64) error {
	return fmt.Errorf("%s already runs as task %d: your answer is not taken, and the question stays open", key, holder)
}

// changedAt is questionsChanged for task t: its newest revision's time (the
// time it was asked, else the task's last change).
func changedAt(t registry.Task, all []registry.Question) error {
	at := t.Updated
	for _, q := range all {
		if q.Revision == t.QuestionRev && !q.Asked.IsZero() {
			at = q.Asked
		}
	}
	return questionsChanged{at: at}
}

// recordAnswer records your answer to q as an answer input: scrubbed, or
// dropped with its reason when it is a long paste.
func (e *Engine) recordAnswer(ctx context.Context, t registry.Task, q registry.Question, text, surface string) {
	in := withWords(registry.Input{TaskID: t.ID, Kind: registry.InputAnswer, Surface: surface, Stage: t.Stage, Role: q.RaisedBy}, text)
	if _, err := e.recordInput(ctx, in); err != nil {
		e.log.Warn("record an answer", "task", t.ID, "err", err)
	}
}

// afterAnswers moves task t, if it waited for answers to its questions, as
// its open questions now say: to work when none is open, else on whom it
// waits for them (questionsWait), without a second alert. Your answers end
// the wait after a failure of its stage (retryLater), as a retry does: the
// tick they kick runs it. The last answer to the product questions of a
// stop of the local review whose answers are its go-on lets the task go on
// as your retry does (goOn), whoever gave it (answersGoOn: you, or a
// colleague you asked one of them of in Jira, whose answer you gave).
func (e *Engine) afterAnswers(ctx context.Context, t registry.Task) error {
	delete(e.lastFail, t.ID)
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		return err
	}
	if !waitsOnQuestions(cur) {
		return nil
	}
	open, err := e.openQuestions(ctx, t.ID)
	if err != nil {
		return err
	}
	open = e.holding(cur, open)
	if len(open) == 0 {
		on, err := e.answersGoOn(ctx, cur)
		if err != nil {
			return err
		}
		if on { // the last answer to a stop's product questions is its go-on, as your retry
			return e.goOn(ctx, cur, "your answers to the stop's product questions let it go on")
		}
	}
	state, who, what := registry.TaskActive, "", ""
	because := "your answers"
	if len(open) > 0 {
		asks, err := e.readAsks(t.ID)
		if err != nil {
			return err
		}
		state, who, what = e.questionsWait(cur, open, asks)
		because = "your answers; " + plural(len(open), "question") + " still open"
	}
	if cur.State == state && cur.WaitsWho == who && cur.WaitsWhat == what {
		return nil
	}
	return e.reg.TransitionTask(ctx, t.ID, []string{cur.State}, state, func(u *registry.TaskUpdate) {
		u.Set("waits_who", who)
		u.Set("waits_what", what)
		u.Because(because)
	})
}

// answerRequest answers a ReqAnswer: answer, then what it did and what the
// task waits on now.
func (e *Engine) answerRequest(ctx context.Context, p AnswerPayload) (string, error) {
	if p.Surface == SurfaceSlack {
		return e.answerFromSlack(ctx, p)
	}
	if p.Receipt != "" || p.By != nil || p.Expect != nil {
		return "", fmt.Errorf("a receipt, who clicked and what a button was made for come with the surface %s alone", SurfaceSlack)
	}
	if err := e.answer(ctx, p); err != nil {
		return "", err
	}
	return e.answered(ctx, p)
}

// answered says what batch p did, once taken, and what its task waits on
// now.
func (e *Engine) answered(ctx context.Context, p AnswerPayload) (string, error) {
	t, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return "", err
	}
	var parts []string
	n := 0
	var asked []string
	reporter := readReporter(e.d.Layout.FactoryTaskDir(t.ID))
	for _, idx := range slices.Sorted(maps.Keys(p.Answers)) {
		login, _, ok := parseAskOf(p.Answers[idx], reporter) // as answer read it: a reporter by their whole name
		if !ok {
			n++
			continue
		}
		asked = append(asked, fmt.Sprintf("question %d asked of %s: post %s in Jira, then give the answer with `magnum factory "+
			"answer %d --revision %d --question %d --text <file>`", idx+1, login,
			filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), commentFile(p.Revision, idx)), t.ID, p.Revision, idx+1))
	}
	if n > 0 {
		parts = append(parts, plural(n, "answer"))
	}
	parts = append(parts, asked...)
	if len(p.Needless) > 0 {
		parts = append(parts, plural(len(p.Needless), "question")+" flagged needless")
	}
	now := "it goes on"
	if t.WaitsWho != "" || t.WaitsWhat != "" {
		now = "it waits on " + t.WaitsWho + ": " + t.WaitsWhat
	}
	return TaskKey(t) + ": " + strings.Join(parts, "; ") + "; " + now + e.pausedNote(), nil
}

// commentFile is the file of the comment drafted for question idx (from 0)
// of revision rev, in the task's directory.
func commentFile(rev, idx int) string {
	return "jira-comment-" + strconv.Itoa(rev) + "-" + strconv.Itoa(idx+1) + ".md"
}

// recordAsks writes the comment of each ask (yours, else one drafted from
// the question) and keeps the asks in asks.json; a question answered now
// (answered) is asked of nobody any more.
func (e *Engine) recordAsks(ctx context.Context, t registry.Task, asks []pendingAsk, answered map[int]string) error {
	have, err := e.readAsks(t.ID)
	if err != nil {
		return err
	}
	if len(asks) == 0 && len(have) == 0 {
		return nil
	}
	qs, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, q := range qs {
		if _, ok := answered[q.Index]; ok && q.Revision == t.QuestionRev {
			delete(have, QuestionKey(q.Text))
		}
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, a := range asks {
		name := commentFile(a.q.Revision, a.q.Index)
		text := a.comment
		if text == "" {
			text = draftComment(t, a.q, a.login)
		}
		if err := fsx.WriteFileAtomic(filepath.Join(dir, name), []byte(strings.TrimRight(text, "\n")+"\n"), 0o600); err != nil {
			return fmt.Errorf("write the comment for %s: %w", a.login, err)
		}
		// Before the ask: a question that waits on someone else takes no answer from Slack.
		if err := e.reg.BindQuestionKind(ctx, a.q.ID, registry.QuestionAsked); err != nil {
			return err
		}
		have[QuestionKey(a.q.Text)] = ask{RaisedBy: a.q.RaisedBy, Text: a.q.Text, Login: a.login, Comment: name, At: e.now()}
	}
	return e.writeAsks(t.ID, have)
}

// draftComment is the comment drafted for login on question q of task t:
// the question, why it is asked, its example and its options, by the one
// template the screen's recap also shows (tui.AskComment).
func draftComment(t registry.Task, q registry.Question, login string) string {
	opts := make([]tui.CardOption, len(q.Options))
	for i, o := range q.Options {
		opts[i] = tui.CardOption{Label: o.Label, Means: o.Means}
	}
	return tui.AskComment(login, TaskKey(t), q.Text, q.Context, q.Example, opts)
}

// readAsks reads asks.json of task id, by QuestionKey; none is no ask.
func (e *Engine) readAsks(id int64) (map[string]ask, error) {
	return readAsksIn(e.d.Layout.FactoryTaskDir(id))
}

// readAsksIn reads asks.json in the task directory dir (readAsks).
func readAsksIn(dir string) (map[string]ask, error) {
	b, err := os.ReadFile(filepath.Join(dir, asksFile))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]ask{}, nil
	}
	if err != nil {
		return nil, err
	}
	var list []ask
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", asksFile, err)
	}
	out := map[string]ask{}
	for _, a := range list {
		out[QuestionKey(a.Text)] = a
	}
	return out, nil
}

// AskedOfOthers are the open questions of revision among questions, task
// taskID's, that you asked of someone else, by their index: the ones
// needs-factory.json passes over (taskQuestion). It reads asks.json alone,
// whatever the kinds of the questions. With an error it is not known who is
// asked: no question is then known to wait on you.
func AskedOfOthers(l paths.Layout, taskID int64, revision int, questions []registry.Question) (map[int]bool, error) {
	asks, err := readAsksIn(l.FactoryTaskDir(taskID))
	if err != nil {
		return nil, err
	}
	out := map[int]bool{}
	for _, q := range questions {
		if _, asked := asks[QuestionKey(q.Text)]; asked && q.Revision == revision && q.State == registry.QuestionOpen {
			out[q.Index] = true
		}
	}
	return out, nil
}

// writeAsks keeps asks in asks.json of task id, oldest first.
func (e *Engine) writeAsks(id int64, asks map[string]ask) error {
	list := slices.SortedFunc(maps.Values(asks), func(a, b ask) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(QuestionKey(a.Text), QuestionKey(b.Text)))
	})
	b, err := json.MarshalIndent(append([]ask{}, list...), "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(e.d.Layout.FactoryTaskDir(id), asksFile), append(b, '\n'), 0o600)
}

// unrecorded is why answers.md, which is written, has no record.
type unrecorded struct{ error }

// writeAnswers is putAnswers for whoever does not try again: a record that
// fails is a warning, since the answers are stored and written.
func (e *Engine) writeAnswers(ctx context.Context, t registry.Task) error {
	err := e.putAnswers(ctx, t)
	if _, ok := errors.AsType[unrecorded](err); ok {
		e.log.Warn("record an artifact", "task", t.ID, "file", answersFile, "err", err)
		return nil
	}
	return err
}

// putAnswers writes answers.md, every answered question of task t and
// your answer, oldest first, then each open question coding went on the
// recommended answer of (provisionalMarkdown), then the findings of the
// local review whose decline by the writer you accepted (acceptedMarkdown),
// when it does not hold them yet: its time is then the clock's (an amend's
// end fact must be newer), and it is recorded as an artifact. A task you
// answered nothing, coding went on no answer of and you accepted no decline
// of has none.
func (e *Engine) putAnswers(ctx context.Context, t registry.Task) error {
	qs, err := e.reg.Questions(ctx, t.ID)
	if err != nil {
		return err
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	recs, err := readProvisional(dir)
	if err != nil {
		return err
	}
	cites, err := e.citesOf(ctx, qs)
	if err != nil {
		return err
	}
	text := registry.AnswersMarkdownCited(qs, cites)
	if more := provisionalMarkdown(qs, recs) + acceptedMarkdown(dir); more != "" {
		if text == "" {
			text = answersHead
		}
		text += more
	}
	if text == "" {
		return nil
	}
	path := filepath.Join(dir, answersFile)
	if b, err := os.ReadFile(path); err != nil || string(b) != text {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := fsx.WriteFileAtomic(path, []byte(text), 0o600); err != nil {
			return fmt.Errorf("write %s: %w", answersFile, err)
		}
		now := e.now()
		if err := os.Chtimes(path, now, now); err != nil {
			return err
		}
	}
	// Also for a file that holds the text already: a restart may have come before its record.
	sum := sha256.Sum256([]byte(text))
	if err := e.reg.RecordArtifact(ctx, registry.Artifact{TaskID: t.ID, Kind: "answers", Path: answersFile, SHA256: hex.EncodeToString(sum[:])}); err != nil {
		return unrecorded{err}
	}
	return nil
}

// answersMarkdown is answers.md of questions qs (registry.AnswersMarkdown,
// which `magnum eval add` renders a round's answers with too).
func answersMarkdown(qs []registry.Question) string { return registry.AnswersMarkdown(qs) }

// citesOf are the questions the answerer cited for the answers of qs it
// gave from your past answers, by id: answers.md names each by its place.
func (e *Engine) citesOf(ctx context.Context, qs []registry.Question) (map[int64]registry.Question, error) {
	var ids []int64
	for _, q := range qs {
		if q.FromPast() {
			ids = append(ids, q.CiteID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return e.reg.QuestionsByID(ctx, ids)
}
