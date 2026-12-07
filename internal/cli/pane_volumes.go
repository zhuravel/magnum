package cli

// The volume probe of magnum's pane servers (bridge T1, F1a). macOS holds a
// program from reading a folder on a volume other than the boot volume
// until the program's app has the Removable Volumes grant (System Settings
// > Privacy & Security > Files and Folders), and a pane server's programs
// read as the server's app: in the first trial on Rex every shell that
// started in a slot on such a volume waited in its startup files for a
// grant nobody was asked for, and every launch timed out. Doctor and
// `magnum panes up` ask the server itself: in a scratch place of its own (a
// Rex session, a herdr-core space) a shell starts in your home folder and
// lists each folder magnum's panes start in, or clone into, that is on such
// a volume. Every step has a deadline, and the place is taken away after,
// also on failure. magnum itself never opens those folders here: their
// volumes come from the mount table (internal/stall), and off macOS there
// are none.

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
	"github.com/zhuravel/magnum/internal/textx"
)

// volumeScratchPrefix starts the label of the probe's scratch place (a Rex
// session, a herdr-core space), its nonce after it; volumeMarkPrefix starts
// the lines its shell prints.
const (
	volumeScratchPrefix = "magnum-volume-probe-"
	volumeMarkPrefix    = "magnum-probe-"
)

// volumeWaits are the probe's deadlines: its shell's first answer, the
// folders' reads, the time between two looks at its screen and between two
// tries of its first line (a shell that starts may drop what is typed
// meanwhile), and its cleanup.
type volumeWaits struct{ shell, read, poll, retype, close time.Duration }

// paneVolumeWaits are the probe's deadlines (a seam for tests).
var paneVolumeWaits = volumeWaits{shell: 15 * time.Second, read: 10 * time.Second, poll: 250 * time.Millisecond,
	retype: 3 * time.Second, close: 10 * time.Second}

// scratchOpener opens the probe's place labeled label on magnum's server of
// backend (openScratch).
type scratchOpener func(ctx context.Context, cfg *config.Config, backend, label string) (scratchPlace, error)

// doctorPaneVolumes is the "<backend> volumes" row: whether magnum's server
// of backend reads the folders of magnum's panes on volumes other than the
// boot volume. None without a place to probe in (d.ScratchPane) or a
// reader of volumes, and none when no such folder is in the config.
func doctorPaneVolumes(ctx context.Context, d doctorDeps, backend string) []doctorCheck {
	if d.ScratchPane == nil || d.Volumes == nil {
		return nil
	}
	mounted := d.Mounted
	if mounted == nil {
		mounted = func(string) bool { return true }
	}
	p := newVolumeProbe(d.Config, backend, app.PaneServer(d.Config, backend), d.UserHome, d.Volumes, mounted, d.ScratchPane)
	if c, ok := p.run(ctx); ok {
		return []doctorCheck{c}
	}
	return nil
}

// paneVolumesUp probes, once `magnum panes up` brought backend's server
// up, whether it reads the folders of magnum's panes on volumes other than
// the boot volume, and says what it found: a FAIL on stderr with its fix
// (false), anything else on stdout.
func paneVolumesUp(ctx context.Context, c *Context, backend string) bool {
	home, _ := daemonSys.UserHome() // none: the probe's shell starts where the server's do
	p := newVolumeProbe(c.Config, backend, app.PaneServer(c.Config, backend), home, daemonSys.volumes, daemonSys.mounted,
		daemonSys.scratchPane)
	ch, ok := p.run(ctx)
	switch {
	case !ok:
		return true
	case ch.Status == doctorFail:
		fmt.Fprintf(c.Stderr, "magnum panes up: %s\nfix: %s\n", ch.Detail, ch.Fix)
		return false
	}
	fmt.Fprintf(c.Stdout, "%s: %s\n", backend, ch.Detail)
	if ch.Fix != "" {
		fmt.Fprintf(c.Stdout, "%s: fix: %s\n", backend, ch.Fix)
	}
	return true
}

// volumeTarget is a folder of magnum's panes on a volume other than the
// boot volume.
type volumeTarget struct{ dir, volume string }

