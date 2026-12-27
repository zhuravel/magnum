// Package config loads and validates config.toml (kept in the repository).
package config

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/zhuravel/magnum"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/systemd"
	"github.com/zhuravel/magnum/internal/terminal"
)

// Duration is a time.Duration that unmarshals from Go syntax ("30s", "5m",
// "2h") with whole days allowed in front ("30d", "1d12h").
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := ParseDuration(string(b))
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

// ParseDuration is time.ParseDuration plus a leading whole-day count: "7d",
// "30d", "1d12h". A day is 24 hours.
func ParseDuration(s string) (time.Duration, error) {
	days, rest, ok := strings.Cut(s, "d")
	if !ok {
		return time.ParseDuration(s)
	}
	n, err := strconv.ParseUint(days, 10, 16)
	if err != nil || days == "" {
		return 0, fmt.Errorf("time: invalid duration %q", s)
	}
	d := time.Duration(n) * 24 * time.Hour
	if rest == "" {
		return d, nil
	}
	r, err := time.ParseDuration(rest)
	if err != nil || r < 0 || strings.HasPrefix(rest, "+") {
		return 0, fmt.Errorf("time: invalid duration %q", s)
	}
	return d + r, nil
}

// DatabaseSuffix ends every pool database template ([[pool]] databases):
// the slot's slug follows the last "__", which is how magnum lists and
// guards a slot's databases.
const DatabaseSuffix = "__{slug}"

type Config struct {
	Daemon     Daemon     `toml:"daemon"`
	Herdr      Herdr      `toml:"herdr"`
	Terminal   Terminal   `toml:"terminal"`
	Panes      Panes      `toml:"panes"`
	Rex        Rex        `toml:"rex"`
	HerdrCore  HerdrCore  `toml:"herdr_core"`
	GitHub     GitHub     `toml:"github"`
	Pipeline   Pipeline   `toml:"pipeline"`
	Usage      Usage      `toml:"usage"`
	Triage     Triage     `toml:"triage"`
	Learn      Learn      `toml:"learn"`
	Notes      Notes      `toml:"notes"`
	Operator   Operator   `toml:"operator"`
	Board      Board      `toml:"board"`
	Nudge      Nudge      `toml:"nudge"`
	Webhooks   Webhooks   `toml:"webhooks"`
	Alerts     Alerts     `toml:"alerts"`
	Buttons    Buttons    `toml:"buttons"`
	Jira       Jira       `toml:"jira"`
	Linear     Linear     `toml:"linear"`
	Staging    Staging    `toml:"staging"`
	Eval       Eval       `toml:"eval"`
	Factory    Factory    `toml:"factory"`
	Identities []Identity `toml:"identity"`
	Watches    []Watch    `toml:"watch"`
	Pools      []Pool     `toml:"pool"`
	Repos      []Repo     `toml:"repo"`

	// Kinds are the agent CLIs ([kinds.<name>]) and Roles the review
	// pipeline ([[role]]). After Load or Defaults both hold the merged,
	// normalized result: built-in defaults, then the base
	// (config.defaults.toml or a file), then the user config. Read them
	// through KindSpec, RolesFor, JudgeFor and RoleByNameOrAlias.
	Kinds map[string]Kind `toml:"kinds"`
	Roles []Role          `toml:"role"`
	// SpendLevels are the [spend.<level>] tables, by level name, then role
	// name: the keys a level of [pipeline] spend sets on a role, a review
	// [[role]] or a [[factory.role]]. A level that is not low, medium or
	// high is the operator's own. Load merges the user config's tables into
	// the base's level by level, role by role and key by key, and Roles and
	// Factory.Roles already hold the active level's keys (applySpend).
	SpendLevels map[string]map[string]SpendRole `toml:"spend"`

	// Layout is filled by Load; it is not part of the file.
	Layout paths.Layout `toml:"-"`
	// Sources are what Load read, base first: a file, or BuiltinDefaults,
	// then the user layer when there was one.
	Sources []string `toml:"-"`

	// snapshot is the prompt text the daemon loaded at startup
	// (SnapshotPrompts); nil = prompts are read from disk when resolved.
	// Set once, before the daemon starts its goroutines.
	snapshot *PromptSnapshot
	// idleFallbacks are the [daemon] reviewer_timeout and judge_timeout keys
	// a loaded file sets although every role they are the fallback of sets
	// its own timeout (Load; Warnings names them).
	idleFallbacks []string
	// userSum is the SHA-256 of the user layer Load read, userRead whether
	// it read one (UserSum).
	userSum  [32]byte
	userRead bool
	// unspent are the roles as the layers set them, before any spend level
	// (BaseRole), and spendSet the keys the operator's [[role]] blocks set,
	// with which RolesAtLevel applies another level (buildPipeline).
	unspent  []Role
	spendSet map[string]map[string]bool
	// factorySet is the keys the operator's [[factory.role]] blocks set, by
	// role name (mergeFactory; never the embedded defaults' blocks): an
	// explicit key wins over the spend level's notch there too.
	factorySet map[string]map[string]bool
	// judgeFallbackSet: a file Load read (a base file or the user layer,
	// not the built-in defaults) writes [pipeline] judge_fallback, so its
	// value is validated as written; without it the built-in default
	// applies only where it is valid (Config.JudgeFallbackFor).
	judgeFallbackSet bool
}

