package fixwork

import (
	"path/filepath"
	"slices"
	"strconv"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/postreview"
)

// ThreadsNowOf is magnum's threads on a PR as GitHub lists them now
// (threads), by the id of each one's first comment: whether each is
// resolved, and the class its answer carries (AnswerOf). Their replies are
// magnum's own by the rule a round's threads file marks them with
// (pipeline.OwnHistory): reviewer, the login of the PR's identity (bot: an
// App's, or a login of a bot), and the PR's former logins (former). The
// engine's threadsNow read GitHub so before the move; the factory's settle
// and loop end read it the same way, as the watch's poll identity.
func ThreadsNowOf(threads []github.Thread, reviewer string, bot bool, former []string) map[int64]ThreadNow {
	out := make(map[int64]ThreadNow, len(threads))
	for _, t := range threads {
		all := t.AllComments()
		if len(all) == 0 {
			continue
		}
		replies := make([]agents.ThreadReply, 0, len(all)-1)
		for _, c := range all[1:] {
			r := agents.ThreadReply{Own: pipeline.OwnHistory(c.AuthorLogin, c.AuthorType, reviewer, bot, former)}
			if r.Own {
				_, r.Kind, _ = postreview.ParseReplyMarker(c.Body)
			} else {
				r.Class = pipeline.ClassifyReply(c.Body)
			}
			replies = append(replies, r)
		}
		out[all[0].ID] = ThreadNow{Resolved: t.Resolved, Answer: AnswerOf(replies)}
	}
	return out
}

// FreshNow is entries, a fix report's "## Needs you" at report, as
// magnum's own threads show them now (FreshEntries' rule, with the files
// beside report placing each entry's thread: ReadThreadOwners): from the
// threads file of dir, a re-review's written after the report
// (ThreadsFileNow, from "threads file"), else from read, GitHub's threads
// as ThreadsNowOf makes them (from "github"; nil, or a read that fails,
// reads nothing). Nothing to look at, or nothing read, keeps entries and
// known, the threads found answered before; a look that changes nothing
// keeps entries with no answered threads. resolved counts what went.
func FreshNow(entries []string, known map[string]bool, report, dir string, read func() (map[int64]ThreadNow, bool)) (kept []string,
	answered map[string]bool, resolved int, from string) {
	owners := ReadThreadOwners(filepath.Dir(report))
	mine := func(entry string) (NeedsYouEntry, int64, bool) {
		n, ok := ReadNeedsYouEntry(entry)
		if !ok || !n.Asks() {
			return n, 0, false
		}
		id, err := strconv.ParseInt(n.ID, 10, 64)
		magnums, _ := owners.Owner(n)
		return n, id, err == nil && magnums
	}
	if !slices.ContainsFunc(entries, func(entry string) bool { _, _, ok := mine(entry); return ok }) {
		return entries, known, 0, ""
	}
	threads, ok := ThreadsFileNow(dir, report)
	from = "threads file"
	if !ok && read != nil {
		threads, ok = read()
		from = "github"
	}
	if !ok {
		return entries, known, 0, ""
	}
	kept, answered, resolved = FreshEntries(entries, mine, threads, EntryAnswered)
	if resolved == 0 && len(answered) == 0 {
		return entries, nil, 0, from
	}
	return kept, answered, resolved, from
}
