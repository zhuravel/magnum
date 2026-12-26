package execx

import (
	"path"
	"regexp"
	"strings"
)

// envOperand is an option of env whose operand is the next word, and
// envSplit one of env's split-string options with its string attached.
var (
	envOperand = regexp.MustCompile(`^(-[^-]*[auCPS]|--(argv0|unset|chdir|split-string))$`)
	envSplit   = regexp.MustCompile(`^(-[^-]*S|--split-string=).*=`)
)

// envWords are the indexes of c's arguments that hold the value of a
// variable an env command, c itself or one among its arguments
// (slots.MiseExecArgs), sets: each word with a "=" after env up to the
// command it runs, whatever the name looks like, and a string env splits.
func envWords(c Cmd) map[int]bool {
	out := map[int]bool{}
	in, operand := path.Base(c.Name) == "env", false
	for i, a := range c.Args {
		switch option := strings.HasPrefix(a, "-"); {
		case in && (envSplit.MatchString(a) || (operand || !option) && strings.Contains(a, "=")):
			out[i], operand = true, false
		case in && operand:
			operand = false
		case in && option:
			operand = envOperand.MatchString(a)
		default:
			in = path.Base(a) == "env"
		}
	}
	return out
}
