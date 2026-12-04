package config

import (
	"slices"
	"testing"
)

// Codex 0.162 resumes a session from a directory other than the one the
// session recorded only after a "Working directory · resume" dialog, which
// magnum does not answer; a parked session restored into another slot would
// wait on it. The built-in codex kind resumes with tui.resume_cwd=current:
// the slot's directory, never the recorded one. A fresh session needs no
// such choice.
func TestACodexResumeTakesTheCurrentDirectory(t *testing.T) {
	codex := DefaultKinds()[KindCodex]
	resumed := codex.Argv(LaunchArgs{Session: "u-1", Wrapper: true})
	if want := []string{"resume", "u-1", "-c", "tui.resume_cwd=current"}; len(resumed) < len(want) || !slices.Equal(resumed[:len(want)], want) {
		t.Errorf("resume argv = %q, want it to start with %q", resumed, want)
	}
	if fresh := codex.Argv(LaunchArgs{Wrapper: true}); slices.Contains(fresh, "tui.resume_cwd=current") {
		t.Errorf("fresh argv = %q carries the resume setting", fresh)
	}
}

// An agent that stays in its pane's foreground after two ctrl+c is asked to
// exit by its kind's exit_keys before its pane is closed: claude types /exit
// and enter, one key each (herdr's send_keys takes key combos, never a
// word); codex has none, so its quit goes straight to the close. A user
// block sets them key by key like any other kind key, an explicit empty
// list turns them off, and an empty key is refused.
func TestExitKeysDefaultToSlashExitForClaudeOnly(t *testing.T) {
	kinds := DefaultKinds()
	if got, want := kinds[KindClaude].ExitKeys, []string{"/", "e", "x", "i", "t", "enter"}; !slices.Equal(got, want) {
		t.Errorf("claude exit_keys = %q, want %q", got, want)
	}
	for _, name := range []string{KindCodex, KindDroid, KindOMP} {
		if got := kinds[name].ExitKeys; len(got) != 0 {
			t.Errorf("%s exit_keys = %q, want none", name, got)
		}
	}
	cfg := mustLoad(t, map[string]string{"config.toml": minimalConfig + "[kinds.codex]\nexit_keys = [\"ctrl+d\"]\n"})
	if codex, _ := cfg.KindSpec(KindCodex); !slices.Equal(codex.ExitKeys, []string{"ctrl+d"}) {
		t.Errorf("codex exit_keys = %q, want [ctrl+d]", codex.ExitKeys)
	}
	if claude, _ := cfg.KindSpec(KindClaude); len(claude.ExitKeys) != 6 {
		t.Errorf("claude exit_keys = %q, want the default kept", claude.ExitKeys)
	}
	cfg = mustLoad(t, map[string]string{"config.toml": minimalConfig + "[kinds.claude]\nexit_keys = []\n"})
	if claude, _ := cfg.KindSpec(KindClaude); len(claude.ExitKeys) != 0 {
		t.Errorf("claude exit_keys = %q, want none", claude.ExitKeys)
	}
	_, err := loadFiles(t, t.TempDir(), map[string]string{"config.toml": minimalConfig + "[kinds.claude]\nexit_keys = [\"/\", \" \"]\n"})
	wantError(t, err, "exit_keys")
}

