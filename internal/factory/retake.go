package factory

// retake.go is the fix lane's retake of the screenshots its fixes made
// stale (agent-UX G6; DECISIONS "A stale screenshot is the factory's to
// retake"). The operator's rule of 2026-12-09: a screenshot in a PR's
// description that a fix made untrue is agent work, never the operator's
// ("factory does screenshots, why am I to retake them").
//
//   - The fixer lists such an image under "## Stale screenshots" of its
//     report (skills/magnum-fix/SKILL.md, section 7: the factory's fix
//     prompt sets RetakeShots), never under "## Needs you". The settle of a
//     pushed turn keeps each entry that reads (fixwork.ReadStaleShot) and
//     names an image of the PR's description now (fixwork.DescriptionImages),
//     at most the repository's QA page cap, in the loop (fixLoop.Shots); it
//     drops any other with a fix.retake event.
//   - At the loop's end (endFixLoop) the retake begins: its record
//     (retake.json in the PR work's folder) holds the fix copy, so the
//     release the end intended waits for its walk. A repository with no
//     [factory.repo.qa], or whose fixes run in per-PR checkouts (no
//     fix_copies: no server), gets the factory's alert at once, which names
//     the configuration to add.
//   - The walk: in the fix copy at the PR's head, the copy's server boots
//     (one more boot in the pass, then two more passes, after 15 minutes
//     and an hour), the factory's Chrome starts, and fx-qa-retake captures
//     each image's page and state on the fix row (Runtime.AskFix) from
//     images.json, the factory's file of ids, paths and states, never PR
//     text. Its verdict is the QA verdict, one page per image by its token;
//     the images it could not capture walk once more, with that verdict as
//     notes. The walk ends with the browser, the server and the fix copy
//     let go.
//   - The upload: the new PNGs go up as your login (`gh pr edit --attach
//     <png>#<token>`, which appends "![<token>](<URL>)" to the description,
//     or the repository's [factory.repo.qa] attach), and the description is
//     read back for each token's URL: a partial upload keeps what went up.
//     Then the factory swaps each stale image's URL for its new one and
//     drops the appended lines in one edit (gh's --attach rewrites no
//     <img src>: docs/spikes.md, S1), with the line ends gh trims off the
//     description's end before it appends, and reads it back: a
//     description a bot or a person wrote over in between (the swap gone)
//     is read and swapped again. The first try and three more, after 1, 5
//     and 15 minutes. An image no longer in the description is dropped.
//     The factory never writes back an older description: that could undo
//     an edit someone made in between.
//   - The end: one news alert names the pages of the images the description
//     shows now (by path: the factory's events scrub hosts, links too). A
//     retake that failed is the factory's alert (retakeFailedLead), which
//     counts as the factory's wait (NeedFactory) while the record says it
//     failed, never as your call, and names its cause.
//   - A PR that merged or closed ends its retake quietly. One whose head
//     moved ends it too, and the end of its next loop retakes its images at
//     the new head (Carry). A new loop of the PR waits behind a walk that
//     runs (startFix); one that begins while the retake waits (for the QA
//     lock, a heavy slot or its next pass) goes first, and its end takes
//     the retake's images on (carriedShots). A daemon stop cuts the walk
//     (the record keeps its step), and the next start walks again.

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// retakeRecordFile is a PR work's retake record, in its folder.
	retakeRecordFile = "retake.json"
	// retakeImagesFile is the walker's list of images, in its run folder.
	retakeImagesFile = "images.json"
	// retakeBodyFile is the description the swap writes, in the work's
	// retake folder.
	retakeBodyFile = "body.md"
	// retakeTokenPrefix starts each image's token: the walker's page id and
	// the alt text of its upload's appended line.
	retakeTokenPrefix = "magnum-retake-"
	// The steps of a retake (retakeRecord.Step).
	retakeWalk   = "walk"
	retakeUpload = "upload"
	retakeDone   = "done"
	retakeFailed = "failed"
	// retakeBoots are the boots of one pass (QA's: qaBootMore more),
	// retakeWalks the walks of a retake (one more with its verdict as notes).
	retakeBoots = 1 + qaBootMore
	retakeWalks = 2
	// retakeFailedLead starts the words of a retake's failure after its
	// PR's key (readFixAlert: the factory's own wait).
	retakeFailedLead = "the factory could not retake "
	// retakeWhyRunes bounds a cause in a retake's words.
	retakeWhyRunes = 240
	// retakeGone is why an image is not retaken that the description no
	// longer shows.
	retakeGone = "no longer in the description"
	// retakeHeadMoved begins the words of a retake its PR's head ended.
	retakeHeadMoved = "the PR's head moved"
	// retakeSpace is what gh's --attach trims off a description's end.
	retakeSpace = " \t\r\n"
	// retakeAttachTimeout bounds one upload command.
	retakeAttachTimeout = 5 * time.Minute
)

var (
	// retakePassWaits are the waits before the second and the third pass of
	// a walk whose server did not boot.
	retakePassWaits = []time.Duration{15 * time.Minute, time.Hour}
	// retakeUploadWaits are the waits before each upload's try after the
	// first.
	retakeUploadWaits = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}
)

// retakeRecord is a PR work's retake (retake.json): the loop it retakes
// for and the PR's head, the images, its step, the counts of its failed
// passes, boots of the pass, walks, runs and failed uploads, when its next
// try is due, the walk at work, the notes of a walk again (its verdict,
// relative to the work's folder), the description's line ends before the
// first upload (Tail), whether the end of the PR's next loop takes its
// images on (Carry: its head moved), and the failure's or the quiet end's
// words.
type retakeRecord struct {
	Loop    time.Time    `json:"loop"`
	Head    string       `json:"head,omitempty"`
	Shots   []retakeShot `json:"shots"`
	Step    string       `json:"step"`
	Passes  int          `json:"passes,omitempty"`
	Boots   int          `json:"boots,omitempty"`
	Walks   int          `json:"walks,omitempty"`
	Runs    int          `json:"runs,omitempty"`
	Uploads int          `json:"uploads,omitempty"`
	Next    time.Time    `json:"next,omitzero"`
	Run     *retakeRun   `json:"run,omitempty"`
	Notes   string       `json:"notes,omitempty"`
	Tail    string       `json:"tail,omitempty"`
	Carry   bool         `json:"carry,omitempty"`
	Why     string       `json:"why,omitempty"`
	At      time.Time    `json:"at"`
}

