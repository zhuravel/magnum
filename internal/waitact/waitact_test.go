package waitact

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/clauth"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

func question(idx int, kind string, effects ...string) registry.Question {
	q := registry.Question{Revision: 2, Index: idx, Text: "When does it expire?", Kind: kind, State: registry.QuestionOpen, Recommended: -1,
		Asked: time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)}
	for i, e := range effects {
		q.Options = append(q.Options, registry.Option{Label: "Option " + string(rune('a'+i)), Means: "means", Effect: e})
	}
	return q
}

// valid fails the test when a message with the ask breaks the protocol.
func valid(t *testing.T, a Ask) {
	t.Helper()
	w := buttonwire.Wait{Key: "1", Title: "t", Kind: a.Kind, Question: a.Question, Context: a.Context, Options: a.Options, Since: a.Asked}
	for i, c := range a.Choices {
		w.Offers = append(w.Offers, buttonwire.Offer{ID: strings.Repeat(string(rune('a'+i)), 20), Label: c.Label, Style: c.Style, Group: c.Group, Number: c.Number})
	}
	if err := (buttonwire.Reply{Type: buttonwire.ReplyWaits, List: &buttonwire.List{Waits: []buttonwire.Wait{w}}}).Validate(); err != nil {
		t.Errorf("the ask breaks the protocol: %v", err)
	}
}

func groups(a Ask) string {
	var out []string
	for _, c := range a.Choices {
		out = append(out, string(c.Group)+":"+c.Option+string(c.Reminder))
	}
	return strings.Join(out, " ")
}

func TestAnOrdinaryQuestionOffersItsTextOptionsTheRecommendedFirst(t *testing.T) {
	t.Parallel()
	q := question(0, registry.QuestionOrdinary, registry.OptionText, "drop", registry.OptionText)
	q.Recommended = 2
	a, ok := Of([]registry.Question{q}, 2, nil)
	if !ok {
		t.Fatal("no question")
	}
	valid(t, a)
	if got, want := groups(a), "option:Option c option:Option a own_words: remind:1h remind:4h remind:tomorrow"; got != want {
		t.Errorf("choices %q, want %q", got, want)
	}
	if a.Choices[0].Style != buttonwire.StylePrimary || a.Choices[1].Style != buttonwire.StyleNone {
		t.Errorf("styles %q %q, want the recommended one alone in green", a.Choices[0].Style, a.Choices[1].Style)
	}
	if o := a.Options; len(o) != 3 || o[0].Label != "Option a" || !o[1].OnlyInMagnum || o[0].OnlyInMagnum || !o[2].Recommended || a.Kind != "question" {
		t.Errorf("kind %q, options %+v, want all three as asked, the drop only in Magnum, the last recommended", a.Kind, o)
	}
}

// The kinds a later build adds are decisions here too.
func TestAnyOtherKindIsShownWithoutAButton(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"", registry.QuestionStop, registry.QuestionFault, registry.QuestionReproduction, registry.QuestionFinding,
		registry.QuestionIntake, registry.QuestionAsked, registry.QuestionPushHold, "some later kind"} {
		a, ok := Of([]registry.Question{question(0, kind, registry.OptionText, registry.OptionText)}, 2, nil)
		if !ok || len(a.Choices) != 0 || a.Kind != "decision" || !a.Options[0].OnlyInMagnum || !a.Options[1].OnlyInMagnum || !strings.Contains(a.Context, "in Magnum") {
			t.Errorf("%q: %v %+v, want it shown with no choice", kind, ok, a)
		}
		valid(t, a)
	}
}

