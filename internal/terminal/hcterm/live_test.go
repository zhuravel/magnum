package hcterm_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
)

// liveCore is a herdr-core session of the live test's own: its name, the hc
// binary that starts and stops it, its state directory, its socket and the
// folder its terminals start in.
type liveCore struct {
	t                         *testing.T
	bin, session, state, work string
	xdg                       string     // the core's XDG_STATE_HOME, in work
	usual                     string     // where the core keeps a session's state by default, which it must not use
	parent                    string     // the folder of every session's default state (~/.local/state/herdr-core)
	before                    stateFacts // parent's entries before the test
	zdot                      string     // an empty ZDOTDIR for the panes' shells, in work
	socket                    string
}

// dir is a new folder for a terminal to start in, under /tmp: the test's
// TMPDIR may be on a removable volume, where the core's shells wait at their
// start for a macOS permission no test can give (Removable Volumes).
func (c *liveCore) dir() string {
	d, err := os.MkdirTemp(c.work, "w")
	if err != nil {
		c.t.Fatal(err)
	}
	return d
}

// shellEnv is the environment of every pane the test opens, beside extra:
// the core's shell is the operator's login zsh, so an empty ZDOTDIR in the
// work folder keeps his startup files out (no aliases, no hooks), and its
// history lands in that folder (macOS's /etc/zshrc puts it under ZDOTDIR),
// never in his.
func (c *liveCore) shellEnv(extra map[string]string) map[string]string {
	env := map[string]string{"ZDOTDIR": c.zdot, "HISTFILE": "/dev/null"}
	maps.Copy(env, extra)
	return env
}

// stateFacts are the entries of a folder by name, with their modification
// times, and the folder's own (which moves when an entry is added, removed
// or renamed); absent when there is no folder.
type stateFacts struct {
	absent  bool
	mtime   time.Time
	entries map[string]time.Time
}

func readStateFacts(t *testing.T, dir string) stateFacts {
	t.Helper()
	fi, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return stateFacts{absent: true}
	}
	if err != nil {
		t.Fatal(err)
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := stateFacts{mtime: fi.ModTime(), entries: map[string]time.Time{}}
	for _, de := range des {
		if info, err := de.Info(); err == nil {
			f.entries[de.Name()] = info.ModTime()
		}
	}
	return f
}

