package factory

// The factory never runs Codex on a PR magnum flagged (DECISIONS "The
// factory never runs Codex on a PR magnum flagged"; the operator's rule:
// after a Codex cybersecurity warning, Codex never sees that PR again, the
// account is at risk).
//
//   - The one check (prOffOf): what keeps an agent kind off a PR's work is
//     magnum's Codex flag of the PR (Magnum.CodexFlags: its kind, Codex
//     when empty; a record that cannot be parsed is a flag), the factory's
//     own mark on the PR's work (fixwork.CodexMark in pr_work.codex_mark),
//     and every task tied to the PR marked never for Codex (pr_links by
//     repository and number, and the PR work's task: registry.PRTasks). A
//     read that fails holds the PR's Codex work this time (a wait, said
//     once), never a failure and never Codex; a PR magnum does not know has
//     no magnum flag, and no Magnum reader reads none. The words of a step
//     it refuses name what keeps the kind off and what lifts each
//     (keepers): `magnum codex-flag clear` lifts magnum's flag, never a
//     task's mark, which stays for good.
//   - The first layer: every place that starts an agent for a PR's work
//     asks it: a fix cycle's local round drops the off kind's roles, its
//     judge giving its place to the watch's judge_fallback of another kind
//     (localRoles, the same filter as a task's round: reviewRoles), and
//     needs you when there is none; a fix, a CI fix, a merge of the parent
//     and autofix are refused, and a queued fix dropped, when the fixer's
//     kind is off (fixerOff). The PR's work is also the work of the PRs it
//     is tied to through its tasks: a task's own PRs, and those of every
//     task the stacks' links reach, both ways, however many links away
//     (taskRefs over linkedTasks, stack_held.go; a fix's: linkedRefs), and
//     the marks of the tasks those links reach, PR or not. So a flag of one
//     of them, or such a mark, refuses a kind at once, before the tick's
//     mark of the task (codexPass), and a Codex role waits while one cannot be
//     read: a task's stage agents (stageCodexOff), its local round's wait
//     (taskRoundOff), its recommendation turn (recommend.go: taskOff,
//     before it begins and while it runs, its card saying why), and, for a
//     published task's PR, its fixer (fixerOff) and its fix round's wait
//     (linkedRoundOff). magnum's own review rounds of the task's PR walk the
//     same links with the same code (internal/factory/stacklink, through
//     internal/factoryread), and flag the PR at once on a linked PR's flag
//     or a linked task's mark; the factory's later request finds the first
//     flag standing.
//   - The second layer: the last step before a pane of the off kind starts
//     refuses it, so a call site that forgets the first fails closed: the
//     runtime's every fixer start, resume, compaction and prompt
//     (runtime.Runtime.GuardFixers: fixerMay, over the linked PRs too), a
//     fix cycle's local round right before it runs (roundOff, then
//     linkedRoundOff), a task's local round at its wait and right before it
//     runs (roundOff over taskRefs: every source, not the task's own mark
//     alone), the runtime's Ask of a recommendation
//     turn (runtime.Runtime.GuardAsks: askMay), the runtime's every step of
//     its own with a stage role on Codex: the watchdog's nudge, resume and
//     fresh session, a lost pane's recovery, RecoverLost, the fresh start of
//     a session that took no prompt and the continuation on a fallback model
//     (runtime.Runtime.GuardStages through mayRestart: stageMay, which marks
//     the task on a refusal; a stage role's compaction is the stage's own
//     Send, after stageCodexOff in the same pass; a turn in flight goes on
//     until the mark quits its session at the stage's next pass, and under a
//     hold no mark comes, so it goes on, a hung one whose climb is held
//     among them, until it ends or the flags read), and the local round's
//     runner (evalrun.LocalCase.PR: magnum's flag).
//   - A refusal of an agent of the PR's work (a fix cycle's local round, a
//     fixer) writes the factory's mark first, then asks magnum to flag the
//     PR (engine.ReqCodexFlag, by "the factory", with the refused kind,
//     role, run and head), its request's id kept in the mark so a restart
//     sends none twice, and only then ends the round, which runs again once
//     without the refused kind (refusedLocal, fix_local.go's rerunLocal). A
//     mark the registry does not take ends nothing: the round stays
//     undecided, so its loop holds the PR and runs nothing on it, the next
//     tick decides it again (fail closed), and magnum is asked to flag the
//     PR meanwhile once per daemon start (askUnmarked: the request's id in
//     memory, the mark's once it is written). The mark does
//     not depend on the loop being alive: a loop that ends, or that you
//     stop, with such a round undecided marks it at its end (stopFixRound:
//     markEnded), and one the registry still does not take leaves the
//     round's review cycle open, which each tick reads (markRefusedRounds)
//     until the mark is written and the cycle ends. The
//     mark goes once magnum's flag of the PR reads back: from then on
//     magnum's flag rules, and `magnum codex-flag clear` lifts it. A
//     request magnum refused keeps the mark, and the work needs you.
//   - A Codex refusal of a task's own agent (a stage's: codexRefused; a
//     turn on its liaison's row, a recommendation's: codexRefused too; its
//     local round's: roundUndecided) marks the task never for Codex, then
//     asks magnum to flag each PR the task is tied to, once per task and
//     PR, with the refused role, run and head (askTaskFlags: an effect of
//     the task's, its request's id the effect's result, so a restart sends
//     none twice), so magnum's own reviews of the PR never meet Codex
//     again; it raises no alert of its own, and a task with no PR asks
//     nothing until it publishes one: a task so marked asks magnum to flag
//     the PR it publishes, before it is published (askPublishedFlag, no
//     role or run). The ask stays begun until magnum answered it: magnum's
//     answer that it does not know the PR yet (its poll records the PR
//     after the publish opened it) sends it again once magnum's registry
//     has the PR (tendTaskFlags), which magnum's first round of the PR
//     waits its push quiet period after. A later `magnum codex-flag clear`
//     stands: an ask once taken is never sent again, and the task's own
//     mark keeps Codex off the factory's work on the PR for good.
//   - A task stacked on a task marked never for Codex (stack.go:
//     stackMark), or whose branch merged such a task's head (held.json,
//     stack_held.go, kept whatever stack it has since), gets the same mark
//     of its own, through markCodexNever, at the stack, at each tick before
//     the tasks are read (markStacked, in any state of the task), and at
//     its pass when that task was marked in that tick, which then ends the
//     pass: it holds the code Codex refused, and no pass runs on a copy of
//     it read before the mark. Its Codex sessions end (its stage's run is
//     rebuilt with the mark), and a PR it has is asked for as above
//     (askTaskFlags; askPublishedFlag at its publish): no second mark, the
//     pr_links of its own PRs join it to them.
//   - Any mark of a task (its own refusal, its flagged PR, a task whose code
//     it holds) cancels its local round in flight that runs a Codex role
//     (cancelCodexRound, review.go): it runs again in its cycle without
//     Codex.
//   - Each tick (codexPass), before anything starts: the tasks tied to a
//     flagged or marked PR are marked never for Codex (markCodexNever), then
//     the tasks stacked on a marked task (markStacked), the marks' requests
//     and the tasks' are sent or read, and a fix cycle's
//     local round that runs a role of a kind that went off since it started
//     is cancelled: it runs again without that kind, as its one rerun
//     (fix_local.go: offRerun).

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

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/factory/stacklink"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// codexFlagBy is who the factory's request to flag a PR names
// (engine.CodexFlagPayload.By).
const codexFlagBy = "the factory"

// prOff is what keeps an agent kind off PR ref's work (prOffOf): magnum's
// flag of the PR, the factory's own mark on its work, the keys of the tasks
// tied to it marked never for Codex, and why that could not all be read
// ("" for read: unread holds the PR's Codex work this time).
type prOff struct {
	ref    PRRef
	flag   *engine.CodexFlag
	mark   *fixwork.CodexMark
	tasks  []string
	unread string
}

