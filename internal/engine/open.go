package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// requestOpen handles a `magnum open` request: nothing to do for a PR whose
// session is live or whose round is running (the CLI focuses it); otherwise
// the PR's checkout and sessions are restored in a goroutine of their own
// (like a round: dispatch leaves the PR alone meanwhile), which completes
// the request. OpenPayload.Role is any role of the PR's watch, by name or
// alias ("" = its judge). A whiteboard job holding the PR yields to the
// request (yieldWhiteboard), which goes on once the job let go of it.
func (e *Engine) requestOpen(ctx context.Context, id int64, p OpenPayload) {
	repo, pr, err := e.resolve(ctx, p.PRTarget)
	if err != nil {
		e.complete(ctx, id, err, "")
		return
	}
	w := e.cfg.WatchFor(repo.FullName())
	if w == nil {
		e.complete(ctx, id, fmt.Errorf("%s is not watched (no [[watch]] covers it)", repo.FullName()), "")
		return
	}
	spec, ok := e.cfg.RoleByNameOrAlias(w, p.Role)
	if !ok {
		e.complete(ctx, id, fmt.Errorf("unknown role %q (the roles of %s: %s)", p.Role, repo.FullName(), strings.Join(roleNames(e.cfg.RolesFor(w)), ", ")), "")
		return
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	subject := prSubject(repo, pr.Number)
	// codex_flag.go: on a PR flagged (its own flag, or the factory's stack
	// links', read now) no role of the flag's kind starts or resumes; openPR
	// reads the flag again once the PR holds its slot.
	asked := spec
	f, flagged := e.codexFlagNow(ctx, pr.ID)
	if spec, err = e.openRole(w, spec, f, flagged, label); err != nil {
		e.complete(ctx, id, err, "")
		return
	}
	role := spec.Name
	if s, err := e.st.LiveSessionByPRRole(ctx, pr.ID, role); err == nil && sessionUp(s, spec) {
		e.complete(ctx, id, nil, fmt.Sprintf("%s %s is live in pane %s; nothing to restore", label, role, deref(s.HerdrPaneID)))
		return
	}
	if e.roundActiveBesidesWhiteboard(pr.ID) || slices.Contains(store.InFlightStates, pr.State) {
		e.complete(ctx, id, nil, fmt.Sprintf("%s has a round running (%s); its sessions start with it", label, pr.State))
		return
	}
	if why := e.panesMoving(); why != "" { // pane_move.go: a restore would open panes in the old session
		e.complete(ctx, id, fmt.Errorf("%s: the daemon is %s, then restarts; run `magnum open %s` again in a minute", label, why, label), "")
		return
	}
	if why := e.routeWait(pr.ID, repoNameOf(ctx, e.st, pr)); why != "" { // watch_move.go
		e.complete(ctx, id, fmt.Errorf("%s waits for its watch's move: %s; run `magnum open %s` again once it moved", label, why, label), "")
		return
	}
	if why := e.routeDown(repoNameOf(ctx, e.st, pr)); why != "" { // watch_move.go
		e.complete(ctx, id, fmt.Errorf("%s: %s; run `magnum open %s` again once it answers", label, why, label), "")
		return
	}
	switch {
	case e.d.DryRun:
		e.rec.Record(ctx, subject, "open", fmt.Sprintf("restore the %s session in a slot and pin it", role))
		e.complete(ctx, id, nil, "dry run: would restore "+label+" and pin it")
		return
	case e.d.Agents == nil || e.d.Slots == nil:
		e.complete(ctx, id, errors.New("the daemon has no agents or slots manager"), "")
		return
	}
	if e.rebootDraining(ctx) { // reboot_drain.go: a restore starts work a reboot cuts
		e.complete(ctx, id, errRebootDrainRefusal, "")
		return
	}
	if e.yieldWhiteboard(pr.ID, id, "magnum open") { // whiteboard.go: the request goes on once the job let go of the PR
		return
	}

	rctx, cancel := context.WithCancel(ctx)
	if !e.reserve(pr.ID, &roundHandle{cancel: cancel, open: true}) {
		cancel()
		e.complete(ctx, id, fmt.Errorf("%s: %s; run `magnum open %s` again shortly", label, e.heldReason(pr.ID), label), "")
		return
	}
	e.mu.Lock()
	e.inflight[id] = true
	e.mu.Unlock()
	e.roundWG.Go(func() {
		defer func() {
			e.unreserve(pr.ID)
			e.mu.Lock()
			delete(e.inflight, id)
			e.mu.Unlock()
		}()
		e.safely(rctx, "open", subject, func() {
			res, err := e.openPR(rctx, repo, *w, pr, asked)
			if rctx.Err() != nil && ctx.Err() != nil {
				return // daemon shutdown: the request stays pending for the next start
			}
			fctx := context.WithoutCancel(rctx)
			if err != nil {
				e.event(fctx, "warn", subject, "pr.open_failed", "magnum open: "+err.Error(), nil)
			}
			e.complete(fctx, id, err, res)
		}, func(ctx context.Context, msg string) {
			e.complete(ctx, id, fmt.Errorf("magnum open panicked: %s", msg), "")
		})
	})
}

// openFlagBy is the flag's By of a refusal `magnum open` found before it
// started a Codex role (openPR).
const openFlagBy = "magnum open"

// openPR gives pr a checkout and live sessions again for a human: its own
// claimed/held slot, where reviewed_sha (else the head) is checked out when
// the slot holds no checkout yet, else a slot claimed at that commit
// (claimFor: a free pool slot, none free → a slot is provisioned or evicted
// and the request fails with "try again", or a per-PR worktree); the
// workspace gets a pane per role that runs every round (runs = "always") and
// one for role when it runs on demand; the judge, role's agent and every
// other agent with a conversation to resume (ResumeID; never for
// session_source "none") are started or resumed; the PR and the slot are
// pinned and the slot is held. Unless open_hold is 0 or a lasting pin keeps
// the PR already, the pin is a hold that ends by itself (holdOpened,
// open_hold.go). A failure after a fresh Reserve parks what started and
// releases that slot again (a claimed slot is neither evictable nor
// reclaimed otherwise). asked is the role the request named; the PR's
// Codex flag, read again once the PR holds its checkout (codexFlagNow, as a
// round's setup reads it), decides what opens: the fallback judge in a
// judge of the flag's kind's place, no role of that kind laid out or
// started (openRole, openRoles), so a flag that came while the slot was
// claimed keeps its kind off too. A Codex role's start that finds a
// refusal in the PR's Codex sessions fails the open and flags the PR
// (refusedJob, by openFlagBy).
func (e *Engine) openPR(ctx context.Context, repo store.Repo, w config.Watch, pr store.PR, asked config.Role) (res string, err error) {
	full := repo.FullName()
	label := fmt.Sprintf("%s#%d", full, pr.Number)
	subject := prSubject(repo, pr.Number)
	src := e.d.Identities[pr.Identity]
	if src == nil {
		return "", fmt.Errorf("identity %q is not configured", pr.Identity)
	}
	pool := e.cfg.PoolFor(full)

	// 1. A checkout of the PR.
	slot, has, err := e.slotOf(ctx, pr.ID)
	if err != nil {
		return "", err
	}
	schemaNote := ""
	switch {
	case has && (slot.State == store.SlotClaimed || slot.State == store.SlotHeld):
		// The PR's own slot keeps its databases as they are: a person may
		// have migrated them on purpose.
		if deref(slot.CheckedOutSHA) == "" {
			if slot, err = e.checkoutAt(ctx, slot, pr, pool, reviewedTarget(pr)); err != nil {
				return "", err
			}
		}
	case has && !(slot.Kind == store.SlotKindPerPR && slot.State == store.SlotProvisioning):
		return "", fmt.Errorf("%s: slot %s is %s; try again once it settles (`magnum slots list`)", label, slot.Name, slot.State)
	default:
		slot, schemaNote, err = e.claimFor(ctx, pr, repo, "magnum open")
		if pool != nil && slot.ID != 0 { // a free pool slot reserved just now
			defer func() {
				if err != nil && ctx.Err() == nil { // on shutdown the request is replayed and Reserve finds the slot
					e.releaseReserved(context.WithoutCancel(ctx), pr, slot, *pool, subject)
				}
			}()
		}
		switch {
		case errors.Is(err, slots.ErrNoFreeSlot) && pool != nil:
			return "", fmt.Errorf("no free %s slot right now; one is being provisioned or freed, run `magnum open %s` again shortly", pool.Repo, label)
		case err != nil:
			return "", err
		}
	}

	// 2. Sessions, of the roles the PR's flag, read now, leaves open.
	f, flagged := e.codexFlagNow(ctx, pr.ID)
	role, err := e.openRole(&w, asked, f, flagged, label)
	if err != nil {
		return "", err
	}
	roles := e.openRoles(&w, f, flagged)
	var layout, start []config.Role
	for _, r := range roles {
		if r.Judge || r.Runs == config.RunsAlways {
			layout = append(layout, r)
		}
		switch {
		case r.IsShell():
		case r.Judge || r.Name == role.Name:
			start = append(start, r)
		case r.Runs == config.RunsAlways:
			if id, _ := e.d.Agents.ResumeID(ctx, pr.ID, agents.Role(r.Name)); id != "" {
				start = append(start, r)
			}
		}
	}
	for _, kind := range agentKinds(start) {
		if err := e.d.Agents.Preflight(ctx, kind); err != nil && isLogin(err) {
			return "", err
		}
	}
	job := &roundJob{pr: pr, repo: repo, watch: w, pool: pool, slot: slot, hasSlot: true}
	env, err := e.paneEnv(ctx, job, src, deref(slot.CheckedOutSHA))
	if err != nil {
		return "", err
	}
	ws, err := e.ensureWorkspace(ctx, pr, slot.Path, env, fmt.Sprintf("%s#%d", repo.Name, pr.Number), layout)
	if err != nil {
		return "", fmt.Errorf("workspace: %w", err)
	}
	if ws.Panes[agents.Role(role.Name)] == "" { // an on-demand role
		if ws, err = e.ensurePane(ctx, pr, ws, slot.Path, env, role); err != nil {
			return "", fmt.Errorf("%s pane: %w", role.Name, err)
		}
	}
	for _, r := range judgeFirst(start) {
		if _, err := e.ensureAgent(ctx, pr, r, ws, false, effortFull); err != nil {
			// codex_refused.go: a refusal the start found in the PR's Codex
			// sessions flags the PR, as any job's (the T6 fix-1 review's
			// P3-7): the next open gives its Codex roles' place to the
			// fallback, and no round starts Codex on it.
			if ref, ok := e.prRefusalOf(ctx, pr.ID, err); ok {
				e.refusedJob(ctx, repo, &w, pr, pr.HeadSHA, openFlagBy, ref)
			}
			return "", fmt.Errorf("start %s: %w", r.Name, err)
		}
	}

	// 3. Pinned to the human: no round, eviction or cleanup touches it. A
	// hold (open_hold.go) ends the pin by itself.
	hold, held, err := e.holdOpened(ctx, pr, pr.Pinned || slot.Pinned)
	if err != nil {
		return "", err
	}
	if err := e.st.UpdatePR(ctx, pr.ID, func(u *store.PRUpdate) { u.Set("pinned", true) }); err != nil {
		return "", err
	}
	if !slot.Pinned {
		if err := e.d.Slots.Pin(ctx, slot); err != nil {
			return "", fmt.Errorf("pin %s: %w", slot.Name, err)
		}
	}
	_ = e.st.TransitionSlot(ctx, slot.ID, []string{store.SlotClaimed}, store.SlotHeld, nil)

	pane := ws.Panes[agents.Role(role.Name)]
	if s, err := e.st.LiveSessionByPRRole(ctx, pr.ID, role.Name); err == nil && deref(s.HerdrPaneID) != "" {
		pane = deref(s.HerdrPaneID)
	}
	at := deref(slot.CheckedOutSHA)
	data := map[string]any{"slot": slot.Name, "pane": pane, "role": role.Name}
	pinned, kept := "pinned", fmt.Sprintf("pinned; `magnum unpin %s` lets reviews use it again", label)
	if held {
		now := e.now()
		data["until"] = hold.Until
		pinned = "held until " + waitClock(hold.Until, now)
		kept = fmt.Sprintf("%s, longer while you type in its panes (%s after your last input); `magnum pin %s` keeps it, `magnum unpin %s` hands it back now",
			heldWords(hold.Until, now), humanDuration(e.cfg.Daemon.HumanCooldown.Duration), label, label)
	}
	e.event(ctx, "info", subject, evPROpened, fmt.Sprintf("magnum open: restored in %s at %s, %s", slot.Name, textx.ShortSHA(at), pinned), data)
	return fmt.Sprintf("restored %s in %s at %s (%s); %s pane %s%s",
		label, slot.Name, textx.ShortSHA(at), kept, role.Name, pane, schemaNote), nil
}

// openRole is the role `magnum open` opens when asked for spec on a PR
// with flag f (flagged: it has one; codexFlagNow): spec, unless it runs on
// the flag's kind; then the judge gives its place to the fallback judge
// (openFallback), as in a round, and any other role of that kind is
// refused, naming the flag in its Sentence's words, or what cannot be read
// for a flag that cannot be (label names the PR).
func (e *Engine) openRole(w *config.Watch, spec config.Role, f CodexFlag, flagged bool, label string) (config.Role, error) {
	if !flagged || spec.AgentKind() != cmpKind(f.Kind) {
		return spec, nil
	}
	if fb, ok := e.openFallback(w, f); ok && spec.Judge {
		return fb, nil
	}
	if f.unread {
		return config.Role{}, fmt.Errorf("%s: %s runs on %s, and %s; %s", label, spec.Name, f.Who(), f.SkipReason(), OpenFlagWords)
	}
	return config.Role{}, fmt.Errorf("%s: %s runs on %s: %s; %s", label, spec.Name, f.Who(), f.Sentence(label), OpenFlagWords)
}

// OpenFlagWords end the daemon's refusal of `magnum open` of a role of the
// kind a PR's Codex flag names (openRole), by which the CLI prints no hint
// to resume such a session by hand.
const OpenFlagWords = "magnum opens no session of that kind on a flagged PR"

// OpenFlaggedRole is the role `magnum open` opens when asked for role on a
// PR whose Codex flag is f (flagged: it has one), as the daemon's open does
// (openRole): the flag's fallback judge in place of a judge of the flag's
// kind; role otherwise (a role of that kind the daemon then refuses). The
// CLI's open waits for that role's session and focuses its pane, and
// OpenRole names it. A flag that cannot be read names no fallback here:
// the daemon's open starts the watch's (OpenFallbackFor), which the CLI
// focuses once the daemon is done.
func OpenFlaggedRole(cfg *config.Config, role config.Role, f CodexFlag, flagged bool) config.Role {
	if !flagged || !role.Judge || role.AgentKind() != cmpKind(f.Kind) {
		return role
	}
	if fb, ok := flagFallback(cfg, f); ok {
		return fb
	}
	return role
}

// OpenFallbackFor is the judge the daemon's open starts in the place of
// role, a judge of Codex's kind, on a PR of repository full whose flag or
// links it cannot read (openFallback): the watch's judge_fallback, when it
// is a declared judge of another kind. Once the daemon is done, the CLI's
// open focuses its live session when the judge it asked for has none.
func OpenFallbackFor(cfg *config.Config, full string, role config.Role) (config.Role, bool) {
	if cfg == nil || !role.Judge || role.AgentKind() != config.KindCodex {
		return config.Role{}, false
	}
	fb, ok := cfg.JudgeFallbackFor(cfg.WatchFor(full))
	if !ok {
		return config.Role{}, false
	}
	return flagFallback(cfg, CodexFlag{Kind: config.KindCodex, Fallback: fb.Name})
}

// openRoles are the roles `magnum open` lays out and starts on a PR with
// flag f (flagged: it has one): the watch's, without the roles of the
// flag's kind, the fallback judge in the judge's place when there is one
// (openFallback), as a round's are (rolesFlagged).
func (e *Engine) openRoles(w *config.Watch, f CodexFlag, flagged bool) []config.Role {
	roles := e.cfg.RolesFor(w)
	if !flagged {
		return roles
	}
	fb, ok := e.openFallback(w, f)
	return withoutKind(roles, cmpKind(f.Kind), fb, ok)
}

// openFallback is the judge that takes the place of a judge of flag f's
// kind: the flag's fallback, or for a flag that cannot be read the watch's
// (judge_fallback), when it is a declared judge of another kind.
func (e *Engine) openFallback(w *config.Watch, f CodexFlag) (config.Role, bool) {
	if f.unread {
		return e.fallbackRole(CodexFlag{Kind: cmpKind(f.Kind), Fallback: e.refusalFallback(w, cmpKind(f.Kind))})
	}
	return e.fallbackRole(f)
}

// claimAtReviewedHead gives pr, which holds no slot (the pool took it back),
// a checkout of its reviewed head for the fix job (fixClaim), as `magnum
// open` claims one: claimFor, whose events name `magnum fix`, with what it
// did to a pool slot's databases (schemaNote). It never pins and never takes
// an open hold.
func (e *Engine) claimAtReviewedHead(ctx context.Context, pr store.PR, repo store.Repo) (slot store.Slot, schemaNote string, err error) {
	return e.claimFor(ctx, pr, repo, fixBy)
}

// claimFor claims a slot for pr, which holds none, at its reviewed head
// (reviewedTarget) for by ("magnum open", "magnum fix"), the command its
// events name: a free pool slot (Reserve and a slot.claimed event; none free
// → a slot is provisioned or evicted, needSlot, and the error is
// slots.ErrNoFreeSlot) or, for a repository without a pool, a per-PR
// worktree (CreatePRWorktree). The commit is checked out (a per-PR worktree
// made at it holds it already), and a pool slot's databases are made to fit
// the checkout (EnsureSchema), since a free slot carries the schema its last
// PR loaded (slots.LazySchema). schemaNote is what that did, for the
// caller's answer ("; loaded the schema of …", or why it could not; ""
// otherwise): a load that fails is no failure, the next round reloads it. It
// never pins and never takes an open hold. A failure after the Reserve
// returns the slot reserved with the error, for the caller to hand back: a
// claimed slot is neither evictable nor reclaimed otherwise.
func (e *Engine) claimFor(ctx context.Context, pr store.PR, repo store.Repo, by string) (slot store.Slot, schemaNote string, err error) {
	return e.claimForAt(ctx, pr, repo, by, reviewedTarget(pr))
}

// claimForAt is claimFor at target: the merge of a PR's parent claims a slot
// at its head, which no review needs to stand on (fix_parent.go).
func (e *Engine) claimForAt(ctx context.Context, pr store.PR, repo store.Repo, by, target string) (slot store.Slot, schemaNote string, err error) {
	full := repo.FullName()
	pool := e.cfg.PoolFor(full)
	if pool == nil {
		w := e.cfg.WatchFor(full)
		if w == nil {
			return store.Slot{}, "", fmt.Errorf("%s is not watched (no [[watch]] covers it)", full)
		}
		if slot, err = e.d.Slots.CreatePRWorktree(ctx, *w, full, pr, target); err != nil {
			return store.Slot{}, "", fmt.Errorf("per-PR worktree: %w", err)
		}
		if deref(slot.CheckedOutSHA) != "" {
			return slot, "", nil
		}
		slot, err = e.checkoutAt(ctx, slot, pr, nil, target)
		return slot, "", err
	}
	subject := prSubject(repo, pr.Number)
	if slot, err = e.d.Slots.Reserve(ctx, pr, *pool); err != nil {
		if errors.Is(err, slots.ErrNoFreeSlot) {
			if why := e.needSlot(ctx, *pool, subject); why != "" { // services.go: no slot is freed while it is down
				err = fmt.Errorf("%w while %s", err, why)
			}
		}
		return store.Slot{}, "", err
	}
	e.event(ctx, "info", subject, "slot.claimed", "reserved "+slot.Name+" for "+by, nil)
	reserved := slot
	if slot, err = e.checkoutAt(ctx, reserved, pr, pool, target); err != nil {
		return reserved, "", err
	}
	note, err := e.ensureSchema(ctx, slot, *pool, by)
	if err != nil {
		return slot, "", err
	}
	if note != "" {
		schemaNote = "; " + note
	}
	return slot, schemaNote, nil
}

// ensureSchema makes the databases of slot, a slot of pool, fit its
// checkout for by ("magnum open", "magnum fix"), the command a failure's
// event names (Slots.EnsureSchema: a pool that reloads a slot's databases on
// a schema change, slots.LazySchema, runs its reset_db when they carry
// another schema or one it does not know). note is what it did, for the
// caller's answer: "loaded the schema of …", or why it could not, with a
// slot.schema_reset_failed warning; "" for nothing. A load that fails is no
// failure, the next round reloads it: only a cancelled ctx's error is
// returned.
func (e *Engine) ensureSchema(ctx context.Context, slot store.Slot, pool config.Pool, by string) (string, error) {
	note, err := e.d.Slots.EnsureSchema(ctx, slot, pool)
	switch {
	case err != nil && ctx.Err() != nil:
		return "", err
	case err != nil:
		e.event(ctx, "warn", "slot:"+slot.Name, "slot.schema_reset_failed", by+": "+err.Error(), nil)
		note = "its databases' schema could not be loaded (the next round reloads it): " + err.Error()
	case !strings.HasPrefix(note, "loaded"):
		note = ""
	}
	return note, nil
}

// reviewedTarget is the commit a checkout of pr for a person or its fixer
// holds: the reviewed one, else the head.
func reviewedTarget(pr store.PR) string {
	if sha := deref(pr.ReviewedSHA); sha != "" {
		return sha
	}
	return pr.HeadSHA
}

// checkoutAt checks target out in slot, pr's (pool nil for a per-PR
// worktree), and returns the slot's row as it is then.
func (e *Engine) checkoutAt(ctx context.Context, slot store.Slot, pr store.PR, pool *config.Pool, target string) (store.Slot, error) {
	var pl config.Pool
	if pool != nil {
		pl = *pool
	}
	// Never under a command that still runs in a shell pane of the PR's
	// there (the shell hold, as a round's setup sees it).
	if err := e.clearShells(ctx, pr, slot, holdClaim); err != nil {
		return store.Slot{}, err
	}
	if err := e.d.Slots.Checkout(ctx, slot, pr, pl, target); err != nil {
		return store.Slot{}, fmt.Errorf("check out %s in %s: %w", textx.ShortSHA(target), slot.Name, err)
	}
	return e.st.SlotByID(ctx, slot.ID)
}

// releaseReserved hands back the slot a failed `magnum open` reserved: the
// PR's sessions are parked (and the panes the park retired closed) and the
// slot released (free).
func (e *Engine) releaseReserved(ctx context.Context, pr store.PR, slot store.Slot, pool config.Pool, subject string) {
	if err := e.d.Agents.Park(ctx, pr); err != nil {
		e.log.Warn("magnum open failed: park", "subject", subject, "err", err)
	} else {
		e.closeRetiredPanes(ctx, pr) // retired_panes.go
	}
	if err := e.handBackSlot(ctx, slot, pool, "open failed"); err != nil {
		e.event(ctx, "warn", "slot:"+slot.Name, "slot.release_failed", "release after a failed magnum open: "+err.Error(), nil)
		return
	}
	e.event(ctx, "info", "slot:"+slot.Name, "slot.released", slot.Name+" released after a failed magnum open", nil)
}

// sessionUp reports whether a live session row of role really runs: an
// agent role needs its agent (a "starting" row or a pane without an agent
// is not up), a shell role its pane.
func sessionUp(s store.Session, role config.Role) bool {
	if role.IsShell() {
		return deref(s.HerdrPaneID) != ""
	}
	return s.State == store.SessionLive && deref(s.AgentName) != ""
}

func roleNames(roles []config.Role) []string {
	out := make([]string, len(roles))
	for i, r := range roles {
		out[i] = r.Name
	}
	return out
}
