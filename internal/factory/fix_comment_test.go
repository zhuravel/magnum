package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// The ports of the engine's fix_comment_test, fix_description_test and the
// App fixer's replies of fix_app_test: how the factory's fix lane reads the
// fixer App's chat comments (`magnum comment`, the comment marker) and its
// replies, and what it tells the fixer of your PR.

// chatComment is the fixer App's comment id in a review thread, posted at at
// with text and the comment marker.
func chatComment(id int64, at time.Time, text string) github.ThreadComment {
	return github.ThreadComment{ID: id, AuthorLogin: "fixer-app", AuthorType: "Bot", AuthorAssociation: "NONE",
		Body: text + "\n\n" + postreview.CommentMarker, URL: shopPage + "#discussion_r" + itoa(id), CreatedAt: at}
}

// chatRemark is the fixer App's conversation comment id, posted at at with
// text and the comment marker.
func chatRemark(id int64, at time.Time, text string) github.PRComment {
	return github.PRComment{ID: id, URL: shopPage + "#issuecomment-" + itoa(id), Body: text + "\n\n" + postreview.CommentMarker, CreatedAt: at,
		AuthorLogin: "fixer-app", AuthorType: "Bot", AuthorAssociation: "NONE"}
}

// remarkOf is rev-ann's conversation comment id at at.
func remarkOf(id int64, at time.Time, text string) github.PRComment {
	return github.PRComment{ID: id, URL: shopPage + "#issuecomment-" + itoa(id), Body: text, CreatedAt: at, AuthorLogin: "rev-ann",
		AuthorType: "User", AuthorAssociation: "MEMBER"}
}

// fileOf starts the fixer's turn on the shop PR with the PR's threads,
// reviews and conversation as given, and returns the external file its
// start wrote.
func (r *settleRig) fileOf(threads []github.Thread, reviews []github.Review, comments []github.PRComment) fixwork.ExternalItems {
	r.t.Helper()
	r.threads.mu.Lock()
	r.threads.threads[7], r.threads.reviews[7], r.threads.comments[7] = threads, reviews, comments
	r.threads.mu.Unlock()
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	return r.externalOf(w.ID)
}

// The App's chat comment as the latest word in another reviewer's thread
// answers it, as the fixer's reply does: the fixer's file says answered,
// so the fixer does not answer that reviewer a second time. The reviewer's
// reply after it makes the thread theirs again. The marker means nothing in
// a comment of anyone but magnum's logins (the fixer App is one of them
// only while it is the watch's fixer). The look's half (no item) is T4d's.
func TestAChatCommentOfTheAppAnswersAnotherReviewersThread(t *testing.T) {
	at := t0.Add(-3 * time.Hour)
	root := thread(100, "app/a.rb", 1, at, []string{"rev-ann"}, "Rename this?")
	chat := chatComment(101, at.Add(time.Minute), "Renamed in abc1234.")
	for _, tc := range []struct {
		name     string
		comments []github.ThreadComment
		gh       bool
		answered bool
	}{
		{name: "the App's comment", comments: []github.ThreadComment{root.Comments[0], chat}, answered: true},
		{name: "the reviewer's reply after it", comments: []github.ThreadComment{root.Comments[0], chat, {ID: 102, AuthorLogin: "rev-ann",
			AuthorType: "User", AuthorAssociation: "MEMBER", Body: "Still not the name we use.", CreatedAt: at.Add(2 * time.Minute)}}},
		{name: "the marker in the reviewer's own comment", comments: []github.ThreadComment{root.Comments[0], {ID: 103, AuthorLogin: "rev-ann",
			AuthorType: "User", AuthorAssociation: "MEMBER", Body: "Never mind.\n\n" + postreview.CommentMarker, CreatedAt: at.Add(time.Minute)}}},
		{name: "an App that is none of magnum's logins", comments: []github.ThreadComment{root.Comments[0], chat}, gh: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			if tc.gh {
				r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "zhuravel"
			}
			th := root
			th.Comments = tc.comments
			x := r.fileOf([]github.Thread{th}, nil, nil)
			if len(x.Threads) != 1 || x.Threads[0].Answered != tc.answered {
				t.Fatalf("threads %+v, want it answered %v", x.Threads, tc.answered)
			}
			r.wantLookAgrees(x) // fix_open_read.go: the look's items of the same read
			if c := x.Threads[0].Comments[1]; tc.answered && (!c.Comment || c.Fix) {
				t.Fatalf("the App's comment %+v, want it read as a comment of magnum's, not a fix", c)
			}
		})
	}
}

