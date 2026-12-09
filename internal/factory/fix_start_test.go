package factory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// fixGitHub is GitHub as the fix lane reads it: the PR's head (ViewPR),
// headErr failing that read, its base (ViewPR's Base: "" unless set),
// which EditPRBase retargets and records (edits: "#<n> <base>"), and its
// body (PRBody), which an edit with a body file sets (bodies: each such
// edit's file text), and a body-only edit (EditPRBody: edits "#<n> body";
// bodyErr fails each, bodyFails the next that many, bodyTries counts them;
// afterEdit, when set, writes
// the body over after an edit, as a bot does). AttachPRFiles uploads as gh's
// --attach does (attaches: each call's argv and files): an
// "![<token>](<URL>)" line appended for each file whose token is not in
// failAttach, which fails the call; attachSilent has it exit 0 and append
// nothing, as a command that broke its contract does.
type fixGitHub struct {
	mu         sync.Mutex
	head       string
	headErr    error
	views      int
	onView     func() // runs at each read, without the lock
	base       string
	edits      []string
	body       string
	bodies     []string
	bodyErr    error
	bodyTries  int
	bodyFails  int
	afterEdit  func(body string) string
	attaches   []fixAttach
	uploads    int
	failAttach map[string]bool
	// attachSilent: see the type's doc.
	attachSilent bool
}

// fixAttach is one AttachPRFiles call: its folder, argv and files.
type fixAttach struct {
	dir         string
	argv, files []string
}

func (g *fixGitHub) AttachPRFiles(_ context.Context, _ string, _ int, dir string, argv, files []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.attaches = append(g.attaches, fixAttach{dir: dir, argv: slices.Clone(argv), files: slices.Clone(files)})
	if g.attachSilent {
		return nil
	}
	var failed []string
	for _, f := range files {
		_, token, _ := strings.Cut(f, "#")
		if g.failAttach[token] {
			failed = append(failed, token)
			continue
		}
		g.uploads++
		g.body = strings.TrimRight(g.body, " \t\r\n") + fmt.Sprintf("\n\n![%s](https://github.com/user-attachments/assets/0000-%04d)", token,
			g.uploads)
	}
	if len(failed) > 0 {
		return fmt.Errorf("upload of %s failed: HTTP 502", strings.Join(failed, ", "))
	}
	return nil
}

func (g *fixGitHub) EditPRBase(_ context.Context, _ string, number int, base, bodyFile string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if bodyFile != "" {
		b, err := os.ReadFile(bodyFile)
		if err != nil {
			return err
		}
		g.body, g.bodies = string(b), append(g.bodies, string(b))
	}
	g.edits = append(g.edits, fmt.Sprintf("#%d %s", number, base))
	g.base = base
	return nil
}

func (g *fixGitHub) EditPRBody(_ context.Context, _ string, number int, bodyFile string) error {
	b, err := os.ReadFile(bodyFile)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.bodyTries++
	if g.bodyErr != nil {
		return g.bodyErr
	}
	if g.bodyFails > 0 {
		g.bodyFails--
		return errors.New("HTTP 502: the edit failed")
	}
	g.body, g.bodies = string(b), append(g.bodies, string(b))
	g.edits = append(g.edits, fmt.Sprintf("#%d body", number))
	if g.afterEdit != nil {
		g.body = g.afterEdit(g.body)
	}
	return nil
}

func (g *fixGitHub) PRBody(context.Context, string, int) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.body, nil
}

