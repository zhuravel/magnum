package slots

// The trial of a newer tool version in one free slot of a pool (TryTool).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/mysqlx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// triedKey is the kv key that marks slot id as taken by a tool trial, with
// the version it tries: the slot is free again only once it is proved
// (prove), on the version that passed or on the adopted one (wayBack). A
// value of "<tool> <version> failed" also has a way back that passes confirm
// that failure (confirmTrial). ProveSchema marks a slot the same way.
func triedKey(id int64) string { return fmt.Sprintf("slot.%d.tool_trial", id) }

// ProveSchema has the next provisioning of sl, its repair too, prove the slot
// as the way back of a tool trial does: with reset_db, which a provisioning
// alone does not run, and free only once all of it passed. It is for a slot
// whose reset_db failed. The mark outlives a restart.
func (m *Manager) ProveSchema(ctx context.Context, sl store.Slot) error {
	if m.d.DryRun {
		return nil
	}
	return m.d.Store.SetKV(ctx, triedKey(sl.ID), "its schema load failed before")
}

// WayBackError is the failure of a slot on its pool's adopted versions, which
// left it broken: Script is the script list that failed ("" for another
// part), as ScriptRun names it.
type WayBackError struct {
	Script string
	Err    error
}

func (e *WayBackError) Error() string { return e.Err.Error() }
func (e *WayBackError) Unwrap() error { return e.Err }

// tried reports whether a tool trial took sl and nothing proved it since.
func (m *Manager) tried(ctx context.Context, sl store.Slot) (bool, error) {
	_, ok, err := m.d.Store.GetKV(ctx, triedKey(sl.ID))
	if err != nil {
		m.logErr(ctx, err, "slots: read the record of a tool trial in %s: %v", sl.Name, err)
		return false, fmt.Errorf("slots: read the record of a tool trial in %s: %w", sl.Name, err)
	}
	return ok, nil
}

// TryTool tries c's version in slot of pool, and adopts it when it works. A
// version that failed before is tried again only when the base, fetched
// first, changed since (sameBase); else nothing happens.
//
// The slot is taken in one transaction that needs it free, unpinned, not
// held and not the pool's last free one (store.TakeSpareSlot), after the
// fetch of the base, and is then proved on the version (prove). When it
// passes, the version is the pool's from every checkout's next render on,
// and the slot is free with it. A failure is recorded as unproven with its
// cause, writes nothing as the slot's own failure, and the slot is proved
// again on the adopted version (wayBack), which confirms the failure: cause,
// the pool.tool_trial_failed event and ToolNotes.
//
// err is a trial without an answer: the slot was not to be had (ErrHold,
// store.ErrConflict, ErrLowDisk: nothing changed), a service of the machine
// was down, the version is no longer installed (what ran may not be it), its checkout could not be readied, ctx ended, or the slot failed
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
	if there, err := m.toolInstalled(ctx, c); err != nil {
		return "", err
	} else if !there {
		return "", fmt.Errorf("slots: try %s %s: it is no longer installed: %w", c.Tool, c.Version, store.ErrConflict)
	}
	if err := m.checkDisk(slot.Path, pool.MinFreeDiskGB); err != nil {
		return "", err
	}
	if err := m.git.FetchBranch(ctx, slot.MainClone, pool.Base); err != nil {
		return "", err
	}
	if same, err := m.sameBase(ctx, pool, c); err != nil || same {
		return "", err
	}
	sl, err := m.takeForTrial(ctx, slot, pool, c)
	if err != nil {
		return "", err
	}
	step := ""
	err = m.prove(ctx, sl, pool, tools, c.Tool, &step)
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err() // the slot stays provisioning
	case err != nil && step == stepGuard:
		return "", errors.Join(err, m.freeTried(ctx, sl, nil)) // nothing changed
	case held(err): // pinned meanwhile: the way back waits for the person too
		return "", errors.Join(err, m.wayBack(ctx, sl, pool))
	case err != nil:
		if down := m.ServiceDown(ctx, pool); down != "" {
			return "", errors.Join(fmt.Errorf("slots: the trial of %s %s in %s failed while %s: %w", c.Tool, c.Version, sl.Name, down, err),
				m.wayBack(ctx, sl, pool))
		}
	}
	if there, lerr := m.toolInstalled(ctx, c); lerr != nil || !there {
		return "", errors.Join(fmt.Errorf("slots: the trial of %s %s in %s says nothing: it is not installed now", c.Tool, c.Version, sl.Name),
			err, lerr, m.wayBack(ctx, sl, pool))
	}
	if err == nil {
		return "", m.passTrial(ctx, sl, pool, c)
	}
	return m.failTrial(ctx, sl, pool, c, step, err)
}

