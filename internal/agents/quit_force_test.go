package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// composerWith is Claude Code's idle layout with text in its composer.
func composerWith(text string) string {
	return "⏺ Review written.\n\n" + composerTop + "\n❯ " + text + "\n" + composerRule + "\n  ? for shortcuts\n"
}

// claudeAsks is Claude Code's idle layout over a permission dialog: the
// composer alone would pass.
const claudeAsks = "⏺ Review written.\n\n" + composerTop + "\n❯ \n" + composerRule + "\n Bash command\n rm -rf out\n" +
	" Do you want to proceed? (y/n)\n"

// The look before a quit's keys reads what the pane shows (the agent's
// status, a dialog, the composer) before it asks for the proof of the
// session's conversation: a pane with nothing that proves its conversation
// is refused for what it shows first, so the refusal the engine may force
// (LookUnproven) always comes from an agent at rest, with no dialog and a
// bare composer. Before, a pane with no hook was LookUnproven whatever its
// screen showed, and the engine forced it after three minutes.
func TestTheLookRefusesWhatThePaneShowsBeforeItAsksForTheProof(t *testing.T) {
	idle37, idle38 := claudeIdle37(t), claudeIdle38(t)
	for _, on := range hintBackends {
		for _, c := range []struct {
			name  string
			cause QuitLook
			set   func(b *shellBackend, pane string)
		}{
			{"a composer with text", LookComposer, func(b *shellBackend, pane string) { show(b, pane, composerWith("half a thought")) }},
			{"an agent at work", LookNotIdle, func(b *shellBackend, pane string) { b.SetStatus(pane, KindClaude, terminal.StatusWorking) }},
			{"a dialog", LookDialog, func(b *shellBackend, pane string) { show(b, pane, claudeAsks) }},
			{"a bare composer", LookUnproven, func(*shellBackend, string) {}},
			{"a bare composer in a 37-column pane", LookUnproven, func(b *shellBackend, pane string) { show(b, pane, idle37) }},
			{"a bare composer in a 38-column pane under a line of notices", LookUnproven, func(b *shellBackend, pane string) { show(b, pane, idle38) }},
		} {
			t.Run(on.name+", "+c.name, func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits) // no hook named its conversation
				c.set(b, pane)
				err := e.m.Quit(e.ctx, s)
				look, ok := errors.AsType[*QuitLookError](err)
				if !ok || look.Cause != c.cause {
					t.Fatalf("quit = %v (%+v), want the look's refusal %q", err, look, c.cause)
				}
				if got := keysPressed(b, pane); len(got) != 0 {
					t.Fatalf("keys to the review's pane %q, want none", got)
				}
			})
		}
	}
}

// paneClosed reports whether the backend was asked to close pane.
func paneClosed(b *shellBackend, pane string) bool {
	return slices.ContainsFunc(b.Calls(), func(c terminaltest.Call) bool { return c.Method == "ClosePane" && c.Target == pane })
}

// turnHeld reports whether session id's turn at its pane is taken.
func turnHeld(m *Manager, id int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.turns[id]
	return t != nil && len(t.ch) == 1
}

// unnamedStayingClaude is idleClaudeOverShim's Claude with no id on its
// row, so Quit sends it the plain two ctrl+c, which it ignores: the quit
// fails with the agent still in its pane. onKey runs for each key.
func unnamedStayingClaude(t *testing.T, backend string, tr terminal.Traits) (*env, *shellBackend, string, store.Session) {
	t.Helper()
	e, b, pane, s := idleClaudeOverShim(t, backend, tr)
	if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", nil) }); err != nil {
		t.Fatal(err)
	}
	s = e.session(RoleClaude)
	return e, b, pane, s
}

