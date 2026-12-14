package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
)

// shellPATHTimeout bounds the login shell's answer at the daemon's start
// ([daemon] shell_path); a variable so tests can shorten it.
var shellPATHTimeout = 20 * time.Second

// shellPATHScript prints the shell's PATH; printf, not zsh's print, so a
// bash login shell answers too.
const shellPATHScript = `printf '%s\n' "$PATH"`

// daemonDefaultLocale is the locale a daemon whose environment names none
// takes (daemonLocale).
const daemonDefaultLocale = "en_US.UTF-8"

// daemonEnv readies the environment of a daemon's process before anything
// runs, the review daemon's and the factory daemon's alike: a locale when
// its environment names none (daemonLocale), then the login shell's PATH
// (daemonShellPATH), whose read the daemon makes again while it timed out
// (shellPATHWatch.run). locale is what the first did, for the log.
func daemonEnv(ctx context.Context, cfg *config.Config) (locale localeSet, shell *shellPATHWatch) {
	locale = daemonLocale()
	return locale, newShellPATHWatch(daemonShellPATH(ctx, cfg))
}

// localeSet is what daemonLocale did: msg is its log line ("" for
// nothing), a warning when failed (LANG could not be set: the daemon's
// commands run without a locale).
type localeSet struct {
	msg    string
	failed bool
}

// log writes l to log: a warning when it failed, a note otherwise, nothing
// when nothing was done.
func (l localeSet) log(log *slog.Logger) {
	switch {
	case l.msg == "" || log == nil:
	case l.failed:
		log.Warn(l.msg)
	default:
		log.Info(l.msg)
	}
}

// daemonLocale sets LANG=en_US.UTF-8 in the daemon's own environment, which
// every command it starts inherits, when it names no locale: launchd (and
// a shell without one) sets neither LANG nor LC_ALL, and Ruby then reads
// every file as US-ASCII (rubocop crashed on "invalid byte sequence in
// US-ASCII" in each copy). A LANG or an LC_ALL already set is kept, and
// LANG ranks below every LC_ variable (an LC_CTYPE of yours still decides
// the encoding), so a locale already set is never overridden.
func daemonLocale() localeSet {
	if daemonSys.Getenv("LANG") != "" || daemonSys.Getenv("LC_ALL") != "" {
		return localeSet{}
	}
	set := daemonSys.Setenv
	if set == nil {
		set = os.Setenv
	}
	if err := set("LANG", daemonDefaultLocale); err != nil {
		return localeSet{msg: "the daemon's environment names neither LANG nor LC_ALL, and LANG could not be set: " + err.Error(),
			failed: true}
	}
	return localeSet{msg: "the daemon's environment names neither LANG nor LC_ALL: LANG=" + daemonDefaultLocale +
		" for every command it runs"}
}

// daemonShellPATH gives the daemon, with [daemon] shell_path on, the PATH
// directories of the operator's login shell that its own PATH lacks
// (readShellPATH). It runs before app.New, so nothing the daemon runs
// precedes it. A shell that fails, hangs or prints no PATH leaves the PATH
// as it was; one that answered nothing in time names the next read, a
// minute on (Next, shellPATHBackoff), which the daemon makes while it runs
// (shellPATHWatch.run). The result is what the engine records at its start
// (engine.ShellPATH); nil with the key off, when no shell runs.
func daemonShellPATH(ctx context.Context, cfg *config.Config) *engine.ShellPATH {
	if cfg == nil || !cfg.Daemon.ShellPath {
		return nil
	}
	s, again := readShellPATH(ctx, daemonSys, shellPATHTimeout)
	if again {
		s.Next = daemonSys.now().Add(shellPATHBackoff(0))
	}
	return s
}

// readShellPATH asks the login shell for its PATH through sys: `$SHELL
// -ilc` (userShell: when SHELL is unset zsh on macOS, the login shell
// elsewhere; interactive and login, so the shell's
// .zshrc exports count too, detached from any terminal, without stdin, for
// timeout at most, and once more for twice that when it answered nothing in
// time), appends the directories the daemon's PATH lacks in the shell's
// order and sets the result in the daemon's own environment, which every
// command it starts after inherits. launchd's PATH keeps its order and
// stays first, so mise's shims still win. A shell that fails, hangs or
// prints no PATH leaves the PATH as it was. again reports a shell that
// answered nothing in either wait, which a later read may find warm; an
// exit, no PATH line or a shell that does not start would answer the same,
// and a read the daemon's stop cut is not made again. The start
// (daemonShellPATH) and each retry (shellPATHWatch.run) read it so.
// userShell is $SHELL, else zsh on macOS and the user's login shell
// elsewhere (execx.LoginShellOf: the passwd entry's, else /bin/sh), which a
// machine without zsh still has.
func userShell(getenv func(string) string) string {
	return cmp.Or(getenv("SHELL"), execx.LoginShellOf(execx.HostOS(), getenv))
}