// kinds are the agent kinds that never work on the PR again: the flag's
// (Codex when it names none), the mark's, and Codex for a task's mark.
func (o prOff) kinds() []string {
	var out []string
	add := func(k string) {
		if k = cmp.Or(k, config.KindCodex); !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	if o.flag != nil {
		add(o.flag.Kind)
	}
	if o.mark != nil {
		add(o.mark.Kind)
	}
	if len(o.tasks) > 0 {
		add(config.KindCodex)
	}
	return out
}

// off reports whether kind never works on the PR again.
func (o prOff) off(kind string) bool { return slices.Contains(o.kinds(), kind) }

// of is o narrowed to what keeps kind off the PR's work: magnum's flag and
// the factory's mark when they name kind (Codex when they name none), and
// the tasks' marks for Codex.
func (o prOff) of(kind string) prOff {
	k := prOff{ref: o.ref, unread: o.unread}
	if o.flag != nil && cmp.Or(o.flag.Kind, config.KindCodex) == kind {
		k.flag = o.flag
	}
	if o.mark != nil && cmp.Or(o.mark.Kind, config.KindCodex) == kind {
		k.mark = o.mark
	}
	if kind == config.KindCodex {
		k.tasks = o.tasks
	}
	return k
}

// keepers say what keeps the kind off the PR's work, each with what lifts
// it: magnum's flag, which `magnum codex-flag clear` lifts (said only when
// the flag names no fallback judge, as with one the PR's reviews go on and
// nothing asks for a clear); the factory's
// own mark on the PR's work, which goes once magnum's flag of the PR reads
// back (one whose request magnum refused, once `magnum codex-flag set`
// flags the PR); and the mark never for Codex of a task tied to the PR,
// which stays for good and which clear does not lift. Nothing promises
// that clear lifts a mark it does not.
func (o prOff) keepers() string {
	label := prLabel(o.ref)
	var out []string
	switch {
	case o.flag != nil && o.flag.Fallback != "":
		out = append(out, "magnum's flag keeps it off")
	case o.flag != nil:
		out = append(out, "magnum's flag keeps it off (`magnum codex-flag clear "+label+"` lifts that flag)")
	}
	switch {
	case o.mark != nil && o.mark.Refused != "":
		out = append(out, "the factory's own mark on the PR's work keeps it off: magnum did not flag the PR ("+o.mark.Refused+
			"), and the mark goes once `magnum codex-flag set "+label+"` flags it")
	case o.mark != nil:
		out = append(out, "the factory's own mark on the PR's work keeps it off until magnum's flag of the PR reads back")
	}
	switch len(o.tasks) {
	case 0:
	case 1:
		out = append(out, "the mark never for Codex of "+o.tasks[0]+", a task tied to the PR, keeps it off for good (`magnum codex-flag clear` "+
			"does not lift it)")
	default:
		out = append(out, "the marks never for Codex of "+strings.Join(o.tasks, ", ")+", tasks tied to the PR, keep it off for good "+
			"(`magnum codex-flag clear` does not lift them)")
	}
	return strings.Join(out, "; ")
}

// held reports whether the PR's work of kind waits: whether the PR is
// flagged could not be read, and a flag that cannot be read counts as
// Codex's (engine.UnreadableCodexFlag), so Codex waits and another kind
// goes on.
func (o prOff) held(kind string) bool {
	return o.unread != "" && kind == config.KindCodex && !o.off(kind)
}

// short is the PR's flag in one cell, in engine.CodexFlag's words: magnum's
// flag's own (Short: "Codex flagged · judge claude-judge"), else the
// factory's ("Codex flagged by the factory · judge claude-judge", fallback
// being the judge that takes the flagged judge's place, "" for none); ""
// when the PR is not flagged.
func (o prOff) short(fallback string) string {
	switch {
	case o.flag != nil:
		return o.flag.Short()
	case o.mark != nil:
		return markShort(o.mark.Kind, fallback)
	case len(o.tasks) > 0:
		return markShort(config.KindCodex, fallback)
	}
	return ""
}

// words says what the flag means for the PR's reviews under cfg: held is
// the flag in one cell when no judge of another kind takes them over, else
// note names who does ("Claude reviews this one"). magnum's flag rules by
// its own fallback judge (engine.CodexFlag.Held: none once that one refused
// the PR too), a mark of the factory's by the watch's.
func (o prOff) words(cfg *config.Config) (held, note string) {
	if o.flag != nil {
		if f, holds := o.flag.Held(cfg); holds {
			return f.Short(), ""
		}
		return "", o.flag.JudgeNote(cfg)
	}
	if name := fallbackName(cfg, o.ref.Repo, o); name != "" {
		return "", engine.CodexFlag{Kind: cmp.Or(o.kinds()...), Fallback: name}.JudgeNote(cfg)
	}
	return o.short(""), ""
}

// rowWords is words for the factory screen's row (PRState.CodexFlag).
func (o prOff) rowWords(cfg *config.Config) string {
	held, note := o.words(cfg)
	return cmp.Or(held, note)
}

// markShort is the factory's flag of a PR in one cell: kind's provider
// flagged by the factory, with the judge that takes its place.
func markShort(kind, fallback string) string {
	who := agents.KindName(cmp.Or(kind, config.KindCodex))
	if fallback == "" {
		return who + " flagged by the factory · no judge of another kind"
	}
	return who + " flagged by the factory · judge " + fallback
}

// flagFor is ref's flag among flags (Magnum.CodexFlags'), its repository's
// name compared case aside, as magnum's registry and pr_links compare it.
func flagFor(flags map[PRRef]engine.CodexFlag, ref PRRef) (engine.CodexFlag, bool) {
	if f, ok := flags[ref]; ok {
		return f, true
	}
	for r, f := range flags {
		if r.Number == ref.Number && strings.EqualFold(r.Repo, ref.Repo) {
			return f, true
		}
	}
	return engine.CodexFlag{}, false
}

// prOffOf reads what keeps an agent kind off PR ref's work now (the file's
// doc): magnum's flag of the PR (Deps.Magnum; none without one), the
// factory's own mark on its work and the tasks tied to it marked never for
// Codex. A read that fails says why in unread.
func (e *Engine) prOffOf(ctx context.Context, ref PRRef) prOff {
	o := prOff{ref: ref}
	var why []string
	cause := func(what string, err error) {
		why = append(why, what+": "+textx.Clip(textx.FirstLine(scrub.Text(err.Error())), 200))
	}
	if e.d.Magnum != nil {
		flags, err := e.d.Magnum.CodexFlags(ctx, []PRRef{ref})
		if err != nil {
			cause("magnum's registry", err)
		} else if f, ok := flagFor(flags, ref); ok {
			if held, ok := f.Held(e.cfg); ok {
				f = held // without a fallback judge that is gone from the config
			}
			o.flag = &f
		}
	}
	w, err := e.reg.PRWorkOf(ctx, ref.Repo, ref.Number)
	switch {
	case errors.Is(err, registry.ErrNotFound):
	case err != nil:
		cause("the factory's registry", err)
	default:
		o.mark = w.CodexMark
	}
	ts, err := e.reg.PRTasks(ctx, ref.Repo, ref.Number)
	if err != nil {
		cause("the factory's registry", err)
	}
	for _, t := range ts {
		if t.CodexNever {
			o.tasks = append(o.tasks, TaskKey(t))
		}
	}
	o.unread = strings.Join(why, "; ")
	return o
}

// otherJudgeOf is watch w's judge_fallback in cfg when it is an agent of
// a kind not in avoid: the judge that takes the place of a judge of such a
// kind.
func otherJudgeOf(cfg *config.Config, w *config.Watch, avoid ...string) (config.Role, bool) {
	if cfg == nil {
		return config.Role{}, false
	}
	fb, ok := cfg.JudgeFallbackFor(w)
	return fb, ok && fb.IsAgent() && !slices.Contains(avoid, fb.AgentKind())
}

// fallbackName is the judge in cfg that takes the place of a judge of a
// kind o keeps off PR work of repository repo (otherJudgeOf), "" for none.
func fallbackName(cfg *config.Config, repo string, o prOff) string {
	if cfg == nil {
		return ""
	}
	if fb, ok := otherJudgeOf(cfg, cfg.WatchFor(repo), o.kinds()...); ok {
		return fb.Name
	}
	return ""
}

// refusal is why role, of a kind o keeps off the PR, does not work on it:
// the flag named in its words, then what keeps the role's kind off and
// what lifts each (keepers, of what keeps that kind off alone).
func (e *Engine) refusal(o prOff, role config.Role) string {
	return role.Name + " " + e.offWords(o, role.AgentKind())
}

// offWords are refusal's words after the role's name: "runs on Codex, and
// example/shop#7 is flagged (…): Codex never works on it again", then what
// keeps kind off and what lifts each.
func (e *Engine) offWords(o prOff, kind string) string {
	k, who := o.of(kind), agents.KindName(kind)
	s := fmt.Sprintf("runs on %s, and %s is flagged (%s): %s never works on it again", who, prLabel(o.ref),
		k.short(fallbackName(e.cfg, o.ref.Repo, o)), who)
	if why := k.keepers(); why != "" {
		s += "; " + why
	}
	return s
}

// heldWords is what a step of kind waits for while whether the PR is
// flagged cannot be read (o.held).
func heldWords(o prOff) string {
	return "whether Codex flagged " + prLabel(o.ref) + " cannot be read (" + o.unread + "): its Codex work waits until it can"
}

// localRoles are the roles round `round` of a local review of watch w runs
// (a task's: reviewRoles; a fix cycle's: fixRoles): the watch's review
// roles, without [factory.local_review] later_without after round 1, and
// none of a kind in off. A judge of such a kind gives its place to the
// watch's judge_fallback of a kind not in off (otherJudge); gone names it
// when there is none, and the round cannot run. In a second opinion
// (second) the fallback takes a Codex judge's place too, and the Codex
// reviewers stay (secondRound drops a judge it cannot replace before).
func (e *Engine) localRoles(w *config.Watch, round int, off []string, second bool) (roles []string, gone string) {
	avoid := slices.Clone(off)
	if second {
		avoid = append(avoid, config.KindCodex)
	}
	for _, r := range e.cfg.RolesFor(w) {
		if round > 1 && slices.ContainsFunc(e.cfg.Factory.LocalReview.LaterWithout, r.Matches) {
			continue
		}
		dropped := slices.Contains(off, r.AgentKind())
		if dropped || (second && r.Judge && r.AgentKind() == config.KindCodex) {
			if !r.Judge {
				continue // the kind never sees the change again
			}
			fb, ok := e.otherJudge(w, avoid...)
			switch {
			case ok:
				r = fb
			case dropped:
				return nil, r.Name
			}
		}
		if !slices.Contains(roles, r.Name) {
			roles = append(roles, r.Name)
		}
	}
	return roles, ""
}

// fixerOff says why the fixer role does not start on PR ref's work, its
// kind off it or off a PR the work is tied to through its tasks
// (linkedRefs), the flag's words, or what it waits for while that cannot be
// read (hold, the PR's own first); both "" when it may start. The asks of
// a fix, a CI fix, a merge of the parent and autofix (fixWorkAskable), a
// queued fix's start (startFix) and the runtime's last check (fixerMay)
// ask it before anything is queued, claimed or sent.
func (e *Engine) fixerOff(ctx context.Context, ref PRRef, role config.Role) (why, hold string) {
	kind := role.AgentKind()
	linked, marked, err := e.linkedRefs(ctx, ref)
	for _, r := range append([]PRRef{ref}, linked...) {
		switch o := e.prOffOf(ctx, r); {
		case o.off(kind):
			return e.refusal(o, role), ""
		case o.held(kind) && hold == "":
			hold = heldWords(o)
		}
	}
	if kind == config.KindCodex && len(marked) > 0 {
		return role.Name + " runs on Codex, and " + linkedMarked(prLabel(ref), marked[0]), ""
	}
	if hold == "" && err != nil && kind == config.KindCodex {
		hold = linkedUnread(ref, err)
	}
	return "", hold
}

// linkedRefs are the PRs the work on PR ref is tied to besides ref: the
// PRs of each task tied to ref (registry.PRTasks: its pr_links row, its PR
// work's task) and of every task a stack links such a task to (taskRefs),
// each once; marked are the keys of the tasks those links reach that are
// marked never for Codex, PR or not. A published stacked task's PR holds
// the code of the tasks it is linked to, so their flags and marks keep
// Codex off its fixer and its fix rounds at once, not only once the tick
// marks the task. A read that fails is err, and the Codex work waits
// (linkedUnread).
func (e *Engine) linkedRefs(ctx context.Context, ref PRRef) (out []PRRef, marked []string, err error) {
	l, err := stacklink.Linked(ctx, e.links(), stacklink.PR{Repo: ref.Repo, Number: ref.Number})
	if err != nil {
		return nil, nil, err
	}
	return prRefsOf(l.PRs), taskKeys(l.Marked), nil
}

// prRefsOf are the PRs of stacklink's walk as the factory names them.
func prRefsOf(prs []stacklink.PR) []PRRef {
	out := make([]PRRef, 0, len(prs))
	for _, p := range prs {
		out = append(out, PRRef{Repo: p.Repo, Number: p.Number})
	}
	return out
}

// taskKeys are the keys of tasks, each once.
func taskKeys(ts []stacklink.Task) []string {
	var keys []string
	for _, t := range ts {
		if !slices.Contains(keys, t.Key) {
			keys = append(keys, t.Key)
		}
	}
	return keys
}

// linkedMarked is why Codex never works on of (a task's key, or a PR's
// label) again: key, a task the stacks' links reach from it, is marked
// never for Codex, so of holds code Codex refused or was kept off.
func linkedMarked(of, key string) string {
	return key + ", a task a stack links " + of + " to, is marked never for Codex: Codex never works on " + of + " again"
}

// markedRoundOff is why a local round with roles of the work of of may not
// run now for a task the links reach that is marked never for Codex
// (marked, taskRefs' or linkedRefs'): it runs a Codex role; "" when it does
// not, or none is marked. The tick marks the task (markStacked), and the
// round runs without Codex.
func (e *Engine) markedRoundOff(of string, marked, roles []string) string {
	if len(marked) == 0 || !e.runsCodex(roles) {
		return ""
	}
	return "the round runs Codex, and " + linkedMarked(of, marked[0])
}

// linkedUnread is what Codex work on PR ref waits for while the PRs its
// tasks are linked to cannot be read (linkedRefs failed with err), in
// refsUnreadWords' words.
func linkedUnread(ref PRRef, err error) string {
	return "whether Codex may work on the PRs linked to " + prLabel(ref) + " cannot be read" + refsUnreadWords(err)
}

// refsUnreadWords say why the PRs a work is tied to cannot be read (err)
// and what its Codex work waits for: a held.json on the stacks' links names
// its task and file, and moving the file aside lifts the hold
// (stacklink.HeldUnreadError); any other failure is the factory's registry's.
func refsUnreadWords(err error) string {
	clip := func(err error) string { return textx.Clip(textx.FirstLine(scrub.Text(err.Error())), 200) }
	if h, ok := errors.AsType[stacklink.HeldUnreadError](err); ok {
		return ": " + clip(h) + "; " + heldWaitWords
	}
	return " (the factory's registry: " + clip(err) + "): its Codex work waits until it can"
}

// linkedRoundOff is why a fix cycle's local round with roles on PR ref may
// not run now for a PR the work is tied to through its tasks (refsOff over
// linkedRefs; the PR's own is roundOff's), or for a task those links reach
// marked never for Codex (markedRoundOff), or of Codex while those cannot
// be read (linkedUnread); "" when it may. refs, marked and err are
// linkedRefs' answer, read on the loop.
func (e *Engine) linkedRoundOff(ctx context.Context, ref PRRef, refs []PRRef, marked []string, err error, roles []string) string {
	if err != nil {
		if e.runsCodex(roles) {
			return linkedUnread(ref, err)
		}
		return ""
	}
	return cmp.Or(e.markedRoundOff(prLabel(ref), marked, roles), e.refsOff(ctx, refs, roles))
}

// fixerMay is the runtime's last check before the fixer of PR work work
// starts, resumes, is compacted or gets a prompt (runtime.FixerGuard, which
// New gives the runtime): nil when role may work on the PR, a
// *runtime.WaitError while that cannot be read (the step waits, as for a
// pause), and an error naming the flag when its kind is off the PR's work
// or off a PR the work is tied to through its tasks (fixerOff).
func (e *Engine) fixerMay(ctx context.Context, work int64, role config.Role) error {
	w, err := e.reg.PRWorkByID(ctx, work)
	if err != nil {
		return &runtime.WaitError{Who: "codex flag", What: "the PR work's row cannot be read (" + textx.Clip(textx.FirstLine(err.Error()), 200) +
			"): whether its fixer may work on the PR is not known"}
	}
	switch why, hold := e.fixerOff(ctx, PRRef{Repo: w.Repo, Number: w.Number}, role); {
	case why != "":
		return errors.New(why)
	case hold != "":
		return &runtime.WaitError{Who: "codex flag", What: hold}
	}
	return nil
}

// taskOff says why role, as task t runs it (Runtime.RunsAs), does not work
// for the task: Codex on a task marked never for Codex, or a kind off a PR
// the task is tied to (taskRefs; prOffOf: magnum's flag, the factory's mark
// on the PR's work, another task's mark), the flag's words. hold is what a
// Codex role waits for while that cannot be read (prOff.held); both "" when
// it may work. A recommendation turn asks it before it begins and while it
// runs (askOff, turnOff), and the runtime's Ask asks it last (askMay).
func (e *Engine) taskOff(ctx context.Context, t registry.Task, role config.Role) (why, hold string) {
	kind := role.AgentKind()
	if kind == config.KindCodex && t.CodexNever {
		return "it runs on Codex, which never works on " + TaskKey(t) + " again: the task's mark never for Codex stays for good", ""
	}
	refs, marked, err := e.taskRefs(ctx, t)
	if err != nil {
		if kind != config.KindCodex {
			return "", "" // a flag that cannot be read is Codex's (prOff.held)
		}
		return "", refsUnread(t, err)
	}
	if kind == config.KindCodex && len(marked) > 0 {
		return "it runs on Codex, and " + linkedMarked(TaskKey(t), marked[0]), ""
	}
	for _, ref := range refs {
		switch o := e.prOffOf(ctx, ref); {
		case o.off(kind):
			return "it " + e.offWords(o, kind), ""
		case o.held(kind):
			hold = heldWords(o)
		}
	}
	return "", hold
}

// taskRefs are the PRs task t's work is tied to (stacklink.Refs): its own, and
// those of every task the stacks' links reach from it, either way and
// however many links away (linkedTasks, stack_held.go: a flag of A's PR is
// a flag of the code B holds, and B's PR opens on A's branch), so a linked
// task's flagged PR refuses Codex to t at once, and holds it while that
// cannot be read, as t's own PR does. marked are the keys of the tasks the
// links reach that are marked never for Codex, PR or not: their code is in
// t's branch too, so Codex is refused to t at once, before the tick's mark
// of it (markStacked marks it from a marked task one link away).
func (e *Engine) taskRefs(ctx context.Context, t registry.Task) (refs []PRRef, marked []string, err error) {
	prs, ts, err := stacklink.Refs(ctx, e.links(), registry.LinkTask(t))
	if err != nil {
		return nil, nil, err
	}
	return prRefsOf(prs), taskKeys(ts), nil
}

// taskRoundOff is why a local round with roles of task t may not run now:
// one of its roles is off a PR its work is tied to, its own or a linked
// task's (refsOff over taskRefs), or of Codex while a task the links reach
// is marked never for Codex (markedRoundOff) or while those PRs cannot be
// read (refsUnread); "" when it may.
func (e *Engine) taskRoundOff(ctx context.Context, t registry.Task, roles []string) string {
	refs, marked, err := e.taskRefs(ctx, t)
	if err != nil {
		if e.runsCodex(roles) {
			return refsUnread(t, err)
		}
		return ""
	}
	return cmp.Or(e.markedRoundOff(TaskKey(t), marked, roles), e.refsOff(ctx, refs, roles))
}

// refsUnread is what Codex work of task t waits for while the PRs its work
// is tied to cannot be read (taskRefs failed with err: the factory's
// registry, or a held.json on the way), in refsUnreadWords' words.
func refsUnread(t registry.Task, err error) string {
	return "whether Codex may work on the PRs of " + TaskKey(t) + " cannot be read" + refsUnreadWords(err)
}

// refsOff is why a local round with roles of task t's work may not run now
// (roundOff over each PR of refs, taskRefs: its own and its linked tasks'):
// one of its roles is of a kind off one of them, or of Codex while that
// cannot be read; "" when it may.
func (e *Engine) refsOff(ctx context.Context, refs []PRRef, roles []string) string {
	for _, ref := range refs {
		if why := e.roundOff(ctx, ref.Repo, ref.Number, roles); why != "" {
			return why
		}
	}
	return ""
}

// waitCodexFlag is the WaitsWho of a task whose Codex work waits while
// whether a PR its work is tied to is flagged cannot be read
// (stageCodexOff).
const waitCodexFlag = "codex flag"

// stageCodexOff is the agents stage's check before it starts or prompts a
// Codex role of run for task t (runTurn): a PR the task's work is tied to,
// its own or a linked task's (taskRefs), off Codex now (magnum's flag, the
// factory's mark, another task's mark) marks the task (markCodexNever,
// which drops the run: the next pass runs the roles as their fallbacks),
// and while whether it is cannot be read the stage waits, naming the PR,
// as that PR's own work does. The tick's codexPass marks the task too, but
// only at its next tick and only while magnum's flags read; this holds in
// between. stop reports that the pass ends here. A pass the check lets go
// on ends the task's wait on it (waitCodexFlag), in *tp too: neither a
// launch (heldWait) nor a pass that prompted (agentWait) ends that wait.
func (e *Engine) stageCodexOff(ctx context.Context, tp *registry.Task, run *agentsRun) (stop bool, err error) {
	t := *tp
	// A task marked already: its run quits its Codex sessions and runs their fallbacks (quitCodex).
	if i := slices.IndexFunc(run.roles, func(r *stageRole) bool { return r.runAs.AgentKind() == config.KindCodex }); i >= 0 && !t.CodexNever {
		role := run.roles[i].runAs
		switch why, hold := e.taskOff(ctx, t, role); {
		case why != "":
			return true, e.markCodexNever(ctx, t, fmt.Sprintf("%s's %s %s", TaskKey(t), role.Name, strings.TrimPrefix(why, "it ")))
		case hold != "":
			e.waitOn(ctx, t, waitCodexFlag, hold)
			return true, heldError{who: waitCodexFlag, what: hold}
		}
	}
	if t.WaitsWho == waitCodexFlag {
		e.waitOn(ctx, t, "", "")
		tp.WaitsWho, tp.WaitsWhat = "", ""
	}
	return false, nil
}

// stageMay is the runtime's last check before it restarts, resumes,
// recovers, nudges or continues on its own a stage role of task t that runs
// on Codex (role, as the task runs it; runtime.StageGuard, which New gives
// the runtime, and which mayRestart asks): the watchdog's climb, a lost
// pane's recovery, RecoverLost and the continuation on a fallback model put
// Codex to work with no pass of the stage, so they ask the stage's own
// check (taskOff, as stageCodexOff does). A kind off the task's work marks
// the task (markCodexNever, which drops the stage's run: its next pass runs
// the role as its fallback and quits its Codex session) and refuses the
// step; while that cannot be read the step waits, naming what it waits for,
// and a recovery stays due. A Codex turn already in flight goes on until
// the mark quits its session at the stage's next pass, not at once; under a
// hold no mark comes, so it goes on (a hung one whose climb is held among
// them) until it ends or the flags read.
func (e *Engine) stageMay(ctx context.Context, t registry.Task, role config.Role) error {
	if role.AgentKind() != config.KindCodex {
		return nil
	}
	switch why, hold := e.taskOff(ctx, t, role); {
	case why != "":
		if err := e.markCodexNever(ctx, t, fmt.Sprintf("%s's %s %s", TaskKey(t), role.Name, strings.TrimPrefix(why, "it "))); err != nil {
			e.log.Warn("codex flag: mark a task whose Codex role the runtime would restart; the tick marks it", "task", t.ID, "err", err)
		}
		return errors.New(why)
	case hold != "":
		return &runtime.WaitError{Who: waitCodexFlag, What: hold}
	}
	return nil
}

// offForTask is a role that does not work for a task, its kind off the
// task's work (taskOff): its words, "<role> is off for this task (<why>)",
// are the recommendation card's after "no recommendation: ".
type offForTask struct{ role, why string }

func (o *offForTask) Error() string { return o.role + " is off for this task (" + o.why + ")" }

// askMay is the runtime's last check before Ask starts role (as task t runs
// it) for the task (runtime.AskGuard, which New gives the runtime): nil when
// it may, a *runtime.WaitError while that cannot be read, and an
// *offForTask when its kind is off the task's work (taskOff).
func (e *Engine) askMay(ctx context.Context, t registry.Task, role config.Role) error {
	switch why, hold := e.taskOff(ctx, t, role); {
	case why != "":
		return &offForTask{role: role.Name, why: why}
	case hold != "":
		return &runtime.WaitError{Who: "codex flag", What: hold}
	}
	return nil
}

// roundOff is why a local round with roles, of PR number of repo's work
// (a fix cycle's, or a task's of its published PR), may not run now: one of
// its roles is of a kind off the PR's work (the flag's words), or of Codex
// while whether the PR is flagged cannot be read; "" when it may, and for a
// round of no PR (number 0). A fix round's last step before it runs
// (launchFixRound), a task's round's wait (reviewWait) and its last step
// (launchRound), and the tick's look at the fix rounds in flight
// (cancelOffRounds) ask it.
func (e *Engine) roundOff(ctx context.Context, repo string, number int, roles []string) string {
	if number <= 0 {
		return ""
	}
	o := e.prOffOf(ctx, PRRef{Repo: repo, Number: number})
	for _, name := range roles {
		r, ok := e.cfg.RoleByNameOrAlias(nil, name)
		if !ok {
			continue
		}
		switch kind := r.AgentKind(); {
		case o.off(kind):
			return e.refusal(o, r)
		case o.held(kind):
			return heldWords(o)
		}
	}
	return ""
}

// refusedWords are the words of a round or an agent of a PR's work that
// kind's provider refused: the PR is flagged, and kind never works on it
// again.
func refusedWords(kind string) string {
	who := agents.KindName(cmp.Or(kind, config.KindCodex))
	return who + " refused the review as a cybersecurity risk: the PR is flagged, and " + who + " never works on it again"
}

// markCodex keeps the factory's own mark m on PR work w (the first one
// stands: registry.MarkCodex) and asks magnum to flag the PR unless the
// mark's request went out already (askCodexFlag): the mark is written
// first, so a request that cannot be sent goes out at a later tick
// (tendCodexMarks), and none is sent twice; a request this daemon sent
// while the mark could not be written (askUnmarked) is the mark's. An
// error is a mark that could not be written: nothing else happened.
func (e *Engine) markCodex(ctx context.Context, w registry.PRWork, m fixwork.CodexMark) error {
	if id := e.flagAsked[w.ID]; id != 0 && m.Request == 0 {
		m.Request = id
	}
	cur, written, err := e.reg.MarkCodex(ctx, w.ID, m)
	if err != nil {
		return err
	}
	delete(e.flagAsked, w.ID)
	delete(e.codexAsks, "unmarked:"+strconv.FormatInt(w.ID, 10)) // a later mark that fails is said again
	if written {
		who := agents.KindName(cur.Kind)
		e.event(ctx, w.TaskID, "fix.codex_mark", registry.PhaseInfo, fmt.Sprintf("%s: %s refused %s (run %s at %s): the factory marks the "+
			"PR's work, so %s never works on it again, and asks magnum to flag the PR", workKey(w), who, cmp.Or(cur.Role, "an agent"),
			cmp.Or(cur.Run, "unknown"), textx.ShortSHA(cur.Head), who))
	}
	e.askCodexFlag(ctx, w, cur)
	return nil
}

// askCodexFlag asks magnum to flag PR work w's PR for mark m (its kind,
// role, run and head), once: a mark whose request went out (m.Request)
// asks nothing, and the request's id goes in the mark. A request that
// cannot be written is said once while it fails, and asked again at the
// next tick.
func (e *Engine) askCodexFlag(ctx context.Context, w registry.PRWork, m fixwork.CodexMark) {
	if m.Request != 0 {
		return
	}
	id, err := e.askMagnum(ctx, engine.ReqCodexFlag, codexFlagOf(w, m))
	if err != nil {
		if key := "work:" + strconv.FormatInt(w.ID, 10); !e.codexAsks[key] { // said once while it fails
			e.codexAsks[key] = true
			e.event(ctx, w.TaskID, "fix.codex_mark", registry.PhaseFail, fmt.Sprintf("%s: magnum could not be asked to flag the PR (%s): "+
				"the factory's mark keeps %s off its work, and it asks again at its next ticks", workKey(w), textx.Clip(textx.FirstLine(err.Error()), 200),
				agents.KindName(m.Kind)))
		}
		return
	}
	delete(e.codexAsks, "work:"+strconv.FormatInt(w.ID, 10))
	m.Request = id
	if err := e.reg.SetCodexMark(ctx, w.ID, &m); err != nil {
		e.log.Warn("fix lane: record the request of a Codex mark", "work", w.ID, "request", id, "err", err)
	}
	e.event(ctx, w.TaskID, "fix.codex_mark", registry.PhaseInfo, fmt.Sprintf("%s: magnum was asked to flag the PR (magnum request %d)",
		workKey(w), id))
}

// codexFlagOf is the request that asks magnum to flag PR work w's PR for
// mark m: by "the factory", with the refused kind, role, run and head.
func codexFlagOf(w registry.PRWork, m fixwork.CodexMark) engine.CodexFlagPayload {
	return engine.CodexFlagPayload{PRTarget: engine.PRTarget{Repo: w.Repo, Number: w.Number}, By: codexFlagBy, Reason: refusedWords(m.Kind),
		Kind: m.Kind, Role: m.Role, Run: m.Run, Head: m.Head}
}

// askUnmarked asks magnum to flag PR work w's PR for mark m, which the
// registry did not take (a refused local round's: refusedLocal, markEnded;
// a refused fixer's: workRefused), once per daemon start (the reviewer's
// item 9): no mark holds the request's id, so it lives in memory
// (flagAsked), and the ticks while the mark fails ask nothing more; magnum
// keeps a PR's first flag, so the next daemon's one request more is
// harmless. The mark, once the registry takes it, keeps this request's id
// (markCodex): no request after it. A request that cannot be written is
// said once while it fails, and asked again at the next tick.
func (e *Engine) askUnmarked(ctx context.Context, w registry.PRWork, m fixwork.CodexMark) {
	if e.flagAsked[w.ID] != 0 {
		return
	}
	key := "unmarked-ask:" + strconv.FormatInt(w.ID, 10)
	id, err := e.askMagnum(ctx, engine.ReqCodexFlag, codexFlagOf(w, m))
	if err != nil {
		if !e.codexAsks[key] { // said once while it fails
			e.codexAsks[key] = true
			e.event(ctx, w.TaskID, "fix.codex_mark", registry.PhaseFail, fmt.Sprintf("%s: magnum is not asked yet to flag the PR while the "+
				"factory's mark cannot be written (%s): the factory asks again at its next ticks", workKey(w),
				textx.Clip(textx.FirstLine(err.Error()), 200)))
		}
		return
	}
	delete(e.codexAsks, key)
	e.flagAsked[w.ID] = id
	e.event(ctx, w.TaskID, "fix.codex_mark", registry.PhaseInfo, fmt.Sprintf("%s: magnum was asked to flag the PR (magnum request %d) while "+
		"the factory's mark cannot be written: this daemon asks it once", workKey(w), id))
}

// effectCodexFlag is the kind of the effect that asks magnum to flag a PR
// of a task marked never for Codex (its own Codex agent refused, a stage's
// or its local round's, or the PR it publishes after such a refusal:
// askTaskFlags), one per task and PR (codexAsk.key): begun before the
// request is written, its request's id noted on it ("magnum request <id>")
// once written, and settled ok once magnum answered it done, so a restart
// sends none twice and reads the answer it waits for. One still begun with
// no note (its request could not be written, or the daemon stopped between
// the two) is sent again at a tick, and one magnum answered failed (it did
// not know the PR yet: its poll records a PR after the publish opened it)
// is sent again once magnum's registry has the PR (tendTaskFlags); magnum
// keeps a PR's first flag. The task's own mark (codex_never) keeps the
// factory's work on the PR off Codex, so the PR's work needs no mark of the
// factory's: the request is for magnum's own reviews of the PR, and makes
// no PR work row.
const effectCodexFlag = "codex_flag"

// codexAsk is one request of a task's to flag one of its PRs: the task, the
// PR, the head the refused agent worked on, and its role and run.
type codexAsk struct {
	task            int64
	ref             PRRef
	head, role, run string
}

// key is the ask's effect key, codex-flag:<task>:<repo>#<number>:<head>:<role>:<run>:
// what a later tick sends again is all in it (the run last, whatever it holds).
func (a codexAsk) key() string {
	return fmt.Sprintf("codex-flag:%d:%s#%d:%s:%s:%s", a.task, a.ref.Repo, a.ref.Number, a.head, a.role, a.run)
}

// parseCodexAsk reads an effect key that codexAsk.key wrote; false for
// another.
func parseCodexAsk(key string) (codexAsk, bool) {
	parts := strings.SplitN(key, ":", 6)
	if len(parts) != 6 || parts[0] != "codex-flag" {
		return codexAsk{}, false
	}
	task, err := strconv.ParseInt(parts[1], 10, 64)
	i := strings.LastIndex(parts[2], "#")
	if err != nil || i < 0 {
		return codexAsk{}, false
	}
	n, err := strconv.Atoi(parts[2][i+1:])
	if err != nil {
		return codexAsk{}, false
	}
	return codexAsk{task: task, ref: PRRef{Repo: parts[2][:i], Number: n}, head: parts[3], role: parts[4], run: parts[5]}, true
}

// same reports whether a and b ask for the same task and PR (the
// repository's name compared case aside).
func (a codexAsk) same(b codexAsk) bool {
	return a.task == b.task && a.ref.Number == b.ref.Number && strings.EqualFold(a.ref.Repo, b.ref.Repo)
}

// askTaskFlags asks magnum to flag each PR task t is tied to (its pr_links
// row and the PR works that name it: registry.TaskPRs) once the task is
// marked never for Codex: after a Codex refusal of the task's own agent
// (role's run, at head), the task marked first, and at the publish of a
// task marked before it had a PR (no role or run, at the published head:
// askPublishedFlag), so magnum's own reviews of the PR never meet Codex:
// once for each task and PR, the first ask's (effectCodexFlag), with no
// alert of its own (the refusal's handling is the task's, as before). A
// task with no PR asks nothing. err joins what could not be read or
// recorded, each also said in a codex_flag event.
func (e *Engine) askTaskFlags(ctx context.Context, t registry.Task, role, run, head string) error {
	var errs []error
	failed := func(what string, err error) {
		errs = append(errs, fmt.Errorf("%s: %w", what, err))
		e.log.Error("a task marked never for Codex: magnum cannot be asked to flag its PRs", "task", t.ID, "role", role, "what", what, "err", err)
		e.event(ctx, t.ID, "codex_flag", registry.PhaseFail, fmt.Sprintf("%s: magnum is not asked to flag the task's PRs, %s (%s)",
			askWhy(role), what, textx.Clip(textx.FirstLine(err.Error()), 200)))
	}
	prs, err := e.reg.TaskPRs(ctx, t.ID)
	if err != nil {
		failed("its PRs cannot be read", err)
		return errors.Join(errs...)
	}
	if len(prs) == 0 {
		return nil
	}
	efs, err := e.reg.EffectsOfKind(ctx, effectCodexFlag)
	if err != nil {
		failed("its requests cannot be read", err)
		return errors.Join(errs...)
	}
	var asked []codexAsk
	for _, ef := range efs {
		if a, ok := parseCodexAsk(ef.Key); ok {
			asked = append(asked, a)
		}
	}
	for _, p := range prs {
		a := codexAsk{task: t.ID, ref: PRRef{Repo: p.Repo, Number: p.Number}, head: head, role: role, run: run}
		if slices.ContainsFunc(asked, a.same) {
			continue // one request for each task and PR: the first ask's
		}
		asked = append(asked, a)
		if _, begun, err := e.reg.BeginEffect(ctx, a.key(), effectCodexFlag, t.ID); err != nil {
			failed("its request for "+prLabel(a.ref)+" cannot be recorded", err)
			continue
		} else if !begun {
			continue
		}
		e.sendCodexAsk(ctx, a)
	}
	return errors.Join(errs...)
}

// askWhy is what a task's request to flag its PR comes from: the refused
// role ("Codex refused fx-cause"), or the task's mark alone for an ask
// that names none (the publish of a task marked before it had a PR).
func askWhy(role string) string {
	if role == "" {
		return "the task is marked never for Codex"
	}
	return "Codex refused " + role
}

// askReason is the reason ask a's request gives magnum, which its flag
// keeps as its detail.
func (a codexAsk) askReason() string {
	if a.role == "" {
		return fmt.Sprintf("the factory's task %d is marked never for Codex: Codex refused its work as a cybersecurity risk", a.task)
	}
	return fmt.Sprintf("Codex refused %s of the factory's task %d as a cybersecurity risk", a.role, a.task)
}

// askedRequest is the id of magnum's request an ask's effect noted
// ("magnum request <id>": sendCodexAsk); false for none.
func askedRequest(result string) (int64, bool) {
	s, ok := strings.CutPrefix(result, "magnum request ")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0
}

// askPublishedFlag asks magnum to flag the PR task id published at sha
// when the task is marked never for Codex (its row read again, so a mark
// that came after the pass read the task counts): askTaskFlags with no
// refused role or run, the refusal having come before the PR, so magnum's
// own reviews of a PR whose work Codex refused never run Codex on it. It
// is asked before the task is published (finishPublish), so a pass that
// fails here runs again; magnum's answer that it does not know the PR yet
// (its poll records the PR after the publish opened it) sends the request
// again once magnum's registry has the PR (tendTaskFlags), before magnum's
// first round of it, which waits its push quiet period from then.
func (e *Engine) askPublishedFlag(ctx context.Context, id int64, sha string) error {
	t, err := e.reg.TaskByID(ctx, id)
	if err != nil {
		return fmt.Errorf("read the task's mark never for Codex: %w", err)
	}
	if !t.CodexNever {
		return nil
	}
	return e.askTaskFlags(ctx, t, "", "", sha)
}

// sendCodexAsk writes ask a's request to magnum (engine.ReqCodexFlag, by
// "the factory", with the refused role, run and head) and notes its id on
// the ask's effect, which stays begun until magnum's answer reads back
// (tendTaskFlags); a build that reads no answer of magnum's (no
// Deps.Fixes) settles it ok at once. A request that cannot be written
// leaves the effect begun with no note, is said once while it fails, and
// goes out at a later tick.
func (e *Engine) sendCodexAsk(ctx context.Context, a codexAsk) {
	key := a.key()
	id, err := e.askMagnum(ctx, engine.ReqCodexFlag, engine.CodexFlagPayload{PRTarget: engine.PRTarget{Repo: a.ref.Repo, Number: a.ref.Number},
		By: codexFlagBy, Reason: a.askReason(), Kind: config.KindCodex, Role: a.role, Run: a.run, Head: a.head})
	if err != nil {
		if !e.codexAsks[key] { // said once while it fails
			e.codexAsks[key] = true
			e.event(ctx, a.task, "codex_flag", registry.PhaseFail, fmt.Sprintf("magnum could not be asked to flag %s, a PR of the task (%s): the "+
				"task's mark keeps Codex off the factory's work on it, and the factory asks again at its next ticks", prLabel(a.ref),
				textx.Clip(textx.FirstLine(err.Error()), 200)))
		}
		return
	}
	delete(e.codexAsks, key)
	req := fmt.Sprintf("magnum request %d", id)
	if e.d.Fixes == nil {
		err = e.reg.EndEffect(ctx, key, registry.EffectOK, req)
	} else {
		err = e.reg.NoteEffect(ctx, key, req)
	}
	if err != nil {
		e.log.Warn("codex flag: record the request of a task's PR; a tick sends it again, and magnum keeps the PR's first flag", "task", a.task,
			"request", id, "err", err)
	}
	e.event(ctx, a.task, "codex_flag", registry.PhaseInfo, fmt.Sprintf("%s of the task: magnum was asked to flag its PR %s "+
		"(magnum request %d), so magnum's own reviews of the PR never run Codex again", askWhy(a.role), prLabel(a.ref), id))
}

// tendTaskFlags tends each task's request to flag a PR whose effect is
// still begun (sendCodexAsk): one with no request noted (it could not be
// written, or the daemon stopped before the note) is sent; one whose
// request magnum answered done is settled ok; one magnum answered failed,
// or no longer holds (it did not know the PR yet: its poll records a PR
// after the publish opened it; or the request expired while magnum was
// down), is sent again once magnum's registry has the PR (magnumHas), said
// once while it lasts, so magnum's flag lands before its first round of
// the PR; a pending request, or an answer that cannot be read, waits for a
// later tick.
func (e *Engine) tendTaskFlags(ctx context.Context) {
	efs, err := e.reg.OpenEffects(ctx)
	if err != nil {
		e.log.Warn("codex flag: read the tasks' requests to flag their PRs", "err", err)
		return
	}
	var again []codexAsk
	for _, ef := range efs {
		a, ok := parseCodexAsk(ef.Key)
		if !ok || ef.Kind != effectCodexFlag {
			continue
		}
		id, noted := askedRequest(ef.Result)
		if !noted || e.d.Fixes == nil {
			e.sendCodexAsk(ctx, a)
			continue
		}
		ans, err := e.d.Fixes.MagnumAnswer(ctx, id)
		switch {
		case err != nil, !ans.Gone && ans.State == store.RequestPending:
			continue // read again next tick
		case !ans.Gone && ans.State == store.RequestDone:
			if err := e.reg.EndEffect(ctx, ef.Key, registry.EffectOK, ef.Result); err != nil {
				e.log.Warn("codex flag: settle the request of a task's PR magnum took; read again next tick", "task", a.task, "request", id, "err", err)
				continue
			}
			delete(e.codexAsks, "answer:"+ef.Key)
			e.event(ctx, a.task, "codex_flag", registry.PhaseOK, fmt.Sprintf("magnum took the request to flag %s (magnum request %d): its own "+
				"reviews of the PR run no Codex from now on", prLabel(a.ref), id))
			continue
		}
		if !e.codexAsks["answer:"+ef.Key] { // said once while it lasts
			e.codexAsks["answer:"+ef.Key] = true
			why := "magnum's requests table no longer holds it"
			if !ans.Gone {
				why = cmp.Or(textx.Clip(textx.FirstLine(ans.Answer), 200), "magnum gave no words")
			}
			e.event(ctx, a.task, "codex_flag", registry.PhaseInfo, fmt.Sprintf("magnum has not flagged %s yet (magnum request %d: %s): the "+
				"factory asks again once magnum's registry has the PR", prLabel(a.ref), id, why))
		}
		again = append(again, a)
	}
	if len(again) == 0 {
		return
	}
	refs := make([]PRRef, 0, len(again))
	for _, a := range again {
		refs = append(refs, a.ref)
	}
	has := e.magnumHas(ctx, refs)
	for _, a := range again {
		if has[a.ref] {
			e.sendCodexAsk(ctx, a)
		}
	}
}

// magnumHas reports which of refs magnum's registry has (Magnum.PRStates:
// Found): each of them with no reader, which nothing can tell, and none
// while the registry cannot be read (a later tick reads again).
func (e *Engine) magnumHas(ctx context.Context, refs []PRRef) map[PRRef]bool {
	out := make(map[PRRef]bool, len(refs))
	if e.d.Magnum == nil {
		for _, r := range refs {
			out[r] = true
		}
		return out
	}
	states, err := e.d.Magnum.PRStates(ctx, refs)
	if err != nil {
		e.log.Info("codex flag: read whether magnum has the tasks' PRs; read again next tick", "err", err)
		return out
	}
	for _, r := range refs {
		out[r] = states[r].Found
	}
	return out
}

// refusedLocal takes round p of PR work w's cycle (turn t, local review lc,
// the round's record at, round `round` of the cycle), which its provider
// refused (res: pipeline.OutcomeRefused): the factory's mark first, then
// magnum is asked to flag the PR (markCodex), then the round's cycle ends
// unavailable, and the round runs again once (rerunLocal: DECISIONS "The
// factory resolves people's reviews", amending CF7), only now that the
// mark is in the registry, so the one check runs no role of the refused
// kind and the fallback judges; its event says so, and no toast does:
// nothing waits for you. Its run again refused too, or a round that left the checkout at another head
// (moved), end the loop needing you, the fixer's commits unpushed, in the
// flag's words. A mark the registry does not take decides nothing (fail
// closed): no end of the round's cycle, no stop and no run again; magnum
// is asked to flag the PR once per daemon start meanwhile (askUnmarked,
// its id in memory, as no mark holds it); the round stays undecided, so
// its loop holds the PR, nothing pushes and no role runs on it, and the
// next tick decides it again, its mark first. An end there would leave
// neither the mark nor, should magnum's request fail too, a flag to keep
// the kind off the PR's next loops.
func (e *Engine) refusedLocal(ctx context.Context, w registry.PRWork, t fixerTurn, lc cycleLocal, at *localPass, p localPass,
	res evalrun.LocalResult, round int, moved bool) {
	m := refusedMark(res, p.Head, e.now())
	kind := m.Kind
	if err := e.markCodex(ctx, w, m); err != nil {
		e.fixNote(ctx, w, "codex flag: mark", fmt.Sprintf("round %d of the fix's local review was refused, and the factory's mark on the "+
			"PR's work cannot be written (%s): the round stays undecided and nothing runs on the PR; the next tick decides it again", round,
			textx.Clip(textx.FirstLine(err.Error()), 200)))
		e.askUnmarked(ctx, w, m) // magnum's flag meanwhile, once per daemon start
		return
	}
	if !e.endLocalCycle(ctx, w, at, p.Head, registry.ExitUnavailable) {
		return
	}
	stop := ""
	switch {
	case moved:
		stop = "it left the checkout at another head than the fixer's " + textx.ShortSHA(p.Head)
	case at.Rerun:
		stop = "it had run again once already"
	}
	if stop != "" {
		t = e.settleLocal(ctx, w, t, lc)
		e.stopLocal(ctx, w, t, fmt.Sprintf("fix: %s; round %d of the fix's local review was refused, and %s: the fixer's commits are not pushed",
			refusedWords(kind), round, stop))
		return
	}
	who := agents.KindName(kind)
	e.rerunLocal(ctx, w, t, lc, at, round, "without "+who+", which refused it: the PR is flagged")
}

// refusedMark is the factory's mark of a fix cycle's local round that its
// provider refused (res), at head, the head the round reviewed, written at.
func refusedMark(res evalrun.LocalResult, head string, at time.Time) fixwork.CodexMark {
	return fixwork.CodexMark{Kind: cmp.Or(res.Refused, config.KindCodex), Role: res.RefusedRole, Run: res.RefusedRun, Head: head,
		Detail: textx.Clip(roundError(res.Error), 300), At: at.UTC()}
}

// markEnded writes the factory's mark for the local round of PR work w's
// review cycle c whose loop ended, or was stopped, before it decided the
// round (stopFixRound, markRefusedRounds): when the round's result is a
// refusal and the work has no mark yet. false is a mark the registry did
// not take: the round's cycle stays open, which the tick reads again
// (markRefusedRounds) until the mark is written, and it is said once
// (unmarked). A result that is no refusal, or none, is nothing to mark.
func (e *Engine) markEnded(ctx context.Context, w registry.PRWork, c registry.Cycle) bool {
	res, ok, err := readRoundResult(e.workDir(w), c.N)
	if err != nil || !ok || res.Outcome != pipeline.OutcomeRefused {
		return true
	}
	m := refusedMark(res, c.HeadBefore, e.now())
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err == nil && cur.CodexMark != nil {
		return true
	}
	if err == nil {
		err = e.markCodex(ctx, cur, m)
	}
	if err != nil {
		e.unmarked(ctx, w, c, err)
		e.askUnmarked(ctx, w, m) // magnum's flag meanwhile, once per daemon start
		return false
	}
	return true
}

// unmarked says once, while it lasts (codexAsks: "unmarked:<work>"), that
// the factory's mark of PR work w's refused local round of review cycle c
// cannot be written (err), its loop ended: the round's cycle stays open,
// and each tick tries the mark again (markRefusedRounds).
func (e *Engine) unmarked(ctx context.Context, w registry.PRWork, c registry.Cycle, err error) {
	key := "unmarked:" + strconv.FormatInt(w.ID, 10)
	if e.codexAsks[key] {
		return
	}
	e.codexAsks[key] = true
	e.event(ctx, w.TaskID, "fix.codex_mark", registry.PhaseFail, fmt.Sprintf("%s: the fix's local round of review cycle %d was refused, and "+
		"its loop ended before the factory's mark on the PR's work was written, which the registry does not take (%s): the round's cycle "+
		"stays open, and the factory writes the mark at its next ticks", workKey(w), c.N, textx.Clip(textx.FirstLine(err.Error()), 200)))
}

// markRefusedRounds writes, at each tick, the factory's mark of a PR work
// whose fix cycle's local round ended refused and was never decided, its
// loop gone (the account rule: a refused round's mark does not depend on its
// loop being alive): a review cycle of the work still open, whose result is
// a refusal, which the work's loop does not tend (tendsRound: a loop at
// that round decides it, refusedLocal marking it), as your stop or the
// loop's end leaves one whose mark the registry did not take (stopFixRound:
// markEnded). Once the mark is in the registry the cycle ends as the stop
// would have ended it (operator), and nothing reads the round again: a mark
// lifted since (magnum's flag ruling, `magnum codex-flag clear`) is never
// written again from it.
func (e *Engine) markRefusedRounds(ctx context.Context) {
	open, err := e.reg.OpenCycles(ctx)
	if err != nil {
		e.log.Warn("codex flag: read the open local rounds", "err", err)
		return
	}
	for _, c := range open {
		if c.WorkID == 0 {
			continue
		}
		w, err := e.reg.PRWorkByID(ctx, c.WorkID)
		if err != nil {
			continue
		}
		if e.tendsRound(w, c.ID) {
			if r, stopped := e.stoppedRound(c.ID); stopped && r.ended() {
				e.forgetStopped(c.ID) // a later loop decides the stopped round's cycle, its result in: the stop's entry goes
			}
			continue
		}
		if r, stopped := e.stoppedRound(c.ID); stopped {
			if r.ended() {
				e.endStoppedRound(ctx, w, c)
			}
			continue
		}
		res, ok, err := readRoundResult(e.workDir(w), c.N)
		if err == nil && ok && res.RefusalUnknown != "" { // never dropped: the work stops for you
			e.endUnknown(ctx, w, c, res)
			continue
		}
		if err != nil || !ok || res.Outcome != pipeline.OutcomeRefused || !e.markEnded(ctx, w, c) {
			continue
		}
		if err := e.reg.EndCycle(ctx, c.ID, c.HeadBefore, "", registry.ExitOperator, 0); err != nil && !errors.Is(err, registry.ErrConflict) {
			e.log.Warn("codex flag: end a refused round's cycle once its mark is written", "work", w.ID, "cycle", c.ID, "err", err)
			continue
		}
		e.event(ctx, w.TaskID, "fix.codex_mark", registry.PhaseInfo, fmt.Sprintf("%s: the factory's mark of the refused local round of review "+
			"cycle %d is in the registry, after its loop ended: the round's cycle ends, and no later loop runs its kind on the PR", workKey(w), c.N))
	}
}

// stoppedRound is the round of review cycle id that a stop of its loop cut
// while it ran (stopFixRound), if there is one.
func (e *Engine) stoppedRound(id int64) (*localRound, bool) {
	e.reviewMu.Lock()
	defer e.reviewMu.Unlock()
	r, ok := e.stoppedFix[id]
	return r, ok
}

// forgetStopped drops the entry of review cycle id's round a stop of its
// loop cut (stoppedRound).
func (e *Engine) forgetStopped(id int64) {
	e.reviewMu.Lock()
	delete(e.stoppedFix, id)
	e.reviewMu.Unlock()
}

// endStoppedRound ends review cycle c of PR work w, whose round a stop of
// its loop cut and which has ended since (stoppedRound), as stopFixRound
// ends a cycle whose round is over: its result marked first when it is a
// refusal (markEnded; a refusal stands however the round ended), and one
// the registry does not take leaves the cycle open, which the next ticks
// mark as any refused round whose loop ended. A result whose refusal
// cannot be read stops the work for you (endUnknown), never your end.
func (e *Engine) endStoppedRound(ctx context.Context, w registry.PRWork, c registry.Cycle) {
	e.forgetStopped(c.ID)
	if res, ok, err := readRoundResult(e.workDir(w), c.N); err == nil && ok && res.RefusalUnknown != "" {
		e.endUnknown(ctx, w, c, res) // one that fails leaves the cycle open: the next ticks read it again (markRefusedRounds)
		return
	}
	if !e.markEnded(ctx, w, c) {
		return
	}
	if err := e.reg.EndCycle(ctx, c.ID, c.HeadBefore, "", registry.ExitOperator, 0); err != nil && !errors.Is(err, registry.ErrConflict) {
		e.log.Warn("fix lane: end the local round of a loop that ended", "work", w.ID, "cycle", c.ID, "err", err)
	}
}

// endUnknown stops PR work w for you on the local round of its review
// cycle c, whose loop ended, or was stopped, before it decided the round,
// and whose result res is a refusal that cannot be read
// (res.RefusalUnknown), as decideLocal stops a loop at such a round: the
// cycle ends unavailable, never as your end, then the work's loop ends
// needing you with the round's words (stopLocal on its turn record;
// endFixLoop with none, or when the record cannot be written). A turn
// record that cannot be read, or a cycle's end the registry does not take,
// leaves the cycle open, which the next ticks read again
// (markRefusedRounds).
func (e *Engine) endUnknown(ctx context.Context, w registry.PRWork, c registry.Cycle, res evalrun.LocalResult) {
	t, ok, err := e.readTurn(w)
	if err != nil {
		e.log.Warn("fix lane: read the turn of a loop whose local round's refusal cannot be read; the next tick reads it again", "work", w.ID,
			"cycle", c.ID, "err", err)
		return
	}
	if err := e.reg.EndCycle(ctx, c.ID, c.HeadBefore, "", registry.ExitUnavailable, 0); err != nil && !errors.Is(err, registry.ErrConflict) {
		e.log.Warn("fix lane: end the local round whose refusal cannot be read; the next tick ends it again", "work", w.ID, "cycle", c.ID,
			"err", err)
		return
	}
	msg := fmt.Sprintf("fix: %s; its loop ended before the round was decided, and the fixer's commits are not pushed",
		refusalUnknownWhy(fmt.Sprintf("the fix's local round of review cycle %d", c.N), res))
	if !ok || !e.stopLocal(ctx, w, t, msg) {
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: msg})
	}
}