// A quit that goes on the hard way (QuitOrForce) holds the session's turn
// from its plain quit through its hard quit, so no note types into the pane
// in between, and looks again right before the hard quit's first key: the
// session's agent of its kind must lead the pane, at rest, with no dialog
// and a bare composer, or the composer's text the caller allowed by its
// digest. Anything else gets no key after the plain quit's: a person's
// program started in the pane after the agent quit, an agent at work, a
// dialog, text the caller did not allow. The session stays live, its pane
// open.
func TestAHardQuitLooksAgainRightBeforeItsFirstKey(t *testing.T) {
	for _, on := range hintBackends {
		for _, c := range []struct {
			name  string
			cause QuitLook
			set   func(b *shellBackend, pane string)
		}{
			{"a person's program after the agent quit", LookNoAgent, func(b *shellBackend, pane string) {
				b.SetForeground(pane, terminal.Proc{PID: 8100, Name: "vim", Argv: []string{"vim", "notes.txt"}})
				show(b, pane, "~\n~\n\"notes.txt\" [Modified]\n")
			}},
			{"an agent at work", LookNotIdle, func(b *shellBackend, pane string) { b.SetStatus(pane, KindClaude, terminal.StatusWorking) }},
			{"a dialog", LookDialog, func(b *shellBackend, pane string) { show(b, pane, claudeAsks) }},
			{"text the caller did not allow", LookComposer, func(b *shellBackend, pane string) { show(b, pane, composerWith("half a thought")) }},
		} {
			t.Run(on.name+", "+c.name, func(t *testing.T) {
				e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
				held := false
				_, err := e.m.QuitOrForce(e.ctx, s, func(err error) (ForceTerms, bool) {
					if !errors.Is(err, ErrBusy) || !herdr.IsTimeout(err) {
						t.Errorf("the plain quit = %v, want the agent still in its pane", err)
					}
					held = turnHeld(e.m, s.ID)
					c.set(b, pane)
					return ForceTerms{DraftDir: t.TempDir()}, true
				})
				if !held {
					t.Error("the session's turn was free between the plain quit and the hard quit")
				}
				look, ok := errors.AsType[*QuitLookError](err)
				if !ok || look.Cause != c.cause {
					t.Fatalf("quit = %v (%+v), want the hard quit's look to refuse: %q", err, look, c.cause)
				}
				if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c"}) {
					t.Fatalf("keys to the review's pane %q, want the plain quit's two ctrl+c alone", got)
				}
				if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionLive || paneClosed(b, pane) {
					t.Fatalf("session %s, pane closed %t: want it live, its pane open", got.State, paneClosed(b, pane))
				}
			})
		}
	}
}

// A hard quit that may clear the composer's text (ForceTerms.Composer, its
// digest) first saves what the screen shows of it to a file of its own in
// ForceTerms.DraftDir, 0600, and names that file, so a person's draft is
// never lost. Text that cannot be saved is not cleared: no key goes (the
// plain quit's look refused that text too), and the session stays live.
func TestAHardQuitSavesTheComposersTextBeforeItClearsIt(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name+", saved", func(t *testing.T) {
			e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
			screen := composerWith("half a thought")
			show(b, pane, screen)
			dir := filepath.Join(t.TempDir(), "drafts")
			out, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				b.OnInput(func(p string, typed []string) { // Claude clears its composer at a ctrl+c and quits at its /exit
					for _, in := range typed {
						switch {
						case p != pane:
						case in == "key:ctrl+c":
							show(b, pane, composerWith(""))
						case in == "key:enter":
							b.SetForeground(pane)
						}
					}
				})
				return ForceTerms{Composer: composerDigest(screen), DraftDir: dir}, true
			})
			if err != nil || !out.Forced {
				t.Fatalf("quit = %v (%+v), want the hard quit done", err, out)
			}
			if paneClosed(b, pane) {
				t.Fatal("the review's pane was closed, want its exit keys to quit it")
			}
			draft := out.Draft
			if filepath.Dir(draft) != dir || !strings.HasPrefix(filepath.Base(draft), "claude-review-") || filepath.Ext(draft) != ".txt" {
				t.Fatalf("draft %q, want %s/claude-review-<time>.txt", draft, dir)
			}
			info, err := os.Stat(draft)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("draft %v (%v), want a file of mode 0600", info, err)
			}
			if data, _ := os.ReadFile(draft); !strings.Contains(string(data), "half a thought") {
				t.Fatalf("draft holds %q, want the composer's text", data)
			}
			if got := keysPressed(b, pane); len(got) <= 2 {
				t.Fatalf("keys to the review's pane %q, want the hard quit's after the plain quit's", got)
			}
			if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State == store.SessionLive {
				t.Fatal("the session is still live, want it quit")
			}
		})
		t.Run(on.name+", no folder to save it to", func(t *testing.T) {
			e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
			screen := composerWith("half a thought")
			show(b, pane, screen)
			out, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				return ForceTerms{Composer: composerDigest(screen)}, true
			})
			look, ok := errors.AsType[*QuitLookError](err)
			if !ok || look.Cause != LookComposer || out.Draft != "" || out.Forced {
				t.Fatalf("quit = %v (%+v), %+v: want the composer's refusal, no draft and no hard quit", err, look, out)
			}
			if got := keysPressed(b, pane); len(got) != 0 {
				t.Fatalf("keys to the review's pane %q, want none", got)
			}
			if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionLive {
				t.Fatalf("session %s, want it live", got.State)
			}
		})
	}
}

