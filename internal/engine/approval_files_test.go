package engine

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// terraformFiles are the files of a PR like the colleague's that changed
// the terraform scripts' CLAUDE.md and their workflow, beside an
// application file.
var terraformFiles = []string{"app/models/order.rb", "devops/terraform/CLAUDE.md", ".github/workflows/terraform-scripts.yml"}

// The lines on terraformFiles, as alice and with no login.
const (
	aliceTerraform = "Not approved as alice: the PR changes `devops/terraform/CLAUDE.md` (instructions for AI review agents) and " +
		"`.github/workflows/terraform-scripts.yml` (its own CI workflows), so alice must review and approve it in person."
	personTerraform = "Not approved: the PR changes `devops/terraform/CLAUDE.md` (instructions for AI review agents) and " +
		"`.github/workflows/terraform-scripts.yml` (its own CI workflows), so a person must review and approve it."
)

// refusalRecord is PR #2's refusal record as auto-approval wrote it.
func (h *harness) refusalRecord() AutoApproveRefused {
	h.t.Helper()
	r, ok := ParseAutoApproveRefused(mustKV(h.t, h, KVPRAutoApproveRefused(h.pr(2).ID)))
	if !ok {
		h.t.Fatal("#2 has no refusal record")
	}
	return r
}

// A colleague's PR changed devops/terraform/CLAUDE.md and its own terraform
// workflow; the record held the first class alone, and the status comment
// said only that the PR changes the agents' configuration, so the operator
// took the workflow for the reason. The record now holds every class the
// head's files hit, each with its files, and both lines name each file with
// its class, in one function's words; with no login, the review's line says
// that a person must approve. The card keeps the first class's words.
func TestBothLinesNameEveryClassAndItsFiles(t *testing.T) {
	storetest.Parallel(t)
	t.Run("as alice", func(t *testing.T) {
		h, _ := newAutoHarness(t, approvesAsAlice)
		h.reviewedAnn(prSpec{head: "b1", files: terraformFiles})
		rec := h.refusalRecord()
		want := []RefusedClass{
			{Class: string(publicAgentConfig), Files: []string{"devops/terraform/CLAUDE.md"}},
			{Class: string(publicWorkflows), Files: []string{".github/workflows/terraform-scripts.yml"}},
		}
		if rec.Public != string(publicAgentConfig) || !reflect.DeepEqual(rec.Classes, want) {
			t.Fatalf("record = %+v, want the class %s and %+v", rec, publicAgentConfig, want)
		}
		if !strings.Contains(rec.Reason, "(devops/terraform/CLAUDE.md)") || strings.Contains(rec.Reason, "workflows") {
			t.Fatalf("the card's reason %q, want the first class's words as before", rec.Reason)
		}
		if got := h.approvalLineNow(); got != aliceTerraform {
			t.Fatalf("status comment's line = %q\nwant %q", got, aliceTerraform)
		}
		if got := h.bodyLine(); got != aliceTerraform {
			t.Fatalf("review's line = %q\nwant %q", got, aliceTerraform)
		}
	})
	t.Run("with no login", func(t *testing.T) {
		h := judgeApprovesHarness(t)
		in := roundOf(t, h, prSpec{n: 2, head: "b1", files: terraformFiles}, false)
		clean := resultSummary(t, "b1", map[string]any{"verdict": store.VerdictClean, "findings": map[string]int{}})
		if in.ApprovalLine == nil {
			t.Fatal("no line for the round")
		}
		if got := in.ApprovalLine("b1", clean); got != personTerraform {
			t.Fatalf("review's line = %q\nwant %q", got, personTerraform)
		}
	})
}

// A class with more files than the line names names the first three by
// their paths and counts the rest; the files it does not show may be of
// any kind of the class, so its label is the whole class's. The record
// keeps the three and the count, never the whole list.
func TestFourWorkflowFilesNameThreeAndCountTheRest(t *testing.T) {
	h, _ := newAutoHarness(t, approvesAsAlice)
	h.reviewedAnn(prSpec{head: "b1", files: []string{".github/workflows/d.yml", ".github/workflows/b.yml", "app/models/order.rb",
		".github/workflows/a.yml", ".github/workflows/c.yml"}})
	want := "Not approved as alice: the PR changes `.github/workflows/a.yml`, `.github/workflows/b.yml`, `.github/workflows/c.yml` " +
		"and 1 more (its own CI workflows or actions), so alice must review and approve it in person."
	if got := h.approvalLineNow(); got != want {
		t.Fatalf("status comment's line = %q\nwant %q", got, want)
	}
	if got := h.bodyLine(); got != want {
		t.Fatalf("review's line = %q\nwant %q", got, want)
	}
	rec := h.refusalRecord()
	if len(rec.Classes) != 1 || len(rec.Classes[0].Files) != maxClassFiles || rec.Classes[0].More != 1 {
		t.Fatalf("record's classes = %+v, want three files and one more", rec.Classes)
	}
}

