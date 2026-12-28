package factory

// Intake (spec section 6.1): `magnum factory start` and the new-task screen
// hand the daemon a Jira key or a Jira link with your guidance after it, a
// GitHub PR or Actions run link (later milestones), or a free prompt. The
// daemon reads the ticket itself (the token never enters a pane) and writes
// it to the task's directory as a data file (ticket.md, beside guidance.md
// with your words, or prompt.md with the prompt), picks the kind of task,
// names its branch, and starts the task at once, or queues it while memory
// is full or max_active tasks are at work. One key has one task: a second
// start returns the first. A key Jira cannot read now (it does not answer)
// makes a task that waits for Jira; an unknown key or a missing token file
// makes none. A key or a Jira link elsewhere in a free prompt counts too,
// when Jira knows the key (startFound): the whole text is then the guidance.
// With [linear] on, a key of a Linear tracker, or its issue's link, is read
// from Linear the same way (intake_reader.go), waits included.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/jira"
	"github.com/zhuravel/magnum/internal/textx"
)

// StartInput is what a start's text holds (ParseStart): a Jira key with
// your guidance after it, a GitHub PR link (PR) or an Actions run link
// (Run), with the words after the link as Guidance, or else the whole text
// as a prompt. Found are the keys such a prompt names elsewhere than at its
// start: the distinct keys of its words and of its Jira links, in their
// order, which Jira still has to know to count.
type StartInput struct {
	Key, Guidance, Prompt string
	PR, Run               *Link
	Found                 []string
}

// Link is a GitHub link of a start: its URL as given, the repository
// (owner/name) and the PR's or the run's number.
type Link struct {
	URL, Repo string
	Number    int64
}

// StartPayload is a ReqStart (and the start of the new-task screen): your
// text, the kind of task you chose ("" = the daemon picks it, PickKind),
// the repository ("" = the one the text tells: a GitHub link of a
// [[factory.repo]], a key of the tracker of one, or the only one), and
// where you asked (Surface, for the record of your input; "" = the CLI).
// WordsOnly starts a task from your words only: the whole text is the
// prompt, a key at its start (one Jira does not know) is words, and no key
// of it is read from Jira as the task's ticket or as a key found in the text.
type StartPayload struct {
	Text, Kind, Repo string
	Surface          string `json:",omitempty"`
	WordsOnly        bool   `json:",omitempty"`
	// request is the id of the start request the daemon answers (never in
	// the payload: startRequest sets it), which the task it makes records.
	request int64
}

// PreviewPayload is a ReqPreview: the new-task screen's text and the
// repository you picked ("" = the one the text tells, as a start's), whose
// preview the daemon answers as the JSON of a tui.NewTaskForm.
type PreviewPayload struct {
	Text, Repo string
}

var (
	// ErrKeyRuns is a start for a Jira key that a task holds (it is not
	// done or stopped): the start returns that task and makes none. The
	// error's text names the task, or its PR.
	ErrKeyRuns = errors.New("factory: the key has a task")
	// ErrLater is a start of a later milestone: a PR link (adoption,
	// milestone 2) or a run link (CI tasks, milestone 3).
	ErrLater = errors.New("factory: not in this milestone")
)

// keyRuns is ErrKeyRuns naming the task that holds the key.
type keyRuns struct{ t registry.Task }

func (k keyRuns) Error() string {
	if k.t.PRNumber > 0 {
		return fmt.Sprintf("%s has PR #%d", k.t.JiraKey, k.t.PRNumber)
	}
	return fmt.Sprintf("%s already runs as task %d", k.t.JiraKey, k.t.ID)
}

func (k keyRuns) Is(target error) bool { return target == ErrKeyRuns }

// laterError is ErrLater saying what comes when.
type laterError struct{ what string }

func (l laterError) Error() string        { return l.what }
func (l laterError) Is(target error) bool { return target == ErrLater }

// The waits and the words of intake.
const (
	// waitJira is a task's wait for Jira, jiraWaitWhat what it waits for;
	// waitLinear is a task's wait for Linear (a key of a Linear tracker,
	// read with [linear] on). Each is also its tracker's name in the words of
	// the waits and refusals (keyReader).
	waitJira     = "Jira"
	jiraWaitWhat = "start when Jira answers"
	waitLinear   = "Linear"
	// waitMemory is a queued task's wait for memory.
	waitMemory = "memory"
	// startSurface is where a start without one came from.
	startSurface = "cli"
	// intakeRole raises the question of which Jira issue a prompt is, and
	// marks the input that starts a task.
	intakeRole = registry.RoleIntake
	noIssue    = "no issue"
	// whichIssue is that question's text.
	whichIssue = "Which Jira issue is this?"
	// The question of a Linear-tracked repository's prompt, whichLinear: its
	// text is whichLinearHead, the tracker's key prefix ("ABC-") and
	// whichLinearTail.
	whichLinearHead = "Which Linear issue is this ("
	whichLinearTail = "\u2026)?"
)

// whichLinear is the text of intake's question which Linear issue a prompt
// of a Linear-tracked repository is, for the tracker whose keys start with
// prefix: "Which Linear issue is this (ABC-…)?".
func whichLinear(prefix string) string { return whichLinearHead + prefix + whichLinearTail }

// isWhichIssue reports whether q is intake's question which issue a prompt
// is: the Jira question, or the Linear one of any prefix. Your answer to it
// that names a key links the task to it (namedIssue), and the gate's amend
// leaves it out.
func isWhichIssue(q registry.Question) bool {
	return q.RaisedBy == intakeRole && (q.Text == whichIssue ||
		(strings.HasPrefix(q.Text, whichLinearHead) && strings.HasSuffix(q.Text, whichLinearTail)))
}

