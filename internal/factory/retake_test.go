package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The images of the shop PR's description (shopBody): the login page's and
// the reset page's, which a fix can make stale, and the settings page's.
const (
	loginShot = "https://github.com/user-attachments/assets/5e2b1c3a-1111-4c4c-9a9a-0000000000a1"
	resetShot = "https://github.com/user-attachments/assets/5e2b1c3a-2222-4c4c-9a9a-0000000000b2"
	keptShot  = "https://github.com/user-attachments/assets/5e2b1c3a-3333-4c4c-9a9a-0000000000c3"
)

// shopBody is the shop PR's description: two <img> tags and a markdown
// image, as a PR skill writes them.
const shopBody = "Adds a passkey sign-in.\n\n## Screenshots\n\n<img width=\"480\" alt=\"Login page with a passkey button\" src=\"" +
	loginShot + "\">\n\n<img width=\"480\" alt=\"Reset page\" src=\"" + resetShot + "\">\n\n![Settings page](" + keptShot + ")\n"

// staleEntry is a fixer's "## Stale screenshots" entry of image url, its
// page and state.
func staleEntry(url, page, state string) string {
	return url + " " + page + " " + state + ": the button's label changed"
}

// upload is the URL the fake GitHub gives the n-th upload (fixGitHub).
func upload(n int) string {
	return fmt.Sprintf("https://github.com/user-attachments/assets/0000-%04d", n)
}

// retakeRig is the settle rig with the shop repository's fix copies and QA
// block, the fix copy fix1 on port 3001, the PR's description shopBody, a
// server probe that answers once fix1's server runs (unless down), the PR
// open in magnum's registry, and
// the retake walker's turn (walk): it captures each image of its run's
// images.json, or blocks the ones blocks names (by their page) for the
// walk's number; lands, when set, is the page its probe of an image's page
// landed on (a redirect) in a walk.
type retakeRig struct {
	*settleRig
	mu     sync.Mutex
	down   bool
	walks  int
	blocks func(walk int, page string) string
	lands  func(walk int, page string) string
	prompt []string
}

func newRetakeRig(t *testing.T) *retakeRig {
	t.Helper()
	r := &retakeRig{settleRig: newSettleRig(t)}
	r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, config.FactoryRepo{Repo: "example/shop", CopyName: "fix{n}", Server: "bin/dev",
		FixCopies: 1, Env: map[string]string{"PORT": "300{n}"}, QA: &config.FactoryQA{When: "bin/user-facing",
			URL: "http://app.example.localhost:{port}", Ready: "/up", Boot: config.Duration{Duration: 5 * time.Minute},
			Cap: config.Duration{Duration: 30 * time.Minute}, MaxPages: 12, Fixes: 2}})
	path := filepath.Join(r.layout.Home, "copies", "fix1")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	r.copies.mu.Lock()
	r.copies.fix.claimed = FixCheckout{Name: "fix1", Path: path, Number: 1, Head: headA, Port: 3001, Env: map[string]string{"PORT": "3001"}}
	r.copies.mu.Unlock()
	r.gh.mu.Lock()
	r.gh.body = shopBody
	r.gh.mu.Unlock()
	r.fixes.setCI(func(ci *FixCIPR) { ci.Found, ci.PR.GHState = true, store.GHOpen })
	r.seams()
	return r
}

// seams puts the rig's server probe, timer and walker on the engine (again
// after a restart).
func (r *retakeRig) seams() {
	r.e.qaProbe = func(context.Context, string, string) (int, error) {
		r.mu.Lock()
		down := r.down
		r.mu.Unlock()
		if r.copies.serverUp("fix1") && !down {
			return 200, nil
		}
		r.clock.Add(time.Minute)
		return 0, errRefused
	}
	r.e.after = func(d time.Duration) <-chan time.Time {
		if d != qaProbeEvery {
			return nil
		}
		c := make(chan time.Time)
		close(c)
		return c
	}
	r.rt.mu.Lock()
	r.rt.onAskFix = r.walk
	r.rt.mu.Unlock()
}

// retakeImage is an image of a walk's images.json.
type retakeImage struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	State string `json:"state"`
}

// walk is fx-qa-retake's turn on PR work w: each image of its run's
// images.json captured (a PNG, the probe with the run's nonce on port
// 3001, an empty console log) or blocked, then verdict.json at the
// retake's head.
func (r *retakeRig) walk(w registry.PRWork, role config.Role, prompt string) {
	r.mu.Lock()
	r.walks++
	n, blocks, lands := r.walks, r.blocks, r.lands
	r.prompt = append(r.prompt, prompt)
	r.mu.Unlock()
	if role.Name != config.FactoryRetakeWalkerRole {
		r.t.Errorf("the retake asked %s, want %s", role.Name, config.FactoryRetakeWalkerRole)
	}
	rec, ok, err := r.e.readRetake(w)
	if err != nil || !ok || rec.Run == nil {
		r.t.Errorf("the walker's retake %+v (%v, %v), want one with its run", rec, ok, err)
		return
	}
	dir := filepath.Join(r.e.workDir(w), filepath.FromSlash(rec.Run.Dir))
	var images []retakeImage
	if b, err := os.ReadFile(filepath.Join(dir, retakeImagesFile)); err != nil || json.Unmarshal(b, &images) != nil {
		r.t.Errorf("the walk's images.json: %v", err)
		return
	}
	probe, err := os.ReadFile(filepath.Join("testdata", "qa", "clean-tooltip.json"))
	if err != nil {
		r.t.Error(err)
		return
	}
	v := QAVerdict{Version: QAVerdictVersion, Head: rec.Head, Summary: "retaken"}
	for i, img := range images {
		if blocks != nil {
			if why := blocks(n, img.Path); why != "" {
				v.Blocked = append(v.Blocked, QABlocked{What: img.ID, Why: why})
				continue
			}
		}
		base, at := fmt.Sprintf("pages/%02d", i+1), img.Path
		if lands != nil {
			at = lands(n, img.Path)
		}
		page := strings.NewReplacer(`"n0nce"`, `"`+rec.Run.Nonce+`"`, `:3001/settings/security"`, `:3001`+at+`"`).Replace(string(probe))
		files := map[string]string{base + ".png": pngMagic + "the page", base + ".json": page, fmt.Sprintf("console/%02d.log", i+1): ""}
		for name, text := range files {
			err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700)
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600)
			}
			if err != nil {
				r.t.Error(err)
				return
			}
		}
		v.Pages = append(v.Pages, QAPage{ID: img.ID, Path: img.Path, State: img.State, Side: "after", Shot: base + ".png",
			Probe: base + ".json", Console: fmt.Sprintf("console/%02d.log", i+1), Status: 200})
	}
	b, err := json.Marshal(v)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, qaVerdictFile), b, 0o600)
	}
	if err != nil {
		r.t.Error(err)
	}
}

// staleTurn runs the fixer's turn on the shop PR: it pushes headB and lists
// entries under "## Stale screenshots", nothing under Needs you; the loop
// then waits for magnum's re-review.
func (r *retakeRig) staleTurn(entries ...string) registry.PRWork {
	r.t.Helper()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	path := r.report(run, []string{headB[:7]})
	b, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, []byte("## Stale screenshots\n- "+strings.Join(entries, "\n- ")+"\n")...), 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	return w
}

// endsClean has magnum's re-review of the push find nothing: the loop ends
// clean, idle.
func (r *retakeRig) endsClean(w registry.PRWork) {
	r.t.Helper()
	r.reviewedClean(w)
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		r.t.Fatalf("the loop is %s, want it ended idle", got.Phase)
	}
}

// reviewedClean is magnum's re-review of the push that finds nothing: the
// next tick ends the loop.
func (r *retakeRig) reviewedClean(w registry.PRWork) {
	r.t.Helper()
	ref := r.inReview(w)
	r.reviewSays(7002, "talkable", reReviewBody())
	r.reReviewKeeps(ref, 7002, "APPROVE", [4]int{}, [4]int{})
}

// retake is PR work w's retake record, which must read.
func (r *retakeRig) retake(w registry.PRWork) retakeRecord {
	r.t.Helper()
	rec, ok, err := r.e.readRetake(w)
	if err != nil || !ok {
		r.t.Fatalf("PR work %d's retake: %+v, %v, %v", w.ID, rec, ok, err)
	}
	return rec
}

// body is the PR's description now.
func (r *retakeRig) body() string {
	r.gh.mu.Lock()
	defer r.gh.mu.Unlock()
	return r.gh.body
}

// released counts the fix lane's releases of PR work w's checkout.
func (r *retakeRig) released(w registry.PRWork) int {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	n := 0
	for _, id := range r.copies.fix.released {
		if id == w.ID {
			n++
		}
	}
	return n
}