// A hard quit reads its session's row again before its first key: an id
// recorded since the caller read the row (a prompt's proof found the
// conversation, adoptProvenID) parks the session as resumable once the
// hard quit's exit keys quit it, never closed for want of the id the
// caller's copy lacked.
func TestAHardQuitReadsItsSessionAgainForAnIDRecordedSince(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, _, _, s := unnamedStayingClaude(t, on.backend, on.traits)
			_, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", proofSID) }); err != nil {
					t.Error(err)
				}
				return ForceTerms{}, true
			})
			if err != nil {
				t.Fatalf("quit = %v, want the hard quit done", err)
			}
			got, _ := e.st.SessionByID(e.ctx, s.ID)
			if got.State != store.SessionParked || store.Deref(got.SessionID) != proofSID {
				t.Fatalf("session %s with id %q, want it parked with %q", got.State, store.Deref(got.SessionID), proofSID)
			}
		})
	}
}

// A draft is written only inside the PR's report folder: a drafts folder
// that is a symlink (to a folder outside, here) gets nothing through it and
// the save fails, so the composer keeps its text; a symlink planted at the
// draft's own name is replaced by the draft, never followed. Before, the
// save created and opened the drafts folder by its path, symlink and all.
func TestADraftIsNeverWrittenThroughASymlink(t *testing.T) {
	s := store.Session{ID: 7, Role: string(RoleClaude)}
	t.Run("a symlinked drafts folder", func(t *testing.T) {
		e := newEnv(t)
		reports, outside := t.TempDir(), t.TempDir()
		if err := os.Symlink(outside, filepath.Join(reports, "drafts")); err != nil {
			t.Fatal(err)
		}
		draft, err := e.m.saveDraft(s, filepath.Join(reports, "drafts"), []string{"❯ half a thought"})
		if err == nil {
			t.Fatalf("saved to %s, want the symlinked drafts folder refused", draft)
		}
		if es, _ := os.ReadDir(outside); len(es) != 0 {
			t.Fatalf("the symlink's target holds %v, want nothing", es)
		}
	})
	t.Run("a symlink at the draft's name", func(t *testing.T) {
		e := newEnv(t)
		dir := filepath.Join(t.TempDir(), "drafts")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), "elsewhere.txt")
		if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("%s-%s.txt", s.Role, e.m.now().UTC().Format("20060102T150405Z"))
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		draft, err := e.m.saveDraft(s, dir, []string{"❯ half a thought"})
		if err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(target); string(data) != "keep" {
			t.Fatalf("the symlink's target holds %q, want it untouched", data)
		}
		if fi, err := os.Lstat(draft); err != nil || !fi.Mode().IsRegular() {
			t.Fatalf("draft %s: %v, %v; want a file of its own", draft, fi, err)
		}
	})
}

