package agents

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// claudeLoggedOut is Claude Code's idle layout after a turn that ended on
// its login error: the error above the bare composer.
var claudeLoggedOut = strings.Replace(claudeAtPrompt, "\n"+composerTop, "\n  Please run /login · API Error: 401 Unauthorized\n\n"+composerTop, 1)

// authBlock is the word a pane's program gives with a block for its login.
const authBlock = herdr.BlockAuth

// A prompt refused because the agent waits for its login says so
// (ErrLoginRequired beside ErrBlocked), so a round takes it for a login and
// not for a dialog; a block on a permission dialog stays ErrBlocked alone.
// Nothing is typed in either.
func TestAPromptRefusedOverALostLoginSaysTheLoginIsGone(t *testing.T) {
	for _, c := range []struct {
		kind, screen string
		login        bool
	}{
		{authBlock, "", true},
		{"", claudeLoggedOut, true}, // the pane says no kind: its screen does
		{"permission", claudeLoggedOut, false},
		{"", claudeAsks, false},
	} {
		t.Run(c.kind+"/"+c.screen[:min(len(c.screen), 8)], func(t *testing.T) {
			_, b, pane, run, err := promptedOverShim(t, nil, func(_ *env, b *shellBackend, pane string) {
				b.SetBlocked(pane, KindClaude, c.kind)
				if c.screen != "" {
					show(b, pane, c.screen)
				}
			})
			if !errors.Is(err, ErrBlocked) || errors.Is(err, ErrLoginRequired) != c.login {
				t.Fatalf("Prompt = %v, want ErrBlocked, and the login gone: %v", err, c.login)
			}
			if run.State != store.RunFailed || sends(b) != 0 || len(b.Typed(pane)) != 1 {
				t.Fatalf("run %+v, %d sends, typed %q; want a failed run and nothing typed", run, sends(b), b.Typed(pane))
			}
		})
	}
}

// An agent that sits on its login error parks as an idle one does: one
// ctrl+c, its exit keys, its conversation kept for the next prompt to
// resume. Before, its status blocked refused the park for ever, since no
// login elsewhere clears it.
func TestAnAgentOnItsLoginErrorParksAsAnIdleOne(t *testing.T) {
	for _, on := range hintBackends {
		for name, quit := range map[string]func(e *env, s store.Session) error{
			"the early park": func(e *env, s store.Session) error {
				_, err := e.m.ParkSessions(e.ctx, e.pr, []int64{s.ID})
				return err
			},
			"the quit": func(e *env, s store.Session) error { return e.m.Quit(e.ctx, s) },
		} {
			t.Run(on.name+", "+name, func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				b.SetBlocked(pane, KindClaude, authBlock)
				show(b, pane, claudeLoggedOut)
				if err := quit(e, s); err != nil {
					t.Fatalf("quit of a logged-out agent: %v", err)
				}
				want := append([]string{"ctrl+c"}, e.exitKeys(KindClaude)...)
				if got := keysPressed(b, pane); !slices.Equal(got, want) {
					t.Fatalf("keys %q, want %q", got, want)
				}
				if got, _ := e.st.SessionByID(e.ctx, s.ID); got.State != store.SessionParked || store.Deref(got.SessionID) != proofSID {
					t.Fatalf("session %+v, want parked with its conversation", got)
				}
			})
		}
	}
}

// A real dialog keeps its rule beside the login's: an agent blocked on a
// permission prompt gets no key, whatever login error is still on screen
// above it, and stays live.
func TestAnAgentOnAPermissionDialogIsNeverQuitForALogin(t *testing.T) {
	for _, on := range hintBackends {
		for _, kind := range []string{"permission", "question", ""} {
			t.Run(on.name+", "+kind, func(t *testing.T) {
				e, b, pane, s := idleClaudeOverShim(t, on.backend, on.traits)
				e.wake(ownEvent(e, s, agenthooks.NameStop, proofSID))
				b.SetBlocked(pane, KindClaude, kind)
				show(b, pane, "Please run /login\n"+claudeAsks)
				parkRefused(t, e, b, pane, s, "is blocked")
			})
		}
	}
}

// LoggedOut reads one live session: the pane's own word for its block
// first, else its screen's latest error by the health patterns of the
// session's kind, under a composer and with no dialog.
func TestLoggedOutTellsALostLoginFromADialogAndFromWork(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(b *shellBackend, pane string)
		want bool
	}{
		"blocked for its login": {func(b *shellBackend, p string) { b.SetBlocked(p, KindClaude, authBlock) }, true},
		"blocked for a permission over an old login error": {func(b *shellBackend, p string) {
			b.SetBlocked(p, KindClaude, "permission")
			show(b, p, claudeLoggedOut)
		}, false},
		"blocked, no kind, its login error on screen": {func(b *shellBackend, p string) { b.SetBlocked(p, KindClaude, ""); show(b, p, claudeLoggedOut) }, true},
		"idle at its login error":                     {func(b *shellBackend, p string) { show(b, p, claudeLoggedOut) }, true},
		"idle at a clean composer":                    {func(*shellBackend, string) {}, false},
		"at work under an old login error": {func(b *shellBackend, p string) {
			b.SetStatus(p, KindClaude, terminal.StatusWorking)
			show(b, p, claudeLoggedOut)
		}, false},
		"a shell again": {func(b *shellBackend, p string) { b.SetForeground(p); show(b, p, claudeLoggedOut) }, false},
		"a known dialog": {func(b *shellBackend, p string) {
			b.SetBlocked(p, KindClaude, "")
			show(b, p, "Not logged in\n"+claudeAsks)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			e, b, pane, s := idleClaudeOverShim(t, hintBackends[1].backend, hintBackends[1].traits)
			c.set(b, pane)
			if got, err := e.m.LoggedOut(e.ctx, s); err != nil || got != c.want {
				t.Fatalf("LoggedOut = %v, %v; want %v", got, err, c.want)
			}
		})
	}
}

// The patterns are the kind's own ([kinds.*] health_patterns), so a kind
// with its own words for a lost login is told by them.
func TestLoggedOutReadsThePatternsOfTheSessionsKind(t *testing.T) {
	e, b, pane, s := idleClaudeOverShim(t, hintBackends[1].backend, hintBackends[1].traits)
	k := e.m.d.Config.Kinds[KindClaude]
	k.HealthPatterns = config.HealthPatterns{LoginRequired: []string{`badge expired`}}
	e.m.d.Config.Kinds[KindClaude] = k
	show(b, pane, strings.Replace(claudeLoggedOut, "Please run /login · API Error: 401 Unauthorized", "Your badge expired", 1))
	if got, err := e.m.LoggedOut(e.ctx, s); err != nil || !got {
		t.Fatalf("LoggedOut by the kind's own pattern = %v, %v; want true", got, err)
	}
	show(b, pane, claudeLoggedOut)
	if got, err := e.m.LoggedOut(e.ctx, s); err != nil || got {
		t.Fatalf("LoggedOut by another kind's pattern = %v, %v; want false", got, err)
	}
}
