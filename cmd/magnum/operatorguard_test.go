package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The binary takes `operator-guard` before its CLI: a read of the evidence
// goes through with nothing printed, a shell is refused with exit 2.
func TestTheBinaryRunsTheOperatorGuardBeforeItsCLI(t *testing.T) {
	own := t.TempDir()
	file := filepath.Join(own, "failure.json")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, code, _ := runMain(t, "operator-guard --own "+own, nil, `{"tool_name":"Read","tool_input":{"file_path":"`+file+`"}}`)
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("a read of the evidence: exit %d, stdout %q, stderr %q; want 0 and nothing printed", code, out, errOut)
	}
	out, errOut, code, _ = runMain(t, "operator-guard --own "+own, nil, `{"tool_name":"Bash","tool_input":{"command":"true"}}`)
	if code != 2 || out != "" || !strings.Contains(errOut, "refused") {
		t.Fatalf("a shell: exit %d, stdout %q, stderr %q; want 2 and why", code, out, errOut)
	}
}

// Without a rule, with an argument it does not take, with an input past its
// bound and on a panic, the operator guard refuses.
func TestTheOperatorGuardFailsClosed(t *testing.T) {
	own := t.TempDir()
	file := filepath.Join(own, "failure.json")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	read := `{"tool_name":"Read","tool_input":{"file_path":"` + file + `"}}`
	for name, c := range map[string]struct {
		args  []string
		stdin string
	}{
		"no rule":             {nil, read},
		"an unknown argument": {[]string{"--own", own, "--allow-all"}, read},
		"a stray argument":    {[]string{"--own", own, "x"}, read},
		"a second folder":     {[]string{"--own", own, "--root", own}, read},
		"past its bound":      {[]string{"--own", own}, strings.Repeat("a", callGuardMax+1)},
		"no answer":           {[]string{"--answer", filepath.Join(own, "a")}, `{"hook_event_name":"Stop"}`},
		"a relative ready":    {[]string{"--ready", "ready"}, "{}"},
	} {
		var stderr bytes.Buffer
		if code := operatorGuard(c.args, strings.NewReader(c.stdin), &stderr); code != 2 || stderr.Len() == 0 {
			t.Errorf("%s: exit %d, stderr %q; want 2 and why", name, code, stderr.String())
		}
	}
	var stderr bytes.Buffer
	if code := guarded(operatorGuard, []string{"--own", own}, panicReader{}, &stderr); code != 2 {
		t.Errorf("a guard that panics: exit %d, want 2", code)
	}
}

// The Stop hook keeps the answer and the SessionStart hook says the hooks run.
func TestTheOperatorGuardKeepsTheAnswerAndSaysItRuns(t *testing.T) {
	dir := t.TempDir()
	var stderr bytes.Buffer
	answer, ready := filepath.Join(dir, "answer"), filepath.Join(dir, "ready")
	if code := operatorGuard([]string{"--answer", answer}, strings.NewReader(`{"hook_event_name":"Stop","last_assistant_message":"hi"}`), &stderr); code != 0 {
		t.Fatalf("--answer: exit %d (%s)", code, stderr.String())
	}
	if b, err := os.ReadFile(answer); err != nil || string(b) != "hi" {
		t.Fatalf("the answer is %q (%v)", b, err)
	}
	if code := operatorGuard([]string{"--ready", ready}, strings.NewReader(`{}`), &stderr); code != 0 {
		t.Fatalf("--ready: exit %d (%s)", code, stderr.String())
	}
	if _, err := os.Stat(ready); err != nil {
		t.Fatal(err)
	}
}
