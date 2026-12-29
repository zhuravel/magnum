package evalrun

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// LocalCase is one round of the factory's local review: magnum's full
// review of a change in the task's copy, as a blind dry run, before any PR
// exists (docs/superpowers/specs/2026-11-03-factory-design.md, section 6.5).
// Checkout is the copy, BaseSHA and HeadSHA the change's ends, Branch its
// branch, Title (with the Jira key), Body and TicketMD what the judge reads
// from files instead of GitHub; Body is the factory's own plan, not a
// person's description, and AnswersMD the operator's answers to the
// factory's questions (the task's answers.md, "" when it has none), the only
// statement of intent a person made: they follow the ticket in the ticket
// file under one fixed heading. Watch is the repository's [[watch]], whose
// review roles round 1 runs, Roles the roles of this round and Round its
// number, from 1. TaskID is the task whose change it is and Repo its
// repository (owner/name): the round's synthetic PR number (LocalNumber) and
// its scratch directory (LocalRoot) come from them. Base is the base branch
// ("" = master), Env the round's environment (engine.LocalRound.Env): the
// factory gives the copy's, the one its agents get in it; the replay of a
// local case (RunCase) the per-PR worktree env of the synthetic number,
// never a copy's. The factory's LocalReviewer takes it.
// A replay of the round as an eval case (RunCase of a local case) sets
// ScratchRoot, where the round's scratch directory goes instead of the
// task's directory (LocalRoot), and NoNotes, which withholds the repository
// notes (Options.NoNotes); the factory sets neither. Remerge marks the
// factory's narrow round of a base merge: HeadSHA merges the base into a
// head the local review passed, Roles holds the judge alone, and it takes
// RemergeDiff, the merge's remerge diff the factory made in a repository of
// its own (gitx.Isolated: none of the copy's attributes or merge drivers
// apply), as the diff and the review boundary; RunLocal writes it as the
// round's remerge.diff (engine.LocalRound.RemergeFile), and a narrow round
// without it never starts. A RemergeDiff without Remerge is of a base merge
// under the change, at BaseSHA: the round reviews it beside the change's
// commits (engine.LocalRound.RemergeBeside). Work, in place of TaskID, marks a fix cycle's
// local round on a PR's fix work (DECISIONS "A fix cycle's local rounds"):
// the change is the fixer's commits on the PR's head in its fix checkout,
// the round's synthetic number is LocalWorkNumber(Work, Round), and its
// scratch directory goes in ScratchRoot, the PR work's folder, which such a
// round needs. PR is the number of the real PR of Repo whose work the round
// reviews (a fix cycle's, a published task's; 0 for none): RunLocal starts
// no round with a role of the kind that PR's Codex flag in the live
// registry names (DECISIONS "The factory never runs Codex on a PR magnum
// flagged"), whatever asked for it. Sessions reads the Codex sessions of
// the round's work in the factory's agents store (the task's, the PR
// work's, and those of magnum's registry the factory reads for its PRs),
// which the round's agents manager reads, with those of PR in the live
// registry and its own, before every Codex start and text (localWork); nil
// for a replay, which reads the task's in the factory's agents store
// itself.
type LocalCase struct {
	Checkout, BaseSHA, HeadSHA, Branch, Title, Body, TicketMD, AnswersMD string
	Watch                                                                config.Watch
	Roles                                                                []string
	Round                                                                int
	TaskID                                                               int64
	Work                                                                 int64
	Repo, Base                                                           string
	PR                                                                   int
	Env                                                                  map[string]string
	ScratchRoot                                                          string
	NoNotes                                                              bool
	Remerge                                                              bool
	RemergeDiff                                                          string
	Sessions                                                             func(ctx context.Context) ([]agents.WorkSession, error) `json:"-"`
}

// number is c's synthetic PR number: its work's (LocalWorkNumber) for a fix
// cycle's round, else its task's (LocalNumber); 0 when none is kept for it.
func (c LocalCase) number() int {
	if c.Work != 0 {
		return LocalWorkNumber(c.Work, c.Round)
	}
	return LocalNumber(c.TaskID, c.Round)
}

// owner names whose round c is, for its errors and messages: "task <id>"
// or "PR work <id>".
func (c LocalCase) owner() string {
	if c.Work != 0 {
		return fmt.Sprintf("PR work %d", c.Work)
	}
	return fmt.Sprintf("task %d", c.TaskID)
}

// ConfigError is a local round that cannot run for a configuration problem
// (no gh identity to run as): Key names what to configure, Why what is
// wrong. Running it again changes nothing.
type ConfigError struct {
	Key, Why string
}

func (e *ConfigError) Error() string { return e.Key + ": " + e.Why }

