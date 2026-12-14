package cli

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
)

// testAudio is [nudge] audio_playing_command's program in the audio tests.
const testAudio = "/opt/bin/audio-playing"

// newAudioHarness is the nudge harness with [nudge] audio_playing_command
// set to testAudio --ignore Zoom, whose answers rules give (matched first).
func newAudioHarness(t *testing.T, rules ...execx.Rule) *nudgeHarness {
	t.Helper()
	h := newNudgeHarness(t, rules...)
	cfg := *h.ctx.preset
	cfg.Nudge.AudioPlayingCommand = []string{testAudio, "--ignore", "Zoom"}
	h.ctx.preset = &cfg
	return h
}

// exitRule answers prefix with the exit status *code holds at the call.
func exitRule(prefix string, code *int) execx.Rule {
	return execx.Rule{Prefix: []string{prefix}, Fn: func(execx.Cmd) (execx.Result, error) {
		if *code != 0 {
			return execx.Result{Code: *code}, &execx.ExitError{Code: *code}
		}
		return execx.Result{}, nil
	}}
}

// The runner asks audio_playing_command only on a pass that would say a
// line, and only when on_call_command finds no call: a call already holds
// the voice. The command runs with the call check's timeout of 5 s.
func TestTheAudioCheckRunsOnlyWhenNoCallIsOnAndAPassWouldSayALine(t *testing.T) {
	call, audio := 0, 0
	h := newAudioHarness(t, exitRule(testOnCall, &call), exitRule(testAudio, &audio))
	cfg := *h.ctx.preset
	cfg.Nudge.OnCallCommand = []string{testOnCall}
	h.ctx.preset = &cfg
	n := h.loop(t)
	n.pass(t.Context())
	if calls := h.fake.CallsWithPrefix(testAudio); len(calls) != 0 || len(h.fake.CallsWithPrefix(testOnCall)) != 0 {
		t.Fatalf("a pass with nothing to say ran the checks: %v", calls)
	}
	h.now = h.now.Add(30 * time.Second)
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	n.pass(t.Context())
	if calls := h.fake.CallsWithPrefix(testAudio); len(calls) != 0 || len(h.fake.CallsWithPrefix(testOnCall)) != 1 {
		t.Fatalf("on a call: the audio check ran %v, the call check %d times; want the call check alone", calls,
			len(h.fake.CallsWithPrefix(testOnCall)))
	}
	if rec, _, _ := readNudgeRecord(h.ctx.Layout); !rec.OnCall || rec.Playing {
		t.Errorf("the record of a pass on a call: %+v, want on_call and not playing", rec)
	}
	h.now, call = h.now.Add(30*time.Second), 1
	n.pass(t.Context())
	calls := h.fake.CallsWithPrefix(testAudio)
	if len(calls) != 1 || !slices.Equal(calls[0].Args, []string{"--ignore", "Zoom"}) || calls[0].Timeout != 5*time.Second {
		t.Fatalf("the audio check after the call: %+v, want one run of %s --ignore Zoom with a 5s timeout", calls, testAudio)
	}
	if rec, _, _ := readNudgeRecord(h.ctx.Layout); rec.OnCall || !rec.Playing {
		t.Errorf("the record of a pass while audio plays: %+v, want playing and no call", rec)
	}
	h.now = h.now.Add(30 * time.Second)
	n.pass(t.Context())
	if got := len(h.fake.CallsWithPrefix(testAudio)); got != 1 {
		t.Errorf("the audio check ran %d times, want once: the pass after the line has nothing to say", got)
	}
}

