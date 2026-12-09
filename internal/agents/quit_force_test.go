package agents

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
// never lost. Text that cannot be saved is not cleared: no key goes after
// the plain quit's, and the session stays live.
func TestAHardQuitSavesTheComposersTextBeforeItClearsIt(t *testing.T) {
	for _, on := range hintBackends {
		t.Run(on.name+", saved", func(t *testing.T) {
			e, b, pane, s := unnamedStayingClaude(t, on.backend, on.traits)
			screen := composerWith("half a thought")
			show(b, pane, screen)
			dir := filepath.Join(t.TempDir(), "drafts")
			draft, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				return ForceTerms{Composer: composerDigest(screen), DraftDir: dir}, true
			})
			if err != nil {
				t.Fatalf("quit = %v, want the hard quit done", err)
			}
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
			draft, err := e.m.QuitOrForce(e.ctx, s, func(error) (ForceTerms, bool) {
				return ForceTerms{Composer: composerDigest(screen)}, true
			})
			look, ok := errors.AsType[*QuitLookError](err)
			if !ok || look.Cause != LookComposer || draft != "" {
				t.Fatalf("quit = %v (%+v), draft %q: want the composer's refusal and no draft", err, look, draft)
			}
			if got := keysPressed(b, pane); !slices.Equal(got, []string{"ctrl+c", "ctrl+c"}) {
				t.Fatalf("keys to the review's pane %q, want the plain quit's two ctrl+c alone", got)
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