// The tries of a key while Jira does not answer: after 1, 2, 4, 8 and 16
// minutes, then every 30, and after 6 hours the task needs you.
const (
	jiraFirstTry = time.Minute
	jiraTryMax   = 30 * time.Minute
	jiraGiveUp   = 6 * time.Hour
	// jiraTryShifts caps the doubling: 1m<<5 is past jiraTryMax.
	jiraTryShifts = 5
	// jiraTriesPerTick bounds the tries of Jira one tick makes for the
	// tasks that wait for it (jiraTryOf): a restart makes every one due at
	// once, and each read may take curl's whole time on the loop.
	jiraTriesPerTick = 3
)

// jiraBackoff is the wait after failed tries of Jira (the start's own
// read is try 0): 1, 2, 4, 8, 16, then 30 minutes after a start; a linked
// key's read, whose first try is its stage's, waits 2, 4, 8, 16, then 30.
func jiraBackoff(tries int) time.Duration {
	return min(jiraFirstTry<<min(max(tries, 0), jiraTryShifts), jiraTryMax)
}

// jiraTry is when a task that waits for Jira tries it next, how many tries
// failed since the daemon started, and whether its kind is intake's own
// pick (from your words; Jira's answer refines it) rather than yours; the
// loop's own. After a restart a task tries at once, then backs off from 1
// minute again, and keeps the kind it has; the 6 hours count from the start
// of the wait (the task's creation, or the answer that linked its key)
// whatever the restarts.
type jiraTry struct {
	tries  int
	next   time.Time
	picked bool
}

// The bounds of the work of a start off the loop: the overlap line's three
// reads, and a prompt's search of Jira.
const (
	overlapBound = 2 * time.Minute
	searchBound  = jira.MaxTime + 10*time.Second
)

// The bounds of what intake writes and reads.
const (
	// maxSlug is the most characters of a branch's slug (the words after
	// your login and the key).
	maxSlug = 40
	// maxTitle is the most runes of a prompt task's title.
	maxTitle = 72
	// issueSearch is how many issues the search of a prompt reads, and
	// issueOptions how many of the best matches the question offers.
	issueSearch  = 20
	issueOptions = 3
	// maxExcerpt is the most runes of a ticket's description the preview
	// shows.
	maxExcerpt = 200
)

// start makes a task of p (ReqStart, the screen's start). A key a task
// holds returns that task with ErrKeyRuns and makes none; a PR or run link
// is ErrLater; an unknown kind or repository, an unknown key, a missing
// token file or another refusal of Jira's makes no task and says why.
// While Jira does not answer, the task waits for it (retryJira). Each start
// records your text as an input (task_text, or the guidance after a key)
// and writes the task's data files: ticket.md (Ticket.Markdown) and
// guidance.md for a key, prompt.md for a prompt, each an artifact. A prompt
// that names keys elsewhere (in.Found) is read from Jira (startFound),
// unless [jira] is off, when they are words. The repository is the one p
// names, else the one the text tells (startRepo); a key whose tracker is
// not Jira's for that repository is never read from Jira (otherTrackers,
// readStart, startOther), and one of a Linear tracker is read from Linear
// with [linear] on (readsLinear, startKey with Linear's reader), the words
// after it guidance, none needed.
func (e *Engine) start(ctx context.Context, p StartPayload) (registry.Task, error) {
	t, _, err := e.startNoted(ctx, p)
	return t, err
}

// startNoted is start, with the note of a found key Jira refused for a cause
// of its own ("" when none): the CLI has no preview, so the answer to the
// start carries it.
func (e *Engine) startNoted(ctx context.Context, p StartPayload) (registry.Task, string, error) {
	text := strings.TrimSpace(p.Text)
	if text == "" {
		return registry.Task{}, "", errors.New("nothing to start: give a Jira key, a link or the task in your words")
	}
	repo, _, err := e.startRepo(p.Repo, text)
	if err != nil {
		return registry.Task{}, "", err
	}
	in, tracker, other := e.readStart(text, repo.Repo)
	if p.WordsOnly { // your words, whole: no key of them is read as the ticket or found
		in, other = StartInput{Prompt: text}, false
	}
	linear := e.readsLinear(other, tracker) // a key of a Linear tracker, read from Linear: its words are guidance
	switch {
	case in.PR != nil:
		return registry.Task{}, "", laterError{"a PR link: adoption comes in milestone 2"}
	case in.Run != nil:
		return registry.Task{}, "", laterError{"an Actions run link: CI tasks come in milestone 3"}
	case other && !linear && in.Guidance == "":
		return registry.Task{}, "", otherAlone(in.Key, tracker)
	}
	if p.Kind != "" && !hasKind(e.cfg.Factory, p.Kind) {
		return registry.Task{}, "", fmt.Errorf("no kind of task %q: one of %s", p.Kind, strings.Join(slices.Sorted(maps.Keys(e.cfg.Factory.Kinds)), ", "))
	}
	if e.d.Jira == nil { // nothing reads a key of the words: they are words
		in.Found = nil
	}
	var held []string // the notes of the found keys a task holds: words of the text
	if in.Key != "" {
		if t, err := e.reg.TaskByKey(ctx, in.Key); err == nil {
			return t, "", keyRuns{t}
		} else if !errors.Is(err, registry.ErrNotFound) {
			return registry.Task{}, "", err
		}
	} else if in.Found, held, err = e.freeFound(ctx, in.Found); err != nil {
		return registry.Task{}, "", err
	}
	login, err := e.operatorLogin(repo.Repo)
	if err != nil {
		return registry.Task{}, "", err
	}
	var t registry.Task
	var note string
	switch {
	case linear:
		t, err = e.startKey(ctx, p, repo, login, in, e.linearKeys(repo.Repo))
	case other:
		t, err = e.startOther(ctx, p, repo, login, in, text)
	case in.Key != "":
		t, err = e.startKey(ctx, p, repo, login, in, e.jiraKeys())
	case len(in.Found) > 0:
		t, note, err = e.startFound(ctx, p, repo, login, in)
	default:
		t, err = e.startPrompt(ctx, p, repo, login, in, nil)
	}
	if t.ID > 0 {
		for _, h := range held {
			e.event(ctx, t.ID, "intake", registry.PhaseInfo, h)
		}
	}
	return t, strings.Join(slices.DeleteFunc(append(held, note), func(s string) bool { return s == "" }), ". "), err
}

