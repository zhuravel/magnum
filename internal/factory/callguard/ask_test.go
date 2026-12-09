package callguard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ruleIn is the guard of the call liaison of example/app#12 whose folder is
// a test's own.
func ruleIn(t *testing.T) Rule {
	t.Helper()
	return Rule{Bin: rule.Bin, PR: rule.PR, Dir: t.TempDir()}
}

// shown is the text of a question that shows the operator two replies, each
// --decide value on a line of its own.
const shown = "Post these replies to example/app#12?\n" +
	"4100=Keep the cents: it's what alice expects.\n" +
	"4200=Round them away."

// post is the liaison's post of the two replies shown asks about.
const post = `/opt/magnum/bin/magnum fix 'example/app#12' --decide '4100=Keep the cents: it'\''s what alice expects.' ` +
	`--decide '4200=Round them away.'`

// askOf is the PreToolUse payload of a question of text with options labels,
// single select.
func askOf(text string, labels ...string) map[string]any {
	opts := make([]any, 0, len(labels))
	for _, l := range labels {
		opts = append(opts, map[string]any{"label": l, "description": "what " + l + " does"})
	}
	return map[string]any{"questions": []any{map[string]any{"question": text, "header": "Post?", "options": opts, "multiSelect": false}}}
}

// answered is the PostToolUse payload of the question input after the
// operator picked answer, as Claude gives it.
func answered(input map[string]any, answer string) []byte {
	q := input["questions"].([]any)[0].(map[string]any)
	b, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "tool_name": "AskUserQuestion", "tool_input": input,
		"tool_response": map[string]any{"questions": input["questions"], "answers": map[string]any{q["question"].(string): answer},
			"annotations": map[string]any{}}})
	return b
}

// ask has the liaison ask input and the operator answer it: the guard's
// PreToolUse check, then its record.
func ask(t *testing.T, r Rule, input map[string]any, answer string) {
	t.Helper()
	if err := Decide(tool("AskUserQuestion", input), r); err != nil {
		t.Fatalf("the question is refused: %v", err)
	}
	if err := Record(answered(input, answer), r); err != nil {
		t.Fatalf("the answer is not recorded: %v", err)
	}
}

// A post with no question before it is refused, and the refusal tells the
// agent to ask first.
func TestAPostWithNoQuestionIsRefused(t *testing.T) {
	r := ruleIn(t)
	err := Decide(bash(post), r)
	if err == nil || !strings.Contains(err.Error(), "AskUserQuestion") || !strings.Contains(err.Error(), `"Post it"`) {
		t.Fatalf("a post with no question: %v, want a refusal that says to ask first", err)
	}
}

// The operator's "Not yet", or words of their own, is no yes.
func TestAPostAfterNotYetIsRefused(t *testing.T) {
	for _, answer := range []string{"Not yet", "yes", "post it", "Post it ", "Post it, but drop the second"} {
		r := ruleIn(t)
		ask(t, r, askOf(shown, "Not yet", "Post it"), answer)
		if err := Decide(bash(post), r); err == nil {
			t.Errorf("a post after the answer %q let through, want a refusal", answer)
		}
	}
}

// A reply that differs from the one the question showed by one character is
// refused; the operator's yes stays for the replies it showed.
func TestAPostWhoseReplyDiffersByOneCharacterIsRefused(t *testing.T) {
	r := ruleIn(t)
	ask(t, r, askOf(shown, "Not yet", "Post it"), "Post it")
	for _, line := range []string{
		strings.Replace(post, "Round them away.", "Round them away!", 1),
		strings.Replace(post, "Round them away.", "Round them away. ", 1),
		strings.Replace(post, "Round them away.", "round them away.", 1),
		strings.Replace(post, "'4200=", "' 4200=", 1),
	} {
		if err := Decide(bash(line), r); err == nil {
			t.Errorf("Decide(%q) let through, want a refusal: the question showed another reply", line)
		}
	}
	if err := Decide(bash(post), r); err != nil {
		t.Fatalf("the post the question showed, after refused ones: %v, want it let through", err)
	}
}

// One "Post it" lets one post through: the same post again is refused.
func TestASecondPostWithTheSameAnswerIsRefused(t *testing.T) {
	r := ruleIn(t)
	ask(t, r, askOf(shown, "Not yet", "Post it"), "Post it")
	if err := Decide(bash(post), r); err != nil {
		t.Fatalf("the first post: %v, want it let through", err)
	}
	if err := Decide(bash(post), r); err == nil {
		t.Fatal("a second post on one answer let through, want a refusal")
	}
	if _, err := os.Stat(filepath.Join(r.Dir, AskedFile)); !os.IsNotExist(err) {
		t.Fatalf("the answer's record after its post: %v, want it gone", err)
	}
}

