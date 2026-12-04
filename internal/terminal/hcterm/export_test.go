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