// freeFound splits the keys found in a text (StartInput.Found) into those
// no task holds, which a start reads from Jira, and the notes of those a
// task holds ("PR-12345 already runs as task 7; it stays a word of your
// text"): a word of the text naming work that runs is no reason to refuse
// the start, which goes on from the words. Only a key at the start that a
// task holds refuses a start (keyRuns).
func (e *Engine) freeFound(ctx context.Context, found []string) (free, held []string, err error) {
	for _, k := range found {
		t, err := e.reg.TaskByKey(ctx, k)
		switch {
		case errors.Is(err, registry.ErrNotFound):
			free = append(free, k)
		case err != nil:
			return nil, nil, err
		default:
			held = append(held, keyRuns{t}.Error()+"; "+refusedBeside)
		}
	}
	return free, held, nil
}

// startRepo is the repository of a start of text, and why (the new task
// form's words): the [[factory.repo]] named (your pick, which always wins),
// else the one the text tells (inferRepo), the only one included. A text that
// tells none of several is whichRepo.
func (e *Engine) startRepo(name, text string) (config.FactoryRepo, string, error) {
	var names []string
	for _, r := range e.cfg.Factory.Repos {
		names = append(names, r.Repo)
	}
	switch {
	case name != "":
		if r, ok := e.cfg.FactoryRepo(name); ok {
			return r, repoYourPick, nil
		}
		if len(names) == 0 {
			return config.FactoryRepo{}, "", fmt.Errorf("no [[factory.repo]] is %s: the config declares none", name)
		}
		return config.FactoryRepo{}, "", fmt.Errorf("no [[factory.repo]] is %s: one of %s", name, strings.Join(names, ", "))
	case len(names) == 0:
		return config.FactoryRepo{}, "", errors.New("no [[factory.repo]] is configured: the factory has no repository to work in")
	}
	if r, why, ok := inferRepo(e.cfg, text); ok {
		return r, why, nil
	}
	return config.FactoryRepo{}, "", whichRepo{names}
}

// trackers are what tells a Jira link of repo (ParseStart): the [jira]
// site and the repository's tracker templates on it.
func (e *Engine) trackers(repo string) string {
	j := e.cfg.Jira
	if !j.On() {
		return ""
	}
	out := []string{strings.TrimRight(j.URL, "/")}
	for _, t := range e.cfg.TrackersFor(repo) {
		if j.Names(t.URL) {
			out = append(out, t.URL)
		}
	}
	return strings.Join(out, " ")
}

// operatorLogin is your GitHub login, which starts a task's branch: the
// operator identity of the repository's watch (config.OperatorLogin).
func (e *Engine) operatorLogin(repo string) (string, error) {
	var w config.Watch
	if p := e.cfg.WatchFor(repo); p != nil {
		w = *p
	}
	if l := e.cfg.OperatorLogin(w); l != "" {
		return l, nil
	}
	return "", errors.New(`no [[identity]] of kind "gh" names your GitHub login: a task's branch starts with it`)
}

// branchFor is the branch of a task of repo: <login>-<KEY>-<slug> for a
// key, <login>-<slug> for a prompt, with the slug of the Jira summary or
// the prompt (a key alone without words). A name another task than self
// has (as its branch or the branch its PR is pushed to), or a branch the
// repository's main clone has (local or origin's: yours, made without the
// factory), gets -2, -3, ...: a claim would check that branch out, and its
// push would meet it.
func (e *Engine) branchFor(ctx context.Context, self int64, repo, login, key, words string) (string, error) {
	parts := []string{login}
	if key != "" {
		parts = append(parts, key)
	}
	if s := slug(words); s != "" {
		parts = append(parts, s)
	} else if key == "" {
		parts = append(parts, "task")
	}
	name := strings.Join(parts, "-")
	tasks, err := e.reg.Tasks(ctx)
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, t := range tasks {
		if t.ID != self {
			taken[t.Branch], taken[t.RemoteBranch] = true, true
		}
	}
	for n, b := 2, name; ; n++ {
		if !taken[b] && !e.branchExists(ctx, repo, b) {
			return b, nil
		}
		b = fmt.Sprintf("%s-%d", name, n)
	}
}

// branchExists reports whether the main clone of repo has branch b, its
// own or origin's; false without git, and when git cannot tell (a claim's
// switch reports a clash then).
func (e *Engine) branchExists(ctx context.Context, repo, b string) bool {
	r, ok := e.cfg.FactoryRepo(repo)
	if !ok || e.d.Git == nil || r.MainClone == "" {
		return false
	}
	for _, ref := range []string{"refs/heads/" + b, "refs/remotes/origin/" + b} {
		if _, err := e.d.Git.RevParse(ctx, r.MainClone, ref); err == nil {
			return true
		}
	}
	return false
}