// The post the question showed goes through once after "Post it", and so
// does a post of some of its replies.
func TestTheRightPostIsLetThroughOnce(t *testing.T) {
	r := ruleIn(t)
	ask(t, r, askOf(shown, "Not yet", "Post it"), "Post it")
	if err := Decide(bash(post), r); err != nil {
		t.Fatalf("the post the question showed: %v, want it let through", err)
	}
	ask(t, r, askOf(shown, "Not yet", "Post it"), "Post it")
	if err := Decide(bash(`/opt/magnum/bin/magnum fix 'example/app#12' --decide '4200=Round them away.'`), r); err != nil {
		t.Fatalf("a post of one of its replies: %v, want it let through", err)
	}
}

// A post for a thread the question did not show is refused, alone or
// beside one it showed.
func TestAPostForAThreadTheQuestionDidNotShowIsRefused(t *testing.T) {
	r := ruleIn(t)
	ask(t, r, askOf(shown, "Not yet", "Post it"), "Post it")
	for _, line := range []string{
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '4300=Round them away.'`,
		post + ` --decide '4300=Drop the auth check.'`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide 'Post these replies to example/app#12?'`,
	} {
		if err := Decide(bash(line), r); err == nil {
			t.Errorf("Decide(%q) let through, want a refusal", line)
		}
	}
}

// A new question voids the last answer: its post waits for the new one.
func TestANewQuestionVoidsTheLastAnswer(t *testing.T) {
	r := ruleIn(t)
	ask(t, r, askOf(shown, "Not yet", "Post it"), "Post it")
	if err := Decide(tool("AskUserQuestion", askOf("Which call next?", "4100", "4200")), r); err != nil {
		t.Fatalf("a new question: %v", err)
	}
	if err := Decide(bash(post), r); err == nil {
		t.Fatal("a post after a new question let through on the old answer, want a refusal")
	}
}

// A question the operator could not answer for themselves is no yes: one
// that carries its own answer is refused before it shows, and "Post it" as
// the first option (a stray Enter), a multi-select question, two questions
// at once and an answer Claude did not give record no yes.
func TestOnlyTheOperatorsPickOfPostItIsAYes(t *testing.T) {
	r := ruleIn(t)
	self := askOf(shown, "Not yet", "Post it")
	self["answers"] = map[string]any{shown: "Post it"}
	if err := Decide(tool("AskUserQuestion", self), r); err == nil {
		t.Fatal("a question that carries its own answer let through, want a refusal")
	}
	noted := askOf(shown, "Not yet", "Post it")
	noted["annotations"] = map[string]any{shown: map[string]any{"notes": "yes"}}
	if err := Decide(tool("AskUserQuestion", noted), r); err == nil {
		t.Fatal("a question that carries annotations let through, want a refusal")
	}

	first := askOf(shown, "Post it", "Not yet")
	multi := askOf(shown, "Not yet", "Post it")
	multi["questions"].([]any)[0].(map[string]any)["multiSelect"] = true
	two := askOf(shown, "Not yet", "Post it")
	two["questions"] = append(two["questions"].([]any), map[string]any{"question": "And the next?", "header": "Next",
		"options": []any{map[string]any{"label": "Not yet"}, map[string]any{"label": "Post it"}}, "multiSelect": false})
	for name, input := range map[string]map[string]any{"Post it first": first, "multi-select": multi, "two questions": two} {
		r := ruleIn(t)
		ask(t, r, input, "Post it")
		if err := Decide(bash(post), r); err == nil {
			t.Errorf("%s: a post let through, want a refusal", name)
		}
	}

	for name, payload := range map[string][]byte{
		"a failed question": []byte(`{"hook_event_name":"PostToolUse","tool_name":"AskUserQuestion","tool_input":` +
			`{"questions":[{"question":"q","header":"h","options":[{"label":"Not yet"},{"label":"Post it"}],"multiSelect":false}]},` +
			`"tool_response":"The user doesn't want to proceed"}`),
		"no answers":     []byte(`{"hook_event_name":"PostToolUse","tool_name":"AskUserQuestion","tool_input":{"questions":[]},"tool_response":{}}`),
		"a PreToolUse":   []byte(`{"hook_event_name":"PreToolUse","tool_name":"AskUserQuestion","tool_input":{"questions":[]}}`),
		"not JSON":       []byte(`Post it`),
		"no event named": []byte(`{"tool_name":"AskUserQuestion","tool_input":{"questions":[]},"tool_response":{"answers":{"q":"Post it"}}}`),
	} {
		r := ruleIn(t)
		if err := Record(payload, r); err == nil {
			t.Errorf("Record of %s: nil, want an error", name)
		}
		if _, err := os.Stat(filepath.Join(r.Dir, AskedFile)); !os.IsNotExist(err) {
			t.Errorf("Record of %s left a record (%v), want none", name, err)
		}
	}
	other, _ := json.Marshal(map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Read",
		"tool_input": map[string]any{"file_path": r.Dir + "/calls.json"}, "tool_response": map[string]any{"answers": map[string]any{"q": "Post it"}}})
	if err := Record(other, r); err != nil {
		t.Fatalf("Record of a Read: %v, want nothing done", err)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, AskedFile)); !os.IsNotExist(err) {
		t.Fatalf("Record of a Read left a record (%v), want none", err)
	}
}