type Daemon struct {
	PollInterval Duration `toml:"poll_interval"`
	// ObserveInterval is the review daemon's observe clock: how often it
	// reads herdr for the turns of the runs in flight, between the ticks
	// (0 = off: the tick observes alone).
	ObserveInterval          Duration `toml:"observe_interval"`
	MaxConcurrentReviews     int      `toml:"max_concurrent_reviews"`
	MaxTotalWorkingCodex     int      `toml:"max_total_working_codex"`
	PushQuietPeriod          Duration `toml:"push_quiet_period"`
	MinRereviewInterval      Duration `toml:"min_rereview_interval"`
	DraftMinRereviewInterval Duration `toml:"draft_min_rereview_interval"`
	OwnMinRereviewInterval   Duration `toml:"own_min_rereview_interval"` // MinRereviewInterval for the operator's own PRs (SelfLogins; an own draft takes the longer of it and the draft one; 0 = MinRereviewInterval; Config.ThrottleFor)
	MaxRoundsPerPRPerDay     int      `toml:"max_rounds_per_pr_per_day"`
	CloseGrace               Duration `toml:"close_grace"`
	ReviewerTimeout          Duration `toml:"reviewer_timeout"` // timeout of a non-judge role that sets none (a role's own wins; config.defaults.toml's roles set theirs)
	JudgeTimeout             Duration `toml:"judge_timeout"`    // timeout of a judge role that sets none (likewise)
	AgentStartStagger        Duration `toml:"agent_start_stagger"`
	MinWarm                  Duration `toml:"min_warm"`
	HumanCooldown            Duration `toml:"human_cooldown"`
	ReconcileInterval        Duration `toml:"reconcile_interval"`
	DefaultRepo              string   `toml:"default_repo"`
	QuietHours               string   `toml:"quiet_hours"` // "01:00-07:00" local, optional
	MinFreeDiskGB            int      `toml:"min_free_disk_gb"`
	// KeepEvents and KeepRequests are how long the daemon keeps audit events
	// and handled CLI requests (0 = forever); it prunes older rows on every
	// reconcile.
	KeepEvents   Duration `toml:"keep_events"`
	KeepRequests Duration `toml:"keep_requests"`
	// MaxRoundRestarts bounds how often one round starts its reviewers over
	// on a head pushed while they run (before the judge is prompted); later
	// pushes leave the round on the head it has. 0 = never restart.
	MaxRoundRestarts int `toml:"max_round_restarts"`
	// BurstQuietPeriod replaces PushQuietPeriod (when longer) for a PR whose
	// head changed BurstPushes times or more within BurstWindow up to its
	// last push: an author pushing in a burst gets a longer quiet period
	// before the next round. A zero value turns the rule off. A [[watch]]
	// may override each (Config.ThrottleFor).
	BurstQuietPeriod Duration `toml:"burst_quiet_period"`
	BurstPushes      int      `toml:"burst_pushes"`
	BurstWindow      Duration `toml:"burst_window"`
	// ModelLimitCooldown is how long a model that hit its own limit
	// (health pattern model_limit) counts as limited when the pane text
	// names no reset time (a limit hit again within a day of the last one's
	// end lasts twice that one's span, up to 24h: agents.RecordModelLimit);
	// sessions use their role's fallback_models, else the kind's, meanwhile.
	ModelLimitCooldown Duration `toml:"model_limit_cooldown"`
	// ParkIdleAfter parks a live agent of a reviewed or ineligible PR (a
	// draft, a mute or a skip after its review) once it has been idle this
	// long since its own last activity and the end of the PR's last round,
	// fix job or whiteboard job, whichever is later (it resumes on the PR's
	// next round); 0 = never; 15m by default. A judge role waits
	// Pipeline.JudgeFreshAfter instead when that is longer. While some agent
	// of the PR is not past its threshold, the ones past theirs that have a
	// conversation to resume are parked alone; once all are, the PR's park
	// takes them with the workspace. A PR waiting for a round is parked the
	// same way when its wait is a pause, a drain, the daily cap or ends more
	// than this far away. Pinned or held slots, PRs that need attention and
	// PRs with human activity within HumanCooldown are left alone.
	ParkIdleAfter Duration `toml:"park_idle_after"`
	// SkipTrivialDeltas are the kinds of change a push may consist of
	// without a re-review (TrivialDeltaClasses: comments, whitespace,
	// docs, base, empty; default all five, [] = re-review every push): the review
	// of the earlier commit then stands for the new head. A [[watch]] may
	// override it (Config.TrivialDeltas).
	SkipTrivialDeltas []string `toml:"skip_trivial_deltas"`
	// RequestDebounce is how long a review round waits after a review
	// request for your login (Config.OperatorIdentity) or a posting
	// identity (or a team in a watch's request_teams), or after a draft
	// became ready for review, counted from the later of that and the last
	// push. Such a requested round skips every other timing rule and the
	// daily cap; 0 = no wait.
	RequestDebounce Duration `toml:"request_debounce"`
	// ReplyDebounce is how long after the last reply on magnum's latest
	// review (the PR author's review or comment, or a reply in one of
	// magnum's threads by the author or a repository owner, member or
	// collaborator) a reviewed PR whose head has not moved waits before
	// its judge alone re-decides the threads; 0 = replies start no round.
	// ReplyMinInterval spaces such rounds of one PR and head (0 = no wait).
	// A push meanwhile wins: the re-review it gets reads the replies.
	ReplyDebounce    Duration `toml:"reply_debounce"`
	ReplyMinInterval Duration `toml:"reply_min_interval"`
	// RereviewMinLines is the smallest unreviewed delta an automatic
	// re-review runs for after the quiet period: changed lines (additions
	// plus deletions) the trivial-delta classifier counts as code, since the
	// reviewed commit (after a push that merged the base branch or rebased,
	// the change in the PR's own diff against its base). A smaller delta
	// without an added file waits for more pushes or RereviewMaxWait since
	// its first push, whichever is first.
	// 0 = no threshold. A [[watch]] may override both (Config.ThrottleFor).
	RereviewMinLines int      `toml:"rereview_min_lines"`
	RereviewMaxWait  Duration `toml:"rereview_max_wait"`
	// DeltaCheck (default true): a re-review whose delta since the reviewed
	// commit has more than 0 and fewer than RereviewMinLines changed code
	// lines and adds no file (modified binary files count 0 lines) does not
	// wait for RereviewMaxWait: after the quiet period only the judge
	// checks those commits, in its own session at its rereview_effort, and
	// an App's approval stands meanwhile (for at most an hour after the
	// push). false keeps the threshold's wait and a full round. A [[watch]]
	// may override it (Config.ThrottleFor).
	DeltaCheck bool `toml:"delta_check"`
	// RestartOnNewBuild lets the daemon restart itself on a new binary
	// on disk (the one launchd starts) once it passes its configuration
	// check: at the first tick no round is claiming, reviewing or
	// verifying, it exits for launchd to start the new build. Dispatch never
	// stops for it. Needs launchd (`magnum install`), or off macOS the
	// systemd unit SystemdUnit (Restart=always).
	RestartOnNewBuild bool `toml:"restart_on_new_build"`
	// SystemdUnit is the system unit that runs the review daemon off macOS
	// (systemd.DefaultReviewUnit): daemon-restart and install send its main
	// process SIGTERM and wait for the new one Restart=always starts, and
	// status and doctor read it with `systemctl show`. The server's
	// infrastructure writes the unit; magnum never writes, starts or stops
	// one.
	SystemdUnit string `toml:"systemd_unit"`
	// ShellPath (default true): at its start, before it runs anything, the
	// daemon asks the operator's login shell for its PATH (`$SHELL -ilc`, 20
	// s at most) and appends the directories its own PATH lacks, which stays
	// first, so every command it starts finds the tools only the shell's
	// exports name (DBngin's MySQL, PostgreSQL and Redis). A change of the
	// shell's PATH takes effect at the next start. The CLI keeps its own
	// environment. The factory daemon takes the same PATH at its start, for
	// its copies' setup, reset and precheck commands.
	ShellPath bool `toml:"shell_path"`
	// OpenHold is how long a restore by `magnum open` (the board's o) holds
	// the PR and its slot for the operator, as a pin does: until the later
	// of the open plus OpenHold and the end of HumanCooldown after the last
	// input in the PR's panes (OpenHoldEnd), when the hold ends by itself.
	// 0 pins for good, until `magnum unpin`.
	OpenHold Duration `toml:"open_hold"`

	// The machine's guards against the agents' test runs (machine_guards.go).
	// StraySweep (default true) stops, at most once a minute, the process
	// groups an agent left behind under launchd in a scratch folder that is
	// gone or whose round ended 10 minutes ago. MemoryHoldAfter (default
	// 10m) holds new automatic review rounds once the memory pressure stayed
	// at warn or critical that long (0 = never). MemoryHoldRounds (default
	// 1) is how many review rounds may run while the hold holds and the
	// pressure is at warn: dispatch still starts an automatic round while
	// fewer run (at critical none; 0 = the hold holds every automatic
	// round). MemoryHoldParkAfter (default 2m) is how long an idle agent
	// idles before the idle park takes it while the hold holds, when that is
	// shorter than park_idle_after (a judge keeps judge_fresh_after until
	// the pressure is critical; 0 = the hold parks no sooner). TestWorkers
	// (default 2) caps the workers of the test runners the review panes
	// start, through the env they read (TestWorkerEnv; 0 = no cap).
	StraySweep          bool     `toml:"stray_sweep"`
	MemoryHoldAfter     Duration `toml:"memory_hold_after"`
	MemoryHoldRounds    int      `toml:"memory_hold_rounds"`
	MemoryHoldParkAfter Duration `toml:"memory_hold_park_after"`
	TestWorkers         int      `toml:"test_workers"`

	// RunawayProcs and RunawayMemoryPercent are the runaway guard's limits
	// (internal/runaway, machine_guards.go): a process group that magnum's
	// agents started, every member proven by its pane's MAGNUM_SCRATCH and
	// its working directory, is killed once it has at least RunawayProcs live processes (default 400;
	// 0 = off, else at least 100), or, while the kernel reports memory
	// pressure at warn or critical, once its resident memory is at least
	// RunawayMemoryPercent of the physical memory (default 50; 0 = off, else
	// 20 to 95), each in two samples in a row.
	RunawayProcs         int `toml:"runaway_procs"`
	RunawayMemoryPercent int `toml:"runaway_memory_percent"`

	// RoundOverdueAfter (default 2h, round_overdue.go) is the round alarm's
	// bound: a PR whose review round has been due and not started this
	// long, quiet_hours not counted, raises the alarm once per stall,
	// whatever gate holds it, except the operator's own holds and the waits
	// that are expected or have their own alert (engine round_overdue.go).
	// 0 = off; else at least 30m.
	RoundOverdueAfter Duration `toml:"round_overdue_after"`

	// SlotAutoRepairEvery (default 6h, slot_auto_repair.go) is how often at
	// most the daemon repairs the same broken pool slot by itself: it runs
	// `magnum slots repair`'s repair on one broken slot at a time, the one
	// broken longest first, and repairs that slot again no sooner than this
	// after its last automatic repair began (engine slot_auto_repair.go).
	// 0 = off; never negative.
	SlotAutoRepairEvery Duration `toml:"slot_auto_repair_every"`
}

// CooldownUntil is at + human_cooldown, the end of the human cooldown a
// PR's human_active_at (at: someone typed into its panes) began: the PR's
// prompts, rounds, parking and slot release wait while now is before it.
// Zero, which holds nothing, when at is nil or human_cooldown is 0.
func (d Daemon) CooldownUntil(at *time.Time) time.Time {
	if at == nil || d.HumanCooldown.Duration <= 0 {
		return time.Time{}
	}
	return at.Add(d.HumanCooldown.Duration)
}

// TrivialDeltaClasses are the values of skip_trivial_deltas: a push that
// only changes comment lines, only whitespace (blank lines, re-indented
// code where indentation carries no meaning), only documentation files, or
// only merges the base branch (or rebases onto it) and adds nothing beyond
// git's merge of the reviewed commit with the base commit its head is built
// on (base; when git cannot answer, the PR's own diff against its base left
// as it was), or consists of commits that change no file, an empty commit
// to re-run CI (empty). A base merge that also changes only comments,
// whitespace or docs beyond git's merge is trivial with base and those.
var TrivialDeltaClasses = []string{"comments", "whitespace", "docs", "base", "empty"}

// Usage is the [usage] section: subscription budgets the scheduler watches.
// Codex's budget is read from Codex's own session files (internal/usage).
type Usage struct {
	// CodexSoft: at or above this share (percent) of the Codex budget used,
	// automatic full re-reviews wait; first reviews, delta checks, re-reviews
	// of the same head, reply rounds and requested or forced reviews still
	// run. 0 = off.
	CodexSoft float64 `toml:"codex_soft"`
	// CodexHard: at or above this share every kind backed by Codex pauses
	// until the budget drops below it again. 0 = off.
	CodexHard float64 `toml:"codex_hard"`
	// CodexHardFallback: while CodexHard pauses Codex, a review round, and
	// the factory's local review, runs without Codex instead of waiting: the
	// watch's judge_fallback judges in a Codex judge's place, and the Codex
	// reviewers (agent and shell roles) sit out. A Codex judge without a
	// fallback still waits, and such a round never approves. Default false:
	// rounds wait for the cap until the operator turns it on.
	CodexHardFallback bool `toml:"codex_hard_fallback"`
	// CodexHome is the CODEX_HOME whose sessions are read; "" = $CODEX_HOME,
	// else ~/.codex.
	CodexHome string `toml:"codex_home"`
}

// DefaultBudgetFloor is [github] budget_floor's default: about a tenth of a
// user's hourly GraphQL budget of 5,000 points.
const DefaultBudgetFloor = 500

// MaxBudgetFloor is the highest budget_floor: a user's whole hourly budget.
const MaxBudgetFloor = 5000

// GitHub tunes how magnum reaches the GitHub REST API itself (App JWT and
// installation-token calls; everything else already runs through gh), and
// how much of an identity's GraphQL budget new work leaves (budget_floor).
type GitHub struct {
	// Transport is "gh" (default: requests run as `gh api --include`, so only
	// the signed gh binary talks to GitHub, which outbound firewalls such as
	// Little Snitch already allow) or "direct" (Go net/http).
	Transport string `toml:"transport"`
	// BudgetFloor is the GraphQL budget (points left of the hour's) below
	// which the daemon starts no new work that reads GitHub as an identity:
	// rounds, fix jobs, whiteboards, the retro and notes curations wait for
	// that identity's budget to recover, while running rounds finish and the
	// poll keeps its own floor of 50. 0 = off; at most 5000.
	BudgetFloor int `toml:"budget_floor"`
	// Bots are the logins of accounts that act as bots though GitHub keeps
	// them as users, with no "[bot]" (a company's deploy or status
	// account): github.IsBot counts them as bots everywhere, in any case
	// and with or without "[bot]" (github.SetBots, which the CLI sets as it
	// loads the config). None by default.
	Bots []string `toml:"bots"`
	// FetchAsPoll makes magnum's fetches, clones and ls-remotes of a
	// github.com repository go as the poll identity of its watch
	// (Config.PollIdentityFor): over HTTPS, gh git's only credential
	// helper, in that identity's gh config dir. Off (default): a fetch goes
	// as before, through gh's default login or the user's own helper.
	FetchAsPoll bool `toml:"fetch_as_poll"`
}

