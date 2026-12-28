package factory

// The look's needs you, by request to magnum (DECISIONS "The factory's
// look raises and lifts its needs you by request"; the port of the
// engine's fix_open_needs.go). What loops left open on a PR the factory
// fixes (the verdict's Leftovers, rule 8) is raised on magnum's PR row by
// request (fixwork.ReqFixAttention, Raise, cause "open"), silently, in the
// engine's words (attention.LookRaiseText: the items' count and links,
// never PR text), once per set of keys, only on a reviewed PR and only
// with [factory] fix "on": the factory never writes magnum's PR row. The
// ledger keeps the request (Ledger.Asked) until the look reads magnum's
// answer at a later tick (lookAnswer, before the facts' Raised): a raise
// magnum took is recorded (Raised, RaisedMsg: the message magnum stores,
// fixwork.AttentionMessage of the words, so RaisedHere matches its row),
// with a fix.open_needs_you event and an alert once per set of keys within
// a day (Ledger.Alerted); one its table did not take is asked again at the
// next ticks; one it refused is said once and asked again only once the PR
// changed. The look lifts only its own raise (RaisedHere), with no loop at
// work, on a whole fresh read that did not fail and was not cut, and with
// magnum's review at the head, once none of the raised items is open: you
// answered them, or their reviewer approved the PR since. It asks magnum
// to lift by request in the raise's words (Raise false), which magnum
// does only while the PR's attention is still those words, and forgets
// the raise only once magnum's answer says it lifted
// (fixwork.AttentionLifted), with fix.open_answered (liftWords); a lift
// magnum refused is asked again openReadRetry later. A lift goes with the
// key off too. Beside a fix loop held for you whose end's attention still
// stands with calls (heldWhy: those calls as the look's whole read shows
// them, freshWhy), the raise names those calls after its items, as many as
// magnum keeps in its line and the rest counted (attention.LookRaiseBeside),
// and the lift puts that attention back in place of the raise, with the
// calls the read settled gone (lookRestore), rather than the row back to
// reviewed: the look hides no call the loop waits on. magnum's late review
// of a head (Late, rule 5) is alerted once per head, with
// fix.open_magnum_late.

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// causeOpen is the cause of the look's raise and lift of a PR's attention
// (fixwork.AttentionPayload.Cause), which magnum's event names.
const causeOpen = "open"

// openKeys are the sorted keys of items.
func openKeys(items []fixwork.Item) []string {
	keys := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, it.Key)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// openLinks are the links of items.
func openLinks(items []fixwork.Item) []string {
	var out []string
	for _, it := range items {
		if it.URL != "" && !slices.Contains(out, it.URL) {
			out = append(out, it.URL)
		}
	}
	return out
}

// lookRaisedSeen reports whether seen, the attention you saw (`magnum fix
// --done`'s Seen), is the look's raise (attention.LookRaise, or the message
// magnum stored for the one l recorded): the look lifts it itself once you
// answer each item on GitHub, so the factory's fix_done refuses it.
func lookRaisedSeen(l fixwork.Ledger, seen string) bool {
	return seen != "" && (attention.LookRaise(seen) || seen == l.RaisedMsg)
}

// askPrint is what a refused raise waits to see change before it is asked
// again: the PR's fingerprint (openPrint) and state.
func askPrint(pr store.PR) string { return openPrint(pr) + "|" + pr.State }

