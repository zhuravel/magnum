package slackbridge

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/buttonwire"
)

// Slack's limits, in characters (docs.slack.dev/reference/block-kit).
//
// What others wrote goes into plain_text alone, "which shows the text as written": Slack parses nothing in it, so it
// is not escaped either. mrkdwn holds what magnum-slack makes itself: a link, a date, a mention. Only the text of a
// notification, beside the blocks, holds others' words that Slack parses; esc is for it.
const (
	maxSection  = 3000
	maxButton   = 75
	maxFallback = 1500
	maxButtons  = 5 // more options than this are a menu
	maxErrorMsg = 500
)

// object is one JSON object for Slack.
type block = map[string]any

// clean takes out what no reader sees: control characters and the marks that change the direction of a text.
func clean(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\t", " ")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\u200d': // the joiner of an emoji
			return r
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == '\u2028', r == '\u2029', r == utf8.RuneError:
			return -1
		}
		return r
	}, s))
}

func oneLine(s string) string { return strings.Join(strings.Fields(clean(s)), " ") }

// cut keeps the first limit characters.
func cut(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return s
}

// esc makes a text safe where Slack parses it, once: `&`, `<` and `>` begin a mention, a link or a command there.
// The result has at most limit characters and never ends inside an entity.
func esc(s string, limit int) string {
	var b strings.Builder
	n, cut := 0, -1 // cut: where the text ends when "…" must still fit
	for _, r := range clean(s) {
		p := string(r)
		switch r {
		case '&':
			p = "&amp;"
		case '<':
			p = "&lt;"
		case '>':
			p = "&gt;"
		}
		w := utf8.RuneCountInString(p)
		if cut < 0 && n+w > limit-1 {
			cut = b.Len()
		}
		if n+w > limit {
			return b.String()[:cut] + "…"
		}
		b.WriteString(p)
		n += w
	}
	return b.String()
}

func plain(s string) block { return block{"type": "plain_text", "text": s, "emoji": false} }

// section holds a text as it was written, up to Slack's limit.
func section(s string) block {
	return block{"type": "section", "text": plain(cut(clean(s), maxSection))}
}

// styled is a line with a link, a date or a mention, and nothing that others wrote.
func styled(s string) block {
	return block{"type": "context", "elements": []block{{"type": "mrkdwn", "text": s, "verbatim": true}}}
}

// when writes a time in the reader's own zone.
func when(t time.Time) string {
	return fmt.Sprintf("<!date^%d^{date_short_pretty} {time}|%s>", t.Unix(), t.UTC().Format("2006-01-02 15:04 UTC"))
}

// render makes the message of r as it must look now, for the message with this id: the text for the notification
// and the blocks.
func render(r *record, id string) (string, []block) {
	w := &r.Wait
	head := oneLine(w.Title)
	if w.Kind != "" {
		head += "\n" + oneLine(w.Kind)
	}
	blocks := []block{section(head)}
	if !w.Since.IsZero() {
		line := "Since " + when(w.Since)
		if link := line + " · <" + linkText(w.Link) + "|Open>"; w.Link != "" && utf8.RuneCountInString(link) <= maxSection {
			line = link // one that is too long for Slack is left out: the title names the thing
		}
		blocks = append(blocks, styled(line))
	}
	if clean(w.Question) != "" {
		blocks = append(blocks, section(w.Question))
	}
	if r.Phase == phaseOpen {
		blocks = append(blocks, optionBlocks(w)...)
		if c := cut(clean(w.Context), maxSection); c != "" {
			blocks = append(blocks, block{"type": "context", "elements": []block{plain(c)}})
		}
	}
	note, about := r.Note, w.Question
	if r.Phase == phaseOpen && note != r.Quiet { // another word took the note's place, and the reminder still runs
		note = r.Quiet + "\n" + note
	}
	if r.Chose != "" {
		blocks = append(blocks, styled("<@"+r.Who+"> chose, "+when(r.At)+":"))
		note = "“" + r.Chose + "”\n" + note
	}
	if clean(note) != "" {
		blocks = append(blocks, section(note))
	}
	if r.Phase == phaseOpen {
		blocks = append(blocks, actionBlocks(r, id)...)
	} else {
		about = r.Note
	}
	return esc(oneLine(w.Title), 400) + ": " + esc(oneLine(about), maxFallback), blocks
}

// linkText writes a link for `<link|title>`: the wire took only an https URL of visible characters.
func linkText(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "%3C", ">", "%3E", "|", "%7C").Replace(s)
}

