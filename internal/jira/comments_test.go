package jira

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/execx"
)

// commentBase is the time of the comments the helpers make: comment at
// hours h is made h hours after it.
var commentBase = time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)

// jiraTimeOf is t as Jira writes a time, at +0200.
func jiraTimeOf(t time.Time) string {
	return t.In(time.FixedZone("", 2*3600)).Format("2006-01-02T15:04:05.000-0700")
}

// jiraComment is comment id as Jira's v2 answers give it: by author (an
// account and an email the ticket never keeps), made hours after
// commentBase, never edited, its body text.
func jiraComment(id int, author string, hours int, body string) map[string]any {
	at := jiraTimeOf(commentBase.Add(time.Duration(hours) * time.Hour))
	return map[string]any{"id": strconv.Itoa(10000 + id), "body": body, "created": at, "updated": at,
		"author": map[string]any{"accountId": "557058:0000-" + strconv.Itoa(id), "displayName": author, "emailAddress": "erin@example.com"}}
}

// commentsPage is a page of the issue's total comments, as the issue's
// answer (its comment field) and the comment endpoint give one.
func commentsPage(total int, comments ...map[string]any) string {
	if comments == nil {
		comments = []map[string]any{}
	}
	b, err := json.Marshal(map[string]any{"comments": comments, "maxResults": len(comments), "total": total, "startAt": 0})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// issueWithComments is issueJSON whose comment field holds comments of the
// issue's total.
func issueWithComments(total int, comments ...map[string]any) string {
	return strings.Replace(issueJSON, issueComment, `"comment": `+commentsPage(total, comments...)+`,`, 1)
}

// ticketPath is the URL of an issue's ticket read, commentsPath that of n
// of its comments from start on, newest first.
func ticketPath(key string) string { return "/rest/api/2/issue/" + key + "?expand=names&fields=*all" }

func commentsPath(key string, start, n int) string {
	return fmt.Sprintf("/rest/api/2/issue/%s/comment?maxResults=%d&orderBy=-created&startAt=%d", key, n, start)
}

// The ticket keeps each comment's author (the display name alone, on one
// line), its time (in UTC), the time of an edit after it, and its text
// (trimmed, line breaks as \n, cut at MaxField bytes on a character),
// oldest first: never a comment restricted to a group or a role, one
// without a time, an empty one or one whose body is not text. ticket.md
// gives them a Comments section after the fields: its first line says
// what they are, then one entry a comment, `- <time> <author>: <text>`,
// the further lines of its text indented under it, a cut one followed by
// a line saying how much was kept.
func TestTheTicketKeepsEachCommentsAuthorTimeAndTextOldestFirst(t *testing.T) {
	newer := jiraComment(1, "Erin\nExample\u0007", 24, "Second, the newer one.\r\nWith a second line.\n\n  and an indented third")
	approved := jiraComment(2, "Dana Product", 3, "  Approved: the two proposed fields.  ")
	approved["updated"] = jiraTimeOf(commentBase.Add(50 * time.Hour))
	restricted := jiraComment(3, "Dana Product", 4, "Internal: the margin is 4%")
	restricted["visibility"] = map[string]any{"type": "role", "value": "Developers"}
	noTime := jiraComment(4, "Dana Product", 5, "No time at all")
	noTime["created"] = "yesterday"
	long := jiraComment(5, "Dana Product", 0, strings.Repeat("ü", 6000)) // 12,000 bytes
	empty := jiraComment(6, "Dana Product", 6, "   ")
	doc := jiraComment(7, "Dana Product", 7, "")
	doc["body"] = map[string]any{"type": "doc", "content": []any{}}
	c, _ := answering(t, "200", issueWithComments(7, newer, approved, restricted, noTime, long, empty, doc))
	tk, err := c.Ticket(t.Context(), "PS-123")
	if err != nil {
		t.Fatal(err)
	}
	if len(tk.Comments) != 3 || tk.CommentsLeft != 0 {
		t.Fatalf("comments = %+v, %d left; want the long, the approved and the newer one", tk.Comments, tk.CommentsLeft)
	}
	first, second, third := tk.Comments[0], tk.Comments[1], tk.Comments[2]
	if first.Author != "Dana Product" || !first.Created.Equal(commentBase) || len(first.Text) != MaxField || first.Bytes != 12000 ||
		!utf8.ValidString(first.Text) || !first.Edited.IsZero() {
		t.Errorf("the oldest comment = %s at %s (edited %s), %d of %d bytes", first.Author, first.Created, first.Edited, len(first.Text), first.Bytes)
	}
	if second.Text != "Approved: the two proposed fields." || second.Bytes != len(second.Text) || !second.Created.Equal(commentBase.Add(3*time.Hour)) ||
		!second.Edited.Equal(commentBase.Add(50*time.Hour)) || second.Created.Location() != time.UTC {
		t.Errorf("the edited comment = %+v", second)
	}
	if third.Author != "Erin Example" || third.Text != "Second, the newer one.\nWith a second line.\n\n  and an indented third" {
		t.Errorf("the newest comment = %+v", third)
	}
	md := string(tk.Markdown())
	for _, want := range []string{
		"\n## Comments\n\n" + commentsLead + "\n\n- 2026-11-05T09:00:00Z Dana Product: üü",
		"ü\n  (cut: the first 8000 of 12000 bytes)\n- 2026-11-05T12:00:00Z Dana Product: Approved: the two proposed fields.\n" +
			"- 2026-11-06T09:00:00Z Erin Example: Second, the newer one.\n  With a second line.\n\n    and an indented third\n",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("ticket.md lacks %q:\n%s", want, md)
		}
	}
	if !strings.HasSuffix(md, "and an indented third\n") || strings.Index(md, "## Comments") < strings.Index(md, "## Acceptance Criteria") {
		t.Errorf("the comments are not the file's last section:\n%s", md)
	}
	for _, gone := range []string{"Internal", "margin", "No time at all", "erin@example.com", "557058", "\u0007", "\r"} {
		if strings.Contains(md, gone) {
			t.Errorf("ticket.md carries %q:\n%s", gone, md)
		}
	}
}

