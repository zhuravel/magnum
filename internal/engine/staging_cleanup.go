package engine

// The review daemon's side of a stale staging resolution's cleanup
// (internal/staging's resolution.go and cleanup.go): the staging client's
// Tend after each Step (staging_deploy.go), the PRs' states it judges a
// record on (the registry's GitHub state and head; once merged, the commit
// the merge put on the base branch, read once from GitHub as the poll
// identity and kept for the daemon's life), the full clone the backfill
// reads old merges in (the review pool's main clone, else the factory's),
// the PR a backfilled merge's branch names, the cleanup's events into the
// registry with their toasts, and the operator's word for a cleanup that
// waits for it (`magnum staging --clean <effect>`: staging_cleanup).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// ReqStagingCleanup gives the operator's word to a stale resolution's
// cleanup that waits for it ([staging] stale_cleanup = "ask";
// StagingCleanupPayload).
const ReqStagingCleanup = "staging_cleanup"

// StagingCleanupPayload names the cleanup effect the operator's word
// queues (its id, as `magnum staging` lists it).
type StagingCleanupPayload struct {
	Effect string `json:"effect"`
}

// stagingCleanupWindow dedupes a cleanup's toasts across restarts.
const stagingCleanupWindow = 24 * time.Hour

// prStates is Deps.PRStates (stagingPRStates), refused before the engine
// is bound.
func (b *stagingBound) prStates(ctx context.Context, repo string, numbers []int) (map[int]staging.PRState, error) {
	e := b.e.Load()
	if e == nil {
		return nil, errStagingUnbound
	}
	return e.stagingPRStates(ctx, repo, numbers)
}

// findPR is Deps.FindPR (stagingFindPR), refused before the engine is
// bound.
func (b *stagingBound) findPR(ctx context.Context, repo, branch, head string) (int, error) {
	e := b.e.Load()
	if e == nil {
		return 0, errStagingUnbound
	}
	return e.stagingFindPR(ctx, repo, branch, head)
}

// stagingMergeKey is a PR's key in stagingMerges.
func stagingMergeKey(repo string, number int) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(number)
}

// stagingPRStates is the states of repo's PRs numbers: the registry's
// (the poll's GitHub state and head), and for a merged one the commit its
// merge put on the base branch, from GitHub once (ConfirmStates as the
// watch's poll identity, then kept); a PR the registry lacks is read from
// GitHub whole. A number neither tells is absent.
func (e *Engine) stagingPRStates(ctx context.Context, repo string, numbers []int) (map[int]staging.PRState, error) {
	r, err := e.st.RepoByFullName(ctx, repo)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", repo, err)
	}
	out := map[int]staging.PRState{}
	var ask []int
	for _, n := range numbers {
		pr, err := e.st.PRByRepoNumber(ctx, r.ID, n)
		switch {
		case errors.Is(err, store.ErrNotFound):
			ask = append(ask, n)
			continue
		case err != nil:
			return nil, err
		}
		switch pr.GHState {
		case store.GHOpen:
			out[n] = staging.PRState{State: staging.PROpen, Head: pr.HeadSHA}
		case store.GHClosed:
			out[n] = staging.PRState{State: staging.PRClosed, Head: pr.HeadSHA}
		case store.GHMerged:
			e.stagingMu.Lock()
			mc := e.stagingMerges[stagingMergeKey(repo, n)]
			e.stagingMu.Unlock()
			if mc == "" {
				ask = append(ask, n)
				continue
			}
			out[n] = staging.PRState{State: staging.PRMerged, Head: pr.HeadSHA, MergeCommit: mc}
		default:
			ask = append(ask, n)
		}
	}
	if len(ask) == 0 {
		return out, nil
	}
	w := e.cfg.WatchFor(repo)
	if w == nil {
		return nil, fmt.Errorf("%s is not watched", repo)
	}
	gh := e.gh(cmp.Or(w.PollIdentity, w.Identity))
	if gh == nil {
		return nil, fmt.Errorf("no GitHub client for %s", repo)
	}
	states, _, err := gh.ConfirmStates(ctx, r.Owner, r.Name, ask)
	if err != nil {
		return nil, fmt.Errorf("the states of %s's PRs %v: %w", repo, ask, err)
	}
	for n, s := range states {
		switch {
		case s.State == "OPEN":
			out[n] = staging.PRState{State: staging.PROpen, Head: s.HeadRefOid}
		case s.Merged && isCommitID(s.MergeCommitOid):
			e.stagingMu.Lock()
			e.stagingMerges[stagingMergeKey(repo, n)] = s.MergeCommitOid
			e.stagingMu.Unlock()
			out[n] = staging.PRState{State: staging.PRMerged, Head: s.HeadRefOid, MergeCommit: s.MergeCommitOid}
		case s.State == "CLOSED" && !s.Merged:
			out[n] = staging.PRState{State: staging.PRClosed, Head: s.HeadRefOid}
		}
	}
	return out, nil
}

