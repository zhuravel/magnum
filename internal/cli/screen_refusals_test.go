package cli

import (
	"context"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

// A request the CLI withdrew itself is no refusal: with the daemon alive
// when the screen checked and gone at the wake-up, the screen's r (magnum's
// review) and the routed f (the factory's fix) fail with the request
// failed, and the result says nobody refused them (ActionResult.Refused
// false: the row says failed). Before, any failed request read as the
// daemon's refusal.
func TestAWithdrawnRequestIsNoRefusal(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.d.Kick = func() (int, error) { return 0, nil } // it stopped between the check and the wake-up
	board := newScreenActions(h.c)
	defer board.Close()
	ctx := context.Background()
	res, err := board.Review(ctx, "talkable/talkable#5", tui.ReviewOpts{})
	if err == nil || res.Refused || len(res.Requests) != 1 || res.Requests[0].State != tui.RequestFailed {
		t.Errorf("a review no daemon answered: %+v, %v; want its request withdrawn, failed, and no refusal", res, err)
	}

	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	controlSys.FactoryKick = func(paths.Layout) (int, error) { return 0, nil } // the factory daemon stopped since the check
	fboard := newScreenActions(fh.c)
	defer fboard.Close()
	res, err = fboard.Fix(ctx, shopRef)
	reqs := fh.freqs()
	if err == nil || res.Refused || len(reqs) != 1 || reqs[0].State != registry.RequestFailed || reqs[0].Result != factoryWithdrawnWords {
		t.Errorf("a routed fix no factory daemon answered: %+v, %v (requests %+v); want it withdrawn and no refusal", res, err, reqs)
	}
}

// The factory daemon's refusal of a routed fix (a PR it fixes) is the
// daemon's: the result says refused.
func TestARoutedFixTheFactoryRefusedIsRefused(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.answerAll(registry.RequestFailed, "zhuravel/trial#5: a fix loop runs on it")
	board := newScreenActions(fh.c)
	defer board.Close()
	if res, err := board.Fix(context.Background(), shopRef); err == nil || !res.Refused {
		t.Errorf("a fix the factory refused: %+v, %v; want refused", res, err)
	}
}

// A batch of answers the factory daemon refused is the daemon's refusal.
func TestARefusedAnswerBatchIsRefused(t *testing.T) {
	storetest.Serial(t)
	at := newScreenActionsTest(t, 250, func(registry.Request) (string, string) {
		return registry.RequestFailed, "PR-12345 waits on no questions: nothing was answered"
	})
	if res, err := at.act.Answer(t.Context(), 7, 3, map[int]string{0: "advocates only"}, nil); err == nil || !res.Refused {
		t.Errorf("a refused batch: %+v, %v; want the daemon's refusal", res, err)
	}
}