// While other audio plays a line is shown as its notification alone: no
// voice, no `[nudge] sounds` player, no chime. It counts as said, so the
// passes after the audio stops say nothing new, and the reminder comes at
// its step, aloud, with the item's sound (and the next opener: the line
// shown took its turn).
func TestOtherAudioShowsTheLineAsANotificationAlone(t *testing.T) {
	audio := 0
	h := newAudioHarness(t, exitRule(testAudio, &audio), daemonRuleOK([]string{"afplay"}, ""))
	cfg := *h.ctx.preset
	cfg.Nudge.Sounds, cfg.Nudge.Player = map[string]string{"pr": "/opt/sounds/pr.aiff"}, []string{"afplay"}
	h.ctx.preset = &cfg
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	n := h.loop(t)
	n.pass(t.Context())
	notes := h.fake.CallsWithPrefix(testNotifier)
	if played := h.fake.CallsWithPrefix("afplay"); len(played) != 0 || len(h.said()) != 0 || len(notes) != 1 ||
		slices.Contains(notes[0].Args, "-sound") {
		t.Fatalf("while audio plays: played %v, said %q, posted %v; want no sound, no word, one note with no chime", played, h.said(), notes)
	}
	if log := h.log.String(); !strings.Contains(log, "held=\"audio playing\"") {
		t.Errorf("the log does not name the hold:\n%s", log)
	}
	audio = 1
	for range 29 { // to 14m30s
		h.now = h.now.Add(30 * time.Second)
		n.pass(t.Context())
	}
	if got := h.said(); len(got) != 0 || len(h.fake.CallsWithPrefix(testNotifier)) != 1 {
		t.Fatalf("after the audio stopped: said %q, posted %d in all; want nothing caught up", got, len(h.fake.CallsWithPrefix(testNotifier)))
	}
	h.now = h.now.Add(30 * time.Second)
	n.pass(t.Context())
	want := []string{"Hey there. talkable twelve three sixty-three Upgrade Alpine: your call, for 15 minutes."}
	if got, played := h.said(), h.fake.CallsWithPrefix("afplay"); !slices.Equal(got, want) || len(played) != 1 {
		t.Errorf("the reminder: said %q, played %v; want %q after the item's sound", got, played, want)
	}
}

// With the voice off there is no voice to hold, so the runner never asks
// audio_playing_command: the notifications go out as always, the first
// with its chime.
func TestTheAudioCheckIsNotAskedWhileTheVoiceIsOff(t *testing.T) {
	h := newAudioHarness(t, daemonRuleOK([]string{testAudio}, ""))
	cfg := *h.ctx.preset
	cfg.Nudge.Voice = false
	h.ctx.preset = &cfg
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	h.loop(t).pass(t.Context())
	notes := h.fake.CallsWithPrefix(testNotifier)
	if calls := h.fake.CallsWithPrefix(testAudio); len(calls) != 0 || len(notes) != 1 || !slices.Contains(notes[0].Args, "-sound") {
		t.Errorf("voice off: asked the audio check %d times, posted %v; want no check and the note with its chime", len(calls), notes)
	}
}

// audio_playing_command's exit 0 is other audio and 1 none; any other exit,
// a command that does not start or that does not end within 5 s counts as
// none, and the log says how it failed once an hour, never its command line.
func TestTheAudioChecksExitsMapToAudioOrNone(t *testing.T) {
	timeout := &execx.RunError{Cmd: execx.Cmd{Name: testAudio}, Err: context.DeadlineExceeded}
	missing := &execx.RunError{Cmd: execx.Cmd{Name: testAudio}, Err: exec.ErrNotFound}
	for _, tc := range []struct {
		name    string
		rule    execx.Rule
		playing bool
		log     string
	}{
		{"exit 0", daemonRuleOK([]string{testAudio}, ""), true, ""},
		{"exit 1", daemonRuleExit([]string{testAudio}, 1, ""), false, ""},
		{"exit 2", daemonRuleExit([]string{testAudio}, 2, "no CoreAudio"), false, "it exited with status 2"},
		{"timeout", execx.Rule{Prefix: []string{testAudio}, Result: execx.Result{Code: -1}, Err: timeout}, false, "it did not end within 5s"},
		{"not started", execx.Rule{Prefix: []string{testAudio}, Result: execx.Result{Code: -1}, Err: missing}, false, "it did not start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAudioHarness(t, tc.rule)
			h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
			n := h.loop(t)
			n.pass(t.Context())
			said, notes := h.said(), h.fake.CallsWithPrefix(testNotifier)
			if (len(said) == 0) != tc.playing || len(notes) != 1 {
				t.Errorf("said %q and posted %d; want audio playing %v and one notification", said, len(notes), tc.playing)
			}
			log := h.log.String()
			switch {
			case tc.log == "" && strings.Contains(log, "audio_playing_command"):
				t.Errorf("an answer was logged as a failure:\n%s", log)
			case tc.log != "" && (!strings.Contains(log, "audio_playing_command failed") || !strings.Contains(log, tc.log)):
				t.Errorf("the log does not say %q:\n%s", tc.log, log)
			case strings.Contains(log, "Zoom") || strings.Contains(log, "no CoreAudio"):
				t.Errorf("the log names the command line or its output:\n%s", log)
			}
			h.now = h.now.Add(30 * time.Second)
			h.items = append(h.items, talkable(346, "", h.now))
			n.pass(t.Context())
			if got := strings.Count(h.log.String(), "audio_playing_command failed"); tc.log != "" && got != 1 {
				t.Errorf("the failure was logged %d times, want once an hour", got)
			}
		})
	}
}

