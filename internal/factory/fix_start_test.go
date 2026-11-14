package factory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// fixGitHub is GitHub as the fix lane reads it: the PR's head (ViewPR),
// headErr failing that read; nothing else is asked of it.
type fixGitHub struct {
	mu      sync.Mutex
	head    string
	headErr error
	views   int
}

func (g *fixGitHub) ViewPR(_ context.Context, _ string, number int) (PRView, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.views++
	if g.headErr != nil {
		return PRView{}, g.headErr
	}
	return PRView{Number: number, HeadSHA: g.head}, nil
}

func (*fixGitHub) CreatePR(context.Context, string, string, string, string, string) (PRView, error) {
	return PRView{}, errors.New("the fix lane opens no PR")
}
func (*fixGitHub) PRByBranch(context.Context, string, string) (PRView, bool, error) {
	return PRView{}, false, errors.New("the fix lane reads no branch")
}
func (*fixGitHub) ActiveLogin(context.Context, string) (string, error) { return "zhuravel", nil }
func (*fixGitHub) MergeMethods(context.Context, string) (MergeMethods, error) {
	return MergeMethods{}, errors.New("the fix lane merges nothing")
}
func (*fixGitHub) BranchSHA(context.Context, string, string) (string, error) {
	return "", errors.New("the fix lane reads no branch")
}
func (*fixGitHub) IsRepoURL(string, string) bool { return false }

// fixerAtWork hands ref over, queues its fix at headA and runs the ticks
// that start its fixer's turn; it returns the work and the turn's run.
func (h *harness) fixerAtWork(fixes *fakeMagnumFixes, ref PRRef) (registry.PRWork, string) {
	h.t.Helper()
	fixes.handOver(ref)
	w := h.queueFix(ref, headA)
	h.fixTick()
	return h.turnOf(w.ID)
}

// turnOf is PR work id with the run of its fixer's turn, which must have
// started.
func (h *harness) turnOf(id int64) (registry.PRWork, string) {
	h.t.Helper()
	w := h.work(id)
	t, ok, err := h.e.readTurn(w)
	if err != nil || !ok || t.Run == "" {
		h.t.Fatalf("PR work %d has no turn of its fixer: %+v, %v, %v (starts %+v)", id, t, ok, err, h.rt.fixerStarts())
	}
	return w, t.Run
}

// A return that lands during the start leaves one fixer (P1 of the
// reviewer's T4a.1 brief). magnum gives a PR back in two steps: it writes
// returning, and a later tick deletes the row only while the factory's
// lease shows no work. So the start writes its lease first and reads the
// owner row only after it: magnum's registry here answers factory to any
// read made before the lease was written and returning to one made after
// (the flip lands at the lease's write), and the start launches no pane,
// releases its lease, leaves worked_at unset and says why. With the row on
// factory, the lease's write comes before the first read.
func TestAReturnDuringTheStartLeavesOneFixer(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.answer = func(_ PRRef, leased bool) (fixwork.FixOwner, bool, error) {
		if leased {
			return fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: flipAt.Add(time.Minute), Flipped: flipAt}, true, nil
		}
		return fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: flipAt}, true, nil
	}
	w := h.queueFix(shopPR, headA)
	h.fixTick()
	if got := h.rt.fixerStarts(); len(got) != 0 {
		t.Fatalf("%d fixers started over a return that landed at the lease's write", len(got))
	}
	got := h.work(w.ID)
	if got.LeaseHolder != "" || !got.WorkedAt.IsZero() || got.Phase != registry.PRWorkIdle {
		t.Fatalf("after the refused start: phase %s, lease %q, worked %v; want idle, no lease, never worked", got.Phase, got.LeaseHolder,
			got.WorkedAt)
	}
	if evs := h.eventsWith("fix.refused", "names returning: the PR goes back to magnum"); len(evs) != 1 {
		t.Fatalf("fix.refused events %+v, want the return named once", h.events(0, "fix.refused"))
	}
	if reads := fixes.ownerReads(); len(reads) == 0 || !reads[0].leased {
		t.Fatalf("owner reads %+v: the start read the owner row before it wrote its lease", reads)
	}

	h, fixes = fixHarness(t)
	fixes.handOver(shopPR)
	h.queueFix(shopPR, headA)
	h.fixTick()
	reads := fixes.ownerReads()
	if len(h.rt.fixerStarts()) != 1 || len(reads) == 0 || !reads[0].leased {
		t.Fatalf("with the row on factory: %d fixers, owner reads %+v; want one fixer, the lease written before the first read",
			len(h.rt.fixerStarts()), reads)
	}
}

