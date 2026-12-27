package engine

import (
	"context"
	"errors"
)

// reviewClicked answers a click in Slack for a review.
func (e *Engine) reviewClicked(ctx context.Context, p ReviewPayload) (string, error) {
	if err := e.mayClick(ctx, p.Click); err != nil {
		return "", err
	}
	return "", errors.New("a review is not taken from Slack yet: do it in magnum")
}
