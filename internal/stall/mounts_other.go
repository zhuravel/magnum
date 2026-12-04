//go:build !darwin

package stall

// systemMounts is ErrUnsupported: only macOS asks a program for access to a
// removable volume.
func systemMounts() ([]Mount, error) { return nil, ErrUnsupported }
