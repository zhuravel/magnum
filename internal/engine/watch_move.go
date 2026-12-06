package engine

// A watch's own destination of its review panes ([[watch]] panes, bridge
// S13). The review daemon's router (app.Router, Deps.Routes) drives the
// panes of a watch whose panes names a backend other than [panes] backend
// at that backend's review place, beside the daemon's binding; their ids
// carry the destination's prefix (terminal.Routed), so every server's ids
// stay apart in the one registry. A watch's move takes its own PRs alone,
// at each tick before dispatch, while the other watches go on:
//
//  1. the destination of each backend a watch selects is bound at the
//     config's place (Deps.BindPanes: Rex's session by its full id, a label
//     two sessions share refused, never guessed; herdr-core's core by its
//     id), the router opens it there (Routes.Rebind) and the registry
//     records it (store.KVRoutedPanes); a record of another place moves its
//     PRs off it first, and a place that is gone (a restart that took it:
//     checkRouted) forgets its PRs' ids without parks, as the daemon's own
//     rebind does: no earlier than the tick after the mark and goneAskAfter
//     after it, once the place, asked once more, is gone still, and once no
//     round or job holds its PRs (goneStill, leaveGone); its sessions
//     resume nothing in their panes meanwhile and wait to (goneMarkHolds),
//     and resume there if the place answers present;
//  2. each PR whose ids are of a destination its watch no longer selects is
//     parked where it is (parkForMove: never in flight, never under another
//     job's reservation; an old server that is down holds it) and forgets
//     its ids (store.ForgetHerdrIDsOf); its next round resumes its
//     conversations in its watch's destination (ResumeID);
//  3. the record of a destination that no row holds and no watch selects
//     goes.
//
// A PR whose move is due waits in dispatch and open (routeWait), and a move
// that stops short is recorded under its watch's name (config.WatchName:
// its owner and includes; KVWatchPanesMove) for status and doctor, said
// once per reason and toasted once it has waited panesMoveToastAfter on
// something you can act on: work in flight (a round, the fixer, another
// job's reservation) ends by itself, never counts and resets that count, as
// the factory's move of its panes does (the S13 review's P3-5). The
// daemon's own move (pane_move.go) takes every PR and goes first. No
// migration: the destination is in the ids.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/textx"
)

// Routes is the router of the watches' review panes (app.Router): its
// destinations, the own binding first; the rebind of a routed one at a
// bound place; each one's last restart its bridge counted; and the routed
// ones that could not be listed.
type Routes interface {
	Destinations() []app.Dest
	Rebind(backend string, b terminal.Endpoint) error
	DestinationRestarts() []app.DestRestart
	Down() map[string]error
}

// kvWatchPanesMove prefixes a watch's move of its panes that waits, by the
// watch's name (KVWatchPanesMove).
const kvWatchPanesMove = "herdr.panes_move."

// KVWatchPanesMove is the key of the move of the review panes of the watch
// named name (config.WatchName: its owner and includes, so two watches of
// one owner never share it) that waits (a PanesMove as JSON): written by
// each tick whose try stopped short, read by `magnum status` and doctor,
// deleted once the move is done or no longer asked for.
func KVWatchPanesMove(name string) string { return kvWatchPanesMove + name }

// ReadWatchPanesMove reads the move that waits of the watch named name
// (false when none does, or the record cannot be read).
func ReadWatchPanesMove(ctx context.Context, st *store.Store, name string) (PanesMove, bool) {
	v, ok, err := st.GetKV(ctx, KVWatchPanesMove(name))
	if err != nil || !ok || v == "" {
		return PanesMove{}, false
	}
	var m PanesMove
	if json.Unmarshal([]byte(v), &m) != nil || m.Since.IsZero() {
		return PanesMove{}, false
	}
	return m, true
}