// WorthTrying reports whether a trial of c could tell pool something new: c
// is installed, the disks of paths (the slots the trial may get) have room,
// and c did not fail before on the base as it is now, which it fetches. The engine asks before it takes slots back for a trial; TryTool
// looks at the same again.
func (m *Manager) WorthTrying(ctx context.Context, pool config.Pool, c ToolCandidate, paths []string) (bool, error) {
	if m.d.DryRun || m.d.Readiness == nil {
		return false, nil
	}
	if there, err := m.toolInstalled(ctx, c); err != nil || !there {
		return false, err
	}
	for _, path := range paths {
		if err := m.checkDisk(path, pool.MinFreeDiskGB); err != nil {
			return false, err
		}
	}
	if err := m.git.FetchBranch(ctx, pool.MainClone, pool.Base); err != nil {
		return false, err
	}
	same, err := m.sameBase(ctx, pool, c)
	return err == nil && !same, err
}

// failTrial records that c failed at step with err in sl, and takes sl back.
func (m *Manager) failTrial(ctx context.Context, sl store.Slot, pool config.Pool, c ToolCandidate, step string, err error) (cause string, _ error) {
	fingerprint, ferr := m.toolFingerprint(ctx, sl.Path, "HEAD") // the commit tried: the base may have moved since
	t := ToolTrial{Version: c.Version, Cause: step + ": " + trialCause(err), Fingerprint: fingerprint, Machine: thisMachine, At: m.now(), Unproven: true}
	serr := errors.Join(ferr, m.saveTrial(ctx, pool, c.Tool, t))
	// What fails before the version runs anything says nothing about it.
	answer := serr == nil && step != "reset" && step != "render_mise"
	if answer {
		serr = m.d.Store.SetKV(ctx, triedKey(sl.ID), c.Tool+" "+c.Version+" failed")
	}
	if werr := m.wayBack(ctx, sl, pool); !answer || serr != nil || werr != nil {
		return "", errors.Join(fmt.Errorf("slots: the trial of %s %s in %s: %w", c.Tool, c.Version, sl.Name, err), serr, werr)
	}
	return t.Cause, nil
}

// confirmTrial confirms the failure that sl's mark names, if any, once sl
// passed on the adopted versions tools: the failure was the version's.
func (m *Manager) confirmTrial(ctx context.Context, sl store.Slot, pool config.Pool, tools map[string]string) error {
	mark, _, err := m.d.Store.GetKV(ctx, triedKey(sl.ID))
	f := strings.Fields(mark)
	if err != nil || len(f) != 3 {
		return err
	}
	t, err := m.failedTrial(ctx, pool, f[0], f[1])
	if err != nil || t == nil || !t.Unproven {
		return err
	}
	t.Unproven = false
	if err := m.saveTrial(ctx, pool, f[0], *t); err != nil {
		return err
	}
	m.event(ctx, "pool:"+pool.Repo, "info", "pool.tool_trial_failed", ToolNote(pool.Repo, f[0], t.Version, t.Cause, tools[f[0]]))
	return nil
}

// toolInstalled reports whether c's version is installed now.
func (m *Manager) toolInstalled(ctx context.Context, c ToolCandidate) (bool, error) {
	installed, err := m.tools().installed(ctx, c.Tool)
	return slices.Contains(installed, c.Version), err
}

// noInstallKey names the tools mise never installs by itself: it looks for a
// version that is gone on PATH instead, which the trial then fails on.
const noInstallKey = "MISE_AUTO_INSTALL_DISABLE_TOOLS"