// When the issue's answer holds only some of its comments (total above
// them), the ticket reads the newest from the comment endpoint, newest
// first, page after page while a page gives fewer than asked, until it has
// MaxComments of them, the issue's every comment or maxCommentPages pages;
// the older ones are counted as left out, and the file says so. A page
// that fails fails the read, as the issue's own would; an answer that
// holds every comment reads no page.
func TestTheTicketPagesTheNewestCommentsUpToTheCap(t *testing.T) {
	const total = 120
	var all []map[string]any
	for i := 1; i <= total; i++ {
		all = append(all, jiraComment(i, "Erin Example", i, fmt.Sprintf("Comment %d", i)))
	}
	newest := func(start, n int) string { // the endpoint's page: n comments from start on, newest first
		var p []map[string]any
		for i := total - start; i > total-start-n && i >= 1; i-- {
			p = append(p, all[i-1])
		}
		return commentsPage(total, p...) + "\n200"
	}
	site := &recorded{answers: map[string]string{
		ticketPath("PS-123"):           issueWithComments(total, all[0], all[1]) + "\n200",
		commentsPath("PS-123", 0, 50):  newest(0, 30), // fewer than asked
		commentsPath("PS-123", 30, 20): newest(30, 20),
	}}
	c, _ := withRule(t, execx.Rule{Prefix: []string{"curl"}, Fn: site.curl})
	tk, err := c.Ticket(t.Context(), "PS-123")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{ticketPath("PS-123"), commentsPath("PS-123", 0, 50), commentsPath("PS-123", 30, 20)}; !slices.Equal(site.urls(), want) {
		t.Errorf("asked %q, want %q", site.urls(), want)
	}
	if n := len(tk.Comments); n != MaxComments || tk.Comments[0].Text != "Comment 71" || tk.Comments[n-1].Text != "Comment 120" || tk.CommentsLeft != 70 {
		t.Fatalf("comments: %d (%+v ... %+v), %d left; want comments 71 to 120 and 70 left", n, tk.Comments[0], tk.Comments[n-1], tk.CommentsLeft)
	}
	if md := string(tk.Markdown()); !strings.Contains(md, "\n## Comments\n\n"+commentsLead+"\n\n(70 older comments are not in this file.)\n\n- ") {
		t.Errorf("ticket.md does not say what it leaves out:\n%s", md)
	}

	// A page of one comment each time: the pages stop at their bound.
	more := map[string]string{ticketPath("PS-123"): issueWithComments(total, all[0]) + "\n200"}
	for p := range maxCommentPages + 1 {
		more[commentsPath("PS-123", p, MaxComments-p)] = newest(p, 1)
	}
	site = &recorded{answers: more}
	c, _ = withRule(t, execx.Rule{Prefix: []string{"curl"}, Fn: site.curl})
	if tk, err = c.Ticket(t.Context(), "PS-123"); err != nil {
		t.Fatal(err)
	}
	if n := len(site.urls()); n != 1+maxCommentPages || len(tk.Comments) != maxCommentPages || tk.CommentsLeft != total-maxCommentPages {
		t.Errorf("one comment a page: %d requests, %d comments, %d left; want %d pages", n, len(tk.Comments), tk.CommentsLeft, maxCommentPages)
	}

	for name, page := range map[string]struct{ answer, class string }{
		"500":       {`{"errorMessages":["Payouts"]}` + "\n500", ClassStatus},
		"malformed": {`{"values":[]}` + "\n200", ClassMalformed},
	} {
		site = &recorded{answers: map[string]string{
			ticketPath("PS-123"):          issueWithComments(total, all[0]) + "\n200",
			commentsPath("PS-123", 0, 50): page.answer,
		}}
		c, _ = withRule(t, execx.Rule{Prefix: []string{"curl"}, Fn: site.curl})
		_, err := c.Ticket(t.Context(), "PS-123")
		var je *Error
		if !errors.As(err, &je) || je.Class != page.class || strings.Contains(err.Error(), "Payouts") {
			t.Errorf("%s: err = %v, want class %s", name, err, page.class)
		}
	}

	site = &recorded{answers: map[string]string{ticketPath("PS-123"): issueJSON + "\n200"}}
	c, _ = withRule(t, execx.Rule{Prefix: []string{"curl"}, Fn: site.curl})
	if tk, err = c.Ticket(t.Context(), "PS-123"); err != nil || len(tk.Comments) != 1 || len(site.urls()) != 1 {
		t.Errorf("a whole answer: %d comments, %d requests, %v; want its comment and no page", len(tk.Comments), len(site.urls()), err)
	}
	// A whole answer of more than the cap keeps its newest.
	site = &recorded{answers: map[string]string{ticketPath("PS-123"): issueWithComments(60, all[:60]...) + "\n200"}}
	c, _ = withRule(t, execx.Rule{Prefix: []string{"curl"}, Fn: site.curl})
	if tk, err = c.Ticket(t.Context(), "PS-123"); err != nil || len(tk.Comments) != MaxComments || tk.Comments[0].Text != "Comment 11" ||
		tk.CommentsLeft != 10 || len(site.urls()) != 1 {
		t.Errorf("a whole answer of 60: %d comments from %+v, %d left, %d requests, %v; want comments 11 to 60", len(tk.Comments), tk.Comments[0], tk.CommentsLeft,
			len(site.urls()), err)
	}
}