// jiraDown reports whether err is Jira not answering, which a task waits
// out, not a refusal: no answer in time (curl exit 28), curl that ran and
// did not reach Jira (DNS, the connection, TLS: exit 6, 7, 35 and the
// others), an HTTP 5xx, or a 429 (Jira asks to wait), as a key found in a
// text waits them out (foundSilent). A curl that did not run is no silence.
func jiraDown(err error) bool {
	je, ok := errors.AsType[*jira.Error](err)
	if !ok {
		return false
	}
	switch je.Class {
	case jira.ClassTimeout:
		return true
	case jira.ClassUnreachable:
		return je.Code > 0
	case jira.ClassStatus:
		return je.Code >= 500 || je.Code == http.StatusTooManyRequests
	}
	return false
}

// unknownKey reports whether err says the tracker does not know the key.
func unknownKey(err error) bool {
	je, ok := errors.AsType[*jira.Error](err)
	return ok && je.Class == jira.ClassNotFound
}

// startKey starts a task of a key no task holds, read by r: Jira's, or
// Linear's for a key of a Linear tracker with [linear] on.
func (e *Engine) startKey(ctx context.Context, p StartPayload, repo config.FactoryRepo, login string, in StartInput, r keyReader) (registry.Task, error) {
	if r.read == nil {
		set := "set [jira] url, user and token_file"
		if r.name == waitLinear {
			set = "set [linear] token_file"
		}
		return registry.Task{}, fmt.Errorf("%s, so the factory cannot read %s: %s, or start from your words", r.off, in.Key, set)
	}
	tk, err := r.read(ctx, in.Key)
	switch {
	case err != nil && ctx.Err() != nil:
		return registry.Task{}, ctx.Err()
	case err != nil && jiraDown(err):
		return e.startWaiting(ctx, p, repo, login, in, err, r)
	case err != nil:
		return registry.Task{}, keyCause(r, in.Key, err)
	}
	return e.startTicketed(ctx, p, repo, login, in, tk, false)
}

// startTicketed starts the task of key in.Key, whose ticket tk Jira gave
// (found: the key came from the middle of the text, and in.Guidance is the
// whole text).
func (e *Engine) startTicketed(ctx context.Context, p StartPayload, repo config.FactoryRepo, login string, in StartInput,
	tk jira.Ticket, found bool) (registry.Task, error) {
	if tk.Key != in.Key { // the issue moved to another project: its key now
		if t, err := e.reg.TaskByKey(ctx, tk.Key); err == nil {
			return t, keyRuns{t}
		}
	}
	kind, why := p.Kind, "you chose it"
	if kind == "" {
		kind, why = PickKind(e.cfg.Factory, &tk, in.Guidance)
	}
	branch, err := e.branchFor(ctx, 0, repo.Repo, login, tk.Key, tk.Summary)
	if err != nil {
		return registry.Task{}, err
	}
	state, who, what, err := e.startState(ctx)
	if err != nil {
		return registry.Task{}, err
	}
	t, err := e.reg.CreateTask(ctx, registry.Task{RequestID: p.request, JiraKey: tk.Key, Guidance: in.Guidance, Kind: kind, Repo: repo.Repo,
		Title: cmp.Or(tk.Summary, tk.Key), State: state, Branch: branch, WaitsWho: who, WaitsWhat: what})
	if err != nil {
		return e.heldBy(ctx, tk.Key, err)
	}
	e.recordStart(ctx, t, p, in)
	if err := e.writeTicket(ctx, t, tk); err != nil {
		return t, err
	}
	e.event(ctx, t.ID, "intake", registry.PhaseOK, fmt.Sprintf("%s: %s, %s (%s), on %s", startVerb(t), tk.Key, kind, why, branch))
	if found {
		e.noteFound(ctx, t.ID, tk.Key)
	}
	e.noteOverlap(ctx, t)
	return t, nil
}

// heldBy maps a CreateTask error: another start made a task of the key
// meanwhile (ErrActiveKey), which the start returns.
func (e *Engine) heldBy(ctx context.Context, key string, err error) (registry.Task, error) {
	if _, ok := errors.AsType[registry.ErrActiveKey](err); ok {
		if t, terr := e.reg.TaskByKey(ctx, key); terr == nil {
			return t, keyRuns{t}
		}
	}
	return registry.Task{}, err
}

// startWaiting makes the task of a key its tracker (r: Jira, or Linear) does
// not answer for: waiting for that tracker (retryJira tries it), with your
// guidance, a kind from the start (yours, else the one your words pick,
// PickKind without a ticket) and a branch named by the key (<login>-<KEY>),
// so a task you take over and let go on has both; the title and ticket.md
// come when the tracker answers, a picked kind follows its ticket, and the
// summary's words join the branch's name.
func (e *Engine) startWaiting(ctx context.Context, p StartPayload, repo config.FactoryRepo, login string, in StartInput,
	cause error, r keyReader) (registry.Task, error) {
	kind := p.Kind
	if kind == "" {
		kind, _ = PickKind(e.cfg.Factory, nil, in.Guidance)
	}
	branch, err := e.branchFor(ctx, 0, repo.Repo, login, in.Key, "")
	if err != nil {
		return registry.Task{}, err
	}
	t, err := e.reg.CreateTask(ctx, registry.Task{RequestID: p.request, JiraKey: in.Key, Guidance: in.Guidance, Kind: kind, Repo: repo.Repo,
		Title: in.Key, State: registry.TaskWaiting, Branch: branch, WaitsWho: r.name, WaitsWhat: "start when " + r.name + " answers"})
	if err != nil {
		return e.heldBy(ctx, in.Key, err)
	}
	next := e.now().Add(jiraBackoff(0))
	e.jiraTries[t.ID] = &jiraTry{next: next, picked: p.Kind == ""}
	e.recordStart(ctx, t, p, in)
	e.event(ctx, t.ID, "intake", registry.PhaseFail, fmt.Sprintf("%s waits for %s (%v) and tries again at %s",
		in.Key, r.name, cause, next.Local().Format("15:04")))
	return t, nil
}

