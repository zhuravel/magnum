package factory

// What a fix cycle's local rounds missed, and what Magnum's public review
// reverses of them (DECISIONS "A fix cycle's local rounds", item 3 of T5a's
// brief), read at the end of the cycle's re-review that posted: Magnum's
// first round on the PR that posted after the request, at the pushed head
// (Magnum.FirstPostedRound), its P0 to P2 findings matched by place
// against the findings of the cycle's local rounds (internal/escapes, the
// one near rule: the same path, within escapes.NearLines; the fix's
// commits move few lines, so every head is taken as comparable).
//
//   - An escape: a posted P0 to P2 that no local finding of the cycle was
//     near. It is the next cycle's input as every finding of the
//     re-review is (the next fixer fixes that review), and a record of the
//     PR work's (fix-escapes.json in its folder, one entry per re-review by
//     its FixRef, written once; fix.escapes counts them): no title, no
//     body, only the factory's hash of a title.
//   - A reversal: a posted P0 to P2 near a local finding the fixer fixed
//     in the cycle (a round's finding handed to the fixer for its held
//     fix): the public review asks for the lines the local round had the
//     fixer change, the two reviews pull the code two ways, an oscillation.
//     The loop ends needing you, naming the place, with no next cycle.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/escapes"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixEscapesFile is the PR work's record of what its fix cycles' local
// rounds missed, in its folder.
const fixEscapesFile = "fix-escapes.json"

// fixEscapeCheck is one entry of fix-escapes.json: the re-review it read
// (its FixRef, magnum's run and round, the head, the review's id on GitHub:
// 0 in an entry written before it was kept), how many P0 to P2 it posted,
// the cycle's local rounds it compared (by review cycle id), its escapes
// and its reversals, and when it was read.
type fixEscapeCheck struct {
	Ref       fixwork.FixRef `json:"ref"`
	RunID     string         `json:"run_id"`
	Round     int            `json:"round"`
	Head      string         `json:"head"`
	ReviewID  int64          `json:"review_id,omitempty"`
	Posted    int            `json:"posted"`
	Rounds    []int64        `json:"rounds"`
	Escapes   []fixEscape    `json:"escapes,omitempty"`
	Reversals []fixEscape    `json:"reversals,omitempty"`
	At        time.Time      `json:"at"`
}

// fixEscape is one posted finding of an entry: magnum's id of it, its place
// and priority, the factory's hash of its title and, for an escape, why no
// local finding caught it (escapes.Reason), for a reversal the local round
// whose fixed finding it lands on.
type fixEscape struct {
	FindingID  int64  `json:"finding_id"`
	Path       string `json:"path,omitempty"`
	StartLine  int    `json:"start_line,omitempty"`
	EndLine    int    `json:"end_line,omitempty"`
	Priority   string `json:"priority"`
	TitleHash  string `json:"title_hash,omitempty"`
	Reason     string `json:"reason,omitempty"`
	LocalCycle int64  `json:"local_cycle,omitempty"`
}

