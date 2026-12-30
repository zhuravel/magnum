package factory

// The review daemon as the factory's local review sees it (spec 5 and 7.2):
// a local round runs at the lowest priority and yields to magnum's real
// rounds, so it waits while one is in flight or due. The screen and the
// tick read the factory's PRs there too (PRStates): magnum's row, its
// autofix = "open" verdict, its fix loop, its stalemate and its attention;
// the tick their fix loops' record (FixRecords), for the PRs' status
// files, and magnum's first posted round on a published PR
// (FirstPostedRound), for the escape check of its task's local review; and
// the screen your own open PRs (OwnPRs), for home's rows. The
// factory reads magnum's registry and never writes or migrates it: it
// opens it query_only, so a write through its handle fails, and a registry
// of another schema than this build's is an error, and its file stays as
// it was.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/eligibility"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/prview"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// magnumRegistry is Magnum over magnum's registry and its daemon's pidfile
// in layout l.
type magnumRegistry struct {
	l   paths.Layout
	cfg *config.Config
	now func() time.Time
	// dueSince is when each queued PR was first seen due, by its id: one
	// that never starts holds the local review dueHold at most.
	mu       sync.Mutex
	dueSince map[int64]time.Time
	// fixFolds are the PRs' fix records as FixRecords folded them, by
	// magnum's subject of the PR; fixMu guards them.
	fixMu    sync.Mutex
	fixFolds map[string]fixFold
	// readLoops and readEveryLoop read the factory's fix loops of the PRs
	// it fixes (factoryread.ReadFixLoops, ReadEveryFixLoop: fillFactoryFixes);
	// fields, so that a test counts the reads.
	readLoops     func(ctx context.Context, l paths.Layout, prs []factoryread.PR) (*factoryread.FixLoops, error)
	readEveryLoop func(ctx context.Context, l paths.Layout) (*factoryread.FixLoops, error)
}

// dueHold is how long a queued round of magnum's that is due and never
// starts may hold the local review: magnum's gates that the factory cannot
// read (the GitHub floor, a pinned slot waiting for unpin, a paused agent
// kind) hold such a PR without a next try it could see.
const dueHold = 30 * time.Minute

// NewMagnum is magnum's review daemon of layout l, configured by cfg, as
// the factory's local review sees it (Magnum).
func NewMagnum(l paths.Layout, cfg *config.Config) Magnum {
	return &magnumRegistry{l: l, cfg: cfg, now: time.Now, dueSince: map[int64]time.Time{}, readLoops: factoryread.ReadFixLoops,
		readEveryLoop: factoryread.ReadEveryFixLoop}
}

// refuseMagnumMigration refuses every migration of magnum's registry
// (store.Options.BeforeMigrate): the factory never migrates it.
func refuseMagnumMigration(from, to int) error {
	return fmt.Errorf("magnum's registry is at schema %d and this build needs %d; the factory never migrates it: "+
		"restart magnum's daemon first (`magnum daemon-restart --drain`), then the factory goes on", from, to)
}

// open opens magnum's registry read only (store.Options.QueryOnly: a write
// through the handle fails) with every migration refused
// (refuseMagnumMigration), so one of a schema this build does not know is
// an error and keeps its file; nil and no error when there is no registry,
// which it never creates.
func (m *magnumRegistry) open() (*store.Store, error) {
	st, err := store.OpenWith(m.l.DB(), store.Options{BeforeMigrate: refuseMagnumMigration, QueryOnly: true, MustExist: true})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return st, err
}

