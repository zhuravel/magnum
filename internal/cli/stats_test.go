package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// statsNow is the CLI clock of the stats tests; the default window (7d)
// starts 7 days before it. Every instant is built in the local zone, so the
// calendar day of each (store.DayKey) does not depend on the machine's.
var statsNow = time.Date(2026, 10, 4, 10, 0, 0, 0, time.Local)

// statsAt is 2026-<month>-<day> at hour:min, local.
func statsAt(month time.Month, day, hour, min int) time.Time {
	return time.Date(2026, month, day, hour, min, 0, 0, time.Local)
}

func statsOct(day, hour, min int) time.Time { return statsAt(time.October, day, hour, min) }

// statsRunSpec describes one run to seed; zero times mean "not set".
type statsRunSpec struct {
	pr                         store.PR
	round                      int
	role, state, kind          string // kind "" = initial
	target                     string // "" = abcdef0123456789
	created                    time.Time
	submitted, ended, verified time.Time
	outcome, result            string
	why                        string // the run's error, "" = none
}

func statsOpt(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func statsStrOpt(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func statsMkRun(t *testing.T, st *store.Store, s statsRunSpec) store.Run {
	t.Helper()
	r, err := st.CreateRun(context.Background(), store.Run{PRID: s.pr.ID, Round: s.round, Role: s.role, Kind: cmp.Or(s.kind, store.RunInitial),
		State: s.state, TargetSHA: cmp.Or(s.target, "abcdef0123456789"), Identity: "talkable-app", ReviewerLogin: "talkable[bot]", PromptText: "x",
		CreatedAt: s.created, SubmittedAt: statsOpt(s.submitted), EndedAt: statsOpt(s.ended), VerifiedAt: statsOpt(s.verified),
		Outcome: statsStrOpt(s.outcome), ResultJSON: statsStrOpt(s.result), Error: statsStrOpt(s.why)})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// statsEvent appends an audit event at at; data is raw JSON or "".
func statsEvent(t *testing.T, st *store.Store, at time.Time, subject, kind, msg, data string) {
	t.Helper()
	ev := store.Event{At: at, Kind: kind, Message: msg}
	if subject != "" {
		ev.Subject = &subject
	}
	if data != "" {
		ev.Data = json.RawMessage(data)
	}
	if _, err := st.AppendEvent(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
}

// statsSeed fills st with a week of work in talkable/talkable and
// example/widgets (see statsWantGroups for what it adds up to).
func statsSeed(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	const talkable, widgets = "talkable/talkable", "example/widgets"
	_, pr101 := inspSeedPR(t, st, talkable, 101, store.PRReviewed, nil)
	_, pr102 := inspSeedPR(t, st, talkable, 102, store.PRReviewed, nil)
	_, pr103 := inspSeedPR(t, st, talkable, 103, store.PRReviewed, nil)
	_, pr104 := inspSeedPR(t, st, talkable, 104, store.PRBaseline, nil)
	_, pr105 := inspSeedPR(t, st, talkable, 105, store.PRReviewed, nil)
	_, pr7 := inspSeedPR(t, st, widgets, 7, store.PRReviewed, nil)

	// Round A (day 2, posted): both reviewers and the judge; the result file
	// counts 1 P1 and 2 P2; five findings of provenance.
	statsMkRun(t, st, statsRunSpec{pr: pr101, round: 1, role: store.RoleClaude, state: store.RunVerified, outcome: "ok",
		created: statsOct(2, 12, 0), submitted: statsOct(2, 12, 0), ended: statsOct(2, 12, 10), verified: statsOct(2, 12, 11)})
	statsMkRun(t, st, statsRunSpec{pr: pr101, round: 1, role: store.RoleCodexReview, state: store.RunVerified, outcome: "ok",
		created: statsOct(2, 12, 0), submitted: statsOct(2, 12, 0), ended: statsOct(2, 12, 20), verified: statsOct(2, 12, 21)})
	judgeA := statsMkRun(t, st, statsRunSpec{pr: pr101, round: 1, role: store.RoleJudge, state: store.RunVerified, outcome: "posted",
		created: statsOct(2, 12, 22), submitted: statsOct(2, 12, 25), ended: statsOct(2, 12, 35), verified: statsOct(2, 12, 36),
		result: `{"status":"posted","findings":{"P0":0,"P1":1,"P2":2,"P3":0}}`})
	statsEvent(t, st, statsOct(2, 12, 36), "pr:talkable/talkable#101", "round.end",
		"round 1 ended: posted https://example.com/talkable/talkable/pull/101#pullrequestreview-1", `{"outcome":"posted"}`)
	if err := st.RecordFindings(ctx, judgeA.ID, pr101.ID, 1, []store.Finding{
		{FindingID: "F1", Severity: "P2", Sources: []string{"claude-review"}, Verdict: store.FindingPosted, CreatedAt: statsOct(2, 12, 36)},
		{FindingID: "F2", Severity: "P1", Sources: []string{"claude-review", "codex-review"}, Verdict: store.FindingPosted, CreatedAt: statsOct(2, 12, 36)},
		{FindingID: "F3", Severity: "P3", Sources: []string{"codex-review"}, Verdict: store.FindingRejected, ReasonCode: "style_only", CreatedAt: statsOct(2, 12, 36)},
		{FindingID: "F4", Severity: "P2", Sources: []string{"judge"}, Verdict: store.FindingPosted, CreatedAt: statsOct(2, 12, 36)},
		{FindingID: "F5", Severity: "P3", Sources: []string{"claude-review"}, Verdict: store.FindingRejected, CreatedAt: statsOct(2, 12, 36)},
	}); err != nil {
		t.Fatal(err)
	}

	// Round B (day 3, posted; no round.end event, so the judge run's outcome
	// counts); its result file has counts as numeric strings and junk.
	statsMkRun(t, st, statsRunSpec{pr: pr102, round: 1, role: store.RoleClaude, state: store.RunVerified, outcome: "ok",
		created: statsOct(3, 12, 0), submitted: statsOct(3, 12, 0), ended: statsOct(3, 12, 20), verified: statsOct(3, 12, 21)})
	judgeB := statsMkRun(t, st, statsRunSpec{pr: pr102, round: 1, role: store.RoleJudge, state: store.RunVerified, outcome: "posted",
		created: statsOct(3, 12, 22), submitted: statsOct(3, 12, 22), ended: statsOct(3, 12, 40), verified: statsOct(3, 12, 41),
		result: `{"findings":{"P0":"x","P1":-2,"P2":"3","P3":1,"P4":9}}`})
	if err := st.RecordFindings(ctx, judgeB.ID, pr102.ID, 1, []store.Finding{
		{FindingID: "G1", Severity: "P2", Sources: []string{"codex-review"}, Verdict: store.FindingPosted, CreatedAt: statsOct(3, 12, 41)},
	}); err != nil {
		t.Fatal(err)
	}

	// Round C (day 3): paused on a usage limit, then stopped; the latest
	// round.end wins.
	statsMkRun(t, st, statsRunSpec{pr: pr103, round: 1, role: store.RoleClaude, state: store.RunVerified, outcome: "ok",
		created: statsOct(3, 13, 0), submitted: statsOct(3, 13, 0), ended: statsOct(3, 13, 30), verified: statsOct(3, 13, 31)})
	statsMkRun(t, st, statsRunSpec{pr: pr103, round: 1, role: store.RoleJudge, state: store.RunAbandoned,
		created: statsOct(3, 13, 31), submitted: statsOct(3, 13, 31), ended: statsOct(3, 13, 35)})
	statsEvent(t, st, statsOct(3, 13, 20), "pr:talkable/talkable#103", "round.end", "round 1 ended: usage_limit", `{"outcome":"usage_limit"}`)
	statsEvent(t, st, statsOct(3, 13, 35), "pr:talkable/talkable#103", "round.end", "round 1 ended: stopped", `{"outcome":"stopped"}`)

	// Round D (day 3): still running, no judge yet.
	statsMkRun(t, st, statsRunSpec{pr: pr104, round: 1, role: store.RoleClaude, state: store.RunWorking,
		created: statsOct(3, 14, 0), submitted: statsOct(3, 14, 0)})

	// Round E began before the window and went on inside it: left out whole,
	// and so is its finding recorded before the window.
	statsMkRun(t, st, statsRunSpec{pr: pr105, round: 1, role: store.RoleClaude, state: store.RunVerified, outcome: "ok",
		created: statsAt(time.September, 25, 12, 0), submitted: statsAt(time.September, 25, 12, 0), ended: statsAt(time.September, 25, 12, 10)})
	judgeE := statsMkRun(t, st, statsRunSpec{pr: pr105, round: 1, role: store.RoleJudge, state: store.RunVerified, outcome: "posted",
		created: statsOct(1, 12, 0), submitted: statsOct(1, 12, 0), ended: statsOct(1, 12, 10), verified: statsOct(1, 12, 11),
		result: `{"findings":{"P0":5}}`})
	statsEvent(t, st, statsOct(1, 12, 10), "pr:talkable/talkable#105", "round.end", "round 1 ended: posted", `{"outcome":"posted"}`)
	if err := st.RecordFindings(ctx, judgeE.ID, pr105.ID, 1, []store.Finding{
		{FindingID: "E1", Severity: "P0", Sources: []string{"claude-review"}, Verdict: store.FindingPosted, CreatedAt: statsAt(time.September, 20, 12, 0)},
	}); err != nil {
		t.Fatal(err)
	}

	// Round F (day 2, example/widgets): the judge failed.
	statsMkRun(t, st, statsRunSpec{pr: pr7, round: 1, role: store.RoleCodexReview, state: store.RunVerified, outcome: "ok",
		created: statsOct(2, 15, 0), submitted: statsOct(2, 15, 0), ended: statsOct(2, 15, 40), verified: statsOct(2, 15, 41)})
	judgeF := statsMkRun(t, st, statsRunSpec{pr: pr7, round: 1, role: store.RoleJudge, state: store.RunVerified, outcome: "error",
		created: statsOct(2, 15, 41), submitted: statsOct(2, 15, 41), ended: statsOct(2, 15, 50)})
	if err := st.RecordFindings(ctx, judgeF.ID, pr7.ID, 1, []store.Finding{
		{FindingID: "H1", Severity: "P2", Sources: []string{"claude-review"}, Verdict: store.FindingRejected, ReasonCode: "duplicate", CreatedAt: statsOct(2, 15, 50)},
	}); err != nil {
		t.Fatal(err)
	}

	// Operations. Two events are older than the window and two have no PR
	// subject to count them under.
	deny := `{"role":"claude-review"}`
	statsEvent(t, st, statsOct(2, 12, 5), "pr:talkable/talkable#101", "agent.prompt_denied", "denied a prompt", deny)
	statsEvent(t, st, statsOct(2, 12, 15), "pr:talkable/talkable#101", "agent.prompt_denied", "denied a prompt", deny)
	statsEvent(t, st, statsOct(2, 15, 10), "pr:example/widgets#7", "agent.prompt_denied", "denied a prompt", deny)
	statsEvent(t, st, statsOct(4, 9, 0), "pr:example/widgets#7", "agent.prompt_denied", "denied a prompt", deny)
	statsEvent(t, st, statsOct(3, 12, 10), "pr:talkable/talkable#102", "round.model_fallback", "switched model", deny)
	statsEvent(t, st, statsOct(3, 13, 10), "pr:talkable/talkable#103", "round.restarted", "the PR head moved", "")
	statsEvent(t, st, statsOct(2, 15, 30), "pr:example/widgets#7", "round.restarted", "the PR head moved", "")
	statsEvent(t, st, statsAt(time.September, 20, 12, 0), "pr:talkable/talkable#101", "round.restarted", "too old", "")
	statsEvent(t, st, statsAt(time.September, 20, 12, 0), "pr:talkable/talkable#101", "agent.prompt_denied", "too old", deny)
	statsEvent(t, st, statsOct(3, 13, 0), "slot:review1", "round.restarted", "not a PR subject", "")
	statsEvent(t, st, statsOct(3, 13, 0), "pr:oops", "round.restarted", "not a PR subject", "")
}

// statsFixture is a magnum home whose registry holds statsSeed and whose CLI
// clock is statsNow.
func statsFixture(t *testing.T) *inspFixture {
	t.Helper()
	f := newInspFixture(t)
	prev := inspNow
	inspNow = func() time.Time { return statsNow }
	t.Cleanup(func() { inspNow = prev })
	st := f.store()
	st.Clock = func() time.Time { return statsNow }
	statsSeed(t, st)
	st.Close()
	return f
}

// statsDur is a statsDuration of n spans with the median and p90 in minutes.
func statsDur(n int, median, p90 int) statsDuration {
	return statsDuration{N: n, MedianSeconds: int64(median) * 60, P90Seconds: int64(p90) * 60}
}

// statsDays are the local days of the seeded work.
func statsDays() (d1, d2, d3 string) {
	return store.DayKey(statsOct(2, 12, 0)), store.DayKey(statsOct(3, 12, 0)), store.DayKey(statsOct(4, 9, 0))
}

// statsWantGroups are the groups and the total statsSeed adds up to.
func statsWantGroups() ([]statsGroup, statsGroup) {
	d1, d2, d3 := statsDays()
	groups := []statsGroup{
		{Day: d1, Repo: "example/widgets",
			Rounds:    statsRounds{Started: 1, Outcomes: map[string]int{"error": 1}},
			Durations: map[string]statsDuration{"codex-review": statsDur(1, 40, 40), "codex-judge": statsDur(1, 9, 9), "round": statsDur(1, 50, 50)},
			Sources:   map[string]*statsSource{"claude-review": {Judged: 1, Rejected: 1, Reasons: map[string]int{"duplicate": 1}}},
			Denies:    1, Restarts: 1},
		{Day: d1, Repo: "talkable/talkable",
			Rounds: statsRounds{Started: 1, Posted: 1, Outcomes: map[string]int{"posted": 1}},
			Durations: map[string]statsDuration{"claude-review": statsDur(1, 10, 10), "codex-review": statsDur(1, 20, 20),
				"codex-judge": statsDur(1, 10, 10), "round": statsDur(1, 36, 36)},
			FindingsPosted: map[string]int{"P1": 1, "P2": 2},
			Sources: map[string]*statsSource{
				"claude-review": {Judged: 3, Posted: 2, Unique: 1, Rejected: 1, Reasons: map[string]int{"unspecified": 1}},
				"codex-review":  {Judged: 2, Posted: 1, Unique: 0, Rejected: 1, Reasons: map[string]int{"style_only": 1}},
				"judge":         {Judged: 1, Posted: 1, Unique: 1},
			},
			Denies: 2},
		{Day: d2, Repo: "talkable/talkable",
			Rounds: statsRounds{Started: 3, Posted: 1, Outcomes: map[string]int{"posted": 1, "stopped": 1, "running": 1}},
			Durations: map[string]statsDuration{"claude-review": statsDur(2, 20, 30), "codex-judge": statsDur(2, 4, 18),
				"round": statsDur(2, 35, 41)},
			FindingsPosted: map[string]int{"P2": 3, "P3": 1},
			Sources:        map[string]*statsSource{"codex-review": {Judged: 1, Posted: 1, Unique: 1}},
			ModelSwitches:  1, Restarts: 1},
		{Day: d3, Repo: "example/widgets", Denies: 1},
	}
	total := statsGroup{
		Rounds: statsRounds{Started: 5, Posted: 2, Outcomes: map[string]int{"posted": 2, "error": 1, "stopped": 1, "running": 1}},
		Durations: map[string]statsDuration{"claude-review": statsDur(3, 20, 30), "codex-review": statsDur(2, 20, 40),
			"codex-judge": statsDur(4, 9, 18), "round": statsDur(4, 36, 50)},
		FindingsPosted: map[string]int{"P1": 1, "P2": 5, "P3": 1},
		Sources: map[string]*statsSource{
			"claude-review": {Judged: 4, Posted: 2, Unique: 1, Rejected: 2, Reasons: map[string]int{"unspecified": 1, "duplicate": 1}},
			"codex-review":  {Judged: 3, Posted: 2, Unique: 1, Rejected: 1, Reasons: map[string]int{"style_only": 1}},
			"judge":         {Judged: 1, Posted: 1, Unique: 1},
		},
		ModelSwitches: 1, Denies: 4, Restarts: 2,
	}
	return groups, total
}

// statsJSON is v as indented JSON: empty and nil maps look alike, as in the
// command's output.
func statsJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestStatsGatherAddsUpPerDayAndRepo(t *testing.T) {
	f := statsFixture(t)
	if err := f.Ctx.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	since := statsNow.Add(-7 * 24 * time.Hour)
	r, err := statsGather(context.Background(), f.store(), f.Ctx.Layout, f.Ctx.Config, since, statsNow, "")
	if err != nil {
		t.Fatal(err)
	}
	groups, total := statsWantGroups()
	if got, want := statsJSON(t, r.Groups), statsJSON(t, groups); got != want {
		t.Fatalf("groups =\n%s\nwant\n%s", got, want)
	}
	if got, want := statsJSON(t, r.Total), statsJSON(t, total); got != want {
		t.Fatalf("total =\n%s\nwant\n%s", got, want)
	}
	if r.Repo != "" || !r.Since.Equal(since) || !r.Until.Equal(statsNow) {
		t.Fatalf("window = %v .. %v repo %q", r.Since, r.Until, r.Repo)
	}
	// Three claude-review turns of 10, 20 and 30 minutes: the median is the
	// middle one and the p90 the longest.
	if d := r.Total.Durations["claude-review"]; d.N != 3 || d.MedianSeconds != 20*60 || d.P90Seconds != 30*60 {
		t.Fatalf("claude-review durations = %+v", d)
	}
	// The window's edge: a round that began a minute before it is out.
	late, err := statsGather(context.Background(), f.store(), f.Ctx.Layout, f.Ctx.Config, statsOct(2, 12, 1), statsNow, "")
	if err != nil {
		t.Fatal(err)
	}
	if late.Total.Rounds.Started != 4 { // A (12:00) is out, B, C, D and F are in
		t.Fatalf("started since 12:01 on day 2 = %d, want 4", late.Total.Rounds.Started)
	}
}

func TestStatsGatherKeepsOneRepository(t *testing.T) {
	f := statsFixture(t)
	if err := f.Ctx.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	r, err := statsGather(context.Background(), f.store(), f.Ctx.Layout, f.Ctx.Config, statsNow.Add(-7*24*time.Hour), statsNow, "example/widgets")
	if err != nil {
		t.Fatal(err)
	}
	groups, _ := statsWantGroups()
	if got, want := statsJSON(t, r.Groups), statsJSON(t, []statsGroup{groups[0], groups[3]}); got != want {
		t.Fatalf("groups =\n%s\nwant\n%s", got, want)
	}
	tot := r.Total
	if r.Repo != "example/widgets" || tot.Rounds.Started != 1 || tot.Denies != 2 || tot.Restarts != 1 || tot.ModelSwitches != 0 ||
		tot.Sources["claude-review"] == nil || tot.Sources["claude-review"].Judged != 1 || tot.Sources["codex-review"] != nil ||
		len(tot.FindingsPosted) != 0 {
		t.Fatalf("total = %s", statsJSON(t, tot))
	}
}

func TestStatsParseSince(t *testing.T) {
	now := statsNow
	for in, want := range map[string]time.Time{
		"7d":         now.Add(-7 * 24 * time.Hour),
		" 1d ":       now.Add(-24 * time.Hour),
		"36h":        now.Add(-36 * time.Hour),
		"90m":        now.Add(-90 * time.Minute),
		"2026-10-01": time.Date(2026, 10, 1, 0, 0, 0, 0, time.Local),
		"2026-10-04": time.Date(2026, 10, 4, 0, 0, 0, 0, time.Local),
		"36500d":     now.Add(-36500 * 24 * time.Hour),
	} {
		got, err := statsParseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("statsParseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "x", "0d", "-3d", "7", "1.5d", "d", "0h", "-2h", "2026-13-01", "2026-10-05", "36501d", "2026-10-4"} {
		if got, err := statsParseSince(in, now); err == nil {
			t.Errorf("statsParseSince(%q) = %v, want an error", in, got)
		}
	}
}

func TestStatsRankIsNearestRank(t *testing.T) {
	min10 := func(n ...int) []time.Duration {
		var out []time.Duration
		for _, m := range n {
			out = append(out, time.Duration(m)*time.Minute)
		}
		return out
	}
	for _, c := range []struct {
		spans    []time.Duration
		med, p90 time.Duration
	}{
		{min10(10, 20, 30), 20 * time.Minute, 30 * time.Minute},
		{min10(7), 7 * time.Minute, 7 * time.Minute},
		{min10(1, 2), time.Minute, 2 * time.Minute},
		{min10(1, 2, 3, 4, 5, 6, 7, 8, 9, 10), 5 * time.Minute, 9 * time.Minute},
	} {
		if got := statsRank(c.spans, 50); got != c.med {
			t.Errorf("median of %v = %v, want %v", c.spans, got, c.med)
		}
		if got := statsRank(c.spans, 90); got != c.p90 {
			t.Errorf("p90 of %v = %v, want %v", c.spans, got, c.p90)
		}
	}
}

// statsRR builds one run of a synthetic round for statsCompute.
func statsRR(id string, pr int64, number, round int, role, state string, created time.Time) store.RoundRun {
	return store.RoundRun{Repo: "talkable/talkable", Number: number,
		Run: store.Run{ID: id, PRID: pr, Round: round, Role: role, Kind: store.RunInitial, State: state, CreatedAt: created}}
}

func statsEnd(at time.Time, subject, msg, data string) store.Event {
	ev := store.Event{At: at, Subject: &subject, Kind: "round.end", Message: msg}
	if data != "" {
		ev.Data = json.RawMessage(data)
	}
	return ev
}

func TestStatsComputeEdges(t *testing.T) {
	t0 := statsOct(3, 10, 0)
	since := t0.Add(-time.Hour)
	isJudge := func(role string) bool { return role == store.RoleJudge }

	// Round 2 of PR 5: three judge runs; the result of the last one that has
	// a result counts, and the latest round.end (its Data) decides the outcome.
	earlier := statsRR("j1", 1, 5, 2, store.RoleJudge, store.RunVerified, t0)
	earlier.ResultJSON = new(`{"findings":{"P0":9}}`)
	later := statsRR("j2", 1, 5, 2, store.RoleJudge, store.RunVerified, t0.Add(time.Hour))
	later.ResultJSON = new(`{"findings":{"P1":1,"p2":"2","P3":2.5}}`)
	noResult := statsRR("j3", 1, 5, 2, store.RoleJudge, store.RunVerified, t0.Add(2*time.Hour))
	// Round 3: only a message tells the outcome (a trailing error text follows it).
	msgOnly := statsRR("m1", 1, 5, 3, store.RoleClaude, store.RunFailed, t0)
	// Round 1 of PR 6: a negative span and no judge; nothing finished is
	// timed, a missing end time gives no round duration.
	skew := statsRR("s1", 2, 6, 1, store.RoleClaude, store.RunVerified, t0)
	skew.SubmittedAt, skew.EndedAt = statsOpt(t0.Add(10*time.Minute)), statsOpt(t0.Add(5*time.Minute))
	noEnd := statsRR("s2", 2, 6, 1, store.RoleCodexReview, store.RunAbandoned, t0)
	// Round 1 of PR 7: abandoned without any end time and no outcome.
	lost := statsRR("l1", 3, 7, 1, store.RoleClaude, store.RunAbandoned, t0)
	events := []store.Event{
		statsEnd(t0.Add(time.Minute), "pr:talkable/talkable#5", "round 2 ended: error: boom", `{"outcome":"error"}`),
		statsEnd(t0.Add(3*time.Hour), "pr:talkable/talkable#5", "round 2 ended: posted", `{"outcome":"posted"}`),
		statsEnd(t0.Add(time.Minute), "pr:talkable/talkable#5", "round 3 ended: needs_attention: no result", ""),
		statsEnd(t0.Add(time.Minute), "pr:talkable/talkable#5", "not a round end", `{"outcome":"posted"}`),
		{At: t0, Kind: "round.end", Message: "round 1 ended: posted"}, // no subject
	}
	runs := []store.RoundRun{earlier, later, noResult, msgOnly, skew, noEnd, lost}

	r := statsCompute(runs, nil, events, isJudge, since, t0.Add(4*time.Hour), "")
	if len(r.Groups) != 1 {
		t.Fatalf("groups = %s", statsJSON(t, r.Groups))
	}
	tot := r.Total
	if tot.Rounds.Started != 4 || tot.Rounds.Posted != 1 ||
		!reflect.DeepEqual(tot.Rounds.Outcomes, map[string]int{"posted": 1, "needs_attention": 1, "unknown": 2}) {
		t.Errorf("rounds = %+v", tot.Rounds)
	}
	if !reflect.DeepEqual(tot.FindingsPosted, map[string]int{"P1": 1, "P2": 2}) {
		t.Errorf("findings_posted = %v", tot.FindingsPosted)
	}
	// Spans: only PR 6 has end times. Its claude-review span (submitted after
	// it ended) is clamped to 0; its round runs from the round's first run to
	// that end. The judge runs of PR 5 never ended, so nothing of them is timed.
	if d, ok := tot.Durations["claude-review"]; !ok || d.N != 1 || d.MedianSeconds != 0 {
		t.Errorf("negative span = %+v (%v)", d, ok)
	}
	if d, ok := tot.Durations["round"]; !ok || d.N != 1 || d.MedianSeconds != 300 {
		t.Errorf("round of the skewed run = %+v (%v)", d, ok)
	}
	if _, ok := tot.Durations[store.RoleJudge]; ok {
		t.Errorf("a judge without end times has a duration: %+v", tot.Durations)
	}
	if _, ok := tot.Durations["codex-review"]; ok {
		t.Errorf("a role without an end time has a duration: %+v", tot.Durations)
	}

	// A nil judge predicate finds no judge runs: no findings counted.
	r = statsCompute(runs, nil, events, nil, since, t0.Add(4*time.Hour), "")
	if len(r.Total.FindingsPosted) != 0 || r.Total.Rounds.Posted != 1 {
		t.Errorf("without a judge: %+v", r.Total)
	}
	// An unrelated repository leaves nothing.
	if r = statsCompute(runs, nil, events, isJudge, since, t0, "example/widgets"); len(r.Groups) != 0 || r.Total.Rounds.Started != 0 {
		t.Errorf("other repo: %s", statsJSON(t, r))
	}
}

// statsOwnPassRound is a finished round of PR 5: claude-review from 1m to
// 19m, the judge's own pass (kind own_pass) prompted with it from 1m to
// 16m, and the judge's main run, created up front, prompted at 20m and
// ended at 34m.
func statsOwnPassRound(t0 time.Time) (judge, own store.RoundRun, runs []store.RoundRun) {
	claude := statsRR("c", 1, 5, 1, store.RoleClaude, store.RunVerified, t0.Add(time.Minute))
	claude.SubmittedAt, claude.EndedAt = statsOpt(t0.Add(time.Minute)), statsOpt(t0.Add(19*time.Minute))
	judge = statsRR("j", 1, 5, 1, store.RoleJudge, store.RunVerified, t0.Add(time.Minute))
	judge.SubmittedAt, judge.EndedAt, judge.VerifiedAt = statsOpt(t0.Add(20*time.Minute)), statsOpt(t0.Add(34*time.Minute)), statsOpt(t0.Add(35*time.Minute))
	own = statsRR("o", 1, 5, 1, store.RoleJudge, store.RunVerified, t0.Add(time.Minute+time.Second))
	own.Kind = store.RunOwnPass
	own.SubmittedAt, own.EndedAt = statsOpt(t0.Add(time.Minute)), statsOpt(t0.Add(16*time.Minute))
	return judge, own, []store.RoundRun{claude, judge, own}
}

// The judge's own pass is timed under "<role> own pass", so the judge's
// durations are its main run's alone and do not start with the reviewers.
func TestStatsDurationsKeepOwnPassApart(t *testing.T) {
	t0 := statsOct(3, 10, 0)
	_, _, runs := statsOwnPassRound(t0)
	r := statsCompute(runs, nil, nil, func(role string) bool { return role == store.RoleJudge }, t0.Add(-time.Hour), t0.Add(time.Hour), "")
	for role, secs := range map[string]int64{"claude-review": 18 * 60, "codex-judge own pass": 15 * 60, "codex-judge": 14 * 60, "round": 34 * 60} {
		if d, ok := r.Total.Durations[role]; !ok || d.N != 1 || d.MedianSeconds != secs {
			t.Errorf("%s = %+v (%v), want one of %ds", role, d, ok, secs)
		}
	}
}

// The round's outcome and the findings it posted come from the judge's main
// run, never from its own pass, though the own pass was created after it.
func TestStatsJudgeResultIgnoresTheOwnPass(t *testing.T) {
	t0 := statsOct(3, 10, 0)
	judge, own, _ := statsOwnPassRound(t0)
	judge.Outcome, judge.ResultJSON = new("posted"), new(`{"findings":{"P1":2}}`)
	own.Outcome, own.ResultJSON = new("error"), new(`{"findings":{"P0":5}}`)
	r := statsCompute([]store.RoundRun{judge, own}, nil, nil, func(role string) bool { return role == store.RoleJudge },
		t0.Add(-time.Hour), t0.Add(time.Hour), "")
	if !reflect.DeepEqual(r.Total.Rounds.Outcomes, map[string]int{"posted": 1}) || !reflect.DeepEqual(r.Total.FindingsPosted, map[string]int{"P1": 2}) {
		t.Errorf("outcomes = %v, findings posted = %v; want posted, P1 2", r.Total.Rounds.Outcomes, r.Total.FindingsPosted)
	}
}

// A re-review's result counts only what it posts as new: findings still
// open from earlier reviews go into previous_findings.open, and a source
// that raises one again is a duplicate. About 21 of 134 posted findings
// since 10-05 repeated an earlier round's, mostly under `judge`, so stats
// overstated the own pass. One new P2 and two still-open P1s: FINDINGS
// POSTED counts the P2, SOURCES one posted finding for codex-review and none
// for the judge.
func TestStatsCountOnlyTheNewFindingsOfAReReview(t *testing.T) {
	t0 := statsOct(3, 10, 0)
	judge := statsRR("j", 1, 5, 2, store.RoleJudge, store.RunVerified, t0)
	judge.Kind, judge.Outcome = store.RunRereview, new("posted")
	judge.SubmittedAt, judge.EndedAt, judge.VerifiedAt = statsOpt(t0), statsOpt(t0.Add(10*time.Minute)), statsOpt(t0.Add(11*time.Minute))
	judge.ResultJSON = new(`{"status":"posted","verdict":"blocking","findings":{"P0":0,"P1":0,"P2":1,"P3":0},` +
		`"previous_findings":{"fixed":0,"open":{"P0":0,"P1":2,"P2":0,"P3":0},"answered":0,"rebutted":0}}`)
	fs := []store.Finding{
		{FindingID: "F1", Severity: "P2", Sources: []string{"codex-review"}, Verdict: store.FindingPosted, CreatedAt: t0.Add(11 * time.Minute), Repo: "talkable/talkable"},
		{FindingID: "F2", Severity: "P1", Sources: []string{"judge"}, Verdict: store.FindingRejected, ReasonCode: "duplicate", CreatedAt: t0.Add(11 * time.Minute), Repo: "talkable/talkable"},
	}
	r := statsCompute([]store.RoundRun{judge}, fs, nil, func(role string) bool { return role == store.RoleJudge }, t0.Add(-time.Hour), t0.Add(time.Hour), "")
	if !reflect.DeepEqual(r.Total.FindingsPosted, map[string]int{"P2": 1}) {
		t.Errorf("findings posted = %v, want P2 1", r.Total.FindingsPosted)
	}
	if s := r.Total.Sources["codex-review"]; s == nil || s.Judged != 1 || s.Posted != 1 || s.Unique != 1 {
		t.Errorf("codex-review = %+v, want 1 posted", s)
	}
	if s := r.Total.Sources[statsJudgeSource]; s == nil || s.Posted != 0 || s.Rejected != 1 || s.Reasons["duplicate"] != 1 {
		t.Errorf("judge = %+v, want none posted and one duplicate", s)
	}
}

func TestStatsComputeSourcesDeduplicatesAndSkipsEmpty(t *testing.T) {
	t0 := statsOct(3, 10, 0)
	fs := []store.Finding{
		{FindingID: "A", Sources: []string{"claude-review", "claude-review"}, Verdict: store.FindingPosted, CreatedAt: t0, Repo: "talkable/talkable"},
		{FindingID: "B", Sources: nil, Verdict: store.FindingPosted, CreatedAt: t0, Repo: "talkable/talkable"},
		{FindingID: "C", Sources: []string{"codex-review"}, Verdict: store.FindingRejected, ReasonCode: "duplicate", CreatedAt: t0, Repo: "example/widgets"},
	}
	r := statsCompute(nil, fs, nil, nil, t0.Add(-time.Hour), t0.Add(time.Hour), "")
	if len(r.Groups) != 2 {
		t.Fatalf("groups = %s", statsJSON(t, r.Groups))
	}
	if s := r.Total.Sources["claude-review"]; s == nil || s.Judged != 1 || s.Posted != 1 || s.Unique != 1 {
		t.Errorf("a source named twice counts once: %+v", s)
	}
	if s := r.Total.Sources["codex-review"]; s == nil || s.Rejected != 1 || s.Reasons["duplicate"] != 1 || s.Posted != 0 {
		t.Errorf("rejected source: %+v", s)
	}
}

func TestStatsSubjectRepo(t *testing.T) {
	for in, want := range map[string]string{
		"pr:talkable/talkable#101": "talkable/talkable",
		"pr:example/widgets#7":     "example/widgets",
	} {
		if got, ok := statsSubjectRepo(in); !ok || got != want {
			t.Errorf("statsSubjectRepo(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "pr:", "pr:oops", "pr:7", "pr:a/b", "pr:a/b#x", "pr:a/b#0", "pr:/b#1", "pr:a/#1", "pr:a/b/c#1", "slot:review1", "request:7"} {
		if got, ok := statsSubjectRepo(in); ok {
			t.Errorf("statsSubjectRepo(%q) = %q, want none", in, got)
		}
	}
}

// statsKeys are the sorted keys of a decoded JSON object.
func statsKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func statsObj(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%v is not a JSON object", v)
	}
	return m
}

func TestStatsCommandJSON(t *testing.T) {
	f := statsFixture(t)
	if code := f.run("stats", "--json"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, f.Err.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(f.Out.Bytes(), &doc); err != nil {
		t.Fatalf("%v\n%s", err, f.Out.String())
	}
	if got := statsKeys(doc); !slices.Equal(got, []string{"agent_seconds", "approvals", "convergence", "groups", "since", "top_prs", "total",
		"until", "value"}) {
		t.Fatalf("top-level keys = %v", got)
	}
	// Convergence and approvals are there with nothing to count (the seed
	// posted no review GitHub numbered, and no watch approves as the
	// operator).
	conv := statsObj(t, doc["convergence"])
	if got := statsKeys(conv); !slices.Equal(got, []string{"full_pass_findings", "open_five_plus", "rereview_findings", "rows"}) {
		t.Errorf("convergence keys = %v", got)
	}
	if got := statsKeys(statsObj(t, conv["rereview_findings"])); !slices.Equal(got, []string{"fallout", "missed_earlier", "missed_earlier_share", "new"}) {
		t.Errorf("rereview_findings keys = %v", got)
	}
	if got := statsKeys(statsObj(t, conv["open_five_plus"])); !slices.Equal(got, []string{"others", "own"}) {
		t.Errorf("open_five_plus keys = %v", got)
	}
	if rows, ok := conv["rows"].([]any); !ok || len(rows) != 0 {
		t.Errorf("convergence rows = %v, want []", conv["rows"])
	}
	if a, ok := doc["approvals"].([]any); !ok || len(a) != 0 {
		t.Errorf("approvals = %v, want []", doc["approvals"])
	}
	if since, err := time.Parse(time.RFC3339, doc["since"].(string)); err != nil || !since.Equal(statsNow.Add(-7*24*time.Hour)) {
		t.Fatalf("since = %v (%v)", doc["since"], err)
	}
	if until, err := time.Parse(time.RFC3339, doc["until"].(string)); err != nil || !until.Equal(statsNow) {
		t.Fatalf("until = %v (%v)", doc["until"], err)
	}
	groups := doc["groups"].([]any)
	if len(groups) != 4 {
		t.Fatalf("%d groups", len(groups))
	}
	d1, _, _ := statsDays()
	g1 := statsObj(t, groups[1]) // day 1, talkable/talkable: every section
	if g1["day"] != d1 || g1["repo"] != "talkable/talkable" {
		t.Fatalf("group 1 = %v", g1)
	}
	want := []string{"day", "denies", "durations", "findings_posted", "fix_cycles", "model_switches", "repo", "restarts", "rounds", "sources"}
	if got := statsKeys(g1); !slices.Equal(got, want) {
		t.Fatalf("group keys = %v, want %v", got, want)
	}
	if got := statsKeys(statsObj(t, g1["rounds"])); !slices.Equal(got, []string{"outcomes", "posted", "started"}) {
		t.Errorf("rounds keys = %v", got)
	}
	dur := statsObj(t, statsObj(t, g1["durations"])["claude-review"])
	if got := statsKeys(dur); !slices.Equal(got, []string{"median_seconds", "n", "p90_seconds"}) || dur["median_seconds"] != 600.0 {
		t.Errorf("duration = %v", dur)
	}
	src := statsObj(t, statsObj(t, g1["sources"])["claude-review"])
	if got := statsKeys(src); !slices.Equal(got, []string{"judged", "posted", "reasons", "rejected", "unique"}) {
		t.Errorf("source keys = %v", got)
	}
	if got := statsObj(t, g1["findings_posted"]); got["P1"] != 1.0 || got["P2"] != 2.0 || len(got) != 2 {
		t.Errorf("findings_posted = %v", got)
	}
	// A group with operations only keeps the counts and drops the empty maps.
	g3 := statsObj(t, groups[3])
	if got := statsKeys(g3); !slices.Equal(got, []string{"day", "denies", "fix_cycles", "model_switches", "repo", "restarts", "rounds"}) {
		t.Errorf("operations-only group keys = %v", got)
	}
	if got := statsObj(t, g3["rounds"]); got["started"] != 0.0 || got["posted"] != 0.0 || len(got) != 2 {
		t.Errorf("empty rounds = %v", got)
	}
	// The total has no day or repository.
	tot := statsObj(t, doc["total"])
	want = []string{"denies", "durations", "findings_posted", "fix_cycles", "model_switches", "restarts", "rounds", "sources"}
	if got := statsKeys(tot); !slices.Equal(got, want) {
		t.Errorf("total keys = %v, want %v", got, want)
	}
	if statsObj(t, tot["rounds"])["started"] != 5.0 || tot["denies"] != 4.0 {
		t.Errorf("total = %v", tot)
	}

	// --repo keeps one repository (a bare name takes daemon.default_repo's owner) and says so.
	for _, arg := range []string{"talkable/talkable", "talkable"} {
		if code := f.run("stats", "--json", "--repo", arg); code != 0 {
			t.Fatalf("--repo %s: code %d, stderr %s", arg, code, f.Err.String())
		}
		doc = nil
		if err := json.Unmarshal(f.Out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc["repo"] != "talkable/talkable" || len(doc["groups"].([]any)) != 2 ||
			statsObj(t, statsObj(t, doc["total"])["rounds"])["started"] != 4.0 {
			t.Errorf("--repo %s: %s", arg, f.Out.String())
		}
	}
}

// statsLines are the output's lines with runs of blanks folded to one space.
func statsLines(out string) []string {
	var lines []string
	for l := range strings.SplitSeq(out, "\n") {
		lines = append(lines, strings.Join(strings.Fields(l), " "))
	}
	return lines
}

func TestStatsCommandText(t *testing.T) {
	f := statsFixture(t)
	if code := f.run("stats"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, f.Err.String())
	}
	out := f.Out.String()
	d1, d2, d3 := statsDays()
	lines := statsLines(out)
	header := "stats since " + statsNow.Add(-7*24*time.Hour).Format(statsTimeFmt) + " (7d), all repositories"
	if lines[0] != header {
		t.Fatalf("header = %q, want %q", lines[0], header)
	}
	want := []string{
		"ROUNDS",
		"DAY REPO STARTED POSTED OTHER",
		d1 + " example/widgets 1 0 error 1",
		d1 + " talkable/talkable 1 1",
		d2 + " talkable/talkable 3 1 running 1, stopped 1",
		"all 5 2 error 1, running 1, stopped 1",
		"FINDINGS POSTED",
		"DAY REPO P0 P1 P2 P3",
		d1 + " talkable/talkable 0 1 2 0",
		d2 + " talkable/talkable 0 0 3 1",
		"all 0 1 5 1",
		"DURATIONS",
		"ROLE N MEDIAN P90",
		"claude-review 3 20m 30m",
		"codex-judge 4 9m 18m",
		"codex-review 2 20m 40m",
		"round 4 36m 50m",
		"SOURCES",
		"SOURCE JUDGED POSTED UNIQUE ACCEPTED REJECTED",
		"claude-review 4 2 1 50% 2: duplicate 1, unspecified 1",
		"codex-review 3 2 1 67% 1: style_only 1",
		"judge 1 1 1 100% 0",
		"OPERATIONS",
		"DAY REPO MODEL SWITCHES DENIES RESTARTS",
		d1 + " example/widgets 0 1 1",
		d1 + " talkable/talkable 0 2 0",
		d2 + " talkable/talkable 1 0 1",
		d3 + " example/widgets 0 1 0",
		"all 1 4 2",
	}
	at := 0 // the rows come in this order
	for _, w := range want {
		i := slices.Index(lines[at:], w)
		if i < 0 {
			t.Fatalf("missing line %q (after line %d) in\n%s", w, at, out)
		}
		at += i + 1
	}
	// A day with operations only has no rounds row.
	if slices.Contains(lines, d3+" example/widgets 0 0") {
		t.Errorf("empty rounds row in\n%s", out)
	}
	// With --repo the header names the repository. 3d back from the morning
	// of day 4 reaches round F, the only round of example/widgets.
	if code := f.run("stats", "--repo", "example/widgets", "--since", "3d"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, f.Err.String())
	}
	lines = statsLines(f.Out.String())
	if want := "stats since " + statsNow.Add(-3*24*time.Hour).Format(statsTimeFmt) + " (3d), example/widgets"; lines[0] != want {
		t.Errorf("header = %q, want %q", lines[0], want)
	}
	if !slices.Contains(lines, "all 1 0 error 1") || !slices.Contains(lines, "codex-review 1 40m 40m") {
		t.Errorf("--since 3d --repo example/widgets:\n%s", f.Out.String())
	}
	if strings.Contains(f.Out.String(), "talkable/talkable") {
		t.Errorf("other repository in\n%s", f.Out.String())
	}
	// 36h back reaches only day 4: the morning's denied prompt, no round.
	if code := f.run("stats", "--repo", "example/widgets", "--since", "36h"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, f.Err.String())
	}
	lines = statsLines(f.Out.String())
	if want := "stats since " + statsNow.Add(-36*time.Hour).Format(statsTimeFmt) + " (36h), example/widgets"; lines[0] != want {
		t.Errorf("header = %q, want %q", lines[0], want)
	}
	if !slices.Contains(lines, "all 0 1 0") || slices.Contains(lines, "ROUNDS") {
		t.Errorf("--since 36h --repo example/widgets:\n%s", f.Out.String())
	}
}

func TestStatsCommandNothingInTheWindow(t *testing.T) {
	f := newInspFixture(t)
	prev := inspNow
	inspNow = func() time.Time { return statsNow }
	t.Cleanup(func() { inspNow = prev })
	f.store().Close()
	if code := f.run("stats"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, f.Err.String())
	}
	since := statsNow.Add(-7 * 24 * time.Hour).Format(statsTimeFmt)
	want := "stats since " + since + " (7d), all repositories\n\nno rounds since " + since + "\n"
	if f.Out.String() != want {
		t.Fatalf("out = %q, want %q", f.Out.String(), want)
	}
	// The seeded registry has nothing in a window that ended before it.
	g := statsFixture(t)
	if code := g.run("stats", "--since", "2026-10-04"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, g.Err.String())
	}
	if out := g.Out.String(); !strings.Contains(out, "OPERATIONS") || strings.Contains(out, "ROUNDS") {
		t.Fatalf("a window with operations only:\n%s", out)
	}
	if code := g.run("stats", "--json", "--since", "30m"); code != 0 || !strings.Contains(g.Out.String(), `"groups": []`) {
		t.Fatalf("empty window json (code %d):\n%s", code, g.Out.String())
	}
}

func TestStatsUsageErrors(t *testing.T) {
	f := statsFixture(t)
	for name, args := range map[string][]string{
		"bad since":         {"--since", "soon"},
		"zero days":         {"--since", "0d"},
		"future date":       {"--since", "2026-10-05"},
		"positional":        {"extra"},
		"repo with slashes": {"--repo", "a/b/c"},
	} {
		if code := f.run("stats", args...); code != 2 {
			t.Errorf("%s: code %d, want 2 (stderr %s)", name, code, f.Err.String())
			continue
		}
		if !strings.Contains(f.Err.String(), "usage: magnum stats ") || f.Out.Len() != 0 {
			t.Errorf("%s: stderr %q, stdout %q", name, f.Err.String(), f.Out.String())
		}
	}
	if code := f.run("stats", "--nope"); code != 2 {
		t.Errorf("unknown flag: code %d, want 2", code)
	}
}

// TestStatsCountsHowAuthorsAnsweredBySourceAndPriority: the declines the
// retro stored in the window count by outcome under each source of their
// finding (every source that raised it; "unknown" without a findings row)
// and under its priority, in the JSON and in two text tables; one stored
// before the window and, under --repo, another repository's are left out.
func TestStatsCountsHowAuthorsAnsweredBySourceAndPriority(t *testing.T) {
	f := statsFixture(t)
	st := f.store()
	ctx := context.Background()
	pr := func(full string, number int) store.PR {
		t.Helper()
		repo, err := st.RepoByFullName(ctx, full)
		if err != nil {
			t.Fatal(err)
		}
		p, err := st.PRByRepoNumber(ctx, repo.ID, number)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	pr101, pr7 := pr("talkable/talkable", 101), pr("example/widgets", 7)
	rows := map[string]int64{} // finding id -> findings row
	for _, p := range []store.PR{pr101, pr7} {
		fs, err := st.FindingsByPR(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, fd := range fs {
			rows[fd.FindingID] = fd.ID
		}
	}
	add := func(p store.PR, id int64, at time.Time, finding, priority, outcome string) {
		t.Helper()
		st.Clock = func() time.Time { return at }
		d := store.Decline{PRID: p.ID, SourceURL: p.URL + "#discussion_r" + strconv.FormatInt(id, 10), CommentID: id,
			ReviewedSHA: "abcdef0123456789", Priority: priority, Outcome: outcome}
		if finding != "" {
			row := rows[finding]
			d.FindingRowID = &row
		}
		if outcome == store.DeclineDeclined || outcome == store.DeclineArgued {
			d.Verdict = store.VerdictRight
		}
		if _, err := st.UpsertDecline(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	add(pr101, 1, statsOct(3, 9, 0), "F2", "P1", store.DeclineDeclined) // claude-review and codex-review
	add(pr101, 2, statsOct(3, 9, 0), "F1", "P2", store.DeclineFixed)    // claude-review
	add(pr101, 3, statsOct(3, 9, 0), "F4", "P2", store.DeclineArgued)   // the judge's own pass
	add(pr101, 4, statsOct(3, 9, 0), "", "", store.DeclineQuestion)     // no findings row, no priority
	add(pr101, 5, statsAt(time.September, 20, 9, 0), "F1", "P2", store.DeclineDeclined)
	add(pr7, 6, statsOct(3, 9, 0), "H1", "P2", store.DeclineDeferred) // claude-review
	// A simplification refused for cost alone, linked by position to the
	// claude-review finding F1, and two with the titles learn stored before
	// 2026-10-12: raw answers, under their own label.
	st.Clock = func() time.Time { return statsOct(3, 9, 0) }
	f1 := rows["F1"]
	for i, s := range []struct {
		title, outcome, verdict string
		row                     *int64
	}{
		{"Simplification: A shared helper removes two copies.", store.DeclineDeclined, store.VerdictRight, &f1},
		{"Simplification (optional)", store.DeclineFixed, "", nil},
		{"Simplification** (optional, no reply needed)", store.DeclineArgued, store.VerdictRight, nil},
	} {
		if _, err := st.UpsertDecline(ctx, store.Decline{PRID: pr101.ID, SourceURL: pr101.URL + "#discussion_r" + strconv.Itoa(7+i), CommentID: int64(7 + i),
			FindingRowID: s.row, ReviewedSHA: "abcdef0123456789", Title: s.title, Outcome: s.outcome, Verdict: s.verdict}); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	if code := f.run("stats", "--json"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, f.Err.String())
	}
	var doc struct {
		Answered statsAnswered `json:"answered"`
	}
	if err := json.Unmarshal(f.Out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	wantSource := map[string]map[string]int{
		"claude-review":  {store.DeclineDeclined: 1, store.DeclineFixed: 1, store.DeclineDeferred: 1},
		"codex-review":   {store.DeclineDeclined: 1},
		"judge":          {store.DeclineArgued: 1},
		"simplification": {store.DeclineFixed: 1, store.DeclineDeclined: 1, store.DeclineArgued: 1},
		"unknown":        {store.DeclineQuestion: 1},
	}
	wantPriority := map[string]map[string]int{
		"P1":             {store.DeclineDeclined: 1},
		"P2":             {store.DeclineFixed: 1, store.DeclineArgued: 1, store.DeclineDeferred: 1},
		"simplification": {store.DeclineFixed: 1, store.DeclineDeclined: 1, store.DeclineArgued: 1},
		"unknown":        {store.DeclineQuestion: 1},
	}
	if !reflect.DeepEqual(doc.Answered.BySource, wantSource) || !reflect.DeepEqual(doc.Answered.ByPriority, wantPriority) {
		t.Fatalf("answered = %+v\nwant by source %v, by priority %v", doc.Answered, wantSource, wantPriority)
	}

	if code := f.run("stats", "--repo", "talkable/talkable"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, f.Err.String())
	}
	out := f.Out.String()
	lines := statsLines(out)
	want := []string{
		"FINDINGS ANSWERED BY SOURCE",
		"SOURCE FIXED DECLINED DEFERRED ARGUED QUESTION UNRELATED",
		"claude-review 1 1 0 0 0 0",
		"codex-review 0 1 0 0 0 0",
		"judge 0 0 0 1 0 0",
		"simplification 1 1 0 1 0 0",
		"unknown 0 0 0 0 1 0",
		"FINDINGS ANSWERED BY PRIORITY",
		"PRIORITY FIXED DECLINED DEFERRED ARGUED QUESTION UNRELATED",
		"P1 0 1 0 0 0 0",
		"P2 1 0 0 1 0 0",
		"simplification 1 1 0 1 0 0",
		"unknown 0 0 0 0 1 0",
	}
	at := 0
	for _, w := range want {
		i := slices.Index(lines[at:], w)
		if i < 0 {
			t.Fatalf("missing line %q (after line %d) in\n%s", w, at, out)
		}
		at += i + 1
	}
}

// statsFixRound seeds a PR's review round and the fix cycle that follows it:
// the review (reviewer and judge) at 12:00 on day, the whiteboard writer's
// run (round round, kind whiteboard, in the round of the review as the
// whiteboard job records it) right after the judge, and the fixer's run
// (round round, kind fix, as the fix job records it: in the round of the
// review it fixes) an hour after the judge ended.
func statsFixRound(t *testing.T, st *store.Store, pr store.PR, round int, day time.Time, judgeKind string) {
	t.Helper()
	statsMkRun(t, st, statsRunSpec{pr: pr, round: round, role: store.RoleClaude, state: store.RunVerified, outcome: "ok",
		created: day, submitted: day, ended: day.Add(10 * time.Minute), verified: day.Add(11 * time.Minute)})
	statsMkRun(t, st, statsRunSpec{pr: pr, round: round, role: store.RoleJudge, kind: judgeKind, state: store.RunVerified, outcome: "posted",
		created: day.Add(12 * time.Minute), submitted: day.Add(12 * time.Minute), ended: day.Add(29 * time.Minute), verified: day.Add(30 * time.Minute),
		result: `{"findings":{"P2":2}}`})
	statsMkRun(t, st, statsRunSpec{pr: pr, round: round, role: "claude-whiteboard", kind: store.RunWhiteboard, state: store.RunVerified, outcome: "done",
		created: day.Add(35 * time.Minute), submitted: day.Add(35 * time.Minute), ended: day.Add(50 * time.Minute), verified: day.Add(51 * time.Minute)})
	statsMkRun(t, st, statsRunSpec{pr: pr, round: round, role: "claude-fix", kind: store.RunFix, state: store.RunVerified, outcome: "pushed",
		created: day.Add(90 * time.Minute), submitted: day.Add(90 * time.Minute), ended: day.Add(130 * time.Minute), verified: day.Add(131 * time.Minute)})
}

// The fix job's runs (kind fix) are fix cycles, counted per day and
// repository beside the rounds: the fixer runs in the round of the review it
// fixes, so a cycle is no round of its own and does not stretch the round it
// follows, add a duration under its role or hold its outcome back. The
// whiteboard job's runs (kind whiteboard) are left out the same way, and
// counted nowhere.
func TestStatsCountsFixCycles(t *testing.T) {
	f := newInspFixture(t)
	prev := inspNow
	inspNow = func() time.Time { return statsNow }
	t.Cleanup(func() { inspNow = prev })
	st := f.store()
	st.Clock = func() time.Time { return statsNow }
	_, pr301 := inspSeedPR(t, st, "talkable/talkable", 301, store.PRReviewed, nil)
	_, pr7 := inspSeedPR(t, st, "example/widgets", 7, store.PRReviewed, nil)
	_, pr302 := inspSeedPR(t, st, "talkable/talkable", 302, store.PRReviewed, nil)
	// Day 2: PR 301's review and a cycle; its re-review follows the next morning, with a second cycle.
	statsFixRound(t, st, pr301, 1, statsOct(2, 12, 0), store.RunInitial)
	statsFixRound(t, st, pr301, 2, statsOct(3, 9, 0), store.RunRereview)
	// Day 3: example/widgets#7 has one cycle.
	statsFixRound(t, st, pr7, 1, statsOct(3, 12, 0), store.RunInitial)
	// A cycle before the window, in a round that went on after it began: not counted,
	// and the round (it began before the window) is left out whole.
	early := statsAt(time.September, 25, 12, 0)
	statsMkRun(t, st, statsRunSpec{pr: pr302, round: 1, role: store.RoleClaude, state: store.RunVerified, outcome: "ok",
		created: early, submitted: early, ended: early.Add(10 * time.Minute)})
	statsMkRun(t, st, statsRunSpec{pr: pr302, round: 1, role: "claude-fix", kind: store.RunFix, state: store.RunVerified, outcome: "pushed",
		created: early.Add(time.Hour), submitted: early.Add(time.Hour), ended: early.Add(2 * time.Hour)})
	statsMkRun(t, st, statsRunSpec{pr: pr302, round: 1, role: store.RoleJudge, state: store.RunVerified, outcome: "posted",
		created: statsOct(1, 12, 0), submitted: statsOct(1, 12, 0), ended: statsOct(1, 12, 10)})
	st.Close()

	if err := f.Ctx.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	r, err := statsGather(context.Background(), f.store(), f.Ctx.Layout, f.Ctx.Config, statsNow.Add(-7*24*time.Hour), statsNow, "")
	if err != nil {
		t.Fatal(err)
	}
	d1, d2, _ := statsDays()
	type cell struct {
		day, repo string
		cycles    int
	}
	var got []cell
	for _, g := range r.Groups {
		got = append(got, cell{g.Day, g.Repo, g.FixCycles})
	}
	want := []cell{{d1, "talkable/talkable", 1}, {d2, "example/widgets", 1}, {d2, "talkable/talkable", 1}}
	if !reflect.DeepEqual(got, want) || r.Total.FixCycles != 3 {
		t.Fatalf("cycles per day and repo = %+v, total %d; want %+v, 3", got, r.Total.FixCycles, want)
	}
	// The rounds are the three reviews', as before; the fixer is no round and no duration of its own.
	if r.Total.Rounds.Started != 3 || r.Total.Rounds.Posted != 3 {
		t.Errorf("rounds = %+v, want 3 started and posted", r.Total.Rounds)
	}
	if d, ok := r.Total.Durations["claude-fix"]; ok {
		t.Errorf("the fixer has a duration: %+v", d)
	}
	if d, ok := r.Total.Durations["claude-whiteboard"]; ok {
		t.Errorf("the whiteboard writer has a duration: %+v", d)
	}
	// Each round runs from its first run to its judge's verification (30 minutes), not to the end of the fix.
	if d := r.Total.Durations[statsRoundRole]; d.N != 3 || d.P90Seconds != 30*60 {
		t.Errorf("round durations = %+v, want 3 of at most 30m", d)
	}

	// The text report shows the cycles beside the rounds, and --json counts them in every group.
	if code := f.run("stats"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, f.Err.String())
	}
	lines := statsLines(f.Out.String())
	for _, w := range []string{"FIX CYCLES", "DAY REPO CYCLES", d1 + " talkable/talkable 1", d2 + " example/widgets 1", d2 + " talkable/talkable 1", "all 3"} {
		if !slices.Contains(lines, w) {
			t.Errorf("missing line %q in\n%s", w, f.Out.String())
		}
	}
	if i, j := slices.Index(lines, "ROUNDS"), slices.Index(lines, "FIX CYCLES"); i < 0 || j < i {
		t.Errorf("FIX CYCLES does not follow ROUNDS (lines %d, %d)", i, j)
	}
	f.Out.Reset()
	if code := f.run("stats", "--json", "--repo", "example/widgets"); code != 0 {
		t.Fatalf("code %d, stderr %s", code, f.Err.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(f.Out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if statsObj(t, doc["total"])["fix_cycles"] != 1.0 || statsObj(t, doc["groups"].([]any)[0])["fix_cycles"] != 1.0 {
		t.Errorf("--repo example/widgets: %s", f.Out.String())
	}

	// The fix cycles split at the flip (T4a.3b's J2): a PR whose owner row
	// names the factory counts magnum's fix runs before its flip and the
	// factory's from it, from the factory's agents store (its fixers' runs
	// on the rows of its PRs' fix work, each naming its PR by its page);
	// a PR with no owner row (no flip, or the way back returned it) counts
	// magnum's whole and none of the factory's.
	t.Run("split at the flip", func(t *testing.T) {
		f := newInspFixture(t)
		st := f.store()
		_, own := inspSeedPR(t, st, "talkable/talkable", 401, store.PRReviewed, nil)
		_, mine := inspSeedPR(t, st, "example/widgets", 9, store.PRReviewed, nil)
		flip := statsOct(3, 0, 0)
		raw, err := fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: flip, By: "magnum fix --handover"}.Value()
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetKV(context.Background(), fixwork.KVPRFixOwner(own.ID), raw); err != nil {
			t.Fatal(err)
		}
		fix := func(st *store.Store, pr store.PR, round int, at time.Time) {
			statsMkRun(t, st, statsRunSpec{pr: pr, round: round, role: "claude-fix", kind: store.RunFix, state: store.RunVerified, outcome: "pushed",
				created: at, submitted: at, ended: at.Add(30 * time.Minute)})
		}
		fix(st, own, 1, statsOct(2, 12, 0))  // magnum's, before the flip: counted
		fix(st, own, 2, statsOct(4, 9, 0))   // magnum's, after it: none
		fix(st, mine, 1, statsOct(3, 12, 0)) // magnum's PR: counted
		st.Close()
		ag := storetest.OpenFile(t, f.Ctx.Layout.FactoryAgentsDB())
		rows, err := ag.UpsertRepo(context.Background(), store.Repo{NodeID: "factory-fix", Owner: "factory-fix", Name: "fix", Mode: store.RepoModePerPR})
		if err != nil {
			t.Fatal(err)
		}
		work := func(id int, page string) store.PR {
			up, err := ag.UpsertPRFromGitHub(context.Background(), store.GitHubPR{RepoID: rows.ID, NodeID: "factory:fix:" + strconv.Itoa(id), Number: id,
				URL: page, HeadSHA: "abcdef0123456789", GHState: store.GHOpen, InitialState: store.PRBaseline, Identity: "fixer-app"})
			if err != nil {
				t.Fatal(err)
			}
			return up.PR
		}
		ownWork, mineWork := work(5, "https://github.com/talkable/talkable/pull/401"), work(6, "https://github.com/example/widgets/pull/9")
		fix(ag, ownWork, 1, statsOct(3, 10, 0))  // the factory's, after the flip: counted
		fix(ag, ownWork, 2, statsOct(2, 18, 0))  // the factory's, before it: none
		fix(ag, mineWork, 1, statsOct(3, 11, 0)) // the factory's run of magnum's PR: none
		ag.Close()
		if err := f.Ctx.LoadConfig(); err != nil {
			t.Fatal(err)
		}
		r, err := statsGather(context.Background(), f.store(), f.Ctx.Layout, f.Ctx.Config, statsNow.Add(-7*24*time.Hour), statsNow, "")
		if err != nil {
			t.Fatal(err)
		}
		var got []cell
		for _, g := range r.Groups {
			if g.FixCycles > 0 {
				got = append(got, cell{g.Day, g.Repo, g.FixCycles})
			}
		}
		if want := []cell{{d1, "talkable/talkable", 1}, {d2, "example/widgets", 1}, {d2, "talkable/talkable", 1}}; !reflect.DeepEqual(got, want) ||
			r.Total.FixCycles != 3 {
			t.Fatalf("cycles per day and repo = %+v, total %d; want %+v, 3", got, r.Total.FixCycles, want)
		}
	})

	// A PR on its way back to magnum (an owner row "returning", At its
	// return, Flipped the flip it returns from) splits at the flip, as one
	// the factory fixes (fixwork.FixOwner.Since; P3-7 of T4a.3b's review):
	// magnum's run before the flip and the factory's two after it count,
	// magnum's after the flip does not. And an owner row that does not read
	// fails the command: the split would be a guess.
	t.Run("a returning row and one that does not read", func(t *testing.T) {
		f := newInspFixture(t)
		st := f.store()
		_, own := inspSeedPR(t, st, "talkable/talkable", 401, store.PRReviewed, nil)
		raw, err := fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: statsOct(4, 0, 0), Flipped: statsOct(3, 0, 0),
			By: "magnum fix --handover back"}.Value()
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetKV(context.Background(), fixwork.KVPRFixOwner(own.ID), raw); err != nil {
			t.Fatal(err)
		}
		fix := func(st *store.Store, pr store.PR, round int, at time.Time) {
			statsMkRun(t, st, statsRunSpec{pr: pr, round: round, role: "claude-fix", kind: store.RunFix, state: store.RunVerified, outcome: "pushed",
				created: at, submitted: at, ended: at.Add(30 * time.Minute)})
		}
		fix(st, own, 1, statsOct(2, 12, 0)) // magnum's, before the flip: counted
		fix(st, own, 2, statsOct(3, 18, 0)) // magnum's, after the flip, before the return: none
		st.Close()
		ag := storetest.OpenFile(t, f.Ctx.Layout.FactoryAgentsDB())
		rows, err := ag.UpsertRepo(context.Background(), store.Repo{NodeID: "factory-fix", Owner: "factory-fix", Name: "fix", Mode: store.RepoModePerPR})
		if err != nil {
			t.Fatal(err)
		}
		up, err := ag.UpsertPRFromGitHub(context.Background(), store.GitHubPR{RepoID: rows.ID, NodeID: "factory:fix:5", Number: 5,
			URL: "https://github.com/talkable/talkable/pull/401", HeadSHA: "abcdef0123456789", GHState: store.GHOpen, InitialState: store.PRBaseline,
			Identity: "fixer-app"})
		if err != nil {
			t.Fatal(err)
		}
		fix(ag, up.PR, 1, statsOct(3, 10, 0)) // the factory's, after the flip: counted
		fix(ag, up.PR, 2, statsOct(3, 14, 0)) // and its next cycle: counted
		ag.Close()
		if err := f.Ctx.LoadConfig(); err != nil {
			t.Fatal(err)
		}
		r, err := statsGather(context.Background(), f.store(), f.Ctx.Layout, f.Ctx.Config, statsNow.Add(-7*24*time.Hour), statsNow, "")
		if err != nil {
			t.Fatal(err)
		}
		if r.Total.FixCycles != 3 {
			t.Fatalf("FIX CYCLES = %d of a returning PR, want 3: magnum's before the flip and the factory's two after it", r.Total.FixCycles)
		}

		st = f.store()
		if err := st.SetKV(context.Background(), fixwork.KVPRFixOwner(own.ID), `{"owner": "factory", "at": `); err != nil {
			t.Fatal(err)
		}
		st.Close()
		if _, err := statsGather(context.Background(), f.store(), f.Ctx.Layout, f.Ctx.Config, statsNow.Add(-7*24*time.Hour), statsNow, ""); err == nil ||
			!strings.Contains(err.Error(), fmt.Sprintf("magnum's owner row of PR %d", own.ID)) {
			t.Fatalf("stats over an owner row that does not read: %v, want it to fail naming the row", err)
		}
	})

	// A factory cycle whose fixer's turn paused counts once (F1 of T4a.3b's
	// review): the turn goes on in a new run of the same round, and the run
	// its pause ended stays abandoned with its pause's words, marked
	// continued by the continue (runtime.FixerContinued), however often the
	// turn paused. A paused run with no mark is its cycle's: the loop was
	// stopped during its pause, and a new loop's first cycle on the same
	// work row, round 1 too, is another.
	t.Run("a turn whose fixer paused", func(t *testing.T) {
		const why = runtime.PausedPrefix + "usage: claude limit until 16:00"
		paused := func(at time.Time, mark string) statsRunSpec {
			return statsRunSpec{round: 1, role: "claude-fix", kind: store.RunFix, state: store.RunAbandoned, outcome: mark, why: why,
				created: at, submitted: at, ended: at.Add(20 * time.Minute)}
		}
		ended := func(at time.Time) statsRunSpec {
			return statsRunSpec{round: 1, role: "claude-fix", kind: store.RunFix, state: store.RunVerified, outcome: "pushed",
				created: at, submitted: at, ended: at.Add(30 * time.Minute)}
		}
		for _, c := range []struct {
			name string
			runs []statsRunSpec
			want int
		}{
			{"paused once and continued", []statsRunSpec{paused(statsOct(3, 10, 0), runtime.FixerContinued), ended(statsOct(3, 16, 5))}, 1},
			{"paused twice and continued", []statsRunSpec{paused(statsOct(3, 10, 0), runtime.FixerContinued),
				paused(statsOct(3, 16, 5), runtime.FixerContinued), ended(statsOct(3, 21, 0))}, 1},
			{"stopped during its pause, then a new loop's first cycle", []statsRunSpec{paused(statsOct(3, 10, 0), ""),
				ended(statsOct(3, 18, 0))}, 2},
			// A cycle whose fixer took two turns around a local round (the
			// held fix, then the push: DECISIONS "A fix cycle's local
			// rounds") counts once (the reviewer's Q2 on T5a): the push
			// turn goes on from the held one, which ended and is marked
			// continued.
			{"two turns around a local round", []statsRunSpec{{round: 1, role: "claude-fix", kind: store.RunFix, state: store.RunEnded,
				outcome: runtime.FixerContinued, created: statsOct(3, 10, 0), submitted: statsOct(3, 10, 0), ended: statsOct(3, 10, 20)},
				ended(statsOct(3, 11, 0))}, 1},
			// P3-8 of T4a.3b's fix round's review: a run made whose prompt never
			// went out (a crash between NewRun and the lane's record orphaned
			// it, and the restart made another) is no cycle.
			{"a run made and never submitted, beside a submitted one", []statsRunSpec{{round: 1, role: "claude-fix", kind: store.RunFix,
				state: store.RunAbandoned, why: "the factory daemon restarted", created: statsOct(3, 10, 0), ended: statsOct(3, 10, 1)},
				ended(statsOct(3, 10, 5))}, 1},
		} {
			t.Run(c.name, func(t *testing.T) {
				f := newInspFixture(t)
				st := f.store()
				_, own := inspSeedPR(t, st, "talkable/talkable", 401, store.PRReviewed, nil)
				raw, err := fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: statsOct(3, 0, 0), By: "magnum fix --handover"}.Value()
				if err != nil {
					t.Fatal(err)
				}
				if err := st.SetKV(context.Background(), fixwork.KVPRFixOwner(own.ID), raw); err != nil {
					t.Fatal(err)
				}
				st.Close()
				ag := storetest.OpenFile(t, f.Ctx.Layout.FactoryAgentsDB())
				rows, err := ag.UpsertRepo(context.Background(), store.Repo{NodeID: "factory-fix", Owner: "factory-fix", Name: "fix",
					Mode: store.RepoModePerPR})
				if err != nil {
					t.Fatal(err)
				}
				up, err := ag.UpsertPRFromGitHub(context.Background(), store.GitHubPR{RepoID: rows.ID, NodeID: "factory:fix:5", Number: 5,
					URL: "https://github.com/talkable/talkable/pull/401", HeadSHA: "abcdef0123456789", GHState: store.GHOpen,
					InitialState: store.PRBaseline, Identity: "fixer-app"})
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range c.runs {
					s.pr = up.PR
					statsMkRun(t, ag, s)
				}
				ag.Close()
				if err := f.Ctx.LoadConfig(); err != nil {
					t.Fatal(err)
				}
				r, err := statsGather(context.Background(), f.store(), f.Ctx.Layout, f.Ctx.Config, statsNow.Add(-7*24*time.Hour), statsNow, "")
				if err != nil {
					t.Fatal(err)
				}
				if r.Total.FixCycles != c.want {
					t.Fatalf("FIX CYCLES = %d, want %d", r.Total.FixCycles, c.want)
				}
			})
		}
	})
}
