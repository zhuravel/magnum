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
		g, log := w.guard()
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
		rs := records(t, g)
		if len(rs) != 2 || rs[0].Why != errSlow.Error() || rs[1].PGID != 6000 || !strings.Contains(rs[1].Why, "waits for a read of an earlier proof that is stuck") {
			t.Fatalf("records %+v, want the slow proof's and one of the group that waits", rs)
		}
		if n := strings.Count(log.String(), "level=WARN"); n != 2 {
			t.Fatalf("%d warnings, want 2:\n%s", n, log)
		}
		delete(w.hangs, testPGID+7)
		close(c)
		if synctest.Wait(); w.reads != 7 {
			t.Fatalf("%d environments were read, want none after the 7th, which hung", w.reads)
		}
		time.Sleep(slowRetry)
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

// Slow reads, as of a machine in swap, end no group's tries: a proof within
// proofTimeout stops the group, one beyond is tried again each minute, before
// a freeze and after it, until the reads are quick enough.
func TestSlowReadsNeverEndTheTries(t *testing.T) {
	const quick, slow = 100 * time.Millisecond, 200 * time.Millisecond // of 500: 50 s, 100 s
	minutes := func(t *testing.T, g *Guard, n int) {
		t.Helper()
		for at := time.Now(); time.Since(at) < time.Duration(n)*time.Minute; time.Sleep(Every) {
			looks(t, g, 1)
		}
	}
	for name, frozen := range map[string]bool{"before the freeze": false, "while frozen": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.add(testPGID, 500, "node", folderA)
				g, log := w.guard()
				freezes := 0
				var turn func()
				turn = func() { // slow while it is frozen alone
					freezes++
					w.slow, w.onStop = slow, turn
				}
				if frozen {
					w.onStop = turn
					g.sig.kill = func(pid int, sig syscall.Signal) error {
						err := w.kill(pid, sig)
						if sig == syscall.SIGCONT {
							w.mu.Lock()
							w.slow = 0
							w.mu.Unlock()
						}
						return err
					}
				} else {
					w.slow = slow
				}
				minutes(t, g, 30)
				if frozen && (freezes < 10 || freezes > 20) || !frozen && len(w.sent) != 0 || slices.Contains(w.sent, killSent) {
					t.Fatalf("%d freezes in 30 minutes, sent %q", freezes, w.sent)
				}
				rs := records(t, g)
				if len(rs) != 1 || rs[0].Why != errSlow.Error() || rs[0].Tries != freezes || strings.Count(log.String(), "level=WARN") != 1 {
					t.Fatalf("records %+v, want one with %d tries and one warning:\n%s", rs, freezes, log)
				}
				synctest.Wait()
				w.slow, w.onStop = quick, nil
				minutes(t, g, 5)
				tries := 0 // a kill at the first freeze
				if frozen {
					tries = freezes + 1
				}
				if rs := records(t, g); rs[len(rs)-1].Kind != KindStopped || rs[len(rs)-1].Tries != tries {
					t.Fatalf("records %+v, want a stop at try %d", rs, tries)
				}
				if len(w.procs) != 0 || w.sent[len(w.sent)-1] != killSent {
					t.Fatalf("%d processes left after the reads got quick, sent %q", len(w.procs), w.sent)
				}
			})
		})
	}
}

// A proof of a frozen group that found an unproven member and then ran out
// of time, by slow reads or by one that hangs, is a refusal: it counts
// toward the three tries.
func TestARefusalFoundBeforeTheTimeRanOutCounts(t *testing.T) {
	const first = testPGID + 1
	for name, tc := range map[string]struct {
		hang bool
		set  func(*world)
		want string
	}{
		"no marker, slow reads":         {false, func(w *world) { w.envs[first] = Env{} }, "no marker of magnum's: 5001 (node)"},
		"no marker, a read that hangs":  {true, func(w *world) { w.envs[first] = Env{} }, "no marker of magnum's: 5001 (node)"},
		"works elsewhere":               {false, func(w *world) { w.cwds[first] = "/Users/alice" }, "works outside the pane's checkout: 5001 (node)"},
		"a hidden one, works elsewhere": {false, func(w *world) { w.hide(first, first+1, "sh"); w.cwds[first] = "/" }, "works outside the pane's checkout: 5001 (sh)"},
		"another folder":                {false, func(w *world) { w.envs[first] = Env{Folder: folderB} }, "the marker of another folder: 5001 (node)"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.add(testPGID, 500, "node", folderA)
				g, _ := w.guard()
				freezes := 0
				var release chan struct{}
				var turn func()
				turn = func() {
					freezes++
					w.onStop = turn
					tc.set(w)
					if tc.hang {
						release = make(chan struct{})
						w.hangs[testPGID+7] = release
					} else {
						w.slow = 200 * time.Millisecond
					}
				}
				w.onStop = turn
				g.sig.kill = func(pid int, sig syscall.Signal) error {
					err := w.kill(pid, sig)
					if sig == syscall.SIGCONT { // as it was: the next first proof passes
						w.mu.Lock()
						w.slow = 0
						w.envs[first], w.bad[first] = Env{Folder: folderA}, nil
						delete(w.cwds, first)
						delete(w.hangs, testPGID+7)
						if release != nil {
							close(release)
							release = nil
						}
						w.mu.Unlock()
					}
					return err
				}
				for at := time.Now(); time.Since(at) < 30*time.Minute; time.Sleep(Every) {
					looks(t, g, 1)
				}
				if freezes != maxFreezes {
					t.Fatalf("%d freezes in 30 minutes, want %d", freezes, maxFreezes)
				}
				rs := records(t, g)
				if len(rs) != 1 || rs[0].Tries != maxFreezes || !strings.Contains(rs[0].Why, tc.want) || !strings.Contains(rs[0].Why, errSlow.Error()) {
					t.Fatalf("records %+v, want one with %q", rs, tc.want)
				}
			})
		})
	}
}

