package engine

// The factory's stack links (DECISIONS "magnum's rounds go by the factory's
// stack links at once"): a PR the factory published for a task stacked with
// others holds the code of every task the stacks link it to, both ways and
// however many links away. So a linked PR's Codex flag in this registry, a
// linked task's mark never for Codex, or the PR's own task's mark flags the
// PR at once, as the factory refuses Codex to the task at once, never only
// when the factory's next tick asks for the flag (its codex-flag request,
// which then finds the first flag standing and changes nothing). The read is
// the factory's own walk (internal/factory/stacklink, through
// factoryread.ReadLinks: the factory's registry opened read only, and its
// tasks' folders), and codexFlag asks it when the PR has no flag of its own,
// so every reader of a PR's flag follows: eligibility (classify), dispatch
// (flagHolds), the roles (rolesForPR, its fallback judge), the forced
// review (codexFlagRefusal), the fixer's and the staging resolver's start
// (flaggedRole) and the release of a flagged PR's slot (releaseFlagged).
// The flag is written as the PR's own (By linkFlagBy), so the registry's
// lists of flagged PRs (the learn corpus and gate, the status comment, the
// park list) see a real one.
//
// The read is the tick's (stackLinkCache: one read of the factory's registry per
// tick, and each PR's answer once per tick), and read again at once where a
// Codex role starts (codexFlagNow: a round's setup and its fresh-judge
// restart, the fix start, the staging resolver, the forced review). A read
// that fails holds the PR's Codex work as a flag row that cannot be read
// does (CodexFlag.unread), its words naming the source: the factory's
// registry, for the PRs of the repositories the factory serves when it
// cannot be opened at all, or the held.json on the way, for the PR whose
// walk failed. A `magnum codex-flag clear` stands: the clear's time
// (kvPRCodexFlagCleared) passes over a linked flag or mark from before it,
// and one after it flags the PR again. A round in flight that runs a role
// of the flag's kind when the PR is flagged so ends at the next tick
// (stopLinkedRounds), posts nothing, and goes back in line for the
// fallback judge, as a refused round does. A hand step never weakens that
// stop: a flag set by hand in the links' place keeps their cause
// (CodexFlag.LinkCause) and stops the round the same way, a flag set by
// hand alone stops it once the links flag the PR, and a judge the round
// starts again mid-round reads the flag first (now: restartJudge), ending
// the round the same way on a flagged PR or while the flag or the links
// cannot be read. `magnum codex-flag set` reads the flag now too, and the
// CLI's `magnum open` reads it as the daemon does (CodexFlagNow), writing
// nothing.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/stacklink"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// linkFlagBy is who a flag through the factory's stack links is set by.
const linkFlagBy = "the factory's stack links"

// kvPRCodexFlagCleared holds when `magnum codex-flag clear` last lifted the
// PR's flag (store.FormatTime): a linked flag or mark from before it no
// longer flags the PR.
func kvPRCodexFlagCleared(prID int64) string { return fmt.Sprintf("pr.%d.codex_flag_cleared", prID) }

// stackLinkCache is the tick's read of the factory's links: the read of its
// registry (snap, or err: factoryread.ErrNoRegistry when there is none) and
// each PR's answer (byPR: no flag, or a read that failed), both dropped at
// the start of each tick (reset). mu guards it: rounds read it from their
// goroutines.
type stackLinkCache struct {
	mu   sync.Mutex
	read bool
	snap *factoryread.Links
	err  error
	byPR map[int64]linkAnswer
	// writeMu orders the check and the write of a flag through a link, so
	// two readers write one flag.
	writeMu sync.Mutex
}

// linkAnswer is a PR's answer the tick read: a read that failed (flag, an
// unread one), or none.
type linkAnswer struct {
	flag    CodexFlag
	flagged bool
}

// reset drops the tick's read.
func (c *stackLinkCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.read, c.snap, c.err, c.byPR = false, nil, nil, nil
}

