package runaway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

const (
	stopSent = "STOP -5000"
	contSent = "CONT -5000"
	killSent = "KILL -5000"
)

// The incident of 2026-12-24: 2,039 node processes of one group, its leader
// gone, all orphans. The second sample stops it, and nothing else on the
// machine gets a signal.
func TestARunawayGroupOfAnAgentIsStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 2039, "node", folderA)
		for pid := range w.envs {
			w.envs[pid] = Env{Folder: folderA, PR: "talkable/talkable#12"}
		}
		w.add(20000, 300, "node", "") // the operator's own dev servers
		g, log := w.guard()
		looks(t, g, 1)
		w.wantSent()
		looks(t, g, 1)
		w.wantSent(stopSent, killSent)
		if len(w.procs) != 300 {
			t.Fatalf("%d processes left, want the operator's 300", len(w.procs))
		}
		rs := records(t, g)
		if len(rs) != 1 {
			t.Fatalf("records %+v, want one", rs)
		}
		r := rs[0]
		if r.Kind != KindStopped || r.Rule != RuleCount || r.PGID != testPGID || r.Procs != 2039 || r.Names != "node x2039" || r.Folder != folderA ||
			r.PR != "talkable/talkable#12" || r.Killed != 2039 || r.Left != 0 || !slices.Equal(r.Signals, []string{"STOP", "KILL"}) {
			t.Fatalf("record %+v", r)
		}
		if n := strings.Count(log.String(), "level=WARN"); n != 1 || !strings.Contains(log.String(), "node x2039") {
			t.Fatalf("log, want one warning with the names:\n%s", log)
		}
		looks(t, g, 3) // nothing is left to stop, or to say
		if w.wantSent(stopSent, killSent); len(records(t, g)) != 1 {
			t.Fatal("a second record of a group that is gone")
		}
	})
}

func TestTheCountRuleMatchesFromItsLimitOnInTwoSamplesInARow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 399, "node", folderA)
		g, _ := w.guard()
		looks(t, g, 5)
		w.wantSent() // one under

		w.add(6000, 400, "node", folderA)
		looks(t, g, 1)
		over := slices.Clone(w.procs)
		w.remove(func(p Proc) bool { return p.PID == 6400 }) // 399 at the next sample
		looks(t, g, 1)
		w.procs = over // over again: the count starts again
		looks(t, g, 1)
		w.wantSent()
		looks(t, g, 1)
		w.wantSent("STOP -6000", "KILL -6000")
	})
}

// A runaway whose members come and go is still stopped while one of them
// was there in the sample before.
func TestOneMemberInCommonWithTheSampleBeforeIsEnough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		g, _ := w.guard()
		looks(t, g, 1)
		for i := range w.procs[:499] {
			w.procs[i].Start += 5000 // the same pids, other processes; the oldest among them
		}
		looks(t, g, 1)
		w.wantSent(stopSent, killSent)
	})
}

// Without a member in common it may be another group with the same id: it
// is never stopped and said once. It is once a member stays.
func TestAGroupWithoutAMemberInCommonIsNotStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		g, log := w.guard()
		for range 5 {
			looks(t, g, 1)
			for i := range w.procs {
				w.procs[i].Start += 5000
			}
		}
		w.wantSent()
		rs := records(t, g)
		if len(rs) != 1 || rs[0].Kind != KindKept || !strings.Contains(rs[0].Why, "no process of it was there in two samples in a row") || strings.Count(log.String(), "level=WARN") != 1 {
			t.Fatalf("records %+v, want one that was kept; log:\n%s", rs, log)
		}
		looks(t, g, 2) // the same members in both
		w.wantSent(stopSent, killSent)
	})
}

func TestZeroTurnsEachRuleOff(t *testing.T) {
	w := newWorld(t)
	w.add(testPGID, 3000, "node", folderA)
	g, _ := w.guard()
	g.procs, g.percent = 0, 0
	looks(t, g, 3)
	w.wantSent()
	g.Run(t.Context()) // returns at once
}

