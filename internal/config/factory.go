package config

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/BurntSushi/toml"

	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/systemd"
)

// Factory is [factory]: the factory daemon that writes code from a Jira key
// or a prompt (internal/factory). The code knows a few generic stage types;
// everything specific to a repository or a team is configuration, as
// magnum's own roles and kinds are. config.defaults.toml ships the roles,
// the kinds of task and their stages, and names no repository and no staging
// environment (those are [[factory.repo]] blocks of the user's config).
//
// The user config merges into the built-in values key by key where that is
// safe: [factory.kinds.<name>] replaces that kind of task and keeps the
// others, a [[factory.role]] named like a role overrides the keys it sets
// (any other name is appended), [factory.local_review] and the three tables
// codex_fallback, kind_by_jira_type and kind_words merge entry by entry, and
// [[factory.repo]] blocks are appended. The other keys replace the value.
type Factory struct {
	// MaxActive is how many tasks may have live agents or a held copy at
	// once; a task over it waits queued.
	MaxActive int `toml:"max_active"`
	// MemoryGateSwap is the swap use, in percent of the swap file, at which
	// new tasks wait for memory (the same reading as `magnum doctor`);
	// 0 = no gate.
	MemoryGateSwap int `toml:"memory_gate_swap"`
	// HeavyStages is how many heavy stages run at once across tasks (a local
	// review round, local QA or a copy's server). At least 1.
	HeavyStages int `toml:"heavy_stages"`
	// HerdrSocket is the socket of the herdr session the factory's panes
	// live in; "" = the named session's own socket. Absolute after ~
	// expands.
	HerdrSocket string `toml:"herdr_socket"`
	// HerdrSession is the name of that herdr session (`herdr --session
	// <name>`): a separate server with its own windows, apart from the
	// panes of magnum's reviews.
	HerdrSession string `toml:"herdr_session"`
	// SystemdUnit is the system unit that runs the factory daemon off macOS
	// (systemd.DefaultFactoryUnit), as [daemon] systemd_unit is the review
	// daemon's: `factory install` restarts it, and the factory counts as
	// installed (drain, pause and resume reach it) while systemd loads it.
	SystemdUnit string `toml:"systemd_unit"`
	// Browser is the headless Chrome the factory starts for a qa stage and
	// for staging QA, an absolute path after ~ expands; "" = the first of
	// DefaultFactoryBrowsers that exists, else the first of
	// DefaultFactoryBrowserNames on the daemon's PATH (a Linux server's).
	Browser string `toml:"browser"`
	// QAReportsDir is the folder each staging QA walk's PDF report is
	// copied to (QAReportsPath): an absolute path, or one that starts with
	// ~/ (the user's home, at use time). "" = no copy; the report stays in
	// the walk's run folder.
	QAReportsDir string `toml:"qa_reports_dir"`
	// DiffPager is the pager of the screen's d, the diff of a ready card
	// (GIT_PAGER, which git prefers over core.pager), such as "hunk pager";
	// "" = git's own. The card's file order stays: it is git's diff.
	DiffPager string `toml:"diff_pager"`
	// Observe is how often the factory reads its panes; Poll how often its
	// main tick runs (the holds, your requests, the published tasks' PRs as
	// magnum's registry has them, then a step of each live task); a request
	// kicks a tick at once. The factory itself reads nothing from GitHub
	// after the publish.
	Observe Duration `toml:"observe"`
	Poll    Duration `toml:"poll"`
	// HumanCooldown is how long the factory leaves a pane alone after you
	// type into it.
	HumanCooldown Duration `toml:"human_cooldown"`
	// ParkIdleAfter parks the agents of a task that waits on you, or on
	// nothing the factory runs now (its PR open and waiting for CI, a
	// review or a merge window, a usage limit's reset), once each of them
	// has been idle this long: no turn in flight, no prompt pending, no
	// dialog or question open, no background work, and you out of its pane
	// for HumanCooldown. Its conversation stays: the next prompt resumes it
	// (3 to 11 seconds on a Claude role). 0 = never; 15m by default.
	ParkIdleAfter Duration `toml:"park_idle_after"`

	// ProvisionalLoneAnswer lets the no_open_questions gate pass on the
	// recommended option of a lone question (the only question of its batch,
	// asked after you answered an earlier batch, with a recommended option,
	// and neither the reproduction question nor intake's): coding starts on
	// it while the question stays open for you, and another answer of yours
	// goes to the writer. false: every question waits for your answer.
	ProvisionalLoneAnswer bool `toml:"provisional_lone_answer"`

	// PushWhenRecommended is your standing rule on the ready card: a card
	// the factory recommends pushing (it offers the push, no question of the
	// task is open and no decision is bound to it) is pushed at the next tick
	// without your y, bound to that card as your push is, and you are told
	// after. false (the default): every push waits for your y. A card that
	// recommends anything else, or whose push is refused, waits for you
	// either way (DECISIONS "Your standing rule pushes a card the factory
	// recommends pushing").
	PushWhenRecommended bool `toml:"push_when_recommended"`

	// PushAs is the App identity (kind app, not former) the publish pushes
	// a task's branch as: its gh config dir, which magnum keeps fresh, is
	// git's only credential helper's login for the push and the read of the
	// remote branch before it. The PR still opens as you, and the commits
	// keep their author. A [[factory.repo]] push_as overrides it for its
	// repository (FactoryPushAs). "" (the default) pushes as you, as before.
	PushAs string `toml:"push_as"`

	// PastAnswers is how the questions gate uses your past answers
	// (FactoryPastOn, the default, FactoryPastShadow or FactoryPastOff):
	// on, a question your own answers decide (a cited answer of yours to a
	// question of the same task, or to the same process question of
	// another task, within 90 days) is answered from it by the answerer
	// (FactoryAnswererRole, Claude only), in one turn of at most 5 minutes
	// that holds the alert, and listed on the cards for you to override;
	// shadow runs the turn and records what it would have answered, and
	// answers nothing; off runs none. The factory falls back to shadow by
	// itself while you overrode more than 1 of its last 10 answers.
	PastAnswers string `toml:"past_answers"`

	// FixGoOn is how many times one stage's attempt gives a role whose
	// change the factory's checks still refuse at its cap of fix turns 2
	// more fix turns by itself, while its last turns make progress (fewer
	// failures, a different failure, a different check failing); 0 to
	// MaxFixGoOn, 0 turns it off. Without progress the role gets one fresh
	// session, then the task asks you.
	FixGoOn int `toml:"fix_go_on"`

	// Fix says whether the factory fixes your own PRs (FactoryFixOn) or
	// not yet (FactoryFixOff, the default): while it is off, every PR
	// request of the fix lane (a fix, its switches, a CI fix, a merge of
	// the parent, a stop, a hand-off) is answered that the factory does not
	// fix yet, naming this key, and nothing starts. The fixer is the
	// FactoryFixerRole (DECISIONS "The factory becomes the only fixer").
	Fix string `toml:"fix"`
	// FixMaxActive is how many fix loops the factory runs at once across
	// your PRs, in fix copies and per-PR checkouts alike (at least 1;
	// DefaultFixMaxActive). Fixes do not count toward MaxActive.
	FixMaxActive int `toml:"fix_max_active"`
	// FixLocalReview has a fix cycle run magnum's local review on the
	// fixer's change before its push: the cycle's first turn commits with
	// its push held, then at most 2 local rounds run, at the lowest
	// priority, before the same fixer pushes. Its skip rule: a fix that
	// answers only P3 findings (magnum's review posted no P0 to P2 and keeps
	// none open, its verdict does not block, no Description ✗, no other
	// reviewer's item) and changes at most 40 code lines, as the delta check
	// counts them, skips the rounds; a CI fix and a merge of the parent run
	// none. false pushes the change without one (DECISIONS "A fix cycle's
	// local rounds").
	FixLocalReview bool `toml:"fix_local_review"`

	// Sensitive are the path globs (MatchPath's: "**" matches whole
	// directories) of the files whose change the ready card's FLAGS line
	// names for a second look: by default Gemfile.lock, the workflows and
	// the config files.
	Sensitive []string `toml:"sensitive"`

	// LocalReview is magnum's review loop on the change before the PR.
	LocalReview FactoryLocalReview `toml:"local_review"`
	// Heartbeat is the daemon's recheck, each tick, of what holds the fix
	// loops ([factory.heartbeat]).
	Heartbeat FactoryHeartbeat `toml:"heartbeat"`
	// FindingVerdict is the short model call that judges the optional
	// findings nobody works on.
	FindingVerdict FactoryFindingVerdict `toml:"finding_verdict"`
	// Repos are the repositories the factory writes code in
	// ([[factory.repo]]), appended from every layer. A repository needs a
	// [[watch]] that covers it: the first local round runs the review roles
	// of that watch.
	Repos []FactoryRepo `toml:"repo"`
	// Roles are the factory's agents ([[factory.role]]): session roles that
	// each carry a why and a doing (Role.Why, Role.Doing). After Load they
	// hold the spend level of their kind as the review roles do: its notch
	// on the built-in roles' efforts and its [spend.<level>] table
	// (applySpend).
	Roles []Role `toml:"role"`
	// CodexFallback maps a factory role that runs on Codex to the factory
	// role of the Claude kind that takes its work after a Codex refusal. The
	// user's table merges entry by entry, and an empty value removes the
	// built-in entry. An entry whose key is a role that no longer runs on
	// Codex (a [[factory.role]] moved it to Claude) is not an error: it is
	// not used, so read it only for a role of the Codex kind (Warnings says
	// so). A fallback that a stage of the role runs already makes the role
	// a second reader there (fx-points-codex beside fx-points): it has no
	// questions file of its own (its open questions stay in its findings,
	// for the judge), and after a refusal it leaves that stage, the
	// fallback's own run standing for both.
	CodexFallback map[string]string `toml:"codex_fallback"`
	// Kinds are the kinds of task ([factory.kinds.<name>]) and their stages.
	Kinds map[string]FactoryKind `toml:"kinds"`
	// KindByJiraType maps a Jira issue type to a kind of task, KindWords a
	// kind of task to the words of a free prompt that suggest it.
	KindByJiraType map[string]string   `toml:"kind_by_jira_type"`
	KindWords      map[string][]string `toml:"kind_words"`
}

// FactoryFindingVerdict is [factory.finding_verdict]: on your own PR whose
// fix loop rests, a model says for each optional finding nobody answered
// whether it is worth a fix, and why not.
type FactoryFindingVerdict struct {
	// Command is the model's CLI, an argument vector: the prompt arrives on
	// its stdin and its stdout is the answer. It must give the model no
	// tools: the prompt holds the PR's text. Empty: no finding is judged,
	// and none is answered without a fixer.
	Command []string `toml:"command"`
	// Timeout bounds the command.
	Timeout Duration `toml:"timeout"`
	// Prompt is the template file (Config.ResolvePrompt).
	Prompt string `toml:"prompt"`
}

func (v FactoryFindingVerdict) validate() []error {
	var errs []error
	if v.Prompt == "" {
		errs = append(errs, errors.New("factory.finding_verdict.prompt must name a prompt file"))
	}
	if len(v.Command) > 0 && strings.TrimSpace(v.Command[0]) == "" {
		errs = append(errs, errors.New("factory.finding_verdict.command must name the model's CLI (an argument list), or be empty"))
	}
	if v.Timeout.Duration <= 0 {
		errs = append(errs, fmt.Errorf("factory.finding_verdict.timeout must be positive, got %s", v.Timeout.Duration))
	}
	return errs
}

// FactoryHeartbeat is [factory.heartbeat]: each tick the factory's daemon
// rechecks what holds its fix loops by the rules of a registry (the
// factory's heartbeat.go), with no agent, and lifts a hold whose cause is
// gone, frees what it can, or asks you once.
type FactoryHeartbeat struct {
	// Enabled runs the heartbeat (on by default).
	Enabled bool `toml:"enabled"`
	// Off names the rules it skips (HeartbeatRules).
	Off []string `toml:"off"`
}

// The heartbeat's rules ([factory.heartbeat] off takes their names).
const (
	// BeatDeadLease frees the lease of a fix loop at work that a factory
	// daemon which no longer runs holds.
	BeatDeadLease = "dead_lease"
	// BeatRereviewPosted lifts the hold of a loop that ended because
	// magnum's re-review did not post, once that re-review posted.
	BeatRereviewPosted = "rereview_posted"
	// BeatDefaultProven lifts the hold of a loop held for you only on
	// defaults the fixer took on a local review's findings, once the round
	// it was handed proves them the author's call.
	BeatDefaultProven = "default_proven"
	// BeatMovedOn lifts the hold of a loop whose PR's head moved on and
	// whose attention magnum's row no longer holds.
	BeatMovedOn = "moved_on"
	// BeatReviewWaits asks you once about a person's review work that
	// waits behind a hold: the PR's attention, your stop, the day's cap.
	BeatReviewWaits = "review_waits"
	// BeatRaiseGone clears the look's raise of a PR once magnum's row no
	// longer holds its attention, the look's verdict at the head is idle
	// with nothing open, and none of the raised items is open in its read.
	BeatRaiseGone = "raise_gone"
)

// HeartbeatRules are the heartbeat's rules, in the order it runs them.
var HeartbeatRules = []string{BeatDeadLease, BeatRereviewPosted, BeatDefaultProven, BeatMovedOn, BeatReviewWaits, BeatRaiseGone}

// On reports whether the heartbeat runs rule.
func (h FactoryHeartbeat) On(rule string) bool { return h.Enabled && !slices.Contains(h.Off, rule) }

func (h FactoryHeartbeat) validate() []error {
	var errs []error
	seen := map[string]bool{}
	for _, rule := range h.Off {
		switch {
		case !slices.Contains(HeartbeatRules, rule):
			errs = append(errs, fmt.Errorf("factory.heartbeat.off entry %q must be one of %s", rule, strings.Join(HeartbeatRules, ", ")))
		case seen[rule]:
			errs = append(errs, fmt.Errorf("factory.heartbeat.off lists %q twice", rule))
		}
		seen[rule] = true
	}
	return errs
}

// FactoryLocalReview is [factory.local_review]. Round 1 runs the review
// roles of the repository's [[watch]]; later rounds run without LaterWithout.
type FactoryLocalReview struct {
	// Cycles is the most rounds the loop runs (1 to MaxFactoryCycles).
	Cycles int `toml:"cycles"`
	// ExtraCycles is how many rounds past Cycles a converging loop runs by
	// itself (0 to MaxFactoryCycles; 0 turns them off): a round at the cap
	// that blocks goes on, its findings to the writer, while it has no P0 or
	// P1 finding, fewer blocking findings than the round before and a
	// verdict that does not block. The loop never counts more than
	// MaxFactoryCycles rounds.
	ExtraCycles int `toml:"extra_cycles"`
	// LaterWithout names the review roles that run in round 1 only.
	LaterWithout []string `toml:"later_without"`
	// SecondJudge says when a clean round of a Codex judge is followed by
	// one more round with the watch's judge_fallback in its place, once per
	// task: on a wide change (FactorySecondJudgeWide), always or never.
	SecondJudge string `toml:"second_judge"`
	// LeftBlocks makes the P3 defects a round leaves open (never its
	// simplifications) block the loop's exit as P0 to P2 ones do: the
	// writer gets them like any finding, and the loop ends clean only when
	// a round leaves none. Off by default: they are then listed under
	// KNOWN on the ready card, which sends them to the writer in one key.
	LeftBlocks bool `toml:"left_blocks"`
	// CapGoOn is how many times over a task's life a safe stop at the cap
	// goes on by itself, as your retry would (0 to MaxFactoryCapGoOn; 0
	// turns it off): the cap round has no P0 or P1, its verdict does not
	// block, and the writer declined nothing in the loop. Its findings go
	// to the writer and a fresh loop starts. A safe stop after them has the
	// writer fix the findings, and the stage passes once the factory's
	// checks pass on the fix, the ready card and the PR body naming them.
	CapGoOn int `toml:"cap_go_on"`
	// MaxRounds is the most local review rounds a task runs over its life
	// (0 to MaxFactoryMaxRounds; 0 turns the limit off), counting every
	// round: a fresh loop's after your retry, an extra round's, a go-on's.
	// At the end of a round that reaches it no round starts: a safe stop
	// (as CapGoOn's) passes the stage with the round's open findings left
	// for the ready card's KNOWN row, any other waits for you. A task past
	// it stops at the end of its round in flight.
	MaxRounds int `toml:"max_rounds"`
}

