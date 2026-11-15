package factory

// The look's needs you, by request to magnum (T4d.3 fills these hooks;
// DECISIONS "The factory's open verdict"): the lift of the attention the
// look's own raise holds, and the raise of what loops left you and the
// alert of magnum's late review. Until T4d.3 lands the look lifts nothing,
// raises nothing and alerts nothing: a verdict that needs you says so in
// open.json alone, and the PR's row stays as magnum keeps it.

import "context"

// lookLift lifts, before the decision and after the facts, the attention
// the look's own raise holds on the PR once you answered what it raised or
// its reviewer approved it (the engine's openLift, about line 240 of its
// fix_open.go): T4d.3's. It does nothing yet.
func (e *Engine) lookLift(context.Context, *lookStep) {}

// lookRaise raises the PR's attention for what loops left you (the
// verdict's Leftovers) or alerts magnum's late review once per head (Late),
// in the acts after the decision (the engine's openRaise and openLate,
// about lines 276-281), and reports whether it acted, for the decision
// again: T4d.3's. It does nothing yet and reports false.
func (e *Engine) lookRaise(context.Context, *lookStep) bool { return false }
