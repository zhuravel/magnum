package eval

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Shadow is how often, in a replay on a backend whose agents report their
// own status through the pane (Run.Panes: herdr-core, Rex), two sources of
// an agent kind's turn agreed: Pair names them as the agents' manager
// counts them (agents.PairHooksPane at each observe pass;
// agents.PairHooksTranscript and agents.PairPaneTranscript at each turn
// end, the pairs against the transcript), and the counts are the case's
// whole tally (agents.ReadShadowAgreement of its scratch registry). Nothing
// reads it to decide anything: it is the evidence the bridge's agent truth
// is decided on.
type Shadow struct {
	Kind     string `json:"kind"`
	Pair     string `json:"pair"`
	Agreed   int    `json:"agreed"`
	Differed int    `json:"differed"`
}

// turnEndPair says whether pair is counted at turn ends: a pair against the
// transcript (or rollout), which the agents' manager names ".../transcript".
func turnEndPair(pair string) bool { return strings.HasSuffix(pair, "/transcript") }

// AddShadow sums the counts of every list per kind and pair, sorted by
// kind, then pair; a pair without a reading is left out.
func AddShadow(lists ...[]Shadow) []Shadow {
	type key struct{ kind, pair string }
	sums := map[key]Shadow{}
	for _, l := range lists {
		for _, s := range l {
			k := key{s.Kind, s.Pair}
			n := sums[k]
			n.Kind, n.Pair, n.Agreed, n.Differed = s.Kind, s.Pair, n.Agreed+s.Agreed, n.Differed+s.Differed
			sums[k] = n
		}
	}
	var out []Shadow
	for _, k := range slices.SortedFunc(maps.Keys(sums), func(a, b key) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.pair, b.pair))
	}) {
		if s := sums[k]; s.Agreed+s.Differed > 0 {
			out = append(out, s)
		}
	}
	return out
}

// ShadowText is the shadow line's value, per kind in order: the passes'
// pairs, then the turn ends' ("claude hooks/pane 91% of 200, turn ends
// hooks/transcript 95% of 20, pane/transcript 97% of 20; codex ..."), each
// share cut down to a whole percent; "" without a reading. ss is AddShadow's
// order.
func ShadowText(ss []Shadow) string {
	var kinds []string
	for kind, group := range groupByKind(AddShadow(ss)) {
		var passes, ends []string
		for _, s := range group {
			n := s.Agreed + s.Differed
			part := fmt.Sprintf("%s %d%% of %d", s.Pair, s.Agreed*100/n, n)
			if turnEndPair(s.Pair) {
				ends = append(ends, part)
			} else {
				passes = append(passes, part)
			}
		}
		if len(ends) > 0 {
			passes = append(passes, "turn ends "+strings.Join(ends, ", "))
		}
		kinds = append(kinds, kind+" "+strings.Join(passes, ", "))
	}
	return strings.Join(kinds, "; ")
}

// groupByKind yields ss's runs of one kind, in order (ss sorted by kind).
func groupByKind(ss []Shadow) func(yield func(string, []Shadow) bool) {
	return func(yield func(string, []Shadow) bool) {
		for i := 0; i < len(ss); {
			j := i + 1
			for j < len(ss) && ss[j].Kind == ss[i].Kind {
				j++
			}
			if !yield(ss[i].Kind, ss[i:j]) {
				return
			}
			i = j
		}
	}
}

// runShadow is the shadow tally of r's cases summed (AddShadow).
func runShadow(r Run) []Shadow {
	lists := make([][]Shadow, 0, len(r.Cases))
	for _, c := range r.Cases {
		lists = append(lists, c.Shadow)
	}
	return AddShadow(lists...)
}

// WithoutTrials is runs without the trials of another backend (Run.Panes):
// the runs the daemon's skill gate reads, all replayed in the configured
// panes as its own are. runs is not changed.
func WithoutTrials(runs []Run) []Run {
	return slices.DeleteFunc(slices.Clone(runs), func(r Run) bool { return r.Panes != "" })
}

// TrialInputs are the inputs a trial of backend panes records for inputs
// (Run.Inputs, Run.ReviewerInputs, a local case's CaseRun.Inputs): inputs
// with the backend added, "0123456789ab+herdr-core". Baselines,
// JudgeBaselines and FullReplayFor match inputs as they are, so no build
// takes a trial for a replay in the configured panes, not even one from
// before trials, which reads no Run.Panes. Unknown inputs ("") and the
// configured panes (panes "") keep inputs as they are.
func TrialInputs(inputs, panes string) string {
	if inputs == "" || panes == "" {
		return inputs
	}
	return inputs + "+" + panes
}

// panesLabel names where a run's panes ran in a comparison: "the configured
// panes", or "<backend>'s eval panes" for a trial.
func panesLabel(panes string) string {
	if panes == "" {
		return "the configured panes"
	}
	return panes + "'s eval panes"
}