type Herdr struct {
	// Socket is your herdr session's socket: toasts show there, the slot
	// guards read your agents there, and the plugin and the LaunchAgent's
	// HERDR_SOCKET_PATH name it.
	Socket string `toml:"socket"`
	// ReviewSession is the herdr session magnum's review panes live in
	// (`herdr --session <name>`): "" = yours, Socket and [terminal]
	// session (Config.ReviewHerdr).
	ReviewSession string `toml:"review_session"`
	// ReviewSocket is that session's socket: "" = the named session's own
	// (herdr.SessionSocket). Absolute after ~ expands; it needs
	// ReviewSession, whose name the reveal opens.
	ReviewSocket     string `toml:"review_socket"`
	Notify           bool   `toml:"notify"`
	ToastEveryReview bool   `toml:"toast_every_review"`
	// UrgentPush is the program an urgent toast also runs, beside its
	// banner, as `<prog> notify --source magnum --title <title> --
	// <message>` (a phone push; notify.Notifier.UrgentPush): its name on
	// PATH or an absolute path (~ expands); "" = none. It is a toast, so
	// Notify off turns it off too.
	UrgentPush string `toml:"urgent_push"`
}

type Terminal struct {
	App               string `toml:"app"`      // Terminal | iTerm2 | Ghostty | WezTerm | custom | generic
	Session           string `toml:"session"`  // herdr session name
	Launcher          string `toml:"launcher"` // custom launcher template with {herdr} {args} {command}
	RevealOnAttention bool   `toml:"reveal_on_attention"`
	// Mouse enables mouse support on the PR board and the status dashboard
	// (wheel, clicks, header sort, column drag, right-click menu); the m key
	// toggles it live.
	Mouse bool `toml:"mouse"`
	// Icons is the symbols the PR board and the status dashboard draw:
	// "nerd" Nerd Font icons and emoji (colored marks for states, verdicts
	// and finding priorities; needs a Nerd Font), "unicode" Unicode symbols
	// any font has (the default, also when empty), "ascii" plain ASCII.
	Icons string `toml:"icons"`
}

type Identity struct {
	Name            string `toml:"name"`
	Kind            string `toml:"kind"` // gh | app
	Login           string `toml:"login"`
	AppID           int64  `toml:"app_id"`
	ClientID        string `toml:"client_id"`
	InstallationID  int64  `toml:"installation_id"`
	PrivateKeyEnv   string `toml:"private_key_env"`   // the env var holding the PEM (text or a path)
	PrivateKeyFile  string `toml:"private_key_file"`  // the PEM file (~ and paths relative to the user config's directory resolved); wins over private_key_env
	NoFindingsEvent string `toml:"no_findings_event"` // APPROVE | COMMENT
	BlockingEvent   string `toml:"blocking_event"`    // REQUEST_CHANGES | COMMENT
	DismissOwnStale *bool  `toml:"dismiss_own_stale_change_requests"`
	// ReviewFooter is the template of the footer magnum appends to the
	// identity's reviews, for the PR's author (nil = DefaultReviewFooter,
	// "" = none); see Footer and FooterData.
	ReviewFooter *string `toml:"review_footer"`
	// TokenRepositories and TokenPermissions narrow every installation
	// token magnum mints for an App identity (kind app only): the
	// repositories, by name within the installation's account, and the
	// permissions ("read" or "write" by GitHub's permission name) GitHub's
	// access_tokens call takes. Unset = the installation's whole access, as
	// before. A fixer App (Config.DedicatedFixApp) must set both, with
	// contents and pull_requests write and nothing else.
	TokenRepositories []string          `toml:"token_repositories"`
	TokenPermissions  map[string]string `toml:"token_permissions"`
	// UserID is an App's bot user's numeric GitHub id (kind app only; 0 =
	// unset): a fixer App's commits carry <user_id>+<login>@users.noreply.github.com.
	UserID int64 `toml:"user_id"`
	// GHConfigDir is the gh config directory a kind gh identity acts in
	// (GH_CONFIG_DIR; ~ and paths relative to the user config's directory
	// resolved): a login of your own account apart from gh's default one,
	// such as one owner's fine-grained token. Every gh call as the identity
	// reads it: approvals, CI dispatch, the factory's PR open, its panes'
	// gh. "" = gh's default login, as before.
	GHConfigDir string `toml:"gh_config_dir"`
	// KeyBroker is the Unix socket of the key broker that holds the App's
	// key on a server (kind app only; ~ expanded, absolute): magnum asks it
	// for the App's installation tokens and its GET /app instead of signing
	// a JWT itself, so the App names no private_key_file or private_key_env,
	// and token_repositories and token_permissions narrow every mint (the
	// broker refuses one that does not). "" = the App's own key, as before.
	KeyBroker string `toml:"key_broker"`
	// Former marks an App identity magnum no longer posts, polls or mints
	// as, declared only so that the reviews its login posted stay magnum's
	// (a PR's former logins, engine.KVPRFormerIdentities): it takes only
	// name, kind = "app" and login, and nothing may act as it.
	Former bool `toml:"former"`
}

// DismissStale reports whether the identity dismisses its own stale CHANGES_REQUESTED.
func (i Identity) DismissStale() bool {
	if i.DismissOwnStale != nil {
		return *i.DismissOwnStale
	}
	return i.Kind == "app"
}

