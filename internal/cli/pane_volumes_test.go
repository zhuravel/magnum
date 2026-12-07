package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// probeServer is a fake pane server whose shells answer the volume probe as
// a shell would: the first drop up lines are lost (a shell that starts may
// drop what is typed meanwhile), a deaf shell answers none, and the probe's
// listing prints reads[i] for target i, "" being a read that never ends (the
// shell waits there and prints nothing after it). A fish shell reads no
// POSIX syntax: a line whose own words hold a [ or a then fails whole. A
// slow shell drops the up lines typed within upAfter of the first, and
// prints its listing listAfter after it was typed (a read shows it then).
type probeServer struct {
	f           *terminaltest.Fake
	drop        int // up lines the shell drops
	ups         int // up lines typed
	deaf        bool
	fish        bool
	reads       []string
	onLine      func()
	lines       []string // the probe's listing lines typed
	typed       []string // every line typed, as typed
	opened      []string // the places' labels open was asked for
	removed     int
	unremovable error // what removing the place answers (nil: it goes)

	upAfter, listAfter time.Duration
	firstUp            time.Time
	pending            []pendingPrint
}

// pendingPrint is output a slow shell prints at a time to come.
type pendingPrint struct {
	at         time.Time
	pane, text string
}

// print prints text in pane, after delay when it is not 0 (pending, which
// a read flushes once its time has come).
func (s *probeServer) print(pane, text string, delay time.Duration) {
	if delay == 0 {
		s.f.Print(pane, text)
		return
	}
	s.pending = append(s.pending, pendingPrint{at: time.Now().Add(delay), pane: pane, text: text})
}

// probeBackend is the fake as the probe's place holds it: a read first
// prints the slow shell's output whose time has come.
type probeBackend struct {
	*terminaltest.Fake
	s *probeServer
}

func (b probeBackend) Read(ctx context.Context, pane string, r terminal.ReadSpec) (terminal.Screen, error) {
	b.s.pending = slices.DeleteFunc(b.s.pending, func(p pendingPrint) bool {
		if time.Now().Before(p.at) {
			return false
		}
		b.Print(p.pane, p.text)
		return true
	})
	return b.Fake.Read(ctx, pane, r)
}

func newProbeServer(reads ...string) *probeServer {
	return newProbeServerOn(terminal.BackendRex, reads...)
}

// newProbeServerOn is newProbeServer on a server of backend.
func newProbeServerOn(backend string, reads ...string) *probeServer {
	s := &probeServer{f: terminaltest.NewFake(terminal.Endpoint{Backend: backend, Name: "scratch", Socket: testRexSocket},
		terminal.Traits{}), reads: reads}
	s.f.OnInput(func(pane string, typed []string) {
		for _, in := range typed {
			if line, ok := strings.CutPrefix(in, "run:"); ok {
				s.answer(pane, line)
			}
		}
	})
	return s
}

// typedMark finds the probe's marker in a line it typed.
var typedMark = regexp.MustCompile(`magnum-probe""-([0-9a-f]+):`)

// answer prints what a shell prints for line: the line itself after a
// prompt, then its output. The shell runs an echo, and /bin/sh -c's script
// as /bin/sh runs the probe's two (its up echo, and its listing of each
// pair of args, a folder and its volume); a fish shell first refuses a line
// whose own words are POSIX syntax.
func (s *probeServer) answer(pane, line string) {
	s.typed = append(s.typed, line)
	prompt := "alice@example ~ % " + line
	words, bare := shWords(line)
	if s.fish && (slices.Contains(bare, "[") || slices.Contains(bare, "then")) {
		s.f.Print(pane, prompt+"\nfish: Unknown command: [\nalice@example ~ % ")
		return
	}
	var args []string
	if len(words) >= 3 && words[0] == "/bin/sh" && words[1] == "-c" {
		args = words[3:]
		words, _ = shWords(words[2])
	}
	m := typedMark.FindStringSubmatch(line)
	if m == nil || len(words) == 0 {
		return
	}
	mark := "magnum-probe-" + m[1]
	if words[0] == "echo" && strings.HasSuffix(words[len(words)-1], ":up") {
		s.ups++
		if s.firstUp.IsZero() {
			s.firstUp = time.Now()
		}
		switch {
		case s.deaf:
		case s.drop > 0:
			s.drop--
		case time.Since(s.firstUp) < s.upAfter:
		default:
			s.f.Print(pane, prompt+"\n"+strings.Join(words[1:], " "))
		}
		return
	}
	if !strings.Contains(line, "/bin/ls -a") || len(args) == 0 {
		return
	}
	s.lines = append(s.lines, line)
	if s.onLine != nil {
		s.onLine()
	}
	out := []string{prompt}
	for i := range (len(args) - 1) / 2 {
		if i >= len(s.reads) || s.reads[i] == "" {
			s.f.Print(pane, strings.Join(out, "\n"))
			return
		}
		out = append(out, fmt.Sprintf("%s:%d:%s", mark, i, s.reads[i]))
	}
	s.print(pane, strings.Join(append(out, mark+":end", "alice@example ~ % "), "\n"), s.listAfter)
}