// readFixEscapes reads the PR work folder dir's record; none is empty.
func readFixEscapes(dir string) ([]fixEscapeCheck, error) {
	b, err := os.ReadFile(filepath.Join(dir, fixEscapesFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []fixEscapeCheck
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", fixEscapesFile, err)
	}
	return out, nil
}

// localEscapes reads, at the posted end of PR work w's re-review rr (its
// loop's record names it), what Magnum's posted round of the push found
// against the cycle's local rounds (turn t's): the escapes and the
// reversals (the file's doc), recorded once per re-review. It returns that
// record, whose reversals the loop's end weighs (reversalWords; the zero
// record for none). A cycle that ran no local round, a daemon without
// Magnum's registry, and a read that fails or finds no posted round at the
// pushed head check nothing (logged): the loop goes on by Magnum's review
// alone.
func (e *Engine) localEscapes(ctx context.Context, w registry.PRWork, rr *fixReReview, t fixerTurn) fixEscapeCheck {
	if rr == nil || rr.Local == nil || t.Local == nil || len(t.Local.Rounds) == 0 || e.d.Magnum == nil {
		return fixEscapeCheck{}
	}
	dir := e.workDir(w)
	done, err := readFixEscapes(dir)
	if err != nil {
		e.log.Warn("fix lane: read what a cycle's local rounds missed", "work", w.ID, "err", err)
		return fixEscapeCheck{}
	}
	if i := slices.IndexFunc(done, func(c fixEscapeCheck) bool { return c.Ref == rr.Ref }); i >= 0 {
		return done[i]
	}
	round, ok, err := e.d.Magnum.FirstPostedRound(ctx, PRRef{Repo: w.Repo, Number: w.Number}, rr.Intent)
	switch {
	case err != nil:
		e.log.Warn("fix lane: read magnum's re-review for what the local rounds missed", "work", w.ID, "err", err)
		return fixEscapeCheck{}
	case !ok || round.Head != rr.Ref.Head:
		return fixEscapeCheck{}
	}
	var local, handed []escapes.Finding
	var rounds []int64
	for _, p := range t.Local.Rounds {
		rounds = append(rounds, p.Cycle)
		res, ok, err := readRoundResult(dir, p.N)
		if err != nil || !ok {
			continue
		}
		for i, f := range res.Findings {
			if f.Simplification {
				continue
			}
			lf := escapes.Finding{Source: escapes.SourceLocal, Ref: strconv.FormatInt(p.Cycle, 10) + ":" + strconv.Itoa(i), Path: f.Path,
				StartLine: f.Line, EndLine: f.Line, Priority: f.Severity, Round: p.N}
			local = append(local, lf)
			if p.Handed && blockingSeverity(f.Severity) {
				handed = append(handed, lf)
			}
		}
	}
	check := fixEscapeCheck{Ref: rr.Ref, RunID: round.RunID, Round: round.Round, Head: round.Head, ReviewID: round.ReviewID, Rounds: rounds,
		At: e.now().UTC()}
	var posted []escapes.Finding
	byRef := map[string]PostedFinding{}
	for _, f := range round.Findings {
		p, ok := escapePriority(f.Priority)
		if !ok {
			continue
		}
		ref := strconv.FormatInt(f.ID, 10)
		byRef[ref] = f
		posted = append(posted, escapes.Finding{Source: escapes.SourcePosted, Ref: ref, Path: f.Path, StartLine: f.StartLine, EndLine: f.EndLine,
			Priority: p, TitleHash: titleHash(f.Title), Round: round.Round})
	}
	check.Posted = len(posted)
	for _, m := range escapes.Match(local, posted) {
		check.Escapes = append(check.Escapes, postedEscape(m.Finding, string(m.Reason), 0))
	}
	missed := map[string]bool{}
	for _, m := range escapes.Match(handed, posted) {
		missed[m.Finding.Ref] = true
	}
	for _, f := range posted {
		if missed[f.Ref] {
			continue
		}
		var cycle int64
		for _, h := range handed {
			if d, ok := escapes.Distance(h, f); ok && h.Path == f.Path && d <= escapes.NearLines {
				cycle, _ = strconv.ParseInt(strings.SplitN(h.Ref, ":", 2)[0], 10, 64)
				break
			}
		}
		check.Reversals = append(check.Reversals, postedEscape(f, "", cycle))
	}
	if err := writeJSON(filepath.Join(dir, fixEscapesFile), append(done, check)); err != nil {
		e.log.Warn("fix lane: record what a cycle's local rounds missed", "work", w.ID, "err", err)
	}
	if len(check.Escapes) > 0 || len(check.Reversals) > 0 {
		e.event(ctx, w.TaskID, "fix.escapes", registry.PhaseInfo, fmt.Sprintf("%s: magnum's re-review of %s posted %s; the cycle's %s "+
			"missed %d of them, and %d land on the lines of a local finding the fixer fixed (%s)", workKey(w), textx.ShortSHA(rr.Ref.Head),
			textx.Count(check.Posted, "P0 to P2 finding", "P0 to P2 findings"), textx.Count(len(rounds), "local round", "local rounds"),
			len(check.Escapes), len(check.Reversals), fixEscapesFile))
	}
	return check
}

// postedEscape is posted finding f as an entry keeps it.
func postedEscape(f escapes.Finding, reason string, cycle int64) fixEscape {
	id, _ := strconv.ParseInt(f.Ref, 10, 64)
	return fixEscape{FindingID: id, Path: f.Path, StartLine: f.StartLine, EndLine: f.EndLine, Priority: f.Priority, TitleHash: f.TitleHash,
		Reason: reason, LocalCycle: cycle}
}

// reversalWords is the loop's end for check's reversals ("" for none):
// the places, never a finding's words.
func reversalWords(check fixEscapeCheck) string {
	if len(check.Reversals) == 0 {
		return ""
	}
	return fmt.Sprintf("fix: magnum's re-review of %s posted %s on the lines of a local finding the fixer fixed in the cycle (%s): the "+
		"local round and the public review pull that code two ways, an oscillation; decide which way it goes, then `magnum fix`",
		textx.ShortSHA(check.Head), textx.Count(len(check.Reversals), "finding", "findings"), strings.Join(reversalPlaces(check), ", "))
}

// reversalPlaces name check's reversals by priority and place ("P2
// app/models/offer.rb:43"), never by a finding's words.
func reversalPlaces(check fixEscapeCheck) []string {
	places := make([]string, 0, len(check.Reversals))
	for _, r := range check.Reversals {
		places = append(places, fmt.Sprintf("%s %s:%d", r.Priority, cmp.Or(r.Path, "?"), r.EndLine))
	}
	return places
}
