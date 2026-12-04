package terminaltest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
)

// Harness is a backend as the contract suite drives it: the backend, and
// what a test does to its panes from outside (a program's output, its
// foreground, its server).
type Harness struct {
	Backend terminal.Backend
	// Rows is the height of a pane's screen.
	Rows int
	// Print has the pane's program print text.
	Print func(pane, text string)
	// SetForeground runs procs in the pane's foreground; none makes it an
	// idle shell again.
	SetForeground func(pane string, procs ...terminal.Proc)
	// Typed is what Run ("run:<line>") and Keys ("key:<key>") typed into
	// the pane, in order.
	Typed func(pane string) []string
	// Stop stops the server; Restart starts it again. For a backend that
	// claims Traits.ProgramsSurviveRestart, Restart is the kind of restart
	// that keeps the programs (herdr-core: its core alone, not its server
	// stop).
	Stop, Restart func()
	// Block has the pane's program report itself blocked, with no kind; nil
	// skips the case that needs it.
	Block func(pane string)
}

// Conformance runs the contract suite on the backend each call of open
// gives (a fresh one per case): every adapter passes it.
func Conformance(t *testing.T, open func(t *testing.T) Harness) {
	t.Helper()
	s := suite{open: open}
	t.Run("an open group lists its label and one idle root shell", s.openGroupCase)
	t.Run("a split pane joins its anchor's group", s.splitCase)
	t.Run("two groups with one label are two groups", s.sameLabelCase)
	t.Run("a closed pane is gone to every call", s.closedPaneCase)
	t.Run("closing a group closes its panes and no others", s.closeGroupCase)
	t.Run("a read shows what was printed and the revision moves when the text does", s.readCase)
	t.Run("the visible read leaves out what scrolled off", s.visibleCase)
	t.Run("a recent read is the last lines asked for, and no source reads as recent unwrapped", s.recentCase)
	t.Run("a busy pane is not an idle shell", s.busyCase)
	t.Run("run types one line and keys presses keys, in order", s.typedCase)
	t.Run("a key outside the vocabulary is refused before any input", s.badKeyCase)
	t.Run("a line with a line break or another control byte is refused before any input", s.lineBreakCase)
	t.Run("a restart keeps the ids and the programs the traits claim", s.restartCase)
	t.Run("a stopped server is no server to every call", s.stoppedCase)
	t.Run("input is refused before the server is asked, a stopped one too", s.refusalBeforeServerCase)
	t.Run("a backend that cannot report a kind leaves it empty", s.kindCase)
}

// suite is the contract suite over open's backends: each case is a subtest
// of its own, on a fresh backend.
type suite struct{ open func(t *testing.T) Harness }

func (s suite) openGroupCase(t *testing.T) {
	h := s.open(t)
	g, root := openGroup(t, h, "talkable-5")
	if g.Label != "talkable-5" || root.Group != g.ID {
		t.Fatalf("Open gave group %+v and root %+v; want the label and the root in the group", g, root)
	}
	v := list(t, h)
	if lg, ok := findGroup(v, g.ID); !ok || lg.Label != "talkable-5" {
		t.Fatalf("List's groups %+v, want %s labeled talkable-5", v.Groups, g.ID)
	}
	if ps := panesOf(v, g.ID); len(ps) != 1 || ps[0].ID != root.ID {
		t.Fatalf("List's panes of %s = %+v, want the root %s alone", g.ID, ps, root.ID)
	}
	if got := get(t, h, root.ID); got.ID != root.ID || got.Group != g.ID {
		t.Fatalf("Get(%s) = %+v", root.ID, got)
	}
	if p := process(t, h, root.ID); !terminal.IdleShell(p) {
		t.Fatalf("the root of a new group is no idle shell: %+v", p)
	}
}

func (s suite) splitCase(t *testing.T) {
	h := s.open(t)
	ctx := t.Context()
	g, root := openGroup(t, h, "talkable-5")
	below := split(t, h, root.ID, terminal.Below)
	right := split(t, h, root.ID, "") // the zero place is Right
	for _, p := range []terminal.Pane{below, right} {
		if p.Group != g.ID || p.ID == root.ID {
			t.Fatalf("Split gave %+v, want a new pane in %s", p, g.ID)
		}
	}
	if _, err := h.Backend.Split(ctx, root.ID, terminal.PaneSpec{Place: "diagonal"}); !errors.Is(err, terminal.ErrInvalidInput) {
		t.Fatalf("Split of the place \"diagonal\" = %v, want ErrInvalidInput", err)
	}
	if ps := panesOf(list(t, h), g.ID); len(ps) != 3 {
		t.Fatalf("the group's panes = %+v, want the root and its two splits", ps)
	}
	for _, label := range []string{"judge", ""} {
		if err := h.Backend.Label(ctx, below.ID, label); err != nil {
			t.Fatal(err)
		}
		if got := get(t, h, below.ID).Label; got != label {
			t.Fatalf("the label after Label(%q) = %q", label, got)
		}
	}
}