// MAGNUM_LIVE_HERDR_CORE=1 runs the adapter against a real herdr-core, the
// binary MAGNUM_LIVE_HERDR_CORE_BIN names, in a core session of its own
// (magnum-live-<random>) with plain shell programs (printf, seq, cat, sleep).
// hc keeps a session's state, its socket included, in
// $XDG_STATE_HOME/herdr-core/<session> (~/.local/state by default): the test
// sets XDG_STATE_HOME to a folder of its own under /tmp, and the cleanup
// stops the session and removes that folder, also when the test fails. It
// never names another session (default, or the app check's): every hc
// command it runs has HC_SESSION and XDG_STATE_HOME set and no HC_SOCKET,
// and the entries of ~/.local/state/herdr-core are the same at its end. Its
// panes' shells start with an empty ZDOTDIR of its own, so nothing it types
// reaches the operator's shell history or runs his startup files.
func TestLiveHerdrCore(t *testing.T) {
	if os.Getenv("MAGNUM_LIVE_HERDR_CORE") != "1" {
		t.Skip("set MAGNUM_LIVE_HERDR_CORE=1 and MAGNUM_LIVE_HERDR_CORE_BIN to run against a real herdr-core")
	}
	c := startLiveCore(t)
	ctx := t.Context()
	reviews, err := hcterm.New(terminal.Endpoint{Name: "reviews", Socket: c.socket})
	if err != nil {
		t.Fatal(err)
	}
	factory, err := hcterm.New(terminal.Endpoint{Name: "factory", Socket: c.socket})
	if err != nil {
		t.Fatal(err)
	}
	mark := "m-" + randHex(4)

	start := time.Now()
	g1, root, err := reviews.Open(ctx, terminal.GroupSpec{Label: "example-5", Cwd: c.dir(), Env: c.shellEnv(map[string]string{"MAGNUM_LIVE_MARK": mark})})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Open: group %s, root %s (%s)", g1.ID, root.ID, time.Since(start).Round(time.Millisecond))
	idle := waitIdle(t, reviews, root.ID)
	idleAt := time.Since(start)
	waitPrompt(t, reviews, root.ID)
	t.Logf("the root's shell: an idle shell %s after Open (%+v), its prompt drawn %s after Open",
		idleAt.Round(time.Millisecond), idle, time.Since(start).Round(time.Millisecond))
	if fg := get(t, reviews, root.ID).Foreground; !fg.Known || !fg.Shell {
		t.Fatalf("Get's foreground of an idle shell = %+v, want known and the shell", fg)
	}

	p, err := reviews.Split(ctx, root.ID, terminal.PaneSpec{Place: terminal.Below, Cwd: c.dir(), Env: c.shellEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if err := reviews.Label(ctx, p.ID, "judge"); err != nil {
		t.Fatal(err)
	}
	g2, r2, err := reviews.Open(ctx, terminal.GroupSpec{Label: "example-5", Cwd: c.dir(), Env: c.shellEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	_, fr, err := factory.Open(ctx, terminal.GroupSpec{Label: "example-5", Cwd: c.dir(), Env: c.shellEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	v, err := reviews.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("List of reviews: %+v", v)
	if len(v.Groups) != 2 || len(v.Panes) != 3 || v.Groups[0].Label != "example-5" || v.Groups[1].Label != "example-5" {
		t.Fatalf("List = %+v, want two groups labeled example-5 and three panes", v)
	}
	if v.Instance == "" {
		t.Fatalf("List's instance is empty, want the core's id")
	}
	bound, err := reviews.Bind(ctx)
	if err != nil || bound.Instance != v.Instance || bound.Name != "reviews" || bound.Socket != c.socket {
		t.Fatalf("Bind = %+v, %v; want the space bound to the core's id %q", bound, err, v.Instance)
	}
	for _, q := range v.Panes {
		if q.ID == fr.ID {
			t.Fatalf("reviews lists factory's pane %s", fr.ID)
		}
	}
	if got := get(t, reviews, p.ID); got.Label != "judge" || got.Group != g1.ID {
		t.Fatalf("the split = %+v, want judge in %s", got, g1.ID)
	}
	if _, err := reviews.Get(ctx, fr.ID); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("reviews' Get of factory's pane = %v, want ErrGone", err)
	}

	// Run, with the group's env (the shell's history in the test's own ZDOTDIR); a read of what it
	// printed, and a revision that moves.
	before := read(t, reviews, root.ID, terminal.ReadSpec{Lines: 5})
	start = time.Now()
	if err := reviews.Run(ctx, root.ID, `printf 'hello from %s, history in %s\n' "$MAGNUM_LIVE_MARK" "$HISTFILE"`); err != nil {
		t.Fatal(err)
	}
	t.Logf("Run into a shell took %s", time.Since(start).Round(time.Millisecond))
	printed := "hello from " + mark + ", history in " // the output's words, never the typed line's
	after := waitText(t, reviews, root.ID, terminal.ReadSpec{Lines: 5}, printed)
	_, hist, _ := strings.Cut(after.Text, printed)
	if hist = firstLine(hist); hist != "/dev/null" && !strings.HasPrefix(hist, c.zdot+"/") {
		t.Fatalf("the shell's history file %q is not the test's (ZDOTDIR %s): %q", hist, c.zdot, after.Text)
	}
	t.Logf("the shell's history file: %s (ZDOTDIR %s)", hist, c.zdot)
	if after.Revision == before.Revision {
		t.Fatalf("the text changed and the revision stayed %d", after.Revision)
	}

	// The visible screen leaves out what scrolled off; a recent read is the last lines asked for.
	waitPrompt(t, reviews, p.ID)
	if err := reviews.Run(ctx, p.ID, "seq -f row-%04g 1 130"); err != nil {
		t.Fatal(err)
	}
	waitText(t, reviews, p.ID, terminal.ReadSpec{Source: terminal.Visible}, "row-0130")
	vis := read(t, reviews, p.ID, terminal.ReadSpec{Source: terminal.Visible})
	recent := read(t, reviews, p.ID, terminal.ReadSpec{Source: terminal.Recent, Lines: 3, ANSI: true})
	all := read(t, reviews, p.ID, terminal.ReadSpec{Lines: 200})
	t.Logf("visible: %d lines, from %q; recent 3: %q; recent 200: %d lines, truncated %v",
		strings.Count(vis.Text, "\n")+1, firstLine(vis.Text), recent.Text, strings.Count(all.Text, "\n")+1, all.Truncated)
	if strings.Contains(vis.Text, "row-0005\n") || !strings.Contains(recent.Text, "row-0130") || strings.Contains(recent.Text, "row-0127") ||
		strings.Count(recent.Text, "\n") > 2 || !strings.Contains(all.Text, "row-0001") {
		t.Fatalf("reads: visible from %q, recent 3 %q, recent 200 without row-0001: %v", firstLine(vis.Text), recent.Text, !strings.Contains(all.Text, "row-0001"))
	}

	// Keys, in magnum's spelling, to cat; a busy pane is no idle shell, and ctrl+c makes it one again.
	waitPrompt(t, reviews, r2.ID)
	if err := reviews.Run(ctx, r2.ID, "cat"); err != nil {
		t.Fatal(err)
	}
	waitBusy(t, reviews, r2.ID, "cat")
	if fg := get(t, reviews, r2.ID).Foreground; !fg.Known || fg.Shell || fg.Name != "cat" {
		t.Fatalf("Get's foreground of a pane running cat = %+v, want known, no shell, cat", fg)
	}
	if err := reviews.Keys(ctx, r2.ID, "y", "e", "s", "/", terminal.KeyEnter); err != nil {
		t.Fatal(err)
	}
	waitText(t, reviews, r2.ID, terminal.ReadSpec{Lines: 5}, "yes/\nyes/")
	if err := reviews.Keys(ctx, r2.ID, terminal.KeyCtrlC); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, reviews, r2.ID)
	for _, k := range []terminal.Key{"!", "Y"} { // hc refuses "!", and types y for "Y"
		if err := reviews.Keys(ctx, r2.ID, k); !errors.Is(err, terminal.ErrInvalidInput) {
			t.Fatalf("Keys(%s) = %v, want ErrInvalidInput: hc does not press it as it is", k, err)
		}
	}

	sendWhole(t, c, reviews, root.ID)
	sendWhileMoving(t, c, reviews)
	sendToAnAgent(t, c, reviews, root.ID)
	statusTimes(t, c, reviews, root.ID)
	clearedRead(t, c, reviews, root.ID, mark)

	// A program's OSC 7501 status: blocked with no kind, then with one; Run and Send are refused for a blocked
	// program, with nothing typed.
	for _, st := range []struct{ report, kind string }{{"state=blocked:app=fake", ""}, {"state=blocked:kind=permission:app=fake", "permission"}} {
		blk, err := reviews.Split(ctx, root.ID, terminal.PaneSpec{Cwd: c.dir(), Env: c.shellEnv(nil)})
		if err != nil {
			t.Fatal(err)
		}
		waitPrompt(t, reviews, blk.ID)
		if err := reviews.Run(ctx, blk.ID, `printf '\033]7501;`+st.report+`\033\\'; sleep 300`); err != nil {
			t.Fatal(err)
		}
		got := waitPane(t, reviews, blk.ID, func(q terminal.Pane) bool { return q.Status == terminal.StatusBlocked })
		if got.Program != "fake" || got.Kind != st.kind {
			t.Fatalf("a program that reports %s = program %q, kind %q", st.report, got.Program, got.Kind)
		}
		err = reviews.Run(ctx, blk.ID, "echo should-not-run")
		t.Logf("%s: pane %+v; Run = %v", st.report, got, err)
		if !errors.Is(err, terminal.ErrBlocked) || errors.Is(err, terminal.ErrUncertain) {
			t.Fatalf("Run into a blocked program = %v, want ErrBlocked", err)
		}
		sendRefused(t, reviews, blk.ID, mark)
		if err := reviews.Keys(ctx, blk.ID, terminal.KeyCtrlC); err != nil {
			t.Fatalf("Keys to a blocked program = %v: hc presses keys whatever the status", err)
		}
		waitIdle(t, reviews, blk.ID)
		t.Logf("after ctrl+c the shell is back in the foreground; status %q", get(t, reviews, blk.ID).Status)
		if err := reviews.ClosePane(ctx, blk.ID); err != nil {
			t.Fatal(err)
		}
	}

	// The core's own restart keeps the ids, the labels and the programs.
	if err := reviews.Run(ctx, p.ID, "sleep 400"); err != nil {
		t.Fatal(err)
	}
	busy := waitBusy(t, reviews, p.ID, "sleep")
	c.hc("server", "restart", "--json")
	waitList(t, reviews)
	v2, err := reviews.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !samePanes(v, v2) {
		t.Fatalf("after a restart List = %+v, want %+v", v2, v)
	}
	if v2.Instance != v.Instance {
		t.Fatalf("after a restart List's instance = %q, want the core's id %q kept", v2.Instance, v.Instance)
	}
	if again, err := reviews.Bind(ctx); err != nil || again != bound {
		t.Fatalf("Bind after a restart = %+v, %v; want %+v: the core keeps its id", again, err, bound)
	}
	if again := process(t, reviews, p.ID); again.ForegroundGroup != busy.ForegroundGroup || again.ShellPID != busy.ShellPID {
		t.Fatalf("after a restart the judge's process = %+v, want %+v", again, busy)
	}
	t.Logf("after hc server restart: the same %d panes, the judge's sleep still %d", len(v2.Panes), busy.ForegroundGroup)

	// Close a pane, then a group; the other group stays.
	if err := reviews.ClosePane(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := reviews.Get(ctx, p.ID); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Get of a closed pane = %v, want ErrGone", err)
	}
	if err := reviews.ClosePane(ctx, p.ID); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("ClosePane of a closed pane = %v, want ErrGone", err)
	}
	if err := reviews.CloseGroup(ctx, g2.ID); err != nil {
		t.Fatal(err)
	}
	if v3, err := reviews.List(ctx); err != nil || len(v3.Groups) != 1 || v3.Groups[0].ID != g1.ID || len(v3.Panes) != 1 {
		t.Fatalf("List after closing a pane and a group = %+v, %v; want %s and its root", v3, err, g1.ID)
	}

	// hc server stop: no server to every call, and input proven not typed; after a start the panes are gone.
	c.hc("server", "stop", "--json")
	errs := every(ctx, reviews, g1.ID)
	for m, err := range errs {
		if !errors.Is(err, terminal.ErrNoServer) || !errors.Is(err, terminal.ErrUnavailable) {
			t.Errorf("%s with the core stopped = %v, want ErrNoServer", m, err)
		}
	}
	if errors.Is(errs["Run"], terminal.ErrUncertain) || errors.Is(errs["Keys"], terminal.ErrUncertain) || errors.Is(errs["Send"], terminal.ErrUncertain) {
		t.Errorf("Run %v, Keys %v, Send %v with no core: nothing can have arrived", errs["Run"], errs["Keys"], errs["Send"])
	}
	t.Logf("with the core stopped, Get = %v", errs["Get"])
	c.hc("server", "start", "--json")
	waitList(t, reviews)
	if _, err := reviews.Get(ctx, root.ID); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Get after hc server stop and start = %v, want ErrGone: its program ended", err)
	}
}

// sendWhole holds Send to its word on a real core: a text of many lines, an
// empty one among them, reaches the program whole as one bracketed paste,
// and then exactly one Enter. The program is cat -v, after a printf turned
// bracketed paste on and reported the status idle (Send types only into an
// idle program here), and stty turned the line discipline's echo, line
// editing and CR-to-NL off: it prints each byte as it reads it, the paste's
// marks as ^[[200~ and ^[[201~ and an Enter as ^M. A sh -c runs them, so the
// shell of the pane is never the foreground between the report and cat (hc
// clears a status whenever it finds that shell there). First, a Send into
// the bare shell is refused with nothing typed.
func sendWhole(t *testing.T, c *liveCore, b *hcterm.Backend, anchor string) {
	t.Helper()
	ctx := t.Context()
	p, err := b.Split(ctx, anchor, terminal.PaneSpec{Cwd: c.dir(), Env: c.shellEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	waitPrompt(t, b, p.ID)
	sendToShell(t, b, p.ID)
	if err := b.Run(ctx, p.ID, `sh -c 'printf "\033[?2004h\033]7501;state=idle:app=fake\033\\\\"; stty -icanon -echo -icrnl; exec cat -v'`); err != nil {
		t.Fatal(err)
	}
	waitBusy(t, b, p.ID, "cat")
	waitPane(t, b, p.ID, func(q terminal.Pane) bool { return q.Status == terminal.StatusIdle })
	start := time.Now()
	if err := b.Send(ctx, p.ID, "hello from alice\nsecond line\n\nlast line"); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	const pasted = "hello from alice\nsecond line\n\nlast line^[[201~^M" // what cat -v prints after ^[[200~
	waitText(t, b, p.ID, terminal.ReadSpec{Lines: 10}, "^[[200~"+pasted)
	time.Sleep(time.Second) // a second Enter would come about 200 ms after the first
	s := read(t, b, p.ID, terminal.ReadSpec{Lines: 10})
	_, after, _ := strings.Cut(s.Text, "^[[200~")
	if got := strings.TrimRight(after, " \n"); got != pasted || strings.Count(s.Text, "^[[200~") != 1 {
		t.Fatalf("cat -v after Send shows %q after the paste's start, want %q: one paste, whole, then one Enter", got, pasted)
	}
	t.Logf("Send of 4 lines into cat -v took %s; it printed %q", took.Round(time.Millisecond), "^[[200~"+pasted)
	if err := b.Keys(ctx, p.ID, terminal.KeyCtrlC); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, b, p.ID)
	// The program that reported idle ended: once the core sampled its shell
	// back in the foreground, the status is cleared, and a Send is refused.
	waitPane(t, b, p.ID, func(q terminal.Pane) bool { return q.Status == "" })
	sendToShell(t, b, p.ID)
	if err := b.ClosePane(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
}

// sendWhileMoving holds Send to a new terminal whose program draws all the
// time, as Claude Code's start screen does: hc refuses the first sends
// ("still starting: its output has not settled") and takes one once the
// terminal is some seconds old, and the text arrives once. The program
// writes what it reads to a file, so what a refused send typed would show.
func sendWhileMoving(t *testing.T, c *liveCore, b *hcterm.Backend) {
	t.Helper()
	ctx := t.Context()
	_, p, err := b.Open(ctx, terminal.GroupSpec{Cwd: c.dir(), Env: c.shellEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	waitPrompt(t, b, p.ID)
	typed := filepath.Join(c.dir(), "typed")
	if err := b.Run(ctx, p.ID, `sh -c 'printf "\033]7501;state=idle:app=fake\033\\\\"; stty -echo; (while :; do date +%s%N; sleep 0.1; done) & exec cat > `+typed+`'`); err != nil {
		t.Fatal(err)
	}
	waitBusy(t, b, p.ID, "cat")
	waitPane(t, b, p.ID, func(q terminal.Pane) bool { return q.Status == terminal.StatusIdle })
	start, refused := time.Now(), 0
	for {
		err := b.Send(ctx, p.ID, "hello from alice")
		if err == nil {
			break
		}
		refused++
		if !errors.Is(err, terminal.ErrNotReady) || !strings.Contains(err.Error(), terminal.StillStarting) || refused > 5 {
			t.Fatalf("Send %d to a new terminal that draws all the time = %v, want hc's refusal, then the text taken", refused, err)
		}
		if got, err := os.ReadFile(typed); err != nil || len(got) > 0 {
			t.Fatalf("a refused Send typed %q, %v", got, err)
		}
	}
	if refused == 0 {
		t.Fatal("no Send was refused: the terminal was past its start")
	}
	took := time.Since(start)
	time.Sleep(time.Second)
	got, err := os.ReadFile(typed)
	if err != nil || string(got) != "hello from alice\n" {
		t.Fatalf("a program that draws all the time read %q, %v; want the text once", got, err)
	}
	t.Logf("a new terminal that draws all the time took the text after %d refusals and %s", refused, took.Round(time.Millisecond))
	if err := b.ClosePane(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
}

// sendToShell holds Send to a pane whose shell alone runs: ErrNotReady, with
// nothing typed (the core's status_mismatch: the shell reports no status).
// The proof is the screen: a shell at its prompt echoes what it reads, and
// the Send's text never shows there.
func sendToShell(t *testing.T, b *hcterm.Backend, id string) {
	t.Helper()
	err := b.Send(t.Context(), id, "echo should-not-run\necho second-line")
	if !errors.Is(err, terminal.ErrNotReady) || errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Send to a pane whose shell alone runs = %v, want ErrNotReady with nothing typed", err)
	}
	time.Sleep(time.Second) // a paste and its Enter would show within it
	if s := read(t, b, id, terminal.ReadSpec{Source: terminal.Visible}); strings.Contains(s.Text, "should-not-run") {
		t.Fatalf("the shell's screen after a refused Send shows its text: %q", s.Text)
	}
	t.Logf("Send to a pane whose shell alone runs = %v; its screen never shows the text", err)
}

// statusTimes holds StatusAt and Turn to the core's own: a program that
// reports working and, a second later, idle has a StatusAt for each that
// moves forward, and its turn goes up by one, in Get and List alike. One sh
// reports both, so the pane's shell never comes back to the foreground in
// between (the core clears a status then).
func statusTimes(t *testing.T, c *liveCore, b *hcterm.Backend, anchor string) {
	t.Helper()
	ctx := t.Context()
	p, err := b.Split(ctx, anchor, terminal.PaneSpec{Cwd: c.dir(), Env: c.shellEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	waitPrompt(t, b, p.ID)
	if err := b.Run(ctx, p.ID, `sh -c 'printf "\033]7501;state=working:app=fake\033\\\\"; sleep 1; printf "\033]7501;state=idle:app=fake\033\\\\"; sleep 300'`); err != nil {
		t.Fatal(err)
	}
	w := waitPane(t, b, p.ID, func(q terminal.Pane) bool { return q.Status == terminal.StatusWorking })
	i := waitPane(t, b, p.ID, func(q terminal.Pane) bool { return q.Status == terminal.StatusIdle })
	t.Logf("working at %s, turn %d; idle at %s, turn %d", w.StatusAt.Format(time.RFC3339Nano), w.Turn, i.StatusAt.Format(time.RFC3339Nano), i.Turn)
	if w.StatusAt.IsZero() || !i.StatusAt.After(w.StatusAt) || i.Turn != w.Turn+1 {
		t.Fatalf("working (%v, turn %d) then idle (%v, turn %d): want StatusAt to move forward and the turn up by one", w.StatusAt, w.Turn, i.StatusAt, i.Turn)
	}
	v, err := b.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if lp, ok := findLive(v, p.ID); !ok || !lp.StatusAt.Equal(i.StatusAt) || lp.Turn != i.Turn || lp.Status != terminal.StatusIdle {
		t.Fatalf("List's pane %s = %+v, want what Get says: idle at %v, turn %d", p.ID, lp, i.StatusAt, i.Turn)
	}
	if err := b.Keys(ctx, p.ID, terminal.KeyCtrlC); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, b, p.ID)
	if err := b.ClosePane(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
}

// clearedRead holds a recent read whole over a screen that a clear (ED2)
// left with one line of text under a long history: a read of 130 lines is
// 130 lines, the marker last, not Truncated. It logs what the screen alone
// holds, which is what a read that asked only for the lines past the screen's
// rows would have added its history to.
func clearedRead(t *testing.T, c *liveCore, b *hcterm.Backend, anchor, mark string) {
	t.Helper()
	ctx := t.Context()
	p, err := b.Split(ctx, anchor, terminal.PaneSpec{Cwd: c.dir(), Env: c.shellEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	waitPrompt(t, b, p.ID)
	done := "DONE-" + mark
	if err := b.Run(ctx, p.ID, `seq -f row-%04g 1 400; printf '\033[2J\033[H'; echo `+done+`; sleep 300`); err != nil {
		t.Fatal(err)
	}
	waitBusy(t, b, p.ID, "sleep")
	var s terminal.Screen // the typed line holds the marker too, but ends in sleep 300
	eventually(t, p.ID+" shows "+done+" last", func() bool {
		s = read(t, b, p.ID, terminal.ReadSpec{Source: terminal.Recent, Lines: 130})
		return s.Text == done || strings.HasSuffix(s.Text, "\n"+done)
	})
	vis := read(t, b, p.ID, terminal.ReadSpec{Source: terminal.Visible})
	got := strings.Split(s.Text, "\n")
	t.Logf("after a clear: visible %d lines, from %q; recent 130: %d lines, %q to %q, truncated %v",
		strings.Count(vis.Text, "\n")+1, firstLine(vis.Text), len(got), got[0], got[len(got)-1], s.Truncated)
	if len(got) != 130 || got[len(got)-1] != done || s.Truncated || !strings.HasPrefix(got[0], "row-") {
		t.Fatalf("a recent read of 130 lines over a cleared screen = %d lines, %q to %q, truncated %v; want 130, rows of history, %s last",
			len(got), got[0], got[len(got)-1], s.Truncated, done)
	}
	if err := b.Keys(ctx, p.ID, terminal.KeyCtrlC); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, b, p.ID)
	if err := b.ClosePane(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
}

// sendRefused holds Send to a program that reports itself blocked: ErrBlocked,
// with nothing typed. The proof is the screen: the program (sleep) reads
// nothing, so its line discipline echoes each byte that reaches it, and keys
// pressed after the refused Send show while the Send's text never does.
func sendRefused(t *testing.T, b *hcterm.Backend, id, mark string) {
	t.Helper()
	ctx := t.Context()
	err := b.Send(ctx, id, "should not\narrive "+mark)
	if !errors.Is(err, terminal.ErrBlocked) || errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Send to a blocked program = %v, want ErrBlocked with nothing typed", err)
	}
	if err := b.Keys(ctx, id, "q", "j", "x"); err != nil {
		t.Fatal(err)
	}
	s := waitText(t, b, id, terminal.ReadSpec{Source: terminal.Visible}, "qjx")
	if strings.Contains(s.Text, "should not") || strings.Contains(s.Text, "arrive") {
		t.Fatalf("the screen of a blocked program after a refused Send shows its text: %q", s.Text)
	}
	t.Logf("Send to a blocked program = %v; the keys pressed after it echo, its text never does", err)
}

// findLive is the pane id of v.
func findLive(v terminal.View, id string) (terminal.Pane, bool) {
	for _, p := range v.Panes {
		if p.ID == id {
			return p, true
		}
	}
	return terminal.Pane{}, false
}

// startLiveCore starts a core session of the test's own and registers its
// stop and removal.
func startLiveCore(t *testing.T) *liveCore {
	t.Helper()
	bin := os.Getenv("MAGNUM_LIVE_HERDR_CORE_BIN")
	if bin == "" {
		t.Fatal("MAGNUM_LIVE_HERDR_CORE_BIN is not set: the hc binary to run")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	session := "magnum-live-" + randHex(3)
	parent := filepath.Join(home, ".local", "state", "herdr-core")
	c := &liveCore{t: t, bin: bin, session: session, parent: parent, usual: filepath.Join(parent, session)}
	if _, err := os.Stat(c.usual); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s exists already (%v): not this test's", c.usual, err)
	}
	c.before = readStateFacts(t, parent)
	// The work folder is under /tmp with a short name, not t.TempDir(): the
	// socket's path (work/s/herdr-core/<session>/<session>.sock, with /tmp
	// read as /private/tmp) must stay under 104 bytes, and hc refuses a
	// longer one (kind usage); macOS's t.TempDir() alone is longer.
	//nolint:usetesting // the socket's path, as above
	if c.work, err = os.MkdirTemp("/tmp", "hc-"+strings.TrimPrefix(session, "magnum-live-")+"-"); err != nil {
		t.Fatal(err)
	}
	c.xdg = filepath.Join(c.work, "s")
	c.state = filepath.Join(c.xdg, "herdr-core", session)
	c.zdot = filepath.Join(c.work, "z")
	t.Cleanup(func() { os.RemoveAll(c.work) }) // after the core stopped: cleanups run last first
	if err := os.Mkdir(c.zdot, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.remove)
	t.Logf("hc: %s", strings.TrimSpace(string(c.hc("--version"))))
	t.Logf("server start: %s", c.hc("server", "start", "--json"))
	lock, err := os.ReadFile(filepath.Join(c.state, "core.lock")) // the socket's path, where the core listens
	if err != nil {
		t.Fatal(err)
	}
	c.socket = strings.TrimSpace(string(lock))
	t.Logf("session %s, socket %s", session, c.socket)
	return c
}

// hc runs the binary for the test's session alone: HC_SESSION set, and none
// of the variables that would aim it elsewhere.
func (c *liveCore) hc(args ...string) []byte {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin, args...)
	cmd.Env = c.env()
	out, err := cmd.Output()
	if err != nil {
		var stderr []byte
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			stderr = ee.Stderr
		}
		c.t.Fatalf("hc %s: %v (%s%s)", strings.Join(args, " "), err, out, stderr)
	}
	return out
}

// env is the environment of every hc command of the test: its session, its
// state folder in the work folder (hc and its core keep their state, socket
// included, under XDG_STATE_HOME), and none of the variables that would aim
// hc elsewhere (HC_SOCKET, XDG_RUNTIME_DIR).
func (c *liveCore) env() []string {
	env := []string{"HC_SESSION=" + c.session, "XDG_STATE_HOME=" + c.xdg}
	for _, k := range []string{"HOME", "USER", "LOGNAME", "PATH", "SHELL", "TMPDIR", "LANG"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// remove stops the session's core (its terminals end with it) and removes
// its state folder, the one this test made in its work folder. A state
// folder of the session in the default place means the core did not honor
// XDG_STATE_HOME: the test fails and removes that folder alone, by its full
// name. Every other session's state is left as it was: the test fails when
// the entries of ~/.local/state/herdr-core differ from its start's.
func (c *liveCore) remove() {
	t := c.t
	if !strings.HasPrefix(c.session, "magnum-live-") || filepath.Base(c.state) != c.session || filepath.Base(c.usual) != c.session {
		t.Errorf("refusing to remove %s: not a live test's session", c.state)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin, "server", "stop", "--json")
	cmd.Env = c.env()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("hc server stop of %s: %v (%s)", c.session, err, out)
	}
	if err := os.RemoveAll(c.state); err != nil {
		t.Errorf("remove %s: %v", c.state, err)
	}
	if _, err := os.Stat(c.usual); err == nil {
		t.Errorf("the core kept %s's state in %s, not in XDG_STATE_HOME", c.session, c.usual)
		if err := os.RemoveAll(c.usual); err != nil {
			t.Errorf("remove %s: %v", c.usual, err)
		}
	}
	c.untouched()
	time.Sleep(500 * time.Millisecond)
	// -A and one -o per column read the same on macOS and on Linux's procps
	// (BSD's -axo is no procps option, and procps may read a header after
	// "=" to the end of its argument).
	if out, err := exec.Command("ps", "-A", "-o", "pid=", "-o", "args=").Output(); err == nil {
		for line := range strings.SplitSeq(string(out), "\n") {
			if strings.Contains(line, c.session) {
				t.Errorf("a process of %s is left: %s", c.session, line)
			}
		}
	}
	t.Logf("stopped %s and removed %s", c.session, c.state)
}

// untouched fails the test when ~/.local/state/herdr-core differs from its
// start's: an entry added or gone by name, or the folder's own modification
// time moved (an entry was added, removed or renamed meanwhile, also one put
// back). An entry's own time is logged, not failed: a session that runs (the
// operator's default) rewrites its own files at any time.
func (c *liveCore) untouched() {
	t := c.t
	after := readStateFacts(t, c.parent)
	names := func(f stateFacts) []string { return slices.Sorted(maps.Keys(f.entries)) }
	switch {
	case after.absent != c.before.absent:
		t.Errorf("%s: absent %v at the start, %v at the end", c.parent, c.before.absent, after.absent)
	case !slices.Equal(names(c.before), names(after)):
		t.Errorf("%s holds %v at the end, %v at the start", c.parent, names(after), names(c.before))
	case !after.mtime.Equal(c.before.mtime):
		t.Errorf("%s changed during the test (%s, then %s): an entry was added, removed or renamed", c.parent,
			c.before.mtime.Format(time.RFC3339Nano), after.mtime.Format(time.RFC3339Nano))
	}
	for name, mt := range after.entries {
		if before, ok := c.before.entries[name]; ok && !before.Equal(mt) {
			t.Logf("%s/%s moved from %s to %s: its own session writes there", c.parent, name,
				before.Format(time.RFC3339), mt.Format(time.RFC3339))
		}
	}
	t.Logf("%s: the same %d entries as at the start", c.parent, len(after.entries))
}

// randHex is 2n random hex digits.
func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails: crypto/rand.Read crashes the program instead
	return hex.EncodeToString(b)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// eventually polls ok every 50 ms for up to 10 s.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after 10 s: %s", what)
		}
	}
}

func get(t *testing.T, b *hcterm.Backend, id string) terminal.Pane {
	t.Helper()
	p, err := b.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func read(t *testing.T, b *hcterm.Backend, id string, rs terminal.ReadSpec) terminal.Screen {
	t.Helper()
	s, err := b.Read(t.Context(), id, rs)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func process(t *testing.T, b *hcterm.Backend, id string) terminal.Process {
	t.Helper()
	p, err := b.Process(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func waitIdle(t *testing.T, b *hcterm.Backend, id string) terminal.Process {
	t.Helper()
	var p terminal.Process
	eventually(t, id+" is an idle shell", func() bool { p = process(t, b, id); return terminal.IdleShell(p) })
	return p
}

// waitPrompt waits for a new shell to be ready for a line: an idle shell
// that has drawn its prompt. The core reports the shell in the foreground
// about a second before a login zsh draws its prompt, and a line typed in
// between can be lost to its startup.
func waitPrompt(t *testing.T, b *hcterm.Backend, id string) {
	t.Helper()
	waitIdle(t, b, id)
	eventually(t, id+" draws its prompt", func() bool { return read(t, b, id, terminal.ReadSpec{Source: terminal.Visible}).Text != "" })
}

func waitBusy(t *testing.T, b *hcterm.Backend, id, name string) terminal.Process {
	t.Helper()
	var p terminal.Process
	t.Cleanup(func() {
		if t.Failed() {
			s, _ := b.Read(context.Background(), id, terminal.ReadSpec{Lines: 5})
			t.Logf("the last process of %s: %+v; its screen %q", id, p, s.Text)
		}
	})
	eventually(t, id+" runs "+name, func() bool {
		p = process(t, b, id)
		return !terminal.IdleShell(p) && len(p.Foreground) > 0 && p.Foreground[0].Name == name
	})
	return p
}

func waitText(t *testing.T, b *hcterm.Backend, id string, rs terminal.ReadSpec, text string) terminal.Screen {
	t.Helper()
	var s terminal.Screen
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the last read of %s (%+v): %q", id, rs, s.Text)
		}
	})
	eventually(t, id+" shows "+text, func() bool { s = read(t, b, id, rs); return strings.Contains(s.Text, text) })
	return s
}

func waitPane(t *testing.T, b *hcterm.Backend, id string, ok func(terminal.Pane) bool) terminal.Pane {
	t.Helper()
	var p terminal.Pane
	eventually(t, id+"'s state", func() bool { p = get(t, b, id); return ok(p) })
	return p
}

// waitList waits for the core to answer again after it starts.
func waitList(t *testing.T, b *hcterm.Backend) {
	t.Helper()
	eventually(t, "the core answers", func() bool { _, err := b.List(t.Context()); return err == nil })
}

// samePanes reports whether two listings have the same groups and the same
// panes by id, group and label.
func samePanes(a, b terminal.View) bool {
	if len(a.Groups) != len(b.Groups) || len(a.Panes) != len(b.Panes) {
		return false
	}
	for i := range a.Groups {
		if a.Groups[i] != b.Groups[i] {
			return false
		}
	}
	for i := range a.Panes {
		if a.Panes[i].ID != b.Panes[i].ID || a.Panes[i].Group != b.Panes[i].Group || a.Panes[i].Label != b.Panes[i].Label {
			return false
		}
	}
	return true
}
