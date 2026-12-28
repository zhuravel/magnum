package fixwork

// The fixer's calls that wait beside a loop. An own PR whose attention is
// the fixer's decision calls alone (attention.FixDecisionCalls), each in
// another reviewer's thread and not decided yet, holds no start on other
// work that the whole read shows open (DecideOpen's rule 2): the loop the
// look starts works on that work, and the calls wait beside it. Their
// threads are neither the loop's work nor what needs you (withoutCalls),
// and every cycle's external file marks them waiting by their first
// comment (CallKeys), so its fixer leaves them alone; the engine carries
// the calls in the loop's row to its end, where a call still open is the
// PR's attention again.

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/textx"
)

// CallsBeside are the calls of msg, a PR's attention of kind fix, that
// wait beside a loop the look starts on other work: ok when msg asks for
// the fixer's decision calls alone (attention.FixDecisionCalls: none of a
// loop's own words before them, nothing under them), each in another
// reviewer's thread, and the calls are those of them you have not decided
// (decided, by the id of the thread's first comment: the loop builds a
// decided one). A call in magnum's own thread holds the start: magnum's
// review that stands keeps that finding open, and its fixer would be
// handed it again.
func CallsBeside(msg string, decided func(int64) bool) ([]attention.FixCall, bool) {
	calls, ok := attention.FixDecisionCalls(msg)
	if !ok {
		return nil, false
	}
	var open []attention.FixCall
	for _, c := range calls {
		id, err := strconv.ParseInt(c.Thread, 10, 64)
		if err != nil || strings.HasPrefix(c.Action, "decide magnum's ") {
			return nil, false
		}
		if !decided(id) {
			open = append(open, c)
		}
	}
	return open, true
}

// callKeyPrefix starts a CallKey.
const callKeyPrefix = "call:"

// CallKeys are the keys, among a loop's FixState.Waits, of the threads of
// calls (by the id of each one's first comment, "call:4322458360"): every
// cycle's external file marks such a thread waiting whatever its latest
// comment is (a reviewer's new reply does not make the call the fixer's),
// unless it holds your decision, which is the fixer's to build.
func CallKeys(calls []attention.FixCall) []string {
	keys := make([]string, 0, len(calls))
	for _, c := range calls {
		keys = append(keys, callKeyPrefix+c.Thread)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// CallRoots are the threads, by the id of each one's first comment, that
// the CallKeys among keys name; nil for none.
func CallRoots(keys []string) map[int64]bool {
	var out map[int64]bool
	for _, k := range keys {
		id, err := strconv.ParseInt(strings.TrimPrefix(k, callKeyPrefix), 10, 64)
		if !strings.HasPrefix(k, callKeyPrefix) || err != nil {
			continue
		}
		if out == nil {
			out = map[int64]bool{}
		}
		out[id] = true
	}
	return out
}

// besideLoop reports whether st is a loop the look started beside calls:
// its Waits mark each call's thread (CallKeys).
func besideLoop(st *FixState, calls []attention.FixCall) bool {
	if st == nil {
		return false
	}
	roots := CallRoots(st.Waits)
	return !slices.ContainsFunc(calls, func(c attention.FixCall) bool {
		id, err := strconv.ParseInt(c.Thread, 10, 64)
		return err != nil || !roots[id]
	})
}

// besideRaise reports whether st is a loop the look started beside its own
// raise of keys: its Waits mark each of them, or its call, but those that
// are its work (work: a thread whose twin you decided since).
func besideRaise(st *FixState, keys []string, work []Item) bool {
	if st == nil || len(keys) == 0 {
		return false
	}
	roots := CallRoots(st.Waits)
	return !slices.ContainsFunc(keys, func(k string) bool {
		root, ok := threadRootOf(k)
		if slices.ContainsFunc(work, func(it Item) bool { return it.Key == k }) {
			return false
		}
		return !slices.Contains(st.Waits, k) && (!ok || !roots[root])
	})
}

// threadRootOf is the first comment of the thread k, an item's key, names
// ("thread:<root>@<latest>", or a skipped finding's "rthread:<root>"); ok
// is false for any other key.
func threadRootOf(k string) (int64, bool) {
	if root, ok := SkippedRoot(k); ok {
		return root, true
	}
	rest, ok := strings.CutPrefix(k, "thread:")
	root, _, at := strings.Cut(rest, "@")
	id, err := strconv.ParseInt(root, 10, 64)
	return id, ok && at && err == nil
}

// WithoutAsked is items without those in the threads of the calls why, the
// attention of a fix loop held for you, asks: you are asked about them in
// the fixer's own words, so a raise of the item says less.
func WithoutAsked(items []Item, why string) []Item {
	return withoutCalls(items, attention.Explain(attention.KindFix, why, "").NeedsYou)
}

// AskedKeys reports whether each of keys, items the look raised, is in the
// thread of a call why asks (WithoutAsked).
func AskedKeys(keys []string, why string) bool {
	calls := attention.Explain(attention.KindFix, why, "").NeedsYou
	return len(keys) > 0 && !slices.ContainsFunc(keys, func(k string) bool { return !askedIn(k, calls) })
}

// askedIn reports whether k, an item's key, is in the thread of one of calls.
func askedIn(k string, calls []attention.FixCall) bool {
	root, ok := threadRootOf(k)
	return ok && slices.ContainsFunc(calls, func(c attention.FixCall) bool { return c.Thread == strconv.FormatInt(root, 10) })
}

// withoutCalls is items without those in the threads of calls, by the id
// of the thread's first comment, whoever started them: they wait for you
// beside the loop.
func withoutCalls(items []Item, calls []attention.FixCall) []Item {
	if len(calls) == 0 {
		return items
	}
	return slices.DeleteFunc(slices.Clone(items), func(it Item) bool { return askedIn(it.Key, calls) })
}

// callsWaitWords name the calls that wait for you beside a loop, by link:
// "1 call waits for you: <link>", "2 calls wait for you: <link>, <link>".
func callsWaitWords(calls []attention.FixCall) string {
	links := make([]string, 0, len(calls))
	for _, c := range calls {
		links = append(links, c.URL)
	}
	return textx.Count(len(calls), "call waits", "calls wait") + " for you: " + strings.Join(links, ", ")
}

// callEntryRe reads a decision call in another reviewer's thread
// (attention.DeclinedCall, AuthorsCall, in today's words): its priority
// ("finding" for none), its place and its kind.
var callEntryRe = regexp.MustCompile(`^decide another reviewer's (P[0-3]|finding) on ([A-Za-z0-9._/@+-]+:\d{1,9}): ` +
	`(the fixer declined it|the review leaves the choice to you); `)

// CallEntry is a "## Needs you" entry that makes c, a decision call in
// another reviewer's thread, again, as the fix skill writes one (no word of
// the fixer's in it): "4322458360 lib/sandbox.rb:185: not fixed.", with
// its priority before the place when it has one, and " The author's call."
// after it for a choice the review leaves to you. A loop that starts beside
// the call carries it so (FixState.Carried) to its end. ok is false for
// any other call, and for one in the older words.
func CallEntry(c attention.FixCall) (string, bool) {
	m := callEntryRe.FindStringSubmatch(c.Action)
	if m == nil || c.Thread == "" {
		return "", false
	}
	entry := c.Thread + " "
	if m[1] != "finding" {
		entry += m[1] + " "
	}
	entry += fmt.Sprintf("%s: not fixed.", m[2])
	if m[3] == "the review leaves the choice to you" {
		entry += " The author's call."
	}
	return entry, true
}