// `magnum nudge status` says whether other audio plays now, from the
// command, and that a pass now would show its line as notifications alone;
// the last pass says it said nothing aloud. While a call is on it does not ask:
// the call holds the voice already.
func TestNudgeStatusSaysWhetherOtherAudioPlays(t *testing.T) {
	call, audio := 1, 0
	h := newAudioHarness(t, exitRule(testOnCall, &call), exitRule(testAudio, &audio),
		daemonRuleExit([]string{"launchctl", "print"}, 113, "Could not find service"))
	h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
	h.loop(t).pass(t.Context())
	if c := h.run("nudge", "status"); c != 0 {
		t.Fatalf("status: %d: %s", c, h.stderr)
	}
	out := h.stdout.String()
	for _, want := range []string{
		"a notification alone while audio_playing_command finds other audio",
		"(audio playing: nothing said aloud)",
		"audio playing now: yes: a line is shown as its notifications alone, with no sound, and is not said later",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status while audio plays lacks %q:\n%s", want, out)
		}
	}
	h.stdout.Reset()
	h.now = h.now.Add(15 * time.Minute)
	if c := h.run("nudge", "status"); c != 0 {
		t.Fatalf("status: %d: %s", c, h.stderr)
	}
	if out := h.stdout.String(); !strings.Contains(out, "next: nothing aloud while audio playing; 1 notification(s)") {
		t.Errorf("status of a reminder due while audio plays:\n%s", out)
	}
	h.stdout.Reset()
	audio = 1
	if c := h.run("nudge", "status"); c != 0 {
		t.Fatalf("status: %d: %s", c, h.stderr)
	}
	if out := h.stdout.String(); !strings.Contains(out, "audio playing now: no (a line is shown as its notifications alone while "+
		"audio_playing_command finds other audio)") || !strings.Contains(out, `next: "Hey there. talkable twelve three sixty-three`) {
		t.Errorf("status with no audio:\n%s", out)
	}
	h.stdout.Reset()
	cfg := *h.ctx.preset
	cfg.Nudge.OnCallCommand = []string{testOnCall}
	h.ctx.preset = &cfg
	call, audio = 0, 0
	asked := len(h.fake.CallsWithPrefix(testAudio))
	if c := h.run("nudge", "status"); c != 0 {
		t.Fatalf("status: %d: %s", c, h.stderr)
	}
	if out := h.stdout.String(); !strings.Contains(out, "audio playing now: not asked (a call is on, which holds the voice already)") ||
		!strings.Contains(out, "next: nothing aloud while on a call; 1 notification(s)") || len(h.fake.CallsWithPrefix(testAudio)) != asked {
		t.Errorf("status on a call:\n%s", out)
	}
}