// tendsRound reports whether PR work w's loop decides its local round of
// review cycle id itself: it is at its local review on that round (its
// turn's open one), or its turn cannot be read (the loop's own pass fails
// the turn, and the loop's end marks the round: stopFixRound).
func (e *Engine) tendsRound(w registry.PRWork, id int64) bool {
	if w.Phase != registry.PRWorkLocalReview {
		return false
	}
	t, ok, err := e.readTurn(w)
	if err != nil {
		return true
	}
	p := t.Local.open()
	return ok && p != nil && p.Cycle == id
}

// workRefused takes a refusal of an agent of a PR's work that the observe
// pass saw (runtime.EventRefused of a fixer: Event.Work): the work is marked
// and magnum is asked to flag the PR (markCodex), as a refused local round
// does. The run's end is the turn's, which the lane reads as any.
func (e *Engine) workRefused(ctx context.Context, ev runtime.Event) {
	w, err := e.reg.PRWorkByID(ctx, ev.Work)
	if err != nil {
		e.log.Error("a refused agent of a PR's work: its work cannot be read; its kind must not run on the PR", "work", ev.Work, "role", ev.Role,
			"err", err)
		return
	}
	kind, _, _ := strings.Cut(ev.Reason, ":")
	if r, ok := e.cfg.FactoryRole(ev.Role); ok {
		kind = r.AgentKind()
	}
	m := fixwork.CodexMark{Kind: cmp.Or(strings.TrimSpace(kind), config.KindCodex), Role: ev.Role, Run: ev.RunID, Head: w.Head,
		Detail: textx.Clip(ev.Reason, 300), At: e.now().UTC()}
	if err := e.markCodex(ctx, w, m); err != nil {
		e.log.Error("a refused agent of a PR's work: its mark cannot be written; its kind must not run on the PR", "work", w.ID, "role", ev.Role,
			"err", err)
		e.event(context.WithoutCancel(ctx), w.TaskID, "fix.codex_mark", registry.PhaseFail, fmt.Sprintf("%s: %s was refused, and the PR's "+
			"work could not be marked: %v", workKey(w), ev.Role, err))
		e.askUnmarked(ctx, w, m) // magnum's flag meanwhile, once per daemon start
	}
}

