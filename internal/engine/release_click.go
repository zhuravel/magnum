package engine

import (
	"context"
	"errors"
)

// releaseClicked answers a click in Slack for a release.
func (e *Engine) releaseClicked(ctx context.Context, id int64, p TargetPayload) {
	err := e.mayClick(ctx, p.Click)
	if err == nil {
		err = errors.New("a release is not taken from Slack yet: do it in magnum")
	}
	e.complete(ctx, id, err, "")
}