// routeState is what the watches' moves hold (moveWatches, under mu: the
// gates read it from any goroutine).
type routeState struct {
	mu sync.Mutex
	// held is why each PR whose move is due waits, waits why the
	// destination of a routed backend waits to be bound, and gone the
	// mark of a routed backend's bound place that is gone (checkRouted).
	held  map[int64]string
	waits map[string]string
	gone  map[string]goneMark
	// said is the restarts of each routed destination said, by backend and
	// generation (noteRoutedRestart).
	said map[string]int
	// needs is, by watch name, since when its move has waited on something
	// you can act on, without work in flight between (watchMoveWaits).
	needs map[string]time.Time
}

// needsSince is since when the move of the watch named name has waited on
// something you can act on (actionable), now when that starts; the zero
// time for a wait on work in flight, which resets it.
func (r *routeState) needsSince(name string, actionable bool, now time.Time) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !actionable {
		delete(r.needs, name)
		return time.Time{}
	}
	if r.needs == nil {
		r.needs = map[string]time.Time{}
	}
	if _, ok := r.needs[name]; !ok {
		r.needs[name] = now
	}
	return r.needs[name]
}

// moveHolds is why each key's move waits (why: a PR's by its id, a routed
// destination's by its backend), and which of them only work in flight
// holds (work: a round, the fixer, another job's reservation), which ends by
// itself and never counts towards the move's toast (the S13 review's P3-5).
type moveHolds[K comparable] struct {
	why  map[K]string
	work map[K]bool
}

func newMoveHolds[K comparable]() moveHolds[K] {
	return moveHolds[K]{why: map[K]string{}, work: map[K]bool{}}
}

// hold holds k for why; work says that only work in flight holds it.
func (h moveHolds[K]) hold(k K, why string, work bool) {
	h.why[k], h.work[k] = why, work
}

func (r *routeState) set(held map[int64]string, waits map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.held, r.waits = held, waits
}

func (r *routeState) holds(prID int64, backend string) (held, waits string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held[prID], r.waits[backend]
}

// goneMark is a bound place that an ask found gone: a routed backend's
// that a restart or a layout found gone (checkRouted), or the daemon's own
// (checkBound, Engine.rebind). It holds why, the place it asked (at), the
// tick during or after which it asked (Engine.tickSeq) and when the ask
// began (since): the act on it waits for both (markTooNew).
type goneMark struct {
	why   string
	at    terminal.Endpoint
	tick  int64
	since time.Time
}

func (r *routeState) goneWhy(backend string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gone[backend].why
}

func (r *routeState) goneOf(backend string) (goneMark, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.gone[backend]
	return m, ok
}

func (r *routeState) markGone(backend string, m goneMark) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gone == nil {
		r.gone = map[string]goneMark{}
	}
	r.gone[backend] = m
}

func (r *routeState) clearGone(backend string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.gone, backend)
}

// newRestart reports whether n restarts of the routed destination key are
// more than were said, and marks them said.
func (r *routeState) newRestart(key string, n int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.said == nil {
		r.said = map[string]int{}
	}
	if n <= r.said[key] {
		return false
	}
	r.said[key] = n
	return true
}

// routeWait is why PR prID of repository fullName waits for its watch's
// move ("" for none): the move of its own panes is due and stopped short,
// its watch's destination waits to be bound, or that destination's place
// is marked gone (checkRouted) and is about to be bound again.
func (e *Engine) routeWait(prID int64, fullName string) string {
	if e.d.Routes == nil || e.cfg == nil {
		return ""
	}
	b := e.cfg.RepoPanesBackend(fullName)
	held, waits := e.routes.holds(prID, b)
	switch {
	case held != "":
		return "its panes move with its watch's: " + held
	case b != "" && waits != "":
		return "its watch's panes wait to move to " + e.cfg.ReviewPanesOn(b).Where() + ": " + waits
	case b != "" && e.routes.goneWhy(b) != "":
		return "its watch's panes on " + b + " are bound again: " + e.routes.goneWhy(b)
	}
	return ""
}