// lookAnswer reads magnum's answer to the step's request (s.l.Asked), in
// the facts before Raised is read: a raise magnum took is recorded
// (lookRaised), a lift it made forgets the raise (lookLifted), a refusal is
// said once (lookRefused); a request magnum has not answered yet, and a
// read that fails, are read again at the next tick. A request no longer in
// magnum's table (Gone) is a raise taken when magnum's row shows it, and is
// otherwise dropped, so the look asks again where it still applies.
func (e *Engine) lookAnswer(ctx context.Context, s *lookStep) {
	a := s.l.Asked
	if !a.Waiting() {
		return
	}
	got, err := e.d.Fixes.MagnumAnswer(ctx, a.Request)
	pr := s.c.look.PR
	switch {
	case err != nil:
		e.log.Info("fix lane: the look: read magnum's answer to its request", "work", s.c.in.w.ID, "request", a.Request, "err", err)
	case got.State == store.RequestFailed:
		e.lookRefused(ctx, s, cmp.Or(got.Answer, "magnum gave no words"))
	case !got.Gone && got.State != store.RequestDone: // magnum answers it at its next tick
	case a.Restore && (!got.Gone || pr.State == store.PRNeedsAttention && heldBackHere(pr, s.c.in.loop)):
		e.lookLifted(ctx, s) // the held loop's attention is the PR's again (lookRestore)
	case a.Lift && !got.Gone && strings.Contains(got.Answer, fixwork.AttentionLifted):
		e.lookLifted(ctx, s)
	case a.Lift: // nothing to lift (the PR's attention is another one now), or gone: the raise is kept
		s.l.Asked = nil
	case !got.Gone || pr.State == store.PRNeedsAttention && store.Deref(pr.LastError) == fixwork.AttentionMessage(a.Why):
		e.lookRaised(ctx, s)
	default: // gone, and magnum's row does not show it: asked again
		s.l.Asked = nil
	}
}

// lookRaised records the raise magnum took (s.l.Asked): its keys and the
// message magnum stores, with fix.open_needs_you and an alert, once per set
// of keys within fixwork.LookAlertWindow.
func (e *Engine) lookRaised(ctx context.Context, s *lookStep) {
	a, w, now := s.l.Asked, s.c.in.w, e.now().UTC()
	s.l.Asked, s.raised = nil, true
	s.l.Raised, s.l.RaisedMsg, s.l.RaisedHead = a.Keys, fixwork.AttentionMessage(a.Why), a.Head
	e.event(ctx, w.TaskID, "fix.open_needs_you", registry.PhaseInfo, workKey(w)+": "+s.l.RaisedMsg)
	maps.DeleteFunc(s.l.Alerted, func(_ string, at time.Time) bool { return now.Sub(at) >= fixwork.LookAlertWindow })
	id := fixwork.LookKeysID(a.Keys)
	if _, ok := s.l.Alerted[id]; ok {
		return
	}
	if s.l.Alerted == nil {
		s.l.Alerted = map[string]time.Time{}
	}
	s.l.Alerted[id] = now
	e.alert(ctx, w.TaskID, workKey(w)+fixNeedsYouWords+strings.TrimPrefix(s.l.RaisedMsg, attention.KindFix+": "))
}

// lookLifted forgets the raise magnum lifted, with fix.open_answered in the
// lift's words (liftWords).
func (e *Engine) lookLifted(ctx context.Context, s *lookStep) {
	a, w := s.l.Asked, s.c.in.w
	s.l.Asked = nil
	s.l.Raised, s.l.RaisedMsg, s.l.RaisedHead = nil, "", ""
	e.event(ctx, w.TaskID, "fix.open_answered", registry.PhaseInfo, workKey(w)+": "+a.Words)
}

// lookRefused records magnum's refusal of the step's request, and says it
// once (fix.attention), unless an earlier ask of the same was refused in
// the same words.
func (e *Engine) lookRefused(ctx context.Context, s *lookStep, why string) {
	a, w := s.l.Asked, s.c.in.w
	a.Refused = why
	if a.Said == why {
		return
	}
	a.Said = why
	what := "raise the PR's attention for what the fixer left; the look's verdict lists it"
	if a.Lift {
		what = "lift the attention the look raised; the look asks again shortly"
	}
	e.event(ctx, w.TaskID, "fix.attention", registry.PhaseFail, fmt.Sprintf("%s: magnum refused to %s (%s, magnum request %d): %s",
		workKey(w), what, causeOpen, a.Request, why))
}

// lookAsk asks magnum, by request, to raise (lift false) or lift the step's
// PR's attention with why (the raise's keys; a lift's fix.open_answered
// words), and keeps the request in the ledger (s.l.Asked). A request
// magnum's table does not take is kept with why it failed, said once while
// it fails, and asked again at the next ticks; prev is the ask it follows,
// whose refusal is not said again in the same words.
func (e *Engine) lookAsk(ctx context.Context, s *lookStep, lift bool, keys []string, why, words string) {
	w := s.c.in.w
	e.lookSend(ctx, s, &fixwork.LookAsk{Lift: lift, Keys: slices.Clone(keys), Why: why, Words: words},
		fixwork.AttentionPayload{Repo: w.Repo, Number: w.Number, Raise: !lift, Cause: causeOpen, Why: why})
}

