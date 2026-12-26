package engine

// The machine's services the review side's slots need (internal/services;
// DECISIONS "A machine service that refuses is said once as needing you, and
// the work that needs it waits"): the MySQL of a pool that names databases,
// and the Redis its repository's [[factory.repo]] names. While one is down
// (from its first failed probe), a round of that pool does not start (it
// waits, WaitService, as a round waits for a free slot; a round in a per-PR
// worktree or of another repository goes on, and a round that runs goes
// on), needSlot neither provisions nor evicts nor resumes a release of the
// pool, and the reconcile resumes none of its stalled releases; a schema
// reset that fails while a fresh probe finds the service down counts nothing
// toward the slot's break. Within services.Grace `magnum status` and the
// titles say it is held; past it the daemon says it once per down period: an
// event, an urgent toast, a record in kv (KVServices) that `magnum status`
// and the screens' titles show as needing you; when it answers again, an
// event and an info toast say how long it was down, and the line lifts by
// itself. A service whose answer is unknown (none since the daemon started,
// or one too old: services.State.Trusted) holds the same work, for the
// services this daemon probes, until its probe answers: its wait says
// "waits for the first check of MySQL on 127.0.0.1:3306", and nothing says it
// needs you (poolServiceHold).

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/services"
)

// KVServices holds the down periods of the machine's services the review
// daemon tracks (a JSON list of ServiceRecord): `magnum status` and the
// titles show those whose line stands.
const KVServices = "daemon.services_down"

// serviceToastWindow dedupes a down period's toast (its key names the
// period's start).
const serviceToastWindow = 24 * time.Hour

// ServiceRecord is a service of the machine in a down period, as the review
// daemon keeps it (KVServices): the service, why it is down, the
// repositories whose reviews wait for it and the period.
type ServiceRecord struct {
	Service services.Service `json:"service"`
	Cause   string           `json:"cause,omitempty"`
	Repos   []string         `json:"repos,omitempty"`
	Period  services.Period  `json:"period"`
}

// Line is the record's needs-you line at now: "MySQL on 127.0.0.1:3306
// refuses since 15:35: start it in your database app; reviews of
// example/shop wait for it".
func (r ServiceRecord) Line(now time.Time) string {
	return services.Line(services.Down(r.Service, r.Cause), r.Period.Since, now, services.Waits("reviews", r.Repos))
}

// HeldLine is the record's words at now while its period is within the
// grace (services.Period.InGrace): "MySQL on 127.0.0.1:3306 refuses (since
// 15:35)". The reviews of its repositories wait, and nothing needs you yet:
// `magnum status` and the titles say it is held, and Line comes past the
// grace.
func (r ServiceRecord) HeldLine(now time.Time) string {
	return services.Held(services.Down(r.Service, r.Cause), r.Period.Since, now)
}

// ParseServiceRecords reads KVServices's value (none for "" or a value that
// does not parse).
func ParseServiceRecords(v string) []ServiceRecord {
	var out []ServiceRecord
	if v == "" || json.Unmarshal([]byte(v), &out) != nil {
		return nil
	}
	return out
}

// checkServices starts the due probes of the services the watched pools need
// and moves each one's down period by its cached answer, off the tick's
// time: the tick never waits for a probe. Past the grace a period is said
// once (sayServiceDown); its answer says once how long it was down
// (sayServiceUp). The records go to kv when they changed.
func (e *Engine) checkServices(ctx context.Context) {
	c := e.d.Services
	if c == nil {
		return
	}
	needs := services.PoolNeeds(e.cfg, c.MySQL())
	svcs := make([]services.Service, 0, len(needs))
	for _, n := range needs {
		svcs = append(svcs, n.Service)
	}
	c.Check(ctx, svcs...)
	raw, _ := e.getKV(ctx, KVServices)
	recs, now := ParseServiceRecords(raw), e.now()
	var out []ServiceRecord
	for _, n := range needs {
		r := ServiceRecord{Service: n.Service}
		if i := slices.IndexFunc(recs, func(r ServiceRecord) bool { return r.Service == n.Service }); i >= 0 {
			r = recs[i]
		}
		st := c.State(n.Service)
		r.Repos = n.Repos
		if st.Down {
			r.Cause = st.Cause
		}
		switch r.Period.Track(st, now) {
		case services.SayDown:
			e.sayServiceDown(ctx, r, now)
		case services.SayUp:
			e.sayServiceUp(ctx, r, now)
		}
		if !r.Period.Zero() {
			out = append(out, r)
		}
	}
	e.saveServiceRecords(ctx, raw, out)
}

// saveServiceRecords writes recs to kv when they differ from raw, the value
// read (none: the key goes).
func (e *Engine) saveServiceRecords(ctx context.Context, raw string, recs []ServiceRecord) {
	if len(recs) == 0 {
		if raw != "" {
			e.delKV(ctx, KVServices)
		}
		return
	}
	b, err := json.Marshal(recs)
	if err != nil || string(b) == raw {
		return
	}
	e.setKV(ctx, KVServices, string(b))
}

// sayServiceDown says once that r's service has been down past the grace:
// a warning event and an urgent toast, both with its line.
func (e *Engine) sayServiceDown(ctx context.Context, r ServiceRecord, now time.Time) {
	line := r.Line(now)
	e.event(ctx, "warn", "service:"+r.Service.String(), "daemon.service_down", line,
		map[string]any{"service": r.Service.String(), "since": r.Period.Since})
	e.urgent(fmt.Sprintf("service:%s:%d", r.Service, r.Period.Since.Unix()), "magnum: "+r.Service.Kind+" is down, it needs you",
		line+". magnum checks it every minute and goes on by itself once it answers.", serviceToastWindow)
	e.spool(alertspool.Record{Kind: alertspool.ServiceDown, Tool: alertspool.ToolOf(r.Service.Kind)}) // alerts.go
}

