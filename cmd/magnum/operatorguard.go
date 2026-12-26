package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/zhuravel/magnum/internal/factory/callguard"
)

// operatorGuardCmd is the hidden command the operator agent's hooks run
// (engine.operatorSettings): `magnum operator-guard` with the hook's input
// on stdin. With --own <folder> it is the PreToolUse hook that
// lets a read through (callguard.DecideReads); with --answer <file> the
// Stop hook that keeps the turn's last message, which is the agent's only
// way to answer; with --ready <file> the SessionStart hook whose file tells
// the daemon that the hooks run, before it sends the first prompt.
const operatorGuardCmd = "operator-guard"

// runOperatorGuard is the binary's operator guard, run before cli.Main as
// the call guard is: exit 0 lets the call through, 2 refuses it, why on
// stderr.
func runOperatorGuard(args []string) {
	os.Exit(guarded(operatorGuard, args, os.Stdin, os.Stderr))
}

// operatorGuard does what args name with the hook's input on stdin.
func operatorGuard(args []string, stdin io.Reader, stderr io.Writer) int {
	refuse := func(err error) int {
		fmt.Fprintln(stderr, err)
		return 2
	}
	fs := flag.NewFlagSet(operatorGuardCmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		r             callguard.Reads
		answer, ready string
	)
	fs.StringVar(&r.Own, "own", "", "")
	fs.StringVar(&answer, "answer", "", "")
	fs.StringVar(&ready, "ready", "", "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return refuse(errors.New("the operator guard cannot read its arguments: refused"))
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, callGuardMax+1))
	if err != nil || len(raw) > callGuardMax {
		return refuse(errors.New("the operator guard cannot read this hook's input: refused"))
	}
	switch {
	case ready != "":
		if !filepath.IsAbs(ready) || os.WriteFile(ready, nil, 0o600) != nil {
			return refuse(errors.New("the operator guard cannot say that it runs"))
		}
		return 0
	case answer != "":
		err = callguard.KeepAnswer(raw, answer)
	default:
		err = callguard.DecideReads(raw, r)
	}
	if err != nil {
		return refuse(err)
	}
	return 0
}
