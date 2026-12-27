package slackbridge

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/buttonwire"
)

// Slack's limits, in characters (docs.slack.dev/reference/block-kit). A text is escaped first and cut then,
// since Slack counts what it gets.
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

// esc makes a text safe for Slack, once: `&`, `<` and `>` begin a mention, a link or a command there. The
// result has at most limit characters and never ends inside an entity.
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

func mrkdwn(s string) block { return block{"type": "mrkdwn", "text": s, "verbatim": true} }

func plain(s string) block { return block{"type": "plain_text", "text": s, "emoji": false} }

// section holds a text without any style: what others wrote stays as they wrote it.
func section(s string) block { return block{"type": "section", "text": plain(s)} }

// styled is a section with a link, a date or a mention of magnum-slack's own.
func styled(s string) block { return block{"type": "section", "text": mrkdwn(s)} }

// when writes a time in the reader's own zone.
func when(t time.Time) string {
	return fmt.Sprintf("<!date^%d^{date_short_pretty} {time}|%s>", t.Unix(), t.UTC().Format("2006-01-02 15:04 UTC"))
}

// render makes the message of r as it must look now, for the message with this id: the text for the
// notification and the blocks. user is the configured one, the only one whose choice it can show.
func render(r *record, id, user string) (string, []block) {
	w := &r.Wait
	title, rest := esc(oneLine(w.Title), 600), "\n"+esc(oneLine(w.Kind), 250)+", since "+when(w.Since)
	if link := "<" + linkText(w.Link) + "|" + title + ">"; w.Link != "" && utf8.RuneCountInString(link+rest) <= maxSection {
		title = link // one that is too long for Slack is left out: the title names the thing
	}
	blocks := []block{styled(title + rest)}
	if q := esc(w.Question, maxSection); q != "" {
		blocks = append(blocks, section(q))
	}
	if r.Phase == phaseOpen {
		blocks = append(blocks, optionBlocks(w)...)
		if c := esc(w.Context, maxSection); c != "" {
			blocks = append(blocks, block{"type": "context", "elements": []block{plain(c)}})
		}
	}
	blocks = append(blocks, outcome(r, user)...)
	if r.Phase == phaseOpen {
		blocks = append(blocks, actionBlocks(r, id)...)
	}
	text := esc(oneLine(w.Title), 400) + ": " + esc(oneLine(w.Question), maxFallback)
	if r.Phase != phaseOpen {
		text = esc(oneLine(w.Title), 400) + ": " + esc(oneLine(r.Note), maxFallback)
	}
	return text, blocks
}

// linkText writes a link for `<link|title>`: the wire took only an https URL of visible characters.
func linkText(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "%3C", ">", "%3E", "|", "%7C").Replace(s)
}

// optionBlocks lists the options, each with what it means, whether magnum recommends it and whether it has no button.
func optionBlocks(w *buttonwire.Wait) []block {
	var (
		out []block
		cur strings.Builder
	)
	for i, o := range w.Options {
		line := strconv.Itoa(i+1) + ". " + esc(oneLine(o.Label), 300)
		if o.Means != "" {
			line += ": " + esc(oneLine(o.Means), 700)
		}
		if o.Recommended {
			line += " (recommended)"
		}
		if o.OnlyInMagnum {
			line += " (only in magnum)"
		}
		if cur.Len() > 0 && utf8.RuneCountInString(cur.String())+utf8.RuneCountInString(line)+1 > maxSection {
			out = append(out, section(cur.String()))
			cur.Reset()
		}
		if cur.Len() > 0 {
			cur.WriteByte('\n')
		}
		cur.WriteString(line)
	}
	if cur.Len() > 0 {
		out = append(out, section(cur.String()))
	}
	return out
}

// outcome says who chose what and what became of it, or holds a remark on an open wait.
func outcome(r *record, user string) []block {
	var out []block
	note := esc(r.Note, 2000)
	if r.Chose != "" {
		out = append(out, styled("<@"+user+"> chose, "+when(r.At)+":"))
		note = "“" + esc(oneLine(r.Chose), 600) + "”\n" + note
	}
	if note != "" {
		out = append(out, section(note))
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
		case o.Group == buttonwire.GroupRemind && !r.Quiet:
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
	if len(answers) == 0 {
		out = append([]block{section("Answer this one in magnum.")}, out...)
	}
	return out
}

// label is an offer's text, with the number of its option as optionBlocks shows it. Two options can have one label:
// the number alone tells them apart, so it comes from the offer.
func label(o buttonwire.Offer) block {
	number := ""
	if o.Number > 0 {
		number = strconv.Itoa(o.Number) + ". "
	}
	return plain(number + esc(oneLine(o.Label), maxButton-len(number)))
}

func button(action string, o buttonwire.Offer) block {
	b := block{"type": "button", "action_id": action, "text": label(o), "value": o.ID}
	if o.Style != buttonwire.StyleNone {
		b["style"] = string(o.Style)
	}
	return b
}

func menu(offers []buttonwire.Offer) block {
	var opts []block
	for _, o := range offers {
		opts = append(opts, block{"text": label(o), "value": o.ID})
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
	if q := esc(w.Question, maxSection); q != "" {
		blocks = append(blocks, section(q))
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