// Watch is a [[watch]] block: an owner's repositories magnum reviews, who
// polls and posts on them, and the keys that override the daemon's and the
// pipeline's for their PRs.
type Watch struct {
	Owner               string   `toml:"owner"`
	Include             []string `toml:"include"`
	Exclude             []string `toml:"exclude"`
	Identity            string   `toml:"identity"`
	PollIdentity        string   `toml:"poll_identity"`
	CloneRoot           string   `toml:"clone_root"`
	IncludeDrafts       *bool    `toml:"include_drafts"`
	IncludeOwn          *bool    `toml:"include_own"` // default true; false skips a PR by any of SelfLogins (OwnIncluded)
	SkipBotAuthors      *bool    `toml:"skip_bot_authors"`
	SkipAuthors         []string `toml:"skip_authors"`
	SkipLabels          []string `toml:"skip_labels"`
	SkipCrossRepository *bool    `toml:"skip_cross_repository"`
	// IncludeReviewedDrafts (default true): with include_drafts = false, a
	// draft magnum already posted a review on is re-reviewed at its pushes
	// like a ready PR (DraftSkipped); false leaves it to a request.
	IncludeReviewedDrafts *bool `toml:"include_reviewed_drafts"`
	// SkipDepartedAuthors (default true): a PR from a branch of the
	// repository whose author is no longer an owner, member or collaborator
	// of it (GitHub's authorAssociation) was opened by someone who left; it
	// is not reviewed. Fork PRs are skip_cross_repository's business, and a
	// bot's PR the bot rule lets through is never read as departed (an
	// App's association is NONE whatever its installation writes).
	SkipDepartedAuthors *bool `toml:"skip_departed_authors"`
	// AllowBotAuthors are the GitHub logins of bots whose PRs are reviewed
	// although skip_bot_authors skips bots (any case, with or without
	// "[bot]"; see Config.AllowsBotAuthor): an App that writes code for the
	// team, not every dependency bot. skip_authors wins over it; with
	// skip_bot_authors = false it changes nothing. A [[repo]] block's adds
	// to it.
	AllowBotAuthors []string `toml:"allow_bot_authors"`
	// SkipPaths are path globs ("**" matches whole directories, "*" never
	// crosses "/"; see MatchPath): a PR is not reviewed when every file it
	// changes (a rename counts both names) matches one of them. A PR whose
	// file list is unknown or longer than GitHub lists is never skipped.
	SkipPaths []string `toml:"skip_paths"`
	// Roles names the [[role]]s (names or aliases) this watch runs; empty
	// = every role. Exactly one of them must be a judge.
	Roles []string `toml:"roles"`
	// Panes is the backend of this watch's review panes (bridge S13, D3):
	// "" follows [panes] backend (the default), and so does its own name;
	// another of "herdr", "rex" or "herdr-core" routes the watch's PRs to
	// that backend's review place ([herdr] review_session, [rex]
	// review_session, [herdr_core] review_space) beside the daemon's own,
	// their ids prefixed (terminal.Route). A change while the watch's PRs
	// hold ids of another place is that watch's move (engine
	// watch_move.go). The factory, its local review and your session never
	// follow it.
	Panes string `toml:"panes"`
	// BurstQuietPeriod, BurstPushes and BurstWindow override the [daemon]
	// keys of the same names for this watch's PRs: a zero duration or an
	// unset burst_pushes keeps the daemon's, burst_pushes = 0 turns the rule
	// off for the watch. See Config.ThrottleFor.
	BurstQuietPeriod Duration `toml:"burst_quiet_period"`
	BurstPushes      *int     `toml:"burst_pushes"`
	BurstWindow      Duration `toml:"burst_window"`
	// KeepApprovals keeps the approvals an App identity posted on the
	// watch's PRs when they get new commits (default false: magnum
	// dismisses them until the re-review posts). A [[repo]] block's
	// keep_approvals overrides it.
	KeepApprovals bool `toml:"keep_approvals"`
	// Stakes is what the watch's repositories put at risk, in the
	// operator's words (one line of at most StakesMax characters; "" =
	// unsaid): the judge sizes each harm against it. A [[repo]] block's
	// stakes wins over it (see Config.StakesFor).
	Stakes string `toml:"stakes"`
	// Trackers are [board] trackers templates for the watch's PRs: an issue
	// key prefix named here wins over [board]'s ("PR-" in another tracker
	// than the other owners'); a [[repo]] block's wins over these. See
	// Config.TrackersFor.
	Trackers []string `toml:"trackers"`
	// SkipTrivialDeltas overrides [daemon] skip_trivial_deltas for the
	// watch's PRs: nil (unset) keeps the daemon's, [] re-reviews every push.
	SkipTrivialDeltas []string `toml:"skip_trivial_deltas"`
	// RereviewMinLines and RereviewMaxWait override the [daemon] keys of the
	// same names for this watch's PRs: unset rereview_min_lines or a zero
	// duration keeps the daemon's, rereview_min_lines = 0 turns the
	// threshold off for the watch.
	RereviewMinLines *int     `toml:"rereview_min_lines"`
	RereviewMaxWait  Duration `toml:"rereview_max_wait"`
	// DeltaCheck overrides [daemon] delta_check for this watch's PRs (unset
	// keeps the daemon's).
	DeltaCheck *bool `toml:"delta_check"`
	// OwnMinRereviewInterval overrides [daemon] own_min_rereview_interval
	// for this watch's PRs the operator authored (a zero duration keeps the
	// daemon's).
	OwnMinRereviewInterval Duration `toml:"own_min_rereview_interval"`
	// JudgeOwnPass overrides [pipeline] judge_own_pass for this watch's PRs
	// ("" keeps the pipeline's; see Config.JudgeOwnPassFor).
	JudgeOwnPass string `toml:"judge_own_pass"`
	// JudgeFallback overrides [pipeline] judge_fallback for this watch's
	// PRs ("" keeps the pipeline's; see Config.JudgeFallbackFor).
	JudgeFallback string `toml:"judge_fallback"`
	// FixRole, FixCycles and Autofix override [pipeline] fix_role,
	// fix_cycles and autofix for this watch's PRs: unset keeps the
	// pipeline's, a fix_role of "" switches the fix job off for the watch
	// (see Config.FixRoleFor, FixCyclesFor, AutofixFor).
	FixRole   *string `toml:"fix_role"`
	FixCycles *int    `toml:"fix_cycles"`
	Autofix   string  `toml:"autofix"`
	// FixIdentity names the [[identity]] the fixer of this watch's PRs acts
	// as, over the fix role's own identity ("" = the role's, else the poll
	// identity; see Config.FixRoleFor): the operator's gh identity, or a
	// GitHub App of the fixer's own (Config.DedicatedFixApp), one per
	// installation.
	FixIdentity string `toml:"fix_identity"`
	// Whiteboard and WhiteboardRole override [pipeline] whiteboard and
	// whiteboard_role for this watch's PRs: unset keeps the pipeline's, a
	// whiteboard of false switches the automatic job off for the watch, a
	// whiteboard_role of "" switches the job off altogether (see
	// Config.WhiteboardFor, WhiteboardRoleFor).
	Whiteboard     *bool   `toml:"whiteboard"`
	WhiteboardRole *string `toml:"whiteboard_role"`
	// StatusComment overrides [pipeline] status_comment for this watch's
	// PRs: unset keeps the pipeline's, false switches the review status
	// comment off for the watch, true on (see Config.StatusCommentFor).
	StatusComment *bool `toml:"status_comment"`
	// RelatedLookback and RelatedIgnore override [pipeline]
	// related_lookback and related_ignore for this watch's PRs: unset keeps
	// the pipeline's, a related_lookback of "0s" turns the lookback off (open
	// PRs only, as in [pipeline]) and related_ignore = [] ignores no path.
	// See Config.RelatedFor.
	RelatedLookback *Duration `toml:"related_lookback"`
	RelatedIgnore   []string  `toml:"related_ignore"`
	// RequestTeams are team slugs whose review requests count like a
	// request for your login (request_debounce); other teams' do not.
	RequestTeams []string `toml:"request_teams"`
	// AutoApprove names the watch's repositories (names, any case, or "*"
	// for every one it covers) on whose PRs magnum posts an approval as
	// AutoApproveAs once its own review of the head found nothing that must
	// be fixed before merging (engine autoapprove.go); empty = never (the
	// default). AutoApproveAs is an [[identity]] of kind gh: the operator's
	// own account, whose approval GitHub counts (an App's does not). With or
	// without AutoApprove, the board's A on a PR that needs the operator
	// and `magnum approve --as` post the operator's approval as it (engine
	// verdict.go).
	AutoApprove   []string `toml:"auto_approve"`
	AutoApproveAs string   `toml:"auto_approve_as"`
	// AutoApproveBody is the approval's one-line body, a template of
	// AutoApproveData (nil = DefaultAutoApproveBody); magnum appends its
	// marker.
	AutoApproveBody *string `toml:"auto_approve_body"`
	// AutoApproveSkipAuthors are GitHub logins whose PRs magnum never
	// approves as AutoApproveAs on its own, however clean its review (any
	// case, with or without "[bot]"; see Config.AutoApproveSkipsAuthor):
	// someone whose PRs need a person's review. The board's A still
	// approves them, and an approval standing from before stays.
	AutoApproveSkipAuthors []string `toml:"auto_approve_skip_authors"`
	// AutoApproveAuthors, when set, are the only GitHub logins whose PRs
	// magnum approves as AutoApproveAs on its own, on every repository the
	// watch auto-approves (any case, with or without "[bot]"; see
	// Config.AutoApproveAllowsAuthor); a repository's [[repo]] list
	// replaces it there. Empty = no allowlist: every author not skipped.
	// A login AutoApproveSkipAuthors names is skipped all the same. The
	// board's A still approves anyone's PR, and an approval standing from
	// before stays.
	AutoApproveAuthors []string `toml:"auto_approve_authors"`
	// AutoApproveTrustedAuthors are GitHub logins the operator trusts fully
	// (any case, with or without "[bot]"; see Config.AutoApproveTrustsAuthor):
	// magnum approves their PRs as AutoApproveAs on its own also when they
	// change the review agents' instructions or hooks or the repository's
	// own workflows or actions, which it never approves for anyone else. A
	// repository's [[repo]] list adds to it there. Every other gate stays,
	// and a login the other author lists refuse is not trusted
	// (AutoApproveSkipAuthors wins). Empty = nobody (the default).
	AutoApproveTrustedAuthors []string `toml:"auto_approve_trusted_authors"`
	// TeamAuthors, when set, are the GitHub logins of the operator's team
	// (any case, with or without "[bot]"); a repository's [[repo]] list
	// replaces it there. Every other human author's PRs get the strict
	// review, whose clean verdict approves nothing (see
	// Config.StrictAuthor). Empty = nobody is strict.
	TeamAuthors []string `toml:"team_authors"`
	// ManualRepos names repositories of the watch (names, any case, no
	// owner or pattern) that are reviewed only when the operator asks
	// (`magnum review`, the board, the picker): their PRs are polled and
	// shown, but eligibility.Classify rejects them, so no push, new PR or
	// GitHub review request starts a round. See ManualRepo.
	ManualRepos []string `toml:"manual_repos"`
	// IgnoreChecks names checks magnum treats as absent wherever it reads
	// the CI of the watch's PRs (a third-party app's check that fails on
	// every PR), in required_checks' grammar: globs (path.Match,
	// case-sensitive) over check run names and commit status contexts, or
	// RequiredWorkflowPrefix and a glob over GitHub Actions workflows'
	// files and declared names (store.RequiredNames). A [[repo]] block's
	// list adds to it; see Config.IgnoreChecks. Empty = none (the default).
	IgnoreChecks []string `toml:"ignore_checks"`
	// Sandbox marks the switch day's trial watch (a repository of its own
	// for the factory's fix lane's rare paths): `magnum factory fix --fault
	// confirm` arms its fault on a PR of a watch marked so alone, and the
	// CLI and the factory daemon each read the mark in their own config.
	// Default false: no watch of real work takes a fault. See SandboxFor.
	Sandbox bool `toml:"sandbox"`
}

// SandboxFor reports whether the watch that covers repository fullName
// (owner/name) is marked as a sandbox ([[watch]] sandbox); false for a
// repository no watch covers.
func (c *Config) SandboxFor(fullName string) bool {
	w := c.WatchFor(fullName)
	return w != nil && w.Sandbox
}

// ManualRepo reports whether manual_repos names the repository name
// (without owner; any case). A blank name is never manual.
func (w Watch) ManualRepo(name string) bool {
	name = strings.TrimSpace(name)
	return name != "" && slices.ContainsFunc(w.ManualRepos, func(n string) bool { return strings.EqualFold(strings.TrimSpace(n), name) })
}

// TrivialDeltas is the skip_trivial_deltas that applies to w's PRs: the
// watch's when it sets one, else the daemon's. Empty = every push is
// re-reviewed.
func (c *Config) TrivialDeltas(w *Watch) []string {
	if w != nil && w.SkipTrivialDeltas != nil {
		return w.SkipTrivialDeltas
	}
	return c.Daemon.SkipTrivialDeltas
}

// ThrottleFor is the [daemon] section with w's burst, re-review delta,
// delta check and own PR interval overrides applied: the throttle settings
// (eligibility.Throttle) of w's PRs. A nil w is the daemon's.
func (c *Config) ThrottleFor(w *Watch) Daemon {
	d := c.Daemon
	if w == nil {
		return d
	}
	if w.BurstQuietPeriod.Duration > 0 {
		d.BurstQuietPeriod = w.BurstQuietPeriod
	}
	if w.BurstPushes != nil {
		d.BurstPushes = *w.BurstPushes
	}
	if w.BurstWindow.Duration > 0 {
		d.BurstWindow = w.BurstWindow
	}
	if w.RereviewMinLines != nil {
		d.RereviewMinLines = *w.RereviewMinLines
	}
	if w.RereviewMaxWait.Duration > 0 {
		d.RereviewMaxWait = w.RereviewMaxWait
	}
	if w.DeltaCheck != nil {
		d.DeltaCheck = *w.DeltaCheck
	}
	if w.OwnMinRereviewInterval.Duration > 0 {
		d.OwnMinRereviewInterval = w.OwnMinRereviewInterval
	}
	return d
}

func boolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

// DraftsIncluded is include_drafts (default false: the operator's choice,
// DECISIONS "Four built-in defaults follow what the operator chose by
// hand"). False skips drafts until they are ready for review, except that
// a review request for your login (Config.OperatorIdentity), a posting
// identity or a team of request_teams makes a draft eligible for the round
// the request starts (eligibility.PRFacts.Requested), and that a draft
// magnum already reviewed goes on (ReviewedDraftsIncluded).
func (w Watch) DraftsIncluded() bool { return boolOr(w.IncludeDrafts, false) }

// ReviewedDraftsIncluded is include_reviewed_drafts (default true). It
// matters only while DraftsIncluded is false.
func (w Watch) ReviewedDraftsIncluded() bool { return boolOr(w.IncludeReviewedDrafts, true) }

// DraftSkipped reports whether the watch skips a draft nobody asks a review
// of: include_drafts = false, unless magnum posted a review on the draft
// (reviewed) and include_reviewed_drafts follows it.
func (w Watch) DraftSkipped(reviewed bool) bool {
	return !w.DraftsIncluded() && !(reviewed && w.ReviewedDraftsIncluded())
}

func (w Watch) OwnIncluded() bool      { return boolOr(w.IncludeOwn, true) }
func (w Watch) BotsSkipped() bool      { return boolOr(w.SkipBotAuthors, true) }
func (w Watch) CrossRepoSkipped() bool { return boolOr(w.SkipCrossRepository, true) }

// DepartedAuthorsSkipped is SkipDepartedAuthors with its default (true).
func (w Watch) DepartedAuthorsSkipped() bool { return boolOr(w.SkipDepartedAuthors, true) }

