package factory

// The machine's services the factory's work needs (internal/services;
// DECISIONS "A machine service that refuses is said once as needing you, and
// the work that needs it waits"). Each one that is down is an entry of the
// infrastructure hold (Kind HoldInfra, its Service set), never a second hold
// beside it: one record in holds.json for each outage, a NEEDS YOU blocker
// with one alert once it has been down past services.Grace (a down service
// never comes back by itself, so holdNeedsYou's 30 minutes do not apply), and
// one lift that says how long it was down; a flap within services.FlapWindow
// of the lift is the same outage and says nothing new. A MySQL that is down
// stops every stage, as the infrastructure hold of a MySQL that does not
// answer did (with the check, it is that hold); any other that is down (a
// Redis, a Postgres) stops the stages of the tasks of the repositories that
// need it. Each holds the fix claims (launchHold) and the release debts of
// those repositories, and nothing else: a fix of a repository that needs no
// down service claims as before. The check runs while the factory has work
// that needs a service: a live task, PR work that is not idle, a release it
// owes, or the service's own down period. A service whose answer is unknown
// (none since the daemon started, or one too old: the factory checks a
// service only while work needs it, so its cache can hold an "up" from hours
// ago; services.State.Trusted) holds the same work, from the tick in which
// work wants it, which starts its probe, until the next tick reads the
// answer: one hold of its own, Unchecked, whose words say it waits for the
// check ("waits for the first check of MySQL on 127.0.0.1:3306"), never said
// as needing you, no blocker, no alert (serviceHold). Which services a
// repository needs is the one map's (services.ForFactoryRepo and
// FactoryNeeds: its two sections' union, a listed Postgres among them), for
// the down and the unknown alike.

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/services"
)

// waitService is the who of a fix claim's wait for a service of the machine
// (heldError).
const waitService = "service"

// serviceHoldKey is the key of service s's hold in Engine.holds.
func serviceHoldKey(s services.Service) string { return HoldInfra + "@" + s.String() }

// checkServices starts the due probes of the services the factory's work
// needs (servicesWanted) and moves each one's hold by its cached answer
// (trackService); the tick never waits for a probe. A service no repository
// needs any more (the config changed) lets its hold go, quietly.
func (e *Engine) checkServices(ctx context.Context, tasks []registry.Task, now time.Time) {
	if e.d.Services == nil {
		return
	}
	for key, h := range e.holds { // the tick before's waits for a check: this tick's work asks again (serviceHold)
		if h.Unchecked {
			delete(e.holds, key)
		}
	}
	needs := services.FactoryNeeds(e.cfg, e.d.Services.MySQL())
	want := e.servicesWanted(ctx, tasks, needs)
	var svcs []services.Service
	for _, n := range needs {
		if want[n.Service] {
			svcs = append(svcs, n.Service)
		}
	}
	e.d.Services.Check(ctx, svcs...)
	for _, n := range needs {
		if want[n.Service] {
			e.trackService(ctx, n, e.d.Services.State(n.Service), now)
		}
	}
	for key, h := range e.holds {
		if h.Service.Valid() && !slices.ContainsFunc(needs, func(n services.Need) bool { return n.Service == h.Service }) {
			delete(e.holds, key)
			delete(e.blockers, key)
			delete(e.periods, key)
		}
	}
}