// tryOf is task t's next try of r's tracker, a wait that began at since (a
// restart: at once), and whether it is due: its time came, or the time to
// give up did (since + jiraGiveUp), which takes one more try, and the tick
// has a try of that tracker left (r.left): a restart makes every waiting
// task due at once, so the tries go a few a tick, oldest task first, and
// each one that fails backs off from its own tick, which keeps them apart.
func (e *Engine) tryOf(t registry.Task, since time.Time, r keyReader) (*jiraTry, bool) {
	now := e.now()
	w := e.jiraTries[t.ID]
	if w == nil {
		w = &jiraTry{next: now}
		e.jiraTries[t.ID] = w
	}
	if now.Before(w.next) && now.Before(since.Add(jiraGiveUp)) || *r.left <= 0 {
		return w, false
	}
	*r.left--
	return w, true
}

// didNotAnswer records try w of r's tracker for task t that it did not
// answer (err), in a wait that began at since: the next try comes after the
// backoff (jiraBackoff), never after the time to give up (since +
// jiraGiveUp); once that time came, the task needs you, "Jira did not answer
// for 6h" ("Linear did not answer …"). The tick tries that tracker no more;
// the other's tries go on.
func (e *Engine) didNotAnswer(ctx context.Context, t registry.Task, w *jiraTry, since time.Time, err error, r keyReader) {
	now, giveUp := e.now(), since.Add(jiraGiveUp)
	w.tries++
	*r.left = 0 // the other tasks that wait for this tracker would wait for one that does not answer too
	if !now.Before(giveUp) {
		delete(e.jiraTries, t.ID)
		e.toOperator(ctx, t, r.name+" did not answer for "+shortAge(jiraGiveUp), becauseTrackerSilent)
		return
	}
	w.next = now.Add(jiraBackoff(w.tries))
	if w.next.After(giveUp) {
		w.next = giveUp
	}
	e.event(ctx, t.ID, "intake", registry.PhaseInfo, fmt.Sprintf("%s: try %d failed (%v); tries again at %s",
		r.name, w.tries, err, w.next.Local().Format("15:04")))
}

// retryJira tries the tracker of a waiting task's key again (readerFor: Jira, or
// Linear), when its next try is due (jiraBackoff after each failed try).
// The tracker's answer gives the task its ticket and starts it
// (startTicket); one more outage moves the next try; 6 hours after the start
// the task needs you; a refusal (an unknown key, a token file gone) sends the
// task to you with the cause; the tracker's table switched off sends it to
// you too, and so does a key of a tracker the factory reads no more. A wait
// for a tracker costs the task nothing. A task that holds no
// key waits for the keys of its words, Jira's (retryFound).
func (e *Engine) retryJira(ctx context.Context, t registry.Task) error {
	r, ok := e.readerFor(t)
	if !ok { // its key's tracker is none the factory reads now (the config changed)
		delete(e.jiraTries, t.ID)
		e.toOperator(ctx, t, "the factory reads no "+t.JiraKey+" issue now: its tracker is neither Jira's nor Linear's", becauseTrackerGone)
		return nil
	}
	w, due := e.tryOf(t, t.Created, r)
	if !due {
		return nil
	}
	if r.read == nil {
		delete(e.jiraTries, t.ID)
		if t.JiraKey == "" { // the keys of its words are words, as at a start
			e.event(ctx, t.ID, "intake", registry.PhaseInfo, "[jira] is off; "+goesOnNote)
			return e.goOnFromWords(ctx, t, nil, "[jira] is off")
		}
		e.toOperator(ctx, t, r.off+", so the factory cannot read "+t.JiraKey, becauseTrackerOff)
		return nil
	}
	if t.JiraKey == "" {
		return e.retryFound(ctx, t, w)
	}
	tk, err := r.read(ctx, t.JiraKey)
	switch {
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case err != nil && jiraDown(err):
		e.didNotAnswer(ctx, t, w, t.Created, err, r)
		return nil
	case err != nil:
		delete(e.jiraTries, t.ID)
		e.toOperator(ctx, t, keyCause(r, t.JiraKey, err).Error(), becauseTrackerRefused)
		return nil
	}
	delete(e.jiraTries, t.ID)
	return e.startTicket(ctx, t, tk, w.picked, r)
}

// startTicket starts a task that waited for r's tracker with the ticket it
// gave: its title, its kind (picked again with the ticket when intake picked
// it and no stage has started), its branch (named again with the summary's
// words while no stage has started and the branch does not exist yet: a
// claim never loses the branch it made) and ticket.md, then queued or
// active as a start's gate says.
func (e *Engine) startTicket(ctx context.Context, t registry.Task, tk jira.Ticket, picked bool, r keyReader) error {
	login, err := e.operatorLogin(t.Repo)
	if err != nil {
		e.toOperator(ctx, t, err.Error(), becauseNoLogin)
		return nil
	}
	kind, why := t.Kind, "kept from the start"
	if kind == "" || (picked && t.Stage == "") {
		kind, why = PickKind(e.cfg.Factory, &tk, t.Guidance)
	}
	branch := t.Branch
	if branch == "" || (t.Stage == "" && !e.branchExists(ctx, t.Repo, branch)) {
		if branch, err = e.branchFor(ctx, t.ID, t.Repo, login, t.JiraKey, tk.Summary); err != nil {
			return err
		}
	}
	if wrote := e.writeTicket(ctx, t, tk) == nil; !wrote {
		return nil // writeData sent the task to you with the cause
	}
	state, who, what, err := e.startState(ctx)
	if err != nil {
		return err
	}
	if err := e.reg.TransitionTask(ctx, t.ID, []string{registry.TaskWaiting}, state, func(u *registry.TaskUpdate) {
		u.Set("title", cmp.Or(tk.Summary, t.JiraKey))
		u.Set("kind", kind)
		u.Set("branch", branch)
		u.Set("waits_who", who)
		u.Set("waits_what", what)
		u.Because(r.name + " answered")
	}); err != nil {
		return err
	}
	t.State, t.Kind, t.Branch = state, kind, branch
	e.event(ctx, t.ID, "intake", registry.PhaseOK, fmt.Sprintf("%s answered: %s %s, %s (%s), on %s", r.name, startVerb(t), t.JiraKey, kind, why, branch))
	e.noteOverlap(ctx, t)
	return nil
}

