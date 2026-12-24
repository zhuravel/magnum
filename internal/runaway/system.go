package runaway

// system is what an operating system gives the guard; the zero value is one
// without a reader.
type system struct {
	read Reader
	// pressure and physical serve the memory rule (Guard's fields).
	pressure func() (bool, error)
	physical int64
}