func (s suite) sameLabelCase(t *testing.T) {
	h := s.open(t)
	g1, r1 := openGroup(t, h, "talkable-5")
	g2, r2 := openGroup(t, h, "talkable-5")
	if g1.ID == g2.ID || r1.ID == r2.ID {
		t.Fatalf("two groups of one label share an id: %+v %+v, roots %s %s", g1, g2, r1.ID, r2.ID)
	}
	v := list(t, h)
	for _, g := range []terminal.Group{g1, g2} {
		if lg, ok := findGroup(v, g.ID); !ok || lg.Label != "talkable-5" || len(panesOf(v, g.ID)) != 1 {
			t.Fatalf("List = %+v, want %s labeled talkable-5 with one pane", v, g.ID)
		}
	}
	h.Print(r1.ID, "only in the first group")
	if s := read(t, h, r2.ID, terminal.ReadSpec{Source: terminal.Recent}); strings.Contains(s.Text, "only in the first group") {
		t.Fatalf("the second group's pane shows the first's output: %q", s.Text)
	}
	if err := h.Backend.CloseGroup(t.Context(), g1.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := findGroup(list(t, h), g2.ID); !ok {
		t.Fatal("closing one of two groups of a label closed the other")
	}
}

func (s suite) closedPaneCase(t *testing.T) {
	h := s.open(t)
	ctx := t.Context()
	g, root := openGroup(t, h, "talkable-5")
	p := split(t, h, root.ID, terminal.Below)
	if err := h.Backend.ClosePane(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	_, errGet := h.Backend.Get(ctx, p.ID)
	_, errRead := h.Backend.Read(ctx, p.ID, terminal.ReadSpec{})
	_, errProcess := h.Backend.Process(ctx, p.ID)
	_, errSplit := h.Backend.Split(ctx, p.ID, terminal.PaneSpec{Place: terminal.Below})
	gone := map[string]error{"Get": errGet, "Read": errRead, "Process": errProcess, "Split": errSplit,
		"Label": h.Backend.Label(ctx, p.ID, "judge"), "ClosePane": h.Backend.ClosePane(ctx, p.ID)}
	certain := map[string]error{"Run": h.Backend.Run(ctx, p.ID, "echo hello"), "Keys": h.Backend.Keys(ctx, p.ID, terminal.KeyEnter)}
	for m, err := range certain {
		if errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("%s on a closed pane = %v: input to a pane that is not there cannot have arrived", m, err)
		}
		gone[m] = err
	}
	for m, err := range gone {
		if !errors.Is(err, terminal.ErrGone) {
			t.Errorf("%s on a closed pane = %v, want ErrGone", m, err)
		}
	}
	v := list(t, h)
	if _, ok := findPane(v, p.ID); ok {
		t.Errorf("List still shows the closed pane %s", p.ID)
	}
	if ps := panesOf(v, g.ID); len(ps) != 1 || ps[0].ID != root.ID {
		t.Errorf("the group's panes after one closed = %+v, want the root alone", ps)
	}
}

func (s suite) closeGroupCase(t *testing.T) {
	h := s.open(t)
	ctx := t.Context()
	g1, r1 := openGroup(t, h, "talkable-5")
	p1 := split(t, h, r1.ID, terminal.Below)
	g2, r2 := openGroup(t, h, "talkable-6")
	if err := h.Backend.CloseGroup(ctx, g1.ID); err != nil {
		t.Fatal(err)
	}
	v := list(t, h)
	if _, ok := findGroup(v, g1.ID); ok || len(panesOf(v, g1.ID)) > 0 {
		t.Fatalf("List after CloseGroup(%s) = %+v", g1.ID, v)
	}
	if _, ok := findGroup(v, g2.ID); !ok {
		t.Fatalf("CloseGroup(%s) closed %s too: %+v", g1.ID, g2.ID, v)
	}
	if ps := panesOf(v, g2.ID); len(ps) != 1 || ps[0].ID != r2.ID {
		t.Fatalf("the other group's panes = %+v, want its root %s", ps, r2.ID)
	}
	for _, id := range []string{r1.ID, p1.ID} {
		if _, err := h.Backend.Get(ctx, id); !errors.Is(err, terminal.ErrGone) {
			t.Errorf("Get(%s) of a closed group's pane = %v, want ErrGone", id, err)
		}
	}
	if err := h.Backend.CloseGroup(ctx, g1.ID); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("CloseGroup of a closed group = %v, want ErrGone", err)
	}
}

