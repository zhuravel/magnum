package engine

// The move of magnum's panes to another place: another herdr session, or
// (bridge S11) a Rex session or a herdr-core space, and back. Each server
// numbers its own ids (herdr its workspaces, tabs and panes from w1), so
// the registry's ids are good only where they came from:
// store.KVHerdrPanes records that binding, and the App opens its panes
// there (Deps.Binding), never where the config says. When the config puts
// the review panes elsewhere (config.Config.ReviewPanes: [panes] backend,
// [herdr] review_session on herdr; compared as whole bindings,
// terminal.Endpoint.Same), the daemon moves them. Until then it holds
// whatever would open panes in the old session, as a drain does
// (panesMoving: rounds, retros, curations, the gate, fixes, whiteboards,
// opens). At the first tick with nothing in flight (restartForBuild) it
// rebinds the sessions of every PR that records a herdr id to the panes that
// hold their conversations (Agents.Recover), parks them and closes their
// retired panes, in the old session; binds the new place to its server's
// ids (Deps.BindPanes: Rex's session by its full id, found by its label or
// made, a label two sessions share refused, never guessed; herdr-core's
// core by its id); forgets every id (store.ForgetHerdrIDs: the live rows
// become lost and resume by their conversations); records the bound place;
// toasts once in your session; and exits (ErrRestartForPanes) for launchd to
// start the daemon there (a daemon launchd does not run exits too, and says
// to start it again by hand: panesMovedByHand). A park that is refused, an old server that does
// not answer, or one that is not running (herdr.NoServer) while herdr ids
// are recorded holds the move to the next idle tick, recorded for `magnum
// status` (KVHerdrPanesMove) and toasted once it has waited
// panesMoveToastAfter: herdr restores a session's workspaces when its
// server starts again, and resumes their agents in their conversations, so
// the move waits for that server to park them there (a named old session
// the daemon opens itself, never yours; off herdr `magnum panes up`, which
// each daemon's start runs too). The record of the old session changes
// last, so a move cut short starts again at the next start, where the
// steps done already change nothing. A bound place that is gone (Rex's
// session closed, a herdr-core core with a new state: checkBound) is bound
// again the same way, at an idle tick, without the parks: its panes are
// gone with it, and an old id could name another pane in a new state. Only
// its own ids are forgotten then: a watch's routed destination
// (watch_move.go) is not gone with it, and keeps its ids and its record
// (forgetOwnIDs).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// KVHerdrPanesMove is the move of magnum's panes that waits (PanesMove
	// as JSON): written by each idle tick whose try stopped short, read by
	// `magnum status` and doctor, deleted once the move is done or no longer
	// asked for.
	KVHerdrPanesMove = "herdr.panes_move"
	// panesMoveToastAfter is how long a move waits on a park or the old
	// server before a toast in your session says so, and panesMoveToastSpan
	// how often it says it again.
	panesMoveToastAfter = 30 * time.Minute
	panesMoveToastSpan  = 6 * time.Hour
)

// ErrRestartForPanes is what Tick and Run return once the daemon moved
// magnum's panes to the herdr session the config names: the exit is
// non-zero, so launchd starts it again, and the new daemon's App opens its
// panes there.
var ErrRestartForPanes = errors.New("magnum's panes moved to another place and nothing is in flight; exiting for launchd to start the daemon there")

// errPlaceRebinding marks a layout's error (ensureWorkspace, ensurePane)
// after which the bound place is bound again (rebindWhy): the place's
// failure, not the PR's, so the round that met it uses none of the PR's
// attempts (classifySetup) and waits for the rebind.
var errPlaceRebinding = errors.New("magnum's panes are bound again")

// startByHand is what a daemon launchd does not run says once it moved
// magnum's panes: nothing starts it again in the new session.
const startByHand = "start it again by hand (`magnum daemon`)"

// panesMovedByHand is ErrRestartForPanes for a daemon launchd does not run
// (`magnum daemon` in a terminal): it exits as well, since its App drives
// the old session, and says to start it again by hand.
type panesMovedByHand struct{}

