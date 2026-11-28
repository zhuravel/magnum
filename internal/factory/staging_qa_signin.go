package factory

// The sign-in of staging QA (stagingqa slice 1): the factory signs its own
// headless browser in with the env's QA account before the walker gets its
// DevTools address, outside any pane. [factory.repo.staging] sign_in names
// the command, an absolute program and its arguments run with no shell and
// no PATH search (the same on a Mac and on a Linux server); the command
// reads the account's secret itself (a wrapper of Keychain's security, of
// secret-tool, of a 0600 file), so the secret and its path are never the
// factory's. It gets the browser's DevTools endpoint, the env's URL and name
// in its environment, nothing on its standard input, and its output goes to
// a 0600 file of the daemon's state, outside every task's folder (the
// walker's working directory), which the factory never reads back: an event,
// a log line, a wait or an alert names the exit status alone. The file goes
// when its walk ends, however it ended (dropSignIn), and the factory's start
// sweeps those a crash left (sweepSignIns). The walker's role is denied the
// command, its file and that output (stagingWalkerRole).

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/config"
)

// The env a sign-in command gets beside the daemon's: the factory's browser
// as agent-browser's --cdp takes it, the env's URL and its name.
const (
	signInEnvCDP = "MAGNUM_STAGING_CDP"
	signInEnvURL = "MAGNUM_STAGING_URL"
	signInEnvEnv = "MAGNUM_STAGING_ENV"
)

// stagingSignInCap bounds a sign-in command; past it the command's process
// group is killed and the walk does not start.
const stagingSignInCap = 3 * time.Minute

// signInDir is the folder of the sign-in commands' output in the daemon's
// state, outside every task's folder; signInOut is task id's on env.
func (e *Engine) signInDir() string { return filepath.Join(e.d.Layout.State(), "factory-sign-in") }

func (e *Engine) signInOut(id int64, env string) string {
	return filepath.Join(e.signInDir(), strconv.FormatInt(id, 10)+"-"+env+".out")
}

// dropSignIn removes task id's sign-in output on env: its walk ended
// (passed, failed, disturbed or cut), and nothing reads it.
func (e *Engine) dropSignIn(id int64, env string) {
	if err := os.Remove(e.signInOut(id, env)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.log.Warn("staging QA: remove the sign-in's output", "task", id, "env", env, "err", startWhy(err))
	}
}

// sweepSignIns removes every sign-in output at the factory's start: no
// walk runs then, so each is one a crash left.
func (e *Engine) sweepSignIns() {
	ents, err := os.ReadDir(e.signInDir())
	if err != nil {
		return
	}
	for _, de := range ents {
		if err := os.Remove(filepath.Join(e.signInDir(), de.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			e.log.Warn("staging QA: sweep a sign-in's output a crash left", "err", startWhy(err))
		}
	}
}

// signIn runs env's sign-in command for the factory's browser at cdp, its
// output in out (0600, replaced), bounded by stagingSignInCap: the command's
// exit status (0: signed in), or an error for one that did not start or ran
// past the cap. It never reads the output.
func (e *Engine) signIn(ctx context.Context, env config.FactoryStaging, cdp, out string) (int, error) {
	if len(env.SignIn) == 0 || !filepath.IsAbs(env.SignIn[0]) {
		return 0, errors.New("did not start: the env names no sign_in command with an absolute program")
	}
	extra := []string{signInEnvCDP + "=" + cdp, signInEnvURL + "=" + env.URL, signInEnvEnv + "=" + env.Name}
	run := e.signInRun
	if run == nil {
		run = runSignIn
	}
	ctx, cancel := context.WithTimeout(ctx, stagingSignInCap)
	defer cancel()
	return run(ctx, slices.Clone(env.SignIn), extra, unsetEnv(e.cfg), out)
}

// runSignIn runs argv (no shell, no PATH search) with the daemon's
// environment less unset, plus extra, no standard input, its output in out
// (0600), in a process group of its own, which the context's end kills.
func runSignIn(ctx context.Context, argv, extra, unset []string, out string) (int, error) {
	noOutput := func(err error) (int, error) { // its words name no path
		return 0, errors.New("did not start: its output file cannot be written (" + startWhy(err) + ")")
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return noOutput(err)
	}
	f, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return noOutput(err)
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil { // a file an older run left with other modes
		return noOutput(err)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: the env's sign_in from your config, an absolute program run with no shell
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(unset, k) || k == signInEnvCDP || k == signInEnvURL || k == signInEnvEnv
	}), extra...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return 0, fmt.Errorf("ran past %s and was stopped", stagingSignInCap)
	}
	exit, exited := errors.AsType[*exec.ExitError](err)
	switch {
	case exited:
		return exit.ExitCode(), nil
	case err != nil:
		return 0, errors.New("did not start (" + startWhy(err) + ")")
	}
	return 0, nil
}

// startWhy is why a command did not start, without its path: the error's
// last part ("no such file or directory", "permission denied").
func startWhy(err error) string {
	if pe, ok := errors.AsType[*os.PathError](err); ok {
		return pe.Err.Error()
	}
	if ee, ok := errors.AsType[*exec.Error](err); ok {
		return ee.Err.Error()
	}
	return "an error of its start"
}