// LocalResult is what a local round found: the round's Outcome (dry_run
// when it finished), its ReportDir, the judge's Verdict ("" when its result
// file is missing or does not parse) and ResultFile, the judge's result file
// it read (that of the judge among the round's roles, "" without a report
// directory), the findings' counts by priority (P0
// to P3) and, for a later round, the counts of the earlier findings still
// open, the findings themselves, and the round's number. Number, Tag and
// Scratch are the round's synthetic PR number, its agents' tag and its
// scratch directory; Refused the agent kind whose provider refused the
// round (OutcomeRefused: "codex" for a Codex warning), RefusedRole and
// RefusedRun the role and the run it refused ("" when the round does not
// say); Missing the reviewer
// roles whose report the judge went without (a lost pane, a timeout),
// MissingStatus each one's report status (a pipeline report status, or the
// health kind its pane showed: usage_limit, login_required, ...), and
// MissingDetail the report detail of the first of them, in name order,
// that carries its pane's error line (an agent that died at its launch:
// agents.PaneErrorOf reads it), "" when none does; Error why a round that
// did not finish ended, in the round's words.
type LocalResult struct {
	Outcome, ReportDir, Verdict string
	ResultFile                  string
	Counts                      [4]int
	OpenCounts                  *[4]int
	Findings                    []LocalFinding
	Round                       int
	Number                      int
	Tag, Scratch                string
	Refused                     string
	RefusedRole, RefusedRun     string
	Missing                     []string
	MissingStatus               map[string]string
	MissingDetail               string
	Error                       string
	// ConfigKey names what to configure when the round could not run for
	// a configuration problem (ConfigError); "" otherwise.
	ConfigKey string
	// RefusalUnknown is the error of the read of the round's Codex
	// sessions for a refusal once its agents were closed, when it failed:
	// whether Codex refused the round cannot be read (a
	// RefusalUnknownError; Outcome is then an error, and nothing else of
	// the round is read). The factory stops the round's work for you
	// rather than run it again on Codex. "" otherwise.
	RefusalUnknown string `json:",omitempty"`
	// Shadow is the round's shadow tally in a trial of another backend
	// (Deps.Panes: localShadow); nil otherwise, so the factory's result
	// files never carry it.
	Shadow []eval.Shadow `json:",omitempty"`
}

// LocalFinding is one finding of a local round: its Severity (P0 to P3, ""
// for a simplification), Title, Path and Line (0 for one in the review's
// body), its Body, whether it is a simplification or a question for the
// operator (the judge's provenance marks it, as a local round's prompt
// says), and its Sources, the roles that raised it as the provenance names
// them (`judge` for the judge's own pass; none for a finding no entry of
// the provenance names).
type LocalFinding struct {
	Severity, Title, Path    string
	Line                     int
	Body                     string
	Simplification, Question bool
	Sources                  []string `json:",omitempty"`
}

// localNumberBase is where the local rounds' synthetic PR numbers start:
// far above any PR number of the repositories magnum reviews (a local eval
// case's PR number is one, eval.LocalNumberBase).
const localNumberBase = eval.LocalNumberBase

// LocalReviewPrompt is the factory's local reviewer prompt, which reviews
// the change in the copy (`git diff <base>..<head>`) and reads the title
// and the description from a file; LiveReviewPrompt is the posted
// reviewer prompt it stands in for in a local round (`/code-review <PR
// URL>`, whose URL no GitHub serves for a synthetic number).
const (
	LocalReviewPrompt = "claude-review-local.md"
	LiveReviewPrompt  = "claude-review.md"
)

// LocalReviewConfig is the config a local round reviews with: a copy of
// cfg (its prompt snapshot, if any, kept) whose every role that names
// LiveReviewPrompt, for any prompt kind, names LocalReviewPrompt in its
// place, resolved as cfg resolves prompts (a candidate's prompts_dir, else
// the embedded one). RunLocal applies it, so the factory's rounds and the
// replays of a local case review alike; cfg is never changed.
func LocalReviewConfig(cfg *config.Config) *config.Config {
	out := *cfg
	out.Roles = cfg.AllRoles()
	for i := range out.Roles {
		r := &out.Roles[i]
		for _, name := range []*string{&r.Prompt, &r.Rereview, &r.Restart, &r.ContinuePrompt, &r.Recovery, &r.Nudge, &r.OwnPass} {
			if *name == LiveReviewPrompt {
				*name = LocalReviewPrompt
			}
		}
	}
	return &out
}

// The bounds of the local rounds' synthetic numbers (LocalNumber).
const (
	// MaxLocalRound is the last round a synthetic number is kept for: two
	// digits of it, past the loop's config.MaxFactoryCycles (a second
	// opinion's round runs outside the loop's count).
	MaxLocalRound = 99
	// MaxLocalTask is the last task a synthetic number is kept for: past
	// it, task T's rounds 1 to 10 would take a round of task T+1 or one of
	// the numbers of rounds 11 and up.
	MaxLocalTask = 99_999
	// localLowRounds is the rounds numbered as they always were, 1 to 10
	// (the loop's config.MaxFactoryCycles); rounds past it start at
	// localHighBase.
	localLowRounds = 10
	localHighBase  = 9_000_000
)