func (panesMovedByHand) Error() string {
	return "magnum's panes moved to another place and nothing is in flight; launchd does not run this daemon, so " +
		"nothing starts it in the new place: " + startByHand
}

func (panesMovedByHand) Is(target error) bool { return target == ErrRestartForPanes }

// panesMoved is the error a daemon exits with once it moved magnum's
// panes: ErrRestartForPanes under launchd, else panesMovedByHand.
func (e *Engine) panesMoved() error {
	if e.supervised {
		return ErrRestartForPanes
	}
	return panesMovedByHand{}
}

// PanesMove is a move of magnum's panes that waits (KVHerdrPanesMove): the
// binding the registry's ids belong to and the destination the config
// names (each as the registry records it: a herdr session as every build
// wrote it), since when it waits, and why the last try stopped short:
// Subject is the PR
// whose park was refused ("" when the old server did not answer or ran
// none, the registry could not be read, or the restart was refused).
type PanesMove struct {
	From    terminal.Endpoint `json:"from"`
	To      terminal.Endpoint `json:"to"`
	Since   time.Time         `json:"since"`
	Subject string            `json:"subject,omitempty"`
	Reason  string            `json:"reason"`
}

// ReadPanesMove reads KVHerdrPanesMove (false when no move waits, or the
// record cannot be read).
func ReadPanesMove(ctx context.Context, st *store.Store) (PanesMove, bool) {
	v, ok, err := st.GetKV(ctx, KVHerdrPanesMove)
	if err != nil || !ok || v == "" {
		return PanesMove{}, false
	}
	var m PanesMove
	if json.Unmarshal([]byte(v), &m) != nil || m.Since.IsZero() {
		return PanesMove{}, false
	}
	return m, true
}

// panesMoveDue is the move this daemon owes: from the binding the
// registry's ids belong to (Deps.Binding) to where the config puts the
// review panes (config.Config.ReviewPanes), when they are two destinations
// (terminal.Endpoint.Same: on herdr two servers, as before; on Rex and
// herdr-core, whose destinations share their server's socket, two sessions
// or spaces), or when the bound place is gone and must be bound again
// (rebindWhy). None for a daemon that knows no binding (a replay's
// engine), a dry run, `magnum daemon --once` (no launchd starts it again)
// or one with no agents to park.
func (e *Engine) panesMoveDue() (from, to terminal.Endpoint, ok bool) {
	from = e.d.Binding
	if e.d.DryRun || e.once || e.d.Agents == nil || e.d.Herdr == nil || from.Socket == "" || e.cfg == nil {
		return terminal.Endpoint{}, terminal.Endpoint{}, false
	}
	to = e.cfg.ReviewPanes()
	return from, to, !from.Same(to) || e.rebindWhy() != ""
}

// panesMoving is why the daemon holds new work for a move of magnum's
// panes ("" = none is due): stopping and draining count it.
func (e *Engine) panesMoving() string {
	from, to, ok := e.panesMoveDue()
	switch {
	case !ok:
		return ""
	case from.Same(to):
		return "binding magnum's panes again in " + to.Where() + ": " + e.rebindWhy()
	}
	return "moving magnum's panes from " + terminal.Between(from, to)
}

// boundCheckEvery is how often, past the daemon's start, a tick asks
// whether the place the registry's ids belong to is still there
// (checkBound): one call of its server's.
const boundCheckEvery = 10 * time.Minute

// goneAskAfter is how long after a mark that a bound place is gone (the
// daemon's own: checkBound; a watch's routed one: checkRouted) the daemon
// asks the place once more, before it acts on the mark (boundStill,
// goneStill): a Rex server that answers its first List after a restart
// before it restored its sessions shows them gone, and its restore takes
// time, not a number of ticks, while a kick starts the next tick at once
// (the S13 fix review's P3-2).
const goneAskAfter = 30 * time.Second

