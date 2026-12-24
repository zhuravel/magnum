package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// statusDeliveries is what the delivery records of the review daemon's
// registry say (store.Delivery, written before each text magnum types into
// an agent's pane): how the records of the last 24 hours settled, and each
// record still open a minute after it was written. `magnum status` and its
// --json show it; the screens never read it.
type statusDeliveries struct {
	Counts store.DeliveryCounts `json:"counts"`
	Open   []statusOpenDelivery `json:"open,omitempty"`
}

// statusOpenDelivery is an open record past a minute: the PR and role it
// went to, what it typed, its state, its backend and when it was written.
// Holds says the backend holds the session's next text until the record
// settles (every backend but herdr).
type statusOpenDelivery struct {
	PR      string    `json:"pr"`
	Role    string    `json:"role"`
	What    string    `json:"what"`
	State   string    `json:"state"`
	Backend string    `json:"backend"`
	At      time.Time `json:"at"`
	Holds   bool      `json:"holds"`
}

// deliveryOpenAfter is how old an open record is before status names it:
// a prompt's proof takes a turn's start, so a younger one is no news.
const deliveryOpenAfter = time.Minute

// statusDeliveriesOf reads the delivery records for status: nil when the
// last 24 hours hold none and none is open past deliveryOpenAfter, or when
// the registry cannot say (status shows what it can).
func statusDeliveriesOf(ctx context.Context, st *store.Store, now time.Time) *statusDeliveries {
	if st == nil {
		return nil
	}
	counts, err := st.CountDeliveries(ctx, now.Add(-24*time.Hour))
	if err != nil {
		return nil
	}
	out := &statusDeliveries{Counts: counts}
	open, _ := st.OpenDeliveries(ctx)
	for _, d := range open {
		if now.Sub(d.CreatedAt) < deliveryOpenAfter {
			continue
		}
		o := statusOpenDelivery{What: d.What, State: d.State, Backend: d.Backend, At: d.CreatedAt, Holds: d.Backend != "herdr"}
		if s, err := st.SessionByID(ctx, d.SessionID); err == nil {
			o.Role = s.Role
			o.PR = statusPRName(ctx, st, s.PRID)
		}
		out.Open = append(out.Open, o)
	}
	if deliveriesTotal(counts) == 0 && len(out.Open) == 0 {
		return nil
	}
	return out
}

// deliveriesTotal is how many records counts counts.
func deliveriesTotal(c store.DeliveryCounts) int {
	n := c.No + c.Abandoned + c.Unknown + c.Pending
	for _, v := range c.Proven {
		n += v
	}
	return n
}

// statusPRName names PR row id as owner/name#number ("PR row 7" when the
// registry does not have it).
func statusPRName(ctx context.Context, st *store.Store, id int64) string {
	pr, err := st.PRByID(ctx, id)
	if err != nil {
		return fmt.Sprintf("PR row %d", id)
	}
	repo, err := st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return fmt.Sprintf("#%d", pr.Number)
	}
	return fmt.Sprintf("%s/%s#%d", repo.Owner, repo.Name, pr.Number)
}

// deliveryWords names what a record typed, for a person.
var deliveryWords = map[string]string{store.DeliverPrompt: "prompt", store.DeliverContinue: "continuation",
	store.DeliverTell: "note", store.DeliverCommand: "command"}

// statusDeliveriesRender writes the deliveries line ("deliveries (24 h):
// 212 proven by transcript, 14 by ack (herdr), 3 abandoned, 0 unknown":
// herdr's acks alone; the others are in --json) and one line per
// open record past a minute ("talkable/talkable#123 codex-judge: a prompt
// typed at 12:04 is not proven yet; its next prompt waits", the wait said
// only where the backend holds it). The abandoned records are those given
// up with their run or their session with no proof either way: a few are
// routine, and a count near the proven one says a kind's transcript no
// longer proves its texts (doctorCodexProof names the kind's case; from
// 2026-12-07 on the line said "0 unknown" of 2,098 such Codex records).
func statusDeliveriesRender(w io.Writer, d *statusDeliveries) {
	if d == nil {
		return
	}
	fmt.Fprintf(w, "deliveries (24 h): %d proven by transcript, %d by ack (herdr), %d abandoned, %d unknown\n",
		d.Counts.Proven[store.ProofTranscript], d.Counts.HerdrAcks, d.Counts.Abandoned, d.Counts.Unknown)
	for _, o := range d.Open {
		line := fmt.Sprintf("  %s %s: a %s typed at %s is not proven yet", statusSafe(o.PR, 0), statusSafe(o.Role, 0),
			deliveryWords[o.What], o.At.Local().Format("15:04"))
		if o.Holds {
			line += "; its next prompt waits"
		}
		fmt.Fprintln(w, line)
	}
}