// LocalNumber is the synthetic PR number of round n of task taskID's local
// review: 900000 + task id × 10 + round for rounds 1 to 10, the numbers
// every round ran under before a round could pass the loop's ten
// (900011 to 1900000), and 9000000 + task id × 100 + round for rounds 11 to
// MaxLocalRound (9000111 to 18999999), so no two tasks' rounds share one
// (round 11 of task T would be round 1 of task T+1 by the first rule). It
// is 0 for a task of 1 to MaxLocalTask or a round of 1 to MaxLocalRound it
// is not: no number is kept apart for it.
func LocalNumber(taskID int64, round int) int {
	switch {
	case taskID < 1 || taskID > MaxLocalTask || round < 1 || round > MaxLocalRound:
		return 0
	case round <= localLowRounds:
		return localNumberBase + int(taskID)*10 + round
	}
	return localHighBase + int(taskID)*100 + round
}

// The bounds of a fix cycle's local rounds' synthetic numbers
// (LocalWorkNumber): MaxLocalWork is the last PR work a number is kept
// for, and localWorkBase where their numbers start, past every task's.
const (
	MaxLocalWork  = 9_999_999
	localWorkBase = 20_000_000
)

// LocalWorkNumber is the synthetic PR number of round n of PR work work's
// local rounds (a fix cycle's, before the fixer's push): 20000000 + work ×
// 100 + the round's last two digits counted from 1 (round 100 takes round
// 1's again: two rounds of one PR's fix work never run at once), past every
// number of a task's round, so none shares one. It is 0 for a work of 1 to
// MaxLocalWork or a round of 1 or more it is not.
func LocalWorkNumber(work int64, n int) int {
	if work < 1 || work > MaxLocalWork || n < 1 {
		return 0
	}
	return localWorkBase + int(work)*100 + (n-1)%MaxLocalRound + 1
}

// LocalNumberFormula is the rule LocalNumber numbers round `round` by, as
// text: what `eval add` prints beside a local case's pr.
func LocalNumberFormula(round int) string {
	if round > localLowRounds {
		return fmt.Sprintf("%d + task × 100 + round", localHighBase)
	}
	return fmt.Sprintf("%d + task × 10 + round", localNumberBase)
}

// LocalRoundOf is LocalNumber undone: the task and the round whose
// synthetic PR number n is. Below localHighBase, round 10 is where the next
// task's tens start (task 7's is 900080), so the round is counted from 1,
// not taken as n's last digit; from it, the round is n's last two digits
// and must be past 10. ok is false for a number no round of a task has.
func LocalRoundOf(n int) (taskID int64, round int, ok bool) {
	if k := n - localHighBase; k >= 0 {
		task, r := k/100, k%100
		if task < 1 || task > MaxLocalTask || r <= localLowRounds {
			return 0, 0, false
		}
		return int64(task), r, true
	}
	k := n - localNumberBase - 1
	if k < 10 || k/10 > MaxLocalTask { // below task 1's round 1, or past the last task's round 10
		return 0, 0, false
	}
	return int64(k / 10), k%10 + 1, true
}

// LocalRoot is where task taskID's local rounds keep their scratch
// directories: local-review/ in the task's directory.
func LocalRoot(l paths.Layout, taskID int64) string {
	return filepath.Join(l.FactoryTaskDir(taskID), "local-review")
}

// LocalDescriptionFile, LocalTicketFile and LocalRemergeFile are the files
// a local round writes in its scratch directory for the judge: the
// change's title and body, its ticket with the operator's answers after
// it, and a base merge's narrow round's remerge diff (LocalCase.RemergeDiff).
const (
	LocalDescriptionFile = "description.md"
	LocalTicketFile      = pipeline.TicketFile
	LocalRemergeFile     = "remerge.diff"
)

// localAnswersHeading is the one heading over the operator's answers in the
// ticket file. It is fixed (the README and the design log name it): the
// engine reads the ticket file as data and needs no field for the answers.
const localAnswersHeading = "## The operator's answers to the factory's questions"

// answeredQuestion is the heading of one answered question in answers.md as
// the factory writes it (registry.AnswersMarkdown, internal/factory/registry):
// "## <question>", a blank line, then "Asked by <role> (revision N, question
// M). ...". A line of an answer that starts with "## " is not one.
var answeredQuestion = regexp.MustCompile(`(?m)^## (.+)\n\nAsked by `)

// operatorAnswers is answers.md as the judge reads it under
// localAnswersHeading: only the questions and the answers. The file's own
// title ("# Your answers") and the line that tells the factory's agents to
// weigh the answers against their prompt come before the first question and
// are dropped, and each question's heading goes one level down, below the
// fixed heading. A text without that shape (no title, or no question
// section) is kept whole.
func operatorAnswers(answersMD string) string {
	text := strings.TrimSpace(answersMD)
	first := answeredQuestion.FindStringIndex(text)
	if first == nil || !strings.HasPrefix(text, "# ") {
		return text
	}
	return answeredQuestion.ReplaceAllString(text[first[0]:], "### ${1}\n\nAsked by ")
}

