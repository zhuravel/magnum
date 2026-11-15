package factory

// The look's start of a fix loop (T4d.2 fills this hook; DECISIONS "The
// factory's open verdict"): autofix = "open"'s start on the work the
// verdict found, beside your calls, under the waits and the drain, and the
// CI fix's start (T4d.4's mode of it). Until T4d.2 lands the look starts
// nothing: a verdict of fixing that "starts a fix loop" stands in open.json
// alone, and nothing is queued.

import "context"

// lookStart starts the loop the verdict decided on the step's work, last
// in the step after NoteWaited and LoopWaits (the engine's openStart,
// about lines 290-302 of its fix_open.go; the step's waits, its read and
// what a loop beside your calls carries are its input), and sets the
// verdict it starts on or what refused it: T4d.2's. It does nothing yet.
func (e *Engine) lookStart(context.Context, *lookStep) {}
