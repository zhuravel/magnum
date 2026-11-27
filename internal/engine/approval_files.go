package engine

// The words of a refusal fixed for the head (refusesForGood), which the
// status comment's line (approvalLine) and the review's (reviewApprovalText)
// say in one function (heldText): every class the head's files hit, each
// with its files (DECISIONS "Magnum names the files that hold an approval
// back"). A colleague's PR changed devops/terraform/CLAUDE.md and its own
// terraform workflow; the line said only that the PR changes the
// instructions or configuration of the AI review agents, and the operator
// took the workflow for the reason. Now the line names both files, each
// with its class, from the refusal's record (AutoApproveRefused.Classes):
// the paths are the PR's own and public on the PR, put in code spans
// (fileSpan) so that nothing of theirs renders, and a record an older build
// wrote (no classes) says the class's words alone, as before. Once the
// login approved the head in person the status comment keeps the same
// clause in the past tense (approvedText), so the reason stays on the PR.

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/zhuravel/magnum/internal/textx"
)

// heldText is the line on why a refusal of class p, fixed for the head
// (refusesForGood), holds back the approval as login, with the head's files
// of each class it hit (classes, from the refusal; none says the class's
// words): "Not approved as alice: the PR changes `CLAUDE.md` (instructions
// for AI review agents) and `.github/workflows/ci.yml` (its own CI
// workflows), so alice must review and approve it in person."; with no
// login (only the judge's own approval is refused) "Not approved: " and
// the same clause, "a person" in place of the login. "" for any other
// class.
func heldText(p publicRefusal, classes []RefusedClass, login string) string {
	what := changedClause(p, classes)
	switch {
	case !refusesForGood(p) || what == "":
		return ""
	case login == "":
		return "Not approved: the PR changes " + what + ", so a person must review and approve it."
	}
	return "Not approved as " + login + ": the PR changes " + what + ", so " + login + " must review and approve it in person."
}

// approvedText is the status comment's line once login approved the head
// in person, of a refusal of class p fixed for the head, with the same
// clause as heldText's: "alice approved it in person: Magnum does not
// approve a PR that changes `.github/workflows/ci.yml` (its own CI
// workflows)."; "" for any other class.
func approvedText(p publicRefusal, classes []RefusedClass, login string) string {
	what := changedClause(p, classes)
	if !refusesForGood(p) || what == "" || login == "" {
		return ""
	}
	return login + " approved it in person: Magnum does not approve a PR that changes " + what + "."
}

// changedClause is what the PR changes that a refusal of class p holds back
// for good, after "the PR changes": the files of each of classes with its
// class's label, joined by "and" (classClause), else the class's own words
// ("its own CI workflows or actions"); "" for any other class.
func changedClause(p publicRefusal, classes []RefusedClass) string {
	var parts []string
	for _, c := range classes {
		if s := classClause(c); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, " and ")
	}
	switch p {
	case publicWorkflows:
		return "its own CI workflows or actions"
	case publicAgentConfig:
		return "the instructions or configuration of the AI review agents"
	case publicTooManyFiles:
		return "more files than Magnum can check"
	}
	return ""
}

// classClause is class c's files and its label: "`a.yml`, `b.yml`,
// `c.yml` and 1 more (its own CI workflows)". A file fileSpan cannot show
// counts with More; with none shown, the count alone ("2 files"). "" for a
// class without files or words.
func classClause(c RefusedClass) string {
	var shown []string
	hidden := c.More
	for _, f := range c.Files {
		if s, ok := fileSpan(f); ok {
			shown = append(shown, s)
		} else {
			hidden++
		}
	}
	label := classLabel(c, hidden)
	if label == "" || len(shown)+hidden == 0 {
		return ""
	}
	var files string
	switch {
	case len(shown) == 0:
		files = textx.Count(hidden, "file", "files")
	case hidden > 0:
		files = strings.Join(shown, ", ") + fmt.Sprintf(" and %d more", hidden)
	case len(shown) == 1:
		files = shown[0]
	default:
		files = strings.Join(shown[:len(shown)-1], ", ") + " and " + shown[len(shown)-1]
	}
	return files + " (" + label + ")"
}

// classLabel names class c after its files: the review agents' instruction
// files alone (agentInstructionFiles) are "instructions for AI review
// agents", any other file of their configuration widens it to
// "instructions or configuration"; workflows alone (.github/workflows/) are
// "its own CI workflows", a local action widens it to "workflows or
// actions". A file the line does not show (hidden) widens it too. "" for a
// class with no files to name.
func classLabel(c RefusedClass, hidden int) string {
	all := func(is func(string) bool) bool {
		return hidden == 0 && !slices.ContainsFunc(c.Files, func(f string) bool { return !is(f) })
	}
	switch publicRefusal(c.Class) {
	case publicAgentConfig:
		if all(isInstructionFile) {
			return "instructions for AI review agents"
		}
		return "instructions or configuration for AI review agents"
	case publicWorkflows:
		if all(func(f string) bool { return strings.HasPrefix(strings.ToLower(f), ".github/workflows/") }) {
			return "its own CI workflows"
		}
		return "its own CI workflows or actions"
	}
	return ""
}

// isInstructionFile reports whether p is one of the review agents'
// instruction files (agentInstructionFiles) at any depth, in any case.
func isInstructionFile(p string) bool {
	base := path.Base(p)
	return slices.ContainsFunc(agentInstructionFiles, func(f string) bool { return strings.EqualFold(base, f) })
}

// fileSpan is p, a path the PR chose, as a Markdown code span on one line,
// so that nothing of it renders on GitHub (no link, mention, emphasis or
// HTML): its control, format and separator characters spaces, between
// backtick runs one longer than its longest (a backtick of its own stays,
// as CommonMark reads it), padded with a space where it starts or ends
// with a backtick or a space. false for a path of spaces alone, or one
// with "<!--", which starts magnum's own markers in a review's body and
// in the status comment: the line counts it among the files it does not
// show.
func fileSpan(p string) (string, bool) {
	p = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, p)
	if strings.TrimSpace(p) == "" || strings.Contains(p, "<!--") {
		return "", false
	}
	longest, run := 0, 0
	for _, r := range p {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	if strings.HasPrefix(p, "`") || strings.HasSuffix(p, "`") || strings.HasPrefix(p, " ") || strings.HasSuffix(p, " ") {
		p = " " + p + " "
	}
	fence := strings.Repeat("`", longest+1)
	return fence + p + fence, true
}