// paneVolumeTargets are the folders magnum's panes start in, or clone into,
// on a volume other than the boot volume (volumes: the mount table's) that
// is mounted now: each [[pool]]'s first slot and main clone, each
// [[factory.repo]]'s first copy and main clone and each watch's clone_root
// (config's ReviewWorkPaths and FactoryWorkPaths without [staging]
// mirror_dir, which magnum alone reads), each once; and the volumes of
// those folders that are not mounted.
func paneVolumeTargets(cfg *config.Config, volumes func([]string) []string, mounted func(string) bool) (targets []volumeTarget, unmounted []string) {
	var dirs []string
	for _, p := range slices.Concat(cfg.ReviewWorkPaths(), cfg.FactoryWorkPaths()) {
		if p != cfg.Staging.MirrorDir && !slices.Contains(dirs, p) {
			dirs = append(dirs, p)
		}
	}
	for _, d := range dirs {
		vols := volumes([]string{d})
		switch {
		case len(vols) == 0:
		case !mounted(vols[0]):
			if !slices.Contains(unmounted, vols[0]) {
				unmounted = append(unmounted, vols[0])
			}
		default:
			targets = append(targets, volumeTarget{dir: d, volume: vols[0]})
		}
	}
	return targets, unmounted
}

// scratchPlace is the probe's place on a server: the backend its group
// opens on, and remove, which takes the place itself away after its group's
// close, whatever that said (Rex's session.destroy; herdr-core's Destroy of
// every terminal labeled with the space, also one the core made for an Open
// that timed out, whose group the probe never learned); nil where the group
// is all of it.
type scratchPlace struct {
	backend terminal.Backend
	remove  func(ctx context.Context) error
}

// openScratch is the probe's place labeled label on magnum's own server of
// backend: a Rex session of its own on [rex] socket, or a herdr-core space of
// its own in the core on [herdr_core] socket, each taken away by its remove,
// its pane at the size of every pane magnum makes there ([rex] size,
// [herdr_core] size). It starts no server: on one that is down the group's
// open fails.
func openScratch(cfg *config.Config, home, backend, label string) (scratchPlace, error) {
	if backend == terminal.BackendRex {
		cli, err := rexterm.FindCLI(cfg.Rex.Binary, home)
		if err != nil {
			return scratchPlace{}, err
		}
		b, err := rexterm.New(cli, terminal.Endpoint{Backend: backend, Name: label, Socket: cfg.Rex.Socket})
		if err != nil {
			return scratchPlace{}, err
		}
		b = b.WithSize(cfg.Rex.PaneSize())
		return scratchPlace{backend: b, remove: b.Destroy}, nil
	}
	b, err := hcterm.New(terminal.Endpoint{Backend: backend, Name: label, Socket: cfg.HerdrCore.Socket})
	if err != nil {
		return scratchPlace{}, err
	}
	b = b.WithSize(cfg.HerdrCore.PaneSize())
	return scratchPlace{backend: b, remove: b.Destroy}, nil
}

// volumeProbe is one probe of a pane server's reads.
type volumeProbe struct {
	name      string // the check's: "rex volumes"
	server    string // in words: "magnum's Rex server"
	program   string // what macOS's settings name (app.PaneServer)
	home      string // where the probe's shell starts
	targets   []volumeTarget
	unmounted []string
	open      func(ctx context.Context, label string) (scratchPlace, error)
	nonce     string
	waits     volumeWaits
}

// mounted reports whether volume is mounted now (Mounted, else this
// machine's mount table).
func (s daemonGroupSys) mounted(volume string) bool {
	if s.Mounted != nil {
		return s.Mounted(volume)
	}
	return stall.System().Mounted(volume)
}

// scratchPane opens the probe's place (ScratchPane, else openScratch in
// the user's home).
func (s daemonGroupSys) scratchPane(ctx context.Context, cfg *config.Config, backend, label string) (scratchPlace, error) {
	if s.ScratchPane != nil {
		return s.ScratchPane(ctx, cfg, backend, label)
	}
	home, _ := s.UserHome()
	return openScratch(cfg, home, backend, label)
}

// newVolumeProbe is the probe of magnum's server of backend, whose programs
// macOS names program, over the targets of cfg (paneVolumeTargets), its
// shell started in home.
func newVolumeProbe(cfg *config.Config, backend, program, home string, volumes func([]string) []string, mounted func(string) bool,
	open scratchOpener) volumeProbe {
	targets, unmounted := paneVolumeTargets(cfg, volumes, mounted)
	return volumeProbe{
		name: backend + " volumes", server: paneServerWords(backend), program: program, home: home,
		targets: targets, unmounted: unmounted,
		open:  func(ctx context.Context, label string) (scratchPlace, error) { return open(ctx, cfg, backend, label) },
		nonce: probeNonce(), waits: paneVolumeWaits,
	}
}

// probeNonce is 8 random lowercase hex digits, which keep a probe's marks
// apart from any other text on the scratch pane's screen.
func probeNonce() string {
	var b [4]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return fmt.Sprintf("%x", b)
}

// paneServerWords names magnum's server of backend.
func paneServerWords(backend string) string {
	if backend == terminal.BackendRex {
		return "magnum's Rex server"
	}
	return "magnum's herdr-core core"
}