// shWords splits line into its words as a POSIX shell reads them: a single
// quote keeps all up to the next, a double quote all up to the next (a
// backslash in it keeps the byte after it), a backslash outside quotes the
// byte after it, and a blank or a ; ends a word. bare are the words read
// with no quote or backslash in them: the shell's own syntax ([, then) is
// among those.
func shWords(line string) (words, bare []string) {
	var w strings.Builder
	in, quoted := false, false
	end := func() {
		if in {
			words = append(words, w.String())
			if !quoted {
				bare = append(bare, w.String())
			}
		}
		w.Reset()
		in, quoted = false, false
	}
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == ' ' || c == '\t' || c == ';':
			end()
		case c == '\'':
			in, quoted = true, true
			j := strings.IndexByte(line[i+1:], '\'')
			if j < 0 {
				j = len(line) - i - 1
			}
			w.WriteString(line[i+1 : i+1+j])
			i += j + 1
		case c == '"':
			in, quoted = true, true
			for i++; i < len(line) && line[i] != '"'; i++ {
				if line[i] == '\\' && i+1 < len(line) {
					i++
				}
				w.WriteByte(line[i])
			}
		case c == '\\' && i+1 < len(line):
			in, quoted = true, true
			i++
			w.WriteByte(line[i])
		default:
			in = true
			w.WriteByte(c)
		}
	}
	end()
	return words, bare
}

// open is the probe's open on the fake: its removal counted.
func (s *probeServer) open(_ context.Context, label string) (scratchPlace, error) {
	s.opened = append(s.opened, label)
	return scratchPlace{backend: probeBackend{s.f, s}, remove: func(context.Context) error { s.removed++; return s.unremovable }}, nil
}

// testWaits are the probe's deadlines in a test: short ones for what never
// answers.
var testWaits = volumeWaits{shell: 5 * time.Second, read: 5 * time.Second, poll: time.Millisecond, retype: 20 * time.Millisecond, close: time.Second}

// probe is the probe of the fake's server over targets.
func (s *probeServer) probe(targets ...volumeTarget) volumeProbe {
	return volumeProbe{name: "rex volumes", server: "magnum's Rex server", program: "Rex Server", home: "/Users/alice",
		targets: targets, open: s.open, nonce: "c0ffee17", waits: testWaits}
}

// closed fails the test unless the probe's place was taken away: its group
// closed, and the place removed once.
func (s *probeServer) closed(t *testing.T) {
	t.Helper()
	v, err := s.f.List(context.Background())
	if err != nil || len(v.Groups) != 0 || len(v.Panes) != 0 {
		t.Errorf("after the probe the server holds %+v (%v), want nothing", v, err)
	}
	if s.removed != 1 {
		t.Errorf("the probe's place was removed %d times, want once", s.removed)
	}
}

var (
	reviewTarget = volumeTarget{dir: "/Volumes/Work/review/talkable.review1", volume: "/Volumes/Work"}
	shopTarget   = volumeTarget{dir: "/Volumes/Work/factory/alice's shop1", volume: "/Volumes/Work"}
)

// The probe asks the server itself whether its programs read the folders of
// magnum's panes on another volume (bridge T1, F1a): in a scratch place of
// its own a shell starts in your home folder, answers a first line (typed
// again while the shell drops it), and lists each folder, or its volume
// while the folder is not there yet, in one line whose marks never read as
// what it prints. /bin/sh runs both lines, each typed after one space. Each
// folder read passes, and the place is taken away.
func TestTheVolumeProbeListsEachFolderFromTheServersOwnShell(t *testing.T) {
	s := newProbeServer("ok", "ok")
	s.drop = 1
	c, ok := s.probe(reviewTarget, shopTarget).run(t.Context())
	if !ok || c.Status != doctorPass || c.Name != "rex volumes" {
		t.Fatalf("probe = %+v (%v), want a PASS of rex volumes", c, ok)
	}
	if want := "magnum's Rex server reads /Volumes/Work, where magnum's panes work (/Volumes/Work/review/talkable.review1, " +
		"/Volumes/Work/factory/alice's shop1)"; c.Detail != want {
		t.Errorf("detail = %q, want %q", c.Detail, want)
	}
	if !slices.Equal(s.opened, []string{"magnum-volume-probe-c0ffee17"}) {
		t.Errorf("places opened: %v, want one of the probe's own label", s.opened)
	}
	if i := slices.IndexFunc(s.f.Calls(), func(c terminaltest.Call) bool { return c.Method == "Open" }); i < 0 ||
		!slices.Equal(s.f.Calls()[i].Args, []string{"magnum-volume-probe-c0ffee17", "/Users/alice"}) {
		t.Errorf("the probe's group: %+v, want its label and a shell in your home folder", s.f.Calls())
	}
	want := ` /bin/sh -c 'n=0; while [ $# -gt 1 ]; do d=$1; [ -d "$d" ] || d=$2; if /bin/ls -a -- "$d" >/dev/null 2>&1; ` +
		`then echo magnum-probe""-c0ffee17:$n:ok; else echo magnum-probe""-c0ffee17:$n:no; fi; n=$((n+1)); shift 2; done; ` +
		`echo magnum-probe""-c0ffee17:end' magnum-probe /Volumes/Work/review/talkable.review1 /Volumes/Work ` +
		`'/Volumes/Work/factory/alice'\''s shop1' /Volumes/Work`
	if len(s.lines) != 1 || s.lines[0] != want {
		t.Errorf("probe lines %q, want\n%s", s.lines, want)
	}
	up := ` /bin/sh -c 'echo magnum-probe""-c0ffee17:up' magnum-probe`
	if !slices.Equal(s.typed, []string{up, up, want}) {
		t.Errorf("typed %q, want the up line twice, then the listing", s.typed)
	}
	if s.ups != 2 {
		t.Errorf("the first line was typed %d times, want twice (the shell dropped the first)", s.ups)
	}
	s.closed(t)
}