// sayServiceUp says once that r's service answers again, and how long it
// was down: an event and an info toast.
func (e *Engine) sayServiceUp(ctx context.Context, r ServiceRecord, now time.Time) {
	line := services.LiftLine(r.Service, r.Period.Since, r.Period.Answered, now)
	e.event(ctx, "info", "service:"+r.Service.String(), "daemon.service_up", line,
		map[string]any{"service": r.Service.String(), "since": r.Period.Since})
	e.info(notify.Item{Key: fmt.Sprintf("service-up:%s:%d", r.Service, r.Period.Since.Unix()), Title: "magnum: " + line, Line: line})
}

// serviceHold is why a pool's work waits for a service of the machine its
// slots need (poolServiceHold): the service and its words, one that is down
// ("MySQL on 127.0.0.1:3306 refuses since 15:35: start it in your database
// app") or, unchecked, one whose answer is unknown ("waits for the first
// check of MySQL on 127.0.0.1:3306").
type serviceHold struct {
	svc       services.Service
	words     string
	unchecked bool
}

// poolServiceHold is the one answer the review side's work reads of the
// services pool's slots need: a round's gate before its slot (serviceGate),
// and needSlot and the reconcile's stalled releases (poolWaits). It holds for
// the first of them the last probe found down, else for the first whose
// answer is unknown (services.State.Trusted: none since the daemon started,
// or one too old) and that this daemon probes (a watched pool's,
// services.PoolNeeds: a service it never probes would hold the work for
// good), and starts the probe of each such one now; false when every one
// answers, and with no check. Unknown holds what down holds, its words say
// it waits for the check, and it is never said as needing you (no kv
// record, no event, no toast).
func (e *Engine) poolServiceHold(ctx context.Context, pool config.Pool) (serviceHold, bool) {
	c := e.d.Services
	if c == nil {
		return serviceHold{}, false
	}
	svcs := services.ForPool(e.cfg, pool, c.MySQL())
	for _, s := range svcs {
		if st := c.State(s); st.Down {
			return serviceHold{svc: s, words: e.serviceWords(s, st)}, true
		}
	}
	now := e.now()
	var h serviceHold
	held := false
	for _, s := range svcs { // every unknown one's probe starts now: the next tick reads all their answers
		if st := c.State(s); !st.Trusted(now, e.answersSince()) && e.probes(s) {
			c.Check(ctx, s)
			if !held {
				h, held = serviceHold{svc: s, words: services.Unchecked(s, st), unchecked: true}, true
			}
		}
	}
	return h, held
}

// beginAnswers moves servicesSince to the start of the last tick, as one
// begins at now.
func (e *Engine) beginAnswers(now time.Time) {
	since := e.tickStart
	e.servicesSince.Store(&since)
	e.tickStart = now
}

// answersSince is servicesSince, from any goroutine.
func (e *Engine) answersSince() time.Time { return deref(e.servicesSince.Load()) }

// probes reports whether this daemon probes service s: a watched pool needs
// it (checkServices).
func (e *Engine) probes(s services.Service) bool {
	return slices.ContainsFunc(services.PoolNeeds(e.cfg, e.d.Services.MySQL()), func(n services.Need) bool { return n.Service == s })
}

// poolServiceDownNow is the first service pool's slots need that is down
// after a failure that may be the service's: a fresh probe of each
// (services.Checker.Fresh); false when none is (or there is no check).
func (e *Engine) poolServiceDownNow(ctx context.Context, pool config.Pool) (services.Service, services.State, bool) {
	c := e.d.Services
	if c == nil {
		return services.Service{}, services.State{}, false
	}
	for _, s := range services.ForPool(e.cfg, pool, c.MySQL()) {
		if st := c.Fresh(ctx, s); st.Down {
			return s, st, true
		}
	}
	return services.Service{}, services.State{}, false
}

// serviceWords is a down service as a wait says it: "MySQL on
// 127.0.0.1:3306 refuses since 15:35: start it in your database app".
func (e *Engine) serviceWords(s services.Service, st services.State) string {
	return services.Line(services.Down(s, st.Cause), st.Since, e.now(), "")
}

// serviceGate holds a round of pool while a service its slots need is down,
// or its answer is unknown (WaitService, the service's kind its subject,
// unchecked for the wait for its check: poolServiceHold); the zero gate
// otherwise.
func (e *Engine) serviceGate(ctx context.Context, pool config.Pool) gate {
	h, held := e.poolServiceHold(ctx, pool)
	if !held {
		return gate{}
	}
	return gate{reason: WaitService, kind: h.svc.Kind, text: h.words, unchecked: h.unchecked}
}

// poolWaits is why pool's slot work waits ("" when it need not), as a clause
// its callers put after "while": a service its slots need is down, in the
// wait's words, or magnum waits for its check ("magnum waits for the first
// check of MySQL on 127.0.0.1:3306": poolServiceHold). needSlot does nothing
// then, and its callers name it.
func (e *Engine) poolWaits(ctx context.Context, pool config.Pool) string {
	h, held := e.poolServiceHold(ctx, pool)
	switch {
	case !held:
		return ""
	case h.unchecked:
		return "magnum " + h.words
	}
	return h.words
}