// The fixer acts as its watch's fix identity, else as the poll identity
// (magnum's fallback, the engine owner's ruling for T4a), and a poll
// identity that is a review App is refused, with why: the fixer would push
// and reply as the App magnum reviews or polls as, its replies read as
// magnum's own. A watch with a fixer App of its own starts the fixer as it,
// and one with no fix_identity whose poll identity is your gh login starts
// it as you.
func TestAFixStartRefusesAPollIdentityThatIsAReviewApp(t *testing.T) {
	h, fixes := fixHarness(t)
	h.cfg.Watches[len(h.cfg.Watches)-1].FixIdentity = ""
	fixes.handOver(shopPR)
	w := h.queueFix(shopPR, headA)
	h.fixTick()
	if got := h.rt.fixerStarts(); len(got) != 0 {
		t.Fatalf("a fixer started as the poll identity, a review App: %+v", got[0].Role)
	}
	if got := h.work(w.ID); got.Phase != registry.PRWorkIdle || got.LeaseHolder != "" || !got.WorkedAt.IsZero() {
		t.Fatalf("the refused fix: phase %s, lease %q, worked %v", got.Phase, got.LeaseHolder, got.WorkedAt)
	}
	const why = "the watch example has no fix_identity, and its poll identity talkable-app is a GitHub App magnum reviews or polls as"
	if evs := h.eventsWith("fix.refused", why); len(evs) != 1 {
		t.Fatalf("fix.refused events %+v, want one that says %q", h.events(0, "fix.refused"), why)
	}
	if evs := h.eventsWith("alert", "set the watch's fix_identity to a fixer App of its own"); len(evs) != 1 {
		t.Fatalf("alerts %+v, want the refusal with its remedy", h.events(0, "alert"))
	}

	h, fixes = fixHarness(t)
	h.cfg.Watches[len(h.cfg.Watches)-1].FixIdentity = ""
	h.cfg.Watches[len(h.cfg.Watches)-1].PollIdentity = "zhuravel"
	h.fixerAtWork(fixes, shopPR)
	if got := h.rt.fixerStarts(); got[0].Role.Identity != "zhuravel" || got[0].Input.PushCommand != "" {
		t.Fatalf("the fixer with a gh poll identity runs as %q with push line %q, want as you with git push", got[0].Role.Identity,
			got[0].Input.PushCommand)
	}

	h, fixes = fixHarness(t)
	h.fixerAtWork(fixes, shopPR)
	if got := h.rt.fixerStarts(); got[0].Role.Identity != "fixer-app" || got[0].Input.FixerLogin != "fixer-app[bot]" ||
		!strings.Contains(got[0].Input.PushCommand, "push") {
		t.Fatalf("the fixer with a fixer App runs as %q (login %q, push %q)", got[0].Role.Identity, got[0].Input.FixerLogin,
			got[0].Input.PushCommand)
	}
}