// One member that is not proven keeps the whole group, with one warning
// however long it stays.
func TestAGroupThatIsNotCertainlyMagnumsIsNeverSignalled(t *testing.T) {
	const odd = testPGID + 250
	for name, tc := range map[string]struct {
		set  func(*world)
		want string
	}{
		"no marker":         {func(w *world) { w.envs[odd] = Env{} }, "not proven: no marker of magnum's: 5250 (node)"},
		"another folder":    {func(w *world) { w.envs[odd] = Env{Folder: folderB} }, "not proven: the marker of another folder: 5250 (node)"},
		"no scratch folder": {func(w *world) { w.envs[odd] = Env{Folder: noFolder} }, "a marker that is no scratch folder of magnum's: 5250 (node)"},
		"unreadable":        {func(w *world) { w.bad[odd] = errDenied }, "an environment that cannot be read (operation not permitted): 5250 (node)"},
		"hidden and untied": {func(w *world) { w.bad[odd] = ErrHidden; w.proc(odd).Name = "sh" }, "no environment shown and no tie to a proven member: 5250 (sh)"},
		"another user's":    {func(w *world) { w.proc(odd).UID = 0 }, "another user's: 5250 (node)"},
		"seven without": {func(w *world) {
			for i := range 7 {
				w.envs[odd+i] = Env{}
			}
		}, "no marker of magnum's: 5250 (node), 5251 (node), 5252 (node), 5253 (node), 5254 (node), 5255 (node), 1 more"},
		"none has a marker": {func(w *world) { clear(w.envs) }, "no marker: not magnum's"},
		"none, one hidden":  {func(w *world) { clear(w.envs); w.hide(odd, testPGID+1, "sh") }, "no marker: not magnum's"},
		"all are hidden": {func(w *world) {
			for i := range w.procs {
				w.hide(w.procs[i].PID, 1, "sh")
			}
		}, "no environment shown and no tie to a proven member: 5001 (sh)"},
		"works elsewhere":                        {func(w *world) { w.cwds[odd] = "/Users/alice/project" }, "not proven: works outside the pane's checkout: 5250 (node)"},
		"a hidden one that works elsewhere":      {func(w *world) { w.hide(odd, testPGID+1, "sh"); w.cwds[odd] = "/" }, "works outside the pane's checkout: 5250 (sh)"},
		"the first one, hidden, works elsewhere": {func(w *world) { w.hide(testPGID+1, testPGID+2, "sh"); w.cwds[testPGID+1] = "/" }, "works outside the pane's checkout: 5001 (sh)"},
		"no directory read":                      {func(w *world) { w.badCwd[odd] = errDenied }, "a working directory that cannot be read (operation not permitted): 5250 (node)"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.add(testPGID, 500, "node", folderA)
			tc.set(w)
			g, log := w.guard()
			looks(t, g, 6)
			w.wantSent()
			rs := records(t, g)
			if len(rs) != 1 || rs[0].Kind != KindKept || !strings.Contains(rs[0].Why, tc.want) || len(rs[0].Signals) != 0 {
				t.Fatalf("records %+v, want one that was kept: %q", rs, tc.want)
			}
			if n := strings.Count(log.String(), "level=WARN"); n != 1 {
				t.Fatalf("%d warnings, want 1:\n%s", n, log)
			}
		})
	}
}

// hide makes pid a system program, name, whose environment the kernel hides,
// with the parent ppid.
func (w *world) hide(pid, ppid int, name string) {
	w.bad[pid] = ErrHidden
	p := w.proc(pid)
	p.PPID, p.Name = ppid, name
}

// A hidden member that parentage ties to a proven one, through hidden
// members alone, is accepted; the record counts it.
func TestAHiddenMemberTiedToAProvenOneIsAccepted(t *testing.T) {
	const a, b, node = testPGID + 1, testPGID + 2, testPGID + 9
	for name, tc := range map[string]struct {
		set  func(*world)
		want int
	}{
		"its parent is proven": {func(w *world) { w.hide(a, node, "sh") }, 1},
		"its children are":     {func(w *world) { w.hide(a, 1, "sh"); w.proc(node).PPID = a; w.proc(node + 1).PPID = a }, 1},
		"its child is proven":  {func(w *world) { w.hide(a, 1, "sh"); w.proc(node).PPID = a }, 1},
		"two in a chain down":  {func(w *world) { w.hide(b, node, "sh"); w.hide(a, b, "sleep") }, 2},
		"two in a chain up":    {func(w *world) { w.hide(a, 1, "zsh"); w.hide(b, a, "sh"); w.proc(node).PPID = b }, 2},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.add(testPGID, 500, "node", folderA)
				tc.set(w)
				g, log := w.guard()
				looks(t, g, 2)
				w.wantSent(stopSent, killSent)
				if rs := records(t, g); len(rs) != 1 || rs[0].Accepted != tc.want || rs[0].Killed != 500 {
					t.Fatalf("records %+v, want one stop with %d accepted", rs, tc.want)
				}
				if !strings.Contains(log.String(), fmt.Sprintf("accepted_by_parentage=%d", tc.want)) {
					t.Fatalf("the log does not count them:\n%s", log)
				}
			})
		})
	}
}