func (s suite) readCase(t *testing.T) {
	h := s.open(t)
	_, root := openGroup(t, h, "talkable-5")
	spec := terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 10}
	h.Print(root.ID, "hello from alice")
	first := read(t, h, root.ID, spec)
	if !strings.Contains(first.Text, "hello from alice") {
		t.Fatalf("the read = %q, want what was printed", first.Text)
	}
	h.Print(root.ID, "bye from alice")
	next := read(t, h, root.ID, spec)
	if !strings.Contains(next.Text, "bye from alice") || next.Text == first.Text {
		t.Fatalf("the read after a second print = %q", next.Text)
	}
	if next.Revision == first.Revision {
		t.Fatalf("the text changed (%q to %q) and the revision stayed %d: a mirror would never redraw", first.Text, next.Text, next.Revision)
	}
	for _, s := range []terminal.ReadSpec{{Source: terminal.Visible}, {Source: terminal.Recent, ANSI: true}, {}} {
		if got := read(t, h, root.ID, s); !strings.Contains(got.Text, "bye from alice") {
			t.Errorf("Read(%+v) = %q, want the last line printed", s, got.Text)
		}
	}
}

func (s suite) visibleCase(t *testing.T) {
	h := s.open(t)
	_, root := openGroup(t, h, "talkable-5")
	n := h.Rows + 5
	lines := rows(n)
	h.Print(root.ID, strings.Join(lines, "\n"))
	vis := read(t, h, root.ID, terminal.ReadSpec{Source: terminal.Visible})
	if !strings.Contains(vis.Text, lines[n-1]) {
		t.Fatalf("the visible read = %q, want the last row %s", vis.Text, lines[n-1])
	}
	for _, gone := range lines[:5] {
		if strings.Contains(vis.Text, gone) {
			t.Fatalf("the visible read of a %d-row screen shows %s, which scrolled off: %q", h.Rows, gone, vis.Text)
		}
	}
	if all := read(t, h, root.ID, terminal.ReadSpec{Source: terminal.Recent, Lines: n}); !strings.Contains(all.Text, lines[0]) {
		t.Fatalf("a recent read of %d lines = %q, want the history with %s", n, all.Text, lines[0])
	}
}

func (s suite) recentCase(t *testing.T) {
	h := s.open(t)
	_, root := openGroup(t, h, "talkable-5")
	n := h.Rows + 5
	lines := rows(n)
	h.Print(root.ID, strings.Join(lines, "\n"))
	for _, src := range []terminal.Source{terminal.Recent, terminal.RecentUnwrapped, ""} {
		got := read(t, h, root.ID, terminal.ReadSpec{Source: src, Lines: 3})
		if have := strings.Split(strings.TrimRight(got.Text, "\n"), "\n"); len(have) > 3 ||
			!strings.Contains(got.Text, lines[n-1]) || strings.Contains(got.Text, lines[n-4]) {
			t.Errorf("Read(%q, 3 lines) = %q, want the last 3 lines, to %s", src, got.Text, lines[n-1])
		}
	}
	unwrapped := read(t, h, root.ID, terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: n})
	if none := read(t, h, root.ID, terminal.ReadSpec{Lines: n}); none.Text != unwrapped.Text || !strings.Contains(none.Text, lines[0]) {
		t.Fatalf("a read of %d lines with no source = %q, want it read as recent unwrapped, the history from %s: %q", n, none.Text, lines[0], unwrapped.Text)
	}
	// No source reads as RecentUnwrapped whatever Lines says, and Lines 0 is
	// the backend's default for both: past a screen, the read of nothing
	// is the read of RecentUnwrapped alone, never a Visible one. (The
	// revision is not compared: it may move between two reads.)
	bare := read(t, h, root.ID, terminal.ReadSpec{})
	if def := read(t, h, root.ID, terminal.ReadSpec{Source: terminal.RecentUnwrapped}); bare.Text != def.Text || bare.Truncated != def.Truncated {
		t.Fatalf("a read of no source and no lines = %q (truncated %v), want the read of recent unwrapped alone, %q (truncated %v)",
			bare.Text, bare.Truncated, def.Text, def.Truncated)
	}
}

