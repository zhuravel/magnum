package herdrterm_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"syscall"
	"testing"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrterm"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// herdr through the adapter keeps the terminal contract.
func TestHerdrKeepsTheTerminalContract(t *testing.T) {
	terminaltest.Conformance(t, func(*testing.T) terminaltest.Harness { return newFakeHerdr().harness() })
}

// Each method is the one herdr call magnum makes today for it, with the
// arguments it makes it with: the adapter adds, drops and reorders none.
func TestEachMethodIsTheOneHerdrCallMagnumMakesToday(t *testing.T) {
	env := map[string]string{"MAGNUM_AGENT": "mg-talkable-5-judge"}
	for _, row := range []struct {
		name string
		call func(ctx context.Context, b *herdrterm.Backend) error
		want string
	}{
		{"List", func(ctx context.Context, b *herdrterm.Backend) error { _, err := b.List(ctx); return err }, "Snapshot"},
		{"Get", func(ctx context.Context, b *herdrterm.Backend) error { _, err := b.Get(ctx, "w1:p1"); return err }, "PaneGet w1:p1"},
		{"Open", func(ctx context.Context, b *herdrterm.Backend) error {
			_, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: "/tmp/talkable", Env: env})
			return err
		}, "WorkspaceCreate {/tmp/talkable talkable-5 map[MAGNUM_AGENT:mg-talkable-5-judge] false}"},
		{"Split right", func(ctx context.Context, b *herdrterm.Backend) error {
			_, err := b.Split(ctx, "w1:p1", terminal.PaneSpec{Place: terminal.Right, Cwd: "/tmp/talkable", Focus: true})
			return err
		}, "PaneSplit w1:p1 {right /tmp/talkable map[] true}"},
		{"Split with no place", func(ctx context.Context, b *herdrterm.Backend) error {
			_, err := b.Split(ctx, "w1:p1", terminal.PaneSpec{Cwd: "/tmp/talkable"})
			return err
		}, "PaneSplit w1:p1 {right /tmp/talkable map[] false}"},
		{"Split below", func(ctx context.Context, b *herdrterm.Backend) error {
			_, err := b.Split(ctx, "w1:p1", terminal.PaneSpec{Place: terminal.Below, Cwd: "/tmp/talkable", Env: env})
			return err
		}, "PaneSplit w1:p1 {down /tmp/talkable map[MAGNUM_AGENT:mg-talkable-5-judge] false}"},
		{"Label", func(ctx context.Context, b *herdrterm.Backend) error { return b.Label(ctx, "w1:p1", "judge") }, "PaneRename w1:p1 judge"},
		{"ClosePane", func(ctx context.Context, b *herdrterm.Backend) error { return b.ClosePane(ctx, "w1:p1") }, "PaneClose w1:p1"},
		{"CloseGroup", func(ctx context.Context, b *herdrterm.Backend) error { return b.CloseGroup(ctx, "w1") }, "WorkspaceClose w1"},
		{"Run", func(ctx context.Context, b *herdrterm.Backend) error { return b.Run(ctx, "w1:p1", "echo hello") }, "PaneRun w1:p1 echo hello"},
		{"Keys", func(ctx context.Context, b *herdrterm.Backend) error {
			return b.Keys(ctx, "w1:p1", "ctrl+c", "enter")
		}, "PaneSendKeys w1:p1 [ctrl+c enter]"},
		{"Read recent unwrapped", func(ctx context.Context, b *herdrterm.Backend) error {
			_, err := b.Read(ctx, "w1:p1", terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 80})
			return err
		}, "PaneRead w1:p1 {recent_unwrapped 80 text}"},
		{"Read visible", func(ctx context.Context, b *herdrterm.Backend) error {
			_, err := b.Read(ctx, "w1:p1", terminal.ReadSpec{Source: terminal.Visible, ANSI: true})
			return err
		}, "PaneRead w1:p1 {visible 0 ansi}"},
		{"Process", func(ctx context.Context, b *herdrterm.Backend) error { _, err := b.Process(ctx, "w1:p1"); return err }, "PaneProcessInfo w1:p1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFakeHerdr()
			if _, err := f.WorkspaceCreate(t.Context(), herdr.WorkspaceCreateOptions{Label: "talkable-5"}); err != nil {
				t.Fatal(err)
			}
			f.clearLog()
			if err := row.call(t.Context(), herdrterm.New(f, herdr.Session{Name: "reviews"})); err != nil {
				t.Fatal(err)
			}
			if got := f.calls(); !slices.Equal(got, []string{row.want}) {
				t.Fatalf("herdr calls %q, want exactly %q", got, row.want)
			}
		})
	}
}

