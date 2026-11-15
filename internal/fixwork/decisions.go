package fixwork

// Your decisions on the fixer's calls, as both daemons' loop ends read
// them (moved from the engine's fix_decide.go with the factory's loop end,
// their first reader there; DECISIONS "The factory's fix loop writes to the
// PR's threads"): whether an attention asks for decision calls alone that
// you all decided (CallsDecided: a loop that built them lifts it), and the
// words of a failed or capped end that keep the decision calls of the
// attention it replaces (KeepDecisions).

import (
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/attention"
)

// CallsDecided reports whether msg, a PR's attention, asks for the fixer's
// decision calls alone (attention.FixDecisionCalls) and decided says that
// the author decided in each one's thread: nothing else is asked of them,
// so a loop may start over it, and once the fixer built them all it is
// lifted.
func CallsDecided(msg string, decided func(thread int64) bool) bool {
	calls, ok := attention.FixDecisionCalls(msg)
	if !ok {
		return false
	}
	for _, c := range calls {
		id, err := strconv.ParseInt(c.Thread, 10, 64)
		if err != nil || !decided(id) {
			return false
		}
	}
	return true
}

// KeepDecisions is msg, the attention a fix loop's end raises over old, the
// PR's attention it replaces, with old's decision calls
// (attention.DecisionCall) that open says are still open after msg's own
// words, when msg asks for no call of its own (a failed run, the cap): a
// person's decision never closes on a failure, and the next fix finds those
// calls still open and builds the decisions made on them. A call GitHub
// shows the fixer built is done and goes. A message with calls of its own
// is the fixer's last word on them (the decisions it did not build went
// back under them), and stays as it is.
func KeepDecisions(old, msg string, open func(thread string) bool) string {
	if !attention.FixAsks(old) || attention.FixAsks(msg) {
		return msg
	}
	var keep []attention.FixCall
	for _, c := range attention.Explain(attention.KindFix, old, "").NeedsYou {
		if attention.DecisionCall(c) && open(c.Thread) {
			keep = append(keep, c)
		}
	}
	report := attention.FixReport(old)
	if len(keep) == 0 || report == "" {
		return msg
	}
	first, rest, under := strings.Cut(msg, "\n")
	first += "; " + attention.FixCallsText(keep, "", report)
	if under {
		first += "\n" + rest
	}
	return first
}
