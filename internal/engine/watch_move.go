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
//     rebind does;
//  2. each PR whose ids are of a destination its watch no longer selects is
//     parked where it is (parkForMove: never in flight, never under another
//     job's reservation; an old server that is down holds it) and forgets
//     its ids (store.ForgetHerdrIDsOf); its next round resumes its
//     conversations in its watch's destination (ResumeID);
//  3. the record of a destination that no row holds and no watch selects
//     goes.
//
// A PR whose move is due waits in dispatch and open (routeWait), and a move
// that stops short is recorded under its watch (KVWatchPanesMove) for
// status and doctor, said once per reason and toasted once it has waited
// panesMoveToastAfter. The daemon's own move (pane_move.go) takes every PR
// and goes first. No migration: the destination is in the ids.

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
// watch's owner (KVWatchPanesMove).
const kvWatchPanesMove = "herdr.panes_move."

// KVWatchPanesMove is the key of watch owner's move of its review panes
// that waits (a PanesMove as JSON): written by each tick whose try stopped
// short, read by `magnum status` and doctor, deleted once the move is done
// or no longer asked for.
func KVWatchPanesMove(owner string) string { return kvWatchPanesMove + owner }

// ReadWatchPanesMove reads watch owner's move that waits (false when none
// does, or the record cannot be read).
func ReadWatchPanesMove(ctx context.Context, st *store.Store, owner string) (PanesMove, bool) {
	v, ok, err := st.GetKV(ctx, KVWatchPanesMove(owner))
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
	// destination of a routed backend waits to be bound, and gone why a
	// routed backend's bound place is gone.
	held  map[int64]string
	waits map[string]string
	gone  map[string]string
	// said is the restarts of each routed destination said, by backend and
	// generation (noteRoutedRestart).
	said map[string]int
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

func (r *routeState) goneWhy(backend string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gone[backend]
}

func (r *routeState) markGone(backend, why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gone == nil {
		r.gone = map[string]string{}
	}
	r.gone[backend] = why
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
// or its watch's destination waits to be bound.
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
	}
	return ""
}