// A hard quit whose re-read of the row fails (the store, here a context
// that ended) waits: ErrBusy, which the engine retries uncharged, with no
// key after the plain quit's. Before, the failure was charged.
func TestAHardQuitThatCannotReadItsSessionAgainWaits(t *testing.T) {
	on := hintBackends[0]
	e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	_, err := e.m.QuitOrForce(ctx, s, func(error) (ForceTerms, bool) {
		cancel() // the row's read fails
		return ForceTerms{DraftDir: t.TempDir()}, true
	})
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("quit = %v, want a wait (ErrBusy)", err)
	}
	if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c"}) {
		t.Fatalf("keys to the review's pane %q, want the plain quit's two ctrl+c alone", got)
	}
}

// The hard quit's ctrl+c go only to the process group its look right
// before them saw lead the pane: a group that took the pane's foreground
// after that look (another Claude started there, say) gets no key, and the
// quit waits, no hard quit reported (Forced false: no key went). Before, an
// unnamed session's hard quit read no leader and sent its ctrl+c to
// whatever led the pane.
func TestAHardQuitKeysOnlyTheGroupItsLookSaw(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
			out, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				b.onRead = func(p string) { // the look's screen read, its last: another group leads from then on
					if p == pane {
						b.SetForeground(pane, otherClaude)
					}
				}
				return ForceTerms{DraftDir: t.TempDir()}, true
			})
			if !errors.Is(err, ErrBusy) || out.Forced {
				t.Fatalf("quit = %v, %+v: want a wait (ErrBusy) with no key forced", err, out)
			}
			if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c"}) {
				t.Fatalf("keys to the review's pane %q, want the plain quit's two ctrl+c alone", got)
			}
		})
	}
}

// The plain quit of a session that names no conversation looks at its pane
// first as the hard quit does (restLook): its agent of its kind leading the
// pane, at rest, with no dialog and a bare composer. Anything else gets no
// ctrl+c and refuses with what the look found. Before, such a session got
// two ctrl+c with no look, which clear a composer's draft.
func TestAnUnnamedSessionsPlainQuitLooksBeforeItsCtrlC(t *testing.T) {
	for _, on := range hintBackends {
		for _, c := range []struct {
			name  string
			cause QuitLook
			set   func(b *shellBackend, pane string)
		}{
			{"a composer with text", LookComposer, func(b *shellBackend, pane string) { show(b, pane, composerWith("half a thought")) }},
			{"an agent at work", LookNotIdle, func(b *shellBackend, pane string) { b.SetStatus(pane, KindClaude, terminal.StatusWorking) }},
			{"a dialog", LookDialog, func(b *shellBackend, pane string) { show(b, pane, claudeAsks) }},
			{"a person's program", LookNoAgent, func(b *shellBackend, pane string) {
				b.SetForeground(pane, terminal.Proc{PID: 8100, Name: "vim", Argv: []string{"vim", "notes.txt"}})
			}},
		} {
			t.Run(on.name+", "+c.name, func(t *testing.T) {
				e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
				c.set(b, pane)
				err := e.m.Quit(e.ctx, s)
				look, ok := errors.AsType[*QuitLookError](err)
				if !ok || look.Cause != c.cause {
					t.Fatalf("quit = %v (%+v), want the look's refusal %q", err, look, c.cause)
				}
				if got := keysPressed(b, pane); len(got) != 0 {
					t.Fatalf("keys to the review's pane %q, want none", got)
				}
			})
		}
	}
}