// A chat comment on the conversation answers the remark whose link is its
// first line that is not quoted, as the fixer's comment does; it answers no
// other remark, the marker in the reviewer's own comment answers nothing,
// and the App's comment is no remark itself.
func TestAChatCommentAnswersARemarkItLinks(t *testing.T) {
	at := t0.Add(-3 * time.Hour)
	remark := remarkOf(1, at, "Please split this.")
	for _, tc := range []struct {
		name     string
		answer   github.PRComment
		answered bool
	}{
		{"the App's comment that links it", chatRemark(2, at.Add(time.Minute), "> Please split this.\n"+remark.URL+"\n\nSplit in abc1234."), true},
		{"the App's comment on another", chatRemark(3, at.Add(time.Minute), "> Something else.\n"+shopPage+"#issuecomment-99\n\nDone."), false},
		{"the reviewer's own marked comment", remarkOf(4, at.Add(time.Minute), "> Please split this.\n"+remark.URL+"\n\nok\n\n"+
			postreview.CommentMarker), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			x := r.fileOf(nil, nil, []github.PRComment{remark, tc.answer})
			r.wantLookAgrees(x) // fix_open_read.go: the look's items of the same read
			i := slices.IndexFunc(x.Conversation, func(c fixwork.ExternalRemark) bool { return c.ID == 1 })
			if i < 0 || x.Conversation[i].Answered != tc.answered {
				t.Fatalf("conversation %+v, want remark 1 answered %v", x.Conversation, tc.answered)
			}
			if slices.ContainsFunc(x.Conversation, func(c fixwork.ExternalRemark) bool { return c.ID == tc.answer.ID && c.Author == "fixer-app[bot]" }) {
				t.Fatalf("conversation %+v: the App's comment is a remark", x.Conversation)
			}
		})
	}
}

// A chat comment is never your word: on the conversation it does not move
// your last word (the remarks before it stay listed), and it is no remark
// itself, so it is never new pushback for the fixer; the App's review body
// with the marker is none either, and your own word after it still moves
// your last word.
func TestAChatCommentIsNoAuthorsWordAndNoRemark(t *testing.T) {
	at := t0.Add(-3 * time.Hour)
	remark, chat := remarkOf(1, at, "Please split this."), chatRemark(2, at.Add(time.Minute), "Splitting it in the next push.")
	review := github.Review{DatabaseID: 9, State: "COMMENTED", Body: "Splitting it.\n\n" + postreview.CommentMarker, SubmittedAt: at.Add(2 * time.Minute),
		AuthorLogin: "fixer-app", AuthorType: "Bot", URL: shopPage + "#pullrequestreview-9"}
	yours := github.PRComment{ID: 5, URL: shopPage + "#issuecomment-5", Body: "I'll split it.", CreatedAt: at.Add(3 * time.Minute),
		AuthorLogin: "zhuravel", AuthorType: "User", AuthorAssociation: "OWNER"}
	for _, tc := range []struct {
		name     string
		reviews  []github.Review
		comments []github.PRComment
		want     []int64
	}{
		{name: "the App's comment", comments: []github.PRComment{remark, chat}, want: []int64{1}},
		{name: "with the App's review body", reviews: []github.Review{review}, comments: []github.PRComment{remark, chat}, want: []int64{1}},
		{name: "after your own word", reviews: []github.Review{review}, comments: []github.PRComment{remark, chat, yours}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			x := r.fileOf(nil, tc.reviews, tc.comments)
			r.wantLookAgrees(x) // fix_open_read.go: the look's items of the same read
			var got []int64
			for _, c := range x.Conversation {
				got = append(got, c.ID)
			}
			if !slices.Equal(got, tc.want) || len(x.Conversation) > 0 && x.Conversation[0].Answered {
				t.Fatalf("conversation %+v, want rev-ann's remarks %v, unanswered", x.Conversation, tc.want)
			}
		})
	}
}

