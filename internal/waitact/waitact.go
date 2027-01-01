// Package waitact says what a message in Slack shows of a wait on you and which choices get a button: a question of
// the factory (Of), a task that only needs to go on (GoOn), a PR that may be reviewed again (ReviewAgain), or an agent
// CLI whose account hit a usage limit (SwitchAccount). It is pure: no registry handle, no clock, no file.
//
// Only an ordinary question gets buttons (registry.QuestionOrdinary), and only its options whose effect is text
// (registry.OptionText). Anything else, a kind or an effect this build does not know too, is shown without one, and
// is answered in magnum. The factory daemon decides the same again for each click.
package waitact

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/clauth"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/textx"
)

// Act is what the buttons of a wait do, the reminders aside. It is kept in serve's journal.
type Act string

// The acts. ActAnswer answers a question, and is the zero value: the journal's rows from before the others are answers.
const (
	ActAnswer Act = ""
	ActGoOn   Act = "go_on" // lets a waiting task go on
	// ActReviewAgain asks for another review of a PR that needs your attention.
	ActReviewAgain Act = "review_again"
	// ActSwitchAccount lets a paused agent CLI go on with another account; the choice's Option names it.
	ActSwitchAccount Act = "switch_account"
)

// Reminder says when a wait is shown again.
type Reminder string

// The reminders. ReminderNone is every other choice's.
const (
	ReminderNone     Reminder = ""
	ReminderHour     Reminder = "1h"
	ReminderFour     Reminder = "4h"
	ReminderTomorrow Reminder = "tomorrow"
)

// tomorrowHour is when ReminderTomorrow is due, in the local time.
const tomorrowHour = 10

// Due is when the reminder, chosen at now, is due; ReminderTomorrow in now's own time zone. False: no reminder this
// build knows.
func (r Reminder) Due(now time.Time) (time.Time, bool) {
	switch r {
	case ReminderHour:
		return now.Add(time.Hour), true
	case ReminderFour:
		return now.Add(4 * time.Hour), true
	case ReminderTomorrow:
		return time.Date(now.Year(), now.Month(), now.Day()+1, tomorrowHour, 0, 0, 0, now.Location()), true
	case ReminderNone:
	}
	return time.Time{}, false
}

// Choice is one button. Option is the option's label as the registry holds it, which the answer names; Label is what
// the button shows of it.
type Choice struct {
	Group    buttonwire.Group
	Label    string
	Number   int // of the option, from 1 as Ask.Options lists them; 0 for a choice that is none of them
	Style    buttonwire.Style
	Option   string
	Reminder Reminder
}

// Ask is what waits on you, ready for a message. Its texts keep to buttonwire's limits.
type Ask struct {
	Act Act `json:",omitempty"` // empty fields stay out of Sign
	// Expect is what the act is bound to, as its request names it, in JSON; "" for an answer, whose binding is the
	// question's three fields below.
	Expect          string `json:",omitempty"`
	Revision, Index int    // 0 for a wait without a question
	TextHash        string // registry.QuestionTextHash
	// Kind is the kind of wait in words, with the question's number when the revision asks several.
	Kind              string
	Question, Context string
	Options           []buttonwire.Option
	Choices           []Choice // none: answer it in magnum
	Asked             time.Time
	// Sign changes when the message must: another question, other choices or other words.
	Sign string
}

// Of is the question to show of questions (a task's, by revision and position): the first open one of revision rev that
// is not in asked, the indexes of those you asked of someone else, else the first open one. The next one follows its
// answer. False: none is open.
func Of(questions []registry.Question, rev int, asked map[int]bool) (Ask, bool) {
	all := slices.DeleteFunc(slices.Clone(questions), func(q registry.Question) bool { return q.Revision != rev })
	open := func(q registry.Question) bool { return q.State == registry.QuestionOpen }
	at := slices.IndexFunc(all, func(q registry.Question) bool { return open(q) && !asked[q.Index] })
	if at < 0 {
		at = slices.IndexFunc(all, open)
	}
	if at < 0 {
		return Ask{}, false
	}
	q := all[at]
	others := asked[q.Index]
	ordinary := q.Kind == registry.QuestionOrdinary && !others
	a := Ask{Revision: q.Revision, Index: q.Index, TextHash: registry.QuestionTextHash(q.Text), Kind: "decision",
		Question: Text(q.Text, buttonwire.MaxQuestion), Asked: q.Asked}
	if ordinary {
		a.Kind = "question"
	}
	if len(all) > 1 {
		a.Kind += fmt.Sprintf(" %d of %d", at+1, len(all))
	}
	var answers []Choice
	a.Options, answers = options(q, ordinary)
	a.Context = context(q, ordinary, others, len(q.Options)-len(a.Options))
	if ordinary {
		a.Choices = withReminders(append(answers, Choice{Group: buttonwire.GroupOwnWords, Label: "Answer in my words"})...)
	}
	a.Sign = sign(a)
	return a, true
}

