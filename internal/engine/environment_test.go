package engine

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/store"
)

// machineEvent is a round.environment event of PR subject (owner/name#N)
// at at, listing failures (objects with cmd and error, or bare strings as
// older rows have them).
func machineEvent(id int64, at time.Time, subject string, failures ...any) store.Event {
	data, _ := json.Marshal(map[string]any{"failures": failures})
	s := "pr:" + subject
	return store.Event{ID: id, At: at, Level: "warn", Subject: &s, Kind: MachineEventKind, Message: "the judge hit failures of the review machine", Data: data}
}

func failure(cmd, err string) map[string]any { return map[string]any{"cmd": cmd, "error": err} }

// kindFailure is a failure with the judge's kind.
func kindFailure(cmd, err, kind string) map[string]any {
	return map[string]any{"cmd": cmd, "error": err, "kind": kind}
}

// The review machine's failures group by repository and command, a test
// file's path aside (`bundle exec rspec spec/a_spec.rb` is `bundle exec
// rspec`): a round counts once per group however often it lists the
// command, the group keeps its newest error and counts the rounds that said
// another, and the groups come most
// rounds first, then newest. A bare string is a failure without a command;
// other kinds and events without a PR subject are left out.
func TestMachineGroupsCountRoundsByRepositoryAndCommand(t *testing.T) {
	t0 := time.Date(2026, 10, 7, 8, 0, 0, 0, time.UTC)
	other := machineEvent(5, t0.Add(4*time.Hour), "talkable/talkable#9", failure("bundle exec rspec", "x"))
	other.Kind = "round.local_paths"
	noSubject := machineEvent(6, t0.Add(5*time.Hour), "talkable/talkable#9", failure("bundle exec rspec", "x"))
	noSubject.Subject = nil
	evs := []store.Event{
		machineEvent(1, t0, "talkable/talkable#1",
			failure("bundle exec rspec spec/models/a_spec.rb", "no test database"),
			failure("bundle exec rspec  spec/models/b_spec.rb:12", "no test database (b)")),
		machineEvent(2, t0.Add(time.Hour), "talkable/talkable#2", "Deadlock found when trying to get lock"),
		machineEvent(3, t0.Add(2*time.Hour), "talkable/talkable#3", failure("bundle exec rspec", "no test database for the worktree")),
		machineEvent(4, t0.Add(3*time.Hour), "example/app#7", failure("RAILS_ENV=test bin/rails db:seed", "seed failed")),
		other, noSubject,
	}
	got := MachineGroups(evs)
	want := []MachineGroup{
		{Repo: "talkable/talkable", Cmd: "bundle exec rspec", Error: "no test database for the worktree", Rounds: 2, Others: 1, First: t0, Last: t0.Add(2 * time.Hour)},
		{Repo: "example/app", Cmd: "RAILS_ENV=test bin/rails db:seed", Error: "seed failed", Rounds: 1, First: t0.Add(3 * time.Hour), Last: t0.Add(3 * time.Hour)},
		{Repo: "talkable/talkable", Error: "Deadlock found when trying to get lock", Rounds: 1, First: t0.Add(time.Hour), Last: t0.Add(time.Hour)},
	}
	if len(got) != len(want) {
		t.Fatalf("groups = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("group %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// A group shows its newest error alone, so it also counts the rounds whose
// error differs from that one, digits aside (another review's id is the same
// error): on 2026-12-10 "3 rounds of talkable: `magnum post-review`: read
// review … back (HTTP 404)" read as three 404s, while two of the three were
// a failed POST.
func TestMachineGroupsCountTheRoundsWithAnotherError(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC)
	evs := []store.Event{
		machineEvent(1, t0, "talkable/talkable#12371", failure("magnum post-review", "post the review: unexpected end of JSON input")),
		machineEvent(2, t0.Add(5*time.Minute), "talkable/talkable#12363", failure("magnum post-review", "The review POST exited 1")),
		machineEvent(3, t0.Add(10*time.Minute), "talkable/talkable#12363", failure("magnum post-review", "read review 6284751689 back: HTTP 404")),
		machineEvent(4, t0.Add(15*time.Minute), "talkable/talkable#12364", failure("magnum post-review", "read review 6284751702 back: HTTP 404")),
	}
	got := MachineGroups(evs)
	if len(got) != 1 || got[0].Rounds != 4 || got[0].Others != 2 || got[0].Error != "read review 6284751702 back: HTTP 404" {
		t.Fatalf("groups = %+v, want 4 rounds, 2 of them with another error", got)
	}
	if !strings.Contains(machineToast("k", got[0], t0.Add(time.Hour)).Body, "(2 with another error)") {
		t.Errorf("toast = %q", machineToast("k", got[0], t0.Add(time.Hour)).Body)
	}
}

// A command that fails on the review machine in MachineToastRounds rounds
// of one repository within MachineWindow toasts once: not at two rounds,
// and neither on the next tick nor at the fourth round. The toast names the
// command and the repository, and the agent's text reaches it on one line
// without control characters.
func TestAMachineFailureToastsOnceAtThreeRounds(t *testing.T) {
	h := newHarness(t)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	ctx := context.Background()
	round := func(n int) {
		t.Helper()
		ev := machineEvent(0, time.Time{}, "talkable/talkable#"+strconv.Itoa(n),
			failure("bin/rails db:seed", "Table 'app_test.snapshots' doesn't exist\x1b[31m\r\nnext"))
		if _, err := h.st.AppendEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	machine := func() []string { return toastsWith(h, "review machine") }
	round(1)
	h.advance(10 * time.Minute)
	round(2)
	h.tick()
	h.flush()
	if got := machine(); len(got) != 0 {
		t.Fatalf("toasted at two rounds: %q", got)
	}
	h.advance(10 * time.Minute)
	round(3)
	h.tick()
	h.flush()
	got := machine()
	if len(got) != 1 {
		t.Fatalf("machine toasts = %q, want one", got)
	}
	since := h.clock.Now().Add(-24 * time.Minute).Local().Format("15:04") // the first round's
	for _, want := range []string{"magnum: `bin/rails db:seed` fails on the review machine (talkable) | ",
		"3 rounds of talkable/talkable since " + since + ": Table 'app_test.snapshots' doesn't exist [31m next;",
		"`magnum status` lists the machine's failures."} {
		if !strings.Contains(got[0], want) {
			t.Errorf("toast lacks %q: %q", want, got[0])
		}
	}
	for _, r := range got[0] {
		if unicode.IsControl(r) {
			t.Fatalf("the toast carries the control character %U: %q", r, got[0])
		}
	}
	h.tick()
	h.flush()
	round(4)
	h.tick()
	h.flush()
	if got := machine(); len(got) != 1 {
		t.Fatalf("toasted again: %q", got)
	}
	// A restarted daemon has no memory of the toast: the registry's dedupe
	// keeps the group quiet within the window.
	h.e = New(h.d)
	h.startup()
	h.tick()
	h.flush()
	if got := machine(); len(got) != 1 {
		t.Fatalf("the restart toasted again: %q", got)
	}
}

// The kind is part of a group's key: on 2026-12-24 two rounds of one test
// command failed on two unrelated causes, a file of the slot's setup and a
// browser that did not answer, and read as one line. Failures without a
// kind, and with one magnum does not know, group by the command alone.
func TestMachineGroupsSplitByKind(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	evs := []store.Event{
		machineEvent(1, t0, "example/app#1", kindFailure("bin/rspec spec/a_spec.rb", "expected the placeholder", "setup"),
			kindFailure("bin/rspec spec/b_spec.rb", "Ferrum::TimeoutError", "load")),
		machineEvent(2, t0.Add(time.Hour), "example/app#2", kindFailure("bin/rspec spec/c_spec.rb", "expected the placeholder", "setup")),
		machineEvent(3, t0.Add(2*time.Hour), "example/app#3", failure("bin/rspec spec/d_spec.rb", "no table")),
		machineEvent(4, t0.Add(3*time.Hour), "example/app#4", kindFailure("bin/rspec", "no table", "network")),
		machineEvent(5, t0.Add(4*time.Hour), "example/app#5", failure("bin/rspec", "no table")),
	}
	want := []MachineGroup{
		{Repo: "example/app", Cmd: "bin/rspec", Error: "no table", Rounds: 3, First: t0.Add(2 * time.Hour), Last: t0.Add(4 * time.Hour)},
		{Repo: "example/app", Cmd: "bin/rspec", Kind: "setup", Error: "expected the placeholder", Rounds: 2, First: t0, Last: t0.Add(time.Hour)},
		{Repo: "example/app", Cmd: "bin/rspec", Kind: "load", Error: "Ferrum::TimeoutError", Rounds: 1, First: t0, Last: t0},
	}
	if got := MachineGroups(evs); !slices.Equal(got, want) {
		t.Fatalf("groups = %+v, want %+v", got, want)
	}
}

// An expired login waits on the operator, so it toasts at its first round,
// once; the other kinds wait for MachineToastRounds.
func TestMachineToastForALoginAtTheFirstRound(t *testing.T) {
	h := newHarness(t)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	round := func(n int) {
		t.Helper()
		ev := machineEvent(0, time.Time{}, "talkable/talkable#"+strconv.Itoa(n),
			kindFailure("aws sts get-caller-identity", "ExpiredToken: the default profile", "login"),
			kindFailure("node", "Chromium is not installed", "setup"), kindFailure("bin/rspec", "Timeout", "load"))
		if _, err := h.st.AppendEvent(h.ctx, ev); err != nil {
			t.Fatal(err)
		}
		h.tick()
		h.flush()
	}
	for n := 1; n < MachineToastRounds; n++ {
		round(n)
		got := toastsWith(h, "lists the machine's failures")
		if len(got) != 1 {
			t.Fatalf("toasts after round %d = %q, want the login's alone, once", n, got)
		}
		for _, want := range []string{"magnum: `aws sts get-caller-identity` needs your login (talkable) | ",
			"1 round of talkable/talkable since ", ": ExpiredToken: the default profile;"} {
			if !strings.Contains(got[0], want) {
				t.Errorf("toast lacks %q: %q", want, got[0])
			}
		}
	}
}

// One expired login fails every command that needs it: on 2026-12-14 five
// commands in 46 minutes. It is one thing to renew, so a repository's logins
// toast once, while its groups stay one per command.
func TestAnExpiredLoginToastsOnceWhateverCommandsItFails(t *testing.T) {
	h := newHarness(t)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	for n, cmds := range [][]string{{"aws sts get-caller-identity", "aws eks list-clusters"}, {"kubectl get pods"}} {
		var fs []any
		for _, cmd := range cmds {
			fs = append(fs, kindFailure(cmd, "ExpiredToken", "login"))
		}
		if _, err := h.st.AppendEvent(h.ctx, machineEvent(0, time.Time{}, "talkable/talkable#"+strconv.Itoa(n+1), fs...)); err != nil {
			t.Fatal(err)
		}
		h.tick()
		h.flush()
	}
	if got := toastsWith(h, "needs your login"); len(got) != 1 {
		t.Fatalf("toasts = %q, want one for the login", got)
	}
	evs, err := h.st.EventsOfKindsSince(h.ctx, time.Time{}, MachineEventKind)
	if err != nil {
		t.Fatal(err)
	}
	if got := MachineGroups(evs); len(got) != 3 {
		t.Fatalf("groups = %+v, want one per command", got)
	}
}