// FactoryRepo is a [[factory.repo]]: a repository the factory writes code
// in, with the copies of its checkout the tasks work in. The copies are a
// block of their own, never a second [[pool]] of the repository (Pool turns
// them into the Pool the slot code provisions).
type FactoryRepo struct {
	Repo string `toml:"repo"` // owner/name
	// Base is the branch tasks start from and the PR targets (default
	// master). The factory never merges into it.
	Base      string `toml:"base"`
	MainClone string `toml:"main_clone"`
	// Copies is the path of copy {n}; CopyName its name (default
	// factory{n}). Neither may render a name or path a [[pool]] renders.
	Copies   string `toml:"copies"`
	CopyName string `toml:"copy_name"`
	// MaxCopies is how many copies exist at most (default [factory]
	// max_active); MinFreeDiskGB the free disk a copy needs (default
	// [daemon] min_free_disk_gb).
	MaxCopies     int `toml:"max_copies"`
	MinFreeDiskGB int `toml:"min_free_disk_gb"`
	// FixCopies is how many copies of the repository are set apart for the
	// fixes of your PRs (0, the default: none, and a fix works in a per-PR
	// checkout without databases): apart from MaxCopies and from [factory]
	// max_active, and never a task's copy. They are copies MaxCopies+1 to
	// MaxCopies+FixCopies of CopyName and Copies, so with Redis offsets their
	// Redis needs more databases (RedisDatabases).
	FixCopies int `toml:"fix_copies"`
	// Setup, Teardown, PostCheckout and ResetDB are the commands of a
	// copy's life, as a [[pool]] has them.
	Setup        []string `toml:"setup"`
	Teardown     []string `toml:"teardown"`
	PostCheckout []string `toml:"post_checkout"`
	ResetDB      []string `toml:"reset_db"`
	// Installs run Run when Lock differs from the one the copy last
	// installed, or when the files Paths match differ from its last run's.
	Installs []FactoryInstall `toml:"installs"`
	// Server is the command that starts a copy's local server.
	Server string `toml:"server"`
	// Env is the copy's environment: {copy} (or {slot}) renders the copy's
	// name, {n} its number and {n*16} its Redis offset, and REDIS_DB_OFFSET,
	// when it is named, is copy n's n*16 whatever its value (the factory's
	// copies). Databases its databases, named like a pool's
	// (DatabaseSuffix).
	Env       map[string]string `toml:"env"`
	Databases []string          `toml:"databases"`
	CopyFiles []string          `toml:"copy_files"`
	StripEnv  []string          `toml:"strip_env"`
	// Services names the machine services the copies need, as a [[pool]]'s
	// does (Pool.Services). Set, it replaces the inference of the
	// repository's own: nil (unset) is the MySQL when Databases is set and
	// the Redis its env names when its copies use Redis offsets
	// (UsesRedis), [] none. Its repository's [[pool]]'s services join them.
	Services []string `toml:"services"`
	// Reviewer is the GitHub login the factory requests as the PR's
	// reviewer (milestone 2).
	Reviewer string          `toml:"reviewer"`
	Precheck FactoryPrecheck `toml:"precheck"`
	// PushAs is [factory] push_as for this repository alone: the App
	// identity its published branches are pushed as ("" = [factory]'s).
	PushAs string `toml:"push_as"`
	// ErrorSkill is the read-only error-tracker skill an investigator reads
	// the ticket's error through. GhostMarker is what a migration names the
	// environments with, where a person changes the table with gh-ost;
	// TableStats the file (relative to the checkout) that lists the size of
	// each table, and LargeTableRows the row count from which a table is
	// large (a change to it needs gh-ost or an online algorithm). Consoles
	// are the remote console commands that no factory command runs. None has
	// a default.
	ErrorSkill     string   `toml:"error_skill"`
	GhostMarker    string   `toml:"ghost_marker"`
	TableStats     string   `toml:"table_stats"`
	LargeTableRows int64    `toml:"large_table_rows"`
	Consoles       []string `toml:"consoles"`
	// PRBodySkill is the skill the judge writes a published PR's description
	// with, the team's own layout ("" = none: the factory's outline). It is
	// a skill's name, trimmed, one word; no default.
	PRBodySkill string `toml:"pr_body_skill"`
	// TitleFormat is the template of a PR's title, with {key} (the task's
	// issue key) and {title} (its title; the format must hold it once). A
	// task with no key gets its title alone. "" = DefaultFactoryTitleFormat
	// ("{key} {title}"); "[{key}] {title}" is what a repository that
	// requires "[ABC-123] Title" sets.
	TitleFormat string `toml:"title_format"`
	// Staging are the staging environments, in the order they are listed.
	Staging []FactoryStaging `toml:"staging"`
	// QA is [factory.repo.qa], how a qa stage looks at the change's pages in
	// the copy's own server; nil = no QA for the repository.
	QA *FactoryQA `toml:"qa"`
	// JiraMoves is what the factory does with the status of a task's own
	// Jira issue at the task's milestones: JiraOff (or "", the default)
	// nothing, JiraShadow plans each move (JiraMoveStart when the coding
	// stage begins, JiraMovePublished when the PR is published) from the
	// issue's status and transitions, records the plan beside your own
	// move, and writes nothing to Jira. "ask" and "auto" come after the
	// shadow week. JiraComment is the same for the issue's one comment of
	// the factory's (the PR and the task's state, at the start, the publish
	// and the merge): shadow writes it to the task's folder, never to Jira.
	JiraMoves         string          `toml:"jira_moves"`
	JiraMoveStart     FactoryJiraMove `toml:"jira_move_start"`
	JiraMovePublished FactoryJiraMove `toml:"jira_move_published"`
	JiraComment       string          `toml:"jira_comment"`
}

// FactoryJiraMove is one milestone's move of a task's Jira issue: the
// status To it goes to, from one of the statuses From (only a forward
// move: a status not in From is past it, and nothing moves). Names are
// Jira's, matched case aside.
type FactoryJiraMove struct {
	To   string   `toml:"to"`
	From []string `toml:"from"`
}

// The modes of a repository's jira_moves and jira_comment.
const (
	JiraOff    = "off"
	JiraShadow = "shadow"
)

// The milestones of a task at which the factory moves its Jira issue
// (FactoryRepo.JiraMove) and writes its comment: the coding stage begins,
// the PR is published, the PR is merged (the comment only).
const (
	JiraMilestoneStart     = "start"
	JiraMilestonePublished = "published"
	JiraMilestoneMerged    = "merged"
)

// JiraDoneNames are the status names a move's target may never have: the
// ones Jira's done category goes by. The config cannot read the site's
// workflow, so a done status of another name is refused when the move is
// planned (its transition's status category).
var JiraDoneNames = []string{"Done", "Closed", "Resolved", "Released"}

// JiraMovesShadow reports whether the factory plans the repository's Jira
// moves in shadow.
func (r FactoryRepo) JiraMovesShadow() bool { return r.JiraMoves == JiraShadow }

// JiraCommentShadow reports whether the factory writes the repository's
// Jira comment in shadow (to the task's folder, never to Jira).
func (r FactoryRepo) JiraCommentShadow() bool { return r.JiraComment == JiraShadow }

// JiraMove is the repository's move at milestone (JiraMilestoneStart or
// JiraMilestonePublished), its names trimmed, false when it has none.
func (r FactoryRepo) JiraMove(milestone string) (FactoryJiraMove, bool) {
	var m FactoryJiraMove
	switch milestone {
	case JiraMilestoneStart:
		m = r.JiraMoveStart
	case JiraMilestonePublished:
		m = r.JiraMovePublished
	}
	m = m.trimmed()
	return m, m.To != ""
}

// trimmed is m with its names trimmed of the spaces around them: a padded
// name stands for the name inside (Load trims them, and so does every use).
func (m FactoryJiraMove) trimmed() FactoryJiraMove {
	out := FactoryJiraMove{To: strings.TrimSpace(m.To)}
	if m.From != nil {
		out.From = make([]string, len(m.From))
		for i, f := range m.From {
			out.From[i] = strings.TrimSpace(f)
		}
	}
	return out
}

// Moves reports whether status (a name, trimmed, case aside) is one the
// move moves from.
func (m FactoryJiraMove) Moves(status string) bool {
	status = strings.TrimSpace(status)
	return slices.ContainsFunc(m.From, func(f string) bool { return strings.EqualFold(strings.TrimSpace(f), status) })
}

// FactoryQA is [factory.repo.qa]: what a qa stage needs to walk the pages a
// change shows. The factory starts the copy's server (the repository's
// Server, on the PORT of its Env), waits until URL answers Ready, and has
// the fx-qa walker look at the pages through the factory's own headless
// browser, for at most Cap.
type FactoryQA struct {
	// When reads the changed files on stdin and prints the user-facing ones,
	// one per line, in the copy (required): none printed, no QA; a failing
	// command means "cannot tell", never "nothing user-facing". It has 30
	// seconds: a quick filter of paths, which boots nothing.
	When string `toml:"when"`
	// URL is the copy's server as a browser reaches it, with {port} as its
	// port (required): "http://app.example.localhost:{port}". Its host is on
	// this Mac (LocalHost).
	URL string `toml:"url"`
	// Ready is the path whose 2xx or 3xx answer says the server is up
	// (default DefaultQAReady).
	Ready string `toml:"ready"`
	// Skill is the repository's QA skill, one word, that the walker reads
	// for its sign-in, test data and page conventions ("" = none).
	Skill string `toml:"skill"`
	// SignIn is one line that says how the walker signs in locally ("" =
	// none): never a password, but the env var that holds one.
	SignIn string `toml:"sign_in"`
	// Data is one line that names the local records the walker uses to
	// reach the change's pages (a seeded account, its site and campaigns)
	// and how it finds their ids ("" = none: the walker looks for itself).
	// Never a secret.
	Data string `toml:"data"`
	// ServerStop runs in the copy before the server's process group is
	// killed (such as "overmind kill"); "" = none.
	ServerStop string `toml:"server_stop"`
	// Boot is how long the server may take to answer Ready (default
	// DefaultQABoot), Cap how long one run may take in all, the boot
	// included (default DefaultQACap, at most MaxQACap).
	Boot Duration `toml:"boot"`
	Cap  Duration `toml:"cap"`
	// MaxPages is how many pages the walker captures at most (default
	// DefaultQAMaxPages, at most MaxQAPages); Fixes how many writer turns
	// QA's defects get before the task waits on you (default DefaultQAFixes,
	// at most MaxQAFixes).
	MaxPages int `toml:"max_pages"`
	Fixes    int `toml:"fixes"`
	// Attach is the command that uploads the images of a retake (the fix
	// lane's new screenshots of a PR description's stale ones) for a
	// repository whose uploads need a command of their own: an argv list,
	// never a shell line (the factory runs it with no shell), in the PR's
	// retake folder of the factory's state, not in a checkout (the fix copy
	// is let go once the walk ends): name the program by an absolute path,
	// ~/..., or a name on PATH. Unset (the default) means the factory runs
	// `gh pr edit <number> --repo <repo> --attach <path>#<token> ...` as your
	// login. Its contract:
	//   - an element {repo} or {number} inside an argument is replaced by
	//     owner/repo and the PR's number;
	//   - an element that is exactly {files} expands to one argument per
	//     image, each <path>#<token>, and no other placeholder is known;
	//   - the command uploads each file and appends to the PR description
	//     one line `![<token>](<uploaded URL>)` per file, as gh's --attach
	//     does when no body flag is given;
	//   - exit 0 means every file uploaded. The factory reads the
	//     description back either way and swaps the URLs in itself.
	Attach []string `toml:"attach"`
}

// The placeholders of FactoryQA.Attach: {repo} and {number} in an argument,
// and {files} as an element of its own.
const (
	attachRepo   = "{repo}"
	attachNumber = "{number}"
	attachFiles  = "{files}"
)

// attachPlaceholderRe finds a {placeholder} in an attach element: any
// braces with no brace inside.
var attachPlaceholderRe = regexp.MustCompile(`\{[^{}]*\}`)

// AttachArgs renders Attach for the PR numbered number of repo (owner/repo):
// {repo} and {number} replaced inside each argument, each element of exactly
// {files} one argument per file, in order (files are the caller's own
// arguments, each <path>#<token>). It returns nil when Attach is unset, and
// never changes Attach.
func (q FactoryQA) AttachArgs(repo string, number int, files []string) []string {
	if len(q.Attach) == 0 {
		return nil
	}
	fill := strings.NewReplacer(attachRepo, repo, attachNumber, strconv.Itoa(number))
	out := make([]string, 0, len(q.Attach)+len(files))
	for _, a := range q.Attach {
		if a == attachFiles {
			out = append(out, files...)
			continue
		}
		out = append(out, fill.Replace(a))
	}
	return out
}

// attachProblem is what is wrong with an Attach list ("" for nothing: an
// unset or empty list is fine): the first problem only, in this order. The
// program, its first element, is a word of its own; every placeholder is
// {repo}, {number} or {files}; {files} is an element of its own; and one
// element is exactly {files}.
func attachProblem(attach []string) string {
	if len(attach) == 0 {
		return ""
	}
	if first := attach[0]; first == "" || strings.ContainsFunc(first, unicode.IsSpace) {
		return fmt.Sprintf("qa.attach is an argv list, not a shell line: its first element %q must be the program alone, one word (one element for each argument after it)", first)
	}
	for _, a := range attach {
		for _, p := range attachPlaceholderRe.FindAllString(a, -1) {
			if p != attachRepo && p != attachNumber && p != attachFiles {
				return fmt.Sprintf("qa.attach element %q holds the placeholder %s: only %s, %s and %s are known", a, p, attachRepo, attachNumber, attachFiles)
			}
		}
	}
	for _, a := range attach {
		if a != attachFiles && strings.Contains(a, attachFiles) {
			return fmt.Sprintf("qa.attach element %q holds %s in a longer element: %s must be an element of its own", a, attachFiles, attachFiles)
		}
	}
	if !slices.Contains(attach, attachFiles) {
		return fmt.Sprintf("qa.attach has no %s element: the uploader gets the images as that one element (an argument for each image, <path>#<token>)", attachFiles)
	}
	return ""
}

// PageURL is the page at path of the copy whose server listens on port: URL
// with {port} rendered, then path, one slash between them whether path
// starts with one or not (so a path never runs into the port, where "@x"
// would make x the host).
func (q FactoryQA) PageURL(port int, path string) string {
	base := strings.ReplaceAll(q.URL, "{port}", strconv.Itoa(port))
	return strings.TrimSuffix(base, "/") + "/" + strings.TrimPrefix(path, "/")
}

// LocalHost reports whether host (a URL's hostname, without brackets or a
// port) names this Mac: localhost, a name under .localhost, 127.0.0.1 or
// ::1, case ignored.
func LocalHost(host string) bool {
	h := strings.ToLower(host)
	switch {
	case h == "localhost", h == "127.0.0.1", h == "::1":
		return true
	case strings.HasSuffix(h, ".localhost"):
		return len(h) > len(".localhost")
	}
	return false
}

// FactoryInstall is an `installs` entry of a repository: Run runs when the
// file Lock differs from the copy's last install, or, for an entry with
// Paths instead (pathspecs, a pool's schema_paths' rules), when the files
// they match at the copy's HEAD differ from its last run's: a build the
// code reads, such as webpack's manifest of its entry points.
type FactoryInstall struct {
	Lock  string   `toml:"lock"`
	Paths []string `toml:"paths"`
	Run   string   `toml:"run"`
}

// Name is how the entry is known in its record and its step: its Lock, or
// "paths " and its Paths joined by commas.
func (in FactoryInstall) Name() string {
	if len(in.Paths) > 0 {
		return "paths " + strings.Join(in.Paths, ",")
	}
	return in.Lock
}