// servicesWanted are the services the factory has work for now: the MySQL
// while a task is live (its hold stops every stage), each service of a
// repository with a live task, PR work that is not idle or a release it
// owes, and each service whose down period goes on (its line lifts only at
// its answer).
func (e *Engine) servicesWanted(ctx context.Context, tasks []registry.Task, needs []services.Need) map[services.Service]bool {
	repos, anyLive := map[string]bool{}, false
	byID := make(map[int64]registry.Task, len(tasks))
	for _, t := range tasks {
		byID[t.ID] = t
		if isLive(t) {
			anyLive, repos[strings.ToLower(t.Repo)] = true, true
		}
	}
	if ws, err := e.reg.PRWorkIn(ctx, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview, registry.PRWorkPushing,
		registry.PRWorkReviewing, registry.PRWorkHeld); err == nil {
		for _, w := range ws {
			repos[strings.ToLower(w.Repo)] = true
		}
	}
	e.claimMu.Lock()
	debts, fixDebts := slices.Collect(maps.Keys(e.debts)), slices.Collect(maps.Keys(e.fixDebts))
	e.claimMu.Unlock()
	for _, id := range debts {
		if t, ok := byID[id]; ok {
			repos[strings.ToLower(t.Repo)] = true
		}
	}
	for _, id := range fixDebts {
		if w, err := e.reg.PRWorkByID(ctx, id); err == nil {
			repos[strings.ToLower(w.Repo)] = true
		}
	}
	out := map[services.Service]bool{}
	for _, n := range needs {
		key := serviceHoldKey(n.Service)
		out[n.Service] = e.periods[key] != nil || anyLive && n.Service.Kind == services.KindMySQL ||
			slices.ContainsFunc(n.Repos, func(r string) bool { return repos[strings.ToLower(r)] })
	}
	return out
}

// trackService moves the hold of n's service by st, its answer at now: a
// service that is down holds (its record in holds.json, no event), and once
// its period has lasted past the grace it is a NEEDS YOU blocker with one
// alert (raiseBlocker); a flap that resumes a period said already brings the
// blocker back with no alert. A service that answers again lets its hold go,
// and a period that was said says once, in a hold event and an alert, that it
// answers again and how long it was down.
func (e *Engine) trackService(ctx context.Context, n services.Need, st services.State, now time.Time) {
	key := serviceHoldKey(n.Service)
	p := e.periods[key]
	if p == nil {
		p = &services.Period{}
		e.periods[key] = p
	}
	say := p.Track(st, now)
	if p.Zero() {
		delete(e.periods, key)
	}
	h := e.holds[key]
	if h != nil && h.Unchecked { // the wait for its check: its answer decides now
		delete(e.holds, key)
		h = nil
	}
	switch {
	case st.Known && st.Down:
		if h == nil {
			h = &Hold{Kind: HoldInfra, Service: n.Service}
			e.holds[key] = h
			e.log.Warn("a service of the machine does not answer: the work that needs it holds", "service", n.Service.String(),
				"cause", st.Cause, "repos", n.Repos)
			e.foldMySQLHold(n.Service)
		}
		h.Reason, h.Since, h.Waits = services.Down(n.Service, st.Cause), p.Since, strings.Join(n.Repos, ", ")
		if h.NeedsYou = p.Stands(); !h.NeedsYou { // within the grace: it holds, and says it is held
			return
		}
		line := h.ServiceLine(now)
		if say == services.SayDown {
			e.raiseBlocker(ctx, key, line)
		} else if _, raised := e.blockers[key]; !raised { // the same outage after a flap: its line again, said no more
			e.blockers[key] = line
		}
	case h != nil && st.Known:
		delete(e.holds, key)
		delete(e.blockers, key)
		e.log.Info("a service of the machine answers again", "service", n.Service.String(), "after", now.Sub(h.Since).Round(time.Second))
		if say == services.SayUp {
			line := services.LiftLine(n.Service, p.Since, p.Answered, now)
			e.event(ctx, 0, "hold", registry.PhaseOK, line)
			e.alert(ctx, 0, "factory: "+line)
		}
	}
}

// foldMySQLHold ends, quietly, the infrastructure hold a failed MySQL ping
// started (causeMySQL) once the check holds for svc, the MySQL: one outage
// is one hold.
func (e *Engine) foldMySQLHold(svc services.Service) {
	if h := e.holds[HoldInfra]; svc.Kind == services.KindMySQL && h != nil && h.Reason == causeMySQL {
		delete(e.holds, HoldInfra)
		delete(e.blockers, HoldInfra)
	}
}

// serviceWaits is what of the factory's waits for service hold h, as its
// line says it: every task and the fixes of its repositories for a hold that
// stops every stage (the MySQL's), else the tasks and fixes of them.
func serviceWaits(h Hold) string {
	if h.StopsEveryStage() {
		return services.Waits("every task and the fixes", h.waitRepos())
	}
	return services.Waits("the tasks and fixes", h.waitRepos())
}