// lookRestore is the lift of the step's raise (its keys and words, Why)
// while the PR's fix loop is held for you with calls the raise carried
// (heldWhy): it asks magnum to raise again, in place of the look's raise,
// the attention the loop's end raised, in its cause and in why, that end's
// words with its calls as the look's whole read shows them now (freshWhy),
// so the calls the loop waits on stay the PR's attention and those settled
// since go; the ledger keeps it as a lift (Restore), and forgets the raise
// once magnum took it (lookAnswer), with fix.open_answered in words. The
// loop's record takes why first, as the attention its end raised, so
// `magnum fix --done`, the screens and the restore's own answer match the
// words magnum stores; a record that cannot be written asks nothing, and
// the next look asks again.
func (e *Engine) lookRestore(ctx context.Context, s *lookStep, why, words string) {
	w, l := s.c.in.w, s.c.in.loop
	if a := *l.Attention; a.Why != why {
		a.Why, l.Attention = why, &a
		if err := e.writeLoop(w, l); err != nil {
			e.log.Warn("fix lane: the look: record the held loop's calls it raises again", "work", w.ID, "err", err)
			return
		}
		s.c.in.loop = l
	}
	e.lookSend(ctx, s, &fixwork.LookAsk{Lift: true, Restore: true, Keys: slices.Clone(s.l.Raised), Why: s.l.RaisedMsg, Words: words},
		fixwork.AttentionPayload{Repo: w.Repo, Number: w.Number, Raise: true, Cause: l.Attention.Cause, Why: why})
}

// lookSend sends p, the step's ask a to magnum (lookAsk, lookRestore), and
// keeps a in the ledger (s.l.Asked), dated now with the PR's fingerprint.
func (e *Engine) lookSend(ctx context.Context, s *lookStep, a *fixwork.LookAsk, p fixwork.AttentionPayload) {
	w, pr, prev := s.c.in.w, s.f.PR, s.l.Asked
	a.At, a.Print, a.Head = e.now().UTC(), askPrint(pr), pr.HeadSHA
	p.At = a.At
	lift, keys := a.Lift, a.Keys
	if prev != nil && prev.Lift == lift && slices.Equal(prev.Keys, keys) {
		a.Said = prev.Said
	}
	id, err := e.askMagnum(ctx, fixwork.ReqFixAttention, p)
	s.l.Asked = a
	if err == nil {
		a.Request = id
		return
	}
	a.Unsent = err.Error()
	if prev != nil && prev.Unsent == a.Unsent && prev.Lift == lift && slices.Equal(prev.Keys, keys) {
		return
	}
	verb := "raise the PR's attention for what the fixer left"
	if lift {
		verb = "lift the attention the look raised"
	}
	e.event(ctx, w.TaskID, "fix.attention", registry.PhaseFail, fmt.Sprintf("%s: magnum could not be asked to %s (%s): %s; the look asks "+
		"again at its next ticks", workKey(w), verb, causeOpen, err))
}