// answer is the PR's answer this tick, when it has one.
func (c *stackLinkCache) answer(prID int64) (linkAnswer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.byPR[prID]
	return a, ok
}

// keep keeps the PR's answer for the tick.
func (c *stackLinkCache) keep(prID int64, a linkAnswer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byPR == nil {
		c.byPR = map[int64]linkAnswer{}
	}
	c.byPR[prID] = a
}

// drop forgets the PR's answer (a clear, a flag written).
func (c *stackLinkCache) drop(prID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.byPR, prID)
}

// linkSnapshot is the read of the factory's registry: the tick's, or with
// now a new one, which the tick then keeps. No reader (a replay, the
// factory's local review, a test without one) is no registry.
func (e *Engine) linkSnapshot(ctx context.Context, now bool) (*factoryread.Links, error) {
	if e.d.FactoryLinks == nil {
		return nil, factoryread.ErrNoRegistry
	}
	c := &e.stackLinks
	if !now {
		c.mu.Lock()
		if c.read {
			defer c.mu.Unlock()
			return c.snap, c.err
		}
		c.mu.Unlock()
	}
	snap, err := e.d.FactoryLinks(ctx)
	c.mu.Lock()
	c.read, c.snap, c.err = true, snap, err
	c.mu.Unlock()
	return snap, err
}

// linkedFlag is the flag the factory's links give the PR, which has none of
// its own: written at once as its own (writeLinkFlag) when a linked PR is
// flagged here, or a linked task or its own task is marked never for Codex,
// since the PR's last clear; an unread flag naming the source while the
// links cannot be read; none else. now reads the links again (a Codex
// role's start), else the tick's read serves.
func (e *Engine) linkedFlag(ctx context.Context, prID int64, now bool) (CodexFlag, bool) {
	if e.d.FactoryLinks == nil {
		return CodexFlag{}, false
	}
	if !now {
		if a, ok := e.stackLinks.answer(prID); ok {
			return a.flag, a.flagged
		}
	}
	f, ok, keep := e.readLinkedFlag(ctx, prID, now)
	if keep {
		e.stackLinks.keep(prID, linkAnswer{flag: f, flagged: ok})
	} else {
		e.stackLinks.drop(prID)
	}
	return f, ok
}

// readLinkedFlag is linkedFlag's read; keep reports whether the answer may
// serve the rest of the tick (no flag, or an unread one: a written flag is
// read from the registry).
func (e *Engine) readLinkedFlag(ctx context.Context, prID int64, now bool) (f CodexFlag, flagged, keep bool) {
	r := e.linkCause(ctx, prID, now)
	switch {
	case r.unread.unread:
		return r.unread, true, r.keep
	case r.why == "":
		return CodexFlag{}, false, r.keep
	}
	f, ok := e.writeLinkFlag(ctx, r.pr, r.repo, r.why)
	return f, ok, false
}

// linkRead is what the factory's stack links say of a PR (linkCause): why
// they flag it since its last clear (linkWhy's words, "" for none), or,
// while they cannot be read, the flag that says what (unread.unread,
// linksUnread's); keep reports whether the answer may serve the rest of
// the tick.
type linkRead struct {
	pr     store.PR
	repo   store.Repo
	why    string
	unread CodexFlag
	keep   bool
}