// codexPass is the tick's part of the Codex flag (the file's doc), before
// anything starts: a refused round whose loop ended before its mark was
// written is marked (markRefusedRounds), the tasks tied to a flagged or marked PR are marked, then
// the tasks stacked on a marked task (markStacked), the marks' requests sent
// or read, the tasks' requests to flag their PRs read back or sent again
// (tendTaskFlags), and the local rounds of a kind that went off cancelled.
func (e *Engine) codexPass(ctx context.Context) {
	e.markRefusedRounds(ctx) // a refused round whose loop ended before its mark: marked first, so this pass tends the mark
	marked, err := e.reg.CodexMarked(ctx)
	if err != nil {
		e.log.Warn("codex flag: read the PR works the factory marked", "err", err)
	}
	links, err := e.reg.UnmarkedTaskPRs(ctx)
	if err != nil {
		e.log.Warn("codex flag: read the tasks' PRs", "err", err)
	}
	var refs []PRRef
	for _, w := range marked {
		refs = append(refs, PRRef{Repo: w.Repo, Number: w.Number})
	}
	for _, l := range links {
		refs = append(refs, PRRef{Repo: l.Repo, Number: l.Number})
	}
	flags, read := map[PRRef]engine.CodexFlag{}, false
	if e.d.Magnum != nil && len(refs) > 0 {
		if flags, err = e.d.Magnum.CodexFlags(ctx, refs); err != nil {
			e.log.Info("codex flag: read magnum's flags", "err", err)
		} else {
			read = true
		}
	}
	e.markTasks(ctx, links, marked, flags)
	e.markStacked(ctx) // after markTasks: a task below marked just now marks the tasks on it in this pass
	e.tendCodexMarks(ctx, marked, flags, read)
	e.tendTaskFlags(ctx)
	e.cancelOffRounds(ctx)
}

