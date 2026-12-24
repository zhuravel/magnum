package runaway

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// errArgs is an argument area that does not parse, errMarkers an environment
// that names two different folders: neither proves anything.
var (
	errArgs    = errors.New("its argument area does not parse")
	errMarkers = errors.New("its environment names two scratch folders")
)

// parseProcargs reads the marker from a kern.procargs2 buffer: argc (4 bytes
// in the machine's order), the program's path, NULs up to a word, argc
// arguments and the environment, each ended by a NUL. An argument that looks
// like the marker is no marker. A process that renamed itself may have
// written over the area: a marker lost that way only leaves its group
// unproven.
func parseProcargs(b []byte) (Env, error) {
	if len(b) < 4 {
		return Env{}, errArgs
	}
	argc := int(int32(binary.NativeEndian.Uint32(b))) //nolint:gosec // G115: the kernel's int, as it is
	if argc < 0 {
		return Env{}, errArgs
	}
	_, rest, ok := bytes.Cut(b[4:], []byte{0}) // the program's path
	if !ok {
		return Env{}, errArgs
	}
	rest = bytes.TrimLeft(rest, "\x00")
	for range argc {
		if _, rest, ok = bytes.Cut(rest, []byte{0}); !ok {
			return Env{}, errArgs
		}
	}
	return parseEnviron(rest)
}

// parseEnviron reads the marker from NUL-ended KEY=VALUE strings; ErrHidden
// when there is none at all. A last string without its NUL was cut short: it
// gives no marker, but the environment is not hidden.
func parseEnviron(b []byte) (Env, error) {
	var e Env
	seen := false
	for {
		s, rest, ok := bytes.Cut(b, []byte{0})
		if !ok {
			seen = seen || len(b) > 0
			break
		}
		b = rest
		if len(s) == 0 {
			continue
		}
		seen = true
		k, v, ok := bytes.Cut(s, []byte("="))
		if !ok || (string(k) != envFolder && string(k) != envPR) {
			continue // never copied out of the buffer
		}
		if e.add(string(k), string(v)) {
			return Env{}, errMarkers
		}
	}
	if !seen {
		return Env{}, ErrHidden
	}
	return e, nil
}