// A login shell that reads no POSIX syntax (fish: no [, no if ...; then)
// gives no false FAIL: the probe hands its lines to /bin/sh -c, so the
// pane's shell runs /bin/sh alone, its args quoted as every shell reads
// them, and the folders read pass.
func TestTheVolumeProbePassesInAShellThatReadsNoPOSIX(t *testing.T) {
	s := newProbeServer("ok", "ok")
	s.fish = true
	if c, _ := s.probe(reviewTarget, shopTarget).run(t.Context()); c.Status != doctorPass {
		t.Fatalf("probe in a fish shell = %+v, want a PASS", c)
	}
	s.closed(t)
}

// Every line the probe types starts with one space, on Rex and on
// herdr-core alike: a shell that keeps no line so typed in its history
// (zsh's HIST_IGNORE_SPACE, which oh-my-zsh sets, bash's ignorespace, fish)
// keeps none of the probe's.
func TestEveryLineTheProbeTypesStartsWithOneSpace(t *testing.T) {
	for _, backend := range []string{terminal.BackendRex, terminal.BackendHerdrCore} {
		s := newProbeServerOn(backend, "ok", "no")
		s.drop = 1
		if c, _ := s.probe(reviewTarget, shopTarget).run(t.Context()); c.Status != doctorFail {
			t.Fatalf("%s: probe = %+v, want the FAIL of a folder it cannot list", backend, c)
		}
		if len(s.typed) != 3 {
			t.Fatalf("%s: typed %q, want the up line twice and the listing", backend, s.typed)
		}
		for _, line := range s.typed {
			if !strings.HasPrefix(line, " ") || strings.HasPrefix(line, "  ") {
				t.Errorf("%s: typed %q, want it after one space", backend, line)
			}
		}
	}
}

// The probe's lines are POSIX shell that /bin/sh itself runs: its up line
// prints the up mark, and its listing says, for each folder, whether it
// listed it (a folder not there yet: its volume), a folder whose name holds
// a quote, a space, a $ and a backquote among them, and one it cannot read
// (mode 000) or whose volume is gone too a no.
func TestTheProbesLinesRunInBinSh(t *testing.T) {
	root := t.TempDir()
	readable := filepath.Join(root, "talkable.review1")
	odd := filepath.Join(root, "alice's shop $HOME `id`")
	locked := filepath.Join(root, "locked")
	for _, d := range []string{readable, odd, locked} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	gone := filepath.Join(root, "gone")
	p := volumeProbe{nonce: "c0ffee17", targets: []volumeTarget{{dir: readable, volume: root},
		{dir: filepath.Join(root, "not-yet"), volume: root}, {dir: odd, volume: root}, {dir: locked, volume: root},
		{dir: filepath.Join(gone, "x"), volume: gone}}}
	sh := func(line string) map[string]string {
		t.Helper()
		words, _ := shWords(line)
		if len(words) < 3 || words[0] != "/bin/sh" || words[1] != "-c" {
			t.Fatalf("the line %q is no /bin/sh -c", line)
		}
		out, err := exec.CommandContext(t.Context(), words[0], words[1:]...).Output()
		if err != nil {
			t.Fatalf("/bin/sh of %q: %v", line, err)
		}
		return p.marks(string(out))
	}
	if got := sh(p.up()); !maps.Equal(got, map[string]string{"up": ""}) {
		t.Errorf("the up line printed the marks %v, want up alone", got)
	}
	want := map[string]string{"0": "ok", "1": "ok", "2": "ok", "3": "no", "4": "no", "end": ""}
	if got := sh(p.line()); !maps.Equal(got, want) {
		t.Errorf("the listing printed the marks %v, want %v", got, want)
	}
}