// GoOn is the card of task t, which waits on you since since and may go on from wait w. factory.GoOnOffer alone says
// that it may, and gives w. Its one button is in the group of the options with the number 0, for no option is listed:
// every magnum-slack shows that as a plain button.
func GoOn(t registry.Task, w registry.Wait, since time.Time) Ask {
	expect, _ := json.Marshal(w) // two numbers and a string always encode
	a := Ask{Act: ActGoOn, Expect: string(expect), Kind: "waits for your go-on", Question: Text(t.WaitsWhat, buttonwire.MaxQuestion), Asked: since,
		Context: Text(fmt.Sprintf("It waits at the stage “%s”. “Go on” runs that stage again, under the same checks. It accepts nothing and skips nothing.",
			strings.ReplaceAll(w.Stage, "_", " ")), buttonwire.MaxContext),
		Choices: withReminders(Choice{Group: buttonwire.GroupOption, Label: "Go on", Style: buttonwire.StylePrimary})}
	a.Sign = sign(a)
	return a
}

// ReviewAgain is the card of a PR that needs your attention of kind (attention.Kinds) since since, at commit head; f is
// what its last round failed at. engine.OfferReviewAgain alone says that it may be reviewed again, and expect is what it
// gives, in JSON. The reason is in magnum's own words: the error that is kept beside it can hold a command's output.
func ReviewAgain(expect, kind string, f attention.Failure, head string, since time.Time) Ask {
	a := Ask{Act: ActReviewAgain, Expect: expect, Kind: "needs your attention", Asked: since,
		Question: Text(failureWords(kind, f), buttonwire.MaxQuestion),
		Context:  Text("It is at commit "+textx.ShortSHA(head)+". “Review again” starts an ordinary review of the PR's newest commit, under the usual rules for posting.", buttonwire.MaxContext),
		Choices:  withReminders(Choice{Group: buttonwire.GroupOption, Label: "Review again", Style: buttonwire.StylePrimary})}
	a.Sign = sign(a)
	return a
}

// failureWords say what failed, whose it is to repair, and what you must do. An alert goes out once magnum's own tries
// failed, so each ends with a step of a person.
func failureWords(kind string, f attention.Failure) string {
	const notThePR, again = "The PR is not at fault. ", "Press “Review again” to try once more. If that fails too, somebody must look at Magnum."
	switch kind {
	case attention.KindOverloaded:
		return "The service behind the review agents stayed overloaded, so the review did not finish. " + notThePR + "Press “Review again” to try once more."
	case attention.KindNoReview:
		return "The agents reviewed the PR, but no review was posted. " + notThePR + again
	case attention.KindFailed:
	default: // no card is made for it
		words, _ := needyou.AttentionWords(kind)
		return strings.ToUpper(words[:1]) + words[1:] + "."
	}
	setUp := map[string]string{attention.WhatCode: "set up the code of this PR", attention.WhatBuild: "build the front-end code of this PR", attention.WhatGems: "install the Ruby gems of this PR",
		attention.WhatPackages: "install the JavaScript packages of this PR"}[f.What]
	switch f.Stage {
	case attention.StageFetch:
		return "Magnum could not get the code of this PR from GitHub. " + again
	case attention.StageAgents:
		return "Magnum could not start the agents that review this PR. " + notThePR + again
	}
	if setUp == "" { // the stage of a failure that no other one fits is the checkout too
		return "Magnum started the review of this PR, and it failed each time. This is most likely a fault of Magnum, not of the PR. " + again
	}
	if f.Blame == attention.BlameChange {
		return "Magnum could not " + setUp + ", in two different folders on the server. The code without this PR works there, so a change in the PR is the likely cause. " +
			"The author of the PR must fix it. Magnum reviews the next push by itself."
	}
	return "Magnum could not " + setUp + " in its own folder on the server. It tried again by itself, and that did not help. " +
		"Magnum cannot tell if the PR or the server is at fault. " + again
}