// Codex 0.173 attaches an interactive launch to a shared background server
// whose commands run in the environment it started with. The codex kind
// passes --no-daemon to every launch and resume whose CLI takes it
// (LaunchArgs.NoDaemon), a wrapper's line too, after `resume <id>`, where
// `codex resume` parses it; a line that carries it already (resume, start,
// args without a wrapper, the role's args) gets it once, a CLI that does
// not take it gets none, and so does a kind with no_daemon = [].
func TestArgvPassesNoDaemonOnceWhereTheCLITakesIt(t *testing.T) {
	codex := DefaultKinds()[KindCodex]
	if !slices.Equal(codex.NoDaemon, []string{"--no-daemon"}) || codex.NoDaemonFlag() != "--no-daemon" {
		t.Fatalf("codex no_daemon = %q, flag %q", codex.NoDaemon, codex.NoDaemonFlag())
	}
	for _, name := range []string{KindClaude, KindDroid, KindOMP} {
		if k := DefaultKinds()[name]; len(k.NoDaemon) != 0 || len(k.Argv(LaunchArgs{NoDaemon: true})) != len(k.Argv(LaunchArgs{})) {
			t.Errorf("%s no_daemon = %q, want none", name, k.NoDaemon)
		}
	}
	for _, tc := range []struct {
		name string
		edit func(k *Kind)
		a    LaunchArgs
		want int
	}{
		{"launch", nil, LaunchArgs{NoDaemon: true}, 1},
		{"wrapper", nil, LaunchArgs{NoDaemon: true, Wrapper: true}, 1},
		{"resume", nil, LaunchArgs{Session: "u-1", NoDaemon: true}, 1},
		{"a CLI that does not take it", nil, LaunchArgs{Session: "u-1"}, 0},
		{"start carries it", func(k *Kind) { k.Start = []string{"--search", "--no-daemon"} }, LaunchArgs{NoDaemon: true}, 1},
		{"args carry it", func(k *Kind) { k.Args = append(k.Args, "--no-daemon") }, LaunchArgs{NoDaemon: true}, 1},
		{"args under a wrapper", func(k *Kind) { k.Args = append(k.Args, "--no-daemon") }, LaunchArgs{NoDaemon: true, Wrapper: true}, 1},
		{"the role's args carry it", nil, LaunchArgs{NoDaemon: true, Extra: []string{"--no-daemon"}}, 1},
		{"resume carries it", func(k *Kind) { k.Resume = append(k.Resume, "--no-daemon") }, LaunchArgs{Session: "u-1", NoDaemon: true}, 1},
		{"no_daemon = []", func(k *Kind) { k.NoDaemon = nil }, LaunchArgs{NoDaemon: true}, 0},
	} {
		k := codex
		k.Start, k.Args, k.Resume = slices.Clone(k.Start), slices.Clone(k.Args), slices.Clone(k.Resume)
		if tc.edit != nil {
			tc.edit(&k)
		}
		got := k.Argv(tc.a)
		if n := len(slices.DeleteFunc(slices.Clone(got), func(a string) bool { return a != "--no-daemon" })); n != tc.want {
			t.Errorf("%s: argv %q passes --no-daemon %d times, want %d", tc.name, got, n, tc.want)
		}
	}
	for _, wrapper := range []bool{false, true} {
		got := codex.Argv(LaunchArgs{Session: "u-1", NoDaemon: true, Wrapper: wrapper})
		if got[0] != "resume" || got[1] != "u-1" || slices.Index(got, "--no-daemon") < 2 {
			t.Errorf("resume argv %q (wrapper %v): the flag must follow `resume <id>`", got, wrapper)
		}
	}

	// A [kinds.codex] block keeps the default unless it sets no_daemon; [] turns it off.
	cfg := mustLoad(t, map[string]string{"config.toml": minimalConfig + "[kinds.codex]\nstart = [\"--search\"]\n"})
	if k, _ := cfg.KindSpec(KindCodex); !slices.Equal(k.NoDaemon, []string{"--no-daemon"}) {
		t.Errorf("codex no_daemon with start set = %q, want the default", k.NoDaemon)
	}
	cfg = mustLoad(t, map[string]string{"config.toml": minimalConfig + "[kinds.codex]\nno_daemon = []\n"})
	if k, _ := cfg.KindSpec(KindCodex); len(k.NoDaemon) != 0 {
		t.Errorf("codex no_daemon = %q, want none", k.NoDaemon)
	}
	_, err := loadFiles(t, t.TempDir(), map[string]string{"config.toml": minimalConfig + "[kinds.codex]\nno_daemon = [\"no-daemon\"]\n"})
	wantError(t, err, "no_daemon")
}
