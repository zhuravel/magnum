package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/nudge"
	"github.com/zhuravel/magnum/internal/paths"
)

// Nudge is the [nudge] table: `magnum nudge run`, which tells you aloud and
// in a Mac notification when something new waits on you (needyou's list)
// and reminds you until you act (internal/nudge plans what and when).
type Nudge struct {
	// Enabled lets `magnum nudge run` and `magnum nudge install` run; off
	// by default.
	Enabled bool `toml:"enabled"`
	// Voice says each line through VoiceCommand; false posts the
	// notifications alone.
	Voice bool `toml:"voice"`
	// VoiceCommand is the argv that speaks: magnum writes the line to its
	// stdin and waits for it to exit (at most a minute). No shell.
	VoiceCommand []string `toml:"voice_command"`
	// OnCallCommand is the argv that tells whether a call is on (~ expands
	// in its first word; no shell; empty for none): it exits 0 while one is,
	// 1 when none is; any other exit, a failed start or a run past about
	// 5 s (a SIGTERM then, a SIGKILL 5 s later: 10 s at most) counts as
	// none. While a call is on nothing plays aloud (no voice, no sound, no
	// notification chime), and the notifications still go out. `magnum
	// nudge run` runs it only on a pass that would say a line, and only
	// while Voice is on.
	OnCallCommand []string `toml:"on_call_command"`
	// AudioPlayingCommand is the argv that tells whether another app plays
	// sound now, such as music or a video (~ expands in its first word; no
	// shell; empty for none): it exits 0 while one does, 1 when none does;
	// any other exit, a failed start or a run past about 5 s (10 s at most,
	// as the call check's) counts as none. The call check and this one run
	// one after the other, so two hung checks hold a pass about 20 s at
	// most. While one does, a line is shown as its notifications alone (no
	// voice, no sound, no chime), and what went out counts as said: nothing
	// is caught up when the audio stops. `magnum nudge run` runs it only
	// while Voice is on, on a pass that would say a line, and only when no
	// call is on (OnCallCommand). It needs a Notifier, which stands in for
	// the voice.
	AudioPlayingCommand []string `toml:"audio_playing_command"`
	// NeedsCommand is the argv that prints what waits on you in the shape
	// `magnum needs --json` prints it (~ expands in its first word; no
	// shell; empty for none): `magnum nudge run` and `magnum nudge status`
	// read the list from its stdout instead of this machine's registries,
	// for nudges on the Mac while the daemons run on a server (an ssh to
	// the server that runs `magnum needs --json` there). A run gets about
	// 15 s and at most 4 MiB of output; a failure, a run past it, output
	// that is not that shape or a key magnum never makes counts as a list
	// not read (both daemons' lists unread: nothing new is said and the
	// waits heard are kept for nudge.KeepUnread), never as nothing waiting.
	NeedsCommand []string `toml:"needs_command"`
	// Notifier is terminal-notifier's path (~ expands; a bare name is looked
	// up on PATH); "" posts no notification.
	Notifier string `toml:"notifier"`
	// QuietHours is "HH:MM-HH:MM" in local time ("" for none) and QuietDays
	// whole days ("sat", "sun"): nothing is said nor posted then.
	QuietHours string   `toml:"quiet_hours"`
	QuietDays  []string `toml:"quiet_days"`
	// RemindAfter are the reminders after an item is first heard, rising;
	// RemindEvery the reminders after the last of them.
	RemindAfter []Duration `toml:"remind_after"`
	RemindEvery Duration   `toml:"remind_every"`
	// Openers are said, in turn, before a line about one item or new items.
	Openers []string `toml:"openers"`
	// Names rename a repository aloud and in a notification, by its
	// "owner/name" or its name, in any case.
	Names map[string]string `toml:"names"`
	// Sounds are sound files played with Player before a line, by the kind
	// of the item it names (pr, task, factory); none by default.
	Sounds map[string]string `toml:"sounds"`
	Player []string          `toml:"player"`
}

// DefaultNudge is [nudge] as the built-in defaults set it.
func DefaultNudge() Nudge {
	return Nudge{
		Voice:        true,
		VoiceCommand: []string{"say"},
		QuietHours:   "22:00-08:00",
		RemindAfter:  []Duration{{15 * time.Minute}, {30 * time.Minute}, {time.Hour}},
		RemindEvery:  Duration{time.Hour},
		Openers:      []string{"Heads up.", "Hey there.", "Quick one.", "Excuse me.", "Psst."},
		Player:       []string{"afplay"},
	}
}