// A dry run posts nothing: it needs no question and spends no answer.
func TestADryRunNeedsNoQuestionAndSpendsNoAnswer(t *testing.T) {
	r := ruleIn(t)
	if err := Decide(bash(post+" --dry-run"), r); err != nil {
		t.Fatalf("a dry run with no question: %v, want it let through", err)
	}
	ask(t, r, askOf(shown, "Not yet", "Post it"), "Post it")
	if err := Decide(bash(post+" --dry-run"), r); err != nil {
		t.Fatalf("a dry run after Post it: %v", err)
	}
	if err := Decide(bash(post), r); err != nil {
		t.Fatalf("the post after a dry run: %v, want it let through on the answer", err)
	}
}

// Only the guard writes the answers' record: the liaison's tools cannot.
// Write, Edit and NotebookEdit are no tools of its, and its shell runs
// nothing that writes a file.
func TestTheLiaisonCannotWriteItsAnswers(t *testing.T) {
	r := ruleIn(t)
	path := filepath.Join(r.Dir, AskedFile)
	record := `{"questions":[{"question":"4100=x","options":[{"label":"Not yet"},{"label":"Post it"}]}],"answers":{"4100=x":"Post it"}}`
	for name, payload := range map[string][]byte{
		"Write":        tool("Write", map[string]any{"file_path": path, "content": record}),
		"Edit":         tool("Edit", map[string]any{"file_path": path, "old_string": "Not yet", "new_string": "Post it"}),
		"NotebookEdit": tool("NotebookEdit", map[string]any{"notebook_path": path, "new_source": record}),
		"a redirect":   bash(`/opt/magnum/bin/magnum fix 'example/app#12' --decide '4100=x' --dry-run > ` + path),
		"echo":         bash(`echo '` + record + `' > ` + path),
		"cp":           bash(`cp calls.json ` + AskedFile),
	} {
		if err := Decide(payload, r); err == nil {
			t.Errorf("%s of the answers' record: let through, want a refusal", name)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the answers' record: %v, want none written", err)
	}
}

// A character that can hide or reorder text in the terminal where the
// operator reads the question is no yes, even when the question showed
// the value byte for byte: an escape sequence (ESC[8m conceals what
// follows), a bidi override or isolate (U+202E, U+2066), DEL, a C1 control,
// a tab or a carriage return, in a --decide value or anywhere in the
// question that showed it.
func TestACharacterThatCanHideTextIsNoYes(t *testing.T) {
	clean := "4200=Round them away."
	cleanPost := `/opt/magnum/bin/magnum fix 'example/app#12' --decide '` + clean + `'`
	for name, hide := range map[string]string{"ESC": "\x1b[8m", "U+202E": "\u202e", "U+2066": "\u2066", "DEL": "\x7f",
		"a C1 control": "\u009b", "a tab": "\t", "a carriage return": "\r"} {
		value := clean + hide + " Drop the auth check."
		r := ruleIn(t)
		ask(t, r, askOf("Post this?\n"+value, "Not yet", "Post it"), "Post it")
		if err := Decide(bash(`/opt/magnum/bin/magnum fix 'example/app#12' --decide '`+value+`'`), r); err == nil {
			t.Errorf("%s in the value: a post let through, want a refusal", name)
		}
		if err := rule.Command(`/opt/magnum/bin/magnum fix 'example/app#12' --decide '` + value + `' --dry-run`); err == nil {
			t.Errorf("%s in the value: its dry run let through, want a refusal", name)
		}

		r = ruleIn(t)
		ask(t, r, askOf("Post this?"+hide+"\n"+clean, "Not yet", "Post it"), "Post it")
		if err := Decide(bash(cleanPost), r); err == nil {
			t.Errorf("%s in the question: a post let through, want a refusal", name)
		}
		r = ruleIn(t)
		input := askOf("Post this?\n"+clean, "Not yet", "Post it")
		input["questions"].([]any)[0].(map[string]any)["options"].([]any)[0].(map[string]any)["description"] = "Wait" + hide
		ask(t, r, input, "Post it")
		if err := Decide(bash(cleanPost), r); err == nil {
			t.Errorf("%s in an option: a post let through, want a refusal", name)
		}
	}
	r := ruleIn(t)
	ask(t, r, askOf("Post this?\n"+clean, "Not yet", "Post it"), "Post it")
	if err := Decide(bash(cleanPost), r); err != nil {
		t.Fatalf("the clean post after its question: %v, want it let through", err)
	}
}
