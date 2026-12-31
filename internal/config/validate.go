package config

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/github"
)

// Warnings lists human-readable problems that do not make the config
// invalid: zero [[identity]] or zero [[watch]] blocks are valid (the
// built-in defaults have neither; they live in the user's ~/.config/magnum/config.toml), but
// magnum then cannot post or reviews nothing; a [daemon] reviewer_timeout or
// judge_timeout set while every role it would be the fallback of sets its
// own timeout changes nothing; a watch with autofix = "own" or "open" whose
// fix job cannot run as it should (fixRoleWarnings). Print them from `magnum
// doctor` and `magnum config`.
func (c *Config) Warnings() []string {
	var out []string
	if len(c.Identities) == 0 {
		out = append(out, "no [[identity]] configured: magnum cannot poll GitHub or post reviews (declare identities in ~/.config/magnum/config.toml: `magnum init` writes one; examples in config.full.example.toml)")
	}
	if len(c.Watches) == 0 {
		out = append(out, "no [[watch]] configured, magnum reviews nothing (declare watches in ~/.config/magnum/config.toml: `magnum init` writes one; examples in config.full.example.toml)")
	}
	if w := c.idleFallbackWarning(); w != "" {
		out = append(out, w)
	}
	out = append(out, c.fixRoleWarnings()...)
	out = append(out, c.webhooksWarnings()...)
	out = append(out, c.jiraWarnings()...)
	out = append(out, c.linearWarnings()...)
	out = append(out, c.factoryWarnings()...)
	out = append(out, c.databasesWithoutSetup()...)
	return out
}

// fixRoleWarnings lists the problems of the fix job of each watch whose
// autofix is "own" or "open" (AutofixFor, AutofixStarts), the only
// watches where it starts by itself: a configuration that never switches autofix on gets none, and
// `magnum fix` answers for a job asked by hand. The problems do not make
// the configuration invalid: the watch's fix_role names no declared fix
// role (a [[role]] list of the operator's own replaces the built-in
// claude-fix), so autofix never starts the job (fix_role = "" switches it
// off on purpose and says nothing); the fix role's own identity is not declared, or the
// poll identity it takes when it names none (and the watch sets no
// fix_identity) is an App that is not dedicated to the fixer
// (DedicatedFixApp), so the job cannot run (an explicit App a watch
// reviews as, or one not narrowed, is Validate's error); and the
// watch posts as the login the fixer acts as, so the fixer could not tell
// magnum's review threads from its own replies. Nothing is said while no
// identity is declared: "no [[identity]] configured" already is.
func (c *Config) fixRoleWarnings() []string {
	if len(c.Identities) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for i := range c.Watches {
		w := &c.Watches[i]
		auto := c.AutofixFor(w)
		if !AutofixStarts(auto) {
			continue
		}
		r, ok := c.FixRoleFor(w)
		switch name := strings.TrimSpace(c.FixRoleName(w)); {
		case !ok && name != "":
			out = append(out, fmt.Sprintf("watch %s: autofix = %q but no fix role resolves for it (fix_role %q names no "+
				"declared role with fix = true; a [[role]] list of your own replaces the built-in claude-fix), so the fix job "+
				"never starts by itself", w.Owner, auto, name))
			continue
		case !ok: // fix_role = "": the fix job is off for the watch on purpose
			continue
		}
		raw, _ := c.roleNamed(r.Name)
		fixer := c.IdentityByName(r.Identity)
		switch {
		case w.FixIdentity != "": // Validate checks it
		case raw.Identity != "" && fixer == nil:
			if !seen[r.Name] {
				out = append(out, fmt.Sprintf("fix role %s: identity %q is not declared, so autofix = %q cannot start the fix job "+
					"(declare a gh [[identity]] named %q for your own account, or set identity in a [[role]] named %s)",
					r.Name, r.Identity, auto, r.Identity, r.Name))
			}
			seen[r.Name] = true
			continue
		case raw.Identity == "" && fixer != nil && fixer.Kind != "gh" && !c.DedicatedFixApp(fixer.Name):
			out = append(out, fmt.Sprintf("fix role %s takes watch %s's poll identity %q, an App that is not dedicated to the fixer (a "+
				"watch reviews or polls as it), as the account it pushes and replies as, so the fix job refuses to start; set "+
				"fix_identity to your gh identity or a dedicated App, poll as your gh identity (poll_identity), or set identity in "+
				"a [[role]] named %s", r.Name, w.Owner, r.Identity, r.Name))
			continue
		}
		if post := c.IdentityByName(w.Identity); post != nil && fixer != nil && github.SameAccount(post.Login, fixer.Login) {
			out = append(out, fmt.Sprintf("watch %s posts as login %q (identity %q), the login fix role %s fixes as, and autofix = %q "+
				"starts the fix job on its reviews: the fixer could not tell magnum's review threads from its own replies; "+
				"post the reviews as an App identity, or give the fixer another identity", w.Owner, post.Login, w.Identity, r.Name, auto))
		}
	}
	return out
}