// stagingFindPR is the PR of repo in the registry whose head branch is
// branch: the one whose head is head, else the only one; 0 when none or
// several have it.
func (e *Engine) stagingFindPR(ctx context.Context, repo, branch, head string) (int, error) {
	r, err := e.st.RepoByFullName(ctx, repo)
	if err != nil {
		return 0, err
	}
	prs, err := e.st.ListPRs(ctx, store.PRFilter{RepoID: r.ID})
	if err != nil {
		return 0, err
	}
	var named []store.PR
	for _, p := range prs {
		if deref(p.HeadRef) == branch {
			if p.HeadSHA == head {
				return p.Number, nil
			}
			named = append(named, p)
		}
	}
	if len(named) == 1 {
		return named[0].Number, nil
	}
	return 0, nil
}

// stagingFullClone is Deps.FullClone over cfg: the review pool's main
// clone of repo, else its [[factory.repo]]'s.
func stagingFullClone(e *Engine, repo string) (string, bool) {
	cfg := e.cfg
	if p := cfg.PoolFor(repo); p != nil && p.MainClone != "" {
		return p.MainClone, true
	}
	if r, ok := cfg.FactoryRepo(repo); ok && r.MainClone != "" {
		return r.MainClone, true
	}
	return "", false
}

// tendStagings runs the staging client's Tend on the repositories with
// staging envs and logs a failure once while its cause stays the same;
// none while the daemon drains (a restart's or a reboot's: Tend may start
// a cleanup, new work a drain waits for). The records it would keep wait
// in the journals for the next daemon.
func (e *Engine) tendStagings(ctx context.Context, s Staging) {
	if e.draining(ctx) {
		return
	}
	err := s.Tend(ctx, StagingRepos(e.cfg))
	if err != nil && isStop(ctx, err) {
		return
	}
	msg := ""
	if err != nil {
		msg = execx.Redact(err.Error())
	}
	e.stagingMu.Lock()
	last := e.stagingTendLogged
	e.stagingTendLogged = msg
	e.stagingMu.Unlock()
	switch {
	case msg != "" && msg != last:
		e.log.Warn("staging: the resolutions' records not kept; the next Step tries again", "err", msg)
	case msg == "" && last != "":
		e.log.Info("staging: the resolutions' records are kept again")
	}
}

// requestStagingCleanup queues p's cleanup on the operator's word.
func (e *Engine) requestStagingCleanup(ctx context.Context, p StagingCleanupPayload) (string, error) {
	s := e.d.Staging
	if s == nil || len(StagingRepos(e.cfg)) == 0 {
		return "", errStagingOff
	}
	if err := s.ConfirmCleanup(ctx, staging.EffectID(p.Effect)); err != nil {
		return "", err
	}
	return "queued the cleanup " + p.Effect + " on your word: it judges the stale resolution again on the env's tip, then pushes it " +
		"(`magnum staging` follows it)", nil
}

