package github

import (
	"regexp"
	"slices"
	"strings"
)

// PushNoteMarker ends every push note: the factory's reply, as the watch's
// fixer App, in another reviewer's thread whose lines a commit pushed after
// their last word changes (internal/factory/push_notes.go). It stands here
// and not beside magnum's other markers (internal/postreview, which imports
// this package), since this package's readers leave the notes out: a push
// note answers nothing, so AllReviewThreads gives a thread's notes apart
// from its comments (Thread.PushNotes) and Details counts none as activity.
const PushNoteMarker = "<!-- magnum:push-note -->"

// pushNoteRe is a whole push note (PushNote). A comment is one only when it
// holds these words and nothing else, so a note someone wrote more into, or
// quotes, is a comment as any other.
var pushNoteRe = regexp.MustCompile(`^[0-9a-f]{7}(?:(?:, [0-9a-f]{7})* and [0-9a-f]{7})?, pushed after this comment, changes? these lines\.\s+` +
	regexp.QuoteMeta(PushNoteMarker) + `$`)

// PushNote is the push note that names the commits shas (at least one,
// oldest first), with its marker: fixed words, no text of the pull request.
func PushNote(shas []string) string {
	short := make([]string, len(shas))
	for i, s := range shas {
		short[i] = s[:min(7, len(s))]
	}
	names, verb := strings.Join(short, ""), "changes"
	if n := len(short); n > 1 {
		names, verb = strings.Join(short[:n-1], ", ")+" and "+short[n-1], "change"
	}
	return names + ", pushed after this comment, " + verb + " these lines.\n\n" + PushNoteMarker
}

// IsPushNote reports whether body is a push note, whole (PushNote).
func IsPushNote(body string) bool { return pushNoteRe.MatchString(strings.TrimSpace(body)) }

// pushNote reports whether c is a push note: its body, by a GitHub App.
// This package does not know the fixer App's login; another App's comment
// of these words alone says nothing a reader could miss.
func (c ThreadComment) pushNote() bool {
	return IsBot(c.AuthorType, c.AuthorLogin) && IsPushNote(c.Body)
}

// WithoutPushNotes is t as AllReviewThreads gives it: its push notes under
// PushNotes, and out of Comments, Tail and CommentCount. A thread's first
// comment is never one.
func (t Thread) WithoutPushNotes() Thread {
	split := func(cs []ThreadComment, first int) []ThreadComment {
		if !slices.ContainsFunc(cs[min(first, len(cs)):], ThreadComment.pushNote) {
			return cs
		}
		var kept []ThreadComment
		for i, c := range cs {
			if i >= first && c.pushNote() {
				t.PushNotes = append(slices.Clip(t.PushNotes), c)
				t.CommentCount = max(t.CommentCount-1, 0)
				continue
			}
			kept = append(kept, c)
		}
		return kept
	}
	t.Comments, t.Tail = split(t.Comments, 1), split(t.Tail, 0)
	return t
}