// In one of magnum's own threads the App's chat comment is no rebuttal of
// magnum's and no answer to the finding, as the factory's logins read
// magnum's threads (fixwork.MagnumThreadsOf over magnumLogins, the App's
// among them, as the optional calls' look reads them); the judge's unmarked
// reply there still is a rebuttal. The look's items of it are T4d's.
func TestAChatCommentInMagnumsThreadIsNoRebuttal(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	fp, err := r.fixes.FixPR(r.ctx, shopPR)
	if err != nil {
		t.Fatal(err)
	}
	own := r.e.magnumLogins(w, fp)
	at := t0.Add(-3 * time.Hour)
	root := github.ThreadComment{ID: 200, AuthorLogin: "talkable", AuthorType: "Bot", Body: "**[P2] wrong total**", URL: shopPage + "#discussion_r200",
		CreatedAt: at, ReviewID: 101}
	th := github.Thread{ID: "PRRT_m", Path: "app/a.rb", Line: 1, Comments: []github.ThreadComment{root, chatComment(201, at.Add(time.Hour),
		"It is right: see the spec.")}}
	if mine := fixwork.MagnumThreadsOf([]github.Thread{th}, own, "zhuravel"); len(mine) != 1 || mine[0].Rebuttal || mine[0].Answered {
		t.Fatalf("magnum's threads %+v, want neither a rebuttal nor an answer", mine)
	}
	sum := &store.ReviewSummary{RunID: "r-review", ReviewID: 101, SHA: headA, At: at}
	lookItems := func() []fixwork.Item { // fix_open_read.go: the look's items of magnum's threads, as the look reads them
		t.Helper()
		r.threads.set(7, th)
		read := r.e.readExternal(r.ctx, w, fp, r.e.loopOf(w))
		if read.err != nil {
			t.Fatal(read.err)
		}
		return fixwork.MagnumItemsOf(read.look.Mine, sum, false, fixwork.Conflict{}, headA, nil, false)
	}
	if items := lookItems(); len(items) != 0 {
		t.Fatalf("the look's items %+v: the App's chat comment is no rebuttal that waits for you", items)
	}
	th.Comments[1] = github.ThreadComment{ID: 202, AuthorLogin: "talkable", AuthorType: "Bot", Body: "Still wrong.", CreatedAt: at.Add(time.Hour)}
	if mine := fixwork.MagnumThreadsOf([]github.Thread{th}, own, "zhuravel"); len(mine) != 1 || !mine[0].Rebuttal {
		t.Fatalf("the judge's reply: magnum's threads %+v, want a rebuttal", mine)
	}
	if items := lookItems(); len(items) != 1 || items[0].Kind != fixwork.ItemMagnum || items[0].Key != "mthread:200@202" {
		t.Fatalf("the judge's reply: the look's items %+v, want magnum's rebuttal that waits for you", items)
	}
}

