package config

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/paths"
)

// [nudge] is off by default, speaks through say with no notifier, no
// on_call_command, no audio_playing_command and no needs_command (the
// list is this machine's registries), keeps quiet from 22:00 to
// 08:00 and reminds 15, 30 and 60 minutes in, then hourly; a user's keys
// override it, ~ expanding in its paths and in the first word of its
// commands.
func TestNudgeIsOffByDefaultAndTheUserConfigOverridesIt(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+"\n[nudge]\nenabled = true\nnotifier = \"~/bin/terminal-notifier\"\n"+
		"voice_command = [\"~/bin/my-voice\", \"--fast\"]\non_call_command = [\"~/bin/on-call\", \"~/x\"]\n"+
		"audio_playing_command = [\"~/bin/audio-playing\", \"--ignore\", \"~/y\"]\n"+
		"needs_command = [\"~/bin/server-magnum\", \"needs\", \"--json\"]\n"+
		"quiet_days = [\"sat\", \"sun\"]\nnames = { \"example/helm-charts\" = \"helm\" }\n")
	if err != nil {
		t.Fatal(err)
	}
	d := Defaults().Nudge
	if d.Enabled || !d.Voice || !slices.Equal(d.VoiceCommand, []string{"say"}) || d.Notifier != "" || len(d.OnCallCommand) != 0 ||
		len(d.AudioPlayingCommand) != 0 || len(d.NeedsCommand) != 0 || d.QuietHours != "22:00-08:00" || d.RemindEvery.Duration != time.Hour || len(d.RemindAfter) != 3 {
		t.Errorf("the defaults: %+v", d)
	}
	n := cfg.Nudge
	if !n.Enabled || n.Notifier != paths.Expand("~/bin/terminal-notifier") || !strings.HasPrefix(n.Notifier, "/") ||
		n.VoiceCommand[0] != paths.Expand("~/bin/my-voice") || n.VoiceCommand[1] != "--fast" || n.QuietHours != "22:00-08:00" {
		t.Errorf("the user's [nudge]: %+v", n)
	}
	if !slices.Equal(n.OnCallCommand, []string{paths.Expand("~/bin/on-call"), "~/x"}) {
		t.Errorf("on_call_command = %q, want ~ expanded in its first word alone", n.OnCallCommand)
	}
	if !slices.Equal(n.AudioPlayingCommand, []string{paths.Expand("~/bin/audio-playing"), "--ignore", "~/y"}) {
		t.Errorf("audio_playing_command = %q, want ~ expanded in its first word alone", n.AudioPlayingCommand)
	}
	if !slices.Equal(n.NeedsCommand, []string{paths.Expand("~/bin/server-magnum"), "needs", "--json"}) {
		t.Errorf("needs_command = %q, want ~ expanded in its first word alone", n.NeedsCommand)
	}
	s := n.Settings()
	if !s.Quiet.Days[time.Saturday] || s.Names["example/helm-charts"] != "helm" || s.RemindAfter[2] != time.Hour {
		t.Errorf("the planner's settings: %+v", s)
	}
}

// Validate refuses quiet hours or days it cannot read, reminders that do
// not rise, a voice with no command, an on_call_command or an
// audio_playing_command or a needs_command that names no program, an audio_playing_command with
// no notifier (a line is shown as its notification alone while other audio
// plays), an enabled nudge with nothing to tell you with, and sounds of no
// kind or with no player.
func TestNudgeValidateRefusesWhatItCannotRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Nudge)
		want string
	}{
		{"quiet hours", func(n *Nudge) { n.QuietHours = "22-08" }, "quiet_hours"},
		{"quiet day", func(n *Nudge) { n.QuietDays = []string{"someday"} }, "quiet day"},
		{"falling reminders", func(n *Nudge) { n.RemindAfter = []Duration{{time.Hour}, {30 * time.Minute}} }, "must rise"},
		{"zero reminder", func(n *Nudge) { n.RemindAfter = []Duration{{0}} }, "must be positive"},
		{"remind_every", func(n *Nudge) { n.RemindEvery = Duration{time.Second} }, "remind_every"},
		{"no voice command", func(n *Nudge) { n.VoiceCommand = nil }, "voice_command"},
		{"on_call_command with no program", func(n *Nudge) { n.OnCallCommand = []string{" ", "--mic"} }, "on_call_command"},
		{"audio_playing_command with no program", func(n *Nudge) {
			n.AudioPlayingCommand, n.Notifier = []string{"", "--ignore"}, "/opt/bin/terminal-notifier"
		}, "audio_playing_command must name a program"},
		{"audio_playing_command with no notifier", func(n *Nudge) { n.AudioPlayingCommand = []string{"/opt/bin/audio-playing"} }, "needs a notifier"},
		{"needs_command with no program", func(n *Nudge) { n.NeedsCommand = []string{"", "needs", "--json"} }, "needs_command must name a program"},
		{"nothing to tell", func(n *Nudge) { n.Enabled, n.Voice = true, false }, "nothing would tell you"},
		{"sound kind", func(n *Nudge) { n.Sounds = map[string]string{"bell": "/x.aiff"} }, "no kind"},
		{"no player", func(n *Nudge) { n.Sounds, n.Player = map[string]string{"pr": "/x.aiff"}, nil }, "player"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Defaults()
			tc.edit(&cfg.Nudge)
			errs := cfg.validateNudge()
			if len(errs) == 0 || !strings.Contains(errs[0].Error(), tc.want) {
				t.Errorf("validateNudge = %v, want an error naming %q", errs, tc.want)
			}
		})
	}
	if errs := Defaults().validateNudge(); len(errs) > 0 {
		t.Errorf("the defaults are refused: %v", errs)
	}
}