// routeDown is why the PRs of repository fullName wait while the routed
// destination of its watch's panes does not answer ("" for none, or a
// watch on the own binding): the router could not list it at its last
// snapshot (Routes.Down), so nothing of its PRs starts or opens there; the
// other watches go on (the S13 review's P3-2).
func (e *Engine) routeDown(fullName string) string {
	if e.d.Routes == nil || e.cfg == nil {
		return ""
	}
	b := e.cfg.RepoPanesBackend(fullName)
	if b == "" {
		return ""
	}
	err := e.d.Routes.Down()[b]
	if err == nil {
		return ""
	}
	return "its watch's panes on " + e.cfg.ReviewPanesOn(b).Where() + " wait: the server does not answer: " + execx.Redact(err.Error())
}

// moveWatches is one try of the watches' moves of their panes, at a tick
// before dispatch (see the file's comment). None while the daemon's own
// move is due (it takes every PR), on a dry run, `magnum daemon --once`,
// or an engine with no router or no agents.
func (e *Engine) moveWatches(ctx context.Context) {
	if e.d.Routes == nil || e.d.DryRun || e.once || e.d.Agents == nil || e.cfg == nil || e.panesMoving() != "" {
		return
	}
	held, waits := newMoveHolds[int64](), newMoveHolds[string]()
	byPR, err := e.st.HerdrIDsByPR(ctx)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the panes' ids for the watches' moves")
		return
	}
	for _, b := range e.cfg.RoutedBackends() {
		if why, work := e.bindRouted(ctx, b, byPR, held); why != "" {
			waits.hold(b, execx.Redact(why), work)
		}
	}
	if byPR, err = e.st.HerdrIDsByPR(ctx); err != nil {
		e.warnUnlessStopped(ctx, err, "read the panes' ids for the watches' moves")
		return
	}
	for _, id := range slices.Sorted(maps.Keys(byPR)) {
		if ctx.Err() != nil {
			return
		}
		e.moveRoutedPR(ctx, id, byPR[id], waits, held)
	}
	if byPR, err = e.st.HerdrIDsByPR(ctx); err == nil { // what the moves left
		e.dropRoutedRecords(ctx, byPR)
	}
	e.routes.set(held.why, waits.why)
	e.noteWatchMoves(ctx, held, waits)
}

