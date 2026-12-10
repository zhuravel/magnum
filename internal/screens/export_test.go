package screens

// SetTakeHook has TakeGoto call f while it takes a request, after the
// request is its own and before it reads it; the func it returns puts the
// old hook back.
func SetTakeHook(f func()) func() {
	old := takeHook
	takeHook = f
	return func() { takeHook = old }
}
