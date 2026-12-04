package agents

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// takeDefaultsSentence is what the fix prompt says when the fixer may take
// a call's safer option by default (RoleData.TakeDefaults).
const takeDefaultsSentence = " You may take a call's safer option by default: when an author's call has an option that is clearly smaller " +
	"and safer and is in none of the stop classes, take it and list it under `## Defaults taken`, as the skill's policy (section 4, step 7) says."

// A fixer left 8 calls under Needs you, most of them (a)/(b) choices with
// one clearly smaller and safer option, and the loop held on them for hours
// until the operator took that option on each (2026-11-19). The operator's
// decision: the fixer takes it, builds it, says so in the finding's thread
// and lists it under "## Defaults taken"; it still stops on new storage, on
// reversing one of his decisions and on two reviewers who disagree, and
// when unsure. "Today's behavior" is the base's, never the PR's code the
// finding calls wrong, and a P0 or P1 takes only an option that removes its
// harm. The rule is a step of the policy under its opening, so a held
// thread is never defaulted, and rules 5 and 6 no longer contradict it.
func TestTheFixSkillTakesTheSaferOptionOfACallByDefault(t *testing.T) {
	skill := string(magnum.FixSkill)
	for _, want := range []string{
		"7. When the prompt says that you may take a call's safer option by default, decide each call of step 6 by this step first:",
		"take that option: build it as section 5 says (a commit, or no change when the option keeps the code as it is), reply in its thread " +
			"with the default's reply (section 6), and list it under `## Defaults taken` (section 7), never under `## Needs you`.",
		// how "clearly smaller and safer" is judged, with examples
		"An option is clearly smaller and safer when it changes less than every other option, risks less, and leaves out nothing the " +
			"author could not add later with one more fix: it keeps today's behavior, it refuses a rare case with a clear message instead of " +
			"building support for it, or it defers a cosmetic or reporting change.",
		"Today's behavior is the base branch's, the behavior that runs live, never the PR's own new code that the finding says is wrong.",
		"On a P0 or P1, only an option that removes the finding's harm can be the default, such as refusing the rare case with a clear " +
			"message. Keeping the PR's code as it is never is.",
		"For example: a finding asks to accept a blank coupon name, which the base rejects: keep the base's rejection.",
		// the three stop classes, the files that show a disagreement, the held thread
		"new storage (a schema change, a migration, a new persisted field or record); reversing one of the operator's own decisions (one " +
			"that the PR, its ADRs or the repository's decision records name as his); and two reviewers who disagree.",
		"Your files show a disagreement as magnum's finding and another reviewer's thread on the same lines that pull the code two ways, " +
			"or, in a cycle whose push waits for the factory's local review, a local round's finding and this review's finding that pull " +
			"the same lines two ways.",
		"A thread under `held` is such a disagreement already: the opening above leaves it alone, and it is never defaulted.",
		"When you are not sure that one option is clearly smaller and safer, or that the call is in none of the stop classes, the call " +
			"stays under `## Needs you`. Without that word in the prompt, every such call stays under `## Needs you`, as step 6 says.",
		// rules 5 and 6 point at the new rule
		"A call whose safer option step 7 takes by default is no such verdict, even when that option keeps today's behavior: step 7 replies to it.",
		"Step 7 may take the safer option of a P0, P1 or P2 call, and of an external item's choice, by default instead.",
		// the reply, its open thread and the report's section
		"gets one reply in its thread that starts with the form of what you did, `Fixed in <sha7>: …` for a change or `Won't fix: …` for " +
			"today's behavior kept, and goes on with `Default taken:`, the option you took, the other option, and how the author picks it: " +
			"`magnum fix <PR URL> --decide <comment id>=\"<the other option>\"`",
		"Resolve each of the reviewer's threads that you fixed, but a default's: leave a default's thread open, where the author may still " +
			"pick the other option:",
		"Then come six sections, in this order, all six always present, and a seventh, `## Call details`, last when an entry needs it",
		"## Defaults taken\n- <comment id> <priority> <path>:<line>: took <the option you took>; the other option: <it>\n## Other reviewers\n",
		"- `## Defaults taken`: one line per call whose safer option you took by default (section 4, step 7), starting with `- `:",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("the fix skill lacks %q", want)
		}
	}
	held := strings.Index(skill, "A finding whose thread is under `held` is not this run's: leave it as section 2 says, whatever this policy says of it.")
	six := strings.Index(skill, "\n6. A finding that you cannot decide from the code:")
	seven := strings.Index(skill, "\n7. When the prompt says that you may take a call's safer option by default")
	external := strings.Index(skill, "Then judge each external item as a finding")
	if held < 0 || six < 0 || seven < 0 || !(held < six && six < seven && seven < external) {
		t.Errorf("the default rule is not a step of the policy after the held sentence and step 6 (held %d, step 6 %d, step 7 %d, "+
			"the external items %d)", held, six, seven, external)
	}
}

// The default rule applies only where the loop reads "## Defaults taken"
// (DECISIONS: the factory's loop; the engine's loop reads no such section):
// the factory's fix prompt says so, and a prompt without that word, the
// engine's, names no default, so its fixer leaves every call under Needs you.
func TestOnlyAFixPromptThatSaysSoLetsTheFixerTakeADefault(t *testing.T) {
	render := func(take bool) string {
		t.Helper()
		e := newEnv(t)
		role := Role(config.RoleClaudeFix)
		run, err := e.m.NewRun(e.ctx, e.pr, role, store.RunFix, 2)
		if err != nil {
			t.Fatal(err)
		}
		got, err := e.m.FixPrompt(e.pr, role, run, FixPromptInput{
			HeadRef: "feature/coupon-expiry", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-4100000001",
			ReviewFile: "/state/review.json", ReviewerLogin: "zhuravel",
			DBLockCommand: "/opt/magnum/bin/magnum db-lock --", FixReplyCommand: "/opt/magnum/bin/magnum fix-reply",
			OwnPR: true, TakeDefaults: take,
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := render(true); !strings.Contains(got, takeDefaultsSentence) {
		t.Errorf("the factory's fix prompt lacks %q:\n%s", takeDefaultsSentence, got)
	}
	if got := render(false); strings.Contains(got, "Defaults taken") || strings.Contains(got, "by default") {
		t.Errorf("a fix prompt without the word lets the fixer take a default:\n%s", got)
	}
}

// A colleague's change request had a summary and 11 inline threads; the
// first fixer judged that the summary asked for nothing beyond them and
// posted no reply, so it waited for the author until the look raised it
// (2026-11-19). The fixer still posts no reply there, and writes its
// judgment, which magnum reads, only after it read the body's whole text as
// it is now: magnum answers the body once every thread has its answer, and
// asks the reviewer to review again. One that asks something no thread
// carries is an item as before.
func TestTheFixSkillLeavesTheAnswerOfASummaryThatAsksForNothingToMagnum(t *testing.T) {
	skill := string(magnum.FixSkill)
	for _, want := range []string{
		"- A person's review body (`kind` `review`) whose review also left inline threads",
		"asks for nothing when all it asks is in those threads: it sums them up, or only asks for the changes they ask.",
		"Write `no reply: asks for nothing` for it under `## Other reviewers` only after you read its whole text as it is now: magnum " +
			"answers it in your place once every thread of its review has its answer, and asks its reviewer to review again.",
		"One that asks something no thread carries (a question, a request of its own) is an external item as any other.",
		"Reply nowhere else: no other issue comment, no summary reply, no new review. magnum answers a person's review body that asks " +
			"for nothing itself (section 4).",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("the fix skill lacks %q", want)
		}
	}
}