// A folder the server's shell never finishes reading is macOS holding the
// server's app until a grant (a prompt may wait for you): FAIL with the
// grant's words, within the probe's deadline, and the place is taken away.
func TestTheVolumeProbeFailsWithTheGrantWhenAReadNeverEnds(t *testing.T) {
	s := newProbeServer("ok", "")
	p := s.probe(reviewTarget, shopTarget)
	p.waits.read = 50 * time.Millisecond
	start := time.Now()
	c, _ := p.run(t.Context())
	if c.Status != doctorFail {
		t.Fatalf("probe = %+v, want FAIL", c)
	}
	if want := "magnum's Rex server did not list /Volumes/Work/factory/alice's shop1 within 50ms: macOS may hold Rex Server " +
		"from reading /Volumes/Work (a prompt may be waiting there)"; c.Detail != want {
		t.Errorf("detail = %q, want %q", c.Detail, want)
	}
	if want := stall.Grant("Rex Server") + ", then `magnum doctor` again"; c.Fix != want {
		t.Errorf("fix = %q, want %q", c.Fix, want)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the probe took %s", d)
	}
	s.closed(t)
}

// A folder the server's shell cannot list fails at once, with the grant
// (macOS refuses an app whose grant was turned down) or the folder's mode.
func TestTheVolumeProbeFailsWhenTheServerCannotListAFolder(t *testing.T) {
	s := newProbeServer("no", "ok")
	c, _ := s.probe(reviewTarget, shopTarget).run(t.Context())
	if c.Status != doctorFail {
		t.Fatalf("probe = %+v, want FAIL", c)
	}
	if want := "magnum's Rex server cannot list /Volumes/Work/review/talkable.review1 on /Volumes/Work: macOS holds Rex Server " +
		"from reading it, or the folder is not readable"; c.Detail != want {
		t.Errorf("detail = %q, want %q", c.Detail, want)
	}
	if want := stall.Grant("Rex Server") + " (or make the folder readable), then `magnum doctor` again"; c.Fix != want {
		t.Errorf("fix = %q, want %q", c.Fix, want)
	}
	s.closed(t)
}

// On herdr-core the FAIL hedges the program to allow (the T1 review's P3-8):
// macOS charges a process to the app responsible for it, and hc may start
// the core from a terminal or from magnum's daemon, so the words name the
// core's app, or the app that started its core.
func TestTheHerdrCoreProbeNamesTheAppThatStartedItsCoreToo(t *testing.T) {
	cfg := config.Defaults()
	cfg.HerdrCore.Binary = filepath.Join(t.TempDir(), "hc") // not there: named as the config names it
	s := newProbeServerOn(terminal.BackendHerdrCore, "")
	p := s.probe(reviewTarget)
	p.name, p.server, p.program = "herdr-core volumes", paneServerWords(terminal.BackendHerdrCore), app.PaneServer(cfg, terminal.BackendHerdrCore)
	p.waits.read = 50 * time.Millisecond
	c, _ := p.run(t.Context())
	if want := "magnum's herdr-core core did not list /Volumes/Work/review/talkable.review1 within 50ms: macOS may hold hc, " +
		"or the app that started its core, from reading /Volumes/Work (a prompt may be waiting there)"; c.Status != doctorFail || c.Detail != want {
		t.Errorf("probe = %+v, want a FAIL whose detail is %q", c, want)
	}
	if want := "allow hc, or the app that started its core, under System Settings > Privacy & Security > Files and Folders > " +
		"Removable Volumes, then `magnum doctor` again"; c.Fix != want {
		t.Errorf("fix = %q, want %q", c.Fix, want)
	}
	s.closed(t)
}

// A shell that never answers its first line leaves the folders unprobed: a
// WARN that names the grant should its startup files read the volume, and
// nothing else is typed.
func TestTheVolumeProbeWarnsWhenItsShellNeverAnswers(t *testing.T) {
	s := newProbeServer("ok")
	s.deaf = true
	p := s.probe(reviewTarget)
	p.waits.shell = 50 * time.Millisecond
	c, _ := p.run(t.Context())
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "the probe's shell on magnum's Rex server did not answer within 50ms, so the "+
		"folders of magnum's panes on /Volumes/Work went unprobed") {
		t.Fatalf("probe = %+v, want a WARN that the shell did not answer", c)
	}
	if want := "run `magnum doctor` again; if your shell's startup files read a folder on /Volumes/Work, " + stall.Grant("Rex Server"); c.Fix != want {
		t.Errorf("fix = %q, want %q", c.Fix, want)
	}
	if len(s.lines) != 0 {
		t.Errorf("typed the probe line %q into a shell that never answered", s.lines)
	}
	s.closed(t)
}

// A server that is down, or a place that cannot be had, leaves the folders
// unprobed (SKIP: the server's own rows say why); a group the open may
// have made is taken away all the same.
func TestTheVolumeProbeSkipsAServerItCannotOpenAPlaceOn(t *testing.T) {
	s := newProbeServer("ok")
	s.f.Stop()
	c, ok := s.probe(reviewTarget).run(t.Context())
	if !ok || c.Status != doctorSkip || !strings.HasPrefix(c.Detail, "the folders of magnum's panes on /Volumes/Work were not probed on "+
		"magnum's Rex server: ") {
		t.Fatalf("probe of a server that is down = %+v (%v), want a SKIP", c, ok)
	}
	if s.removed != 1 {
		t.Errorf("removed %d times, want once (the open may have made the place)", s.removed)
	}
	p := s.probe(reviewTarget)
	p.open = func(context.Context, string) (scratchPlace, error) {
		return scratchPlace{}, errors.New("rexterm: no rex CLI")
	}
	if c, _ := p.run(t.Context()); c.Status != doctorSkip || !strings.HasSuffix(c.Detail, ": rexterm: no rex CLI") {
		t.Fatalf("probe with no place = %+v, want a SKIP naming why", c)
	}
}