// prsOn are the PRs of byPR that hold an id of the routed destination of
// backend.
func prsOn(byPR map[int64][]string, backend string) []int64 {
	var out []int64
	for id, ids := range byPR {
		if slices.ContainsFunc(ids, func(x string) bool { b, _, err := terminal.Route(x); return err == nil && b == backend }) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// bindRouted has the routed destination of backend b bound at the config's
// place, and says why it waits ("" once it is): a record of that place
// whose place is still there needs nothing. Its PRs on another place (an
// old record) are parked there first, each refusal held in held; those on
// a place that is gone (goneStill: asked once more, a tick after its mark)
// forget their ids unparked, once no round or job of theirs holds them.
func (e *Engine) bindRouted(ctx context.Context, b string, byPR map[int64][]string, held moveHolds[int64]) (why string, work bool) {
	want := e.cfg.ReviewPanesOn(b)
	rec, ok, err := app.RecordedRouted(ctx, e.st, b)
	if err != nil {
		return "its record cannot be read: " + err.Error(), false
	}
	gone, wait := e.goneStill(ctx, b)
	if wait != "" {
		return wait, false
	}
	if ok && rec.Same(want) && gone == "" {
		return "", false
	}
	if why, work := e.leaveRouted(ctx, b, prsOn(byPR, b), want, gone, held); why != "" {
		return why, work
	}
	bound, err := e.bindPanes(ctx, want)
	if err != nil {
		return bindRefused(want, err), false
	}
	if err := e.d.Routes.Rebind(b, bound); err != nil {
		return fmt.Sprintf("%s does not open: %v", bound.WhereBound(), err), false
	}
	raw, _ := json.Marshal(bound.Recorded())
	if err := e.st.SetKV(ctx, store.KVRoutedPanes(b), string(raw)); err != nil {
		return "the registry cannot record its place: " + err.Error(), false
	}
	e.routes.clearGone(b)
	e.event(ctx, "info", "", "herdr.watch_panes_bound", fmt.Sprintf("the review panes of %s are bound to %s",
		strings.Join(e.watchesOn(b), " and "), bound.WhereBound()), map[string]any{"backend": b, "scope": bound.Scope, "instance": bound.Instance})
	return "", false
}

// goneStill is whether the routed place of backend b that a restart or a
// layout marked gone (checkRouted) is gone still (gone, the mark's reason;
// "" when no mark holds or the place is back), and why the watch waits to
// know (wait). The mark acts as the daemon's own binding's does
// (movePanes, boundStill; the S13 review's P2-1): never in the tick of the
// mark, nor sooner than goneAskAfter after it (markTooNew; the S13 fix
// review's P3-1 and P3-2), since a Rex server that answers its first List
// after a restart before it restored its sessions shows the bound session
// gone, and a bind of the label then would make a twin of the session Rex
// restores; and after that only once the place, asked once more, is gone
// still (ErrGone, a herdr-core core in a new state). A place that answers
// present drops the mark, says so once, and has the sessions a restart
// ended that wait resume now (queueResumes); one that does not answer
// keeps it, and the next tick asks again.
func (e *Engine) goneStill(ctx context.Context, b string) (gone, wait string) {
	m, ok := e.routes.goneOf(b)
	switch {
	case !ok:
		return "", ""
	case e.markTooNew(m):
		return "", fmt.Sprintf("%s answered gone (%s): the daemon asks it once more at a later tick, no sooner than %s after, "+
			"before its PRs forget their ids", m.at.WhereBound(), m.why, goneAskAfter)
	case e.d.BindPanes == nil:
		return m.why, ""
	}
	got, err := e.d.BindPanes(ctx, m.at)
	switch {
	case err != nil && errors.Is(err, terminal.ErrGone), err == nil && m.at.Instance != "" && got.Instance != m.at.Instance:
		return m.why, ""
	case err != nil:
		return "", execx.Redact(fmt.Sprintf("%s, marked gone (%s), does not answer the daemon's second ask (%s): it asks again at "+
			"the next tick", m.at.WhereBound(), m.why, textx.FirstLine(err.Error())))
	}
	e.routes.clearGone(b)
	e.event(ctx, "info", "", "herdr.watch_panes_back", "the review panes on "+b+" are not bound again: "+m.at.WhereBound()+
		" answered present when the daemon asked once more before their PRs forgot their ids (it had read: "+m.why+"); nothing "+
		"is forgotten, and their rounds go on there", map[string]any{"backend": b, "scope": m.at.Scope, "instance": m.at.Instance})
	e.queueResumes() // panes_restart.go: the sessions its mark held resume in their panes now
	return "", ""
}

// leaveRouted takes PRs prs off the routed destination of backend b before
// it is bound at the config's place want: their ids forgotten without parks
// when its place is gone (gone, a reason; leaveGone), else each parked
// there first. It says why it waits ("" once none holds an id of it), and
// whether only work in flight holds it (work).
func (e *Engine) leaveRouted(ctx context.Context, b string, prs []int64, want terminal.Endpoint, gone string,
	held moveHolds[int64]) (why string, work bool) {
	if len(prs) == 0 {
		return "", false
	}
	if gone != "" {
		release, why := e.leaveGone(ctx, prs, held)
		defer release()
		if why != "" {
			return why, true
		}
	} else if why, work := e.parkToLeave(ctx, prs, want, held); why != "" {
		return why, work
	}
	n, err := e.st.ForgetHerdrIDsOf(ctx, prs)
	if err != nil {
		return "the registry cannot forget their ids: " + err.Error(), false
	}
	how := "parked there"
	if gone != "" {
		how = "nothing parked: " + gone
	}
	e.event(ctx, "info", "", "herdr.watch_panes_moved", fmt.Sprintf("the review panes on %s move to %s (%s; %d sessions forgot their ids "+
		"and resume by their conversations with their PRs' next rounds)", b, want.Where(), how, n), map[string]any{"backend": b, "prs": len(prs)})
	return "", false
}

// parkToLeave parks each of PRs prs where it is before its ids are
// forgotten (parkForMove), and says why they wait ("" once each is parked;
// each refusal held in held; the first you can act on, else the first),
// and whether only work in flight holds them (work: parkForMove's refusal
// with no error, a round in flight or another job's reservation).
func (e *Engine) parkToLeave(ctx context.Context, prs []int64, want terminal.Endpoint, held moveHolds[int64]) (why string, work bool) {
	work = true
	for _, id := range prs {
		if subject, reason, err := e.parkForMove(ctx, id, want); reason != "" {
			held.hold(id, reason, err == nil)
			if why == "" || work && err != nil {
				why = fmt.Sprintf("%s's panes wait to leave: %s", strings.TrimPrefix(subject, "pr:"), reason)
			}
			work = work && err == nil
		}
	}
	return why, why != "" && work
}

// leaveGone reserves PRs prs, whose ids are of a place that is gone, for
// the forget of their ids (release lets them go), and says why they cannot
// forget them yet ("" when they can; each refusal held in held, and then
// none is reserved): a round in flight, which fails there by itself, or
// another job's reservation (a resume after a restart, a fix, a
// whiteboard, an open: parkForMove's rule), which may be acting in the
// place right then.
func (e *Engine) leaveGone(ctx context.Context, prs []int64, held moveHolds[int64]) (release func(), why string) {
	var taken []int64
	release = func() {
		for _, id := range taken {
			e.endEviction(id)
		}
		taken = nil
	}
	for _, id := range prs {
		pr, err := e.st.PRByID(ctx, id)
		if err != nil {
			continue // a PR the registry no longer reads holds nothing
		}
		subject, reason := e.prLabelSubject(ctx, pr), ""
		switch {
		case slices.Contains(store.InFlightStates, pr.State):
			reason = "its round is " + pr.State
		case !e.reserveSlotWork(pr.ID, "its ids are forgotten: the place of its watch's panes is gone"):
			reason = e.heldReason(pr.ID)
		default:
			taken = append(taken, pr.ID)
		}
		if reason != "" {
			held.hold(id, reason, true) // a round in flight or another job: work that ends by itself
			why = cmp.Or(why, fmt.Sprintf("%s's panes wait to leave: %s", strings.TrimPrefix(subject, "pr:"), reason))
		}
	}
	if why != "" {
		release()
	}
	return release, why
}

// watchesOn are the watches whose panes are on the routed destination of
// backend, by name ("watch talkable [sandbox]").
func (e *Engine) watchesOn(backend string) []string {
	var out []string
	for i := range e.cfg.Watches {
		if w := &e.cfg.Watches[i]; e.cfg.WatchRouted(w) && e.cfg.WatchPanesBackend(w) == backend {
			out = append(out, "watch "+e.cfg.WatchName(w))
		}
	}
	return out
}

// moveRoutedPR moves PR id, whose sessions hold ids, to its watch's
// destination when they are another's: parked where it is, then its ids
// forgotten. A refusal, or its destination's wait, is held in held. Ids no
// destination knows are left as they are.
func (e *Engine) moveRoutedPR(ctx context.Context, id int64, ids []string, waits moveHolds[string], held moveHolds[int64]) {
	have := map[string]bool{}
	for _, x := range ids {
		b, _, err := terminal.Route(x)
		if err != nil {
			return
		}
		have[b] = true
	}
	pr, err := e.st.PRByID(ctx, id)
	if err != nil {
		return
	}
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return
	}
	want := e.cfg.RepoPanesBackend(repo.FullName())
	if len(have) == 1 && have[want] {
		return
	}
	if why := waits.why[want]; want != "" && why != "" {
		held.hold(id, "its watch's destination waits: "+why, waits.work[want])
		return
	}
	to := e.destPlace(want)
	subject, reason, err := e.parkForMove(ctx, id, to)
	if reason != "" {
		held.hold(id, reason, err == nil) // no error: a round in flight or another job's reservation
		return
	}
	n, err := e.st.ForgetHerdrIDsOf(ctx, []int64{id})
	if err != nil {
		held.hold(id, "the registry cannot forget its ids: "+err.Error(), false)
		return
	}
	from := slices.Sorted(maps.Keys(have))
	var where []string
	for _, b := range from {
		where = append(where, e.destPlace(b).Where())
	}
	name := repo.WatchOwner // no watch covers it: its owner's
	if w := e.cfg.WatchFor(repo.FullName()); w != nil {
		name = e.cfg.WatchName(w)
	}
	e.event(ctx, "info", subject, "herdr.watch_panes_moved", fmt.Sprintf("watch %s: the PR's panes move from %s to %s (parked there; "+
		"%d sessions forgot their ids and resume by their conversations with its next round)", name, strings.Join(where, " and "),
		to.Where(), n), map[string]any{"from": from, "to": want, "sessions": n})
}

// destPlace is where the destination of backend b is: the daemon's
// binding for "", else the router's routed one, or the config's place
// when the router has none.
func (e *Engine) destPlace(b string) terminal.Endpoint {
	if b == "" {
		return e.d.Binding
	}
	for _, d := range e.d.Routes.Destinations() {
		if d.Backend == b {
			return d.Binding
		}
	}
	return e.cfg.ReviewPanesOn(b)
}

// dropRoutedRecords deletes the record of each routed destination that no
// row holds an id of and no watch selects: a watch sent back, whose PRs
// left it.
func (e *Engine) dropRoutedRecords(ctx context.Context, byPR map[int64][]string) {
	selected := e.cfg.RoutedBackends()
	for _, b := range []string{terminal.BackendHerdr, terminal.BackendRex, terminal.BackendHerdrCore} {
		if slices.Contains(selected, b) || len(prsOn(byPR, b)) > 0 {
			continue
		}
		if _, ok := e.getKV(ctx, store.KVRoutedPanes(b)); ok {
			e.delKV(ctx, store.KVRoutedPanes(b))
			e.event(ctx, "info", "", "herdr.watch_panes_left", "no watch's review panes are on the routed "+b+" destination any more: "+
				"its record goes", map[string]any{"backend": b})
		}
	}
}

// noteWatchMoves records each watch's move that waits under the watch's
// name (KVWatchPanesMove, config.WatchName), says it once per reason and
// toasts it once it has waited panesMoveToastAfter on something you can
// act on (watchMoveWaits); a watch whose move waits no more has its record
// deleted, and so has a record a build before the names wrote under an
// owner alone that no watch is named by now. A held PR no watch covers is
// recorded under none. Of a watch's PRs' waits the record says one you can
// act on when there is one; its destination's wait wins over them.
func (e *Engine) noteWatchMoves(ctx context.Context, held moveHolds[int64], waits moveHolds[string]) {
	type wait struct {
		to              terminal.Endpoint
		subject, reason string
		actionable      bool
	}
	byName := map[string]wait{}
	for _, id := range slices.Sorted(maps.Keys(held.why)) {
		pr, err := e.st.PRByID(ctx, id)
		if err != nil {
			continue
		}
		repo, err := e.st.RepoByID(ctx, pr.RepoID)
		if err != nil {
			continue
		}
		w := e.cfg.WatchFor(repo.FullName())
		if w == nil {
			continue
		}
		name := e.cfg.WatchName(w)
		if cur, ok := byName[name]; !ok || !cur.actionable && !held.work[id] {
			byName[name] = wait{to: e.destPlace(e.cfg.RepoPanesBackend(repo.FullName())), subject: e.prLabelSubject(ctx, pr),
				reason: held.why[id], actionable: !held.work[id]}
		}
	}
	for i := range e.cfg.Watches {
		w := &e.cfg.Watches[i]
		// The destination's wait says it: work alone holds it only when
		// work alone holds each of its PRs (leaveRouted), and its other PRs
		// wait on it (moveRoutedPR).
		if b := e.cfg.WatchPanesBackend(w); e.cfg.WatchRouted(w) && waits.why[b] != "" {
			byName[e.cfg.WatchName(w)] = wait{to: e.cfg.WatchPanes(w), reason: waits.why[b], actionable: !waits.work[b]}
		}
	}
	for _, name := range e.watchMoveKeys() {
		wt, waiting := byName[name]
		if !waiting {
			if _, had := ReadWatchPanesMove(ctx, e.st, name); had {
				e.delKV(ctx, KVWatchPanesMove(name))
			}
			e.routes.needsSince(name, false, time.Time{})
			continue
		}
		e.watchMoveWaits(ctx, name, wt.to, wt.subject, wt.reason, wt.actionable)
	}
}

// watchMoveKeys are the names a watch's move may be recorded under: each
// watch's (config.WatchName), then each owner of a watch that no watch is
// named by, the key a build before the names wrote (no migration: such a
// record is deleted here, and its watch's next wait is recorded under its
// name).
func (e *Engine) watchMoveKeys() []string {
	var out []string
	for i := range e.cfg.Watches {
		out = append(out, e.cfg.WatchName(&e.cfg.Watches[i]))
	}
	for i := range e.cfg.Watches {
		if o := e.cfg.Watches[i].Owner; !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

// watchMoveWaits records the move to to that waits of the watch named
// name, on subject's PR ("" for its destination) for reason, and toasts it
// once it has waited panesMoveToastAfter on something you can act on
// (actionable) with no work in flight between: a round, the fixer or
// another job's reservation ends by itself, and a judge's turn of more
// than half an hour is ordinary (the S13 review's P3-5, as S14's P3-4).
func (e *Engine) watchMoveWaits(ctx context.Context, name string, to terminal.Endpoint, subject, reason string, actionable bool) {
	now := e.now()
	mv := PanesMove{To: to.Recorded(), Since: now, Subject: subject, Reason: reason}
	prev, had := ReadWatchPanesMove(ctx, e.st, name)
	if had && prev.To.Recorded() == mv.To {
		mv.Since = prev.Since
	}
	if !had || prev.Subject != subject || prev.Reason != reason {
		on := ""
		if subject != "" {
			on = " on " + strings.TrimPrefix(subject, "pr:")
		}
		e.event(ctx, "warn", subject, "herdr.watch_panes_move_waits", fmt.Sprintf("the move of watch %s's review panes to %s waits%s: %s; "+
			"its PRs' new rounds wait too, the other watches go on, and the next tick tries again", name, to.Where(), on, reason),
			map[string]any{"watch": name, "to": to.BackendName()})
	}
	if raw, err := json.Marshal(mv); err == nil {
		e.setKV(ctx, KVWatchPanesMove(name), string(raw))
	}
	if needs := e.routes.needsSince(name, actionable, now); actionable && now.Sub(needs) >= panesMoveToastAfter {
		e.urgent("watch-panes-move-waits:"+name, "magnum: watch "+name+"'s panes wait to move to "+to.Where(),
			fmt.Sprintf("Since %s: %s. Its PRs' rounds wait until they move.", mv.Since.Local().Format("15:04"), reason), panesMoveToastSpan)
	}
}

// checkRouted asks whether the bound place b of the routed destination of
// backend is still there, after a restart that may have taken it
// (notePanesRestart): Rex's session that is gone (ErrGone), or a
// herdr-core core in a new state, is marked gone with the tick and the
// time of the mark, and the try of the watches' moves at a later tick, no
// sooner than goneAskAfter after the mark, asks it once more and, gone
// still, binds it again, its PRs' ids forgotten without parks (bindRouted,
// goneStill, markTooNew). A server that does not answer, or a place with
// no ids of its server's, asks nothing.
func (e *Engine) checkRouted(ctx context.Context, backend string, b terminal.Endpoint) {
	if e.d.BindPanes == nil || e.d.DryRun || e.once || b.Socket == "" || b.Scope == "" && b.Instance == "" || e.routes.goneWhy(backend) != "" {
		return
	}
	asked := e.now()
	got, err := e.d.BindPanes(ctx, b)
	var why string
	switch {
	case err != nil && errors.Is(err, terminal.ErrGone):
		why = b.WhereBound() + ", whose ids the registry holds, is gone (" + textx.FirstLine(err.Error()) + ")"
	case err == nil && b.Instance != "" && got.Instance != b.Instance:
		why = fmt.Sprintf("the core of %s has a new state (core %s; the registry's ids are of core %s)", b.Where(), got.Instance, b.Instance)
	}
	if why == "" {
		return
	}
	why = execx.Redact(why)
	e.routes.markGone(backend, goneMark{why: why, at: b, tick: e.tickSeq.Load(), since: asked})
	e.event(ctx, "warn", "", "herdr.panes_gone", "the review panes on "+backend+" are bound again: "+why+"; asked once more at a "+
		"tick "+goneAskAfter.String()+" from now at the soonest and gone still, their PRs' ids are forgotten and their next "+
		"rounds resume there", map[string]any{"backend": backend, "scope": b.Scope, "instance": b.Instance})
}

// routedGoneOf is the routed backend of pane and why its place is marked
// gone (checkRouted); "" for a pane of the daemon's own binding, or of a
// place no mark holds.
func (e *Engine) routedGoneOf(pane string) (backend, why string) {
	if e.d.Routes == nil {
		return "", ""
	}
	b, _, err := terminal.Route(pane)
	if err != nil || b == "" {
		return "", ""
	}
	return b, e.routes.goneWhy(b)
}

// forRepo is ctx naming PR pr's repository for the router's layout
// (app.ForRepo): only with a router, whose new workspace goes to that
// repository's watch's destination.
func (e *Engine) forRepo(ctx context.Context, pr store.PR) context.Context {
	if e.d.Routes == nil {
		return ctx
	}
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return ctx
	}
	return app.ForRepo(ctx, repo.FullName())
}

// repoNameOf is the full name of PR pr's repository, "" when the registry
// cannot read it.
func repoNameOf(ctx context.Context, st *store.Store, pr store.PR) string {
	repo, err := st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return ""
	}
	return repo.FullName()
}

// dropRoutedAfterMove deletes, once the daemon's own move forgot every id
// (movePanes), the records of the routed destinations and of the watches'
// moves: no row holds a routed id any more, and the restarted daemon binds
// each destination a watch selects anew.
func (e *Engine) dropRoutedAfterMove(ctx context.Context) {
	for _, b := range []string{terminal.BackendHerdr, terminal.BackendRex, terminal.BackendHerdrCore} {
		e.delKV(ctx, store.KVRoutedPanes(b))
	}
	if e.cfg == nil {
		return
	}
	for _, name := range e.watchMoveKeys() {
		e.delKV(ctx, KVWatchPanesMove(name))
	}
}

// routedWorkspace reports whether workspace id is a routed destination's
// (its prefix): herdr's sidebar tokens are the own binding's alone.
func routedWorkspace(id string) bool {
	b, _, err := terminal.Route(id)
	return err != nil || b != ""
}