// markTooNew reports whether the act on mark m, a bound place found gone,
// waits for its second ask: that ask comes at a tick begun after the
// mark's tick, never in it (the check every boundCheckEvery marks the
// daemon's own place at the top of the tick whose idle restart acts on it:
// the S13 fix review's P3-1), and no sooner than goneAskAfter after the
// mark.
func (e *Engine) markTooNew(m goneMark) bool {
	return m.tick >= e.tickSeq.Load() || e.now().Sub(m.since) < goneAskAfter
}

// rebindWhy is why the bound place of the registry's ids is gone, so the
// daemon binds its panes again (checkBound): "" while it is there.
func (e *Engine) rebindWhy() string {
	if m := e.rebind.Load(); m != nil {
		return m.why
	}
	return ""
}

// checkBound asks, at the daemon's start and then at most every
// boundCheckEvery at a tick (restartForBuild), and at once (now) when a
// call or the bridge says the place may be gone (checkGone,
// notePanesRestart), whether the bound place the registry's ids belong to
// (Deps.Binding with its server's ids: Rex's session by its full id,
// herdr-core's core by its id) is still there (Deps.BindPanes). Rex's
// session that is gone (a person closed it: ErrGone), or a herdr-core core
// whose state is a new one (another core id: its panes are gone and it
// numbers new ones from t1 again, so an old id could name another pane),
// is marked gone with the tick and the time of the mark: it holds new work
// and, at the first idle tick after the mark's tick and goneAskAfter after
// the mark (markTooNew), is asked once more (boundStill) and, gone still,
// bound again, as a move without the parks (rebindWhy, movePanes). A
// server that does not answer, a place with no ids of its server's
// (herdr's, an old record) or a daemon that owes no move (panesMoveDue's
// guards: a dry run, `magnum daemon --once`, an engine with no agents or no
// herdr, whose hold would never come) asks nothing. Any goroutine may call
// it: one ask at a time (boundMu).
func (e *Engine) checkBound(ctx context.Context, now bool) {
	b := e.d.Binding
	if e.d.BindPanes == nil || e.d.DryRun || e.once || e.d.Agents == nil || e.d.Herdr == nil || e.cfg == nil ||
		b.Socket == "" || b.Scope == "" && b.Instance == "" {
		return
	}
	e.boundMu.Lock()
	defer e.boundMu.Unlock()
	if e.rebindWhy() != "" {
		return
	}
	asked := e.now()
	if !now && !e.boundChecked.IsZero() && asked.Sub(e.boundChecked) < boundCheckEvery {
		return
	}
	e.boundChecked = asked
	got, err := e.d.BindPanes(ctx, b)
	var why string
	switch {
	case err != nil && errors.Is(err, terminal.ErrGone):
		why = b.WhereBound() + ", whose ids the registry holds, is gone (" + textx.FirstLine(err.Error()) + ")"
	case err == nil && b.Instance != "" && got.Instance != b.Instance:
		why = fmt.Sprintf("the core of %s has a new state (core %s; the registry's ids are of core %s, and a new state "+
			"numbers its panes again)", b.Where(), got.Instance, b.Instance)
	}
	if why == "" {
		return
	}
	why = execx.Redact(why)
	e.rebind.Store(&goneMark{why: why, at: b, tick: e.tickSeq.Load(), since: asked})
	e.event(ctx, "warn", "", "herdr.panes_gone", "magnum's panes are bound again: "+why+"; new rounds wait, and the first "+
		"tick with nothing in flight, "+goneAskAfter.String()+" from now at the soonest, asks the place once more and, gone "+
		"still, forgets its ids, binds the config's place and restarts the daemon",
		map[string]any{"from": b.Name, "scope": b.Scope, "instance": b.Instance})
}

