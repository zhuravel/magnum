package fixwork

// The items autofix = "open"'s look looks at on an own PR, moved from the
// engine's fix_open_items.go with the factory's look, their first reader
// there (DECISIONS "The factory's open verdict"): what is open on it, each
// under a key that the look's ledger remembers (Ledger). They come from
// the read the fix job makes of the other reviewers (ExternalOf, no call
// of its own: LookReadOf adds the look's part of the same lists), from
// magnum's last review of the head and from a conflict with the PR's base:
//
//   - thread:<root id>@<latest id>: another reviewer's unresolved thread
//     with no answer, or one of theirs with no answer that a fixer login
//     resolved (a person's item never closes on the fixer's word alone; an
//     answer closes it, as it closes an unresolved one). No loop can be
//     handed a resolved one, so it needs you, never work;
//   - remark:<id>, or remark:<id>@<edit> once edited: another reviewer's
//     review body or conversation comment with no answer since its last
//     edit, unless it is quiet ([pipeline] quiet_logins and quiet_markers in
//     its body as it is now; threads never go quiet);
//   - mthread:<root id>@<latest id>: magnum's unresolved thread whose latest
//     comment is magnum's rebuttal (or an unmarked reply of magnum's, which
//     postreview reads as one) made after its latest review: it waits for
//     the author's answer. A finding with no reply, an ack and an answer
//     never make one: magnum resolves none of its threads, and its review
//     summary says which findings are open;
//   - rthread:<root id>: after a loop that was handed magnum's review, a
//     finding of that review the fixer neither resolved nor answered (rule
//     A1: an optional finding counts as open until a fix or a fix-marked
//     reply), unless a fixer left it the operator as an optional call;
//   - review:<run id>: magnum's review of the head, when it leaves the fixer
//     work (ReviewWork, the operator's open optional calls left out, its
//     `Description: ✗` line counted);
//   - conflict:<head sha12>: the head conflicts with its base. The key names
//     the head, not the base's tip, which moves several times a day.
//
// A key carries the thread's latest comment where it has one, so a new
// reply makes a new key and opens the item again, and a remark's last
// edit, so an edit in place does too (RemarkKey). Another reviewer's item
// also names its reviewer, says when a review body that requests changes
// got its latest word, and whether its reviewer approved the PR after its
// latest word, which accepts it (AcceptedBy): the ledger's sort reads them
// (SortOpen). Items carry kinds, links, counts, logins and times only,
// never PR text.