func TestTheFirstOpenQuestionOfTheRevisionIsAskedWithItsNumber(t *testing.T) {
	t.Parallel()
	old := question(0, registry.QuestionOrdinary)
	old.Revision = 1
	first, second, third := question(0, registry.QuestionOrdinary), question(1, registry.QuestionOrdinary), question(2, registry.QuestionOrdinary)
	qs := []registry.Question{old, first, second, third}
	a, _ := Of(qs, 2, nil)
	if a.Kind != "question 1 of 3" || a.Index != 0 || a.Revision != 2 {
		t.Errorf("asked %+v, want the first of revision 2", a)
	}
	qs[1].State = registry.QuestionAnswered
	b, _ := Of(qs, 2, nil)
	if b.Kind != "question 2 of 3" || b.Index != 1 || b.Sign == a.Sign {
		t.Errorf("asked %+v, want the second, with another sign", b)
	}
	qs[2].State, qs[3].State = registry.QuestionAnswered, registry.QuestionVoided
	if _, ok := Of(qs, 2, nil); ok {
		t.Error("a question is asked with none open")
	}
}

func TestAQuestionAskedOfSomeoneElseComesAfterYours(t *testing.T) {
	t.Parallel()
	asked, yours := question(0, registry.QuestionAsked, registry.OptionText), question(1, registry.QuestionOrdinary, registry.OptionText)
	if a, _ := Of([]registry.Question{asked, yours}, 2, map[int]bool{0: true}); a.Index != 1 || a.Kind != "question 2 of 2" || len(a.Choices) == 0 {
		t.Errorf("asked %+v, want yours", a)
	}
	asked.Kind = registry.QuestionOrdinary // whatever its kind says
	if a, ok := Of([]registry.Question{asked}, 2, map[int]bool{0: true}); !ok || len(a.Choices) != 0 || !strings.Contains(a.Context, "someone else") {
		t.Errorf("asked %+v, %v; want the other one's without a button", a, ok)
	}
}

func TestAChoiceNamesItsOptionByNumber(t *testing.T) {
	t.Parallel()
	q := question(0, registry.QuestionOrdinary)
	long := strings.Repeat("l", 300)
	q.Options = []registry.Option{{Label: " "}, {Label: long + "1", Effect: registry.OptionText}, {Label: "stop", Effect: "drop"}, {Label: long + "2", Effect: registry.OptionText}}
	q.Recommended = 3
	a, _ := Of([]registry.Question{q}, 2, nil)
	valid(t, a)
	if c := a.Choices; c[0].Label != c[1].Label || c[0].Number != 3 || c[0].Option != long+"2" || c[1].Number != 1 || c[1].Option != long+"1" || c[2].Number != 0 {
		t.Errorf("choices %+v, want the numbers of the shown options they answer with", c)
	}
}

func TestTheSignChangesWithTheKindAndTheEffects(t *testing.T) {
	t.Parallel()
	of := func(q registry.Question) string { a, _ := Of([]registry.Question{q}, 2, nil); return a.Sign }
	base := of(question(0, registry.QuestionOrdinary, registry.OptionText))
	if base != of(question(0, registry.QuestionOrdinary, registry.OptionText)) {
		t.Error("the same question has two signs")
	}
	recommended, why := question(0, registry.QuestionOrdinary, registry.OptionText), question(0, registry.QuestionOrdinary, registry.OptionText)
	recommended.Recommended, why.Why = 0, "it is cheap"
	for _, q := range []registry.Question{question(0, registry.QuestionAsked, registry.OptionText), question(0, registry.QuestionOrdinary, "skip"), recommended, why} {
		if of(q) == base {
			t.Errorf("%q with %+v has the sign of the ordinary question", q.Kind, q.Options)
		}
	}
}