// envToolRe matches the tools that mise reads a MISE_<TOOL>_VERSION of.
var envToolRe = regexp.MustCompile(`^[a-z0-9]+$`)

// proofEnv is the environment of mise itself while a slot is proved on
// tools: mise runs those versions whatever a setup command wrote into the
// checkout's mise file, and installs none of the tool noInstall ("" = no
// such tool; both seen with mise 2026.12.16). A tool with another kind of
// name ("npm:…") has only the file, rendered before setup and before
// post_checkout.
func proofEnv(tools map[string]string, noInstall string) map[string]string {
	env := map[string]string{}
	if noInstall != "" {
		env[noInstallKey] = noInstall
	}
	for tool, version := range tools {
		if envToolRe.MatchString(tool) {
			env["MISE_"+strings.ToUpper(tool)+"_VERSION"] = version
		}
	}
	return env
}

// sameBase reports whether c failed before at the lockfiles and pins that
// the pool's base, fetched just now, still has: another trial would fail as
// that one did. The next look is toolRetryAfter from now.
func (m *Manager) sameBase(ctx context.Context, pool config.Pool, c ToolCandidate) (bool, error) {
	t, err := m.failedTrial(ctx, pool, c.Tool, c.Version)
	if err != nil || t == nil || t.Unproven {
		return false, err
	}
	fp, err := m.toolFingerprint(ctx, pool.MainClone, "origin/"+pool.Base)
	if err != nil || fp != t.Fingerprint {
		return false, err
	}
	t.At = m.now()
	return true, m.saveTrial(ctx, pool, c.Tool, *t)
}