// Settings are the planner's settings of n (Validate has checked them).
func (n Nudge) Settings() nudge.Settings {
	q, _ := nudge.ParseQuiet(n.QuietHours, n.QuietDays)
	after := make([]time.Duration, 0, len(n.RemindAfter))
	for _, d := range n.RemindAfter {
		after = append(after, d.Duration)
	}
	return nudge.Settings{RemindAfter: after, RemindEvery: n.RemindEvery.Duration, Openers: n.Openers, Names: n.Names, Quiet: q}
}

// nudgeSoundKinds are the kinds [nudge] sounds takes.
var nudgeSoundKinds = []string{needyou.KindPR, needyou.KindTask, needyou.KindFactory, needyou.KindPause}

// expandNudge expands ~ in the notifier's and the sounds' paths, and in the
// first word of the voice's, the call check's, the audio check's, the
// list's and the player's argv.
func (c *Config) expandNudge() {
	n := &c.Nudge
	n.Notifier = paths.Expand(n.Notifier)
	for k, v := range n.Sounds {
		n.Sounds[k] = paths.Expand(v)
	}
	for _, argv := range [][]string{n.VoiceCommand, n.OnCallCommand, n.AudioPlayingCommand, n.NeedsCommand, n.Player} {
		if len(argv) > 0 {
			argv[0] = paths.Expand(argv[0])
		}
	}
}

// validateNudge checks [nudge]: the quiet hours and days, rising positive
// reminders and a positive remind_every, a voice command while the voice is
// on, a program in a call check, an audio check and a list command that are
// set, a
// notifier with the audio check (its notification stands in for the voice),
// something to tell you with while it is enabled, and sounds of known kinds
// with a player.
func (c *Config) validateNudge() []error {
	n := c.Nudge
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf("nudge."+format, args...)) }
	if _, err := nudge.ParseQuiet(n.QuietHours, n.QuietDays); err != nil {
		bad("quiet_hours/quiet_days: %v", err)
	}
	for i, d := range n.RemindAfter {
		switch {
		case d.Duration <= 0:
			bad("remind_after[%d] must be positive, got %s", i, d.Duration)
		case i > 0 && d.Duration <= n.RemindAfter[i-1].Duration:
			bad("remind_after must rise: %s comes after %s", d.Duration, n.RemindAfter[i-1].Duration)
		}
	}
	if n.RemindEvery.Duration < time.Minute {
		bad("remind_every must be a minute or more, got %s", n.RemindEvery.Duration)
	}
	if n.Voice && (len(n.VoiceCommand) == 0 || strings.TrimSpace(n.VoiceCommand[0]) == "") {
		bad(`voice_command must name a program while voice is on, such as ["say"]`)
	}
	if len(n.OnCallCommand) > 0 && strings.TrimSpace(n.OnCallCommand[0]) == "" {
		bad(`on_call_command must name a program, such as ["~/bin/on-call"], or be empty for none`)
	}
	if len(n.AudioPlayingCommand) > 0 && strings.TrimSpace(n.AudioPlayingCommand[0]) == "" {
		bad(`audio_playing_command must name a program, such as ["~/bin/audio-playing"], or be empty for none`)
	}
	if len(n.NeedsCommand) > 0 && strings.TrimSpace(n.NeedsCommand[0]) == "" {
		bad(`needs_command must name a program, such as ["ssh", "-o", "BatchMode=yes", "server", "magnum needs --json"], or be empty for this machine's registries`)
	}
	if len(n.AudioPlayingCommand) > 0 && n.Notifier == "" {
		bad("audio_playing_command needs a notifier: while other audio plays, a line is shown as its notification alone; " +
			"set notifier, or leave audio_playing_command empty")
	}
	if n.Enabled && !n.Voice && n.Notifier == "" {
		errs = append(errs, errors.New("nudge: voice is off and no notifier is set, so nothing would tell you: set voice = true or notifier"))
	}
	for k, v := range n.Sounds {
		if !slices.Contains(nudgeSoundKinds, k) {
			bad("sounds: %q is no kind of item; want pr, task or factory", k)
		}
		if strings.TrimSpace(v) == "" {
			bad("sounds.%s names no file", k)
		}
	}
	if len(n.Sounds) > 0 && (len(n.Player) == 0 || strings.TrimSpace(n.Player[0]) == "") {
		bad(`player must name a program while sounds are set, such as ["afplay"]`)
	}
	return errs
}