func TestLongAndOddTextsKeepToTheProtocol(t *testing.T) {
	t.Parallel()
	q := question(0, registry.QuestionOrdinary)
	q.Text = strings.Repeat("й", 5000) + "\x00\xff"
	q.Context = "why\x1b[31m\n" + strings.Repeat("c", 5000)
	for i := range 25 {
		q.Options = append(q.Options, registry.Option{Label: strings.Repeat("l", 400+i), Means: strings.Repeat("m\n", 2000), Effect: registry.OptionText})
	}
	q.Options[3].Label = " \n"
	a, _ := Of([]registry.Question{q}, 2, nil)
	valid(t, a)
	if len(a.Options) != buttonwire.MaxOptions || a.Choices[0].Option != q.Options[0].Label {
		t.Errorf("%d options, the first choice's label has %d bytes; want the most the protocol takes and the whole label", len(a.Options), len(a.Choices[0].Option))
	}
	if slices.ContainsFunc([]rune(a.Question+a.Context), func(r rune) bool { return r < ' ' && r != '\n' }) {
		t.Error("a control character is left")
	}
	q.Context, q.Text = "one  line\nof /Users/alice/x", "pass\u200bword=hunter2hunter2 or not?"
	if a, _ = Of([]registry.Question{q}, 2, nil); strings.Contains(a.Question, "hunter2") || a.Context != "one line\nof (a path)\nOptions not shown here: 5. Look in Magnum." {
		t.Errorf("question %q, context %q; want the secret masked and the left out options counted", a.Question, a.Context)
	}
}

func TestReminders(t *testing.T) {
	t.Parallel()
	zone := time.FixedZone("x", 5*3600)
	now := time.Date(2026, 12, 31, 23, 30, 0, 0, zone)
	for r, want := range map[Reminder]time.Time{ReminderHour: now.Add(time.Hour), ReminderFour: now.Add(4 * time.Hour),
		ReminderTomorrow: time.Date(2027, 1, 1, 10, 0, 0, 0, zone)} {
		if got, ok := r.Due(now); !ok || !got.Equal(want) {
			t.Errorf("%s is due at %v, %v; want %v", r, got, ok, want)
		}
	}
	for _, r := range []Reminder{ReminderNone, "2h"} {
		if _, ok := r.Due(now); ok {
			t.Errorf("%q is a reminder", r)
		}
	}
}

// The daemon refuses a label that two options share: it cannot say which one was meant.
func TestTwoOptionsOfOneLabelHaveNoButton(t *testing.T) {
	t.Parallel()
	q := question(0, registry.QuestionOrdinary, registry.OptionText, registry.OptionText, registry.OptionText)
	q.Options[2].Label = q.Options[0].Label + " " // the daemon trims it
	a, _ := Of([]registry.Question{q}, 2, nil)
	if !a.Options[0].OnlyInMagnum || a.Options[1].OnlyInMagnum || !a.Options[2].OnlyInMagnum || a.Choices[0].Number != 2 || len(a.Choices) != 5 {
		t.Errorf("the options are %+v and the choices %+v, want a button for the second alone", a.Options, a.Choices)
	}
}

func TestAGoOnHasOneButtonThatSaysWhatItDoes(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	task := registry.Task{ID: 7, Stage: "narrow_critic", WaitsWhat: "the critic's file\u200b is not valid: token=ghp_abcdefghijklmnopqrstuvwxyz0123456789 in /Users/alice/x\x1b[31m"}
	w := registry.Wait{TaskID: 7, Span: 41, Stage: "narrow_critic"}
	a := GoOn(task, w, since)
	valid(t, a)
	if got, want := groups(a), "option: remind:1h remind:4h remind:tomorrow"; got != want || a.Choices[0].Label != "Go on" || a.Choices[0].Number != 0 || a.Act != ActGoOn {
		t.Errorf("choices %q %+v, want %q", got, a.Choices, want)
	}
	if strings.Contains(a.Question, "ghp_") || strings.Contains(a.Question, "alice") || strings.ContainsAny(a.Question, "\x1b\u200b") || !strings.Contains(a.Question, "is not valid") {
		t.Errorf("the reason is %q, want its secret masked and its path hidden", a.Question)
	}
	if !strings.Contains(a.Context, "“narrow critic”") || !strings.Contains(a.Context, "accepts nothing and skips nothing") || !a.Asked.Equal(since) {
		t.Errorf("the context is %q since %v", a.Context, a.Asked)
	}
	var back registry.Wait
	if err := json.Unmarshal([]byte(a.Expect), &back); err != nil || back != w {
		t.Errorf("it is bound to %+v, %v; want %+v", back, err, w)
	}
	w.Span++
	if b := GoOn(task, w, since); b.Sign == a.Sign {
		t.Error("a later wait has the sign of the first one")
	}
	task.WaitsWhat, task.Stage = strings.Repeat("&\n", 5000), strings.Repeat("s", 5000)
	valid(t, GoOn(task, registry.Wait{TaskID: 7, Span: 41, Stage: task.Stage}, since))
}