// Validate checks cross references and required fields.
func (c *Config) Validate() error {
	var errs []error
	for _, msg := range c.Board.validate() {
		errs = append(errs, errors.New(msg))
	}
	ids := map[string]Identity{}
	for _, id := range c.Identities {
		if id.Name == "" || id.Login == "" {
			errs = append(errs, fmt.Errorf("identity needs name and login: %+v", id))
			continue
		}
		if _, dup := ids[id.Name]; dup {
			errs = append(errs, fmt.Errorf("identity %q is declared twice", id.Name))
		}
		switch id.Kind {
		case "gh":
			for _, key := range id.tokenKeysSet() {
				errs = append(errs, fmt.Errorf("identity %s: %s is for kind app (magnum mints no token for your own gh login)", id.Name, key))
			}
			if id.Former {
				errs = append(errs, fmt.Errorf("identity %s: former is for an App identity (kind = \"app\"), not your own gh login", id.Name))
			}
			if id.KeyBroker != "" {
				errs = append(errs, fmt.Errorf("identity %s: key_broker is for kind app (magnum mints no token for your own gh login)", id.Name))
			}
			if id.GHConfigDir != "" && !filepath.IsAbs(id.GHConfigDir) {
				errs = append(errs, fmt.Errorf("identity %s: gh_config_dir must be absolute after expansion: %s", id.Name, id.GHConfigDir))
			}
		case "app":
			errs = append(errs, id.validateApp()...)
		default:
			errs = append(errs, fmt.Errorf("identity %s: kind must be gh or app", id.Name))
		}
		errs = append(errs, validateVerdicts("identity "+id.Name, id.NoFindingsEvent, id.BlockingEvent)...)
		if err := validateFooter(id.Footer()); err != nil {
			errs = append(errs, fmt.Errorf("identity %s: review_footer %w", id.Name, err))
		}
		ids[id.Name] = id
	}
	for _, w := range c.Watches {
		if w.Owner == "" || len(w.Include) == 0 {
			errs = append(errs, fmt.Errorf("watch %q needs owner and include", w.Owner))
		}
		for _, msg := range trackerProblems("watch "+w.Owner, w.Trackers) {
			errs = append(errs, errors.New(msg))
		}
		if _, ok := ids[w.Identity]; !ok {
			errs = append(errs, fmt.Errorf("watch %s: unknown identity %q", w.Owner, w.Identity))
		}
		if _, ok := ids[w.PollIdentity]; !ok {
			errs = append(errs, fmt.Errorf("watch %s: unknown poll_identity %q", w.Owner, w.PollIdentity))
		}
		if w.FixIdentity != "" {
			if id, ok := ids[w.FixIdentity]; !ok {
				errs = append(errs, fmt.Errorf("watch %s: unknown fix_identity %q", w.Owner, w.FixIdentity))
			} else if msg := c.fixerAppProblem(id); msg != "" {
				errs = append(errs, fmt.Errorf("watch %s: fix_identity: %s", w.Owner, msg))
			}
		}
		for _, list := range []struct {
			key   string
			globs []string
		}{{"include", w.Include}, {"exclude", w.Exclude}} {
			for _, g := range list.globs {
				// Watch.Matches ignores errors, so a malformed glob would
				// silently match nothing; Match reports it even for "".
				if _, err := path.Match(g, ""); errors.Is(err, path.ErrBadPattern) {
					errs = append(errs, fmt.Errorf("watch %s: %s pattern %q: %w", w.Owner, list.key, g, err))
				}
			}
		}
		for _, g := range w.SkipPaths {
			if err := ValidatePathGlob(g); err != nil {
				errs = append(errs, fmt.Errorf("watch %s: skip_paths pattern %q: %w", w.Owner, g, err))
			}
		}
		errs = append(errs, validateBurst("watch "+w.Owner+": ", w.BurstQuietPeriod, w.BurstPushes, w.BurstWindow)...)
		errs = append(errs, validateTrivialDeltas("watch "+w.Owner+": ", w.SkipTrivialDeltas)...)
		errs = append(errs, validateRereviewDelta("watch "+w.Owner+": ", w.RereviewMinLines, w.RereviewMaxWait)...)
		if w.OwnMinRereviewInterval.Duration < 0 {
			errs = append(errs, fmt.Errorf("watch %s: own_min_rereview_interval must not be negative", w.Owner))
		}
		for _, t := range w.RequestTeams {
			if strings.TrimSpace(t) == "" || strings.ContainsAny(t, "/ @") {
				errs = append(errs, fmt.Errorf("watch %s: request_teams entry %q must be a team slug (no owner, no @)", w.Owner, t))
			}
		}
		errs = append(errs, w.validateAutoApprove(ids)...)
		errs = append(errs, validateLogins("watch "+w.Owner+": ", "allow_bot_authors", w.AllowBotAuthors)...)
		errs = append(errs, validateLogins("watch "+w.Owner+": ", "team_authors", w.TeamAuthors)...)
		errs = append(errs, validateNoAppForm("watch "+w.Owner+": ", "skip_authors", w.SkipAuthors)...)
		errs = append(errs, validateCheckGlobs("watch "+w.Owner, "ignore_checks", w.IgnoreChecks)...)
		if err := validateStakes(w.Stakes); err != nil {
			errs = append(errs, fmt.Errorf("watch %s: stakes %w", w.Owner, err))
		}
		for _, n := range w.ManualRepos {
			switch {
			case strings.TrimSpace(n) == "" || strings.ContainsAny(n, "/*?[]\\ "):
				errs = append(errs, fmt.Errorf("watch %s: manual_repos entry %q must be a repository name of the watch (no owner, no pattern)", w.Owner, n))
			case !w.Matches(w.Owner, n):
				errs = append(errs, fmt.Errorf("watch %s: manual_repos names %q, which the watch does not cover (include/exclude)", w.Owner, n))
			}
		}
	}
	pools := map[string]bool{}
	for _, p := range c.Pools {
		if key := strings.ToLower(p.Repo); pools[key] {
			errs = append(errs, fmt.Errorf("pool %s: configured twice", p.Repo))
		} else {
			pools[key] = true
		}
		if !strings.Contains(p.Repo, "/") || p.MainClone == "" {
			errs = append(errs, fmt.Errorf("pool %q needs repo owner/name and main_clone", p.Repo))
		}
		if !strings.Contains(p.SlotName, "{n}") || !strings.Contains(p.SlotPath, "{n}") {
			errs = append(errs, fmt.Errorf("pool %s: slot_name and slot_path must contain {n}", p.Repo))
		}
		if p.Min < 0 || p.Max < p.Min || p.Max == 0 {
			errs = append(errs, fmt.Errorf("pool %s: need 0 <= min <= max, max > 0", p.Repo))
		}
		if d := p.IdleRemoveAfter.Duration; d < 0 {
			errs = append(errs, fmt.Errorf("pool %s: idle_remove_after must not be negative, got %s (0 or unset = %s)", p.Repo, d, DefaultIdleRemoveAfter))
		}
		for _, d := range p.Databases {
			if base, ok := strings.CutSuffix(d, DatabaseSuffix); !ok || base == "" || strings.ContainsAny(base, "{}") {
				errs = append(errs, fmt.Errorf("pool %s: database template %q must be <name>%s with no other placeholder "+
					"(magnum lists, and drops, a slot's databases by that suffix)", p.Repo, d, DatabaseSuffix))
			}
		}
		if slices.ContainsFunc(p.PostCheckoutPaths, func(s string) bool { return strings.TrimSpace(s) == "" }) {
			// git refuses an empty pathspec: every checkout and release would fail at deps
			errs = append(errs, fmt.Errorf("pool %s: post_checkout_paths has a blank entry", p.Repo))
		}
		errs = append(errs, validateCopyFiles("pool "+p.Repo, p.CopyFiles)...)
		errs = append(errs, validateMiseTools("pool "+p.Repo, p.MiseTools)...)
		errs = append(errs, validateReadiness("pool "+p.Repo, p.Prepare, p.Ready, p.ReadyTimeout)...)
		errs = append(errs, c.validatePoolServices(p)...)
		if c.WatchFor(p.Repo) == nil {
			errs = append(errs, fmt.Errorf("pool %s: no [[watch]] covers it", p.Repo))
		}
	}
	errs = append(errs, c.validatePoolSlots()...)
	errs = append(errs, c.validateRepos()...)
	errs = append(errs, c.validatePipeline()...)
	if c.Daemon.MaxConcurrentReviews < 1 {
		errs = append(errs, errors.New("daemon.max_concurrent_reviews must be >= 1"))
	}
	if !filepath.IsAbs(c.Herdr.Socket) {
		errs = append(errs, fmt.Errorf("herdr.socket must be absolute after expansion: %s", c.Herdr.Socket))
	}
	if err := checkUrgentPush(c.Herdr.UrgentPush); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, c.validateReviewHerdr()...)
	errs = append(errs, c.validatePanes()...)
	errs = append(errs, c.Daemon.validateTimings()...)
	errs = append(errs, c.Daemon.validateOpenHold()...)
	errs = append(errs, c.Daemon.validateSystemdUnit()...)
	errs = append(errs, c.Daemon.validateMachineGuards()...)
	errs = append(errs, c.Daemon.validateRoundOverdue()...)
	errs = append(errs, c.Daemon.validateSlotAutoRepair()...)
	errs = append(errs, validateQuietHours(c.Daemon.QuietHours)...)
	errs = append(errs, validateKeep("daemon.keep_events", c.Daemon.KeepEvents)...)
	errs = append(errs, validateKeep("daemon.keep_requests", c.Daemon.KeepRequests)...)
	if c.Daemon.MaxRoundRestarts < 0 {
		errs = append(errs, errors.New("daemon.max_round_restarts must be >= 0"))
	}
	errs = append(errs, validateBurst("daemon.", c.Daemon.BurstQuietPeriod, &c.Daemon.BurstPushes, c.Daemon.BurstWindow)...)
	errs = append(errs, validateTrivialDeltas("daemon.", c.Daemon.SkipTrivialDeltas)...)
	errs = append(errs, validateRereviewDelta("daemon.", &c.Daemon.RereviewMinLines, c.Daemon.RereviewMaxWait)...)
	if c.Daemon.RequestDebounce.Duration < 0 {
		errs = append(errs, errors.New("daemon.request_debounce must not be negative"))
	}
	if c.Daemon.ReplyDebounce.Duration < 0 {
		errs = append(errs, errors.New("daemon.reply_debounce must not be negative"))
	}
	if c.Daemon.ReplyMinInterval.Duration < 0 {
		errs = append(errs, errors.New("daemon.reply_min_interval must not be negative"))
	}
	if c.Daemon.ModelLimitCooldown.Duration < time.Minute {
		errs = append(errs, fmt.Errorf("daemon.model_limit_cooldown must be at least 1m, got %s", c.Daemon.ModelLimitCooldown.Duration))
	}
	if p := c.Daemon.ParkIdleAfter.Duration; p != 0 && p < time.Minute {
		errs = append(errs, fmt.Errorf("daemon.park_idle_after must be 0 (never) or at least 1m, got %s", p))
	}
	errs = append(errs, c.validateUsage()...)
	errs = append(errs, c.validateTriage()...)
	errs = append(errs, c.validateLearn()...)
	errs = append(errs, c.validateNotes()...)
	errs = append(errs, c.validateOperator()...)
	errs = append(errs, c.validateWebhooks()...)
	errs = append(errs, c.validateNudge()...)
	errs = append(errs, c.validateAlerts()...)
	errs = append(errs, c.validateButtons()...)
	errs = append(errs, c.validateJira()...)
	errs = append(errs, c.validateStaging()...)
	errs = append(errs, c.validateEval()...)
	errs = append(errs, c.validateFactory()...)
	errs = append(errs, c.validateFormerUses()...)
	switch c.GitHub.Transport {
	case "gh", "direct":
	default:
		errs = append(errs, fmt.Errorf("github.transport must be gh or direct, got %q", c.GitHub.Transport))
	}
	if f := c.GitHub.BudgetFloor; f < 0 || f > MaxBudgetFloor {
		errs = append(errs, fmt.Errorf("github.budget_floor must be between 0 (off) and %d points, got %d", MaxBudgetFloor, f))
	}
	errs = append(errs, validateLogins("", "github.bots", c.GitHub.Bots)...)
	errs = append(errs, c.validateBotsNotOwn()...)
	switch c.Terminal.Icons {
	case "", "unicode", "nerd", "ascii":
	default:
		errs = append(errs, fmt.Errorf("terminal.icons must be unicode, nerd or ascii, got %q", c.Terminal.Icons))
	}
	return errors.Join(errs...)
}

// MinObserveInterval is the shortest [daemon] observe_interval.
const MinObserveInterval = 2 * time.Second

// validateTimings checks the daemon's intervals, waits and limits that
// nothing else checks (the burst, rereview, keep and request_debounce keys have
// their own validators). The poll and reconcile intervals must be positive: the
// engine used to patch a bad poll interval in three places, and a reconcile
// interval of 0 skipped every reconcile, so the retention never ran. The
// waits and quiet periods may be 0 (none) but not negative, which released a
// closed PR's slot at once or counted a push as old before it was made.
// default_repo, when set, is the owner/name `magnum review 123` assumes.
// observe_interval is 0 (off) or between MinObserveInterval and the poll
// interval: a faster clock costs a herdr snapshot every pass for little,
// and a slower one than the tick's adds nothing.
func (d Daemon) validateTimings() []error {
	var errs []error
	for _, x := range []struct {
		key string
		d   Duration
	}{{"poll_interval", d.PollInterval}, {"reconcile_interval", d.ReconcileInterval}} {
		if x.d.Duration <= 0 {
			errs = append(errs, fmt.Errorf("daemon.%s must be positive, got %s", x.key, x.d.Duration))
		}
	}
	for _, x := range []struct {
		key string
		d   Duration
	}{
		{"push_quiet_period", d.PushQuietPeriod}, {"min_rereview_interval", d.MinRereviewInterval},
		{"draft_min_rereview_interval", d.DraftMinRereviewInterval}, {"own_min_rereview_interval", d.OwnMinRereviewInterval},
		{"close_grace", d.CloseGrace},
		{"reviewer_timeout", d.ReviewerTimeout}, {"judge_timeout", d.JudgeTimeout},
		{"agent_start_stagger", d.AgentStartStagger}, {"min_warm", d.MinWarm}, {"human_cooldown", d.HumanCooldown},
	} {
		if x.d.Duration < 0 {
			errs = append(errs, fmt.Errorf("daemon.%s must not be negative, got %s", x.key, x.d.Duration))
		}
	}
	if o := d.ObserveInterval.Duration; o != 0 && (o < MinObserveInterval || (d.PollInterval.Duration > 0 && o > d.PollInterval.Duration)) {
		errs = append(errs, fmt.Errorf("daemon.observe_interval must be 0 (off) or between %s and poll_interval (%s), got %s",
			MinObserveInterval, d.PollInterval.Duration, o))
	}
	if d.MinFreeDiskGB < 0 {
		errs = append(errs, fmt.Errorf("daemon.min_free_disk_gb must be >= 0, got %d", d.MinFreeDiskGB))
	}
	if r := d.DefaultRepo; r != "" {
		if owner, name, ok := strings.Cut(r, "/"); !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			errs = append(errs, fmt.Errorf("daemon.default_repo %q must be owner/name", r))
		}
	}
	return errs
}

// validateUsage checks [usage]: each threshold is 0 (off) or a percentage
// in (0, 100], and the soft one lies below the hard one when both are on.
func (c *Config) validateUsage() []error {
	var errs []error
	u := c.Usage
	for _, x := range []struct {
		key string
		v   float64
	}{{"usage.codex_soft", u.CodexSoft}, {"usage.codex_hard", u.CodexHard}} {
		if math.IsNaN(x.v) || math.IsInf(x.v, 0) || x.v < 0 || x.v > 100 { // TOML accepts nan and inf
			errs = append(errs, fmt.Errorf("%s must be a percentage between 0 (off) and 100, got %g", x.key, x.v))
		}
	}
	if u.CodexSoft > 0 && u.CodexHard > 0 && u.CodexSoft >= u.CodexHard {
		errs = append(errs, fmt.Errorf("usage.codex_soft (%g) must be below usage.codex_hard (%g)", u.CodexSoft, u.CodexHard))
	}
	return errs
}