// A hard quit whose session was retired by the time it reads the row again
// (another quit, a park) ends with nothing done: no key after the plain
// quit's, no error, and no hard quit reported (ForceOutcome.Forced false),
// so the engine claims none.
func TestAHardQuitOfASessionRetiredSinceDoesNothing(t *testing.T) {
	on := hintBackends[0]
	e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
	out, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
		if err := e.st.TransitionSession(e.ctx, s.ID, []string{store.SessionLive}, store.SessionClosed, nil); err != nil {
			t.Error(err)
		}
		return ForceTerms{DraftDir: t.TempDir()}, true
	})
	if err != nil || out.Forced || out.Draft != "" {
		t.Fatalf("quit = %v, %+v: want nothing done and no hard quit reported", err, out)
	}
	if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c"}) {
		t.Fatalf("keys to the review's pane %q, want the plain quit's two ctrl+c alone", got)
	}
}

// onCtrlC has fn run after the n-th ctrl+c typed into pane from now on, in
// place of the pane's other reactions to its input.
func onCtrlC(b *shellBackend, pane string, n int, fn func()) {
	var mu sync.Mutex
	seen := 0
	b.OnInput(func(p string, typed []string) {
		for _, in := range typed {
			if p != pane || in != "key:ctrl+c" {
				continue
			}
			mu.Lock()
			seen++
			now := seen == n
			mu.Unlock()
			if now {
				fn()
			}
		}
	})
}

// otherClaude is another Claude Code process group than the fixture's,
// started in the pane after a look.
var otherClaude = terminal.Proc{PID: 8200, Name: "2.1.336", Argv: []string{"claude"}}

// The hard quit's exit keys need the process group its look saw lead the
// pane, as its ctrl+c do: a group that took the pane after both ctrl+c
// went gets no /exit, and the quit waits (ErrBusy). Before, the exit keys'
// look took whichever group led the pane then.
func TestAHardQuitsExitKeysNeedTheGroupItsLookSaw(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
			_, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				onCtrlC(b, pane, 2, func() { b.SetForeground(pane, otherClaude) })
				return ForceTerms{DraftDir: t.TempDir()}, true
			})
			if !errors.Is(err, ErrBusy) {
				t.Fatalf("quit = %v, want a wait (ErrBusy)", err)
			}
			if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c", "ctrl+c", "ctrl+c"}) {
				t.Fatalf("keys to the review's pane %q, want the four ctrl+c and no exit keys", got)
			}
		})
	}
}

// The plain quit of a session that names no conversation keys only the
// process group its look saw lead the pane: a group that took the pane
// right after that look gets no ctrl+c, and the quit waits (ErrBusy).
func TestAnUnnamedSessionsCtrlCNeedTheGroupItsLookSaw(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
			b.onRead = func(p string) { // the look's screen read, its last: another group leads from then on
				if p == pane {
					b.SetForeground(pane, otherClaude)
				}
			}
			if err := e.m.Quit(e.ctx, s); !errors.Is(err, ErrBusy) {
				t.Fatalf("quit = %v, want a wait (ErrBusy)", err)
			}
			if got := keysPressed(b, pane); len(got) != 0 {
				t.Fatalf("keys to the review's pane %q, want none", got)
			}
		})
	}
}

// A hard quit whose agent left between its look and its first key (its
// pane gone, or a shell alone where the key's group check refused it) did
// nothing: ForceOutcome.Forced is false, with no error, and no key went
// after the plain quit's. Before, Forced was set before any key went.
func TestAHardQuitWhoseAgentLeftBeforeItsFirstKeyDidNothing(t *testing.T) {
	for _, on := range hintBackends {
		for _, c := range []struct {
			name  string
			leave func(b *shellBackend, pane string)
		}{
			{"a shell alone", func(b *shellBackend, pane string) {
				b.onRead = func(p string) {
					if p == pane {
						b.SetForeground(pane)
					}
				}
			}},
			{"its pane gone", func(b *shellBackend, pane string) {
				var read atomic.Bool
				b.onRead = func(p string) { read.Store(p == pane) }
				b.onList = func() {
					if read.Swap(false) {
						if err := b.Fake.ClosePane(context.Background(), pane); err != nil {
							panic(err)
						}
					}
				}
			}},
		} {
			t.Run(on.name+", "+c.name, func(t *testing.T) {
				e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
				out, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
					c.leave(b, pane)
					return ForceTerms{DraftDir: t.TempDir()}, true
				})
				if err != nil || out.Forced {
					t.Fatalf("quit = %v, %+v: want nothing forced and no error", err, out)
				}
				if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c"}) {
					t.Fatalf("keys to the review's pane %q, want the plain quit's two ctrl+c alone", got)
				}
			})
		}
	}
}

