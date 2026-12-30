package cli

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/tui"
)

// needPauseWords are a pause's words in the file, by its cause: its own
// line may hold a command's output.
var needPauseWords = map[string]string{
	needyou.CauseLogin: "its login expired: log in to it",
	needyou.CauseHooks: "its new sessions wait: trust its hooks",
	needyou.CauseLeak:  "a review went out under the wrong login: check it, then resume the watch",
	needyou.CauseSetup: "one setup failure stops several slots of its pool",
	needyou.CausePhone: "Magnum cannot send alerts to your phone: pair it with the server again",
}

// reviewNeed is it, one of the review daemon's waits, as needs-review.json
// of the alert spool has it: its PR's whole title and page from the board's
// rows (rows), the first call of its call card (calls) and the command that
// opens it in the terminal it is typed in: the screen `magnum goto` would
// show it on (gotoKind), on its PR. A pause names no PR, which no screen can
// open on, so its command is `magnum needs`, which says what ends it.
func reviewNeed(cfg *config.Config, it needyou.Item, rows []tui.PRBoardRow, calls map[string]*tui.QuestionCard) alertspool.Need {
	name, _ := it.Parts()
	n := alertspool.Need{KeyID: it.Key, Kind: it.Kind, Wait: it.Wait, Key: name, Title: it.Topic,
		Task: it.Task, Repo: it.Repo, PR: it.PR, Since: it.Since, Command: "magnum needs"}
	if it.Kind == needyou.KindPause {
		n.Key = cmp.Or(needyou.PauseName(it.Key), needyou.SetupPool(it.Key), strings.TrimPrefix(it.Key, needyou.PauseWatchKey("")))
		n.Wait, n.Title = "", cmp.Or(needPauseWords[it.Cause], "its agents are paused")
	}
	if pr := it.PRKey(); pr != "" {
		n.Key, n.URL = pr, fmt.Sprintf("https://github.com/%s/pull/%d", it.Repo, it.PR)
		n.Command = alertspool.OpenCommand(gotoScreenCmd[gotoKind(cfg, it, true, rows)], it.Key)
		i := slices.IndexFunc(rows, func(r tui.PRBoardRow) bool { return needyou.PRKey(r.Owner+"/"+r.Repo, r.Number) == pr })
		if i >= 0 {
			n.Title, n.Author = cmp.Or(needyou.Title(rows[i].Title, rows[i].Issue), n.Title), rows[i].Author
		}
		factory.CallNeed(calls[pr], &n)
	}
	factory.ScrubNeed(&n)
	return n
}

// ownCalls are the call cards of your own PRs on home's data d, by PR: a
// PR's own row's, or its task's row's while that card asks the PR's calls
// (QuestionCard.Calls), not the task's own questions.
func ownCalls(d tui.FactoryData) *map[string]*tui.QuestionCard {
	out := map[string]*tui.QuestionCard{}
	for _, r := range d.Rows {
		if card := d.Cards[r.ID].Question; r.PR != nil && card != nil && (r.ID < 0 || card.Calls != nil) {
			out[strings.ToLower(r.PR.Ref)] = card
		}
	}
	return &out
}