// Matches reports whether owner/name is covered by this watch: the owner
// equals w.Owner, no Exclude glob matches the name and an Include glob does
// (path.Match globs; case is ignored throughout).
func (w Watch) Matches(owner, name string) bool {
	if !strings.EqualFold(owner, w.Owner) {
		return false
	}
	// GitHub names are case-insensitive, like owners (above), RepoFor and
	// PoolFor: match with both sides lower-cased.
	name = strings.ToLower(name)
	for _, g := range w.Exclude {
		if ok, _ := path.Match(strings.ToLower(g), name); ok {
			return false
		}
	}
	for _, g := range w.Include {
		if ok, _ := path.Match(strings.ToLower(g), name); ok {
			return true
		}
	}
	return false
}

type Pool struct {
	Repo            string            `toml:"repo"` // owner/name
	MainClone       string            `toml:"main_clone"`
	SlotName        string            `toml:"slot_name"` // review{n}
	SlotPath        string            `toml:"slot_path"` // ~/Projects/talkable.review{n}
	Base            string            `toml:"base"`
	Min             int               `toml:"min"`
	Max             int               `toml:"max"`
	IdleRemoveAfter Duration          `toml:"idle_remove_after"`
	MinFreeDiskGB   int               `toml:"min_free_disk_gb"`
	CopyFiles       []string          `toml:"copy_files"`
	StripEnv        []string          `toml:"strip_env"`
	MiseTools       map[string]string `toml:"mise_tools"` // selectors; the version each selects is set in [tools] of each checkout's rendered local mise file (slots.ToolSource)
	Setup           []string          `toml:"setup"`
	Teardown        []string          `toml:"teardown"`
	SchemaPaths     []string          `toml:"schema_paths"`
	ResetDB         []string          `toml:"reset_db"`
	PostCheckout    []string          `toml:"post_checkout"`
	Databases       []string          `toml:"databases"`
	Env             map[string]string `toml:"env"`
	// Services names the machine services the slots need (ServiceMySQL,
	// ServiceRedis, ServicePostgres), which the check of the machine's
	// services (internal/services) dials: a round of the pool waits while
	// one is down. Set, it replaces the inference of the pool's own: nil
	// (unset) is the MySQL when Databases is set, [] none. Its repository's
	// [[factory.repo]]'s services join them either way.
	Services []string `toml:"services"`
	// PostCheckoutPaths are pathspecs (SchemaPaths' rules) whose files at
	// the checkout's HEAD join the lockfiles PostCheckout reruns on: a
	// checkout whose matching files differ from the last run's reruns
	// PostCheckout, so a build the code reads (webpack's manifest of its
	// entry points) follows a base or a PR that adds an entry. None
	// matching adds nothing, as a missing lockfile does.
	PostCheckoutPaths []string `toml:"post_checkout_paths"`
	// ResetDBOnSchemaChange runs ResetDB before the reviewers of a round
	// whose checkout's files under SchemaPaths differ from those the slot's
	// databases were last loaded from (slots.CheckSchema), as the first
	// commands of the readiness step (see Prepare), so they carry the PR's
	// schema; they have the release's reset_db budget of their own, and
	// ReadyTimeout starts after them. The release then keeps the databases
	// as they are; false loads the base schema at release instead, as
	// before. nil = true; read it through ResetsDBOnSchemaChange.
	ResetDBOnSchemaChange *bool `toml:"reset_db_on_schema_change"`
	// Prepare and Ready make a round's checks work: before the reviewers
	// start, the round runs each prepare command (`bin/rails
	// db:test:prepare`), then each ready probe (exit 0 = ready), in the
	// checkout as `zsh -lc <command>` (the login shell the agents' tools
	// use; off macOS the user's own: execx.LoginShell) with the slot's
	// env, all within ReadyTimeout (default 5m). A
	// failure never stops the round: the judge's prompt lists it, so the
	// judge does not spend its time finding out what cannot run. A [[repo]]
	// block's keys of the same names replace these. See Config.ReadinessFor.
	// In a slot of a pool whose ResetDBOnSchemaChange reloads its slots'
	// databases (SchemaPaths and ResetDB set), the staging resolver's agent
	// runs the prepare commands too (none: ResetDB, all of it), in the merge
	// it resolves, to load the merge's schema into the slot's databases
	// before its specs, and the slot's next round reloads them; in any other
	// pool or a per-PR worktree it loads nothing.
	Prepare      []string `toml:"prepare"`
	Ready        []string `toml:"ready"`
	ReadyTimeout Duration `toml:"ready_timeout"`
}

// ResetsDBOnSchemaChange is ResetDBOnSchemaChange with its default (true).
func (p Pool) ResetsDBOnSchemaChange() bool { return boolOr(p.ResetDBOnSchemaChange, true) }

// Slot renders the name of slot n.
func (p Pool) Slot(n int) string { return strings.ReplaceAll(p.SlotName, "{n}", fmt.Sprint(n)) }

// Path renders the checkout path of slot n.
func (p Pool) Path(n int) string {
	return paths.Expand(strings.ReplaceAll(p.SlotPath, "{n}", fmt.Sprint(n)))
}

// DBNames renders the database names for a slug.
func (p Pool) DBNames(slug string) []string {
	out := make([]string, 0, len(p.Databases))
	for _, d := range p.Databases {
		out = append(out, strings.ReplaceAll(d, "{slug}", slug))
	}
	return out
}

// SlotEnv renders [pool.env] for a slot (blank values stay blank on purpose).
func (p Pool) SlotEnv(slot string) map[string]string {
	out := make(map[string]string, len(p.Env))
	for k, v := range p.Env {
		out[k] = strings.ReplaceAll(v, "{slot}", slot)
	}
	return out
}

// Repo is a [[repo]] block: the repository's verdicts (any watched
// repository, pooled or not) and setup for the per-PR worktrees of a
// repository without a pool. Without a block, a per-PR worktree runs the main clone's
// .config/wt.toml hooks (worktrunk); setup or teardown commands here replace
// those hooks (both of them), and wt_hooks = false ignores them without a
// replacement. Commands run in the worktree with WT_BRANCH=magnum-pr-<N> and
// the rendered env; they are not templated (use $WT_BRANCH).
type Repo struct {
	Repo      string            `toml:"repo"`       // owner/name
	Setup     []string          `toml:"setup"`      // after the worktree is created, before the review starts
	Teardown  []string          `toml:"teardown"`   // before the worktree is removed (failures are logged)
	WTHooks   *bool             `toml:"wt_hooks"`   // default true: use .config/wt.toml when setup/teardown are empty
	CopyFiles []string          `toml:"copy_files"` // relative to the main clone, copied when present
	StripEnv  []string          `toml:"strip_env"`  // keys dropped from the rendered local mise file
	Env       map[string]string `toml:"env"`        // {slug} {path} {clone}

	// The repository's verdicts, overriding the posting identity's (see
	// Config.VerdictsFor). Unlike the keys above, which configure per-PR
	// worktrees, these may also be set for a repository with a [[pool]].
	NoFindingsEvent string `toml:"no_findings_event"` // APPROVE | COMMENT
	BlockingEvent   string `toml:"blocking_event"`    // REQUEST_CHANGES | COMMENT

	// Verification readiness (see Pool.Prepare), with or without a
	// [[pool]]: each key that is set replaces the pool's.
	Prepare      []string `toml:"prepare"`
	Ready        []string `toml:"ready"`
	ReadyTimeout Duration `toml:"ready_timeout"`

	// KeepApprovals keeps an approval the posting App identity gave when the
	// PR gets new commits; by default magnum dismisses it until the
	// re-review posts. Overrides the watch's keep_approvals (see
	// Config.KeepApprovals).
	KeepApprovals *bool `toml:"keep_approvals"`

	// Stakes is what this repository puts at risk, in the operator's words
	// (one line of at most StakesMax characters; "" = the watch's): the
	// judge's prompts carry it as `stakes` and the claude reviewer's in one
	// sentence, never a stakes block of the checkout, which is PR content
	// (see Config.StakesFor).
	Stakes string `toml:"stakes"`

	// MaxSimplifications is how many simplifications the judge posts at
	// most on this repository's PRs, overriding [pipeline]
	// max_simplifications (0 = [pipeline]'s; at most MaxSimplificationsMax;
	// see Config.MaxSimplificationsFor).
	MaxSimplifications int `toml:"max_simplifications"`

	// AutoApproveSkipAuthors adds GitHub logins to the covering watch's
	// auto_approve_skip_authors for this repository's PRs alone.
	AutoApproveSkipAuthors []string `toml:"auto_approve_skip_authors"`

	// AutoApproveAuthors, when set (non-empty), replaces the covering
	// watch's auto_approve_authors for this repository's PRs alone: only
	// these logins' PRs are approved as the operator on their own there.
	AutoApproveAuthors []string `toml:"auto_approve_authors"`

	// AutoApproveTrustedAuthors adds GitHub logins to the covering watch's
	// auto_approve_trusted_authors for this repository's PRs alone.
	AutoApproveTrustedAuthors []string `toml:"auto_approve_trusted_authors"`

	// TeamAuthors, when set (non-empty), replaces the covering watch's
	// team_authors for this repository's PRs alone: every other human
	// author's PRs get the strict review there.
	TeamAuthors []string `toml:"team_authors"`

	// AllowBotAuthors adds bots' GitHub logins to the covering watch's
	// allow_bot_authors for this repository's PRs alone.
	AllowBotAuthors []string `toml:"allow_bot_authors"`

	// RequiredChecks are the checks a PR must pass to be ready, replacing
	// the ones GitHub requires on the default branch (rulesets or branch
	// protection, which a private repository on a free plan does not
	// expose): globs (path.Match, case-sensitive) over check run names and
	// commit status contexts, or RequiredWorkflowPrefix and a glob over
	// GitHub Actions workflows, matched against each one's file ("ci.yml")
	// and declared name ("CI") (every check of the workflow;
	// store.RequiredNames). The board shows their state, and the automatic
	// approval's CI gate counts only the checks they name (see
	// Config.RequiredChecks), one run per workflow file and name, a commit
	// status apart from a check run of its name. An entry with no run at a
	// head counts as not run there (never passed) only where CIDispatch is
	// set; else it leaves the decision to every check, as a workflow whose
	// path filters skip the head would.
	RequiredChecks []string `toml:"required_checks"`

	// IgnoreChecks adds checks to the covering watch's ignore_checks for
	// this repository's PRs alone: checks magnum treats as absent wherever
	// it reads their CI, named as RequiredChecks are (see
	// Config.IgnoreChecks).
	IgnoreChecks []string `toml:"ignore_checks"`

	// Trackers are [board] trackers templates for this repository's PRs; an
	// issue key prefix named here wins over its watch's and [board]'s (see
	// Config.TrackersFor).
	Trackers []string `toml:"trackers"`

	// CIDispatch names the workflow file of .github/workflows ("ci.yml")
	// that produces the repository's required checks, for a CI that runs
	// only when a PR opens: under autofix = "open" magnum starts it, at most
	// once per head, on an own PR whose required check did not run at its
	// head (see Config.CIDispatch); whatever autofix is, it starts it 2
	// minutes after each push magnum made to a PR (its merge of the PR's
	// parent, a fixer's push), once per head, never while a run of the
	// workflow on the PR's branch is in progress (engine's ciAfterPushes);
	// and a RequiredChecks entry with no run at a head counts as not run
	// there. "" (the default) starts nothing.
	CIDispatch string `toml:"ci_dispatch"`

	// CIDispatchAs names the [[identity]] that starts the CIDispatch
	// workflow (see Config.CIDispatchAs): one that can, where the watch's
	// poll identity cannot (an App with Actions: read only). With or
	// without CIDispatch, it also names who reads the runs at an own PR's
	// head and re-runs, once per head, a run that started no job (the
	// look's rule 11, under autofix = "open"). "" (the default) does both
	// as the poll identity.
	CIDispatchAs string `toml:"ci_dispatch_as"`

	// CIDispatchColleagues says whether magnum also starts the CIDispatch
	// workflow on a PR that is not the operator's (see
	// Config.CIDispatchColleagues): once per head, as CIDispatchAs, when
	// the PR is no draft and no fork, magnum's review of its head is clean,
	// and the required check's missing run is all that holds its automatic
	// approval. nil (unset) is true, the operator's decision of
	// 2026-11-19; it does nothing without CIDispatch and auto_approve.
	CIDispatchColleagues *bool `toml:"ci_dispatch_colleagues"`
}

