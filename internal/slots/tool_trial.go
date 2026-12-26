package slots

// The trial of a newer tool version in one free slot of a pool (TryTool).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/mysqlx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// triedKey is the kv key that marks slot id as taken by a tool trial, with
// the version it tries: the slot is free again only once it is proved
// (prove), on the version that passed or on the adopted one (wayBack).
func triedKey(id int64) string { return fmt.Sprintf("slot.%d.tool_trial", id) }

// tried reports whether a tool trial took sl and nothing proved it since.
func (m *Manager) tried(ctx context.Context, sl store.Slot) (bool, error) {
	_, ok, err := m.d.Store.GetKV(ctx, triedKey(sl.ID))
	if err != nil {
		m.logErr(ctx, err, "slots: read the record of a tool trial in %s: %v", sl.Name, err)
		return false, fmt.Errorf("slots: read the record of a tool trial in %s: %w", sl.Name, err)
	}
	return ok, nil
}

// TryTool tries c's version in slot of pool, and adopts it when it works.
// The slot is taken in one transaction that needs it free, unpinned, not
// held and not the pool's last free one (store.TakeSpareSlot), after the
// fetch of the base, and is then proved on the version (prove). When it
// passes, the version is the pool's from every checkout's next render on,
// and the slot is free with it. A failure is recorded with its cause
// (cause, for the pool.tool_trial_failed event and ToolNotes), writes
// nothing as the slot's own failure, and the slot is proved again on the
// adopted version (wayBack).
//
// err is a trial without an answer: the slot was not to be had (ErrHold,
// store.ErrConflict, ErrLowDisk: nothing changed), a service of the machine
// was down, its checkout could not be readied, ctx ended, or the slot failed
// on the adopted version too, which leaves it broken as any slot. A trial or
// a way back that a stop cut leaves the slot provisioning and marked
// (triedKey): the provisioning that the daemon's next reconcile resumes is
// its way back.
func (m *Manager) TryTool(ctx context.Context, slot store.Slot, pool config.Pool, c ToolCandidate) (cause string, err error) {
	if m.d.DryRun {
		m.dryRun("try %s %s in %s", c.Tool, c.Version, slot.Name)
		return "", nil
	}
	if m.d.Readiness == nil {
		return "", errors.New("slots: a tool trial needs the repository's ready probes")
	}
	tools, err := m.tools().Versions(ctx, pool)
	if err != nil {
		return "", err
	}
	tools = maps.Clone(tools)
	tools[c.Tool] = c.Version
	sl, err := m.takeForTrial(ctx, slot, pool, c)
	if err != nil {
		return "", err
	}
	step := ""
	err = m.prove(ctx, sl, pool, tools, &step)
	switch {
	case err == nil:
		return "", m.passTrial(ctx, sl, pool, c)
	case ctx.Err() != nil:
		return "", ctx.Err() // the slot stays provisioning
	case step == stepGuard:
		return "", errors.Join(err, m.freeTried(ctx, sl, nil)) // nothing changed
	}
	if down := m.ServiceDown(ctx, pool); down != "" {
		return "", errors.Join(fmt.Errorf("slots: the trial of %s %s in %s failed while %s: %w", c.Tool, c.Version, sl.Name, down, err),
			m.wayBack(ctx, sl, pool))
	}
	fingerprint, ferr := m.tools().toolFingerprint(ctx, pool)
	// What fails before the version runs anything says nothing about it.
	t := ToolTrial{Version: c.Version, Cause: step + ": " + trialCause(err), Fingerprint: fingerprint, At: m.now(),
		Unproven: ferr != nil || step == "reset" || step == "render_mise"}
	if serr := m.saveTrial(ctx, pool, c.Tool, t); serr != nil || t.Unproven {
		return "", errors.Join(fmt.Errorf("slots: the trial of %s %s in %s: %w", c.Tool, c.Version, sl.Name, errors.Join(err, ferr, serr)),
			m.wayBack(ctx, sl, pool))
	}
	if err := m.wayBack(ctx, sl, pool); err != nil {
		if ctx.Err() == nil {
			t.Unproven = true
			err = errors.Join(err, m.saveTrial(ctx, pool, c.Tool, t))
		}
		return "", err
	}
	m.event(ctx, "pool:"+pool.Repo, "info", "pool.tool_trial_failed", ToolNote(pool.Repo, c.Tool, c.Version, t.Cause, c.From))
	return t.Cause, nil
}