// Every other hidden member refuses the stop, and so does a tie that would
// pass through a member that is not hidden.
func TestAHiddenMemberWithoutATieRefusesTheStop(t *testing.T) {
	const a, b, c, node = testPGID + 1, testPGID + 2, testPGID + 3, testPGID + 9
	for name, tc := range map[string]struct {
		set  func(*world)
		want string
	}{
		"tied to each other alone":  {func(w *world) { w.hide(a, 1, "sh"); w.hide(b, a, "sleep") }, "no tie to a proven member: 5001 (sh), 5002 (sleep)"},
		"its parent is elsewhere":   {func(w *world) { w.hide(a, 7777, "sh") }, "no tie to a proven member: 5001 (sh)"},
		"through an unmarked one":   {func(w *world) { w.hide(a, b, "sh"); w.envs[b] = Env{}; w.proc(b).PPID = node }, "no tie to a proven member: 5001 (sh)"},
		"a child has no tie":        {func(w *world) { w.hide(a, 1, "sh"); w.proc(node).PPID = a; w.hide(b, a, "sleep") }, "no tie to a proven member: 5001 (sh), 5002 (sleep)"},
		"a child has no marker":     {func(w *world) { w.hide(a, 1, "sh"); w.proc(node).PPID = a; w.envs[c] = Env{}; w.proc(c).PPID = a }, "no tie to a proven member: 5001 (sh)"},
		"beside one without marker": {func(w *world) { w.hide(a, node, "sh"); w.envs[c] = Env{} }, "not proven: no marker of magnum's: 5003 (node)"},
		"a read error is no hiding": {func(w *world) { w.hide(a, node, "sh"); w.bad[a] = errDenied }, "cannot be read (operation not permitted): 5001 (sh)"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.add(testPGID, 500, "node", folderA)
			tc.set(w)
			g, _ := w.guard()
			looks(t, g, 4)
			w.wantSent()
			if rs := records(t, g); len(rs) != 1 || rs[0].Kind != KindKept || !strings.Contains(rs[0].Why, tc.want) {
				t.Fatalf("records %+v, want one that was kept: %q", rs, tc.want)
			}
		})
	}
}

// At most 10% of the members, or 3 when that is more, may be accepted by
// parentage. The small groups are the memory rule's: a shell and a few large
// processes.
func TestOnlyAFewMembersMayBeAcceptedByParentage(t *testing.T) {
	for _, tc := range []struct {
		nodes, hidden int
		stopped       bool
	}{
		{1, 1, true}, {2, 1, true}, {5, 1, true}, {8, 1, true}, {9, 1, true},
		{1, 3, true}, {1, 4, false}, {8, 4, false}, {35, 4, false}, {36, 4, true},
		{450, 50, true}, {449, 51, false},
	} {
		t.Run(fmt.Sprintf("%d node, %d hidden", tc.nodes, tc.hidden), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				all := tc.nodes + tc.hidden
				w.add(testPGID, all, "node", folderA)
				node := testPGID + all // the last of the members; the hidden come first
				w.hide(testPGID+1, 1, "zsh")
				for i := range all - 1 {
					w.proc(testPGID + 2 + i).PPID = testPGID + 1
				}
				for i := range tc.hidden - 1 {
					w.hide(testPGID+2+i, node, "sh")
				}
				g, _ := w.guard()
				g.procs = all
				looks(t, g, 2)
				rs := records(t, g)
				if len(rs) != 1 || rs[0].Accepted != tc.hidden || (rs[0].Kind == KindStopped) != tc.stopped || (len(w.sent) > 0) != tc.stopped {
					t.Fatalf("records %+v, sent %q; want stopped %v", rs, w.sent, tc.stopped)
				}
				if want := fmt.Sprintf("%d of %d members show no environment, over 10%% and more than 3", tc.hidden, all); !tc.stopped && rs[0].Why != want {
					t.Fatalf("why %q, want %q", rs[0].Why, want)
				}
			})
		})
	}
}