// validateBurst checks the burst keys of [daemon] or a [[watch]] (prefix
// names where): no negative duration or count.
func validateBurst(prefix string, quiet Duration, pushes *int, window Duration) []error {
	var errs []error
	if quiet.Duration < 0 {
		errs = append(errs, fmt.Errorf("%sburst_quiet_period must not be negative", prefix))
	}
	if pushes != nil && *pushes < 0 {
		errs = append(errs, fmt.Errorf("%sburst_pushes must be >= 0", prefix))
	}
	if window.Duration < 0 {
		errs = append(errs, fmt.Errorf("%sburst_window must not be negative", prefix))
	}
	return errs
}

// validateRereviewDelta checks rereview_min_lines and rereview_max_wait of
// [daemon] or a [[watch]] (prefix names where): neither may be negative.
func validateRereviewDelta(prefix string, minLines *int, maxWait Duration) []error {
	var errs []error
	if minLines != nil && *minLines < 0 {
		errs = append(errs, fmt.Errorf("%srereview_min_lines must be >= 0 (0 = no threshold)", prefix))
	}
	if maxWait.Duration < 0 {
		errs = append(errs, fmt.Errorf("%srereview_max_wait must not be negative", prefix))
	}
	return errs
}

// maxCheckedSlots bounds how many slot numbers of a pool validatePoolSlots
// renders: a pool of more checkouts than that is not a pool anyone runs.
const maxCheckedSlots = 1000

// validatePoolSlots checks that no two [[pool]] blocks render the same slot
// name or checkout path, for any slot number up to a pool's max (a slot is
// numbered from 1 and a pool never holds more than max). The registry keeps
// slot names (and the paths on disk) unique, so a second pool whose
// "review{n}" renders the first pool's "review1" would be handed that slot,
// never grow, and report nothing. A repository configured twice is reported
// by the caller already, and its pools are not compared with each other.
func (c *Config) validatePoolSlots() []error {
	type owner struct {
		repo string
		n    int
	}
	var errs []error
	names, dirs := map[string]owner{}, map[string]owner{}
	for _, p := range c.Pools {
		if p.Max <= 0 || !strings.Contains(p.SlotName, "{n}") || !strings.Contains(p.SlotPath, "{n}") {
			continue // reported by the pool's own checks
		}
		last := min(p.Max, maxCheckedSlots)
		for _, k := range []struct {
			key    string
			seen   map[string]owner
			render func(n int) string
		}{
			{"slot_name", names, p.Slot},
			{"slot_path", dirs, func(n int) string { return filepath.Clean(p.Path(n)) }},
		} {
			for n := 1; n <= last; n++ {
				if o, taken := k.seen[k.render(n)]; taken && !strings.EqualFold(o.repo, p.Repo) {
					errs = append(errs, fmt.Errorf("pool %s: %s renders %q for slot %d, which pool %s also renders (for slot %d); "+
						"slot names and paths are unique across pools, so give each pool its own", p.Repo, k.key, k.render(n), n, o.repo, o.n))
					break
				}
			}
			for n := 1; n <= last; n++ {
				if _, taken := k.seen[k.render(n)]; !taken {
					k.seen[k.render(n)] = owner{p.Repo, n}
				}
			}
		}
	}
	return errs
}

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// validateCheckGlobs checks the entries of a list of checks under key
// (required_checks, ignore_checks) of the block where names: check-name
// globs, or RequiredWorkflowPrefix and a glob, none empty or malformed.
func validateCheckGlobs(where, key string, entries []string) []error {
	var errs []error
	for _, g := range entries {
		// A malformed glob would match no check; Match reports it even for "".
		glob := strings.TrimPrefix(g, RequiredWorkflowPrefix)
		if strings.TrimSpace(glob) == "" {
			errs = append(errs, fmt.Errorf("%s: empty %s entry %q", where, key, g))
		} else if _, err := path.Match(glob, ""); err != nil {
			errs = append(errs, fmt.Errorf("%s: %s pattern %q: %w", where, key, g, err))
		}
	}
	return errs
}

// validateRepos checks the [[repo]] blocks: owner/name covered by a watch,
// not a pool repository, no duplicates, shell-safe env keys, copy_files
// that stay inside the clone, well-formed required_checks and
// ignore_checks globs, a ci_dispatch that names a workflow file and a
// ci_dispatch_as, with or without it, that names an [[identity]] whose
// tokens reach the repository (an App's token_repositories name it) and
// may start workflows: no App whose token_permissions leave out actions =
// "write", unless it is a dedicated fixer App, whose Actions calls the
// daemon makes over a token of its own with Actions write added
// (DaemonMintsActions, engine ci_actions.go).
func (c *Config) validateRepos() []error {
	var errs []error
	seen := map[string]bool{}
	for _, r := range c.Repos {
		owner, name, ok := strings.Cut(r.Repo, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			errs = append(errs, fmt.Errorf("repo %q: repo must be owner/name", r.Repo))
			continue
		}
		key := strings.ToLower(r.Repo)
		if seen[key] {
			errs = append(errs, fmt.Errorf("repo %s: configured twice", r.Repo))
		}
		seen[key] = true
		if c.WatchFor(r.Repo) == nil {
			errs = append(errs, fmt.Errorf("repo %s: no [[watch]] covers it", r.Repo))
		}
		if c.PoolFor(r.Repo) != nil && r.worktreeKeys() {
			errs = append(errs, fmt.Errorf("repo %s: has a [[pool]]; only no_findings_event, blocking_event, prepare, ready, ready_timeout, keep_approvals, stakes, max_simplifications, auto_approve_skip_authors, auto_approve_authors, auto_approve_trusted_authors, team_authors, allow_bot_authors, required_checks, ignore_checks, trackers, ci_dispatch, ci_dispatch_as and ci_dispatch_colleagues apply to it (setup, teardown, wt_hooks, copy_files, strip_env and env configure per-PR worktrees; use the pool's)", r.Repo))
		}
		errs = append(errs, validateCheckGlobs("repo "+r.Repo, "required_checks", r.RequiredChecks)...)
		errs = append(errs, validateCheckGlobs("repo "+r.Repo, "ignore_checks", r.IgnoreChecks)...)
		if r.CIDispatch != "" && !github.ValidWorkflowFile(r.CIDispatch) {
			errs = append(errs, fmt.Errorf("repo %s: ci_dispatch must be a workflow file of .github/workflows such as \"ci.yml\", got %q", r.Repo, r.CIDispatch))
		}
		id := c.IdentityByName(r.CIDispatchAs)
		switch {
		case r.CIDispatchAs == "": // alone it names who re-runs a run that started no job (the look's rule 11)
		case id == nil:
			errs = append(errs, fmt.Errorf("repo %s: ci_dispatch_as %q names no [[identity]]", r.Repo, r.CIDispatchAs))
		case id.Kind == "app" && len(id.TokenRepositories) > 0 &&
			!slices.ContainsFunc(id.TokenRepositories, func(t string) bool { return strings.EqualFold(t, name) }):
			// Every token magnum mints for the App reaches these alone, the
			// daemon's own for Actions too (engine ci_actions.go).
			errs = append(errs, fmt.Errorf("repo %s: ci_dispatch_as %q is an App whose token_repositories leave out %q: "+
				"GitHub refuses its every Actions call there; add %q to its token_repositories", r.Repo, r.CIDispatchAs, name, name))
		case id.Kind == "app" && len(id.TokenPermissions) > 0 && id.TokenPermissions["actions"] != "write" && !c.DaemonMintsActions(id.Name):
			// Its own tokens carry its token_permissions alone
			// (identity.App.mint); only a dedicated fixer App's Actions
			// calls go over a token of the daemon's own.
			errs = append(errs, fmt.Errorf("repo %s: ci_dispatch_as %q is an App whose token_permissions leave out actions = \"write\": "+
				"its tokens can neither start a workflow nor re-run one, and GitHub answers each with HTTP 403; add actions = \"write\" there, "+
				"or name a gh identity, an App whose tokens carry it, or a dedicated fixer App (one no watch reviews, polls or approves as, "+
				"whose token_permissions name no actions: the daemon mints its Actions calls a token of their own)", r.Repo, r.CIDispatchAs))
		}
		for _, msg := range trackerProblems("repo "+r.Repo, r.Trackers) {
			errs = append(errs, errors.New(msg))
		}
		errs = append(errs, validateReadiness("repo "+r.Repo, r.Prepare, r.Ready, r.ReadyTimeout)...)
		errs = append(errs, validateVerdicts("repo "+r.Repo, r.NoFindingsEvent, r.BlockingEvent)...)
		if err := validateStakes(r.Stakes); err != nil {
			errs = append(errs, fmt.Errorf("repo %s: stakes %w", r.Repo, err))
		}
		if n := r.MaxSimplifications; n < 0 || n > MaxSimplificationsMax {
			errs = append(errs, fmt.Errorf("repo %s: max_simplifications must be from 0 ([pipeline]'s) to %d, got %d", r.Repo, MaxSimplificationsMax, n))
		}
		errs = append(errs, validateLogins("repo "+r.Repo+": ", "auto_approve_skip_authors", r.AutoApproveSkipAuthors)...)
		errs = append(errs, validateLogins("repo "+r.Repo+": ", "auto_approve_authors", r.AutoApproveAuthors)...)
		errs = append(errs, validateLogins("repo "+r.Repo+": ", "auto_approve_trusted_authors", r.AutoApproveTrustedAuthors)...)
		errs = append(errs, validateLogins("repo "+r.Repo+": ", "team_authors", r.TeamAuthors)...)
		errs = append(errs, validateLogins("repo "+r.Repo+": ", "allow_bot_authors", r.AllowBotAuthors)...)
		for k := range r.Env {
			if !envKeyRe.MatchString(k) {
				errs = append(errs, fmt.Errorf("repo %s: env key %q is not a valid variable name", r.Repo, k))
			}
		}
		errs = append(errs, validateCopyFiles("repo "+r.Repo, r.CopyFiles)...)
		if slices.ContainsFunc(r.StripEnv, func(k string) bool { return strings.TrimSpace(k) == "" }) {
			errs = append(errs, fmt.Errorf("repo %s: empty strip_env entry", r.Repo))
		}
		for _, cmd := range append(slices.Clone(r.Setup), r.Teardown...) {
			if strings.TrimSpace(cmd) == "" {
				errs = append(errs, fmt.Errorf("repo %s: empty setup/teardown command", r.Repo))
			}
		}
	}
	return errs
}

// validateTrivialDeltas checks a skip_trivial_deltas list (prefix names
// where): every entry one of TrivialDeltaClasses.
func validateTrivialDeltas(prefix string, classes []string) []error {
	var errs []error
	for _, c := range classes {
		if !slices.Contains(TrivialDeltaClasses, c) {
			errs = append(errs, fmt.Errorf("%sskip_trivial_deltas: %q is not one of %s", prefix, c, strings.Join(TrivialDeltaClasses, ", ")))
		}
	}
	return errs
}