// linkCause reads what the links say of PR prID, from the tick's read of
// the factory's registry or, with now, one made now. It writes nothing:
// readLinkedFlag writes the flag a cause gives, and stopLinkedRounds and
// CodexFlagNow read the cause alone.
func (e *Engine) linkCause(ctx context.Context, prID int64, now bool) linkRead {
	if e.d.FactoryLinks == nil {
		return linkRead{keep: true}
	}
	pr, err := e.st.PRByID(ctx, prID)
	if errors.Is(err, store.ErrNotFound) {
		return linkRead{keep: true}
	}
	if err != nil {
		return linkRead{unread: linksUnread("magnum's registry: " + clipErr(err))}
	}
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return linkRead{unread: linksUnread("magnum's registry: " + clipErr(err))}
	}
	l, has, unread := e.linksFor(ctx, pr, repo, now)
	switch {
	case unread != "":
		return linkRead{unread: linksUnread(unread), keep: true}
	case !has:
		return linkRead{keep: true}
	}
	cleared, err := e.flagClearedAt(ctx, prID)
	if err != nil {
		return linkRead{unread: linksUnread("magnum's registry: " + clipErr(err))}
	}
	why, unread := e.linkWhy(ctx, l, cleared)
	if unread != "" {
		return linkRead{unread: linksUnread(unread)}
	}
	return linkRead{pr: pr, repo: repo, why: why, keep: why == ""}
}

// CodexFlagNow is the Codex flag of PR prID as the daemon reads it where a
// Codex role starts (codexFlagNow): its own record in st, else the one the
// factory's stack links give it (links reads them, as Deps.FactoryLinks
// does; nil reads none), read now. It writes nothing: the flag the links
// give is the one the daemon writes at its next read. A read that fails
// counts as a flag, as the daemon's does. The CLI's `magnum open` reads a
// PR's flag through it.
func CodexFlagNow(ctx context.Context, st *store.Store, cfg *config.Config, links func(context.Context) (*factoryread.Links, error),
	prID int64) (CodexFlag, bool) {
	e := &Engine{cfg: cfg, st: st, log: slog.New(slog.DiscardHandler)}
	e.d.Now = time.Now
	if cfg != nil {
		e.d.FactoryLinks = links
	}
	if f, ok := e.codexOwnFlag(ctx, prID); ok {
		return f, true
	}
	r := e.linkCause(ctx, prID, true)
	switch {
	case r.unread.unread:
		return r.unread, true
	case r.why == "":
		return CodexFlag{}, false
	}
	return e.linkFlag(r.repo, r.pr, r.why), true
}

// linksFor are the links of pr, of repo, from the factory's registry read
// now or the tick's read (now): has is false for none (no factory, a PR it
// did not publish, a PR of a repository it does not serve while its
// registry cannot be read); unread names what cannot be read.
func (e *Engine) linksFor(ctx context.Context, pr store.PR, repo store.Repo, now bool) (l factoryread.PRLinks, has bool, unread string) {
	snap, err := e.linkSnapshot(ctx, now)
	switch {
	case errors.Is(err, factoryread.ErrNoRegistry):
		return l, false, ""
	case err != nil:
		if _, served := e.cfg.FactoryRepo(repo.FullName()); !served {
			return l, false, "" // a PR of a repository the factory does not serve has no links
		}
		return l, false, "the factory's registry: " + clipErr(err)
	}
	if l, err = snap.Of(ctx, repo.FullName(), pr.Number); err != nil {
		return factoryread.PRLinks{}, false, linkUnreadWords(err)
	}
	return l, len(l.Tasks) > 0, ""
}

// linkedNow names what the factory's stack links give the PR now, which a
// clear passes over: the marks of its own tasks, the flags in this registry
// of the PRs they link it to, and the marks of the tasks they reach; unread
// names what cannot be read (the clear then waits for it).
func (e *Engine) linkedNow(ctx context.Context, pr store.PR, repo store.Repo) (names []string, unread string) {
	if e.d.FactoryLinks == nil {
		return nil, ""
	}
	l, has, unread := e.linksFor(ctx, pr, repo, true)
	if unread != "" || !has {
		return nil, unread
	}
	for _, t := range l.Tasks {
		if t.CodexNever {
			names = append(names, "the mark of "+t.Key+", its own task")
		}
	}
	for _, ref := range l.PRs {
		switch f, ok, err := e.prOwnFlag(ctx, ref); {
		case err != nil:
			return nil, "the Codex flag of " + ref.String() + ", a PR the factory's stacks link it to: " + clipErr(err)
		case ok && f.By != linkFlagBy: // one the links set names a mark or flag named here already (linkWhy)
			names = append(names, "the flag of "+ref.String())
		}
	}
	for _, t := range l.Marked {
		names = append(names, "the mark of "+t.Key)
	}
	return names, ""
}