// markTasks marks never for Codex each task of links (a task that holds
// work and is not marked, tied to its PR) whose PR magnum flagged (flags)
// or whose PR's work the factory marked (marked), through the task's mark
// path (markCodexNever: its event row; a failure is tried again next tick).
func (e *Engine) markTasks(ctx context.Context, links []registry.TaskPR, marked []registry.PRWork, flags map[PRRef]engine.CodexFlag) {
	for _, l := range links {
		ref := PRRef{Repo: l.Repo, Number: l.Number}
		why := ""
		if f, ok := flagFor(flags, ref); ok {
			why = "magnum flagged its PR " + prLabel(ref) + " (" + f.Short() + ")"
		} else if slices.ContainsFunc(marked, func(w registry.PRWork) bool { return strings.EqualFold(w.Repo, l.Repo) && w.Number == l.Number }) {
			why = "the factory marked the work of its PR " + prLabel(ref) + " (" + refusedWords(config.KindCodex) + ")"
		}
		if why == "" {
			continue
		}
		t, err := e.reg.TaskByID(ctx, l.TaskID)
		if err != nil {
			e.log.Warn("codex flag: read a task of a flagged PR", "task", l.TaskID, "err", err)
			continue
		}
		if err := e.markCodexNever(ctx, t, why); err != nil {
			e.log.Warn("codex flag: mark a task of a flagged PR never for Codex; tried again next tick", "task", t.ID, "err", err)
		}
	}
}