func (s suite) busyCase(t *testing.T) {
	h := s.open(t)
	_, root := openGroup(t, h, "talkable-5")
	h.SetForeground(root.ID, terminal.Proc{PID: 4242, Name: "claude", Argv: []string{"claude", "--resume"}})
	p := process(t, h, root.ID)
	if terminal.IdleShell(p) || p.ShellPID <= 0 || p.ForegroundGroup == p.ShellPID {
		t.Fatalf("a pane running claude = %+v: an idle shell, or no known shell", p)
	}
	if !slices.ContainsFunc(p.Foreground, func(q terminal.Proc) bool { return q.PID == 4242 && q.Name == "claude" }) {
		t.Fatalf("the foreground %+v does not show claude (4242)", p.Foreground)
	}
	h.SetForeground(root.ID)
	if p := process(t, h, root.ID); !terminal.IdleShell(p) {
		t.Fatalf("a pane whose program ended = %+v, want an idle shell", p)
	}
}

func (s suite) typedCase(t *testing.T) {
	h := s.open(t)
	ctx := t.Context()
	_, root := openGroup(t, h, "talkable-5")
	if err := h.Backend.Run(ctx, root.ID, "echo hello"); err != nil {
		t.Fatal(err)
	}
	if err := h.Backend.Keys(ctx, root.ID, terminal.KeyCtrlC, "y", terminal.KeyEnter); err != nil {
		t.Fatal(err)
	}
	if err := h.Backend.Run(ctx, root.ID, "exit"); err != nil {
		t.Fatal(err)
	}
	want := []string{"run:echo hello", "key:ctrl+c", "key:y", "key:enter", "run:exit"}
	if got := h.Typed(root.ID); !slices.Equal(got, want) {
		t.Fatalf("typed %q, want %q", got, want)
	}
}

func (s suite) badKeyCase(t *testing.T) {
	h := s.open(t)
	ctx := t.Context()
	_, root := openGroup(t, h, "talkable-5")
	for _, keys := range [][]terminal.Key{{"y", "Enter"}, {"escape"}, {}} {
		err := h.Backend.Keys(ctx, root.ID, keys...)
		if !errors.Is(err, terminal.ErrInvalidInput) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("Keys(%q) = %v, want ErrInvalidInput, a refusal that proves nothing was typed", keys, err)
		}
	}
	if got := h.Typed(root.ID); len(got) > 0 {
		t.Fatalf("refused keys typed %q", got)
	}
}

func (s suite) lineBreakCase(t *testing.T) {
	h := s.open(t)
	ctx := t.Context()
	_, root := openGroup(t, h, "talkable-5")
	// A line break runs a second command, ^O accepts the line, ESC [201~ ends
	// a bracketed paste, DEL and a C1 control (U+009B, CSI) are control bytes
	// too, and a byte that is no UTF-8 is not text.
	for _, line := range []string{"echo a\necho b", "echo a\r", "echo a\r\n", "echo a\x0fecho b", "echo a\x1b[201~echo b", "echo a\x7f",
		"echo a\u009b", "echo a\xe9"} {
		err := h.Backend.Run(ctx, root.ID, line)
		if !errors.Is(err, terminal.ErrInvalidInput) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("Run(%q) = %v, want ErrInvalidInput, a refusal that proves nothing was typed", line, err)
		}
	}
	if got := h.Typed(root.ID); len(got) > 0 {
		t.Fatalf("refused lines typed %q", got)
	}
}