// A key outside the vocabulary, a line with a line break (pane.send_input
// would run it as two commands) or another control byte, or an unknown place
// never reaches herdr.
func TestARefusalBeforeTheCallMakesNoHerdrCall(t *testing.T) {
	f := newFakeHerdr()
	b := herdrterm.New(f, herdr.Session{Name: "reviews"})
	if err := b.Keys(t.Context(), "w1:p1", "y", "Enter"); !errors.Is(err, terminal.ErrInvalidInput) {
		t.Fatalf("Keys(y, Enter) = %v, want ErrInvalidInput: herdr's own spelling is not magnum's", err)
	}
	for _, line := range []string{"echo a\necho b", "echo a\x0fecho b", "echo a\x1b[201~echo b", "echo a\u009b"} {
		if err := b.Run(t.Context(), "w1:p1", line); !errors.Is(err, terminal.ErrInvalidInput) {
			t.Fatalf("Run of %q = %v, want ErrInvalidInput", line, err)
		}
	}
	if _, err := b.Split(t.Context(), "w1:p1", terminal.PaneSpec{Place: "diagonal"}); !errors.Is(err, terminal.ErrInvalidInput) {
		t.Fatalf("Split of the place \"diagonal\" = %v, want ErrInvalidInput", err)
	}
	if err := b.Send(t.Context(), "w1:p1", "a\r\nb"); !errors.Is(err, terminal.ErrInvalidInput) {
		t.Fatalf("Send of a text with \\r = %v, want ErrInvalidInput", err)
	}
	if got := f.calls(); len(got) > 0 {
		t.Fatalf("herdr calls %q, want none", got)
	}
}

// Send is not herdr's: magnum prompts a herdr agent with its own
// agent.prompt, which the adapter does not wrap. A text Send may paste is
// ErrUnsupported, certain to have typed nothing, and makes no herdr call.
func TestSendOnHerdrIsUnsupportedAndMakesNoHerdrCall(t *testing.T) {
	f := newFakeHerdr()
	if _, err := f.WorkspaceCreate(t.Context(), herdr.WorkspaceCreateOptions{Label: "talkable-5"}); err != nil {
		t.Fatal(err)
	}
	f.clearLog()
	err := herdrterm.New(f, herdr.Session{Name: "reviews"}).Send(t.Context(), "w1:p1", "Review PR #12.\nThen post.")
	if !errors.Is(err, terminal.ErrUnsupported) || errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Send = %v, want ErrUnsupported, nothing typed", err)
	}
	if got := f.calls(); len(got) > 0 {
		t.Fatalf("herdr calls %q, want none", got)
	}
}

// cannedHerdr answers every call with its fields: a fixed snapshot, new
// workspace, read and process info, and err.
type cannedHerdr struct {
	snap    herdr.Snapshot
	created herdr.WorkspaceCreated
	read    herdr.ReadResult
	proc    herdr.ProcessInfo
	err     error
}

var _ herdrterm.Client = cannedHerdr{}

func (c cannedHerdr) Snapshot(context.Context) (herdr.Snapshot, error) { return c.snap, c.err }
func (c cannedHerdr) WorkspaceCreate(context.Context, herdr.WorkspaceCreateOptions) (herdr.WorkspaceCreated, error) {
	return c.created, c.err
}
func (c cannedHerdr) WorkspaceClose(context.Context, string) error { return c.err }
func (c cannedHerdr) PaneSplit(context.Context, string, herdr.SplitOptions) (herdr.Pane, error) {
	return herdr.Pane{}, c.err
}
func (c cannedHerdr) PaneRename(context.Context, string, string) error { return c.err }
func (c cannedHerdr) PaneRun(context.Context, string, string) error    { return c.err }
func (c cannedHerdr) PaneRead(context.Context, string, herdr.ReadOptions) (herdr.ReadResult, error) {
	return c.read, c.err
}
func (c cannedHerdr) PaneGet(context.Context, string) (herdr.Pane, error)   { return herdr.Pane{}, c.err }
func (c cannedHerdr) PaneSendKeys(context.Context, string, ...string) error { return c.err }
func (c cannedHerdr) PaneClose(context.Context, string) error               { return c.err }
func (c cannedHerdr) PaneProcessInfo(context.Context, string) (herdr.ProcessInfo, error) {
	return c.proc, c.err
}