func readShellPATH(ctx context.Context, sys daemonGroupSys, timeout time.Duration) (s *engine.ShellPATH, again bool) {
	shell := userShell(sys.Getenv)
	s = &engine.ShellPATH{Shell: filepath.Base(shell), Tries: 1}
	ask := func(wait time.Duration) (execx.Result, error) {
		return sys.runner(false, io.Discard).Run(ctx, execx.Cmd{
			Name: shell, Args: []string{"-ilc", shellPATHScript},
			Timeout: wait, NoTTY: true, Label: "login shell PATH",
		})
	}
	res, err := ask(timeout)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		// A cold start of the shell's startup files can outlast the wait
		// (10 of 80 daemon starts by 2026-11-07), and a daemon without the
		// PATH cannot run the tools only the shell's exports find.
		s.Tries = 2
		res, err = ask(2 * timeout)
	}
	// The reasons are fixed words: the shell's output and stderr may name
	// anything its startup files print.
	switch {
	case errors.Is(err, context.DeadlineExceeded) && s.Tries > 1:
		s.Failed = "answered nothing in " + timeout.String() + ", nor in " + (2 * timeout).String() + " on a second try"
	case errors.Is(err, context.DeadlineExceeded):
		s.Failed = "answered nothing in " + timeout.String()
	case errors.Is(err, context.Canceled):
		s.Failed = "was stopped with the daemon"
	case err != nil && res.Code < 0:
		s.Failed = "could not start"
	case err != nil:
		s.Failed = fmt.Sprintf("exited with status %d", res.Code)
	}
	if s.Failed != "" {
		return s, errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil
	}
	line, ok := lastPATHLine(string(res.Stdout))
	if !ok {
		s.Failed = "printed no PATH"
		return s, false
	}
	merged, added := mergePATH(sys.Getenv("PATH"), line, sys.Getenv("HOME"))
	if len(added) == 0 {
		return s, false
	}
	set := sys.Setenv
	if set == nil {
		set = os.Setenv
	}
	if err := set("PATH", merged); err != nil {
		s.Failed = "gave a PATH the daemon could not set"
		return s, false
	}
	s.Added, s.Count = added, len(added)
	return s, false
}

// lastPATHLine is the last non-empty line of out that reads as a PATH, so
// banners and hook output around it are skipped.
func lastPATHLine(out string) (string, bool) {
	for _, line := range slices.Backward(strings.Split(out, "\n")) {
		if line = strings.TrimSpace(line); line != "" && looksLikePATH(line) {
			return line, true
		}
	}
	return "", false
}

// looksLikePATH: colon-separated directories, more than half of them
// absolute. An entry may start with `~` (a shell's PATH can carry an
// unexpanded `~/.dotnet/tools`), be relative (`.`) or hold a space
// (`/Applications/Little Snitch.app/Contents/Components`): none makes the
// line something else than a PATH, and mergePATH expands the first and
// skips the second. A banner such as `/etc/motd: 3 updates waiting` has at
// most half of its entries absolute.
func looksLikePATH(line string) bool {
	entries, abs := 0, 0
	for entry := range strings.SplitSeq(line, ":") {
		if entry == "" {
			continue
		}
		entries++
		if filepath.IsAbs(entry) {
			abs++
		}
	}
	return abs > 0 && 2*abs > entries
}

// mergePATH appends to own the entries of shell it lacks (compared cleaned,
// so a trailing slash or a repeat counts once), in shell's order, a `~`
// expanded to home and a relative entry left out; own keeps its order and
// stays first. added are the appended entries.
func mergePATH(own, shell, home string) (merged string, added []string) {
	var out []string
	if own != "" {
		out = strings.Split(own, ":")
	}
	have := map[string]bool{}
	for _, e := range out {
		if e != "" {
			have[filepath.Clean(e)] = true
		}
	}
	for e := range strings.SplitSeq(shell, ":") {
		if home != "" && (e == "~" || strings.HasPrefix(e, "~/")) {
			e = home + e[1:] // the shell left it unexpanded; the daemon's PATH holds directories
		}
		if e == "" || !filepath.IsAbs(e) || have[filepath.Clean(e)] { // a relative entry (`.`) is never appended
			continue
		}
		have[filepath.Clean(e)] = true
		added = append(added, e)
	}
	return strings.Join(append(out, added...), ":"), added
}