// The paths are the PR's own: each goes in a code span that nothing of it
// breaks out of (a backtick of its own gets a longer fence, a newline is a
// space), so no emphasis, link, mention or HTML of the PR's renders in a
// comment of magnum's, and a path with "<!--", which starts magnum's own
// markers, is counted, never shown.
func TestAPathWithABacktickOrMarkdownIsCleaned(t *testing.T) {
	h, _ := newAutoHarness(t, approvesAsAlice)
	h.reviewedAnn(prSpec{head: "b1", files: []string{
		".github/workflows/de`ploy.yml",
		".github/workflows/**[x](https://example.com)** @alice.yml",
		".github/workflows/x\n- [ ] y.yml",
	}})
	want := "Not approved as alice: the PR changes `.github/workflows/**[x](https://example.com)** @alice.yml`, " +
		"``.github/workflows/de`ploy.yml`` and `.github/workflows/x - [ ] y.yml` (its own CI workflows), " +
		"so alice must review and approve it in person."
	if got := h.approvalLineNow(); got != want {
		t.Fatalf("status comment's line = %q\nwant %q", got, want)
	}
	if got := h.bodyLine(); got != want {
		t.Fatalf("review's line = %q\nwant %q", got, want)
	}

	for _, tc := range []struct {
		path string
		want string
		ok   bool
	}{
		{"CLAUDE.md", "`CLAUDE.md`", true},
		{"a``b", "```a``b```", true},
		{"`a", "`` `a ``", true},
		{"a`", "`` a` ``", true},
		{" a ", "`  a  `", true},
		{"a\tb\u202ec d", "`a b c d`", true},
		{"docs/<!-- magnum:footer -->/CLAUDE.md", "", false},
		{" \n ", "", false},
	} {
		got, ok := fileSpan(tc.path)
		if got != tc.want || ok != tc.ok {
			t.Errorf("fileSpan(%q) = %q, %v; want %q, %v", tc.path, got, ok, tc.want, tc.ok)
		}
	}
	hidden := RefusedClass{Class: string(publicWorkflows), Files: []string{".github/workflows/<!-- magnum:footer -->.yml", ".github/workflows/a.yml"}}
	if got, want := classClause(hidden), "`.github/workflows/a.yml` and 1 more (its own CI workflows or actions)"; got != want {
		t.Errorf("classClause = %q, want %q", got, want)
	}
	hidden.Files = hidden.Files[:1]
	if got, want := classClause(hidden), "1 file (its own CI workflows or actions)"; got != want {
		t.Errorf("classClause = %q, want %q", got, want)
	}
}

// A record an older build wrote (one class, its one file in the card's
// reason, no list of classes) says the class's words, as that build's
// status comment did: the card's reason never reaches GitHub. Once the
// daemon restarts on this build, its next pass gives the record the files,
// with no second event, and the line names them.
func TestAnOlderBuildsRecordSaysTheClassWordsUntilItGainsItsFiles(t *testing.T) {
	h, _ := newAutoHarness(t, approvesAsAlice)
	h.reviewedFor(prSpec{head: "b1", files: []string{"app/models/order.rb", "devops/terraform/CLAUDE.md"}})
	h.wantRefused(2, "(devops/terraform/CLAUDE.md)")
	key := KVPRAutoApproveRefused(h.pr(2).ID)
	rec := h.refusalRecord()
	rec.Classes = nil
	b, _ := json.Marshal(rec)
	h.e.setKV(h.ctx, key, string(b))
	h.advance(statusEvery)
	h.e.noteStatusComments(h.ctx)
	h.wantApprovalLine(aliceAgentConfigClass)

	h.e = New(h.d) // the daemon restarts on this build
	h.startup()
	h.flush()
	h.flush()
	if got := h.refusalRecord(); len(got.Classes) != 1 || got.Reason != rec.Reason || !got.At.Equal(rec.At) {
		t.Fatalf("record = %+v, want %q with its files", got, rec.Reason)
	}
	h.wantRefused(2, "(devops/terraform/CLAUDE.md)") // one event still
	h.wantApprovalLine("Not approved as alice: the PR changes `devops/terraform/CLAUDE.md` (instructions for AI review agents), so " +
		"alice must review and approve it in person.")
}
