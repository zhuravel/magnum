package fixwork

import (
	"slices"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
)

// The optional calls' look at magnum's own threads, moved from the engine
// with the factory's loop end, its first reader there (DECISIONS "The
// factory's fix loop reads the PR's threads": optionalLeft and
// openOptionalAt): which of magnum's threads are open, and which of the
// operator's optional calls still wait in them.

// MagnumThreadsOf are the unresolved threads of threads that one of own
// (magnum's logins, Account form) started; author is the PR's.
func MagnumThreadsOf(threads []github.Thread, own []string, author string) []MagnumThread {
	isOwn := func(login, typ string) bool {
		a := github.Account(login, typ)
		return slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, a) })
	}
	byAuthor := func(login, typ string) bool { return github.SameAccount(github.Account(login, typ), author) }
	var out []MagnumThread
	for _, t := range threads {
		all := t.AllComments()
		if t.Resolved || len(all) == 0 || !isOwn(all[0].AuthorLogin, all[0].AuthorType) {
			continue
		}
		root, latest := all[0], all[len(all)-1]
		mt := MagnumThread{RootID: root.ID, URL: root.URL, ReviewID: root.ReviewID, LatestID: latest.ID, LatestAt: latest.CreatedAt}
		if len(all) > 1 && isOwn(latest.AuthorLogin, latest.AuthorType) && !postreview.IsOwnAnswer(latest.Body) {
			_, kind, marked := postreview.ParseReplyMarker(latest.Body)
			mt.Rebuttal = !marked || kind == postreview.ReplyRebuttal
		}
		for _, c := range all[1:] {
			if byAuthor(c.AuthorLogin, c.AuthorType) || (postreview.IsFixReply(c.Body) && isOwn(c.AuthorLogin, c.AuthorType)) {
				mt.Answered, mt.AnsweredAt = true, later(mt.AnsweredAt, c.CreatedAt)
			}
		}
		out = append(out, mt)
	}
	return out
}

// OptionalWaits reports whether call c still waits in mt, its unresolved
// thread: nobody answered it since the call (MagnumThread.AnsweredSince),
// the rule DecisionIn reads a decision by. A question of the author's that
// magnum answered before the call takes nothing.
func OptionalWaits(c OptionalCall, mt MagnumThread) bool { return !mt.AnsweredSince(c.At) }

// OpenOptionalIn is how many of calls mine shows open and waiting
// (OptionalWaits), as the look counts them.
func OpenOptionalIn(calls []OptionalCall, mine []MagnumThread) int {
	n := 0
	for _, c := range calls {
		if i := slices.IndexFunc(mine, func(mt MagnumThread) bool { return mt.RootID == c.Thread }); i >= 0 && OptionalWaits(c, mine[i]) {
			n++
		}
	}
	return n
}