// Busy reports whether magnum's review rounds fill its limit
// ([daemon] max_concurrent_reviews, at least 1): the rounds in flight (a PR
// claimed, reviewing or verifying) and the rounds due (a queued PR whose
// next try has come and that magnum's gates would dispatch now). Below the
// limit the local review takes a free round, as one more of magnum's. Inside [daemon] quiet_hours they
// hold every queued round nobody forced (eligibility.QuietHoursHold, the
// dispatcher's own rule; a re-review of the judge alone that they let start
// shows as in flight once it does), and a due PR that has not started
// within dueHold is one of the gates the factory cannot read: it holds the
// local review no longer, and why says so while busy is false. No magnum
// daemon running (its pidfile names no live process) runs no round, and no
// registry holds none: neither is busy, and nothing is created. The
// registry opens with every migration refused (refuseMagnumMigration), so
// one that is a version behind this build (magnum's daemon still runs the
// build before) is an error and keeps its schema. why is plain words,
// never a PR's text.
func (m *magnumRegistry) Busy(ctx context.Context) (bool, string, error) {
	pid, err := engine.DaemonPID(m.l)
	if err != nil {
		return false, "", fmt.Errorf("magnum's daemon: %w", err)
	}
	if pid == 0 {
		return false, "", nil
	}
	st, err := m.open()
	if st == nil || err != nil {
		return false, "", err
	}
	defer st.Close()
	prs, err := st.ListPRs(ctx, store.PRFilter{States: append(slices.Clone(store.InFlightStates), store.PRQueued)})
	if err != nil {
		return false, "", fmt.Errorf("magnum's registry: %w", err)
	}
	now := m.now()
	quiet, limit := "", 1
	if m.cfg != nil {
		quiet, limit = m.cfg.Daemon.QuietHours, max(1, m.cfg.Daemon.MaxConcurrentReviews)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[int64]bool{}
	inFlight, due, stale := 0, 0, false
	for _, p := range prs {
		if slices.Contains(store.InFlightStates, p.State) {
			inFlight++
			continue
		}
		switch {
		case p.NextAttemptAt != nil && p.NextAttemptAt.After(now), p.NextEligibleAt != nil && p.NextEligibleAt.After(now):
			continue // its next try is later
		case !p.Forced && quiet != "" && eligibility.QuietHoursHold(quiet, now.Local(), false):
			continue // quiet hours hold it
		}
		seen[p.ID] = true
		since, ok := m.dueSince[p.ID]
		if !ok {
			since = now
			m.dueSince[p.ID] = now
		}
		if now.Sub(since) < dueHold {
			due++
		} else {
			stale = true
		}
	}
	for id := range m.dueSince {
		if !seen[id] {
			delete(m.dueSince, id)
		}
	}
	switch {
	case inFlight >= limit && limit == 1:
		return true, "a review round of magnum's runs", nil
	case inFlight >= limit:
		return true, fmt.Sprintf("magnum runs %d review rounds, its limit of %d", inFlight, limit), nil
	case inFlight+due >= limit && limit == 1:
		return true, "a review round of magnum's is due", nil
	case inFlight+due >= limit:
		return true, fmt.Sprintf("magnum's review rounds fill its limit of %d (%d running, %d due)", limit, inFlight, due), nil
	case stale:
		return false, fmt.Sprintf("a review round of magnum's is due but has not started for %s (magnum's own gates hold it): "+
			"the local review goes on", dueHold), nil
	}
	return false, "", nil
}

// PRRef names a PR as the factory knows it: its repository (owner/name)
// and number.
type PRRef struct {
	Repo   string
	Number int
}

// PRState is what magnum's registry says of a factory PR (Magnum.PRStates).
// Found says the registry has the PR; DaemonUp that magnum's daemon runs
// (its pidfile names a live process); Watched that a [[watch]] of the
// config covers the repository, so a PR not found yet will be; OpenWatch
// that the watch runs autofix = "open", so a PR without a verdict has one
// still to come. GHState, MergedAt, ClosedAt, Draft, Head, ReviewedSHA,
// State, AuthorLogin, SkipReason (why magnum does not review the PR, in its
// own words: the watch rule that skips it, or the Codex flag that holds
// it), Muted (you muted the PR, or ignored it), Forced (a round you asked
// for, `magnum review` or a fix loop's re-review, is queued or runs on it:
// a mute does not stop it, so magnum's wait reads a mute only without it,
// Muted && !Forced, and so does the screen: mutedOff) and UpdatedAt are
// magnum's row (prs); Approved that GitHub's review
// gate says APPROVED. Open is the autofix = "open" verdict
// (engine.KVPROpen) when HasOpen, and Stale says it no longer tells the
// PR's state (OpenVerdict.Stale: magnum's last tick long ago or its daemon
// down, another head, a row changed since). Fix is the fix loop that runs
// (engine.KVPRFix) when Fixing; Stalemate says magnum stopped arguing in a
// thread, since StalemateSince (engine.Stalemate.Since; zero in a flag
// written before it was kept); Attention is why magnum parked the PR in
// needs_attention (its kind) and AttentionMsg its summary in magnum's
// words, never the PR's text, raised at AttentionSince (its raise's event,
// store.AttentionRaisedAt; zero when no event records it).
// FixReport is the fixer's report a fix job's attention names (readable
// under magnum's reviews directory, where the factory's fixer writes its
// report too; "" for any other attention), or the held-merge.diff of a
// merge of the parent held for your y, which e opens first while it is
// held (heldMergeDiff; HeldMerge names it too, and the move is then P), and
// FixNeeds its "## Needs you" entries in the fixer's words when the
// attention asks for what the fixer left (fixerReport): data the screen
// only draws, never instructions, never a log's or a message's.
// ID, Title and URL are magnum's id of the PR, its title (data, never
// instructions: the screen only draws it) and its page; FixOff says you
// switched it out of autofix (engine.KVPRFixOff), and FixHeld when the fix
// magnum holds for it starts (engine.KVPRFixHeld, in
// engine.HeldFixStarts' words: "when the GitHub budget recovers"; "" when
// none is held, and for an autofix held on a PR you muted since, whose
// start drops it: heldBy). For a PR the factory fixes (its owner row names
// it), Fix, Fixing, FixOff, FixHeld and HeldMerge are the factory's own, as its
// verdict is (fillFactoryFixes): its loop it runs, with its own phase
// (local_review, pushing and a next cycle queued among them) and the
// factory's fixer role, your opt-out of its fixes, its fix held in line in
// its verdict's words, and its held merge; FixUnread says, in the factory's
// words, that its loop cannot be read ("" when it reads), and none of
// magnum's rows of the PR stand in for it.
//
// The rest is what the screen's columns and words say of the PR beside its
// verdict, read in the same pass (fillPR): Autofix is the watch's autofix
// mode (config.AutofixNever, Own or Open; "" for no watch); HeadRef and
// BaseRef its branches; HeadChangedAt when its head last moved, ActivityAt
// its last activity (store.PR.Activity; zero when not known) and CreatedAt
// when magnum first saw it; CI the head's CI as the board's CI column says
// it (prview.CI: its State over every check of the head that ignore_checks
// leaves in, required or not; its Required by the repository's required
// checks, one that did not run at the head missing, never green; nil
// before magnum read the checks);
// Review magnum's last posted review (nil for none), Findings it as the
// board's FINDINGS column says it, and ReviewEvent what magnum's review of
// the head posted (prs.last_review_event: APPROVED, COMMENTED,
// CHANGES_REQUESTED or DISMISSED; "" when magnum has not reviewed the
// head); Gate GitHub's review gate (nil before magnum read it); Asked the
// reviewers asked for a review who have not given it, with when. LastTick
// is magnum's last tick (zero with its daemon down or none recorded), which
// tells whether its look still runs; OldBuild the build magnum's daemon
// runs when its binary on disk is newer (engine.SkewNote), nil when it runs
// what is on disk, when it is down or when it recorded none. Replies are
// the replies to magnum's reviews its judge has not read yet
// (store.PR.PendingReplies), oldest first. OpenRestores says magnum's open
// of the PR (the screens' o, `magnum open`) restores it in a slot, which
// claims the slot and holds the PR for OpenHold ([daemon] open_hold), as
// the board tells it (engine.OpenWouldRestore over the PR's sessions); false
// when it focuses a live pane.
type PRState struct {
	Ref                                   PRRef
	ID                                    int64
	Title, URL                            string
	Found, DaemonUp, Watched, OpenWatch   bool
	GHState                               string
	MergedAt, ClosedAt                    *time.Time
	Draft, Muted, Forced                  bool
	Head, ReviewedSHA, State, AuthorLogin string
	SkipReason                            string
	UpdatedAt                             time.Time
	Approved                              bool
	Open                                  engine.OpenVerdict
	HasOpen, Stale                        bool
	Fix                                   engine.FixState
	Fixing, Stalemate, FixOff             bool
	OffBy                                 *fixwork.FixOff // who switched it out, since when (nil: not said)
	FixHeld                               string
	Attention, AttentionMsg               string
	AttentionSince, StalemateSince        time.Time
	FixReport                             string
	FixNeeds                              []string
	// Calls are the decision calls the fixer left you (FixerCall,
	// screen_calls.go), read with FixNeeds (fixerReport): the factory
	// screen's call card asks each one.
	Calls     []FixerCall
	HeldMerge string
	FixUnread string
	// Defaults are the author's calls whose safer option the factory's
	// fixers took by default (fix_defaults.go, factoryread's FixLoop), for
	// a PR the factory fixes: information the row's long form names with
	// their links, no call of yours.
	Defaults []fixwork.DefaultCall
	// LocalDefaults are the defaults those fixers took on the local
	// review's findings (factoryread's FixLoop): information the row's long
	// form names after Defaults, with the fixer's report, no call of yours.
	LocalDefaults []fixwork.LocalDefault
	// StartFail is the backoff after the failed starts of the factory's fix
	// loop on a PR it fixes (factoryread's FixLoop.Look.StartFail), whose
	// run waits on you at the PR's head once it is long enough
	// (fixwork.StartFail.OnYou: startFailWait); nil for none, with fix off,
	// and for a PR magnum fixes.
	StartFail *fixwork.StartFail
	// StopHold is your stop of the factory's fix loop on a PR it fixes
	// (factoryread's FixLoop.Look.Stopped), which holds autofix off the
	// head it was made at: the wait of failed starts says it in place of
	// a next try (fixwork.StartFail.OnYouWords); nil for none, with fix off,
	// and for a PR magnum fixes.
	StopHold *fixwork.StopHold
	// KeptAttention is the attention the factory's loop of a PR it fixes
	// kept for you itself (factoryread.FixLoop.KeptAttention), when
	// magnum's row of the PR holds none (an ineligible PR of a manual
	// repository: fix_manual.go); "" for none. The screens' d lifts it at
	// the factory (tui.FactoryPR.KeptAttention).
	KeptAttention string
	// owned says the factory fixes the PR (its owner row, read as a reader
	// takes it: fixwork.FactoryFixes), for fillFactoryFixes; lastError is
	// magnum's attention of it (prs.last_error), which the attention the
	// factory's loop raised must still be to stand (fillOwnedFixer).
	// heldBeside says the fixer's report, entries and calls are those of
	// the factory's loop held for you while the look's raise of other items
	// is magnum's attention (fillOwnedFixer): the row keeps the look's words.
	// loopNeeds says they are those of the factory's loop held for you
	// while magnum's row holds no attention yet (fillLoopNeeds), since
	// loopNeedsAt, the loop's raise. fixLeased says the factory's loop holds
	// a lease that has not run out.
	owned       bool
	fixLeased   bool
	lastError   string
	heldBeside  bool
	loopNeeds   bool
	loopNeedsAt time.Time

	Autofix                   string
	HeadRef, BaseRef          string
	HeadChangedAt, ActivityAt time.Time
	CreatedAt                 time.Time
	CI                        *tui.CIInfo
	Review                    *store.ReviewSummary
	Findings                  *tui.FindingsInfo
	ReviewEvent               string
	Gate                      *store.ReviewGate
	Asked                     []ReviewAsk
	LastTick                  time.Time
	OldBuild                  *engine.Build
	Replies                   []store.Reply
	OpenRestores              bool
	OpenHold                  time.Duration

	// Merge are the facts the merge judge decides the PR's merge from
	// (engine.ReadMergeFacts: GitHub's merge state and review decision, the
	// approvals, the checks at the head, the branch rules and whether you
	// can merge past GitHub's block, as magnum last read them): the row's
	// merge words (mergeWait) rest on waits.JudgeMerge over them. Pushes
	// are the heads the PR's branch moved to, oldest first (its
	// pr.head_changed events, engine.HeadPushes), read only while the judge
	// says its merge waits on a new approval: that wait's onset
	// (waits.NewApprovalOnset); nil otherwise.
	Merge  waits.MergeFacts
	Pushes []waits.Push

	// NeverDeploys says the PR can never deploy to a staging, whoever asks
	// (engine.StagingNeverDeploys: its head lives in a fork, or its head
	// branch is master, main or staging-*): the deploy before the merge is
	// not asked of it, E would be refused.
	NeverDeploys bool

	// Files, DeployingHead and Stagings are read only for a PR of a
	// repository with staging envs, where the deploy before the merge can
	// be asked (staging.DeployBeforeMerge): Files, for every such PR
	// (fillPR), are the paths magnum's poller listed at the PR's head
	// (pr_files; nil without a list of that head, or when it cannot be
	// read); DeployingHead says a staging deploy of the PR's head is live,
	// queued or running (the review daemon's staging.deploy.* records, as
	// the board reads them, while its daemon runs; one that stopped for you,
	// ended or is of an older head is not), or that magnum deploys the head
	// by itself (its staging record marks an env so,
	// engine.StagingAutoDeploying: it does in the tick that finds the head
	// settled, before its look leaves the merge to you): the deploy before
	// the merge is on its way, and E is refused until the push lands. The
	// live records are read only for the screen (ScreenData asks,
	// deployRecords), never for the tick. AutoLeft says why magnum's own
	// deploy left an env to you at the head (engine.StagingAutoLeftWords;
	// an env with a live deploy of the head is not left), for the
	// deploy-first words; "" for none. A PR whose head deploys on one env
	// and is left to you on another reads both: its deploy-first line and E
	// show at once (deployWait). Stagings,
	// for every such PR, a published task's and your own alike (one source
	// for both rows' cells: recordCells), are where the PR stands on each
	// env as the review daemon last told it (its record, engine.KVPRStaging,
	// as engine.StagingShown shows it: the config's envs in order, unknown
	// without a record of the head that reads, or with magnum's daemon not
	// ticking). DeployingEnvs are the envs where a deploy of the head is
	// live, from the same live records as DeployingHead (none without them,
	// and none while magnum's daemon is down): their cells say deploying.
	Files         []string
	DeployingHead bool
	AutoLeft      string
	Stagings      []engine.StagingEnv
	DeployingEnvs []string

	// CodexFlag is what the PR's Codex flag means for its reviews, in one
	// cell: "Claude reviews this one" while a judge of another kind takes
	// them over (engine.CodexFlag.JudgeNote), else engine.CodexFlag's words
	// ("Codex flagged · never reviewed again"). For a PR the factory fixes,
	// its own mark on the PR's work says the same until magnum's flag reads
	// back; "" for none. The factory screen's row says it, as the board's
	// does; it never reaches GitHub.
	CodexFlag string
}

// decision is GitHub's review decision of v as magnum last read it (its
// review gate's); "" before magnum read the gate.
func (v PRState) decision() string {
	if v.Gate == nil {
		return ""
	}
	return v.Gate.Decision
}

// judgeMerge is the merge judge's verdict of v's merge at now
// (waits.JudgeMerge over v.Merge), with the review decision, the head and
// the draft v's row shows.
func (v PRState) judgeMerge(now time.Time) waits.MergeVerdict {
	f := v.Merge
	f.Decision, f.Head, f.Draft = v.decision(), v.Head, v.Draft
	return waits.JudgeMerge(f, now)
}

// mergeOnset is since when v's merge, left to you, waits, with what began
// it (waits.MergeOnset): magnum's review at the head, the required checks
// passing there (the list magnum's CI wait reads: v.Merge.CI) and the
// newest approval; zero and "" when v holds none of them.
func (v PRState) mergeOnset() (time.Time, string) {
	f := v.Merge
	f.Head = v.Head
	var review time.Time
	if v.Review != nil && v.Review.SHA == v.Head {
		review = v.Review.At
	}
	return waits.MergeOnset(f, review)
}

// ReviewAsk is a review asked of Who ("rev-ann", "team:<slug>") that is
// still asked, since At (the newest request of the PR's timeline; zero
// when the timeline does not name it).
type ReviewAsk struct {
	Who string
	At  time.Time
}

// PRStates reads refs' PRs from magnum's registry, one view per ref (see
// PRState), in one opening of the registry: per frame of the screen or per
// tick, never per task. It reads and never writes: the prs rows, the kv
// rows of the verdict, the fix loop, the held fix, the stalemate, the
// attention and the approval hold, magnum's last posted review of each PR, each
// repository's required checks, the paths the poller listed at each PR's
// head (pr_files, in a repository with staging envs only), and magnum's last
// tick. No registry finds nothing and creates none; one of a
// schema this build does not know is an error (refuseMagnumMigration), as
// is any read that fails, and the caller then knows nothing of the PRs,
// but for the paths: a failed read of them is no list.
func (m *magnumRegistry) PRStates(ctx context.Context, refs []PRRef) (map[PRRef]PRState, error) {
	pid, err := engine.DaemonPID(m.l)
	if err != nil {
		return nil, fmt.Errorf("magnum's daemon: %w", err)
	}
	out := make(map[PRRef]PRState, len(refs))
	for _, r := range refs {
		out[r] = m.stateOf(r, pid)
	}
	st, err := m.open()
	if st == nil || err != nil {
		return out, err
	}
	defer st.Close()
	pass, err := m.passOf(ctx, st, pid)
	if err != nil {
		return nil, err
	}
	views := make([]*PRState, 0, len(refs))
	for _, r := range refs {
		v := out[r]
		if err := m.readPR(ctx, st, &v, pass); err != nil {
			return nil, fmt.Errorf("magnum's registry: %s#%d: %w", r.Repo, r.Number, err)
		}
		views = append(views, &v)
	}
	m.fillFactoryFixes(ctx, st, views)
	for _, v := range views {
		out[v.Ref] = *v
	}
	return out, nil
}

// OwnPRs reads your own open PRs from magnum's registry: the PRs GitHub has
// open that are not drafts, whose author is one of your logins
// (config.SelfMatch, the logins magnum's look takes as yours) and whose
// repository a [[watch]] covers (magnum polls no other, so the row of a PR
// there tells nothing true of it), ordered by repository and number, each
// as PRStates reads a PR (its stagings included), in one opening
// of the registry. It reads and
// never writes or migrates the registry; no registry lists nothing and
// creates none, and neither does a config with no login of yours.
func (m *magnumRegistry) OwnPRs(ctx context.Context) ([]PRState, error) {
	if m.cfg == nil {
		return nil, nil
	}
	self := m.cfg.SelfMatch()
	pid, err := engine.DaemonPID(m.l)
	if err != nil {
		return nil, fmt.Errorf("magnum's daemon: %w", err)
	}
	st, err := m.open()
	if st == nil || err != nil {
		return nil, err
	}
	defer st.Close()
	pass, err := m.passOf(ctx, st, pid)
	if err != nil {
		return nil, err
	}
	prs, err := st.ListPRs(ctx, store.PRFilter{GHOpen: true})
	if err != nil {
		return nil, fmt.Errorf("magnum's registry: %w", err)
	}
	repos := map[int64]store.Repo{}
	var out []PRState
	for _, pr := range prs {
		if pr.GHState != store.GHOpen || pr.IsDraft || !self(store.Deref(pr.AuthorLogin)) {
			continue
		}
		repo, ok := repos[pr.RepoID]
		if !ok {
			if repo, err = st.RepoByID(ctx, pr.RepoID); err != nil {
				return nil, fmt.Errorf("magnum's registry: %w", err)
			}
			repos[pr.RepoID] = repo
		}
		v := m.stateOf(PRRef{Repo: repo.FullName(), Number: pr.Number}, pid)
		if !v.Watched {
			continue
		}
		if err := m.fillPR(ctx, st, &v, repo, pr, pass); err != nil {
			return nil, fmt.Errorf("magnum's registry: %s#%d: %w", v.Ref.Repo, pr.Number, err)
		}
		out = append(out, v)
	}
	views := make([]*PRState, len(out))
	for i := range out {
		views[i] = &out[i]
	}
	m.fillFactoryFixes(ctx, st, views)
	return out, nil
}

// stagingShown is PR pr's staging record in st (engine.KVPRStaging) as
// engine.StagingShown shows it on envs at pass's tick: one read of st, no
// git. A record that cannot be read is none, every env unknown, as on the
// board: it hides no PR, and unknown asks no deploy.
func stagingShown(ctx context.Context, st *store.Store, envs []staging.Env, pr store.PR, pass *magnumPass) []engine.StagingEnv {
	s, found, err := st.GetKV(ctx, engine.KVPRStaging(pr.ID))
	var rec engine.StagingRecord
	if found = found && err == nil; found {
		rec, found = engine.ParseStagingRecord(s)
	}
	return engine.StagingShown(rec, found, envs, pr.HeadSHA, pass.last, pass.now)
}

// headPaths are the paths magnum's poller listed at PR pr's head in st
// (pr_files); nil without a list of that head, and when the list cannot be
// read: it hides no PR, and no path asks no deploy.
func headPaths(ctx context.Context, st *store.Store, pr store.PR) []string {
	files, ok, err := st.PRFilesOf(ctx, pr.ID)
	if err != nil || !ok || files.HeadSHA != pr.HeadSHA {
		return nil
	}
	return files.Paths
}

// stateOf is what the config and magnum's daemon (pid, 0 for none) say of
// r before its registry is read: not found yet, whether a watch covers it,
// its autofix mode and whether that is "open".
func (m *magnumRegistry) stateOf(r PRRef, pid int) PRState {
	v := PRState{Ref: r, DaemonUp: pid > 0}
	if m.cfg != nil {
		if w := m.cfg.WatchFor(r.Repo); w != nil {
			v.Watched, v.Autofix = true, m.cfg.AutofixFor(w)
			v.OpenWatch = v.Autofix == config.AutofixOpen
		}
	}
	return v
}

// magnumPass is what one opening of magnum's registry reads once for all
// its PRs: what a verdict's staleness reads (OpenVerdict.Stale: magnum's
// last tick, zero with its daemon down, as no daemon decides anything now;
// its poll interval; and now), the build magnum's daemon runs when its
// binary on disk is newer (PRState.OldBuild), and each repository's
// required checks as the PRs' CI reads them (requiredOf), by repository.
type magnumPass struct {
	last, now time.Time
	poll      time.Duration
	required  map[string]store.RequiredChecks
	oldBuild  *engine.Build
	// lookAt is the factory's last look (look.json) and lookPoll its poll:
	// the staleness of its verdicts of the PRs it fixes (fillOpen).
	lookAt   time.Time
	lookPoll time.Duration
}

// passOf reads magnum's last tick and its daemon's build from st, for its
// daemon of pid (0: none).
func (m *magnumRegistry) passOf(ctx context.Context, st *store.Store, pid int) (*magnumPass, error) {
	t := &magnumPass{now: m.now(), required: map[string]store.RequiredChecks{}}
	t.lookAt, t.lookPoll = LastLook(m.l, m.cfg)
	if s, ok, err := st.GetKV(ctx, store.KVDaemonLastTick); err != nil {
		return t, fmt.Errorf("magnum's registry: %w", err)
	} else if ok && pid > 0 {
		t.last, _ = store.ParseTime(s)
	}
	if m.cfg != nil {
		t.poll = m.cfg.Daemon.PollInterval.Duration
	}
	if b, ok := engine.ReadDaemonBuild(ctx, st); ok && pid > 0 && engine.SkewNote(b, "", engine.FileModTime) != "" {
		t.oldBuild = &b
	}
	return t, nil
}

// requiredOf is repository full's required checks ([[repo]]
// required_checks, else GitHub's as magnum's poller last read them), read
// once per pass.
func (m *magnumRegistry) requiredOf(ctx context.Context, st *store.Store, pass *magnumPass, full string) (store.RequiredChecks, error) {
	key := strings.ToLower(full)
	if req, ok := pass.required[key]; ok {
		return req, nil
	}
	var configured []string
	if m.cfg != nil {
		configured = m.cfg.RequiredChecks(full)
	}
	req, err := st.RequiredChecks(ctx, full, configured)
	if err != nil {
		return req, err
	}
	pass.required[key] = req
	return req, nil
}

// deployRecordsKey is the context key of deployRecords.
type deployRecordsKey struct{}

// deployRecords are magnum's staging deploy records (engine.KVStagingDeploys)
// as one frame of the screen reads them, once: the screen asks for them on
// the context of its reads of magnum's registry (withDeployRecords), and
// the tasks' PRs (PRStates) and yours (OwnPRs) share the one read. A read
// of the registry without them on its context, as the daemon's tick makes
// (followPRs, the status files), reads none and says no deploy runs.
type deployRecords struct {
	mu     sync.Mutex
	read   bool
	values map[string]string
}

// withDeployRecords is ctx with the request for the deploy records, for one
// frame's reads.
func withDeployRecords(ctx context.Context) context.Context {
	return context.WithValue(ctx, deployRecordsKey{}, &deployRecords{})
}

// of is every staging deploy's record, read from st on the first call. A
// read that fails is no record, for the rest of the frame too.
func (d *deployRecords) of(ctx context.Context, st *store.Store) map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.read {
		d.values, _ = st.KVValues(ctx, engine.KVStagingDeploys)
		d.read = true
	}
	return d.values
}