func (g *fixGitHub) ViewPR(_ context.Context, _ string, number int) (PRView, error) {
	g.mu.Lock()
	on := g.onView
	g.mu.Unlock()
	if on != nil {
		on()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.views++
	if g.headErr != nil {
		return PRView{}, g.headErr
	}
	return PRView{Number: number, HeadSHA: g.head, Base: g.base}, nil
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

// A return that lands between the start and the fixer's pane starts no
// fixer (the reviewer's P3-1 on T4a.1): the claim of the checkout may take
// a fetch's time, so the owner row is read once more, under the lease,
// right before the pane starts (startTurn). magnum's registry here answers
// factory to the start's read and returning to every read after the claim
// began: no StartFixer call, the lease released, the work idle, and
// fix.refused naming the return.
func TestAReturnBeforeThePaneStartsNoFixer(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.answer = func(PRRef, bool) (fixwork.FixOwner, bool, error) {
		if h.copies.fixClaims() > 0 {
			return fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: flipAt.Add(time.Minute), Flipped: flipAt}, true, nil
		}
		return fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: flipAt}, true, nil
	}
	w := h.queueFix(shopPR, headA)
	h.fixTick()
	if n := h.copies.fixClaims(); n == 0 {
		t.Fatal("no claim: the start did not get past its first owner read")
	}
	if got := h.rt.fixerStarts(); len(got) != 0 {
		t.Fatalf("%d fixers started over a return that landed after the claim", len(got))
	}
	if got := h.work(w.ID); got.LeaseHolder != "" || got.Phase != registry.PRWorkIdle {
		t.Fatalf("after the refusal before the pane: phase %s, lease %q; want idle with no lease", got.Phase, got.LeaseHolder)
	}
	if evs := h.eventsWith("fix.refused", "names returning: the PR goes back to magnum"); len(evs) != 1 {
		t.Fatalf("fix.refused events %+v, want the return named once", h.events(0, "fix.refused"))
	}
	if reads := fixes.ownerReads(); len(reads) < 2 || !reads[len(reads)-1].leased {
		t.Fatalf("owner reads %+v, want the read before the pane made under the factory's lease", reads)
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
// the factory fixes no PR while it is off. A loop the lane began before the key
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
	if q := h.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed || !strings.Contains(q.Result, "the factory fixes no PR while it is off") {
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

// refusedBeforeWork checks that PR work id's start was refused before it
// worked the PR (P2-1 of the reviewer's T4a.1 review): no fixer and no
// claim, the work back to idle with no lease and worked_at unset (a fix
// that never ran must not block a return to magnum), and one fix.refused
// that says want.
func (h *harness) refusedBeforeWork(id int64, want string) {
	h.t.Helper()
	if got := h.rt.fixerStarts(); len(got) != 0 {
		h.t.Fatalf("a fixer started: review %q, file %q", got[0].Input.ReviewURL, got[0].Input.ReviewFile)
	}
	if n := h.copies.fixClaims(); n != 0 {
		h.t.Fatalf("%d checkouts claimed for a fix with nothing to fix", n)
	}
	if got := h.work(id); got.Phase != registry.PRWorkIdle || got.LeaseHolder != "" || !got.WorkedAt.IsZero() {
		h.t.Fatalf("the refused fix: phase %s, lease %q, worked %v; want idle, no lease, never worked", got.Phase, got.LeaseHolder,
			got.WorkedAt)
	}
	if evs := h.eventsWith("fix.refused", want); len(evs) != 1 {
		h.t.Fatalf("fix.refused events %+v, want one that says %q", h.events(0, "fix.refused"), want)
	}
}

// setFixPR changes PR ref as magnum's registry has it.
func (f *fakeMagnumFixes) setFixPR(ref PRRef, edit func(pr *FixPR)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr := f.prs[ref]
	edit(&pr)
	f.prs[ref] = pr
}

// A queued fix reads magnum's review again at its start, under the
// factory's lease, as fixAskable reads it when the fix is asked (P2-1 of
// the reviewer's T4a.1 review): a fix waits for fix_max_active, maybe
// long, and the review it was asked on may no longer be magnum's last. A
// last review that found nothing to fix (a clean APPROVE of magnum's
// review again of the head) and no review at all each start no fixer: the
// fix goes back to idle with fix.refused naming why, its lease released
// and worked_at unset. A last review that still has findings starts the
// fixer on that review. The reviews are of the head the fix was asked at:
// a fix whose PR moved off it is dropped (T4a.3b's J1,
// TestAFixAskedDuringADrainIsDroppedWhenTheHeadMoved), whatever magnum's
// review of the new head found.
func TestAQueuedFixWhoseReviewHasNothingToFixAtItsStartStartsNoFixer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		review func(pr *FixPR)
		want   string
	}{
		{"a clean review again of the head", func(pr *FixPR) {
			pr.Review = store.ReviewSummary{RunID: "r-review-2", SHA: headA, URL: "https://github.com/example/shop/pull/7#pullrequestreview-2",
				Event: "APPROVE"}
		}, "magnum's last review of the PR, at aaaaaaa, found nothing to fix"},
		{"no review", func(pr *FixPR) { pr.HasReview, pr.Review = false, store.ReviewSummary{} },
			"magnum has posted no review of the PR: nothing to fix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, fixes := fixHarness(t)
			fixes.handOver(shopPR)
			h.tick() // the import
			if _, err := h.e.fixQueue(h.ctx, shopPR); err != nil {
				t.Fatal(err)
			}
			w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
			if err != nil {
				t.Fatal(err)
			}
			fixes.setFixPR(shopPR, tc.review)
			h.fixTick()
			h.refusedBeforeWork(w.ID, tc.want)
		})
	}

	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	h.tick()
	if _, err := h.e.fixQueue(h.ctx, shopPR); err != nil {
		t.Fatal(err)
	}
	const last = "https://github.com/example/shop/pull/7#pullrequestreview-2"
	fixes.setFixPR(shopPR, func(pr *FixPR) {
		pr.Review = store.ReviewSummary{RunID: "r-review-2", SHA: headA, URL: last, Counts: [4]int{0, 0, 1, 0}, Event: "REQUEST_CHANGES"}
	})
	h.fixTick()
	if got := h.rt.fixerStarts(); len(got) != 1 || got[0].Input.ReviewURL != last {
		t.Fatalf("fixer starts %+v, want one on magnum's last review, which has a finding", got)
	}
}