// FactoryPrecheck is [factory.repo.precheck]: what runs after the writer's
// last commit and after each fix of the local review. A command takes
// {files} (the changed files, shell-quoted) and {base}; a migrations
// command also {version} (the digits a migration's file name starts with)
// and {file}, and runs once per migration the branch adds, or once per
// database of its folder with MigrationDatabases ({database}).
type FactoryPrecheck struct {
	Lint       []string `toml:"lint"`
	Specs      string   `toml:"specs"`
	Jest       string   `toml:"jest"`
	Migrations []string `toml:"migrations"`
	// MigrationDatabases maps a migration folder (MigrationFolder:
	// db/migrate, db/reporting_migrate, engines/<name>/db/migrate) to the
	// databases its migrations run on, by the names the application gives
	// them (primary, shard_1), as a multi-database Rails application needs:
	// it refuses a plain db:migrate:up there. With it, each migration's
	// Migrations commands run once for each database of its folder, in its
	// order, {database} its name, and every command must hold {database};
	// without it, only DefaultMigrationFolder's migrations run, once, and no
	// command may. A migration of a folder with no databases is not run: the
	// precheck, the ready card and the PR body name it.
	MigrationDatabases map[string][]string `toml:"migration_databases"`
	// Cap stops a precheck that runs this long (default DefaultPrecheckCap),
	// CapPerFile longer for each file of the change it checks (default
	// DefaultPrecheckCapPerFile; never above CapMax), CapMax at most
	// (default DefaultPrecheckCapMax, or Cap when that is longer; never
	// below Cap). A precheck its cap stops in the specs or jest goes on with
	// a note when nothing else failed; one it stops in the lint needs you.
	// The proof's spec runs and the precheck's migrations keep Cap alone;
	// the base run of its red specs grows from the red files the same way,
	// or gets twice the head's spec run when that is longer.
	Cap        Duration `toml:"cap"`
	CapPerFile Duration `toml:"cap_per_file"`
	CapMax     Duration `toml:"cap_max"`
	// SkipSpecsForKinds names the kinds of task whose precheck skips the
	// specs (a gem upgrade).
	SkipSpecsForKinds []string `toml:"skip_specs_for_kinds"`
}

// FactoryStaging is a `staging` entry of a repository: an environment with
// a branch the factory merges into after your approval. Name is also the
// GitHub deployment environment the deploys record; Branch is
// staging-<name> (StagingBranchPattern), never master, main, the base or
// production*. QA turns the factory's staging QA of the environment on and
// names the skill its walker reads for the repository's sign-in, data and
// page conventions only ("" = no QA); After the environment whose QA must
// pass first. URL is the environment's https:// address on the open
// internet (never this machine's), the one host the walker's pages may be
// on; SignIn the command (an absolute program, then its arguments, run with
// no shell) that signs the factory's own browser in with the env's QA
// account, outside any pane: it reads the account's secret itself
// (Keychain's security on a Mac, a 0600 file or secret-tool on Linux), so
// neither the secret nor its path is ever magnum's. Settle is how long
// after a deployment QA waits before it walks (DefaultStagingSettle when
// unset, at most MaxStagingSettle): Sidekiq and the caches catch up. Data
// is one line on the test data the walker makes, through the UI alone.
// Staging QA runs on an env only with QA, URL and SignIn set (QAOn); a QA
// without the other two loads with QA off there (StagingQAOff), while a URL
// or a SignIn that is set must be valid. Config.Stagings lists a
// repository's; internal/staging reads which PRs are live on them.
type FactoryStaging struct {
	Name   string   `toml:"name"`
	Branch string   `toml:"branch"`
	QA     string   `toml:"qa"`
	After  string   `toml:"after"`
	URL    string   `toml:"url"`
	SignIn []string `toml:"sign_in"`
	Settle Duration `toml:"settle"`
	Data   string   `toml:"data"`
}

// The bounds of a staging env's settle: the default when unset, and its
// most.
const (
	DefaultStagingSettle = 15 * time.Minute
	MaxStagingSettle     = 2 * time.Hour
)

// QAOn reports whether the factory walks env s for QA: its qa, url and
// sign_in are all set.
func (s FactoryStaging) QAOn() bool { return s.QA != "" && s.URL != "" && len(s.SignIn) > 0 }

// SettleFor is how long after a deployment of s QA waits before it walks:
// its settle, else DefaultStagingSettle.
func (s FactoryStaging) SettleFor() time.Duration {
	return cmp.Or(s.Settle.Duration, DefaultStagingSettle)
}

