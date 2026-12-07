package herdrshim

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/zhuravel/magnum/internal/terminal"
)

// commandWord is a kind as the shell runs it: a command, an alias or a
// shell function of that name (a wrapper the operator wrote runs as it does
// when they type it), with nothing in it the shell would read as more than
// the word.
var commandWord = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]*$`)

// launchLine is the line AgentStart types: the kind as its command word,
// then each arg in single quotes (shellQuote), so the shell passes it on as
// it is, all after one space (terminal.SpaceFirst: a shell with
// HIST_IGNORE_SPACE keeps it out of the user's history). A kind that is no
// command word, or a line the terminal's Run may not type (a line break or
// another control character in an arg), is refused before anything is
// typed.
func launchLine(kind string, args []string) (string, error) {
	if !commandWord.MatchString(kind) {
		return "", fmt.Errorf("kind %.40q is not a command word the shell can run", kind)
	}
	var b strings.Builder
	b.WriteString(kind)
	for _, a := range args {
		b.WriteByte(' ')
		b.WriteString(shellQuote(a))
	}
	line := terminal.SpaceFirst(b.String())
	if err := terminal.CheckLine(line); err != nil {
		return "", fmt.Errorf("the launch line of %s: %w", kind, err)
	}
	return line, nil
}

// shellQuote is s in single quotes, each single quote in it closed, escaped
// with a backslash and reopened: sh, bash and zsh read it back as s, expanding
// nothing in it ($, `, !, globs and spaces stay as they are).
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
