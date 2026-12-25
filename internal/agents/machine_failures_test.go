package agents

import (
	"strings"
	"testing"
)

// Of 16 `environment_failures` entries behind the `machine:` lines of
// 2026-12-24, 9 were no failure of the review machine: a read that passed on
// a retry, a remote service's error, a permission or a tool left out by
// design, and an 18-day-old failure copied from an earlier round. Each judge
// prompt says once what an entry is, its kind, and what gets none: the rounds
// of the judge alone (a delta check, a local check, the same head), which get
// no own-pass prompt, among them.
func TestJudgePromptSaysWhatIsNoMachineFailure(t *testing.T) {
	alone := judgeFixture()
	alone.Reports = nil
	delta, same, check := alone, alone, alone
	delta.DeltaCheck, delta.DeltaLines = true, 4
	same.SameHead, same.PreviousHeadSHA = true, same.HeadSHA
	check.LocalCheck, check.LocalRoundFile = true, "/r/local-round.json"
	type round struct {
		name string
		data JudgeData
	}
	var rounds []round
	for name, d := range sharedCases() {
		if name != "judge-nudge.md" { // typed into a session after its prompt; it carries no block
			rounds = append(rounds, round{name, d})
		}
	}
	for _, name := range []string{"judge-rereview.md", "judge-recovery.md"} {
		rounds = append(rounds, round{name, delta}, round{name, same}, round{name, check})
	}
	for _, r := range rounds {
		got, err := RenderPrompt(prompt(t, r.name), r.data)
		if err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		for _, want := range []string{
			"An `environment_failures` entry is only a check or a reviewer's report that did not run or did not finish on this machine.",
			"If a check of yours did not run and gets no entry, its Checks line still says so and why.",
			"`setup` (a tool, a browser, a database or a schema that is missing or broken here)",
			"`login` (a credential of the operator's that expired: name it, never its value)",
			"`load` (a timeout or a kill under load)",
			`{"cmd":"…","error":"…","kind":"setup"}`,
			"a check that passed on a retry or by another tool",
			"a failure of a remote service or of a CI run",
			"a permission that the identity lacks by design",
			"a tool that the session lacks by design",
			"a failure of an earlier round that this round did not run again",
		} {
			if n := strings.Count(got, want); n != 1 {
				t.Errorf("%s (delta check %v, same head %v, local check %v) says %d times, want once: %s",
					r.name, r.data.DeltaCheck, r.data.SameHead, r.data.LocalCheck, n, want)
			}
		}
	}
}