// checkGone asks at once whether the bound place is still there
// (checkBound) when err, a layout's (ensureWorkspace, ensurePane) or the
// tick's snapshot's, says that what it named is gone (herdrGone: the
// bridge gives a backend's ErrGone as herdr's not-found code): a bound
// place that is gone answers so (rexterm's Open in a closed session;
// hcterm's every call in a core's new state, its List too), which every
// round and open would otherwise meet until the next check, up to
// boundCheckEvery later. A pane gone in a place that is there costs one
// ask; any other error asks nothing. The ask runs on ctx without its
// cancel (the adapters bound their own calls): a push that cancels the
// round whose layout failed would otherwise fail the ask too, set no
// rebind, and still hold the next check off for boundCheckEvery.
func (e *Engine) checkGone(ctx context.Context, err error) {
	if herdrGone(err) {
		e.checkBound(context.WithoutCancel(ctx), true)
	}
}

// ensureWorkspace is Agents.EnsureWorkspace, and a layout that finds what
// it names gone asks whether the bound place is (layoutGone): its watch's
// destination's, where the router lays it out (watch_move.go).
func (e *Engine) ensureWorkspace(ctx context.Context, pr store.PR, slotPath string, env map[string]string, label string,
	roles []config.Role) (agents.Workspace, error) {
	ws, err := e.d.Agents.EnsureWorkspace(e.forRepo(ctx, pr), pr, slotPath, env, label, roles)
	return ws, e.layoutGone(ctx, e.layoutBackend(ctx, pr, ""), err)
}

// ensurePane is Agents.EnsurePane, and a layout that finds what it names
// gone asks whether the bound place is (layoutGone): the destination of
// the workspace's id.
func (e *Engine) ensurePane(ctx context.Context, pr store.PR, ws agents.Workspace, slotPath string, env map[string]string,
	role config.Role) (agents.Workspace, error) {
	at := ws.WorkspaceID
	ws, err := e.d.Agents.EnsurePane(ctx, pr, ws, slotPath, env, role)
	return ws, e.layoutGone(ctx, e.layoutBackend(ctx, pr, at), err)
}

// layoutBackend is the routed backend a layout of PR pr ran on ("" for the
// daemon's binding): workspace id's prefix when it has one, else the PR's
// watch's destination. Without a router, always "".
func (e *Engine) layoutBackend(ctx context.Context, pr store.PR, workspace string) string {
	if e.d.Routes == nil || e.cfg == nil {
		return ""
	}
	if workspace != "" {
		b, _, _ := terminal.Route(workspace)
		return b
	}
	return e.cfg.RepoPanesBackend(repoNameOf(ctx, e.st, pr))
}

// layoutGone asks whether the bound place is still there when a layout's
// err says what it named is gone, and marks err with errPlaceRebinding
// once the place is bound again: the failure is the place's. The place is
// the daemon's binding's (checkGone) for backend "", else the routed
// destination's of backend (checkRouted), which a watch's move binds again.
func (e *Engine) layoutGone(ctx context.Context, backend string, err error) error {
	if backend != "" {
		if herdrGone(err) {
			e.checkRouted(context.WithoutCancel(ctx), backend, e.destPlace(backend))
		}
		if err != nil && e.routes.goneWhy(backend) != "" {
			return fmt.Errorf("%w (%w)", errPlaceRebinding, err)
		}
		return err
	}
	e.checkGone(ctx, err)
	if err != nil && e.rebindWhy() != "" {
		return fmt.Errorf("%w (%w)", errPlaceRebinding, err)
	}
	return err
}

// recordPanes writes, at startup, the binding the registry's ids belong to
// when nothing records it yet: the App's (Deps.Binding), your herdr session
// while the registry recorded none, where every build before the record
// opened its panes; a herdr binding as every build wrote it
// (terminal.Endpoint.Recorded). A record stays, but for its name while the
// config puts the review panes in the same destination (on herdr a renamed
// [terminal] session: the reveals use the name), and a move's wait is
// dropped once the config no longer asks for one. A dry run and an engine
// that knows no binding (a replay's) write nothing.
func (e *Engine) recordPanes(ctx context.Context) {
	s := e.d.Binding
	if e.d.DryRun || s.Socket == "" || e.cfg == nil {
		return
	}
	if want := e.cfg.ReviewPanes(); s.Same(want) {
		e.delKV(ctx, KVHerdrPanesMove)
		s.Name = want.Name
	}
	s = s.Recorded()
	if v, ok := e.getKV(ctx, store.KVHerdrPanes); ok {
		var rec terminal.Endpoint
		if json.Unmarshal([]byte(v), &rec) == nil && rec.Recorded() == s {
			return
		}
		if !rec.Same(s) {
			return // the App refuses a record it cannot read; one of another destination is the move's to change
		}
	}
	if raw, err := json.Marshal(s); err == nil {
		e.setKV(ctx, store.KVHerdrPanes, string(raw))
	}
}

