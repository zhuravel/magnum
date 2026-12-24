package runaway

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zhuravel/magnum/internal/scratch"
)

// A working directory belongs to a pane's folder when it is in the folder,
// or in the checkout that, with a role the config knows, gives the folder's
// id.
func TestAWorkingDirectoryIsInThePanesFolderOrItsCheckout(t *testing.T) {
	const checkout = "/Volumes/Work/slots/review1"
	folder := "/Volumes/Work/.ms/r/" + scratch.ID(checkout, "codex-review")
	g := &Guard{roles: []string{"claude-judge", "codex-review"}}
	at := g.inPane(folder)
	for cwd, want := range map[string]bool{
		folder:                          true,
		folder + "/tmp/x":               true,
		folder + "x":                    false,
		"/Volumes/Work/.ms/r":           false,
		checkout:                        true,
		checkout + "/spec/models":       true,
		checkout + "0":                  false,
		"/Volumes/Work/slots":           false,
		"/Volumes/Work/slots/review2/x": false,
		"/":                             false,
		"":                              false,
		"slots/review1":                 false,
	} {
		for range 2 { // the second answer is the kept one
			if got := at(cwd); got != want {
				t.Errorf("%q: %v, want %v", cwd, got, want)
			}
		}
	}
	g.roles = []string{"claude-judge"}
	if g.inPane(folder)(checkout) {
		t.Error("a role the config does not know was taken")
	}
	if g.inPane("")(checkout) || g.inPane(noFolder)("-/x") {
		t.Error("no folder holds a directory")
	}
}

// A working directory on a volume that hangs: the proof is given up in time,
// nothing is signalled, and no other proof starts until the read returned.
func TestAReadThatHangsEndsTheProofInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		c := make(chan struct{})
		w.hangs[testPGID+7] = c
		g, _ := w.guard()
		at := time.Now()
		looks(t, g, 2)
		if d := time.Since(at); d != proofTimeout {
			t.Fatalf("the sample took %s, want %s", d, proofTimeout)
		}
		synctest.Wait()
		w.add(6000, 500, "node", folderA) // another one, all of it readable
		looks(t, g, 4)
		w.wantSent()
		if d := time.Since(at); d != proofTimeout {
			t.Fatalf("a proof began beside the one that is stuck (%s)", d)
		}
		if rs := records(t, g); len(rs) != 1 || rs[0].Why != errSlow.Error() {
			t.Fatalf("records %+v, want one: %v", rs, errSlow)
		}
		delete(w.hangs, testPGID+7)
		close(c)
		if synctest.Wait(); w.reads != 7 {
			t.Fatalf("%d environments were read, want none after the 7th, which hung", w.reads)
		}
		looks(t, g, 2)
		w.wantSent(stopSent, killSent, "STOP -6000", "KILL -6000")
	})
}

// The same while the group is frozen thaws it, in time or as soon as the
// daemon stops.
func TestAReadThatHangsWhileTheGroupIsFrozenThawsIt(t *testing.T) {
	for name, tc := range map[string]struct {
		stopAfter, within time.Duration
		want              error
	}{
		"in time":          {time.Hour, proofTimeout, errSlow},
		"at a daemon stop": {time.Second, time.Second, errEnding},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.add(testPGID, 500, "node", folderA)
				c := make(chan struct{})
				w.onStop = func() { w.hangs[testPGID+7] = c }
				g, _ := w.guard()
				ctx, cancel := context.WithTimeout(t.Context(), tc.stopAfter)
				defer cancel()
				at := time.Now()
				g.look(ctx)
				g.look(ctx)
				if d := time.Since(at); d > tc.within+freezeTries*freezePoll {
					t.Fatalf("frozen for %s, want about %s", d, tc.within)
				}
				w.wantSent(stopSent, contSent)
				if rs := records(t, g); len(rs) != 1 || rs[0].Why != tc.want.Error() || rs[0].Tries != 1 {
					t.Fatalf("records %+v, want one: %v", rs, tc.want)
				}
				close(c)
				synctest.Wait()
			})
		})
	}
}

// A daemon stop while the STOP is still being repeated thaws the group at
// once.
func TestADaemonStopDuringTheFreezeThaws(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		w.restless = testPGID + 1
		ctx, cancel := context.WithCancel(t.Context())
		w.onStop = cancel
		g, _ := w.guard()
		g.look(ctx)
		g.look(ctx)
		w.wantSent(stopSent, contSent)
	})
}