// A chat comment is never your decision on the fixer's call: after the call
// it leaves the call open with no decision, and a decision of yours before
// it stands, in the next loop's file.
func TestAChatCommentIsNeverTheAuthorsDecision(t *testing.T) {
	for _, decided := range []bool{false, true} {
		t.Run(map[bool]string{false: "only the App's comment after the call", true: "your decision, then the App's comment"}[decided], func(t *testing.T) {
			r := newSettleRig(t)
			w := r.leftADecision()
			if decided {
				r.decide("Keep the cap.")
			}
			r.clock.Add(time.Minute)
			r.threads.mu.Lock()
			r.threads.threads[7][0].Comments = append(r.threads.threads[7][0].Comments, chatComment(4322459100, r.clock.Now(),
				"The author decides this one."))
			r.threads.mu.Unlock()
			r.nextLoop()
			x := r.externalOf(w.ID)
			if len(x.Threads) != 1 {
				t.Fatalf("threads %+v", x.Threads)
			}
			th := x.Threads[0]
			if !decided {
				if th.Decision {
					t.Fatalf("thread %+v: the App's comment read as your decision", th)
				}
				return
			}
			if !th.Decision || th.DecisionURL != shopPage+"#discussion_r4322458999" {
				t.Fatalf("thread %+v, want your decision before the App's comment", th)
			}
		})
	}
}

// The fixer App's fix-marked reply answers another reviewer's thread, as
// your reply or a gh fixer's does: the factory's logins whose marked
// replies answer an item (magnumLogins) carry the App's, and the external
// file lists it among fixer_logins. (Magnum's own logins of a reply round,
// which never take the App, are magnum's: its rounds stay there.)
func TestTheAppFixersRepliesAnswerExternalItems(t *testing.T) {
	r := newSettleRig(t)
	at := t0.Add(-3 * time.Hour)
	th := thread(100, "a.rb", 1, at, []string{"rev-ann"}, "Is this nil-safe?")
	th = fixerSays(th, 101, "Fixed in abc1234: the guard\n\n"+postreview.FixReplyMarker, at.Add(time.Minute))
	x := r.fileOf([]github.Thread{th}, nil, nil)
	if len(x.Threads) != 1 || !x.Threads[0].Answered || !slices.Contains(x.FixerLogins, "fixer-app[bot]") {
		t.Fatalf("the external file %+v, want the thread answered by the App and its login among fixer_logins", x)
	}
}

// Under a fixer App the fixer never posts as you, so your own replies
// during a turn are yours, not unmarked replies of the fixer's; the App's
// are the fixer's, from the turn's start on. Under a gh fixer your replies
// still count as maybe the fixer's (sinceTurn).
func TestUnderAnAppFixerTheAuthorsHandRepliesAreNotUnmarked(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	fp, err := r.fixes.FixPR(r.ctx, shopPR)
	if err != nil {
		t.Fatal(err)
	}
	turn := r.turnNow(w.ID)
	asFixer := r.e.sinceTurn(w, fp, turn)
	now := r.clock.Now()
	switch {
	case asFixer("zhuravel", "User", now):
		t.Fatal("under a fixer App your reply counts as the fixer's")
	case !asFixer("fixer-app", "Bot", now):
		t.Fatal("the fixer App's reply does not count as the fixer's")
	case asFixer("fixer-app", "Bot", turn.Started.Add(-time.Minute)):
		t.Fatal("a reply before the turn started counts as the fixer's")
	}
	r.cfg.Watches[len(r.cfg.Watches)-1].FixIdentity = "zhuravel"
	if !r.e.sinceTurn(w, fp, turn)("zhuravel", "User", now) {
		t.Fatal("under a gh fixer your reply no longer counts as maybe the fixer's")
	}
}