// lookLift lifts, before the decision and after the facts, the attention
// the look's own raise holds on the PR (RaisedHere) once none of the items
// it raised is open (the engine's openLift): you answered them, or their
// reviewer approved the PR since (fixwork.Item.Accepted), which its
// fix.open_answered tells apart (liftWords). Only with no loop at work, on
// a whole fresh read that did not fail and was not cut, and with magnum's
// review at the head: a loop's, a round's or a failed run's Needs you, one
// written during the look's read (magnum compares the words), and one
// whose items the look cannot read are never lifted. A lift waits for
// magnum's answer to the last one, and one magnum refused is asked again
// openReadRetry after it; the key off lifts too. The PR's row stays as
// magnum keeps it until magnum lifts: the next look decides on it.
func (e *Engine) lookLift(ctx context.Context, s *lookStep) {
	f, l := s.f, &s.l
	if a := l.Asked; a != nil && a.Lift {
		switch {
		case a.Waiting():
			return // magnum answers it at its next tick
		case !l.RaisedHere(f.PR, f.Attention):
			l.Asked = nil // the raise is no longer up: nothing to lift
			return
		case a.Refused != "" && e.now().Sub(a.At) < openReadRetry:
			return
		}
	}
	switch {
	case !l.RaisedHere(f.PR, f.Attention), f.Fix != nil || f.FixBad, !f.Whole || f.Failed || len(f.Cut) > 0,
		store.Deref(f.PR.ReviewedSHA) != f.PR.HeadSHA:
		return
	}
	open, accepted := map[string]bool{}, map[string]string{}
	for _, it := range f.Items {
		if it.Accepted { // its reviewer approved since: it waits for no one (SortOpen)
			accepted[it.Key] = strings.ToLower(it.By)
		} else {
			open[it.Key] = true
		}
	}
	why := heldWhy(s)
	stillOpen := slices.DeleteFunc(slices.Clone(l.Raised), func(k string) bool { return !open[k] })
	switch {
	case fixwork.AskedKeys(stillOpen, why): // the held loop's call asks each of them, in its fixer's words
		e.lookRestore(ctx, s, why, "the fix loop's calls ask what the fixer left")
		return
	case len(stillOpen) > 0:
		return
	}
	var approvers []string
	for _, k := range l.Raised {
		if by, ok := accepted[k]; ok {
			approvers = append(approvers, by)
		}
	}
	if why != "" { // the held loop's own attention goes back up in place of the raise
		e.lookRestore(ctx, s, why, liftWords(len(l.Raised), approvers, "the fix loop's calls still need you, as its end asked them"))
		return
	}
	e.lookAsk(ctx, s, true, l.Raised, l.RaisedMsg, liftWords(len(l.Raised), approvers, "autofix goes on"))
}

// liftWords is what the lift of n raised items says, approvers the
// reviewers (one per item) whose later approval accepted some of them
// (lookLift): you answered the others; then what comes next (then:
// "autofix goes on", or that a held loop's calls still need you).
func liftWords(n int, approvers []string, then string) string {
	who := "the reviewer"
	if len(slices.Compact(slices.Sorted(slices.Values(approvers)))) > 1 {
		who = "the reviewers"
	}
	switch {
	case len(approvers) == 0:
		return "you answered what the fixer left; " + then
	case len(approvers) == n:
		return who + " approved what the fixer left; " + then
	}
	return "you answered what the fixer left, and " + who + " approved the rest; " + then
}

// heldWhy is the attention the step's PR's loop raised at its end while
// that attention stands (the loop held for you, not lifted, and not refused
// by magnum, which then kept its own), with its calls as the look's whole
// read shows them (freshWhy); "" when it does not stand, or names no call
// left. The look's raise names those calls after its items (lookRaise), so
// it hides no call the loop waits on, and its lift puts that attention back
// (lookRestore). A queued fix's decision at its start (s.again) reads the
// loop it is queued over: its own phase is the queue's (lookStands).
func heldWhy(s *lookStep) string {
	w, l := s.c.in.w, s.c.in.loop
	a := l.Attention
	if w.Phase != registry.PRWorkHeld && !s.again || a == nil || !a.Lifted.IsZero() || a.Refused != "" || !l.leftToYou() {
		return ""
	}
	f := s.f
	why := freshWhy(a.Why, s.l.Read.Mine, f.Whole && !f.Failed && len(f.Cut) == 0)
	if len(attention.Explain(attention.KindFix, why, "").NeedsYou) == 0 {
		return ""
	}
	return why
}

// endsElse reports whether the step's PR's loop ended with an attention of
// its own that asks more than calls (a failure, the cap) and that stands: until
// magnum's row takes it, the row shows the look's raise, and the look
// starts no loop over that end.
func endsElse(s *lookStep) bool {
	l := s.c.in.loop
	a := l.Attention
	if a == nil || !a.Lifted.IsZero() || !l.leftToYou() {
		return false
	}
	_, calls := attention.FixDecisionCalls(a.Why)
	return !calls
}