// Host is the host of s's URL, in lower case ("" for a URL that does not
// parse).
func (s FactoryStaging) Host() string {
	u, err := url.Parse(s.URL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// FactoryKind is a kind of task: the stages it runs, in order, and what its
// coding stage's proof needs (Proof): FactoryProofRed (the default, ""), a
// spec of the change that fails on the base and passes at the head (a bug,
// a feature), or FactoryProofGreen, its specs green at the head with no run
// on the base (a chore: the existing specs stay green).
type FactoryKind struct {
	Stages []FactoryStage `toml:"stages"`
	Proof  string         `toml:"proof"`
}

// RedRun reports whether the kind's proof needs its spec red on the base.
func (k FactoryKind) RedRun() bool { return k.Proof != FactoryProofGreen }

// The proofs a kind may name (FactoryKind.Proof).
const (
	FactoryProofRed   = "red"
	FactoryProofGreen = "green"
)

// FactoryStage is one stage of a kind of task. Its Type picks the code that
// runs it and which of the other fields it takes: an agents stage launches
// Roles in parallel and ends when its End fact holds; a gate waits until its
// Gate holds; a review stage runs the local review loop (End "clean"); a
// decision waits for your Decision; an effect does its Effect (End "pr").
// When "wide" skips the stage unless the plan touches 3 or more files, the
// database or security, and "narrow" skips it for such a plan: two stages,
// one of each, run one role on a wide plan and another on a narrow one (the
// built-in critic at xhigh, the narrow critic at high); only an agents
// stage takes one. Prompt, for an agents stage, is the prompt file every
// role of the stage gets in place of its own role's (a stage that asks a
// role for another file than its usual one, such as the judge's PR body);
// empty, each role's own.
type FactoryStage struct {
	Name     string   `toml:"name"`
	Type     string   `toml:"type"`
	Roles    []string `toml:"roles"`
	End      string   `toml:"end"`
	Gate     string   `toml:"gate"`
	Decision string   `toml:"decision"`
	Effect   string   `toml:"effect"`
	When     string   `toml:"when"`
	Prompt   string   `toml:"prompt"`
}

// The stage types, end facts, gates, decisions, effects and conditions a
// FactoryStage may name.
const (
	FactoryStageAgents   = "agents"
	FactoryStageGate     = "gate"
	FactoryStageReview   = "review"
	FactoryStageDecision = "decision"
	FactoryStageEffect   = "effect"
	FactoryStageQA       = "qa"

	FactoryEndFindings = "findings"
	FactoryEndReport   = "report"
	FactoryEndCritic   = "critic"
	FactoryEndProof    = "proof"
	FactoryEndClean    = "clean"
	FactoryEndPRBody   = "pr_body"
	FactoryEndPR       = "pr"
	FactoryEndQA       = "qa"

	FactoryGateNoOpenQuestions = "no_open_questions"
	FactoryGateReproduced      = "reproduced"

	FactoryDecisionReadyPush = "ready_push"

	FactoryEffectPublish = "publish"

	FactoryWhenWide   = "wide"
	FactoryWhenNarrow = "narrow"
)

// The values of [factory.local_review] second_judge: where the local
// review's second opinion runs (FactoryLocalReview.SecondJudge).
const (
	FactorySecondJudgeWide   = "wide"
	FactorySecondJudgeAlways = "always"
	FactorySecondJudgeNever  = "never"
)

// FactorySecondJudges are the values of [factory.local_review]
// second_judge, in the order the docs give.
var FactorySecondJudges = []string{FactorySecondJudgeWide, FactorySecondJudgeAlways, FactorySecondJudgeNever}

// FactoryStageTypes, FactoryEndFacts, FactoryGates, FactoryDecisions and
// FactoryEffects list what a stage may name, in the order the docs give.
var (
	FactoryStageTypes = []string{FactoryStageAgents, FactoryStageGate, FactoryStageReview, FactoryStageDecision, FactoryStageEffect, FactoryStageQA}
	FactoryEndFacts   = []string{FactoryEndFindings, FactoryEndReport, FactoryEndCritic, FactoryEndProof, FactoryEndClean, FactoryEndPRBody, FactoryEndPR, FactoryEndQA}
	FactoryGates      = []string{FactoryGateNoOpenQuestions, FactoryGateReproduced}
	FactoryDecisions  = []string{FactoryDecisionReadyPush}
	FactoryEffects    = []string{FactoryEffectPublish}
)

// Factory defaults that a repository without the key takes (expand), and
// the most rounds of the local review.
const (
	DefaultPrecheckCap   = 10 * time.Minute
	DefaultFactoryBase   = "master"
	DefaultFactoryCopies = "factory{n}"
	MaxFactoryCycles     = 10
	// MaxFactoryCapGoOn is the most [factory.local_review] cap_go_on takes.
	MaxFactoryCapGoOn = 5
	// MaxFactoryMaxRounds is the most [factory.local_review] max_rounds
	// takes.
	MaxFactoryMaxRounds = 30
	// DefaultPrecheckCapPerFile and DefaultPrecheckCapMax are how much a
	// precheck's cap grows per file of the change, and its most.
	DefaultPrecheckCapPerFile = 15 * time.Second
	DefaultPrecheckCapMax     = 30 * time.Minute
	// DefaultFactoryTitleFormat is the PR title of a repository that sets no
	// title_format (FactoryRepo.TitleFormat): the issue key, a space, then
	// the task's title.
	DefaultFactoryTitleFormat = "{key} {title}"
)

// The placeholders of a repository's title_format.
const (
	TitleKey   = "{key}"
	TitleTitle = "{title}"
)

// titlePlaceholder is a braced word of a title_format: only TitleKey and
// TitleTitle are placeholders, and any other would print its braces into
// every PR's title.
var titlePlaceholder = regexp.MustCompile(`\{[^{}]*\}`)

// The defaults and the limits of a repository's [factory.repo.qa]
// (FactoryQA).
const (
	DefaultQABoot     = 5 * time.Minute
	DefaultQACap      = 50 * time.Minute
	DefaultQAMaxPages = 12
	DefaultQAFixes    = 2
	DefaultQAReady    = "/"
	MaxQAPages        = 30
	MaxQAFixes        = 5
	MaxQACap          = 3 * time.Hour
)

// DefaultFixGoOn and MaxFixGoOn are the default and the most of [factory]
// fix_go_on.
const (
	DefaultFixGoOn = 2
	MaxFixGoOn     = 10
)

// The values of [factory] fix: the factory fixes your own PRs, or not yet.
const (
	FactoryFixOn  = "on"
	FactoryFixOff = "off"
)

// The values of [factory] past_answers: the questions gate answers from
// your past answers, records what it would have answered, or neither.
const (
	FactoryPastOn     = "on"
	FactoryPastShadow = "shadow"
	FactoryPastOff    = "off"
)

// FactoryAnswererRole is the factory's answerer ([[factory.role]]
// fx-answerer): the role that answers a question of the questions gate from
// your past answers ([factory] past_answers). It runs on Claude alone, with
// the Read and Write tools only; its prompt keeps it to the two files the
// factory writes for it and the one it writes, and nothing else does (those
// tools reach any path).
const FactoryAnswererRole = "fx-answerer"

// FactoryCallLiaisonRole is the call liaison ([[factory.role]]
// fx-call-liaison): the agent you talk with about the calls a PR's fixer
// left you, one per PR, in a folder of its own, never in the PR's copy
// (`magnum factory talk <owner/repo#N>`, T on a call card). It runs on
// Claude alone, with CallLiaisonTools, and the factory's runtime gives it a
// PreToolUse hook that lets its shell run nothing but `magnum fix <its PR>
// --decide`, the path the call card's own post takes.
const FactoryCallLiaisonRole = "fx-call-liaison"

// CallLiaisonTools are the built-in tools of the call liaison (Claude's
// --tools): reads, its shell (which its hook keeps to `magnum fix <its PR>
// --decide`) and the question dialog; no Write, Edit, web or agent tool.
// Its role denies every MCP tool too (--disallowedTools mcp__*), which
// --tools does not reach.
const CallLiaisonTools = "Read,Glob,Grep,Bash,AskUserQuestion"

// DefaultFixMaxActive is [factory] fix_max_active's default: 2 fix loops at
// once on the first day of the factory's fixes, raised after a clean day.
const DefaultFixMaxActive = 2

// FactoryFixerRole is the factory's fixer ([[factory.role]] fx-fixer): a
// fix role (Role.Fix), the only factory role that may carry an identity.
// It acts as the fix identity of the PR's watch (FactoryFixerFor).
const FactoryFixerRole = "fx-fixer"

// FactoryStagingWalkerRole is the staging walker: magnum's walker in a
// staging mode, which staging QA asks beside a published task's liaison to
// walk the PR's head on a staging environment (internal/factory's
// staging_qa.go). No stage names it.
const FactoryStagingWalkerRole = "fx-qa-staging"

// FactoryRetakeWalkerRole is the retake walker: the local walker's twin,
// which the fix lane asks, at the end of a fix loop, to capture the pages of
// the images in a PR description that the fixer's commits made stale, on the
// copy's own server (internal/factory's retake). No stage names it.
const FactoryRetakeWalkerRole = "fx-qa-retake"

// stagingWalkerDenied are the tools the staging walker's role is denied:
// every MCP tool, open and osascript (bare and by their paths), and
// Keychain's security and Linux's secret-tool, so the walker reaches no
// secret store; each walk adds the env's sign-in command, its file and
// the sign-in's output.
const stagingWalkerDenied = "mcp__*,Bash(open:*),Bash(/usr/bin/open:*),Bash(osascript:*),Bash(/usr/bin/osascript:*)," +
	"Bash(security:*),Bash(/usr/bin/security:*),Bash(secret-tool:*),Bash(/usr/bin/secret-tool:*)"

// QAReportsPath is the absolute folder the staging QA walks' PDF reports
// are copied to ([factory] qa_reports_dir), a leading ~/ expanded to home;
// false for none: the key is empty, or it starts with ~/ and home is not
// absolute (a path validation refuses is never one either).
func (f Factory) QAReportsPath(home string) (string, bool) {
	p := strings.TrimSpace(f.QAReportsDir)
	switch {
	case strings.HasPrefix(p, "~/"):
		if !filepath.IsAbs(home) {
			return "", false
		}
		return filepath.Join(home, p[2:]), true
	case filepath.IsAbs(p):
		return filepath.Clean(p), true
	}
	return "", false
}

// Fixes reports whether the factory fixes your own PRs ([factory] fix =
// "on").
func (f Factory) Fixes() bool { return f.Fix == FactoryFixOn }

// FactoryFixerFor is the factory's fixer (FactoryFixerRole) for the PRs of
// watch w, as FixRoleFor resolves magnum's fix role: it acts as w's
// fix_identity when the watch sets one, else as the identity the role
// names, else as w's poll identity (its identity when it has none); a nil
// w keeps the role's. ok is false when no fixer role is configured.
func (c *Config) FactoryFixerFor(w *Watch) (Role, bool) {
	r, ok := c.FactoryRole(FactoryFixerRole)
	if !ok || !r.Fix {
		return Role{}, false
	}
	switch {
	case w == nil:
	case w.FixIdentity != "":
		r.Identity = w.FixIdentity
	case r.Identity == "":
		r.Identity = cmp.Or(w.PollIdentity, w.Identity)
	}
	return r, true
}

// DefaultFactoryBrowsers are the browsers the factory starts for QA when
// [factory] browser names none: the first that exists, by its path (a
// Mac's); DefaultFactoryBrowserNames come after them.
var DefaultFactoryBrowsers = []string{
	"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
	"/Applications/Chromium.app/Contents/MacOS/Chromium",
}

// DefaultFactoryBrowserNames are the Chrome and Chromium commands a Linux
// distribution installs: after DefaultFactoryBrowsers, the first of them
// found on the daemon's PATH, in order.
var DefaultFactoryBrowserNames = []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"}

// DefaultFactory returns the built-in [factory] values, the ones
// config.defaults.toml writes out (TestFactoryGoDefaultsEqualTheEmbeddedFile
// holds the two together). The roles are not normalized: Normalize does.
func DefaultFactory() Factory {
	return Factory{
		MaxActive:      3,
		MemoryGateSwap: 80,
		HeavyStages:    1,
		HerdrSession:   "factory",
		SystemdUnit:    systemd.DefaultFactoryUnit,
		Observe:        Duration{5 * time.Second},
		Poll:           Duration{45 * time.Second},
		HumanCooldown:  Duration{15 * time.Minute},
		ParkIdleAfter:  Duration{15 * time.Minute},
		Sensitive:      []string{"Gemfile.lock", ".github/workflows/**", "config/**"},
		LocalReview:    FactoryLocalReview{Cycles: 3, ExtraCycles: 2, CapGoOn: 2, MaxRounds: 8, LaterWithout: []string{RoleClaudeSimplify}, SecondJudge: FactorySecondJudgeWide},
		Heartbeat:      FactoryHeartbeat{Enabled: true},
		FindingVerdict: FactoryFindingVerdict{Timeout: Duration{4 * time.Minute}, Prompt: "finding-verdict.md",
			Command: []string{"claude", "-p", "--model", "opus", "--effort", "medium", "--tools", "", "--no-session-persistence", "--safe-mode", "--strict-mcp-config"}},
		Roles: DefaultFactoryRoles(),
		CodexFallback: map[string]string{"fx-cause": "fx-cause-claude", "fx-critic": "fx-critic-claude", "fx-critic-narrow": "fx-critic-claude",
			"fx-points-codex": "fx-points"},
		Kinds:          DefaultFactoryKinds(),
		KindByJiraType: map[string]string{"Bug": "bug", "Story": "feature", "Task": "chore"},
		KindWords: map[string][]string{
			"bug":     {"bug", "fix", "broken", "crash", "error", "regression", "fails"},
			"feature": {"add", "feature", "implement", "support", "new"},
			"chore":   {"upgrade", "bump", "dependency", "gem", "rename", "cleanup", "refactor"},
		},
		ProvisionalLoneAnswer: true,
		PastAnswers:           FactoryPastOn,
		FixGoOn:               DefaultFixGoOn,
		Fix:                   FactoryFixOff,
		FixMaxActive:          DefaultFixMaxActive,
		FixLocalReview:        true,
	}
}

// DefaultFactoryRoles are the factory's built-in agents. The prompts are the
// factory-*.md files of package prompts.
func DefaultFactoryRoles() []Role {
	const (
		investigate = 40 * time.Minute
		short       = 30 * time.Minute
	)
	return []Role{
		{Name: "fx-repro", Kind: KindClaude, Effort: "high", Prompt: "factory-repro.md", Timeout: Duration{investigate},
			Why: "show the bug with a failing spec", Doing: "reproducing it"},
		{Name: "fx-cause", Kind: KindCodex, Effort: "high", Prompt: "factory-cause.md", Timeout: Duration{investigate},
			Why: "find the cause on its own, apart from the others", Doing: "finding the cause"},
		{Name: "fx-cause-claude", Kind: KindClaude, Effort: "high", Prompt: "factory-cause.md", Timeout: Duration{investigate},
			Why: "find the cause on its own, apart from the others", Doing: "finding the cause"},
		{Name: "fx-history", Kind: KindClaude, Effort: "medium", Prompt: "factory-history.md", Timeout: Duration{short},
			Why: "how the code changed, and why", Doing: "reading the history"},
		// fx-points's one recorded run took 19 minutes at high: an hour leaves an xhigh run room.
		{Name: "fx-points", Kind: KindClaude, Effort: "high", Prompt: "factory-points.md", Timeout: Duration{time.Hour},
			Why: "test each point of the ticket against the code", Doing: "checking the ticket's points"},
		// fx-points' twin on Codex, a trial on 5 feature tasks: a second model reads the ticket's points on its own.
		{Name: "fx-points-codex", Kind: KindCodex, Effort: "high", Prompt: "factory-points.md", Timeout: Duration{time.Hour},
			Why: "test the ticket's points on its own, a second model's reading", Doing: "checking the points a second time"},
		{Name: "fx-scope", Kind: KindClaude, Effort: "high", Prompt: "factory-scope.md", Timeout: Duration{investigate},
			Why: "find every place the chore touches", Doing: "finding what it touches"},
		{Name: "fx-critic", Kind: KindCodex, Effort: "xhigh", Prompt: "factory-critic.md", Timeout: Duration{short},
			Why: "read the plan as a critic and ask what it missed", Doing: "criticizing the plan"},
		{Name: "fx-critic-narrow", Kind: KindCodex, Effort: "high", Prompt: "factory-critic.md", Timeout: Duration{short},
			Why: "read the plan as a critic and ask what it missed", Doing: "criticizing the plan"},
		{Name: "fx-critic-claude", Kind: KindClaude, Effort: "high", Prompt: "factory-critic.md", Timeout: Duration{short},
			Why: "read the plan as a critic and ask what it missed", Doing: "criticizing the plan"},
		{Name: "fx-judge", Kind: KindClaude, Model: "opus", Effort: "xhigh", Prompt: "factory-judge.md", Timeout: Duration{45 * time.Minute},
			Why: "merge the findings into one report and the questions", Doing: "weighing the findings"},
		{Name: "fx-writer", Kind: KindClaude, Model: "opus", Effort: "high", Prompt: "factory-writer.md", Timeout: Duration{90 * time.Minute},
			Why: "write the change, test first", Doing: "writing the change"},
		// The walker drives the factory's Chrome through the agent-browser CLI alone: no Claude in Chrome (your
		// browser and its logins, whatever your setting) and no MCP tool (the kind's mcp_strict keeps your servers
		// out). The rules block open and osascript as bare commands and by their /usr/bin paths, but not inside
		// `sh -c` or an interpreter; there the factory's shims, which the walker's CLAUDE_ENV_FILE puts first on
		// each Bash command's PATH, refuse them, and only a program that runs /usr/bin/open by its path is past both.
		{Name: "fx-qa", Kind: KindClaude, Effort: "high", Prompt: "factory-qa.md", Timeout: Duration{35 * time.Minute},
			Args: []string{"--no-chrome", "--disallowedTools=mcp__*,Bash(open:*),Bash(/usr/bin/open:*),Bash(osascript:*),Bash(/usr/bin/osascript:*)"},
			Why:  "look at the changed pages in a browser, in the states the ticket names", Doing: "walking the pages"},
		// The staging walker (FactoryStagingWalkerRole): no stage names it, staging QA starts it beside the task's liaison
		// with the factory's Chrome already signed in; it may reach no keychain or secret store either, and each walk denies
		// it the env's sign_in command, its file and the sign-in's output too, by their paths; its pane's PATH starts
		// with the factory's shims of security and secret-tool, which refuse.
		{Name: FactoryStagingWalkerRole, Kind: KindClaude, Effort: "high", Prompt: "factory-qa-staging.md", Timeout: Duration{50 * time.Minute},
			Args: []string{"--no-chrome", "--disallowedTools=" + stagingWalkerDenied},
			Why:  "walk the change on a staging environment, each acceptance check a row", Doing: "walking a staging"},
		// The retake walker (FactoryRetakeWalkerRole): the local walker's twin and its fences, for the fix lane's retake of a
		// PR description's screenshots on the fix copy's server; no stage names it, and it never reads the PR's text.
		{Name: FactoryRetakeWalkerRole, Kind: KindClaude, Effort: "high", Prompt: "factory-qa-retake.md", Timeout: Duration{35 * time.Minute},
			Args: []string{"--no-chrome", "--disallowedTools=mcp__*,Bash(open:*),Bash(/usr/bin/open:*),Bash(osascript:*),Bash(/usr/bin/osascript:*)"},
			Why:  "capture the pages of a PR description's stale screenshots again, in the states they show", Doing: "retaking screenshots"},
		// The liaison talks with you about a task; no stage names it. It asks you itself (AskUserQuestion), so
		// magnum leaves its dialogs to you.
		{Name: "fx-liaison", Kind: KindClaude, Effort: "high", Prompt: "factory-liaison.md", Timeout: Duration{24 * time.Hour},
			OnPermissionPrompt: PermissionWait,
			Why:                "talk with you about the task: ask its questions, explain, act on your word", Doing: "talking with you"},
		// The call liaison (FactoryCallLiaisonRole) talks with you about the calls a PR's fixer left you; no stage
		// names it. Claude alone: its fences are Claude's, the tools below and the PreToolUse hook the runtime gives
		// it (`magnum factory call-guard`), which lets its shell run nothing but `magnum fix <its PR> --decide`.
		{Name: FactoryCallLiaisonRole, Kind: KindClaude, Effort: "high", Prompt: "factory-call-liaison.md", Timeout: Duration{24 * time.Hour},
			OnPermissionPrompt: PermissionWait, Args: []string{"--tools", CallLiaisonTools, "--disallowedTools", "mcp__*"},
			Why:   "talk with you about the calls a PR's fixer left you: explain them, post your decision on your word",
			Doing: "talking with you about a call"},
		// The answerer of the questions gate from your past answers (FactoryAnswererRole): no stage names it, the
		// gate asks it one short turn in the task's folder, never the copy, with Read and Write alone.
		{Name: FactoryAnswererRole, Kind: KindClaude, Effort: "high", Prompt: "factory-answer.md", Timeout: Duration{5 * time.Minute},
			Args: []string{"--tools", "Read,Write"},
			Why:  "answer a question from your past answers, citing one, or leave it to you", Doing: "answering from your past answers"},
		// The fixer of your own PRs (FactoryFixerRole): magnum's fix role moved into the factory, with its prompt and
		// skill. No stage names it; the fix lane starts it, as the fix identity of the PR's watch (FactoryFixerFor).
		{Name: FactoryFixerRole, Kind: KindClaude, Fix: true, Model: "opus", Effort: "high", Skill: DefaultFixSkill, Prompt: DefaultFixPrompt,
			Timeout: Duration{60 * time.Minute},
			Why:     "fix what is open on your PR, push it and answer its threads", Doing: "fixing the PR"},
	}
}

// notchFixedFactoryRoles are the built-in factory roles whose effort no spend
// level's notch moves (factoryNotchRoles): a history summary gains little
// from xhigh. A level's table still sets them, as it sets any role.
var notchFixedFactoryRoles = []string{"fx-history"}

// factoryNotchRoles are the built-in factory roles the spend level's notch
// reaches (applySpend's built-ins): all but notchFixedFactoryRoles.
func factoryNotchRoles() []Role {
	return slices.DeleteFunc(DefaultFactoryRoles(), func(r Role) bool { return slices.Contains(notchFixedFactoryRoles, r.Name) })
}

// DefaultFactoryKinds are the built-in kinds of task. They differ in what
// investigates (the bug's reproducer, cause and history, the feature's
// points, read by fx-points and its Codex twin, the chore's scope) and in
// the bug's gate on a reproduction; the rest is the same: a judge, a critic
// for every plan (fx-critic for a wide one, fx-critic-narrow for a narrow
// one), one batch of questions, the writer, the local review, visual QA of
// the change's pages (a repository without [factory.repo.qa] skips it), the
// PR body, your decision, and the publish that only the decision leads to.
func DefaultFactoryKinds() map[string]FactoryKind {
	kind := func(investigators []string, gates ...FactoryStage) FactoryKind {
		stages := []FactoryStage{
			{Name: "investigate", Type: FactoryStageAgents, Roles: investigators, End: FactoryEndFindings},
			{Name: "judge", Type: FactoryStageAgents, Roles: []string{"fx-judge"}, End: FactoryEndReport},
			{Name: "critic", Type: FactoryStageAgents, Roles: []string{"fx-critic"}, End: FactoryEndCritic, When: FactoryWhenWide},
			{Name: "narrow_critic", Type: FactoryStageAgents, Roles: []string{"fx-critic-narrow"}, End: FactoryEndCritic, When: FactoryWhenNarrow},
			{Name: "questions", Type: FactoryStageGate, Gate: FactoryGateNoOpenQuestions},
		}
		stages = append(stages, gates...)
		return FactoryKind{Stages: append(stages,
			FactoryStage{Name: "coding", Type: FactoryStageAgents, Roles: []string{"fx-writer"}, End: FactoryEndProof},
			FactoryStage{Name: "local_review", Type: FactoryStageReview, End: FactoryEndClean},
			FactoryStage{Name: "qa", Type: FactoryStageQA, Roles: []string{"fx-qa"}, End: FactoryEndQA},
			FactoryStage{Name: "pr_body", Type: FactoryStageAgents, Roles: []string{"fx-judge"}, End: FactoryEndPRBody, Prompt: "factory-pr-body.md"},
			FactoryStage{Name: "ready", Type: FactoryStageDecision, Decision: FactoryDecisionReadyPush},
			FactoryStage{Name: "publish", Type: FactoryStageEffect, Effect: FactoryEffectPublish, End: FactoryEndPR},
		)}
	}
	chore := kind([]string{"fx-scope"})
	chore.Proof = FactoryProofGreen // its specs stay green: no red run on the base
	return map[string]FactoryKind{
		"bug":     kind([]string{"fx-repro", "fx-cause", "fx-history"}, FactoryStage{Name: "reproduction", Type: FactoryStageGate, Gate: FactoryGateReproduced}),
		"feature": kind([]string{"fx-points", "fx-points-codex"}),
		"chore":   chore,
	}
}

// FactoryRepo returns the [[factory.repo]] for owner/name (case ignored).
func (c *Config) FactoryRepo(full string) (FactoryRepo, bool) {
	for _, r := range c.Factory.Repos {
		if strings.EqualFold(r.Repo, full) {
			return r, true
		}
	}
	return FactoryRepo{}, false
}

// FactoryPushAs is the App identity the publish of repository full
// pushes its branch as: its [[factory.repo]]'s push_as, else [factory]
// push_as; "" pushes as you.
func (c *Config) FactoryPushAs(full string) string {
	r, _ := c.FactoryRepo(full)
	return cmp.Or(r.PushAs, c.Factory.PushAs)
}

// FactoryRole returns the factory role named name (an exact name: a factory
// role takes no alias).
func (c *Config) FactoryRole(name string) (Role, bool) {
	for _, r := range c.Factory.Roles {
		if r.Name == name {
			return r, true
		}
	}
	return Role{}, false
}

// copyCount is how many copies the repository may have: max_copies for the
// tasks and fix_copies past them for the fixes (numbered max_copies+1 on).
func (r FactoryRepo) copyCount() int { return r.MaxCopies + max(r.FixCopies, 0) }

// RedisDBsPerCopy is how many Redis databases a factory copy has: copy n's
// start at its Redis offset, n × RedisDBsPerCopy ({n*16} in its env, and
// RedisOffsetEnv).
const RedisDBsPerCopy = 16

// RedisOffsetEnv is the variable of a [[factory.repo]]'s env that copy n
// gets its Redis offset in whatever the value; the factory flushes the
// copy's databases from that offset at each claim.
const RedisOffsetEnv = "REDIS_DB_OFFSET"

// UsesRedis reports whether the repository's copies use Redis offsets:
// its env names RedisOffsetEnv or renders {n*16}.
func (r FactoryRepo) UsesRedis() bool {
	if _, ok := r.Env[RedisOffsetEnv]; ok {
		return true
	}
	for _, v := range r.Env {
		if strings.Contains(v, "{n*16}") {
			return true
		}
	}
	return false
}

// RedisDatabases is how many databases the Redis of the repository's
// copies must have: its highest copy's offset plus RedisDBsPerCopy, that is
// (max_copies + fix_copies + 1) × 16, since copy n's databases start at
// n × 16 and the fix copies are numbered past the tasks'. 0 when its copies
// use no Redis offset (UsesRedis).
func (r FactoryRepo) RedisDatabases() int {
	if !r.UsesRedis() {
		return 0
	}
	return (r.copyCount() + 1) * RedisDBsPerCopy
}

// LastCopy is the number of the repository's highest copy, its last fix
// copy or else its last task copy: max_copies + fix_copies.
func (r FactoryRepo) LastCopy() int { return r.copyCount() }

// CopyEnv is copy n's environment: the repository's env with {copy} and
// {slot} as the copy's name, {n} as its number and {n*16} as its Redis
// offset (n × RedisDBsPerCopy), and RedisOffsetEnv, when the env names it,
// that offset whatever the env's value. A new map.
func (r FactoryRepo) CopyEnv(n int) map[string]string {
	name := r.Pool().Slot(n)
	offset := strconv.Itoa(n * RedisDBsPerCopy)
	rep := strings.NewReplacer("{copy}", name, "{slot}", name, "{n*16}", offset, "{n}", strconv.Itoa(n))
	env := make(map[string]string, len(r.Env))
	for k, v := range r.Env {
		env[k] = rep.Replace(v)
	}
	if _, ok := env[RedisOffsetEnv]; ok {
		env[RedisOffsetEnv] = offset
	}
	return env
}

// Pool is the repository's copies as the Pool the slot code provisions:
// slots named CopyName at Copies, at most MaxCopies of them, none kept
// ready (Min 0), the commands and databases the repository sets. The
// slices and the map are copies.
func (r FactoryRepo) Pool() Pool {
	return Pool{
		Repo:            r.Repo,
		MainClone:       r.MainClone,
		SlotName:        r.CopyName,
		SlotPath:        r.Copies,
		Base:            r.Base,
		Max:             r.MaxCopies,
		IdleRemoveAfter: Duration{DefaultIdleRemoveAfter},
		MinFreeDiskGB:   r.MinFreeDiskGB,
		CopyFiles:       slices.Clone(r.CopyFiles),
		StripEnv:        slices.Clone(r.StripEnv),
		Setup:           slices.Clone(r.Setup),
		Teardown:        slices.Clone(r.Teardown),
		ResetDB:         slices.Clone(r.ResetDB),
		PostCheckout:    slices.Clone(r.PostCheckout),
		Databases:       slices.Clone(r.Databases),
		Env:             maps.Clone(r.Env),
	}
}

// mergeFactory finishes overlayFactory. overlaySection has replaced every key
// the layer defines (src, with metadata md and rawRoles its [[factory.role]]
// tables as written) in c.Factory, whole; prev is c.Factory as it was. The
// repositories are appended, the roles override by name key by key, the kinds
// of task by name, the three tables entry by entry, and [factory.local_review]
// key by key. See Factory. The keys a role block of a layer that is not the
// embedded defaults (builtin) sets are the operator's (factorySet): the
// spend level's notch leaves them alone (buildPipeline).
func (c *Config) mergeFactory(md toml.MetaData, prev, src Factory, rawRoles []map[string]any, builtin bool) {
	f := &c.Factory
	f.Repos = append(slices.Clone(prev.Repos), src.Repos...)
	roles := prev.Roles
	for i, r := range src.Roles {
		if !builtin && i < len(rawRoles) {
			if c.factorySet == nil {
				c.factorySet = map[string]map[string]bool{}
			}
			markKeys(c.factorySet, r.Name, rawRoles[i])
		}
		if j := slices.IndexFunc(roles, func(x Role) bool { return x.Name == r.Name }); j >= 0 {
			roles[j] = mergeRole(roles[j], r, rawRoles, i)
		} else {
			roles = append(roles, mergeRole(Role{}, r, rawRoles, i))
		}
	}
	f.Roles = roles
	f.Kinds = mergedMap(prev.Kinds, src.Kinds)
	f.CodexFallback = mergedMap(prev.CodexFallback, src.CodexFallback)
	maps.DeleteFunc(f.CodexFallback, func(_, fallback string) bool { return fallback == "" })
	f.KindByJiraType = mergedMap(prev.KindByJiraType, src.KindByJiraType)
	f.KindWords = mergedMap(prev.KindWords, src.KindWords)
	f.LocalReview = prev.LocalReview
	mergeDefined(reflect.ValueOf(&f.LocalReview).Elem(), reflect.ValueOf(src.LocalReview), nil, func(p []string) bool {
		return md.IsDefined(append([]string{"factory", "local_review"}, p...)...)
	})
	f.Heartbeat = prev.Heartbeat
	mergeDefined(reflect.ValueOf(&f.Heartbeat).Elem(), reflect.ValueOf(src.Heartbeat), nil, func(p []string) bool {
		return md.IsDefined(append([]string{"factory", "heartbeat"}, p...)...)
	})
	f.FindingVerdict = prev.FindingVerdict
	mergeDefined(reflect.ValueOf(&f.FindingVerdict).Elem(), reflect.ValueOf(src.FindingVerdict), nil, func(p []string) bool {
		return md.IsDefined(append([]string{"factory", "finding_verdict"}, p...)...)
	})
}

// mergedMap is base with the entries of over set on top, in a new map.
func mergedMap[K comparable, V any](base, over map[K]V) map[K]V {
	out := maps.Clone(base)
	if out == nil {
		out = map[K]V{}
	}
	maps.Copy(out, over)
	return out
}

// readFactoryRoles reads the [[factory.role]] tables of a layer as written
// (their key sets are what a role overrides): from data, or from file when
// data is nil. nil when the layer writes none.
func readFactoryRoles(file string, data []byte, md toml.MetaData) ([]map[string]any, error) {
	if !md.IsDefined("factory", "role") {
		return nil, nil
	}
	var raw struct {
		Factory struct {
			Role []map[string]any `toml:"role"`
		} `toml:"factory"`
	}
	var err error
	if data != nil {
		_, err = toml.Decode(string(data), &raw)
	} else {
		_, err = toml.DecodeFile(file, &raw)
	}
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", file, err)
	}
	return raw.Factory.Role, nil
}

// expandFactory resolves ~ in the factory's paths and fills the defaults of
// each repository (Load only: it runs after the layers merged).
func (c *Config) expandFactory() {
	f := &c.Factory
	f.HerdrSocket = paths.Expand(f.HerdrSocket)
	f.Browser = paths.Expand(f.Browser)
	for i := range f.Repos {
		r := &f.Repos[i]
		r.MainClone = paths.Expand(r.MainClone)
		r.PRBodySkill = strings.TrimSpace(r.PRBodySkill)
		r.JiraMoveStart, r.JiraMovePublished = r.JiraMoveStart.trimmed(), r.JiraMovePublished.trimmed()
		if r.Base == "" {
			r.Base = DefaultFactoryBase
		}
		if r.CopyName == "" {
			r.CopyName = DefaultFactoryCopies
		}
		if r.MaxCopies == 0 {
			r.MaxCopies = f.MaxActive
		}
		if r.MinFreeDiskGB == 0 {
			r.MinFreeDiskGB = c.Daemon.MinFreeDiskGB
		}
		if r.Precheck.Cap.Duration == 0 {
			r.Precheck.Cap = Duration{DefaultPrecheckCap}
		}
		if r.Precheck.CapPerFile.Duration == 0 {
			r.Precheck.CapPerFile = Duration{DefaultPrecheckCapPerFile}
		}
		if r.Precheck.CapMax.Duration == 0 { // a cap above the default's is its own most
			r.Precheck.CapMax = Duration{max(DefaultPrecheckCapMax, r.Precheck.Cap.Duration)}
		}
		if r.QA != nil {
			q := *r.QA // the layer's block stays as it was decoded
			q.expand()
			r.QA = &q
		}
		r.Staging = slices.Clone(r.Staging) // a layer's entries stay as they were decoded
		for j := range r.Staging {
			s := &r.Staging[j]
			s.QA, s.URL, s.Data = strings.TrimSpace(s.QA), strings.TrimSpace(s.URL), strings.TrimSpace(s.Data)
			if len(s.SignIn) > 0 {
				s.SignIn = slices.Clone(s.SignIn)
				s.SignIn[0] = paths.Expand(s.SignIn[0])
			}
		}
	}
}

// expand fills the defaults of the keys a [factory.repo.qa] leaves out,
// trims the skill and expands the home of attach's program.
func (q *FactoryQA) expand() {
	q.Skill = strings.TrimSpace(q.Skill)
	if len(q.Attach) > 0 { // the program takes your home, as a staging sign_in's does; a layer's list stays as decoded
		q.Attach = slices.Clone(q.Attach)
		q.Attach[0] = paths.Expand(q.Attach[0])
	}
	if q.Ready == "" {
		q.Ready = DefaultQAReady
	}
	if q.Boot.Duration == 0 {
		q.Boot = Duration{DefaultQABoot}
	}
	if q.Cap.Duration == 0 {
		q.Cap = Duration{DefaultQACap}
	}
	if q.MaxPages == 0 {
		q.MaxPages = DefaultQAMaxPages
	}
	if q.Fixes == 0 {
		q.Fixes = DefaultQAFixes
	}
}

var (
	factoryNameRe  = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	factoryStageRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	herdrSessionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// validateFactory checks [factory] always (a base file or a test may run
// the factory whatever the repositories say): the limits, the intervals, the
// local review, each role, the codex fallbacks, each kind of task and its
// stages, the pickers of a kind, and each repository with its copies, its
// precheck and its staging environments.
func (c *Config) validateFactory() []error {
	f := c.Factory
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if f.MaxActive < 1 {
		bad("factory.max_active must be at least 1, got %d", f.MaxActive)
	}
	if f.MemoryGateSwap < 0 || f.MemoryGateSwap > 100 {
		bad("factory.memory_gate_swap must be between 0 (no gate) and 100 percent, got %d", f.MemoryGateSwap)
	}
	if f.HeavyStages < 1 {
		bad("factory.heavy_stages must be at least 1, got %d", f.HeavyStages)
	}
	if f.FixGoOn < 0 || f.FixGoOn > MaxFixGoOn {
		bad("factory.fix_go_on must be between 0 (off) and %d, got %d", MaxFixGoOn, f.FixGoOn)
	}
	if f.HerdrSocket != "" && !filepath.IsAbs(f.HerdrSocket) {
		bad("factory.herdr_socket must be absolute after expansion (or empty for the session's own socket): %s", f.HerdrSocket)
	}
	if f.Browser != "" && !filepath.IsAbs(f.Browser) {
		bad("factory.browser must be absolute after expansion (or empty for the first of %s that exists, else of %s on the PATH): %s",
			strings.Join(DefaultFactoryBrowsers, ", "), strings.Join(DefaultFactoryBrowserNames, ", "), f.Browser)
	}
	if p := strings.TrimSpace(f.QAReportsDir); p != "" && !filepath.IsAbs(p) && !strings.HasPrefix(p, "~/") {
		bad("factory.qa_reports_dir must be an absolute path or start with ~/ (or be empty for no copy of the QA reports): %s", f.QAReportsDir)
	}
	if !herdrSessionRe.MatchString(f.HerdrSession) {
		bad("factory.herdr_session %q must be a session name (letters, digits, . _ -)", f.HerdrSession)
	}
	if !systemd.ValidUnitName(f.SystemdUnit) {
		bad("factory.systemd_unit %q must be a service unit's name (letters, digits, : _ . @ -, ending in .service)", f.SystemdUnit)
	}
	for _, d := range []struct {
		key string
		v   time.Duration
	}{{"observe", f.Observe.Duration}, {"poll", f.Poll.Duration}} {
		if d.v <= 0 {
			bad("factory.%s must be positive, got %s", d.key, d.v)
		}
	}
	if d := f.HumanCooldown.Duration; d < 0 {
		bad("factory.human_cooldown must not be negative, got %s", d)
	}
	if p := f.ParkIdleAfter.Duration; p != 0 && p < time.Minute {
		bad("factory.park_idle_after must be 0 (off) or at least 1m, got %s", p)
	}
	for _, g := range f.Sensitive {
		if err := ValidatePathGlob(g); err != nil {
			bad("factory.sensitive entry %q: %v", g, err)
		}
	}
	errs = append(errs, f.LocalReview.validate()...)
	errs = append(errs, f.Heartbeat.validate()...)
	errs = append(errs, f.FindingVerdict.validate()...)
	errs = append(errs, c.validateFactoryRoles()...)
	errs = append(errs, c.validateFactoryKinds()...)
	errs = append(errs, c.validateFactoryPickers()...)
	errs = append(errs, c.validateFactoryRepos()...)
	errs = append(errs, c.validateFactoryPushAs()...)
	errs = append(errs, c.validateFactoryFix()...)
	errs = append(errs, c.validatePastAnswers()...)
	errs = append(errs, c.validateWalkers()...)
	errs = append(errs, c.validateCallLiaison()...)
	return errs
}

// validateCallLiaison checks the call liaison (FactoryCallLiaisonRole):
// a role of the claude kind, whose fences (--tools, the PreToolUse hook the
// runtime gives it) are Claude's, with no codex_fallback entry, which would
// say it may run elsewhere, unfenced. A config without the role loads: T on
// a call card then says the factory has none.
func (c *Config) validateCallLiaison() []error {
	r, ok := c.FactoryRole(FactoryCallLiaisonRole)
	switch {
	case ok && r.AgentKind() != KindClaude:
		return []error{fmt.Errorf("factory role %s must be of the %s kind, not %s: its fences (--tools, its PreToolUse hook) are Claude's",
			FactoryCallLiaisonRole, KindClaude, r.AgentKind())}
	case c.Factory.CodexFallback[FactoryCallLiaisonRole] != "":
		return []error{fmt.Errorf("factory.codex_fallback names %s: the call liaison runs on Claude alone and has no fallback",
			FactoryCallLiaisonRole)}
	}
	return nil
}

// walkerRoles are the walkers whose fences are Claude's flags (--no-chrome,
// --disallowedTools): the staging walker and the retake walker, each with
// the word its refusals call it by.
var walkerRoles = []struct{ role, label string }{
	{FactoryStagingWalkerRole, "staging"},
	{FactoryRetakeWalkerRole, "retake"},
}

// validateWalkers checks the staging walker (FactoryStagingWalkerRole) and
// the retake walker (FactoryRetakeWalkerRole): each a role of the claude
// kind, its fences being Claude's flags (--no-chrome, --disallowedTools),
// with no codex_fallback entry, which would say it may run elsewhere,
// unfenced.
func (c *Config) validateWalkers() []error {
	var errs []error
	for _, w := range walkerRoles {
		r, ok := c.FactoryRole(w.role)
		switch {
		case ok && r.AgentKind() != KindClaude:
			errs = append(errs, fmt.Errorf("factory role %s must be of the %s kind, not %s: its fences (--no-chrome, --disallowedTools) are Claude's flags",
				w.role, KindClaude, r.AgentKind()))
		case c.Factory.CodexFallback[w.role] != "":
			errs = append(errs, fmt.Errorf("factory.codex_fallback names %s: the %s walker runs on Claude alone and has no fallback", w.role, w.label))
		}
	}
	return errs
}

// validatePastAnswers checks [factory] past_answers: on, shadow or off;
// and unless off, the answerer (FactoryAnswererRole) is a role of the
// claude kind (your past answers never go to Codex) with no codex_fallback
// entry, which would say it may run elsewhere.
func (c *Config) validatePastAnswers() []error {
	f := c.Factory
	switch f.PastAnswers {
	case FactoryPastOn, FactoryPastShadow:
	case FactoryPastOff:
		return nil
	default:
		return []error{fmt.Errorf("factory.past_answers must be %q, %q or %q, got %q", FactoryPastOn, FactoryPastShadow, FactoryPastOff, f.PastAnswers)}
	}
	r, ok := c.FactoryRole(FactoryAnswererRole)
	switch {
	case !ok:
		return []error{fmt.Errorf("factory.past_answers = %q needs the [[factory.role]] %s (past_answers = %q turns it off)", f.PastAnswers,
			FactoryAnswererRole, FactoryPastOff)}
	case r.AgentKind() != KindClaude:
		return []error{fmt.Errorf("factory role %s must be of the %s kind, not %s: your past answers never go to Codex or another CLI",
			FactoryAnswererRole, KindClaude, r.AgentKind())}
	case f.CodexFallback[FactoryAnswererRole] != "":
		return []error{fmt.Errorf("factory.codex_fallback names %s: the answerer runs on Claude alone and has no fallback", FactoryAnswererRole)}
	}
	return nil
}

// MaxFixCopies is the most fix_copies a [[factory.repo]] takes.
const MaxFixCopies = 10

// validateFactoryFix checks the keys of the factory's fixes: [factory] fix
// is on or off, fix_max_active at least 1, and each repository's
// fix_copies 0 to MaxFixCopies.
func (c *Config) validateFactoryFix() []error {
	var errs []error
	f := c.Factory
	if f.Fix != FactoryFixOn && f.Fix != FactoryFixOff {
		errs = append(errs, fmt.Errorf("factory.fix must be %q or %q, got %q", FactoryFixOn, FactoryFixOff, f.Fix))
	}
	if f.FixMaxActive < 1 {
		errs = append(errs, fmt.Errorf("factory.fix_max_active must be at least 1, got %d", f.FixMaxActive))
	}
	for _, r := range f.Repos {
		if r.FixCopies < 0 || r.FixCopies > MaxFixCopies {
			errs = append(errs, fmt.Errorf("factory repo %s: fix_copies must be between 0 (none: a fix works in a per-PR checkout) and %d, got %d",
				r.Repo, MaxFixCopies, r.FixCopies))
		}
	}
	return errs
}

func (l FactoryLocalReview) validate() []error {
	var errs []error
	if l.Cycles < 1 || l.Cycles > MaxFactoryCycles {
		errs = append(errs, fmt.Errorf("factory.local_review.cycles must be between 1 and %d, got %d", MaxFactoryCycles, l.Cycles))
	}
	if l.ExtraCycles < 0 || l.ExtraCycles > MaxFactoryCycles {
		errs = append(errs, fmt.Errorf("factory.local_review.extra_cycles must be between 0 and %d, got %d", MaxFactoryCycles, l.ExtraCycles))
	}
	if l.CapGoOn < 0 || l.CapGoOn > MaxFactoryCapGoOn {
		errs = append(errs, fmt.Errorf("factory.local_review.cap_go_on must be between 0 and %d, got %d", MaxFactoryCapGoOn, l.CapGoOn))
	}
	if l.MaxRounds < 0 || l.MaxRounds > MaxFactoryMaxRounds {
		errs = append(errs, fmt.Errorf("factory.local_review.max_rounds must be between 0 and %d, got %d", MaxFactoryMaxRounds, l.MaxRounds))
	}
	if !slices.Contains(FactorySecondJudges, l.SecondJudge) {
		errs = append(errs, fmt.Errorf("factory.local_review.second_judge must be %q, %q or %q, got %q",
			FactorySecondJudgeWide, FactorySecondJudgeAlways, FactorySecondJudgeNever, l.SecondJudge))
	}
	seen := map[string]bool{}
	for _, name := range l.LaterWithout {
		switch {
		case !roleAliasRe.MatchString(name):
			errs = append(errs, fmt.Errorf("factory.local_review.later_without entry %q must be a review role's name", name))
		case seen[name]:
			errs = append(errs, fmt.Errorf("factory.local_review.later_without lists %q twice", name))
		}
		seen[name] = true
	}
	return errs
}

// validateFactoryRoles checks each [[factory.role]] with the checks of a
// [[role]] (validateRole), worded for the section, plus what makes it a
// factory agent: an agent session that is no judge or whiteboard role, and
// no fix role but the fixer (FactoryFixerRole, which must be one), takes no
// alias and no identity (the fixer alone may name a declared one:
// validateFactoryIdentity), has a why and a doing of one line each, and a
// name no other factory role and no review role has.
func (c *Config) validateFactoryRoles() []error {
	var errs []error
	reviewNames := map[string]string{}
	for _, r := range c.roles() {
		for _, n := range append([]string{r.Name}, r.Aliases...) {
			reviewNames[n] = r.Name
		}
	}
	seen := map[string]bool{}
	for _, r := range c.Factory.Roles {
		bad := func(format string, a ...any) {
			errs = append(errs, fmt.Errorf("factory.role %s: "+format, append([]any{r.Name}, a...)...))
		}
		switch owner, review := reviewNames[r.Name]; {
		case seen[r.Name]:
			bad("name is already used by another factory role")
		case review:
			bad("name is already used by the review role %s", owner)
		}
		seen[r.Name] = true
		switch {
		case r.Judge:
			bad("a factory role cannot be a judge (judge = true is the review pipeline's)")
		case r.Fix && r.Name != FactoryFixerRole:
			bad("a factory role cannot be a fix role (the factory's fixer is %s)", FactoryFixerRole)
		case !r.Fix && r.Name == FactoryFixerRole:
			bad("the factory's fixer must be a fix role (fix = true)")
		case r.Whiteboard:
			bad("a factory role cannot be a whiteboard role")
		case r.IsShell():
			bad("must be an agent session, not a shell command")
		}
		if len(r.Aliases) > 0 {
			bad("aliases are not used by factory roles (stages and codex_fallback name a role by its name)")
		}
		for _, w := range []struct{ key, v string }{{"why", r.Why}, {"doing", r.Doing}} {
			if strings.TrimSpace(w.v) == "" || strings.ContainsAny(w.v, "\r\n") {
				bad("%s must be one line of text (the factory's screen names the agent by it), got %q", w.key, w.v)
			}
		}
		if msg := c.validateFactoryIdentity(r); msg != "" {
			bad("%s", msg)
			r.Identity = ""
		}
		for _, err := range c.validateRole(r, c.kinds(), nil) {
			errs = append(errs, errors.New("factory."+err.Error()))
		}
	}
	return errs
}

// validateFactoryIdentity is why role r of [[factory.role]] may not carry
// its identity, "" when it may: no identity at all, or the fixer
// (FactoryFixerRole) naming a declared [[identity]], which validateFixRole
// then checks as magnum's fix role's (never the App a watch reviews, polls
// or approves as). Every other factory role acts as you and takes none.
func (c *Config) validateFactoryIdentity(r Role) string {
	switch {
	case r.Identity == "":
		return ""
	case r.Name != FactoryFixerRole:
		return "identity is not used by factory roles (agents act as you; only the fixer, " + FactoryFixerRole + ", acts as an identity)"
	case c.IdentityByName(r.Identity) == nil:
		return fmt.Sprintf("unknown identity %q", r.Identity)
	}
	return ""
}

// validateFactoryKinds checks each kind of task: a name, at least one
// stage, and every stage against its type.
func (c *Config) validateFactoryKinds() []error {
	var errs []error
	roles := map[string]Role{}
	for _, r := range c.Factory.Roles {
		roles[r.Name] = r
	}
	for _, name := range slices.Sorted(maps.Keys(c.Factory.Kinds)) {
		k := c.Factory.Kinds[name]
		where := "factory kind " + name
		if !factoryNameRe.MatchString(name) {
			errs = append(errs, fmt.Errorf("%s: the name must match %s", where, factoryNameRe))
		}
		if len(k.Stages) == 0 {
			errs = append(errs, fmt.Errorf("%s: needs at least one stage", where))
		}
		if k.Proof != "" && k.Proof != FactoryProofRed && k.Proof != FactoryProofGreen {
			errs = append(errs, fmt.Errorf("%s: proof %q must be %s (a spec red on the base, green at the head) or %s (green at the head only)",
				where, k.Proof, FactoryProofRed, FactoryProofGreen))
		}
		seen := map[string]bool{}
		decided := false   // a ready_push decision stage came before
		reviewed := false  // a review stage came before
		published := false // a publish effect stage came before
		qa := ""           // the kind's qa stage, once one came
		for _, st := range k.Stages {
			bad := func(format string, a ...any) {
				errs = append(errs, fmt.Errorf("%s: stage %q: "+format, append([]any{where, st.Name}, a...)...))
			}
			switch {
			case !factoryStageRe.MatchString(st.Name):
				bad("the name must match %s", factoryStageRe)
			case seen[st.Name]:
				bad("is listed twice")
			}
			seen[st.Name] = true
			errs = append(errs, c.validateStage(where, st, roles)...)
			if st.Type == FactoryStageDecision && st.Decision == FactoryDecisionReadyPush {
				decided = true
			}
			if st.Type == FactoryStageEffect && st.Effect == FactoryEffectPublish && !decided {
				bad("the %s effect must come after a %s decision stage (nothing leaves the Mac without your y or your standing rule, "+
					"push_when_recommended)", FactoryEffectPublish, FactoryDecisionReadyPush)
			}
			if st.Type == FactoryStageQA {
				switch {
				case qa != "":
					bad("a kind has at most one qa stage, and %q is one already", qa)
				case !reviewed:
					bad("a qa stage must come after a review stage (QA looks at a change the review passed)")
				case decided || published:
					bad("a qa stage must come before the %s decision and the %s effect (the ready card needs QA at its head)",
						FactoryDecisionReadyPush, FactoryEffectPublish)
				}
				qa = st.Name
			}
			if st.Type == FactoryStageReview {
				reviewed = true
			}
			if st.Type == FactoryStageEffect && st.Effect == FactoryEffectPublish {
				published = true
			}
		}
	}
	return errs
}

// validateStage checks one stage against its type: the fields its type
// needs are set and valid (an agents stage's prompt resolves and parses),
// and the fields of another type are empty.
func (c *Config) validateStage(where string, st FactoryStage, roles map[string]Role) []error {
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("%s: stage %q: "+format, append([]any{where, st.Name}, a...)...))
	}
	oneOf := func(key, v string, list []string) {
		if !slices.Contains(list, v) {
			bad("%s %q must be one of %s", key, v, strings.Join(list, ", "))
		}
	}
	if !slices.Contains(FactoryStageTypes, st.Type) {
		bad("type %q must be one of %s", st.Type, strings.Join(FactoryStageTypes, ", "))
		return errs
	}
	switch {
	case st.When == "":
	case st.Type == FactoryStageQA:
		bad("when %q is not for a qa stage (the repository's qa.when says whether a change shows pages): remove its when", st.When)
	case st.Type != FactoryStageAgents:
		why := ""
		if st.Type == FactoryStageGate {
			why = " (a gate skipped for a width would never check what it guards: its questions, or the bug's reproduction)"
		}
		bad("when %q is for agents stages only: a %s stage runs for every plan%s; remove its when", st.When, st.Type, why)
	case st.When != FactoryWhenWide && st.When != FactoryWhenNarrow:
		bad("when %q must be empty, %q or %q", st.When, FactoryWhenWide, FactoryWhenNarrow)
	}
	switch {
	case st.Type == FactoryStageQA && st.End != FactoryEndQA:
		bad("end %q must be %s (the walker's verdict and the factory's own checks of the pages)", st.End, FactoryEndQA)
	case st.Type != FactoryStageQA && st.End == FactoryEndQA:
		bad("end %q is for qa stages only", st.End)
	case st.End != "":
		oneOf("end", st.End, FactoryEndFacts)
	}
	if st.Type != FactoryStageAgents && st.Type != FactoryStageQA && len(st.Roles) > 0 {
		bad("roles are for agents and qa stages only")
	}
	if st.Type != FactoryStageAgents && st.Prompt != "" {
		bad("prompt is for agents stages only")
	}
	if st.Type != FactoryStageGate && st.Gate != "" {
		bad("gate is for gate stages only")
	}
	if st.Type != FactoryStageDecision && st.Decision != "" {
		bad("decision is for decision stages only")
	}
	if st.Type != FactoryStageEffect && st.Effect != "" {
		bad("effect is for effect stages only")
	}
	if (st.Type == FactoryStageGate || st.Type == FactoryStageDecision) && st.End != "" {
		bad("end is for agents, review, effect and qa stages")
	}
	if st.Type == FactoryStageAgents || st.Type == FactoryStageQA {
		switch {
		case len(st.Roles) == 0:
			bad("needs roles")
		case st.Type == FactoryStageQA && len(st.Roles) > 1:
			bad("a qa stage names exactly one role (one walker drives the one browser tab and writes the one verdict), got %d", len(st.Roles))
		case st.End == FactoryEndCritic && len(st.Roles) > 1:
			bad("a critic stage names exactly one role (critic.md is one file for the stage), got %d: give each critic a stage of its own",
				len(st.Roles))
		}
		for _, r := range st.Roles {
			switch role, ok := roles[r]; {
			case !ok:
				bad("names unknown role %q (declare it as a [[factory.role]])", r)
			case role.Fix:
				bad("names %s, the fixer of your PRs, which no stage runs (the fix lane starts it)", r)
			}
		}
	}
	switch st.Type {
	case FactoryStageAgents:
		if st.End == "" {
			bad("needs an end fact (one of %s)", strings.Join(FactoryEndFacts, ", "))
		}
		if st.Prompt != "" {
			if p, err := c.ResolvePrompt(st.Prompt); err != nil {
				bad("prompt: %v", err)
			} else if _, err := ParseTemplate(p.Name, p.Text, p.Shared); err != nil {
				bad("prompt %s: %v", p.Name, err)
			}
		}
	case FactoryStageGate:
		oneOf("gate", st.Gate, FactoryGates)
	case FactoryStageDecision:
		oneOf("decision", st.Decision, FactoryDecisions)
	case FactoryStageEffect:
		oneOf("effect", st.Effect, FactoryEffects)
	}
	return errs
}