// validateReadiness checks the prepare, ready and ready_timeout keys of a
// [[pool]] or [[repo]] block (label names it): no empty or multi-line
// command, no negative timeout.
func validateReadiness(label string, prepare, ready []string, timeout Duration) []error {
	var errs []error
	for _, list := range []struct {
		key  string
		cmds []string
	}{{"prepare", prepare}, {"ready", ready}} {
		for _, cmd := range list.cmds {
			switch {
			case strings.TrimSpace(cmd) == "":
				errs = append(errs, fmt.Errorf("%s: empty %s command", label, list.key))
			case strings.ContainsAny(cmd, "\r\n"):
				errs = append(errs, fmt.Errorf("%s: %s command %q spans lines; use one entry per command", label, list.key, cmd))
			}
		}
	}
	if timeout.Duration < 0 {
		errs = append(errs, fmt.Errorf("%s: ready_timeout must not be negative", label))
	}
	return errs
}

// validateStakes checks a [[repo]] or [[watch]] stakes line ("" = unset):
// one line of at most StakesMax characters, as the judge's prompts carry it
// as one <magnum> field.
func validateStakes(s string) error {
	if n := utf8.RuneCountInString(s); n > StakesMax {
		return fmt.Errorf("must be at most %d characters (it has %d)", StakesMax, n)
	}
	if strings.ContainsFunc(s, unicode.IsControl) {
		return errors.New("must be one line (no line breaks or control characters)")
	}
	return nil
}

// validateVerdicts checks the no_findings_event and blocking_event of an
// [[identity]] or [[repo]] block (label names it); "" means not set.
func validateVerdicts(label, noFindings, blocking string) []error {
	var errs []error
	switch noFindings {
	case "", "APPROVE", "COMMENT":
	default:
		errs = append(errs, fmt.Errorf("%s: no_findings_event must be APPROVE or COMMENT, got %q", label, noFindings))
	}
	switch blocking {
	case "", "REQUEST_CHANGES", "COMMENT":
	default:
		errs = append(errs, fmt.Errorf("%s: blocking_event must be REQUEST_CHANGES or COMMENT, got %q", label, blocking))
	}
	return errs
}

// validateCopyFiles checks the copy_files of a [[repo]] or [[pool]] block
// (label is "repo owner/name" or "pool owner/name"): every entry is
// non-empty and a path relative to the clone that stays inside it.
func validateCopyFiles(label string, files []string) []error {
	var errs []error
	for _, f := range files {
		if strings.TrimSpace(f) == "" {
			errs = append(errs, fmt.Errorf("%s: empty copy_files entry", label))
			continue
		}
		if clean := filepath.Clean(f); filepath.IsAbs(f) || clean == ".." || strings.HasPrefix(clean, "../") {
			errs = append(errs, fmt.Errorf("%s: copy_files entry %q must be relative to the clone", label, f))
		}
	}
	return errs
}

// validateMiseTools checks the mise_tools of a [[pool]] block (label is
// "pool owner/name"): no tool name and no version empty or only spaces,
// which would render a [tools] entry mise cannot resolve. Sorted, so the
// errors come in one order.
func validateMiseTools(label string, tools map[string]string) []error {
	var errs []error
	for _, k := range slices.Sorted(maps.Keys(tools)) {
		switch {
		case strings.TrimSpace(k) == "":
			errs = append(errs, fmt.Errorf("%s: mise_tools has an empty tool name %q", label, k))
		case strings.TrimSpace(tools[k]) == "":
			errs = append(errs, fmt.Errorf("%s: mise_tools %s has an empty version", label, k))
		}
	}
	return errs
}

// validateQuietHours checks daemon.quiet_hours (ParseQuietHours).
func validateQuietHours(spec string) []error {
	if _, _, err := ParseQuietHours(spec); err != nil {
		return []error{fmt.Errorf("daemon.quiet_hours %q: %w", spec, err)}
	}
	return nil
}

// QuietWindow is a daemon.quiet_hours window in minutes since midnight. It
// includes Start and excludes End, and wraps past midnight when End is not
// after Start.
type QuietWindow struct{ Start, End int }

// ParseQuietHours reads a daemon.quiet_hours spec, a local "HH:MM-HH:MM" such
// as "01:00-07:00" (each clock "H:MM" or "HH:MM", 00:00 through 23:59, start
// and end different). A blank spec is no window: ok is false, with no error.
func ParseQuietHours(spec string) (w QuietWindow, ok bool, err error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return QuietWindow{}, false, nil
	}
	from, to, found := strings.Cut(trimmed, "-")
	if !found {
		return QuietWindow{}, false, errors.New("want HH:MM-HH:MM")
	}
	if w.Start, err = parseClock(from); err != nil {
		return QuietWindow{}, false, fmt.Errorf("start: %w", err)
	}
	if w.End, err = parseClock(to); err != nil {
		return QuietWindow{}, false, fmt.Errorf("end: %w", err)
	}
	if w.Start == w.End {
		return QuietWindow{}, false, errors.New("start and end are the same, so the window is empty")
	}
	return w, true, nil
}

// parseClock reads "H:MM" or "HH:MM" as minutes since midnight. Anything else,
// including a second "-" or a seconds field, is an error.
func parseClock(s string) (int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%q is not HH:MM: %w", strings.TrimSpace(s), err)
	}
	return t.Hour()*60 + t.Minute(), nil
}

