package main

import (
	"bytes"
	"strings"
	"testing"
)

// guardArgs are the call guard's arguments for example/app#12.
const guardArgs = "factory call-guard --pr example/app#12 --bin /opt/magnum/bin/magnum --dir /data/calls/example/app/pr-12"

// The binary takes `factory call-guard` before its CLI: no config, no
// registry; it lets a tool call of its rule through with exit 0 and nothing
// printed (its --decide's dry run, which needs no answer), and refuses any
// other with exit 2 (Claude's refusal) and why on stderr, which the agent
// reads.
func TestTheBinaryRunsTheCallGuardBeforeItsCLI(t *testing.T) {
	decide := `{"tool_name":"Bash","tool_input":{"command":"/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' --dry-run"}}`
	out, errOut, code, _ := runMain(t, guardArgs, nil, decide)
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("call-guard on its --decide's dry run: exit %d, stdout %q, stderr %q; want 0 and nothing printed", code, out, errOut)
	}

	push := `{"tool_name":"Bash","tool_input":{"command":"git push"}}`
	out, errOut, code, _ = runMain(t, guardArgs, nil, push)
	if code != 2 || out != "" || !strings.Contains(errOut, "--decide") {
		t.Fatalf("call-guard on git push: exit %d, stdout %q, stderr %q; want 2 and the one command it may run", code, out, errOut)
	}
}

// A guard it cannot read refuses: no rule, an argument it does not take, a
// tool call that is no JSON or past its bound.
func TestTheCallGuardFailsClosed(t *testing.T) {
	read := `{"tool_name":"Read","tool_input":{"file_path":"/data/calls/example/app/pr-12/calls.json"}}`
	rule := []string{"--pr", "example/app#12", "--bin", "/opt/magnum/bin/magnum", "--dir", "/data/calls/example/app/pr-12"}
	for name, c := range map[string]struct {
		args  []string
		stdin string
	}{
		"no rule":             {nil, read},
		"no folder":           {rule[:4], read},
		"an unknown argument": {append(append([]string(nil), rule...), "--allow-all"), read},
		"a stray argument":    {append(append([]string(nil), rule...), "x"), read},
		"no JSON":             {rule, "Read"},
		"past its bound":      {rule, `{"tool_name":"Read","tool_input":{"file_path":"` + strings.Repeat("a", callGuardMax) + `"}}`},
	} {
		var stderr bytes.Buffer
		if code := callGuard(c.args, strings.NewReader(c.stdin), &stderr); code != 2 || stderr.Len() == 0 {
			t.Errorf("%s: exit %d, stderr %q; want 2 and why", name, code, stderr.String())
		}
	}
	var stderr bytes.Buffer
	if code := guarded(callGuard, rule, strings.NewReader(read), &stderr); code != 0 {
		t.Fatalf("a read of its folder: exit %d (%s), want 0", code, stderr.String())
	}
	stderr.Reset()
	if code := guarded(callGuard, rule, panicReader{}, &stderr); code != 2 || !strings.Contains(stderr.String(), "refused") {
		t.Fatalf("a guard that panics: exit %d, stderr %q; want 2 and why", code, stderr.String())
	}
}

// With --record, the guard keeps the operator's answer to the liaison's
// question (its PostToolUse hook), and a post the question showed goes
// through once on its "Post it"; without an answer the same post is
// refused.
func TestTheCallGuardRecordsTheAnswerAPostWaitsFor(t *testing.T) {
	dir := t.TempDir()
	rule := []string{"--pr", "example/app#12", "--bin", "/opt/magnum/bin/magnum", "--dir", dir}
	decide := `{"tool_name":"Bash","tool_input":{"command":"/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.'"}}`
	var stderr bytes.Buffer
	if code := callGuard(rule, strings.NewReader(decide), &stderr); code != 2 || !strings.Contains(stderr.String(), "Post it") {
		t.Fatalf("a post with no answer: exit %d, stderr %q; want 2 and how to ask", code, stderr.String())
	}
	question := `{"questions":[{"question":"Post this?\n1234=Yes.","header":"Post?","options":[{"label":"Not yet"},{"label":"Post it"}],"multiSelect":false}]}`
	stderr.Reset()
	if code := callGuard(rule, strings.NewReader(`{"tool_name":"AskUserQuestion","tool_input":`+question+`}`), &stderr); code != 0 {
		t.Fatalf("the question: exit %d (%s), want 0", code, stderr.String())
	}
	answer := `{"hook_event_name":"PostToolUse","tool_name":"AskUserQuestion","tool_input":` + question +
		`,"tool_response":{"answers":{"Post this?\n1234=Yes.":"Post it"}}}`
	stderr.Reset()
	if code := callGuard(append([]string{"--record"}, rule...), strings.NewReader(answer), &stderr); code != 0 {
		t.Fatalf("call-guard --record of the answer: exit %d (%s), want 0", code, stderr.String())
	}
	stderr.Reset()
	if code := callGuard(rule, strings.NewReader(decide), &stderr); code != 0 {
		t.Fatalf("the post after Post it: exit %d (%s), want 0", code, stderr.String())
	}
	stderr.Reset()
	if code := callGuard(rule, strings.NewReader(decide), &stderr); code != 2 {
		t.Fatalf("a second post on one answer: exit %d, want 2", code)
	}
	stderr.Reset()
	if code := callGuard(append([]string{"--record"}, rule...), strings.NewReader(`{"tool_name":"AskUserQuestion"}`), &stderr); code != 2 ||
		stderr.Len() == 0 {
		t.Fatalf("call-guard --record of no answer: exit %d, stderr %q; want 2 and why", code, stderr.String())
	}
}

// panicReader panics on its first read, as a crash in the guard would.
type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("the guard crashed") }
