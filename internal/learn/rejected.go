package learn

import (
	"cmp"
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
// duplicate links a comment it shows magnum caught (caughtAsDuplicate) and
// one made after its own review: magnum had found the point and a thread
// had it already, so the row is covered (ReasonCode
// store.MissReasonCovered). One of a later review of code magnum had seen
// links nothing, nor does one of a review of unknown time: the review
// before the comment missed the point. A candidate whose item names none,
// or that has no item, keeps what Build found near it by path and line.
func LinkRejected(cands []Candidate, items map[string]Item, rows []Rejected) []Candidate {
	cands = slices.Clone(cands)
	for i := range cands {
		c := &cands[i]
		id := items[c.ID].Rejected
		if id == "" {
			continue
		}
		j := slices.IndexFunc(rows, func(r Rejected) bool { return r.ID == id })
		if j < 0 {
			continue
		}
		at := rows[j].ReviewAt
		if rows[j].Reason == reasonDuplicate && !caughtAsDuplicate(rows[j].Reason, *c, at) && (at.IsZero() || c.CreatedAt.Before(at)) {
			continue
		}
		c.Raised, c.FindingRef, c.ReasonCode = store.MissRaisedRejected, rows[j].ID, rows[j].Reason
		if rows[j].Reason == reasonDuplicate && !c.CreatedAt.Before(at) {
			c.ReasonCode = store.MissReasonCovered
		}
	}
	return cands
}

// Settled is what the classifier's answer made of a pull request's
// candidates.
type Settled struct {
	// Kept are the candidates to store.
	Kept []Candidate
	// Gone are no miss and get no row, with why in OutsideReason; Why says
	// it of each in the same order, by ids alone: "r201: summary",
	// "r202: posted r-7/F1", "t101: duplicate r-7/F2".
	Gone []Candidate
	Why  []string
}

// Settle applies the classifier's answer to res's candidates, each linked
// to the rejected finding its item names (LinkRejected). Gone is a review
// summary that only repeats its own inline comments (ClassSummary: their
// rows, or magnum's catch, say it all) and a comment magnum caught: its item
// names a finding magnum had posted (Item.Posted), or one the judge rejected
// as a duplicate of it (caughtAsDuplicate, which Build asks by position). A
// caught one the factory's local round missed is kept, PostedCaught, as in
// Build. A candidate with no item is kept as Build left it.
func Settle(res Result, items map[string]Item) Settled {
	var out Settled
	for _, c := range LinkRejected(res.Candidates, items, res.Rejected) {
		it := items[c.ID]
		why := ""
		switch {
		case it.Class == ClassSummary:
			c.OutsideReason, why = store.MissOutsideSummary, ClassSummary
		case it.Posted != "":
			why = "posted " + it.Posted
		case slices.ContainsFunc(res.Rejected, func(r Rejected) bool {
			return it.Rejected != "" && r.ID == it.Rejected && caughtAsDuplicate(r.Reason, c, r.ReviewAt)
		}):
			why = reasonDuplicate + " " + it.Rejected
		}
		switch {
		case why == "":
			out.Kept = append(out.Kept, c)
		case c.OutsideReason == "" && c.Origin != "":
			c.PostedCaught = true
			out.Kept = append(out.Kept, c)
		default:
			c.OutsideReason = cmp.Or(c.OutsideReason, store.MissOutsideCaught)
			out.Gone, out.Why = append(out.Gone, c), append(out.Why, c.ID+": "+why)
		}
	}
	return out
}
