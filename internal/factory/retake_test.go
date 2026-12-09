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
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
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
// images.json, or blocks the ones blocks names for the walk's number.
type retakeRig struct {
	*settleRig
	mu     sync.Mutex
	down   bool
	walks  int
	blocks func(walk int, id string) string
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
	n, blocks := r.walks, r.blocks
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
			if why := blocks(n, img.ID); why != "" {
				v.Blocked = append(v.Blocked, QABlocked{What: img.ID, Why: why})
				continue
			}
		}
		base := fmt.Sprintf("pages/%02d", i+1)
		files := map[string]string{base + ".png": pngMagic + "the page", base + ".json": strings.Replace(string(probe), `"n0nce"`,
			`"`+rec.Run.Nonce+`"`, 1), fmt.Sprintf("console/%02d.log", i+1): ""}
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
	ref := r.inReview(w)
	r.reviewSays(7002, "talkable", reReviewBody())
	r.reReviewKeeps(ref, 7002, "APPROVE", [4]int{}, [4]int{})
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		r.t.Fatalf("the loop is %s, want it ended idle", got.Phase)
	}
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
	for range 3 {
		r.fixTick()
	}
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
	r.gh.mu.Lock()
	r.gh.failAttach = map[string]bool{retakeTokenPrefix + "02": true}
	r.gh.mu.Unlock()
	w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"), staleEntry(resetShot, "/password/reset", "the form open"))
	r.endsClean(w)
	if !r.tickUntil(4, func() bool { return r.retake(w).Uploads == 1 }) {
		t.Fatalf("the retake %+v, want its first upload try failed", r.retake(w))
	}
	if got, want := r.body(), strings.Replace(shopBody, loginShot, upload(1), 1); got != want {
		t.Fatalf("the description after the partial upload:\n%q\nwant the login image swapped alone:\n%q", got, want)
	}
	if evs := r.retakeEvents("upload try 1: 1 image did not go up: upload of magnum-retake-02 failed: HTTP 502; it tries again in 1 minute"); len(evs) != 1 {
		t.Fatalf("the first try's words: %+v", r.eventsWith("fix.retake", "example/shop#7"))
	}
	r.gh.mu.Lock()
	r.gh.failAttach = nil
	r.gh.mu.Unlock()
	r.clock.Add(time.Minute)
	if !r.tickUntil(2, r.stepIs(w, retakeDone)) {
		t.Fatalf("the retake %+v, want done", r.retake(w))
	}
	want := strings.NewReplacer(loginShot, upload(1), resetShot, upload(2)).Replace(shopBody)
	if got := r.body(); got != want {
		t.Fatalf("the description:\n%q\nwant both swapped:\n%q", got, want)
	}
	if a := r.attaches(); len(a) != 2 || len(a[1].files) != 1 || !strings.HasSuffix(a[1].files[0], "#"+retakeTokenPrefix+"02") {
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
		if !r.tickUntil(2, r.stepIs(w, retakeDone)) {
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
		if !r.tickUntil(4, r.stepIs(w, retakeDone)) {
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
	if rec := r.retake(w); rec.Step != retakeDone || r.released(w) != 1 {
		t.Errorf("the retake is %s and the copy released %d times, want done and let go once before the new loop", rec.Step, r.released(w))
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
	if !r.tickUntil(6, r.stepIs(w, retakeDone)) {
		t.Fatalf("the retake %+v, want done after the loop's end", r.retake(w))
	}
	if rec := r.retake(w); len(rec.Shots) != 2 || !rec.Shots[0].Swapped || !rec.Shots[1].Swapped {
		t.Fatalf("the retake's images %+v, want the earlier two taken on and swapped", rec.Shots)
	}
	if got, want := r.body(), strings.NewReplacer(loginShot, upload(1), resetShot, upload(2)).Replace(shopBody); got != want {
		t.Errorf("the description:\n%q\nwant both swapped:\n%q", got, want)
	}
}

// A PR whose head moved during the retake's wait ends it quietly (said),
// and the end of the PR's next loop retakes its images at the new head.
// Mutant: the images were lost with the moved head.
func TestAMovedHeadHandsTheImagesToTheNextLoopsEnd(t *testing.T) {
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
	if rec := r.retake(w); rec.Step != retakeDone || !rec.Carry {
		t.Fatalf("the retake %+v, want ended for its next loop", rec)
	}
	if evs := r.retakeEvents("the retake ends: the PR's head moved from bbbbbbb to ccccccc: the end of its next loop retakes at its head"); len(evs) != 1 {
		t.Fatalf("the end's words: %+v", r.eventsWith("fix.retake", "example/shop#7"))
	}
	r.mu.Lock()
	r.down = false
	r.mu.Unlock()
	r.magnumReviews(headC, [4]int{0, 1, 0, 0})
	r.nextLoop()
	_, run := r.turnOf(w.ID)
	r.report(run, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	if !r.tickUntil(6, func() bool { rec := r.retake(w); return rec.Step == retakeDone && !rec.Carry }) {
		t.Fatalf("the retake %+v, want the next loop's done", r.retake(w))
	}
	if rec := r.retake(w); rec.Head != headC || len(rec.Shots) != 1 || !rec.Shots[0].Swapped {
		t.Fatalf("the retake %+v, want the login image swapped at %s", rec, headC[:7])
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
	if !r.tickUntil(4, r.stepIs(w, retakeDone)) {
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
		!strings.HasSuffix(a[0].argv[3], ".png#"+retakeTokenPrefix+"01") || !strings.HasSuffix(a[0].argv[4], ".png#"+retakeTokenPrefix+"02") {
		t.Fatalf("the attach calls %+v, want the argv with one argument per image, in the retake folder", a)
	}
	if evs := r.retakeEvents("upload try 1: 2 images did not show in the description after the upload"); len(evs) != 1 || r.body() != shopBody {
		t.Fatalf("the first try's words %+v and the description %q, want the try failed and the description as it was", evs, r.body())
	}
	r.gh.mu.Lock()
	r.gh.attachSilent = false
	r.gh.mu.Unlock()
	r.clock.Add(time.Minute)
	if !r.tickUntil(2, r.stepIs(w, retakeDone)) {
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
			r.blocks = func(walk int, id string) string {
				if id == retakeTokenPrefix+"02" && (walk == 1 || !second) {
					return "app: the reset form needs a mailed link"
				}
				return ""
			}
			w := r.staleTurn(staleEntry(loginShot, "/login", "signed out"), staleEntry(resetShot, "/password/reset", "the form open"))
			r.endsClean(w)
			if !r.tickUntil(6, func() bool { s := r.retake(w).Step; return s == retakeDone || s == retakeFailed }) {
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