// LocalTicket is the text of a local round's ticket file: the ticket, then,
// when the operator answered anything, localAnswersHeading and the answers
// (operatorAnswers); the answers alone under their heading when the change
// has no ticket, the ticket and a newline when it has no answers, "" when it
// has neither. RunLocal writes it as ticket.md; it is exported so that the
// factory's tests read what a task's ticket.md and answers.md become.
func LocalTicket(ticketMD, answersMD string) string {
	ticket, answers := strings.TrimRight(ticketMD, "\n"), operatorAnswers(answersMD)
	if strings.TrimSpace(ticket) == "" {
		ticket = ""
	}
	switch {
	case answers == "" && ticket == "":
		return ""
	case answers == "":
		return ticket + "\n"
	case ticket == "":
		return localAnswersHeading + "\n\n" + answers + "\n"
	}
	return ticket + "\n\n" + localAnswersHeading + "\n\n" + answers + "\n"
}

// writeLocalFiles writes case c's ticket file (LocalTicket; none when c has
// neither a ticket nor answers) and, for a round that reviews a base merge, its
// remerge diff (LocalRemergeFile) in scratch, 0600, and returns their paths
// ("" for a file it did not write).
func writeLocalFiles(scratch string, c LocalCase) (ticket, remerge string, err error) {
	if text := LocalTicket(c.TicketMD, c.AnswersMD); text != "" {
		ticket = filepath.Join(scratch, LocalTicketFile)
		if err := fsx.WriteFileAtomic(ticket, []byte(text), 0o600); err != nil {
			return "", "", err
		}
	}
	if c.RemergeDiff != "" {
		remerge = filepath.Join(scratch, LocalRemergeFile)
		if err := fsx.WriteFileAtomic(remerge, []byte(c.RemergeDiff), 0o600); err != nil {
			return "", "", err
		}
	}
	return ticket, remerge, nil
}

// localRoundFunc runs a local round's engine: an app of cfg on layout (the
// round's scratch layout) whose agents carry tag, its engine's RunLocal of
// lr, and the release of its agents. Deps.localRound replaces it in tests.
type localRoundFunc func(ctx context.Context, cfg *config.Config, layout paths.Layout, tag string, lr engine.LocalRound) (pipeline.RoundResult, error)