var (
	roleNameRe  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)
	roleAliasRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,23}$`)
	kindNameRe  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

// validatePipeline checks [pipeline], [kinds.*], [[role]] and the watches'
// role sets.
func (c *Config) validatePipeline() []error {
	var errs []error
	ownPass := func(where, v string, empty bool) {
		switch {
		case v == OwnPassParallel || v == OwnPassAfter || (empty && v == ""):
		default:
			errs = append(errs, fmt.Errorf("%s: judge_own_pass must be %q or %q, got %q", where, OwnPassParallel, OwnPassAfter, v))
		}
	}
	related := func(where string, lookback *Duration, ignore []string) {
		if lookback != nil && lookback.Duration < 0 {
			errs = append(errs, fmt.Errorf("%s: related_lookback must not be negative, got %s", where, lookback.Duration))
		}
		for _, g := range ignore {
			if err := ValidatePathGlob(g); err != nil {
				errs = append(errs, fmt.Errorf("%s: related_ignore pattern %q: %w", where, g, err))
			}
		}
	}
	ownPass("pipeline", c.Pipeline.JudgeOwnPass, true)
	related("pipeline", &c.Pipeline.RelatedLookback, c.Pipeline.RelatedIgnore)
	if d := c.Pipeline.JudgeFreshAfter.Duration; d < 0 {
		errs = append(errs, fmt.Errorf("pipeline: judge_fresh_after must be 0 (always resume) or positive, got %s", d))
	}
	if n := c.Pipeline.FullPassEvery; n < 0 {
		errs = append(errs, fmt.Errorf("pipeline: full_pass_every must be 0 (no full pass) or positive, got %d", n))
	}
	if n := c.Pipeline.FullPassLines; n < 0 {
		errs = append(errs, fmt.Errorf("pipeline: full_pass_lines must be 0 (rule off) or positive, got %d", n))
	}
	if n := c.Pipeline.FullPassFiles; n < 0 {
		errs = append(errs, fmt.Errorf("pipeline: full_pass_files must be 0 (rule off) or positive, got %d", n))
	}
	if d := c.Pipeline.FullPassAfter.Duration; d < 0 {
		errs = append(errs, fmt.Errorf("pipeline: full_pass_after must be 0 (rule off) or positive, got %s", d))
	}
	if n := c.Pipeline.AuditEvery; n < 0 {
		errs = append(errs, fmt.Errorf("pipeline: audit_every must be 0 (no audit pass) or positive, got %d", n))
	}
	if n := c.Pipeline.ApproveAfterFullPass; n < 0 {
		errs = append(errs, fmt.Errorf("pipeline: approve_after_full_pass must be 0 (off) or positive, got %d", n))
	}
	// judge_fallback names a judge role of another kind than the watch's
	// judge, outside the watch's roles (judgeFallbackErrs). The built-in
	// default, which no file wrote, is checked nowhere: JudgeFallbackFor
	// turns it off where these checks would refuse it.
	builtinFallback := c.builtinJudgeFallback()
	fallback := func(where, name string, w *Watch) {
		errs = append(errs, c.judgeFallbackErrs(where, name, w)...)
	}
	if !builtinFallback {
		fallback("pipeline", c.Pipeline.JudgeFallback, nil)
	}
	// fix_role names a fix role (fix = true): an agent session that takes
	// no part in a round, so a judge, a shell command and a reviewer are
	// refused. The watch's roles never list it (validateWatchRoles). The
	// pipeline's default, the built-in claude-fix, may be missing: a base
	// configuration that declares its own [[role]] list replaces the
	// built-in roles and has no fix job then.
	fixRole := func(where, name string) {
		if strings.TrimSpace(name) == "" {
			return
		}
		switch r, ok := c.roleNamed(name); {
		case !ok && where == "pipeline" && strings.EqualFold(strings.TrimSpace(name), RoleClaudeFix):
		case !ok:
			errs = append(errs, fmt.Errorf("%s: fix_role names unknown role %q", where, name))
		case r.Judge:
			errs = append(errs, fmt.Errorf("%s: fix_role role %s is a judge; name a role with fix = true", where, r.Name))
		case r.IsShell():
			errs = append(errs, fmt.Errorf("%s: fix_role role %s must be an agent session, not a shell command", where, r.Name))
		case !r.Fix:
			errs = append(errs, fmt.Errorf("%s: fix_role role %s is not a fix role (fix = true)", where, r.Name))
		}
	}
	fixCycles := func(where string, n int) {
		if n < 1 {
			errs = append(errs, fmt.Errorf("%s: fix_cycles must be at least 1, got %d", where, n))
		}
	}
	// whiteboard_role names a whiteboard role (whiteboard = true): an agent
	// session that takes no part in a round, so a judge, a shell command, a
	// fix role and a reviewer are refused. The pipeline's default, the
	// built-in claude-whiteboard, may be missing as claude-fix may: a base
	// configuration that declares its own [[role]] list has no whiteboard
	// job then.
	whiteboardRole := func(where, name string) {
		if strings.TrimSpace(name) == "" {
			return
		}
		switch r, ok := c.roleNamed(name); {
		case !ok && where == "pipeline" && strings.EqualFold(strings.TrimSpace(name), RoleClaudeWhiteboard):
		case !ok:
			errs = append(errs, fmt.Errorf("%s: whiteboard_role names unknown role %q", where, name))
		case r.Judge:
			errs = append(errs, fmt.Errorf("%s: whiteboard_role role %s is a judge; name a role with whiteboard = true", where, r.Name))
		case r.IsShell():
			errs = append(errs, fmt.Errorf("%s: whiteboard_role role %s must be an agent session, not a shell command", where, r.Name))
		case r.Fix:
			errs = append(errs, fmt.Errorf("%s: whiteboard_role role %s is a fix role; name a role with whiteboard = true", where, r.Name))
		case !r.Whiteboard:
			errs = append(errs, fmt.Errorf("%s: whiteboard_role role %s is not a whiteboard role (whiteboard = true)", where, r.Name))
		}
	}
	autofix := func(where, v string) {
		switch v {
		case "", AutofixNever, AutofixOwn, AutofixOpen:
		default:
			errs = append(errs, fmt.Errorf("%s: autofix must be %s, %s or %s, got %q", where, AutofixNever, AutofixOwn, AutofixOpen, v))
		}
	}
	fixRole("pipeline", c.Pipeline.FixRole)
	fixCycles("pipeline", c.Pipeline.FixCycles)
	if n := c.Pipeline.FixCompactAt; n < 0 || n > 99 {
		errs = append(errs, fmt.Errorf("pipeline: fix_compact_at must be a percent from 0 (off) to 99, got %d", n))
	}
	if n := c.Pipeline.MaxSimplifications; n < 1 || n > MaxSimplificationsMax {
		errs = append(errs, fmt.Errorf("pipeline: max_simplifications must be from 1 to %d, got %d", MaxSimplificationsMax, n))
	}
	autofix("pipeline", c.Pipeline.Autofix)
	errs = append(errs, c.Pipeline.validateSettle()...)
	whiteboardRole("pipeline", c.Pipeline.WhiteboardRole)
	errs = append(errs, c.validateSpend()...)
	for i := range c.Watches {
		w := &c.Watches[i]
		ownPass("watch "+w.Owner, w.JudgeOwnPass, true)
		related("watch "+w.Owner, w.RelatedLookback, w.RelatedIgnore)
		fallback("watch "+w.Owner, w.JudgeFallback, w)
		if w.JudgeFallback == "" && !builtinFallback {
			fallback("watch "+w.Owner, c.Pipeline.JudgeFallback, w)
		}
		if w.FixRole != nil {
			fixRole("watch "+w.Owner, *w.FixRole)
		}
		if w.FixCycles != nil {
			fixCycles("watch "+w.Owner, *w.FixCycles)
		}
		autofix("watch "+w.Owner, w.Autofix)
		if w.WhiteboardRole != nil {
			whiteboardRole("watch "+w.Owner, *w.WhiteboardRole)
		}
	}
	kinds := c.kinds()
	for _, name := range c.KindNames() {
		errs = append(errs, validateKind(name, kinds[name])...)
	}
	roles := c.roles()
	if len(roles) == 0 {
		errs = append(errs, errors.New("at least one [[role]] is required"))
	}
	ids := map[string]bool{}
	for _, id := range c.Identities {
		ids[id.Name] = true
	}
	seen := map[string]string{} // name or alias -> owning role
	outputs := map[string]string{}
	for _, r := range roles {
		for _, n := range append([]string{r.Name}, r.Aliases...) {
			if owner, dup := seen[n]; dup {
				errs = append(errs, fmt.Errorf("role %s: name or alias %q is already used by role %s", r.Name, n, owner))
				continue
			}
			seen[n] = r.Name
		}
		if owner, dup := outputs[r.ReportFile()]; dup {
			errs = append(errs, fmt.Errorf("role %s: output %q is already written by role %s", r.Name, r.ReportFile(), owner))
		}
		outputs[r.ReportFile()] = r.Name
		if r.Why != "" || r.Doing != "" {
			errs = append(errs, fmt.Errorf("role %s: why and doing are for [[factory.role]] only (the factory's screen names its agents by them)", r.Name))
		}
		errs = append(errs, c.validateRole(r, kinds, ids)...)
	}
	errs = append(errs, validateAfter(roles)...)
	for _, w := range c.Watches {
		errs = append(errs, c.validateWatchRoles(w, roles)...)
	}
	return errs
}

// judgeFallbackErrs is what refuses name as the judge_fallback of watch w
// (nil: the [pipeline] value on its own, checked only for its role), each
// error prefixed with where: a declared judge role, an agent session, and,
// for a watch, outside its roles (it stands in for the judge, never beside
// it), neither its judge nor of its judge's kind. nil for "" and a valid
// name. Validate reports them for a value a file writes; JudgeFallbackFor
// turns the built-in default off where there are any.
func (c *Config) judgeFallbackErrs(where, name string, w *Watch) []error {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	r, ok := c.roleNamed(name)
	switch {
	case !ok:
		return []error{fmt.Errorf("%s: judge_fallback names unknown role %q", where, name)}
	case !r.Judge:
		return []error{fmt.Errorf("%s: judge_fallback role %s is not a judge (judge = true)", where, r.Name)}
	case r.IsShell():
		return []error{fmt.Errorf("%s: judge_fallback role %s must be an agent session, not a shell command", where, r.Name)}
	case w == nil:
		return nil
	}
	var errs []error
	if slices.ContainsFunc(w.Roles, r.Matches) {
		errs = append(errs, fmt.Errorf("%s: judge_fallback role %s is also in roles; it stands in for the judge, not beside it", where, r.Name))
	}
	switch j := c.JudgeFor(w); {
	case j.Name == r.Name:
		errs = append(errs, fmt.Errorf("%s: judge_fallback role %s is the watch's own judge; name a judge of another kind", where, r.Name))
	case j.Name != "" && j.AgentKind() == r.AgentKind():
		errs = append(errs, fmt.Errorf("%s: judge_fallback role %s is of the same kind (%s) as judge %s; a fallback takes over when that kind refused, so it must be another kind",
			where, r.Name, r.AgentKind(), j.Name))
	}
	return errs
}

// validateSpend checks [pipeline] spend and the [spend.<level>] tables: a
// level's name is short and lower case, a table names only built-in roles,
// declared [[role]]s and the factory's roles (by name; the loader's
// unknown-key refusal covers the keys), and spend, [pipeline]'s and each
// kind's, names a built-in level or a declared one. A table for a level no
// spend names is checked too: it is declared for later.
func (c *Config) validateSpend() []error {
	var errs []error
	builtins := DefaultRoles()
	var own []string
	for _, level := range slices.Sorted(maps.Keys(c.SpendLevels)) {
		if !spendLevelName.MatchString(level) {
			errs = append(errs, fmt.Errorf("spend: level name %q must match %s", level, spendLevelName))
		}
		if !isBuiltinSpend(level) {
			own = append(own, level)
		}
		for _, name := range slices.Sorted(maps.Keys(c.SpendLevels[level])) {
			named := func(r Role) bool { return r.Name == name }
			if !slices.ContainsFunc(c.roles(), named) && !slices.ContainsFunc(builtins, named) && !slices.ContainsFunc(c.Factory.Roles, named) {
				errs = append(errs, fmt.Errorf("spend.%s: unknown role %q (name a built-in role, a declared [[role]] or a [[factory.role]])", level, name))
			}
		}
	}
	// level refuses a spend value (of where) that names neither a built-in
	// level nor a declared one, listing the declared names.
	level := func(where, v string) {
		if isBuiltinSpend(v) || slices.Contains(own, v) {
			return
		}
		names := []string{SpendLow, SpendMedium, SpendHigh}
		for _, l := range own {
			if spendLevelName.MatchString(l) {
				names = append(names, l)
			}
		}
		quoted := make([]string, len(names))
		for i, n := range names {
			quoted[i] = fmt.Sprintf("%q", n)
		}
		list := strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1]
		errs = append(errs, fmt.Errorf("%s: spend must be %s, got %q", where, list, v))
	}
	level("pipeline", c.Pipeline.Spend)
	kinds := c.kinds()
	for _, name := range c.KindNames() {
		level("kinds."+name, kinds[name].Spend)
	}
	return errs
}

func validateKind(name string, k Kind) []error {
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("kinds.%s: "+format, append([]any{name}, a...)...))
	}
	if !kindNameRe.MatchString(name) || name == KindShell {
		bad("name must match %s and not be %q", kindNameRe, KindShell)
	}
	switch k.Wrapper {
	case "", WrapperAuto, WrapperTrue, WrapperFalse, WrapperBypass:
	default:
		bad("wrapper must be auto, true, false or bypass, got %q", k.Wrapper)
	}
	switch k.SessionSource {
	case "", SessionHerdr, SessionNone:
	default:
		bad("session_source must be herdr or none, got %q", k.SessionSource)
	}
	switch k.OnPermissionPrompt {
	case "", PermissionDeny, PermissionWait:
	default:
		bad("on_permission_prompt must be deny or wait, got %q", k.OnPermissionPrompt)
	}
	switch k.OnHooksReview {
	case "", HooksTrustOwn, HooksDecline:
	default:
		bad("on_hooks_review must be trust_own or decline, got %q", k.OnHooksReview)
	}
	switch k.ProjectMCP {
	case "", ProjectMCPAllow, ProjectMCPOff:
	default:
		bad("project_mcp must be allow or off, got %q", k.ProjectMCP)
	}
	if len(k.MCPAllow) > 0 && len(k.MCPDisable) == 0 && len(k.MCPStrict) > 0 {
		bad("mcp_allow %q keeps servers only mcp_disable turns off one by one; mcp_strict turns them all off, "+
			"so list the ones to keep in a file and add \"--mcp-config\", \"<its absolute path>\" to mcp_strict", k.MCPAllow)
	}
	for _, g := range []struct {
		key, ph string
		args    []string
	}{{"resume", PlaceholderSession, k.Resume}, {"model", PlaceholderModel, k.Model},
		{"effort", PlaceholderEffort, k.Effort}, {"name", PlaceholderTitle, k.Name}, {"subagents", PlaceholderSubagents, k.Subagents},
		{"mcp_disable", PlaceholderServer, k.MCPDisable}, {"mcp_disable_url", PlaceholderServer, k.MCPDisableURL},
		{"mcp_disable_command", PlaceholderServer, k.MCPDisableCommand}, {"plugin_disable", PlaceholderPlugin, k.PluginDisable},
		{"tool_output", PlaceholderLimit, k.ToolOutput}} {
		if len(g.args) > 0 && !slices.ContainsFunc(g.args, func(s string) bool { return strings.Contains(s, g.ph) }) {
			bad("%s %q must contain %s", g.key, g.args, g.ph)
		}
	}
	if f := k.NoDaemonFlag(); len(k.NoDaemon) > 0 && (!strings.HasPrefix(f, "-") || !oneModelWord(f)) {
		bad("no_daemon %q must start with the flag the CLI's --help lists, e.g. \"--no-daemon\"", k.NoDaemon)
	}
	if k.ToolOutputLimit < 0 {
		bad("tool_output_limit must be 0 (the CLI's own) or more tokens, got %d", k.ToolOutputLimit)
	}
	if k.Rename != "" && !strings.Contains(k.Rename, PlaceholderTitle) {
		bad("rename %q must contain %s", k.Rename, PlaceholderTitle)
	}
	if k.SwitchModel != "" && !strings.Contains(k.SwitchModel, PlaceholderModel) {
		bad("switch_model %q must contain %s", k.SwitchModel, PlaceholderModel)
	}
	if _, err := k.ContextRegexp(); err != nil {
		bad("%v", err)
	}

	for _, p := range fallbackModelProblems("fallback_models", k.FallbackModels) {
		bad("%s", p)
	}
	for _, key := range k.ExitKeys {
		if key == "" || strings.ContainsFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			bad("exit_keys: %q is no key (one key combo per entry, e.g. \"enter\" or \"ctrl+d\")", key)
		}
	}
	if len(k.StopAgentsKeys) > 0 && name != KindClaude {
		bad("stop_agents_keys: only the kind %q takes them (magnum presses them in a turn that Claude Code's transcript shows to be its own)", KindClaude)
	}
	for _, key := range k.StopAgentsKeys {
		if !StopKey(key) {
			bad("stop_agents_keys: %q is neither \"esc\" nor a control key such as \"ctrl+k\" (a dialog may read any other key, and ctrl+m and ctrl+j, as an answer)", key)
		}
	}
	for _, x := range []struct{ key, model string }{{"default_model", k.DefaultModel}, {"reset_model", k.ResetModel}} {
		if x.model != "" && !oneModelWord(x.model) {
			bad("%s %q must be one word", x.key, x.model)
		}
	}
	if k.DefaultModel != "" && len(k.Model) == 0 {
		bad("default_model %q needs model args (model = [..., %q]) to be passed", k.DefaultModel, PlaceholderModel)
	}
	if _, _, err := parseLoginOK(k.LoginOK); err != nil {
		bad("%v", err)
	}
	if k.LoginOK != "" && strings.TrimSpace(k.LoginCheck) == "" {
		bad("login_ok needs login_check")
	}
	if _, err := k.HealthPatterns.Compile(); err != nil {
		bad("%v", err)
	}
	for key := range k.Env {
		if !envKeyRe.MatchString(key) {
			bad("env key %q is not a valid variable name", key)
		}
	}
	return errs
}

// oneModelWord reports whether a model name can be typed into a pane: a
// space or a control character would split the command or submit it early.
func oneModelWord(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

// fallbackModelProblems checks a fallback_models list held by key (a kind's,
// a [[role]]'s, notes.fallback_models, ...): each entry one word
// (oneModelWord), none listed twice (case ignored).
func fallbackModelProblems(key string, models []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, mdl := range models {
		if !oneModelWord(mdl) {
			out = append(out, fmt.Sprintf("%s: %q must be one word", key, mdl))
		}
		if seen[strings.ToLower(mdl)] {
			out = append(out, fmt.Sprintf("%s lists %q twice", key, mdl))
		}
		seen[strings.ToLower(mdl)] = true
	}
	return out
}

// fallbackModelErrs is fallbackModelProblems as errors.
func fallbackModelErrs(key string, models []string) []error {
	var errs []error
	for _, p := range fallbackModelProblems(key, models) {
		errs = append(errs, errors.New(p))
	}
	return errs
}

func (c *Config) validateRole(r Role, kinds map[string]Kind, ids map[string]bool) []error {
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("role %s: "+format, append([]any{r.Name}, a...)...))
	}
	if !roleNameRe.MatchString(r.Name) {
		bad("name must match %s", roleNameRe)
	}
	for _, a := range r.Aliases {
		if !roleAliasRe.MatchString(a) {
			bad("alias %q must match %s", a, roleAliasRe)
		}
	}
	kind, agentKind := kinds[r.Kind]
	switch {
	case r.Kind == KindShell:
		if r.Mode != ModeShell {
			bad("kind shell needs mode shell, got %q", r.Mode)
		}
	case !agentKind:
		bad("kind %q is not declared (declared: %s, or shell)", r.Kind, strings.Join(c.KindNames(), ", "))
	case r.Mode != ModeSession:
		bad("kind %s needs mode session, got %q", r.Kind, r.Mode)
	}
	switch {
	case r.Fix: // never part of a round, so nothing to run (Normalize leaves it empty)
		if r.Runs != "" {
			bad("a fix role has no runs (it never takes part in a round), got %q", r.Runs)
		}
	case r.Whiteboard: // the same
		if r.Runs != "" {
			bad("a whiteboard role has no runs (it never takes part in a round), got %q", r.Runs)
		}
	case r.Runs == RunsAlways, r.Runs == RunsFirst, r.Runs == RunsManual, r.Runs == RunsNever:
	default:
		bad("runs must be always, first, manual or never, got %q", r.Runs)
	}
	if r.RerunMinLines < 0 { // only runs = "first" reads it; elsewhere it is ignored
		bad("rerun_min_lines must be 0 or more, got %d", r.RerunMinLines)
	}
	switch r.Capture {
	case CaptureFile:
	case CaptureStdout:
		if !r.IsShell() {
			bad("capture stdout is for shell roles only")
		}
	default:
		bad("capture must be file or stdout, got %q", r.Capture)
	}
	if r.Judge {
		if r.IsShell() {
			bad("a judge must be an agent session, not a shell command")
		}
		if r.Runs != RunsAlways {
			bad("a judge must have runs = always")
		}
		if r.Capture != CaptureFile {
			bad("a judge must have capture = file (it writes its result file)")
		}
		if len(r.After) > 0 {
			bad("a judge takes no after (it always runs last)")
		}
	} else if r.Skill != "" && !r.Fix {
		bad("skill is for judges and fix roles only")
	}
	if r.Fix {
		c.validateFixRole(r, bad)
	}
	if r.Whiteboard {
		c.validateWhiteboardRole(r, bad)
	}
	if r.IsShell() {
		switch {
		case r.Command == "" && r.Prompt == "":
			bad("a shell role needs command (or prompt naming a full-line shell template)")
		case r.Command != "" && r.Prompt != "":
			bad("set command or prompt, not both")
		}
		if r.Tool != "" {
			if _, ok := kinds[r.Tool]; !ok {
				bad("tool %q is not a declared kind", r.Tool)
			}
		}
		// A shell role's model reaches its command only as a template
		// variable (codex-review: -c model={{.Model}}); one its command does
		// not use would be dropped without a word. A full-line template
		// (prompt) is checked with the prompts below.
		if r.Model != "" && r.Command != "" && !strings.Contains(r.Command, ".Model") {
			bad("model %q reaches a shell role only as {{.Model}} in its command, which does not use it", r.Model)
		}
	} else {
		if r.Command != "" {
			bad("command is for shell roles only")
		}
		if r.Tool != "" {
			bad("tool is for shell roles only (an agent role uses its kind)")
		}
		if r.Model != "" && agentKind && len(kind.Model) == 0 {
			bad("kind %s has no model args ([kinds.%s] model), so model %q cannot be passed", r.Kind, r.Kind, r.Model)
		}
		if len(r.OKStatus) > 0 {
			bad("ok_status is for shell roles only")
		}
	}
	for _, status := range r.OKStatus {
		if status < 0 || status > 255 {
			bad("ok_status %d must be 0..255", status)
		}
	}
	// A fix role's undeclared identity is no error (fixRoleWarnings warns
	// under autofix = "own", and the fix job refuses it); a whiteboard
	// role's neither (the whiteboard job refuses it).
	if r.Identity != "" && !ids[r.Identity] && !r.Fix && !r.Whiteboard {
		bad("unknown identity %q", r.Identity)
	}
	if out := r.ReportFile(); out == "." || out == ".." || strings.ContainsAny(out, `/\`) {
		bad("output %q must be a plain file name", out)
	}
	if r.Timeout.Duration <= 0 {
		bad("timeout must be positive")
	}
	if r.MaxSubagents != nil && *r.MaxSubagents < 0 {
		bad("max_subagents must be 0 (none) or more, got %d", *r.MaxSubagents)
	}
	switch {
	case r.MaxSessionRounds < 0:
		bad("max_session_rounds must be 0 (no limit) or more, got %d", r.MaxSessionRounds)
	case r.MaxSessionRounds > 0 && r.IsShell():
		bad("max_session_rounds is for session roles only (a shell role keeps no session)")
	}
	if len(r.FallbackModels) > 0 && r.IsShell() {
		bad("fallback_models needs a session role (a shell role's command picks its own model)")
	}
	switch {
	case r.OnPermissionPrompt != "" && r.OnPermissionPrompt != PermissionDeny && r.OnPermissionPrompt != PermissionWait:
		bad("on_permission_prompt must be deny or wait, got %q", r.OnPermissionPrompt)
	case r.OnPermissionPrompt != "" && r.IsShell():
		bad("on_permission_prompt is for session roles only (a shell role's command answers its own prompts)")
	}
	for _, p := range fallbackModelProblems("fallback_models", r.FallbackModels) {
		bad("%s", p)
	}
	for key := range r.Env {
		if !envKeyRe.MatchString(key) {
			bad("env key %q is not a valid variable name", key)
		}
	}
	parsed := map[string]bool{} // rereview often names the initial prompt's file
	for _, kind := range PromptKinds {
		name := r.PromptFile(kind)
		if name == "" {
			continue
		}
		p, err := c.ResolvePrompt(name)
		if err != nil {
			bad("%s prompt: %v", kind, err)
			continue
		}
		if r.IsShell() && kind == PromptInitial && r.Model != "" && !strings.Contains(p.Text, ".Model") {
			bad("model %q reaches a shell role only as {{.Model}} in its prompt %s, which does not use it", r.Model, name)
		}
		if parsed[name] {
			continue
		}
		parsed[name] = true
		if _, err := ParseTemplate(name, p.Text, p.Shared); err != nil {
			bad("%s prompt %s: %v", kind, name, err)
		}
	}
	if r.IsShell() && r.Command != "" {
		if err := parseTemplate(r.Name+" command", r.Command); err != nil {
			bad("command: %v", err)
		}
	}
	return errs
}

// validateFixRole checks what makes a fix role fit the fix job: an agent
// session that is no judge and takes no after, own_pass or
// max_session_rounds (it is not part of a round, so nothing counts rounds
// for its session, which persists until the operator parks it), acting,
// when it names an identity, as a gh one (the operator's own account,
// which pushes to the PR's branch and answers its review threads) or as a
// dedicated, narrowed App of the fixer's own (fixerAppProblem; a watch's
// fix_identity is checked the same way). A role that names none takes
// each watch's fix_identity, else its poll identity (FixRoleFor); an
// identity the configuration does not declare, or a poll identity that is
// a review App, is no error here (Config.Warnings says it where autofix
// starts the job, and the fix job refuses it).
func (c *Config) validateFixRole(r Role, bad func(string, ...any)) {
	if r.Judge {
		bad("a fix role cannot also be a judge")
	}
	if r.IsShell() {
		bad("a fix role must be an agent session, not a shell command")
	}
	if len(r.After) > 0 {
		bad("a fix role takes no after (it never takes part in a round)")
	}
	if r.OwnPass != "" {
		bad("a fix role takes no own_pass (that is the judge's)")
	}
	if r.MaxSessionRounds > 0 {
		bad("a fix role takes no max_session_rounds (a fix job is no round: its session persists until you park it)")
	}
	if id := c.IdentityByName(r.Identity); id != nil {
		if msg := c.fixerAppProblem(*id); msg != "" {
			bad("%s", msg)
		}
	}
}

// fixerAppProblem is why identity id cannot be the fixer's, "" when it
// can: a gh identity always can (the operator's own account); an App only
// when it is a dedicated one (DedicatedFixApp: never the App a watch
// reviews, polls or approves as) whose tokens are narrowed to named
// repositories, with contents and pull_requests write and nothing else
// (metadata read is GitHub's own), and that says its bot's user id.
func (c *Config) fixerAppProblem(id Identity) string {
	if id.Kind != "app" {
		return ""
	}
	if use := c.reviewAppUse(id.Name); use != "" {
		return fmt.Sprintf("identity %s is the App %s: the fixer's replies then read as magnum's own, and its rebuttals "+
			"count as magnum's. Give the fixer a gh identity or an App of its own", id.Name, use)
	}
	narrow := len(id.TokenRepositories) > 0 && id.UserID > 0 &&
		id.TokenPermissions["contents"] == "write" && id.TokenPermissions["pull_requests"] == "write"
	for k, v := range id.TokenPermissions {
		if k != "contents" && k != "pull_requests" && (k != "metadata" || v != "read") {
			narrow = false
		}
	}
	if !narrow {
		return fmt.Sprintf("identity %s: a fixer App needs token_repositories, token_permissions (contents and pull_requests "+
			"write, nothing else) and user_id", id.Name)
	}
	return ""
}

// validateApp checks App identity id: a former one (Identity.Former) takes
// no key and no field of a live App (appFieldsSet), and no gh config dir;
// any other names its App, installation and client ids and a source of its
// private key (appKeySources), and its token keys are checked.
func (id Identity) validateApp() []error {
	var errs []error
	if id.GHConfigDir != "" {
		errs = append(errs, fmt.Errorf("identity %s: gh_config_dir is for kind gh (your own login); magnum keeps an App's gh config dir itself", id.Name))
	}
	if id.Former {
		if set := id.appFieldsSet(); len(set) > 0 {
			errs = append(errs, fmt.Errorf("identity %s: a former identity is never minted or polled: it takes only name, kind and login, not %s",
				id.Name, strings.Join(set, ", ")))
		}
		return errs
	}
	if id.AppID == 0 || id.InstallationID == 0 || len(id.appKeySources()) == 0 {
		errs = append(errs, fmt.Errorf("identity %s: app needs app_id, installation_id and private_key_file (or private_key_env, or key_broker)", id.Name))
	}
	if id.ClientID == "" {
		errs = append(errs, fmt.Errorf("identity %s: app needs client_id (JWT iss)", id.Name))
	}
	errs = append(errs, id.validateKeyBroker()...)
	return append(errs, id.validateTokenKeys()...)
}

// appKeySources names the keys id's private key comes from, as set: an
// App's mints read private_key_file, else private_key_env, or ask the key
// broker (key_broker), which holds the key. A live App names at least one
// (key_broker alone, validateKeyBroker); a former one none.
func (id Identity) appKeySources() []string {
	var out []string
	if id.PrivateKeyFile != "" {
		out = append(out, "private_key_file")
	}
	if id.PrivateKeyEnv != "" {
		out = append(out, "private_key_env")
	}
	if id.KeyBroker != "" {
		out = append(out, "key_broker")
	}
	return out
}

// brokerNeverMints are the permissions the key broker never mints,
// whatever its policy says (with every organization_* one): a mint that
// asks for one is refused, and every refusal pages the operator.
var brokerNeverMints = []string{"workflows", "administration", "secrets"}

// BrokerNeverMints reports whether the key broker refuses to mint
// permission perm whatever its policy: workflows, administration, secrets
// and every organization_* permission.
func BrokerNeverMints(perm string) bool {
	return slices.Contains(brokerNeverMints, perm) || strings.HasPrefix(perm, "organization_")
}

// brokerAllowlist is the key broker's allowlist (in its code: a change is
// a reviewed change of the broker, never a policy's): each permission it
// mints, at most at this level. checks, deployments and statuses stop at
// read: magnum only reads them, and a write could satisfy a required check
// or start a deployment.
var brokerAllowlist = map[string]string{
	"actions": "write", "checks": "read", "contents": "write", "deployments": "read", "issues": "write",
	"members": "read", "metadata": "read", "pull_requests": "write", "statuses": "read",
}

// BrokerMintsAtMost is the highest level ("read" or "write") at which the
// key broker mints permission perm, "" for one outside its allowlist
// (brokerAllowlist), every permission it never mints among them.
func BrokerMintsAtMost(perm string) string { return brokerAllowlist[perm] }

// validateKeyBroker checks the key broker of App id (key_broker; nothing
// without one): it is the App's only key source, an absolute socket path,
// and the broker's mints are narrowed (token_repositories and
// token_permissions, each permission one of its allowlist at most at its
// level there), since the broker refuses any other mint and each refusal
// pages the operator.
func (id Identity) validateKeyBroker() []error {
	if id.KeyBroker == "" {
		return nil
	}
	var errs []error
	if id.PrivateKeyFile != "" || id.PrivateKeyEnv != "" {
		errs = append(errs, fmt.Errorf("identity %s: an App names one source of its key: key_broker, or private_key_file (or private_key_env), not both", id.Name))
	}
	if !filepath.IsAbs(id.KeyBroker) {
		errs = append(errs, fmt.Errorf("identity %s: key_broker must be an absolute socket path: %s", id.Name, id.KeyBroker))
	}
	if len(id.TokenRepositories) == 0 || len(id.TokenPermissions) == 0 {
		errs = append(errs, fmt.Errorf("identity %s: key_broker needs token_repositories and token_permissions: the key broker refuses a mint that does not narrow both", id.Name))
	}
	for _, k := range slices.Sorted(maps.Keys(id.TokenPermissions)) {
		switch top := BrokerMintsAtMost(k); {
		case BrokerNeverMints(k):
			errs = append(errs, fmt.Errorf("identity %s: token_permissions %s: the key broker never mints it (workflows, administration, secrets, organization_*)", id.Name, k))
		case top == "":
			errs = append(errs, fmt.Errorf("identity %s: token_permissions %s: the key broker mints only %s", id.Name, k, brokerAllowlistWords()))
		case top == "read" && id.TokenPermissions[k] == "write":
			errs = append(errs, fmt.Errorf("identity %s: token_permissions %s = %q: the key broker mints it at read at most", id.Name, k, id.TokenPermissions[k]))
		}
	}
	return errs
}

// brokerAllowlistWords names the permissions of the key broker's allowlist,
// "actions, checks, … and statuses".
func brokerAllowlistWords() string {
	keys := slices.Sorted(maps.Keys(brokerAllowlist))
	return strings.Join(keys[:len(keys)-1], ", ") + " and " + keys[len(keys)-1]
}

// appFieldsSet names the keys of a live App id sets: its ids, its key
// sources (appKeySources) and its token keys (tokenKeysSet), none of which
// a former identity takes.
func (id Identity) appFieldsSet() []string {
	var out []string
	for _, f := range []struct {
		key string
		set bool
	}{{"app_id", id.AppID != 0}, {"installation_id", id.InstallationID != 0}, {"client_id", id.ClientID != ""}} {
		if f.set {
			out = append(out, f.key)
		}
	}
	return slices.Concat(out, id.appKeySources(), id.tokenKeysSet())
}

// formerUse is one key that names an identity (a watch's identity, a
// role's, push_as): where says which, name the identity it names.
type formerUse struct{ where, name string }

// validateFormerUses refuses every key that names a former identity
// (Identity.Former): a watch's identity, poll_identity, fix_identity and
// auto_approve_as, a [[repo]]'s ci_dispatch_as, a [[role]]'s or
// [[factory.role]]'s identity, and push_as. A former identity is never
// polled, never posts and never mints.
func (c *Config) validateFormerUses() []error {
	var uses []formerUse
	for _, w := range c.Watches {
		for _, u := range []formerUse{{"identity", w.Identity}, {"poll_identity", w.PollIdentity}, {"fix_identity", w.FixIdentity},
			{"auto_approve_as", w.AutoApproveAs}} {
			uses = append(uses, formerUse{"watch " + w.Owner + ": " + u.where, u.name})
		}
	}
	for _, r := range c.Repos {
		uses = append(uses, formerUse{"repo " + r.Repo + ": ci_dispatch_as", r.CIDispatchAs})
	}
	for _, r := range c.Roles {
		uses = append(uses, formerUse{"role " + r.Name + ": identity", r.Identity})
	}
	for _, r := range c.Factory.Roles {
		uses = append(uses, formerUse{"factory.role " + r.Name + ": identity", r.Identity})
	}
	uses = append(uses, formerUse{"factory.push_as", c.Factory.PushAs})
	for _, r := range c.Factory.Repos {
		uses = append(uses, formerUse{"factory.repo " + r.Repo + ": push_as", r.PushAs})
	}
	var errs []error
	for _, u := range uses {
		if id := c.IdentityByName(u.name); u.name != "" && id != nil && id.Former {
			errs = append(errs, fmt.Errorf("%s names %s, a former identity: it is never polled, never posts and never mints; name a live identity",
				u.where, u.name))
		}
	}
	return errs
}

// tokenKeysSet names the token keys id sets (token_repositories,
// token_permissions, user_id): an App's only.
func (id Identity) tokenKeysSet() []string {
	var out []string
	if len(id.TokenRepositories) > 0 {
		out = append(out, "token_repositories")
	}
	if len(id.TokenPermissions) > 0 {
		out = append(out, "token_permissions")
	}
	if id.UserID != 0 {
		out = append(out, "user_id")
	}
	return out
}

const (
	// maxTokenRepositories is the most repositories GitHub's access_tokens
	// call takes.
	maxTokenRepositories = 500
)

var (
	tokenRepositoryRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	tokenPermissionRe = regexp.MustCompile(`^[a-z_]{1,50}$`)
)

// validateTokenKeys checks an App's token keys: repository names within
// the installation's account (no owner, at most 500), permission names
// with read or write, and a user id of at least 1 when set.
func (id Identity) validateTokenKeys() []error {
	var errs []error
	if n := len(id.TokenRepositories); n > maxTokenRepositories {
		errs = append(errs, fmt.Errorf("identity %s: token_repositories names %d repositories, at most %d", id.Name, n, maxTokenRepositories))
	}
	for _, r := range id.TokenRepositories {
		if !tokenRepositoryRe.MatchString(r) {
			errs = append(errs, fmt.Errorf("identity %s: token_repositories entry %q must be a repository name of the installation's account (no owner)", id.Name, r))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(id.TokenPermissions)) {
		switch v := id.TokenPermissions[k]; {
		case !tokenPermissionRe.MatchString(k):
			errs = append(errs, fmt.Errorf("identity %s: token_permissions key %q must be a permission name (pull_requests, contents)", id.Name, k))
		case v != "read" && v != "write":
			errs = append(errs, fmt.Errorf("identity %s: token_permissions %s must be read or write, got %q", id.Name, k, v))
		}
	}
	if id.UserID < 0 {
		errs = append(errs, fmt.Errorf("identity %s: user_id must be at least 1 (the App's bot user's id)", id.Name))
	}
	return errs
}

// validateWhiteboardRole checks what makes a whiteboard role fit the
// whiteboard job, as validateFixRole does for the fix job: an agent session
// that is no judge and no fix role (one role cannot serve both jobs) and
// takes no after, own_pass or max_session_rounds (it is not part of a
// round), acting as a gh identity when it names one: the account whose
// pane reads the PR. A role that names none takes each watch's poll
// identity (WhiteboardRoleFor); an identity the configuration does not
// declare is no error here (the whiteboard job refuses it). Its skill is
// refused with every other non-judge, non-fix role's.
func (c *Config) validateWhiteboardRole(r Role, bad func(string, ...any)) {
	if r.Judge {
		bad("a whiteboard role cannot also be a judge")
	}
	if r.Fix {
		bad("a whiteboard role cannot also be a fix role")
	}
	if r.IsShell() {
		bad("a whiteboard role must be an agent session, not a shell command")
	}
	if len(r.After) > 0 {
		bad("a whiteboard role takes no after (it never takes part in a round)")
	}
	if r.OwnPass != "" {
		bad("a whiteboard role takes no own_pass (that is the judge's)")
	}
	if r.MaxSessionRounds > 0 {
		bad("a whiteboard role takes no max_session_rounds (a whiteboard job is no round)")
	}
	if id := c.IdentityByName(r.Identity); id != nil && id.Kind != "gh" {
		bad("identity %s must be a gh identity (your own account), not kind %q: the whiteboard's pane reads the PR as you", id.Name, id.Kind)
	}
}

// parseTemplate checks that text is a valid Go template the way
// internal/agents renders prompts and commands (ParseTemplate, without the
// judge prompts' partials file), without executing it.
func parseTemplate(name, text string) error {
	_, err := ParseTemplate(name, text, "")
	return err
}

// validateAfter checks that After names declared non-judge roles other than
// the role itself and that the graph is acyclic.
func validateAfter(roles []Role) []error {
	var errs []error
	byName := map[string]Role{}
	for _, r := range roles {
		byName[r.Name] = r
	}
	for _, r := range roles {
		for _, a := range r.After {
			dep, ok := byName[a]
			switch {
			case !ok:
				errs = append(errs, fmt.Errorf("role %s: after names unknown role %q", r.Name, a))
			case a == r.Name:
				errs = append(errs, fmt.Errorf("role %s: after names itself", r.Name))
			case dep.Judge:
				errs = append(errs, fmt.Errorf("role %s: after names judge %s (the judge always runs last)", r.Name, a))
			case dep.Fix:
				errs = append(errs, fmt.Errorf("role %s: after names fix role %s (a fix role takes no part in a round)", r.Name, a))
			case dep.Whiteboard:
				errs = append(errs, fmt.Errorf("role %s: after names whiteboard role %s (a whiteboard role takes no part in a round)", r.Name, a))
			}
		}
	}
	const (
		visiting = 1
		done     = 2
	)
	state := map[string]int{}
	var visit func(name string, path []string) bool
	visit = func(name string, path []string) bool {
		switch state[name] {
		case visiting:
			errs = append(errs, fmt.Errorf("roles: after forms a cycle: %s", strings.Join(append(path, name), " -> ")))
			return false
		case done:
			return true
		}
		state[name] = visiting
		for _, a := range byName[name].After {
			if _, ok := byName[a]; ok && a != name && !visit(a, append(path, name)) {
				return false
			}
		}
		state[name] = done
		return true
	}
	for _, r := range roles {
		if !visit(r.Name, nil) {
			break
		}
	}
	return errs
}

func (c *Config) validateWatchRoles(w Watch, roles []Role) []error {
	var errs []error
	seen := map[string]bool{}
	for _, s := range w.Roles {
		i := slices.IndexFunc(roles, func(r Role) bool { return r.Matches(s) })
		if i < 0 {
			errs = append(errs, fmt.Errorf("watch %s: unknown role %q", w.Owner, s))
			continue
		}
		if seen[roles[i].Name] {
			errs = append(errs, fmt.Errorf("watch %s: role %s listed twice", w.Owner, roles[i].Name))
		}
		if roles[i].Fix {
			errs = append(errs, fmt.Errorf("watch %s: role %s is a fix role, which takes no part in a round; "+
				"fix_role names it, roles must not list it", w.Owner, roles[i].Name))
		}
		if roles[i].Whiteboard {
			errs = append(errs, fmt.Errorf("watch %s: role %s is a whiteboard role, which takes no part in a round; "+
				"whiteboard_role names it, roles must not list it", w.Owner, roles[i].Name))
		}
		seen[roles[i].Name] = true
	}
	var judges []string
	for _, r := range c.RolesFor(&w) {
		if r.Judge {
			judges = append(judges, r.Name)
		}
	}
	if len(judges) != 1 {
		errs = append(errs, fmt.Errorf("watch %s: needs exactly one judge among its roles, has %d (%s); set roles = [...]",
			w.Owner, len(judges), strings.Join(judges, ", ")))
	}
	return errs
}

// minKeep is the shortest retention daemon.keep_events and keep_requests
// accept: `magnum logs` and the board read a day of events, and a CLI may
// wait on a request for hours.
const minKeep = 24 * time.Hour

// validateKeep checks a retention: 0 keeps rows forever, anything else must
// be at least minKeep.
func validateKeep(key string, d Duration) []error {
	if d.Duration == 0 || d.Duration >= minKeep {
		return nil
	}
	return []error{fmt.Errorf("%s must be 0 (keep forever) or at least 1d, got %s", key, d.Duration)}
}

// Bounds of the autofix = "open" keys (Pipeline.validateSettle).
const (
	settleChecksMax    = 20
	settleCheckLen     = 100
	quietMarkersMax    = 20
	quietMarkerLen     = 200
	magnumLateAfterMin = 30 * time.Minute
	handsOffMax        = 24 * time.Hour
)

// quietLoginRe is a GitHub login, a bot's with its "[bot]": [pipeline]
// quiet_logins.
var quietLoginRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})(\[bot\])?$`)