// The fixer App's reply in one of magnum's threads answers magnum as your
// own would, though GitHub gives an App no association with the
// repository: magnum's poll counts it as a reply and its reply round
// decides on it (magnum's: the engine's test of this name pins it), and the
// factory's own read of magnum's threads now (magnumThreadsNow, the
// settle's and the loop end's look) takes it as an answer, not magnum's
// word: a won't-fix reply of the App's answers the finding.
func TestAnAppFixersReplyInMagnumsThreadStartsAReplyRound(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	fp, err := r.fixes.FixPR(r.ctx, shopPR)
	if err != nil {
		t.Fatal(err)
	}
	th := magnumsThread(2101, "app/models/offer.rb", 42, t0.Add(-time.Hour), false)
	th = fixerSays(th, 2102, "Won't fix: the owner is never nil here.\n\n"+postreview.FixReplyMarker, t0)
	now, ok := r.e.magnumThreadsNow(w, fp, func() ([]github.Thread, error) { return []github.Thread{th}, nil })()
	if !ok || now[2101].Answer == "" {
		t.Fatalf("magnum's threads now %+v, want the App's reply read as an answer to magnum's finding", now)
	}
	if mine := fixwork.MagnumThreadsOf([]github.Thread{th}, r.e.magnumLogins(w, fp), "zhuravel"); len(mine) != 1 || mine[0].Rebuttal {
		t.Fatalf("magnum's threads %+v: the App's reply read as magnum's rebuttal", mine)
	}
}

// The retro tells the fixer's replies from yours by its marker and by the
// logins it takes as magnum's own, every declared identity's (the engine's
// retroOwnLogins, magnum's, which its test of this name pins). The
// factory's fixer posts only as a declared identity: an undeclared
// fix_identity starts no fixer, so every reply of its is one the retro
// tags as the fixer's.
func TestTheRetroTagsTheFixerAppsRepliesAsTheFixers(t *testing.T) {
	r := newSettleRig(t)
	watch := r.cfg.WatchFor("example/shop")
	if role, why := r.e.fixerRoleOf(watch, "example/shop"); why != "" || r.cfg.IdentityByName(role.Identity) == nil ||
		r.cfg.IdentityByName(role.Identity).Login != "fixer-app[bot]" {
		t.Fatalf("the fixer %+v (%s), want the declared fixer App", role, why)
	}
	watch.FixIdentity = "undeclared-app"
	if _, why := r.e.fixerRoleOf(watch, "example/shop"); !strings.Contains(why, "is not declared") {
		t.Fatalf("an undeclared fix identity: %q, want it refused", why)
	}
}

// The fix prompt lets the fixer edit the PR's description only when it says
// that the PR is your own (agents.FixPromptInput.OwnPR): every PR the
// factory fixes is (magnum hands over only your own), so its every turn
// says so.
func TestTheFixJobTellsTheFixerThatThePRIsTheOperatorsOwn(t *testing.T) {
	r := newSettleRig(t)
	r.fixerAtWork(r.fixes, shopPR)
	if turns := r.rt.fixerTurns(); len(turns) != 1 || !turns[0].Input.OwnPR {
		t.Fatalf("the fixer's turns %+v, want its prompt to say the PR is your own", turns)
	}
}

// A review whose body says that a claim of the PR description is untrue
// (its `Description: ✗` line) found something the fixer of an own PR
// fixes, whatever the review's findings: the factory's ask takes a fix of
// a review with no finding but that line, and refuses one with neither
// (fixwork.ReviewDescribes). No file, or a body without the line, is none.
// The look's half (reviewWork, its items and verdict) is T4d's.
func TestAReviewsDescriptionLineIsTheFixersWork(t *testing.T) {
	dir := t.TempDir()
	if fixwork.ReviewDescribes(dir) {
		t.Error("a missing review file has a description line")
	}
	for body, want := range map[string]bool{
		"No problems found.\n\nDescription: ✗ The Test Plan says 19 checks: the head runs 21": true,
		"No problems found.\n\n- Description: ✗ the Solution names the old class":             true,
		"No problems found.\n\nTicket: ✗ the ticket asks for a CSV export":                    false,
		"No problems found.": false,
	} {
		writeReviewBody(t, dir, body)
		if got := fixwork.ReviewDescribes(dir); got != want {
			t.Errorf("ReviewDescribes(%q) = %v, want %v", body, got, want)
		}
	}
	r := newSettleRig(t)
	r.fixes.handOver(shopPR)
	r.tick() // the import
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Review.Counts, pr.Review.Event = [4]int{}, "COMMENT" })
	if _, err := r.e.fixQueue(r.ctx, shopPR); err == nil || !strings.Contains(err.Error(), "nothing to fix: the review on aaaaaaa found nothing") {
		t.Fatalf("a fix of a review that found nothing: %v, want it refused", err)
	}
	writeReviewBody(t, r.layout.ReviewDir("example", "shop", 7, headA), "No problems found.\n\nDescription: ✗ the Solution names the old class")
	if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
		t.Fatalf("a fix of a review whose description line is untrue: %v, want it queued", err)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil || w.Phase != registry.PRWorkQueued {
		t.Fatalf("the fix is %s (%v), want it queued", w.Phase, err)
	}
}