// takeForTrial fetches the pool's base, then takes slot for a trial of c.
func (m *Manager) takeForTrial(ctx context.Context, slot store.Slot, pool config.Pool, c ToolCandidate) (store.Slot, error) {
	if err := m.checkDisk(slot.Path, pool.MinFreeDiskGB); err != nil {
		return slot, err
	}
	if err := m.git.FetchBranch(ctx, slot.MainClone, pool.Base); err != nil {
		return slot, err
	}
	if err := m.d.Store.TakeSpareSlot(ctx, slot.ID, store.SlotProvisioning, triedKey(slot.ID), c.Tool+" "+c.Version); err != nil {
		return slot, fmt.Errorf("slots: try %s in %s: %w", c.Tool, slot.Name, err)
	}
	m.event(ctx, "slot:"+slot.Name, "info", "slot.tool_trial",
		fmt.Sprintf("trying %s %s in %s; the slots of %s stay on %s until it passes", c.Tool, c.Version, slot.Name, pool.Repo, c.From))
	return m.reload(ctx, slot)
}

// stepGuard is prove's first step: a failure of it changed nothing.
const stepGuard = "guard"

// prove sets sl up at the pool's base on tools and runs what a round runs
// there: Guard, right before the reset that drops the tracked changes
// (saved first), the pool's setup, its checks, post_checkout, reset_db, then
// a round's prepare and ready commands (runReady). step names the part that
// runs. They are no recorded steps, so a proof always starts from the reset.
func (m *Manager) prove(ctx context.Context, sl store.Slot, pool config.Pool, tools map[string]string, step *string) error {
	run := func(ctx context.Context, name string, fn func(ctx context.Context) error) error {
		*step = name
		return fn(ctx)
	}
	if err := run(ctx, stepGuard, func(ctx context.Context) error { return m.Guard(ctx, sl) }); err != nil {
		return err
	}
	if err := run(ctx, "reset", func(ctx context.Context) error {
		if err := m.d.Store.UpdateSlotFields(ctx, sl.ID, resetCheckout); err != nil {
			return err
		}
		if err := m.discarding(ctx, sl, "the reset to origin/"+pool.Base+" for a tool trial"); err != nil {
			return err
		}
		return m.git.ResetPlaceholder(ctx, sl.Path, placeholder(sl), pool.Base)
	}); err != nil {
		return err
	}
	if _, err := m.setUpSlot(ctx, sl, pool, run, func(context.Context) (map[string]string, error) { return tools, nil }); err != nil {
		return err
	}
	if err := run(ctx, "reset_db", func(ctx context.Context) error {
		if err := m.ResetRecovering3730(ctx, sl, pool, func(ctx context.Context) error {
			return m.runScripts(ctx, sl, pool.SlotEnv(sl.Name), pool.ResetDB, "reset_db", ProvisionLog(sl.Name), ResetDBTimeout)
		}); err != nil {
			return err
		}
		return m.clearResetFailures(ctx, sl.ID)
	}); err != nil {
		return err
	}
	return run(ctx, "ready", func(ctx context.Context) error {
		var ready config.Readiness
		if m.d.Readiness != nil {
			ready = m.d.Readiness(pool.Repo)
		}
		return m.runReady(ctx, sl, pool, ready)
	})
}

// wayBack proves sl, which a trial took, on the pool's adopted versions
// before it is free again. A slot that fails there is broken, unless the
// guard refused it, a service of the machine is down or ctx ended: it then
// stays provisioning, and its next provisioning is the way back again.
func (m *Manager) wayBack(ctx context.Context, sl store.Slot, pool config.Pool) error {
	step := ""
	err := m.ensurePoolWorktree(ctx, sl, pool)
	if err == nil {
		var tools map[string]string
		if tools, err = m.tools().Versions(ctx, pool); err == nil {
			err = m.prove(ctx, sl, pool, tools, &step)
		}
	}
	if err == nil {
		return m.freeTried(ctx, sl, func(ctx context.Context) error { return m.markProvisioned(ctx, sl, pool, nil) })
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	err = fmt.Errorf("slots: %s after a tool trial: %s: %w", sl.Name, cmp.Or(step, "worktree_add"), err)
	if step == "" || step == stepGuard || m.ServiceDown(ctx, pool) != "" {
		m.setLastError(ctx, sl.ID, err)
		return err
	}
	return errors.Join(err, m.d.Store.TransitionSlot(ctx, sl.ID, []string{store.SlotProvisioning}, store.SlotBroken,
		func(u *store.SlotUpdate) { u.Set("last_error", redactErr(err)) }))
}

// freeTried frees sl, which a trial took, with free (nil: as it was, since
// the trial changed nothing), then drops its mark: a stop in between leaves
// a free slot whose next provisioning proves it once more.
func (m *Manager) freeTried(ctx context.Context, sl store.Slot, free func(ctx context.Context) error) error {
	if free == nil {
		free = func(ctx context.Context) error {
			return m.d.Store.TransitionSlot(ctx, sl.ID, []string{store.SlotProvisioning}, store.SlotFree, nil)
		}
	}
	if err := free(ctx); err != nil {
		return err
	}
	return m.d.Store.DeleteKV(ctx, triedKey(sl.ID))
}

// runReady runs a round's prepare and ready commands in sl as the round's
// readiness step does: in the login shell the agents' tools use, all within
// ready.Timeout. The round's Ruby check comes last (RubyPin).
func (m *Manager) runReady(ctx context.Context, sl store.Slot, pool config.Pool, ready config.Readiness) error {
	budget := ready.Timeout
	if budget <= 0 {
		budget = config.DefaultReadyTimeout
	}
	deadline := m.now().Add(budget)
	for _, script := range slices.Concat(ready.Prepare, ready.Ready) {
		left := deadline.Sub(m.now())
		if left <= 0 {
			return fmt.Errorf("ready_timeout (%s) was spent before %s ran", budget, script)
		}
		if err := m.RunLogged(ctx, execx.Cmd{
			Name: execx.LoginShell(), Args: []string{"-lc", script}, Dir: sl.Path, Env: maps.Clone(pool.SlotEnv(sl.Name)),
			Timeout: left, Mutates: true, Label: "ready " + sl.Name + ": " + script,
		}, ProvisionLog(sl.Name)); err != nil {
			return err
		}
	}
	pin, ok := RubyPin(sl.Path)
	if !ok {
		return nil
	}
	res, err := m.d.Run.Run(ctx, execx.Cmd{Name: execx.LoginShell(), Args: []string{"-lc", RubyCheckCommand}, Dir: sl.Path,
		Env: maps.Clone(pool.SlotEnv(sl.Name)), Unset: m.heavyUnset(), Timeout: budget, Label: "ready " + sl.Name + ": " + RubyCheckCommand})
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(string(res.Stdout)), "\n")
	if detail, ok := pin.Verdict(strings.TrimSpace(lines[len(lines)-1])); !ok {
		return errors.New(detail)
	}
	return nil
}