// movePanes moves magnum's panes from session from to session to, at an
// idle tick (restartForBuild): every PR whose sessions record a herdr id is
// parked and its retired panes closed in the old session, under the PR's
// reservation; then every id is forgotten and the new session recorded. An
// old server that is not running (herdr.NoServer), before or during the
// parks, holds the move as one that does not answer does (moveNoServer):
// herdr restores the panes when it starts. It reports whether the
// move is done; when not, the try's wait is recorded (panesMoveWaits) and
// the next idle tick tries again. A PR whose round is in flight is never
// parked: restartBusy keeps the move off while any is, and the PR's own
// state and reservation are checked again. A rebind of a bound place that
// is gone acts only once its mark is old enough (markTooNew) and the
// place, asked once more, is gone still (boundStill).
func (e *Engine) movePanes(ctx context.Context, from, to terminal.Endpoint) bool {
	var gone string
	if m := e.rebind.Load(); m != nil {
		if e.markTooNew(*m) {
			return false // the next idle tick looks again; checkBound's event said when it asks
		}
		if e.boundStill(ctx, m.why) {
			return false // the place is there: nothing to move
		}
		gone = m.why
	}
	if _, waiting := ReadPanesMove(ctx, e.st); !waiting && !e.movingBegun {
		msg := fmt.Sprintf("moving magnum's panes from %s: parking every PR's sessions in %s", terminal.Between(from, to), from.Name)
		if gone != "" {
			msg = fmt.Sprintf("moving magnum's panes from %s: %s; nothing is parked there, every id is forgotten", terminal.Between(from, to), gone)
		}
		e.event(ctx, "info", "", "herdr.panes_move_begin", msg, map[string]any{"from": from.Name, "to": to.Name})
	}
	e.movingBegun = true
	prs, err := e.st.PRsWithHerdrIDs(ctx)
	if err != nil {
		return e.panesMoveWaits(ctx, from, to, "", "the registry cannot be read: "+err.Error())
	}
	if len(prs) > 0 && gone == "" {
		if _, err := e.d.Herdr.Snapshot(ctx); err != nil {
			if paneServerDown(err) {
				return e.moveNoServer(ctx, from, to, err)
			}
			return e.panesMoveWaits(ctx, from, to, "", fmt.Sprintf("%s does not answer: %v", from.Where(), err))
		}
	}
	bound, err := e.bindPanes(ctx, to)
	if err != nil {
		return e.panesMoveWaits(ctx, from, to, "", bindRefused(to, err))
	}
	if gone != "" {
		// Its panes are gone with it, and an old id could name another's
		// pane: nothing to park. A routed destination's PRs keep their
		// ids (forgetOwnIDs).
		prs = nil
	}
	var held struct{ subject, reason string }
	for _, id := range prs {
		subject, reason, err := e.parkForMove(ctx, id, to)
		switch {
		case ctx.Err() != nil:
			return false // the daemon stops: the next start moves them
		case paneServerDown(err):
			return e.moveNoServer(ctx, from, to, err) // the old server went away meanwhile
		case reason != "" && held.reason == "":
			held.subject, held.reason = subject, reason
		}
	}
	if held.reason != "" {
		return e.panesMoveWaits(ctx, from, to, held.subject, held.reason)
	}
	n, err := e.forgetOwnIDs(ctx, gone)
	if err != nil {
		return e.panesMoveWaits(ctx, from, to, "", "the registry cannot forget the "+backendWord(from)+" ids: "+err.Error())
	}
	raw, _ := json.Marshal(bound.Recorded())
	if err := e.st.SetKV(ctx, store.KVHerdrPanes, string(raw)); err != nil {
		return e.panesMoveWaits(ctx, from, to, "", "the registry cannot record the new session: "+err.Error())
	}
	e.delKV(ctx, KVHerdrPanesMove)
	if gone == "" {
		e.dropRoutedAfterMove(ctx) // watch_move.go: every id is forgotten, the routed ones too
	}
	how := textx.Count(len(prs), "PR's sessions", "PRs' sessions") + " parked in " + from.Name
	if gone != "" {
		how = "nothing parked: " + gone
	}
	next, body := "the daemon restarts there",
		"New rounds open there; `magnum open` reveals it. The conversations resume when the PRs' rounds or opens need them."
	if !e.supervised {
		next = "launchd does not run the daemon: " + startByHand
		body = "launchd does not run the daemon, so nothing starts it in the new place: " + startByHand +
			". The conversations resume when the PRs' rounds or opens need them."
	}
	e.event(ctx, "info", "", "herdr.panes_moved",
		fmt.Sprintf("magnum's panes moved from %s to %s (%s; %d sessions forgot their %s ids and resume by their conversations); %s",
			from.Where(), bound.WhereBound(), how, n, backendWord(from), next),
		map[string]any{"from": from.Name, "to": to.Name, "prs": len(prs), "sessions": n, "scope": bound.Scope, "instance": bound.Instance})
	e.urgent("panes-moved:"+to.Name, "magnum: its review panes moved to "+to.Where(), body, time.Hour)
	return true
}