// retakeShot is one image of a retake: its URL in the description, its
// page and state, its token, its new PNG (relative to the work's folder),
// its upload's URL, whether the description shows it, and why it is no
// longer retaken (Left: gone from the description, or not captured).
type retakeShot struct {
	URL     string `json:"url"`
	Page    string `json:"page"`
	State   string `json:"state"`
	Token   string `json:"token"`
	Shot    string `json:"shot,omitempty"`
	New     string `json:"new,omitempty"`
	Swapped bool   `json:"swapped,omitempty"`
	Left    string `json:"left,omitempty"`
}

// open reports whether s still waits for its retake.
func (s retakeShot) open() bool { return s.Left == "" && !s.Swapped }

// retakeRun is a walk at work: its number, its folder (relative to the
// work's), its server's port, its probe's nonce and when it began.
type retakeRun struct {
	N     int       `json:"n"`
	Dir   string    `json:"dir"`
	Port  int       `json:"port"`
	Nonce string    `json:"nonce"`
	Began time.Time `json:"began"`
}

// retakeSession is a walk's hold of the Mac, by PR work (Engine.retakes):
// the fix copy its server runs in, the walker's copy, its cap, its boot (a
// goroutine: done closes when it ends, ready and err its outcome), its
// browser and its ask (asked once the walker was asked, askErr its
// failure), and what it releases: the QA lock, the heavy slot, the drain's
// work item.
type retakeSession struct {
	server, walker Copy
	cap            time.Duration
	ready          bool
	err            error
	browser        bool
	asked          bool
	askErr         error
	cancel         func()
	done           chan struct{}
	release        func()
	unlock         func()
	endWork        func()
}

// retakeKey is the key of a retake's words: the PR's.
func retakeKey(w registry.PRWork) string { return workKey(w) }

// readRetake reads PR work w's retake record; ok is false when it has none.
func (e *Engine) readRetake(w registry.PRWork) (retakeRecord, bool, error) {
	b, err := os.ReadFile(filepath.Join(e.workDir(w), retakeRecordFile))
	if errors.Is(err, fs.ErrNotExist) {
		return retakeRecord{}, false, nil
	}
	if err != nil {
		return retakeRecord{}, false, err
	}
	var rec retakeRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return retakeRecord{}, false, fmt.Errorf("%s: %w", retakeRecordFile, err)
	}
	return rec, true, nil
}

// writeRetake writes PR work w's retake record, stamped now.
func (e *Engine) writeRetake(w registry.PRWork, rec *retakeRecord) error {
	rec.At = e.now().UTC()
	return writeJSON(filepath.Join(e.workDir(w), retakeRecordFile), rec)
}

// saveRetake writes the record, logging a write that fails: the next tick
// tends what it read.
func (e *Engine) saveRetake(w registry.PRWork, rec *retakeRecord) {
	if err := e.writeRetake(w, rec); err != nil {
		e.log.Warn("fix lane: record a retake", "work", w.ID, "err", err)
	}
}

// retakeAtWork reports whether PR work w's retake walks now (its session
// holds the Mac and the fix copy): a new loop of the PR waits behind it. A
// retake that waits (for the QA lock, a heavy slot or its next pass) lets
// a new loop go first, and that loop's end takes its images on
// (beginRetake).
func (e *Engine) retakeAtWork(w registry.PRWork) bool {
	return e.retakeSessionOf(w.ID) != nil
}

// retakeHoldsCopy reports whether PR work w's retake holds its fix copy:
// from its loop's end until its walk ends or a pass fails (the next pass
// claims it again), while no new loop began. No park's release lets it go
// (payFixParks).
func (e *Engine) retakeHoldsCopy(w registry.PRWork) bool {
	rec, ok, err := e.readRetake(w)
	return err == nil && ok && rec.Step == retakeWalk && w.Phase == registry.PRWorkIdle && !e.now().Before(rec.Next)
}

// retakeNote says what a retake did or waits on, as a fix.retake event.
func (e *Engine) retakeNote(ctx context.Context, w registry.PRWork, phase, msg string) {
	e.event(ctx, w.TaskID, "fix.retake", phase, retakeKey(w)+": "+msg)
}

// retakeCap is how many images a loop of PR work w retakes at most: its
// repository's QA page cap.
func (e *Engine) retakeCap(w registry.PRWork) int {
	if repo, ok := e.cfg.FactoryRepo(w.Repo); ok && repo.QA != nil && repo.QA.MaxPages > 0 {
		return repo.QA.MaxPages
	}
	return config.DefaultQAMaxPages
}

// settleShots is shots, PR work w's stale screenshots, with those of
// entries (the "## Stale screenshots" of a pushed turn's report) that read
// and name an image of the PR's description now, by URL (a later entry of
// one image takes its place), at most retakeCap: it drops each other, said
// by a fix.retake event that names its page (a URL's host would read
// <host>: the factory's events scrub hosts), never the fixer's reason. A
// description that does not read keeps every entry that reads: the upload
// reads it again.
func (e *Engine) settleShots(ctx context.Context, w registry.PRWork, shots []fixwork.StaleShot, entries []string) []fixwork.StaleShot {
	if len(entries) == 0 {
		return shots
	}
	body, err := e.d.GitHub.PRBody(ctx, w.Repo, w.Number)
	images := fixwork.DescriptionImages(body)
	for _, entry := range entries {
		s, ok := fixwork.ReadStaleShot(entry)
		switch {
		case !ok:
			e.retakeNote(ctx, w, registry.PhaseInfo, "an entry of the fixer's \"## Stale screenshots\" does not read as `<image URL> "+
				"<page path> <state>: <what changed>`: dropped")
		case err == nil && !slices.Contains(images, s.URL):
			e.retakeNote(ctx, w, registry.PhaseInfo, "the entry of "+s.Page+" names no image of the PR's description: dropped")
		default:
			shots = append(slices.DeleteFunc(shots, func(o fixwork.StaleShot) bool { return o.URL == s.URL }), s)
		}
	}
	if limit := e.retakeCap(w); len(shots) > limit {
		e.retakeNote(ctx, w, registry.PhaseInfo, fmt.Sprintf("%s listed, the retake takes the first %d (the repository's QA page cap): "+
			"dropped those of %s", textx.Count(len(shots), "stale screenshot", "stale screenshots"), limit, strings.Join(shotPages(shots[limit:]), ", ")))
		shots = shots[:limit]
	}
	return shots
}

// shotPages are the pages of shots.
func shotPages(shots []fixwork.StaleShot) []string {
	out := make([]string, len(shots))
	for i, s := range shots {
		out[i] = s.Page
	}
	return out
}

