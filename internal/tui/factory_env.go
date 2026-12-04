package tui

// A staging cell drawn from the review daemon's facts of the env
// (StagingCell.Facts), in internal/waits' words: the row's cell says
// waits.EnvWord (live, deploying, CI failed on this PR or on the env,
// pushed and unconfirmed, N behind, never deployed, unknown), a wide row
// adds its age from the frame's clock, and the task card draws one line
// per env (waits.EnvParts: what it holds and what the head changed since,
// the migrations that ran, when and by whom, why it is not current). A staging QA overlay (a qa
// state) is drawn over the facts as before.

import (
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/zhuravel/magnum/internal/waits"
)

// qaState reports whether state is one of the factory's staging QA's
// (qa, qa-pass, qa-wait, ...), which a cell draws over its facts.
func qaState(state string) bool { return state == "qa" || strings.HasPrefix(state, "qa-") }

// factsOf are c's facts when its cell draws them: nil without, and for a
// staging QA overlay.
func factsOf(c StagingCell) *waits.EnvFacts {
	if c.Facts == nil || qaState(c.State) {
		return nil
	}
	return c.Facts
}

// envStyle is the style of a cell's word by its kind: live green, CI that
// failed on the PR's own change red, CI that failed on the env and a push
// no deployment confirms yellow, never deployed and unknown dim, the rest
// plain.
func (p *factoryPainter) envStyle(k waits.EnvKind) lipgloss.Style {
	switch k {
	case waits.KindLive:
		return p.st.OK
	case waits.KindPRCIFailed:
		return p.st.Err
	case waits.KindEnvCIFailed, waits.KindUnconfirmed:
		return p.st.Warn
	case waits.KindNever, waits.KindUnknown:
		return p.st.Dim
	}
	return noStyle
}

// envWord is waits.EnvWord of f, wide or short, in the screen's glyphs:
// ✗ is x and – is - on an ASCII screen.
func (p *factoryPainter) envWord(f waits.EnvFacts, wide bool) string {
	w := waits.EnvWord(f, wide)
	if p.ascii() {
		w = strings.NewReplacer("✗", "x", "–", "-").Replace(w)
	}
	return w
}

// factsCell is the row's cell of f in form: its word (a short one on a
// narrow screen), never deployed a dash in every form, and on a wide
// screen its age (envSince) from the frame's clock.
func (p *factoryPainter) factsCell(f waits.EnvFacts, form factoryForm) cell {
	k := waits.KindOf(f)
	text := p.envWord(f, form != formShort)
	if k == waits.KindNever {
		text = p.envWord(f, false)
	}
	out := cell{{text, p.envStyle(k)}}
	if at := envSince(f, k); form == formLong && !at.IsZero() {
		out = append(out, seg{" " + shortAge(max(p.now.Sub(at), 0)), p.st.Dim})
	}
	return out
}

// envSince is when the state f's cell draws began, for its age: the
// deployment of a live env, the push of the head that CI or the deploy
// works on; none for an env behind (when it fell behind is not recorded),
// one a deploy of the head runs on over an older commit, never deployed
// and unknown.
func envSince(f waits.EnvFacts, k waits.EnvKind) time.Time {
	switch {
	case k == waits.KindLive:
		return f.DeployedAt
	case k == waits.KindDeploying && f.State != waits.StatePushed:
		return time.Time{}
	case k == waits.KindDeploying, k == waits.KindPRCIFailed, k == waits.KindEnvCIFailed, k == waits.KindUnconfirmed:
		return f.PushedAt
	}
	return time.Time{}
}

// envRows are the card's STAGINGS lines of cells from column x, one env
// a line: its name and word in the cell's style, then its parts
// (envParts) on the line while they fit and wrapped under it after;
// a cell without facts (a staging QA overlay) is its row's cell.
func (p *cardPainter) envRows(x int, cells []StagingCell) []string {
	var out []string
	for i, c := range cells {
		label := ""
		if i == 0 {
			label = "STAGINGS"
		}
		f := factsOf(c)
		if f == nil {
			out = append(out, p.line(at(1, x-1, seg{label, p.st.Section}), placed{x, max(p.width-1-x, 1), p.stagingsText([]StagingCell{c})}))
			continue
		}
		head := cell{{c.Name + ": ", noStyle}, {p.envWord(*f, true), p.envStyle(waits.KindOf(*f))}}
		var more []seg
		for _, part := range p.envParts(head, x, *f) {
			more = append(more, seg{part, noStyle})
		}
		cl, under := p.besides(x, head, more...)
		out = append(out, p.line(at(1, x-1, seg{label, p.st.Section}), placed{x, max(p.width-1-x, 1), cl}))
		out = append(out, under...)
	}
	return out
}

// envParts are f's parts on the card beside head, the env's name and word,
// from column x: the head's changes by their whole paths (waits.EnvParts)
// when the first part fits beside head on the line, as besides lays it,
// else by base name (waits.EnvPartsShort), so a narrow card spends fewer
// columns on them (at 140 they fit beside the name again; a part still too
// long wraps at its spaces, never inside a path).
func (p *cardPainter) envParts(head cell, x int, f waits.EnvFacts) []string {
	parts := waits.EnvParts(f, p.now)
	if len(parts) == 0 || append(slices.Clone(head), p.sepSeg(), seg{parts[0], noStyle}).width() <= p.width-1-x {
		return parts
	}
	return waits.EnvPartsShort(f, p.now)
}

// cleanStagingCells is a copy of cells with their text cleaned, their
// facts' included.
func cleanStagingCells(cells []StagingCell) []StagingCell {
	cells = slices.Clone(cells)
	for i, c := range cells {
		cells[i].Name, cells[i].State, cells[i].Count = cleanText(c.Name), cleanText(c.State), cleanText(c.Count)
		cells[i].Ran = cleanText(c.Ran)
		cells[i].Facts = cleanEnvFacts(c.Facts)
	}
	return cells
}

// cleanEnvFacts is a copy of f with its text cleaned; nil for nil.
func cleanEnvFacts(f *waits.EnvFacts) *waits.EnvFacts {
	if f == nil {
		return nil
	}
	c := *f
	c.State, c.Detail, c.Holds, c.By = cleanText(f.State), cleanText(f.Detail), cleanText(f.Holds), cleanText(f.By)
	c.Auto, c.AutoWhy, c.LastClass, c.LastWhy, c.Why = cleanText(f.Auto), cleanText(f.AutoWhy), cleanText(f.LastClass), cleanText(f.LastWhy), cleanText(f.Why)
	c.After, c.AfterMigrations, c.AutoMigrations = cleanTexts(f.After), cleanTexts(f.AfterMigrations), cleanTexts(f.AutoMigrations)
	c.PROwnMigrations = cleanTexts(f.PROwnMigrations)
	return &c
}

// cleanTexts is a copy of ss with each cleaned; nil for none.
func cleanTexts(ss []string) []string {
	if ss == nil {
		return nil
	}
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = cleanText(s)
	}
	return out
}