// forgetOwnIDs forgets the ids of the move of magnum's panes, once it
// parked what it parks: every id when it parked every PR's sessions, the
// routed destinations' too (their sessions parked through the router), and
// only the daemon's own binding's when its bound place is gone (gone, the
// rebind's reason) and it parked nothing: a watch's routed destination
// (watch_move.go) is not gone with it, its agents run there, and its ids,
// forgotten unparked, would have its PRs' next rounds resume each
// conversation a second time (the S13 review's P2-2).
func (e *Engine) forgetOwnIDs(ctx context.Context, gone string) (int64, error) {
	if gone == "" {
		return e.st.ForgetHerdrIDs(ctx)
	}
	var routed []string
	for _, b := range []string{terminal.BackendHerdr, terminal.BackendRex, terminal.BackendHerdrCore} {
		routed = append(routed, terminal.RoutePrefix(b))
	}
	return e.st.ForgetHerdrIDsBut(ctx, routed)
}

// boundStill asks the bound place once more, right before a rebind acts
// (movePanes; the S11 fix review's P3-2), whether it is there after all:
// a Rex server that answered its first List after its restart before it
// restored its sessions showed the bound session gone, which the ask at
// once (checkBound) confirmed, and the rebind would forget the ids, bind
// the label (a twin of the session Rex restores) and restart the daemon.
// The rebind calls it no earlier than a tick after the mark's and
// goneAskAfter after the mark (markTooNew), so Rex has had time to restore.
// A place that answers present (no error, and a herdr-core core of the
// bound id) drops the rebind and its wait, says so once, and reports true:
// the daemon goes on where it is. Gone again, another core, or no answer
// leave the rebind to go on as before (false). why is the rebind's reason.
func (e *Engine) boundStill(ctx context.Context, why string) bool {
	b := e.d.Binding
	if e.d.BindPanes == nil {
		return false
	}
	e.boundMu.Lock()
	defer e.boundMu.Unlock()
	got, err := e.d.BindPanes(ctx, b)
	if err != nil || b.Instance != "" && got.Instance != b.Instance {
		return false
	}
	e.boundChecked = e.now()
	e.rebind.Store(nil)
	e.movingBegun = false
	e.delKV(ctx, KVHerdrPanesMove)
	e.event(ctx, "info", "", "herdr.panes_back", "magnum's panes are not bound again: "+b.WhereBound()+
		" answered present when the daemon asked once more before it forgot their ids (it had read: "+why+"); nothing is "+
		"forgotten, and new rounds go on there", map[string]any{"from": b.Name, "scope": b.Scope, "instance": b.Instance})
	return true
}