// deployingEnvs are the envs where a staging deploy of PR pr (of
// repository full) at its head is live, queued or running, as the board
// reads them (deployingEnvs in the CLI's board): from every deploy's
// record, read once per frame, and only when the screen asked for them
// (deployRecords). A deploy that stopped for you is not live (E resumes
// it), nor is one that ended or one of an older head. A read that fails is
// no record: the line stays, E refuses a deploy that runs.
func (m *magnumRegistry) deployingEnvs(ctx context.Context, st *store.Store, full string, pr store.PR) []string {
	d, _ := ctx.Value(deployRecordsKey{}).(*deployRecords)
	if d == nil || pr.HeadSHA == "" {
		return nil
	}
	var out []string
	for _, r := range engine.StagingDeploysOf(d.of(ctx, st), full, pr.Number) {
		if r.Live() && r.Head == pr.HeadSHA && !slices.Contains(out, r.Env) {
			out = append(out, r.Env)
		}
	}
	return out
}

// readPR fills v from st: magnum's row of v.Ref and its kv rows; a
// repository or a PR st does not have leaves v not found.
func (m *magnumRegistry) readPR(ctx context.Context, st *store.Store, v *PRState, pass *magnumPass) error {
	repo, err := st.RepoByFullName(ctx, v.Ref.Repo)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	pr, err := st.PRByRepoNumber(ctx, repo.ID, v.Ref.Number)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	return m.fillPR(ctx, st, v, repo, pr, pass)
}

