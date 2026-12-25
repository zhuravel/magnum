package launchd

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
)

const (
	// bootoutWait bounds how long Install waits, after bootout, for launchd to
	// finish tearing the old job down. bootout returns before the daemon has
	// exited, and its shutdown can take about 52 s (30 s for its rounds, then
	// the toasts' drain), so launchd lets it run for the plist's ExitTimeOut
	// and then SIGKILLs it: the wait covers that and the teardown after it.
	// bootoutPoll separates the Status polls.
	bootoutWait = ExitTimeOut*time.Second + 5*time.Second
	bootoutPoll = time.Second

	// bootstrapAttempts is how many times Install runs `launchctl bootstrap`
	// on the transient "Input/output error" before giving up; bootstrapDelay
	// separates the attempts. It is only a brief fallback: the real wait is
	// the Status poll above.
	bootstrapAttempts = 3
	bootstrapDelay    = time.Second

	launchctlTimeout = 30 * time.Second

	// loadBudget bounds a load from its bootout to its last bootstrap.
	loadBudget = bootoutWait + 5*launchctlTimeout
)

// timing is Install's injectable clock: tests replace it so nothing really
// sleeps.
type timing struct {
	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

// realTiming is the wall clock with a ctx-aware sleep.
var realTiming = timing{now: time.Now, sleep: sleepCtx}

// target is the launchctl service target "gui/<uid>/<label>".
func target(uid int, label string) string { return fmt.Sprintf("gui/%d/%s", uid, label) }

func domain(uid int) string { return fmt.Sprintf("gui/%d", uid) }

func launchctl(label string, mutates bool, args ...string) execx.Cmd {
	return execx.Cmd{
		Name:    "launchctl",
		Args:    args,
		Timeout: launchctlTimeout,
		Mutates: mutates,
		Label:   label,
	}
}

// Install (re)loads the job described by plist into gui/<uid>.
//
// It writes plist to path (0644, atomically), then runs
//
//	launchctl bootout   gui/<uid>/<label>   (errors ignored: not loaded yet)
//	launchctl print     gui/<uid>/<label>   (polled until the job is gone)
//	launchctl enable    gui/<uid>/<label>   (best effort: undoes an old disable)
//	launchctl bootstrap gui/<uid> <path>
//
// bootout does not wait for the old job to finish tearing down, and
// bootstrapping into that window fails with "Input/output error". Install
// therefore polls Status once a second until launchd no longer knows the job
// (at most bootoutWait, the plist's ExitTimeOut plus 5 s; a job that is still
// loaded then is reported as such), and
// only then bootstraps. The transient error can still show up, so bootstrap is
// retried up to three times, one second apart, on that error only; any other
// failure is returned immediately. When the retries run out, the error blames
// a missing gui/<uid> domain (no console login session) only if
// `launchctl print gui/<uid>` itself fails. The label is read from the plist
// itself.
func Install(ctx context.Context, run execx.Runner, uid int, path string, plist []byte) error {
	return install(ctx, run, uid, path, plist, realTiming)
}

func install(ctx context.Context, run execx.Runner, uid int, path string, plist []byte, tm timing) error {
	label, err := labelFromPlist(plist)
	if err != nil {
		return fmt.Errorf("launchd install: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("launchd install: write %s: %w", path, err)
	}
	if err := fsx.WriteFileAtomic(path, plist, 0o644); err != nil { // launchd reads it; never a partial plist
		return fmt.Errorf("launchd install: write %s: %w", path, err)
	}
	return load(ctx, run, uid, label, path, "install", nil, tm)
}

// ErrNotReloaded marks a Reload that stopped before the bootout: the job was
// left as it was. The error says only why (errors.Is finds the mark), since
// the caller says that the job was not reloaded.
var ErrNotReloaded = errors.New("the job was left as it was")

// notReloaded is an error before the bootout: err's words, ErrNotReloaded's
// mark.
type notReloaded struct{ err error }

func (e notReloaded) Error() string        { return e.err.Error() }
func (e notReloaded) Unwrap() error        { return e.err }
func (e notReloaded) Is(target error) bool { return target == ErrNotReloaded }

// Reload unloads the job label and loads it again from the plist already at
// path, as Install does once it has written the file (bootout, the wait for
// the job to go, enable, bootstrap with its retries), and writes nothing. The
// plist must be the job's: one that is missing, has no label or names
// another job is refused, so the job is never unloaded without its own
// definition to load again. ready, when not nil, runs after that check and
// right before the bootout, with nothing between them: the caller's last
// look at the job, whose error stops the reload. Every error before the
// bootout wraps ErrNotReloaded.
func Reload(ctx context.Context, run execx.Runner, uid int, label, path string, ready func(context.Context) error) error {
	return reload(ctx, run, uid, label, path, ready, realTiming)
}

func reload(ctx context.Context, run execx.Runner, uid int, label, path string, ready func(context.Context) error, tm timing) error {
	plist, err := os.ReadFile(path)
	if err != nil {
		return notReloaded{fmt.Errorf("launchd reload: read the job's plist: %w", err)}
	}
	named, err := labelFromPlist(plist)
	if err != nil {
		return notReloaded{fmt.Errorf("launchd reload: %s: %w", path, err)}
	}
	if named != label {
		return notReloaded{fmt.Errorf("launchd reload: %s names the job %q, not %q", path, named, label)}
	}
	return load(ctx, run, uid, label, path, "reload", ready, tm)
}

// load runs Install's launchctl sequence on the plist at path: ready (when
// not nil; its error is marked ErrNotReloaded), then bootout, the wait for
// the job to unload, enable, bootstrap. op names the caller in its errors.
func load(ctx context.Context, run execx.Runner, uid int, label, path, op string, ready func(context.Context) error, tm timing) error {
	if ready != nil {
		if err := ready(ctx); err != nil {
			return notReloaded{fmt.Errorf("launchd %s: %w", op, err)}
		}
	}
	// From the bootout on, a cancel (ctrl+c, the end of the shell that ran
	// the command) must not leave the job unloaded: the rest runs to its end,
	// bounded.
	if err := ctx.Err(); err != nil {
		return notReloaded{fmt.Errorf("launchd %s: %w", op, err)}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadBudget)
	defer cancel()
	// Both are best effort; bootstrap below is the arbiter.
	_, _ = run.Run(ctx, launchctl("launchctl bootout", true, "bootout", target(uid, label)))
	stillLoaded, err := waitUnloaded(ctx, run, uid, label, tm)
	if err != nil {
		return fmt.Errorf("launchd %s: waiting for %s to unload: %w", op, label, err)
	}
	return bootstrap(ctx, run, uid, label, path, stillLoaded, tm)
}

// bootstrap is the end of Install's sequence: enable (best effort: it
// undoes an old disable), then bootstrap of the plist at path, retried on
// the transient "Input/output error". stillLoaded says the job was still
// loaded after the wait for its bootout, which an exhausted retry names.
func bootstrap(ctx context.Context, run execx.Runner, uid int, label, path string, stillLoaded bool, tm timing) error {
	_, _ = run.Run(ctx, launchctl("launchctl enable", true, "enable", target(uid, label)))

	var lastErr error
	for attempt := 1; attempt <= bootstrapAttempts; attempt++ {
		res, err := run.Run(ctx, launchctl("launchctl bootstrap", true, "bootstrap", domain(uid), path))
		if err == nil {
			return nil
		}
		lastErr = err
		if !isEIO(res, err) {
			return fmt.Errorf("launchctl bootstrap %s: %w", domain(uid), err)
		}
		if attempt < bootstrapAttempts {
			if serr := tm.sleep(ctx, bootstrapDelay); serr != nil {
				return fmt.Errorf("launchctl bootstrap %s: %w", domain(uid), serr)
			}
		}
	}
	return fmt.Errorf("launchctl bootstrap %s failed after %d attempts%s: %w",
		domain(uid), bootstrapAttempts, bootstrapEvidence(ctx, run, uid, label, stillLoaded), lastErr)
}

// Ensured is what Ensure did.
type Ensured struct {
	// Wrote says the plist on disk was new or differed, and was written.
	Wrote bool
	// Loaded says the job was not loaded and Ensure loaded it now.
	Loaded bool
	// Stale says the job was loaded already, by a plist other than the one
	// written now: it runs as it was until a reload (Install) of the new one.
	Stale bool
}

// Ensure writes plist to path (0644, atomically) when the file differs, and
// loads the job when launchd does not know it (enable, then bootstrap, with
// Install's retries), but never unloads it: a job that runs is left
// running, also when its plist changed (Ensured.Stale), so Ensure never
// restarts what the job runs. A state launchd cannot report is an error,
// with the plist written and nothing loaded. The label is read from the
// plist itself.
func Ensure(ctx context.Context, run execx.Runner, uid int, path string, plist []byte) (Ensured, error) {
	return ensure(ctx, run, uid, path, plist, realTiming)
}

func ensure(ctx context.Context, run execx.Runner, uid int, path string, plist []byte, tm timing) (Ensured, error) {
	var did Ensured
	label, err := labelFromPlist(plist)
	if err != nil {
		return did, fmt.Errorf("launchd ensure: %w", err)
	}
	if cur, err := os.ReadFile(path); err != nil || !bytes.Equal(cur, plist) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // G301: ~/Library/LaunchAgents, as Install makes it
			return did, fmt.Errorf("launchd ensure: write %s: %w", path, err)
		}
		if err := fsx.WriteFileAtomic(path, plist, 0o644); err != nil {
			return did, fmt.Errorf("launchd ensure: write %s: %w", path, err)
		}
		did.Wrote = true
	}
	st, err := Status(ctx, run, uid, label)
	switch {
	case err != nil:
		return did, fmt.Errorf("launchd ensure: %w", err)
	case st.Loaded():
		did.Stale = did.Wrote
		return did, nil
	}
	if err := bootstrap(ctx, run, uid, label, path, false, tm); err != nil {
		return did, fmt.Errorf("launchd ensure: %w", err)
	}
	did.Loaded = true
	return did, nil
}