// retakeStart is what the end of a loop began of its retake: whether its
// walk holds the fix copy (the end lets it go no more), and its words,
// which go out after the end's own.
type retakeStart struct {
	holds bool
	say   func(ctx context.Context)
}

// beginRetake begins, at the end of PR work w's loop l, the retake of the
// screenshots its fixers listed (l.Shots) and of those an earlier retake
// of the PR left to it (carriedShots), as the file's doc says: its record,
// whose walk holds the fix copy, or the factory's alert at once for a
// repository the retake cannot run in. A loop with none begins nothing.
func (e *Engine) beginRetake(ctx context.Context, w registry.PRWork, l fixLoop) retakeStart {
	shots := slices.Clone(l.Shots)
	for _, s := range e.carriedShots(w) {
		if !slices.ContainsFunc(shots, func(o fixwork.StaleShot) bool { return o.URL == s.URL }) {
			shots = append(shots, s)
		}
	}
	if len(shots) == 0 {
		return retakeStart{say: func(context.Context) {}}
	}
	if limit := e.retakeCap(w); len(shots) > limit {
		shots = shots[:limit]
	}
	rec := retakeRecord{Loop: l.StartedAt, Step: retakeWalk}
	if v, err := e.d.GitHub.ViewPR(ctx, w.Repo, w.Number); err == nil {
		rec.Head = v.HeadSHA // else the walk reads it
	}
	for i, s := range shots {
		rec.Shots = append(rec.Shots, retakeShot{URL: s.URL, Page: s.Page, State: s.State, Token: fmt.Sprintf("%s%02d", retakeTokenPrefix, i+1)})
	}
	n := textx.Count(len(rec.Shots), "screenshot", "screenshots")
	if why := e.retakeUnrunnable(w); why != "" {
		rec.Step, rec.Why = retakeFailed, why
		e.saveRetake(w, &rec)
		return retakeStart{say: func(ctx context.Context) { e.retakeAlert(ctx, w, rec) }}
	}
	if err := e.writeRetake(w, &rec); err != nil {
		e.log.Warn("fix lane: begin a retake", "work", w.ID, "err", err)
		return retakeStart{say: func(ctx context.Context) {
			e.retakeNote(ctx, w, registry.PhaseFail, fmt.Sprintf("the retake of %s its fix made stale cannot be recorded (%s): "+
				"retaken by no one", n, textx.Clip(err.Error(), retakeWhyRunes)))
		}}
	}
	return retakeStart{holds: true, say: func(ctx context.Context) {
		e.retakeNote(ctx, w, registry.PhaseBegin, fmt.Sprintf("the factory retakes %s its fix made stale, in its fix copy at %s", n,
			cmp.Or(textx.ShortSHA(rec.Head), "the PR's head")))
	}}
}

// carriedShots are the images an earlier retake of PR work w left to the
// end of its next loop: all it did not swap, while it waited or walked when
// the loop began, after it failed, or once its PR's head moved (Carry); an
// image gone from the description is not carried.
func (e *Engine) carriedShots(w registry.PRWork) []fixwork.StaleShot {
	rec, ok, err := e.readRetake(w)
	if err != nil || !ok || rec.Step == retakeDone && !rec.Carry {
		return nil
	}
	var out []fixwork.StaleShot
	for _, s := range rec.Shots {
		if !s.Swapped && s.Left != retakeGone {
			out = append(out, fixwork.StaleShot{URL: s.URL, Page: s.Page, State: s.State})
		}
	}
	return out
}

// retakeUnrunnable says why PR work w's repository cannot run a retake
// (its configuration, and what to add); "" when it can.
func (e *Engine) retakeUnrunnable(w registry.PRWork) string {
	repo, ok := e.cfg.FactoryRepo(w.Repo)
	switch {
	case !ok || repo.QA == nil:
		return w.Repo + " has no [factory.repo.qa]: add one (and fix_copies) to its [[factory.repo]]"
	case repo.FixCopies <= 0:
		return "the fixes of " + w.Repo + " run in per-PR checkouts, which run no server: set fix_copies in its [[factory.repo]]"
	}
	return ""
}

// tendRetakes tends each retake at work (the lane's pass with the key on)
// of a PR with no loop (idle), or whose walk runs (a new loop waits behind
// it, queued); one whose PR has a loop again waits for its end, which takes
// its images on. It ends each walk's session whose work has none at work
// any more.
func (e *Engine) tendRetakes(ctx context.Context) {
	rows, err := e.reg.PRWorkIn(ctx, registry.PRWorkIdle, registry.PRWorkHeld, registry.PRWorkQueued)
	if err != nil {
		e.log.Warn("fix lane: read the works a retake may hold", "err", err)
		return
	}
	tended := map[int64]bool{}
	for _, w := range rows {
		rec, ok, err := e.readRetake(w)
		if err != nil {
			e.log.Warn("fix lane: read a retake", "work", w.ID, "err", err)
			continue
		}
		if !ok || (rec.Step != retakeWalk && rec.Step != retakeUpload) || w.Phase != registry.PRWorkIdle && e.retakeSessionOf(w.ID) == nil {
			continue
		}
		tended[w.ID] = true
		e.tendRetake(ctx, w, rec)
	}
	e.retakeMu.Lock()
	ids := slices.Sorted(maps.Keys(e.retakes))
	e.retakeMu.Unlock()
	for _, id := range ids {
		if !tended[id] {
			e.endRetakeSession(ctx, registry.PRWork{ID: id}, false)
		}
	}
}

// tendRetake moves PR work w's retake (rec) on by a step, once its next try
// is due: a PR that moved on ends it quietly.
func (e *Engine) tendRetake(ctx context.Context, w registry.PRWork, rec retakeRecord) {
	if e.now().Before(rec.Next) {
		return
	}
	why, wait := e.retakeMoot(ctx, w, &rec)
	switch {
	case wait:
		return
	case why != "":
		e.endRetakeSession(ctx, w, rec.Step == retakeWalk)
		rec.Step, rec.Why, rec.Run, rec.Carry = retakeDone, why, nil, strings.HasPrefix(why, retakeHeadMoved)
		e.saveRetake(w, &rec)
		e.retakeNote(ctx, w, registry.PhaseInfo, "the retake ends: "+why)
		return
	}
	switch rec.Step {
	case retakeWalk:
		e.retakeWalkStep(ctx, w, &rec)
	case retakeUpload:
		e.retakeUploadStep(ctx, w, &rec)
	}
}