// linkWhy is why the links l flag the PR since its last clear (cleared):
// its own task's mark, a linked PR's flag in this registry, a linked task's
// mark, in the words the flag keeps (as the factory's request names the
// task: askReason); "" for none. unread names a linked PR whose flag cannot
// be read. A mark with no known time, and a flag with none, count. A linked
// PR's flag that the links set themselves (By linkFlagBy) is passed over:
// the walk from this PR reaches every task the walk from that PR reaches
// (it reaches that PR's task), so its cause is named here on its own, at
// its own time; read as a flag, its write, as late as the first reader of
// that PR's flag, would flag this PR again after a clear that passed over
// its cause.
func (e *Engine) linkWhy(ctx context.Context, l factoryread.PRLinks, cleared time.Time) (why, unread string) {
	since := func(at time.Time) bool { return cleared.IsZero() || at.IsZero() || at.After(cleared) }
	for _, t := range l.Tasks {
		if t.CodexNever && since(l.MarkedAt[t.ID]) {
			return fmt.Sprintf("the factory's task %s, which this PR is the work of, is marked never for Codex: Codex refused its work as a "+
				"cybersecurity risk", t.Key), ""
		}
	}
	for _, ref := range l.PRs {
		f, ok, err := e.prOwnFlag(ctx, ref)
		switch {
		case err != nil:
			return "", "the Codex flag of " + ref.String() + ", a PR the factory's stacks link it to: " + clipErr(err)
		case ok && f.By != linkFlagBy && since(f.At):
			return fmt.Sprintf("%s, a PR the factory's stacks link it to, is flagged (%s): this PR may hold its code", ref, f.Short()), ""
		}
	}
	for _, t := range l.Marked {
		if since(l.MarkedAt[t.ID]) {
			return fmt.Sprintf("%s, a task the factory's stacks link it to, is marked never for Codex: Codex refused its work as a "+
				"cybersecurity risk, and this PR may hold its code", t.Key), ""
		}
	}
	return "", ""
}

// prOwnFlag is the own flag of PR ref in this registry (codexOwnFlag),
// when magnum has the PR; none for a PR it does not know. A flag that
// cannot be read is err.
func (e *Engine) prOwnFlag(ctx context.Context, ref stacklink.PR) (CodexFlag, bool, error) {
	if !strings.Contains(ref.Repo, "/") {
		return CodexFlag{}, false, nil
	}
	repo, err := e.st.RepoByFullName(ctx, ref.Repo)
	if errors.Is(err, store.ErrNotFound) {
		return CodexFlag{}, false, nil
	} else if err != nil {
		return CodexFlag{}, false, err
	}
	pr, err := e.st.PRByRepoNumber(ctx, repo.ID, ref.Number)
	if errors.Is(err, store.ErrNotFound) {
		return CodexFlag{}, false, nil
	} else if err != nil {
		return CodexFlag{}, false, err
	}
	f, ok := e.codexOwnFlag(ctx, pr.ID)
	if ok && f.unread {
		return CodexFlag{}, false, errors.New(f.Detail)
	}
	return f, ok, nil
}