import (
	"cmp"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// QuietRules are [pipeline] quiet_logins and quiet_markers: a review body
// or conversation comment by one of the logins, or whose whole body holds
// one of the markers, asks nothing. Threads never go quiet.
type QuietRules struct {
	Logins, Markers []string
}

// Login reports whether author (Account form) is a quiet login.
func (q QuietRules) Login(author string) bool {
	return slices.ContainsFunc(q.Logins, func(l string) bool { return github.SameAccount(l, author) })
}

// QuietMarked reports whether body holds one of markers.
func QuietMarked(markers []string, body string) bool {
	return slices.ContainsFunc(markers, func(m string) bool { return m != "" && strings.Contains(body, m) })
}

// ResolvedThread is another reviewer's thread that a fixer login resolved:
// still open (a person's item never closes on the fixer's word alone),
// unless its reviewer (By, Account form) approved the PR since (Accepted,
// AcceptedBy).
type ResolvedThread struct {
	RootID       int64  `json:"root_id"`
	LatestID     int64  `json:"latest_id"`
	URL          string `json:"url,omitempty"`
	Bot          bool   `json:"bot,omitempty"`
	FixerReplies int    `json:"fixer_replies,omitempty"`
	By           string `json:"by,omitempty"`
	Accepted     bool   `json:"accepted,omitempty"`
}

// ResolvedByFixerOf are the resolved threads of in that another reviewer
// started (a bot, or an owner, member or collaborator: what ExternalOf
// counts), that one of in.Resolvers resolved (Thread.ResolvedBy): the
// fixer's logins, whose resolution of another reviewer's thread does not
// close it, and that nobody answered. A person's thread that GitHub names
// no resolver of is the fixer's under an App fixer (AppFixer: a review
// thread's resolvedBy is a User, so an App's resolution reads null); a
// bot's is the bot's own, which resolves its threads once the code
// changed. The answer is ExternalOf's: the latest of the reviewers'
// comments is the author's, or a fix-marked reply or a magnum comment of
// one of magnum's logins; the key's latest comment is that one too, so a
// thread that is resolved and unresolved again keeps its key.
func ResolvedByFixerOf(in ExternalInput) []ResolvedThread {
	inList := func(list []string, login, typ string) bool {
		a := github.Account(login, typ)
		return slices.ContainsFunc(list, func(o string) bool { return github.SameAccount(o, a) })
	}
	byAuthor := func(login, typ string) bool { return github.SameAccount(github.Account(login, typ), in.Author) }
	reviewer := func(c github.ThreadComment) bool {
		return github.IsBot(c.AuthorType, c.AuthorLogin) || TrustedReplier(c.AuthorAssociation) || byAuthor(c.AuthorLogin, c.AuthorType) ||
			inList(in.Own, c.AuthorLogin, c.AuthorType)
	}
	var out []ResolvedThread
	decisions := ReviewerDecisions(in.Reviews)
	for _, t := range in.Threads {
		all := t.AllComments()
		if !t.Resolved || len(all) == 0 {
			continue
		}
		root := all[0]
		bot := github.IsBot(root.AuthorType, root.AuthorLogin)
		switch {
		case inList(in.Own, root.AuthorLogin, root.AuthorType) || byAuthor(root.AuthorLogin, root.AuthorType) || !(bot || TrustedReplier(root.AuthorAssociation)):
			continue // magnum's or the author's own thread, or an outsider's
		case t.ResolvedBy == "" && (bot || !in.AppFixer):
			continue // resolved by no one GitHub names: the bot itself, or an account gone
		case t.ResolvedBy != "" && !inList(in.Resolvers, t.ResolvedBy, ""):
			continue // its reviewer, the author or another person resolved it
		}
		cs := slices.DeleteFunc(slices.Clone(all), func(c github.ThreadComment) bool { return !reviewer(c) })
		latest := cs[len(cs)-1]
		if len(cs) > 1 && (byAuthor(latest.AuthorLogin, latest.AuthorType) ||
			postreview.IsOwnAnswer(latest.Body) && inList(in.Own, latest.AuthorLogin, latest.AuthorType)) {
			continue // answered, as ExternalOf answers an unresolved one
		}
		rt := ResolvedThread{RootID: root.ID, LatestID: latest.ID, URL: root.URL, Bot: bot, By: cmp.Or(github.Account(root.AuthorLogin, root.AuthorType), "ghost")}
		rt.Accepted = AcceptedBy(decisions, rt.By, latest.CreatedAt, cs)
		for _, c := range cs[1:] {
			if postreview.IsFixReply(c.Body) {
				rt.FixerReplies++
			}
		}
		out = append(out, rt)
	}
	return out
}

// QuietOf are the ids of the review bodies and conversation comments in in
// whose whole body (not the file's excerpt) one of in.Markers stands.
func QuietOf(in ExternalInput) map[int64]bool {
	if len(in.Markers) == 0 {
		return nil
	}
	out := map[int64]bool{}
	for _, r := range in.Reviews {
		if QuietMarked(in.Markers, r.Body) {
			out[r.DatabaseID] = true
		}
	}
	for _, c := range in.Comments {
		if QuietMarked(in.Markers, c.Body) {
			out[c.ID] = true
		}
	}
	return out
}

// LookRead is a read of the PR as the look keeps it from GitHub's lists
// (LookReadOf): the external file's content (Items, ExternalOf) with the
// count of the items an outsider wrote (Outside), and the look's part of
// the same lists, with no call of its own: magnum's unresolved threads
// (Mine, MagnumThreadsOf), the review bodies and comments whose whole body
// holds a quiet marker (Quiet, by id: QuietOf) and the other reviewers'
// threads a fixer login resolved (Resolved: ResolvedByFixerOf).
type LookRead struct {
	Items    ExternalItems
	Outside  int
	Mine     []MagnumThread
	Quiet    map[int64]bool
	Resolved []ResolvedThread
}

// LookReadOf is the look's read of in (LookRead).
func LookReadOf(in ExternalInput) LookRead {
	x, outside := ExternalOf(in)
	return LookRead{Items: x, Outside: outside, Mine: MagnumThreadsOf(in.Threads, in.Own, in.Author), Quiet: QuietOf(in),
		Resolved: ResolvedByFixerOf(in)}
}

// ItemsInput is what OpenItemsOf makes the items of: the look's whole read
// of GitHub, magnum's last review that stands at the head (nil: none),
// whether a finished loop was handed that review (Handed), the conflict of
// the head with its base (zero: none), the quiet rules, the threads of the
// operator's open optional calls (Optional, MagnumItemsOf) and whether the
// review's body has a `Description: ✗` line (Described, ReviewDescribes).
type ItemsInput struct {
	Read      LookRead
	Sum       *store.ReviewSummary
	Handed    bool
	Conflict  Conflict
	Head      string
	Quiet     QuietRules
	Optional  map[int64]bool
	Described bool
}

// OpenItemsOf lists what is open on the PR (the keys of this file's
// comment), in a stable order: the other reviewers' threads, their review
// bodies and comments, magnum's threads that wait for an answer, the
// findings a loop skipped, magnum's review and the conflict.
func OpenItemsOf(in ItemsInput) []Item {
	return append(OthersItemsOf(in.Read, in.Quiet), MagnumItemsOf(in.Read.Mine, in.Sum, in.Handed, in.Conflict, in.Head, in.Optional, in.Described)...)
}

// OthersItemsOf are the other reviewers' items of read: their unanswered
// threads, their unanswered review bodies and comments that are not quiet,
// and their threads a fixer login resolved. They do not depend on magnum's
// review, so the look keeps them with its read (LedgerRead.Others).
func OthersItemsOf(read LookRead, quiet QuietRules) []Item {
	var out []Item
	classOf := func(author string) string {
		if github.IsBot("", author) {
			return ClassBot
		}
		return ClassPerson
	}
	for _, t := range read.Items.Twinned().Threads {
		if t.Answered || len(t.Comments) == 0 {
			continue
		}
		it := Item{Key: ThreadKey(t.CommentID, t.Comments[len(t.Comments)-1].ID), Class: classOf(t.Comments[0].Author), Kind: ItemThread, URL: t.URL,
			Decision: t.Decision, TwinAt: t.TwinAt, By: t.Comments[0].Author, Accepted: t.Accepted}
		for _, c := range t.Comments {
			if c.Fix {
				it.FixerReplies++
			}
		}
		out = append(out, it)
	}
	for _, r := range read.Items.Conversation {
		if r.Answered || quiet.Login(r.Author) || read.Quiet[r.ID] {
			continue
		}
		out = append(out, Item{Key: RemarkKey(r), Class: classOf(r.Author), Kind: r.Kind, URL: r.URL, By: r.Author, ChangesAt: r.ChangesAt(),
			Accepted: r.Accepted})
	}
	for _, rt := range read.Resolved {
		class := ClassPerson
		if rt.Bot {
			class = ClassBot
		}
		out = append(out, Item{Key: ThreadKey(rt.RootID, rt.LatestID), Class: class, Kind: ItemThread, URL: rt.URL, FixerReplies: rt.FixerReplies,
			Resolved: true, By: rt.By, Accepted: rt.Accepted})
	}
	return out
}