// writeReviewBody writes the judge's review file (agents.PostReviewFile) in
// dir with body.
func writeReviewBody(t *testing.T, dir, body string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"event": "COMMENTED", "body": body, "comments": []any{}})
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, agents.PostReviewFile), b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// wantLookAgrees fails unless the look's items of the shop PR's other
// reviewers, as the fix lane reads its lists now (readExternal's look part,
// fixwork.OthersItemsOf), are the threads and remarks the fixer's file x
// leaves unanswered: the look and the fixer agree on what is open.
func (r *settleRig) wantLookAgrees(x fixwork.ExternalItems) {
	r.t.Helper()
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	fp, err := r.fixes.FixPR(r.ctx, shopPR)
	if err != nil {
		r.t.Fatal(err)
	}
	read := r.e.readExternal(r.ctx, w, fp, r.e.loopOf(w))
	if read.err != nil {
		r.t.Fatal(read.err)
	}
	var want, got []string
	for _, th := range x.Threads {
		if !th.Answered && len(th.Comments) > 0 {
			want = append(want, fixwork.ThreadKey(th.CommentID, th.Comments[len(th.Comments)-1].ID))
		}
	}
	for _, c := range x.Conversation {
		if !c.Answered {
			want = append(want, fixwork.RemarkKey(c))
		}
	}
	for _, it := range fixwork.OthersItemsOf(read.look, r.e.quietRules()) {
		got = append(got, it.Key)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		r.t.Fatalf("the look's items %v, the fixer's file leaves %v unanswered: they disagree", got, want)
	}
}

// Another reviewer's thread a fixer login resolved stays an item of the
// look's until it is answered; the App's chat comment as its latest word
// answers it, as the fixer's reply does (the port of the engine's test of
// this name, through the fix lane's read as the poll identity).
func TestAResolvedThreadTheAppAnsweredIsNoItem(t *testing.T) {
	at := t0.Add(-3 * time.Hour)
	root := github.ThreadComment{ID: 10, AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER", Body: "MINOR: rename",
		URL: shopPage + "#discussion_r10", CreatedAt: at}
	for name, tc := range map[string]struct {
		comments []github.ThreadComment
		want     []string
	}{
		"the App's chat comment": {[]github.ThreadComment{root, chatComment(11, at.Add(time.Minute), "Renamed in abc1234.")}, nil},
		"no word":                {[]github.ThreadComment{root}, []string{"thread:10@10"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSettleRig(t)
			r.fixes.handOver(shopPR)
			w, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number)
			if err != nil {
				t.Fatal(err)
			}
			r.threads.set(7, github.Thread{Resolved: true, ResolvedBy: "fixer-app[bot]", Comments: tc.comments})
			fp, err := r.fixes.FixPR(r.ctx, shopPR)
			if err != nil {
				t.Fatal(err)
			}
			read := r.e.readExternal(r.ctx, w, fp, r.e.loopOf(w))
			if read.err != nil {
				t.Fatal(read.err)
			}
			var got []string
			for _, it := range fixwork.OthersItemsOf(read.look, r.e.quietRules()) {
				got = append(got, it.Key)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("items = %v, want %v", got, tc.want)
			}
		})
	}
}
