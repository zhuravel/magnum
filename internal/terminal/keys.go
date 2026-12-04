package terminal

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Key is one key press in magnum's spelling, the one it sends herdr today:
// a named key ("enter", "esc", "up"), a control key ("ctrl+c"), or one
// printable character ("y", "/"). An adapter translates it into its
// backend's spelling (Rex's "escape").
type Key string

// The named keys magnum presses.
const (
	KeyEnter Key = "enter"
	KeyEsc   Key = "esc"
	KeyUp    Key = "up"
	KeyDown  Key = "down"
	KeyCtrlC Key = "ctrl+c"
	KeyCtrlU Key = "ctrl+u"
)

// namedKeys are the keys ValidKey takes by name.
var namedKeys = map[Key]bool{
	KeyEnter: true, KeyEsc: true, KeyUp: true, KeyDown: true,
	"left": true, "right": true, "tab": true, "backspace": true,
}

// ValidKey reports whether k is in the vocabulary: a named key, ctrl+<a-z>,
// or one printable character other than a space.
func ValidKey(k Key) bool {
	if namedKeys[k] {
		return true
	}
	if len(k) == len("ctrl+c") && k[:5] == "ctrl+" {
		return k[5] >= 'a' && k[5] <= 'z'
	}
	r, size := utf8.DecodeRuneInString(string(k))
	return size == len(k) && r != utf8.RuneError && unicode.IsPrint(r) && !unicode.IsSpace(r)
}

// CheckKeys is nil when keys are one or more keys of the vocabulary, else an
// ErrInvalidInput naming the first key that is not: an adapter's Keys calls
// it before it presses any.
func CheckKeys(keys ...Key) error {
	if len(keys) == 0 {
		return fmt.Errorf("%w: no key to press", ErrInvalidInput)
	}
	for _, k := range keys {
		if !ValidKey(k) {
			return fmt.Errorf("%w: key %q is not in the vocabulary (a named key, ctrl+<a-z> or one printable character)", ErrInvalidInput, string(k))
		}
	}
	return nil
}

// CheckLine is nil when line is one line, else an ErrInvalidInput: a line
// break (\n or \r) would have the shell run a second command. An adapter's
// Run calls it before it types any of the line. The error says where the
// break is, never the line: a command line can hold a value of the pane's
// environment.
func CheckLine(line string) error {
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		return fmt.Errorf("%w: the line to run has a line break at byte %d of %d (one line, then Enter)", ErrInvalidInput, i, len(line))
	}
	return nil
}