// retakeMoot says why PR work w's retake has nothing left to do (magnum's
// registry reads its PR merged or closed, or its head moved: the next
// loop's end retakes at the new one); wait when GitHub does not tell the
// head now. A record with no head takes the PR's.
func (e *Engine) retakeMoot(ctx context.Context, w registry.PRWork, rec *retakeRecord) (why string, wait bool) {
	if e.d.Fixes != nil {
		if ci, err := e.heldCI(ctx, PRRef{Repo: w.Repo, Number: w.Number}); err == nil && ci.Found && ci.PR.GHState != store.GHOpen {
			return "the PR merged or closed", false
		}
	}
	v, err := e.d.GitHub.ViewPR(ctx, w.Repo, w.Number)
	if err != nil {
		e.fixNote(ctx, w, "retake: head", "the retake waits to read the PR's head: "+textx.Clip(textx.FirstLine(err.Error()), retakeWhyRunes))
		return "", true
	}
	if rec.Head == "" {
		rec.Head = v.HeadSHA
	}
	if !strings.EqualFold(v.HeadSHA, rec.Head) {
		return fmt.Sprintf("%s from %s to %s: the end of its next loop retakes at its head", retakeHeadMoved, textx.ShortSHA(rec.Head),
			textx.ShortSHA(v.HeadSHA)), false
	}
	return "", false
}

// retakeSessionOf is PR work id's walk session, nil for none.
func (e *Engine) retakeSessionOf(id int64) *retakeSession {
	e.retakeMu.Lock()
	defer e.retakeMu.Unlock()
	return e.retakes[id]
}

// retakeWalkStep moves PR work w's walk on: its session's start (claim,
// lock, slot, server, boot), its browser and its ask once the server
// answers, then its verdict.
func (e *Engine) retakeWalkStep(ctx context.Context, w registry.PRWork, rec *retakeRecord) {
	sess := e.retakeSessionOf(w.ID)
	if sess == nil {
		rec.Run = nil // a walk a stop or a crash cut walks again from its start
		e.startRetakeSession(ctx, w, rec)
		return
	}
	select {
	case <-sess.done:
	default:
		return // its boot runs
	}
	e.retakeMu.Lock()
	ready, berr, browser, asked, askErr := sess.ready, sess.err, sess.browser, sess.asked, sess.askErr
	e.retakeMu.Unlock()
	switch {
	case !ready:
		e.retakeBootFailed(ctx, w, rec, sess, berr)
	case !browser:
		e.retakeAsk(ctx, w, rec, sess)
	case askErr != nil:
		e.retakeWalkFailed(ctx, w, rec, sess, "the walker did not start: "+textx.Clip(textx.FirstLine(scrub.Text(askErr.Error())), retakeWhyRunes), "")
	case asked:
		e.retakeVerdict(ctx, w, rec, sess)
	}
}

// startRetakeSession starts PR work w's walk: once no hold stops launches
// and its fixer is parked, the fix copy (claimFix: the one the loop held,
// or a claim at the PR's head), the machine's QA lock and a heavy slot,
// then the copy's server and its boot, off the loop. Each wait is said once
// (fixNote) and tried again on the next tick.
func (e *Engine) startRetakeSession(ctx context.Context, w registry.PRWork, rec *retakeRecord) {
	if who, what, ok := e.qaGoesOn(); !ok {
		e.fixNote(ctx, w, "retake: "+who, "the retake waits: "+who+": "+what)
		return
	}
	if l, ok, err := e.readLoop(w); err == nil && ok && l.ParkOwed != nil {
		e.fixNote(ctx, w, "retake: park", "the retake waits for the park of the loop's fixer")
		return
	}
	fc, err := e.claimFix(ctx, w)
	switch {
	case errors.Is(err, ErrHeld):
		e.fixNote(ctx, w, "retake: claim: "+err.Error(), "the retake waits: "+err.Error())
		return
	case err != nil:
		e.retakePassFailed(ctx, w, rec, "the fix copy was not claimed: "+textx.Clip(textx.FirstLine(scrub.Text(err.Error())), retakeWhyRunes), "")
		return
	case fc.PerPR():
		e.releaseFix(ctx, w, fc.Name, "its retake cannot run there")
		e.failRetake(ctx, w, rec, "the fixes of "+w.Repo+" run in per-PR checkouts, which run no server: set fix_copies in its [[factory.repo]]")
		return
	}
	sess, wait := e.retakeHold(w)
	if sess == nil {
		if wait != "" {
			e.fixNote(ctx, w, "retake: "+wait, "the retake waits: "+wait)
		}
		return
	}
	sess.server = Copy{Name: fc.Name, Path: fc.Path, Number: fc.Number, Port: fc.Port, Env: fc.Env}
	e.bootRetake(ctx, w, rec, sess)
}

// retakeHold takes the machine's QA lock and a heavy slot for PR work w's
// walk, as a session the engine keeps (Engine.retakes) with its drain's
// work item; nil and the wait when either is held.
func (e *Engine) retakeHold(w registry.PRWork) (*retakeSession, string) {
	lock := e.d.Layout.FactoryQALock()
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		return nil, "the machine's QA lock: " + err.Error()
	}
	unlock, held, err := engine.AcquireLock(lock)
	switch {
	case err != nil:
		return nil, "the machine's QA lock: " + err.Error()
	case held:
		return nil, qaLockWhat
	}
	release, wait := e.fixHeavySlot(w, retakeKey(w))
	if release == nil {
		unlock()
		return nil, wait
	}
	sess := &retakeSession{cancel: func() {}, done: make(chan struct{}), release: release, unlock: unlock,
		endWork: e.beginWork(WorkQA, w.TaskID, "retake of the stale screenshots of "+retakeKey(w))}
	e.retakeMu.Lock()
	e.retakes[w.ID] = sess
	e.retakeMu.Unlock()
	return sess, ""
}