// fullSHA is a full commit id.
var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// RunLocal runs local round c and reads its judge's result (ParseLocalResult).
// Each round is its own: a fresh scratch directory under the task's
// (LocalRoot/<round>-<tag>; c.ScratchRoot/<round>-<tag> when set) with its
// registry, reports and a copy of the repository notes (none with
// c.NoNotes), a new agent tag, and the synthetic PR number
// LocalNumber, so two rounds never share an agent, a herdr workspace label
// or an eval case lock (it holds the case lock "local-<number>" for the
// round). It writes the title and body (description.md), the ticket with
// the operator's answers after it (ticket.md, when c has either:
// LocalTicket) and a narrow round's remerge diff (remerge.diff) there, and
// runs engine.RunLocal in the task's copy at
// c.HeadSHA, always with c.BaseSHA (post-review's --local-base), as a gh
// identity (the watch's, else the first configured: an App's token would be
// minted from GitHub), with the branch as the head ref and the title with the
// Jira key. The round's config is d.Config (the factory's review candidate,
// config.WithCandidate; a replay's candidate) with the local reviewer
// prompt in the posted one's place (LocalReviewConfig). A case it cannot run is an error and nothing
// starts; a round that ran is a result, whatever its outcome, and only the
// end of ctx (a drain) is an error after it started.
func RunLocal(ctx context.Context, d Deps, c LocalCase) (LocalResult, error) {
	owner, name, ok := strings.Cut(c.Repo, "/")
	switch {
	case d.Config == nil:
		return LocalResult{}, errors.New("evalrun: a local round needs a config")
	case !filepath.IsAbs(c.Checkout):
		return LocalResult{}, fmt.Errorf("evalrun: a local round needs the copy's absolute path, not %q", c.Checkout)
	case !fullSHA.MatchString(c.BaseSHA) || !fullSHA.MatchString(c.HeadSHA):
		return LocalResult{}, errors.New("evalrun: a local round needs the change's base and head as full commit ids")
	case c.Work != 0 && c.number() == 0:
		return LocalResult{}, fmt.Errorf("evalrun: a fix cycle's local round needs its PR work (1 to %d) and a round from 1 (work %d, round %d)", MaxLocalWork, c.Work, c.Round)
	case c.Work != 0 && c.ScratchRoot == "":
		return LocalResult{}, fmt.Errorf("evalrun: a fix cycle's local round needs its scratch folder, the PR work's (work %d)", c.Work)
	case c.number() == 0:
		return LocalResult{}, fmt.Errorf("evalrun: a local round needs its task (1 to %d) and a round of 1 to %d (task %d, round %d)", MaxLocalTask, MaxLocalRound, c.TaskID, c.Round)
	case !ok || owner == "" || name == "" || strings.Contains(name, "/"):
		return LocalResult{}, fmt.Errorf("evalrun: a local round needs its repository as owner/name, not %q", c.Repo)
	case c.Remerge && c.RemergeDiff == "":
		return LocalResult{}, errors.New("evalrun: a base merge's narrow round needs the merge's remerge diff, which its judge reviews")
	}
	if err := localFlagRefusal(ctx, d, c, owner, name); err != nil {
		return LocalResult{}, err
	}
	id, err := LocalIdentity(d.Config, &c.Watch)
	if err != nil {
		return LocalResult{}, err
	}
	number := c.number()
	tag, err := localTag()
	if err != nil {
		return LocalResult{}, err
	}
	root := cmp.Or(c.ScratchRoot, LocalRoot(d.Layout, c.TaskID))
	if err := os.MkdirAll(root, 0o700); err != nil {
		return LocalResult{}, fmt.Errorf("evalrun: local round %d: %w", c.Round, err)
	}
	scratch := filepath.Join(root, fmt.Sprintf("%d-%s", c.Round, tag))
	if err := os.Mkdir(scratch, 0o700); err != nil { // a fresh one, never an earlier round's
		return LocalResult{}, fmt.Errorf("evalrun: local round %d: %w", c.Round, err)
	}
	lock, err := lockCase(ctx, d, Options{RunDir: scratch}, fmt.Sprintf("local-%d", number))
	if err != nil {
		return LocalResult{}, err
	}
	defer lock.Release()
	layout := d.Layout // logs, locks and the gh config dirs stay the install's
	layout.Scratch = scratch
	if err := layout.EnsureDirs(); err != nil {
		return LocalResult{}, err
	}
	desc := filepath.Join(scratch, LocalDescriptionFile)
	if err := fsx.WriteFileAtomic(desc, []byte("# "+strings.TrimSpace(c.Title)+"\n\n"+strings.TrimSpace(c.Body)+"\n"), 0o600); err != nil {
		return LocalResult{}, fmt.Errorf("evalrun: local round %d: %w", c.Round, err)
	}
	ticket, remerge, err := writeLocalFiles(scratch, c)
	if err != nil {
		return LocalResult{}, fmt.Errorf("evalrun: local round %d: %w", c.Round, err)
	}
	notes := !c.NoNotes
	if notes {
		if err := copyNotes(d.Layout, layout, owner, name); err != nil {
			d.warn("local round %d of %s: the repository notes stay out of it: %v", c.Round, c.owner(), err)
			notes = false
		}
	}
	w := c.Watch
	if len(c.Roles) > 0 {
		w.Roles = slices.Clone(c.Roles)
	}
	base := cmp.Or(c.Base, config.DefaultFactoryBase)
	lr := engine.LocalRound{
		EvalCase: engine.EvalCase{Owner: owner, Repo: name, Number: number, URL: fmt.Sprintf("https://github.com/%s/pull/%d", c.Repo, number),
			Head: c.HeadSHA, BaseRef: base, DefaultBranch: base, Title: c.Title, HeadRef: c.Branch,
			Checkout: c.Checkout, MainClone: c.Checkout, Watch: w, Identity: id, Notes: notes},
		BaseSHA: c.BaseSHA, DescriptionFile: desc, TicketFile: ticket, Env: maps.Clone(c.Env), RemergeFile: remerge,
		RemergeBeside: remerge != "" && !c.Remerge,
	}
	d.localWork = localWork(d, c)
	run := d.localRound
	if run == nil {
		run = d.runLocalRound
	}
	d.progress("local round %d of %s in %s, agents tagged %s (blind, nothing is posted)", c.Round, c.owner(), d.where(name, number), tag)
	res, runErr := run(ctx, LocalReviewConfig(d.Config), layout, tag, lr)
	out := LocalResult{Outcome: cmp.Or(res.Outcome, pipeline.OutcomeError), ReportDir: res.ReportDir, Round: c.Round, Number: number, Tag: tag,
		Scratch: scratch, Error: res.Error, Shadow: d.localShadow(context.WithoutCancel(ctx), layout)}
	if unknown, ok := errors.AsType[*RefusalUnknownError](runErr); ok {
		// Nothing of the round is read: it may hold a refusal no read saw.
		out.Outcome, out.Error, out.RefusalUnknown = pipeline.OutcomeError, unknown.Error(), fmt.Sprint(unknown.Err)
		return out, nil
	}
	if runErr != nil && res.Outcome != pipeline.OutcomeRefused { // a refusal is the round's result, whatever came with it

		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		out.Outcome, out.Error = pipeline.OutcomeError, runErr.Error()
	}
	if res.Refusal != nil {
		out.Refused, out.RefusedRole, out.RefusedRun = res.Refusal.Kind, res.Refusal.Role, res.Refusal.RunID
	}
	for role, rep := range res.Reports {
		if rep.Status != pipeline.ReportOK {
			out.Missing = append(out.Missing, string(role))
			if out.MissingStatus == nil {
				out.MissingStatus = map[string]string{}
			}
			out.MissingStatus[string(role)] = rep.Status
		}
	}
	slices.Sort(out.Missing)
	for _, role := range out.Missing {
		if d := res.Reports[agents.Role(role)].Detail; agents.PaneErrorOf(d) != "" {
			out.MissingDetail = d
			break
		}
	}
	if res.ReportDir == "" {
		return out, nil
	}
	out.ResultFile = filepath.Join(res.ReportDir, judgeReport(d.Config, &w)) // the round's judge's, of c.Roles
	data, err := os.ReadFile(out.ResultFile)
	if err != nil {
		out.Error = cmp.Or(out.Error, "no judge result: "+err.Error())
		return out, nil
	}
	parsed := ParseLocalResult(data)
	out.Verdict, out.Counts, out.OpenCounts, out.Findings = parsed.Verdict, parsed.Counts, parsed.OpenCounts, parsed.Findings
	return out, nil
}

