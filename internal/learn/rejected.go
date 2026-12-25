package learn

import (
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// RejectedMax bounds the rejected findings the classifier gets: the newest
// of the pull request's.
const RejectedMax = 40

// Rejected is a finding the judge raised and rejected, as the classifier
// gets it to name the one that reports a comment's problem by meaning
// (Item.Rejected): a test gap sits on the spec file while a person
// comments on the code under test, and the finding nearest the comment
// by line can be about something else. Every field is magnum's own text.
type Rejected struct {
	ID       string `json:"id"` // "<run id>/<finding id>", the miss's FindingRef
	Title    string `json:"title"`
	Path     string `json:"path,omitempty"`
	Reason   string `json:"reason"`             // the judge's reason code
	Priority string `json:"priority,omitempty"` // P0..P3 as the judge wrote it
	// ReviewAt is when the review whose judge rejected it was posted (zero
	// when unknown).
	ReviewAt time.Time `json:"-"`
}

// PostedMax bounds the posted findings a review summary is given: the
// newest of the pull request's.
const PostedMax = 40

// Posted is a finding magnum had posted by the time a review summary was
// written against, as the classifier gets it to say that the summary only
// repeats it (Item.Posted). Every field is magnum's own text.
type Posted struct {
	ID       string `json:"id"` // "<run id>/<finding id>"
	Title    string `json:"title"`
	Path     string `json:"path,omitempty"`
	Priority string `json:"priority,omitempty"`
}

// findingRef is how a miss names a finding: "<run id>/<finding id>".
func findingRef(f store.Finding) string { return f.RunID + "/" + f.FindingID }

// titled are the findings of fs of verdict, oldest first; a row recorded
// before findings had titles is left out, as there is nothing to match it
// by.
func titled(fs []store.Finding, verdict string) []store.Finding {
	fs = slices.DeleteFunc(slices.Clone(fs), func(f store.Finding) bool { return f.Verdict != verdict || f.Title == "" })
	slices.SortStableFunc(fs, func(a, b store.Finding) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return fs
}

// rejectedRows are the RejectedMax newest rejected findings of fs, oldest
// first, each with the time its run's review was posted (postedAt).
func rejectedRows(fs []store.Finding, postedAt map[string]time.Time) []Rejected {
	fs = titled(fs, store.FindingRejected)
	var out []Rejected
	for _, f := range fs[max(len(fs)-RejectedMax, 0):] {
		out = append(out, Rejected{ID: findingRef(f), Title: f.Title, Path: f.Path, Reason: f.ReasonCode, Priority: f.Severity,
			ReviewAt: postedAt[f.RunID]})
	}
	return out
}

// LinkRejected returns a copy of cands in which each candidate whose item
// names a rejected finding of rows (Item.Rejected) raised that finding:
// Raised rejected, FindingRef the finding's and ReasonCode its reason. A
// candidate whose item names none, or that has no item, keeps what Build
// found near it by path and line.
func LinkRejected(cands []Candidate, items map[string]Item, rows []Rejected) []Candidate {
	cands = slices.Clone(cands)
	for i := range cands {
		c := &cands[i]
		id := items[c.ID].Rejected
		if id == "" {
			continue
		}
		if j := slices.IndexFunc(rows, func(r Rejected) bool { return r.ID == id }); j >= 0 {
			c.Raised, c.FindingRef, c.ReasonCode = store.MissRaisedRejected, rows[j].ID, rows[j].Reason
		}
	}
	return cands
}

// Settle applies the classifier's answer to res's candidates: kept are the
// ones to store, each linked to the rejected finding its item names
// (LinkRejected), and gone the ones that are no miss and get no row, with
// why in OutsideReason. Gone is a review summary that only repeats its
// own inline comments (ClassSummary: their rows, or magnum's catch, say it
// all) and a comment magnum caught: its item names a finding magnum had
// posted (Item.Posted), or one the judge rejected as a duplicate in a review
// after the comment (rejectedAsDuplicate, which Build asks by position). A
// caught one the factory's local round missed is kept, PostedCaught, as in
// Build. A comment made after the review that rejected the duplicate keeps
// its row, which says that a thread covered it (store.Miss.Covered). With
// no items every candidate is kept as Build left it.
func Settle(res Result, items map[string]Item) (kept, gone []Candidate) {
	for _, c := range LinkRejected(res.Candidates, items, res.Rejected) {
		it := items[c.ID]
		caught := it.Posted != "" || slices.ContainsFunc(res.Rejected, func(r Rejected) bool {
			return it.Rejected != "" && r.ID == it.Rejected && rejectedAsDuplicate(r.Reason, c.CreatedAt, r.ReviewAt)
		})
		switch {
		case it.Class == ClassSummary:
			c.OutsideReason = store.MissOutsideSummary
			gone = append(gone, c)
		case caught && c.Origin == "":
			c.OutsideReason = store.MissOutsideCaught
			gone = append(gone, c)
		default:
			c.PostedCaught = c.PostedCaught || caught
			kept = append(kept, c)
		}
	}
	return kept, gone
}