// writeLinkFlag writes the PR's own flag through a link (why), as magnum
// would write the factory's later request for it (requestCodexFlag: Codex's
// kind, the watch's fallback, the PR's head, the words naming the linked PR
// or task), and says so in a pr.codex_flagged event. The first flag stands:
// one written meanwhile is returned instead. A flag the registry does not
// take is kept in memory and written again every tick (keepUnwritten).
func (e *Engine) writeLinkFlag(ctx context.Context, pr store.PR, repo store.Repo, why string) (CodexFlag, bool) {
	e.stackLinks.writeMu.Lock()
	defer e.stackLinks.writeMu.Unlock()
	if prev, ok := e.codexOwnFlag(ctx, pr.ID); ok {
		return prev, true
	}
	f := e.linkFlag(repo, pr, why)
	if err := e.setCodexFlag(context.WithoutCancel(ctx), pr.ID, f); err != nil {
		e.keepUnwritten(pr.ID, f)
		e.log.Warn("flag a PR through the factory's stack links: the write failed; the flag holds the PR and is written again every tick",
			"pr", pr.ID, "err", err)
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	msg := "flagged " + label + " through the factory's stack links: " + why
	if _, ok := e.fallbackRole(f); ok {
		msg += "; " + f.Fallback + " judges it from its next round on, without Codex's roles"
	} else {
		msg += "; never reviewed again"
	}
	e.event(ctx, "warn", prSubject(repo, pr.Number), "pr.codex_flagged", msg, map[string]any{"by": f.By, "kind": f.Kind, "head": f.Head,
		"fallback": f.Fallback})
	return f, true
}

// linkFlag is the flag the links give pr, of repo, for why: Codex's kind,
// the watch's fallback, the PR's head, the words naming the linked PR or
// task.
func (e *Engine) linkFlag(repo store.Repo, pr store.PR, why string) CodexFlag {
	return CodexFlag{Kind: config.KindCodex, Head: pr.HeadSHA, Detail: why, At: e.now().UTC(), By: linkFlagBy,
		Fallback: e.refusalFallback(e.cfg.WatchFor(repo.FullName()), config.KindCodex)}
}

// linksUnread is the flag of a PR whose links cannot be read (words: what
// cannot be read): it counts, so no Codex role starts, and moves nothing,
// so the PR's Codex work waits until the read works (its words in the
// wait, flagHolds).
func linksUnread(words string) CodexFlag {
	return CodexFlag{Kind: config.KindCodex, Detail: "whether a PR or task the factory's stacks link it to is flagged cannot be read (" +
		words + ")", unread: true, links: words}
}

// linkUnreadWords say why a PR's links cannot be read (err, the walk's): a
// held.json on the way names its task and file, which moving aside lifts
// (stacklink.HeldUnreadError); any other failure is the factory's
// registry's.
func linkUnreadWords(err error) string {
	if h, ok := errors.AsType[stacklink.HeldUnreadError](err); ok {
		return clipErr(h) + "; moving that file aside lifts the wait (the factory then writes its links back from its stack requests)"
	}
	return "the factory's registry: " + clipErr(err)
}

// clipErr is err in one line of words.
func clipErr(err error) string { return textx.Clip(textx.FirstLine(err.Error()), 200) }

// flagClearedAt is when `magnum codex-flag clear` last lifted the PR's
// flag (zero: never).
func (e *Engine) flagClearedAt(ctx context.Context, prID int64) (time.Time, error) {
	v, ok, err := e.st.GetKV(ctx, kvPRCodexFlagCleared(prID))
	if err != nil || !ok {
		return time.Time{}, err
	}
	if t, err := store.ParseTime(v); err == nil {
		return t, nil
	}
	return time.Time{}, nil // a time it cannot read clears nothing: the links flag the PR
}

// stopLinkedRounds ends, at the tick, each review round in flight that runs
// a role of the kind its PR's flag now names, set by a link or the
// factory's request, or by hand in the links' place (stopsRounds): the
// round's cancel, as the PR's close on GitHub stops one (stopClosedRound),
// and afterRound then serves it (stopFlagged). A round with no role of that
// kind goes on, and so does one whose PR's flag was set by hand alone
// (`magnum abort` stops it), unless the links flag the PR now: a cause they
// found after the hand flag, or while they could not be read, stops it as
// it would have with no hand flag (a hand step never weakens a Codex stop).
func (e *Engine) stopLinkedRounds(ctx context.Context) {
	e.mu.Lock()
	type running struct {
		id    int64
		kinds []string
	}
	var rounds []running
	for id, h := range e.rounds {
		if !h.open && !h.fix && !h.whiteboard && !h.stop.ended && !h.stop.stopping && h.stop.flagged == nil && len(h.kinds) > 0 {
			rounds = append(rounds, running{id: id, kinds: h.kinds})
		}
	}
	e.mu.Unlock()
	slices.SortFunc(rounds, func(a, b running) int { return cmp.Compare(a.id, b.id) })
	for _, r := range rounds {
		f, ok := e.codexFlag(ctx, r.id)
		if !ok || f.unread || !slices.Contains(r.kinds, cmpKind(f.Kind)) {
			continue
		}
		if !f.stopsRounds() {
			why := e.linkCause(ctx, r.id, false).why
			if why == "" {
				continue
			}
			f.LinkCause = why
		}
		if e.stopRoundFlagged(r.id, f) {
			e.log.Info("a round in flight runs a role of its PR's flagged kind: it ends now", "pr", r.id, "by", f.By)
		}
	}
}

// stopRoundFlagged ends the PR's review round in flight for its flag f
// (stopLinkedRounds, restartJudge): the round's cancel, and afterRound then
// serves it (stopFlagged). It reports whether it did: a round already
// stopping, ended, or past its pipeline is left (asked under the lock: a
// round whose pipeline returned while the flag was read, roundReturned,
// its kinds gone, is past its post).
func (e *Engine) stopRoundFlagged(prID int64, f CodexFlag) bool {
	e.mu.Lock()
	h := e.rounds[prID]
	var cancel context.CancelFunc
	if h != nil && !h.open && !h.fix && !h.whiteboard && !h.stop.ended && !h.stop.stopping && h.stop.flagged == nil && !h.returned &&
		len(h.kinds) > 0 {
		h.stop.flagged = &f
		cancel = h.cancel
	}
	e.mu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

// cmpKind is a flag's kind ("" is Codex's).
func cmpKind(kind string) string { return cmp.Or(kind, config.KindCodex) }

// noteRoundKinds records the agent kinds of the roles the PR's round in
// flight runs (its candidates: the pipeline picks the ones that run), which
// stopLinkedRounds reads.
func (e *Engine) noteRoundKinds(prID int64, roles []config.Role) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if h := e.rounds[prID]; h != nil {
		h.kinds = agentKinds(roles)
	}
}

// roundReturned marks the PR's round past its pipeline (RunRound returned):
// its review posted or not, its kinds go (stopLinkedRounds passes over it)
// and a close on GitHub stops it no more (stopClosedRound), so no stop says
// "nothing of it posts" of a round that posted. Its end settles it, and the
// next round goes by the flag.
func (e *Engine) roundReturned(prID int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if h := e.rounds[prID]; h != nil {
		h.kinds, h.returned = nil, true
	}
}

// stopFlagged ends the PR's round that stopLinkedRounds stopped for its
// flag f, as onRefused ends a refused round: its agents still working are
// interrupted and its runs still active abandoned (the round's cancel cut
// the pipeline), a kept approval goes, the factory's re-review and magnum's
// fix loop the round was end as a stop ends them, and the PR goes back in
// line for the fallback judge (a reviewed one as rereview_pending, an
// unreviewed one queued; with no fallback, ineligible with the flag's
// reason; a post-merge round's PR, closed again), its slot held. Nothing
// of the round posts. The caller holds the PR's reservation.
func (e *Engine) stopFlagged(ctx context.Context, prID int64, f CodexFlag) {
	pr, err := e.st.PRByID(ctx, prID)
	if err != nil {
		e.log.Warn("stop a flagged PR's round: the PR", "pr", prID, "err", err)
		return
	}
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		e.log.Warn("stop a flagged PR's round: its repository", "pr", prID, "err", err)
		return
	}
	w := e.cfg.WatchFor(repo.FullName())
	subject, label := prSubject(repo, pr.Number), fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	round := e.activeRound(ctx, pr.ID) // read before the runs are abandoned
	cause := f.Detail
	if f.LinkCause != "" {
		cause = "through " + linkFlagBy + ": " + f.LinkCause
	}
	why := fmt.Sprintf("its round ran %s while the PR was flagged (%s: %s)", f.Who(), cmp.Or(f.By, "unread"), textx.Clip(cause, 200))
	var done []string
	if n := e.interruptPR(ctx, pr, w); n > 0 {
		done = append(done, fmt.Sprintf("%d %s interrupted", n, textx.Plural(n, "agent", "agents")))
		if !e.waitAgentsQuiet(ctx, pr.ID) {
			e.log.Info("agents still working after the interrupt", "subject", subject)
		}
	}
	if n := e.abandonRuns(ctx, pr.ID, "stopped: the PR was flagged for "+f.Who()); n > 0 {
		done = append(done, fmt.Sprintf("%d %s abandoned", n, textx.Plural(n, "run", "runs")))
	}
	e.keptApprovalFailed(ctx, repo, pr, f.Who()+" flagged it while its round ran")
	if sl, has, err := e.slotOf(ctx, pr.ID); err == nil && has {
		_ = e.st.TransitionSlot(ctx, sl.ID, []string{store.SlotClaimed, store.SlotBusy}, store.SlotHeld, nil)
	}
	by := "the Codex flag of " + label
	e.endFixRef(ctx, repo, pr, pipeline.OutcomeStopped, by) // fix_factory.go: the factory's re-review this round was
	if note := e.endFixLoop(ctx, repo, pr, by); note != "" {
		done = append(done, note) // the loop whose re-review this was
	}
	_, fallback := e.openFallback(w, f) // a flag that cannot be read: the watch's (restartJudge)
	to := store.PRIneligible
	switch {
	case postMerge(pr):
		to = store.PRClosed
	case fallback && deref(pr.ReviewedSHA) != "":
		to = store.PRRereviewPending
	case fallback:
		to = store.PRQueued
	}
	err = e.st.TransitionPR(ctx, pr.ID, store.InFlightStates, to, func(u *store.PRUpdate) {
		switch to {
		case store.PRClosed:
			u.Set("release_after", e.releaseAfter())
		case store.PRIneligible:
			u.Set("skip_reason", f.SkipReason())
		default:
			u.Set("skip_reason", nil)
		}
		u.Set("last_error", why)
		u.Set("forced", false)
		u.Set("attempts", 0)
		u.Set("next_attempt_at", nil)
		u.Set("next_eligible_at", nil)
	})
	if err != nil && !errors.Is(err, store.ErrConflict) {
		e.log.Warn("stop a flagged PR's round: PR state", "pr", pr.ID, "err", err)
	}
	if err == nil {
		done = append(done, "PR "+to)
	}
	e.delKV(ctx, store.KVPRDryRun(pr.ID), kvPRRedecide(pr.ID))
	e.clearRequested(ctx, pr.ID)
	what := "round stopped"
	if round > 0 {
		what = fmt.Sprintf("round %d stopped", round)
	}
	res := what + ": " + why + "; nothing of it posts"
	if len(done) > 0 {
		res += "; " + strings.Join(done, ", ")
	}
	if fallback {
		res += "; " + f.Fallback + " judges it from its next round on, without " + f.Who() + "'s roles"
	}
	e.event(ctx, "warn", subject, "round.stopped", res, map[string]any{"outcome": pipeline.OutcomeRefused, "round": round, "by": f.By,
		"state": to})
	e.Kick()
}