// optionBlocks lists the options, each with what it means, whether magnum recommends it and whether it has no button.
// Each is a block of its own, for Slack runs the lines of one text together. When none has a button, that is said once:
// here, or by actionBlocks when the wait takes no answer at all.
func optionBlocks(w *buttonwire.Wait) []block {
	var out []block
	none := !slices.ContainsFunc(w.Options, func(o buttonwire.Option) bool { return !o.OnlyInMagnum })
	for i, o := range w.Options {
		line := strconv.Itoa(i+1) + ". " + cut(oneLine(o.Label), 300)
		if o.Means != "" {
			line += ": " + cut(oneLine(o.Means), 700)
		}
		if o.Recommended {
			line += " (recommended)"
		}
		if o.OnlyInMagnum && !none {
			line += " (only in Magnum)"
		}
		out = append(out, section(line))
	}
	if len(out) > 0 && none && slices.ContainsFunc(w.Offers, func(o buttonwire.Offer) bool { return o.Group != buttonwire.GroupRemind }) {
		out = append(out, section("These options are only in Magnum."))
	}
	return out
}

// The actions' ids: what a click does is told by them, since Slack gives them back with it.
const (
	actionTake = "take."
	actionOwn  = "own."
)

// actionBlocks are the buttons: the options and the form, then the reminders.
func actionBlocks(r *record, id string) []block {
	w := &r.Wait
	var answers, reminders []block
	var options []buttonwire.Offer
	for _, o := range w.Offers {
		if o.Group == buttonwire.GroupOption {
			options = append(options, o)
		}
	}
	if len(options) > maxButtons {
		answers = append(answers, menu(options))
		options = nil
	}
	for i, o := range options {
		answers = append(answers, button(actionTake+strconv.Itoa(i), o))
	}
	for i, o := range w.Offers {
		switch {
		case o.Group == buttonwire.GroupOwnWords:
			answers = append(answers, button(actionOwn+strconv.Itoa(i), o))
		case o.Group == buttonwire.GroupRemind && r.Quiet == "":
			reminders = append(reminders, button(actionTake+strconv.Itoa(i), o))
		}
	}
	var out []block
	for i, els := range [][]block{answers, reminders} {
		for j := 0; len(els) > 0; j++ {
			n := min(len(els), 25)
			out = append(out, block{"type": "actions", "block_id": fmt.Sprintf("%s.%d.%d.%d", id, r.Gen, i, j), "elements": els[:n]})
			els = els[n:]
		}
	}
	if len(answers) == 0 && !strings.Contains(strings.ToLower(w.Context), strings.ToLower("in Magnum")) { // a decision's context says it, with why
		out = append([]block{section("Answer this one in Magnum.")}, out...)
	}
	return out
}

// label is an offer's text, with the number of its option as optionBlocks shows it. Two options can have one label:
// the number alone tells them apart, so it comes from the offer.
func label(o buttonwire.Offer) string {
	number := ""
	if o.Number > 0 {
		number = strconv.Itoa(o.Number) + ". "
	}
	return number + cut(oneLine(o.Label), maxButton-len(number))
}

func button(action string, o buttonwire.Offer) block {
	b := block{"type": "button", "action_id": action, "text": plain(label(o)), "value": o.ID}
	if o.Style != buttonwire.StyleNone {
		b["style"] = string(o.Style)
	}
	return b
}

func menu(offers []buttonwire.Offer) block {
	var opts []block
	for _, o := range offers {
		opts = append(opts, block{"text": plain(label(o)), "value": o.ID})
	}
	return block{"type": "static_select", "action_id": actionTake + "menu", "placeholder": plain("Choose an answer"), "options": opts}
}

// The form's names, which its submission gives back.
const (
	formCallback = "own_words"
	formBlock    = "answer"
	formAction   = "text"
)

// form is the view of "Answer in my words". meta comes back with its submission.
func form(w *buttonwire.Wait, meta string) block {
	blocks := []block{}
	if clean(w.Question) != "" {
		blocks = append(blocks, section(w.Question))
	}
	return block{
		"type": "modal", "callback_id": formCallback, "private_metadata": meta,
		"title": plain("Answer"), "submit": plain("Send"), "close": plain("Cancel"),
		"blocks": append(blocks, block{
			"type": "input", "block_id": formBlock, "label": plain("Your answer"),
			"element": block{"type": "plain_text_input", "action_id": formAction, "multiline": true, "max_length": buttonwire.MaxText},
		}),
	}
}