// localFlagRefusal is why local round c, of the real PR c.PR's work, does
// not start (nil when it may, and for a round that names no PR): one of its
// roles runs on the agent kind the PR's Codex flag in the live registry
// names (prFlag: a record that cannot be parsed is Codex's), or the
// registry cannot say whether the PR is flagged while one of its roles runs
// on Codex. It is the last check before the round's panes start, whatever
// asked for the round (DECISIONS "The factory never runs Codex on a PR
// magnum flagged").
func localFlagRefusal(ctx context.Context, d Deps, c LocalCase, owner, name string) error {
	if c.PR <= 0 {
		return nil
	}
	w := c.Watch
	if len(c.Roles) > 0 {
		w.Roles = slices.Clone(c.Roles)
	}
	roles := d.Config.RolesFor(&w)
	f, flagged, err := prFlag(ctx, d, owner, name, c.PR)
	kind := config.KindCodex
	if flagged {
		kind = cmp.Or(f.Kind, config.KindCodex)
	}
	i := slices.IndexFunc(roles, func(r config.Role) bool { return r.AgentKind() == kind })
	switch {
	case i < 0 || (err == nil && !flagged):
		return nil
	case err != nil:
		return fmt.Errorf("evalrun: local round %d of %s does not start: whether Codex flagged %s#%d cannot be read (%w), and its %s runs on Codex",
			c.Round, c.owner(), c.Repo, c.PR, err, roles[i].Name)
	}
	return fmt.Errorf("evalrun: local round %d of %s does not start: its %s runs on %s, and %s#%d is flagged (%s): %s never works on it again",
		c.Round, c.owner(), roles[i].Name, f.Who(), c.Repo, c.PR, f.Short(), f.Who())
}

// localWork is the work local round c reviews outside its own registry,
// whose Codex sessions its app's agents manager reads with its own before
// every Codex start and text (app.Options.Work): the factory's read of
// the round's task or PR work (c.Sessions), else, for a replay of a task's
// round, the task's work (app.TaskSessions: the factory's sessions of the
// task and of every task a stack links to it, and magnum's of their PRs,
// the PR it published among them); and the sessions of c.PR
// (app.PRSessions: the live registry and the factory's agents store). A
// read that fails is the reader's error, which the gate never takes as
// clear.
func localWork(d Deps, c LocalCase) func(ctx context.Context) ([]agents.WorkSession, error) {
	return func(ctx context.Context) ([]agents.WorkSession, error) {
		var out []agents.WorkSession
		repo, pr := c.Repo, c.PR
		switch {
		case c.Sessions != nil:
			ws, err := c.Sessions(ctx)
			if err != nil {
				return nil, err
			}
			out = append(out, ws...)
		case c.TaskID != 0:
			ws, err := app.TaskSessions(ctx, d.Store, d.Layout, c.TaskID)
			if err != nil {
				return nil, err
			}
			out = append(out, ws...)
		}
		if pr <= 0 {
			return out, nil
		}
		ws, err := app.PRSessions(ctx, d.Store, d.Layout, repo, pr)
		if err != nil {
			return nil, err
		}
		return append(out, ws...), nil
	}
}