// moveWatches is one try of the watches' moves of their panes, at a tick
// before dispatch (see the file's comment). None while the daemon's own
// move is due (it takes every PR), on a dry run, `magnum daemon --once`,
// or an engine with no router or no agents.
func (e *Engine) moveWatches(ctx context.Context) {
	if e.d.Routes == nil || e.d.DryRun || e.once || e.d.Agents == nil || e.cfg == nil || e.panesMoving() != "" {
		return
	}
	held, waits := map[int64]string{}, map[string]string{}
	byPR, err := e.st.HerdrIDsByPR(ctx)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the panes' ids for the watches' moves")
		return
	}
	for _, b := range e.cfg.RoutedBackends() {
		if why := e.bindRouted(ctx, b, byPR, held); why != "" {
			waits[b] = execx.Redact(why)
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
	e.routes.set(held, waits)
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
// a place that is gone forget their ids at once, unparked.
func (e *Engine) bindRouted(ctx context.Context, b string, byPR map[int64][]string, held map[int64]string) string {
	want := e.cfg.ReviewPanesOn(b)
	rec, ok, err := app.RecordedRouted(ctx, e.st, b)
	if err != nil {
		return "its record cannot be read: " + err.Error()
	}
	gone := e.routes.goneWhy(b)
	if ok && rec.Same(want) && gone == "" {
		return ""
	}
	if why := e.leaveRouted(ctx, b, prsOn(byPR, b), want, gone, held); why != "" {
		return why
	}
	bound, err := e.bindPanes(ctx, want)
	if err != nil {
		return bindRefused(want, err)
	}
	if err := e.d.Routes.Rebind(b, bound); err != nil {
		return fmt.Sprintf("%s does not open: %v", bound.WhereBound(), err)
	}
	raw, _ := json.Marshal(bound.Recorded())
	if err := e.st.SetKV(ctx, store.KVRoutedPanes(b), string(raw)); err != nil {
		return "the registry cannot record its place: " + err.Error()
	}
	e.routes.clearGone(b)
	e.event(ctx, "info", "", "herdr.watch_panes_bound", fmt.Sprintf("the review panes of %s are bound to %s",
		strings.Join(e.watchesOn(b), " and "), bound.WhereBound()), map[string]any{"backend": b, "scope": bound.Scope, "instance": bound.Instance})
	return ""
}

// leaveRouted takes PRs prs off the routed destination of backend b before
// it is bound at the config's place want: their ids forgotten without parks
// when its place is gone (gone, a reason) once no round of theirs is in
// flight (leaveGone), else each parked there first. It says why it waits
// ("" once none holds an id of it).
func (e *Engine) leaveRouted(ctx context.Context, b string, prs []int64, want terminal.Endpoint, gone string, held map[int64]string) string {
	if len(prs) == 0 {
		return ""
	}
	var why string
	for _, id := range prs {
		var subject, reason string
		if gone != "" {
			subject, reason = e.leaveGone(ctx, id)
		} else {
			subject, reason, _ = e.parkForMove(ctx, id, want)
		}
		if reason != "" {
			held[id] = reason
			why = cmp.Or(why, fmt.Sprintf("%s's panes wait to leave: %s", strings.TrimPrefix(subject, "pr:"), reason))
		}
	}
	if why != "" {
		return why
	}
	n, err := e.st.ForgetHerdrIDsOf(ctx, prs)
	if err != nil {
		return "the registry cannot forget their ids: " + err.Error()
	}
	how := "parked there"
	if gone != "" {
		how = "nothing parked: " + gone
	}
	e.event(ctx, "info", "", "herdr.watch_panes_moved", fmt.Sprintf("the review panes on %s move to %s (%s; %d sessions forgot their ids "+
		"and resume by their conversations with their PRs' next rounds)", b, want.Where(), how, n), map[string]any{"backend": b, "prs": len(prs)})
	return ""
}

// leaveGone is why PR id cannot forget its ids in a place that is gone
// yet ("" when it can): its round in flight, which fails there by itself,
// still holds them.
func (e *Engine) leaveGone(ctx context.Context, id int64) (subject, reason string) {
	pr, err := e.st.PRByID(ctx, id)
	if err != nil {
		return fmt.Sprintf("pr:%d", id), ""
	}
	subject = e.prLabelSubject(ctx, pr)
	if slices.Contains(store.InFlightStates, pr.State) {
		return subject, "its round is " + pr.State
	}
	return subject, ""
}

// watchesOn are the owners of the watches whose panes are on the routed
// destination of backend.
func (e *Engine) watchesOn(backend string) []string {
	var out []string
	for i := range e.cfg.Watches {
		if w := &e.cfg.Watches[i]; e.cfg.WatchRouted(w) && e.cfg.WatchPanesBackend(w) == backend {
			out = append(out, "watch "+w.Owner)
		}
	}
	return out
}

// moveRoutedPR moves PR id, whose sessions hold ids, to its watch's
// destination when they are another's: parked where it is, then its ids
// forgotten. A refusal, or its destination's wait, is held in held. Ids no
// destination knows are left as they are.
func (e *Engine) moveRoutedPR(ctx context.Context, id int64, ids []string, waits map[string]string, held map[int64]string) {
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
	if why := waits[want]; want != "" && why != "" {
		held[id] = "its watch's destination waits: " + why
		return
	}
	to := e.destPlace(want)
	subject, reason, _ := e.parkForMove(ctx, id, to)
	if reason != "" {
		held[id] = reason
		return
	}
	n, err := e.st.ForgetHerdrIDsOf(ctx, []int64{id})
	if err != nil {
		held[id] = "the registry cannot forget its ids: " + err.Error()
		return
	}
	from := slices.Sorted(maps.Keys(have))
	var where []string
	for _, b := range from {
		where = append(where, e.destPlace(b).Where())
	}
	owner := repo.WatchOwner
	if w := e.cfg.WatchFor(repo.FullName()); w != nil {
		owner = w.Owner
	}
	e.event(ctx, "info", subject, "herdr.watch_panes_moved", fmt.Sprintf("watch %s: the PR's panes move from %s to %s (parked there; "+
		"%d sessions forgot their ids and resume by their conversations with its next round)", owner, strings.Join(where, " and "),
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

// noteWatchMoves records each watch's move that waits (KVWatchPanesMove),
// says it once per reason and toasts it once it has waited
// panesMoveToastAfter; a watch whose move waits no more has its record
// deleted.
func (e *Engine) noteWatchMoves(ctx context.Context, held map[int64]string, waits map[string]string) {
	type wait struct {
		to              terminal.Endpoint
		subject, reason string
	}
	byOwner := map[string]wait{}
	for _, id := range slices.Sorted(maps.Keys(held)) {
		pr, err := e.st.PRByID(ctx, id)
		if err != nil {
			continue
		}
		repo, err := e.st.RepoByID(ctx, pr.RepoID)
		if err != nil {
			continue
		}
		w := e.cfg.WatchFor(repo.FullName())
		owner := repo.WatchOwner
		if w != nil {
			owner = w.Owner
		}
		if _, ok := byOwner[owner]; !ok {
			byOwner[owner] = wait{to: e.destPlace(e.cfg.RepoPanesBackend(repo.FullName())), subject: e.prLabelSubject(ctx, pr), reason: held[id]}
		}
	}
	for i := range e.cfg.Watches {
		w := &e.cfg.Watches[i]
		if why := waits[e.cfg.WatchPanesBackend(w)]; e.cfg.WatchRouted(w) && why != "" {
			byOwner[w.Owner] = wait{to: e.cfg.WatchPanes(w), reason: why}
		}
	}
	for i := range e.cfg.Watches {
		owner := e.cfg.Watches[i].Owner
		wt, waiting := byOwner[owner]
		if !waiting {
			if _, had := ReadWatchPanesMove(ctx, e.st, owner); had {
				e.delKV(ctx, KVWatchPanesMove(owner))
			}
			continue
		}
		e.watchMoveWaits(ctx, owner, wt.to, wt.subject, wt.reason)
	}
}

// watchMoveWaits records watch owner's move to to that waits, on subject's
// PR ("" for its destination) for reason.
func (e *Engine) watchMoveWaits(ctx context.Context, owner string, to terminal.Endpoint, subject, reason string) {
	now := e.now()
	mv := PanesMove{To: to.Recorded(), Since: now, Subject: subject, Reason: reason}
	prev, had := ReadWatchPanesMove(ctx, e.st, owner)
	if had && prev.To.Recorded() == mv.To {
		mv.Since = prev.Since
	}
	if !had || prev.Subject != subject || prev.Reason != reason {
		on := ""
		if subject != "" {
			on = " on " + strings.TrimPrefix(subject, "pr:")
		}
		e.event(ctx, "warn", subject, "herdr.watch_panes_move_waits", fmt.Sprintf("the move of watch %s's review panes to %s waits%s: %s; "+
			"its PRs' new rounds wait too, the other watches go on, and the next tick tries again", owner, to.Where(), on, reason),
			map[string]any{"watch": owner, "to": to.BackendName()})
	}
	if raw, err := json.Marshal(mv); err == nil {
		e.setKV(ctx, KVWatchPanesMove(owner), string(raw))
	}
	if now.Sub(mv.Since) >= panesMoveToastAfter {
		e.urgent("watch-panes-move-waits:"+owner, "magnum: watch "+owner+"'s panes wait to move to "+to.Where(),
			fmt.Sprintf("Since %s: %s. Its PRs' rounds wait until they move.", mv.Since.Local().Format("15:04"), reason), panesMoveToastSpan)
	}
}

// checkRouted asks whether the bound place b of the routed destination of
// backend is still there, after a restart that may have taken it
// (notePanesRestart): Rex's session that is gone (ErrGone), or a
// herdr-core core in a new state, is bound again at the next try of the
// watches' moves, its PRs' ids forgotten without parks (bindRouted). A
// server that does not answer, or a place with no ids of its server's,
// asks nothing.
func (e *Engine) checkRouted(ctx context.Context, backend string, b terminal.Endpoint) {
	if e.d.BindPanes == nil || e.d.DryRun || e.once || b.Socket == "" || b.Scope == "" && b.Instance == "" || e.routes.goneWhy(backend) != "" {
		return
	}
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
	e.routes.markGone(backend, why)
	e.event(ctx, "warn", "", "herdr.panes_gone", "the review panes on "+backend+" are bound again: "+why+"; their PRs' ids are "+
		"forgotten and their next rounds resume there", map[string]any{"backend": backend, "scope": b.Scope, "instance": b.Instance})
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
	for i := range e.cfg.Watches {
		e.delKV(ctx, KVWatchPanesMove(e.cfg.Watches[i].Owner))
	}
}

// routedWorkspace reports whether workspace id is a routed destination's
// (its prefix): herdr's sidebar tokens are the own binding's alone.
func routedWorkspace(id string) bool {
	b, _, err := terminal.Route(id)
	return err != nil || b != ""
}