// tendCodexMarks tends the factory's marks (marked) with magnum's flags of
// their PRs (flags, read: whether they could be read): a mark whose PR
// magnum flagged goes, magnum's flag ruling from now on; a mark whose
// request never went out asks again; one whose request magnum refused
// keeps the mark, says so once and needs you.
func (e *Engine) tendCodexMarks(ctx context.Context, marked []registry.PRWork, flags map[PRRef]engine.CodexFlag, read bool) {
	for _, w := range marked {
		m := *w.CodexMark
		ref := PRRef{Repo: w.Repo, Number: w.Number}
		if f, ok := flagFor(flags, ref); read && ok {
			if err := e.reg.SetCodexMark(ctx, w.ID, nil); err != nil {
				e.log.Warn("codex flag: drop a mark magnum's flag took over", "work", w.ID, "err", err)
				continue
			}
			said := fmt.Sprintf("%s: magnum flagged the PR (%s): its flag rules from now on", workKey(w), f.Short())
			if _, held := f.Held(e.cfg); held {
				said += fmt.Sprintf(", and `magnum codex-flag clear %s` lifts it", workKey(w))
			}
			e.event(ctx, w.TaskID, "fix.codex_mark", registry.PhaseOK, said)
			continue
		}
		if m.Request == 0 {
			e.askCodexFlag(ctx, w, m)
			continue
		}
		if m.Refused != "" || e.d.Fixes == nil {
			continue
		}
		ans, err := e.d.Fixes.MagnumAnswer(ctx, m.Request)
		switch {
		case err != nil, ans.State == store.RequestPending, ans.State == store.RequestDone: // read again next tick, or its flag reads back
			continue
		case ans.Gone:
			m.Refused = "magnum's requests table no longer holds request " + fmt.Sprint(m.Request)
		default:
			m.Refused = cmp.Or(textx.Clip(textx.FirstLine(ans.Answer), 300), "refused")
		}
		if err := e.reg.SetCodexMark(ctx, w.ID, &m); err != nil {
			e.log.Warn("codex flag: record magnum's refusal of a flag", "work", w.ID, "err", err)
			continue
		}
		what := fmt.Sprintf("%s: magnum did not flag the PR (%s): the factory's mark keeps %s off its work; flag it with `magnum codex-flag set %s`",
			workKey(w), m.Refused, agents.KindName(m.Kind), workKey(w))
		e.event(ctx, w.TaskID, "fix.codex_mark", registry.PhaseFail, what)
		e.alert(ctx, w.TaskID, what)
	}
}

