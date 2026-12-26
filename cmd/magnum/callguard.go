package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/zhuravel/magnum/internal/factory/callguard"
)

// callGuardCmd is the hidden command a PR's call liaison's PreToolUse hook
// runs before each of its tool calls (runtime.CallGuardCommand): `magnum
// factory call-guard --pr <owner/name#N> --bin <magnum> --dir <its
// folder>`, the hook's input on stdin. With --record first, it is its
// PostToolUse hook after each of its questions (runtime.CallRecordCommand),
// which keeps your answer.
const callGuardCmd = "call-guard"

// callGuardMax bounds the hook input the guard reads: a tool call past it
// is refused.
const callGuardMax = 4 << 20

// isCallGuard reports whether args (the binary's, its name left out) run
// the call guard.
func isCallGuard(args []string) bool {
	return len(args) > 1 && args[0] == "factory" && args[1] == callGuardCmd
}

// runCallGuard is the binary's call guard: it runs before cli.Main and
// cobra and reads no config and no registry. It exits 0 to let the tool call
// through (nothing printed) and 2 to refuse it, why on stderr, which Claude
// shows its agent; a panic refuses too (guarded).
func runCallGuard(args []string) {
	os.Exit(guarded(callGuard, args, os.Stdin, os.Stderr))
}

// guarded runs a guard whose panic refuses: exit 2, said on stderr.
func guarded(guard func(args []string, stdin io.Reader, stderr io.Writer) int, args []string, stdin io.Reader, stderr io.Writer) (code int) {
	defer func() {
		if recover() != nil {
			fmt.Fprintln(stderr, "the guard failed: refused")
			code = 2
		}
	}()
	return guard(args, stdin, stderr)
}

// callGuard checks the tool call on stdin against the rule args give
// (callguard.Decide), or with --record keeps the answer to a question
// (callguard.Record), and returns the exit code: 0 lets it through, 2
// refuses it (or says the answer was not kept), why written to stderr.
func callGuard(args []string, stdin io.Reader, stderr io.Writer) int {
	fs := flag.NewFlagSet(callGuardCmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		r      callguard.Rule
		record bool
	)
	fs.StringVar(&r.PR, "pr", "", "")
	fs.StringVar(&r.Bin, "bin", "", "")
	fs.StringVar(&r.Dir, "dir", "", "")
	fs.BoolVar(&record, "record", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "the call guard takes [--record] --pr <owner/name#N> --bin <magnum> --dir <folder>: refused")
		return 2
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, callGuardMax+1))
	if err != nil || len(raw) > callGuardMax {
		fmt.Fprintln(stderr, "the call guard cannot read this tool call: refused")
		return 2
	}
	check := callguard.Decide
	if record {
		check = callguard.Record
	}
	if err := check(raw, r); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}
