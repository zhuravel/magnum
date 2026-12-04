package agents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/textx"
)

// noDaemonRetry is how long an answer whose help could not be read, or one
// a launch that died on the flag turned off, counts before NoDaemon reads
// the help again.
const noDaemonRetry = 10 * time.Minute

// noDaemonAnswer is what one probe of a kind's help found (NoDaemon), or
// that a launch with the flag died on it (noDaemonDied).
type noDaemonAnswer struct {
	ok      bool      // every help read lists the flag, and no launch died on it
	why     string    // what the probe found, for doctor and the log
	failed  bool      // a help could not be read
	digest  string    // of the helps read, in order (helpDigest)
	refused string    // the error line of a launch that died on the flag while these helps listed it
	at      time.Time // when the probe ran or the launch died
}

// stale reports whether the answer is read again: one whose help could not
// be read, or one a dead launch turned off, after noDaemonRetry.
func (a noDaemonAnswer) stale(now time.Time) bool {
	return (a.failed || a.refused != "") && now.Sub(a.at) >= noDaemonRetry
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
// per kind; one whose help could not be read is read again after
// noDaemonRetry, and a read whose context ended is not kept. A launch that
// died on the flag (noDaemonDied) turns it off while the help reads the
// same (its digest): read again every noDaemonRetry, it stays off until
// the help reads differently (another CLI) or the daemon restarts. Each new
// answer is logged.
func (m *Manager) NoDaemon(ctx context.Context, kind string) (bool, string) {
	k, ok := m.kindSpec(kind)
	flag := k.NoDaemonFlag()
	if !ok || flag == "" {
		return false, kind + " has no no_daemon args"
	}
	m.mu.Lock()
	prev, known := m.noDaemon[kind]
	m.mu.Unlock()
	if known && !prev.stale(m.now()) {
		return prev.ok, prev.why
	}
	a := m.probeNoDaemon(ctx, kind, k, flag)
	if ctx.Err() != nil || m.d.Runner == nil {
		if known {
			return prev.ok, prev.why
		}
		return a.ok, a.why
	}
	if known && prev.refused != "" && (a.failed || a.digest == prev.digest) {
		prev.at = a.at // the same CLI: the flag stays off
		a = prev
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
	var read, texts []string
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
		help := string(res.Stdout) + "\n" + string(res.Stderr)
		texts = append(texts, help)
		if !helpLists(help, flag) {
			return noDaemonAnswer{why: line + " does not list " + flag, digest: helpDigest(texts), at: now}
		}
		read = append(read, line)
	}
	list := " lists "
	if len(read) > 1 {
		list = " list "
	}
	return noDaemonAnswer{ok: true, why: strings.Join(read, " and ") + list + flag, digest: helpDigest(texts), at: now}
}

// helpDigest is the digest of the helps a probe read, in order.
func helpDigest(texts []string) string {
	h := sha256.New()
	for _, t := range texts {
		h.Write([]byte(t))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// noDaemonDied turns the kind's no_daemon args off when line, the error
// line of a pane whose CLI died at its launch (paneError), names their flag
// as a word while magnum passed it: a CLI that does not know it ("error:
// unexpected argument '--no-daemon' found"), a shell function that passes
// it too ("error: the argument '--no-daemon' cannot be used multiple
// times"), or a flag it conflicts with ("ERROR: --no-daemon cannot be used
// with --remote."). The help may list the flag all the same, so the answer
// keeps its digest and NoDaemon keeps it off while the help reads the
// same: one launch lost, and one warning that says how to clear it. A line
// that names no flag, or another flag, changes nothing.
func (m *Manager) noDaemonDied(kind, line string) {
	k, ok := m.kindSpec(kind)
	flag := k.NoDaemonFlag()
	if !ok || flag == "" || !namesFlag(line, flag) {
		return
	}
	m.mu.Lock()
	prev, known := m.noDaemon[kind]
	if !known || !prev.ok {
		m.mu.Unlock()
		return // magnum did not pass the flag
	}
	a := noDaemonAnswer{why: "a " + kind + " launch with " + flag + " died on it (" + line + ")", digest: prev.digest, refused: line, at: m.now()}
	m.noDaemon[kind] = a
	m.mu.Unlock()
	m.logAt(slog.LevelWarn, "%s: %s; its launches and resumes go without %s until `%s --help` reads differently or the daemon restarts "+
		"(a shell function %s that passes %s itself wants [kinds.%s] no_daemon = [] or wrapper = \"bypass\")",
		kind, a.why, flag, kind, kind, flag, kind)
}

// namesFlag reports whether line names flag as a whole word, not as the
// start of a longer flag (--no-daemonize).
func namesFlag(line, flag string) bool {
	return regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(flag) + `(?:$|[^A-Za-z0-9_-])`).MatchString(line)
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
// on an option line of clap's, at most six spaces in and after a short
// flag at most ("  -c, --config <key=value>", "      --no-daemon"),
// followed by its value or nothing. A description line, wrapped deeper
// ("          --last to pick the most recent recorded session"), names a
// flag without listing it, and a longer flag it begins is another flag.
func helpLists(help, flag string) bool {
	re := regexp.MustCompile(`(?m)^ {0,6}(?:-[A-Za-z0-9], ?)?` + regexp.QuoteMeta(flag) + `(?:[ \t,=<\[]|$)`)
	return re.MatchString(help)
}