// cancelOffRounds cancels each fix cycle's local round in flight that runs
// a role of a kind off its PR's work since it started (roundOff, a flag or
// a mark that appeared meanwhile), as a drain stops one: it writes nothing,
// and runs again in its cycle without that kind (tendLocalRound). A hold
// (the flag cannot be read) cancels nothing: the round started on a read.
func (e *Engine) cancelOffRounds(ctx context.Context) {
	e.reviewMu.Lock()
	rounds := maps.Clone(e.fixReviews)
	e.reviewMu.Unlock()
	for id, r := range rounds {
		if r.ended() || r.stopped.Load() || r.pr == 0 {
			continue
		}
		o := e.prOffOf(ctx, PRRef{Repo: r.repo, Number: r.pr})
		i := slices.IndexFunc(r.roles, func(name string) bool {
			role, ok := e.cfg.RoleByNameOrAlias(nil, name)
			return ok && o.off(role.AgentKind())
		})
		if i < 0 {
			continue
		}
		role, _ := e.cfg.RoleByNameOrAlias(nil, r.roles[i])
		r.off = e.refusal(o, role) // fix_local.go: the round's one rerun (offRerun)
		r.stopped.Store(true)
		r.cancel()
		e.event(ctx, 0, "fix.local_round", registry.PhaseInfo, fmt.Sprintf("%s#%d: round %d of the fix's local review (PR work %d) is cancelled: %s; "+
			"it runs again without that kind", r.repo, r.pr, r.round, id, e.refusal(o, role)))
	}
}