// Doctor checks audio_playing_command's program in a check of its own, as
// it checks on_call_command's, while it is set and the voice is on: a path
// that is no executable file warns, and so does a bare name on no
// directory of doctor's own PATH, since every pass would then count as no
// audio.
func TestDoctorChecksTheAudioCommandsProgram(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	const notifier = "/opt/bin/terminal-notifier"
	check := func(argv []string, voice bool, executable ...string) (audio doctorCheck, ok bool) {
		t.Helper()
		n := config.DefaultNudge()
		n.Enabled, n.Voice, n.Notifier, n.AudioPlayingCommand = true, voice, notifier, argv
		d := doctorDeps{Config: &config.Config{Nudge: n}, Layout: l,
			Executable: func(p string) bool { return slices.Contains(executable, p) },
			Getenv: func(k string) string {
				if k == "PATH" {
					return "/usr/bin:/opt/tools"
				}
				return ""
			}}
		for _, c := range doctorNudge(t.Context(), d) {
			switch c.Name {
			case "nudge":
				if c.Status != doctorPass {
					t.Errorf("the nudge check: %+v", c)
				}
			case "nudge audio":
				audio, ok = c, true
			case "nudge needs": // its own test
			default:
				t.Fatalf("a check of another name: %+v", c)
			}
		}
		return audio, ok
	}
	if c, ok := check([]string{testAudio}, true, notifier, testAudio); !ok || c.Status != doctorPass || !strings.Contains(c.Detail, testAudio) {
		t.Errorf("an executable path: %+v %v", c, ok)
	}
	if c, ok := check([]string{testAudio}, true, notifier); !ok || c.Status != doctorWarn || !strings.Contains(c.Detail, "no audio") ||
		!strings.Contains(c.Fix, "audio_playing_command") {
		t.Errorf("a path that is no executable file: %+v %v", c, ok)
	}
	if c, ok := check([]string{"audio-playing"}, true, notifier, "/opt/tools/audio-playing"); !ok || c.Status != doctorPass ||
		!strings.Contains(c.Detail, "/opt/tools/audio-playing") {
		t.Errorf("a bare name on PATH: %+v %v", c, ok)
	}
	if c, ok := check([]string{"audio-playing"}, true, notifier); !ok || c.Status != doctorWarn || !strings.Contains(c.Detail, "doctor's own PATH") {
		t.Errorf("a bare name on no directory of PATH: %+v %v", c, ok)
	}
	if c, ok := check([]string{testAudio}, false, notifier); ok {
		t.Errorf("voice off: %+v; want no audio check", c)
	}
}

// A line shown while other audio plays that macOS does not let
// terminal-notifier post (it exits 3) told nothing: the first pass after
// the audio stops says the wait as new; a notifier allowed meanwhile posts
// it at the next pass while the audio still plays, which tells it, and the
// audio's end says nothing.
func TestARefusedNotificationWhileAudioPlaysIsToldLater(t *testing.T) {
	for _, tc := range []struct {
		name string
		// at the second pass: other audio plays, the notifier posts
		playing, posts bool
		said           int
	}{
		{"the audio stops", false, false, 1},
		{"the notifier is allowed", true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			audio, notifier := 0, 3
			h := newAudioHarness(t, exitRule(testAudio, &audio), exitRule(testNotifier, &notifier))
			h.items = []needyou.Item{talkable(12363, "Upgrade Alpine", h.now)}
			n := h.loop(t)
			n.pass(t.Context())
			if got := h.said(); len(got) != 0 || len(h.fake.CallsWithPrefix(testNotifier)) != 1 {
				t.Fatalf("the refused pass: said %q, tried %d notes", got, len(h.fake.CallsWithPrefix(testNotifier)))
			}
			if rec, _, _ := readNudgeRecord(h.ctx.Layout); rec.NotifierDenied.IsZero() || rec.State.Items[h.items[0].Key].Times != 0 {
				t.Fatalf("the record after the refusal: %+v, want the refusal and the wait not told", rec)
			}
			h.now = h.now.Add(30 * time.Second)
			if !tc.playing {
				audio = 1
			}
			if tc.posts {
				notifier = 0
			}
			n.pass(t.Context())
			said := h.said()
			if len(said) != tc.said || tc.said == 1 && !strings.HasSuffix(said[0], "talkable twelve three sixty-three Upgrade Alpine: your call.") ||
				len(h.fake.CallsWithPrefix(testNotifier)) != 2 {
				t.Fatalf("the second pass: said %q, tried %d notes in all; want %d line(s) and its note tried again", said, len(h.fake.CallsWithPrefix(testNotifier)), tc.said)
			}
			audio = 1
			for range 28 { // to 14m30s
				h.now = h.now.Add(30 * time.Second)
				n.pass(t.Context())
			}
			if got := h.said(); len(got) != tc.said || len(h.fake.CallsWithPrefix(testNotifier)) != 2 {
				t.Errorf("after: said %q, tried %d notes in all; want nothing more before the reminder", got, len(h.fake.CallsWithPrefix(testNotifier)))
			}
		})
	}
}