// startVerb says whether a new task started or was queued.
func startVerb(t registry.Task) string {
	if t.State == registry.TaskQueued {
		return "queued"
	}
	return "started"
}

// startPrompt starts a task of a free prompt: prompt.md, and the question
// which Jira issue it is: the keys of its words that Jira knows when it
// knows several (known; storeFoundIssues), else the title search of any
// prompt (askWhichIssue).
func (e *Engine) startPrompt(ctx context.Context, p StartPayload, repo config.FactoryRepo, login string, in StartInput,
	known []jira.Ticket) (registry.Task, error) {
	kind, why := p.Kind, "you chose it"
	if kind == "" {
		kind, why = PickKind(e.cfg.Factory, nil, in.Prompt)
	}
	branch, err := e.branchFor(ctx, 0, repo.Repo, login, "", in.Prompt)
	if err != nil {
		return registry.Task{}, err
	}
	state, who, what, err := e.startState(ctx)
	if err != nil {
		return registry.Task{}, err
	}
	t, err := e.reg.CreateTask(ctx, registry.Task{RequestID: p.request, Prompt: in.Prompt, Kind: kind, Repo: repo.Repo, Title: promptTitle(in.Prompt),
		State: state, Branch: branch, WaitsWho: who, WaitsWhat: what})
	if err != nil {
		return registry.Task{}, err
	}
	e.recordStart(ctx, t, p, in)
	if err := e.writeData(ctx, t, "ticket", "prompt.md", []byte(in.Prompt+"\n")); err != nil {
		return t, err
	}
	if len(known) > 1 {
		e.storeFoundIssues(ctx, t, known)
	} else {
		e.askWhichIssue(ctx, t, in.Prompt)
	}
	e.event(ctx, t.ID, "intake", registry.PhaseOK, fmt.Sprintf("%s from your words: %s (%s), on %s", startVerb(t), kind, why, branch))
	return t, nil
}

// recordStart records your text of a start as an input: the guidance after
// a key, or the start's text (a key alone, a prompt), scrubbed (a long
// paste is dropped, with the reason), and writes guidance.md. The input
// carries the intake role, the mark of the message that starts the task: the
// stats count it as typed and never as a step start.
func (e *Engine) recordStart(ctx context.Context, t registry.Task, p StartPayload, in StartInput) {
	kind, text := registry.InputTaskText, strings.TrimSpace(p.Text)
	if in.Key != "" && in.Guidance != "" {
		kind, text = registry.InputGuidance, in.Guidance
	}
	input := withWords(registry.Input{TaskID: t.ID, Kind: kind, Surface: cmp.Or(p.Surface, startSurface), Role: intakeRole}, text)
	if _, err := e.recordInput(ctx, input); err != nil {
		e.log.Warn("record a start's input", "task", t.ID, "err", err)
	}
	if in.Guidance != "" {
		if err := e.writeData(ctx, t, "guidance", "guidance.md", []byte(in.Guidance+"\n")); err != nil {
			e.log.Warn("write guidance.md", "task", t.ID, "err", err)
		}
	}
}

// restoreData writes again, from task t's row, a data file of its start
// that is missing (one whose write failed sent the task to you, and your
// retry let it go on): prompt.md from its text, guidance.md from its
// guidance, so its first stage's agents never start without them. It
// reports whether every file is there; a write that fails again sends the
// task to you (writeData).
func (e *Engine) restoreData(ctx context.Context, t registry.Task) bool {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	for _, f := range []struct{ kind, name, text string }{{"ticket", "prompt.md", t.Prompt}, {"guidance", "guidance.md", t.Guidance}} {
		if strings.TrimSpace(f.text) == "" || fsx.Exists(filepath.Join(dir, f.name)) {
			continue
		}
		if err := e.writeData(ctx, t, f.kind, f.name, []byte(f.text+"\n")); err != nil {
			return false
		}
		e.event(ctx, t.ID, "intake", registry.PhaseInfo, "wrote "+f.name+" again from the task before its first stage")
	}
	return true
}

// writeTicket writes ticket.md, the ticket as the agents read it, and
// beside it the ticket's reporter (reporterFile), whom the question card
// offers to ask; a ticket without one removes it. ticket.md never has it. A
// Linear issue's creator is not kept: the card's ask is a Jira comment you
// post ("Ask <reporter> in Jira"), and asking in Linear is not the
// factory's (it reads the issue only).
func (e *Engine) writeTicket(ctx context.Context, t registry.Task, tk jira.Ticket) error {
	if err := e.writeData(ctx, t, "ticket", ticketFile, tk.Markdown()); err != nil {
		return err
	}
	if e.linearKey(t.Repo, cmp.Or(t.JiraKey, tk.Key)) {
		tk.Reporter = ""
	}
	path := filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), reporterFile)
	var err error
	if name := cleanReporter(tk.Reporter); name != "" {
		err = fsx.WriteFileAtomic(path, []byte(name+"\n"), 0o600)
	} else if err = os.Remove(path); errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil { // the card then offers no ask of the reporter; the ticket stands
		e.log.Warn("keep the ticket's reporter", "task", t.ID, "err", err)
	}
	return nil
}

