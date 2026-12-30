package cli

// Who switches a PR's fixes off (`magnum fix --off`): you, or an agent's
// session, whose switch-off is a pause that ends by itself (fixwork.FixOff;
// DECISIONS "A switch-off by an agent session is no decision of yours").

import "github.com/zhuravel/magnum/internal/fixwork"

// agentSessionEnv are the variables an agent's CLI sets in the shells of its
// session, each with the words that name a session that gives no name of its
// own (--session). Their values are never read, printed or sent.
var agentSessionEnv = []struct{ name, session string }{
	{"CLAUDECODE", "Claude Code"},
	{"CODEX_THREAD_ID", "Codex"},
	{"AI_AGENT", "an agent"},
}

// noTerminalSession names a caller that has no terminal and gives no name: a
// script, or an agent's shell over SSH, whose environment does not travel.
const noTerminalSession = "no name given, no terminal"

// offCaller is who asks --off with o: the surface its record names
// (fixwork.OffOnScreen for the screens, whose y/N a person answered, and
// fixwork.OffAtTerminal for a person at a terminal, else "cli") and the
// agent session, by the name --session gives, or by what its environment
// tells ("" for a person). Only a terminal without an agent's environment
// is a person's: a caller that cannot be told gets the pause that ends by
// itself, which a person makes again at a terminal.
func offCaller(d *actDeps, o fixOpts) (surface, session string) {
	const cli = "cli"
	if o.surface == screenSurface {
		return fixwork.OffOnScreen, ""
	}
	if name := fixwork.SessionName(o.session); name != "" {
		return cli, name
	}
	for _, v := range agentSessionEnv {
		if d.getenv(v.name) != "" {
			return cli, v.session
		}
	}
	if !d.StdinTTY || !d.StdoutTTY {
		return cli, noTerminalSession
	}
	return fixwork.OffAtTerminal, ""
}
