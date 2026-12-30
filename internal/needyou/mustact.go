package needyou

import (
	"cmp"
	"strings"
	"time"
)

// What only you can end (an Item with a Cause): a pause of the review
// daemon that waits for a step of yours (KindPause) and a PR in
// needs_attention. The list shows these first (Sort), and `magnum nudge
// run` sends them to the phone too, in the words of this file: fixed words
// by cause, never a PR's text nor a screen's.

// KindPause is an Item's kind for a pause of the review daemon only you can
// end: an agent kind that needs a login or its hooks trusted, a watch
// paused since a review went out under the wrong login, one setup failure
// that stops several slots of a pool. Its key is "pause:<kind>",
// "pause:watch:<owner>" or "pause:setup:<repo>:<cause>".
const KindPause = "pause"

// The causes of a pause (Item.Cause), as the review daemon records why it
// paused; a PR's cause is its attention's kind (attention.Kinds).
const (
	CauseLogin = "login_required"
	CauseHooks = "hooks_review"
	CauseLeak  = "identity_leak"
	// CauseSetup is one setup failure that several slots of a pool share.
	CauseSetup = "shared_setup"
	// CausePhone is the phone channel itself: an alert's tries all failed.
	CausePhone = "phone_failed"
)

// What a must-act alert to the phone is about (AlertOf), as its record
// names it (store.PhoneTry).
const (
	AlertLogin          = "login"
	AlertHooks          = "hooks"
	AlertLeak           = "leak"
	AlertSetup          = "shared_setup"
	AlertAttention      = "attention"
	AlertReviewStopped  = "review_stopped"
	AlertFactoryStopped = "factory_stopped"
	AlertReviewQuiet    = "review_not_ticking"
	AlertFactoryQuiet   = "factory_not_ticking"
	AlertTest           = "test"
)

// AlertOf is what the alert of an item only you can end is about.
func AlertOf(it Item) string {
	if it.Kind != KindPause {
		return AlertAttention
	}
	return map[string]string{CauseLogin: AlertLogin, CauseHooks: AlertHooks, CauseLeak: AlertLeak, CauseSetup: AlertSetup}[it.Cause]
}

// CauseFix is the attention kind of a fixer's calls, which the factory's
// own item of the PR says already.
const CauseFix = "fix"

const (
	pauseKey      = "pause:"
	pauseWatchKey = pauseKey + "watch:"
	pauseSetupKey = pauseKey + "setup:"
)

// attentionWords are what a PR in needs_attention needs you for, by the
// attention's kind (attention.Kinds).
var attentionWords = map[string]string{
	"failed":          "its review kept failing",
	"overloaded":      "the agents' service stayed overloaded",
	"blocked":         "its judge is blocked",
	"needs_attention": "its judge posted no review",
	"identity_error":  "the identity check of its review failed",
	CauseLeak:         "a review went out under the wrong login",
	CauseFix:          "its fixer waits for you",
	"shell_hold":      "a command keeps its slot busy",
	"review_held":     "a review is held for your word",
	"agent_busy":      "an agent of its last round is stuck",
}

// AttentionWords are the fixed words of an attention's kind; ok is false
// for a kind it does not know, whose words are general.
func AttentionWords(cause string) (words string, ok bool) {
	words, ok = attentionWords[cause]
	return cmp.Or(words, "its review stopped"), ok
}

// AttentionWait is the short wait of a PR in needs_attention for cause:
// "needs you: its judge is blocked".
func AttentionWait(cause string) string {
	words, _ := AttentionWords(cause)
	return "needs you: " + words
}

// MustAct reports whether only you can end the wait: it has a Cause.
func (it Item) MustAct() bool { return it.Cause != "" }

// Pause is the pause of agent kind name for cause (CauseLogin, CauseHooks)
// since since (zero when unknown), said at now.
func Pause(name, cause string, since, now time.Time) Item {
	return pauseItem(PauseKey(name), cause, PauseWords(name, cause, since, now), since)
}

// PauseWatch is the pause of the watch of owner, set when a review went
// out under the wrong login.
func PauseWatch(owner string, since, now time.Time) Item {
	return pauseItem(PauseWatchKey(owner), CauseLeak, "check that review, then `magnum resume --watch "+owner+"`: "+
		attentionWords[CauseLeak]+atClock(since, now), since)
}

// SharedSetup is the setup failure that several slots of repo's pool share
// since since: id tells its cause from another one of the pool, size is "3 slots (…) and 2 PRs", cause its cause line.
func SharedSetup(repo, id, size, cause string, since, now time.Time) Item {
	it := pauseItem(PauseSetupKey(repo, id), CauseSetup, "fix one cause for "+repo+", its tools, config or base branch: "+size+
		" fail their setup since "+Clock(since, now)+": "+cause+"; Magnum tries one slot at a time and goes on by itself once one passes", since)
	it.Words = SetupWords(repo) // what is said aloud and sent holds no command's output
	return it
}