// ServiceLine is hold h's needs-you line at now when it is a service's that
// has been down past the grace (NeedsYou: "MySQL on 127.0.0.1:3306 refuses
// since 15:35: start it in your database app; every task and the fixes of
// example/shop wait for it"), as the home screen and `magnum factory
// status` say it; "" for any other hold, a service's within its grace
// among them, which they say is held (HoldWait).
func (h Hold) ServiceLine(now time.Time) string {
	if !h.Service.Valid() || !h.NeedsYou {
		return ""
	}
	return services.Line(h.Reason, h.Since, now, serviceWaits(h))
}

// serviceHolds are the keys of the services' holds in force, sorted.
func (e *Engine) serviceHolds() []string {
	var keys []string
	for key, h := range e.holds {
		if h.Service.Valid() {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// serviceHold is the one answer the factory's work reads of the services of
// the machine svcs it needs: the stages (serviceStopsEveryStage,
// serviceStopsTask), the fix claims (launchHold), the release debts and the
// loops' start trouble (serviceHoldOf). It is the hold of the first of them
// that is down (trackService's; an answer of down no tick tracked yet is
// tracked now), else, when unknown is set (the work wants the service now),
// a hold of the first whose answer is unknown (services.State.Trusted: none
// since the daemon started, or one too old that the tick before did not
// ask for), Unchecked; the probe of each unknown one starts now, and the
// next tick's checkServices drops their holds: the answers decide. nil when every one answers, and with no
// check. Unknown holds exactly what down holds.
func (e *Engine) serviceHold(ctx context.Context, svcs []services.Service, unknown bool) *Hold {
	c := e.d.Services
	if c == nil {
		return nil
	}
	for _, s := range svcs {
		if h := e.holds[serviceHoldKey(s)]; h != nil && !h.Unchecked {
			return h
		}
	}
	now := e.now()
	var held *Hold
	for _, s := range svcs { // every unknown one's probe starts now: the next tick reads all their answers
		st := c.State(s)
		switch {
		case !st.Trusted(now, e.prevTick):
			if unknown {
				c.Check(ctx, s)
				if h := e.uncheckedHold(s, st, now); held == nil {
					held = h
				}
			}
		case st.Down && held == nil: // a probe a wait started answered down, and no tick tracked it yet
			if n, ok := e.serviceNeed(s); ok {
				e.trackService(ctx, n, st, now)
				held = e.holds[serviceHoldKey(s)]
			}
		}
	}
	return held
}

// uncheckedHold is the hold of service s while its answer st is unknown, at
// now (serviceHold): Unchecked, its reason the words of the wait for its
// check, its repositories the ones whose work needs it. One that holds
// already in this tick stays as it is.
func (e *Engine) uncheckedHold(s services.Service, st services.State, now time.Time) *Hold {
	key := serviceHoldKey(s)
	if h := e.holds[key]; h != nil {
		return h
	}
	h := &Hold{Kind: HoldInfra, Service: s, Unchecked: true, Reason: services.Unchecked(s, st), Since: now}
	if n, ok := e.serviceNeed(s); ok {
		h.Waits = strings.Join(n.Repos, ", ")
	}
	e.holds[key] = h
	return h
}

// serviceNeed is service s with the repositories whose work needs it
// (services.FactoryNeeds); false when none does.
func (e *Engine) serviceNeed(s services.Service) (services.Need, bool) {
	needs := services.FactoryNeeds(e.cfg, e.d.Services.MySQL())
	if i := slices.IndexFunc(needs, func(n services.Need) bool { return n.Service == s }); i >= 0 {
		return needs[i], true
	}
	return services.Need{}, false
}

// servicesOf are the services of the machine repo's work needs
// (services.ForFactoryRepo: its [[factory.repo]]'s joined with its
// [[pool]]'s, a listed Postgres among them); none for a repository with no
// [[factory.repo]], and with no check.
func (e *Engine) servicesOf(repo string) []services.Service {
	r, ok := e.cfg.FactoryRepo(repo)
	if !ok || e.d.Services == nil {
		return nil
	}
	return services.ForFactoryRepo(e.cfg, r, e.d.Services.MySQL())
}

// serviceHoldOf is the hold of a service repo's work needs that is down, or
// whose answer is unknown (serviceHold; nil when every one answers): its
// fixes' claims and its release debts wait for it.
func (e *Engine) serviceHoldOf(ctx context.Context, repo string) *Hold {
	return e.serviceHold(ctx, e.servicesOf(repo), true)
}

// serviceStopsEveryStage reports whether a service's hold stops every stage
// (the MySQL's, StopsEveryStage): while it is down, and, while a task would
// run (live), while its answer is unknown.
func (e *Engine) serviceStopsEveryStage(ctx context.Context, live bool) bool {
	if e.d.Services == nil {
		return false
	}
	mysql := e.d.Services.MySQL()
	if _, needed := e.serviceNeed(mysql); !needed {
		return false
	}
	h := e.serviceHold(ctx, []services.Service{mysql}, live)
	return h != nil && h.StopsEveryStage()
}

// serviceStopsTask reports whether a service's hold stops task t: a service
// t's repository needs is down, or its answer is unknown (a Redis's, a
// Postgres's; the MySQL's stops every stage before it).
func (e *Engine) serviceStopsTask(ctx context.Context, t registry.Task) bool {
	return e.serviceHold(ctx, e.servicesOf(t.Repo), true) != nil
}

// mysqlDownNow is the hold of the machine's MySQL after the tick's ping of it
// failed, when the check knows it and a fresh probe finds it down (the hold
// starts now); nil otherwise, and the failed ping is the infrastructure
// hold's cause, causeMySQL, as before.
func (e *Engine) mysqlDownNow(ctx context.Context) *Hold {
	if e.d.Services == nil {
		return nil
	}
	return e.serviceDownNow(ctx, []services.Service{e.d.Services.MySQL()})
}

// serviceRefused is a failure of repo's work (a fix claim's) that may be a
// service's: a refusal (err's words) of a service
// repo needs that a fresh probe finds down (services.Checker.Fresh: one
// probe, unless the answer is younger than 10 seconds). Its hold starts now,
// not at the next minute's probe, and is returned; nil when the failure is
// no such service's (the check said up, or there is no check), which is then
// the work's own, as before.
func (e *Engine) serviceRefused(ctx context.Context, repo string, err error) *Hold {
	if e.d.Services == nil || err == nil || !refusedConn(err) {
		return nil
	}
	return e.serviceDownNow(ctx, e.servicesOf(repo))
}

// serviceDownNow probes each of svcs now (Fresh) and holds for the first that
// is down, as trackService does; nil when none is.
func (e *Engine) serviceDownNow(ctx context.Context, svcs []services.Service) *Hold {
	for _, s := range svcs {
		n, ok := e.serviceNeed(s)
		if !ok {
			continue
		}
		st := e.d.Services.Fresh(ctx, s)
		if !st.Down {
			continue
		}
		e.trackService(ctx, n, st, e.now())
		return e.holds[serviceHoldKey(s)]
	}
	return nil
}

// serviceLiftAlert reports whether an alert of the factory's own (task 0)
// is the news that a service answers again (trackService: "factory: " and
// services.LiftLine), which waits on nobody and stands until it is shown.
func serviceLiftAlert(text string) bool {
	return strings.HasPrefix(text, "factory: ") && strings.Contains(text, services.AnswersAgain)
}

// refusedConn reports whether err reads as a service that refused a connection.
func refusedConn(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "connection refused")
}

// serviceWait is the wait of a fix claim that hold h holds, as its fix.waits
// says it: "MySQL on 127.0.0.1:3306 refuses since 15:35: start it in your
// database app".
func serviceWait(h Hold, now time.Time) heldError {
	return heldError{who: waitService, what: services.Line(h.Reason, h.Since, now, "")}
}
