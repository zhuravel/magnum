// Command magnum is the PR review daemon and its CLI.
package main

import (
	"os"

	"github.com/zhuravel/magnum/internal/cli"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == hookEventCmd {
		runHookEvent(os.Args[2:]) // before cobra: an agent's hook, which must stay light
	}
	if isCallGuard(os.Args[1:]) {
		runCallGuard(os.Args[3:]) // before cobra: a call liaison's guard, run before each of its tool calls
	}
	if len(os.Args) > 1 && os.Args[1] == operatorGuardCmd {
		runOperatorGuard(os.Args[2:]) // before cobra: the operator agent's guard, as the call liaison's
	}
	os.Exit(cli.Main(version, os.Args[1:], os.Stdout, os.Stderr))
}