// fillPR fills v with magnum's row pr of repo, its kv rows and its last
// posted review in st.
func (m *magnumRegistry) fillPR(ctx context.Context, st *store.Store, v *PRState, repo store.Repo, pr store.PR, pass *magnumPass) error {
	v.Found, v.ID, v.Title, v.URL = true, pr.ID, store.Deref(pr.Title), pr.URL
	v.GHState, v.MergedAt, v.ClosedAt, v.Draft, v.Muted, v.Forced = pr.GHState, pr.MergedAt, pr.ClosedAt, pr.IsDraft, pr.Muted, pr.Forced
	v.Head, v.ReviewedSHA, v.State, v.AuthorLogin = pr.HeadSHA, store.Deref(pr.ReviewedSHA), pr.State, github.Account(store.Deref(pr.AuthorLogin), store.Deref(pr.AuthorType))
	v.SkipReason, v.UpdatedAt = store.Deref(pr.SkipReason), pr.UpdatedAt
	v.Approved = pr.ReviewGate != nil && pr.ReviewGate.Decision == "APPROVED"
	v.HeadRef, v.BaseRef, v.HeadChangedAt, v.CreatedAt = store.Deref(pr.HeadRef), store.Deref(pr.BaseRef), pr.HeadChangedAt, pr.CreatedAt
	v.ActivityAt, v.Gate, v.Asked, v.LastTick, v.OldBuild = store.Deref(pr.Activity()), pr.ReviewGate, asked(pr), pass.last, pass.oldBuild
	if pr.ReviewedSHA != nil && *pr.ReviewedSHA == pr.HeadSHA {
		v.ReviewEvent = store.Deref(pr.LastReviewEvent)
	}
	req, err := m.requiredOf(ctx, st, pass, repo.FullName())
	if err != nil {
		return err
	}
	var ignore []string
	if m.cfg != nil {
		ignore = m.cfg.IgnoreChecks(repo.FullName())
	}
	outside, err := st.HeadChecksOf(ctx, pr.ID) // the required checks magnum read at the head outside the rollup
	if err != nil {
		return err
	}
	if err := fillMerge(ctx, st, m.cfg, v, repo, pr, pass.now); err != nil {
		return err
	}
	judged := v.judgeMerge(pass.now) // the card's block line says the judge's words where magnum's own facts explain nothing
	ci := store.WithHeadChecks(pr.CI, pr.HeadSHA, outside)
	v.CI = prview.CI(store.SeenCI(ci, pr.HeadSHA, ignore), pr.HeadSHA, req, prview.Merge{Draft: pr.IsDraft, Decision: v.decision(), Judged: &judged})
	sums, err := st.LastReviewSummaries(ctx, []int64{pr.ID})
	if err != nil {
		return err
	}
	if s, ok := sums[pr.ID]; ok {
		v.Review, v.Findings = &s, prview.Findings(s, prview.Held(ctx, st, pr.ID, s))
	}
	kv := func(key string) (string, error) {
		s, _, err := st.GetKV(ctx, key)
		return s, err
	}
	raw, owned, err := st.GetKV(ctx, fixwork.KVPRFixOwner(pr.ID))
	if err != nil {
		return err
	}
	v.owned = fixwork.FactoryFixes(raw, owned) // the factory's loop is read for all such PRs at once: fillFactoryFixes
	if raw, flagged, err := st.GetKV(ctx, store.KVPRCodexFlag(pr.ID)); err != nil {
		return err
	} else if flagged { // codex_off.go: a record that does not parse is a flag still
		f := engine.ParseCodexFlag(raw)
		v.CodexFlag = f.JudgeNote(m.cfg)
		if held, ok := f.Held(m.cfg); ok {
			v.CodexFlag = held.Short()
		}
	}
	if err := m.fillOpen(ctx, st, v, repo, pr, pass); err != nil {
		return err
	}
	if err := m.fillMagnumFix(ctx, st, v, pr); err != nil {
		return err
	}
	if err := m.openFacts(ctx, st, v, repo.FullName()); err != nil {
		return err
	}
	v.Replies = pr.PendingReplies()
	v.NeverDeploys = engine.StagingNeverDeploys(pr)
	if envs := engine.StagingEnvs(m.cfg, v.Ref.Repo); len(envs) > 0 { // the deploy before the merge reads them (PRState.Files, DeployingHead)
		v.Files = headPaths(ctx, st, pr)
		v.Stagings = stagingShown(ctx, st, envs, pr, pass)
		// no live record is believed while magnum's daemon is down: the one that
		// was running when it died stays so for a day, and E would only say it is
		// down; magnum's own deploy's mark is shown only while its daemon ticks
		if v.DaemonUp {
			v.DeployingEnvs = m.deployingEnvs(ctx, st, v.Ref.Repo, pr)
		}
		v.DeployingHead = v.DaemonUp && (engine.StagingAutoDeploying(v.Stagings) || len(v.DeployingEnvs) > 0)
		v.AutoLeft = engine.StagingAutoLeftWords(v.Stagings, v.DeployingEnvs...) // an env with a live deploy of the head is on its way, not left
	}
	s, err := kv(engine.KVPRStalemate(pr.ID))
	if err != nil {
		return err
	}
	var flag engine.Stalemate
	flag, v.Stalemate = engine.ParseStalemate(s)
	v.StalemateSince = flag.Since
	if pr.State == store.PRNeedsAttention {
		if v.Attention, err = kv(engine.KVPRAttention(pr.ID)); err != nil {
			return err
		}
		if v.AttentionSince, err = st.AttentionRaisedAt(ctx, pr.ID); err != nil {
			return err
		}
		ref := fmt.Sprintf("%s#%d", repo.Name, pr.Number)
		v.lastError = store.Deref(pr.LastError)
		why := attention.Explain(v.Attention, v.lastError, ref)
		v.AttentionMsg = why.Summary
		if v.owned { // the factory's raise, its fixer's report and its held merge: fillFactoryFixes
			return nil
		}
		if why.Kind == attention.KindFix {
			m.fillFixer(ctx, st, v, v.lastError, nil)
			dateCalls(v.Calls, magnumCallTimes(ctx, st, pr.ID))
			m.fillLookCalls(ctx, st, v, magnumLookCalls(ctx, st, pr, v.Attention)) // screen_calls.go: the look's raise and its calls
		}
		if held := m.heldMergeDiff(ctx, st, repo, pr); held != "" { // e opens it first while the merge is held
			v.HeldMerge, v.FixReport, v.FixNeeds, v.Calls = held, held, nil, nil
		}
	}
	return nil
}

// fillMerge fills v with the facts of pr's merge (engine.ReadMergeFacts,
// under cfg) and, while the merge judge at now says it waits on a new
// approval, the heads its branch moved to (engine.HeadPushes): that wait's
// onset, read for no other PR.
func fillMerge(ctx context.Context, st *store.Store, cfg *config.Config, v *PRState, repo store.Repo, pr store.PR, now time.Time) error {
	var err error
	if v.Merge, err = engine.ReadMergeFacts(ctx, st, cfg, repo.FullName(), pr); err != nil {
		return err
	}
	if v.judgeMerge(now).Class == waits.NewApproval {
		v.Pushes, err = engine.HeadPushes(ctx, st, repo, pr.Number)
	}
	return err
}