// The cards of a serve from before the acts keep their sign, so an update edits none of them.
func TestAnAnswersSignHoldsNothingOfTheActs(t *testing.T) {
	t.Parallel()
	a, _ := Of([]registry.Question{question(0, registry.QuestionOrdinary, registry.OptionText)}, 2, nil)
	if b, err := json.Marshal(a); err != nil || strings.Contains(string(b), "Act") || strings.Contains(string(b), "Expect") {
		t.Errorf("the sign is made of %s, %v", b, err)
	}
}

func TestAReviewAgainSaysTheReasonInMagnumsWordsAndIsBoundToItsAttention(t *testing.T) {
	since := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	head := "0123456789abcdef0123456789abcdef01234567"
	none := attention.Failure{}
	a := ReviewAgain(`{"pr_id":7}`, attention.KindFailed, none, head, since)
	if a.Act != ActReviewAgain || a.Expect != `{"pr_id":7}` || !strings.HasPrefix(a.Question, "Magnum started the review of this PR, and it failed each time. ") || a.Kind != "needs your attention" || !a.Asked.Equal(since) ||
		!strings.Contains(a.Context, "commit 0123456.") || !strings.HasSuffix(a.Context, "“Review again” starts an ordinary review of the PR's newest commit, under the usual rules for posting.") || strings.Contains(a.Context, head) || len(a.Options) != 0 {
		t.Errorf("the card is %+v", a)
	}
	if len(a.Choices) != 4 || a.Choices[0].Label != "Review again" || a.Choices[0].Group != buttonwire.GroupOption || a.Choices[0].Number != 0 {
		t.Errorf("the choices are %+v", a.Choices)
	}
	for name, b := range map[string]Ask{"another attention": ReviewAgain(`{"pr_id":8}`, attention.KindFailed, none, head, since),
		"another reason": ReviewAgain(`{"pr_id":7}`, attention.KindNoReview, none, head, since),
		"another step":   ReviewAgain(`{"pr_id":7}`, attention.KindFailed, attention.Failure{Stage: attention.StageAgents}, head, since)} {
		if b.Sign == a.Sign {
			t.Errorf("%s has the same sign", name)
		}
	}
	if u := ReviewAgain("{}", "of_a_later_build", none, head, since); u.Question != "Its review stopped." {
		t.Errorf("a kind without words says %q", u.Question)
	}
}

