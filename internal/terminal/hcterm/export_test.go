package hcterm

import (
	"context"
	"time"
)

// SetHelloWait bounds b's hellos by d in place of callTimeout, so a test sees
// the bound without waiting for it.
func SetHelloWait(b *Backend, d time.Duration) { b.helloWait = d }

// CallForTest is b's call of method with params and no result, for a test
// of what the adapter's own methods never send (params that do not encode).
func CallForTest(ctx context.Context, b *Backend, method string, params any) error {
	return b.call(ctx, method, params, nil)
}

// SetForegroundCheck has b's Sends (and KeysToLeader) look at a terminal's foreground with check
// in place of ps (psForeground), so a test's fake core's made-up pids can be
// looked at.
func SetForegroundCheck(b *Backend, check func(ctx context.Context, shell, fg int, name string) error) {
	b.fgCheck = check
}

// ForegroundNow is psForeground's reading of ps's rows.
var ForegroundNow = foregroundNow

// PsForegroundWithin is the default look, through a ps that may take up to
// a wait of the test's own.
var PsForegroundWithin = psForegroundWithin

// PsArgs is the default look's ps arguments.
var PsArgs = psArgs