// passTrial adopts c's version, then frees the slot that proved it. The
// adoption comes first: a stop in between proves the slot once more, on that
// version.
func (m *Manager) passTrial(ctx context.Context, sl store.Slot, pool config.Pool, c ToolCandidate) error {
	if err := m.adoptTool(ctx, pool, c.Tool, c.Version); err != nil {
		return errors.Join(err, m.wayBack(ctx, sl, pool))
	}
	m.event(ctx, "pool:"+pool.Repo, "info", "pool.tool_adopted", fmt.Sprintf(
		"%s %s works for %s (tried in %s): its slots move from %s at their next checkout or release", c.Tool, c.Version, pool.Repo, sl.Name, c.From))
	return m.freeTried(ctx, sl, func(ctx context.Context) error { return m.markProvisioned(ctx, sl, pool, nil) })
}

func (m *Manager) saveTrial(ctx context.Context, pool config.Pool, tool string, t ToolTrial) error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return m.d.Store.SetKV(ctx, KVPoolToolTrial(pool.Repo, tool), string(b))
}

// markProvisioned frees sl, set up at its checkout's schema: its databases
// (dbs, nil = look) are recorded first, since a free slot's provisioning no
// longer resumes. lock_sha stays as post_checkout recorded it.
func (m *Manager) markProvisioned(ctx context.Context, sl store.Slot, pool config.Pool, dbs []mysqlx.Database) error {
	if err := m.recordDatabases(ctx, sl, pool, dbs); err != nil {
		return err
	}
	// The setup loaded the checkout's schema, as the release trusted before:
	// a first round of a PR with the same schema does not reload.
	loaded := m.loadedSchema(ctx, sl, pool)
	err := m.d.Store.TransitionSlot(ctx, sl.ID, []string{store.SlotProvisioning}, store.SlotFree, func(u *store.SlotUpdate) {
		u.Set("last_error", nil)
		setSchema(u, loaded)
	})
	if err != nil {
		return fmt.Errorf("slots: mark %s free: %w", sl.Name, err)
	}
	return nil
}

// trialCauseMax bounds a trial's cause, in runes.
const trialCauseMax = 200

// trialCause is the line of a failed command's error output that names its
// cause: the compiler's "fatal error: …" of a native build, else bundler's
// "An error occurred while installing …", else the last line that is neither
// a backtrace's frame nor blank; its exit status when it printed none.
func trialCause(err error) string {
	ee, ok := errors.AsType[*execx.ExitError](err)
	if !ok {
		if errors.Is(err, context.DeadlineExceeded) {
			return "timed out"
		}
		return textx.Clip(textx.FirstLine(execx.Redact(err.Error())), trialCauseMax)
	}
	last := ""
	installing := ""
	for line := range strings.Lines(execx.Redact(ee.Stderr)) {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "fatal error: "); i >= 0 {
			return textx.Clip(line[i:], trialCauseMax)
		}
		switch {
		case strings.HasPrefix(line, "An error occurred while installing "):
			installing = line
		case line == "" || strings.HasPrefix(line, "from ") || strings.HasPrefix(line, "Tasks: TOP =>") || strings.HasPrefix(line, "(See full trace"):
		default:
			last = line
		}
	}
	for _, s := range []string{installing, last} {
		if s != "" {
			return textx.Clip(s, trialCauseMax)
		}
	}
	return fmt.Sprintf("exit %d", ee.Code)
}
