package terminal

import (
	"fmt"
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

// CheckLine is nil when line is one printable line, else an ErrInvalidInput:
// a line break (\n or \r) would have the shell run a second command, and any
// other control byte can do as much or change the line before Enter (^O
// accepts the line in zsh and bash, ESC [201~ ends a bracketed paste, ^C and
// ^U throw the line away). Refused are every byte below 0x20 but tab, DEL
// (0x7f), the C1 controls (U+0080 to U+009F, as UTF-8) and text that is not
// valid UTF-8; tab and every printable character, non-ASCII letters too,
// pass. An adapter's Run calls it before it types any of the line. The error
// says where the byte is, and its value when it is a control byte, never the
// line: a command line can hold a value of the pane's environment, and a
// byte of invalid text is a piece of it.
func CheckLine(line string) error {
	for i := 0; i < len(line); {
		r, size := utf8.DecodeRuneInString(line[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			return fmt.Errorf("%w: the line to run is not valid UTF-8 at byte %d of %d (one printable line, then Enter)", ErrInvalidInput, i, len(line))
		case r == '\t':
		case r < 0x20 || r == 0x7f:
			return fmt.Errorf("%w: the line to run has the control byte 0x%02x at byte %d of %d (one printable line, then Enter)", ErrInvalidInput, r, i, len(line))
		case r >= 0x80 && r <= 0x9f:
			return fmt.Errorf("%w: the line to run has the control character U+%04X at byte %d of %d (one printable line, then Enter)", ErrInvalidInput, r, i, len(line))
		}
		i += size
	}
	return nil
}

// CheckPlace is nil when p is Right (the zero value too) or Below, else an
// ErrInvalidInput: an adapter's Split calls it before it calls its backend,
// as Run and Keys call CheckLine and CheckKeys.
func CheckPlace(p Place) error {
	if p != "" && p != Right && p != Below {
		return fmt.Errorf("%w: the place %q is neither right nor below", ErrInvalidInput, string(p))
	}
	return nil
}