// SetupWords are the fixed words of a shared setup failure, without its
// cause, which is a command's output.
func SetupWords(repo string) string {
	return "one setup failure stops several slots of " + repo + ": `magnum status` names the cause"
}

// PauseSetupKey is the key of the shared setup failure id of repo's pool:
// another cause has another key, so what was said of one says nothing of it.
func PauseSetupKey(repo, id string) string { return pauseSetupKey + strings.ToLower(repo) + ":" + id }

// SetupPool is the pool a shared setup failure's key names, "" for any
// other key.
func SetupPool(key string) string {
	rest, ok := strings.CutPrefix(key, pauseSetupKey)
	if !ok {
		return ""
	}
	repo, _, _ := strings.Cut(rest, ":")
	return repo
}

// PhonePause is the phone channel that fails since since: what only you can
// end no longer reaches the phone. result is its last try's. A program that
// does not start is one to check; for the rest the phone's own app is
// paired again.
func PhonePause(result string, since, now time.Time) Item {
	fix := "pair the phone with the server again"
	if result == "program_missing" {
		fix = "check [herdr] urgent_push"
	}
	why := map[string]string{"refused": "its server took none of the last tries", "timed_out": "its last tries got no answer",
		"program_missing": "its program does not start"}[result]
	if why == "" {
		why = "its last tries failed"
	}
	return pauseItem(pauseKey+"phone", CausePhone, "Magnum cannot send alerts to your phone since "+Clock(since, now)+": "+why+
		"; "+fix+", then send a test with `magnum nudge test`", since)
}

func pauseItem(key, cause, line string, since time.Time) Item {
	return Item{Key: key, Kind: KindPause, Line: line, Wait: line, Words: line, Since: since, Cause: cause}
}

// DaemonKey is the key of an alert about a daemon that stopped or stands
// still: "daemon:review".
func DaemonKey(daemon string) string { return "daemon:" + daemon }

// PauseWatchKey is the key of the pause of the watch of owner.
func PauseWatchKey(owner string) string { return pauseWatchKey + strings.ToLower(owner) }

// PauseKey is the key of agent kind name's pause.
func PauseKey(name string) string { return pauseKey + name }

// PauseName is the agent kind a pause's key names; "" for a watch's pause, a
// shared setup failure and any other key.
func PauseName(key string) string {
	name, ok := strings.CutPrefix(key, pauseKey)
	if !ok || strings.HasPrefix(key, pauseWatchKey) || strings.HasPrefix(key, pauseSetupKey) {
		return ""
	}
	return name
}

// PauseWords are what you do about a pause of agent kind name, and since
// when it stands: "log in to claude: its login expired at 20:29".
func PauseWords(name, cause string, since, now time.Time) string {
	switch cause {
	case CauseLogin:
		return "log in to " + name + ": its login expired" + atClock(since, now)
	case CauseHooks:
		if since.IsZero() {
			return "trust the hooks of " + name + ": its new sessions wait"
		}
		return "trust the hooks of " + name + ": its new sessions wait since " + Clock(since, now)
	}
	return "look at " + name + ": its agents are paused" + atClock(since, now)
}

// atClock is " at <clock>", "" for no time.
func atClock(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	return " at " + Clock(t, now)
}

// Clock is t in local time as a line says it at now: "20:29" today, "Dec 10
// 20:29" on another day.
func Clock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

// rank is the item's part of the list (Sort): a pause only you can end,
// then a PR in needs_attention, then everything else.
func (it Item) rank() int {
	switch {
	case it.Cause == "":
		return 2
	case it.Kind == KindPause:
		return 0
	}
	return 1
}

// NeedsAttention starts the short wait the factory screen's home gives
// your own PR in needs_attention, which says less than the kind's words.
const NeedsAttention = "needs attention"

// withAttention is it, the list's item of a PR, once hidden, another item
// of that PR which it hides, says the PR is in needs_attention: it takes
// the cause, and says it in its line and short wait. Home's general words
// of the same attention (NeedsAttention) give way to it there; any other
// item says it before its waits, with its key among them when it lists several, but for a
// fixer's calls (CauseFix), which its own words say.
func withAttention(it, hidden Item) Item {
	it.Cause = hidden.Cause
	name, wait := it.Parts()
	general := wait == "" || strings.HasPrefix(wait, NeedsAttention)
	switch {
	case hidden.Cause == CauseFix && !general:
		return it
	case general:
		it.Wait = hidden.Wait
	case len(it.Waits) > 0:
		it.Waits = append([]string{hidden.Wait + " (" + hidden.Lane() + ")"}, it.Waits...)
		it.Keys = append([]string{hidden.Key}, it.Keys...)
		it.Wait = strings.Join(it.Waits, ", ")
	default:
		it.Wait = hidden.Wait + ", " + wait
	}
	it.Line = name + " " + it.Wait
	return it
}