// ticket.md holds the newest comments whose texts fit in MaxCommentText
// bytes, and its line says how many older ones it leaves out (the read's
// and these); an issue with no comment gets no section.
func TestTicketMDHasACommentsSectionOnlyWithComments(t *testing.T) {
	for name, body := range map[string]string{
		"no field": strings.Replace(issueJSON, issueComment, "", 1),
		"none":     issueWithComments(0),
	} {
		c, _ := answering(t, "200", body)
		tk, err := c.Ticket(t.Context(), "PS-123")
		if err != nil {
			t.Fatal(err)
		}
		if md := string(tk.Markdown()); len(tk.Comments) != 0 || strings.Contains(md, "Comments") {
			t.Errorf("%s: an issue without comments has a section:\n%s", name, md)
		}
	}

	tk := Ticket{Key: "PS-1"}
	for i := range 4 {
		text := fmt.Sprintf("c%d ", i) + strings.Repeat("a", 6997) // 7,000 bytes: two fit, a third would not
		tk.Comments = append(tk.Comments, Comment{Author: "Dana Product", Created: commentBase.Add(time.Duration(i) * time.Hour), Text: text, Bytes: len(text)})
	}
	md := string(tk.Markdown())
	if !strings.Contains(md, "\n(2 older comments are not in this file.)\n") || strings.Contains(md, "c0 ") || strings.Contains(md, "c1 ") ||
		!strings.Contains(md, ": c2 ") || !strings.Contains(md, ": c3 ") {
		t.Errorf("the budget keeps the two newest:\n%s", md)
	}
	tk.CommentsLeft = 3
	if md := string(tk.Markdown()); !strings.Contains(md, "\n(5 older comments are not in this file.)\n") {
		t.Errorf("the read's left-out ones are counted too:\n%s", md)
	}
	one := Ticket{Key: "PS-1", Comments: tk.Comments[3:], CommentsLeft: 1}
	if md := string(one.Markdown()); !strings.Contains(md, "\n(1 older comment is not in this file.)\n") {
		t.Errorf("one left out:\n%s", md)
	}
}

// A replay's ticket keeps only the comments written by its head's time:
// made at or before it and not edited after it, the older ones the read
// left out still counted; with no time, none at all and no section. The
// ticket it came from is left as it was.
func TestAReplaysTicketKeepsOnlyTheCommentsWrittenByItsHead(t *testing.T) {
	at := func(h int) time.Time { return commentBase.Add(time.Duration(h) * time.Hour) }
	tk := Ticket{Key: "PS-1", CommentsLeft: 4, Comments: []Comment{
		{Author: "Dana Product", Created: at(0), Text: "before", Bytes: 6},
		{Author: "Dana Product", Created: at(1), Edited: at(4), Text: "edited after", Bytes: 12},
		{Author: "Dana Product", Created: at(2), Edited: at(3), Text: "edited before", Bytes: 13},
		{Author: "Dana Product", Created: at(3), Text: "at the head", Bytes: 11},
		{Author: "Dana Product", Created: at(5), Text: "after", Bytes: 5},
	}}
	got := tk.CommentsAsOf(at(3))
	var texts []string
	for _, cm := range got.Comments {
		texts = append(texts, cm.Text)
	}
	if want := []string{"before", "edited before", "at the head"}; !slices.Equal(texts, want) || got.CommentsLeft != 4 {
		t.Errorf("as of the head: %q, %d left; want %q and 4", texts, got.CommentsLeft, want)
	}
	if len(tk.Comments) != 5 || tk.Comments[4].Text != "after" {
		t.Errorf("the ticket it came from changed: %+v", tk.Comments)
	}
	none := tk.CommentsAsOf(time.Time{})
	if len(none.Comments) != 0 || none.CommentsLeft != 0 || strings.Contains(string(none.Markdown()), "Comments") {
		t.Errorf("with no head time: %+v", none)
	}
}
