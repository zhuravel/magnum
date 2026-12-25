package engine

// Stalemates (DECISIONS "Replies on magnum's threads get an answer without
// a push" and "A stopped thread whose last answer is a fix is no
// stalemate"): after two of magnum's rebuttals in one thread an author's agent
// and magnum's judge could argue forever, a round each. A thread where
// someone answered again after the second rebuttal is marked stop in the
// threads file (pipeline.StopThread): the judge replies there no more,
// post-review refuses to, and the board flags the PR for the operator,
// unless the answer says fixed, until they act on it (a review they ask
// for, a verdict, a mute); a later answer in that thread flags it again.
// The judge still decides the finding: a
// stopped thread whose answer it accepts is not among the round's stops
// (pipeline.RoundResult.Stops), so it is not flagged, and a round that
// settles a flagged one clears the flag without marking it seen; a
// continued turn or an adopted review, which read no threads, settles the
// flag its earlier round raised before its judge decided
// (pipeline.RoundResult.StopsOpen). A stopped thread whose last answer is a
// fix is no stalemate, whatever the judge says of it: nobody argues there,
// and the review names what is still open.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// KVPRStalemate holds the threads of a PR where magnum stopped arguing and
// the operator has not acted since (Stalemate as JSON); the board flags the
// PR while it is set.
func KVPRStalemate(prID int64) string { return fmt.Sprintf("pr.%d.stalemate", prID) }

// kvPRStalemateSeen holds the stopped threads the operator acted on (thread
// id → the answer they saw): a round that finds no newer answer there does
// not flag the PR again.
func kvPRStalemateSeen(prID int64) string { return fmt.Sprintf("pr.%d.stalemate_seen", prID) }

// eventStalemate is the event of a round that flagged threads, which names
// them by URL in its data ("threads").
const eventStalemate = "pr.stalemate"

// Stalemate is the threads where magnum stopped arguing (KVPRStalemate).
// Since is when the flag went up: the round that raised it, which later
// rounds that flag more threads keep. A flag that a build before it wrote
// gets, at the daemon's start or at its next round, the time its events
// prove (stalemateSince).
type Stalemate struct {
	Threads []StalemateThread `json:"threads"`
	Since   time.Time         `json:"since,omitzero"`
}

// StalemateThread is one of them.
type StalemateThread struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	LastReply int64  `json:"last_reply"`
}

// ParseStalemate reads a KVPRStalemate value; ok is false for "" or a value
// it cannot read or that names no thread.
func ParseStalemate(s string) (Stalemate, bool) {
	var st Stalemate
	if s == "" || json.Unmarshal([]byte(s), &st) != nil || len(st.Threads) == 0 {
		return Stalemate{}, false
	}
	return st, true
}

// noteStalemates records, after a round that read the threads
// (RoundResult.ThreadsRead), the stopped threads the operator has not seen
// (kvPRStalemateSeen) as the PR's stalemate, but for those whose last answer
// is a fix (pipeline.StopThread.Fixed), with an event when it grows;
// none left clears it. A round that read none but carries the decision of
// the judge an earlier round gave them to (RoundResult.StopsOpen: a
// continued turn, an adopted review) settles that round's flag
// (settleStalemates).
func (e *Engine) noteStalemates(ctx context.Context, repo store.Repo, pr store.PR, res pipeline.RoundResult) {
	if !res.ThreadsRead {
		if res.StopsOpenGiven {
			e.settleStalemates(ctx, pr.ID, res.StopsOpen)
		}
		return
	}
	seen := map[string]int64{}
	if v, ok := e.getKV(ctx, kvPRStalemateSeen(pr.ID)); ok {
		_ = json.Unmarshal([]byte(v), &seen)
	}
	var cur Stalemate
	for _, s := range res.Stops {
		if !s.Fixed && seen[s.ID] != s.LastReply {
			cur.Threads = append(cur.Threads, StalemateThread{ID: s.ID, URL: s.URL, LastReply: s.LastReply})
		}
	}
	prevRaw, _ := e.getKV(ctx, KVPRStalemate(pr.ID))
	prev, flagged := ParseStalemate(prevRaw)
	if len(cur.Threads) == 0 {
		e.delKV(ctx, KVPRStalemate(pr.ID))
		return
	}
	switch cur.Since = prev.Since; {
	case !flagged:
		cur.Since = e.now()
	case cur.Since.IsZero(): // a build before Since wrote it
		cur.Since = e.stalemateSince(ctx, prSubject(repo, pr.Number), prev)
	}
	b, err := json.Marshal(cur)
	if err != nil || string(b) == prevRaw {
		return
	}
	e.setKV(ctx, KVPRStalemate(pr.ID), string(b))
	var added []string
	for _, t := range cur.Threads {
		if !slices.ContainsFunc(prev.Threads, func(p StalemateThread) bool { return p.ID == t.ID && p.LastReply == t.LastReply }) {
			added = append(added, t.URL)
		}
	}
	if len(added) > 0 {
		e.event(ctx, "warn", prSubject(repo, pr.Number), eventStalemate,
			fmt.Sprintf("magnum stopped arguing in %s after two rebuttals and an answer; the operator decides", stalemateWord(len(cur.Threads))),
			map[string]any{"threads": added})
	}
}