// CodexFlagLines are the PRs whose fix work the factory runs no Codex on
// and no other judge reviews, in words, for `magnum factory status`: each
// PR work of reg whose PR magnum flagged (m's CodexFlags; none without m,
// or when its registry cannot be read) or whose work the factory marked
// ("example/shop#7: Codex flagged · never reviewed again"). A PR that the
// watch's judge_fallback of cfg reviews has nothing to tell and is not named.
func CodexFlagLines(ctx context.Context, cfg *config.Config, reg *registry.Registry, m Magnum) []string {
	ws, err := reg.PRWorkIn(ctx, registry.PRWorkIdle, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview,
		registry.PRWorkPushing, registry.PRWorkReviewing, registry.PRWorkHeld)
	if err != nil {
		return nil
	}
	refs := make([]PRRef, 0, len(ws))
	for _, w := range ws {
		refs = append(refs, PRRef{Repo: w.Repo, Number: w.Number})
	}
	var flags map[PRRef]engine.CodexFlag
	if m != nil && len(refs) > 0 {
		flags, _ = m.CodexFlags(ctx, refs)
	}
	var out []string
	for _, w := range ws {
		o := prOff{ref: PRRef{Repo: w.Repo, Number: w.Number}, mark: w.CodexMark}
		if f, ok := flagFor(flags, o.ref); ok {
			o.flag = &f
		}
		if held, _ := o.words(cfg); held != "" { // nothing to tell while another judge reviews it
			out = append(out, prLabel(o.ref)+": "+held)
		}
	}
	return out
}