// runLocalRound is the local round's engine (localRoundFunc): an app of cfg
// on the round's scratch layout with its agents tagged tag, its engine's
// RunLocal, and the close of the round's agents and workspace after it,
// whatever it answered (a judge still at work is interrupted first).
func (d Deps) runLocalRound(ctx context.Context, cfg *config.Config, layout paths.Layout, tag string, lr engine.LocalRound) (pipeline.RoundResult, error) {
	logger := d.Logger
	if logger == nil {
		logger = app.NewLogger(nil, d.Stderr, slog.LevelWarn)
	}
	a, err := app.New(cfg, layout, app.Options{AgentTag: tag, Stderr: d.Stderr, Logger: logger, Runner: d.Runner, Scratch: d.Scratch, Docker: d.Docker, Work: d.localWork,
		Panes: d.Panes, Backends: d.backends})
	if err != nil {
		return pipeline.RoundResult{}, err
	}
	defer a.Close()
	stopHooks := d.listenHooks(ctx, a, tag)
	defer stopHooks()
	e := engine.FromApp(a)
	run := d.runLocal
	if run == nil {
		run = func(ctx context.Context, _ *app.App, lr engine.LocalRound) (pipeline.RoundResult, store.PR, error) {
			return e.RunLocal(ctx, lr)
		}
	}
	res, pr, err := run(ctx, a, lr)
	if pr.ID != 0 {
		d.release(ctx, fmt.Sprintf("local round of %s#%d", lr.Repo, lr.Number), lr.Repo, lr.Number,
			func(ctx context.Context) error { return e.ReleaseEval(ctx, pr) })
		var unread error
		res, unread = d.lateRefusal(ctx, e, lr, pr, res)
		if unread != nil {
			err = unread
		}
	}
	if res.Outcome == pipeline.OutcomeRefused {
		err = nil // a refused round is not a failed one, nor one the stop cut: the refusal is its result
	}
	stopHooks()
	if d.trial() { // the tally's last counts into the round's registry, which RunLocal reads (localShadow)
		a.Agents.FlushHookTally(context.WithoutCancel(ctx))
	}
	return res, err
}

// lateRefusal reads, once local round lr's agents are closed, the Codex
// sessions of its PR for a refusal no read of the round saw
// (engine.CodexRefusal: a helper that refused after its session's last
// turn's end was read, or a helper's own helper): a round with one is
// refused, so the factory marks its task never for Codex before its next
// round starts a Codex session on the task's work (DECISIONS "A Codex
// session starts on a PR only after its Codex sessions are read"). Each
// local round has a registry of its own, so no later round's start can read
// this one's sessions: the read is at its end, whatever the round ended
// with (an error, the stop: a refusal wins over both). A read that fails
// leaves the round's refusal unknown, never clean: the error is a
// *RefusalUnknownError, which RunLocal answers as such (fail closed).
func (d Deps) lateRefusal(ctx context.Context, e *engine.Engine, lr engine.LocalRound, pr store.PR, res pipeline.RoundResult) (pipeline.RoundResult, error) {
	if res.Outcome == pipeline.OutcomeRefused {
		return res, nil
	}
	ref, found, err := e.CodexRefusal(context.WithoutCancel(ctx), pr.ID)
	if err != nil {
		d.warn("local round of %s#%d: its Codex sessions could not be read for a refusal: %v", lr.Repo, lr.Number, err)
		return res, &RefusalUnknownError{Err: err}
	}
	if !found {
		return res, nil
	}
	res.Outcome, res.Refusal, res.Error = pipeline.OutcomeRefused, &ref, ref.Sentence()
	return res, nil
}

// RefusalUnknownError is a local round whose Codex sessions could not be
// read for a refusal once its agents were closed (lateRefusal): whether
// Codex refused the round is unknown, so nothing of it may count as clean,
// and the factory stops the round's work rather than run it again on Codex
// (LocalResult.RefusalUnknown).
type RefusalUnknownError struct{ Err error }

func (e *RefusalUnknownError) Error() string {
	return "whether Codex refused the round cannot be read: its Codex sessions could not be read for a refusal: " + e.Err.Error()
}

func (e *RefusalUnknownError) Unwrap() error { return e.Err }

// LocalIdentity is the name of the identity a local round runs as: the
// watch's when it is a gh identity, else your own account for the watch
// (config.Config.OperatorIdentity: its gh poll identity, else its gh
// auto_approve_as, else a gh identity another key ties to its owner, else
// gh's default login), so each owner's gh identity where every owner has
// one of its own (gh_config_dir), never another owner's. An App's would
// have its token minted from GitHub, and the round reads nothing there. A
// config without one is a ConfigError. The factory opens its PRs as the
// same identity.
func LocalIdentity(cfg *config.Config, w *config.Watch) (string, error) {
	if id := cfg.IdentityByName(w.Identity); id != nil && id.Kind == "gh" {
		return id.Name, nil
	}
	if id := cfg.OperatorIdentity(*w); id != nil {
		return id.Name, nil
	}
	if slices.ContainsFunc(cfg.Identities, func(id config.Identity) bool { return id.Kind == "gh" }) {
		return "", &ConfigError{Key: "watch " + w.Owner + ": auto_approve_as", Why: "a local round runs as your gh identity for " + w.Owner +
			", and none is tied to it: every gh identity has the gh_config_dir of another owner's token; name yours as the watch's auto_approve_as"}
	}
	return "", &ConfigError{Key: `[[identity]] kind = "gh"`, Why: "a local round runs as a gh identity, and the config has none"}
}

