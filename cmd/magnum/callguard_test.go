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
// printed, and refuses any other with exit 2 (Claude's refusal) and why on
// stderr, which the agent reads.
func TestTheBinaryRunsTheCallGuardBeforeItsCLI(t *testing.T) {
	decide := `{"tool_name":"Bash","tool_input":{"command":"/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.'"}}`
	out, errOut, code, _ := runMain(t, guardArgs, nil, decide)
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("call-guard on its --decide: exit %d, stdout %q, stderr %q; want 0 and nothing printed", code, out, errOut)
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
	if code := guardedCallGuard(rule, strings.NewReader(read), &stderr); code != 0 {
		t.Fatalf("a read of its folder: exit %d (%s), want 0", code, stderr.String())
	}
	stderr.Reset()
	if code := guardedCallGuard(rule, panicReader{}, &stderr); code != 2 || !strings.Contains(stderr.String(), "refused") {
		t.Fatalf("a guard that panics: exit %d, stderr %q; want 2 and why", code, stderr.String())
	}
}

// panicReader panics on its first read, as a crash in the guard would.
type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("the guard crashed") }
