package agents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// noDaemonRetry is how long an answer whose help could not be read, or one
// a launch that died on the flag turned off, counts before NoDaemon reads
// the help again.
const noDaemonRetry = 10 * time.Minute

// noDaemonAnswer is what one probe of a kind's help found (NoDaemon).
type noDaemonAnswer struct {
	ok     bool      // every help read lists the flag
	why    string    // what the probe found, for doctor and the log
	failed bool      // a help could not be read
	digest string    // of the helps read, in order (helpDigest)
	at     time.Time // when the probe ran
}

// NoDaemonDeaths are the launches that died on a kind's no_daemon flag
// (noDaemonDied): the error line of one, by the kind and the digest of the
// help that listed the flag, so every Manager that shares them
// (Deps.NoDaemonDeaths) and reads that help keeps the flag off. The zero
// value is ready; safe for concurrent use.
type NoDaemonDeaths struct {
	mu    sync.Mutex
	lines map[string]string
}

func (s *NoDaemonDeaths) record(kind, digest, line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lines == nil {
		s.lines = map[string]string{}
	}
	s.lines[kind+"\x00"+digest] = line
}

func (s *NoDaemonDeaths) line(kind, digest string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	line, ok := s.lines[kind+"\x00"+digest]
	return line, ok
}

// NoDaemonDeaths are the deaths on a no_daemon flag this Manager reads and
// keeps, for another Manager of the same daemon to share
// (Deps.NoDaemonDeaths).
func (m *Manager) NoDaemonDeaths() *NoDaemonDeaths { return m.deaths }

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
// died on the flag (noDaemonDied, here or in a Manager that shares the
// deaths) turns it off while the help's stdout reads the same: read again
// every noDaemonRetry, it stays off until the help reads differently
// (another CLI) or the daemon restarts. The launches made before the death
// was read carried the flag and may die the same way. Each new answer is
// logged.
func (m *Manager) NoDaemon(ctx context.Context, kind string) (bool, string) {
	k, ok := m.kindSpec(kind)
	flag := k.NoDaemonFlag()
	if !ok || flag == "" {
		return false, kind + " has no no_daemon args"
	}
	m.mu.Lock()
	a, known := m.noDaemon[kind]
	m.mu.Unlock()
	if !known || m.noDaemonStale(kind, a) {
		read := m.probeNoDaemon(ctx, kind, k, flag)
		switch {
		case ctx.Err() == nil && m.d.Runner != nil:
			m.mu.Lock()
			m.noDaemon[kind] = read
			m.mu.Unlock()
			a = read
		case !known:
			return read.ok, read.why // not kept
		}
	}
	ok, why := m.noDaemonNow(kind, flag, a)
	m.sayNoDaemon(kind, why, ok)
	return ok, why
}

// noDaemonStale reports whether NoDaemon reads the help again: an answer
// whose help could not be read, or one a death turned off, noDaemonRetry
// after its read.
func (m *Manager) noDaemonStale(kind string, a noDaemonAnswer) bool {
	if m.now().Sub(a.at) < noDaemonRetry {
		return false
	}
	_, died := m.deaths.line(kind, a.digest)
	return a.failed || a.ok && died
}

// noDaemonNow is answer a as NoDaemon gives it: off, with the dead
// launch's line, when a launch died on the flag under the same help.
func (m *Manager) noDaemonNow(kind, flag string, a noDaemonAnswer) (bool, string) {
	if a.ok {
		if line, died := m.deaths.line(kind, a.digest); died {
			return false, diedWhy(kind, flag, line)
		}
	}
	return a.ok, a.why
}

func diedWhy(kind, flag, line string) string {
	return "a " + kind + " launch with " + flag + " died on it (" + line + ")"
}

// sayNoDaemon logs the kind's answer when it is not the one logged last.
func (m *Manager) sayNoDaemon(kind, why string, ok bool) {
	m.mu.Lock()
	said := m.noDaemonSaid[kind]
	m.noDaemonSaid[kind] = why
	m.mu.Unlock()
	if said == why {
		return
	}
	does := "go without it"
	if ok {
		does = "pass it"
	}
	m.logf("%s: %s, so its launches and resumes %s", kind, why, does)
}

// probeNoDaemon reads the helps NoDaemon checks, in order, and stops at the
// first that does not list flag or cannot be read. The digest is of their
// stdout alone: a note on stderr that comes and goes (an update notice, a
// version manager's warning) is no other help.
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
		texts = append(texts, string(res.Stdout))
		if !helpLists(string(res.Stdout)+"\n"+string(res.Stderr), flag) {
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
// as a word while the help lists it (NoDaemon reads the help first when this
// Manager has not, as after a daemon restart): a CLI that does not know it
// ("error: unexpected argument '--no-daemon' found"), a shell function that
// passes it too ("error: the argument '--no-daemon' cannot be used multiple
// times"), or a flag it conflicts with ("ERROR: --no-daemon cannot be used
// with --remote."). The help may list the flag all the same, so the death
// is kept by the help's digest (NoDaemonDeaths) and NoDaemon keeps the flag
// off while the help reads the same, with one warning that says how to
// clear it. Only the launches after it go without: the ones made before it
// was read carried the flag. A line that names no flag, or another flag,
// changes nothing, and so does one where the help does not list the flag
// (magnum passed none) or a death already turned it off.
func (m *Manager) noDaemonDied(ctx context.Context, kind, line string) {
	k, ok := m.kindSpec(kind)
	flag := k.NoDaemonFlag()
	if !ok || flag == "" || !namesFlag(line, flag) {
		return
	}
	if on, _ := m.NoDaemon(ctx, kind); !on {
		return
	}
	m.mu.Lock()
	a, known := m.noDaemon[kind]
	m.mu.Unlock()
	if !known || !a.ok {
		return // the read was not kept
	}
	m.deaths.record(kind, a.digest, line)
	why := diedWhy(kind, flag, line)
	m.mu.Lock()
	m.noDaemonSaid[kind] = why
	m.mu.Unlock()
	m.logAt(slog.LevelWarn, "%s: %s; its launches and resumes go without %s until `%s --help` reads differently or the daemon restarts, "+
		"and launches made before this one showed may die the same way (a shell function %s that passes %s itself wants "+
		"[kinds.%s] no_daemon = [] or wrapper = \"bypass\")", kind, why, flag, kind, kind, flag, kind)
}

// noDaemonFor is NoDaemon for a launch of role r in session sess, after
// reading the pane of the role's newest other session when that session is
// lost and herdr still has the pane (snap): a launch that died on the flag
// at once is dropped by herdr and marked lost by the observe pass before
// its first prompt, which would read the pane, so the next launch reads it
// here (noDaemonDied) before it carries the flag again.
func (m *Manager) noDaemonFor(ctx context.Context, pr store.PR, r Role, kind string, sess store.Session, snap herdr.Snapshot) bool {
	on, _ := m.NoDaemon(ctx, kind)
	if !on {
		return false
	}
	sessions, err := m.d.Store.SessionsByPR(ctx, pr.ID)
	if err != nil {
		return on
	}
	prev, ok := latest(sessions, r, func(s store.Session) bool { return s.ID != sess.ID })
	pane := store.Deref(prev.HerdrPaneID)
	if _, held := paneIndex(snap)[pane]; !ok || prev.State != store.SessionLost || pane == "" || !held {
		return on
	}
	m.noDaemonDied(ctx, kind, m.paneError(ctx, pane))
	on, _ = m.NoDaemon(ctx, kind)
	return on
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