// maxAccounts is how many accounts get a button.
const maxAccounts = 5

// SwitchAccount is the card of the agent CLI kind, paused at a usage limit from since until until, with the accounts c
// that clauth could switch to. expect is the pause and the active account, in JSON; clock says a time.
func SwitchAccount(expect, kind string, c clauth.Choice, since, until time.Time, clock func(time.Time) string) Ask {
	cli, whose := strings.ToUpper(kind[:1])+kind[1:], "the active account"
	if clauth.Name(c.Active) {
		whose = "its account “" + c.Active + "”"
	}
	parts := []string{"Paused since " + clock(since) + ", until " + clock(until) + "."}
	if len(c.Usable) > 0 {
		parts = append(parts, "One press switches at once, for all that uses this account on the machine of Magnum.")
	} else if c.Unnamed > 0 {
		parts = append(parts, "Another account has room, and only clauth can pick it: run `clauth switch` in a terminal.")
	} else {
		none := "A switch does not help now: no other account is known to have room."
		if !c.FreeAt.IsZero() {
			none += " The first one has room again at " + clock(c.FreeAt) + "."
		}
		parts = append(parts, none)
	}
	accounts := func(n int, what string) {
		if n == 1 {
			parts = append(parts, "1 account "+what)
		} else if n > 1 {
			parts = append(parts, fmt.Sprintf("%d accounts %s", n, what))
		}
	}
	shown := c.Usable[:min(len(c.Usable), maxAccounts)]
	accounts(c.UsedUp, "used up.")
	accounts(c.Unknown, "with room not known.")
	accounts(c.Unnamed+len(c.Usable)-len(shown), "more: use clauth.")
	a := Ask{Act: ActSwitchAccount, Expect: expect, Kind: "paused at a usage limit", Asked: since,
		Question: Text(cli+" is paused: "+whose+" hit a usage limit.", buttonwire.MaxQuestion),
		Context:  Text(strings.Join(parts, "\n"), buttonwire.MaxContext)}
	// The use grows all the time. The message is edited for another account, and for a step of ten percent.
	rough := make([]string, len(shown))
	var to []Choice
	for i, u := range shown {
		to = append(to, Choice{Group: buttonwire.GroupOption, Label: fmt.Sprintf("Switch to %s (%s %.0f%%)", u.Name, u.Window, u.Used), Option: u.Name})
		rough[i] = fmt.Sprintf("%s %s %d", u.Name, u.Window, int(u.Used/10))
	}
	slices.Sort(rough)
	a.Sign = sign(Ask{Act: a.Act, Expect: a.Expect, Question: a.Question, Context: a.Context + strings.Join(rough, "\n")})
	if len(to) > 0 {
		a.Choices = withReminders(to...)
	}
	return a
}

func withReminders(choices ...Choice) []Choice {
	return append(slices.Clone(choices),
		Choice{Group: buttonwire.GroupRemind, Label: "Remind me in 1 hour", Reminder: ReminderHour},
		Choice{Group: buttonwire.GroupRemind, Label: "Remind me in 4 hours", Reminder: ReminderFour},
		Choice{Group: buttonwire.GroupRemind, Label: "Remind me tomorrow at 10:00", Reminder: ReminderTomorrow})
}

// options are q's options as the message lists them, in the order they were asked, and the choices of those that get
// a button, the recommended one first.
func options(q registry.Question, ordinary bool) (shown []buttonwire.Option, choices []Choice) {
	for i, o := range q.Options {
		label := oneLine(o.Label, buttonwire.MaxLabel)
		if label == "" || len(shown) == buttonwire.MaxOptions {
			continue
		}
		// The daemon refuses a label that another option has too: it does not say which one was meant.
		twice := slices.ContainsFunc(slices.Delete(slices.Clone(q.Options), i, i+1), func(x registry.Option) bool { return registry.SameLabel(x.Label, o.Label) })
		takes, recommended := ordinary && o.Effect == registry.OptionText && !twice, i == q.Recommended
		shown = append(shown, buttonwire.Option{Label: label, Means: oneLine(o.Means, buttonwire.MaxMeans), Recommended: recommended, OnlyInMagnum: !takes})
		if !takes {
			continue
		}
		c := Choice{Group: buttonwire.GroupOption, Label: label, Number: len(shown), Option: o.Label}
		if recommended {
			c.Style = buttonwire.StylePrimary
			choices = slices.Insert(choices, 0, c)
			continue
		}
		choices = append(choices, c)
	}
	return shown, choices
}