// stagingCleanupEvent writes one event of a cleanup's effect into the
// registry, once per (effect, Seq, step, phase), on the repository's
// subject, as kind staging.cleanup, keeps its record as a deploy's is kept
// (KVStagingDeploy, Kind cleanup), and on its first delivery of an end
// raises its toast (stagingCleanupToast).
func (e *Engine) stagingCleanupEvent(eff staging.Effect, step, phase, text string) {
	ctx, cancel := context.WithTimeout(context.Background(), stagingEventWait)
	defer cancel()
	subject := "repo:" + eff.Repo
	text = stagingClean(text)
	level := "info"
	if phase == staging.PhaseFail {
		level = "warn"
	}
	msg := execx.Redact(fmt.Sprintf("staging cleanup %s on %s of the stale resolution %s (%s): %s %s", eff.ID, eff.Env.Branch,
		textx.ShortSHA(eff.Cleans), stagingClean(strings.Join(eff.Paths, ", ")), step, phase))
	if text != "" {
		msg += ": " + execx.Redact(text)
	}
	e.stagingEventMu.Lock()
	defer e.stagingEventMu.Unlock()
	added, err := e.appendStagingEvent(ctx, eff, subject, "staging.cleanup", level, step, phase, msg)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "staging: a cleanup's event not recorded", "effect", eff.ID)
		return
	}
	if added {
		e.log.Log(ctx, execx.EventLevel(level), msg, "subject", subject, "kind", "staging.cleanup")
		e.stagingCleanupToast(eff, text)
	}
	e.keepStagingRecord(ctx, eff, step, phase, text, added)
}

// stagingCleanupToast tells the operator of a cleanup's news, its words in
// the body (a title is cut short): its end after the push ("magnum removed
// a stale staging resolution on staging-<env>: <paths> (<sha7>); CI
// <state>"), news that needs no action, but urgent when ci.yml failed on
// it; a cleanup that waits for the operator's word; a report that needs
// the operator; and a cleanup that failed before its push. No toast quotes
// the resolution's lines (the repository's code): the words name the paths
// and where the lines sit, and `magnum staging --show <effect>` prints
// them.
func (e *Engine) stagingCleanupToast(eff staging.Effect, text string) {
	paths := stagingClean(strings.Join(eff.Paths, ", "))
	key := "staging-cleanup:" + string(eff.ID) + ":" + eff.State
	removed := "magnum removed a stale staging resolution on " + eff.Env.Branch + ": " + paths + " (" + eff.Merge[:min(7, len(eff.Merge))] + "); CI "
	switch pushed := eff.Step == staging.StepWatch || eff.Step == staging.StepConfirm; {
	case eff.State == staging.EffectDone && pushed:
		words := removed + cmp.Or(eff.CI, "not read")
		e.info(notify.Item{Key: key, Title: "magnum: stale resolution removed on " + eff.Env.Branch, Line: words,
			Body: words + "\n" + stagingClean(eff.Why), Window: stagingCleanupWindow})
	case eff.State == staging.EffectFailed && pushed:
		e.urgent(key, "magnum: CI failed after a staging cleanup on "+eff.Env.Branch,
			removed+cmp.Or(eff.CI, "failed")+"\n"+stagingClean(eff.Why)+" (`magnum staging` shows it)", stagingCleanupWindow)
	case eff.State == staging.EffectNeedsYou && eff.Await:
		e.urgent(key, "magnum: a staging cleanup on "+eff.Env.Branch+" waits for your word",
			"magnum would remove a stale staging resolution on "+eff.Env.Branch+": "+paths+"; `magnum staging --show "+string(eff.ID)+
				"` shows the lines, `magnum staging --clean "+string(eff.ID)+"` pushes it", stagingCleanupWindow)
	case eff.State == staging.EffectNeedsYou:
		e.urgent(key, "magnum: a stale staging resolution on "+eff.Env.Branch+" needs you",
			"the stale resolution of "+textx.ShortSHA(eff.Cleans)+": "+stagingClean(text), stagingCleanupWindow)
	case eff.State == staging.EffectFailed:
		e.urgent(key, "magnum: a staging cleanup on "+eff.Env.Branch+" failed",
			"magnum could not remove a stale staging resolution on "+eff.Env.Branch+": "+paths+": "+stagingClean(eff.Why), stagingCleanupWindow)
	}
}

// StagingCleanupsOf is the cleanup records of repo among values (a
// KVValues read of KVStagingDeploys), the live ones first, each group the
// newest first; their words made safe for a terminal.
func StagingCleanupsOf(values map[string]string, repo string) []StagingDeployRecord {
	var out []StagingDeployRecord
	for _, k := range slices.Sorted(maps.Keys(values)) {
		r, ok := parseStagingDeployRecord(values[k])
		if !ok || r.Kind != staging.KindCleanup || !strings.EqualFold(r.Repo, repo) || KVStagingDeploy(r.Effect) != k {
			continue
		}
		out = append(out, cleanStagingRecord(r))
	}
	sortStagingRecords(out)
	return out
}