// fillFixer fills v (magnum's row of id v.ID in st) with what the fix
// attention msg names of its fixer (fixerReport): its report, the entries
// it left you, its decision calls and its other items, with carried, the
// calls and items a factory's loop carries from its earlier cycles (nil
// for magnum's), each call with its title (callTitles).
func (m *magnumRegistry) fillFixer(ctx context.Context, st *store.Store, v *PRState, msg string, carried []fixwork.FixCarry) {
	v.FixReport, v.FixNeeds, v.Calls = m.fixerReport(msg, v.URL, carried)
	callTitles(ctx, st, v.ID, v.Calls)
}

// fillMagnumFix fills v's fix loop of pr from magnum's rows in st: the loop
// that runs (engine.KVPRFix), your opt-out (KVPRFixOff) and the fix magnum
// holds (KVPRFixHeld). A PR the factory fixes (v.owned) reads none of them:
// they are from before its flip, and the factory's own stand in their place
// (fillFactoryFixes).
func (m *magnumRegistry) fillMagnumFix(ctx context.Context, st *store.Store, v *PRState, pr store.PR) error {
	if v.owned {
		return nil
	}
	s, _, err := st.GetKV(ctx, engine.KVPRFix(pr.ID))
	if err != nil {
		return err
	}
	v.Fix, v.Fixing = engine.ParseFixState(s)
	off, found, err := st.GetKV(ctx, engine.KVPRFixOff(pr.ID))
	if err != nil {
		return err
	}
	if v.FixOff = found; found {
		if o, ok := fixwork.ParseFixOff(off); ok {
			v.OffBy = &o
		}
	}
	switch raw, held, err := st.GetKV(ctx, engine.KVPRFixHeld(pr.ID)); {
	case err != nil:
		return err
	case held && engine.HeldFixTakes(raw, pr.Muted || v.FixOff):
		v.FixHeld = engine.HeldFixStarts(raw)
	}
	return nil
}

// factoryLoopsKey is the context key of a frame's read of the factory's fix
// loops (withFactoryLoops).
type factoryLoopsKey struct{}

// frameLoops is the factory's fix loops as one frame of the screen reads
// them, once (ReadEveryFixLoop), for its two reads of magnum's registry
// (PRStates of its tasks' PRs, then OwnPRs), as deployRecords is.
type frameLoops struct {
	mu    sync.Mutex
	read  bool
	loops *factoryread.FixLoops
	err   error
}

// withFactoryLoops is ctx with a frame's read of the factory's fix loops.
func withFactoryLoops(ctx context.Context) context.Context {
	return context.WithValue(ctx, factoryLoopsKey{}, &frameLoops{})
}