// takeForTrial takes slot for a trial of c.
func (m *Manager) takeForTrial(ctx context.Context, slot store.Slot, pool config.Pool, c ToolCandidate) (store.Slot, error) {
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
// Each command runs on tools; mise never installs the tool noInstall, the
// one a trial tries ("" on the way back: proofEnv). A slot that a person
// pinned or holds since the guard gets no further step (ErrHold).
func (m *Manager) prove(ctx context.Context, sl store.Slot, pool config.Pool, tools map[string]string, noInstall string, step *string) error {
	mise := proofEnv(tools, noInstall)
	run := func(ctx context.Context, name string, fn func(ctx context.Context) error) error {
		*step = name
		if name != stepGuard {
			if err := m.stillOurs(ctx, sl); err != nil {
				return err
			}
		}
		return fn(ctx)
	}
	if err := run(ctx, stepGuard, func(ctx context.Context) error { return m.Guard(ctx, sl) }); err != nil {
		return err
	}
	if err := run(ctx, "reset", func(ctx context.Context) error {
		if err := m.discarding(ctx, sl, "the reset to origin/"+pool.Base+" for a tool trial"); err != nil {
			return err
		}
		return m.git.ResetPlaceholder(ctx, sl.Path, placeholder(sl), pool.Base)
	}); err != nil {
		return err
	}
	if _, err := m.setUpSlot(ctx, sl, pool, run, func(context.Context) (map[string]string, error) { return tools, nil }, mise); err != nil {
		return err
	}
	if err := run(ctx, "reset_db", func(ctx context.Context) error {
		if err := m.ResetRecovering3730(ctx, sl, pool, func(ctx context.Context) error {
			return m.runScriptsOn(ctx, sl, mise, pool.SlotEnv(sl.Name), pool.ResetDB, "reset_db", ProvisionLog(sl.Name), ResetDBTimeout)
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
		// The probes read the version from the checkout's file, as a round's do.
		env := pool.SlotEnv(sl.Name)
		if noInstall != "" {
			env[noInstallKey] = noInstall
		}
		return m.runReady(ctx, sl, env, ready, tools["ruby"])
	})
}

func held(err error) bool { _, ok := AsHold(err); return ok }

// stillOurs refuses a slot that was pinned or held since its proof began.
func (m *Manager) stillOurs(ctx context.Context, sl store.Slot) error {
	cur, err := m.reload(ctx, sl)
	switch {
	case err != nil:
		return err
	case cur.Pinned:
		return ErrHold{Reason: HoldPinned, Detail: sl.Name + " was pinned while it was set up"}
	case cur.HoldReason != nil:
		return ErrHold{Reason: *cur.HoldReason, Detail: sl.Name + " was held while it was set up"}
	}
	return nil
}

// wayBack proves sl, which a trial took, on the pool's adopted versions
// before it is free again. A slot that fails there is broken, unless the
// guard refused it, a person took it meanwhile, a service of the machine is
// down or ctx ended: it then
// stays provisioning, and its next provisioning is the way back again. The
// error of a broken one is a *WayBackError.
func (m *Manager) wayBack(ctx context.Context, sl store.Slot, pool config.Pool) error {
	ctx, scripts := WatchScripts(ctx)
	step := ""
	var tools map[string]string
	err := m.ensurePoolWorktree(ctx, sl, pool)
	if err == nil {
		if tools, err = m.tools().Versions(ctx, pool); err == nil {
			err = m.prove(ctx, sl, pool, tools, "", &step)
		}
	}
	if err == nil {
		if err := m.confirmTrial(ctx, sl, pool, tools); err != nil {
			return err
		}
		return m.freeTried(ctx, sl, func(ctx context.Context) error { return m.markProvisioned(ctx, sl, pool, nil) })
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	err = fmt.Errorf("slots: %s after a tool trial: %s: %w", sl.Name, cmp.Or(step, "worktree_add"), err)
	if step == "" || step == stepGuard || held(err) || m.ServiceDown(ctx, pool) != "" {
		m.setLastError(ctx, sl.ID, err)
		return err
	}
	// It fails on both versions: its repair, which passes once the machine is
	// put right, must not confirm the trial's failure.
	return errors.Join(&WayBackError{Script: scripts.Failed(), Err: err}, m.d.Store.SetKV(ctx, triedKey(sl.ID), "failed on the adopted versions too"), m.d.Store.TransitionSlot(ctx, sl.ID, []string{store.SlotProvisioning}, store.SlotBroken,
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
// ready.Timeout, with env. The round's Ruby check comes last: for ruby, the
// version the slot is proved on, else ("") for the pin the checkout has
// before a command can change it.
func (m *Manager) runReady(ctx context.Context, sl store.Slot, env map[string]string, ready config.Readiness, ruby string) error {
	pin, pinned := RubyPin(sl.Path)
	if ruby != "" {
		pin, pinned = RubyPinned{Source: MiseLocalName(sl.MainClone), Version: pinVersion(ruby)}, true
	}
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
			Name: execx.LoginShell(), Args: []string{"-lc", script}, Dir: sl.Path, Env: maps.Clone(env),
			Timeout: left, Mutates: true, Label: "ready " + sl.Name + ": " + script,
		}, ProvisionLog(sl.Name)); err != nil {
			return err
		}
	}
	if !pinned {
		return nil
	}
	left := deadline.Sub(m.now())
	if left <= 0 {
		return fmt.Errorf("ready_timeout (%s) was spent before %s ran", budget, RubyCheckCommand)
	}
	res, err := m.d.Run.Run(ctx, execx.Cmd{Name: execx.LoginShell(), Args: []string{"-lc", RubyCheckCommand}, Dir: sl.Path,
		Env: maps.Clone(env), Unset: m.heavyUnset(), Timeout: left, Label: "ready " + sl.Name + ": " + RubyCheckCommand})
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
// cause (attention.ShownCause, for the trial's record and its events); its
// exit status when it printed none.
func trialCause(err error) string {
	ee, ok := errors.AsType[*execx.ExitError](err)
	if !ok {
		if errors.Is(err, context.DeadlineExceeded) {
			return "timed out"
		}
		return textx.Clip(textx.FirstLine(execx.Redact(err.Error())), trialCauseMax)
	}
	if line := attention.ShownCause(execx.Redact(ee.Stderr)); line != "" {
		return textx.Clip(line, trialCauseMax)
	}
	return fmt.Sprintf("exit %d", ee.Code)
}