// every calls each method of b once and returns its error by method name.
func every(ctx context.Context, b *herdrterm.Backend) map[string]error {
	_, errList := b.List(ctx)
	_, errGet := b.Get(ctx, "w1:p1")
	_, _, errOpen := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5"})
	_, errSplit := b.Split(ctx, "w1:p1", terminal.PaneSpec{})
	_, errRead := b.Read(ctx, "w1:p1", terminal.ReadSpec{})
	_, errProcess := b.Process(ctx, "w1:p1")
	return map[string]error{"List": errList, "Get": errGet, "Open": errOpen, "Split": errSplit, "Read": errRead, "Process": errProcess,
		"Label": b.Label(ctx, "w1:p1", "judge"), "ClosePane": b.ClosePane(ctx, "w1:p1"), "CloseGroup": b.CloseGroup(ctx, "w1"),
		"Run": b.Run(ctx, "w1:p1", "echo hello"), "Keys": b.Keys(ctx, "w1:p1", terminal.KeyEnter)}
}

var allClasses = map[string]error{
	"ErrNoServer": terminal.ErrNoServer, "ErrUnavailable": terminal.ErrUnavailable, "ErrGone": terminal.ErrGone,
	"ErrBlocked": terminal.ErrBlocked, "ErrTimeout": terminal.ErrTimeout, "ErrUncertain": terminal.ErrUncertain,
	"ErrUnsupported": terminal.ErrUnsupported,
}