func (s suite) restartCase(t *testing.T) {
	h := s.open(t)
	ctx := t.Context()
	g, root := openGroup(t, h, "talkable-7")
	p := split(t, h, root.ID, terminal.Below)
	for id, label := range map[string]string{root.ID: "shell", p.ID: "judge"} {
		if err := h.Backend.Label(ctx, id, label); err != nil {
			t.Fatal(err)
		}
	}
	h.SetForeground(p.ID, terminal.Proc{PID: 5151, Name: "codex"})
	h.Restart()
	tr := h.Backend.Traits()
	v := list(t, h)
	judge, found := findPane(v, p.ID)
	if tr.IDsSurviveRestart {
		lg, okGroup := findGroup(v, g.ID)
		shell, okShell := findPane(v, root.ID)
		if !okGroup || !okShell || !found || lg.Label != "talkable-7" || shell.Label != "shell" || judge.Label != "judge" ||
			shell.Group != g.ID || judge.Group != g.ID {
			t.Fatalf("ids survive a restart, yet after one the group %s is %+v (%v) and its panes %s and %s are %+v",
				g.ID, lg, okGroup, root.ID, p.ID, panesOf(v, g.ID))
		}
	}
	if !tr.ProgramsSurviveRestart {
		return // a hint of false is not held: a backend may bring a program back (Rex's resume rules)
	}
	if !tr.IDsSurviveRestart { // the judge kept its program, so it kept its labels
		var groups []terminal.Group
		for _, lg := range v.Groups {
			if lg.Label == "talkable-7" {
				groups = append(groups, lg)
			}
		}
		if len(groups) != 1 {
			t.Fatalf("programs survive a restart, yet after one the groups labeled talkable-7 are %+v, want one", groups)
		}
		judge, found = paneLabeled(v, groups[0].ID, "judge")
	}
	if !found {
		t.Fatalf("programs survive a restart, yet after one the judge's pane is gone: %+v", v.Panes)
	}
	if pi := process(t, h, judge.ID); !slices.ContainsFunc(pi.Foreground, func(q terminal.Proc) bool { return q.PID == 5151 }) {
		t.Fatalf("programs survive a restart, yet after one the judge's process is %+v, without codex (5151)", pi)
	}
}

func (s suite) stoppedCase(t *testing.T) {
	h := s.open(t)
	ctx := t.Context()
	g, root := openGroup(t, h, "talkable-5")
	h.Stop()
	errs := map[string]error{}
	_, errs["List"] = h.Backend.List(ctx)
	_, errs["Get"] = h.Backend.Get(ctx, root.ID)
	_, _, errs["Open"] = h.Backend.Open(ctx, terminal.GroupSpec{Label: "talkable-6", Cwd: t.TempDir()})
	_, errs["Split"] = h.Backend.Split(ctx, root.ID, terminal.PaneSpec{Place: terminal.Below, Cwd: t.TempDir()})
	_, errs["Read"] = h.Backend.Read(ctx, root.ID, terminal.ReadSpec{})
	_, errs["Process"] = h.Backend.Process(ctx, root.ID)
	errs["Label"] = h.Backend.Label(ctx, root.ID, "judge")
	errs["ClosePane"] = h.Backend.ClosePane(ctx, root.ID)
	errs["CloseGroup"] = h.Backend.CloseGroup(ctx, g.ID)
	errs["Run"] = h.Backend.Run(ctx, root.ID, "echo hello")
	errs["Keys"] = h.Backend.Keys(ctx, root.ID, terminal.KeyEnter)
	for m, err := range errs {
		if !errors.Is(err, terminal.ErrNoServer) || !errors.Is(err, terminal.ErrUnavailable) {
			t.Errorf("%s with the server stopped = %v, want ErrNoServer and ErrUnavailable", m, err)
		}
	}
	for _, m := range []string{"Run", "Keys"} {
		if errors.Is(errs[m], terminal.ErrUncertain) {
			t.Errorf("%s with no server = %v: nothing can have arrived", m, errs[m])
		}
	}
	h.Restart()
	if _, err := h.Backend.List(ctx); err != nil {
		t.Fatalf("List after the server started again: %v", err)
	}
}

// refusalBeforeServerCase holds the contract's order: a line, a key or a
// place that is refused is refused whether or not a server runs, since
// checking input needs none. With the server stopped, a bad line, a bad key
// and a bad place are ErrInvalidInput (never ErrUncertain), and nothing is
// typed.
func (s suite) refusalBeforeServerCase(t *testing.T) {
	h := s.open(t)
	ctx := t.Context()
	_, root := openGroup(t, h, "talkable-5")
	h.Stop()
	_, errPlace := h.Backend.Split(ctx, root.ID, terminal.PaneSpec{Place: "diagonal", Cwd: t.TempDir()})
	errs := map[string]error{
		"Run of a line with a line break":      h.Backend.Run(ctx, root.ID, "echo a\necho b"),
		"Run of a line with ^O":                h.Backend.Run(ctx, root.ID, "echo a\x0fecho b"),
		"Keys of a key outside the vocabulary": h.Backend.Keys(ctx, root.ID, "y", "Enter"),
		"Keys of no key":                       h.Backend.Keys(ctx, root.ID),
		"Split of an unknown place":            errPlace,
	}
	for m, err := range errs {
		if !errors.Is(err, terminal.ErrInvalidInput) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("%s with the server stopped = %v, want ErrInvalidInput: input is checked before the server is asked", m, err)
		}
	}
	if got := h.Typed(root.ID); len(got) > 0 {
		t.Fatalf("refused input typed %q", got)
	}
}