// bootRetake starts the server of session sess's fix copy and its boot,
// off the loop: a port another server answers, or a server that does not
// start, is a boot that failed.
func (e *Engine) bootRetake(ctx context.Context, w registry.PRWork, rec *retakeRecord, sess *retakeSession) {
	repo, _ := e.cfg.FactoryRepo(w.Repo)
	q := *repo.QA
	ready, boot := cmp.Or(q.Ready, config.DefaultQAReady), cmp.Or(q.Boot.Duration, config.DefaultQABoot)
	sess.cap = cmp.Or(q.Cap.Duration, config.DefaultQACap)
	base := strings.TrimSuffix(q.PageURL(sess.server.Port, ""), "/")
	probe, host := qaProbeURL(qaRun{URL: base, Ready: ready})
	fail := func(why string) { // sess.ready stays false
		e.retakeMu.Lock()
		sess.err = errors.New(why)
		e.retakeMu.Unlock()
		close(sess.done)
	}
	if sess.server.Port <= 0 {
		fail(sess.server.Name + " has no port: its env names no PORT")
		return
	}
	if status, err := e.probeQA(ctx, probe, host); err == nil {
		fail(fmt.Sprintf("port %d already answers before the copy's server started (%s answered %d): another server holds it",
			sess.server.Port, ready, status))
		return
	}
	wc, err := e.qaWalkerCopy(sess.server)
	if err != nil {
		fail("the walker's copy: " + err.Error())
		return
	}
	sess.walker = wc
	rec.Boots++
	e.saveRetake(w, rec)
	e.retakeNote(ctx, w, registry.PhaseBegin, fmt.Sprintf("starts %s's server, which has %s to answer %s", sess.server.Name, boot, ready))
	if err := e.d.Copies.StartServer(ctx, sess.server); err != nil {
		fail("the copy's server did not start: " + textx.Clip(textx.FirstLine(scrub.Text(err.Error())), retakeWhyRunes))
		return
	}
	bctx, cancel := context.WithTimeout(e.bgCtx, boot+qaBootSlack)
	sess.cancel = cancel
	c := sess.server
	e.bg.Go(func() {
		defer close(sess.done)
		defer cancel()
		ok, err := e.bootQA(bctx, c, probe, host, ready, boot)
		e.retakeMu.Lock()
		sess.ready, sess.err = ok, err
		e.retakeMu.Unlock()
	})
}

// retakeBootFailed takes a boot of PR work w's walk that failed (berr):
// one more boot in the pass, else the pass failed.
func (e *Engine) retakeBootFailed(ctx context.Context, w registry.PRWork, rec *retakeRecord, sess *retakeSession, berr error) {
	why := "the copy's server did not answer"
	if berr != nil {
		why = textx.Clip(textx.FirstLine(scrub.Text(berr.Error())), retakeWhyRunes)
	}
	logs := serverLogIn(e.d.Layout.Logs(), sess.server.Name)
	e.endRetakeSession(ctx, w, false)
	if rec.Boots < retakeBoots {
		e.retakeNote(ctx, w, registry.PhaseFail, fmt.Sprintf("the server's boot %d failed (%s): it boots once more", rec.Boots, why))
		e.saveRetake(w, rec)
		return
	}
	e.retakePassFailed(ctx, w, rec, why, " (log: "+logs+")")
}

// retakePassFailed ends a pass of PR work w's walk that failed (why, and
// where to read more): its fix copy let go, the next pass after its wait,
// or, after the last, the retake's failure.
func (e *Engine) retakePassFailed(ctx context.Context, w registry.PRWork, rec *retakeRecord, why, more string) {
	e.releaseFix(ctx, w, "", "its retake's pass failed")
	rec.Passes++
	rec.Boots = 0
	if rec.Passes > len(retakePassWaits) {
		e.failRetake(ctx, w, rec, why+more)
		return
	}
	wait := retakePassWaits[rec.Passes-1]
	rec.Next = e.now().Add(wait).UTC()
	e.saveRetake(w, rec)
	e.retakeNote(ctx, w, registry.PhaseFail, fmt.Sprintf("pass %d of the retake failed: %s%s; the next pass in %s", rec.Passes, why, more,
		textx.DurationWords(wait)))
}

// retakeAsk starts the factory's Chrome for PR work w's walk in a new run
// folder, writes its images and probe there, and asks fx-qa-retake on the
// fix row, off the loop.
func (e *Engine) retakeAsk(ctx context.Context, w registry.PRWork, rec *retakeRecord, sess *retakeSession) {
	if who, what, ok := e.qaGoesOn(); !ok {
		e.fixNote(ctx, w, "retake: "+who, "the retake waits: "+who+": "+what)
		return
	}
	role, ok := e.cfg.FactoryRole(config.FactoryRetakeWalkerRole)
	if !ok {
		e.failRetake(ctx, w, rec, "no factory role "+config.FactoryRetakeWalkerRole)
		return
	}
	run, err := e.newRetakeRun(w, rec, sess)
	if err != nil {
		e.retakeWalkFailed(ctx, w, rec, sess, "its run folder: "+textx.Clip(err.Error(), retakeWhyRunes), "")
		return
	}
	dir := filepath.Join(e.workDir(w), filepath.FromSlash(run.Dir))
	cdp, err := e.d.Copies.StartBrowser(ctx, sess.server, dir)
	if err != nil {
		e.retakeWalkFailed(ctx, w, rec, sess, "the factory's Chrome did not start: "+textx.Clip(textx.FirstLine(scrub.Text(err.Error())),
			retakeWhyRunes), "")
		return
	}
	env := maps.Clone(sess.walker.Env)
	env[qaEnvCDP], env[qaEnvSession] = cdp, retakeBrowserSession(w, run.N)
	env[qaEnvIdle] = strconv.FormatInt(qaBrowserIdle.Milliseconds(), 10)
	prompt, err := e.retakePrompt(w, rec, run, sess, role, cdp)
	if err != nil {
		e.retakeWalkFailed(ctx, w, rec, sess, "its prompt: "+textx.Clip(err.Error(), retakeWhyRunes), "")
		return
	}
	rec.Run = &run
	e.saveRetake(w, rec)
	e.retakeMu.Lock()
	sess.browser, sess.asked, sess.askErr = true, false, nil
	e.retakeMu.Unlock()
	e.retakeNote(ctx, w, registry.PhaseOK, fmt.Sprintf("walk %d: the copy's server answers and the factory's Chrome runs: %s captures %s",
		run.N, role.Name, textx.Count(len(openShots(rec.Shots)), "image", "images")))
	actx := context.WithoutCancel(ctx)
	e.bg.Go(func() {
		_, err := e.d.Runtime.AskFix(actx, w, role, prompt, sess.server.Path, env)
		e.retakeMu.Lock()
		sess.asked, sess.askErr = err == nil, err
		e.retakeMu.Unlock()
	})
}

// retakeBrowserSession is the browser session of walk n of PR work w.
func retakeBrowserSession(w registry.PRWork, n int) string {
	return fmt.Sprintf("magnum-retake-%d-%d", w.ID, n)
}