// A quit's second ctrl+c comes only after a look again, a second after the
// first, as the early park's exit keys do: the same agent at rest, with no
// dialog, its group still leading the pane. Anything else stops the quit
// there, with no second key, for the plain quit of a session that names no
// conversation and for the hard quit alike. Before, the second ctrl+c went
// with no look.
func TestAQuitLooksAgainBeforeItsSecondCtrlC(t *testing.T) {
	changes := []struct {
		name  string
		cause QuitLook
		set   func(b *shellBackend, pane string)
	}{
		{"an agent at work", LookNotIdle, func(b *shellBackend, pane string) { b.SetStatus(pane, KindClaude, terminal.StatusWorking) }},
		{"a dialog", LookDialog, func(b *shellBackend, pane string) { show(b, pane, claudeAsks) }},
		{"another group", LookNoAgent, func(b *shellBackend, pane string) { b.SetForeground(pane, otherClaude) }},
	}
	for _, on := range hintBackends {
		for _, c := range changes {
			t.Run(on.name+", the plain quit, "+c.name, func(t *testing.T) {
				e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
				onCtrlC(b, pane, 1, func() { c.set(b, pane) })
				err := e.m.Quit(e.ctx, s)
				if look, ok := errors.AsType[*QuitLookError](err); !ok || look.Cause != c.cause {
					t.Fatalf("quit = %v, want the second look's refusal %q", err, c.cause)
				}
				if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c"}) {
					t.Fatalf("keys to the review's pane %q, want one ctrl+c", got)
				}
			})
			t.Run(on.name+", the hard quit, "+c.name, func(t *testing.T) {
				e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
				out, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
					onCtrlC(b, pane, 1, func() { c.set(b, pane) })
					return ForceTerms{DraftDir: t.TempDir()}, true
				})
				if look, ok := errors.AsType[*QuitLookError](err); !ok || look.Cause != c.cause || !out.Forced {
					t.Fatalf("quit = %v, %+v: want the second look's refusal %q after a forced first key", err, out, c.cause)
				}
				if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c", "ctrl+c"}) {
					t.Fatalf("keys to the review's pane %q, want the plain quit's two ctrl+c and one of the hard quit's", got)
				}
			})
		}
	}
}

// The hard quit's exit keys go only after its look again, right before
// them, finds its agent at rest at a bare composer, as before its second
// ctrl+c: text typed in the wait after its ctrl+c (a person's half a
// thought) gets no /exit appended and no Enter, and the pane is not
// closed. The quit refuses with LookComposer after its ctrl+c went
// (Forced), the session still live. Before, the exit keys went into that
// text and sent it as a prompt, and the pane closed with the text never
// saved.
func TestAHardQuitsExitKeysWaitForABareComposer(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
			out, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				onCtrlC(b, pane, 2, func() { show(b, pane, composerWith("half a thought")) })
				return ForceTerms{DraftDir: t.TempDir()}, true
			})
			if look, ok := errors.AsType[*QuitLookError](err); !ok || look.Cause != LookComposer || !out.Forced {
				t.Fatalf("quit = %v, %+v: want the look before the exit keys to refuse the composer's text after a forced ctrl+c", err, out)
			}
			if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c", "ctrl+c", "ctrl+c"}) {
				t.Fatalf("keys to the review's pane %q, want the four ctrl+c and no exit keys", got)
			}
			if paneClosed(b, pane) {
				t.Fatal("the review's pane was closed, want it left with its text")
			}
			if got := e.session(RoleClaude); got.State != store.SessionLive {
				t.Fatalf("session %s, want still live", got.State)
			}
		})
	}
}