// An interrupt (ctrl+c) ends the probe at once, and its place is taken
// away all the same, under a deadline of its own.
func TestTheVolumeProbeTakesItsPlaceAwayWhenInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := newProbeServer("")
	s.onLine = cancel
	start := time.Now()
	c, _ := s.probe(reviewTarget).run(ctx)
	if c.Status != doctorSkip || !strings.Contains(c.Detail, "context canceled") {
		t.Fatalf("an interrupted probe = %+v, want a SKIP", c)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the interrupted probe took %s", d)
	}
	s.closed(t)

	// The caller's deadline ends a wait for the shell's first answer the
	// same way: unprobed, not a shell that never answered.
	ctx, cancel = context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	s = newProbeServer("ok")
	s.deaf = true
	if c, _ := s.probe(reviewTarget).run(ctx); c.Status != doctorSkip || !strings.Contains(c.Detail, "context deadline exceeded") {
		t.Fatalf("a probe whose caller's deadline ended = %+v, want a SKIP", c)
	}
	s.closed(t)
}

// hangingOpen is a server whose Open answers only when its context ends.
type hangingOpen struct{ terminal.Backend }

func (hangingOpen) Open(ctx context.Context, _ terminal.GroupSpec) (terminal.Group, terminal.Pane, error) {
	<-ctx.Done()
	return terminal.Group{}, terminal.Pane{}, ctx.Err()
}

// Every step has a deadline: a server that never answers the group's open
// leaves the folders unprobed once the probe's own time is up, and the
// place is taken away.
func TestTheVolumeProbeNeverWaitsPastItsDeadline(t *testing.T) {
	s := newProbeServer("ok")
	p := s.probe(reviewTarget)
	p.waits.shell, p.waits.read = 30*time.Millisecond, 30*time.Millisecond
	p.open = func(ctx context.Context, label string) (scratchPlace, error) {
		place, err := s.open(ctx, label)
		place.backend = hangingOpen{place.backend}
		return place, err
	}
	start := time.Now()
	c, _ := p.run(t.Context())
	if c.Status != doctorSkip || !strings.Contains(c.Detail, "context deadline exceeded") {
		t.Fatalf("probe of a server whose open never answers = %+v, want a SKIP at the deadline", c)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the probe took %s", d)
	}
	if s.removed != 1 {
		t.Errorf("removed %d times, want once", s.removed)
	}
}

// The probe's deadline is the shell's wait and the read's together: a shell
// that answers late in its wait still has the read's whole wait for its
// listing (the T1 review's M11). Here the shell answers 1.2 s into a wait
// of 2 s and lists 1.3 s after that, past 2 s from the start.
func TestTheProbesDeadlineIsTheShellsWaitAndTheReadsTogether(t *testing.T) {
	s := newProbeServer("ok")
	s.upAfter, s.listAfter = 1200*time.Millisecond, 1300*time.Millisecond
	p := s.probe(reviewTarget)
	p.waits.shell, p.waits.read = 2*time.Second, 2*time.Second
	if c, _ := p.run(t.Context()); c.Status != doctorPass {
		t.Fatalf("probe = %+v, want a PASS: the listing came within the read's wait", c)
	}
	s.closed(t)
}

// A place the probe could not take away is said beside its finding, with
// its label, so you can close it by hand.
func TestTheVolumeProbeSaysAPlaceItCouldNotTakeAway(t *testing.T) {
	s := newProbeServer("ok")
	p := s.probe(reviewTarget)
	p.open = func(ctx context.Context, label string) (scratchPlace, error) {
		place, err := s.open(ctx, label)
		place.remove = func(context.Context) error { return errors.New("rex session.destroy: no answer\nmore") }
		return place, err
	}
	c, _ := p.run(t.Context())
	if c.Status != doctorPass || !strings.HasSuffix(c.Detail, "; its scratch place magnum-volume-probe-c0ffee17 stays on the server: "+
		"rex session.destroy: no answer") {
		t.Fatalf("probe whose place stays = %+v, want a PASS that names the place", c)
	}
}