// A first proof that found an unproven member and ran out of time froze
// nothing: it comes again only after a minute, since it holds up the others.
func TestASlowRefusalBeforeTheFreezeWaitsAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		w.envs[testPGID+1] = Env{}
		w.slow = 200 * time.Millisecond
		g, _ := w.guard()
		looks(t, g, 2)
		at := time.Now()
		looks(t, g, 4)
		if d := time.Since(at); d != 0 {
			t.Fatalf("another proof ran at once, for %s", d)
		}
		w.wantSent()
		if rs := records(t, g); len(rs) != 1 || !strings.Contains(rs[0].Why, "no marker of magnum's: 5001 (node)") {
			t.Fatalf("records %+v", rs)
		}
		time.Sleep(slowRetry)
		if looks(t, g, 2); time.Since(at) < slowRetry+proofTimeout {
			t.Fatal("no proof after a minute")
		}
		time.Sleep(Every) // its last read ends
	})
}

// The limit is asked for again right before the STOP: a group whose peak
// passed during the first proof gets no signal and no record, and needs two
// samples over the limit again.
func TestACountThatFellDuringTheFirstProofStopsNothing(t *testing.T) {
	for left, stopped := range map[int]bool{215: false, 399: false, 400: true} {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld(t)
			w.add(testPGID, 420, "node", folderA)
			all := slices.Clone(w.procs)
			g, log := w.guard()
			looks(t, g, 1)
			g.read = afterCwd{w, testPGID + 420, func() { w.remove(func(p Proc) bool { return p.PID > testPGID+left }) }}
			looks(t, g, 1)
			if stopped {
				w.wantSent(stopSent, killSent)
				return
			}
			w.wantSent()
			if len(records(t, g)) != 0 || log.Len() != 0 {
				t.Fatalf("records %+v, log:\n%s", records(t, g), log)
			}
			g.read, w.procs = w, all
			looks(t, g, 1)
			w.wantSent()
			looks(t, g, 1)
			w.wantSent(stopSent, killSent)
		})
	}
}

// The same for the memory rule: the pressure is still up, and the members
// that held the memory are still there.
func TestMemoryThatWasFreedDuringTheFirstProofStopsNothing(t *testing.T) {
	const large = testPGID + 1
	for name, tc := range map[string]struct {
		ends, up, unread, stopped bool
	}{
		"nothing changed":                    {up: true, stopped: true},
		"the large one ended, pressure gone": {ends: true},
		"the large one ended":                {ends: true, up: true},
		"the pressure is gone":               {},
		"the pressure cannot be read":        {up: true, unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.add(testPGID, 3, "node", folderA)
				g, _ := w.guard()
				up, unread := true, false
				g.pressure = func() (bool, error) {
					if unread {
						return up, errDenied
					}
					return up, nil
				}
				g.rss = func(context.Context) (map[int]int64, error) {
					return map[int]int64{large: 40 * gib, large + 1: gib, large + 2: gib}, nil
				}
				g.read = afterCwd{w, testPGID + 3, func() {
					up, unread = tc.up, tc.unread
					if tc.ends {
						w.remove(func(p Proc) bool { return p.PID == large })
					}
				}}
				pace(t, g, 5) // the second reading is judged once
				if tc.stopped {
					w.wantSent(stopSent, killSent)
					return
				}
				if w.wantSent(); len(records(t, g)) != 0 {
					t.Fatalf("records %+v, want none", records(t, g))
				}
			})
		})
	}
}

// The first proof may take a minute: a group that ended meanwhile and whose
// id is another's gets no STOP.
func TestAGroupIDUsedAgainDuringTheFirstProofGetsNoSignal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		g, _ := w.guard()
		looks(t, g, 1)
		var other []Proc // as large as the group before
		for i := range 500 {
			other = append(other, Proc{PID: 9000 + i, PPID: 1, PGID: testPGID, UID: testUID, Start: 9000, Name: "vim"})
		}
		g.read = afterCwd{w, testPGID + 500, func() { w.procs = other }}
		looks(t, g, 1)
		if w.wantSent(); len(w.procs) != 500 || len(records(t, g)) != 0 {
			t.Fatalf("%d processes, records %+v", len(w.procs), records(t, g))
		}
	})
}

// afterCwd is a reader that runs f after the read of pid's directory.
type afterCwd struct {
	Reader
	pid int
	f   func()
}

func (a afterCwd) Cwd(pid int) (string, error) {
	d, err := a.Reader.Cwd(pid)
	if pid == a.pid {
		a.f()
	}
	return d, err
}

// A write that panics is not repeated by the samples after it.
func TestAWriteThatPanicsIsNotRepeated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, _ := newWorld(t).guard()
		n := 0
		g.later = append(g.later, func() { n++; panic("a write that panics") })
		g.safeLook(t.Context())
		if g.safeLook(t.Context()); n != 1 {
			t.Fatalf("written %d times, want once", n)
		}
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
