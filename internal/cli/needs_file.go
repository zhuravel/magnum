package cli

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/tui"
)

// reviewNeed is it, one of the review daemon's waits, as needs-review.json
// of the alert spool has it: its PR's whole title and page from the board's
// rows (rows), and the command that opens it in the terminal it is typed in:
// the screen `magnum goto` would show it on (gotoKind), on its PR. A pause
// names no PR, which no screen can open on, so its command is `magnum
// needs`, which says what ends it.
func reviewNeed(cfg *config.Config, it needyou.Item, rows []tui.PRBoardRow) alertspool.Need {
	name, _ := it.Parts()
	n := alertspool.Need{KeyID: it.Key, Kind: it.Kind, Wait: scrub.Text(it.Wait), Key: cmp.Or(it.PRKey(), scrub.Text(name)), Title: it.Topic,
		Task: it.Task, Repo: it.Repo, PR: it.PR, Since: it.Since, Command: "magnum needs"}
	if it.PRKey() != "" {
		n.URL = fmt.Sprintf("https://github.com/%s/pull/%d", it.Repo, it.PR)
		n.Command = alertspool.OpenCommand(gotoScreenCmd[gotoKind(cfg, it, true, rows)], it.Key)
	}
	i := slices.IndexFunc(rows, func(r tui.PRBoardRow) bool { return needyou.PRKey(r.Owner+"/"+r.Repo, r.Number) == it.PRKey() })
	if i >= 0 {
		n.Title = cmp.Or(needyou.Title(rows[i].Title, rows[i].Issue), n.Title)
	}
	n.Title = scrub.Text(n.Title)
	return n
}