// An imported held fix starts only where magnum would have started it
// (startHeldFix, P2-1 of the reviewer's T4a.1 review): a held fix left at
// the switch becomes a queued fix at the head it was asked on, and its
// start keeps magnum's rule. With no review of the PR, no fixer starts;
// with the PR moved off the head the fix was held at, the fix is dropped,
// naming both heads; each goes back to idle with fix.refused, its lease
// released and worked_at unset. With findings at the held head, the fixer
// starts on that review.
func TestAnImportedHeldFixStartsOnlyWhereMagnumWouldHaveStartedIt(t *testing.T) {
	held := FixImport{Held: &fixwork.HeldFix{At: flipAt.Add(-time.Minute), Head: headA, By: "magnum fix"}}
	for _, tc := range []struct {
		name string
		pr   func(pr *FixPR)
		want string
	}{
		{"no review", func(pr *FixPR) { pr.HasReview, pr.Review = false, store.ReviewSummary{} },
			"magnum has posted no review of the PR: nothing to fix"},
		{"the PR moved off the held head", func(pr *FixPR) {
			pr.Head = headB
			pr.Review = store.ReviewSummary{RunID: "r-review-2", SHA: headB, URL: "https://github.com/example/shop/pull/7#pullrequestreview-2",
				Counts: [4]int{0, 1, 0, 0}, Event: "REQUEST_CHANGES"}
		}, "the PR's head moved to bbbbbbb since the fix magnum held was asked on aaaaaaa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, fixes := fixHarness(t)
			fixes.handOver(shopPR)
			fixes.imports[shopPR] = held
			fixes.setFixPR(shopPR, tc.pr)
			h.fixTick()
			w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
			if err != nil {
				t.Fatal(err)
			}
			if evs := h.eventsWith("fix.imported", "the held fix is queued at aaaaaaa"); len(evs) != 1 {
				t.Fatalf("fix.imported %+v, want the held fix queued", h.events(0, "fix.imported"))
			}
			h.refusedBeforeWork(w.ID, tc.want)
		})
	}

	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	fixes.imports[shopPR] = held
	h.fixTick()
	if got := h.rt.fixerStarts(); len(got) != 1 || got[0].Input.ReviewURL != fixes.prs[shopPR].Review.URL {
		t.Fatalf("fixer starts %+v, want one on the review with findings at the held head", got)
	}

	// A fix you ask after the held one was dropped is yours, at the
	// newest head: the held fix's rule is not its.
	h, fixes = fixHarness(t)
	fixes.handOver(shopPR)
	fixes.imports[shopPR] = held
	fixes.setFixPR(shopPR, func(pr *FixPR) {
		pr.Head = headB
		pr.Review = store.ReviewSummary{RunID: "r-review-2", SHA: headB, URL: "https://github.com/example/shop/pull/7#pullrequestreview-2",
			Counts: [4]int{0, 1, 0, 0}, Event: "REQUEST_CHANGES"}
	})
	h.fixTick()
	if _, err := h.e.fixQueue(h.ctx, shopPR); err != nil {
		t.Fatal(err)
	}
	h.fixTick()
	if got := h.rt.fixerStarts(); len(got) != 1 || got[0].Input.ReviewURL != "https://github.com/example/shop/pull/7#pullrequestreview-2" {
		t.Fatalf("fixer starts %+v, want one for the fix you asked at the newest head", got)
	}
}