// The card says what failed, who repairs it and what you must do, in words that hold no output. On 2027-01-01 it said
// only "Its review kept failing.", and its reader asked what that was.
func TestAReviewAgainSaysWhatFailedAndWhoseItIs(t *testing.T) {
	const again = "Press “Review again” to try once more. If that fails too, somebody must look at Magnum."
	const unsure = " in its own folder on the server. It tried again by itself, and that did not help. Magnum cannot tell if the PR or the server is at fault. " + again
	for _, c := range []struct {
		kind string
		f    attention.Failure
		want string
	}{
		{attention.KindFailed, attention.Failure{Stage: attention.StageDependencies, What: attention.WhatBuild, Blame: attention.BlameChange},
			"Magnum could not build the front-end code of this PR, in two different folders on the server. The code without this PR works there, so a change in the PR is the likely cause. " +
				"The author of the PR must fix it. Magnum reviews the next push by itself, unless it reviews this PR only when you ask."},
		{attention.KindFailed, attention.Failure{Stage: attention.StageDependencies, What: attention.WhatBuild}, "Magnum could not build the front-end code of this PR" + unsure},
		{attention.KindFailed, attention.Failure{Stage: attention.StageDependencies, What: attention.WhatGems}, "Magnum could not install the Ruby gems of this PR" + unsure},
		{attention.KindFailed, attention.Failure{Stage: attention.StageDependencies, What: attention.WhatPackages}, "Magnum could not install the JavaScript packages of this PR" + unsure},
		{attention.KindFailed, attention.Failure{Stage: attention.StageCheckout, What: attention.WhatCode}, "Magnum could not set up the code of this PR" + unsure},
		{attention.KindFailed, attention.Failure{Stage: attention.StageFetch, What: attention.WhatCode}, // a hook that runs git fetch too
			"Magnum could not set up the code of this PR" + unsure},
		{attention.KindFailed, attention.Failure{Stage: attention.StageAgents, What: attention.WhatCode}, // the folder's name reads like an agent's
			"Magnum could not set up the code of this PR" + unsure},
		{attention.KindFailed, attention.Failure{Stage: attention.StageDependencies}, "Magnum could not set up the code of this PR" + unsure}, // an older build's
		{attention.KindFailed, attention.Failure{Stage: attention.StageCheckout}, // a judge that timed out, say: no other stage fits it
			"Magnum started the review of this PR, and it failed each time. This is most likely a fault of Magnum, not of the PR. " + again},
		{attention.KindFailed, attention.Failure{Stage: attention.StageFetch}, "Magnum could not get the code of this PR from GitHub. " + again},
		{attention.KindFailed, attention.Failure{Stage: attention.StageAgents}, "Magnum could not start the agents that review this PR. The PR is not at fault. " + again},
		{attention.KindFailed, attention.Failure{}, "Magnum started the review of this PR, and it failed each time. This is most likely a fault of Magnum, not of the PR. " + again},
		{attention.KindFailed, attention.Failure{Stage: "of a later build", What: "x", Blame: "y"}, "Magnum started the review of this PR, and it failed each time. This is most likely a fault of Magnum, not of the PR. " + again},
		{attention.KindOverloaded, attention.Failure{Stage: attention.StageReview},
			"The service behind the review agents stayed overloaded, so the review did not finish. The PR is not at fault. Press “Review again” to try once more."},
		{attention.KindNoReview, attention.Failure{Stage: attention.StageReview}, "The agents reviewed the PR, but no review was posted. The PR is not at fault. " + again},
	} {
		if got := ReviewAgain("{}", c.kind, c.f, "0123456789abcdef", time.Unix(1, 0)).Question; got != c.want {
			t.Errorf("%s %+v says\n%s\nwant\n%s", c.kind, c.f, got, c.want)
		}
	}
}

