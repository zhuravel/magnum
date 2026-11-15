package factory

// The look's CI workflow and re-run (T4d.5 fills these hooks; DECISIONS
// "The factory's open verdict"): the read of the head's runs, the re-run of
// the one that started no job, and the start of [[repo]] ci_dispatch where
// a required check did not run at the head. Until T4d.5 lands the look
// calls no Actions API: a required check that did not run needs you, with
// how to start its workflow, as the verdict's words say.

import "context"

// lookRuns reads the head's runs and re-runs the one that started no job
// when the verdict asks it (ReadRuns, Rerun; the engine's openCIRerun,
// about line 265 of its fix_open.go) and reports whether it acted, for the
// decision again: T4d.5's. It does nothing yet and reports false.
func (e *Engine) lookRuns(context.Context, *lookStep) bool { return false }

// lookDispatch starts the head's CI workflow where a required check did
// not run (the verdict's Dispatch, in the acts; the engine's openStartCI,
// about line 282) and reports whether it started it, for the decision
// again: T4d.5's. It does nothing yet and reports false.
func (e *Engine) lookDispatch(context.Context, *lookStep) bool { return false }