// Zombies and members that ended between the list and the read prove
// nothing and spoil nothing.
func TestEndedMembersDoNotSpoilTheProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		for _, pid := range []int{testPGID + 3, testPGID + 400} {
			w.proc(pid).Zombie = true
		}
		w.ghosts = []Proc{{PID: 7777, PPID: 1, PGID: testPGID, UID: testUID, Start: 5000, Name: "node"}}
		g, _ := w.guard()
		looks(t, g, 2)
		w.wantSent(stopSent, killSent)
	})
}

// A group that ended before the proof, or before the freeze, is no news.
func TestAGroupThatIsAlreadyGoneIsNoNews(t *testing.T) {
	w := newWorld(t)
	for i := range 500 {
		w.ghosts = append(w.ghosts, Proc{PID: 7000 + i, PPID: 1, PGID: testPGID, UID: testUID, Start: 5000, Name: "node"})
	}
	g, log := w.guard()
	looks(t, g, 2)
	w.wantSent()

	w = newWorld(t)
	w.add(testPGID, 500, "node", folderA)
	g2, log2 := w.guard()
	g2.sig.members = func(int) ([]Proc, error) { w.procs = nil; return nil, nil } // it ends right before the STOP
	looks(t, g2, 2)
	w.wantSent(stopSent)
	for _, g := range []*Guard{g, g2} {
		if rs := records(t, g); len(rs) != 0 {
			t.Fatalf("records %+v, want none", rs)
		}
	}
	if s := log.String() + log2.String(); s != "" {
		t.Fatalf("log %s, want none", s)
	}
}

// What the frozen group no longer proves thaws it: CONT, no KILL, one
// warning.
func TestAFrozenGroupThatIsNotProvenAgainIsThawed(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(*world)
		want string
	}{
		"all are other processes": {func(w *world) {
			for i := range w.procs {
				w.procs[i].Start += 5000
			}
		}, "no process of the frozen group is one that was seen before"},
		"a member works elsewhere": {func(w *world) { w.cwds[testPGID+9] = "/Users/alice" }, "the frozen group: not proven: works outside the pane's checkout: 5009 (node)"},
		"under half":               {func(w *world) { w.remove(func(p Proc) bool { return p.PID > testPGID+249 }) }, "shrank from 500 to 249"},
		"a member lost its marker": {func(w *world) { w.envs[testPGID+9] = Env{} }, "the frozen group: not proven: no marker of magnum's: 5009 (node)"},
		"a hidden parent got a child": {func(w *world) {
			w.hide(testPGID+9, 1, "sh")
			w.proc(testPGID + 10).PPID = testPGID + 9
			w.hide(testPGID+11, testPGID+9, "sleep")
		}, "no tie to a proven member: 5009 (sh), 5011 (sleep)"},
		"a hidden member lost its tie": {func(w *world) { w.hide(testPGID+9, 1, "sh") }, "the frozen group: not proven: no environment shown"},
		"all carry another folder": {func(w *world) {
			for pid := range w.envs {
				w.envs[pid] = Env{Folder: folderB}
			}
		}, "marker of another folder"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.add(testPGID, 500, "node", folderA)
				w.onStop = func() { tc.set(w) }
				g, _ := w.guard()
				looks(t, g, 2)
				w.wantSent(stopSent, contSent)
				if slices.ContainsFunc(w.procs, func(p Proc) bool { return p.Stopped }) {
					t.Fatal("a process is still frozen")
				}
				rs := records(t, g)
				if len(rs) != 1 || rs[0].Kind != KindKept || !strings.Contains(rs[0].Why, tc.want) || !slices.Equal(rs[0].Signals, []string{"STOP", "CONT"}) {
					t.Fatalf("records %+v, want one that was kept: %q", rs, tc.want)
				}
			})
		})
	}
}

// The oldest member may end between the match and the freeze: another one of
// the match holds the group's id.
func TestTheOldestMemberMayEndBeforeTheFreeze(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		w.onStop = func() { w.remove(func(p Proc) bool { return p.PID == testPGID+1 }) }
		g, _ := w.guard()
		looks(t, g, 2)
		w.wantSent(stopSent, killSent)
	})
}

// A group of which no member of the match froze may still change: it gets
// the STOP a bounded number of times, then the thaw.
func TestAGroupThatDoesNotFreezeIsThawed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		w.restless = testPGID + 1
		w.onStop = func() { // the one that runs on is all that is left of the match
			for i := range w.procs[1:] {
				w.procs[i+1].Start += 5000
			}
		}
		g, _ := w.guard()
		looks(t, g, 2)
		w.wantSent(append(slices.Repeat([]string{stopSent}, freezeTries+1), contSent)...)
		if rs := records(t, g); len(rs) != 1 || !strings.Contains(rs[0].Why, "did not freeze") {
			t.Fatalf("records %+v", rs)
		}
	})
}