// RequiredWorkflowPrefix marks a required_checks entry naming a whole
// GitHub Actions workflow ("workflow:CI"); store.RequiredWorkflowPrefix,
// which the matcher reads, spells it too.
const RequiredWorkflowPrefix = "workflow:"

// worktreeKeys reports whether the block sets any per-PR worktree key
// (everything but repo, the verdicts, readiness, keep_approvals, stakes,
// max_simplifications, auto_approve_skip_authors, auto_approve_authors,
// auto_approve_trusted_authors, team_authors, allow_bot_authors,
// required_checks, ignore_checks, trackers, ci_dispatch, ci_dispatch_as and
// ci_dispatch_colleagues).
func (r Repo) worktreeKeys() bool {
	return len(r.Setup) > 0 || len(r.Teardown) > 0 || r.WTHooks != nil || len(r.CopyFiles) > 0 || len(r.StripEnv) > 0 || len(r.Env) > 0
}

// WTHooksEnabled reports whether .config/wt.toml hooks may run (wt_hooks,
// default true).
func (r Repo) WTHooksEnabled() bool { return boolOr(r.WTHooks, true) }

// HasCommands reports whether the block supplies its own setup or teardown.
func (r Repo) HasCommands() bool { return len(r.Setup) > 0 || len(r.Teardown) > 0 }

// RenderEnv renders [repo.env] for a per-PR worktree: {slug} is the
// workspace name (magnum-pr-<N>), {path} the worktree and {clone} the main
// clone. Blank values stay blank on purpose.
func (r Repo) RenderEnv(slug, path, clone string) map[string]string {
	out := make(map[string]string, len(r.Env))
	rep := strings.NewReplacer("{slug}", slug, "{path}", path, "{clone}", clone)
	for k, v := range r.Env {
		out[k] = rep.Replace(v)
	}
	return out
}

// LoadOptions tunes LoadWithOptions.
type LoadOptions struct {
	// NoOverlay skips the user layer (the user config) even when it exists,
	// so the result depends on the base alone.
	NoOverlay bool
	// UserData, when non-nil, is the user layer's content, read from here
	// instead of the layout's UserConfig, which still names it in messages
	// and Sources (whether or not that file exists): a candidate checked
	// before it is written (the settings screen's save), exactly as Load
	// would read it from the file. An empty non-nil slice is an empty layer.
	UserData []byte
}

// BuiltinDefaults names the embedded base in messages and Sources.
const BuiltinDefaults = "built-in defaults (config.defaults.toml)"

// Load reads the configuration (see LoadWithOptions) with the zero
// LoadOptions.
func Load(layout paths.Layout, file string) (*Config, error) {
	return LoadWithOptions(layout, file, LoadOptions{})
}

// LoadWithOptions reads the configuration in two layers and validates it.
//
// The base is file (or $MAGNUM_CONFIG): a complete configuration replacing
// the built-in defaults; else a config.toml in the layout's home (a checkout
// from before the defaults were built in); else the built-in defaults, the
// repository's config.defaults.toml embedded in the binary.
//
// The user layer goes over it unless opts.NoOverlay: the layout's
// UserConfig (~/.config/magnum/config.toml) when it exists. It appends
// [[identity]], [[watch]], [[pool]] and [[repo]], and overrides keys (see
// applyOverlay). cfg.Sources lists what was read.
func LoadWithOptions(layout paths.Layout, file string, opts LoadOptions) (*Config, error) {
	if file == "" {
		file = os.Getenv("MAGNUM_CONFIG")
	}
	if file == "" && layout.Home != "" {
		if legacy := layout.Config(); fsx.Exists(legacy) {
			file = legacy
		}
	}
	cfg := Defaults()
	cfg.Layout = layout
	// Kinds and roles are merged key by key below; decoding into the
	// defaults would reuse their slice elements and replace whole map values.
	cfg.Kinds, cfg.Roles = nil, nil
	// [factory] is merged the same way (mergeFactory), onto the built-in
	// values, which Normalize has not touched yet.
	cfg.Factory = Factory{}
	name := file
	var md toml.MetaData
	var data []byte // nil: read file
	var err error
	if file != "" {
		md, err = toml.DecodeFile(file, cfg)
	} else {
		name, data = BuiltinDefaults, magnum.DefaultConfig
		md, err = toml.Decode(string(data), cfg)
	}
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", name, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return nil, fmt.Errorf("config %s: unknown keys: %v", name, undecoded)
	}
	cfg.learnModelFollowsKind(md)
	cfg.notesModelFollowsKind(md)
	base, err := readLayerData(name, data, data != nil, md, cfg.Kinds, cfg.Roles)
	if err != nil {
		return nil, err
	}
	fxRoles, err := readFactoryRoles(name, data, md)
	if err != nil {
		return nil, err
	}
	decoded := cfg.Factory
	cfg.Factory = DefaultFactory()
	cfg.overlayFactory(md, decoded, fxRoles, data != nil)
	cfg.Sources = []string{name}
	var over *layer
	if user := layout.UserConfig; user != "" && (opts.UserData != nil || fsx.Exists(user)) && !opts.NoOverlay {
		data := opts.UserData
		if data == nil {
			if data, err = os.ReadFile(user); err != nil {
				return nil, fmt.Errorf("config overlay %s: %w", user, err)
			}
		}
		if over, err = cfg.applyOverlay(user, data); err != nil {
			return nil, err
		}
		cfg.Sources = append(cfg.Sources, user)
		cfg.userSum, cfg.userRead = sha256.Sum256(data), true
	}
	cfg.buildPipeline(base, over)
	cfg.idleFallbacks = cfg.idleTimeoutFallbacks(base, over)
	cfg.judgeFallbackSet = slices.ContainsFunc([]*layer{base, over}, func(l *layer) bool {
		return l != nil && !l.builtin && l.md.IsDefined("pipeline", "judge_fallback")
	})
	cfg.expand()
	cfg.Normalize()
	cfg.expandPipeline()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("config %s: %w", strings.Join(cfg.Sources, " + "), err)
	}
	return cfg, nil
}