// reporterFile keeps the display name of the reporter of a task's ticket,
// one line, in the task's directory.
const reporterFile = "ticket-reporter.txt"

// maxReporter bounds a reporter's name, in bytes, as Jira's client cuts it.
const maxReporter = jira.MaxReporter

// readReporter is the reporter of the ticket of the task directory dir, on
// one line and bounded ("" for none).
func readReporter(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, reporterFile))
	if err != nil {
		return ""
	}
	return cleanReporter(string(b))
}

// cleanReporter is a reporter's name as the screen and a drafted comment
// take it: Jira's data, so its control characters are spaces, it is
// trimmed, and it is cut at maxReporter bytes on a character.
func cleanReporter(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
	if len(s) > maxReporter {
		n := maxReporter
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = strings.TrimSpace(s[:n])
	}
	return s
}

// writeData writes a data file of the task's directory (0600, the directory
// 0700) and records it as an artifact of kind. A write that fails sends
// the task to you, queued or at work: its agents would work without it.
func (e *Engine) writeData(ctx context.Context, t registry.Task, kind, name string, data []byte) error {
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	err := os.MkdirAll(dir, 0o700)
	if err == nil {
		err = fsx.WriteFileAtomic(filepath.Join(dir, name), data, 0o600)
	}
	if err != nil {
		err = fmt.Errorf("task %d: write %s: %w", t.ID, name, err)
		e.event(ctx, t.ID, "intake", registry.PhaseFail, err.Error())
		what := "the factory could not write " + name
		if terr := e.reg.TransitionTask(ctx, t.ID, []string{registry.TaskQueued, registry.TaskActive, registry.TaskWaiting},
			registry.TaskNeedsYou, func(u *registry.TaskUpdate) { toYou(u, what, becauseDataFile) }); terr != nil {
			e.log.Warn("move a task whose data file failed to NEEDS YOU", "task", t.ID, "err", terr)
		} else {
			e.alert(ctx, t.ID, TaskKey(t)+": you: "+what)
		}
		return err
	}
	sum := sha256.Sum256(data)
	if err := e.reg.RecordArtifact(ctx, registry.Artifact{TaskID: t.ID, Kind: kind, Path: name, SHA256: hex.EncodeToString(sum[:])}); err != nil {
		e.log.Warn("record an artifact", "task", t.ID, "file", name, "err", err)
	}
	return nil
}

// scrubbed is text as the registry keeps your words (runtime.Scrub).
func scrubbed(text string) string {
	clean, _ := runtime.Scrub(text)
	return clean
}

// noteOverlap reads the overlap line of a key's start (Overlap, without
// files: the report names them later) off the loop, after the task exists,
// within overlapBound, and records it as an advisory event: it never delays
// the start's answer. A read that failed is logged and recorded, and stops
// nothing. What the read returned is written whatever the drain does
// meanwhile (context.WithoutCancel), and the drain waits for it.
func (e *Engine) noteOverlap(_ context.Context, t registry.Task) {
	e.goBackground("the overlap line", func(ctx context.Context) {
		rctx, cancel := context.WithTimeout(ctx, overlapBound)
		defer cancel()
		line, err := e.Overlap(rctx, t, nil)
		ctx = context.WithoutCancel(ctx) // the read returned: its result is written, a drain or not
		if line != "" {
			e.event(ctx, t.ID, "overlap", registry.PhaseInfo, line)
		}
		if err != nil {
			e.log.Info("the overlap line read only part", "task", t.ID, "err", err)
			e.event(ctx, t.ID, "overlap", registry.PhaseFail, "read only part: "+err.Error())
		}
	})
}

// askWhichIssue asks, as the first question of a free prompt's task, which
// issue it is. In a Linear-tracked repository (linearTracker) that is the
// plain question askWhichLinear asks. Otherwise it is which Jira issue it
// is: the issueOptions best title matches of a search on the prompt's first
// words, and "no issue". The best match (the most of the prompt's search
// words, in their own forms, in its title) is recommended, an open issue
// before a finished one; with no open match, or a search that failed,
// "no issue" is. The question is revision 1 of the
// task's questions; the gate's first batch keeps it. The search runs off
// the loop, within searchBound: the start answers first, and the question
// is stored whatever a drain does once the search returned (it is the
// prompt's first question: nothing asks it again). Without Jira, or in a
// repository that is not Jira's (jiraRepo) and not Linear's, nothing is asked: the task starts from your words.
func (e *Engine) askWhichIssue(ctx context.Context, t registry.Task, prompt string) {
	if tracker, ok := e.linearTracker(t.Repo); ok {
		e.askWhichLinear(ctx, t, prompt, tracker)
		return
	}
	if e.d.Jira == nil || !e.jiraRepo(t.Repo) {
		return
	}
	e.goBackground("the question which Jira issue a prompt is", func(ctx context.Context) {
		sctx, cancel := context.WithTimeout(ctx, searchBound)
		defer cancel()
		hits, err := e.d.Jira.Search(sctx, prompt, issueSearch)
		e.storeWhichIssue(context.WithoutCancel(ctx), t, prompt, hits, err)
	})
}

