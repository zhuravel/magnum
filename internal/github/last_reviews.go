package github

import (
	"context"
	"encoding/json"
	"slices"
)

// lastReviewsBatch caps the pull requests of one LastReviews query: each is
// 11 requests of GitHub's count, so ten cost 1 point, and an answer holds
// the text of at most a thousand comments.
const lastReviewsBatch = 10

// lastReviewsFragment reads a pull request's last ten reviews as Details
// reads the last two.
const lastReviewsFragment = `fragment PRLastReviews on PullRequest { author { login __typename } reviews(last: 10) { ` + reviewWindowFields + ` } }`

// LastReviews reads the last ten reviews of the given pull requests of
// owner/repo (PRDetails.AddReviews), where Details reads two: a reply in a
// thread is a review of its own, so two replies of magnum's own hide the
// person's reply before them. By GitHub's rule a pull request is 11
// requests (its reviews, and the comments of each) of up to 110 nodes, so a
// call of up to ten pull requests costs 1 point (computed, no dry run
// priced it). A number GitHub cannot resolve is missing from the result. A
// call that fails ends the read: what was read before it comes back with
// the error.
func (c *Client) LastReviews(ctx context.Context, owner, repo string, numbers []int) (map[int]ReviewWindow, error) {
	out := map[int]ReviewWindow{}
	for chunk := range slices.Chunk(numbers, lastReviewsBatch) {
		_, err := c.batch(ctx, "last reviews", owner, repo, chunk, "PRLastReviews", lastReviewsFragment, func(n int, raw json.RawMessage) error {
			var d struct {
				Author  *actorJSON        `json:"author"`
				Reviews *reviewWindowJSON `json:"reviews"`
			}
			if err := json.Unmarshal(raw, &d); err != nil {
				return err
			}
			if d.Reviews != nil {
				out[n] = d.Reviews.window(d.Author)
			}
			return nil
		})
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