// askFixes are the runtime's AskFix calls so far.
func (r *retakeRig) askFixes() []askFixCall {
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	return slices.Clone(r.rt.askFixes)
}

// stoppedServers are the copies whose servers stopped, in order.
func (r *retakeRig) stoppedServers() []string {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	return slices.Clone(r.copies.stopped)
}

// needItems is what waits on you now, as the toast and needs.json count it
// (the rig has no notifier, so the delivery reads no alert: the PR's
// alerts that count are taken as delivered).
func (r *retakeRig) needItems() []NeedItem {
	r.t.Helper()
	tasks, err := r.reg.Tasks(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	var standing []*pendingAlert
	for _, ev := range r.eventsWith("alert", "example/shop#7") {
		if r.e.alertCounts(r.ctx, tasksByID(tasks), ev) {
			standing = append(standing, &pendingAlert{ev: ev, key: alertKey(ev), line: alertLine(ev.Text)})
		}
	}
	return r.e.needsOf(r.ctx, tasks, standing)
}

// A fixer whose pushed commits made two screenshots of the description
// stale lists them under "## Stale screenshots" (its prompt asks it to:
// RetakeShots), never under Needs you. The loop holds nothing for them,
// ends clean, and at its end the factory retakes them: the fix copy's
// server boots, fx-qa-retake captures both pages on the fix row in the fix
// copy, the PNGs go up as gh's --attach does, and one edit swaps only those
// two images' URLs (the tags, their alt texts and the third image kept)
// and drops the appended lines. One news alert names them; nothing is
// raised or asked of you, and the server, the browser and the fix copy go
// once the walk ends. Mutant: the entries read as Needs you (the loop held
// for your call), or the swap left the appended lines in.
func TestAStaleScreenshotIsRetakenAtTheLoopsEndNotAskedOfYou(t *testing.T) {
	r := newRetakeRig(t)
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out, the passkey button shown"), staleEntry(resetShot, "/password/reset",
		"the reset form open"))
	if starts := r.rt.fixerStarts(); len(starts) == 0 || !starts[0].Input.RetakeShots {
		t.Fatalf("the fixer's prompt input %+v, want RetakeShots", starts)
	}
	r.endsClean(w)
	l := r.loop(w.ID)
	if len(l.NeedsYou) != 0 || l.Attention != nil || len(l.Shots) != 2 {
		t.Fatalf("the loop's needs %q, attention %+v, shots %+v: want no call and both images listed", l.NeedsYou, l.Attention, l.Shots)
	}
	if r.released(w) != 0 {
		t.Fatalf("the loop's end let the fix copy go before the retake's walk")
	}
	r.finished(w, 8)
	rec := r.retake(w)
	if rec.Step != retakeDone {
		t.Fatalf("the retake is %s (%s), want done", rec.Step, rec.Why)
	}
	want := strings.NewReplacer(loginShot, upload(1), resetShot, upload(2)).Replace(shopBody)
	if got := r.body(); got != want {
		t.Fatalf("the description:\n%q\nwant only the two stale images swapped:\n%q", got, want)
	}
	asks := r.askFixes()
	if len(asks) != 1 || asks[0].dir != r.copies.fix.claimed.Path || asks[0].env[qaEnvCDP] == "" {
		t.Fatalf("the walker's asks %+v, want one in the fix copy with the factory's Chrome", asks)
	}
	if alerts := r.alertsOf(w); len(alerts) != 1 || alerts[0].Text != workKey(w)+": the factory retook 2 screenshots its fix made stale, "+
		"and the description shows them now: /login, /password/reset" {
		t.Fatalf("the alerts %+v, want one news alert naming both", alerts)
	}
	if evs := r.events(0, "fix.needs_you"); len(evs) != 0 {
		t.Errorf("fix.needs_you %+v, want none", evs)
	}
	if got := r.reqs.attentions(t); len(got) != 0 {
		t.Errorf("attention raised %+v, want none", got)
	}
	if !slices.Contains(r.stoppedServers(), "fix1") || r.released(w) != 1 {
		t.Errorf("the fix copy's server stopped %v and the copy released %d times, want both once the walk ended", r.stoppedServers(),
			r.released(w))
	}
	if items := r.needItems(); len(items) != 0 {
		t.Errorf("what waits on you %+v, want nothing", items)
	}
	for _, want := range []struct{ phase, text string }{
		{registry.PhaseBegin, "uploads 2 images (gh pr edit --attach, as your login)"},
		{registry.PhaseOK, "2 images went up"},
		{registry.PhaseBegin, "edits the PR's description: swaps in 2 new images"},
		{registry.PhaseOK, "the description shows 2 new images; it reads it again in 5 minutes"},
	} {
		if evs := r.retakeEvents(want.text); len(evs) != 1 || evs[0].Phase != want.phase {
			t.Errorf("the events of %q: %+v, want one %s", want.text, evs, want.phase)
		}
	}
}

// tickUntil runs the fix lane's ticks until done holds, at most n of them,
// and reports whether it holds.
func (r *retakeRig) tickUntil(n int, done func() bool) bool {
	r.t.Helper()
	for range n {
		if done() {
			return true
		}
		r.fixTick()
	}
	return done()
}

// stepIs is a condition of tickUntil: PR work w's retake is at step.
func (r *retakeRig) stepIs(w registry.PRWork, step string) func() bool {
	return func() bool { return r.retake(w).Step == step }
}

// walkerAway makes the walker take its turn without a verdict (it is at
// work) until the test writes one (r.walk).
func (r *retakeRig) walkerAway() {
	r.rt.mu.Lock()
	r.rt.onAskFix = func(registry.PRWork, config.Role, string) {}
	r.rt.mu.Unlock()
}

// setBody makes the PR's description body now, as a person or a bot
// edits it.
func (r *retakeRig) setBody(body string) {
	r.gh.mu.Lock()
	defer r.gh.mu.Unlock()
	r.gh.body = body
}

// attaches are the uploads' calls so far.
func (r *retakeRig) attaches() []fixAttach {
	r.gh.mu.Lock()
	defer r.gh.mu.Unlock()
	return slices.Clone(r.gh.attaches)
}

// retakeEvents are the fix.retake events whose words hold part.
func (r *retakeRig) retakeEvents(part string) []registry.Event {
	r.t.Helper()
	var out []registry.Event
	for _, ev := range r.eventsWith("fix.retake", "example/shop#7") {
		if strings.Contains(ev.Text, part) {
			out = append(out, ev)
		}
	}
	return out
}

// shopRepo is the shop repository's [[factory.repo]] of the rig, to edit.
func (r *retakeRig) shopRepo() *config.FactoryRepo {
	return &r.cfg.Factory.Repos[len(r.cfg.Factory.Repos)-1]
}

// A repository whose fixes cannot run the app gets the factory's own alert
// at the loop's end, never "yours to take": one with no [factory.repo.qa],
// and one whose fixes run in per-PR checkouts (no fix_copies), where no
// server runs. The alert names the configuration to add, what waits on
// you lists it as the factory's (NeedFactory), the fix copy goes at the
// end as before, nothing walks and the description stays. Mutant: the
// retake asked the walker anyway, or its alert read as your call.
func TestARetakeWithoutAQABlockIsTheFactorysAlert(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*config.FactoryRepo)
		why  string
	}{
		"no QA block": {func(repo *config.FactoryRepo) { repo.QA = nil },
			"example/shop has no [factory.repo.qa]: add one (and fix_copies) to its [[factory.repo]]"},
		"per-PR checkouts": {func(repo *config.FactoryRepo) { repo.FixCopies = 0 },
			"the fixes of example/shop run in per-PR checkouts, which run no server: set fix_copies in its [[factory.repo]]"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRetakeRig(t)
			c.edit(r.shopRepo())
			w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"), staleEntry(resetShot, "/password/reset", "the form open"))
			r.endsClean(w)
			if rec := r.retake(w); rec.Step != retakeFailed || rec.Why != c.why {
				t.Fatalf("the retake is %s (%s), want failed: %s", rec.Step, rec.Why, c.why)
			}
			if r.released(w) != 1 {
				t.Errorf("the copy released %d times, want once at the loop's end", r.released(w))
			}
			want := workKey(w) + ": the factory could not retake 2 screenshots its fix made stale: " + c.why
			if alerts := r.alertsOf(w); len(alerts) != 1 || alerts[0].Text != want {
				t.Errorf("the alerts %+v, want one: %s", alerts, want)
			}
			items := r.needItems()
			if len(items) != 1 || items[0].Kind != NeedFactory || items[0].Wait != "retake failed" || items[0].Key != "example/shop#7" {
				t.Errorf("what waits %+v, want the PR's retake as the factory's own wait", items)
			}
			r.fixTick()
			if asks := r.askFixes(); len(asks) != 0 || r.body() != shopBody || len(r.events(0, "fix.needs_you")) != 0 {
				t.Errorf("asks %+v and the description %q (needs you %d), want no walk, the description as it was, no call", asks, r.body(),
					len(r.events(0, "fix.needs_you")))
			}
		})
	}
}