// The place is taken away by its removal whatever its group's close said
// (the T1 review's P3-9 M6), and is said to stay only when it is still
// there (P3-4): a Rex session or a herdr-core space is the place, so its
// removal alone says it, and a removal that finds it gone already is done.
// A place with no removal (its group is all of it) is done when its group
// is gone.
func TestTheVolumeProbeSaysAPlaceStaysOnlyWhenItIsStillThere(t *testing.T) {
	const stays = "; its scratch place magnum-volume-probe-c0ffee17 stays on the server: "
	for _, c := range []struct {
		name                string
		closeErr, removeErr error
		noRemove            bool
		said                string // what the row says stays ("": nothing)
	}{
		{"its group does not close, the place goes", errors.New("rex session.close_window: no answer"), nil, false, ""},
		{"its group is gone already, the place goes", fmt.Errorf("hc terminal.list: %w", terminal.ErrGone), nil, false, ""},
		{"the place is gone already", nil, fmt.Errorf("rex session.destroy: %w: no session", terminal.ErrGone), false, ""},
		{"the place does not go", fmt.Errorf("hc terminal.list: %w", terminal.ErrGone), errors.New("rex session.destroy: no answer"),
			false, "rex session.destroy: no answer"},
		{"no removal, its group gone already", fmt.Errorf("hc terminal.list: %w", terminal.ErrGone), nil, true, ""},
		{"no removal, its group does not close", errors.New("hc terminal.kill: no answer"), nil, true, "hc terminal.kill: no answer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newProbeServer("ok")
			if c.closeErr != nil {
				s.f.Fail("CloseGroup", c.closeErr)
			}
			s.unremovable = c.removeErr
			p := s.probe(reviewTarget)
			if c.noRemove {
				p.open = func(ctx context.Context, label string) (scratchPlace, error) {
					place, err := s.open(ctx, label)
					place.remove = nil
					return place, err
				}
			}
			ch, _ := p.run(t.Context())
			if ch.Status != doctorPass {
				t.Fatalf("probe = %+v, want a PASS", ch)
			}
			switch {
			case c.said == "" && strings.Contains(ch.Detail, "stays on the server"):
				t.Errorf("detail = %q, want no place said to stay", ch.Detail)
			case c.said != "" && !strings.HasSuffix(ch.Detail, stays+c.said):
				t.Errorf("detail = %q, want it to end with %q", ch.Detail, stays+c.said)
			}
			if want := map[bool]int{false: 1, true: 0}[c.noRemove]; s.removed != want {
				t.Errorf("the place was removed %d times, want %d", s.removed, want)
			}
		})
	}
}

// Nothing is probed without a folder of magnum's panes on another volume
// (all on the boot volume, or a system without the grants); a volume that
// is not mounted is said, and not probed.
func TestTheVolumeProbeOpensNothingWithoutAFolderToRead(t *testing.T) {
	s := newProbeServer("ok")
	if c, ok := s.probe().run(t.Context()); ok {
		t.Fatalf("probe with no folder = %+v, want none", c)
	}
	p := s.probe()
	p.unmounted = []string{"/Volumes/Gone"}
	c, ok := p.run(t.Context())
	if !ok || c.Status != doctorSkip || c.Detail != "/Volumes/Gone is not mounted, so the folders of magnum's panes on it were not probed" {
		t.Fatalf("probe of a volume that is not mounted = %+v (%v), want a SKIP that says so", c, ok)
	}
	if len(s.opened) != 0 {
		t.Fatalf("opened %v, want nothing", s.opened)
	}
	p = s.probe(reviewTarget)
	p.unmounted = []string{"/Volumes/Gone"}
	if c, _ := p.run(t.Context()); c.Status != doctorPass || !strings.HasSuffix(c.Detail, "; /Volumes/Gone is not mounted, so the "+
		"folders of magnum's panes on it were not probed") {
		t.Fatalf("probe beside a volume that is not mounted = %+v, want a PASS that says it", c)
	}
}

// volumesByPath names the volume of a path under /Volumes, as the mount
// table would, and none for any other.
func volumesByPath(ps []string) []string {
	var out []string
	for _, p := range ps {
		if rest, ok := strings.CutPrefix(p, "/Volumes/"); ok {
			name, _, _ := strings.Cut(rest, "/")
			out = append(out, "/Volumes/"+name)
		}
	}
	return out
}

// The probe's folders are those magnum's panes start in or clone into on
// a volume other than the boot volume: each pool's first slot and main
// clone, each factory repo's first copy and main clone, each watch's
// clone_root, each once; [staging] mirror_dir is magnum's own read, and a
// volume that is not mounted is set apart.
func TestTheVolumeProbeReadsThePanesFoldersOnOtherVolumes(t *testing.T) {
	cfg := config.Defaults()
	cfg.Pools = []config.Pool{{Repo: "talkable/talkable", SlotPath: "/Volumes/Work/review/talkable.review{n}", MainClone: "/Volumes/Work/review/talkable"}}
	cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", Copies: "/Volumes/Work/factory/shop{n}", MainClone: "/Volumes/Gone/shop",
		Staging: []config.FactoryStaging{{Name: "void", Branch: "staging-void"}}}}
	cfg.Watches = []config.Watch{{Owner: "talkable", CloneRoot: "/Volumes/Gone/clones"}, {Owner: "example", CloneRoot: "/Volumes/Work/review"},
		{Owner: "zhuravel", CloneRoot: "/Users/alice/Projects"}}
	cfg.Staging.MirrorDir = "/Volumes/Work/mirrors"
	targets, unmounted := paneVolumeTargets(cfg, volumesByPath, func(v string) bool { return v != "/Volumes/Gone" })
	want := []volumeTarget{
		{"/Volumes/Work/review/talkable.review1", "/Volumes/Work"}, {"/Volumes/Work/review/talkable", "/Volumes/Work"},
		{"/Volumes/Work/review", "/Volumes/Work"}, {"/Volumes/Work/factory/shop1", "/Volumes/Work"},
	}
	if !slices.Equal(targets, want) || !slices.Equal(unmounted, []string{"/Volumes/Gone"}) {
		t.Fatalf("targets = %v, unmounted %v; want %v and [/Volumes/Gone]", targets, unmounted, want)
	}
	if targets, unmounted := paneVolumeTargets(cfg, func([]string) []string { return nil }, func(string) bool { return true }); targets != nil || unmounted != nil {
		t.Fatalf("with no volume named (no grants here) = %v, %v; want none", targets, unmounted)
	}
}