func (s suite) kindCase(t *testing.T) {
	h := s.open(t)
	if h.Block == nil {
		t.Skip("the harness cannot block a program")
	}
	_, root := openGroup(t, h, "talkable-5")
	h.Block(root.ID)
	p := get(t, h, root.ID)
	lp, _ := findPane(list(t, h), root.ID)
	for _, q := range []terminal.Pane{p, lp} {
		if q.Status != terminal.StatusBlocked || q.Kind != "" {
			t.Fatalf("a blocked program that reports no kind = status %q, kind %q; want blocked and no kind", q.Status, q.Kind)
		}
	}
}

// openGroup opens a group labeled label with its root shell.
func openGroup(t *testing.T, h Harness, label string) (terminal.Group, terminal.Pane) {
	t.Helper()
	g, root, err := h.Backend.Open(t.Context(), terminal.GroupSpec{Label: label, Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if g.ID == "" || root.ID == "" {
		t.Fatalf("Open gave group %+v and root %+v: an empty id", g, root)
	}
	checkKind(t, root)
	return g, root
}

func split(t *testing.T, h Harness, anchor string, place terminal.Place) terminal.Pane {
	t.Helper()
	p, err := h.Backend.Split(t.Context(), anchor, terminal.PaneSpec{Place: place, Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	checkKind(t, p)
	return p
}

// list is List, its ids checked: none empty, none twice.
func list(t *testing.T, h Harness) terminal.View {
	t.Helper()
	v, err := h.Backend.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, g := range v.Groups {
		if g.ID == "" || seen["g"+g.ID] {
			t.Fatalf("List's groups %+v: an empty id or one twice", v.Groups)
		}
		seen["g"+g.ID] = true
	}
	for _, p := range v.Panes {
		if p.ID == "" || seen["p"+p.ID] {
			t.Fatalf("List's panes %+v: an empty id or one twice", v.Panes)
		}
		seen["p"+p.ID] = true
		checkKind(t, p)
	}
	return v
}

func get(t *testing.T, h Harness, pane string) terminal.Pane {
	t.Helper()
	p, err := h.Backend.Get(t.Context(), pane)
	if err != nil {
		t.Fatal(err)
	}
	checkKind(t, p)
	return p
}

func read(t *testing.T, h Harness, pane string, r terminal.ReadSpec) terminal.Screen {
	t.Helper()
	s, err := h.Backend.Read(t.Context(), pane, r)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func process(t *testing.T, h Harness, pane string) terminal.Process {
	t.Helper()
	p, err := h.Backend.Process(t.Context(), pane)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// checkKind holds a pane to the rule of Kind: "" unless its program is
// blocked.
func checkKind(t *testing.T, p terminal.Pane) {
	t.Helper()
	if p.Kind != "" && p.Status != terminal.StatusBlocked {
		t.Fatalf("pane %s has kind %q with status %q: a kind is only a blocked program's", p.ID, p.Kind, p.Status)
	}
}

// rows are n numbered lines: row-0001 and on.
func rows(n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("row-%04d", i+1)
	}
	return lines
}

func findGroup(v terminal.View, id string) (terminal.Group, bool) {
	i := slices.IndexFunc(v.Groups, func(g terminal.Group) bool { return g.ID == id })
	if i < 0 {
		return terminal.Group{}, false
	}
	return v.Groups[i], true
}

func findPane(v terminal.View, id string) (terminal.Pane, bool) {
	i := slices.IndexFunc(v.Panes, func(p terminal.Pane) bool { return p.ID == id })
	if i < 0 {
		return terminal.Pane{}, false
	}
	return v.Panes[i], true
}

func panesOf(v terminal.View, group string) []terminal.Pane {
	var out []terminal.Pane
	for _, p := range v.Panes {
		if p.Group == group {
			out = append(out, p)
		}
	}
	return out
}

func paneLabeled(v terminal.View, group, label string) (terminal.Pane, bool) {
	i := slices.IndexFunc(panesOf(v, group), func(p terminal.Pane) bool { return p.Label == label })
	if i < 0 {
		return terminal.Pane{}, false
	}
	return panesOf(v, group)[i], true
}