// validateFactoryPickers checks the tables that pick a kind of task or a
// fallback: each must name a kind or a role that exists, and a fallback a
// claude role that is not the fixer.
func (c *Config) validateFactoryPickers() []error {
	f := c.Factory
	var errs []error
	known := strings.Join(slices.Sorted(maps.Keys(f.Kinds)), ", ")
	for _, jt := range slices.Sorted(maps.Keys(f.KindByJiraType)) {
		if strings.TrimSpace(jt) == "" {
			errs = append(errs, errors.New("factory.kind_by_jira_type has an empty Jira issue type"))
		}
		if _, ok := f.Kinds[f.KindByJiraType[jt]]; !ok {
			errs = append(errs, fmt.Errorf("factory.kind_by_jira_type %q names the kind %q, which is not one of %s", jt, f.KindByJiraType[jt], known))
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(f.KindWords)) {
		if _, ok := f.Kinds[kind]; !ok {
			errs = append(errs, fmt.Errorf("factory.kind_words names the kind %q, which is not one of %s", kind, known))
		}
		for _, w := range f.KindWords[kind] {
			if strings.TrimSpace(w) == "" {
				errs = append(errs, fmt.Errorf("factory.kind_words.%s has a blank word", kind))
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(f.CodexFallback)) {
		fallback := f.CodexFallback[key]
		// A key that is a role of another kind is only a warning
		// (factoryWarnings): a [[factory.role]] may move a role to Claude.
		if _, ok := c.FactoryRole(key); !ok {
			errs = append(errs, fmt.Errorf("factory.codex_fallback key %q names no [[factory.role]]", key))
		}
		switch r, ok := c.FactoryRole(fallback); {
		case !ok:
			errs = append(errs, fmt.Errorf("factory.codex_fallback %s: the fallback %q names no [[factory.role]]", key, fallback))
		case r.AgentKind() != KindClaude:
			errs = append(errs, fmt.Errorf("factory.codex_fallback %s: the fallback %s must be a claude role, not %s", key, fallback, r.AgentKind()))
		case r.Fix:
			// It would run in the task's copy as the fixer: its identity's
			// GitHub config and the fixer's git author, fix on or off.
			errs = append(errs, fmt.Errorf("factory.codex_fallback %s: the fallback %s is the fixer of your PRs, which no stage runs "+
				"(the fix lane starts it): name a claude role a stage may run", key, fallback))
		}
	}
	return errs
}

// validateFactoryPushAs checks push_as, [factory]'s and each
// [[factory.repo]]'s: a declared App identity (a former one is refused with
// every key that names one, validateFormerUses), and for each repository
// it pushes, one whose token_repositories and token_permissions (when set)
// hold the repository's name and contents = "write": GitHub refuses the
// push of a token without them.
func (c *Config) validateFactoryPushAs() []error {
	var errs []error
	app := func(where, name string) *Identity {
		switch id := c.IdentityByName(name); {
		case id == nil:
			errs = append(errs, fmt.Errorf("%s names %q, which no [[identity]] declares", where, name))
		case id.Kind != "app":
			errs = append(errs, fmt.Errorf("%s names %s, a %s identity: it must name an App identity (kind = \"app\"), "+
				"whose gh config dir the publish pushes with", where, name, id.Kind))
		default:
			return id
		}
		return nil
	}
	var top *Identity
	if c.Factory.PushAs != "" {
		top = app("factory.push_as", c.Factory.PushAs)
	}
	for _, r := range c.Factory.Repos {
		id := top
		if r.PushAs != "" {
			id = app("factory.repo "+r.Repo+": push_as", r.PushAs)
		}
		if id == nil {
			continue
		}
		_, repo, _ := strings.Cut(r.Repo, "/")
		if len(id.TokenRepositories) > 0 && !slices.ContainsFunc(id.TokenRepositories, func(t string) bool { return strings.EqualFold(t, repo) }) {
			errs = append(errs, fmt.Errorf("factory.repo %s: push_as %s is an App whose token_repositories leave out %q: GitHub refuses its "+
				"push there; add %q to its token_repositories", r.Repo, id.Name, repo, repo))
		}
		if len(id.TokenPermissions) > 0 && id.TokenPermissions["contents"] != "write" {
			errs = append(errs, fmt.Errorf("factory.repo %s: push_as %s is an App whose token_permissions leave out contents = \"write\": "+
				"GitHub refuses its push; add it there", r.Repo, id.Name))
		}
	}
	return errs
}

// validateFactoryRepos checks each [[factory.repo]]. The copies' names and
// paths must differ from every [[pool]] slot's and from the other factory
// repositories' (slot names and paths are unique across pools).
func (c *Config) validateFactoryRepos() []error {
	var errs []error
	seen := map[string]bool{}
	type owner struct{ who, key, template string }
	names, dirs := map[string]owner{}, map[string]owner{}
	for _, p := range c.Pools {
		if !strings.Contains(p.SlotName, "{n}") || !strings.Contains(p.SlotPath, "{n}") {
			continue // reported by the pool's own checks
		}
		for n := 1; n <= min(p.Max, maxCheckedSlots); n++ {
			names[p.Slot(n)] = owner{"pool " + p.Repo, "slot_name", p.SlotName}
			dirs[filepath.Clean(p.Path(n))] = owner{"pool " + p.Repo, "slot_path", p.SlotPath}
		}
	}
	for i := range c.Factory.Repos {
		r := c.Factory.Repos[i]
		where := "factory repo " + r.Repo
		bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(where+": "+format, a...)) }
		switch key := strings.ToLower(r.Repo); {
		case !strings.Contains(r.Repo, "/"):
			errs = append(errs, fmt.Errorf("factory repo %q needs owner/name", r.Repo))
		case seen[key]:
			bad("configured twice")
		default:
			seen[key] = true
		}
		if r.MainClone == "" {
			bad("needs main_clone")
		}
		if strings.ContainsFunc(r.Base, unicode.IsSpace) {
			bad("base %q must be a branch name", r.Base)
		}
		hasN := strings.Contains(r.Copies, "{n}") && strings.Contains(r.CopyName, "{n}")
		if !strings.Contains(r.Copies, "{n}") {
			bad("copies %q must contain {n}", r.Copies)
		}
		if !strings.Contains(r.CopyName, "{n}") {
			bad("copy_name %q must contain {n}", r.CopyName)
		}
		if r.MaxCopies < 1 {
			bad("max_copies must be at least 1, got %d", r.MaxCopies)
		}
		if r.MinFreeDiskGB < 0 {
			bad("min_free_disk_gb must not be negative, got %d", r.MinFreeDiskGB)
		}
		if hasN && r.MaxCopies >= 1 {
			pool, last := r.Pool(), min(r.copyCount(), maxCheckedSlots)
			for _, k := range []struct {
				key, template string
				seen          map[string]owner
				render        func(n int) string
			}{
				{"copy_name", r.CopyName, names, pool.Slot},
				{"copies", r.Copies, dirs, func(n int) string { return filepath.Clean(pool.Path(n)) }},
			} {
				for n := 1; n <= last; n++ {
					if o, taken := k.seen[k.render(n)]; taken {
						bad("%s %q renders %q for copy %d, which %s also renders from its %s %q; "+
							"slot names and paths are unique, so give the copies their own", k.key, k.template, k.render(n), n, o.who, o.key, o.template)
						break
					}
				}
				for n := 1; n <= last; n++ {
					if _, taken := k.seen[k.render(n)]; !taken {
						k.seen[k.render(n)] = owner{where, k.key, k.template}
					}
				}
			}
		}
		errs = append(errs, validateCopyFiles(where, r.CopyFiles)...)
		for _, d := range r.Databases {
			if base, ok := strings.CutSuffix(d, DatabaseSuffix); !ok || base == "" || strings.ContainsAny(base, "{}") {
				bad("database template %q must be <name>%s with no other placeholder (magnum lists, and drops, a copy's databases by that suffix)", d, DatabaseSuffix)
			}
		}
		for key := range r.Env {
			if !envKeyRe.MatchString(key) {
				bad("env key %q is not a valid variable name", key)
			}
		}
		errs = append(errs, c.validateFactoryServices(r)...)
		for _, l := range []struct {
			key  string
			list []string
		}{{"setup", r.Setup}, {"teardown", r.Teardown}, {"post_checkout", r.PostCheckout}, {"reset_db", r.ResetDB}, {"strip_env", r.StripEnv},
			{"consoles", r.Consoles}, {"precheck.lint", r.Precheck.Lint}, {"precheck.migrations", r.Precheck.Migrations}} {
			if slices.ContainsFunc(l.list, func(s string) bool { return strings.TrimSpace(s) == "" }) {
				bad("%s has a blank entry", l.key)
			}
		}
		for _, in := range r.Installs {
			if (strings.TrimSpace(in.Lock) == "") == (len(in.Paths) == 0) || strings.TrimSpace(in.Run) == "" {
				bad("an installs entry needs run and either lock or paths, got %+v", in)
			}
			if slices.ContainsFunc(in.Paths, func(s string) bool { return strings.TrimSpace(s) == "" }) {
				bad("an installs entry's paths has a blank entry, got %+v", in)
			}
		}
		if r.Reviewer != "" {
			errs = append(errs, validateLogins(where+": ", "reviewer", []string{r.Reviewer})...)
			if strings.HasPrefix(r.Reviewer, "@") {
				bad("reviewer %q must be a GitHub login without the @", r.Reviewer)
			}
		}
		if strings.ContainsFunc(r.ErrorSkill, unicode.IsSpace) {
			bad("error_skill %q must be the skill's name, one word", r.ErrorSkill)
		}
		if skill := strings.TrimSpace(r.PRBodySkill); strings.ContainsFunc(skill, unicode.IsSpace) {
			bad("pr_body_skill %q must be the skill's name, one word", skill)
		}
		if f := r.TitleFormat; f != "" {
			switch {
			case !strings.Contains(f, TitleTitle):
				bad("title_format %q must contain %s, where the task's title goes", f, TitleTitle)
			case strings.Count(f, TitleTitle) > 1:
				bad("title_format %q must contain %s once", f, TitleTitle)
			case strings.ContainsFunc(f, unicode.IsControl):
				bad("title_format %q must be one line", f)
			default:
				for _, ph := range titlePlaceholder.FindAllString(f, -1) {
					if ph != TitleKey && ph != TitleTitle {
						bad("title_format %q has the placeholder %s, which is neither %s nor %s", f, ph, TitleKey, TitleTitle)
						break
					}
				}
			}
		}
		if r.LargeTableRows < 0 {
			bad("large_table_rows must not be negative, got %d", r.LargeTableRows)
		}
		errs = append(errs, validatePrecheckCaps(where, r.Precheck)...)
		errs = append(errs, validatePrecheckMigrations(where, r.Precheck)...)
		for _, kind := range r.Precheck.SkipSpecsForKinds {
			if _, ok := c.Factory.Kinds[kind]; !ok {
				bad("precheck.skip_specs_for_kinds names %q, which is not a kind of task (%s)", kind, strings.Join(slices.Sorted(maps.Keys(c.Factory.Kinds)), ", "))
			}
		}
		errs = append(errs, validateFactoryStaging(where, r)...)
		errs = append(errs, c.validateFactoryJira(where, r)...)
		if r.QA != nil {
			errs = append(errs, validateFactoryQA(where, r)...)
		}
		if c.WatchFor(r.Repo) == nil {
			bad("no [[watch]] covers it (the local review runs the review roles of its watch)")
		}
	}
	return errs
}

// validateFactoryJira checks a repository's Jira keys: jira_moves and
// jira_comment are off or shadow (ask and auto come after the shadow
// week); shadow moves need both moves and [jira]'s site; a move, when set,
// has a target of one line that is no done status (JiraDoneNames) and the
// statuses it moves from, none blank and none its target.
func (c *Config) validateFactoryJira(where string, r FactoryRepo) []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(where+": "+format, a...)) }
	for _, k := range []struct{ key, mode string }{{"jira_moves", r.JiraMoves}, {"jira_comment", r.JiraComment}} {
		switch k.mode {
		case "", JiraOff, JiraShadow:
		case "ask", "auto":
			bad("%s = %q comes after the shadow week: use \"shadow\" (or \"off\") until its plans match your own moves", k.key, k.mode)
		default:
			bad("%s = %q must be \"off\" or \"shadow\"", k.key, k.mode)
		}
	}
	if r.JiraMovesShadow() {
		for _, k := range []struct {
			key  string
			move FactoryJiraMove
		}{{"jira_move_start", r.JiraMoveStart}, {"jira_move_published", r.JiraMovePublished}} {
			if strings.TrimSpace(k.move.To) == "" && len(k.move.From) == 0 {
				bad("jira_moves = \"shadow\" needs %s = { to = \"...\", from = [...] }: the factory plans a move at both milestones", k.key)
			}
		}
		if !c.Jira.On() {
			bad("jira_moves = \"shadow\" needs [jira] url, user and token_file: the factory reads the issue's status and transitions there")
		}
	}
	for _, k := range []struct {
		key  string
		move FactoryJiraMove
	}{{"jira_move_start", r.JiraMoveStart}, {"jira_move_published", r.JiraMovePublished}} {
		m := k.move
		if strings.TrimSpace(m.To) == "" && len(m.From) == 0 {
			continue
		}
		to := strings.TrimSpace(m.To)
		switch {
		case to == "":
			bad("%s needs to, the status the move goes to", k.key)
		case strings.ContainsFunc(m.To, unicode.IsControl):
			bad("%s: to %q must be one line", k.key, m.To)
		case slices.ContainsFunc(JiraDoneNames, func(d string) bool { return strings.EqualFold(d, to) }):
			bad("%s: to %q is a done status: the factory never closes or resolves an issue", k.key, m.To)
		}
		switch {
		case len(m.From) == 0:
			bad("%s needs from, the statuses the move goes from (only a forward move)", k.key)
		case slices.ContainsFunc(m.From, func(f string) bool { return strings.TrimSpace(f) == "" }):
			bad("%s: from has a blank entry", k.key)
		case slices.ContainsFunc(m.From, func(f string) bool { return strings.ContainsFunc(f, unicode.IsControl) }):
			bad("%s: each from status must be one line", k.key)
		case to != "" && m.Moves(to):
			bad("%s: from holds its target %q: a move from a status to itself", k.key, m.To)
		}
	}
	return errs
}