// Exactly half the members is still the group that matched.
func TestHalfTheMembersIsStillTheGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		w.onStop = func() { w.remove(func(p Proc) bool { return p.PID > testPGID+250 }) }
		g, _ := w.guard()
		looks(t, g, 2)
		w.wantSent(stopSent, killSent)
	})
}

// A child forked while the STOP went out runs on: it is frozen by another
// STOP and must be proven like the rest.
func TestAChildForkedDuringTheFreezeIsFrozenAndProvenToo(t *testing.T) {
	late := Proc{PID: 9999, PPID: testPGID + 1, PGID: testPGID, UID: testUID, Start: 9000, Name: "node"}
	for folder, want := range map[string][]string{folderA: {stopSent, stopSent, killSent}, "": {stopSent, stopSent, contSent}} {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld(t)
			w.add(testPGID, 500, "node", folderA)
			w.onStop = func() { w.procs = append(w.procs, late); w.envs[late.PID] = Env{Folder: folder} }
			g, _ := w.guard()
			looks(t, g, 2)
			w.wantSent(want...)
		})
	}
}

// A process that joins the group while the frozen members are read is seen
// by the next read, and proven or refused before any KILL.
func TestAMemberThatJoinsDuringTheProofIsProvenToo(t *testing.T) {
	late := Proc{PID: 9999, PPID: 1, PGID: testPGID, UID: testUID, Start: 9000, Stopped: true, Name: "node"}
	for folder, want := range map[string]string{folderA: killSent, "": contSent} {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld(t)
			w.add(testPGID, 500, "node", folderA)
			w.onStop = func() {
				w.onEnv = func() { w.procs = append(w.procs, late); w.envs[late.PID] = Env{Folder: folder} }
			}
			g, _ := w.guard()
			looks(t, g, 2)
			w.wantSent(stopSent, want)
		})
	}
}

// Members that survive the KILL get it again, a bounded number of times,
// and the record says how many are left.
func TestTheKillIsSentAgainWhileMembersRemain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		w.immortal[testPGID+7], w.immortal[testPGID+8] = true, true
		g, _ := w.guard()
		at := time.Now()
		looks(t, g, 2)
		if d := time.Since(at); d > 5*time.Second {
			t.Fatalf("the stop took %s", d)
		}
		want := append([]string{stopSent}, slices.Repeat([]string{killSent}, killTries)...)
		w.wantSent(want...)
		if rs := records(t, g); len(rs) != 1 || rs[0].Killed != 498 || rs[0].Left != 2 {
			t.Fatalf("records %+v, want 498 killed and 2 left", rs)
		}
	})
}

// A panic after the freeze thaws the group, and the loop looks again.
func TestAPanicThawsAFrozenGroupAndTheLoopGoesOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		w.onStop = func() { w.envPanics = true }
		g, log := w.guard()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); g.Run(ctx) }()
		time.Sleep(backoff[0] + 4*Every)
		cancel()
		<-done
		w.wantSent(stopSent, contSent, stopSent, killSent) // thawed by the panic, then stopped by a later sample
		if s := log.String(); !strings.Contains(s, "panic recovered") || !strings.Contains(s, "world).Env") {
			t.Fatalf("no panic with the stack of the read was logged:\n%s", log)
		}
		if rs := records(t, g); len(rs) != 2 || rs[0].Kind != KindKept || rs[0].Tries != 1 || rs[1].Kind != KindStopped || rs[1].Tries != 2 {
			t.Fatalf("records %+v, want the try that panicked and the stop", rs)
		}
	})
}

func TestATableThatCannotBeReadIsSaidOnceAndReadAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		w.tableErr = syscall.ENOMEM
		g, log := w.guard()
		looks(t, g, 4)
		if n := strings.Count(log.String(), "cannot read the process table"); n != 1 {
			t.Fatalf("said %d times, want once", n)
		}
		w.tableErr = nil
		looks(t, g, 2)
		w.wantSent(stopSent, killSent)
	})
}