// herdr's errors come through the adapter in the contract's class, and keep
// what herdr's own callers ask of them: the code (herdr.IsCode), no server
// (herdr.NoServer), herdr.ErrUnavailable, the error itself and its words
// (the message is herdr's alone). Run and Keys
// add ErrUncertain where input may have arrived: a timeout, a cancel or an
// answer lost after the request went out (and a dial the context cut short,
// the safe side), never a dial that failed on its own or an answer of
// herdr's other than its timeout.
func TestHerdrErrorsKeepTheirCodeAndGainOneClass(t *testing.T) {
	code := func(c string) error { return &herdr.Error{Method: "pane.read", Code: c, Message: "refused"} }
	dial := func(errno syscall.Errno) error {
		return fmt.Errorf("herdr pane.read: %w: dial unix /tmp/talkable-herdr.sock: %w", herdr.ErrUnavailable, errno)
	}
	isCode := func(c string) func(error) bool { return func(err error) bool { return herdr.IsCode(err, c) } }
	for _, c := range []struct {
		name  string
		err   error
		want  []string // the classes of every method
		input []string // Run's and Keys' classes
		still func(error) bool
	}{
		{"pane_not_found", code(herdr.CodePaneNotFound), []string{"ErrGone"}, []string{"ErrGone"}, isCode(herdr.CodePaneNotFound)},
		{"workspace_not_found", code(herdr.CodeWorkspaceNotFound), []string{"ErrGone"}, []string{"ErrGone"}, isCode(herdr.CodeWorkspaceNotFound)},
		{"tab_not_found", code(herdr.CodeTabNotFound), []string{"ErrGone"}, []string{"ErrGone"}, isCode(herdr.CodeTabNotFound)},
		{"no socket", dial(syscall.ENOENT), []string{"ErrUnavailable", "ErrNoServer"}, []string{"ErrUnavailable", "ErrNoServer"}, herdr.NoServer},
		{"a stale socket", dial(syscall.ECONNREFUSED), []string{"ErrUnavailable", "ErrNoServer"}, []string{"ErrUnavailable", "ErrNoServer"}, herdr.NoServer},
		{"no permission", dial(syscall.EACCES), []string{"ErrUnavailable"}, []string{"ErrUnavailable"},
			func(err error) bool { return errors.Is(err, herdr.ErrUnavailable) && !herdr.NoServer(err) }},
		{"the client's timeout", fmt.Errorf("herdr pane.read: %w: %w", herdr.ErrTimeout, context.DeadlineExceeded),
			[]string{"ErrTimeout"}, []string{"ErrTimeout", "ErrUncertain"}, func(err error) bool { return errors.Is(err, herdr.ErrTimeout) }},
		{"herdr's timeout", code(herdr.CodeTimeout), []string{"ErrTimeout"}, []string{"ErrTimeout", "ErrUncertain"}, isCode(herdr.CodeTimeout)},
		{"unknown_method", code(herdr.CodeUnknownMethod), []string{"ErrUnsupported"}, []string{"ErrUnsupported"}, isCode(herdr.CodeUnknownMethod)},
		{"agent_blocked", code(herdr.CodeAgentBlocked), []string{"ErrBlocked"}, []string{"ErrBlocked"}, isCode(herdr.CodeAgentBlocked)},
		{"ui_busy", code(herdr.CodeUIBusy), nil, nil, isCode(herdr.CodeUIBusy)},
		{"invalid_request", code(herdr.CodeInvalidRequest), nil, nil, isCode(herdr.CodeInvalidRequest)},
		{"a cancel", fmt.Errorf("herdr pane.send_input: %w", context.Canceled), nil, []string{"ErrUncertain"},
			func(err error) bool { return errors.Is(err, context.Canceled) }},
		{"an answer lost", fmt.Errorf("herdr pane.send_input: connection closed without a response: %w", io.EOF), nil, []string{"ErrUncertain"},
			func(err error) bool { return errors.Is(err, io.EOF) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			for m, err := range every(t.Context(), herdrterm.New(cannedHerdr{err: c.err}, herdr.Session{})) {
				want := c.want
				if m == "Run" || m == "Keys" {
					want = c.input
				}
				for name, class := range allClasses {
					if got := errors.Is(err, class); got != slices.Contains(want, name) {
						t.Errorf("%s: errors.Is(%v, %s) = %v; want the classes %v", m, err, name, got, want)
					}
				}
				if !errors.Is(err, c.err) || !c.still(err) {
					t.Errorf("%s: %v no longer carries herdr's error as herdr's callers read it", m, err)
				}
				if err.Error() != c.err.Error() {
					t.Errorf("%s: the message %q, want herdr's own %q", m, err.Error(), c.err.Error())
				}
			}
		})
	}
	for m, err := range every(t.Context(), herdrterm.New(cannedHerdr{}, herdr.Session{})) {
		if err != nil {
			t.Errorf("%s with no herdr error = %v, want nil", m, err)
		}
	}
}

// A snapshot lists its workspaces as groups, two of one label as two, and
// every pane, one of a workspace the snapshot does not list too (with its
// workspace, and no group made up for it); tabs and agents are dropped.
func TestASnapshotListsWorkspacesAsGroupsAndDropsNoPane(t *testing.T) {
	snap := herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "talkable-5", TabCount: 1}, {ID: "w2", Label: "talkable-5"}},
		Tabs:       []herdr.Tab{{ID: "w1:t1", WorkspaceID: "w1"}},
		Panes: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", TabID: "w1:t1", Label: "judge", Agent: "codex", AgentStatus: herdr.StatusWorking,
				Cwd: "/tmp/talkable", ForegroundCwd: "/tmp/talkable/app", Title: "judge", TerminalTitle: "\x1b[1mcodex", TerminalTitleStripped: "codex"},
			{ID: "w2:p2", WorkspaceID: "w2", AgentStatus: herdr.StatusBlocked, Agent: "claude"},
			{ID: "w9:p3", WorkspaceID: "w9", Cwd: "/tmp/example"},
		},
		Agents: []herdr.AgentInfo{{PaneID: "w1:p1", Name: "mg-talkable-5-codex-judge", Agent: "codex"}},
	}
	v, err := herdrterm.New(cannedHerdr{snap: snap}, herdr.Session{}).List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := terminal.View{
		Groups: []terminal.Group{{ID: "w1", Label: "talkable-5"}, {ID: "w2", Label: "talkable-5"}},
		Panes: []terminal.Pane{
			{ID: "w1:p1", Group: "w1", Label: "judge", Cwd: "/tmp/talkable", ForegroundCwd: "/tmp/talkable/app", Title: "codex",
				Program: "codex", Status: terminal.StatusWorking},
			{ID: "w2:p2", Group: "w2", Program: "claude", Status: terminal.StatusBlocked},
			{ID: "w9:p3", Group: "w9", Cwd: "/tmp/example"},
		},
	}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("List\n got %+v\nwant %+v", v, want)
	}
}