// withProbe makes the probe's servers the fake's, its waits the test's and
// the pool's slot a folder on /Volumes/Work, for daemonSys's commands.
func withProbe(t *testing.T, dt *daemonGroupTest, s *probeServer) {
	t.Helper()
	cfg := *dt.ctx.preset
	cfg.Pools = []config.Pool{{Repo: "talkable/talkable", SlotPath: "/Volumes/Work/review/talkable.review{n}"}}
	dt.ctx.preset = &cfg
	oldWaits := paneVolumeWaits
	t.Cleanup(func() { paneVolumeWaits = oldWaits })
	paneVolumeWaits = testWaits
	paneVolumeWaits.read = 50 * time.Millisecond
	daemonSys.Volumes = volumesByPath
	daemonSys.Mounted = func(string) bool { return true }
	daemonSys.ScratchPane = func(ctx context.Context, _ *config.Config, backend, label string) (scratchPlace, error) {
		if backend != terminal.BackendRex {
			t.Errorf("probed %s's server, want rex's", backend)
		}
		return s.open(ctx, label)
	}
}

// `magnum panes up rex` probes the server it brought up: a folder it never
// finishes reading fails the command with the grant's words; one it reads
// is said. A dry run and a daemon's start probe nothing.
func TestPanesUpProbesTheVolumesOfTheServerItBroughtUp(t *testing.T) {
	dt := panesTest(t, notLoadedRules()...)
	s := newProbeServer("")
	withProbe(t, dt, s)
	if code := dt.run("panes", "up", "rex"); code != 1 {
		t.Fatalf("exit %d, want 1; stdout: %s stderr: %s", code, dt.stdout, dt.stderr)
	}
	actContains(t, dt.stderr.String(), "magnum panes up: magnum's Rex server did not list /Volumes/Work/review/talkable.review1 within 50ms: "+
		"macOS may hold rex from reading /Volumes/Work")
	actContains(t, dt.stderr.String(), "\nfix: "+stall.Grant("rex")+", then `magnum doctor` again\n")
	s.closed(t)

	s.reads, s.removed = []string{"ok"}, 0
	dt.stdout.Reset()
	if code := dt.run("panes", "up", "rex"); code != 0 {
		t.Fatalf("exit %d, want 0; stderr: %s", code, dt.stderr)
	}
	actContains(t, dt.stdout.String(), "rex: magnum's Rex server reads /Volumes/Work, where magnum's panes work (/Volumes/Work/review/talkable.review1)\n")
	if strings.Contains(dt.stdout.String(), "fix:") {
		t.Errorf("a probe that passed printed a fix: %s", dt.stdout)
	}

	// A shell that never answers is no failure of the server's: said, with
	// its fix, and the command succeeds.
	s.deaf = true
	paneVolumeWaits.shell = 50 * time.Millisecond
	dt.stdout.Reset()
	if code := dt.run("panes", "up", "rex"); code != 0 {
		t.Fatalf("a deaf probe shell: exit %d, want 0; stderr: %s", code, dt.stderr)
	}
	actContains(t, dt.stdout.String(), "rex: the probe's shell on magnum's Rex server did not answer within 50ms")
	actContains(t, dt.stdout.String(), "\nrex: fix: run `magnum doctor` again; if your shell's startup files read a folder on /Volumes/Work, "+
		stall.Grant("rex")+"\n")

	opened := len(s.opened)
	if code := dt.run("panes", "up", "rex", "--dry-run"); code != 0 {
		t.Fatalf("dry run: exit %d; stderr: %s", code, dt.stderr)
	}
	paneServerAtStart(t.Context(), dt.ctx, "daemon", terminal.BackendRex, false)
	if len(s.opened) != opened {
		t.Fatalf("a dry run or a daemon's start probed: %v", s.opened[opened:])
	}
}