// A fixer App's tokens reach its token_repositories alone: on a PR of
// another repository the mint still works and the fixer edits and commits
// as the bot, and then every gh call and its push fail. So a fix of such a
// PR is refused before anything starts, naming the key to add, at its ask
// and at its start (a queued fix the configuration changed under), and a
// PR of a repository the list names (any case) starts as before (the port
// of the engine's test of this name).
func TestPrepareFixRefusesARepositoryTheFixerAppsTokensDoNotReach(t *testing.T) {
	narrow := func(r *settleRig, repos ...string) {
		for i := range r.cfg.Identities {
			if r.cfg.Identities[i].Name == "fixer-app" {
				r.cfg.Identities[i].TokenRepositories = repos
			}
		}
	}
	const want = "the fixer App fixer-app's tokens do not reach example/shop: add shop to its token_repositories"
	r := newSettleRig(t)
	narrow(r, "shop-esp")
	r.fixes.handOver(shopPR)
	w, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.Set("flipped_at", flipAt)
		u.Set("imported_at", flipAt)
	}); err != nil {
		t.Fatal(err)
	}
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed || q.Result != want {
		t.Fatalf("the fix: %s %q, want failed %q", q.State, q.Result, want)
	}
	r.queueFix(shopPR, headA) // a fix queued before the change
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 0 || r.copies.fixClaims() != 0 {
		t.Fatalf("%d fixers and %d claims for a repository the App's tokens do not reach", n, r.copies.fixClaims())
	}
	if evs := r.eventsWith("fix.refused", want); len(evs) != 1 {
		t.Fatalf("fix.refused %+v, want the start refused saying %q", r.events(0, "fix.refused"), want)
	}

	r = newSettleRig(t)
	narrow(r, "shop-esp", "Shop")
	r.fixerAtWork(r.fixes, shopPR)
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers for a repository the list names, want one", n)
	}
}

// A fixer App's prompt names the `magnum push` line of its checkout, with
// the PR's base, and the App's login; a gh fixer's names neither, since it
// pushes with git push as you (the port of the engine's test of this name;
// its external file's fixer field is T4a.3's, with that file).
func TestAnAppFixersPromptNamesMagnumPushAndItsLogin(t *testing.T) {
	for _, tc := range []struct {
		name, identity string
		push           bool
		login          string
	}{
		{"app", "fixer-app", true, "fixer-app[bot]"},
		{"gh", "zhuravel", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = tc.identity
			r.fixerAtWork(r.fixes, shopPR)
			in := r.rt.fixerStarts()[0].Input
			want := ""
			if tc.push {
				want = agents.PushLine(r.layout.Binary(), r.layout.FactoryCheckout("example/shop", 7), "master")
			}
			if in.PushCommand != want || in.FixerLogin != tc.login {
				t.Fatalf("push %q, login %q; want %q, %q", in.PushCommand, in.FixerLogin, want, tc.login)
			}
		})
	}
}