// validateFactoryQA checks a repository's [factory.repo.qa]: a when command;
// a url on this Mac whose port is {port}, with no login, query or fragment;
// a ready path; a skill of one word and a sign-in of one line; an attach that
// is an argv list with {files} (attachProblem); a boot within
// the cap and the cap, the pages and the fix turns within their limits; and
// the server and the copy's PORT that QA starts and walks.
func validateFactoryQA(where string, r FactoryRepo) []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(where+": "+format, a...)) }
	q := r.QA
	if strings.TrimSpace(q.When) == "" {
		bad("qa.when must be the command that prints the user-facing files of the changed ones it reads on stdin")
	}
	switch u, err := url.Parse(strings.ReplaceAll(q.URL, "{port}", "1")); {
	case err != nil:
		bad("qa.url %q does not parse: %v", q.URL, err)
	case u.Scheme != "http" && u.Scheme != "https":
		bad("qa.url %q must be http or https", q.URL)
	case !LocalHost(u.Hostname()):
		bad("qa.url %q must be on this Mac: localhost, a name under .localhost, 127.0.0.1 or ::1", q.URL)
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		bad("qa.url %q must carry no login, query or fragment", q.URL)
	case u.Port() != "1" || !strings.Contains(q.URL, "{port}"):
		bad("qa.url %q must name the copy's port as {port} (http://app.example.localhost:{port})", q.URL)
	}
	if !strings.HasPrefix(q.Ready, "/") {
		bad("qa.ready %q must be a path that starts with /", q.Ready)
	}
	if strings.ContainsFunc(q.Skill, unicode.IsSpace) {
		bad("qa.skill %q must be the skill's name, one word", q.Skill)
	}
	if strings.ContainsAny(q.SignIn, "\r\n") {
		bad("qa.sign_in must be one line")
	}
	if strings.ContainsAny(q.Data, "\r\n") {
		bad("qa.data must be one line")
	}
	if why := attachProblem(q.Attach); why != "" {
		bad("%s", why)
	}
	switch boot, limit := q.Boot.Duration, q.Cap.Duration; {
	case boot <= 0:
		bad("qa.boot must be positive, got %s", boot)
	case boot > limit:
		bad("qa.boot %s must be at most qa.cap %s (the boot is part of the run)", boot, limit)
	}
	if limit := q.Cap.Duration; limit > MaxQACap {
		bad("qa.cap must be at most %s, got %s", MaxQACap, limit)
	}
	if q.MaxPages < 1 || q.MaxPages > MaxQAPages {
		bad("qa.max_pages must be between 1 and %d, got %d", MaxQAPages, q.MaxPages)
	}
	if q.Fixes < 1 || q.Fixes > MaxQAFixes {
		bad("qa.fixes must be between 1 and %d, got %d", MaxQAFixes, q.Fixes)
	}
	if strings.TrimSpace(r.Server) == "" {
		bad("qa needs server, the command that starts the copy's server")
	}
	if strings.TrimSpace(r.Env["PORT"]) == "" {
		bad(`qa needs the copy's port: env must name PORT (such as PORT = "31{n}0")`)
	} else if err := validateCopyPorts(r); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", where, err))
	}
	return errs
}