// A server that does not answer gets one more boot in the pass; a pass
// whose boots failed lets the fix copy go and the next pass comes after 15
// minutes, the last after an hour more; then the retake is the factory's
// alert, with the boot's words and the server's log, and the walker was
// never asked. No pass starts before its time. Mutant: one boot per pass,
// or passes back to back.
func TestARetakeWhoseServerDoesNotStartTriesAgainThenAlerts(t *testing.T) {
	r := newRetakeRig(t)
	r.mu.Lock()
	r.down = true
	r.mu.Unlock()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.endsClean(w)
	passes := func(n int) func() bool { return func() bool { return r.retake(w).Passes == n } }
	if !r.tickUntil(6, passes(1)) {
		t.Fatalf("the retake %+v, want its first pass failed", r.retake(w))
	}
	if got := len(r.stoppedServers()); got != 2 || r.released(w) != 1 {
		t.Fatalf("servers stopped %d, copy released %d times after pass 1, want 2 boots stopped and the copy let go", got, r.released(w))
	}
	if evs := r.retakeEvents("pass 1 of the retake failed: the copy's server did not answer /up within 5m0s"); len(evs) != 1 ||
		!strings.Contains(evs[0].Text, "the next pass in 15 minutes") {
		t.Fatalf("pass 1's words %+v, want the boot's cause and the wait of 15 minutes", evs)
	}
	r.clock.Add(10 * time.Minute)
	r.fixTick()
	if got := len(r.stoppedServers()); got != 2 {
		t.Fatalf("a pass started before its time: %d servers stopped", got)
	}
	r.clock.Add(10 * time.Minute)
	if !r.tickUntil(6, passes(2)) {
		t.Fatalf("the retake %+v, want its second pass failed", r.retake(w))
	}
	r.clock.Add(time.Hour)
	if !r.tickUntil(6, r.stepIs(w, retakeFailed)) {
		t.Fatalf("the retake %+v, want failed after its third pass", r.retake(w))
	}
	alerts := r.alertsOf(w)
	if len(alerts) != 1 || !strings.HasPrefix(alerts[0].Text, workKey(w)+": the factory could not retake 1 screenshot its fix made stale: "+
		"the copy's server did not answer /up within 5m0s") || !strings.Contains(alerts[0].Text, "(log: ") {
		t.Fatalf("the alerts %+v, want one naming the boot's failure and the log", alerts)
	}
	if got := len(r.stoppedServers()); got != 6 || r.released(w) != 3 || len(r.askFixes()) != 0 {
		t.Errorf("servers stopped %d, copy released %d, walker asked %d times: want 3 passes of 2 boots, each pass's copy let go, no walk",
			got, r.released(w), len(r.askFixes()))
	}
	if items := r.needItems(); len(items) != 1 || items[0].Kind != NeedFactory {
		t.Errorf("what waits %+v, want the retake as the factory's own wait", items)
	}
}

// An upload that put up one of two images swaps that one in at once (its
// appended line dropped) and tries the other a minute later, alone; the
// second try swaps it too and the news alert names both. Mutant: the try
// uploaded both again, or the first image waited for the second.
func TestAPartialUploadKeepsWhatUploadedAndTriesTheRest(t *testing.T) {
	r := newRetakeRig(t)
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"), staleEntry(resetShot, "/password/reset", "the form open"))
	r.endsClean(w)
	reset := r.token(w, 1)
	r.gh.mu.Lock()
	r.gh.failAttach = map[string]bool{reset: true}
	r.gh.mu.Unlock()
	if !r.tickUntil(4, func() bool { return r.retake(w).Uploads == 1 }) {
		t.Fatalf("the retake %+v, want its first upload try failed", r.retake(w))
	}
	if got, want := r.body(), strings.Replace(shopBody, loginShot, upload(1), 1); got != want {
		t.Fatalf("the description after the partial upload:\n%q\nwant the login image swapped alone:\n%q", got, want)
	}
	if evs := r.retakeEvents("upload try 1: 1 image did not go up: upload of " + reset + " failed: HTTP 502; it tries again in 1 minute"); len(evs) != 1 {
		t.Fatalf("the first try's words: %+v", r.eventsWith("fix.retake", "example/shop#7"))
	}
	r.gh.mu.Lock()
	r.gh.failAttach = nil
	r.gh.mu.Unlock()
	r.clock.Add(time.Minute)
	if !r.doneBy(w, 6) {
		t.Fatalf("the retake %+v, want done", r.retake(w))
	}
	want := strings.NewReplacer(loginShot, upload(1), resetShot, upload(2)).Replace(shopBody)
	if got := r.body(); got != want {
		t.Fatalf("the description:\n%q\nwant both swapped:\n%q", got, want)
	}
	if a := r.attaches(); len(a) != 2 || len(a[1].files) != 1 || !strings.HasSuffix(a[1].files[0], "#"+reset) {
		t.Errorf("the uploads %+v, want the second try to upload the reset image alone", a)
	}
	if alerts := r.alertsOf(w); len(alerts) != 1 || !strings.HasSuffix(alerts[0].Text, "shows them now: /login, /password/reset") {
		t.Errorf("the alerts %+v, want one news alert naming both pages", alerts)
	}
}

// The description is read fresh for each step. A bot that writes the
// description over after the swap (a PR agent publishing its summary with
// the old images) is caught by the read-back: the next try, a minute
// later, swaps the bot's description again, with no new upload. An image
// someone took out of the description during the walk is dropped, said
// once, and the rest goes on. Mutant: the swap was trusted unread, or the
// factory wrote back its own earlier description over the bot's.
func TestABodyEditedDuringTheRetakeIsReadAgain(t *testing.T) {
	t.Run("a bot writes it over", func(t *testing.T) {
		r := newRetakeRig(t)
		bot := "## Summary by the PR agent\n\nAdds passkeys.\n\n" + shopBody
		edits := 0
		r.gh.mu.Lock()
		r.gh.afterEdit = func(body string) string {
			edits++
			if edits == 1 {
				return bot
			}
			return body
		}
		r.gh.mu.Unlock()
		w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"), staleEntry(resetShot, "/password/reset", "the form open"))
		r.endsClean(w)
		if !r.tickUntil(4, func() bool { return r.retake(w).Uploads == 1 }) {
			t.Fatalf("the retake %+v, want its first try to find the swap gone", r.retake(w))
		}
		if evs := r.retakeEvents("upload try 1: the description did not keep the swap of 2 images (written over in between)"); len(evs) != 1 {
			t.Fatalf("the first try's words: %+v", r.eventsWith("fix.retake", "example/shop#7"))
		}
		r.clock.Add(time.Minute)
		if !r.doneBy(w, 6) {
			t.Fatalf("the retake %+v, want done", r.retake(w))
		}
		want := strings.NewReplacer(loginShot, upload(1), resetShot, upload(2)).Replace(bot)
		if got := r.body(); got != want {
			t.Fatalf("the description:\n%q\nwant the bot's with both swapped:\n%q", got, want)
		}
		if a := r.attaches(); len(a) != 1 {
			t.Errorf("the uploads %+v, want one: the second try swaps the URLs it has", a)
		}
	})
	t.Run("an image taken out", func(t *testing.T) {
		r := newRetakeRig(t)
		gone := strings.Replace(shopBody, "<img width=\"480\" alt=\"Reset page\" src=\""+resetShot+"\">\n\n", "", 1)
		r.rt.mu.Lock()
		r.rt.onAskFix = func(w registry.PRWork, role config.Role, prompt string) {
			r.walk(w, role, prompt)
			r.setBody(gone)
		}
		r.rt.mu.Unlock()
		w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"), staleEntry(resetShot, "/password/reset", "the form open"))
		r.endsClean(w)
		if !r.doneBy(w, 8) {
			t.Fatalf("the retake %+v, want done", r.retake(w))
		}
		if got, want := r.body(), strings.Replace(gone, loginShot, upload(1), 1); got != want {
			t.Fatalf("the description:\n%q\nwant the login image swapped in the edited one:\n%q", got, want)
		}
		if a := r.attaches(); len(a) != 1 || len(a[0].files) != 1 {
			t.Errorf("the uploads %+v, want the login image's alone", a)
		}
		if evs := r.retakeEvents("the image of /password/reset is no longer in the PR's description: dropped"); len(evs) != 1 {
			t.Errorf("the drop's words: %+v", r.eventsWith("fix.retake", "example/shop#7"))
		}
		if alerts := r.alertsOf(w); len(alerts) != 1 || alerts[0].Text != workKey(w)+": the factory retook 1 screenshot its fix made "+
			"stale, and the description shows it now: /login" {
			t.Errorf("the alerts %+v, want one news alert naming the login page", alerts)
		}
	})
}