// Doctor probes the volumes of each pane server it checks, after the
// server's own rows; without a place to probe in (d.ScratchPane) it
// probes none.
func TestDoctorProbesTheVolumesOfEachPaneServerItChecks(t *testing.T) {
	d, _ := doctorPanesFixture(t)
	cfg := *d.Config
	cfg.Pools = []config.Pool{{Repo: "talkable/talkable", SlotPath: "/Volumes/Work/review/talkable.review{n}"}}
	d.Config = &cfg
	d.Volumes = volumesByPath
	if rows := paneRows(d); rows["rex volumes"].Name != "" || rows["herdr-core volumes"].Name != "" {
		t.Fatalf("with no scratch place doctor probed: %+v", rows)
	}
	oldWaits := paneVolumeWaits
	t.Cleanup(func() { paneVolumeWaits = oldWaits })
	paneVolumeWaits = testWaits
	servers := map[string]*probeServer{terminal.BackendRex: newProbeServer("ok", "ok", "ok", "ok"), terminal.BackendHerdrCore: newProbeServer("ok", "ok", "ok", "ok")}
	d.ScratchPane = func(ctx context.Context, _ *config.Config, backend, label string) (scratchPlace, error) {
		return servers[backend].open(ctx, label)
	}
	cs := doctorPaneServers(t.Context(), d)
	names := make([]string, len(cs))
	for i, c := range cs {
		names[i] = c.Name
	}
	rex, core := slices.Index(names, "rex volumes"), slices.Index(names, "herdr-core volumes")
	if rex < 0 || core < 0 || rex > slices.Index(names, "herdr-core socket") || core < slices.Index(names, "herdr-core features") {
		t.Fatalf("rows %v, want rex volumes after rex's rows and herdr-core volumes after the core's", names)
	}
	for b, i := range map[string]int{"magnum's Rex server": rex, "magnum's herdr-core core": core} {
		if cs[i].Status != doctorPass || !strings.HasPrefix(cs[i].Detail, b+" reads /Volumes/Work") {
			t.Errorf("row %+v, want a PASS of %s", cs[i], b)
		}
	}
	for b, s := range servers {
		if len(s.opened) != 1 {
			t.Errorf("%s: opened %v, want one place", b, s.opened)
		}
	}
	d.Mounted = func(string) bool { return false }
	if rows := paneRows(d); rows["rex volumes"].Status != doctorSkip {
		t.Fatalf("a volume that is not mounted: %+v, want a SKIP", rows["rex volumes"])
	}
	d.Volumes = nil
	if rows := paneRows(d); rows["rex volumes"].Name != "" {
		t.Fatalf("with no reader of volumes doctor probed: %+v", rows["rex volumes"])
	}
}

// The real place opens nothing and starts no server: a Rex session or a
// herdr-core space of the probe's label on magnum's own sockets, its pane
// at the backend's configured size.
func TestTheProbesPlaceIsASessionOrASpaceOfItsOwn(t *testing.T) {
	rex := filepath.Join(t.TempDir(), "rex")
	if err := os.WriteFile(rex, []byte("#!/bin/sh\nexit 9\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Rex.Binary, cfg.Rex.Socket, cfg.HerdrCore.Socket = rex, testRexSocket, testHCSocket
	cfg.Rex.Size, cfg.HerdrCore.Size = "160x48", "120x40"
	for _, c := range []struct {
		backend, socket string
		cols, rows      int
	}{{terminal.BackendRex, testRexSocket, 160, 48}, {terminal.BackendHerdrCore, testHCSocket, 120, 40}} {
		place, err := openScratch(cfg, t.TempDir(), c.backend, "magnum-volume-probe-c0ffee17")
		if err != nil {
			t.Fatalf("%s: %v", c.backend, err)
		}
		want := terminal.Endpoint{Backend: c.backend, Name: "magnum-volume-probe-c0ffee17", Socket: c.socket}
		if ep := place.backend.Endpoint(); ep != want {
			t.Errorf("%s: the place is %+v, want %+v", c.backend, ep, want)
		}
		if place.remove == nil {
			t.Errorf("%s: no removal of the place, want one (a Rex session, a herdr-core space: the T1 review's P3-3)", c.backend)
		}
		// Its pane starts at the configured size, as every pane magnum
		// makes there (the T1 review's P3-6).
		if sized, ok := place.backend.(interface{ Size() terminal.Size }); !ok || sized.Size() != (terminal.Size{Cols: c.cols, Rows: c.rows}) {
			t.Errorf("%s: the place's panes start at %+v, want %dx%d", c.backend, place.backend, c.cols, c.rows)
		}
	}
	// herdr-core's removal lists the space's terminals (hcterm's Destroy),
	// here on a socket where no core answers.
	cfg.HerdrCore.Socket = filepath.Join(t.TempDir(), "none.sock")
	if place, err := openScratch(cfg, t.TempDir(), terminal.BackendHerdrCore, "magnum-volume-probe-c0ffee17"); err != nil || place.remove == nil {
		t.Fatalf("herdr-core's place: %+v, %v", place, err)
	} else if err := place.remove(t.Context()); err == nil || !strings.Contains(err.Error(), "terminal.list") {
		t.Errorf("removing herdr-core's place where no core answers = %v, want terminal.list's error", err)
	}
	cfg.Rex.Binary = filepath.Join(t.TempDir(), "none")
	if _, err := openScratch(cfg, t.TempDir(), terminal.BackendRex, "magnum-volume-probe-c0ffee17"); err == nil {
		t.Fatal("a place on Rex without a rex CLI opened")
	}
}