// applyOverlay merges the user config: [[identity]], [[watch]], [[pool]]
// and [[repo]] entries are appended; keys present under [daemon], [herdr], [terminal], [panes], [rex], [herdr_core],
// [github], [pipeline], [usage], [triage], [learn], [notes], [operator], [board], [nudge], [webhooks], [alerts], [buttons], [jira], [linear], [staging], [eval] and [factory] override the committed values key by key,
// and [spend.<level>] tables merge into the base's by level, role and key (mergeSpendLevels).
// Its [kinds.<name>] keys and [[role]] blocks are returned for buildPipeline:
// kind keys override key by key, a [[role]] named like an existing role
// overrides the keys it sets, any other [[role]] is appended.
func (c *Config) applyOverlay(path string, data []byte) (*layer, error) {
	var o Config
	md, err := toml.Decode(string(data), &o)
	if err != nil {
		return nil, fmt.Errorf("config overlay %s: %w", path, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return nil, fmt.Errorf("config overlay %s: unknown keys: %v", path, undecoded)
	}
	c.Identities = append(c.Identities, o.Identities...)
	c.Watches = append(c.Watches, o.Watches...)
	c.Pools = append(c.Pools, o.Pools...)
	c.Repos = append(c.Repos, o.Repos...)
	c.SpendLevels = mergeSpendLevels(c.SpendLevels, o.SpendLevels)
	overlaySection(md, "daemon", &c.Daemon, &o.Daemon)
	overlaySection(md, "herdr", &c.Herdr, &o.Herdr)
	overlaySection(md, "terminal", &c.Terminal, &o.Terminal)
	overlaySection(md, "panes", &c.Panes, &o.Panes)
	overlaySection(md, "rex", &c.Rex, &o.Rex)
	overlaySection(md, "herdr_core", &c.HerdrCore, &o.HerdrCore)
	overlaySection(md, "github", &c.GitHub, &o.GitHub)
	overlaySection(md, "pipeline", &c.Pipeline, &o.Pipeline)
	overlaySection(md, "usage", &c.Usage, &o.Usage)
	overlaySection(md, "triage", &c.Triage, &o.Triage)
	overlaySection(md, "learn", &c.Learn, &o.Learn)
	c.learnModelFollowsKind(md)
	overlaySection(md, "notes", &c.Notes, &o.Notes)
	c.notesModelFollowsKind(md)
	overlaySection(md, "operator", &c.Operator, &o.Operator)
	overlaySection(md, "board", &c.Board, &o.Board)
	overlaySection(md, "nudge", &c.Nudge, &o.Nudge)
	overlaySection(md, "webhooks", &c.Webhooks, &o.Webhooks)
	overlaySection(md, "alerts", &c.Alerts, &o.Alerts)
	overlaySection(md, "buttons", &c.Buttons, &o.Buttons)
	overlaySection(md, "jira", &c.Jira, &o.Jira)
	overlaySection(md, "linear", &c.Linear, &o.Linear)
	overlaySection(md, "staging", &c.Staging, &o.Staging)
	overlaySection(md, "eval", &c.Eval, &o.Eval)
	l, err := readLayerData(path, data, false, md, o.Kinds, o.Roles)
	if err != nil {
		return nil, fmt.Errorf("config overlay %s: %w", path, err)
	}
	fxRoles, err := readFactoryRoles(path, data, md)
	if err != nil {
		return nil, fmt.Errorf("config overlay %s: %w", path, err)
	}
	c.overlayFactory(md, o.Factory, fxRoles, false)
	return l, nil
}

// overlayFactory lays one layer's [factory] (src, decoded from the layer
// whose metadata is md; rawRoles are its [[factory.role]] tables as written;
// builtin says the layer is the embedded config.defaults.toml) over
// c.Factory: every key the layer defines replaces the value
// (overlaySection), and mergeFactory then puts back what merges instead.
func (c *Config) overlayFactory(md toml.MetaData, src Factory, rawRoles []map[string]any, builtin bool) {
	prev := c.Factory
	overlaySection(md, "factory", &c.Factory, &src)
	c.mergeFactory(md, prev, src, rawRoles, builtin)
}

// UserSum is the SHA-256 of the user layer's bytes as Load read them (the
// file, or LoadOptions.UserData); false when Load read no user layer (no
// file, or LoadOptions.NoOverlay). The daemon records it at startup
// (engine.KVDaemonConfigSum), so a saved config it does not run yet is told
// apart from the one it runs by content, not by a modification time.
func (c *Config) UserSum() ([32]byte, bool) { return c.userSum, c.userRead }

// BaseFile is the base configuration Load read in place of the built-in
// defaults (its file argument, $MAGNUM_CONFIG or a checkout's config.toml);
// "" when it read the built-in defaults. Loading again with it and the same
// layout reads the same layers.
func (c *Config) BaseFile() string {
	if len(c.Sources) == 0 || c.Sources[0] == BuiltinDefaults {
		return ""
	}
	return c.Sources[0]
}

// overlaySection copies every field of src whose toml key is defined in the
// overlay into dst.
func overlaySection(md toml.MetaData, section string, dst, src any) {
	dv := reflect.ValueOf(dst).Elem()
	sv := reflect.ValueOf(src).Elem()
	t := dv.Type()
	for i := range t.NumField() {
		tag, _, _ := strings.Cut(t.Field(i).Tag.Get("toml"), ",")
		if tag == "" || tag == "-" {
			continue
		}
		if md.IsDefined(section, tag) {
			dv.Field(i).Set(sv.Field(i))
		}
	}
}

// Defaults returns the built-in defaults (Kinds and Roles normalized,
// {{repo}} paths unexpanded); Load overlays the file on top.
func Defaults() *Config {
	c := &Config{
		Daemon: Daemon{
			PollInterval:             Duration{30 * time.Second},
			ObserveInterval:          Duration{5 * time.Second},
			MaxConcurrentReviews:     3,
			MaxTotalWorkingCodex:     5,
			PushQuietPeriod:          Duration{5 * time.Minute},
			MinRereviewInterval:      Duration{30 * time.Minute},
			DraftMinRereviewInterval: Duration{2 * time.Hour},
			MaxRoundsPerPRPerDay:     12,
			CloseGrace:               Duration{10 * time.Minute},
			ReviewerTimeout:          Duration{40 * time.Minute},
			JudgeTimeout:             Duration{90 * time.Minute},
			AgentStartStagger:        Duration{15 * time.Second},
			MinWarm:                  Duration{30 * time.Minute},
			HumanCooldown:            Duration{15 * time.Minute},
			ReconcileInterval:        Duration{10 * time.Minute},
			MinFreeDiskGB:            15,
			KeepEvents:               Duration{30 * 24 * time.Hour},
			KeepRequests:             Duration{7 * 24 * time.Hour},
			MaxRoundRestarts:         2,
			BurstQuietPeriod:         Duration{15 * time.Minute},
			BurstPushes:              3,
			BurstWindow:              Duration{30 * time.Minute},
			ModelLimitCooldown:       Duration{5 * time.Hour},
			ParkIdleAfter:            Duration{15 * time.Minute},
			SkipTrivialDeltas:        slices.Clone(TrivialDeltaClasses),
			RequestDebounce:          Duration{time.Minute},
			ReplyDebounce:            Duration{3 * time.Minute},
			ReplyMinInterval:         Duration{2 * time.Hour},
			RereviewMinLines:         30,
			RereviewMaxWait:          Duration{2 * time.Hour},
			DeltaCheck:               true,
			ShellPath:                true,
			OpenHold:                 Duration{30 * time.Minute},
			StraySweep:               true,
			MemoryHoldAfter:          Duration{DefaultMemoryHoldAfter},
			MemoryHoldRounds:         DefaultMemoryHoldRounds,
			MemoryHoldParkAfter:      Duration{DefaultMemoryHoldParkAfter},
			TestWorkers:              DefaultTestWorkers,
			RunawayProcs:             DefaultRunawayProcs,
			RunawayMemoryPercent:     DefaultRunawayMemoryPercent,
			RoundOverdueAfter:        Duration{DefaultRoundOverdueAfter},
			SlotAutoRepairEvery:      Duration{DefaultSlotAutoRepairEvery},
			SystemdUnit:              systemd.DefaultReviewUnit,
		},
		Herdr:     Herdr{Socket: "~/.config/herdr/herdr.sock", Notify: true},
		Terminal:  Terminal{App: "Terminal", Session: "default", Mouse: true, Icons: "unicode"},
		Panes:     Panes{Backend: terminal.BackendHerdr},
		Rex:       DefaultRex(),
		HerdrCore: DefaultHerdrCore(),
		GitHub:    GitHub{Transport: "gh", BudgetFloor: DefaultBudgetFloor},
		Pipeline:  Pipeline{PromptsDir: "{{repo}}/prompts", JudgeOwnPass: OwnPassParallel, RelatedLookback: Duration{14 * 24 * time.Hour}, RelatedIgnore: DefaultRelatedIgnore(), JudgeFreshAfter: Duration{90 * time.Minute}, FullPassEvery: DefaultFullPassEvery, AuditEvery: DefaultAuditEvery, ApproveAfterFullPass: DefaultApproveAfterFullPass, MaxSimplifications: DefaultMaxSimplifications, FullPassLines: DefaultFullPassLines, FullPassFiles: DefaultFullPassFiles, FullPassAfter: Duration{DefaultFullPassAfter}, JudgeFallback: DefaultJudgeFallback, FixRole: RoleClaudeFix, FixCycles: DefaultFixCycles, Autofix: AutofixNever, SettleQuiet: Duration{3 * time.Minute}, SettleMax: Duration{20 * time.Minute}, MagnumLateAfter: Duration{2 * time.Hour}, AutofixMaxLoops: DefaultAutofixMaxLoops, HandsOffAfterPush: Duration{30 * time.Minute}, FixCompactAt: DefaultFixCompactAt, WhiteboardRole: RoleClaudeWhiteboard, Spend: SpendMedium},
		Usage:     Usage{CodexSoft: 80, CodexHard: 95},
		Staging:   Staging{StaleCleanup: StaleCleanupPush, AutoDeploy: true},
		Triage:    DefaultTriage(),
		Learn:     DefaultLearn(),
		Notes:     DefaultNotes(),
		Operator:  DefaultOperator(),
		Board:     Board{RecentClosed: Duration{24 * time.Hour}, Shimmer: true, OwnPRs: OwnPRsBoard},
		Nudge:     DefaultNudge(),
		Webhooks:  Webhooks{Mode: WebhooksOff, Wait: Duration{25 * time.Second}, StaleAfter: Duration{90 * time.Second}},
		Factory:   DefaultFactory(),
	}
	c.Normalize()
	return c
}

// repoPath expands ~ and {{repo}} (the checkout) in a configured path; ""
// when it names the checkout and there is none (an installed binary): the
// embedded prompts and skill stand in.
func (c *Config) repoPath(p string) string {
	if strings.Contains(p, "{{repo}}") {
		if c.Layout.Home == "" {
			return ""
		}
		p = strings.ReplaceAll(p, "{{repo}}", c.Layout.Home)
	}
	return paths.Expand(p)
}

// expand resolves ~ and {{repo}} in paths and fills per-watch and per-pool
// defaults. It runs before Normalize, which reads prompts from prompts_dir.
func (c *Config) expand() {
	c.Herdr.Socket = paths.Expand(c.Herdr.Socket)
	c.Herdr.ReviewSocket = paths.Expand(c.Herdr.ReviewSocket)
	c.Herdr.UrgentPush = paths.Expand(c.Herdr.UrgentPush)
	c.Usage.CodexHome = paths.Expand(c.Usage.CodexHome)
	c.Pipeline.PromptsDir = c.repoPath(c.Pipeline.PromptsDir)
	if d := c.Pipeline.PromptsDir; d != "" && !filepath.IsAbs(d) && c.Layout.Home != "" {
		c.Pipeline.PromptsDir = filepath.Join(c.Layout.Home, d)
	}
	for i := range c.Identities {
		c.Identities[i].PrivateKeyFile = c.configPath(c.Identities[i].PrivateKeyFile)
		c.Identities[i].GHConfigDir = c.configPath(c.Identities[i].GHConfigDir)
		c.Identities[i].KeyBroker = paths.Expand(c.Identities[i].KeyBroker)
	}
	c.Webhooks.TokenFile = c.configPath(c.Webhooks.TokenFile)
	c.Jira.TokenFile = c.configPath(c.Jira.TokenFile)
	c.Linear.TokenFile = c.configPath(c.Linear.TokenFile)
	c.expandStaging()
	c.expandEval()
	c.expandNudge()
	c.expandAlerts()
	c.expandRex()
	c.expandHerdrCore()
	c.expandFactory()
	for i := range c.Watches {
		c.Watches[i].CloneRoot = paths.Expand(c.Watches[i].CloneRoot)
		if c.Watches[i].CloneRoot == "" {
			c.Watches[i].CloneRoot = paths.Expand("~/Projects")
		}
		if c.Watches[i].PollIdentity == "" {
			c.Watches[i].PollIdentity = c.Watches[i].Identity
		}
	}
	for i := range c.Pools {
		c.Pools[i].MainClone = paths.Expand(c.Pools[i].MainClone)
		if c.Pools[i].Base == "" {
			c.Pools[i].Base = "master"
		}
		if c.Pools[i].MinFreeDiskGB == 0 {
			c.Pools[i].MinFreeDiskGB = c.Daemon.MinFreeDiskGB
		}
		if c.Pools[i].IdleRemoveAfter.Duration == 0 {
			c.Pools[i].IdleRemoveAfter.Duration = DefaultIdleRemoveAfter
		}
	}
}

// configPath expands ~ in a file the user config names and resolves a
// relative one against the user config's directory: an identity's private
// key file, the relay's and Jira's token files, Linear's key file.
func (c *Config) configPath(p string) string {
	f := paths.Expand(p)
	if f != "" && !filepath.IsAbs(f) && c.Layout.ConfigDir() != "" {
		return filepath.Join(c.Layout.ConfigDir(), f)
	}
	return f
}

// DefaultIdleRemoveAfter is a pool's idle_remove_after when it sets none (or
// 0): a free slot above pool.min is removed once it has been idle this long.
// Without it every reconcile removed the surplus at once, and the next
// provision wrote about 1 GB again.
const DefaultIdleRemoveAfter = 168 * time.Hour

// IdentityByName returns the identity or nil.
func (c *Config) IdentityByName(name string) *Identity {
	for i := range c.Identities {
		if c.Identities[i].Name == name {
			return &c.Identities[i]
		}
	}
	return nil
}

// WatchFor returns the watch that covers owner/name, or nil.
func (c *Config) WatchFor(fullName string) *Watch {
	owner, name, ok := strings.Cut(fullName, "/")
	if !ok {
		return nil
	}
	for i := range c.Watches {
		if c.Watches[i].Matches(owner, name) {
			return &c.Watches[i]
		}
	}
	return nil
}

// PollIdentityFor is the identity magnum reads github.com/<owner>/<name>
// as: the poll identity (its identity without one) of the watch that
// covers the repository, else of the first watch of its owner, in any
// case (a dependency the watch does not review, a gem or a submodule of
// the owner's, which the owner's App installation may reach); nil when no
// watch names the owner. The fetches as the poll identity ([github]
// fetch_as_poll) and `magnum git-credential` find their identity so.
func (c *Config) PollIdentityFor(owner, name string) *Identity {
	w := c.WatchFor(owner + "/" + name)
	if w == nil {
		i := slices.IndexFunc(c.Watches, func(w Watch) bool { return strings.EqualFold(w.Owner, owner) })
		if i < 0 {
			return nil
		}
		w = &c.Watches[i]
	}
	return c.IdentityByName(cmp.Or(w.PollIdentity, w.Identity))
}

// RepoFor returns the [[repo]] block for owner/name, or nil.
func (c *Config) RepoFor(fullName string) *Repo {
	for i := range c.Repos {
		if strings.EqualFold(c.Repos[i].Repo, fullName) {
			return &c.Repos[i]
		}
	}
	return nil
}

// VerdictsFor returns the review events the judge posts for repository
// fullName ("owner/name") as identity id: noFindings when it finds nothing
// (APPROVE | COMMENT), blocking when it finds a blocking issue
// (REQUEST_CHANGES | COMMENT). Each comes from the repository's [[repo]]
// block when it sets it, else from the identity, else the default:
// APPROVE for a gh identity and COMMENT for an app or an unknown one (a bot
// approval must not unlock a merge by accident), and REQUEST_CHANGES.
func (c *Config) VerdictsFor(fullName string, id *Identity) (noFindings, blocking string) {
	var r *Repo
	if c != nil {
		r = c.RepoFor(fullName)
	}
	pick := func(repo, ident, def string) string {
		switch {
		case r != nil && repo != "":
			return repo
		case ident != "":
			return ident
		}
		return def
	}
	var idNF, idBE string
	def := "COMMENT"
	if id != nil {
		idNF, idBE = id.NoFindingsEvent, id.BlockingEvent
		if id.Kind == "gh" {
			def = "APPROVE"
		}
	}
	var repoNF, repoBE string
	if r != nil {
		repoNF, repoBE = r.NoFindingsEvent, r.BlockingEvent
	}
	return pick(repoNF, idNF, def), pick(repoBE, idBE, "REQUEST_CHANGES")
}

// PoolFor returns the pool for owner/name, or nil (per-PR worktree repos).
func (c *Config) PoolFor(fullName string) *Pool {
	for i := range c.Pools {
		if strings.EqualFold(c.Pools[i].Repo, fullName) {
			return &c.Pools[i]
		}
	}
	return nil
}

// DefaultReadyTimeout bounds a round's whole readiness step when neither the
// [[repo]] nor the [[pool]] sets ready_timeout.
const DefaultReadyTimeout = 5 * time.Minute

// Readiness is a repository's verification readiness step: the commands a
// round runs in the checkout before the reviewers (see Pool.Prepare).
type Readiness struct {
	Prepare []string
	Ready   []string
	Timeout time.Duration // the budget of all of them together
}

// ReadinessFor returns the readiness step of repository fullName
// ("owner/name"): each of prepare, ready and ready_timeout from its [[repo]]
// block when the block sets it, else from its [[pool]]; the timeout defaults
// to DefaultReadyTimeout.
func (c *Config) ReadinessFor(fullName string) Readiness {
	var out Readiness
	if p := c.PoolFor(fullName); p != nil {
		out = Readiness{Prepare: p.Prepare, Ready: p.Ready, Timeout: p.ReadyTimeout.Duration}
	}
	if r := c.RepoFor(fullName); r != nil {
		if len(r.Prepare) > 0 {
			out.Prepare = r.Prepare
		}
		if len(r.Ready) > 0 {
			out.Ready = r.Ready
		}
		if r.ReadyTimeout.Duration > 0 {
			out.Timeout = r.ReadyTimeout.Duration
		}
	}
	if out.Timeout <= 0 {
		out.Timeout = DefaultReadyTimeout
	}
	return out
}

// KeepApprovals reports whether an App identity's approval on a PR of
// repository fullName stays when the PR gets new commits: the [[repo]]
// block's keep_approvals when set, else the covering watch's (default
// false: magnum dismisses it until the re-review posts).
func (c *Config) KeepApprovals(fullName string) bool {
	if r := c.RepoFor(fullName); r != nil && r.KeepApprovals != nil {
		return *r.KeepApprovals
	}
	if w := c.WatchFor(fullName); w != nil {
		return w.KeepApprovals
	}
	return false
}

// StakesMax bounds a stakes line ([[repo]] or [[watch]] stakes), in
// characters: one line the judge reads with every prompt.
const StakesMax = 300

// StakesFor returns what repository fullName ("owner/name") puts at risk,
// as the operator states it: the [[repo]] block's stakes when set, else the
// covering watch's; "" when neither says. The judge sizes each harm against
// it (the `stakes` field of its prompts).
func (c *Config) StakesFor(fullName string) string {
	if c == nil {
		return ""
	}
	if r := c.RepoFor(fullName); r != nil && r.Stakes != "" {
		return r.Stakes
	}
	if w := c.WatchFor(fullName); w != nil {
		return w.Stakes
	}
	return ""
}

// TrackersFor returns the issue trackers of repository fullName's PRs: the
// [[repo]] block's, then the covering [[watch]]'s, then [board]'s, each
// issue key prefix taken from the first of them that names it. So one
// owner's "PR-" may lead to Linear while every other owner's leads to
// Jira. Templates that do not parse are left out (Validate reports them).
func (c *Config) TrackersFor(fullName string) []Tracker {
	var levels [][]string
	if r := c.RepoFor(fullName); r != nil {
		levels = append(levels, r.Trackers)
	}
	if w := c.WatchFor(fullName); w != nil {
		levels = append(levels, w.Trackers)
	}
	levels = append(levels, c.Board.Trackers)
	var out []Tracker
	for _, level := range levels {
		for _, t := range parseTrackers(level) {
			if !slices.ContainsFunc(out, func(o Tracker) bool { return o.Prefix == t.Prefix }) {
				out = append(out, t)
			}
		}
	}
	return out
}

// RequiredChecks returns the [[repo]] block's required_checks for
// repository fullName (nil when none): check-name globs and
// "workflow:<glob>" entries that replace GitHub's list
// (store.Store.RequiredChecks). The automatic approval's CI gate counts
// only the checks they name; GitHub's list does not change it.
func (c *Config) RequiredChecks(fullName string) []string {
	if r := c.RepoFor(fullName); r != nil {
		return r.RequiredChecks
	}
	return nil
}

// CIDispatch returns the workflow file the [[repo]] block of repository
// fullName ("owner/name", any case) names as the one that produces its
// required checks (ci_dispatch), "" when none does: autofix = "open"
// starts it once per head on an own PR whose required check did not run
// at its head, and the engine 2 minutes after each push it made to a PR.
func (c *Config) CIDispatch(fullName string) string {
	if r := c.RepoFor(fullName); r != nil {
		return r.CIDispatch
	}
	return ""
}

// CIDispatchAs returns the identity the [[repo]] block of repository
// fullName ("owner/name", any case) names to start its CIDispatch workflow
// and to re-run a run of an own PR's head that started no job
// (ci_dispatch_as), "" when none does: the look does both as the watch's
// poll identity, else its identity.
func (c *Config) CIDispatchAs(fullName string) string {
	if r := c.RepoFor(fullName); r != nil {
		return r.CIDispatchAs
	}
	return ""
}

// CIDispatchColleagues reports whether magnum starts the CIDispatch
// workflow of repository fullName ("owner/name", any case) on a
// colleague's PR whose automatic approval waits for nothing but a required
// check's missing run, its review of the head being clean
// (ci_dispatch_colleagues; true unless the [[repo]] block sets it false).
// It starts nothing where CIDispatch is "".
func (c *Config) CIDispatchColleagues(fullName string) bool {
	if r := c.RepoFor(fullName); r != nil {
		return boolOr(r.CIDispatchColleagues, true)
	}
	return true
}

// IgnoreChecks returns the checks magnum treats as absent wherever it
// reads the CI of repository fullName's PRs: the covering watch's
// ignore_checks and, added to them, the [[repo]] block's (nil when
// neither sets any). Entries are check-name globs and "workflow:<glob>",
// matched as required_checks' are (store.RequiredNames); store.SeenCI and
// store.PR.IgnoringChecks leave the checks they name out. The list is a
// copy when both set some.
func (c *Config) IgnoreChecks(fullName string) []string {
	var watch, repo []string
	if w := c.WatchFor(fullName); w != nil {
		watch = w.IgnoreChecks
	}
	if r := c.RepoFor(fullName); r != nil {
		repo = r.IgnoreChecks
	}
	switch {
	case len(repo) == 0:
		if len(watch) == 0 {
			return nil
		}
		return watch
	case len(watch) == 0:
		return repo
	}
	return slices.Concat(watch, repo)
}