// A read gives herdr's text, revision and truncation; a process info its
// shell and its foreground group (never the shell's pid as the group), with
// herdr's null pid as 0, which is no idle shell.
func TestAReadAndAProcessInfoComeThroughAsHerdrGaveThem(t *testing.T) {
	c := cannedHerdr{
		read: herdr.ReadResult{PaneID: "w1:p1", Text: "line a\nline b", Revision: 7, Truncated: true},
		proc: herdr.ProcessInfo{PaneID: "w1:p1", ShellPID: 100, ForegroundPGID: 200, TTY: "/dev/ttys004",
			Foreground: []herdr.Process{{PID: 200, Name: "codex", Argv: []string{"codex", "resume"}, Argv0: "codex", Cmdline: "codex resume", Cwd: "/tmp/talkable"}}},
	}
	b := herdrterm.New(c, herdr.Session{})
	s, err := b.Read(t.Context(), "w1:p1", terminal.ReadSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if want := (terminal.Screen{Text: "line a\nline b", Revision: 7, Truncated: true}); s != want {
		t.Fatalf("Read = %+v, want %+v", s, want)
	}
	p, err := b.Process(t.Context(), "w1:p1")
	if err != nil {
		t.Fatal(err)
	}
	want := terminal.Process{ShellPID: 100, ForegroundGroup: 200, TTY: "/dev/ttys004",
		Foreground: []terminal.Proc{{PID: 200, Name: "codex", Argv: []string{"codex", "resume"}, Cwd: "/tmp/talkable"}}}
	if !reflect.DeepEqual(p, want) || terminal.IdleShell(p) {
		t.Fatalf("Process = %+v, want %+v, not an idle shell", p, want)
	}
	c.proc = herdr.ProcessInfo{PaneID: "w1:p1"} // herdr's nulls
	if p, err := herdrterm.New(c, herdr.Session{}).Process(t.Context(), "w1:p1"); err != nil || terminal.IdleShell(p) || p.ShellPID != 0 {
		t.Fatalf("a process info of unknown pids = %+v, %v; want pid 0 and no idle shell", p, err)
	}
}

// Open's root pane is in the new group: the workspace herdr made, also when
// herdr's answer leaves the root pane's workspace out.
func TestOpenPutsTheRootPaneInTheNewGroup(t *testing.T) {
	for _, rootWS := range []string{"", "w7"} {
		created := herdr.WorkspaceCreated{Workspace: herdr.Workspace{ID: "w7", Label: "talkable-5"},
			RootPane: herdr.Pane{ID: "w7:p1", WorkspaceID: rootWS}}
		g, root, err := herdrterm.New(cannedHerdr{created: created}, herdr.Session{}).Open(t.Context(), terminal.GroupSpec{Label: "talkable-5"})
		if err != nil {
			t.Fatal(err)
		}
		if g != (terminal.Group{ID: "w7", Label: "talkable-5"}) || root.ID != "w7:p1" || root.Group != "w7" {
			t.Fatalf("with the root's workspace %q, Open gave group %+v and root %+v; want the root in w7", rootWS, g, root)
		}
	}
}

// The backend names its herdr session as its endpoint, herdr's traits (it
// splits; a restart renumbers the ids and ends the programs), and asks herdr
// nothing for either.
func TestTheHerdrBackendNamesItsSessionAndItsTraits(t *testing.T) {
	f := newFakeHerdr()
	b := herdrterm.New(f, herdr.Session{Name: "reviews", Socket: "/tmp/talkable-herdr.sock"})
	if got, want := b.Endpoint(), (terminal.Endpoint{Backend: "herdr", Name: "reviews", Socket: "/tmp/talkable-herdr.sock"}); got != want {
		t.Fatalf("Endpoint() = %+v, want %+v", got, want)
	}
	if got := b.Traits(); got != (terminal.Traits{Splits: true}) {
		t.Fatalf("Traits() = %+v, want splits alone", got)
	}
	if got := f.calls(); len(got) > 0 {
		t.Fatalf("herdr calls %q, want none", got)
	}
}