// After the first KILL the group's id may be another group's: a process that
// the proof does not cover ends the kills, and is left alone.
func TestAGroupIDUsedAgainAfterTheKillGetsNoSecondOne(t *testing.T) {
	stranger := Proc{PID: 9999, PPID: 1, PGID: testPGID, UID: testUID, Start: 9000, Name: "vim"}
	for name, tc := range map[string]struct {
		immortal []int
		p        Proc
	}{
		"all ended":           {nil, stranger},
		"one of them is left": {[]int{testPGID + 7}, stranger},
		"a pid used again":    {nil, Proc{PID: testPGID + 7, PPID: 1, PGID: testPGID, UID: testUID, Start: 9000, Name: "vim"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.add(testPGID, 500, "node", folderA)
				for _, pid := range tc.immortal {
					w.immortal[pid] = true
				}
				w.onKill = func() { w.procs = append(w.procs, tc.p) }
				g, _ := w.guard()
				looks(t, g, 2)
				w.wantSent(stopSent, killSent)
				if !slices.Contains(w.procs, tc.p) {
					t.Fatal("the other group's process is gone")
				}
				rs := records(t, g)
				if len(rs) != 1 || rs[0].Kind != KindStopped || rs[0].Left != len(tc.immortal) || rs[0].Killed != 500-len(tc.immortal) || !strings.Contains(rs[0].Why, "1 process that no proof covers") {
					t.Fatalf("records %+v", rs)
				}
			})
		})
	}
}

// Every KILL goes through the signaler and its refusals, the later ones too.
func TestALaterKillIsRefusedLikeTheFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		w.immortal[testPGID+7] = true
		g, _ := w.guard()
		w.onKill = func() { g.sig.members = func(int) ([]Proc, error) { return nil, errDenied } }
		looks(t, g, 2)
		w.wantSent(stopSent, killSent)
	})
}

// A freeze that ends without a kill is tried again after a minute, once more
// after five, and then never for that group; one warning and one record.
func TestAFailedFreezeIsTriedThreeTimesInAll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		const odd = testPGID + 9
		g, log := w.guard()
		var at []time.Duration
		start := time.Now()
		var turn func()
		turn = func() { // proven while it runs, not while it is frozen
			at = append(at, time.Since(start).Round(Every))
			w.envs[odd] = Env{}
			w.onStop = turn
		}
		w.onStop = turn
		for range 1000 {
			w.envs[odd] = Env{Folder: folderA}
			looks(t, g, 1)
			time.Sleep(Every)
		}
		if len(at) != 3 || at[1]-at[0] < time.Minute || at[1]-at[0] > time.Minute+3*Every || at[2]-at[1] < 5*time.Minute || at[2]-at[1] > 5*time.Minute+3*Every {
			t.Fatalf("frozen at %v, want three times, after 1 and 5 minutes", at)
		}
		w.wantSent(stopSent, contSent, stopSent, contSent, stopSent, contSent)
		if rs := records(t, g); len(rs) != 1 || rs[0].Tries != 3 || rs[0].Kind != KindKept {
			t.Fatalf("records %+v, want one of the third try", rs)
		}
		if n := strings.Count(log.String(), "level=WARN"); n != 1 {
			t.Fatalf("%d warnings, want 1:\n%s", n, log)
		}
		// Another group that gets the id later starts anew.
		w.procs = nil
		looks(t, g, 1)
		w.onStop = nil
		w.add(testPGID, 500, "node", folderA)
		looks(t, g, 2)
		if len(w.procs) != 0 {
			t.Fatal("a new group with the id was not stopped")
		}
	})
}

// macOS answers EPERM for a group of zombies alone: that group is gone. Of a
// group with live members it is a failure.
func TestEPERMOfAGroupWithoutALiveMemberIsGone(t *testing.T) {
	for ends, want := range map[bool]int{true: 0, false: 1} {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		g, _ := w.guard()
		g.sig.kill = func(int, syscall.Signal) error {
			for i := range w.procs {
				w.procs[i].Zombie = ends
			}
			return syscall.EPERM
		}
		looks(t, g, 2)
		if rs := records(t, g); len(rs) != want {
			t.Fatalf("all ended %v: records %+v, want %d", ends, rs, want)
		}
	}
}

// panics is a reader whose reads of a group panic once armed.
type panics struct {
	Reader
	armed *bool
}

func (p panics) Group(pgid int) ([]Proc, error) {
	if *p.armed {
		*p.armed = false
		panic("a read that panics")
	}
	return p.Reader.Group(pgid)
}