// context is where q is answered when not here, why q is asked, an example, why an option is recommended, and how many options the message leaves out.
func context(q registry.Question, ordinary, others bool, left int) string {
	var parts []string
	switch {
	case ordinary:
	case others:
		parts = append(parts, "You asked this of someone else. When you know the answer, give it in Magnum.")
	default:
		parts = append(parts, "Answer in Magnum: this decides more than an answer.")
	}
	for _, p := range []struct{ head, text string }{{"", q.Context}, {"Example: ", q.Example}, {"About the recommendation: ", q.Why}} {
		if strings.TrimSpace(p.text) != "" {
			parts = append(parts, p.head+strings.TrimSpace(p.text))
		}
	}
	if left > 0 {
		parts = append(parts, fmt.Sprintf("Options not shown here: %d. Look in Magnum.", left))
	}
	return Text(strings.Join(parts, "\n"), buttonwire.MaxContext)
}

// sign is made of all that the message shows of a, and of the whole options its buttons answer with.
func sign(a Ask) string {
	b, _ := json.Marshal(a) // strings, numbers and a time always encode
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// systemPath finds an absolute path below a usual root of a system, beside those that alertspool.HidePaths hides. A
// bare "/data", or any other first folder ("/api/v1/coupons"), is more often a route.
var systemPath = regexp.MustCompile(`(^|[^A-Za-z0-9._~/-])(?:file://)?/(?:srv|opt|etc|usr|mnt|data|run|proc|sys|bin|sbin|nix|Library|System|Applications)/[^\s"'` + "`" + `,;()<>]+`)

// fileURI finds an explicit file: URI, which names a path of the machine whatever its first folder. What can end a
// sentence or a quote is of the URI only when more of it follows.
var fileURI = regexp.MustCompile(`(?i)(^|[^a-z0-9])file:/(?:[.!?:,;()<>"'` + "`" + `]*[^\s.!?:,;()<>"'` + "`" + `])*`)

// quotedPath finds a path below a root of systemPath or HidePaths that starts right after a quote, up to the quote that
// closes it, for it may hold spaces. An apostrophe inside a word closes nothing.
var quotedPath = quoted(`(?:file://)?/(?:srv|opt|etc|usr|mnt|data|run|proc|sys|bin|sbin|nix|Library|System|Applications|Users|home|Volumes|private|root|var|tmp)/`, "")

// quotedURI finds a quoted file: URI in the same way. It runs before the scrub, so it leaves one that holds an equals
// sign or a second colon: a secret's key may be in there, when a quote before it was never closed.
var quotedURI = quoted(`(?i:file):/`, "=:")

// quoted finds what starts with start right after a quote, up to the closing one, on a line, with none of not in it.
func quoted(start, not string) *regexp.Regexp {
	var ways []string
	for _, q := range []string{`""`, "``", `''`, "“”", "‘’"} {
		r := []rune(q)
		in := "[^\n" + string(r[1]) + not + "]*"
		if r[1] == '\'' || r[1] == '’' {
			in += "(?:" + string(r[1]) + `[\pL\pN]` + in + ")*"
		}
		ways = append(ways, string(r[0])+start+in+string(r[1]))
	}
	return regexp.MustCompile(strings.Join(ways, "|"))
}

// hideQuoted is a match of quoted with the path between its quotes hidden.
func hideQuoted(m string) string {
	r := []rune(m)
	return string(r[0]) + "(a path)" + string(r[len(r)-1])
}

// Text is s as a message may hold it, cleaned as the alert spool cleans its needs file, but with its line breaks: no
// invisible characters, its secrets masked, its absolute paths hidden, at most limit characters.
func Text(s string, limit int) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = alertspool.Clean(l) // first: a character that shows nothing would hide a secret from the scrub
	}
	s = quotedURI.ReplaceAllStringFunc(strings.Join(lines, "\n"), hideQuoted)
	s = fileURI.ReplaceAllString(s, "$1(a path)") // before the scrub, which can change its host
	s = quotedPath.ReplaceAllStringFunc(scrub.Text(s), hideQuoted)
	s = alertspool.HidePaths(systemPath.ReplaceAllString(s, "$1(a path)"))
	return textx.Clip(strings.TrimSpace(s), limit)
}

func oneLine(s string, limit int) string { return Text(strings.Join(strings.Fields(s), " "), limit) }