// The loop's end keeps the fix copy for the walk, and a new loop of the PR
// asked while the walker works waits behind it (said once); once the walk
// ends, the copy goes and the new loop starts. Mutant: the new loop's
// fixer started in the copy the walk's server runs in.
func TestTheReleaseWaitsForTheRetakeAndANewLoopWaitsBehindIt(t *testing.T) {
	r := newRetakeRig(t)
	r.walkerAway()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.endsClean(w)
	r.fixTick()
	if len(r.askFixes()) != 1 || r.released(w) != 0 {
		t.Fatalf("the walker asked %d times, the copy released %d: want the walk at work in the copy", len(r.askFixes()), r.released(w))
	}
	starts := len(r.rt.fixerStarts())
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.nextLoop()
	r.fixTick()
	if got := len(r.rt.fixerStarts()); got != starts {
		t.Fatalf("the new loop's fixer started beside the walk (%d starts, want %d)", got, starts)
	}
	if evs := r.eventsWith("fix.waits", "the fix waits for the retake of the screenshots its last loop made stale"); len(evs) != 1 {
		t.Fatalf("the wait's words %+v, want them once", evs)
	}
	r.walk(w, config.Role{Name: config.FactoryRetakeWalkerRole}, "")
	if !r.tickUntil(3, func() bool { return len(r.rt.fixerStarts()) > starts }) {
		t.Fatalf("the new loop did not start after the walk (retake %+v)", r.retake(w))
	}
	if rec := r.retake(w); rec.Step == retakeWalk || r.released(w) != 1 {
		t.Errorf("the retake is at %s and the copy released %d times, want the walk over and the copy let go once before the new loop",
			rec.Step, r.released(w))
	}
}