// run probes the server: false when there is nothing to probe (no folder
// of magnum's panes on another volume, or a system without the grants).
func (p volumeProbe) run(ctx context.Context) (doctorCheck, bool) {
	switch {
	case len(p.targets) == 0 && len(p.unmounted) == 0:
		return doctorCheck{}, false
	case len(p.targets) == 0:
		return doctorSkipped(p.name, p.notMounted()), true
	}
	label := volumeScratchPrefix + p.nonce
	place, err := p.open(ctx, label)
	if err != nil {
		return p.unprobed(err), true
	}
	pctx, cancel := context.WithTimeout(ctx, p.waits.shell+p.waits.read)
	defer cancel()
	g, pane, err := place.backend.Open(pctx, terminal.GroupSpec{Label: label, Cwd: p.home})
	if err != nil {
		_ = p.close(ctx, place, "") // a session the open may have made
		return p.unprobed(err), true
	}
	c := p.probe(ctx, pctx, place.backend, pane.ID)
	if err := p.close(ctx, place, g.ID); err != nil {
		c.Detail += fmt.Sprintf("; its scratch place %s stays on the server: %s", label, textx.FirstLine(err.Error()))
	}
	return c, true
}

// probe waits for the shell's first answer, then types the line that lists
// each target and reads what it printed (pctx: the probe's deadline, under
// ctx).
func (p volumeProbe) probe(ctx, pctx context.Context, b terminal.Backend, pane string) doctorCheck {
	if _, err := p.await(pctx, b, pane, p.waits.shell, p.up(), func(m map[string]string) bool { return hasKey(m, "up") }); err != nil {
		if ctx.Err() != nil {
			return p.unprobed(ctx.Err())
		}
		return doctorWarned(p.name, fmt.Sprintf("the probe's shell on %s did not answer within %s, so %s went unprobed: %s", p.server,
			p.waits.shell, p.where(), textx.FirstLine(err.Error())),
			fmt.Sprintf("run `magnum doctor` again; if your shell's startup files read a folder on %s, %s", p.volumes(), stall.Grant(p.program)))
	}
	if err := b.Run(pctx, pane, p.line()); err != nil {
		return p.unprobed(err)
	}
	marks, err := p.await(pctx, b, pane, p.waits.read, "", func(m map[string]string) bool { return hasKey(m, "end") })
	if err != nil && ctx.Err() != nil {
		return p.unprobed(ctx.Err())
	}
	for i, t := range p.targets {
		switch marks[fmt.Sprint(i)] {
		case "ok":
			continue
		case "":
			return doctorFailed(p.name, fmt.Sprintf("%s did not list %s within %s: macOS may hold %s from reading %s (a prompt may be waiting there)",
				p.server, inspTilde(t.dir), p.waits.read, p.program, t.volume), stall.Grant(p.program)+", then `magnum doctor` again")
		default:
			return doctorFailed(p.name, fmt.Sprintf("%s cannot list %s on %s: macOS holds %s from reading it, or the folder is not readable",
				p.server, inspTilde(t.dir), t.volume, p.program), stall.Grant(p.program)+" (or make the folder readable), then `magnum doctor` again")
		}
	}
	return doctorOK(p.name, fmt.Sprintf("%s reads %s, where magnum's panes work (%s)%s", p.server, p.volumes(), p.dirs(), p.alsoUnmounted()))
}

// hasKey reports whether the probe's shell printed key.
func hasKey(m map[string]string, key string) bool {
	_, ok := m[key]
	return ok
}

// await looks at the pane's screen every poll until done takes the probe's
// marks on it, or wait ends (an error, with the marks read last). retype,
// when set, is typed first and again every retype.
func (p volumeProbe) await(ctx context.Context, b terminal.Backend, pane string, wait time.Duration, retype string,
	done func(map[string]string) bool) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var typed time.Time
	marks := map[string]string{}
	for {
		if retype != "" && time.Since(typed) >= p.waits.retype {
			if err := b.Run(ctx, pane, retype); err != nil {
				return marks, err
			}
			typed = time.Now()
		}
		scr, err := b.Read(ctx, pane, terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 200})
		if err != nil {
			return marks, err
		}
		if marks = p.marks(scr.Text); done(marks) {
			return marks, nil
		}
		select {
		case <-ctx.Done():
			return marks, fmt.Errorf("no answer within %s", wait)
		case <-time.After(p.waits.poll):
		}
	}
}

