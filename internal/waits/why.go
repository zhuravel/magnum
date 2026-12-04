package waits

import (
	"cmp"
	"fmt"
	"time"
)

// WhyFacts are what a wait's why lines say beside its class (WhyLines):
// who the row names as acting ("you", "magnum", "CI", "rev-ann"; "" for the
// class's actor in its words, "the factory"; unused for a class left
// alone), what waits in its own words (Cause: the row's help line, the
// words a stop, a question or the fixer left), since when (Since; zero: not
// known) and the fact that began it (Began: "rev-ann approved"; "" for
// none), and the row's move ("" for none).
type WhyFacts struct {
	Who, Cause string
	Since      time.Time
	Began      string
	Move       string
}

// The fixed words of the why lines. WhyMutedFmt ends the not automatic
// line of a muted PR whose merge is yours (with its number): the mute
// holds magnum's own work, never your merge.
const (
	WhyWaitsFmt   = "waits on %s"
	WhySinceFmt   = " since %s"
	WhyBeganFmt   = " (%s)"
	WhyAloneFmt   = "left alone: %s"
	WhyNotAutoFmt = "not automatic: %s"
	WhyMutedFmt   = " · #%d is muted: magnum starts no review or fix on it"
	WhyNowFmt     = "now: %s"
	WhyAfterFmt   = "after %s: %s"
	WhyThenFmt    = "then: %s"
)

// WhyLines are the lines that say why a wait of class c is (spec 6.1's why
// panel) at now, three at most: (1) the cause, whom it waits on and since
// when, with the fact that began it ("waits on you since 14:05 (rev-ann
// approved): approved by rev-ann, merge is yours"); a class left alone says
// it is left alone and why, with no since and naming no one ("left alone:
// #12 is muted"); a task that is done says its words alone; (2) on you, or
// left alone, why magnum did not do it ("not
// automatic: magnum never merges"), else what the one who acts does now
// ("now: CI runs at the head"); (3) what follows the move ("after merge #12
// on GitHub: GitHub merges the PR, …"), or with no move what follows
// ("then: …"); none when the class says nothing follows. A class the table
// does not know has the first line alone.
func WhyLines(c Class, f WhyFacts, now time.Time) []string {
	i := Info(c)
	var first string
	switch {
	case i.LeftAlone:
		first = fmt.Sprintf(WhyAloneFmt, f.Cause)
	case i.Actor == ActorNobody:
		first = f.Cause
	default:
		first = fmt.Sprintf(WhyWaitsFmt, cmp.Or(f.Who, i.Actor.Words()))
		if !f.Since.IsZero() {
			first += fmt.Sprintf(WhySinceFmt, clock(f.Since, now))
		}
		if f.Began != "" {
			first += fmt.Sprintf(WhyBeganFmt, f.Began)
		}
		if f.Cause != "" {
			first += ": " + f.Cause
		}
	}
	lines := []string{first}
	switch {
	case i.Actor == "":
		return lines
	case i.Actor == ActorYou || i.LeftAlone:
		lines = append(lines, fmt.Sprintf(WhyNotAutoFmt, i.NotAuto))
	default:
		lines = append(lines, fmt.Sprintf(WhyNowFmt, i.Now))
	}
	switch {
	case i.After == "":
	case f.Move != "" && !i.LeftAlone:
		lines = append(lines, fmt.Sprintf(WhyAfterFmt, f.Move, i.After))
	default:
		lines = append(lines, fmt.Sprintf(WhyThenFmt, i.After))
	}
	return lines
}
