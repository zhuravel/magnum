//go:build darwin || linux

package app

import "testing"

// A pseudo-terminal (openPTY: tty_darwin_test.go, tty_linux_test.go) is a
// terminal to Interactive on macOS and on Linux alike.
func TestInteractiveAcceptsAPseudoTerminal(t *testing.T) {
	_, slave := openPTY(t)
	if !Interactive(slave) {
		t.Fatal("a pseudo-terminal is a terminal")
	}
}