// settleStalemates keeps, of the PR's flag, only the threads whose finding
// the judge keeps open (open): the round that flagged them did so before
// its judge decided them (a usage limit paused it, GitHub could not verify
// its review). It adds nothing and marks nothing seen, so a later round
// whose judge holds the same answer open flags it again.
func (e *Engine) settleStalemates(ctx context.Context, prID int64, open []string) {
	v, ok := e.getKV(ctx, KVPRStalemate(prID))
	st, parsed := ParseStalemate(v)
	if !ok || !parsed {
		return
	}
	n := len(st.Threads)
	st.Threads = slices.DeleteFunc(st.Threads, func(t StalemateThread) bool { return !slices.Contains(open, t.ID) })
	switch {
	case len(st.Threads) == n:
	case len(st.Threads) == 0:
		e.delKV(ctx, KVPRStalemate(prID))
	default:
		if b, err := json.Marshal(st); err == nil {
			e.setKV(ctx, KVPRStalemate(prID), string(b))
		}
	}
}

// seeStalemates marks the PR's flagged threads seen by the operator (they
// acted on the PR) and clears the flag.
func (e *Engine) seeStalemates(ctx context.Context, prID int64) {
	v, ok := e.getKV(ctx, KVPRStalemate(prID))
	st, parsed := ParseStalemate(v)
	if !ok || !parsed {
		return
	}
	seen := map[string]int64{}
	if v, ok := e.getKV(ctx, kvPRStalemateSeen(prID)); ok {
		_ = json.Unmarshal([]byte(v), &seen)
	}
	for _, t := range st.Threads {
		seen[t.ID] = t.LastReply
	}
	if b, err := json.Marshal(seen); err == nil {
		e.setKV(ctx, kvPRStalemateSeen(prID), string(b))
	}
	e.delKV(ctx, KVPRStalemate(prID))
}

// dropFixedStalemates takes the threads whose flagged answer is a fix out of
// flag st of the PR (key), as the PR's newest threads file says it
// (pipeline.FixedThreads): an earlier build flagged those too, and a PR that
// gets no more rounds would keep them. It returns what is left, no threads
// when the flag went.
func (e *Engine) dropFixedStalemates(ctx context.Context, prID int64, key string, st Stalemate) Stalemate {
	runs, err := e.st.RunsByPR(ctx, prID)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read a stalemate's runs", "pr", prID)
		return st
	}
	for _, r := range slices.Backward(runs) {
		if r.ReportPath == nil {
			continue
		}
		fixed, ok := pipeline.FixedThreads(filepath.Join(filepath.Dir(*r.ReportPath), pipeline.ThreadsFile))
		if !ok {
			continue // a round that read no threads
		}
		n := len(st.Threads)
		st.Threads = slices.DeleteFunc(st.Threads, func(t StalemateThread) bool {
			last, ok := fixed[t.ID]
			return ok && last == t.LastReply
		})
		if len(st.Threads) == 0 {
			e.delKV(ctx, key)
		} else if b, err := json.Marshal(st); err == nil && len(st.Threads) < n {
			e.setKV(ctx, key, string(b))
		}
		break
	}
	return st
}

// dateStalemates drops, at the daemon's start, the flagged threads that
// ended in a fix (dropFixedStalemates), and gives each flag a build before
// Stalemate.Since wrote the time it provably stood (stalemateSince), so
// both screens count the wait from there and never from the PR row's last
// write.
func (e *Engine) dateStalemates(ctx context.Context) {
	vals, err := e.st.KVValues(ctx, "pr.*.stalemate")
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the stalemates")
		return
	}
	for _, key := range slices.Sorted(maps.Keys(vals)) {
		var id int64
		if _, err := fmt.Sscanf(key, "pr.%d.stalemate", &id); err != nil || KVPRStalemate(id) != key {
			continue
		}
		st, ok := ParseStalemate(vals[key])
		if !ok {
			continue
		}
		if st = e.dropFixedStalemates(ctx, id, key, st); len(st.Threads) == 0 || !st.Since.IsZero() {
			continue
		}
		pr, err := e.st.PRByID(ctx, id)
		if err != nil {
			continue
		}
		repo, err := e.st.RepoByID(ctx, pr.RepoID)
		if err != nil {
			continue
		}
		st.Since = e.stalemateSince(ctx, prSubject(repo, pr.Number), st)
		if b, err := json.Marshal(st); err == nil {
			e.setKV(ctx, key, string(b))
		}
	}
}

// stalemateSince is since when flag st of the PR whose audit subject is
// subject provably stood, for a flag written without its time. A round
// that adds a thread, or a newer answer in it, names its URL in an event
// (eventStalemate), so each thread holds its answer since the newest event
// that names it, and the flag stood since the oldest of those. A thread no
// event names joined before every kept one (a prune took its event); when
// none is named, the time is now, and the flag keeps it.
func (e *Engine) stalemateSince(ctx context.Context, subject string, st Stalemate) time.Time {
	evs, err := e.st.EventsBySubject(ctx, subject, 0)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read a stalemate's events", "subject", subject)
		return e.now()
	}
	joined := map[string]time.Time{}
	for _, ev := range evs { // oldest first: a thread's newer event wins
		var d struct {
			Threads []string `json:"threads"`
		}
		if ev.Kind != eventStalemate || json.Unmarshal(ev.Data, &d) != nil {
			continue
		}
		for _, u := range d.Threads {
			joined[u] = ev.At
		}
	}
	var since time.Time
	for _, t := range st.Threads {
		if at, ok := joined[t.URL]; ok && (since.IsZero() || at.Before(since)) {
			since = at
		}
	}
	if since.IsZero() {
		return e.now()
	}
	return since
}