// freshWhy is why, the attention a fix loop held for you raised at its end,
// with its calls as the look's whole read of the PR shows them now (mine:
// magnum's open threads it listed; whole: that read is at hand, whole, at
// the head, neither failed nor cut), freshCalls' rule with no read of its
// own: a call in one of magnum's threads (attention.MagnumsThread) that the
// read no longer lists open asks nothing (resolved since: a later push
// settled it, or you did) and goes. Every other call stays: one the read
// cannot settle (in another reviewer's thread, a conflict, an answer whose
// kind the read does not keep), and every call when no whole read is at
// hand: a call of yours never closes on a guess. The loop's own words
// before the calls and the rest after them stay as they are. why itself
// when no call goes; "" when none is left.
func freshWhy(why string, mine []fixwork.MagnumThread, whole bool) string {
	r := attention.Explain(attention.KindFix, why, "")
	if !whole || len(r.NeedsYou) == 0 {
		return why
	}
	open := map[string]bool{}
	for _, mt := range mine {
		open[strconv.FormatInt(mt.RootID, 10)] = true
	}
	var kept []string
	for _, c := range r.NeedsYou {
		if !attention.MagnumsThread(c) || open[c.Thread] {
			kept = append(kept, c.Action)
		}
	}
	first, under, multi := strings.Cut(why, "\n")
	at := strings.Index(first, r.NeedsYou[0].Action)
	switch {
	case len(kept) == len(r.NeedsYou), at < 0:
		return why
	case len(kept) == 0:
		return ""
	}
	first = first[:at] + strings.Join(append(kept, r.Steps[len(r.NeedsYou):]...), "; ")
	if multi {
		first += "\n" + under
	}
	return first
}

// heldBackHere reports whether magnum's row pr shows the attention held
// loop l raised at its end (in the words magnum stores): the look's restore
// of it went through (lookRestore).
func heldBackHere(pr store.PR, l fixLoop) bool {
	return l.Attention != nil && store.Deref(pr.LastError) == fixwork.AttentionMessage(l.Attention.Why)
}

// lookRaise raises the PR's attention for what loops left you (the
// verdict's Leftovers: the engine's openRaise) or alerts magnum's late
// review once per head (Late: openLate), in the acts after the decision.
// The raise is magnum's to make, by request (lookAsk), at its next tick:
// the look decides again on magnum's row at its next look, so it reports
// false, and the verdict meanwhile lists the leftovers.
func (e *Engine) lookRaise(ctx context.Context, s *lookStep) bool {
	if s.v.Late {
		e.lookLate(ctx, s)
		return false
	}
	needs, pr := s.needs, s.f.PR
	if a := s.c.in.loop.Attention; a != nil && a.Answered.IsZero() { // the held loop's calls are on their way to magnum's row
		needs = fixwork.WithoutAsked(needs, heldWhy(s))
	}
	keys := openKeys(needs)
	switch {
	case !e.cfg.Factory.Fixes(): // the key off raises nothing new: the verdict lists the leftovers
		return false
	case pr.State != store.PRReviewed, len(keys) == 0, slices.Equal(keys, s.l.Raised) && s.l.RaisedAt(pr.HeadSHA):
		return false
	}
	if a := s.l.Asked; a != nil && !a.Lift && slices.Equal(a.Keys, keys) {
		switch {
		case a.Waiting():
			return false // magnum answers it at its next tick
		case a.Refused != "" && a.Print == askPrint(pr):
			return false // refused, and the PR did not change since
		}
	}
	// the calls of the loop held for you stay in sight beside the items, as many as magnum keeps, the rest counted
	why := attention.LookRaiseBeside(len(keys), openLinks(needs), heldWhy(s), fixwork.AttentionKept)
	e.lookAsk(ctx, s, false, keys, why, "")
	return false
}

// lookLate alerts, once per head (Ledger.LateToasted), that magnum's review
// of the step's head is late (rule 5's needs you), with a
// fix.open_magnum_late event in the verdict's words and the head.
func (e *Engine) lookLate(ctx context.Context, s *lookStep) {
	w, pr := s.c.in.w, s.f.PR
	if s.l.LateToasted == pr.HeadSHA {
		return
	}
	s.l.LateToasted = pr.HeadSHA
	e.event(ctx, w.TaskID, "fix.open_magnum_late", registry.PhaseInfo, fmt.Sprintf("%s: %s (head %s)", workKey(w), s.v.Why, pr.HeadSHA))
	e.alert(ctx, w.TaskID, fmt.Sprintf("%s%s%s%s%s%s %s", workKey(w), fixNeedsYouWords, lateLead, textx.ShortSHA(pr.HeadSHA), lateWords, s.v.Why,
		pr.URL))
}
