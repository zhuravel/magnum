package cli

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
)

// setOverdue records the stall o of pr (engine.KVPROverdue).
func setOverdue(t *testing.T, st *store.Store, pr store.PR, o engine.Overdue) {
	t.Helper()
	b, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(context.Background(), engine.KVPROverdue(pr.ID), string(b)); err != nil {
		t.Fatal(err)
	}
}

// overdueRows are the attention rows of report r about the PR labelled ref.
func overdueRows(r statusReport, ref string) []statusAttention {
	var out []statusAttention
	for _, a := range r.Attention {
		if a.Subject == ref {
			out = append(out, a)
		}
	}
	return out
}

// `magnum status` lists a waiting PR whose round alarm went off as needing
// you, in the alarm's words and with the commands that show what holds
// it; a stall whose alarm has not gone off yet, and one left on a PR that
// no longer waits, are not listed.
func TestStatusListsAPRWhoseRoundIsOverdueAsNeedingYou(t *testing.T) {
	_, st, d, now := statusFixture(t)
	d.Now = func() time.Time { return now }
	_, due := inspSeedPR(t, st, "owner/repo", 7, store.PRRereviewPending, nil)
	_, early := inspSeedPR(t, st, "owner/repo", 8, store.PRQueued, nil)
	_, started := inspSeedPR(t, st, "owner/repo", 9, store.PRReviewing, nil)
	stall := engine.Overdue{Since: now.Add(-40 * time.Hour), Kind: "re-review", Why: "an agent of the PR is working or blocked",
		Alerted: now.Add(-38 * time.Hour)}
	setOverdue(t, st, due, stall)
	setOverdue(t, st, early, engine.Overdue{Since: now.Add(-time.Hour), Kind: "review", Why: "x"})
	setOverdue(t, st, started, stall)
	r, err := statusGather(context.Background(), d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := overdueRows(r, "repo#7")
	want := statusAttention{Subject: "repo#7",
		Message: "re-review due 40h ago and not started: an agent of the PR is working or blocked",
		Fix:     "`magnum status repo#7` and `magnum watch repo#7` show what holds it; the alarm ends when the round starts"}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("attention rows of repo#7 = %+v, want %+v", got, want)
	}
	if rows := overdueRows(r, "repo#8"); len(rows) != 0 {
		t.Errorf("a stall whose alarm has not gone off is listed: %+v", rows)
	}
	if rows := overdueRows(r, "repo#9"); len(rows) != 0 {
		t.Errorf("a PR whose round started is listed as overdue: %+v", rows)
	}
}