// validateCopyPorts checks that the repository's env PORT renders, for each
// of its copies, a port from 1024 to 65535 that no other copy has: QA walks
// the copy's server on it, and a port that does not parse is no port at all
// (the copy's Port is then 0). It renders as the factory renders a copy's
// env: {copy} or {slot} the copy's name, {n} its number, {n*16} n × 16.
// The fix copies, past max_copies, are copies too.
func validateCopyPorts(r FactoryRepo) error {
	tmpl := r.Env["PORT"]
	pool := r.Pool()
	seen := map[int]int{}
	for n := 1; n <= min(r.copyCount(), maxCheckedSlots); n++ {
		v := strings.NewReplacer("{copy}", pool.Slot(n), "{slot}", pool.Slot(n), "{n*16}", strconv.Itoa(n*16), "{n}", strconv.Itoa(n)).Replace(tmpl)
		port, err := strconv.Atoi(v)
		switch {
		case err != nil || port < 1024 || port > 65535:
			return fmt.Errorf("env PORT %q renders %q for copy %d: qa needs a port from 1024 to 65535", tmpl, v, n)
		case seen[port] != 0:
			return fmt.Errorf("env PORT %q renders %d for copies %d and %d: each copy's server needs a port of its own (use {n})", tmpl, port, seen[port], n)
		}
		seen[port] = n
	}
	return nil
}

