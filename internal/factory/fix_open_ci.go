package factory

// The look's CI fix reads (T4d.4 fills these hooks; DECISIONS "The
// factory's open verdict"): the base's CI of a failed required check, and
// why the head's failed checks failed. Until T4d.4 lands the look reads
// neither: rule 11's verdict on red required CI stands on the PR work's CI
// record as it is (a base's CI never read is read when due, which the
// verdict says it waits for), and no CI fix starts.

import "context"

// lookCIBase reads the base's CI of the failed required check when the
// verdict asks it (ReadCIBase, once per head, failed set and the tip the
// look's base check recorded; the engine's readCIBase, about line 259 of
// its fix_open.go) and reports whether it read, for the decision again:
// T4d.4's. It does nothing yet and reports false.
func (e *Engine) lookCIBase(context.Context, *lookStep) bool { return false }

// lookCIRead reads why the head's failed checks failed, for the CI item or
// a read to check again (RecheckCIRead; the engine's ensureCIRead, about
// line 270), and reports whether it read, for the decision again: T4d.4's.
// It does nothing yet and reports false.
func (e *Engine) lookCIRead(context.Context, *lookStep) bool { return false }