// localTag is a new agent tag for a local round: "local-" and 6 random hex
// digits.
func localTag() (string, error) {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("evalrun: agent tag: %w", err)
	}
	return "local-" + hex.EncodeToString(b[:]), nil
}

// localProvenance is the part of a provenance entry of the judge's result a
// local round reads.
type localProvenance struct {
	Title    string          `json:"title"`
	Severity string          `json:"severity"`
	Path     string          `json:"path"`
	Line     *int            `json:"line"`
	Sources  json.RawMessage `json:"sources"`
	Verdict  string          `json:"verdict"`
	Question bool            `json:"question"`
}

// localSources are the sources of a provenance entry: a list of role names,
// or one name as a string; anything else names none, and never keeps the
// other entries from being read.
func localSources(raw json.RawMessage) []string {
	var list []string
	if json.Unmarshal(raw, &list) != nil {
		var one string
		if json.Unmarshal(raw, &one) != nil {
			return nil
		}
		list = []string{one}
	}
	var out []string
	for _, s := range list {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// localBodyTitle is the title of the finding a local result makes of the
// review's body (ParseLocalResult), when its counts hold a P0 to P2 that no
// finding carries.
const localBodyTitle = "the review's body"

// titleLead is a comment title's priority, bold and brackets.
var titleLead = regexp.MustCompile(`^\[?P[0-3]\]?:?\s*`)

// ParseLocalResult reads a judge's result file (the skill's section 8 JSON)
// as a local round has it: the verdict, the counts and the earlier
// findings still open (store.ParseReviewResult; Verdict "" when data is no
// result), and the findings: each posted entry of the provenance with its
// severity, title, path and line, the body of the planned comment on that
// line, and whether the judge marked it a question; each simplification of
// the planned review; a planned comment no entry names, by its own
// severity and first line; the review's body for one on no line; and, when the counts hold a P0 to P2 that no
// finding carries, the review's body as one finding of that priority, so
// what blocks always reaches the writer. A planned review this code does
// not read leaves the provenance's findings without their bodies.
func ParseLocalResult(data []byte) LocalResult {
	var out LocalResult
	sum := store.ReviewSummary{}
	if !store.ParseReviewResult(data, &sum) {
		return out
	}
	out.Verdict, out.Counts, out.OpenCounts = sum.Verdict, sum.Counts, sum.OpenCounts
	var f struct {
		Provenance []localProvenance `json:"provenance"`
	}
	_ = json.Unmarshal(data, &f) // a provenance this code does not know is none
	parsed, err := eval.ParseResult(data)
	if err != nil { // a planned review this code does not read: the provenance still names the findings, without bodies
		parsed = eval.Result{}
	}
	var body string
	used := map[int]bool{}
	for _, p := range f.Provenance {
		if p.Verdict != "" && p.Verdict != "posted" {
			continue
		}
		lf := LocalFinding{Severity: strings.ToUpper(strings.TrimSpace(p.Severity)), Title: strings.TrimSpace(p.Title), Path: p.Path, Question: p.Question,
			Sources: localSources(p.Sources)}
		if p.Line != nil {
			lf.Line = *p.Line
		}
		for i, c := range parsed.Findings {
			if !used[i] && !c.InBody && c.Path == lf.Path && c.Line == lf.Line && lf.Line > 0 {
				lf.Body, used[i] = c.Body, true
				break
			}
		}
		out.Findings = append(out.Findings, lf)
	}
	for i, c := range parsed.Findings {
		switch {
		case c.InBody:
			body = c.Body
		case used[i]:
		case c.Simplification:
			out.Findings = append(out.Findings, LocalFinding{Title: commentTitle(c.Body, true), Path: c.Path, Line: c.Line, Body: c.Body, Simplification: true})
		default:
			out.Findings = append(out.Findings, LocalFinding{Severity: c.Severity, Title: commentTitle(c.Body, false), Path: c.Path, Line: c.Line, Body: c.Body})
		}
	}
	for i := range out.Findings { // a finding on no line of the diff has its words in the review's body
		if f := &out.Findings[i]; f.Line == 0 && f.Body == "" {
			f.Body = body
		}
	}
	for p := range 3 { // a P0 to P2 the counts hold and no finding carries: the body says it
		sev := fmt.Sprintf("P%d", p)
		if out.Counts[p] > 0 && !slices.ContainsFunc(out.Findings, func(lf LocalFinding) bool { return lf.Severity == sev }) {
			out.Findings = append(out.Findings, LocalFinding{Severity: sev, Title: localBodyTitle, Body: body})
			break
		}
	}
	return out
}

// commentTitle is a planned comment's title: its first line without its
// bold and its priority; a simplification's is its first sentence after
// the heading line.
func commentTitle(body string, simplification bool) string {
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if simplification {
		for _, l := range lines[1:] {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "```") {
				return "Simplification: " + l
			}
		}
		return "Simplification"
	}
	return titleLead.ReplaceAllString(strings.TrimSpace(strings.ReplaceAll(lines[0], "*", "")), "")
}