// openShots are the images of shots still to capture: no shot yet, none
// left.
func openShots(shots []retakeShot) []retakeShot {
	var out []retakeShot
	for _, s := range shots {
		if s.Left == "" && s.Shot == "" {
			out = append(out, s)
		}
	}
	return out
}

// newRetakeRun makes the folder of PR work w's next walk run
// (retake/<n>-<sha7>), with its images (only those still to capture: ids,
// paths and states) and its probe, under a fresh nonce.
func (e *Engine) newRetakeRun(w registry.PRWork, rec *retakeRecord, sess *retakeSession) (retakeRun, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return retakeRun{}, err
	}
	rec.Runs++
	run := retakeRun{N: rec.Runs, Dir: path.Join("retake", fmt.Sprintf("%d-%s", rec.Runs, textx.ShortSHA(rec.Head))), Port: sess.server.Port,
		Nonce: hex.EncodeToString(nonce), Began: e.now().UTC()}
	dir := filepath.Join(e.workDir(w), filepath.FromSlash(run.Dir))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return retakeRun{}, err
	}
	type image struct {
		ID    string `json:"id"`
		Path  string `json:"path"`
		State string `json:"state"`
	}
	var images []image
	for _, s := range openShots(rec.Shots) {
		images = append(images, image{ID: s.Token, Path: s.Page, State: s.State})
	}
	if err := writeJSON(filepath.Join(dir, retakeImagesFile), images); err != nil {
		return retakeRun{}, err
	}
	return run, os.WriteFile(filepath.Join(dir, qaProbeFile), qaProbeScript(run.Nonce), 0o600)
}

// retakePrompt renders fx-qa-retake's prompt (role's) for walk run of PR
// work w, whose session sess runs the copy's server, and whose browser's
// DevTools are at cdp.
func (e *Engine) retakePrompt(w registry.PRWork, rec *retakeRecord, run retakeRun, sess *retakeSession, role config.Role,
	cdp string) (string, error) {
	p, err := e.cfg.ResolvePrompt(role.Prompt)
	if err != nil {
		return "", err
	}
	repo, _ := e.cfg.FactoryRepo(w.Repo)
	q := *repo.QA
	work, dir := e.workDir(w), filepath.Join(e.workDir(w), filepath.FromSlash(run.Dir))
	d := PromptData{Repo: w.Repo, Copy: sess.server.Path, TaskDir: work, QARun: dir, QAURL: strings.TrimSuffix(q.PageURL(run.Port, ""), "/"),
		QACDP: cdp, QASession: retakeBrowserSession(w, run.N), QAProbe: filepath.Join(dir, qaProbeFile),
		QAVerdict: filepath.Join(dir, qaVerdictFile), QASignIn: q.SignIn, QAData: q.Data, QASkill: q.Skill,
		QAMaxPages: e.retakeCap(w), QAMaxShots: QAMaxShots, RetakeFile: filepath.Join(dir, retakeImagesFile),
		DBLockCommand: agents.DBLockLine(e.d.Layout.Binary(), sess.server.Path, role.Name)}
	if rec.Notes != "" {
		d.RetakeNotes = filepath.Join(work, filepath.FromSlash(rec.Notes))
	}
	return agents.RenderPrompt(p, d)
}

// retakeVerdict reads the verdict of PR work w's walk once its walker
// wrote it, or ends a walk past its cap: each image it captured keeps its
// shot, the others walk once more or are left.
func (e *Engine) retakeVerdict(ctx context.Context, w registry.PRWork, rec *retakeRecord, sess *retakeSession) {
	run := rec.Run
	if run == nil {
		e.retakeWalkFailed(ctx, w, rec, sess, "its record lost the walk", "")
		return
	}
	file := path.Join(run.Dir, qaVerdictFile)
	if _, err := os.Stat(filepath.Join(e.workDir(w), filepath.FromSlash(file))); err != nil {
		if e.now().Sub(run.Began) > sess.cap {
			e.retakeWalkFailed(ctx, w, rec, sess, fmt.Sprintf("the walker wrote no verdict within %s", textx.DurationWords(sess.cap)), "")
		}
		return
	}
	v, problem := readQAVerdict(e.workDir(w), run.Dir, run.Began.Add(-time.Second), qaWant{Head: rec.Head, Nonce: run.Nonce, Port: run.Port,
		MaxPages: e.retakeCap(w)})
	if problem != nil {
		e.retakeWalkFailed(ctx, w, rec, sess, "its verdict was refused: "+textx.Clip(problem.why, retakeWhyRunes), file)
		return
	}
	pages := map[string]QAPage{}
	for _, p := range v.Pages {
		pages[p.ID] = p
	}
	blocked := map[string]string{}
	for _, b := range v.Blocked {
		blocked[b.What] = b.Why
	}
	var left []string
	for i := range rec.Shots {
		s := &rec.Shots[i]
		if s.Left != "" || s.Shot != "" {
			continue
		}
		if p, ok := pages[s.Token]; ok {
			s.Shot = path.Join(run.Dir, p.Shot)
			continue
		}
		left = append(left, s.Page+" ("+s.State+"): "+cmp.Or(textx.Clip(scrub.Text(blocked[s.Token]), retakeWhyRunes), "the walker named it nowhere"))
	}
	if len(left) > 0 {
		e.retakeWalkFailed(ctx, w, rec, sess, "it did not retake "+strings.Join(left, "; "), file)
		return
	}
	e.endRetakeWalk(ctx, w, rec)
}

// retakeWalkFailed takes a walk of PR work w that failed or left images
// (why; notes is its verdict, relative to the work's folder, "" for
// none): one walk more, with the verdict as its notes, in the same
// session; after it, the images it did not capture are left and the walk
// ends.
func (e *Engine) retakeWalkFailed(ctx context.Context, w registry.PRWork, rec *retakeRecord, sess *retakeSession, why, notes string) {
	rec.Walks++
	_ = e.d.Runtime.EndAskFix(context.WithoutCancel(ctx), w, config.FactoryRetakeWalkerRole)
	if err := e.d.Copies.StopBrowser(context.WithoutCancel(ctx), sess.server); err != nil {
		e.log.Warn("fix lane: stop a retake's browser", "work", w.ID, "err", err)
	}
	if rec.Walks < retakeWalks {
		rec.Notes, rec.Run = notes, nil
		e.retakeMu.Lock()
		sess.browser, sess.asked, sess.askErr = false, false, nil
		e.retakeMu.Unlock()
		e.saveRetake(w, rec)
		e.retakeNote(ctx, w, registry.PhaseFail, fmt.Sprintf("walk %d: %s: it walks once more", rec.Walks, why))
		return
	}
	for i := range rec.Shots {
		if s := &rec.Shots[i]; s.Left == "" && s.Shot == "" {
			s.Left = "not captured"
		}
	}
	rec.Why = why
	e.retakeNote(ctx, w, registry.PhaseFail, fmt.Sprintf("walk %d: %s", rec.Walks, why))
	e.endRetakeWalk(ctx, w, rec)
}

