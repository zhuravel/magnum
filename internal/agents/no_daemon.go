package agents

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/textx"
)

// noDaemonRetry is how long the answer of a probe whose help could not be
// read counts before NoDaemon reads the help again.
const noDaemonRetry = 10 * time.Minute

// noDaemonAnswer is what one probe of a kind's help found (NoDaemon).
type noDaemonAnswer struct {
	ok     bool      // every help read lists the flag
	why    string    // what the probe found, for doctor and the log
	failed bool      // a help could not be read: read again after noDaemonRetry
	at     time.Time // when the probe ran
}

// NoDaemon reports whether the kind's launches and resumes get its
// no_daemon args (config.Kind.NoDaemon, LaunchArgs.NoDaemon), and what the
// probe found: the kind has them and its CLI's help lists their flag
// (config.Kind.NoDaemonFlag), `<kind> --help` and, for a kind that resumes
// through a subcommand (`codex resume`), `<kind> <subcommand> --help` too,
// which parses the flag of a resume line. A CLI older than the flag
// refuses it and starts no session (an unknown flag stopped every Codex
// launch on 2026-10-12), so a help that does not list it, or one that
// cannot be read, leaves it out and the lines are as they were before it.
// The help runs from PATH, never through the user's shell function, with
// no terminal and WrapperProbeTimeout; it only prints. The answer is kept
// per kind: one whose help could not be read is read again after
// noDaemonRetry (a probe its context ended is not kept), and a start herdr
// refused (forgetNoDaemon) or one whose CLI died on the flag
// (noDaemonRefused) forgets it, so a CLI replaced by an older one under a
// running daemon costs one start. Each new answer is logged.
func (m *Manager) NoDaemon(ctx context.Context, kind string) (bool, string) {
	k, ok := m.kindSpec(kind)
	flag := k.NoDaemonFlag()
	if !ok || flag == "" {
		return false, kind + " has no no_daemon args"
	}
	m.mu.Lock()
	prev, known := m.noDaemon[kind]
	m.mu.Unlock()
	if known && (!prev.failed || m.now().Sub(prev.at) < noDaemonRetry) {
		return prev.ok, prev.why
	}
	a := m.probeNoDaemon(ctx, kind, k, flag)
	if ctx.Err() != nil || m.d.Runner == nil {
		return a.ok, a.why
	}
	m.mu.Lock()
	m.noDaemon[kind] = a
	m.mu.Unlock()
	if !known || prev.why != a.why {
		does := "go without it"
		if a.ok {
			does = "pass it"
		}
		m.logf("%s: %s, so its launches and resumes %s", kind, a.why, does)
	}
	return a.ok, a.why
}

// probeNoDaemon reads the helps NoDaemon checks, in order, and stops at the
// first that does not list flag or cannot be read.
func (m *Manager) probeNoDaemon(ctx context.Context, kind string, k config.Kind, flag string) noDaemonAnswer {
	now := m.now()
	helps := [][]string{{"--help"}}
	if sub := resumeSubcommand(k); sub != "" {
		helps = append(helps, []string{sub, "--help"})
	}
	var read []string
	for _, args := range helps {
		line := "`" + kind + " " + strings.Join(args, " ") + "`"
		if m.d.Runner == nil {
			return noDaemonAnswer{why: line + " failed: no runner", failed: true, at: now}
		}
		res, err := m.d.Runner.Run(ctx, execx.Cmd{Name: kind, Args: args, Timeout: WrapperProbeTimeout, NoTTY: true, Quiet: true,
			Label: "probe " + kind + " " + flag})
		if err != nil {
			return noDaemonAnswer{why: line + " failed: " + textx.FirstLine(execx.Redact(err.Error())), failed: true, at: now}
		}
		if !helpLists(string(res.Stdout)+"\n"+string(res.Stderr), flag) {
			return noDaemonAnswer{why: line + " does not list " + flag, at: now}
		}
		read = append(read, line)
	}
	list := " lists "
	if len(read) > 1 {
		list = " list "
	}
	return noDaemonAnswer{ok: true, why: strings.Join(read, " and ") + list + flag, at: now}
}

// forgetNoDaemon drops the kind's answer, so its next launch reads the help
// again: a start failed, maybe on the flag (one without it costs one read).
func (m *Manager) forgetNoDaemon(kind string) {
	m.mu.Lock()
	delete(m.noDaemon, kind)
	m.mu.Unlock()
}

// noDaemonRefused forgets the kind's answer (forgetNoDaemon) when the error
// line of a pane whose CLI died at its launch (paneError) names the kind's
// no_daemon flag, as a CLI that does not know it says ("error: unexpected
// argument '--no-daemon' found"): herdr took the launch, and only the
// prompt after it found the agent gone.
func (m *Manager) noDaemonRefused(kind, line string) {
	if k, ok := m.kindSpec(kind); ok && k.NoDaemonFlag() != "" && strings.Contains(line, k.NoDaemonFlag()) {
		m.forgetNoDaemon(kind)
	}
}

// resumeSubcommand is the subcommand a kind's Resume runs through, its
// first arg when that is a plain word (codex: "resume"); "" when Resume is
// empty or starts with a flag (claude's --resume).
func resumeSubcommand(k config.Kind) string {
	if len(k.Resume) == 0 || strings.HasPrefix(k.Resume[0], "-") || strings.Contains(k.Resume[0], config.PlaceholderSession) ||
		!kindShellNameRe.MatchString(k.Resume[0]) {
		return ""
	}
	return k.Resume[0]
}

// helpLists reports whether a CLI's help lists flag as one of its options:
// at the start of a line, after a short flag at most (clap's "  -c,
// --config <key=value>", "      --no-daemon"), followed by its value or
// nothing; a flag a description names, or a longer flag it begins, is no
// listing.
func helpLists(help, flag string) bool {
	re := regexp.MustCompile(`(?m)^[ \t]*(?:-[A-Za-z0-9], ?)?` + regexp.QuoteMeta(flag) + `(?:[ \t,=<\[]|$)`)
	return re.MatchString(help)
}
