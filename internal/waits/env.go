package waits

import (
	"cmp"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The states of a PR on a staging env, as the review daemon's staging
// record holds them (staging.State).
const (
	StateLatest   = "latest"
	StatePushed   = "pushed"
	StateOutdated = "outdated"
	StateNone     = "none"
	StateUnknown  = "unknown"
)

// The details of a pushed PR (staging.Detail).
const (
	DetailCIRunning       = "ci_running"
	DetailCIFailedOurs    = "ci_failed_ours"
	DetailCIFailedNotOurs = "ci_failed_not_ours"
	DetailCIRunnerLost    = "ci_runner_lost"
	DetailWaitingJenkins  = "waiting_jenkins"
	DetailNotConfirmed    = "not_confirmed"
)

// The dispositions of magnum's own deploy on an env (the review daemon's
// StagingEnv.Auto): it deploys the head by itself, leaves the env to you,
// waits (CI at the head, a draft, a fix loop, a deploy of the PR, the plan
// slot), is off, held by a drain or a pause, tries again after a failure,
// deploys a PR on no env to the first env alone, or waits for the default
// branch's CI.
const (
	AutoDeploys  = "deploys"
	AutoLeft     = "left"
	AutoWaits    = "waits"
	AutoOff      = "off"
	AutoHeld     = "held"
	AutoRetry    = "retry"
	AutoFirst    = "first"
	AutoMasterCI = "master_ci"
)

// LeftForBase starts the words of an env magnum's own deploy left to you
// for the PR's base ("its base is alice's branch six (#6), not yours").
const LeftForBase = "its base"

// ResolverGaveUp starts staging's words of a deploy that ended because
// the resolver did not merge its conflict ("conflict: the resolver had its
// 2 tries: app/models/x.rb"; staging.ResolverGaveUp is the same words),
// which the reason's own words say: its parameter is what follows them.
const ResolverGaveUp = "conflict: the resolver"

// StaleRead starts staging's why of an env whose last good read is too old
// ("stale: the last good read is 12m0s old"; staging.StaleRead is the same
// words, and StaleWords says the whole why as staging does): ShownWhy draws
// its age again at paint time from the record's read time.
const StaleRead = "stale: the last good read is"

// StaleWords are staging's why of a read that is age old (StaleRead).
func StaleWords(age time.Duration) string {
	return StaleRead + " " + age.Round(time.Minute).String() + " old"
}

// ShownWhy is why, an unknown env's why, as a screen draws it at now: a
// stale read's age from readAt, the time of the last good read the record
// keeps (StaleWords); why as it is for any other why, and for a record of
// an older build, which keeps no read time.
func ShownWhy(why string, readAt, now time.Time) string {
	if readAt.IsZero() || !strings.HasPrefix(why, StaleRead+" ") {
		return why
	}
	return StaleWords(max(now.Sub(readAt), 0))
}

// The classes of how the PR's last deploy of its head to an env ended (the
// review daemon's StagingLast.Class).
const (
	LastDone           = "done"
	LastUnconfirmed    = "unconfirmed"
	LastFailed         = "failed"
	LastCancelled      = "cancelled"
	LastRunnerLost     = "runner_lost"
	LastResolverGaveUp = "resolver_gave_up"
	LastNeedsYou       = "needs_you"
)

// EnvFacts are what a staging cell knows of a PR on one env, from the
// review daemon's staging record of the PR's head (StagingEnv) and what the
// screen adds: the state and its detail, the PR commit the env runs (Holds)
// and how far behind it is, what the commits after it change (After, the
// first paths, AfterN how many, AfterMigrations every migration among
// them, AfterRead whether that diff was read), whether the newest
// successful deployment holds it (Live), how many of the head's migrations
// ran there (Ran), who pushed it and when that deploy ended (By, ByAt: the
// words say the push's own time, PushedAt, never the deploy's end, and
// name nobody when the deploy ended before that push), when
// it was deployed and pushed, magnum's own deploy's disposition and
// words (Auto, AutoWhy) with the migrations its plan's merge brings to an
// env it left to you (AutoMigrations), how the last deploy of the head
// there ended (LastClass, LastWhy), whether a deploy of the head runs now
// (HeadDeploying), the migrations the PR itself changes and whether they
// were read (PROwnMigrations, OwnRead), whether the PR is on another env
// (OnAnother), why it cannot be told (Why), the repository's last good
// read (ReadAt: a stale read's age is drawn from it; a failed read does
// not move it; zero in a record of an older build), and whether the
// record is too old or of another head to tell it (Stale).
type EnvFacts struct {
	State, Detail, Holds string
	Behind               int
	After                []string
	AfterN               int
	AfterMigrations      []string
	AfterRead, Live      bool
	Ran                  int
	By                   string
	ByAt                 time.Time
	DeployedAt, PushedAt time.Time
	Auto, AutoWhy        string
	AutoMigrations       []string
	LastClass, LastWhy   string
	HeadDeploying        bool
	PROwnMigrations      []string
	OwnRead              bool
	OnAnother            bool
	Why                  string
	ReadAt               time.Time
	Stale                bool
}

// EnvKind is what a cell shows of an env: the spec's words (5.5).
type EnvKind string

// The kinds of a cell.
const (
	KindLive        EnvKind = "live"
	KindDeploying   EnvKind = "deploying"
	KindPRCIFailed  EnvKind = "pr_ci_failed"
	KindEnvCIFailed EnvKind = "env_ci_failed"
	KindUnconfirmed EnvKind = "unconfirmed"
	KindBehind      EnvKind = "behind"
	KindNever       EnvKind = "never"
	KindUnknown     EnvKind = "unknown"
)

// KindOf is the kind of f: deploying while a deploy of the head runs,
// whatever the env still holds and whatever the record (a stale one, one
// of an older head, none) says; unknown for a stale record or an unknown
// state; live for the head on the env's newest successful deployment; for
// a pushed head, CI failed on this PR or on the env (a lost runner among
// them), unconfirmed, or deploying while CI and Jenkins run; behind for an
// older commit; never for none.
func KindOf(f EnvFacts) EnvKind {
	switch {
	case f.HeadDeploying:
		return KindDeploying
	case unknown(f):
		return KindUnknown
	}
	switch f.State {
	case StateLatest:
		return KindLive
	case StatePushed:
		switch last := lastClass(f); {
		case f.Detail == DetailCIFailedOurs:
			return KindPRCIFailed
		case f.Detail == DetailCIFailedNotOurs, f.Detail == DetailCIRunnerLost, last == LastRunnerLost:
			return KindEnvCIFailed
		case f.Detail == DetailNotConfirmed, last == LastUnconfirmed:
			return KindUnconfirmed
		}
		return KindDeploying
	case StateOutdated:
		return KindBehind
	case StateNone:
		return KindNever
	}
	return KindUnknown
}

// unknown reports whether f's record cannot tell the env: too old, of
// another head, or a state that is unknown or not known to this build.
func unknown(f EnvFacts) bool {
	switch f.State {
	case StateLatest, StatePushed, StateOutdated, StateNone:
		return f.Stale
	}
	return true
}

// lastClass is how the last deploy of the head ended (f.LastClass) as far
// as the read lets it speak: a read of the head pushed to the env says how
// its CI and Jenkins stand now, so the class adds only what that read
// cannot tell, a lost runner over a CI failure it does not lay on the PR
// and an unconfirmed deploy over Jenkins's wait or no confirmation (a
// re-run after a lost runner reads as its CI does); "" over any other
// detail. An env that does not hold the head, and a pushed read with no
// detail (an older build's), take the class as it is.
func lastClass(f EnvFacts) string {
	if f.State != StatePushed || f.Detail == "" {
		return f.LastClass
	}
	switch {
	case f.LastClass == LastRunnerLost && (f.Detail == DetailCIFailedNotOurs || f.Detail == DetailCIRunnerLost):
		return f.LastClass
	case f.LastClass == LastUnconfirmed && (f.Detail == DetailWaitingJenkins || f.Detail == DetailNotConfirmed):
		return f.LastClass
	}
	return ""
}

// EnvWord is the cell's word for f, wide or short (at most 19 and 7
// columns): live, deploying, CI failed on this PR, CI failed on the env,
// unconfirmed, N behind, never deployed, unknown.
func EnvWord(f EnvFacts, wide bool) string {
	pick := func(w, s string) string {
		if wide {
			return w
		}
		return s
	}
	switch KindOf(f) {
	case KindLive:
		return "live"
	case KindDeploying:
		return pick("deploying", "deploy")
	case KindPRCIFailed:
		return pick("CI failed: this PR", "CI ✗")
	case KindEnvCIFailed:
		return pick("CI failed: env", "env ✗")
	case KindUnconfirmed:
		return pick("pushed, unconfirmed", "pushed?")
	case KindBehind:
		if f.Behind <= 0 {
			return pick("behind", "old")
		}
		n := strconv.Itoa(f.Behind)
		return pick(n+" behind", n+" old")
	case KindNever:
		return pick("never deployed", "–")
	}
	return pick("unknown", "?")
}

// EnvWhy is why an env is not current: a closed set, each with fixed
// words (envWords).
type EnvWhy string

// The reasons.
const (
	// WhyPushedAfter: the head came after the env's deploy, and magnum
	// deploys it by itself (its plan is on its way, or it waits for its
	// turn on the env).
	WhyPushedAfter EnvWhy = "pushed_after"
	// WhyAutoOff: [staging] auto_deploy is off.
	WhyAutoOff EnvWhy = "auto_off"
	// WhyHeld: a drain or a pause holds magnum's own deploys.
	WhyHeld EnvWhy = "held"
	// WhyWaits: magnum's own deploy waits (CI at the head, a draft, a fix
	// loop, a deploy of the PR, the plan slot).
	WhyWaits EnvWhy = "waits"
	// WhyMasterCI: the clean plan waits for the default branch's CI.
	WhyMasterCI EnvWhy = "master_ci"
	// WhyNewMigration: the head adds or changes a migration of the PR's
	// own, which needs your word.
	WhyNewMigration EnvWhy = "new_migration"
	// WhyLacksMaster: the env lacks migrations the default branch brought
	// into the PR, which need your word.
	WhyLacksMaster EnvWhy = "lacks_master"
	// WhyResolverGaveUp: the merge conflicted and the resolver did not
	// merge it.
	WhyResolverGaveUp EnvWhy = "resolver_gave_up"
	// WhyEnvCIFailed: staging CI failed on the env, not on this PR.
	WhyEnvCIFailed EnvWhy = "env_ci_failed"
	// WhyPRCIFailed: staging CI failed on this PR's changes.
	WhyPRCIFailed EnvWhy = "pr_ci_failed"
	// WhyRunnerLost: the deploy's CI runner was lost.
	WhyRunnerLost EnvWhy = "runner_lost"
	// WhyUnconfirmed: pushed, and no deployment confirms it.
	WhyUnconfirmed EnvWhy = "unconfirmed"
	// WhyTriedOnce: a deploy of the head failed.
	WhyTriedOnce EnvWhy = "tried_once"
	// WhyCancelled: a deploy of the head was cancelled.
	WhyCancelled EnvWhy = "cancelled"
	// WhyNeedsYou: a deploy of the head stopped for you.
	WhyNeedsYou EnvWhy = "needs_you"
	// WhyRetry: a try of magnum's own deploy failed, and it tries again
	// (RetryWords say when, and which try).
	WhyRetry EnvWhy = "retry"
	// WhyNotTarget: magnum deploys a PR on no env to the first env alone,
	// and keeps current only the envs that hold the PR.
	WhyNotTarget EnvWhy = "not_target"
	// WhyBaseNotYours: the PR's base is not the default branch nor a chain
	// of your own PRs.
	WhyBaseNotYours EnvWhy = "base_not_yours"
	// WhyLeft: magnum's own deploy left the env to you for another reason
	// (its merge changes .github/workflows, a conflict no resolver merges,
	// its tries ran out), its words saying which.
	WhyLeft EnvWhy = "left"
	// WhyNotDecided: magnum's own deploy has not decided the head here (a
	// PR it does not deploy, or no tick has decided it yet).
	WhyNotDecided EnvWhy = "not_decided"
)

// envWords are the fixed words of each reason; EnvReason adds its
// parameter after ": ".
var envWords = map[EnvWhy]string{
	WhyPushedAfter:    "the head came after the env's deploy, and magnum deploys it by itself",
	WhyAutoOff:        "automatic deploys are off",
	WhyHeld:           "magnum's own deploys are held",
	WhyWaits:          "magnum's own deploy waits",
	WhyMasterCI:       "magnum's own deploy waits for the default branch's CI",
	WhyNewMigration:   "the head adds a migration, which needs your word",
	WhyLacksMaster:    "the env lacks the default branch's migrations, which need your word",
	WhyResolverGaveUp: "the resolver gave up on the merge's conflict",
	WhyEnvCIFailed:    "staging CI failed on the env, not on this PR",
	WhyPRCIFailed:     "staging CI failed on this PR's changes",
	WhyRunnerLost:     "the deploy's CI runner was lost (a spot interruption)",
	WhyUnconfirmed:    "pushed, but no deployment confirms it",
	WhyTriedOnce:      "a deploy of the head failed",
	WhyCancelled:      "a deploy of the head was cancelled",
	WhyNeedsYou:       "a deploy of the head stopped for you",
	WhyRetry:          "magnum's deploy failed, and it tries again",
	WhyNotTarget:      "magnum deploys a PR to the first env alone, and keeps current only the envs that hold it",
	WhyBaseNotYours:   "magnum leaves a PR whose base is not yours to you",
	WhyLeft:           "magnum leaves it to you",
	WhyNotDecided:     "magnum has not decided this head here yet",
}

// allWhys are the reasons, in EnvReason's order.
var allWhys = []EnvWhy{WhyRunnerLost, WhyResolverGaveUp, WhyEnvCIFailed, WhyPRCIFailed, WhyUnconfirmed, WhyNewMigration, WhyLacksMaster,
	WhyAutoOff, WhyHeld, WhyMasterCI, WhyWaits, WhyRetry, WhyTriedOnce, WhyCancelled, WhyNeedsYou, WhyNotTarget, WhyBaseNotYours, WhyLeft,
	WhyPushedAfter, WhyNotDecided}

// retryStart starts RetryWords, which a retry's reason says whole.
const retryStart = "magnum's deploy failed "

// RetryWords are the review daemon's words (the env's AutoWhy) of a retry
// of magnum's own deploy: how many tries failed in a row (fails, said
// once), when the next starts (at, a clock), which try that is of how many
// in all (tries), and why the last failed: "magnum's deploy failed once;
// it tries again at 14:20 (try 2 of 4): ci.yml failed on the merge
// (failure)". The reason says them whole, the board as the factory.
func RetryWords(fails, tries int, at, why string) string {
	times := strconv.Itoa(fails) + " times"
	switch fails {
	case 1:
		times = "once"
	case 2:
		times = "twice"
	}
	w := retryStart + times + "; it tries again at " + at + " (try " + strconv.Itoa(fails+1) + " of " + strconv.Itoa(tries) + ")"
	if why = strings.TrimSpace(why); why != "" {
		w += ": " + why
	}
	return w
}

// RetryShort are RetryWords without why the last try failed, for a row's
// wait ("magnum's deploy failed once; it tries again at 14:20 (try 2 of
// 4)"); words of an older build as they are.
func RetryShort(words string) string {
	if !strings.HasPrefix(words, retryStart) {
		return words
	}
	if i := strings.Index(words, "): "); i >= 0 {
		return words[:i+1]
	}
	return words
}

// AutoWords are the words a surface says of magnum's own deploy on an env
// (auto, the env's Auto, with its AutoWhy, why) for the dispositions this
// set's reasons name alone: off, held, the default branch's CI, a retry and
// the first env, in the reason's own words (the board's card and `magnum
// staging` say them as the factory's card does); "" for any other, whose
// words a surface keeps.
func AutoWords(auto, why string) string {
	switch auto {
	case AutoOff:
		return words(WhyAutoOff, "")
	case AutoHeld:
		return words(WhyHeld, why)
	case AutoMasterCI:
		return words(WhyMasterCI, why)
	case AutoRetry:
		return words(WhyRetry, why)
	case AutoFirst:
		return words(WhyNotTarget, firstWords(why))
	}
	return ""
}

// pathsShown is how many paths a reason's or a line's words name.
const pathsShown = 3

// EnvReason is why f's env is not current and its words, for an env that
// is behind, never deployed, or pushed and not live; none ("", "") for a
// live env, one a deploy of the head runs on (whatever it still holds),
// and an unknown one, whose Why says it. The first that holds wins: the
// runner lost, the resolver gave up, CI failed on the env or on this PR,
// unconfirmed, magnum left it for migrations (the PR's own, or the default
// branch's the env lacks), automatic deploys off, held, the default
// branch's CI, magnum waits, a retry, a deploy of the head that failed,
// was cancelled or stopped for you, not the first target, a base not
// yours, left for another reason, magnum deploys it (pushed after the
// deploy), and not decided. The class of the last deploy of the head
// speaks only where the read of a pushed head has no detail of its own
// (lastClass).
func EnvReason(f EnvFacts) (EnvWhy, string) {
	switch KindOf(f) {
	case KindLive, KindDeploying, KindUnknown:
		return "", ""
	}
	why, param := envReason(f)
	return why, words(why, param)
}

// envReason is EnvReason's reason and its parameter.
func envReason(f EnvFacts) (EnvWhy, string) {
	if why, param := ciReason(f); why != "" {
		return why, param
	}
	if why, param, ok := migrationReason(f); ok {
		return why, param
	}
	switch f.Auto {
	case AutoOff:
		return WhyAutoOff, ""
	case AutoHeld:
		return WhyHeld, f.AutoWhy
	case AutoMasterCI:
		return WhyMasterCI, f.AutoWhy
	case AutoWaits:
		return WhyWaits, f.AutoWhy
	case AutoRetry:
		return WhyRetry, f.AutoWhy
	}
	switch last := lastClass(f); {
	case last == LastFailed:
		return WhyTriedOnce, f.LastWhy
	case last == LastCancelled:
		return WhyCancelled, f.LastWhy
	case last == LastNeedsYou:
		return WhyNeedsYou, f.LastWhy
	case f.Auto == AutoFirst:
		return WhyNotTarget, firstWords(f.AutoWhy)
	case f.Auto == AutoLeft && strings.HasPrefix(f.AutoWhy, LeftForBase):
		return WhyBaseNotYours, f.AutoWhy
	case f.Auto == AutoLeft:
		return WhyLeft, f.AutoWhy
	case f.Auto == AutoDeploys:
		return WhyPushedAfter, ""
	case f.Auto == "" && f.State == StateNone && f.OnAnother:
		return WhyNotTarget, ""
	}
	return WhyNotDecided, ""
}

// ciReason is the reason staging's CI or the last deploy's end gives f:
// the runner lost, the resolver gave up, CI failed on the env or on this
// PR, unconfirmed; "" for none.
func ciReason(f EnvFacts) (EnvWhy, string) {
	switch last := lastClass(f); {
	case f.Detail == DetailCIRunnerLost || last == LastRunnerLost:
		return WhyRunnerLost, ""
	case last == LastResolverGaveUp:
		return WhyResolverGaveUp, strings.TrimSpace(strings.TrimPrefix(f.LastWhy, ResolverGaveUp))
	case f.State == StatePushed && f.Detail == DetailCIFailedNotOurs:
		return WhyEnvCIFailed, ""
	case f.State == StatePushed && f.Detail == DetailCIFailedOurs:
		return WhyPRCIFailed, ""
	case KindOf(f) == KindUnconfirmed:
		return WhyUnconfirmed, ""
	}
	return "", ""
}

// migrationReason is the reason of an env magnum left to you for
// migrations: the migrations its plan's merge brings there
// (AutoMigrations), else, for words that name a migration, those changed
// since the commit the env holds. One of the PR's own makes it the head's
// (WhyNewMigration, naming the PR's); none of them, the default branch's
// the env lacks (WhyLacksMaster). When the PR's own migrations were not
// read, or none is listed, it is the head's: your word is needed either
// way. False for an env not left for migrations.
func migrationReason(f EnvFacts) (EnvWhy, string, bool) {
	if f.Auto != AutoLeft || strings.HasPrefix(f.AutoWhy, LeftForBase) {
		return "", "", false
	}
	migs := f.AutoMigrations
	if len(migs) == 0 && strings.Contains(f.AutoWhy, "migration") {
		migs = f.AfterMigrations
	}
	switch {
	case len(migs) == 0 && !strings.Contains(f.AutoWhy, "migration"):
		return "", "", false
	case len(migs) == 0 || !f.OwnRead:
		return WhyNewMigration, cmp.Or(listPaths(migs, 0), f.AutoWhy), true
	}
	own := slices.DeleteFunc(slices.Clone(migs), func(m string) bool { return !slices.Contains(f.PROwnMigrations, m) })
	if len(own) > 0 {
		return WhyNewMigration, listPaths(own, 0), true
	}
	return WhyLacksMaster, listPaths(migs, 0), true
}

// firstWords are WhyNotTarget's parameter for a PR on no env: the env it
// goes to first (env), "" when not named.
func firstWords(env string) string {
	if env == "" {
		return ""
	}
	return "it goes to " + env + " first"
}

// words are why's fixed words with param after ": "; a retry's param
// that is RetryWords says it whole (the count, the clock and the try are
// its own, which the fixed words cannot say).
func words(why EnvWhy, param string) string {
	w := envWords[why]
	param = strings.TrimSpace(param)
	if why == WhyRetry && strings.HasPrefix(param, retryStart) {
		return param
	}
	if param != "" {
		w += ": " + param
	}
	return w
}

// EnvLine is the card's line of the env name for f, at now: its word, the
// commit it holds and what the head changed since ("holds 1e882b6; the
// head since changes a.rb and b_spec.rb": the paths are the head's, never
// files the env holds), the migrations that ran there, who pushed it and
// when ("pushed 13:22 by you"), the env's newest successful deployment
// that holds it, apart and with no name ("live in the deploy of 14:05":
// it may be another PR's, which still holds this one), and why it is not
// current ("not caught up: <words>" for an env behind). An env whose
// record cannot tell it says its Why alone (a stale read's age drawn at
// now: ShownWhy). Clocks are local: the time of day on now's date, else
// the date before it.
func EnvLine(name string, f EnvFacts, now time.Time) string {
	return strings.Join(append([]string{name + ": " + EnvWord(f, true)}, EnvParts(f, now)...), " · ")
}

// EnvParts are EnvLine's parts after the env's name and word, in its
// order, for a surface that lays them out itself (the task card wraps
// them): what it holds and what the head changed since, the migrations
// that ran, who pushed it and when, the deployment it is live in, why it
// is not current; the Why alone of an env whose record cannot tell it
// (deploying or not). The head's changes are named by their whole paths.
func EnvParts(f EnvFacts, now time.Time) []string { return envParts(f, now, false) }

// EnvPartsShort are EnvParts with the head's changes since the held commit
// named by base name ("reminder_mailer.rb" for
// app/mailers/reminder_mailer.rb; a base name two of them share stays
// whole), for a card too narrow to say them whole beside the env's name.
// Nothing else changes: a reason's migrations keep their paths.
func EnvPartsShort(f EnvFacts, now time.Time) []string { return envParts(f, now, true) }

// envParts are EnvParts, the head's changes by base name when base.
func envParts(f EnvFacts, now time.Time, base bool) []string {
	kind := KindOf(f)
	var parts []string
	if unknown(f) { // nothing of an older head, nor of a read too old, even while a deploy of the head runs
		if w := strings.TrimSpace(ShownWhy(f.Why, f.ReadAt, now)); w != "" {
			parts = append(parts, w)
		}
		return parts
	}
	if f.Holds != "" {
		holds := "holds " + short(f.Holds)
		if kind == KindBehind && f.AfterRead && f.AfterN > 0 {
			after := f.After
			if base {
				after = baseNames(after)
			}
			holds += "; the head since changes " + listPaths(after, f.AfterN)
		}
		parts = append(parts, holds)
	}
	if f.Ran > 0 && kind == KindBehind {
		parts = append(parts, ranWords(f.Ran))
	}
	if pushed := pushedWords(f, now); pushed != "" {
		parts = append(parts, pushed)
	}
	if live := liveWords(f, kind, now); live != "" {
		parts = append(parts, live)
	}
	if _, w := EnvReason(f); w != "" {
		if kind == KindBehind {
			w = "not caught up: " + w
		}
		parts = append(parts, w)
	}
	return parts
}

// pushedWords say who pushed the commit f's env holds and when: "pushed
// 13:22 by you", the time of the merge that brought it in (PushedAt), the
// push itself; never when the deploy that pushed it ended (ByAt), which
// comes after its CI and its confirmation, so after the deployment it is
// live in. With no name when no kept deploy of the PR pushed it ("pushed
// 13:20"), or when that deploy ended before the merge (ByAt before
// PushedAt: a deploy cannot have made a merge newer than its own end, so
// the env got the commit back by a push of another's, and the name is of
// the older one); with no time when the merge's is not known ("pushed by
// you"); "" when neither is known.
func pushedWords(f EnvFacts, now time.Time) string {
	w := ""
	switch {
	case !f.PushedAt.IsZero():
		w = "pushed " + clock(f.PushedAt, now)
	case f.By != "":
		w = "pushed"
	}
	if named := f.By != "" && (f.ByAt.IsZero() || !f.ByAt.Before(f.PushedAt)); w != "" && named {
		w += " by " + f.By
	}
	return w
}

// liveWords say which of the env's deployments holds the commit f's env
// holds, when its newest successful one does (Live): "live in the deploy
// of 14:05" for an env behind or deploying, "in the deploy of 14:05" for a
// live one, whose word says live already. No name: the deployment may be
// another PR's, which still holds this one. "" when not live there, or
// its time is not known.
func liveWords(f EnvFacts, kind EnvKind, now time.Time) string {
	switch {
	case !f.Live || f.DeployedAt.IsZero():
		return ""
	case kind == KindLive:
		return "in the deploy of " + clock(f.DeployedAt, now)
	}
	return "live in the deploy of " + clock(f.DeployedAt, now)
}

// ranWords say how many of the head's migrations ran on the env at the
// commit it holds.
func ranWords(ran int) string {
	switch ran {
	case 1:
		return "its migration ran here"
	case 2:
		return "both migrations ran here"
	}
	return "all " + strconv.Itoa(ran) + " migrations ran here"
}

// listPaths names the first pathsShown of paths, whole (the card wraps a
// long part under its line and never cuts it, and two paths can share a
// base name), in words, and when there are more (n of them in all, or
// len(paths) when n is smaller) how many: "a.rb", "a.rb and b.rb", "a.rb,
// b.rb and c.rb", "a.rb, b.rb, c.rb and 4 more"; "5 files" when none is
// named.
func listPaths(paths []string, n int) string {
	n = max(n, len(paths))
	shown := paths[:min(pathsShown, len(paths))]
	rest := n - len(shown)
	switch {
	case len(shown) == 0 && n == 1:
		return "1 file"
	case len(shown) == 0:
		return strconv.Itoa(n) + " files"
	case rest > 0:
		return strings.Join(shown, ", ") + " and " + strconv.Itoa(rest) + " more"
	case len(shown) == 1:
		return shown[0]
	}
	return strings.Join(shown[:len(shown)-1], ", ") + " and " + shown[len(shown)-1]
}

// baseNames are paths by their base names, but for a base name two of the
// first pathsShown share (both stay whole): only those are said.
func baseNames(paths []string) []string {
	paths = paths[:min(pathsShown, len(paths))]
	count := map[string]int{}
	for _, p := range paths {
		count[path.Base(p)]++
	}
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = p
		if b := path.Base(p); count[b] == 1 {
			out[i] = b
		}
	}
	return out
}

// short is a sha's first seven characters.
func short(sha string) string {
	return sha[:min(7, len(sha))]
}

// clock is when t was for a reader at now, both in local time: the time of
// day on now's date ("15:35"), else the date before it ("Nov 16 15:35"):
// textx.Clock's rule.
func clock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if y, m, d := now.Date(); t.Year() == y && t.Month() == m && t.Day() == d {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}
