package hcterm

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
)

// foregroundCheck checks, right before a Send types (or KeysToLeader
// presses), that the program a
// terminal's record names in its foreground still is its terminal's
// foreground on this machine: shell is the terminal's shell (the record's
// pid), fg the foreground group's leader and name its name, both as the core
// sampled them (about twice a second, so the record can name a program that
// has just ended). A nil error says fg runs, is not a zombie, is named name
// and leads the foreground process group of the shell's terminal now; any
// error says why not, and Send then types nothing (KeysToLeader presses
// nothing).
type foregroundCheck func(ctx context.Context, shell, fg int, name string) error

// psWait bounds one look of the default check (psForeground).
const psWait = 2 * time.Second

// checkForeground is the check Send makes right before terminal.send (and
// KeysToLeader before terminal.keys; method names the call it guards), on
// the record it just read: a record that shows no foreground (the core has
// not sampled one yet), shows the shell alone, or names a terminal on
// another machine (machine/t7: its processes are not this machine's, so no
// look here can prove it) is ErrNotReady at once; any other is looked at
// (the Backend's check, else psForeground), and a look that fails is
// ErrNotReady too, with nothing typed.
func (b *Backend) checkForeground(ctx context.Context, method string, r record) error {
	fg := r.Foreground
	switch {
	case strings.Contains(r.Address, "/"):
		return notReady(method, r.Address, "is a terminal of another machine, whose foreground magnum cannot check from here")
	case fg == nil || fg.PID <= 0:
		return notReady(method, r.Address, "shows no foreground yet")
	case r.PID <= 0 || fg.PID == r.PID:
		return notReady(method, r.Address, "runs its shell alone, which would run the text as commands")
	}
	check := b.fgCheck
	if check == nil {
		check = psForeground
	}
	if err := check(ctx, r.PID, fg.PID, fg.Name); err != nil {
		return notReady(method, r.Address, fmt.Sprintf("names %s (pid %d) in its foreground, but %v", fg.Name, fg.PID, err))
	}
	return nil
}

// notReady is the ErrNotReady of method (Send's terminal.send,
// KeysToLeader's terminal.keys) for a terminal it typed nothing into.
func notReady(method, addr, why string) error {
	return classed(fmt.Errorf("hc %s: %s %s; nothing was typed", method, addr, why), []error{terminal.ErrNotReady})
}

// psForeground is the default foregroundCheck: one ps of both processes
// (psArgs), read by foregroundNow, within psWait. It reads the operating
// system's own table of processes, never the core's sample, so a program
// that ended since the core's last sample is seen gone within the few
// milliseconds the look takes.
func psForeground(ctx context.Context, shell, fg int, name string) error {
	return psForegroundWithin(ctx, psWait, shell, fg, name)
}

// psForegroundWithin is psForeground with a ps that may take up to wait.
func psForegroundWithin(ctx context.Context, wait time.Duration, shell, fg int, name string) error {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", psArgs(shell, fg)...).Output() //nolint:gosec // G204: ps of two pids, never input
	if _, exited := errors.AsType[*exec.ExitError](err); err != nil && !exited {
		return fmt.Errorf("ps cannot say whether it runs: %w", err)
	}
	// ps exits 1 when a pid it was given runs no process, and prints the rows
	// of those that do: what is missing says the rest.
	return foregroundNow(string(out), shell, fg, name)
}

// psArgs is psForeground's ps arguments: the shell's and the program's
// rows (-p takes a comma list on macOS and on Linux's procps alike), each
// with its pid, its terminal's foreground group, its state and its
// accounting name, the keywords both systems have (procps's ucomm is an
// alias of comm), with no header. Each column has its own -o: on procps a
// header after "=" may run to the end of its argument, so "-o pid=,tpgid="
// can be one column headed ",tpgid=" there (its manual: use several -o when
// in doubt), while several -o, each with an empty header, print no header
// line on both systems.
func psArgs(shell, fg int) []string {
	return []string{"-o", "pid=", "-o", "tpgid=", "-o", "stat=", "-o", "ucomm=",
		"-p", strconv.Itoa(shell) + "," + strconv.Itoa(fg)}
}

// psRow is one row of psForeground's ps.
type psRow struct {
	tpgid int
	stat  string
	name  string
}

// foregroundNow reads ps's rows of shell and fg (pid, tpgid, stat, ucomm,
// with no header) as psForeground's check: fg runs and is no zombie, leads
// its terminal's foreground group (its tpgid is its own pid), is named name
// (sameName), and the shell runs with that same group in its terminal's
// foreground, so fg is the foreground of the shell's terminal and of no
// other.
func foregroundNow(out string, shell, fg int, name string) error {
	rows := map[int]psRow{}
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		tpgid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		rows[pid] = psRow{tpgid: tpgid, stat: f[2], name: strings.Join(f[3:], " ")}
	}
	p, ok := rows[fg]
	sh, shellOK := rows[shell]
	switch {
	case !ok:
		return errors.New("no process runs with that pid now")
	case strings.HasPrefix(p.stat, "Z"):
		return errors.New("it has exited (a zombie)")
	case p.tpgid != fg:
		return fmt.Errorf("it no longer leads its terminal's foreground (process group %d does)", p.tpgid)
	case name != "" && !sameName(p.name, name):
		return fmt.Errorf("the process with that pid is %q now", p.name)
	case !shellOK:
		return fmt.Errorf("the terminal's shell (pid %d) no longer runs", shell)
	case sh.tpgid != fg:
		return fmt.Errorf("the terminal's foreground is process group %d", sh.tpgid)
	}
	return nil
}

// sameName reports whether a process's accounting name as ps shows it and
// its name as the core gave it name one program: the same words, or, where
// one is cut at the system's limit (15 bytes on Linux, 16 on macOS), the
// longer starting with the shorter.
func sameName(ps, core string) bool {
	ps, core = strings.Join(strings.Fields(ps), " "), strings.Join(strings.Fields(core), " ")
	short, long := ps, core
	if len(ps) > len(core) {
		short, long = core, ps
	}
	return ps == core || len(short) >= 15 && strings.HasPrefix(long, short)
}