// bindPanes binds the move's destination to before the move records it
// (Deps.BindPanes); to as it is when nothing binds.
func (e *Engine) bindPanes(ctx context.Context, to terminal.Endpoint) (terminal.Endpoint, error) {
	if e.d.BindPanes == nil {
		return to, nil
	}
	return e.d.BindPanes(ctx, to)
}

// bindRefused is why the move waits on the bind of its destination to:
// no server runs there (the command that starts it), or the place cannot
// be bound as it is (a Rex label two sessions share: the move never
// guesses).
func bindRefused(to terminal.Endpoint, err error) string {
	if paneServerDown(err) {
		return fmt.Sprintf("no server runs at %s (socket %s) to bind it: start it (`%s`), and the move binds it then",
			to.Where(), to.Socket, paneServerStart(to))
	}
	return fmt.Sprintf("%s cannot be bound to its server's ids (%s): fix it, the move never guesses", to.Where(),
		textx.FirstLine(err.Error()))
}

// paneServerDown reports whether err says that no server runs where the
// panes are: herdr's shape (herdr.NoServer, the bridge's errors too) or
// the contract's class.
func paneServerDown(err error) bool {
	return herdr.NoServer(err) || errors.Is(err, terminal.ErrNoServer)
}

// paneServerStart is the command that starts the server of the panes at
// p: herdr's client of its session, which starts its server, or magnum's
// own server of the backend.
func paneServerStart(p terminal.Endpoint) string {
	if p.BackendName() != terminal.BackendHerdr {
		return "magnum panes up " + p.BackendName()
	}
	return herdrCommand(p.Name)
}

// backendWord names the backend of the panes at p in a sentence, as Where
// does: herdr, Rex or herdr-core (whose ids the registry records).
func backendWord(p terminal.Endpoint) string {
	if p.BackendName() == terminal.BackendRex {
		return "Rex"
	}
	return p.BackendName()
}

// parkForMove parks PR id's sessions and, as every park that works, ends
// the wait of those a restart of the pane server ended and closes its
// retired panes in the old session (endWaitsAndClose), under the PR's
// reservation, and returns the PR's audit
// subject and why it could not ("" = parked): its round in flight, a
// reservation another job holds, or a recovery or park refused or failed,
// whose error it returns too. A PR the registry no longer has is nothing to
// park. Its sessions are first rebound to the panes that hold their
// conversations (Agents.Recover): a server that started again since the
// daemon's start restored its workspaces under new ids and resumed their
// agents, some without the names magnum gave them, and Park finds a
// session's agent only by its name, its pane or its workspace, so such an
// agent would go on in the old session.
func (e *Engine) parkForMove(ctx context.Context, id int64, to terminal.Endpoint) (subject, reason string, err error) {
	pr, err := e.st.PRByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return "", "", nil
	}
	if err != nil {
		return fmt.Sprintf("pr:%d", id), "the registry cannot read it: " + err.Error(), err
	}
	subject = e.prLabelSubject(ctx, pr)
	if slices.Contains(store.InFlightStates, pr.State) {
		return subject, "its round is " + pr.State, nil
	}
	if !e.reserveSlotWork(pr.ID, "its sessions are being parked to move magnum's panes to "+to.Where()) {
		return subject, e.heldReason(pr.ID), nil
	}
	defer e.endEviction(pr.ID)
	_, err = e.d.Agents.Recover(ctx, pr)
	if err == nil {
		err = e.d.Agents.Park(ctx, pr)
	}
	if err == nil {
		err = e.endWaitsAndClose(ctx, pr, false) // as every park that worked: the waits end, the retired panes close
	}
	if err != nil {
		return subject, err.Error(), err
	}
	return subject, "", nil
}