// memoryGuard is w's guard with each process of 1 GiB resident, or what the
// test sets, and the pressure it sets.
func memoryGuard(w *world, up *bool, each *int64, reads *int) *Guard {
	g, _ := w.guard()
	g.pressure = func() (bool, error) { return *up, nil }
	g.rss = func(context.Context) (map[int]int64, error) {
		*reads++
		if *each < 0 {
			return nil, errors.New("fork: resource temporarily unavailable")
		}
		out := map[int]int64{}
		for _, p := range w.procs {
			out[p.PID] = *each
		}
		return out, nil
	}
	return g
}

// pace takes n samples Every apart, as Run does, and lets each memory read
// end.
func pace(t *testing.T, g *Guard, n int) {
	t.Helper()
	for range n {
		g.look(t.Context())
		synctest.Wait()
		time.Sleep(Every)
	}
}

func TestTheMemoryRuleStopsAGroupOverHalfTheMemoryUnderPressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 32, "node", folderA) // 32 GiB of 64
		up, each, reads := true, gib-1, 0
		g := memoryGuard(w, &up, &each, &reads)
		pace(t, g, 20)
		w.wantSent() // just under
		each = gib
		pace(t, g, 4)
		w.wantSent() // one read over the limit
		pace(t, g, 4)
		w.wantSent(stopSent, killSent)
		if rs := records(t, g); len(rs) != 1 || rs[0].Rule != RuleMemory || rs[0].MemoryBytes != 32*gib {
			t.Fatalf("records %+v", rs)
		}
		if reads > 10 { // 28 samples of 5 s
			t.Fatalf("%d reads of the resident memory, want one per 15 s at most", reads)
		}
	})
}

// A normal parallel test run, 150 processes that hold 20 GB, is under both
// limits, and at normal pressure no amount of memory stops anything: the
// resident memory is not even read.
func TestANormalParallelTestRunIsNeverStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 150, "node", folderA)
		up, each, reads := false, 20*gib/150, 0
		g := memoryGuard(w, &up, &each, &reads)
		pace(t, g, 30)
		each = gib // 150 GiB
		pace(t, g, 30)
		if w.wantSent(); reads != 0 || len(records(t, g)) != 0 {
			t.Fatalf("%d reads, records %+v; want none", reads, records(t, g))
		}
		up, each = true, 20*gib/150 // under pressure the same run is still under the limit
		pace(t, g, 30)
		w.wantSent()
	})
}

// A read of the memory that fails skips the memory rule alone, and a return
// to normal pressure starts its count again.
func TestAFailedMemoryReadLeavesTheCountRule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 100, "node", folderA)
		up, each, reads := true, gib, 0
		g := memoryGuard(w, &up, &each, &reads)
		pace(t, g, 2) // one read over
		up = false
		pace(t, g, 1)
		up, each = true, -1
		pace(t, g, 10)
		w.wantSent()
		w.add(6000, 400, "node", folderA)
		pace(t, g, 2)
		w.wantSent("STOP -6000", "KILL -6000")
	})
}

// A read of the memory that hangs holds up no sample of the count rule.
func TestAHungMemoryReadDoesNotHoldUpTheCountRule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 500, "node", folderA)
		up, each, reads := true, gib, 0
		g := memoryGuard(w, &up, &each, &reads)
		g.rss = func(ctx context.Context) (map[int]int64, error) { <-ctx.Done(); return nil, ctx.Err() }
		looks(t, g, 2)
		w.wantSent(stopSent, killSent)
		g.mem.wg.Wait()
	})
}

// The likely memory runaway: a shell with two processes that hold most of
// the memory.
func TestTheMemoryRuleStopsAFewLargeProcessesUnderAShell(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.add(testPGID, 3, "node", folderA)
		w.hide(testPGID+1, 1, "zsh")
		w.proc(testPGID+2).PPID, w.proc(testPGID+3).PPID = testPGID+1, testPGID+1
		up, each, reads := true, 20*gib, 0
		pace(t, memoryGuard(w, &up, &each, &reads), 8)
		w.wantSent(stopSent, killSent)
	})
}

func TestTheNamesAreCountedAndBounded(t *testing.T) {
	var ps []Proc
	for i, n := range []string{"a", "b", "c", "d", "e", "f", "g", "node", "node"} {
		ps = append(ps, Proc{PID: i, Name: n})
	}
	if got, want := names(ps), "node x2, a x1, b x1, c x1, d x1, e x1, 2 more"; got != want {
		t.Fatalf("names = %q, want %q", got, want)
	}
}