// endRetakeWalk ends PR work w's walk: its session and the fix copy go,
// and the upload follows at once when it captured an image, else the
// retake failed.
func (e *Engine) endRetakeWalk(ctx context.Context, w registry.PRWork, rec *retakeRecord) {
	e.endRetakeSession(ctx, w, true)
	rec.Run = nil
	if !slices.ContainsFunc(rec.Shots, func(s retakeShot) bool { return s.Shot != "" }) {
		e.failRetake(ctx, w, rec, rec.Why)
		return
	}
	rec.Step, rec.Next = retakeUpload, time.Time{}
	e.saveRetake(w, rec)
	e.retakeUploadStep(ctx, w, rec)
}

// endRetakeSession ends PR work w's walk session, if any, on a context of
// its own: its boot cancelled and waited for, the walker parked, the
// browser and the server stopped, the QA lock, the heavy slot and the
// drain's work item let go; and, with letCopyGo, the fix copy too.
func (e *Engine) endRetakeSession(ctx context.Context, w registry.PRWork, letCopyGo bool) {
	ctx = context.WithoutCancel(ctx)
	e.retakeMu.Lock()
	sess := e.retakes[w.ID]
	delete(e.retakes, w.ID)
	e.retakeMu.Unlock()
	if sess != nil {
		sess.cancel()
		<-sess.done
		if err := e.d.Runtime.EndAskFix(ctx, w, config.FactoryRetakeWalkerRole); err != nil {
			e.log.Info("fix lane: park a retake's walker", "work", w.ID, "err", err)
		}
		if err := e.d.Copies.StopBrowser(ctx, sess.server); err != nil {
			e.log.Warn("fix lane: stop a retake's browser", "work", w.ID, "err", err)
		}
		if sess.server.Name != "" {
			if err := e.d.Copies.StopServer(ctx, sess.server); err != nil {
				e.log.Warn("fix lane: stop a retake's server", "work", w.ID, "err", err)
			}
		}
		sess.unlock()
		sess.release()
		sess.endWork()
	}
	if letCopyGo && w.Repo != "" {
		e.releaseFix(ctx, w, "", "its retake's walk ended")
	}
}

// stopRetakes cuts every walk with the daemon (their records keep the walk:
// the next start walks again), on a context of its own.
func (e *Engine) stopRetakes(ctx context.Context) {
	e.retakeMu.Lock()
	ids := slices.Sorted(maps.Keys(e.retakes))
	e.retakeMu.Unlock()
	for _, id := range ids {
		w, err := e.reg.PRWorkByID(ctx, id)
		if err != nil {
			w = registry.PRWork{ID: id}
		}
		e.endRetakeSession(ctx, w, false)
		if rec, ok, err := e.readRetake(w); err == nil && ok && rec.Run != nil {
			rec.Run = nil // walked again from its start, in a run folder of its own
			e.saveRetake(w, &rec)
		}
	}
}

// retakeUploadStep uploads the PNGs of PR work w's retake that are not up
// yet and swaps the uploaded ones into the description, read fresh each
// time; a try that falls short waits for the next, and the last ends the
// retake with what it could not do.
func (e *Engine) retakeUploadStep(ctx context.Context, w registry.PRWork, rec *retakeRecord) {
	why := e.uploadShots(ctx, w, rec)
	if swap := e.swapShots(ctx, w, rec); why == "" { // what went up is swapped in even when the rest did not
		why = swap
	}
	if why == "" && !slices.ContainsFunc(rec.Shots, func(s retakeShot) bool { return s.open() }) {
		e.finishRetake(ctx, w, rec)
		return
	}
	rec.Uploads++
	if rec.Uploads > len(retakeUploadWaits) {
		e.failRetake(ctx, w, rec, why)
		return
	}
	wait := retakeUploadWaits[rec.Uploads-1]
	rec.Next = e.now().Add(wait).UTC()
	e.saveRetake(w, rec)
	e.retakeNote(ctx, w, registry.PhaseFail, fmt.Sprintf("upload try %d: %s; it tries again in %s", rec.Uploads, why, textx.DurationWords(wait)))
}

// uploadShots uploads each captured image of rec with no upload yet (an
// image no longer in the description is left), and reads the description
// back for their URLs: why names what fell short ("" when every one went
// up).
func (e *Engine) uploadShots(ctx context.Context, w registry.PRWork, rec *retakeRecord) string {
	body, err := e.d.GitHub.PRBody(ctx, w.Repo, w.Number)
	if err != nil {
		return "the description does not read: " + textx.Clip(textx.FirstLine(err.Error()), retakeWhyRunes)
	}
	e.leaveGone(ctx, w, rec, body)
	var files, tokens []string
	for _, s := range rec.Shots {
		if s.Left == "" && s.Shot != "" && s.New == "" {
			files = append(files, filepath.Join(e.workDir(w), filepath.FromSlash(s.Shot))+"#"+s.Token)
			tokens = append(tokens, s.Token)
		}
	}
	if len(files) == 0 {
		return ""
	}
	repo, _ := e.cfg.FactoryRepo(w.Repo)
	var argv []string
	if repo.QA != nil {
		argv = repo.QA.AttachArgs(w.Repo, w.Number, files)
	}
	if rec.Tail == "" {
		rec.Tail = body[len(strings.TrimRight(body, retakeSpace)):]
	}
	dir := filepath.Join(e.workDir(w), "retake")
	aerr := e.d.GitHub.AttachPRFiles(ctx, w.Repo, w.Number, dir, argv, files)
	after, err := e.d.GitHub.PRBody(ctx, w.Repo, w.Number)
	if err != nil {
		return "the description does not read after the upload: " + textx.Clip(textx.FirstLine(err.Error()), retakeWhyRunes)
	}
	got := fixwork.ReadAttached(after, tokens)
	missing := 0
	for i := range rec.Shots {
		s := &rec.Shots[i]
		if u, ok := got[s.Token]; ok && s.New == "" {
			s.New = u
		} else if slices.Contains(tokens, s.Token) {
			missing++
		}
	}
	e.saveRetake(w, rec)
	switch {
	case missing > 0 && aerr != nil:
		return fmt.Sprintf("%s did not go up: %s", textx.Count(missing, "image", "images"),
			textx.Clip(textx.FirstLine(scrub.Text(aerr.Error())), retakeWhyRunes))
	case missing > 0:
		return fmt.Sprintf("%s did not show in the description after the upload", textx.Count(missing, "image", "images"))
	}
	return ""
}