// A panic after the KILL thaws nothing and still leaves the record of what
// was sent.
func TestAPanicAfterTheKillLeavesItsRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		g, _ := w.guard()
		armed := false
		g.read = panics{w, &armed}
		w.onKill = func() { armed = true }
		looks(t, g, 2)
		w.wantSent(stopSent, killSent)
		rs := records(t, g)
		if len(rs) != 1 || rs[0].Kind != KindStopped || !slices.Equal(rs[0].Signals, []string{"STOP", "KILL"}) || rs[0].Left != 500 || !strings.Contains(rs[0].Why, "panicked") {
			t.Fatalf("records %+v, want the stop with its signals", rs)
		}
	})
}

// onLog runs f at each record a logger gets.
type onLog struct {
	slog.Handler
	f func()
}

func (h onLog) Handle(context.Context, slog.Record) error { h.f(); return nil }

// The log lines and the records of a sample come after its last stop: a disk
// that hangs holds up none.
func TestNothingIsWrittenBeforeTheLastStopOfASample(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		w.add(6000, 500, "node", folderA)
		g, _ := w.guard()
		lines := 0
		g.log = slog.New(onLog{slog.NewTextHandler(t.Output(), nil), func() {
			if lines++; len(w.sent) != 4 {
				t.Errorf("a log line after %q", w.sent)
			}
		}})
		looks(t, g, 2)
		if lines != 2 || len(records(t, g)) != 2 {
			t.Fatalf("%d lines, records %+v; want two of each", lines, records(t, g))
		}
	})
}

// What a pull request's code can put into the two variables or name its
// programs reaches the log and the records only in bounded, plain shapes.
func TestWhatIsKeptOfAProcessIsBounded(t *testing.T) {
	long := strings.Repeat("a", 600_000)
	for v, want := range map[string]string{
		folderA:                        folderA,
		long:                           noFolder,
		"/" + long + "/.ms/r/abcdefgh": noFolder,
		"/V\nx/.ms/r/abcdefgh":         noFolder,
		"/V\x1bx/.ms/r/abcdefgh":       noFolder,
		"/V\xff/.ms/r/abcdefgh":        noFolder,
		"/Users/alice":                 noFolder,
	} {
		var e Env
		if e.add(envFolder, v); e.Folder != want {
			t.Errorf("a marker of %d bytes is kept as %.60q, want %q", len(v), e.Folder, want)
		}
	}
	for v, want := range map[string]string{
		"https://github.com/talkable/talkable/pull/12":                                                       "talkable/talkable#12",
		"https://github.com/" + strings.Repeat("a", 39) + "/" + strings.Repeat("b", 100) + "/pull/123456789": strings.Repeat("a", 39) + "/" + strings.Repeat("b", 100) + "#123456789",
		"https://github.com/" + strings.Repeat("a", 40) + "/b/pull/1":                                        "",
		"https://github.com/a/" + strings.Repeat("b", 101) + "/pull/1":                                       "",
		"https://" + strings.Repeat("h", 254) + "/a/b/pull/1":                                                "",
		"https://github.com/a/b/pull/1234567890":                                                             "",
		"https://github.com/a/b/pull/1\nx":                                                                   "",
	} {
		var e Env
		if e.add(envPR, v); e.PR != want {
			t.Errorf("%.60q: %q, want %q", v, e.PR, want)
		}
	}
	if got := cleanName("a\x1b[2J\nb" + long); len(got) != maxName || !strings.HasPrefix(got, "a?[2J?b") {
		t.Errorf("a name is kept as %q", got)
	}
	if got, want := names([]Proc{{Name: "x\ny"}, {Name: "x\ty"}}), "x?y x2"; got != want {
		t.Errorf("names = %q, want %q", got, want)
	}
	var u unproven
	u.add("r", Proc{PID: 7, Name: "x\ny"})
	if err := u.err(); err == nil || !strings.HasSuffix(err.Error(), "r: 7 (x?y)") {
		t.Errorf("unproven: %v", err)
	}
}

// The guard says once at its start that it is on, with its limits.
func TestTheStartIsLoggedWithTheLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, log := newWorld(t).guard()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		g.Run(ctx)
		if s := log.String(); strings.Count(s, "\n") != 2 || !strings.Contains(s, "runaway guard: on") || !strings.Contains(s, "runaway_procs=400 runaway_memory_percent=50") {
			t.Fatalf("log:\n%s", s)
		}
	})
}
