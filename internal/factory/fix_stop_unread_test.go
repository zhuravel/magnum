package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// Your stop of a PR's fix loop (stopFix) and a loop record that does not
// read (loop.json): the open verdict needs you for it with "the fix row of
// #N cannot be read: `magnum abort` clears it" (fixwork's FixBad words), so
// the stop clears it in any phase, idle included, as the engine's abort
// clears a fix row it cannot read (T4d.1's review, its P3-5; T7c routes
// abort to this stop). One that reads is left alone when no loop runs.

// fixBad are the open verdict's words for the shop PR's unreadable record.
const fixBad = "the fix row of #7 cannot be read: `magnum abort` clears it"

// unreadLoop writes the shop PR's loop record as one that does not read.
func (r *lookRig) unreadLoop() {
	r.t.Helper()
	path := r.e.loopPath(r.work(r.w.ID))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// wantClearedAside fails unless the stop's answer says it cleared the shop
// PR's unreadable record, moved aside beside loop.json with its bytes, and
// returns where it went.
func (r *lookRig) wantClearedAside(answer string) string {
	r.t.Helper()
	const words = "; the fix loop's unreadable record is cleared: moved aside to "
	_, aside, ok := strings.Cut(answer, words)
	if !ok || filepath.Dir(aside) != filepath.Dir(r.e.loopPath(r.work(r.w.ID))) ||
		!strings.HasPrefix(filepath.Base(aside), fixLoopFile+".unread-") {
		r.t.Fatalf("the stop's answer %q, want it to say the record went aside beside loop.json", answer)
	}
	if b, err := os.ReadFile(aside); err != nil || string(b) != "{" {
		r.t.Fatalf("the record aside: %q, %v; want its bytes kept", b, err)
	}
	return aside
}

// An idle PR work whose loop record does not read needs you in the look's
// verdict; your stop answers that no loop runs, clears the record (aside,
// fix.stopped) and the next look no longer needs you for it.
func TestTheStopClearsAnUnreadableLoopRecordOfAnIdleWork(t *testing.T) {
	r := newLookRig(t)
	r.unreadLoop()
	r.look()
	r.wantOpen(fixwork.OpenNeedsYou, fixBad)
	q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR})
	if q.State != registry.RequestDone || !strings.HasPrefix(q.Result, "no fix loop runs on example/shop#7; ") {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	r.wantClearedAside(q.Result)
	if evs := r.eventsWith("fix.stopped", "the fix loop's unreadable record is cleared"); len(evs) != 1 {
		t.Fatalf("fix.stopped %+v, want the clear said", r.events(0, "fix.stopped"))
	}
	if got := r.work(r.w.ID).Phase; got != registry.PRWorkIdle {
		t.Fatalf("the work is %s, want idle", got)
	}
	r.clock.Add(time.Minute)
	r.look()
	if v, ok := r.verdictOf(shopPR); !ok || v.Why == fixBad {
		t.Fatalf("the verdict after the stop = %+v, %v; want no longer %q", v, ok, fixBad)
	}
}

// A stop that cannot move the unreadable record aside (the PR work's folder
// refuses it) says so and clears nothing: the record stays, and no
// fix.stopped claims it went.
func TestAStopThatCannotClearTheUnreadableRecordSaysSo(t *testing.T) {
	r := newLookRig(t)
	r.unreadLoop()
	dir := filepath.Dir(r.e.loopPath(r.work(r.w.ID)))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR})
	const want = "no fix loop runs on example/shop#7, and its loop record, which does not read, could not be cleared: it stays as it is " +
		"(the factory's log says why); ask again"
	if q.State != registry.RequestFailed || q.Result != want {
		t.Fatalf("the stop: %s %q, want %q", q.State, q.Result, want)
	}
	if b, err := os.ReadFile(r.e.loopPath(r.work(r.w.ID))); err != nil || string(b) != "{" {
		t.Fatalf("the record after the refused clear: %q, %v; want it as it was", b, err)
	}
	if evs := r.events(0, "fix.stopped"); len(evs) != 0 {
		t.Fatalf("fix.stopped %+v", evs)
	}
}

// An idle PR work whose loop record reads is left as it is by your stop:
// the answer is that no loop runs, and the record's bytes, its folder and
// the events are unchanged (the reviewer's H3 on T7b's brief).
func TestTheStopLeavesAReadableLoopRecordOfAnIdleWorkAlone(t *testing.T) {
	r := newLookRig(t)
	path := r.e.loopPath(r.work(r.w.ID))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const record = `{"work":1,"started_at":"2026-11-04T08:00:00Z","by":"magnum fix","runs":2,"ended":"done"}`
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR})
	if q.State != registry.RequestDone || q.Result != "no fix loop runs on example/shop#7" {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != record {
		t.Fatalf("the record after the stop: %q, %v; want it as it was", b, err)
	}
	if after, err := os.ReadDir(filepath.Dir(path)); err != nil || len(after) != len(before) {
		t.Fatalf("the PR work's folder after the stop: %v, %v; want it as it was (%v)", after, err, before)
	}
	if evs := r.events(0, "fix.stopped"); len(evs) != 0 {
		t.Fatalf("fix.stopped %+v", evs)
	}
}

// A loop at work whose record does not read is stopped as any loop is,
// and its record is cleared too: the stop's own record of the stopped loop
// is written in its place, and the look no longer needs you for it.
func TestTheStopClearsAnUnreadableLoopRecordOfALoopAtWork(t *testing.T) {
	r := newLookRig(t)
	r.atWork(registry.PRWorkFixing, r.clock.Now())
	r.unreadLoop()
	q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR})
	if q.State != registry.RequestDone || !strings.HasPrefix(q.Result, "stopped the fix loop on example/shop#7") {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	r.wantClearedAside(q.Result)
	if l, ok, err := r.e.readLoop(r.work(r.w.ID)); err != nil || !ok || l.Ended != "stopped" {
		t.Fatalf("the loop's record after the stop: %+v, %v, %v; want the stopped loop's", l, ok, err)
	}
	r.clock.Add(time.Minute)
	r.look()
	if v, ok := r.verdictOf(shopPR); !ok || v.Why == fixBad {
		t.Fatalf("the verdict after the stop = %+v, %v; want no longer %q", v, ok, fixBad)
	}
}
