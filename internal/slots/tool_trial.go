package slots

// The trial of a newer tool version in one free slot of a pool (TryTool).

import (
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

// TryTool tries c's version in free slot of pool, and adopts it when it
// works. The slot is taken as a repair takes one (free to provisioning, so
// no round can claim it), reset to the pool's base as it is now, and set up
// there on the version: the pool's setup, its checks, post_checkout,
// reset_db, then the prepare and ready commands of a round (ready). When all
// pass, the version is the pool's from every checkout's next render on, and
// the slot is free with it. A failure is recorded with its cause (cause, for
// the pool.tool_trial_failed event and ToolNotes), writes nothing as the
// slot's own failure, and the slot is set up again on the adopted version.
//
// err is a trial without an answer: the slot was not to be had (ErrHold,
// store.ErrConflict, ErrLowDisk: nothing changed), a service of the machine
// was down, its checkout could not be readied, ctx ended, or the slot's setup
// failed on the adopted version too, which leaves it broken as any slot. A
// trial that a stop cut leaves the slot provisioning with no step done
// (trialSteps records none), so the provisioning that the daemon's next
// reconcile resumes runs all of them, on the adopted version.
func (m *Manager) TryTool(ctx context.Context, slot store.Slot, pool config.Pool, c ToolCandidate, ready config.Readiness) (cause string, err error) {
	if m.d.DryRun {
		m.dryRun("try %s %s in %s", c.Tool, c.Version, slot.Name)
		return "", nil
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
	fingerprint, err := m.tools().toolFingerprint(ctx, pool)
	if err != nil {
		return "", errors.Join(err, m.endTrial(ctx, sl, pool))
	}
	step := ""
	err = m.trialSteps(ctx, sl, pool, tools, ready, &step)
	if err == nil {
		return "", m.passTrial(ctx, sl, pool, c)
	}
	if ctx.Err() != nil {
		return "", ctx.Err() // the slot stays provisioning
	}
	if down := m.ServiceDown(ctx, pool); down != "" {
		return "", errors.Join(fmt.Errorf("slots: the trial of %s %s in %s failed while %s: %w", c.Tool, c.Version, sl.Name, down, err),
			m.endTrial(ctx, sl, pool))
	}
	// What fails before the version runs anything says nothing about it.
	t := ToolTrial{Version: c.Version, Cause: step + ": " + trialCause(err), Fingerprint: fingerprint, At: m.now(),
		Unproven: step == "reset" || step == "render_mise"}
	if serr := m.saveTrial(ctx, pool, c.Tool, t); serr != nil || t.Unproven {
		return "", errors.Join(fmt.Errorf("slots: the trial of %s %s in %s: %w", c.Tool, c.Version, sl.Name, errors.Join(err, serr)),
			m.endTrial(ctx, sl, pool))
	}
	if err := m.endTrial(ctx, sl, pool); err != nil {
		if ctx.Err() == nil {
			t.Unproven = true
			err = errors.Join(err, m.saveTrial(ctx, pool, c.Tool, t))
		}
		return "", err
	}
	m.event(ctx, "pool:"+pool.Repo, "info", "pool.tool_trial_failed", ToolNote(pool.Repo, c.Tool, c.Version, t.Cause, c.From))
	return t.Cause, nil
}

// takeForTrial takes slot, free and nobody's, for a trial of c: free to
// provisioning, with a new step generation (reviveSlot).
func (m *Manager) takeForTrial(ctx context.Context, slot store.Slot, pool config.Pool, c ToolCandidate) (store.Slot, error) {
	sl, err := m.reload(ctx, slot)
	if err != nil {
		return sl, err
	}
	if sl.Kind != store.SlotKindPool || sl.State != store.SlotFree {
		return sl, fmt.Errorf("slots: try %s in %s, a %s slot in state %s: %w", c.Tool, sl.Name, sl.Kind, sl.State, store.ErrConflict)
	}
	if err := m.checkDisk(sl.Path, pool.MinFreeDiskGB); err != nil {
		return sl, err
	}
	if err := m.Guard(ctx, sl); err != nil {
		return sl, err
	}
	if err := m.git.FetchBranch(ctx, sl.MainClone, pool.Base); err != nil {
		return sl, err
	}
	if err := m.reviveSlot(ctx, sl, "slot:"+sl.Name, store.SlotProvisioning, "tool trial", nil); err != nil {
		return sl, fmt.Errorf("slots: try %s in %s: %w", c.Tool, sl.Name, err)
	}
	m.event(ctx, "slot:"+sl.Name, "info", "slot.tool_trial",
		fmt.Sprintf("trying %s %s in %s; the slots of %s stay on %s until it passes", c.Tool, c.Version, sl.Name, pool.Repo, c.From))
	return m.reload(ctx, sl)
}

// trialSteps sets sl up at the base on tools and runs what a round runs
// there; step names the part that runs. They are no recorded steps: a
// failure is the version's, not the slot's, and a cut trial never resumes.
func (m *Manager) trialSteps(ctx context.Context, sl store.Slot, pool config.Pool, tools map[string]string, ready config.Readiness, step *string) error {
	run := func(ctx context.Context, name string, fn func(ctx context.Context) error) error {
		*step = name
		return fn(ctx)
	}
	if err := run(ctx, "reset", func(ctx context.Context) error {
		if err := m.discarding(ctx, sl, "the reset to origin/"+pool.Base+" for a trial"); err != nil {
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
		return m.ResetRecovering3730(ctx, sl, pool, func(ctx context.Context) error {
			return m.runScripts(ctx, sl, pool.SlotEnv(sl.Name), pool.ResetDB, "reset_db", ProvisionLog(sl.Name), ResetDBTimeout)
		})
	}); err != nil {
		return err
	}
	return run(ctx, "ready", func(ctx context.Context) error { return m.runReady(ctx, sl, pool, ready) })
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
// adoption comes first: a stop in between sets the slot up once more, on
// that version.
func (m *Manager) passTrial(ctx context.Context, sl store.Slot, pool config.Pool, c ToolCandidate) error {
	if err := m.adoptTool(ctx, pool, c.Tool, c.Version); err != nil {
		return errors.Join(err, m.endTrial(ctx, sl, pool))
	}
	m.event(ctx, "pool:"+pool.Repo, "info", "pool.tool_adopted", fmt.Sprintf(
		"%s %s works for %s (tried in %s): its slots move from %s at their next checkout or release", c.Tool, c.Version, pool.Repo, sl.Name, c.From))
	return m.markProvisioned(ctx, sl, pool, nil)
}

// endTrial sets sl up again on the pool's adopted versions, through its
// ordinary provisioning. A slot that fails there too is broken.
func (m *Manager) endTrial(ctx context.Context, sl store.Slot, pool config.Pool) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	err := m.provision(ctx, sl, pool, false)
	if err == nil || ctx.Err() != nil {
		return err
	}
	why := fmt.Errorf("slots: %s after a tool trial: %w", sl.Name, err)
	cur, rerr := m.reload(ctx, sl)
	if rerr != nil || cur.State != store.SlotProvisioning {
		return errors.Join(why, rerr)
	}
	return errors.Join(why, m.d.Store.TransitionSlot(ctx, sl.ID, []string{store.SlotProvisioning}, store.SlotBroken, nil))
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