// validateSettle checks the keys of autofix = "open": the settle's
// durations, the checks it waits for, the loop cap, the hands-off time and
// the quiet logins and markers. A quiet marker never starts with magnum's
// own marker: magnum's own items are never a reviewer's.
func (p Pipeline) validateSettle() []error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf("pipeline: "+format, args...)) }
	if p.SettleQuiet.Duration < 0 {
		bad("settle_quiet must not be negative, got %s", p.SettleQuiet.Duration)
	}
	if p.SettleMax.Duration < p.SettleQuiet.Duration || p.SettleMax.Duration < 0 {
		bad("settle_max must be at least settle_quiet (%s), got %s", p.SettleQuiet.Duration, p.SettleMax.Duration)
	}
	if len(p.SettleChecks) > settleChecksMax {
		bad("settle_checks holds at most %d names, got %d", settleChecksMax, len(p.SettleChecks))
	}
	for _, name := range p.SettleChecks {
		if n := utf8.RuneCountInString(name); n < 1 || n > settleCheckLen || strings.ContainsFunc(name, unicode.IsControl) {
			bad("settle_checks: a name must be 1 to %d characters without control characters, got %q", settleCheckLen, name)
		}
	}
	if d := p.MagnumLateAfter.Duration; d != 0 && d < magnumLateAfterMin {
		bad("magnum_late_after must be 0 (off) or at least 30m, got %s", shortDuration(d))
	}
	if n := p.AutofixMaxLoops; n < 1 || n > AutofixMaxLoopsMax {
		bad("autofix_max_loops must be from 1 to %d, got %d", AutofixMaxLoopsMax, n)
	}
	if d := p.HandsOffAfterPush.Duration; d < 0 || d > handsOffMax {
		bad("hands_off_after_push must be from 0 to 24h, got %s", shortDuration(d))
	}
	for _, login := range p.QuietLogins {
		if !quietLoginRe.MatchString(login) {
			bad("quiet_logins: %q is not a GitHub login (a bot's ends in [bot])", login)
		}
	}
	if len(p.QuietMarkers) > quietMarkersMax {
		bad("quiet_markers holds at most %d markers, got %d", quietMarkersMax, len(p.QuietMarkers))
	}
	for _, m := range p.QuietMarkers {
		switch n := utf8.RuneCountInString(m); {
		case n < 1 || n > quietMarkerLen:
			bad("quiet_markers: a marker must be 1 to %d characters, got %q", quietMarkerLen, m)
		case strings.HasPrefix(strings.TrimSpace(m), "<!-- magnum:"):
			bad("quiet_markers: %q is magnum's own marker; magnum's own items are never a reviewer's", m)
		}
	}
	return errs
}