func TestAPathOfTheMachineIsHiddenAndARouteIsNot(t *testing.T) {
	for _, p := range []string{"/srv/magnum/log", "/opt/app/x.rb", "/var/lib/magnum", "/etc/magnum-slack/config.json", "/root/.config", "/usr/local/bin/x",
		"/mnt/work/a", "/data/copies/b", "/tmp/x", "/private/var/x", "/Volumes/Work/x", "/run/magnum-buttons/s", "/home/alice/x", "/Users/alice/x",
		"file:///srv/magnum/log"} {
		if got := Text("Read "+p+", then stop", 100); got != "Read (a path), then stop" {
			t.Errorf("%s gives %q", p, got)
		}
	}
	for in, want := range map[string]string{
		"Read file:///workspace/customer/plan":                 "Read (a path)",
		"Read (file:///workspace/a,b/customer), then":          "Read ((a path)), then",
		"Read FILE://build-host/workspace/plan now":            "Read (a path) now",
		"Read `file:/workspace/o'brien/plan`.":                 "Read `(a path)`.",
		`Repair "/srv/Client Work/customer-a/payroll.csv" now`: `Repair "(a path)" now`,
		"Repair `/home/alice/My Files/b, c.csv`, then `x y`":   "Repair `(a path)`, then `x y`",
		`Repair '/data/o'brien & co/a b' and 'c d'`:            `Repair '(a path)' and 'c d'`,
		"Repair “/Volumes/My Disk/a (b)” now":                  "Repair “(a path)” now",
		`Repair "file:///srv/Client Work/a" now`:               `Repair "(a path)" now`,
		`Repair "file:///workspace/a b" now`:                   `Repair "(a path)" now`,
		`Open "/srv/Client Work`:                               `Open "(a path) Work`,
		`Open "file:/a and token="hunter two" x`:               `Open "(a path) and token=<redacted> x`,
		`Open "/srv/a and token="hunter two" x`:                `Open "(a path) and token=<redacted> x`,
		"file://localhost/srv/a file:///workspace/b":           "(a path) (a path)",
	} {
		if got := Text(in, 100); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
	}
	for _, s := range []string{"A profile:/x stays", "Add /api/v1/coupons", "Move app/data/export", "Drop /datasets/new and /users/7", "and/or", "Serve /data", `Drop "/datasets/new one" and "/api/v1 or v2"`} {
		if got := Text(s, 100); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
}

func TestAPausedAgentCLIOffersFiveAccountsAndSaysWhatItLeavesOut(t *testing.T) {
	since, until := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	clock := func(at time.Time) string { return at.Format("Jan 2 15:04") }
	c := clauth.Choice{Active: "work", UsedUp: 1, Unknown: 2, Unnamed: 1}
	for i, name := range []string{"a", "b", "c", "d", "e", "f"} {
		c.Usable = append(c.Usable, clauth.Account{Name: name, Window: "7d", Used: float64(i) + 2.2})
	}
	a := SwitchAccount("{}", "claude", c, since, until, clock)
	if a.Act != ActSwitchAccount || a.Expect != "{}" || a.Question != "Claude is paused: its account “work” hit a usage limit." || !a.Asked.Equal(since) {
		t.Errorf("the card is %+v", a)
	}
	want := "Paused since Dec 28 09:00, until Dec 30 09:00.\nOne press switches at once, for all that uses this account on the machine of Magnum.\n" +
		"1 account used up.\n2 accounts with room not known.\n2 accounts more: use clauth."
	if a.Context != want {
		t.Errorf("the context is %q, want %q", a.Context, want)
	}
	if len(a.Choices) != 8 || a.Choices[0].Label != "Switch to a (7d 2%)" || a.Choices[0].Option != "a" || a.Choices[4].Option != "e" || a.Choices[5].Group != buttonwire.GroupRemind {
		t.Errorf("the choices are %+v", a.Choices)
	}

	c.Usable[0].Used, c.Usable[1].Used = 4, 3.1 // a little more, and in another order
	if b := SwitchAccount("{}", "claude", c, since, until, clock); b.Sign != a.Sign {
		t.Error("a small use of an account edits the message")
	}
	c.Usable[0].Used = 14
	if b := SwitchAccount("{}", "claude", c, since, until, clock); b.Sign == a.Sign {
		t.Error("a step of ten percent does not edit the message")
	}
}

func TestAPausedAgentCLIWithNoOtherAccountSaysSoWithoutAButton(t *testing.T) {
	at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	clock := func(at time.Time) string { return at.Format("15:04") }
	a := SwitchAccount("{}", "codex", clauth.Choice{Active: "~0123", UsedUp: 1, FreeAt: at.Add(time.Hour)}, at, at.Add(2*time.Hour), clock)
	if len(a.Choices) != 0 || a.Question != "Codex is paused: the active account hit a usage limit." ||
		!strings.Contains(a.Context, "no other account is known to have room. The first one has room again at 10:00.") || strings.Contains(a.Context, "0123") {
		t.Errorf("the card is %+v", a)
	}
}

func TestAPausedAgentCLISaysThatOnlyClauthCanPickAnAccountWithRoom(t *testing.T) {
	at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	a := SwitchAccount("{}", "codex", clauth.Choice{Active: "work", UsedUp: 1, Unnamed: 1}, at, at.Add(time.Hour), func(time.Time) string { return "x" })
	if len(a.Choices) != 0 || !strings.Contains(a.Context, "Another account has room, and only clauth can pick it") || strings.Contains(a.Context, "does not help") {
		t.Errorf("the card is %+v", a)
	}
}