// leaveGone leaves each open image of rec that the description (body) no
// longer shows: someone took it out, and nothing is to swap.
func (e *Engine) leaveGone(ctx context.Context, w registry.PRWork, rec *retakeRecord, body string) {
	images := fixwork.DescriptionImages(body)
	for i := range rec.Shots {
		if s := &rec.Shots[i]; s.open() && !slices.Contains(images, s.URL) {
			s.Left = retakeGone
			e.retakeNote(ctx, w, registry.PhaseInfo, "the image of "+s.Page+" is no longer in the PR's description: dropped")
		}
	}
}

// swapShots swaps each uploaded image of rec into the description, read
// fresh (an appended line whose upload's read-back failed gives its URL
// here), in one edit that also drops the lines the uploads appended (and
// gives the description back the line ends gh's --attach trims off its
// end before it appends them: rec.Tail), and reads it back: each image whose new URL it shows, its old one gone, is
// swapped. why names what fell short ("" when all are in): an edit that
// failed, or a description written over in between (the swap gone), which
// the next try reads and swaps again.
func (e *Engine) swapShots(ctx context.Context, w registry.PRWork, rec *retakeRecord) string {
	body, err := e.d.GitHub.PRBody(ctx, w.Repo, w.Number)
	if err != nil {
		return "the description does not read: " + textx.Clip(textx.FirstLine(err.Error()), retakeWhyRunes)
	}
	e.leaveGone(ctx, w, rec, body)
	tokens := make([]string, 0, len(rec.Shots))
	for _, s := range rec.Shots {
		tokens = append(tokens, s.Token)
	}
	up := fixwork.ReadAttached(body, tokens) // an upload whose read-back failed
	swap := map[string]string{}
	for i := range rec.Shots {
		s := &rec.Shots[i]
		if u, ok := up[s.Token]; ok && s.New == "" && s.Shot != "" {
			s.New = u
		}
		if s.open() && s.New != "" {
			swap[s.URL] = s.New
		}
	}
	swapped, _ := fixwork.SwapImages(body, swap)
	out := fixwork.DropAttached(swapped, tokens)
	if out != swapped && strings.TrimRight(out, retakeSpace) == out {
		out += rec.Tail
	}
	if out != body {
		file := filepath.Join(e.workDir(w), "retake", retakeBodyFile)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return "the description's file: " + err.Error()
		}
		if err := os.WriteFile(file, []byte(out), 0o600); err != nil {
			return "the description's file: " + err.Error()
		}
		if err := e.d.GitHub.EditPRBody(ctx, w.Repo, w.Number, file); err != nil {
			return "the description's edit failed: " + textx.Clip(textx.FirstLine(scrub.Text(err.Error())), retakeWhyRunes)
		}
	}
	back, err := e.d.GitHub.PRBody(ctx, w.Repo, w.Number)
	if err != nil {
		return "the description does not read after the swap: " + textx.Clip(textx.FirstLine(err.Error()), retakeWhyRunes)
	}
	images := fixwork.DescriptionImages(back)
	lost := 0
	for i := range rec.Shots {
		s := &rec.Shots[i]
		switch {
		case !s.open() || s.New == "":
		case slices.Contains(images, s.New) && !slices.Contains(images, s.URL):
			s.Swapped = true
		default:
			lost++
		}
	}
	e.saveRetake(w, rec)
	if lost > 0 {
		return fmt.Sprintf("the description did not keep the swap of %s (written over in between)", textx.Count(lost, "image", "images"))
	}
	return ""
}

// finishRetake ends PR work w's retake: one news alert names the pages of
// the images the description shows now (by their paths: the factory's
// events scrub every host, so a link would read https://<host>/…), or,
// when one is not swapped, the retake failed.
func (e *Engine) finishRetake(ctx context.Context, w registry.PRWork, rec *retakeRecord) {
	var pages, left []string
	for _, s := range rec.Shots {
		switch {
		case s.Swapped:
			pages = append(pages, s.Page)
		case s.Left != retakeGone:
			left = append(left, s.Page)
		}
	}
	if len(left) > 0 {
		e.failRetake(ctx, w, rec, cmp.Or(rec.Why, "not swapped: "+strings.Join(left, ", ")))
		return
	}
	rec.Step, rec.Next = retakeDone, time.Time{}
	e.saveRetake(w, rec)
	if len(pages) == 0 {
		e.retakeNote(ctx, w, registry.PhaseInfo, "the retake ends: no stale screenshot is left in the description")
		return
	}
	e.retakeNote(ctx, w, registry.PhaseOK, fmt.Sprintf("the description shows %s", textx.Count(len(pages), "new screenshot", "new screenshots")))
	e.alert(ctx, w.TaskID, fmt.Sprintf("%s: the factory retook %s its fix made stale, and the description shows %s now: %s", retakeKey(w),
		textx.Count(len(pages), "screenshot", "screenshots"), textx.Plural(len(pages), "it", "them"), strings.Join(pages, ", ")))
}

// failRetake ends PR work w's retake as failed (why) and alerts it.
func (e *Engine) failRetake(ctx context.Context, w registry.PRWork, rec *retakeRecord, why string) {
	rec.Step, rec.Why, rec.Next, rec.Run = retakeFailed, why, time.Time{}, nil
	e.saveRetake(w, rec)
	e.retakeAlert(ctx, w, *rec)
}

// retakeAlert alerts the failure of PR work w's retake (rec): the factory's
// own wait, which names its cause, the images it swapped and those it
// could not.
func (e *Engine) retakeAlert(ctx context.Context, w registry.PRWork, rec retakeRecord) {
	var done, left int
	for _, s := range rec.Shots {
		switch {
		case s.Swapped:
			done++
		case s.Left != retakeGone:
			left++
		}
	}
	msg := fmt.Sprintf("%s%s its fix made stale: %s", retakeFailedLead, textx.Count(left, "screenshot", "screenshots"), rec.Why)
	if done > 0 {
		msg += fmt.Sprintf(" (it swapped %d in)", done)
	}
	e.retakeNote(ctx, w, registry.PhaseFail, msg)
	e.alert(ctx, w.TaskID, retakeKey(w)+": "+msg)
}