// waitUnloaded polls Status until launchd no longer knows the job, for at most
// bootoutWait. stillLoaded is true when the deadline passed with the job
// loaded. A Status failure ends the wait with stillLoaded false (the state is
// unknown, and bootstrap reports the real problem); only a done ctx is an
// error.
func waitUnloaded(ctx context.Context, run execx.Runner, uid int, label string, tm timing) (stillLoaded bool, err error) {
	deadline := tm.now().Add(bootoutWait)
	for {
		st, serr := Status(ctx, run, uid, label)
		if serr != nil {
			return false, ctx.Err()
		}
		if !st.Loaded() {
			return false, nil
		}
		remaining := deadline.Sub(tm.now())
		if remaining <= 0 {
			return true, nil
		}
		if err := tm.sleep(ctx, min(bootoutPoll, remaining)); err != nil {
			return false, err
		}
	}
}

// bootstrapEvidence explains an exhausted EIO retry with what was observed,
// never with a guess: the old job still loaded after the wait, or
// `launchctl print gui/<uid>` failing (the domain, which exists only during a
// console login session, may be missing). Otherwise it adds nothing and the
// caller's error stands alone.
func bootstrapEvidence(ctx context.Context, run execx.Runner, uid int, label string, stillLoaded bool) string {
	if stillLoaded {
		return fmt.Sprintf("; the previous %s job was still loaded %s after bootout", label, bootoutWait)
	}
	_, err := run.Run(ctx, execx.Cmd{
		Name:    "launchctl",
		Args:    []string{"print", domain(uid)},
		Timeout: launchctlTimeout,
		Label:   "launchctl print",
	})
	if _, ok := errors.AsType[*execx.ExitError](err); ok {
		return fmt.Sprintf("; `launchctl print %s` also fails, so the domain may not exist "+
			"(is there a console login session? log in on the console, then re-install)", domain(uid))
	}
	return ""
}