// At most [factory] fix_max_active fix loops are at work at once, across
// fix copies and per-PR checkouts: a third queued fix waits, saying so once,
// claims nothing and takes no lease, and starts once one of the two ends.
// A loop held for its settle still counts while it keeps its checkout.
func TestAThirdFixLoopWaitsForFixMaxActive(t *testing.T) {
	h, fixes := fixHarness(t)
	refs := []PRRef{{Repo: "example/shop", Number: 7}, {Repo: "example/shop", Number: 8}, {Repo: "example/shop", Number: 9}}
	var works []registry.PRWork
	for _, ref := range refs {
		pr := fixes.prs[shopPR]
		pr.URL = fmt.Sprintf("https://github.com/example/shop/pull/%d", ref.Number)
		fixes.prs[ref] = pr
		fixes.handOver(ref)
		works = append(works, h.queueFix(ref, headA))
		h.clock.Add(time.Second) // queued in this order
	}
	h.fixTick()
	h.fixTick()
	starts := h.rt.fixerStarts()
	if len(starts) != 2 || starts[0].Work != works[0].ID || starts[1].Work != works[1].ID {
		t.Fatalf("fixer starts %+v, want the two oldest fixes alone", starts)
	}
	third := h.work(works[2].ID)
	if third.Phase != registry.PRWorkQueued || third.LeaseHolder != "" {
		t.Fatalf("the third fix: phase %s, lease %q; want it queued with no lease", third.Phase, third.LeaseHolder)
	}
	if evs := h.eventsWith("fix.waits", "2 of [factory] fix_max_active = 2 are at work"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the cap named once", h.events(0, "fix.waits"))
	}

	// The first one's turn ends: held for its settle, it keeps its
	// checkout and still counts.
	h.copies.mu.Lock()
	h.copies.fix.reserved = []FixReservation{{WorkID: works[0].ID, Checkout: "fix-example/shop#7", PerPR: true, Repo: "example/shop", Number: 7}}
	h.copies.mu.Unlock()
	_, run := h.turnOf(works[0].ID)
	h.rt.endFixer(run, store.RunEnded, "", false)
	h.fixTick()
	if got := h.work(works[0].ID).Phase; got != registry.PRWorkHeld {
		t.Fatalf("the first loop is %s after its turn ended, want held", got)
	}
	if n := len(h.rt.fixerStarts()); n != 2 {
		t.Fatalf("%d fixers started while a held loop kept its checkout, want 2", n)
	}
	// Its loop is stopped: its checkout goes, and the third starts.
	h.copies.mu.Lock()
	h.copies.fix.reserved = nil
	h.copies.mu.Unlock()
	if q := h.ask(ReqFixStop, FixStopPayload{PRRef: refs[0]}); q.State != registry.RequestDone {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	h.fixTick()
	if starts := h.rt.fixerStarts(); len(starts) != 3 || starts[2].Work != works[2].ID {
		t.Fatalf("fixer starts %+v, want the third once a loop ended", starts)
	}
}

// While [factory] fix is not "on" nothing starts: no import, no lease, no
// claim and no fixer for a queued fix, and a fix request is answered that
// the factory does not fix PRs yet. A loop the lane began before the key
// went off, still before its fixer's turn, goes back in line with no
// fixer.
func TestNothingStartsWhileFixIsOff(t *testing.T) {
	h, fixes := fixHarness(t)
	h.cfg.Factory.Fix = config.FactoryFixOff
	fixes.handOver(shopPR)
	w := h.queueFix(shopPR, headA)
	h.fixTick()
	if got := h.rt.fixerStarts(); len(got) != 0 || h.copies.fixClaims() != 0 {
		t.Fatalf("with fix off: %d fixers, %d claims", len(got), h.copies.fixClaims())
	}
	if got := h.work(w.ID); got.Phase != registry.PRWorkQueued || got.LeaseHolder != "" || !got.WorkedAt.IsZero() {
		t.Fatalf("with fix off the queued fix is %s, lease %q, worked %v", got.Phase, got.LeaseHolder, got.WorkedAt)
	}
	if fixes.imported != 0 {
		t.Fatalf("%d imports ran with fix off", fixes.imported)
	}
	if q := h.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed || !strings.Contains(q.Result, "does not fix PRs yet") {
		t.Fatalf("a fix asked with fix off: %s %q", q.State, q.Result)
	}

	h.cfg.Factory.Fix = config.FactoryFixOn
	h.copies.fix.block = make(chan struct{})
	h.tick()
	if got := h.work(w.ID).Phase; got != registry.PRWorkFixing {
		t.Fatalf("the loop is %s once fix is on and its claim runs, want fixing", got)
	}
	h.cfg.Factory.Fix = config.FactoryFixOff
	close(h.copies.fix.block)
	h.e.waitBackground()
	h.tick()
	if got := h.work(w.ID); got.Phase != registry.PRWorkQueued || got.LeaseHolder != "" {
		t.Fatalf("the loop before its turn with fix off again is %s, lease %q; want back in line", got.Phase, got.LeaseHolder)
	}
	if got := h.rt.fixerStarts(); len(got) != 0 {
		t.Fatalf("%d fixers started once fix went off", len(got))
	}
}
