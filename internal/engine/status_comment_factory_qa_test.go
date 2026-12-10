package engine

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/prstatus"
)

// Each staging env that has a QA result gets one more row right after its
// Staging row, "QA · <env>", saying the state in fixed words and only the
// counts that matter to it: passed its checks, failed the checks that failed
// and the bugs, blocked that the operator is needed and the checks it could
// not run. A count of 0 is left out, a state outside the words reads "not
// known" alone, and no row carries a link, a path or a name of a check.
func TestTheFactoryPartShowsEachEnvsQAResultInFixedWords(t *testing.T) {
	for _, c := range []struct {
		name string
		qa   prstatus.StagingQA
		want string
	}{
		{"passed with its checks", prstatus.StagingQA{State: prstatus.QAPassed, Checks: 9, Pass: 9}, "passed 9/9 checks"},
		{"passed with some left over", prstatus.StagingQA{State: prstatus.QAPassed, Checks: 9, Pass: 7, Blocked: 2}, "passed 7/9 checks"},
		{"passed one check", prstatus.StagingQA{State: prstatus.QAPassed, Checks: 1, Pass: 1}, "passed 1/1 check"},
		{"passed with no count", prstatus.StagingQA{State: prstatus.QAPassed}, "passed"},
		{"failed with its checks and bugs", prstatus.StagingQA{State: prstatus.QAFailed, Checks: 9, Pass: 7, Fail: 2, Bugs: 3}, "failed: 2 of 9 checks, 3 bugs"},
		{"failed with one of one", prstatus.StagingQA{State: prstatus.QAFailed, Checks: 1, Fail: 1, Bugs: 1}, "failed: 1 of 1 check, 1 bug"},
		{"failed with bugs only", prstatus.StagingQA{State: prstatus.QAFailed, Checks: 9, Pass: 9, Bugs: 2}, "failed: 2 bugs"},
		{"failed with checks only", prstatus.StagingQA{State: prstatus.QAFailed, Checks: 9, Pass: 8, Fail: 1}, "failed: 1 of 9 checks"},
		{"failed with the checks not counted", prstatus.StagingQA{State: prstatus.QAFailed, Fail: 2, Bugs: 1}, "failed: 2 checks, 1 bug"},
		{"failed with nothing counted", prstatus.StagingQA{State: prstatus.QAFailed, Checks: 9, Pass: 9}, "failed"},
		{"blocked with its checks", prstatus.StagingQA{State: prstatus.QABlocked, Checks: 9, Pass: 7, Blocked: 2}, "needs the operator, 2 of 9 checks blocked"},
		{"blocked with none counted", prstatus.StagingQA{State: prstatus.QABlocked, Checks: 9, Pass: 9, Bugs: 4}, "needs the operator"},
		{"blocked with the checks not counted", prstatus.StagingQA{State: prstatus.QABlocked, Blocked: 1}, "needs the operator, 1 check blocked"},
		{"walking", prstatus.StagingQA{State: prstatus.QAWalking, Checks: 9, Pass: 4}, "walking"},
		{"waiting", prstatus.StagingQA{State: prstatus.QAWaiting}, "waiting"},
		{"accepted", prstatus.StagingQA{State: prstatus.QAAccepted, Checks: 9, Pass: 7, Fail: 2, Bugs: 2}, "accepted by the operator"},
		{"skipped", prstatus.StagingQA{State: prstatus.QASkipped}, "skipped"},
		{"a word outside the states", prstatus.StagingQA{State: "@alice", Checks: 9, Pass: 9}, factoryUnknown},
		{"a blank state", prstatus.StagingQA{Checks: 9, Pass: 9}, factoryUnknown},
	} {
		s := factoryStatus()
		s.Stagings = []prstatus.Staging{{Env: "bart", State: prstatus.StagingDeployed, QA: &c.qa}}
		s.Staging = s.Stagings[0]
		want := "\n| Staging · bart | deployed |\n| QA · bart | " + c.want + " |\n\nNow: "
		if got := factoryText(s, "", factoryNow); !strings.Contains(got, want) {
			t.Errorf("%s: factory part:\n%s\nwant the rows:%s", c.name, got, want)
		}
	}
}

// The QA row follows its own env's Staging row, in the status's order; an env
// without a result has no QA row, and an env that is no slug has the row
// without its name, as its Staging row does.
func TestEachStagingEnvsQARowFollowsItsStagingRow(t *testing.T) {
	s := factoryStatus()
	s.Stagings = []prstatus.Staging{
		{Env: "void", State: prstatus.StagingNone},
		{Env: "bart", State: prstatus.StagingDeployed, QA: &prstatus.StagingQA{State: prstatus.QAPassed, Checks: 9, Pass: 9}},
		{Env: "bastion", State: prstatus.StagingDeploying, QA: &prstatus.StagingQA{State: prstatus.QAWaiting}},
		{Env: "Qa Env", State: prstatus.StagingFailed, QA: &prstatus.StagingQA{State: prstatus.QABlocked, Checks: 4, Blocked: 4}},
		{Env: "last", State: prstatus.StagingDeployed},
	}
	want := "| Fix loop | running, cycle 2, 3 pushes, 7 threads answered |\n" +
		"| Staging · void | none |\n" +
		"| Staging · bart | deployed |\n" +
		"| QA · bart | passed 9/9 checks |\n" +
		"| Staging · bastion | deploying |\n" +
		"| QA · bastion | waiting |\n" +
		"| Staging | failed |\n" +
		"| QA | needs the operator, 4 of 4 checks blocked |\n" +
		"| Staging · last | deployed |\n" +
		"\n" +
		"Now: "
	if got := factoryText(s, "", factoryNow); !strings.Contains(got, want) {
		t.Fatalf("factory part:\n%s\nwant the rows:\n%s", got, want)
	}
}

// A status without a QA result keeps its rows as they were: no QA row for a
// status with Stagings, or for one without them.
func TestAStatusWithoutQAKeepsItsRows(t *testing.T) {
	s := factoryStatus()
	if got := factoryText(s, "", factoryNow); strings.Contains(got, "QA") {
		t.Errorf("a status without Stagings has a QA row:\n%s", got)
	}
	s.Stagings = []prstatus.Staging{{Env: "bart", State: prstatus.StagingDeployed}, {Env: "void", State: prstatus.StagingFailed}}
	got := factoryText(s, "", factoryNow)
	if strings.Contains(got, "QA") {
		t.Errorf("a status whose envs have no QA result has a QA row:\n%s", got)
	}
	if want := "| Staging · bart | deployed |\n| Staging · void | failed |\n\nNow: "; !strings.Contains(got, want) {
		t.Errorf("factory part:\n%s\nwant the rows:\n%s", got, want)
	}
}

// What the QA row says carries no link, no path and no markup, whatever
// the counts or the state: its words are the map's and numbers.
func TestAQARowCarriesOnlyItsWordsAndCounts(t *testing.T) {
	for _, state := range []prstatus.QAState{prstatus.QAWaiting, prstatus.QAWalking, prstatus.QAPassed, prstatus.QAFailed,
		prstatus.QABlocked, prstatus.QAAccepted, prstatus.QASkipped, "<b>bold</b>", "[link](https://example.com)", "@alice"} {
		got := factoryQA(prstatus.StagingQA{State: state, Checks: 9, Pass: 3, Fail: 3, Blocked: 3, Bugs: 3})
		for _, bad := range []string{"@", "<", "](", "http", "/Users", "`", "|"} {
			if strings.Contains(got, bad) {
				t.Errorf("state %q: the QA row %q carries %q", state, got, bad)
			}
		}
	}
}
