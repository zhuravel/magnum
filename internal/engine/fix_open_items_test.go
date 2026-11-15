package engine

// The tests of the look's items moved to internal/fixwork with their code
// (open_items_test.go there; DECISIONS "The factory's open verdict"); the
// fixtures here stay for the engine's tests that still use them.

import (
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// itemsAt is the base time of the item tests: magnum's review of the head
// posted an hour after it.
var itemsAt = time.Date(2026, 11, 7, 9, 0, 0, 0, time.UTC)

// readFor is the read the look makes of PR #2 (its author zhuravel, magnum
// posting as talkable[bot]) from what GitHub lists, with the quiet markers
// and the logins whose resolution of another reviewer's thread does not
// count (resolvers).
func readFor(threads []github.Thread, reviews []github.Review, comments []github.PRComment, markers, resolvers []string) externalRead {
	return externalReadOf(externalInput{Threads: threads, Reviews: reviews, Comments: comments, CommentsComplete: true,
		Author: "zhuravel", Own: []string{"talkable[bot]"}, Markers: markers, Resolvers: resolvers}, fixHead)
}

// itemKeys are the keys of items, sorted.
func itemKeys(items []openItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Key)
	}
	slices.Sort(out)
	return out
}

// cleanSum is magnum's review of the head that found nothing (run r1,
// review 101), posted at itemsAt.
func cleanSum() *store.ReviewSummary {
	return &store.ReviewSummary{RunID: "r1", ReviewID: 101, SHA: fixHead, URL: prPage + "#pullrequestreview-101", At: itemsAt, Verdict: store.VerdictClean}
}

// magnumThreadWith makes a thread magnum (talkable[bot]) started in review 101,
// its replies by authors with the given bodies.
func magnumThreadWith(id int64, at time.Time, replies ...[2]string) github.Thread {
	authors := []string{"talkable"}
	for _, r := range replies {
		authors = append(authors, r[0])
	}
	th := extThread(id, "app/m.rb", 9, at, "**[P2] Missing nil check**", authors...)
	th.Comments[0].ReviewID = 101
	for i, r := range replies {
		th.Comments[i+1].Body = r[1]
	}
	return th
}