// moveNoServer holds the move while no server runs in the old session
// (herdr.NoServer) and herdr ids are recorded: herdr restores a session's
// workspaces when its server starts again and resumes their agents in
// their conversations, so ids forgotten now would leave those agents to
// nobody, and a round resuming one of the conversations in the new session
// would run it twice. A named old session the daemon opens to start its
// server (openPaneSession, at most every herdrOpenGap); yours it never
// opens (FromApp sets no opener while the panes are there), and the wait
// names the command that starts it. Once the server answers, the next idle
// tick parks what it restored.
func (e *Engine) moveNoServer(ctx context.Context, from, to terminal.Endpoint, cause error) bool {
	if from.BackendName() != terminal.BackendHerdr {
		// Magnum's own server: no program of it survives the stop, but
		// its ids stay until a server answers to park and close them;
		// each daemon's start brings it up while the move from it is owed.
		return e.panesMoveWaits(ctx, from, to, "", fmt.Sprintf(
			"no server runs at %s (socket %s), whose ids the registry holds: start it (`%s`, or `magnum daemon-restart`), "+
				"and the move parks its sessions there", from.Where(), from.Socket, paneServerStart(from)))
	}
	how := "start it (`" + herdrCommand(from.Name) + "`)"
	if e.d.OpenHerdr != nil {
		how = "the daemon opens `" + herdrCommand(from.Name) + "` to start it"
		e.openPaneSession(ctx, cause, "the move of magnum's panes to "+to.Where()+" waits to park what it restores")
	}
	return e.panesMoveWaits(ctx, from, to, "", fmt.Sprintf(
		"no herdr server runs in session %s, which restores magnum's panes when it starts: %s, and the move parks them there",
		from.Name, how))
}

// herdrCommand is the command that opens a client of herdr session name,
// which starts its server: `herdr` for the default session.
func herdrCommand(name string) string {
	if name == "" || name == "default" {
		return "herdr"
	}
	return "herdr --session " + name
}

// panesMoveWaits records why the move's try stopped short (KVHerdrPanesMove,
// which `magnum status` reads), says so in an event once per reason, and
// toasts in your session once the move has waited panesMoveToastAfter. It
// reports false: the move is not done.
func (e *Engine) panesMoveWaits(ctx context.Context, from, to terminal.Endpoint, subject, reason string) bool {
	if ctx.Err() != nil {
		return false
	}
	reason = execx.Redact(reason)
	now := e.now()
	mv := PanesMove{From: from.Recorded(), To: to.Recorded(), Since: now, Subject: subject, Reason: reason} // herdr's as every build wrote them
	prev, had := ReadPanesMove(ctx, e.st)
	if had && prev.From.Recorded() == mv.From && prev.To.Recorded() == mv.To {
		mv.Since = prev.Since
	}
	on := "" // the PR it waits on; the reason says what else it waits on
	if subject != "" {
		on = " on " + strings.TrimPrefix(subject, "pr:")
	}
	if !had || prev.Subject != subject || prev.Reason != reason {
		e.event(ctx, "warn", subject, "herdr.panes_move_waits",
			fmt.Sprintf("the move of magnum's panes from %s waits%s: %s; new rounds wait too, and the next tick with nothing in flight tries again",
				terminal.Between(from, to), on, reason),
			map[string]any{"from": from.Name, "to": to.Name})
	}
	if raw, err := json.Marshal(mv); err == nil {
		e.setKV(ctx, KVHerdrPanesMove, string(raw))
	}
	if now.Sub(mv.Since) >= panesMoveToastAfter {
		e.urgent("panes-move-waits:"+to.Name, "magnum: its panes wait to move to "+to.Where(),
			fmt.Sprintf("Since %s%s: %s. No round starts until they move.", mv.Since.Local().Format("15:04"), on, reason),
			panesMoveToastSpan)
	}
	return false
}