// Uninstall unloads the job and deletes its plist at path. It is idempotent: a
// job that is not loaded and a missing file are not errors. If bootout fails
// while the job is still loaded, the error is returned and the file is kept so
// the daemon is not orphaned without its definition.
func Uninstall(ctx context.Context, run execx.Runner, uid int, label, path string) error {
	if err := Bootout(ctx, run, uid, label); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("launchd uninstall: %w", err)
	}
	return nil
}

// Bootout unloads the job (`launchctl bootout`) but keeps its plist, so
// `launchctl bootstrap` or `magnum install` can load it again. A bootout
// error is ignored only when Status confirms the job is not loaded; if Status
// itself fails, the job's state is unknown and the bootout error is returned.
func Bootout(ctx context.Context, run execx.Runner, uid int, label string) error {
	_, err := run.Run(ctx, launchctl("launchctl bootout", true, "bootout", target(uid, label)))
	if err != nil {
		st, serr := Status(ctx, run, uid, label)
		if serr != nil {
			// Not knowing whether the job is gone is not "gone".
			return fmt.Errorf("launchctl bootout %s: %w (and its state is unknown: %w)", target(uid, label), err, serr)
		}
		if st.Loaded() {
			return fmt.Errorf("launchctl bootout %s: %w", target(uid, label), err)
		}
	}
	return nil
}

// Kickstart restarts the job now (`launchctl kickstart -k`), killing the
// running instance first if there is one.
func Kickstart(ctx context.Context, run execx.Runner, uid int, label string) error {
	if _, err := run.Run(ctx, launchctl("launchctl kickstart", true, "kickstart", "-k", target(uid, label))); err != nil {
		return fmt.Errorf("launchctl kickstart %s: %w", target(uid, label), err)
	}
	return nil
}

// isEIO reports whether a failed launchctl call was the transient
// "Input/output error" (exit 5).
func isEIO(res execx.Result, err error) bool {
	text := string(res.Stderr)
	if err != nil {
		text += "\n" + err.Error()
	}
	return strings.Contains(strings.ToLower(text), "input/output error")
}

// sleepCtx waits for d or until ctx is done.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// labelFromPlist extracts the top-level Label string from plist XML.
func labelFromPlist(plist []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(plist))
	depth := 0 // plist=1, top-level dict=2, its keys and values=3
	lastKey := ""
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", errors.New("plist has no top-level Label string")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth != 3 {
				continue
			}
			switch t.Name.Local {
			case "key", "string":
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil {
					return "", fmt.Errorf("parse plist: %w", err)
				}
				depth--
				if t.Name.Local == "key" {
					lastKey = s
				} else {
					if lastKey == "Label" && s != "" {
						return s, nil
					}
					lastKey = ""
				}
			default:
				lastKey = ""
			}
		case xml.EndElement:
			depth--
		}
	}
}