// Composer text that a ctrl+c does not clear (a placeholder, a suggestion
// the screen shows as text), which the hard quit was allowed to clear and
// has saved, gets no exit keys appended at the look before them: the pane
// is closed in their place, as when herdr refuses them, and the session
// closed. The text is in one draft file: this try's, or the one an earlier
// try saved when the caller names it (ForceTerms.Draft). Before, each try
// saved another copy, refused its exit keys and tried again, until the
// wait was charged.
func TestAHardQuitClosesAPaneWhoseSavedTextACtrlCLeaves(t *testing.T) {
	for _, on := range hintBackends {
		for _, earlier := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, an earlier draft: %t", on.name, earlier), func(t *testing.T) {
				e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
				screen := composerWith("half a thought")
				show(b, pane, screen)
				dir := filepath.Join(t.TempDir(), "drafts")
				terms := ForceTerms{Composer: composerDigest(screen), DraftDir: dir}
				if earlier {
					terms.Draft = filepath.Join(dir, "claude-review-earlier.txt")
					if err := os.MkdirAll(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(terms.Draft, []byte("half a thought\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				out, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) { return terms, true })
				if err != nil || !out.Forced {
					t.Fatalf("quit = %v (%+v), want the hard quit done", err, out)
				}
				if got := keysPressed(b, pane); len(got) < 2 || slices.ContainsFunc(got, func(k string) bool { return k != "ctrl+c" }) {
					t.Fatalf("keys to the review's pane %q, want its ctrl+c alone, no exit keys", got)
				}
				if !paneClosed(b, pane) {
					t.Fatal("the review's pane is open, want it closed in place of the exit keys")
				}
				if got, err := e.st.SessionByID(e.ctx, s.ID); err != nil || got.State != store.SessionClosed {
					t.Fatalf("session %+v (%v), want closed", got, err)
				}
				if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
					t.Fatalf("drafts %v (%v), want one file", files, err)
				}
				if earlier && out.Draft != terms.Draft {
					t.Fatalf("draft %q, want the earlier one %q", out.Draft, terms.Draft)
				}
				evs := e.eventsOf(EventParkForced)
				var data map[string]string
				if len(evs) != 1 || json.Unmarshal(evs[0].Data, &data) != nil ||
					data["cause"] != "its composer kept the text the hard quit saved, so no exit keys; pane closed" {
					t.Fatalf("%s events %+v, want one whose cause says no exit keys went", EventParkForced, evs)
				}
			})
		}
	}
}

// A pane that cannot be read at the hard quit's look before its exit keys
// (a backend's passing failure) is a wait, as exitKeysLook's own failures
// are: ErrBusy with the wait's timeout in the chain, no exit keys and no
// close. Before, that error came back alone, and the engine charged it.
func TestAHardQuitsLookBeforeItsExitKeysThatCannotReadWaits(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
			_, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				onCtrlC(b, pane, 2, func() { b.Fail("Get", errors.New("connection reset by peer")) })
				return ForceTerms{DraftDir: t.TempDir()}, true
			})
			if !errors.Is(err, ErrBusy) || !herdr.IsTimeout(err) {
				t.Fatalf("quit = %v, want a wait (ErrBusy) with the timeout of the wait after its ctrl+c", err)
			}
			if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c", "ctrl+c", "ctrl+c"}) {
				t.Fatalf("keys to the review's pane %q, want the four ctrl+c and no exit keys", got)
			}
			if paneClosed(b, pane) {
				t.Fatal("the review's pane was closed, want it left open")
			}
		})
	}
}

