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

// CheckLine is nil when line is one line with no control character, else an
// ErrInvalidInput: a line break (\n or \r) would have the shell run a second
// command, and any other control byte can do as much or change the line
// before Enter (^O accepts the line in zsh and bash, ESC [201~ ends a
// bracketed paste, ^C and ^U throw the line away). Refused are every byte
// below 0x20 but tab, DEL (0x7f), the C1 controls (U+0080 to U+009F, as
// UTF-8) and text that is not valid UTF-8; tab and every other character
// pass, non-ASCII letters, format characters (U+200D) and separators
// (U+2028) too. An adapter's Run calls it before it types any of the line.
// The error says where the byte is, and its value when it is a control
// byte, never the line: a command line can hold a value of the pane's
// environment, and a byte of invalid text is a piece of it.
func CheckLine(line string) error {
	return checkControls(line, false, "the line to run", "one line with no control character, then Enter")
}

// SpaceFirst is line after one space (its own leading spaces left out): a
// shell that keeps no line so typed in its history (zsh with
// HIST_IGNORE_SPACE, which oh-my-zsh sets; bash with ignorespace; fish)
// keeps none of magnum's. Every line magnum types into a shell is typed so.
func SpaceFirst(line string) string { return " " + strings.TrimLeft(line, " ") }

// CheckText is nil when text is a text Send may paste, else an
// ErrInvalidInput: not empty (Send would press Enter alone, which answers a
// dialog), and with no control character but the line break (\n) and tab.
// \r is refused (a line break is \n; \r is Enter), as are ESC (ESC [201~
// would end the bracketed paste early, and the rest would run as typed),
// every other byte below 0x20, DEL, the C1 controls and text that is not
// valid UTF-8. An adapter's Send calls it before it types any of the text.
// The error says where the byte is and its value, never the text.
func CheckText(text string) error {
	if text == "" {
		return fmt.Errorf("%w: no text to send (Send would press Enter alone)", ErrInvalidInput)
	}
	return checkControls(text, true, "the text to send", "text, line breaks and tabs, pasted, then Enter")
}

// checkControls is CheckLine's and CheckText's scan of s: nil when s is
// valid UTF-8 with no control character but tab and, when lines is set, \n.
func checkControls(s string, lines bool, what, want string) error {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			return fmt.Errorf("%w: %s is not valid UTF-8 at byte %d of %d (%s)", ErrInvalidInput, what, i, len(s), want)
		case r == '\t', r == '\n' && lines:
		case r < 0x20 || r == 0x7f:
			return fmt.Errorf("%w: %s has the control byte 0x%02x at byte %d of %d (%s)", ErrInvalidInput, what, r, i, len(s), want)
		case r >= 0x80 && r <= 0x9f:
			return fmt.Errorf("%w: %s has the control character U+%04X at byte %d of %d (%s)", ErrInvalidInput, what, r, i, len(s), want)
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