// checkUrgentPush checks [herdr] urgent_push (after ~ expands): "" (none),
// a program's name, which PATH finds, or an absolute path. A relative path
// would depend on the daemon's working folder, and a value with arguments
// is a command line, which magnum never runs: no shell reads the key. An
// absolute path may hold spaces (a folder's name), so one with arguments is
// told apart on the disk: its first word is a file and the whole value is
// not.
func checkUrgentPush(prog string) error {
	args := fmt.Errorf("herdr.urgent_push %q must be one program, with no arguments: magnum runs it as "+
		"`<prog> notify --source magnum --title <title> -- <message>`, with no shell", prog)
	switch {
	case prog == "":
		return nil
	case filepath.IsAbs(prog):
		if pathWithArguments(prog) {
			return args
		}
		return nil
	case strings.ContainsRune(prog, '/'):
		return fmt.Errorf("herdr.urgent_push %q must be a program's name or an absolute path (~ expands), not a relative path", prog)
	case strings.ContainsFunc(prog, unicode.IsSpace):
		return args
	}
	return nil
}

// pathWithArguments reports whether the absolute value prog is a program's
// path with arguments after it: its first whitespace-separated word is a
// file (not a folder) and the whole value is nothing on the disk.
func pathWithArguments(prog string) bool {
	first := strings.Fields(prog)[0]
	if first == prog {
		return false
	}
	if fi, err := os.Stat(first); err != nil || fi.IsDir() {
		return false
	}
	_, err := os.Stat(prog)
	return err != nil
}