// loopsOf reads the factory's fix loops of prs: in a frame of the screen
// (withFactoryLoops), every row once for the frame, its folders read only
// for the loops asked for; else the rows of prs alone. Either way one
// opening of the factory's registry, never one per PR.
func (m *magnumRegistry) loopsOf(ctx context.Context, prs []factoryread.PR) (*factoryread.FixLoops, error) {
	readLoops, readEvery := m.readLoops, m.readEveryLoop
	if readLoops == nil || readEvery == nil { // a magnumRegistry built without NewMagnum
		readLoops, readEvery = factoryread.ReadFixLoops, factoryread.ReadEveryFixLoop
	}
	f, _ := ctx.Value(factoryLoopsKey{}).(*frameLoops)
	if f == nil {
		return readLoops(ctx, m.l, prs)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.read {
		f.loops, f.err = readEvery(ctx, m.l)
		f.read = true
	}
	return f.loops, f.err
}

// fillFactoryFixes fills each of views that the factory fixes (owned) with
// its fix loop as the factory keeps it, in one read of its registry
// (loopsOf): its loop it runs (Fixing, and Fix as magnum's row would have
// it, with the factory's own phase and its fixer role:
// factoryread.FixLoop.State), your opt-out of its fixes (FixOff), when the
// fix it holds in line starts (FixHeld: factoryread.FixLoop.Starts), and
// the merge it holds for your y (HeldMerge, which e opens first while the
// PR needs you for it: FixReport, with no items), the backoff after its
// failed starts and your stop's hold while fix is on (StartFail, StopHold),
// as the factory's verdict
// is read in fillOpen. A registry that cannot be read says so on each such
// view (FixUnread: factoryread.Unreadable), and what of a loop's record does
// not read on its own; magnum's rows of such a PR fill nothing
// (fillMagnumFix). What the PR's fix attention names of its fixer (its
// report, entries and calls) is read from the factory's raise
// (fillOwnedFixer), through st, magnum's registry the views were read from.
// The attention its loop kept itself, which magnum's row does not hold, is
// KeptAttention, for the screens' d.
func (m *magnumRegistry) fillFactoryFixes(ctx context.Context, st *store.Store, views []*PRState) {
	var prs []factoryread.PR
	for _, v := range views {
		if v.owned {
			prs = append(prs, factoryread.PR{Repo: v.Ref.Repo, Number: v.Ref.Number})
		}
	}
	if len(prs) == 0 {
		return
	}
	loops, err := m.loopsOf(ctx, prs)
	for _, v := range views {
		if !v.owned {
			continue
		}
		if err != nil {
			v.FixUnread = factoryread.Unreadable(err)
			m.fillOwnedFixer(ctx, st, v, factoryread.FixLoop{})
			continue
		}
		loop, _ := loops.Of(v.Ref.Repo, v.Ref.Number)
		v.FixUnread, v.FixOff, v.FixHeld, v.Defaults = loop.Unread, loop.Off != nil, loop.Takes(), loop.Defaults
		v.OffBy = loop.Off
		v.LocalDefaults = loop.LocalDefaults
		if loop.Off == nil { // fix_start_trouble.go: failed starts whose run may wait on you
			v.StartFail, v.StopHold = loop.Look.StartFail, loop.Look.Stopped
		}
		if v.State != store.PRNeedsAttention { // magnum's row holds none: the screens' d lifts the one the factory kept
			v.KeptAttention = loop.KeptAttention()
		}
		if v.CodexFlag == "" && loop.CodexMark != nil { // codex_off.go: the factory's own mark, until magnum's flag reads back
			o := prOff{ref: v.Ref, mark: loop.CodexMark}
			v.CodexFlag = o.rowWords(m.cfg)
		}
		if loop.Running() {
			v.Fix, v.Fixing, v.fixLeased = loop.State(m.fixerRole(v.Ref.Repo)), true, loop.LeaseUntil.After(time.Now())
		}
		m.fillOwnedFixer(ctx, st, v, loop)
		if loop.HeldDiff != "" && v.State == store.PRNeedsAttention {
			v.HeldMerge, v.FixReport, v.FixNeeds, v.Calls = loop.HeldDiff, loop.HeldDiff, nil, nil
		}
	}
}

// fillOwnedFixer fills v, a PR the factory fixes that needs your attention
// for a fix job, with its fixer's report, entries and calls (fillFixer)
// from the attention the factory's loop raised (loop.Attention's Why, which
// is not clipped) while that is the attention on magnum's row: not lifted,
// not refused by magnum, and the message magnum stores for it
// (fixwork.AttentionMessage: one line clipped to 500 runes, which loses a
// second call and the report of a longer raise) is the row's last_error,
// as `magnum fix --done` tells the factory's raise (cli's factoryRaised);
// else from the row's last_error, as for magnum's own PRs. While the look's
// raise of other items holds the row beside the calls of the loop held for
// you (fix_open_needs.go: the raise names them after its items, in the line
// magnum clips), the calls come from the loop's raise too, whole, and the
// row's words stay the look's. The calls the
// loop carries from its earlier cycles (loop.Carried) give a call the
// fixer's words its last report does not have. The calls are dated by that
// raise (loop.Attention.At), the factory's record of when its fixer left
// them; calls read from the row's last_error have no date of the factory's,
// and magnum's record of its calls (pr.<id>.fix_calls) is from before the
// flip, so they have none. A row that holds no attention gets what the
// loop held for you left you from its own record (fillLoopNeeds).
func (m *magnumRegistry) fillOwnedFixer(ctx context.Context, st *store.Store, v *PRState, loop factoryread.FixLoop) {
	if v.State != store.PRNeedsAttention || v.lastError == "" {
		m.fillLoopNeeds(ctx, st, v, loop)
		return
	}
	msg, at, row := v.lastError, time.Time{}, store.PR{State: v.State, LastError: &v.lastError}
	a := loop.Attention
	stands := a != nil && a.Lifted.IsZero() && a.Refused == ""
	switch {
	case stands && fixwork.AttentionMessage(a.Why) == msg:
		msg, at = a.Why, a.At
	case stands && loop.Phase == registry.PRWorkHeld && loop.Ended == a.Cause && loop.Look.RaisedHere(row, v.Attention) &&
		len(attention.Explain(attention.KindFix, a.Why, "").NeedsYou) > 0:
		// fix_open_needs.go: the look's raise holds the row beside the calls of the loop held for you, which it names
		// after its items, clipped; the card is those calls, read whole from the loop's record
		msg, at, v.heldBeside = a.Why, a.At, true
	}
	if attention.Explain(v.Attention, msg, "").Kind == attention.KindFix {
		m.fillFixer(ctx, st, v, msg, loop.Carried)
		for i := range v.Calls {
			v.Calls[i].At = at
		}
		// screen_calls.go: the factory's look's raise and its calls (factoryread's FixLoop.Look)
		m.fillLookCalls(ctx, st, v, loop.Look.RaisedCalls(row, v.Attention))
	}
}

// fillLoopNeeds fills v, a PR the factory fixes whose magnum row holds no
// attention, with what the factory's loop held for you left you (fillFixer
// from its raise, loop.Attention's Why, whole, with the items it carries:
// loop.Carried), dated by that raise, and sets loopNeeds: the loop ended
// needing you (needs_you), is held, its attention is not lifted, and magnum
// has not answered its raise (one in flight, or the attention the factory
// keeps itself: Kept) or refused it only while its row was not reviewed
// (fixwork.RaiseWaitsReviewed: the factory asks again once it is), so the
// board shows nothing of it yet. The gate's safety stays: the loop's head
// must be the PR's head (a push since makes what it left another head's),
// and a raise magnum refused for any other reason, or took (its row then
// moved on), shows nothing. Without an entry or a call left, v is as it
// was.
func (m *magnumRegistry) fillLoopNeeds(ctx context.Context, st *store.Store, v *PRState, loop factoryread.FixLoop) {
	a := loop.Attention
	switch {
	case a == nil, !a.Lifted.IsZero(), loop.Phase != registry.PRWorkHeld, a.Cause != causeNeedsYou, loop.Ended != a.Cause:
		return
	case !a.Answered.IsZero() && !fixwork.RaiseWaitsReviewed(a.Refused):
		return
	case loop.Head == "" || loop.Head != v.Head, !attention.FixAsks(a.Why):
		return
	}
	m.fillFixer(ctx, st, v, a.Why, loop.Carried)
	if v.FixReport == "" || len(v.FixNeeds) == 0 && len(v.Calls) == 0 {
		v.FixReport, v.FixNeeds, v.Calls = "", nil, nil
		return
	}
	for i := range v.Calls {
		v.Calls[i].At = a.At
	}
	v.loopNeeds, v.loopNeedsAt = true, a.At
}

// fixerRole is the name of the factory's fixer of repo's PRs
// (config.FactoryFixerFor); "" when the config names none.
func (m *magnumRegistry) fixerRole(repo string) string {
	if m.cfg == nil {
		return ""
	}
	r, _ := m.cfg.FactoryFixerFor(m.cfg.WatchFor(repo))
	return r.Name
}

// fillOpen fills v's verdict of pr (of repo): the factory's (open.json in
// the PR work's folder, fix_open.go) when the factory fixes pr (v.owned, its
// owner row in st), stale by the factory's own last look (look.json) under
// its own poll; magnum's (engine.KVPROpen), stale by magnum's last tick, for
// every other PR. An owner row that does not parse reads as magnum's: the
// screen is a reader, and fails open.
func (m *magnumRegistry) fillOpen(ctx context.Context, st *store.Store, v *PRState, repo store.Repo, pr store.PR, pass *magnumPass) error {
	if v.owned {
		v.Open, v.HasOpen = readOpenFile(filepath.Join(m.l.FactoryPRWork(repo.FullName(), pr.Number), fixOpenFile))
		if v.HasOpen {
			v.Stale = v.Open.Stale(pr.HeadSHA, pr.UpdatedAt, pass.lookAt, pass.now, pass.lookPoll)
		}
		return nil
	}
	s, _, err := st.GetKV(ctx, engine.KVPROpen(pr.ID))
	if err != nil {
		return err
	}
	if v.Open, v.HasOpen = engine.ParseOpenVerdict(s); v.HasOpen {
		v.Stale = v.Open.Stale(pr.HeadSHA, pr.UpdatedAt, pass.last, pass.now, pass.poll)
	}
	return nil
}

// readLook is when the factory daemon's look of layout l last ran
// (look.json); zero for none, or one that does not read.
func readLook(l paths.Layout) time.Time {
	b, err := os.ReadFile(l.FactoryLook())
	if err != nil {
		return time.Time{}
	}
	var rec lookRecord
	if json.Unmarshal(b, &rec) != nil {
		return time.Time{}
	}
	return rec.At
}

// LastLook is when the factory daemon's look at the PRs it fixes last ran
// in layout l (look.json; zero for none, or one that does not read) and
// the factory's poll under cfg ([factory] poll): the clock a reader takes
// the factory's verdicts' staleness by (fixwork.OpenVerdict.Stale), as
// fillOpen does, and the factory's records of its PRs' fixers with them.
func LastLook(l paths.Layout, cfg *config.Config) (at time.Time, poll time.Duration) {
	return readLook(l), pollOf(cfg)
}

// heldMergeDiff is the held-merge.diff of the merge of the parent magnum
// holds for your y on pr of repo (engine.KVPRHeldMerge), in magnum's
// report directory of the PR (never a path the row names), when a regular
// file is there, looked at through an os.Root of magnum's reviews
// directory so that no link leads out of it; "" for none.
func (m *magnumRegistry) heldMergeDiff(ctx context.Context, st *store.Store, repo store.Repo, pr store.PR) string {
	raw, ok, err := st.GetKV(ctx, engine.KVPRHeldMerge(pr.ID))
	if err != nil || !ok {
		return ""
	}
	if _, ok := engine.ParseHeldMerge(raw); !ok {
		return ""
	}
	path := filepath.Join(m.l.PRReviews(repo.Owner, repo.Name, pr.Number), engine.HeldMergeFile)
	rel, err := filepath.Rel(m.l.Reviews(), path)
	if err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	root, err := os.OpenRoot(m.l.Reviews())
	if err != nil {
		return ""
	}
	defer root.Close()
	if fi, err := root.Lstat(rel); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	return path
}

// openFacts fills what magnum's open of PR v (of repository full) does,
// from its sessions in st: whether it restores the PR (OpenRestores) and how
// long a restore holds it. The open of a PR the factory fixes shows the
// factory's fixer and restores nothing (cli/open_factory.go).
func (m *magnumRegistry) openFacts(ctx context.Context, st *store.Store, v *PRState, full string) error {
	if v.owned {
		return nil
	}
	ss, err := st.SessionsByPR(ctx, v.ID)
	if err != nil {
		return err
	}
	var fix *engine.FixState
	if v.Fixing {
		fix = &v.Fix
	}
	// The PR's Codex flag: an open of a flagged PR opens the fallback judge
	// in the judge's place, as the daemon's does (engine.OpenRoles).
	var flag *engine.CodexFlag
	if raw, ok, err := st.GetKV(ctx, store.KVPRCodexFlag(v.ID)); err != nil {
		return err
	} else if ok {
		f := engine.ParseCodexFlag(raw)
		flag = &f
	}
	asked, opened := engine.OpenRoles(m.cfg, full, fix, flag, ss)
	v.OpenRestores = engine.OpenWouldRestoreAs(ss, asked, opened, engine.OpenRestorableFor(m.cfg, full, flag))
	if m.cfg != nil {
		v.OpenHold = m.cfg.Daemon.OpenHold.Duration
	}
	return nil
}

// asked are the reviewers pr asks for a review who have not given it
// (store.PR.RequestedReviewers), each with its newest request in the PR's
// timeline (zero when the timeline does not name it).
func asked(pr store.PR) []ReviewAsk {
	var out []ReviewAsk
	for _, who := range pr.RequestedReviewers {
		a := ReviewAsk{Who: who}
		for _, r := range pr.ReviewRequests {
			if strings.EqualFold(r.To, who) && r.At.After(a.At) {
				a.At = r.At
			}
		}
		out = append(out, a)
	}
	return out
}

// fixReportMax bounds the read of a fixer's report: a report is a few
// lines, and a file past this is cut, so it does not parse.
const fixReportMax = 1 << 20

// fixNeedMax bounds an entry of a fixer's Needs you as the screen keeps it
// (runes): a row draws its start, the card a line.
const fixNeedMax = 300

// fixCallMax bounds the fixer's words of a call as its call card keeps them
// (runes, FixerCall.Words): the card wraps them as the call's context.
const fixCallMax = 1200

// fixerReport reads the fixer's report that msg, a fix job's message (a
// PR's last_error, or the factory's raise of it), names
// (attention.FixReport): its path, when it lies under magnum's reviews
// directory and reads there (through an os.Root of that directory, so no
// link leads out of it; "" otherwise), and, when the message asks for what
// the fixer left (attention.FixAsks: not a cap's or a failed run's), the
// entries of its "## Needs you" (engine.ParseFixReport, none for a report
// that does not parse) that the message still asks for
// (engine.FixNeedsAsked: not one whose thread was resolved or answered
// before magnum wrote it; none when a count does not say which), with the
// entries carried, the calls and items a factory's loop carries from its
// earlier cycles, holds (fixwork.LoopEntries: each once, the newest
// cycle's, as the loop's end names them), each with its control
// characters as spaces, clipped and with token-shaped text masked; the
// message's decision calls with the fixer's words of each and its details,
// then each other entry as an item (fixerCalls), each with the report that
// holds it. The path is the report of the newest cycle that holds an entry
// kept, when it lies under magnum's reviews directory (e opens the report
// that names what the row shows: an earlier cycle's when the last one left
// none), else msg's. prURL is the PR's page, the items' links start from
// it. The entries are the fixer's own words about the PR: the screen only
// draws them, never as instructions, and nothing writes them to a log, an
// event or a message.
func (m *magnumRegistry) fixerReport(msg, prURL string, carried []fixwork.FixCarry) (path string, needs []string, calls []FixerCall) {
	path = attention.FixReport(msg)
	b, ok := m.readReview(path)
	if !ok {
		return "", nil, nil
	}
	if !attention.FixAsks(msg) {
		return path, nil, nil
	}
	var last []string
	var details map[string]fixwork.CallDetail
	run, _ := agents.ReportRun(b)
	if rep, err := engine.ParseFixReport(string(b), run); err == nil {
		last, details = rep.NeedsYou, rep.Details
	}
	kept := askedEntries(msg, fixwork.LoopEntries(carried, last, path, details))
	for i, e := range kept {
		if e.Report != path && !m.isReview(e.Report) { // e opens only a report under magnum's reviews directory
			kept[i].Report = path
		}
		needs = append(needs, textx.Clip(execx.Redact(fixerText(e.Entry)), fixNeedMax))
	}
	newest := path
	if len(kept) > 0 {
		newest = kept[len(kept)-1].Report
	}
	calls = fixerCalls(msg, prURL, kept, carried)
	for i, c := range calls {
		if c.Report != "" && c.Report != path && !m.isReview(c.Report) { // a carried call's report found by its thread alone
			calls[i].Report = ""
		}
	}
	return newest, needs, calls
}

// askedEntries are the entries of entries (a loop's, fixwork.LoopEntries)
// that msg still asks for (engine.FixNeedsAsked), in their order.
func askedEntries(msg string, entries []fixwork.LoopEntry) []fixwork.LoopEntry {
	texts := make([]string, len(entries))
	for i, e := range entries {
		texts[i] = e.Entry
	}
	asked := engine.FixNeedsAsked(msg, texts)
	var kept []fixwork.LoopEntry
	for _, e := range entries {
		if len(kept) < len(asked) && asked[len(kept)] == e.Entry {
			kept = append(kept, e)
		}
	}
	return kept
}

// readReview reads the file at path when it lies under magnum's reviews
// directory, through an os.Root of that directory (so no link leads out of
// it), at most fixReportMax bytes; false otherwise.
func (m *magnumRegistry) readReview(path string) ([]byte, bool) {
	rel, err := filepath.Rel(m.l.Reviews(), path)
	if path == "" || err != nil || !filepath.IsLocal(rel) {
		return nil, false
	}
	root, err := os.OpenRoot(m.l.Reviews())
	if err != nil {
		return nil, false
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, fixReportMax))
	return b, err == nil
}