// claudeNoComposer is Claude Code's screen with no composer to read (no
// rules around a prompt): its digest is "".
const claudeNoComposer = "⏺ Review written.\n\n  some output with no composer under it\n"

// A hard quit allowed only a bare composer (no text to clear) whose look
// before its exit keys finds no composer at all (no digest) refuses them
// and closes nothing: only text the hard quit was allowed to clear, and
// saved, gets the close in their place. A digest "" is never that text.
func TestAHardQuitWithNoTextToClearRefusesAScreenWithNoComposer(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
			out, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				onCtrlC(b, pane, 2, func() { show(b, pane, claudeNoComposer) })
				return ForceTerms{DraftDir: t.TempDir()}, true
			})
			if look, ok := errors.AsType[*QuitLookError](err); !ok || look.Cause != LookComposer || look.Digest != "" || !out.Forced {
				t.Fatalf("quit = %v, %+v: want the look before the exit keys to refuse a screen with no composer", err, out)
			}
			if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c", "ctrl+c", "ctrl+c"}) {
				t.Fatalf("keys to the review's pane %q, want the four ctrl+c and no exit keys", got)
			}
			if paneClosed(b, pane) {
				t.Fatal("the review's pane was closed, want it left open")
			}
		})
	}
}

// The close in place of the exit keys, for the saved text a ctrl+c left,
// needs the process group the hard quit's look saw still leading the pane,
// as the keys do: another group (another Claude started there, its
// composer showing the same text) gets no close, and the quit refuses
// (LookNoAgent), the session still live. Before, the composer's refusal
// came before the group's check, and the pane closed.
func TestAHardQuitClosesNoPaneAnotherGroupLeads(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
			screen := composerWith("half a thought")
			show(b, pane, screen)
			out, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				onCtrlC(b, pane, 2, func() { b.SetForeground(pane, otherClaude) })
				return ForceTerms{Composer: composerDigest(screen), DraftDir: filepath.Join(t.TempDir(), "drafts")}, true
			})
			if look, ok := errors.AsType[*QuitLookError](err); !ok || look.Cause != LookNoAgent || !out.Forced {
				t.Fatalf("quit = %v, %+v: want the look before the exit keys to refuse another group", err, out)
			}
			if paneClosed(b, pane) {
				t.Fatal("the review's pane was closed, want it left to the group that leads it")
			}
			if got, err := e.st.SessionByID(e.ctx, s.ID); err != nil || got.State != store.SessionLive {
				t.Fatalf("session %+v (%v), want still live", got, err)
			}
		})
	}
}

// A draft the caller names (ForceTerms.Draft) is reused only when it is a
// file of ForceTerms.DraftDir itself: a path elsewhere gets a fresh copy
// of the text in DraftDir, and that copy is the one named. Before, any
// regular file was reused.
func TestAHardQuitReusesNoDraftOutsideItsFolder(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name, func(t *testing.T) {
			e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
			screen := composerWith("half a thought")
			show(b, pane, screen)
			dir := filepath.Join(t.TempDir(), "drafts")
			elsewhere := filepath.Join(t.TempDir(), "claude-review-earlier.txt")
			if err := os.WriteFile(elsewhere, []byte("half a thought\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				return ForceTerms{Composer: composerDigest(screen), DraftDir: dir, Draft: elsewhere}, true
			})
			if err != nil || !out.Forced {
				t.Fatalf("quit = %v (%+v), want the hard quit done", err, out)
			}
			if filepath.Dir(out.Draft) != dir {
				t.Fatalf("draft %q, want a fresh copy in %s", out.Draft, dir)
			}
			if data, err := os.ReadFile(out.Draft); err != nil || !strings.Contains(string(data), "half a thought") {
				t.Fatalf("draft holds %q (%v), want the composer's text", data, err)
			}
		})
	}
}