// mark is the marker the probe's shell prints, and typed the same as the
// probe types it: split by "", so the line typed never reads as what it
// prints.
func (p volumeProbe) mark() string { return volumeMarkPrefix + p.nonce }
func (p volumeProbe) typed() string {
	return strings.TrimSuffix(volumeMarkPrefix, "-") + `""-` + p.nonce
}

// markLine reads a line the probe's shell printed: <marker>:<key>[:<value>].
var markLine = regexp.MustCompile(`^[a-z0-9-]+:([a-z0-9]+)(?::([a-z]+))?$`)

// marks are the probe's keys and values on the screen text.
func (p volumeProbe) marks(text string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, p.mark()+":") {
			continue
		}
		if m := markLine.FindStringSubmatch(line); m != nil {
			out[m[1]] = m[2]
		}
	}
	return out
}

// up is the probe's first line, which prints the up mark (binSh).
func (p volumeProbe) up() string { return binSh("echo "+p.typed()+":up", nil) }

// listScript is the probe's POSIX shell, which /bin/sh runs over its args
// in pairs (a target's folder, then its volume): for each pair, a listing of
// the folder, or of the volume while the folder is not there yet, and
// whether it read it (mark:<pair>:ok, else no), then mark:end (%[1]s: the
// mark as typed).
const listScript = `n=0; while [ $# -gt 1 ]; do d=$1; [ -d "$d" ] || d=$2; ` +
	`if /bin/ls -a -- "$d" >/dev/null 2>&1; then echo %[1]s:$n:ok; else echo %[1]s:$n:no; fi; ` +
	`n=$((n+1)); shift 2; done; echo %[1]s:end`

// line is the probe's one line, the listing of each target (listScript,
// binSh).
func (p volumeProbe) line() string {
	args := make([]string, 0, 2*len(p.targets))
	for _, t := range p.targets {
		args = append(args, t.dir, t.volume)
	}
	return binSh(fmt.Sprintf(listScript, p.typed()), args)
}

// binSh is the line that has /bin/sh run script with args, after one space
// (terminal.SpaceFirst): the pane's login shell runs /bin/sh alone, so one
// that reads no POSIX syntax (fish) runs the script all the same. The
// script goes in single quotes and each arg is quoted as sh, bash and zsh
// read it back (execx.ShellQuote: a quote in it closed, escaped and
// reopened), fish too but for a folder whose name holds a backslash before
// a quote or another backslash; $0 is magnum-probe.
func binSh(script string, args []string) string {
	var b strings.Builder
	b.WriteString("/bin/sh -c " + execx.ShellQuote(script) + " magnum-probe")
	for _, a := range args {
		b.WriteString(" " + execx.ShellQuote(a))
	}
	return terminal.SpaceFirst(b.String())
}

// close closes the probe's group (none for "") and takes its place away,
// under a deadline of its own that outlives ctx's end. Its error says the
// place is still there: the place's removal alone says it where there is
// one (a group that did not close goes with its place), and a place or a
// group that is gone already is no error.
func (p volumeProbe) close(ctx context.Context, place scratchPlace, group string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.waits.close)
	defer cancel()
	var err error
	if group != "" {
		err = place.backend.CloseGroup(ctx, group)
	}
	if place.remove != nil {
		err = place.remove(ctx)
	}
	if errors.Is(err, terminal.ErrGone) {
		return nil
	}
	return err
}

// unprobed is the row of a probe that could not run.
func (p volumeProbe) unprobed(err error) doctorCheck {
	return doctorSkipped(p.name, fmt.Sprintf("%s were not probed on %s: %s", p.where(), p.server, textx.FirstLine(err.Error())))
}

// where names what the probe reads: the folders of magnum's panes on its
// volumes.
func (p volumeProbe) where() string { return "the folders of magnum's panes on " + p.volumes() }

// volumes are the targets' volumes, each once.
func (p volumeProbe) volumes() string {
	var vs []string
	for _, t := range p.targets {
		if !slices.Contains(vs, t.volume) {
			vs = append(vs, t.volume)
		}
	}
	return strings.Join(vs, ", ")
}

// dirs are the targets' folders.
func (p volumeProbe) dirs() string {
	ds := make([]string, len(p.targets))
	for i, t := range p.targets {
		ds[i] = inspTilde(t.dir)
	}
	return strings.Join(ds, ", ")
}

// notMounted says the volumes that are not mounted went unprobed.
func (p volumeProbe) notMounted() string {
	return strings.Join(p.unmounted, ", ") + " is not mounted, so the folders of magnum's panes on it were not probed"
}

// alsoUnmounted is notMounted after a probe of the volumes that are.
func (p volumeProbe) alsoUnmounted() string {
	if len(p.unmounted) == 0 {
		return ""
	}
	return "; " + p.notMounted()
}