// askWhichLinear asks which Linear issue task t's prompt is, as its first
// question (whichLinear, with the key prefix of tracker): a plain question,
// since the factory searches no Linear, so "no issue" is its only option,
// recommended, and a key or an issue's link is typed. It needs no Jira and
// no search, so it is stored at once, whatever a drain does (nothing asks it
// again). The key you name becomes the task's key (the registry's Jira key
// column holds any tracker's key), which the PR's title and branch carry;
// with [linear] on, its issue is read into ticket.md too (linkedTicket).
func (e *Engine) askWhichLinear(ctx context.Context, t registry.Task, prompt string, tracker config.Tracker) {
	why, reads := "You started this task from your words. A Linear issue gives its PR the key", "the factory reads no Linear and searches none"
	if e.d.Linear != nil {
		why, reads = "You started this task from your words. A Linear issue gives its agents the issue and its PR the key",
			"the factory reads the issue you name from Linear and searches none"
	}
	q := whichIssueQuestion(prompt, why+"; type its key or link, or answer "+noIssue+".",
		"the repository's tracker is "+trackerName(tracker)+" (keys "+tracker.Prefix+"\u2026); "+reads)
	q.Text = whichLinear(tracker.Prefix)
	q.Options = []registry.Option{{Label: noIssue, Means: "the PR's title carries no issue key"}}
	q.Recommended, q.Why = 0, "the factory cannot look a Linear issue up: name it yourself if there is one"
	e.putWhichIssue(context.WithoutCancel(ctx), t, q)
}

// storeWhichIssue stores the question which Jira issue task t's prompt is,
// of the search's hits (or its error), as the task's next revision.
func (e *Engine) storeWhichIssue(ctx context.Context, t registry.Task, prompt string, hits []jira.Ticket, err error) {
	words := jira.SearchWords(prompt)
	type match struct {
		tk     jira.Ticket
		shared []string
	}
	var ms []match
	for _, tk := range hits {
		ms = append(ms, match{tk, sharedWords(words, tk.Summary)})
	}
	slices.SortStableFunc(ms, func(a, b match) int {
		if a.tk.Done != b.tk.Done { // an open issue first: a finished one is rarely the work of a new task
			if a.tk.Done {
				return 1
			}
			return -1
		}
		return len(b.shared) - len(a.shared)
	})
	ms = ms[:min(len(ms), issueOptions)]
	q := whichIssueQuestion(prompt,
		"You started this task from your words. A Jira issue gives its agents the ticket and its PR the key.",
		"a Jira search of the titles for: "+strings.Join(words, " "))
	for _, m := range ms {
		q.Options = append(q.Options, issueOption(m.tk))
	}
	q.Options = append(q.Options, registry.Option{Label: noIssue, Means: "the agents work from your words only"})
	q.Recommended = len(q.Options) - 1
	switch {
	case err != nil:
		q.Why = "the search of Jira failed (" + err.Error() + "); name the issue in your answer if there is one"
	case len(ms) > 0 && ms[0].tk.Done:
		q.Why = "the issues that the search found are finished"
	case len(ms) > 0 && len(ms[0].shared) > 0:
		q.Recommended = 0
		q.Why = fmt.Sprintf("its title shares %s with your words", quoteAll(ms[0].shared))
	default:
		q.Why = "no title in Jira shares a word with yours"
	}
	e.putWhichIssue(ctx, t, q)
}

// storeFoundIssues stores the question which Jira issue task t's prompt is,
// when its words name several that Jira knows (known, in the order of the
// words): they are its options, the first recommended, and "no issue" the
// last. No search is made.
func (e *Engine) storeFoundIssues(ctx context.Context, t registry.Task, known []jira.Ticket) {
	keys := make([]string, len(known))
	for i, tk := range known {
		keys[i] = tk.Key
	}
	q := whichIssueQuestion(t.Prompt,
		"Your words name more than one Jira issue. The one you pick gives the agents its ticket and its PR the key.",
		"the keys of your words that Jira knows: "+strings.Join(keys, ", "))
	for _, tk := range known {
		q.Options = append(q.Options, issueOption(tk))
	}
	q.Options = append(q.Options, registry.Option{Label: noIssue, Means: "the agents work from your words only"})
	q.Recommended, q.Why = 0, "it comes first in your words"
	e.putWhichIssue(ctx, t, q)
}

// whichIssueQuestion is intake's question which Jira issue a prompt is, with
// no options yet: ctxLine says why it is asked, evidence what it cites.
func whichIssueQuestion(prompt, ctxLine, evidence string) registry.Question {
	return registry.Question{
		Text:     whichIssue,
		Context:  ctxLine,
		Example:  textx.Clip(scrubbed(textx.FirstLine(prompt)), maxTitle),
		RaisedBy: intakeRole,
		Evidence: evidence,
	}
}

// issueOption is the option of an issue: its key and summary, and what
// picking it means.
func issueOption(tk jira.Ticket) registry.Option {
	means := "the task follows " + tk.Key
	if tk.Type != "" || tk.Status != "" {
		means += " (" + strings.Trim(tk.Type+", "+tk.Status, ", ") + ")"
	}
	return registry.Option{Label: strings.TrimSpace(tk.Key + " " + tk.Summary), Means: means}
}

// putWhichIssue stores q as the next revision of task t's questions.
func (e *Engine) putWhichIssue(ctx context.Context, t registry.Task, q registry.Question) {
	cur, err := e.reg.TaskByID(ctx, t.ID)
	if err != nil {
		e.log.Warn("ask which issue a prompt is", "task", t.ID, "err", err)
		return
	}
	if err := e.reg.ReplaceQuestions(ctx, t.ID, cur.QuestionRev+1, []registry.Question{withKind(q, registry.QuestionIntake)}); err != nil {
		e.log.Warn("ask which issue a prompt is", "task", t.ID, "err", err)
	}
}