// isReview reports whether path is a regular file under magnum's reviews
// directory, seen through an os.Root of it.
func (m *magnumRegistry) isReview(path string) bool {
	rel, err := filepath.Rel(m.l.Reviews(), path)
	if path == "" || err != nil || !filepath.IsLocal(rel) {
		return false
	}
	root, err := os.OpenRoot(m.l.Reviews())
	if err != nil {
		return false
	}
	defer root.Close()
	fi, err := root.Stat(rel)
	return err == nil && fi.Mode().IsRegular()
}

// fixerText is s, the fixer's words, with each control character a space,
// so no escape sequence it copied from the PR's text reaches the screen
// (whose own cleaning is the last line of defence, not the first).
func fixerText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// FixLoops counts the fix loops started on a PR: by hand (`magnum fix`, f
// on the board) and by autofix; and the fixers' pushes on it and the
// commits they pushed: magnum's, and for a PR the factory fixes magnum's
// before its flip and the factory's from it (FixLoopsOf).
type FixLoops struct {
	ByHand, ByAutofix int
	Pushes, Commits   int
}

// fixStartKind is the event magnum writes as a fix loop's cycle starts,
// fixPushedKind the one as its fixer's push lands.
const (
	fixStartKind  = "fix.start"
	fixPushedKind = "fix.pushed"
)

// FixLoopsOf counts, per PR of refs, the fix loops magnum's registry in
// layout l recorded: its fix.start events of cycle 1 (a later cycle is the
// same loop), by who started each (engine.AutofixBy, or by hand), and its
// fix.pushed events with the commits each names (one that names none is
// one commit: a push carries at least one), over the whole history the
// registry keeps ([daemon] keep_events). The records split at the flip
// (magnumFixSince): for a PR whose owner row names the factory (or the way
// back), magnum's events before its flip, and the factory's own counts from
// it (its loop record's Counts, factoryLoopAt), so a loop counts once, on
// its side; a PR with no owner row (magnum's, a PR the way back returned
// included) counts magnum's whole. A PR it has no event of counts zero. It
// reads and never writes or migrates the registry, as PRStates; no
// registry counts nothing and creates none.
func FixLoopsOf(ctx context.Context, l paths.Layout, refs []PRRef) (map[PRRef]FixLoops, error) {
	out := make(map[PRRef]FixLoops, len(refs))
	st, err := (&magnumRegistry{l: l}).open()
	if st == nil || err != nil {
		return out, err
	}
	defer st.Close()
	for _, r := range refs {
		repo, err := st.RepoByFullName(ctx, r.Repo)
		if errors.Is(err, store.ErrNotFound) {
			out[r] = FixLoops{}
			continue
		} else if err != nil {
			return nil, fmt.Errorf("magnum's registry: %w", err)
		}
		since, owned, err := magnumFixSince(ctx, st, repo, r)
		if err != nil {
			return nil, err
		}
		evs, err := st.EventsBySubject(ctx, engine.PRSubject(repo, r.Number), 0) // the whole history: a busy PR has hundreds
		if err != nil {
			return nil, fmt.Errorf("magnum's registry: %w", err)
		}
		var c FixLoops
		if owned {
			fl, _, err := factoryLoopAt(l, r)
			if err != nil {
				return nil, fmt.Errorf("the factory's fix record: %w", err)
			}
			c = FixLoops{ByHand: fl.Counts.ByHand, ByAutofix: fl.Counts.ByAutofix, Pushes: fl.Counts.Pushes, Commits: fl.Counts.Commits}
		}
		for _, ev := range evs {
			if owned && !ev.At.Before(since) { // from the flip on, the factory's record counts
				continue
			}
			var d struct {
				Cycle   int    `json:"cycle"`
				By      string `json:"by"`
				Commits int    `json:"commits"`
			}
			if ev.Kind == fixPushedKind {
				_ = json.Unmarshal(ev.Data, &d) // a push that names no count is one commit
				c.Pushes++
				c.Commits += max(d.Commits, 1)
				continue
			}
			if ev.Kind != fixStartKind || json.Unmarshal(ev.Data, &d) != nil || d.Cycle != 1 {
				continue
			}
			if d.By == engine.AutofixBy {
				c.ByAutofix++
			} else {
				c.ByHand++
			}
		}
		out[r] = c
	}
	return out, nil
}

// FixRecord is what was recorded of the fix loops on a PR
// (Magnum.FixRecords), from magnum's fix events over the history it keeps
// ([daemon] keep_events): the loops started (a fix.start of cycle 1), the
// cycle of the newest fix.start, the fixers' pushes (fix.pushed), the
// review threads they replied in (fix.replied's count), and whether the
// newest of the loop's starts and ends left the PR to you (fix.needs_you,
// fix.capped, fix.failed) rather than ending it (fix.done, fix.ended,
// fix.stopped) or starting a cycle. Owned says magnum's owner row of the
// PR names the factory (or the way back): magnum's part then stops at its
// flip (fixwork.FixOwner.Since), and the factory adds its own record from
// it (Engine.withFactoryFixes: its loops' counts, and Running and Off, a
// loop of its at work and your opt-out of its fixes, which then stand in
// for magnum's row). Counts only, never an event's text.
type FixRecord struct {
	Loops, Cycle, Pushes, Threads int
	LeftToYou                     bool
	Owned, Running, Off           bool
	// Starting says the factory's loop at work has sent no turn yet, and
	// StartWait why it waits to start (fixwork.StartWait*).
	Starting  bool
	StartWait string
}

// fixFold is a PR's FixRecord as folded so far, and the id of the last
// event of the PR it folded.
type fixFold struct {
	last int64
	rec  FixRecord
}

// add folds magnum's event ev of the PR into f; one at or after until
// (the PR's flip to the factory; zero: none) is passed over: from the flip
// on, the factory's record counts (FixRecords).
func (f *fixFold) add(ev store.Event, until time.Time) {
	f.last = max(f.last, ev.ID)
	if !until.IsZero() && !ev.At.Before(until) {
		return
	}
	var d struct {
		Cycle   int `json:"cycle"`
		Threads int `json:"threads"`
	}
	if len(ev.Data) > 0 {
		_ = json.Unmarshal(ev.Data, &d) // an event without them counts no cycle and no thread
	}
	switch ev.Kind {
	case fixStartKind:
		if d.Cycle == 1 {
			f.rec.Loops++
		}
		f.rec.Cycle, f.rec.LeftToYou = max(d.Cycle, 0), false
	case fixPushedKind:
		f.rec.Pushes++
	case "fix.replied":
		f.rec.Threads += max(d.Threads, 0)
	case "fix.needs_you", "fix.capped", "fix.failed":
		f.rec.LeftToYou = true
	case "fix.done", "fix.ended", "fix.stopped":
		f.rec.LeftToYou = false
	}
}