// A retake that waits for its next pass holds nothing: a new loop of the
// PR goes first, the retake does not walk while it runs, and the loop's
// end takes the retake's images on, at its head. Mutant: the loop waited
// an hour for the retake, or its end began a retake without the earlier
// images.
func TestARetakeWaitingForItsNextPassLetsANewLoopGoFirst(t *testing.T) {
	r := newRetakeRig(t)
	r.mu.Lock()
	r.down = true
	r.mu.Unlock()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"), staleEntry(resetShot, "/password/reset", "the form open"))
	r.endsClean(w)
	if !r.tickUntil(6, func() bool { return r.retake(w).Passes == 1 }) {
		t.Fatalf("the retake %+v, want its first pass failed", r.retake(w))
	}
	r.mu.Lock()
	r.down = false
	r.mu.Unlock()
	starts := len(r.rt.fixerStarts())
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.nextLoop()
	if got := len(r.rt.fixerStarts()); got != starts+1 {
		t.Fatalf("the new loop's fixer starts %d, want %d: it goes before a retake that waits", got, starts+1)
	}
	_, run := r.turnOf(w.ID)
	r.clock.Add(20 * time.Minute) // past the pass's wait: the retake waits for the loop all the same
	r.fixTick()
	if got := len(r.stoppedServers()); got != 2 || len(r.askFixes()) != 0 {
		t.Fatalf("the retake walked during the loop (%d servers stopped, %d asks)", got, len(r.askFixes()))
	}
	r.report(run, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	if !r.doneBy(w, 10) {
		t.Fatalf("the retake %+v, want done after the loop's end", r.retake(w))
	}
	if rec := r.retake(w); len(rec.Shots) != 2 || !rec.Shots[0].Swapped || !rec.Shots[1].Swapped {
		t.Fatalf("the retake's images %+v, want the earlier two taken on and swapped", rec.Shots)
	}
	if got, want := r.body(), strings.NewReplacer(loginShot, upload(1), resetShot, upload(2)).Replace(shopBody); got != want {
		t.Errorf("the description:\n%q\nwant both swapped:\n%q", got, want)
	}
}

// A PR whose head moved during the retake's wait, with no loop queued,
// walks again at its new head (said), with its passes counted afresh.
// Once its moves are used up, the next move ends it quietly and the end of
// the PR's next loop retakes its images at that head. Mutant: the walk
// went on at the old head, or the images were lost with the moved head.
func TestAMovedHeadWalksAgainThenHandsTheImagesToTheNextLoopsEnd(t *testing.T) {
	r := newRetakeRig(t)
	r.mu.Lock()
	r.down = true
	r.mu.Unlock()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.endsClean(w)
	if !r.tickUntil(6, func() bool { return r.retake(w).Passes == 1 }) {
		t.Fatalf("the retake %+v, want its first pass failed", r.retake(w))
	}
	r.setPRHead(headC, nil)
	r.clock.Add(20 * time.Minute)
	r.fixTick()
	if rec := r.retake(w); rec.Step != retakeWalk || rec.Head != headC || rec.Moves != 1 || rec.Passes != 0 || rec.Carry {
		t.Fatalf("the retake %+v, want it walking again at %s", rec, headC[:7])
	}
	if evs := r.retakeEvents("the PR's head moved from bbbbbbb to ccccccc: it walks again at ccccccc"); len(evs) != 1 {
		t.Fatalf("the move's words: %+v", r.eventsWith("fix.retake", "example/shop#7"))
	}
	if !r.tickUntil(6, func() bool { return r.retake(w).Passes == 1 }) {
		t.Fatalf("the retake %+v, want its first pass at %s failed", r.retake(w), headC[:7])
	}
	rec := r.retake(w)
	rec.Moves = retakeMoves
	r.e.saveRetake(w, &rec)
	r.setPRHead(headD, nil)
	r.clock.Add(20 * time.Minute)
	r.fixTick()
	if rec := r.retake(w); rec.Step != retakeDone || !rec.Carry {
		t.Fatalf("the retake %+v, want ended for its next loop", rec)
	}
	if evs := r.retakeEvents("the PR's head moved from ccccccc to ddddddd: the end of its next loop retakes at its head"); len(evs) != 1 {
		t.Fatalf("the end's words: %+v", r.eventsWith("fix.retake", "example/shop#7"))
	}
	r.mu.Lock()
	r.down = false
	r.mu.Unlock()
	r.magnumReviews(headD, [4]int{0, 1, 0, 0})
	r.nextLoop()
	_, run := r.turnOf(w.ID)
	r.report(run, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	if !r.tickUntil(10, func() bool {
		rec := r.retake(w)
		if rec.Step == retakeSettle {
			r.clock.Add(retakeSettleWait)
		}
		return rec.Step == retakeDone && !rec.Carry
	}) {
		t.Fatalf("the retake %+v, want the next loop's done", r.retake(w))
	}
	if rec := r.retake(w); rec.Head != headD || len(rec.Shots) != 1 || !rec.Shots[0].Swapped {
		t.Fatalf("the retake %+v, want the login image swapped at %s", rec, headD[:7])
	}
}

// A daemon stop cuts the walk: the walker is parked, the browser and the
// server stop, the QA lock goes, and the record keeps the walk with no run.
// The next start walks again from its start, in a run folder of its own,
// and ends it. Mutant: the stop left the server up, or the start lost the
// retake.
func TestADaemonStopCutsTheRetakeAndTheStartRunsItAgain(t *testing.T) {
	r := newRetakeRig(t)
	r.walkerAway()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.endsClean(w)
	r.fixTick()
	if len(r.askFixes()) != 1 {
		t.Fatalf("the walker asked %d times, want once", len(r.askFixes()))
	}
	r.e.stopRetakes(context.WithoutCancel(r.ctx))
	r.rt.mu.Lock()
	parked := slices.Clone(r.rt.endAskFixes)
	r.rt.mu.Unlock()
	if !slices.Contains(r.stoppedServers(), "fix1") || !slices.Contains(parked, config.FactoryRetakeWalkerRole) {
		t.Fatalf("after the stop: servers stopped %v, walkers parked %v, want fix1's and fx-qa-retake", r.stoppedServers(), parked)
	}
	unlock, held, err := engine.AcquireLock(r.layout.FactoryQALock())
	if err != nil || held {
		t.Fatalf("the QA lock after the stop: held %v, %v", held, err)
	}
	unlock()
	if rec := r.retake(w); rec.Step != retakeWalk || rec.Run != nil || r.released(w) != 0 {
		t.Fatalf("the record after the stop %+v (copy released %d), want the walk kept with no run, the copy kept", rec, r.released(w))
	}
	r.restart()
	r.seams()
	if !r.doneBy(w, 8) {
		t.Fatalf("the retake %+v after the start, want done", r.retake(w))
	}
	asks := r.askFixes()
	if len(asks) != 2 || r.retake(w).Runs != 2 {
		t.Errorf("asks %d, runs %d: want the walk asked again in a second run", len(asks), r.retake(w).Runs)
	}
	if got, want := r.body(), strings.Replace(shopBody, loginShot, upload(1), 1); got != want {
		t.Errorf("the description:\n%q\nwant:\n%q", got, want)
	}
}

// A repository's attach command runs as an argv list (no shell) in the
// PR's retake folder, its placeholders filled and {files} one argument per
// image; it exits 0 either way, so the factory reads the description
// back: a command that wrote nothing is a failed try, and the next one,
// which does, ends it. Mutant: exit 0 was trusted, or the argv was joined
// into a shell line.
func TestAnAttachCommandIsArgvAndItsBodyIsCheckedBack(t *testing.T) {
	r := newRetakeRig(t)
	r.shopRepo().QA.Attach = []string{"/opt/bin/attach-shots", "--pr", "{repo}#{number}", "{files}"}
	r.gh.mu.Lock()
	r.gh.attachSilent = true
	r.gh.mu.Unlock()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"), staleEntry(resetShot, "/password/reset", "the form open"))
	r.endsClean(w)
	if !r.tickUntil(4, func() bool { return r.retake(w).Uploads == 1 }) {
		t.Fatalf("the retake %+v, want its first try failed", r.retake(w))
	}
	a := r.attaches()
	if len(a) != 1 || a[0].dir != filepath.Join(r.e.workDir(w), "retake") || len(a[0].argv) != 5 ||
		!slices.Equal(a[0].argv[:3], []string{"/opt/bin/attach-shots", "--pr", "example/shop#7"}) ||
		!strings.HasSuffix(a[0].argv[3], ".png#"+r.token(w, 0)) || !strings.HasSuffix(a[0].argv[4], ".png#"+r.token(w, 1)) {
		t.Fatalf("the attach calls %+v, want the argv with one argument per image, in the retake folder", a)
	}
	if evs := r.retakeEvents("upload try 1: 2 images did not show in the description after the upload"); len(evs) != 1 || r.body() != shopBody {
		t.Fatalf("the first try's words %+v and the description %q, want the try failed and the description as it was", evs, r.body())
	}
	r.gh.mu.Lock()
	r.gh.attachSilent = false
	r.gh.mu.Unlock()
	r.clock.Add(time.Minute)
	if !r.doneBy(w, 6) {
		t.Fatalf("the retake %+v, want done", r.retake(w))
	}
	if got, want := r.body(), strings.NewReplacer(loginShot, upload(1), resetShot, upload(2)).Replace(shopBody); got != want {
		t.Errorf("the description:\n%q\nwant:\n%q", got, want)
	}
}

// An image the walker could not bring to its state walks once more, alone,
// with the first walk's verdict as the prompt's notes; one it cannot reach
// the second time either is left, and the retake swaps what it captured
// and is the factory's alert for the rest, with the walker's cause. Mutant:
// the second walk took every image again, or the left image was dropped
// without an alert.
func TestAnImageTheWalkerCouldNotReachWalksOnceMoreThenAlerts(t *testing.T) {
	for _, second := range []bool{true, false} {
		t.Run(fmt.Sprintf("reached the second time %v", second), func(t *testing.T) {
			r := newRetakeRig(t)
			r.blocks = func(walk int, page string) string {
				if page == "/password/reset" && (walk == 1 || !second) {
					return "app: the reset form needs a mailed link"
				}
				return ""
			}
			w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"), staleEntry(resetShot, "/password/reset", "the form open"))
			r.endsClean(w)
			if !r.finished(w, 10) {
				t.Fatalf("the retake %+v, want it ended", r.retake(w))
			}
			r.mu.Lock()
			prompts := slices.Clone(r.prompt)
			r.mu.Unlock()
			if len(prompts) != 2 || !strings.Contains(prompts[1], filepath.Join(r.e.workDir(w), "retake", "1-bbbbbbb", qaVerdictFile)) {
				t.Fatalf("the walks' prompts %d, want two, the second naming the first's verdict as notes", len(prompts))
			}
			images, err := os.ReadFile(filepath.Join(r.e.workDir(w), "retake", "2-bbbbbbb", retakeImagesFile))
			if err != nil || strings.Contains(string(images), "/login") || !strings.Contains(string(images), "/password/reset") {
				t.Fatalf("the second walk's images %s (%v), want the reset page's alone", images, err)
			}
			rec := r.retake(w)
			if second {
				if rec.Step != retakeDone || r.body() != strings.NewReplacer(loginShot, upload(1), resetShot, upload(2)).Replace(shopBody) {
					t.Fatalf("the retake %s, the description %q: want both swapped", rec.Step, r.body())
				}
				return
			}
			if rec.Step != retakeFailed || r.body() != strings.Replace(shopBody, loginShot, upload(1), 1) {
				t.Fatalf("the retake %s, the description %q: want it failed with the login image swapped", rec.Step, r.body())
			}
			want := workKey(w) + ": the factory could not retake 1 screenshot its fix made stale: it did not retake " +
				"/password/reset (the form open): app: the reset form needs a mailed link (it swapped 1 in)"
			if alerts := r.alertsOf(w); len(alerts) != 1 || alerts[0].Text != want {
				t.Errorf("the alerts %+v, want: %s", alerts, want)
			}
			if items := r.needItems(); len(items) != 1 || items[0].Kind != NeedFactory {
				t.Errorf("what waits %+v, want the retake as the factory's own wait", items)
			}
		})
	}
}

// The settle keeps only the entries that read and name an image of the
// description now, each image once (the later entry), at most the QA page
// cap; it drops the others with a fix.retake event naming the page, never
// "yours", and the loop is held for nothing. Mutant: an entry off the
// description reached the retake, or one became a Needs you item.
func TestAStaleScreenshotOffTheDescriptionIsDropped(t *testing.T) {
	r := newRetakeRig(t)
	r.shopRepo().QA.MaxPages = 2
	w := r.staleTurn(
		staleEntry("https://github.com/user-attachments/assets/0000-not-there", "/account", "signed in"),
		"the login page changed",
		staleEntry(loginShot, "/login", "signed out"),
		staleEntry(resetShot, "/password/reset", "the form open"),
		staleEntry(loginShot, "/login", "signed out, the passkey button shown"),
		staleEntry(keptShot, "/settings", "the passkeys tab"),
	)
	r.endsClean(w)
	l := r.loop(w.ID)
	want := []fixwork.StaleShot{{URL: resetShot, Page: "/password/reset", State: "the form open", Why: "the button's label changed"},
		{URL: loginShot, Page: "/login", State: "signed out, the passkey button shown", Why: "the button's label changed"}}
	if !slices.Equal(l.Shots, want) || len(l.NeedsYou) != 0 || l.Attention != nil {
		t.Fatalf("the loop's shots %+v, needs %q, attention %+v: want %+v and nothing held", l.Shots, l.NeedsYou, l.Attention, want)
	}
	for _, part := range []string{
		"the entry of /account names no image of the PR's description: dropped",
		"an entry of the fixer's \"## Stale screenshots\" does not read as",
		"3 stale screenshots listed, the retake takes the first 2 (the repository's QA page cap): dropped those of /settings",
	} {
		if evs := r.retakeEvents(part); len(evs) != 1 {
			t.Errorf("the drop's words %q: %+v", part, r.eventsWith("fix.retake", "example/shop#7"))
		}
	}
	if evs := r.events(0, "fix.needs_you"); len(evs) != 0 {
		t.Errorf("fix.needs_you %+v, want none", evs)
	}
}

// reserved has the fake copies say that PR work w's fix copy fix1 is
// reserved, as the release sweep (payFixDebts) reads it.
func (r *retakeRig) reserved(w registry.PRWork) {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	r.copies.fix.reserved = []FixReservation{{WorkID: w.ID, Checkout: "fix1", Repo: w.Repo, Number: w.Number}}
}

// The review of G6's P1-1: the release sweep lets go an idle work's copy 10
// minutes after its loop's end (fixIdleEnd). The retake's walk holds the
// copy longer (a walker at work, a boot, a wait for the QA lock), so the
// sweep leaves a copy the retake holds: no release, no release failure,
// and the walk ends as before. Mutant: the sweep took the copy from under
// the walk.
func TestTheReleaseSweepLeavesTheCopyTheRetakeHolds(t *testing.T) {
	r := newRetakeRig(t)
	r.walkerAway()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.reserved(w)
	r.endsClean(w)
	r.fixTick()
	r.clock.Add(11 * time.Minute)
	r.fixTick()
	if n := r.released(w); n != 0 {
		t.Fatalf("the sweep released the copy %d times while the walk held it", n)
	}
	if evs := r.events(0, "fix.release"); len(evs) != 0 {
		t.Fatalf("release events %+v, want none while the walk holds the copy", evs)
	}
	r.walk(w, config.Role{Name: config.FactoryRetakeWalkerRole}, "")
	if !r.tickUntil(3, r.stepIs(w, retakeSettle)) || r.released(w) == 0 {
		t.Fatalf("the retake %+v, the copy released %d times: want the walk ended and the copy let go", r.retake(w), r.released(w))
	}
}

// The review of G6's P1-2: a loop that ends held for your call (a cycle
// that pushed, listed a stale screenshot and left you a decision) retakes
// at once, as an idle one does: no loop runs while it is held. The copy
// goes once the walk ends, not when you answer. Mutant: the held work's
// retake waited for your answer with the copy kept.
func TestALoopThatEndsHeldRetakesWithoutWaitingForYou(t *testing.T) {
	r := newRetakeRig(t)
	r.threads.set(7, decideRoot())
	w, run := r.fixerAtWork(r.fixes, shopPR)
	path := r.report(run, []string{headB[:7]}, leftDecision)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, []byte("## Stale screenshots\n- "+staleEntry(loginShot, "/login", "signed out")+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	ref := r.inReview(w)
	r.reviewSays(7002, "talkable", reReviewBody())
	r.reReviewKeeps(ref, 7002, "APPROVE", [4]int{}, [4]int{})
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
		t.Fatalf("the loop is %s, want held for your call", got.Phase)
	}
	if !r.tickUntil(4, r.stepIs(w, retakeSettle)) {
		t.Fatalf("the held work's retake %+v, want it walked and swapped", r.retake(w))
	}
	if r.released(w) != 1 || len(r.askFixes()) != 1 || r.body() != strings.Replace(shopBody, loginShot, upload(1), 1) {
		t.Errorf("released %d, asks %d, description %q: want the walk in the copy, the copy let go and the image swapped", r.released(w),
			len(r.askFixes()), r.body())
	}
}

// token is the token of image i (from 0) of PR work w's retake.
func (r *retakeRig) token(w registry.PRWork, i int) string {
	r.t.Helper()
	return r.retake(w).Shots[i].Token
}

// doneBy reports whether PR work w's retake is done within n ticks
// (finished).
func (r *retakeRig) doneBy(w registry.PRWork, n int) bool {
	r.t.Helper()
	return r.finished(w, n) && r.retake(w).Step == retakeDone
}

// finished runs the fix lane's ticks until PR work w's retake is done or
// failed, at most n, moving the clock past each settle's wait.
func (r *retakeRig) finished(w registry.PRWork, n int) bool {
	r.t.Helper()
	over := func() bool { s := r.retake(w).Step; return s == retakeDone || s == retakeFailed }
	for range n {
		if over() {
			return true
		}
		if r.retake(w).Step == retakeSettle {
			r.clock.Add(retakeSettleWait)
		}
		r.fixTick()
	}
	return over()
}

// noAttachLine fails when the description holds a line a retake's upload
// appended.
func (r *retakeRig) noAttachLine(why string) {
	r.t.Helper()
	if body := r.body(); strings.Contains(body, "!["+retakeTokenPrefix) {
		r.t.Errorf("%s: the description holds an upload's line:\n%q", why, body)
	}
}

// The review of G6's P2-1: a retake that ends early (its edits keep
// failing, or its PR merged) drops the lines its uploads appended to the
// description in one more edit at its end, said by an event, so the PR
// shows no stray image at its bottom. Mutant: the failure left the lines.
func TestARetakeThatEndsEarlyDropsItsUploadLines(t *testing.T) {
	t.Run("the edits fail", func(t *testing.T) {
		r := newRetakeRig(t)
		r.gh.mu.Lock()
		r.gh.bodyFails = 4
		r.gh.mu.Unlock()
		w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
		r.endsClean(w)
		for _, wait := range []time.Duration{0, time.Minute, 5 * time.Minute, 15 * time.Minute} {
			r.clock.Add(wait)
			r.tickUntil(3, func() bool { return r.retake(w).Step == retakeFailed })
		}
		if rec := r.retake(w); rec.Step != retakeFailed || !strings.Contains(rec.Why, "the description's edit failed: HTTP 502") {
			t.Fatalf("the retake %+v, want failed on the edits", rec)
		}
		if got := r.body(); got != shopBody {
			t.Errorf("the description at the end:\n%q\nwant it as it was:\n%q", got, shopBody)
		}
		if evs := r.retakeEvents("drops the lines its uploads appended"); len(evs) == 0 {
			t.Errorf("no event says the drop: %+v", r.eventsWith("fix.retake", "example/shop#7"))
		}
	})
	t.Run("the PR merged", func(t *testing.T) {
		r := newRetakeRig(t)
		r.gh.mu.Lock()
		r.gh.bodyFails = 1
		r.gh.mu.Unlock()
		w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
		r.endsClean(w)
		if !r.tickUntil(4, func() bool { return r.retake(w).Uploads == 1 }) {
			t.Fatalf("the retake %+v, want its first edit failed", r.retake(w))
		}
		r.fixes.setCI(func(ci *FixCIPR) { ci.PR.GHState = store.GHMerged })
		r.clock.Add(time.Minute)
		r.fixTick()
		if rec := r.retake(w); rec.Step != retakeDone || rec.Why != "the PR merged or closed" {
			t.Fatalf("the retake %+v, want ended for the merge", rec)
		}
		r.noAttachLine("after the merge")
	})
}

// The review of G6's P2-1: the lines `![<token>](<URL>)` an earlier retake
// left in the description (its end's edit failed, or an older build's) are
// never taken for this retake's uploads: each retake's tokens are its own,
// a token's URL counts only from a line this retake's upload added, and
// the swap drops the old lines too. Mutant: a failed upload took the old
// line's URL, another page's shot, and the read-back confirmed it.
func TestALeftoverUploadLineIsNeverSwappedIn(t *testing.T) {
	const leftover = "https://github.com/user-attachments/assets/9999-leftover"
	r := newRetakeRig(t)
	r.setBody(shopBody + "\n![magnum-retake-01](" + leftover + ")\n")
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.endsClean(w)
	r.gh.mu.Lock()
	r.gh.failAttach = map[string]bool{r.token(w, 0): true}
	r.gh.mu.Unlock()
	if !r.tickUntil(4, func() bool { return r.retake(w).Uploads == 1 }) {
		t.Fatalf("the retake %+v, want its first upload failed", r.retake(w))
	}
	r.gh.mu.Lock()
	r.gh.failAttach = nil
	r.gh.mu.Unlock()
	r.clock.Add(time.Minute)
	if !r.finished(w, 4) || r.retake(w).Step != retakeDone {
		t.Fatalf("the retake %+v, want done", r.retake(w))
	}
	r.gh.mu.Lock()
	bodies := slices.Clone(r.gh.bodies)
	r.gh.mu.Unlock()
	for _, b := range bodies {
		if strings.Contains(b, `src="`+leftover) {
			t.Fatalf("an edit swapped the leftover upload in:\n%q", b)
		}
	}
	if got, want := r.body(), strings.Replace(shopBody, loginShot, upload(1), 1); got != want {
		t.Errorf("the description:\n%q\nwant the new upload swapped in and the old line gone:\n%q", got, want)
	}
}

// The review of G6's P2-2: a PR agent that publishes its description a
// minute or two after the swap (not inside the edit) writes the old images
// back. The retake reads the description again retakeSettleWait after the
// swap, before it says the description shows them, swaps again with the
// URLs it has (no new upload), and says it once the swap held. Mutant: the
// news went out at the swap, and the later overwrite was never seen.
func TestABotThatWritesTheDescriptionOverLaterIsCaught(t *testing.T) {
	r := newRetakeRig(t)
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"), staleEntry(resetShot, "/password/reset", "the form open"))
	r.endsClean(w)
	if !r.tickUntil(4, r.stepIs(w, retakeSettle)) {
		t.Fatalf("the retake %+v, want swapped and settling", r.retake(w))
	}
	if alerts := r.alertsOf(w); len(alerts) != 0 {
		t.Fatalf("alerts %+v before the swap settled, want none", alerts)
	}
	bot := "## Summary by the PR agent\n\nAdds passkeys.\n\n" + shopBody
	r.setBody(bot)
	r.clock.Add(retakeSettleWait)
	r.fixTick()
	if rec := r.retake(w); rec.Step != retakeSettle || rec.Settles != 1 {
		t.Fatalf("the retake %+v, want the swap made again and settling", rec)
	}
	want := strings.NewReplacer(loginShot, upload(1), resetShot, upload(2)).Replace(bot)
	if got := r.body(); got != want {
		t.Fatalf("the description:\n%q\nwant the bot's with both swapped again:\n%q", got, want)
	}
	if !r.finished(w, 2) || r.retake(w).Step != retakeDone {
		t.Fatalf("the retake %+v, want done", r.retake(w))
	}
	if a := r.attaches(); len(a) != 1 {
		t.Errorf("the uploads %+v, want one", a)
	}
	if alerts := r.alertsOf(w); len(alerts) != 1 || !strings.HasSuffix(alerts[0].Text, "shows them now: /login, /password/reset") {
		t.Errorf("the alerts %+v, want one news alert once the swap held", alerts)
	}
}

// The review of G6's P3-1: a walker whose ask never comes back (its pane
// hangs before its first turn) is capped from its run's start, as a walk
// at work is: the walk fails at the cap and walks once more, and the late
// answer of the first ask is not taken for the second's. Mutant: the walk
// waited for the ask without end.
func TestAWalkerWhoseAskHangsIsCappedFromItsRunsStart(t *testing.T) {
	r := newRetakeRig(t)
	started, hold := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var asks atomic.Int32
	t.Cleanup(func() { once.Do(func() { close(hold) }) })
	r.rt.mu.Lock()
	r.rt.onAskFix = func(w registry.PRWork, role config.Role, prompt string) {
		if asks.Add(1) == 1 {
			close(started)
			<-hold
			return
		}
		r.walk(w, role, prompt)
	}
	r.rt.mu.Unlock()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.endsClean(w)
	for range 6 { // a tick that asked leaves the ask in flight: no wait for the engine's work off the loop
		if r.retake(w).Run != nil {
			break
		}
		r.tick()
		if r.retake(w).Run == nil {
			r.e.waitBackground()
		}
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatalf("the walker was never asked (retake %+v)", r.retake(w))
	}
	r.clock.Add(31 * time.Minute)
	r.tick()
	if rec := r.retake(w); rec.Walks != 1 || rec.Run != nil {
		t.Fatalf("the retake %+v, want its first walk failed at the cap", rec)
	}
	if evs := r.retakeEvents("walk 1: the walker did not start within 30 minutes: it walks once more"); len(evs) != 1 {
		t.Fatalf("the cap's words: %+v", r.eventsWith("fix.retake", "example/shop#7"))
	}
	once.Do(func() { close(hold) })
	if !r.doneBy(w, 8) {
		t.Fatalf("the retake %+v, want done by its second walk", r.retake(w))
	}
	if got, want := r.body(), strings.Replace(shopBody, loginShot, upload(1), 1); got != want || len(r.askFixes()) != 2 {
		t.Errorf("asks %d, the description:\n%q\nwant two asks and:\n%q", len(r.askFixes()), got, want)
	}
	for i, a := range r.askFixes() { // the re-review's P3-f: an ask that hangs ends by the cap, its turn on the pane with it
		if a.deadline.IsZero() {
			t.Errorf("ask %d has no deadline, want one at the walk's cap", i+1)
		}
	}
}

// The review of G6's P3-2 and P3-3: a walker that may not start now (a
// launch hold: memory, a drain) or an earlier walker you are typing in is
// a wait, never a failed walk: the walk waits, said once, and goes on
// after the hold. Mutant: the hold counted as a failed walk, or the walk
// typed into a pane you were in.
func TestAWalkerHeldBeforeItsStartWaitsAndIsNoFailedWalk(t *testing.T) {
	t.Run("a launch hold", func(t *testing.T) {
		r := newRetakeRig(t)
		r.rt.mu.Lock()
		r.rt.askFixErr = &runtime.WaitError{Who: "memory", What: "the machine's memory is short"}
		r.rt.mu.Unlock()
		w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
		r.endsClean(w)
		if !r.tickUntil(4, func() bool { return !r.retake(w).Next.IsZero() }) {
			t.Fatalf("the retake %+v, want its walk held", r.retake(w))
		}
		if rec := r.retake(w); rec.Walks != 0 || rec.Step != retakeWalk || r.e.retakeSessionOf(w.ID) != nil {
			t.Fatalf("the retake %+v, want the walk waiting with no failed walk and no session", rec)
		}
		if evs := r.eventsWith("fix.waits", "the retake's walk waits: memory: the machine's memory is short"); len(evs) != 1 {
			t.Fatalf("the hold's words %+v, want them once", evs)
		}
		r.rt.mu.Lock()
		r.rt.askFixErr = nil
		r.rt.mu.Unlock()
		r.clock.Add(retakeHoldWait)
		if !r.doneBy(w, 8) {
			t.Fatalf("the retake %+v, want done after the hold", r.retake(w))
		}
		if rec := r.retake(w); rec.Walks != 0 || len(r.askFixes()) != 2 {
			t.Errorf("failed walks %d, asks %d: want none failed and the walk asked again", rec.Walks, len(r.askFixes()))
		}
	})
	t.Run("you are in the walker's pane", func(t *testing.T) {
		r := newRetakeRig(t)
		r.rt.mu.Lock()
		r.rt.endAskFixErr = agents.ErrHumanActive
		r.rt.mu.Unlock()
		w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
		r.endsClean(w)
		r.fixTick()
		r.fixTick()
		if len(r.askFixes()) != 0 || r.retake(w).Walks != 0 {
			t.Fatalf("asks %d, failed walks %d: want no ask while you are in the walker's pane", len(r.askFixes()), r.retake(w).Walks)
		}
		if evs := r.eventsWith("fix.waits", "the retake waits to park its earlier walker"); len(evs) != 1 {
			t.Fatalf("the wait's words %+v, want them once", evs)
		}
		r.rt.mu.Lock()
		r.rt.endAskFixErr = nil
		r.rt.mu.Unlock()
		if !r.doneBy(w, 8) {
			t.Fatalf("the retake %+v, want done once you left", r.retake(w))
		}
	})
}

// The review of G6's P3-4: your stop of a loop queued behind a walk ends
// the walk's session before the fix copy goes (its walker parked, its
// browser and server stopped), so nothing runs on in a copy let go; the
// retake walks again later. Mutant: the stop let the copy go under a
// running server.
func TestAStopOfALoopQueuedBehindAWalkEndsTheWalkFirst(t *testing.T) {
	r := newRetakeRig(t)
	r.walkerAway()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.endsClean(w)
	r.fixTick()
	if len(r.askFixes()) != 1 || r.e.retakeSessionOf(w.ID) == nil {
		t.Fatalf("the walker asked %d times, want the walk at work", len(r.askFixes()))
	}
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.nextLoop()
	r.fixTick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkQueued {
		t.Fatalf("the new loop is %s, want queued behind the walk", got)
	}
	if _, err := r.e.stopFix(r.ctx, shopPR); err != nil {
		t.Fatal(err)
	}
	r.rt.mu.Lock()
	parked := slices.Clone(r.rt.endAskFixes)
	r.rt.mu.Unlock()
	if r.e.retakeSessionOf(w.ID) != nil || !slices.Contains(r.stoppedServers(), "fix1") ||
		!slices.Contains(parked, config.FactoryRetakeWalkerRole) {
		t.Fatalf("after the stop: servers stopped %v, walkers parked %v, want the walk's session ended", r.stoppedServers(), parked)
	}
	r.rt.mu.Lock()
	r.rt.onAskFix = r.walk
	r.rt.mu.Unlock()
	if !r.doneBy(w, 8) {
		t.Fatalf("the retake %+v, want it walked again and done", r.retake(w))
	}
}

// The review of G6's P3-6: a shot whose probe shows another page than the
// image's (a redirect to the sign-in page) is not the image's page: it is
// refused, walks once more, and is left with that cause, never uploaded.
// Mutant: the sign-in page's shot was swapped in for the login page's.
func TestAShotOfAnotherPageIsRefused(t *testing.T) {
	r := newRetakeRig(t)
	r.lands = func(int, string) string { return "/sign-in" }
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.endsClean(w)
	if !r.finished(w, 10) || r.retake(w).Step != retakeFailed {
		t.Fatalf("the retake %+v, want it failed", r.retake(w))
	}
	if a := r.attaches(); len(a) != 0 || r.body() != shopBody {
		t.Fatalf("uploads %+v, the description %q: want nothing uploaded or swapped", a, r.body())
	}
	if alerts := r.alertsOf(w); len(alerts) != 1 || !strings.Contains(alerts[0].Text, "/login (signed out): its probe shows /sign-in, not the image's page") {
		t.Errorf("the alerts %+v, want the refusal's cause", alerts)
	}
}

// The review of G6's P3-5: a retake whose record cannot be written at the
// loop's end is the factory's alert, with its cause, and the copy goes as
// the end intended. Mutant: the failure was only logged.
func TestARetakeWhoseRecordDoesNotWriteIsTheFactorysAlert(t *testing.T) {
	r := newRetakeRig(t)
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	if err := os.MkdirAll(filepath.Join(r.e.workDir(w), retakeRecordFile, "in-the-way"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.endsClean(w)
	alerts := r.alertsOf(w)
	if len(alerts) != 1 || !strings.HasPrefix(alerts[0].Text, workKey(w)+": "+retakeFailedLead+
		"1 screenshot its fix made stale: its record cannot be written (") {
		t.Fatalf("the alerts %+v, want the factory's alert that the record does not write", alerts)
	}
	if r.released(w) != 1 || len(r.askFixes()) != 0 {
		t.Errorf("the copy released %d times, the walker asked %d: want the copy let go and no walk", r.released(w), len(r.askFixes()))
	}
}

// The re-review of G6's fix round 1, P2-1: a repository whose
// [factory.repo.qa] went away while its retake waited for its next pass (a
// config edit and a restart) fails the retake with the factory's alert,
// which names the configuration to add, and lets the copy go; the walk
// never reads the missing block. Mutant: the session's start dereferenced
// the nil block and crashed the daemon's loop on every tick.
func TestARetakeWhoseRepositoryLostItsQABlockFailsWithItsAlert(t *testing.T) {
	r := newRetakeRig(t)
	r.mu.Lock()
	r.down = true
	r.mu.Unlock()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.endsClean(w)
	if !r.tickUntil(6, func() bool { return r.retake(w).Passes == 1 }) {
		t.Fatalf("the retake %+v, want its first pass failed", r.retake(w))
	}
	before := r.released(w)
	r.shopRepo().QA = nil
	r.restart()
	r.seams()
	r.clock.Add(16 * time.Minute)
	r.fixTick()
	if rec := r.retake(w); rec.Step != retakeFailed {
		t.Fatalf("the retake %+v, want it failed", rec)
	}
	want := workKey(w) + ": " + retakeFailedLead + "1 screenshot its fix made stale: example/shop has no [factory.repo.qa]: add one " +
		"(and fix_copies) to its [[factory.repo]]"
	if alerts := r.alertsOf(w); len(alerts) != 1 || alerts[0].Text != want {
		t.Fatalf("the alerts %+v, want: %s", alerts, want)
	}
	if r.released(w) <= before {
		t.Errorf("the copy released %d times (%d before the restart), want it let go", r.released(w), before)
	}
}

// The re-review of G6's fix round 1: a bot that writes the old images back
// after every swap is swapped again only retakeSettles times; the settle
// after the third swap fails the retake with the factory's alert, and no
// fourth swap is made. Mutant: the settles had no cap, so the retake and
// the bot took turns without end.
func TestABotThatWritesTheOldImagesBackAfterEverySwapFailsTheRetake(t *testing.T) {
	r := newRetakeRig(t)
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
	r.endsClean(w)
	swaps := func() int {
		r.gh.mu.Lock()
		defer r.gh.mu.Unlock()
		n := 0
		for _, b := range r.gh.bodies {
			if strings.Contains(b, `src="`+upload(1)) {
				n++
			}
		}
		return n
	}
	for i := range retakeSettles + 2 {
		if !r.tickUntil(4, func() bool { s := r.retake(w).Step; return s == retakeSettle || s == retakeFailed }) {
			t.Fatalf("round %d: the retake %+v, want it settling or failed", i, r.retake(w))
		}
		if r.retake(w).Step == retakeFailed {
			break
		}
		r.setBody(shopBody) // the bot writes its own description back, the old images in it
		r.clock.Add(retakeSettleWait)
		r.fixTick()
	}
	rec := r.retake(w)
	if rec.Step != retakeFailed || rec.Settles != retakeSettles+1 || swaps() != retakeSettles+1 {
		t.Fatalf("the retake %+v after %d swaps, want failed after %d", rec, swaps(), retakeSettles+1)
	}
	want := workKey(w) + ": " + retakeFailedLead + "1 screenshot its fix made stale: the description was written over again after " +
		"each of 3 swaps (a bot or a person writes the old images back)"
	if alerts := r.alertsOf(w); len(alerts) != 1 || alerts[0].Text != want {
		t.Errorf("the alerts %+v, want: %s", alerts, want)
	}
	if a := r.attaches(); len(a) != 1 {
		t.Errorf("the uploads %+v, want one", a)
	}
}

// The re-review of G6's fix round 1: an upload at head B went up but its
// swap failed, so its line stayed in the description; then the head moved
// to C, and the walk at C uploads with the same tokens. The move drops B's
// line in one edit; and when that edit fails too, the attach at C that
// fails is never read from B's line (a URL counts only from a line this
// attach added). B's image is never swapped in as C's. Mutant: the move
// left B's line, or the upload at C took B's URL from it.
func TestAMovedHeadNeverSwapsInTheOldHeadsUpload(t *testing.T) {
	for name, fails := range map[string]int{"the drop goes through": 1, "the drop fails too": 2} {
		t.Run(name, func(t *testing.T) {
			r := newRetakeRig(t)
			w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"))
			r.endsClean(w)
			r.gh.mu.Lock()
			r.gh.bodyFails = fails
			r.gh.mu.Unlock()
			if !r.tickUntil(4, func() bool { return r.retake(w).Uploads == 1 }) {
				t.Fatalf("the retake %+v, want its swap at %s failed", r.retake(w), headB[:7])
			}
			token := r.token(w, 0)
			if !strings.Contains(r.body(), "!["+token+"]("+upload(1)+")") {
				t.Fatalf("the description %q, want the upload's line at %s in it", r.body(), headB[:7])
			}
			r.setPRHead(headC, nil)
			r.gh.mu.Lock()
			r.gh.failAttach = map[string]bool{token: true}
			r.gh.mu.Unlock()
			r.clock.Add(time.Minute)
			r.fixTick()
			if rec := r.retake(w); rec.Head != headC || rec.Moves != 1 {
				t.Fatalf("the retake %+v, want it walking again at %s", rec, headC[:7])
			}
			if fails == 1 {
				r.noAttachLine("after the move")
			}
			if !r.tickUntil(6, func() bool { return r.retake(w).Uploads == 1 }) {
				t.Fatalf("the retake %+v, want its upload at %s failed", r.retake(w), headC[:7])
			}
			if rec := r.retake(w); rec.Shots[0].New != "" {
				t.Fatalf("the image's new URL %q after a failed upload at %s, want none", rec.Shots[0].New, headC[:7])
			}
			r.gh.mu.Lock()
			r.gh.failAttach = nil
			r.gh.mu.Unlock()
			r.clock.Add(time.Minute)
			if !r.doneBy(w, 6) {
				t.Fatalf("the retake %+v, want done at %s", r.retake(w), headC[:7])
			}
			r.gh.mu.Lock()
			bodies := slices.Clone(r.gh.bodies)
			r.gh.mu.Unlock()
			for _, b := range bodies {
				if strings.Contains(b, `src="`+upload(1)) {
					t.Fatalf("an edit swapped in the upload at %s:\n%q", headB[:7], b)
				}
			}
			if got, want := r.body(), strings.Replace(shopBody, loginShot, upload(2), 1); got != want {
				t.Errorf("the description:\n%q\nwant the upload at %s swapped in, no line left:\n%q", got, headC[:7], want)
			}
		})
	}
}

// The re-review of G6's fix round 1, P3-e: the page check reads both
// sides as text, so an image's page with a letter outside ASCII matches
// the probe's URL, which the browser escapes, either way round; a query,
// a fragment or a trailing slash is no other page, and another path is.
// Mutant: "/café" never matched the probe's "/caf%C3%A9".
func TestARetakesPageCheckReadsEscapedPathsAsText(t *testing.T) {
	for _, c := range []struct {
		page, probe string
		same        bool
	}{
		{"/café", "http://app.example.localhost:3001/caf%C3%A9", true},
		{"/caf%C3%A9", "http://app.example.localhost:3001/café", true},
		{"/login/", "http://app.example.localhost:3001/login?next=%2F#top", true},
		{"/", "http://app.example.localhost:3001", true},
		{"/login", "http://app.example.localhost:3001/sign-in", false},
	} {
		got, ok := retakePagePath(c.probe)
		if same := ok && got == retakePagePathOf(c.page); same != c.same {
			t.Errorf("page %q, probe %q: the probe reads %q, same %v, want %v", c.page, c.probe, got, same, c.same)
		}
	}
}