// DefaultMigrationFolder is the only migration folder whose migrations the
// precheck runs without FactoryPrecheck.MigrationDatabases: the primary
// database's.
const DefaultMigrationFolder = "db/migrate"

// DatabasePlaceholder is where a migrations command takes the database it
// runs on (FactoryPrecheck.MigrationDatabases).
const DatabasePlaceholder = "{database}"

// migrationFileRe is a migration's file name: its version (digits), "_",
// its name, .rb (20261111090000_add_x_to_credits.rb).
var migrationFileRe = regexp.MustCompile(`^[0-9]+_[^/]*\.rb$`)

// MigrationFolder is the folder of path, a file relative to the checkout as
// git names it, and whether path is a migration: a file at any depth in a
// migration folder (as Rails' migrator loads a folder's migrations) whose
// name is a version, "_", a name and .rb; its folder is the migration
// folder, never a subfolder of it (db/migrate/archive/<version>_x.rb is
// db/migrate's). A migration folder is a db directory's child whose name
// holds "migrate", the root's or an engine's (db/migrate,
// db/sharded_migrate, engines/billing/db/migrate), but never one under a
// spec or test directory (spec/db/reporting_migrate holds the specs of
// migrations). internal/staging's isMigration is a copy of this rule (that
// package does not import config), and a test there pins the two to the
// same answers; this one also names the folder.
func MigrationFolder(path string) (folder string, ok bool) {
	parts := strings.Split(path, "/")
	if !migrationFileRe.MatchString(parts[len(parts)-1]) {
		return "", false
	}
	for i := 0; i+2 < len(parts); i++ {
		switch {
		case parts[i] == "spec" || parts[i] == "test":
			return "", false
		case parts[i] == "db" && strings.Contains(parts[i+1], "migrate"):
			return strings.Join(parts[:i+2], "/"), true
		}
	}
	return "", false
}

// databaseNameRe is a database's name in migration_databases: it goes into
// a shell command as it is ({database}).
var databaseNameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*$`)

// validatePrecheckMigrations checks a repository's migrations commands
// against its migration_databases (where names the repository): with the
// key, one folder at least ({} is refused, never read as no key), each a
// migration folder as git names it (MigrationFolder), with one database at
// least, each a name, once, and every command holding {database}, which it
// fills in; without it, no command may hold it.
func validatePrecheckMigrations(where string, pc FactoryPrecheck) []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(where+": "+format, a...)) }
	if pc.MigrationDatabases != nil && len(pc.MigrationDatabases) == 0 {
		bad("precheck.migration_databases lists no folder: name one, or leave the key out")
		return errs
	}
	if len(pc.MigrationDatabases) == 0 {
		for _, cmd := range pc.Migrations {
			if strings.Contains(cmd, DatabasePlaceholder) {
				bad("precheck.migrations %q holds %s, which only precheck.migration_databases fills in: set it, or take %s out",
					cmd, DatabasePlaceholder, DatabasePlaceholder)
			}
		}
		return errs
	}
	for _, folder := range slices.Sorted(maps.Keys(pc.MigrationDatabases)) {
		if got, ok := MigrationFolder(folder + "/0_x.rb"); !ok || got != folder || !filepath.IsLocal(folder) || filepath.Clean(folder) != folder {
			bad("precheck.migration_databases names %q, which is not a migration folder: a db directory's child whose name holds "+
				"\"migrate\", relative to the checkout, as git names it, under no spec or test directory "+
				"(db/migrate, db/sharded_migrate, engines/<name>/db/migrate)", folder)
		}
		dbs := pc.MigrationDatabases[folder]
		if len(dbs) == 0 {
			bad("precheck.migration_databases %q lists no database: name one at least, or leave the folder out (its migrations are then not run)", folder)
		}
		for i, db := range dbs {
			switch {
			case !databaseNameRe.MatchString(db):
				bad("precheck.migration_databases %q names %q, which is not a database name (letters, digits, _ and -)", folder, db)
			case slices.Contains(dbs[:i], db):
				bad("precheck.migration_databases %q names %q twice", folder, db)
			}
		}
	}
	if len(pc.Migrations) == 0 {
		bad("precheck.migration_databases needs precheck.migrations, the commands it runs on each database")
	}
	for _, cmd := range pc.Migrations {
		if !strings.Contains(cmd, DatabasePlaceholder) {
			bad("precheck.migrations %q must hold %s when precheck.migration_databases is set: it runs once for each database of the migration's folder",
				cmd, DatabasePlaceholder)
		}
	}
	return errs
}

// validatePrecheckCaps checks a repository's precheck caps (where names
// it): cap, cap_per_file and cap_max positive, cap_max at least cap, and
// cap_per_file at most cap_max.
func validatePrecheckCaps(where string, pc FactoryPrecheck) []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(where+": "+format, a...)) }
	if d := pc.Cap.Duration; d <= 0 {
		bad("precheck.cap must be positive, got %s", d)
	}
	if d := pc.CapPerFile.Duration; d <= 0 {
		bad("precheck.cap_per_file must be positive, got %s", d)
	}
	switch {
	case pc.CapMax.Duration <= 0:
		bad("precheck.cap_max must be positive, got %s", pc.CapMax.Duration)
	case pc.CapMax.Duration < pc.Cap.Duration:
		bad("precheck.cap_max (%s) must be at least precheck.cap (%s)", pc.CapMax.Duration, pc.Cap.Duration)
	case pc.CapPerFile.Duration > pc.CapMax.Duration:
		bad("precheck.cap_per_file (%s) must not be above precheck.cap_max (%s)", pc.CapPerFile.Duration, pc.CapMax.Duration)
	}
	return errs
}

// validateFactoryStaging checks a repository's staging environments: a
// unique name, a branch that is staging-<name> (StagingBranchPattern) and
// never master, main, the base or production* (the remote's default branch
// is the deploy's to check: no config names it), an `after` that names
// another environment of the repository, with no cycle, and the keys of its
// QA (validateStagingQA).
func validateFactoryStaging(where string, r FactoryRepo) []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(where+": "+format, a...)) }
	names := map[string]FactoryStaging{}
	for _, s := range r.Staging {
		errs = append(errs, validateStagingQA(where, s)...)
		switch {
		case strings.TrimSpace(s.Name) == "":
			bad("staging needs a name")
			continue
		case names[s.Name].Name != "":
			bad("staging %q is declared twice", s.Name)
		}
		names[s.Name] = s
		switch {
		case strings.TrimSpace(s.Branch) == "":
			bad("staging %q needs a branch", s.Name)
		case neverStaging(s.Branch, r.Base):
			bad("staging %q: branch %q is never a staging branch (never master, main, the base or production*)", s.Name, s.Branch)
		case !StagingBranchPattern.MatchString(s.Branch):
			bad("staging %q: branch %q must match %s", s.Name, s.Branch, StagingBranchPattern)
		case s.Branch != "staging-"+s.Name:
			bad("staging %q: branch %q must be staging-%s: the deploys record the environment by its name", s.Name, s.Branch, s.Name)
		}
	}
	for _, s := range r.Staging {
		switch _, ok := names[s.After]; {
		case s.After == "":
		case s.After == s.Name:
			bad("staging %q: after names itself", s.Name)
		case !ok:
			bad("staging %q: after names unknown staging %q", s.Name, s.After)
		}
	}
	state := map[string]int{} // 1 = on the path, 2 = done
	var visit func(name string, path []string) bool
	visit = func(name string, path []string) bool {
		switch state[name] {
		case 1:
			bad("staging after forms a cycle: %s", strings.Join(append(path, name), " -> "))
			return false
		case 2:
			return true
		}
		state[name] = 1
		if next := names[name].After; next != "" && next != name {
			if _, ok := names[next]; ok && !visit(next, append(path, name)) {
				return false
			}
		}
		state[name] = 2
		return true
	}
	for _, s := range r.Staging {
		if _, ok := names[s.Name]; ok && !visit(s.Name, nil) {
			break
		}
	}
	return errs
}

// validateStagingQA checks the QA keys of staging env s that are set,
// whether or not qa is: a url that is https:// on a host that is not this
// machine's (staging QA reaches the environment over the open internet,
// never a local server), with no credentials, query or fragment; a sign_in
// whose program is an absolute path after ~ expands (it runs with no shell
// and no PATH search, on a Mac or a Linux server alike); a settle between 0
// (the default) and MaxStagingSettle; data of one line. A qa with no url or
// no sign_in is no error: QA is off on the env until both are set
// (StagingQAOff says so), so a config whose qa predates them loads.
func validateStagingQA(where string, s FactoryStaging) []error {
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf(where+": staging %q: "+format, append([]any{s.Name}, a...)...))
	}
	if d := s.Settle.Duration; d < 0 || d > MaxStagingSettle {
		bad("settle must be between 0 (the default, %s) and %s, got %s", DefaultStagingSettle, MaxStagingSettle, d)
	}
	if strings.ContainsFunc(s.Data, unicode.IsControl) {
		bad("data must be one line")
	}
	if s.URL != "" {
		if err := checkHTTPSURL(s.URL, "the environment's https:// URL", "the environment's address (https://void.example.com)"); err != nil {
			bad("url %v", err)
		} else if LocalHost(s.Host()) {
			bad("url %q is on this machine: staging QA walks the environment itself, never a local server", s.URL)
		}
	}
	switch {
	case len(s.SignIn) == 0:
	case !filepath.IsAbs(s.SignIn[0]):
		bad("sign_in's program must be an absolute path after ~ expands (it runs with no shell and no PATH search), got %q", s.SignIn[0])
	case slices.ContainsFunc(s.SignIn, func(a string) bool { return strings.ContainsFunc(a, unicode.IsControl) }):
		bad("sign_in holds a control character")
	}
	return errs
}

// StagingQAOff are the staging envs whose qa is set while QA is off for
// lack of url or sign_in, one line each naming what is missing ("staging QA
// is off on void: set url and sign_in to turn it on"): a qa key that predates
// staging QA's keys loads, and does nothing until they are set. `magnum
// config` and `magnum doctor` print them (Warnings), and the factory daemon
// logs them once at its start.
func (c *Config) StagingQAOff() []string {
	var out []string
	for _, r := range c.Factory.Repos {
		for _, s := range r.Staging {
			var missing []string
			if s.URL == "" {
				missing = append(missing, "url")
			}
			if len(s.SignIn) == 0 {
				missing = append(missing, "sign_in")
			}
			if s.QA != "" && len(missing) > 0 {
				out = append(out, fmt.Sprintf("staging QA is off on %s: set %s to turn it on", s.Name, strings.Join(missing, " and ")))
			}
		}
	}
	return out
}

// factoryStageWith is the first kind (by name) and stage that run both role
// and other, false for none.
func (c *Config) factoryStageWith(role, other string) (kind, stage string, ok bool) {
	for _, name := range slices.Sorted(maps.Keys(c.Factory.Kinds)) {
		for _, st := range c.Factory.Kinds[name].Stages {
			if slices.Contains(st.Roles, role) && slices.Contains(st.Roles, other) {
				return name, st.Name, true
			}
		}
	}
	return "", "", false
}

// refusedFilesStay warns of each Codex role with a codex_fallback outside
// its stage in an agents stage that ends on the report, the PR body or the
// proof: after a refusal the factory sets aside a refused run's findings,
// questions and critic.md before its fallback launches, but not what such a
// stage leaves (report.md, acceptance.json and questions.json, which the
// judge's amend edits in place; pr-body.md; proof.json and the commits on the
// task's branch, which no rename undoes), so the fallback, and you, may take
// the refused run's work for its own. No built-in Codex role runs there.
func (c *Config) refusedFilesStay() []string {
	var out []string
	for _, kind := range slices.Sorted(maps.Keys(c.Factory.Kinds)) {
		for _, st := range c.Factory.Kinds[kind].Stages {
			var what string
			switch {
			case st.Type != FactoryStageAgents:
				continue
			case st.End == FactoryEndReport:
				what = "report.md, acceptance.json and questions.json"
			case st.End == FactoryEndPRBody:
				what = "pr-body.md"
			case st.End == FactoryEndProof:
				what = "proof.json and its commits on the task's branch"
			default:
				continue
			}
			for _, name := range st.Roles {
				r, ok := c.FactoryRole(name)
				fb := c.Factory.CodexFallback[name]
				if !ok || r.AgentKind() != KindCodex || fb == "" || slices.Contains(st.Roles, fb) {
					continue
				}
				out = append(out, fmt.Sprintf("factory role %s runs on Codex in the %s kind's %s stage, which ends on %s: after a refusal its "+
					"codex_fallback %s runs on what the refused run left there (%s), which the factory has not set aside", name, kind,
					st.Name, st.End, fb, what))
			}
		}
	}
	return out
}

// databasesWithoutSetup warns of each [[pool]] and [[factory.repo]] with databases and no setup: nothing makes them for a
// new slot or copy, which then fails its checks and stays broken.
func (c *Config) databasesWithoutSetup() []string {
	var out []string
	warn := func(block, repo string, databases, setup []string) {
		if len(databases) > 0 && len(setup) == 0 {
			out = append(out, fmt.Sprintf("%s %s: it has databases and no setup, so nothing makes them and each new checkout stays broken: "+
				"set setup to the command that makes them, or remove databases", block, repo))
		}
	}
	for _, p := range c.Pools {
		warn("[[pool]]", p.Repo, p.Databases, p.Setup)
	}
	for _, r := range c.Factory.Repos {
		warn("[[factory.repo]]", r.Repo, r.Databases, r.Setup)
	}
	return out
}

// factoryWarnings lists what is valid but probably not what you meant: a
// Codex factory role with no fallback (after a Codex refusal its task waits
// for you), one whose fallback runs after a refusal on files the factory
// does not set aside (refusedFilesStay), a codex_fallback entry for a role
// that is not on Codex (the entry hands it no work, but one whose fallback
// runs beside it in a stage still makes it that stage's second reader,
// which asks no one itself), once a repository is configured, a
// later_without role no [[role]] has, and a staging env whose qa is set with
// QA off for lack of url or sign_in (StagingQAOff).
func (c *Config) factoryWarnings() []string {
	var out []string
	for _, r := range c.Factory.Roles {
		if r.AgentKind() == KindCodex && c.Factory.CodexFallback[r.Name] == "" {
			out = append(out, fmt.Sprintf("factory role %s runs on Codex and [factory] codex_fallback names no Claude role for it: after a Codex refusal its task waits for you", r.Name))
		}
	}
	out = append(out, c.refusedFilesStay()...)
	for _, key := range slices.Sorted(maps.Keys(c.Factory.CodexFallback)) {
		r, ok := c.FactoryRole(key)
		if !ok || r.AgentKind() == KindCodex {
			continue
		}
		fb := c.Factory.CodexFallback[key]
		if kind, stage, beside := c.factoryStageWith(key, fb); beside {
			out = append(out, fmt.Sprintf("factory.codex_fallback key %s is a %s role: no refusal hands its work to %s, but %s runs beside it "+
				"in the %s kind's %s stage, so it stays that stage's second reader and asks no one itself (%s = \"\" in codex_fallback gives "+
				"it a questions file of its own)", key, r.AgentKind(), fb, fb, kind, stage, key))
			continue
		}
		out = append(out, fmt.Sprintf("factory.codex_fallback key %s is a %s role: its fallback is not used", key, r.AgentKind()))
	}
	if len(c.Factory.Repos) > 0 {
		for _, name := range c.Factory.LocalReview.LaterWithout {
			if !slices.ContainsFunc(c.roles(), func(r Role) bool { return r.Matches(name) }) {
				out = append(out, fmt.Sprintf("factory.local_review.later_without names %q, which is no [[role]]: the later rounds run every review role", name))
			}
		}
	}
	out = append(out, c.StagingQAOff()...) // a qa key that predates url and sign_in: QA off on its env
	return out
}