// FixRecords reads, per PR of refs, its FixRecord from magnum's registry,
// in one opening of the registry. m keeps each PR's record and the last
// event it folded, so a call reads only the PR's events written since: its
// whole kept history only the first time. The records split at the flip
// (magnumFixSince): a PR whose owner row names the factory folds magnum's
// events from before its flip alone, and is Owned (the factory adds its own
// from the flip on); one with no owner row (a PR the way back returned
// included) folds them all. A repository or a PR magnum does not have, and
// no registry, are the zero record (nothing created). It reads and never
// writes or migrates the registry, as PRStates; a read that fails, and an
// owner row that does not read, is an error, and the caller then knows no
// record.
func (m *magnumRegistry) FixRecords(ctx context.Context, refs []PRRef) (map[PRRef]FixRecord, error) {
	out := make(map[PRRef]FixRecord, len(refs))
	st, err := m.open()
	if st == nil || err != nil {
		if err != nil {
			return nil, err
		}
		return out, nil
	}
	defer st.Close()
	m.fixMu.Lock()
	defer m.fixMu.Unlock()
	for _, r := range refs {
		repo, err := st.RepoByFullName(ctx, r.Repo)
		if errors.Is(err, store.ErrNotFound) {
			out[r] = FixRecord{}
			continue
		} else if err != nil {
			return nil, fmt.Errorf("magnum's registry: %w", err)
		}
		since, owned, err := magnumFixSince(ctx, st, repo, r)
		if err != nil {
			return nil, err
		}
		until := time.Time{}
		if owned {
			until = since
		}
		subject := engine.PRSubject(repo, r.Number)
		f := m.fixFolds[subject]
		evs, err := st.EventsMatching(ctx, []store.SubjectMatch{{Exact: subject}}, f.last, 0)
		if err != nil {
			return nil, fmt.Errorf("magnum's registry: %w", err)
		}
		for _, ev := range evs {
			f.add(ev, until)
		}
		if m.fixFolds == nil {
			m.fixFolds = map[string]fixFold{}
		}
		m.fixFolds[subject] = f
		rec := f.rec
		rec.Owned = owned
		out[r] = rec
	}
	return out, nil
}

// magnumFixSince is when the factory's fix records of PR ref of repo begin,
// as magnum's owner row of the PR names its flip (fixwork.FixOwner.Since);
// owned false for a PR with no owner row, which magnum fixes (one the way
// back returned included), and for a PR magnum does not have. A row that
// does not read is an error: the split would be a guess.
func magnumFixSince(ctx context.Context, st *store.Store, repo store.Repo, ref PRRef) (time.Time, bool, error) {
	pr, err := st.PRByRepoNumber(ctx, repo.ID, ref.Number)
	if errors.Is(err, store.ErrNotFound) {
		return time.Time{}, false, nil
	} else if err != nil {
		return time.Time{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	raw, ok, err := st.GetKV(ctx, fixwork.KVPRFixOwner(pr.ID))
	switch {
	case err != nil:
		return time.Time{}, false, fmt.Errorf("magnum's registry: %w", err)
	case !ok:
		return time.Time{}, false, nil
	}
	o, err := fixwork.ParseFixOwner(raw)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("magnum's owner row of %s#%d: %w", ref.Repo, ref.Number, err)
	}
	return o.Since(), true, nil
}

// factoryLoopAt is the factory's loop record of PR ref in layout l
// (loop.json in the PR work's folder; ok false: none), read only: its
// Counts are the factory's countable record of its loops on the PR.
func factoryLoopAt(l paths.Layout, ref PRRef) (fixLoop, bool, error) {
	return readLoopFile(filepath.Join(l.FactoryPRWork(ref.Repo, ref.Number), fixLoopFile))
}

// PostedRound is magnum's round on a PR that posted a review
// (Magnum.FirstPostedRound): the run of its judge that posted it (RunID,
// magnum's runs.id), the round's number, the head it reviewed, the review's
// id on GitHub, when the round began (its first run), when magnum recorded
// the post (Posted: the posting run's verification, else its end; zero
// when the run has neither), and the findings it posted, in the judge's
// order. Counts are the new findings the round's
// result counts, P0 to P3 (store.ReviewSummary.Counts), when Counted: a
// result without provenance counts findings magnum recorded no row of.
type PostedRound struct {
	RunID    string
	Round    int
	Head     string
	ReviewID int64
	Start    time.Time
	Posted   time.Time
	Findings []PostedFinding
	Counts   [4]int
	Counted  bool
}

// PostedFinding is one finding a posted round posted: magnum's id of it
// (findings.id), its path and its lines (magnum keeps one line, so
// StartLine and EndLine are both it; 0 for a finding in the review's body),
// its priority as the judge wrote it, and its title. The title is the
// judge's words about the PR, data only: the escape check keeps nothing of
// it but the factory's hash (titleHash), and nothing writes it to the
// factory's registry, a log, an event or a message.
type PostedFinding struct {
	ID                 int64
	Path               string
	StartLine, EndLine int
	Priority, Title    string
}

// FirstPostedRound reads, in one opening of magnum's registry, its first
// round on PR ref that posted a review and began at or after since (the
// task's publish), with the findings it posted, every priority, and its
// result's counts (store.FirstPostedReview: one query): false while there
// is none, and for a repository, a PR or a registry magnum does not have
// (nothing is created). It reads and never writes or migrates the
// registry, as PRStates; a read that fails is an error.
func (m *magnumRegistry) FirstPostedRound(ctx context.Context, ref PRRef, since time.Time) (PostedRound, bool, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return PostedRound{}, false, err
	}
	defer st.Close()
	repo, err := st.RepoByFullName(ctx, ref.Repo)
	if errors.Is(err, store.ErrNotFound) {
		return PostedRound{}, false, nil
	} else if err != nil {
		return PostedRound{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	pr, err := st.PRByRepoNumber(ctx, repo.ID, ref.Number)
	if errors.Is(err, store.ErrNotFound) {
		return PostedRound{}, false, nil
	} else if err != nil {
		return PostedRound{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	rv, fs, ok, err := st.FirstPostedReview(ctx, pr.ID, since)
	if err != nil || !ok {
		if err != nil {
			err = fmt.Errorf("magnum's registry: %w", err)
		}
		return PostedRound{}, false, err
	}
	out := PostedRound{RunID: rv.RunID, Round: rv.Round, Head: rv.SHA, ReviewID: rv.ReviewID, Start: rv.RoundStart, Posted: rv.PostedAt,
		Counted: rv.OK}
	if rv.OK {
		out.Counts = rv.Summary.Counts
	}
	for _, f := range fs {
		out.Findings = append(out.Findings, PostedFinding{ID: f.ID, Path: f.Path, StartLine: f.Line, EndLine: f.Line, Priority: f.Severity,
			Title: f.Title})
	}
	return out, true, nil
}

// CodexFlags reads refs' Codex flags in magnum's registry
// (store.KVPRCodexFlag), in one opening, read only (codex_off.go): a record
// that cannot be parsed is a flag still (engine.ParseCodexFlag); a
// repository or a PR magnum does not know, and no registry, hold none, as
// evalrun reads an eval case's PR; a read that fails is an error, which the
// factory takes as a hold of the PR's Codex work, never as no flag.
func (m *magnumRegistry) CodexFlags(ctx context.Context, refs []PRRef) (map[PRRef]engine.CodexFlag, error) {
	out := map[PRRef]engine.CodexFlag{}
	if len(refs) == 0 {
		return out, nil
	}
	st, err := m.open()
	if st == nil || err != nil {
		return out, err
	}
	defer st.Close()
	repos := map[string]*store.Repo{}
	for _, ref := range refs {
		key := strings.ToLower(ref.Repo)
		repo, seen := repos[key]
		if !seen {
			r, err := st.RepoByFullName(ctx, ref.Repo)
			switch {
			case errors.Is(err, store.ErrNotFound):
			case err != nil:
				return nil, fmt.Errorf("magnum's registry: %w", err)
			default:
				repo = &r
			}
			repos[key] = repo
		}
		if repo == nil {
			continue
		}
		pr, err := st.PRByRepoNumber(ctx, repo.ID, ref.Number)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("magnum's registry: %w", err)
		}
		raw, ok, err := st.GetKV(ctx, store.KVPRCodexFlag(pr.ID))
		if err != nil {
			return nil, fmt.Errorf("magnum's registry: %w", err)
		}
		if ok {
			out[ref] = engine.ParseCodexFlag(raw)
		}
	}
	return out, nil
}

// CodexOverrule is when you last overruled Codex's reading at a [usage] cap
// (`magnum resume --tool codex` or `all`: engine.KVUsageCodexOverruledAt,
// written by the review daemon or, with none running, by the CLI), zero
// while no overrule waits for Codex's next reading: the review daemon
// deletes the mark once Codex reported again. No registry holds none, and
// a mark no build writes is none, as the review daemon reads it at its
// start. It reads and never writes or migrates the registry, as PRStates;
// a read that fails is an error.
func (m *magnumRegistry) CodexOverrule(ctx context.Context) (time.Time, error) {
	return m.kvTime(ctx, engine.KVUsageCodexOverruledAt)
}

// AccountSwitched is when a click in Slack last switched the account of
// kind's CLI (store.KVToolSwitchedAt, written by the review daemon), zero for
// never, read as CodexOverrule is; runs: another switch of it is not over.
func (m *magnumRegistry) AccountSwitched(ctx context.Context, kind string) (at time.Time, runs bool, err error) {
	st, err := m.open()
	if st == nil || err != nil {
		return time.Time{}, false, err
	}
	defer st.Close()
	last, err := engine.LastAccountSwitch(ctx, st) // before the time, which is written before its end
	if err != nil {
		return time.Time{}, false, err
	}
	at, err = m.kvTime(ctx, store.KVToolSwitchedAt(kind))
	return at, last.Kind == kind && last.Runs(m.now()), err
}

func (m *magnumRegistry) kvTime(ctx context.Context, key string) (time.Time, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return time.Time{}, err
	}
	defer st.Close()
	v, ok, err := st.GetKV(ctx, key)
	if err != nil {
		return time.Time{}, fmt.Errorf("magnum's registry: %w", err)
	}
	at, perr := store.ParseTime(v)
	if !ok || perr != nil {
		return time.Time{}, nil
	}
	return at, nil
}
